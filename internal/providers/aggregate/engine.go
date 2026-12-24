// 聚合通道引擎：跨已注册渠道汇总模型目录、归并成统一逻辑模型，并按候选顺序执行选路与故障转移。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 aggregate-core.ts、
// aggregate-catalog.ts、aggregate-adapter.ts 与 aggregate-trace.ts。
// 本包只依赖 internal/llm、internal/store 与 internal/providers/core。
package aggregate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 聚合通道在模型名中的路由前缀，与档位表的 channel 取值一致。
const RoutePrefix = "aggregate"

// 排序模式取值：expiry 按账号临期时间与免费可用性排序，custom 按用户配置的候选顺序。
const (
	OrderModeExpiry = "expiry"
	OrderModeCustom = "custom"
)

// 候选门控状态取值。
const (
	// StateAllowed 表示该候选参与本次选路。
	StateAllowed = "allowed"
	// StateRejected 表示该候选在拒绝表中，不参与选路。
	StateRejected = "rejected"
	// StateDefaultRejected 表示该候选所属渠道没有可用的额度快照，用户也没显式放开，
	// 默认不参与选路；候选仍留在目录里，供界面展示与手工打开。
	StateDefaultRejected = "default_rejected"
)

// 模型级阻塞状态取值，供前端渲染阻塞警示徽标。
const (
	// BlockerNone 表示至少有一个候选参与轮换，不存在阻塞。
	BlockerNone = "none"
	// BlockerAllRejected 表示全部候选都被用户显式拒绝。
	BlockerAllRejected = "all_rejected"
	// BlockerAllDefaultRejected 表示全部候选都是未接入临期折算且未显式放行。
	BlockerAllDefaultRejected = "all_default_rejected"
	// BlockerMixed 表示候选里既有显式拒绝也有默认不参与，但没有可参与候选。
	BlockerMixed = "mixed"
)

// 临期探测哨兵值（对照 JetHub aggregate-core.ts:14-35，三者严格互斥）：
//   - ExpiryUnusable = -1：本次不可用（无启用账号、未接入、额度未知或探测失败）→ 排序前剔除；
//   - ExpiryNever = math.MaxInt64：可用但无临期额度（永久/长期积分）→ 参与排序且可当选（排在具体时刻之后）；
//   - 调用方中止（ctx.Err() != nil）→ 原样返回错误，绝不折算成 ExpiryUnusable；
//   - ExpiryUnknown = 0：仅用于在探测结果里显式标注未知，不得再出现在任何可路由判据里；
//   - 其他正数表示真实到期的 Unix 毫秒时间戳。
const (
	ExpiryUnusable int64 = -1
	ExpiryNever    int64 = math.MaxInt64
	ExpiryUnknown  int64 = 0
)

// 临期探测结果的状态取值。
const (
	ExpiryStatusUnusable = "unusable"
	ExpiryStatusExpiring = "expiring"
	ExpiryStatusNever    = "never"
	ExpiryStatusUnknown  = "unknown"
)

// wiredExpiryProviders 是编译期接入临期折算的渠道集合（覆盖本轮 6 家渠道）。
// 未接入的渠道默认不参与轮换，除非用户在允许表里显式放开。
var wiredExpiryProviders = map[string]struct{}{
	core.ProviderWorkbuddy: {},
	core.ProviderBuddy:     {},
	core.ProviderQwenwork:  {},
	core.ProviderTrae:      {},
	core.ProviderCodearts:  {},
	core.ProviderRaccoon:   {},
}

// fallbackProviders 是兜底渠道集合（对照 JetHub aggregate-core.ts:166-171 的 FALLBACK_PROVIDERS）。
// 兜底渠道没有临期积分可烧，若按「永不过期」参与会与其他 NEVER 渠道按倍率并列，失去兜底语义；
// 因此排序时无论临期/倍率一律排在所有非兜底候选之后（仅用户手工位次可将其提前）。
// JetHub 里只有宿主自带的 deepseek-account；本项目当前 6 家均为账号池渠道，表为空但机制完整保留。
var fallbackProviders = map[string]struct{}{}

// isFallbackProvider 判断渠道是否为兜底渠道。
func isFallbackProvider(provider string) bool {
	_, ok := fallbackProviders[provider]
	return ok
}

// IsFallbackProvider 供 RPC 契约下发候选的兜底标记（面板据此排序展示）。
// 兜底判据只有 fallbackProviders 一份，调用方不得另抄一份集合（「同一语义两套判据」）。
func IsFallbackProvider(provider string) bool {
	return isFallbackProvider(provider)
}

// IsPatchVia 判断候选归属来源是否为「靠显式补丁归一」。
// 补丁条目必须人工核查，RPC 契约据它下发 viaPatch 让前端渲染角标；
// 字面量只在 canonical.go 的 viaPatch 定义一次，调用方不得自行比字符串。
func IsPatchVia(via string) bool {
	return via == viaPatch
}

// NormalizeMergeTarget 归一化用户手工合并的目标虚拟模型键，返回规范键与是否合法；
// 目标归一后为空、或本身/归一后属排除别名时返回 false。
// 合并表由 RPC 层写入，判据必须与 canonicalKeyFor 同源（排除集只有 excludedAliases 一份）：
// 否则 RPC 会静默落盘一个永不生效的映射，候选在目录里凭空消失且用户看不到原因。
func NormalizeMergeTarget(target string) (string, bool) {
	key := normalizeModelKey(target)
	if key == "" || isExcludedAlias(target) || isExcludedAlias(key) {
		return "", false
	}
	return key, true
}

// IsWiredExpiryProvider 判断渠道是否在编译期接入临期折算的集合里（不含兜底渠道）。
// 「一键拒绝非临期」要保留的正是这一份清单（对照 JetHub 的 WIRED_EXPIRY_PROVIDERS）：
// 兜底渠道不参与临期折算，它的白名单条目该被清掉；而判据只留 wiredExpiryProviders 一份，
// 调用方另抄一份清单会随「新接入一个渠道」静默漂移。
func IsWiredExpiryProvider(provider string) bool {
	_, ok := wiredExpiryProviders[provider]
	return ok
}

// IsExpiryWiredProvider 判断渠道是否有临期探针可调（对照 JetHub aggregate-adapter.ts:95-97 的 hasExpiryProbe）：
// 已接入临期折算的渠道，或兜底渠道（探针只判登录态）。
func IsExpiryWiredProvider(provider string) bool {
	if IsWiredExpiryProvider(provider) {
		return true
	}
	return isFallbackProvider(provider)
}

// defaultCatalogTTL 是渠道模型目录的缓存时长；目录读取要逐渠道解析账号并可能打上游，
// 模型选择器与网关 /v1/models 都是高频调用方。
const defaultCatalogTTL = 60 * time.Second

// backgroundRefreshTimeout 是单渠道后台目录刷新的放弃等待预算
// （对照 JetHub aggregate-adapter.ts:152 的 AGGREGATE_BACKGROUND_REFRESH_TIMEOUT_MS）。
//
// 这个预算必须有：单飞标记只在刷新真正结束时才清，而上游会永不返回（JetHub 实测某渠道的
// 目录读取卡住时既不成功也不失败）⇒ 标记永不清 ⇒ 此后所有读取都不再起后台刷新，目录永久
// 冻在旧帧且零报错。取值与目录 TTL 同量级（60 秒）：正常一轮刷新的实测最坏值是 7 秒级
// （逐渠道读取之和，正是 JetHub 选择器被拖住 7 秒的报障来源），60 秒足够宽；
// 它同时是「上游挂死后，最多等多久才能再触发一次后台读取」。
// 到点只放弃等待，不取消那次读取：被放弃的一轮若日后真的落地，仍会正常写入并清下游缓存。
const backgroundRefreshTimeout = 60 * time.Second

// defaultChoiceCacheTTL 是候选序缓存的时长（对照 JetHub aggregate-adapter.ts:116 的
// AGGREGATE_TTL_MS）。一分钟内临期时刻不会显著变化，60 秒滞后不破坏「临期优先」的语义。
const defaultChoiceCacheTTL = 60 * time.Second

// 临期探测的预算与缓存默认常量（对照 JetHub aggregate-expiry.ts:450-637）：
//   - defaultExpiryCacheTTL = 60s：与余额选号缓存同节奏；临期粒度以天计，60s 滞后无害且改配置后等待最短；
//   - defaultExpiryProbeBudget = 8000ms：单渠道总预算，防止多账号串行探测把等待按账号数线性放大
//     （JetHub 实测 15 个账号最坏 450s）；
//   - expiryProbeMinSlice = 1500ms：单账号最低下限，防止账号多时均分过小（8s÷31=258ms < 正常耗时）
//     把「账号多」劣化为「全被截断 ⇒ 整渠道 UNUSABLE」；
//   - maxExpiryProbeBudget：与 int32 毫秒上界一致，防止非法超大值导致定时器溢出。
const (
	defaultExpiryCacheTTL    = 60 * time.Second
	defaultExpiryProbeBudget = 8000 * time.Millisecond
	expiryProbeMinSlice      = 1500 * time.Millisecond
	maxExpiryProbeBudget     = math.MaxInt32 * time.Millisecond
)

// defaultTraceLimit 是内存中保留的最近路由追踪条数。
const defaultTraceLimit = 32

// ErrNoCandidate 表示目标逻辑模型下没有任何可参与选路的候选渠道。
var ErrNoCandidate = errors.New("聚合通道没有可用候选渠道")

// ErrModelNotFound 表示请求的逻辑模型不在聚合目录中。
var ErrModelNotFound = errors.New("聚合目录中没有该逻辑模型")

// errExpirySliceTimeout 用于内部区分「单账号预算切片耗尽」与「调用方中止」。
var errExpirySliceTimeout = errors.New("单账号临期探测预算耗尽")

// Options 配置聚合引擎。
type Options struct {
	// Registry 提供已注册的渠道适配器，必填。
	Registry *core.Registry
	// Pool 提供账号选号与并发租约，必填。
	Pool *core.Pool
	// Repo 提供 aggregate_settings 的读写，必填。
	Repo store.ProviderRepo
	// CatalogTTL 是渠道目录缓存时长，非正数时取 defaultCatalogTTL。
	CatalogTTL time.Duration
	// BackgroundRefreshTimeout 是单渠道后台目录刷新的放弃等待预算，非正数时取
	// backgroundRefreshTimeout（60s）。
	BackgroundRefreshTimeout time.Duration
	// ChoiceCacheTTL 是候选序缓存时长，非正数时取 defaultChoiceCacheTTL（60s）。
	ChoiceCacheTTL time.Duration
	// ExpiryCacheTTL 是渠道级临期折算缓存时长，非正数时取 defaultExpiryCacheTTL（60s）。
	ExpiryCacheTTL time.Duration
	// ExpiryProbeBudget 是单渠道临期探测总预算；nil 或非法值（负数）回落默认 8000ms，
	// 指向 0 表示不封顶（对照 JetHub normalizeExpiryProbeBudget）。
	ExpiryProbeBudget *time.Duration
	// TraceLimit 是保留的路由追踪条数，非正数时取 defaultTraceLimit。
	TraceLimit int
	// Now 可注入时钟，缺省 time.Now。
	Now func() time.Time
	// OnTrace 在每次路由结束后收到完整追踪；回调不得阻塞推理，异常由引擎吞掉。
	OnTrace func(RouteTrace)
	// OnCatalogLanded 在渠道目录落地且内容确有变化时收到该渠道 ID（首次读取成功、
	// 同步刷新成功或后台刷新落地均算落地）。回调在调用线程上同步执行 ⇒ 必须立即返回，
	// 不得阻塞、也不得反向调用引擎；异常由引擎吞掉。
	OnCatalogLanded func(provider string)
}

// Candidate 是某个逻辑模型下的一个供应候选：某家渠道的某个真实模型。
type Candidate struct {
	// Provider 是渠道标识。
	Provider string `json:"provider"`
	// ProviderName 是渠道展示名。
	ProviderName string `json:"providerName"`
	// RealID 是该渠道下的真实模型 ID，转发时用它而不是逻辑模型名。
	RealID string `json:"realId"`
	// RealName 是该渠道目录里的展示名，原样保留供界面核查归并是否正确。
	RealName string `json:"realName"`
	// Via 是归并来源：id、name、patch 或 user。
	Via string `json:"via"`
	// Price 是从展示名解析出的计费倍率；PriceKnown 为 false 时该值无意义。
	Price float64 `json:"price"`
	// PriceKnown 表示展示名里带倍率标注。
	PriceKnown bool `json:"priceKnown"`
	// Free 表示该渠道把此模型标为免费。
	Free bool `json:"free"`
	// State 取 StateAllowed、StateRejected 或 StateDefaultRejected。
	State string `json:"state"`
	// Available 表示该候选所属渠道此刻有可用账号且目录读取成功。
	Available bool `json:"available"`
	// UnavailableReason 是不可用原因的中文提示，可用时为空串。
	UnavailableReason string `json:"unavailableReason,omitempty"`
	// ManualRank 是用户在自定义顺序表里给该候选排的位次，-1 表示未排过。
	ManualRank int `json:"manualRank"`
	// ExpiryWired 表示该候选所属渠道是否已接入临期折算。
	ExpiryWired bool `json:"expiryWired"`

	contextWindow int
	// expiryAt 是选路排序用的内部键，不下发：ExpiryUnusable(-1) 不可用、ExpiryNever(MaxInt64) 长期、其余为到期毫秒。
	expiryAt int64
	efforts  []string
	textOnly bool
}

// LogicalModel 是对外暴露的一个逻辑模型及其候选渠道列表。
type LogicalModel struct {
	// ID 是规范键，即对外的模型 ID。
	ID string `json:"id"`
	// Name 是展示名。
	Name string `json:"name"`
	// Blocker 是模型级阻塞状态：none / all_rejected / all_default_rejected / mixed。
	Blocker string `json:"blocker"`
	// Candidates 是候选渠道列表，已按当前排序模式排好序。
	Candidates []Candidate `json:"candidates"`
}

// ProviderCatalog 是单家渠道的目录读取结果。
type ProviderCatalog struct {
	Provider    string `json:"provider"`
	DisplayName string `json:"displayName"`
	// Enabled 是渠道启停状态。
	Enabled bool `json:"enabled"`
	// Available 表示目录读取成功且有可用账号。
	Available bool `json:"available"`
	// Error 是不可用原因，可用时为空串。
	Error string `json:"error,omitempty"`
	// Models 是该渠道的模型目录。
	Models []core.ModelInfo `json:"models"`

	expiry         map[string]int64
	providerExpiry int64
	fetchedAt      time.Time
}

// choiceCacheEntry 是一个（逻辑模型 + 路由状态指纹）的候选序缓存项。
// at 是该候选序的产出时刻，ttl 过期即视为未命中。
type choiceCacheEntry struct {
	at     time.Time
	models []LogicalModel
}

// backgroundRefresh 记录单家渠道在飞的后台目录刷新。
//
// ticket 存在的唯一理由是解决竞态：被放弃的那一轮日后仍可能真的落地，而那时「在飞」的
// 可能是更新的一轮。若被放弃的那一轮结束时无条件清标记，就会把新那一轮的单飞闸门提前打开
// ⇒ 又一次扇出（对照 JetHub aggregate-adapter.ts:504-512 的 catalogRefreshTicket）。
type backgroundRefresh struct {
	ticket uint64
}

// choiceCache 按逻辑模型缓存候选序（对照 JetHub aggregate-adapter.ts:513-529、2400-2416）。
//
// 为什么需要它：Stream 每次请求都走 ListModels → Snapshot，要读全量账号、逐渠道算临期时刻
// 并重建整份逻辑模型表；缓存命中后这条路径整体免掉，只留 FilterModels 的过滤腿（见 filterCatalog）。
//
// 缓存键含路由状态指纹（见 routingFingerprint）：面板改门控/顺序表后，即使调用方忘记清缓存，
// 本缓存也不会命中旧条目。依赖调用方记得清的约定在本项目已多次静默失效。
//
// 空候选不写入缓存（对照 JetHub aggregate-adapter.ts:2595-2598）：「所有渠道都不可用」是瞬时
// 状态（额度刚用尽、账号正在限流），固化 60 秒会让用户恢复后仍报「没有任何可用候选」。
type choiceCache struct {
	mu      sync.Mutex
	entries map[string]choiceCacheEntry
}

func newChoiceCache() *choiceCache {
	return &choiceCache{entries: make(map[string]choiceCacheEntry)}
}

// get 返回未过期的候选序副本；命中时不再重算整份目录推导。
func (c *choiceCache) get(key string, now time.Time, ttl time.Duration) ([]LogicalModel, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[key]
	if !ok || now.Sub(entry.at) >= ttl {
		return nil, false
	}
	return cloneLogicalModels(entry.models), true
}

// set 写入候选序；没有任何可路由候选时不缓存，避免把一次瞬时的「全部不可用」固化 60 秒。
// 判据用 hasRoutableCandidate 而不是「模型表是否为空」：目录构建恒产出 auto 这一条。
func (c *choiceCache) set(key string, models []LogicalModel, now time.Time) {
	if !hasRoutableCandidate(models) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = choiceCacheEntry{at: now, models: cloneLogicalModels(models)}
}

// clear 清空候选序缓存；目录落地、账号登录/删除与门控表变更后调用。
func (c *choiceCache) clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

// cloneLogicalModels 复制候选序，使缓存项与调用方持有的切片互不影响：
// FilterModels 与 arrangeTasks 都会按请求改写 Models/Candidates。
func cloneLogicalModels(models []LogicalModel) []LogicalModel {
	out := make([]LogicalModel, len(models))
	for i, m := range models {
		out[i] = m
		out[i].Candidates = slices.Clone(m.Candidates)
	}
	return out
}

// Snapshot 是一次目录汇总的结果：逻辑模型清单与各渠道原始目录。
type Snapshot struct {
	Models    []LogicalModel    `json:"models"`
	Providers []ProviderCatalog `json:"providers"`
}

// TraceEntry 记录一次候选尝试的结果，供诊断「谁被尝试、为什么失败」。
type TraceEntry struct {
	// Attempt 是尝试序号，从 1 开始。
	Attempt int `json:"attempt"`
	// Provider 与 Model 是本次尝试的渠道与真实模型 ID。
	Provider string `json:"provider"`
	Model    string `json:"model"`
	// AccountID 是选中的账号；选号失败时为空串。
	AccountID string `json:"accountId,omitempty"`
	// At 是尝试开始时间，Unix 毫秒。
	At int64 `json:"at"`
	// DurationMs 是本次尝试耗时。
	DurationMs int64 `json:"durationMs"`
	// Err 是失败原因，成功时为空串。
	Err string `json:"error,omitempty"`
	// Recoverable 表示该失败是否可顺延到下一个候选。
	Recoverable bool `json:"recoverable"`
}

// RouteTrace 是一次路由的完整追踪。
type RouteTrace struct {
	// Requested 是请求里写的模型名。
	Requested string `json:"requested"`
	// LogicalModel 是解析出的逻辑模型键；直连渠道时为空串。
	LogicalModel string `json:"logicalModel,omitempty"`
	// Provider、Model、AccountID 是最终成功的候选；全部失败时为空串。
	Provider  string `json:"provider,omitempty"`
	Model     string `json:"model,omitempty"`
	AccountID string `json:"accountId,omitempty"`
	// Entries 是按尝试顺序记录的每一跳。
	Entries []TraceEntry `json:"entries"`
	// StartedAt 是路由开始时间，Unix 毫秒。
	StartedAt int64 `json:"startedAt"`
	// DurationMs 是路由总耗时。
	DurationMs int64 `json:"durationMs"`
	// Err 是路由最终失败原因，成功时为空串。
	Err string `json:"error,omitempty"`
}

// Route 是一次成功路由的落点信息。
type Route struct {
	// Requested 是请求里写的模型名。
	Requested string
	// LogicalModel 是逻辑模型键；直连渠道时为空串。
	LogicalModel string
	// Provider、Model、AccountID 是实际服务本笔请求的渠道、真实模型与账号。
	Provider  string
	Model     string
	AccountID string
	// ContextWindow 来自**实际命中候选**的真实模型目录，未上报时为零。
	//
	// 它与 LogicalModel.ContextWindow 的**声明口径刻意不同**，不得各行其是：
	// 声明口径取候选集最大值（此时还不知道会命中谁，供压缩阈值与界面用），
	// 命中口径取这一个候选自己的窗口（此时已经知道）。命中值可能小于声明值 ⇒
	// 更保守、压缩会更早触发，不会把超长上下文发给小窗口上游，故保留这一差异。
	// 声明侧偏大导致的风险由本路由的失败切换兜住（上游报超长 → 换下一个候选重试）。
	ContextWindow int
	// Trace 是本次路由的完整追踪。
	Trace RouteTrace
	// 首项是当前来源，后续项保留本次任务分流后的顺序。
	candidates []Candidate
}

// ExpiryProbeCandidate 是单个候选的实时临期探测结果。
type ExpiryProbeCandidate struct {
	Provider   string  `json:"provider"`
	RealID     string  `json:"realId"`
	Price      float64 `json:"price"`
	PriceKnown bool    `json:"priceKnown"`
	Free       bool    `json:"free"`
	State      string  `json:"state"`
	// ExpiryAt 是实际到期时刻：-1 不可用、MaxInt64 长期无到期、0 未知、其余为 Unix 毫秒。
	ExpiryAt int64 `json:"expiryAt"`
	// Status 取 unusable、expiring、never 或 unknown。
	Status string `json:"status"`
	// Error 是探测失败的友好提示，成功时为空串。
	Error string `json:"error,omitempty"`
}

// ExpiryProbeResult 是按逻辑模型汇总的实时临期探测结果。
type ExpiryProbeResult struct {
	Model      string                 `json:"model"`
	Candidates []ExpiryProbeCandidate `json:"candidates"`
}

// expiryStatusOf 把探测到的到期时刻映射为状态取值。
func expiryStatusOf(expiryAt int64) string {
	switch {
	case expiryAt == ExpiryUnusable:
		return ExpiryStatusUnusable
	case expiryAt == ExpiryNever:
		return ExpiryStatusNever
	case expiryAt <= 0:
		return ExpiryStatusUnknown
	default:
		return ExpiryStatusExpiring
	}
}

func eligibleAccount(acc store.ProviderAccount) bool {
	if !acc.Enabled {
		return false
	}
	switch acc.Status {
	case core.AccountStatusLocked, core.AccountStatusDisabled, core.AccountStatusReauthRequired, core.AccountStatusInvalid:
		return false
	}
	return true
}

// normalizeExpiryProbeBudget 归一化单渠道临期探测总预算（对照 JetHub aggregate-expiry.ts:624-629）：
//   - nil 或负数一律回落默认 8000ms，绝不静默劣化（如负数导致 deadline 在过去、0 次探测）；
//   - 0 保留「不封顶」语义；
//   - 超过 int32 毫秒上界时截断到上界，防止定时器溢出。
func normalizeExpiryProbeBudget(raw *time.Duration) time.Duration {
	if raw == nil || *raw < 0 {
		return defaultExpiryProbeBudget
	}
	if *raw == 0 {
		return 0
	}
	if *raw > maxExpiryProbeBudget {
		return maxExpiryProbeBudget
	}
	return *raw
}

// expiryProbeSlice 算出当前账号可等待的预算切片（对照 JetHub aggregate-expiry.ts:661-669）：
// 口径为 min(remaining, max(expiryProbeMinSlice, remaining/remainingAccounts))：
//   - 均分让每个账号都有机会，且快账号省下的预算自动滚给后续账号，避免首号慢死把后续账号永久饿死；
//   - 下限 1500ms 避免账号多时均分过小（如 8s÷31=258ms）把正常渠道全截断成 UNUSABLE；
//   - min(remaining, ...) 构成总时长硬上界，下限不得透支总预算（JetHub 实测漏此项时 31 号全挂跑了 46.8s）。
//
// budget == 0 表示不封顶，返回 0。
func expiryProbeSlice(budget, remaining time.Duration, remainingAccounts int) time.Duration {
	if budget == 0 || remaining <= 0 {
		return 0
	}
	if remainingAccounts < 1 {
		remainingAccounts = 1
	}
	share := remaining / time.Duration(remainingAccounts)
	slice := max(expiryProbeMinSlice, share)
	return min(remaining, slice)
}

type expiryCacheEntry struct {
	at    time.Time
	value int64
}

// expiryCache 管理渠道级临期折算缓存与代际失效（对照 JetHub aggregate-expiry.ts:671-735、1085-1102）：
//   - 缓存键按渠道（临期额度是账号级、与具体模型无关）；
//   - ExpiryUnusable 同样入缓存（无账号或查不到在 60s 内无需反复白跑），但中止绝不写缓存；
//   - clear() 清空缓存并递增 generation：防止 clear() 之前已启动的在途探测在 clear() 之后写回陈旧值
//     （JetHub 对抗审计实测：刚登录清缓存却被在途探测写回 -1，导致新账号最长 60s 对路由不可见）。
type expiryCache struct {
	mu         sync.Mutex
	entries    map[string]expiryCacheEntry
	generation uint64
}

func newExpiryCache() *expiryCache {
	return &expiryCache{entries: make(map[string]expiryCacheEntry)}
}

func (c *expiryCache) get(provider string, now time.Time, ttl time.Duration) (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[provider]
	if !ok || now.Sub(entry.at) >= ttl {
		return 0, false
	}
	return entry.value, true
}

func (c *expiryCache) gen() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.generation
}

func (c *expiryCache) set(provider string, value int64, startedGen uint64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// 代际不符说明本次探测跨越了 clear()，丢弃结果不写缓存，避免陈旧值活过整个 TTL。
	if startedGen != c.generation {
		return
	}
	c.entries[provider] = expiryCacheEntry{at: now, value: value}
}

// clear 清空渠道级临期折算缓存并递增代际。
func (c *expiryCache) clear() {
	c.mu.Lock()
	clear(c.entries)
	c.generation++
	c.mu.Unlock()
}

// modelExpiry 折算指定渠道整体的最早临期时刻，不按单模型过滤限流。
// 对照 JetHub aggregate-expiry.ts:735、786-815、855-879、1071-1079：
//  1. 未接入临期折算的渠道在遍历账号前直接短路返回 ExpiryUnusable，不做任何账号遍历；
//  2. 刻意不按模型过滤限流（不调用 core.IsModelRateLimited）：JetHub 实测按首模型过滤会导致死锁
//     （首模型被标限流 → 账号被筛空 → 折算返回 UNUSABLE → 整渠道在聚合中永久消失）；
//     折算问的是渠道整体最早何时作废，与具体模型无关，单模型限流由选号阶段复核；
//  3. 必须用 anyConverted 守卫记录是否有任一账号折算成功（JetHub 独立审计实测证伪的缺陷）：
//     若只看 earliest 初值 ExpiryNever，全部账号查不到额度时会谎报「长期有效」混入排序；
//     一个都没成必须返回 ExpiryUnusable，恪守「宁可少一个候选，不可把未知当可用」铁律。
func modelExpiry(accounts []store.ProviderAccount, provider string, now int64) int64 {
	if !IsExpiryWiredProvider(provider) {
		return ExpiryUnusable
	}
	if isFallbackProvider(provider) {
		return ExpiryNever
	}
	earliest := ExpiryNever
	anyConverted := false
	for _, acc := range accounts {
		if acc.Provider != provider || !eligibleAccount(acc) {
			continue
		}
		at := expiryFromQuota(core.ParseQuotaInfo(acc.QuotaJSON), now)
		if at == ExpiryUnusable {
			continue
		}
		anyConverted = true
		if at < earliest {
			earliest = at
		}
	}
	if !anyConverted {
		return ExpiryUnusable
	}
	return earliest
}

// probeAccountWithSlice 在给定单账号预算切片内执行额度探测（对照 JetHub aggregate-expiry.ts:914-955 withinBudget）：
//   - slice <= 0（不封顶）时直接沿用调用方 ctx 执行；
//   - slice > 0 时按「结果 / 切片定时器 / ctx.Done()」三路竞争：超时仅停止等待而不强行掐断在途请求，
//     返回 errExpirySliceTimeout 由上层跳过本账号继续下一号；调用方中止则原样返回 ctx.Err()。
func (e *Engine) probeAccountWithSlice(ctx context.Context, prov core.Provider, accountID string, slice time.Duration) (*core.QuotaInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if slice <= 0 {
		quota, err := e.pool.ProbeAccount(ctx, prov, accountID)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return quota, err
	}
	type probeOut struct {
		quota *core.QuotaInfo
		err   error
	}
	ch := make(chan probeOut, 1)
	go func() {
		q, err := e.pool.ProbeAccount(ctx, prov, accountID)
		ch <- probeOut{quota: q, err: err}
	}()
	timer := time.NewTimer(slice)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errExpirySliceTimeout
	case out := <-ch:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return out.quota, out.err
	}
}

// probeProviderExpiry 执行单渠道的带缓存与带预算临期探测（对照 JetHub aggregate-expiry.ts:698-1084）：
//   - 缓存命中前、未接入短路前均先查 ctx.Err()，中止原样逃逸且绝不写缓存；
//   - 未接入渠道在取号前直接短路返回 ExpiryUnusable；
//   - 预算按剩余账号均分且保底 1500ms、受总预算硬封顶；被预算截断时若已有成功账号则返回已观测最小值，
//     与「一个都没成 ⇒ ExpiryUnusable」严格区分，不得合并；
//   - 最终结果（含 ExpiryUnusable）按渠道写入 60s 缓存，跨越 clear() 的在途结果自动丢弃。
func (e *Engine) probeProviderExpiry(ctx context.Context, provider string, accounts []store.ProviderAccount) (int64, string, error) {
	if err := ctx.Err(); err != nil {
		return ExpiryUnusable, "", err
	}
	if cached, ok := e.expiryCache.get(provider, e.now(), e.expiryCacheTTL); ok {
		return cached, "", nil
	}
	if err := ctx.Err(); err != nil {
		return ExpiryUnusable, "", err
	}
	if !IsExpiryWiredProvider(provider) {
		return ExpiryUnusable, "", nil
	}
	if isFallbackProvider(provider) {
		prov, ok := e.registry.Get(provider)
		if !ok {
			return ExpiryUnusable, "", nil
		}
		cat := e.providerCatalog(ctx, prov, false)
		if err := ctx.Err(); err != nil {
			return ExpiryUnusable, "", err
		}
		if !cat.Available || len(cat.Models) == 0 {
			return ExpiryUnusable, "", nil
		}
		return ExpiryNever, "", nil
	}

	startedGen := e.expiryCache.gen()
	eligible := make([]store.ProviderAccount, 0, len(accounts))
	for _, acc := range accounts {
		if acc.Provider == provider && eligibleAccount(acc) {
			eligible = append(eligible, acc)
		}
	}
	if len(eligible) == 0 {
		e.expiryCache.set(provider, ExpiryUnusable, startedGen, e.now())
		return ExpiryUnusable, "", nil
	}
	prov, ok := e.registry.Get(provider)
	if !ok {
		e.expiryCache.set(provider, ExpiryUnusable, startedGen, e.now())
		return ExpiryUnusable, "", nil
	}

	budget := e.expiryProbeBudget
	var deadline time.Time
	if budget > 0 {
		deadline = e.now().Add(budget)
	}
	earliest := ExpiryNever
	anyConverted := false
	var lastHint string
	for idx, acc := range eligible {
		if err := ctx.Err(); err != nil {
			return ExpiryUnusable, "", err
		}
		remainingAccounts := len(eligible) - idx
		var slice time.Duration
		if budget > 0 {
			remaining := deadline.Sub(e.now())
			if remaining <= 0 {
				break
			}
			slice = expiryProbeSlice(budget, remaining, remainingAccounts)
			if slice <= 0 {
				break
			}
		}
		quota, probeErr := e.probeAccountWithSlice(ctx, prov, acc.ID, slice)
		if err := ctx.Err(); err != nil {
			return ExpiryUnusable, "", err
		}
		if probeErr != nil {
			if errors.Is(probeErr, errExpirySliceTimeout) {
				// 单账号吃满预算切片：跳过继续下一号，不把预算截断误报为中止或渠道不可用。
				continue
			}
			lastHint = core.FriendlyHintOf(probeErr)
			continue
		}
		at := expiryFromQuota(quota, e.now().UnixMilli())
		if at == ExpiryUnusable {
			continue
		}
		// 走到这里说明该账号折算成功（真实到期时刻或 ExpiryNever），
		// 即使后续账号被预算截断，也返回已观测到的最小值（部分观测），不与「全未成 ⇒ ExpiryUnusable」合并。
		anyConverted = true
		if at < earliest {
			earliest = at
		}
	}
	if err := ctx.Err(); err != nil {
		return ExpiryUnusable, "", err
	}
	if !anyConverted {
		e.expiryCache.set(provider, ExpiryUnusable, startedGen, e.now())
		return ExpiryUnusable, lastHint, nil
	}
	e.expiryCache.set(provider, earliest, startedGen, e.now())
	return earliest, "", nil
}

// ProbeExpiry 用 auto 并集或目标逻辑模型探测各候选渠道的实时临期额度，按渠道并发、
// 渠道内按预算切片串行探测，并复用 60s 渠道级缓存。
// 对照 JetHub aggregate-expiry.ts:639-735、989-1032：
//   - 未接入临期折算的渠道在入口直接短路返回 ExpiryUnusable，不做账号遍历与探测（即使已被显式放开）；
//   - 调用方中止（ctx.Err()）在 goroutine 内早退并在 wg.Wait() 后立即原样返回，
//     绝不折算成 ExpiryUnusable 或只表现为候选错误文案。
func (e *Engine) ProbeExpiry(ctx context.Context, canonicalKey string) (ExpiryProbeResult, error) {
	if err := ctx.Err(); err != nil {
		return ExpiryProbeResult{}, err
	}
	key := ResolveModelName(strings.TrimSpace(canonicalKey))
	if key == "" {
		return ExpiryProbeResult{}, fmt.Errorf("%w: 模型名不能为空", ErrModelNotFound)
	}
	models, err := e.ListModels(ctx)
	if err != nil {
		return ExpiryProbeResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExpiryProbeResult{}, err
	}
	var target *LogicalModel
	for i := range models {
		if models[i].ID == key {
			target = &models[i]
			break
		}
	}
	if target == nil {
		return ExpiryProbeResult{}, fmt.Errorf("%w: %s", ErrModelNotFound, key)
	}

	candidates := target.Candidates
	if IsAutoModel(key) {
		seen := make(map[string]struct{}, 16)
		union := make([]Candidate, 0, 16)
		for _, m := range models {
			if IsAutoModel(m.ID) {
				continue
			}
			for _, c := range m.Candidates {
				if c.State != StateAllowed || !c.Available {
					continue
				}
				ck := candidateKey(c.Provider, c.RealID)
				if _, dup := seen[ck]; dup {
					continue
				}
				seen[ck] = struct{}{}
				union = append(union, c)
			}
		}
		candidates = union
	}

	accounts, err := e.pool.ListAccounts(ctx, "")
	if err != nil {
		return ExpiryProbeResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ExpiryProbeResult{}, err
	}

	// 只为允许且已接入临期折算（含兜底）的渠道发起探测；未接入渠道直接短路，即便已被显式放开。
	wanted := make([]string, 0, len(candidates))
	seenProvider := make(map[string]struct{}, len(candidates))
	for _, cand := range candidates {
		if cand.State != StateAllowed || !IsExpiryWiredProvider(cand.Provider) {
			continue
		}
		if _, dup := seenProvider[cand.Provider]; dup {
			continue
		}
		seenProvider[cand.Provider] = struct{}{}
		wanted = append(wanted, cand.Provider)
	}

	type providerProbeResult struct {
		expiry int64
		hint   string
		err    error
	}
	results := make(map[string]providerProbeResult, len(wanted))
	var resMu sync.Mutex
	var wg sync.WaitGroup
	for _, id := range wanted {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := ctx.Err(); err != nil {
				resMu.Lock()
				results[id] = providerProbeResult{expiry: ExpiryUnusable, err: err}
				resMu.Unlock()
				return
			}
			exp, hint, probeErr := e.probeProviderExpiry(ctx, id, accounts)
			resMu.Lock()
			results[id] = providerProbeResult{expiry: exp, hint: hint, err: probeErr}
			resMu.Unlock()
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return ExpiryProbeResult{}, err
	}
	for _, id := range wanted {
		if r := results[id]; r.err != nil {
			return ExpiryProbeResult{}, r.err
		}
	}
	// 临期折算的可观测事件（对照 JetHub aggregate-adapter.ts:2522、2525）：
	// 每渠道一条（与渠道级缓存、渠道级探测预算同粒度），失败原因先脱敏再落盘，
	// 折算结果按 traceExpiry 的哨兵语义写出。
	for _, id := range wanted {
		r := results[id]
		if r.hint != "" {
			traceEvent("probe-error", map[string]any{"model": key, "provider": id, "error": redact(r.hint)})
		}
		traceEvent("probe", map[string]any{"model": key, "provider": id, "expiry": traceExpiry(r.expiry)})
	}

	out := ExpiryProbeResult{Model: key, Candidates: make([]ExpiryProbeCandidate, 0, len(candidates))}
	for _, cand := range candidates {
		if err := ctx.Err(); err != nil {
			return ExpiryProbeResult{}, err
		}
		item := ExpiryProbeCandidate{
			Provider:   cand.Provider,
			RealID:     cand.RealID,
			Price:      cand.Price,
			PriceKnown: cand.PriceKnown,
			Free:       cand.Free,
			State:      cand.State,
			ExpiryAt:   ExpiryUnusable,
			Status:     ExpiryStatusUnusable,
		}
		if cand.State != StateAllowed || !IsExpiryWiredProvider(cand.Provider) {
			out.Candidates = append(out.Candidates, item)
			continue
		}
		r := results[cand.Provider]
		item.ExpiryAt = r.expiry
		item.Status = expiryStatusOf(item.ExpiryAt)
		item.Error = r.hint
		out.Candidates = append(out.Candidates, item)
	}

	// 可用候选按与 sortCandidates 相同的口径稳定排序，不可用候选不参与排序、留在末尾供展示。
	usable := make([]ExpiryProbeCandidate, 0, len(out.Candidates))
	unusable := make([]ExpiryProbeCandidate, 0)
	for _, item := range out.Candidates {
		if item.ExpiryAt == ExpiryUnusable {
			unusable = append(unusable, item)
			continue
		}
		usable = append(usable, item)
	}
	sort.SliceStable(usable, func(i, j int) bool {
		a, b := usable[i], usable[j]
		fallbackA, fallbackB := isFallbackProvider(a.Provider), isFallbackProvider(b.Provider)
		if fallbackA != fallbackB {
			return !fallbackA
		}
		if a.ExpiryAt != b.ExpiryAt {
			return sortableExpiry(a.ExpiryAt) < sortableExpiry(b.ExpiryAt)
		}
		priceA := sortableCandidatePrice(a.Price, a.PriceKnown)
		priceB := sortableCandidatePrice(b.Price, b.PriceKnown)
		if priceA != priceB {
			return priceA < priceB
		}
		return false
	})
	out.Candidates = append(usable, unusable...)
	return out, nil
}

// RouteError 表示聚合路由在尝试全部候选后仍失败。
type RouteError struct {
	// Model 是请求的模型名。
	Model string
	// Attempts 是逐个候选的失败记录。
	Attempts []TraceEntry
	// Last 是最后一个候选的错误。
	Last error
}

func (e *RouteError) Error() string {
	if e == nil {
		return "<nil>"
	}
	parts := make([]string, 0, len(e.Attempts))
	for _, a := range e.Attempts {
		parts = append(parts, fmt.Sprintf("%s/%s: %s", a.Provider, a.Model, a.Err))
	}
	return fmt.Sprintf("聚合路由 %s 失败（%d 个候选）：%s", e.Model, len(e.Attempts), strings.Join(parts, "；"))
}

// Unwrap 暴露最后一个候选的错误，便于 errors.Is 判定错误类别。
func (e *RouteError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Last
}

// settingsTables 是 aggregate_settings 四张表解析后的内存形态。
type settingsTables struct {
	orderMode  string
	merges     map[string]map[string]string
	allowed    map[string]map[string]map[string]bool
	rejections map[string]map[string]map[string]bool
	order      map[string][]string
}

// Engine 是聚合通道引擎。
type Engine struct {
	registry          *core.Registry
	pool              *core.Pool
	repo              store.ProviderRepo
	catalogTTL        time.Duration
	expiryCacheTTL    time.Duration
	expiryProbeBudget time.Duration
	traceLimit        int
	now               func() time.Time
	onTrace           func(RouteTrace)
	// onCatalogLanded 在渠道目录落地且内容确有变化时收到该渠道 ID，
	// 供上层广播「模型目录已变化」（对照 JetHub catalog-broadcast.ts）。
	onCatalogLanded func(provider string)

	owners      taskOwners
	expiryCache *expiryCache
	mu          sync.Mutex
	catalogs    map[string]ProviderCatalog
	windowCache map[string]windowCacheEntry
	traces      []RouteTrace

	backgroundRefreshTimeout time.Duration
	choiceCacheTTL           time.Duration
	choices                  *choiceCache
	// refreshing 记录各家渠道在飞的后台目录刷新（按渠道单飞），受 mu 保护。
	refreshing map[string]backgroundRefresh
	// refreshTicket 是后台刷新门票，每次起轮自增，受 mu 保护。
	refreshTicket uint64
}

// New 创建聚合引擎；Registry、Pool 与 Repo 缺一不可。
func New(opts Options) (*Engine, error) {
	if opts.Registry == nil {
		return nil, errors.New("聚合引擎需要渠道注册中心")
	}
	if opts.Pool == nil {
		return nil, errors.New("聚合引擎需要账号池")
	}
	if opts.Repo == nil {
		return nil, errors.New("聚合引擎需要渠道仓储")
	}
	ttl := opts.CatalogTTL
	if ttl <= 0 {
		ttl = defaultCatalogTTL
	}
	expiryTTL := opts.ExpiryCacheTTL
	if expiryTTL <= 0 {
		expiryTTL = defaultExpiryCacheTTL
	}
	expiryBudget := normalizeExpiryProbeBudget(opts.ExpiryProbeBudget)
	limit := opts.TraceLimit
	if limit <= 0 {
		limit = defaultTraceLimit
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	bgTimeout := opts.BackgroundRefreshTimeout
	if bgTimeout <= 0 {
		bgTimeout = backgroundRefreshTimeout
	}
	choiceTTL := opts.ChoiceCacheTTL
	if choiceTTL <= 0 {
		choiceTTL = defaultChoiceCacheTTL
	}
	return &Engine{
		registry:                 opts.Registry,
		pool:                     opts.Pool,
		repo:                     opts.Repo,
		catalogTTL:               ttl,
		expiryCacheTTL:           expiryTTL,
		expiryProbeBudget:        expiryBudget,
		traceLimit:               limit,
		now:                      nowFn,
		onTrace:                  opts.OnTrace,
		onCatalogLanded:          opts.OnCatalogLanded,
		expiryCache:              newExpiryCache(),
		catalogs:                 make(map[string]ProviderCatalog),
		windowCache:              make(map[string]windowCacheEntry),
		backgroundRefreshTimeout: bgTimeout,
		choiceCacheTTL:           choiceTTL,
		choices:                  newChoiceCache(),
		refreshing:               make(map[string]backgroundRefresh),
	}, nil
}

// GetSettings 读取聚合路由配置；尚无配置行时返回仓储内置默认值。
func (e *Engine) GetSettings(ctx context.Context) (store.AggregateSettings, error) {
	return e.repo.Aggregate(ctx)
}

// UpdateSettings 归一化并覆盖写入聚合路由配置，返回落库后的配置。
// 排序模式接受 custom 与 manual 两种写法，落库统一为 store.AggregateOrderManual；
// 四张表按约定形状清洗后回写，非法条目直接丢弃，避免脏键进入选路判据。
func (e *Engine) UpdateSettings(ctx context.Context, next store.AggregateSettings) (store.AggregateSettings, error) {
	tables := parseSettings(next)
	next.OrderMode = normalizeOrderMode(tables.orderMode)
	merges, err := json.Marshal(tables.merges)
	if err != nil {
		return store.AggregateSettings{}, fmt.Errorf("编码 merges: %w", err)
	}
	allowed, err := json.Marshal(tables.allowed)
	if err != nil {
		return store.AggregateSettings{}, fmt.Errorf("编码 allowed: %w", err)
	}
	rejections, err := json.Marshal(tables.rejections)
	if err != nil {
		return store.AggregateSettings{}, fmt.Errorf("编码 rejections: %w", err)
	}
	order, err := json.Marshal(tables.order)
	if err != nil {
		return store.AggregateSettings{}, fmt.Errorf("编码 order: %w", err)
	}
	next.Merges = merges
	next.Allowed = allowed
	next.Rejections = rejections
	next.Order = order

	saved, err := e.repo.SaveAggregate(ctx, next)
	if err != nil {
		return store.AggregateSettings{}, err
	}
	// 缓存只包含原始渠道目录，每次读取均按最新四张表归并，无需重新联网。
	return saved, nil
}

// InvalidateCatalogs 清空渠道目录缓存、窗口缓存、候选序缓存与临期折算缓存；
// 账号登录/删除或启停渠道后调用。清得过宽但成本可控：这些缓存全在内存里，重建只依赖目录。
func (e *Engine) InvalidateCatalogs() {
	e.mu.Lock()
	clear(e.catalogs)
	e.clearWindowCacheLocked()
	e.mu.Unlock()
	e.choices.clear()
	e.expiryCache.clear()
}

// clearWindowCacheLocked 清空窗口判决缓存（目录落地时与目录缓存同生命周期）。
// 对照 JetHub aggregate-adapter.ts:1283-1286：目录变了 ⇒ 窗口缓存必须一起失效。
// 窗口判决记的是「当时那批候选的最大值」，留着旧值会让逻辑模型继续按过期候选集声明窗口，
// 而这份声明同时是会话压缩阈值的依据，漏清的代价是窗口与阈值长期错误。
// 调用方须持有 e.mu。
func (e *Engine) clearWindowCacheLocked() {
	clear(e.windowCache)
}

// ClearExpiryCache 清空渠道级临期折算缓存并递增代际，使跨越 clear 的在途探测写回自动作废。
// 账号登录、删除、限流解禁或面板强制刷新临期排序时调用。
func (e *Engine) ClearExpiryCache() {
	e.expiryCache.clear()
}

// ClearChoiceCache 清空候选序缓存与窗口判决缓存。
//
// 门控/顺序表变更的正确性不依赖它（routingFingerprint 已把四张表算进缓存键），
// 这里保留显式入口供目录落地广播（S10）与强制刷新（S08）在确知目录变化时立即释放内存。
func (e *Engine) ClearChoiceCache() {
	e.mu.Lock()
	e.clearWindowCacheLocked()
	e.mu.Unlock()
	e.choices.clear()
}

// RecentTraces 返回最近若干次路由追踪的副本，最新在前。
func (e *Engine) RecentTraces() []RouteTrace {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]RouteTrace, len(e.traces))
	copy(out, e.traces)
	return out
}

// ListModels 返回统一逻辑模型清单及每个模型下的候选渠道与可用状态。
func (e *Engine) ListModels(ctx context.Context) ([]LogicalModel, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return snap.Models, nil
}

// Snapshot 汇总全部已注册渠道的目录并推导逻辑模型表；单个渠道读取失败只跳过该渠道，
// 不会让整份目录变空。
//
// 推导结果按「路由状态指纹 + 当前目录指纹」进候选序缓存（TTL 60 秒）：Stream 每次请求都会
// 走这里，缓存命中后不再读全量账号、不再逐渠道重算临期时刻、也不再重建整份逻辑模型表。
// 目录读取（providerCatalog）与其上的 FilterModels 过滤仍在命中路径上照常执行 —— 死模型与
// 禁用模型的改动不经过目录失效流程也能立刻生效。
func (e *Engine) Snapshot(ctx context.Context) (Snapshot, error) {
	settings, err := e.repo.Aggregate(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	tables := parseSettings(settings)

	providers := e.registry.List()
	catalogs := make([]ProviderCatalog, len(providers))
	var wg sync.WaitGroup
	for i, prov := range providers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			catalogs[i] = e.providerCatalog(ctx, prov, false)
		}()
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}

	now := e.now()
	cacheKey := routingFingerprint(tables) + choiceKeySeparator + catalogFingerprint(catalogs)
	if models, ok := e.choices.get(cacheKey, now, e.choiceCacheTTL); ok {
		return Snapshot{Models: models, Providers: catalogs}, nil
	}

	accounts, err := e.pool.ListAccounts(ctx, "")
	if err != nil {
		return Snapshot{}, err
	}
	nowMs := now.UnixMilli()
	for i := range catalogs {
		cat := &catalogs[i]
		providerExp := modelExpiry(accounts, cat.Provider, nowMs)
		cat.providerExpiry = providerExp
		cat.expiry = make(map[string]int64, len(cat.Models))
		for _, model := range cat.Models {
			cat.expiry[model.ID] = providerExp
		}
	}
	models := buildLogicalModels(catalogs, tables)
	// 空候选不入缓存（对照 JetHub aggregate-adapter.ts:2595-2598）：「所有渠道都不可用」通常是
	// 瞬时状态（额度刚用尽、账号正在限流），把它固化 60 秒会让用户恢复后仍报「没有任何可用候选」。
	// 判据是「有没有可路由候选」而不是「逻辑模型表是否为空」—— buildLogicalModels 恒会产出
	// auto 这一条，光看长度永远不为零。
	e.choices.set(cacheKey, models, now)
	return Snapshot{Models: models, Providers: catalogs}, nil
}

// hasRoutableCandidate 判断这份候选序里是否存在至少一个可路由候选；
// 空候选判定用它做门，见 Snapshot 里「空候选不入缓存」那一段。
func hasRoutableCandidate(models []LogicalModel) bool {
	for i := range models {
		for j := range models[i].Candidates {
			if models[i].Candidates[j].canRoute() {
				return true
			}
		}
	}
	return false
}

// providerCatalog 读取单家渠道的目录（带 TTL 缓存的 stale-while-revalidate）。
//
// 三条口径（对照 JetHub aggregate-adapter.ts:1788-1805）：
//   - 缓存新鲜 ⇒ 同步返回，仍按 FilterModels 过滤死模型与禁用模型（过滤不得被缓存绕过）；
//   - 缓存过期但已有旧目录 ⇒ **立即返回旧目录并起一次后台刷新，不 await**；
//   - 完全没有旧目录（首次）⇒ 同步读取。
//
// 为什么必须 SWR：本函数要向**每一家**渠道解析账号并调 ListModels，其中多家会发网络请求取
// 远端目录。旧实现在 TTL 过期后于调用线程同步逐渠道打上游，于是每个 TTL 周期的首个请求都要
// 等各渠道读取耗时之和 —— JetHub 实测该路径把模型选择器拖住 7 秒 / 70 秒（真实报障），正是
// 本函数改成 SWR 的唯一动机。
//
// 读取失败的结果不缓存，避免一次瞬时故障把渠道冻结在不可用状态上；失败刷新因此不会覆盖
// 旧目录，下一次调用会再试。
func (e *Engine) providerCatalog(ctx context.Context, prov core.Provider, force bool) ProviderCatalog {
	id := prov.ID()
	now := e.now()
	if !force {
		e.mu.Lock()
		cached, ok := e.catalogs[id]
		e.mu.Unlock()
		if ok {
			if now.Sub(cached.fetchedAt) >= e.catalogTTL {
				// 过期但有旧目录：返回旧值并起一次后台刷新，不 await（见方法头三条口径）。
				e.startBackgroundCatalogRefresh(prov)
			}
			return e.filterCatalog(ctx, id, cached)
		}
	}

	cat := ProviderCatalog{
		Provider:    id,
		DisplayName: e.registry.DisplayName(id),
		Enabled:     true,
		fetchedAt:   now,
	}
	enabled, err := e.pool.IsProviderEnabled(ctx, id)
	if err != nil {
		cat.Available = false
		cat.Error = core.FriendlyHintOf(err)
		return cat
	}
	cat.Enabled = enabled
	if !enabled {
		cat.Available = false
		cat.Error = fmt.Sprintf("渠道 %s 当前处于停用状态", cat.DisplayName)
		return cat
	}

	// 目录读取只要「一个能用的账号」去调 ListModels，不参与余额排序：
	// 跳过实时余额读数，避免每次目录读取与后台刷新都为每个候选账号打一次余额接口。
	resolved, err := e.pool.ResolveAccount(ctx, core.ResolveOptions{Provider: id, SkipLiveQuota: true})
	if err != nil {
		cat.Available = false
		cat.Error = core.FriendlyHintOf(err)
		return cat
	}
	defer resolved.Lease.Release()

	models, err := prov.ListModels(ctx, resolved.Account, resolved.Credential)
	if err != nil {
		cat.Available = false
		cat.Error = core.FriendlyHintOf(err)
		return cat
	}
	e.registry.SeedProviderModels(id, models)
	cat.Available = true
	cat.Models = models
	e.mu.Lock()
	// 目录落地即清窗口缓存与候选序缓存（含退化判决）：候选集会随登录/登出渠道、上游上下架
	// 而变，留着旧判决会让逻辑模型按上一批候选的最大值声明窗口（对照
	// JetHub aggregate-adapter.ts:1283-1286）。内容未变时不重复清。
	changed := e.applyCatalogLocked(id, cat)
	e.mu.Unlock()
	if changed {
		// 目录落地后必须广播（对照 JetHub aggregate-adapter.ts:1318-1328）：
		// 后台那一轮刷新是异步落地的，不在任何一次读目录的调用栈上，前端拿不到
		// 任何信号就不会重读目录，用户必须自己再开一次选择器才能看到新模型。
		// 只在目录真的变了时广播：TTL 过期触发的刷新大多读到同一份目录，
		// 每轮都广播会让前端反复重读（广播风暴）。
		e.notifyCatalogLanded(id)
	}
	return e.filterCatalog(ctx, id, cat)
}

// notifyCatalogLanded 通知上层「渠道目录已落地且内容有变化」。
//
// 回调异常一律吞掉、绝不外抛：目录已经写好，因通知失败而让调用方以为目录读取失败，
// 与 JetHub catalog-broadcast.ts 的「广播失败不能反噬已落盘的目录」是同一条约定
// （引擎不持有 logger，故这里只吞不记）。
func (e *Engine) notifyCatalogLanded(id string) {
	e.mu.Lock()
	cb := e.onCatalogLanded
	e.mu.Unlock()
	if cb == nil {
		return
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			// 上层回调的异常不得反噬目录读取。
			_ = recovered
		}
	}()
	cb(id)
}

// filterCatalog 对目录结果套用死模型与禁用模型过滤。
//
// 过滤必须在缓存命中路径上照常执行（不得被缓存绕过）：DeadModels 与 DisabledModels 是独立的
// 配置项，改动后不走目录失效流程也能立刻生效，故不并入候选序缓存的指纹。
// 过滤失败时把渠道标为不可用并记错误，与未命中路径口径一致。
func (e *Engine) filterCatalog(ctx context.Context, id string, cat ProviderCatalog) ProviderCatalog {
	filtered, err := e.pool.FilterModels(ctx, id, cat.Models)
	cat.Models = filtered
	if err != nil {
		cat.Available = false
		cat.Error = err.Error()
	}
	return cat
}

// startBackgroundCatalogRefresh 起一家渠道的后台目录刷新（按渠道单飞，不 await）。
//
// 单飞：同一渠道同时只允许一轮在跑，否则高频调用方会对同一个渠道并发扇出上游读取
// （对照 JetHub aggregate-adapter.ts:1774-1779）。用法同 JetHub：缓存不新鲜时调用方先拿旧目录，
// 由这里在后台把目录重新读回来。
//
// 放弃等待预算（对照 JetHub aggregate-adapter.ts:130-152、1831-1860）：单飞标记只在刷新真正
// 结束时才清，而上游会永不返回 ⇒ 若没有预算，标记永不清、此后所有读取都不再起后台刷新，
// 目录永久冻在旧帧且零报错。到点只放弃等待 —— 不取消那次读取（底层没有取消通道），
// 只释放单飞标记；被放弃那一轮若日后真的返回，仍会正常写入目录并清下游缓存。
//
// ticket 比对解决竞态：被放弃的那一轮结束时已不是「在飞那一轮」时绝不能清标记，
// 否则会把新那一轮的单飞闸门提前打开 ⇒ 又一次扇出。
func (e *Engine) startBackgroundCatalogRefresh(prov core.Provider) {
	id := prov.ID()
	e.mu.Lock()
	if _, busy := e.refreshing[id]; busy {
		e.mu.Unlock()
		return
	}
	e.refreshTicket++
	ticket := e.refreshTicket
	e.refreshing[id] = backgroundRefresh{ticket: ticket}
	budget := e.backgroundRefreshTimeout
	e.mu.Unlock()

	go func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			// 不继承调用方 ctx：调用方返回后其 ctx 会立刻取消，而这一轮仍要把目录读回来落地。
			e.providerCatalog(context.Background(), prov, true)
		}()
		timer := time.NewTimer(budget)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
			// 到点放弃等待：只释放单飞标记、保留旧目录，不取消那次读取（放弃等待 ≠ 取消）——
			// 被放弃的那一轮若日后真的返回，其结果仍会正常写入目录并清下游缓存，不丢结果。
		}
		e.mu.Lock()
		if cur, ok := e.refreshing[id]; ok && cur.ticket == ticket {
			delete(e.refreshing, id)
		}
		e.mu.Unlock()
	}()
}

// applyCatalogLocked 在目录落地时写入缓存，并在**目录确有变化**时清下游缓存
// （窗口缓存与候选序缓存）；返回值表示本次落地是否改变了目录内容。
//
// 只在内容变化时才清（对照 JetHub aggregate-adapter.ts:1269-1286 的 changed 判定）：
// 目录刷新大多是「重新读到同一份目录」，无条件清会让每一轮刷新都白白作废窗口与候选序缓存。
//
// 为什么变化时必清：窗口判决记的是「当时那批候选的最大值」，候选序缓存记的是当时那批候选
// 的排序结果 —— 留着旧值会让逻辑模型继续按过期候选集声明窗口与候选序，而窗口声明同时是会话
// 压缩阈值的依据，漏清的代价是用户看到窗口与阈值长期错误。
// 调用方须持有 e.mu（候选序缓存自带锁，故可在临界区内调用）。
func (e *Engine) applyCatalogLocked(id string, cat ProviderCatalog) bool {
	previous, existed := e.catalogs[id]
	e.catalogs[id] = cat
	if existed && sameProviderCatalog(previous, cat) {
		return false
	}
	e.clearWindowCacheLocked()
	e.choices.clear()
	return true
}

// sameProviderCatalog 判断两次渠道目录读取结果是否逐条相同。
// 判据必须比到模型清单，不能只比模型数量：上游上下架某个模型同样改变目录语义。
func sameProviderCatalog(a, b ProviderCatalog) bool {
	if a.Provider != b.Provider || a.Enabled != b.Enabled || a.Available != b.Available || a.Error != b.Error {
		return false
	}
	if len(a.Models) != len(b.Models) {
		return false
	}
	for i := range a.Models {
		if a.Models[i].ID != b.Models[i].ID || a.Models[i].DisplayName != b.Models[i].DisplayName ||
			a.Models[i].ContextWindow != b.Models[i].ContextWindow || a.Models[i].Free != b.Models[i].Free {
			return false
		}
	}
	return true
}

// expiryFromQuota 从账号额度快照算出排序用的临期时刻：
// 有到期资源包时取最早到期，其次按每日/临期/长期/免费分档，耗尽或未知均判不可用。
// 铁律（对照 JetHub aggregate-expiry.ts:133-138）：宁可少一个候选，不可把未知当可用；
// q == nil 或 q.Unknown 表示对该账号余额一无所知，必须返回 ExpiryUnusable，
// 不得返回 ExpiryUnknown 或 ExpiryNever 让未知渠道以「长期可用」混入轮换。
// 聚合层只读账号池已解析出的额度快照，不额外触发额度探测。
func expiryFromQuota(q *core.QuotaInfo, nowMs int64) int64 {
	if q == nil || q.Unknown {
		return ExpiryUnusable
	}
	if q.Tier == core.BalanceTierExhausted {
		return ExpiryUnusable
	}
	earliest := ExpiryNever
	hasPackageCredit := false
	for _, pkg := range q.Packages {
		if !pkg.Active || pkg.Remaining <= 0 {
			continue
		}
		hasPackageCredit = true
		if pkg.ExpiresAt > nowMs && pkg.ExpiresAt < earliest {
			earliest = pkg.ExpiresAt
		}
	}
	if earliest != ExpiryNever {
		return earliest
	}
	if len(q.Packages) > 0 && !hasPackageCredit && q.Remaining <= 0 {
		return ExpiryUnusable
	}
	switch q.Tier {
	case core.BalanceTierDaily:
		if q.ResetAt > 0 {
			return q.ResetAt
		}
		return core.NextUTC8DayStart(time.UnixMilli(nowMs)).UnixMilli()
	case core.BalanceTierExpiring:
		if q.ExpiringAt > 0 {
			return q.ExpiringAt
		}
		return ExpiryNever
	case core.BalanceTierFree, core.BalanceTierPermanent:
		return ExpiryNever
	}
	if q.ExpiringBalance > 0 && q.ExpiringAt > 0 {
		return q.ExpiringAt
	}
	if q.DailyBalance > 0 {
		if q.ResetAt > 0 {
			return q.ResetAt
		}
		return core.NextUTC8DayStart(time.UnixMilli(nowMs)).UnixMilli()
	}
	if hasPackageCredit {
		return ExpiryNever
	}
	if !q.Unknown && q.Total > 0 && q.Remaining <= 0 {
		return ExpiryUnusable
	}
	return ExpiryNever
}

// buildLogicalModels 由各渠道目录推导逻辑模型表：虚拟模型按候选数降序、同数按键升序，
// 候选按渠道缺省顺序与真实模型 ID 升序，结果稳定可比对。
func buildLogicalModels(catalogs []ProviderCatalog, tables settingsTables) []LogicalModel {
	type group struct {
		key        string
		candidates []Candidate
	}
	groups := make(map[string]*group)
	order := make([]string, 0, 32)

	providerExpiry := make(map[string]int64, len(catalogs))
	for _, cat := range catalogs {
		if !cat.Available {
			providerExpiry[cat.Provider] = ExpiryUnusable
		} else if cat.providerExpiry != 0 {
			providerExpiry[cat.Provider] = cat.providerExpiry
		} else {
			exp := ExpiryUnusable
			for _, v := range cat.expiry {
				exp = v
				break
			}
			providerExpiry[cat.Provider] = exp
		}
		for _, m := range cat.Models {
			if strings.TrimSpace(m.ID) == "" {
				continue
			}
			realName := m.DisplayName
			if realName == "" {
				realName = m.ID
			}
			key, via, ok := canonicalKeyFor(cat.Provider, m.ID, realName, tables.merges)
			if !ok {
				continue
			}
			// 排序倍率只看展示名解析结果（对照 JetHub aggregate-core.ts:146-157），
			// 不再用 m.Free 强制覆写为 0；Free 字段继续保留供界面展示。
			price, priceKnown := priceFactorFromName(realName)
			expiryAt, hasExpiry := cat.expiry[m.ID]
			if !cat.Available || !hasExpiry {
				expiryAt = ExpiryUnusable
			}
			cand := Candidate{
				Provider:          cat.Provider,
				ProviderName:      cat.DisplayName,
				RealID:            m.ID,
				contextWindow:     m.ContextWindow,
				RealName:          realName,
				Via:               via,
				Price:             price,
				PriceKnown:        priceKnown,
				Free:              m.Free,
				State:             gateOf(tables, key, cat.Provider, m.ID),
				ExpiryWired:       IsExpiryWiredProvider(cat.Provider),
				Available:         cat.Available,
				UnavailableReason: cat.Error,
				ManualRank:        -1,
				expiryAt:          expiryAt,
				efforts:           m.ReasoningEfforts,
				textOnly:          len(m.InputModalities) > 0 && !slices.Contains(m.InputModalities, "image"),
			}
			g, ok := groups[key]
			if !ok {
				g = &group{key: key}
				groups[key] = g
				order = append(order, key)
			}
			g.candidates = append(g.candidates, cand)
		}
	}

	models := make([]LogicalModel, 0, len(order))
	declared := make(map[string][]Candidate, len(order))
	for _, key := range order {
		g := groups[key]
		// 候选表声明顺序（对照 JetHub aggregate-catalog.ts:104-109）：
		// 兜底渠道恒排最后，其余按 provider 字母序，同渠道按 realId 字母序。
		// sortCandidates 靠 sort.SliceStable 保留此声明顺序，排序前不得被轮询序覆盖。
		sort.SliceStable(g.candidates, func(i, j int) bool {
			a, b := g.candidates[i], g.candidates[j]
			if a.Provider != b.Provider {
				fbA, fbB := isFallbackProvider(a.Provider), isFallbackProvider(b.Provider)
				if fbA != fbB {
					return !fbA
				}
				return a.Provider < b.Provider
			}
			return a.RealID < b.RealID
		})
		// JetHub D4：同渠道的拒绝记录全部失配时按渠道拒绝，防止上游更名绕过设置。
		for provider, ids := range tables.rejections[key] {
			exact := slices.ContainsFunc(g.candidates, func(c Candidate) bool {
				return c.Provider == provider && ids[c.RealID]
			})
			if len(ids) > 0 && !exact {
				for i := range g.candidates {
					if g.candidates[i].Provider == provider {
						g.candidates[i].State = StateRejected
					}
				}
			}
		}
		declared[key] = g.candidates
		blocker := blockerOf(g.candidates)
		ranked := sortCandidates(key, g.candidates, tables)
		// 不可用候选不参与排序（已由 sortCandidates 剔除），但保留在目录末尾（按声明序）
		// 供设置面板展示、blocker 统计与冷启动探测，路由层由 canRoute 拦截。
		combined := make([]Candidate, 0, len(g.candidates))
		combined = append(combined, ranked...)
		for _, c := range g.candidates {
			if c.expiryAt == ExpiryUnusable {
				combined = append(combined, c)
			}
		}
		models = append(models, LogicalModel{
			ID:         key,
			Name:       canonicalDisplayName(key),
			Blocker:    blocker,
			Candidates: combined,
		})
	}
	sort.SliceStable(models, func(i, j int) bool {
		if len(models[i].Candidates) != len(models[j].Candidates) {
			return len(models[i].Candidates) > len(models[j].Candidates)
		}
		return models[i].ID < models[j].ID
	})
	// auto 候选池沿用声明顺序构建并按渠道去重折算，不受各具名模型自定义手工序干扰。
	declaredModels := make([]LogicalModel, len(models))
	for i, m := range models {
		declaredModels[i] = LogicalModel{ID: m.ID, Name: m.Name, Blocker: m.Blocker, Candidates: declared[m.ID]}
	}
	auto := buildAutoModel(declaredModels, func(provider string) int64 {
		if exp, ok := providerExpiry[provider]; ok {
			return exp
		}
		return ExpiryUnusable
	})
	models = append([]LogicalModel{auto}, models...)
	return models
}

// gateOf 是候选门控的唯一判据，优先级不可调换：显式拒绝 > 显式允许 > 默认。
// 默认态由编译期 wiredExpiryProviders 决定：已接入临期折算的渠道默认参与轮换，
// 未接入的渠道默认不参与，需用户在允许表里显式放开。
// 拒绝优先于允许：两张表各有各的域，跨域残留时若反过来判「允许优先」，
// 用户点「拒绝」会没有反应。
func gateOf(tables settingsTables, key, provider, realID string) string {
	if byProvider, ok := tables.rejections[key]; ok {
		if byRealID, ok := byProvider[provider]; ok && byRealID[realID] {
			return StateRejected
		}
	}
	if byProvider, ok := tables.allowed[key]; ok {
		if byRealID, ok := byProvider[provider]; ok && byRealID[realID] {
			return StateAllowed
		}
	}
	if IsExpiryWiredProvider(provider) {
		return StateAllowed
	}
	return StateDefaultRejected
}

// blockerOf 计算一个逻辑模型的阻塞状态：有 allowed 候选即 none；
// 全部被拒为 all_rejected，全部默认不参与为 all_default_rejected，两者混杂为 mixed。
func blockerOf(candidates []Candidate) string {
	if len(candidates) == 0 {
		return BlockerNone
	}
	allowed, rejected, defaultRejected := 0, 0, 0
	for _, c := range candidates {
		switch c.State {
		case StateAllowed:
			allowed++
		case StateRejected:
			rejected++
		default:
			defaultRejected++
		}
	}
	if allowed > 0 {
		return BlockerNone
	}
	switch {
	case rejected > 0 && defaultRejected > 0:
		return BlockerMixed
	case rejected > 0:
		return BlockerAllRejected
	case defaultRejected > 0:
		return BlockerAllDefaultRejected
	default:
		return BlockerNone
	}
}

// sortCandidates 按当前排序模式给候选排序并返回新切片（纯函数，不改写传入切片）。
// 对照 JetHub aggregate-core.ts:209-228（rankCandidates）：
//  1. 先剔除 expiryAt == ExpiryUnusable 的不可用候选，不再靠折算成 +Inf 混入排序；
//  2. 优先级：manualRank（自定义模式下用户排过位的严格排在未排过之前，避免临期值静默覆盖拖动意图；
//     auto 不参与手工序）
//     → 非兜底渠道优先（兜底渠道一律排在所有非兜底之后，仅用户手工位次可将其提前）
//     → expiry 升序（越早作废越先用；ExpiryNever 为 +Inf 排在具体到期时刻之后且仍可当选）
//     → price 倍率升序（只看展示名解析结果，无标注为 +Inf）
//     → 声明顺序兜底（靠 sort.SliceStable 保留 buildLogicalModels 产出的声明顺序，
//     不再显式按 Provider/RealID 字典序重排）。
func sortCandidates(key string, candidates []Candidate, tables settingsTables) []Candidate {
	var ranks map[string]int
	if !IsAutoModel(key) && tables.orderMode == OrderModeCustom {
		if list := tables.order[key]; len(list) > 0 {
			ranks = make(map[string]int, len(list))
			for i, k := range list {
				if _, dup := ranks[k]; !dup {
					ranks[k] = i
				}
			}
		}
	}
	ranked := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		if c.expiryAt == ExpiryUnusable {
			continue
		}
		if ranks != nil {
			if r, ok := ranks[candidateKey(c.Provider, c.RealID)]; ok {
				c.ManualRank = r
			}
		}
		ranked = append(ranked, c)
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if ranks != nil && a.ManualRank != b.ManualRank {
			if a.ManualRank < 0 {
				return false
			}
			if b.ManualRank < 0 {
				return true
			}
			return a.ManualRank < b.ManualRank
		}
		fallbackA, fallbackB := isFallbackProvider(a.Provider), isFallbackProvider(b.Provider)
		if fallbackA != fallbackB {
			return !fallbackA
		}
		// 先判不等再比较，避免两个 ExpiryNever（+Inf）比较歧义，并保证相等时落到倍率判据。
		if a.expiryAt != b.expiryAt {
			return sortableExpiry(a.expiryAt) < sortableExpiry(b.expiryAt)
		}
		priceA, priceB := sortablePrice(a), sortablePrice(b)
		if priceA != priceB {
			return priceA < priceB
		}
		return false
	})
	return ranked
}

// sortableExpiry 把参与排序的临期值折算成可比较数值：
// ExpiryNever 映射为 +Inf（排在所有具体到期时刻之后但可当选），真实到期毫秒原样比较。
// ExpiryUnusable 已在排序前剔除，不再靠折算成 +Inf 参与排序。
func sortableExpiry(expiryAt int64) float64 {
	if expiryAt == ExpiryNever {
		return math.Inf(1)
	}
	return float64(expiryAt)
}

// sortablePrice 返回候选的倍率排序值（对照 JetHub aggregate-core.ts:146-157）：
// 只看展示名解析结果（含「免费」已在 priceFactorFromName 中解析为 0），
// 不再用 m.Free 强制覆写为 0；无倍率标注为 +Inf，排在任何有标注之后。
func sortablePrice(c Candidate) float64 {
	return sortableCandidatePrice(c.Price, c.PriceKnown)
}

func sortableCandidatePrice(price float64, priceKnown bool) float64 {
	if !priceKnown {
		return math.Inf(1)
	}
	return price
}

// candidateKey 是候选在自定义顺序表与去重集合里的键，统一用 NUL（\x00）分隔：
// 形态为 <渠道标识>\x00<真实模型 ID>（对照 JetHub aggregate-adapter.ts:1043、1160）。
// 真实模型 ID 本身可能含斜杠（如命名空间模型），用 "/" 拼键存在歧义，故绝不用 "/"。
func candidateKey(provider, realID string) string {
	return provider + "\x00" + realID
}

// routingFingerprint 是聚合路由状态的**内容指纹**，作为候选序缓存键的一部分。
//
// 四项缺一不可（对照 JetHub aggregate-adapter.ts:1108-1138）：拒绝表 + 白名单 + 手工顺序表
// + 排序模式，任何一项变了，缓存里的候选序（含次序）都不再成立。漏一项的症状是「用户改了
// 门控/顺序，随后最多 60 秒内仍按旧的走」——静默失效，用户会以为开关坏了。
//
// 拒绝表与白名单用**排序后的拼接**（与键的书写顺序无关：同一集合的不同书写顺序是同一张表，
// 不该导致缓存失效）；顺序表**不能**排序（它的顺序本身就是语义），只按模型键排序、每个模型
// 的数组保持原序；合并表按条排序后拼接（它改逻辑模型的归并结果，必须入指纹）；模式直接拼接。
//
// 不得改成「条目数」之类的摘要：本仓库有过缓存失效判据按数组长度被实测证伪的教训
// （两条不同内容长度相同 ⇒ 恒不失效）。
func routingFingerprint(tables settingsTables) string {
	enabledParts := func(table map[string]map[string]map[string]bool) string {
		parts := make([]string, 0, len(table))
		for canonicalID, byProvider := range table {
			for provider, byRealID := range byProvider {
				for realID, flag := range byRealID {
					if flag {
						parts = append(parts, canonicalID+"\x00"+provider+"\x00"+realID)
					}
				}
			}
		}
		sort.Strings(parts)
		return strings.Join(parts, "\x01")
	}
	orderKeys := make([]string, 0, len(tables.order))
	for key := range tables.order {
		orderKeys = append(orderKeys, key)
	}
	sort.Strings(orderKeys)
	orderParts := make([]string, 0, len(orderKeys))
	for _, key := range orderKeys {
		orderParts = append(orderParts, key+"="+strings.Join(tables.order[key], ","))
	}
	mergeParts := make([]string, 0, len(tables.merges))
	for provider, byRealID := range tables.merges {
		for realID, target := range byRealID {
			mergeParts = append(mergeParts, provider+"\x00"+realID+"\x00"+target)
		}
	}
	sort.Strings(mergeParts)
	mode := OrderModeExpiry
	if tables.orderMode == OrderModeCustom {
		mode = OrderModeCustom
	}
	return strings.Join([]string{
		enabledParts(tables.rejections),
		enabledParts(tables.allowed),
		strings.Join(orderParts, "\x02"),
		strings.Join(mergeParts, "\x02"),
		mode,
	}, "\x03")
}

// catalogFingerprint 是本次参与推导的渠道目录摘要，作为候选序缓存键的另一段。
//
// 为什么要它：候选序缓存记的是「当时那批（已过滤的）目录推导出的候选序」，而
// FilterModels 的死模型/禁用模型过滤恰恰只在目录读取路径上生效 —— 光靠清缓存挡不住
// 「用户刚禁用了一个模型」这类变更（它不走目录失效流程），所以过滤后的目录必须入键，
// 否则用户在面板里关掉一个模型，最长 60 秒内聚合目录里仍会列出它（开关「点了没反应」）。
//
// 摘要覆盖渠道级全部字段与整份模型清单（含推理档位与输入模态，它们进 Candidate 的
// efforts/textOnly）：漏一个字段就会让「命中与未命中的选路结果不一致」。
//
// 只取可廉价重算的部分（不含读全量账号算出的临期折算值）：临期值要在读账号之后才知道，
// 把它算进键就要求每次请求都先走一遍昂贵路径，缓存即失去意义；临期滞后由 60 秒 TTL 兜住，
// 与 JetHub choiceCache 的取舍一致。
func catalogFingerprint(catalogs []ProviderCatalog) string {
	h := sha256.New()
	for i := range catalogs {
		cat := &catalogs[i]
		fmt.Fprintf(h, "%s\x1f%s\x1f%t\x1f%t\x1f%s\x1e", cat.Provider, cat.DisplayName,
			cat.Enabled, cat.Available, cat.Error)
		buf, err := json.Marshal(cat.Models)
		if err != nil {
			// 目录是纯数据结构，正常编码不会失败；失败时退化为按条数摘要，
			// 最坏结果是多算一次推导，不会引入错误路由。
			fmt.Fprintf(h, "%d\x1e", len(cat.Models))
			continue
		}
		h.Write(buf)
		h.Write([]byte{0x1d})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// choiceKeySeparator 分隔候选序缓存键里的「路由状态指纹」与「目录指纹」两段。
const choiceKeySeparator = "\x04"

// normalizeOrderMode 把排序模式归一为 store 落库取值；custom 与 manual 同义。
func normalizeOrderMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case OrderModeCustom, store.AggregateOrderManual:
		return store.AggregateOrderManual
	default:
		return store.AggregateOrderExpiry
	}
}

// parseSettings 解析 aggregate_settings 的四张表；形状不符的条目直接丢弃，
// 避免脏键进入选路判据后表现为「开关没反应」。
func parseSettings(s store.AggregateSettings) settingsTables {
	t := settingsTables{
		orderMode:  normalizeOrderMode(s.OrderMode),
		merges:     map[string]map[string]string{},
		allowed:    map[string]map[string]map[string]bool{},
		rejections: map[string]map[string]map[string]bool{},
		order:      map[string][]string{},
	}
	if t.orderMode == store.AggregateOrderManual {
		t.orderMode = OrderModeCustom
	}

	_ = json.Unmarshal(s.Merges, &t.merges)
	_ = json.Unmarshal(s.Allowed, &t.allowed)
	_ = json.Unmarshal(s.Rejections, &t.rejections)
	_ = json.Unmarshal(s.Order, &t.order)

	for provider, byRealID := range t.merges {
		if provider == "" || byRealID == nil {
			delete(t.merges, provider)
			continue
		}
		for realID, target := range byRealID {
			if realID == "" || strings.TrimSpace(target) == "" {
				delete(byRealID, realID)
			}
		}
		if len(byRealID) == 0 {
			delete(t.merges, provider)
		}
	}
	cleanFlagTable(t.allowed)
	cleanFlagTable(t.rejections)
	for key, list := range t.order {
		if key == "" || len(list) == 0 {
			delete(t.order, key)
			continue
		}
		seen := make(map[string]struct{}, len(list))
		cleaned := list[:0]
		for _, k := range list {
			// 对照 JetHub jet-hub-store.ts:789（sanitizeAggregateOrder）：
			// 元素必须含 NUL 分隔符，否则在适配器里解析不出 (provider, realId) 会静默失效；
			// 不含 NUL 的旧键或脏键直接丢弃，不再把首个 "/" 替换成 NUL（迁移兼容由存储层负责）。
			// 去重保留首次出现，防止重复位次导致比较器非确定。
			if !strings.Contains(k, "\x00") {
				continue
			}
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			cleaned = append(cleaned, k)
		}
		if len(cleaned) == 0 {
			delete(t.order, key)
			continue
		}
		t.order[key] = cleaned
	}
	return t
}

// cleanFlagTable 丢弃门控表里取值不为 true 的条目：两张表只认显式 true，
// 其余取值（false、字符串、数字）一律视为未记录。
func cleanFlagTable(table map[string]map[string]map[string]bool) {
	for key, byProvider := range table {
		if key == "" || byProvider == nil {
			delete(table, key)
			continue
		}
		for provider, byRealID := range byProvider {
			if provider == "" || byRealID == nil {
				delete(byProvider, provider)
				continue
			}
			for realID, flag := range byRealID {
				if realID == "" || !flag {
					delete(byRealID, realID)
				}
			}
			if len(byRealID) == 0 {
				delete(byProvider, provider)
			}
		}
		if len(byProvider) == 0 {
			delete(table, key)
		}
	}
}
