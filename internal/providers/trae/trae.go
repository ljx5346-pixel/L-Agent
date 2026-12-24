// Package trae 实现字节跳动 Trae（SOLO）渠道适配器。
//
// Trae 的对话链路与其它渠道**全程不同构**，协议要点如下（翻译/取证自 JetHub 的
// docs/agent-notes/providers-trae.md、src/trae.ts、src/trae-product.ts、
// src/trae-adapter.ts、src/trae-errors.ts 与 src/trae-cooldown-table.ts）：
//
//   - 登录：浏览器授权页 + 本地回环回调。回调**没有** `code` 参数，它是
//     `?refreshToken=…&userInfo={…}&userJwt={…}` 直接回传令牌，回调地址的参数名是
//     `auth_callback_url`（不是 callback_url / redirect_uri）；授权码由
//     `ExchangeToken` 换取，且 refresh_token 每次**轮换**，续期后必须回写。
//   - 凭据必须持久化两个机器指纹：`machine_id`（32 hex，设备指纹，**续期不可重生成**）
//     与 `device_id`（32 hex，账号间必须互异）。缺了它们续期与风控口径都会漂。
//   - 请求体必须**转换**成 SOLO 形状：`function` 指定通道、`config_name` 与 `model`
//     双写、`messages[].content` 转 `[{type:"text",text:…}]`、assistant 的
//     `tool_calls[].function` 改名 `function_call`、`tools[].function.parameters`
//     必须序列化成 **JSON 字符串**（上游不接受 object）。
//   - 「模型只在列出它的通道里可调用」：远端目录按 `function` 分组下发，发送时
//     必须用该模型所属通道；发错通道会得到**流内** `code=4001`（HTTP 仍是 200）。
//   - 响应是 SOLO 自定义 SSE（`metadata` / `output` / `token_usage` / `done` /
//     `error`），正文在 `output.response`、思考在 `output.reasoning_content`，
//     工具调用内层的 `function_call` 与 SOLO 专属的 `namespace` /
//     `partial_arguments` 需要清理。
//   - 图片能力**逐模型**判定（`display_config.multimodal`）：声明不支持的模型必须
//     明确报错而不是静默丢图（静默丢图同样不报错，是更难排查的形态）。
//   - Max 模式（1M 窗口）默认开启，但只有远端 `display_config.max_mode === true`
//     的模型才注入三件套（`context_window_size` / `prompt_max_tokens` / `max_tokens`
//     与 `strategy=max`）；未标记的模型仍按 `dev`（200K）走，绝不硬套。
//
// # 错误码与冷却表
//
// 上游有两种下发形态：HTTP 状态码，以及 **HTTP 200 + 流内 `event:error`**。
// 流内给的是**结构化码**，码本身就是证据；HTTP 响应体只能做子串匹配，故
// `hard-plan` 还要求出现 `plan` 关键词（避免正文里恰好出现的数字 1005 被误判）。
// 冷却时长按类别取（对齐 JetHub `trae-cooldown-table.ts`，取值依据见各类注释）：
//
//	quota-exceeded（4008 ide_credits 日配额耗尽）→ 24 小时（覆盖到下次签到）
//	hard-plan     （1005 套餐权益不足）          → 12 小时
//	soft-rate     （4011 频率超限）              → 60 秒
//	not-found     （404）                        → 1 小时
//	session-dead  （401 会话死亡）               → 0（只能重登，冷却无意义）
//	server        （5xx）                        → 1 小时
//	client        （其余 4xx）                   → 1 小时
//	none          （成功）                       → 0
//
// 表外流内码回落 1 小时兜底。`4006`（请求体过大）与 `4001`（模型不可调用）是
// **确定性失败**：不写冷却、不换号，也不归入可重试的临时错误。
//
// # 调用预算（输出上限与请求条数）
//
// 单次请求的输出上限收敛到 64000：客户端索要 131072 会把上游打成 4xx；远端主流
// 模型声明的 32000 低于该阈值，故它通常不生效，只作「上游未声明」时的最后一道保险。
// 登录等待期间轮询不重试控制面请求（每次回调即一次事件），网络失败容忍 3 次。
//
// 本包只依赖 internal/llm、internal/store、internal/providers/core 与
// internal/providers/browser，不依赖 internal/core 与 internal/daemon，
// 也**不**引用其它渠道包。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package trae

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// providerID 是 Trae 的渠道标识，与 core.ProviderTrae 取值一致。
const providerID = "trae"

// displayName 是界面展示用的渠道名称。
const displayName = "Trae"

// 协议端点；host 均取自 JetHub 的实测记录（2026-10），不做域名回退推断。
const (
	// agentHost 是对话与模型目录所在的 Agent 服务基址。
	agentHost = "https://trae-api-cn.mchost.guru"
	// ugHost 是积分/额度（Ug）基址。
	ugHost = "https://api.trae.cn"
	// oauthHost 是 ExchangeToken / GetUserInfo 的认证基址。
	oauthHost = "https://api.trae.com.cn"
	// consoleHost 是登录门户基址（授权页所在域）。
	consoleHost = "https://www.trae.cn"
)

// 端点路径（分别拼在上面四个 host 之后）。
const (
	// chatPath 是 SOLO 流式对话端点。
	chatPath = "/api/agent/v3/llm_utils_chat"
	// batchModelsPath 是多通道模型目录端点（真实 CN IDE 用的批量端点）。
	batchModelsPath = "/api/ide/v1/batch_get_detail_param"
	// exchangePath 是 refreshToken → accessToken 的兑换端点（每次轮换 refresh）。
	exchangePath = "/cloudide/api/v3/trae/oauth/ExchangeToken"
	// userInfoPath 是用户信息端点（昵称/脱敏手机号）。
	userInfoPath = "/cloudide/api/v3/trae/GetUserInfo"
	// entUsagePath 是积分余额与用量端点。
	entUsagePath = "/trae/api/v2/pay/ide_user_ent_usage"
	// callbackPath 是本地回环回调路径（登录门户强制回跳该路径）。
	callbackPath = "/authorize"
)

// 产品常量（逆向自真实 CN IDE / 实测可用的最低版本，允许出现在代码里）。
const (
	// clientID 是登录门户认的 OAuth client_id。
	clientID = "en1oxy7wnw8j9n"
	// appID 是请求头 X-App-Id 的产品标识。
	appID = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	// ideVersion 是 chat 端点的模型准入版本（太低会让新模型报 4001）。
	ideVersion = "0.1.52"
	// ideVersionCode 是日期式版本码（与 ideVersion 配对下发）。
	ideVersionCode = "20260811"
	// pluginVersion 是**登录门户**认的插件版本，与 ideVersion 是两个独立字段。
	pluginVersion = "2.3.62834"
	// productUserAgent 是对话/目录端点使用的 UA。
	productUserAgent = "Trae/0.1.52"
	// checkinUserAgent 是积分端点使用的 UA（需对齐真实客户端，否则被判异常调用）。
	checkinUserAgent = "VSCode 1.107.1 (TRAE SOLO CN)"
	// defaultChannel 是模型未标明通道时的默认对话通道（实测唯一稳定的通用通道）。
	defaultChannel = "solo_work_lite"
	// consoleDeviceBrand 与 consoleDeviceType 是登录 URL 里的设备形态伪装。
	consoleDeviceBrand = "PC"
	consoleDeviceType  = "PC"
	// deviceBrandHeader 与 osVersionHeader 是对话端点伪装成 macOS 客户端的头值。
	deviceBrandHeader = "Apple"
	osVersionHeader   = "macOS 15.7.4"
	// appVersionHeader 是对话端点的 `X-App-Version` 值（客户端传 fixed default）。
	appVersionHeader = "default"
)

// 请求预算、上限与回调端口。
const (
	// requestTimeout 是控制面（目录/积分/用户信息/兑换）单次请求预算。
	requestTimeout = 30 * time.Second
	// loginTimeout 是等待用户完成浏览器授权的总时长（对齐参考实现的 10 分钟）。
	loginTimeout = 10 * time.Minute
	// defaultCallbackPort 是首选回环端口；被占用时回退系统随机端口。
	defaultCallbackPort = 18080
	// minCallbackPort 是回环端口的合法下界（低于它浏览器会拒收）。
	minCallbackPort = 1024
	// maxResponseBytes 限制单次非流式响应体读取上限。
	maxResponseBytes = 8 << 20
	// maxOutputTokens 是单次请求输出上限的安全线（上游超限会 4xx）。
	maxOutputTokens = 64_000
	// fallbackContextWindow 是静态表查不到时的窗口兜底（实测主流为 200K）。
	fallbackContextWindow = 200_000
	// fallbackMaxOutputTokens 是远端未声明时的输出上限兜底（实测主流 32000）。
	fallbackMaxOutputTokens = 32_000
	// pollInterval 是等待回调期间的轮询间隔（仅用于超时检查节奏）。
	pollInterval = 500 * time.Millisecond
	// sseMaxLineBytes 限制单行 SSE 数据长度（16 MiB），避免超长工具参数扫描失败。
	sseMaxLineBytes = 16 << 20
)

// 鉴权注销参数与令牌端点常量。
const (
	// exchangeClientSecret 是 ExchangeToken 的占位密钥（上游要求该字段存在）。
	exchangeClientSecret = "-"
	// checkinReqSource 是积分端点的请求来源标识（2 = IDE）。
	checkinReqSource = 2
	// permanentYearThreshold 是「9999 年永久」哨兵的年份下界。
	permanentYearThreshold = 9000
)

// channels 是可调用通道白名单，**顺序即优先级**。
//
// 内容来自 JetHub 的逐通道实测（2026-10-04）：只放行在
// `/api/agent/v3/llm_utils_chat` 下真正可调用的 15 个 function。`chat` /
// `builder` / `inline_chat` 实测稳定被拒，不得放入；目录恒空的通道放进来也无意义。
var channels = []string{
	"solo_agent",
	"solo_work_lite",
	"solo_agent_remote",
	"solo_work_remote",
	"solo_agent_lite",
	"chat_v3",
	"builder_v3",
	"solo_coder",
	"solo_design_lite",
	"solo_design_remote",
	"git_ai",
	"code_reviewer",
	"code_review_summary",
	"multimodal",
	"system_diagnosis",
}

// directoryFunctions 是向 batch_get_detail_param 询问的 function 全集。
//
// 对齐真实 CN IDE：一次传全部通道（22 个），解析时只消费白名单内的通道。
// 只传聊天通道会让非聊天通道的条目在响应里位置错乱，甚至被解析器跳过。
var directoryFunctions = []string{
	"ui_builder_v2", "solo_coder", "chat_v3", "solo_builder",
	"builder_v3", "builder", "chat", "inline_chat", "git_ai",
	"custom_agent_generation", "utils", "code_reviewer",
	"code_review_summary", "solo_agent", "solo_agent_remote",
	"solo_work_remote", "solo_agent_lite", "solo_work_lite",
	"solo_design_lite", "solo_design_remote", "multimodal",
	"system_diagnosis",
}

// 凭据与 token 的脱敏正则，供日志与错误信息复用。
var (
	// bearerPattern 抹掉 `Bearer` / `Cloud-IDE-JWT` 形态的令牌。
	bearerPattern = regexp.MustCompile(`(?i)(bearer|cloud-ide-jwt)\s+[A-Za-z0-9._~+/=-]{8,}`)
	// longTokenPattern 抹掉裸 JWT（三段式）与长随机串。
	longTokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|[A-Za-z0-9_-]{40,}`)
)

// Options 配置 Provider 的可注入依赖；零值即为生产默认值。
type Options struct {
	// HTTPClient 为空时使用本包内置的流式友好客户端（不设总超时，由 Context 控制）。
	HTTPClient *http.Client
	// Now 为空时取 time.Now，仅用于测试注入与时间计算。
	Now func() time.Time
	// OpenBrowser 为空时调用 browser.OpenURL 打开系统默认浏览器。
	OpenBrowser func(rawURL string) error
	// LoginTimeout 是等待用户完成授权的总时长，非正数取 10 分钟。
	LoginTimeout time.Duration
	// CallbackPort 是首选回环回调端口，非正数取 18080；被占用时回退随机端口。
	CallbackPort int
	// CatalogTTL 是模型目录缓存时长，非正数取 5 分钟。
	CatalogTTL time.Duration
	// MaxMode 控制是否启用 1M 上下文（Max 模式）。nil 表示**默认开启**；
	// 显式 false 才关闭（关闭后全部模型按 dev 档 200K 走）。
	MaxMode *bool
}

// Provider 是 Trae 渠道适配器，实现 core.Provider。
//
// 实例除目录缓存与「模型 → 通道 / Max 标记」映射外无状态；凭据由参数传入，
// 故同一实例可并发处理多个账号。
type Provider struct {
	httpClient   *http.Client
	now          func() time.Time
	openBrowser  func(rawURL string) error
	loginTimeout time.Duration
	callbackPort int
	maxMode      bool
	catalog      *core.ModelCatalogCache

	mu       sync.Mutex
	channels map[string]string
	maxModes map[string]bool
}

// NewProvider 创建 Trae 渠道适配器；返回实例可直接注册进 core.Registry。
func NewProvider(opts Options) *Provider {
	client := opts.HTTPClient
	if client == nil {
		client = newStreamingHTTPClient()
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	open := opts.OpenBrowser
	if open == nil {
		open = browser.OpenURL
	}
	timeout := opts.LoginTimeout
	if timeout <= 0 {
		timeout = loginTimeout
	}
	port := opts.CallbackPort
	if port <= 0 {
		port = defaultCallbackPort
	}
	enabled := true
	if opts.MaxMode != nil {
		enabled = *opts.MaxMode
	}
	return &Provider{
		httpClient:   client,
		now:          nowFn,
		openBrowser:  open,
		loginTimeout: timeout,
		callbackPort: port,
		maxMode:      enabled,
		catalog:      core.NewModelCatalogCache(opts.CatalogTTL),
		channels:     make(map[string]string),
		maxModes:     make(map[string]bool),
	}
}

// ID 返回渠道标识。
func (p *Provider) ID() string { return providerID }

// 编译期断言：Provider 必须始终满足 core.Provider 契约（接口变更在此处即报错）。
var _ core.Provider = (*Provider)(nil)

// DisplayName 返回渠道展示名。
func (p *Provider) DisplayName() string { return displayName }

// Login 执行浏览器授权流程并返回加密前的凭据正文。
func (p *Provider) Login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	return p.login(ctx, onProgress)
}

// Refresh 用轮换的 refresh_token 静默续期。
func (p *Provider) Refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.refresh(ctx, acc, cred)
}

// ProbeQuota 查询积分余额与资源包到期时刻。
func (p *Provider) ProbeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.probeQuota(ctx, acc, cred)
}

// ListModels 拉取多通道远端模型目录，失败时回落到内置兜底表。
func (p *Provider) ListModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.listModels(ctx, acc, cred)
}

// Stream 发起一次 SOLO 流式对话，并把自定 SSE 转成 llm.StreamEvent 序列。
func (p *Provider) Stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.stream(ctx, acc, cred, req)
}

// markModels 记录最近一次成功目录里的「模型 → 通道」与「模型 → 是否 Max 模式」。
//
// 只由**成功**的远端拉取写入：失败时保留旧映射（宁可陈旧也不清空，清空会让
// 发送时全部回退默认通道，那正是发错通道得到流内 4001 的形态）。
func (p *Provider) markModels(entries []remoteModel) {
	nextChannels := make(map[string]string, len(entries))
	nextMax := make(map[string]bool, len(entries))
	for _, item := range entries {
		if item.ID == "" {
			continue
		}
		if item.Channel != "" {
			nextChannels[item.ID] = item.Channel
		}
		nextMax[item.ID] = item.MaxMode
	}
	p.mu.Lock()
	p.channels = nextChannels
	p.maxModes = nextMax
	p.mu.Unlock()
}

// channelFor 返回该模型所属的对话通道；查不到时回退默认通道。
//
// 拿到的一定是白名单内的通道：非白名单通道的条目已在解析阶段被整组剔除，
// 故这里不需要再来一层准入校验（准入只在解析器一处执行，避免两条判据分叉）。
func (p *Provider) channelFor(model string) string {
	p.mu.Lock()
	channel, ok := p.channels[model]
	p.mu.Unlock()
	if ok && channel != "" {
		return channel
	}
	return defaultChannel
}

// maxModeFor 判断该模型本次是否启用 Max 模式（1M 窗口）。
//
// 三个条件缺一不可：产品级开关未关（默认开）、远端 `display_config.max_mode`
// 明确为 true、且模型在映射表里。绝不给自己没标记的模型硬套 Max 参数 ——
// 上游会拒绝，而且错过的是「本来能用的 200K」。
func (p *Provider) maxModeFor(model string) bool {
	if !p.maxMode {
		return false
	}
	p.mu.Lock()
	enabled, ok := p.maxModes[model]
	p.mu.Unlock()
	return ok && enabled
}

// newStreamingHTTPClient 创建适用于长连接 SSE 的 HTTP 客户端。
//
// 不设全局 Client.Timeout：长输出被总超时强行截断会表现为「回答写到一半停住」；
// 生命周期一律由请求 Context 控制，这里的超时只覆盖建连与响应头阶段。
func newStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: core.NewAccountProxyTransport(&http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		}),
	}
}

// redactSecrets 抹掉文本里可能出现的令牌，供错误信息与日志复用。
func redactSecrets(text string) string {
	out := bearerPattern.ReplaceAllString(text, "$1 [已隐藏]")
	out = longTokenPattern.ReplaceAllString(out, "[已隐藏]")
	return out
}

// truncateRunes 按字符（而非字节）截断文本，不会切断中文。
func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

// joinURL 拼接 host 与路径，避免各处手写拼接时出现双斜杠。
func joinURL(host, path string) string {
	return strings.TrimRight(host, "/") + "/" + strings.TrimLeft(path, "/")
}
