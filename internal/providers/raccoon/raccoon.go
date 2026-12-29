// Package raccoon 实现商汤小浣熊（Raccoon Work）渠道适配器。
//
// 协议要点如下（翻译/取证自 JetHub 的 docs/agent-notes/providers-loomy-raccoon-minimax.md
// 的 Raccoon 段，以及 src/raccoon.ts、src/raccoon-product.ts、src/raccoon-oauth.ts、
// src/raccoon-authorize.ts、src/raccoon-credits.ts、src/raccoon-call-budget.ts、
// src/raccoon-adapter.ts、src/raccoon-iam-confirm.ts）：
//
//   - 登录：走官方客户端同款「浏览器授权页 `/authorize` → 回环回调
//     `http://127.0.0.1:<port>/auth/callback?code=&state=` →
//     `POST /api/web/auth/v1/login_with_authorization_code` 换码」链路。
//     原先的扫码确认页 `/login/mp` 自 2026-11-04 起全部 404（IAM 签发仍成功但扫码
//     落地页已失效），故主路径已切换为浏览器授权（用户在官网页面内可选择手机号或
//     页面自带的微信扫码完成登录）。
//   - 票据状态机：`pending` → `logging`（带 `expired_at`）→ `success`（带
//     access/refresh token）/ `canceled`。**过期有两个码**，必须都认：
//     `401 AUTH_QRCODE_INVALID`（code 不是 IAM 签发的）与
//     `410 AUTH_QRCODE_EXPIRED`（票曾有效但已过 `expires_in`）—— 只认一个会让
//     「票过期」被当成「继续等」，页面转圈到 5 分钟超时。
//   - 零客户端依赖是**硬约束**：运行时绝不读客户端数据。客户端退出时会删除凭据、
//     每次重启都轮换整组凭据，且用户可能根本没装客户端。
//   - 凭据过期判定必须**回退解析 JWT 的 `exp`**：`expires_at` 是可选字段，只读它会让
//     过期判定恒为 false，于是续期永远跳过这些账号（静默失效，无任何报错）。
//   - IAM 令牌须先做一次「业务会话确认」（`POST /api/web/auth/v1/iam/confirm`），
//     否则五个业务端点全回 `400 200901 iam_confirm_required`：登录成功但账号完全不可用。
//   - 推理是**标准 OpenAI 兼容 SSE**；工具调用必须真的下发 `tools`（不发会让模型在
//     正文里臆造 XML 工具调用，harness 认不出 → 任务终止）。
//   - 图片能力**默认支持**，只把实测确认的纯文本模型登记到黑名单里显式禁掉：
//     远端从未下发任何模态字段，`tags.vision` 是客户端「自动选模」的偏好标签、
//     不是服务端能力契约（用它判定已两次漏判）。
//
// # 错误分类与冷却（与参考实现逐格同构）
//
// 判据是「文案 + 状态码」双通道，且 **401/403 必须先判**：
//
//	auth  （401/403）              → 只换号，**绝不写冷却**
//	quota （14018 / Credits exhausted / 积分·额度·余额+不足·耗尽 / 402）→ 换号 + 24h
//	rate  （429）                  → 换号 + 至少 3 小时（服务端 Retry-After 更长时按它）
//	other （其余 4xx）              → 不换号，按原错误抛出
//
// `auth` 不写冷却是用真实事故换来的不变式：把 401 当成「可换号 + 长冷却」会让一次
// 网关侧授权故障给池内每个账号都写 24 小时，症状是整个渠道被封一天。
//
// # 调用预算
//
// 上游对同一账号有 **3 小时 50 次**的调用上限，超出即判「异常调用」并封禁 3 小时
// （HTTP 429，`code=200108` / `200109`）。额度是**账号共享**的，按任务计数挡不住
// 多个任务叠加，故 `CallBudget` 按账号记账，供上层在发出请求前提前避让。
//
// 本包只依赖 internal/llm、internal/store、internal/providers/core 与
// internal/providers/browser，不依赖 internal/core 与 internal/daemon，
// 也**不**引用其它渠道包。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package raccoon

import (
	"context"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// providerID 是 Raccoon 的渠道标识，与 core.ProviderRaccoon 取值一致。
const providerID = "raccoon"

// displayName 是界面展示用的渠道名称。
//
// 名称取「Raccoon」而不是「小浣熊」或「Raccoon Work (商汤)」：后者词组太长，在渠道
// 卡片标题里会换行，也会与其余渠道的标签长度不一致；而中文名与 provider id 不对应，
// 不利于用户把界面上的卡片与配置里的 `raccoon` 对上号。
const displayName = "Raccoon"

// API 基址与各端点前缀（逆向自客户端 `.env.electron`，各前缀之间不可混用）。
const (
	// apiBase 是业务 API 基址。
	apiBase = "https://xiaohuanxiong.com"
	// authPrefix 是认证端点前缀。
	authPrefix = "/api/web/auth/v1"
	// llmPrefix 是推理与模型目录前缀。
	llmPrefix = "/api/web/llm/v2"
	// pointsPrefix 是积分端点前缀（v1）。
	pointsPrefix = "/api/web/points/v1"
	// desktopPrefix 是桌面端端点前缀（含一次性登录奖励）。
	desktopPrefix = "/api/web/desktop/v1"
	// officePrefix 是办公端前缀（每日积分的真正触发器在 setting_info）。
	officePrefix = "/api/web/office/v3"
	// iamPrefix 是 IAM 服务前缀（与业务 API 前缀是两个不同的东西）。
	iamPrefix = "/api/iam/v1"
	// iamQrCreatePath 是 IAM 签发扫码票据的路径（POST）。
	iamQrCreatePath = "/auth/mp/qrcode"
	// iamQrLoginPath 是 IAM 轮询扫码状态的路径（POST）。
	iamQrLoginPath = "/auth/mp/qrcode/login"
	// iamConfirmPath 是业务会话确认路径（POST，空 body）。
	iamConfirmPath = "/iam/confirm"
	// authorizePath 是官方授权页路径（回环链路用）。
	authorizePath = "/authorize"
	// loopbackCallbackPath 是回环接收端的回调路径（由官方页面写死，不可改）。
	loopbackCallbackPath = "/auth/callback"
	// modelCatalogPath 是模型目录路径。
	modelCatalogPath = "/model_catalog"
	// chatPath 是对话端点路径（OpenAI 兼容 SSE）。
	chatPath = "/chat/completions"
	// refreshPath 是续期路径。
	refreshPath = "/refresh"
	// userInfoPath 是用户信息路径。
	userInfoPath = "/user_info"
	// balancePath 是积分余额路径。
	balancePath = "/balance"
	// billsPath 是积分账单路径（v1，按时间倒序返回全部记录）。
	billsPath = "/bills"
	// settingInfoPath 是办公端设置端点（GET，服务端顺带结算当日每日积分）。
	settingInfoPath = "/setting_info"
	// loginRewardPath 是一次性桌面端登录奖励路径。
	loginRewardPath = "/login/points/grant"
)

// 客户端身份常量（对齐官方客户端；取值猜错会被上层按「异常调用」拒绝）。
const (
	// clientPlatform 是 `X-Client-Platform` 头，必须是 desktop-windows / -macos / -linux。
	clientPlatform = "desktop-windows"
	// clientVersion 是 `X-Client-Version` 头（带 v 前缀）。
	clientVersion = "v1.0.35"
	// clientUserAgent 是业务请求 UA。
	clientUserAgent = "Raccoon Work/1.0.35 (Windows)"
	// languageHeader 是 `X-Raccoon-Language` 头。
	languageHeader = "zh"
)

// IAM 信封与扫码状态常量。
const (
	// iamOKCode 是 IAM 信封的成功码（**字符串** `OK`，与业务 API 的数字 0 不是同一类型）。
	iamOKCode = "OK"
	// iamQrInvalidCode 是「code 不是 IAM 签发」的失效码（HTTP 401）。
	iamQrInvalidCode = "AUTH_QRCODE_INVALID"
	// iamQrExpiredCode 是「票曾有效但已过期」的失效码（HTTP 410）。
	iamQrExpiredCode = "AUTH_QRCODE_EXPIRED"
	// qrStatusPending / qrStatusLogging / qrStatusCanceled / qrStatusSuccess 是服务端
	// 真的会下发的四个状态值（`expired` 是我们合成的终态，不在此列）。
	qrStatusPending  = "pending"
	qrStatusLogging  = "logging"
	qrStatusCanceled = "canceled"
	qrStatusSuccess  = "success"
)

// 请求预算、轮询与上限常量。
const (
	// requestTimeout 是单次控制面请求预算（上游较慢，取 60 秒）。
	requestTimeout = 60 * time.Second
	// loginTimeout 是扫码登录的总时长（对齐官方 5 分钟）。
	loginTimeout = 5 * time.Minute
	// defaultQrPollInterval 是服务端未下发 `poll_interval` 时的轮询间隔兜底。
	defaultQrPollInterval = 2 * time.Second
	// authorizeTimeout 是回环授权等待时长（官方接收端默认 5 分钟）。
	authorizeTimeout = 5 * time.Minute
	// maxResponseBytes 限制单次非流式响应体读取上限。
	maxResponseBytes = 8 << 20
	// maxOutputTokens 是上游网关对 `max_tokens` 的硬校验上限（1..65536）。
	//
	// 实测报错原文 `max_tokens must be 1..65536`，且该 model group **没有配
	// fallback** ⇒ 命中即整轮对话失败。远端目录对部分模型声明的 100000 必须夹掉。
	maxOutputTokens = 65_536
	// fallbackContextWindow 是静态表查不到时的窗口兜底。
	fallbackContextWindow = 256_000
	// sseMaxLineBytes 限制单行 SSE 数据长度（16 MiB），避免超长工具参数扫描失败。
	sseMaxLineBytes = 16 << 20
	// authCodeNotFound 是网关的「这枚授权码不存在 / 已过期 / 已消费」错误码。
	authCodeNotFound = 200035
	// authVerifyError 是网关的凭据失效错误码（`401 200003`）。
	authVerifyError = 200003
	// iamConfirmRequired 是「需要先做业务会话确认」的错误码。
	iamConfirmRequired = 200901
	// iamIssuerSuffix 是 IAM 令牌的 `iss` 后缀（无 scheme，只有 host + /iam）。
	iamIssuerSuffix = "/iam"
	// iamIssuer 是官方 IAM 令牌必须带的 `iss`（裸 host + /iam，无 scheme）。
	iamIssuer = "xiaohuanxiong.com/iam"
)

// 冷却时长与轮换上限。
const (
	// quotaCooldown 是额度耗尽的冷却兜底：该产品的额度错误没有可靠重置字段，
	// 按日配额记 24 小时（与 TRAE 的 4008 同形）。
	quotaCooldown = 24 * time.Hour
	// rateLimitCooldown 是 429 限流的最短冷却：3 小时。
	//
	// 实测同账号约 10 分钟内成功调用 50 次后，第 51 次回 429 `code=200108`
	// 「系统检测到当前账号存在异常调用」，并带 `Retry-After: 10800`（封禁为首次
	// 触发起 3 小时）。无该头时只冷却 10 分钟会让解禁后又被反复选中撞墙。
	rateLimitCooldown = 3 * time.Hour
	// retryAfterMax 是 `Retry-After` 采信上限：防畸形超大值把账号锁死。
	retryAfterMax = 24 * time.Hour
)

// 调用预算常量。
const (
	// callWindow 是上游判定「异常调用」的滑动窗口：3 小时。
	callWindow = 3 * time.Hour
	// callLimit 是窗口内的调用上限：第 50 次即触顶，第 51 次上游就判异常调用。
	callLimit = 50
)

// provider 常量：思考档位。
//
// 小浣熊**只有两态（开 / 关）**，且唯一有效的通道是 `extra_body.thinking.type`：
// 服务端虽然接受 `reasoning_effort`（8 个枚举值），但实测**不产生任何可观测效果**
// （8 轮配对实验的 reasoning_tokens 差值正负各半，纯随机），且连思考开关都不控制。
// 故档位 id 用 `on` / `off` 而不是 `high`：我们能表达的只有「开 / 关」这一个布尔维度，
// 叫「深度思考」会让用户以为还有别的档位可选。
const (
	// effortOn 是「开启思考」（`thinking:{type:'enabled'}`）。
	effortOn = "on"
	// effortOff 是「关闭思考」（`thinking:{type:'disabled'}`）。
	effortOff = "off"
)

// reasoningEfforts 是该模型可选的思考档位，**顺序 = 强度序（弱 → 强）**。
//
// 顺序不是「默认档排第一」：宿主按该数组的**展示顺序**渲染档位轴，把默认档 `on`
// 放最前会让「开启」落在轴的最左（左强右弱）。
var reasoningEfforts = []string{effortOff, effortOn}

// defaultEffort 是默认档位 = `on`。
//
// 依据：实测「不发参数」与「显式 enabled」的思考量等价，即**服务端默认就是开启**，
// 故标成 `on` 是如实描述而不是我们强行改变行为。
var defaultEffort = effortOn

// defaultEffortFor 从已声明的档位里挑出默认档：preferred 在列表内则使用它，
// 否则回退到语义上的「开启」（`effortOn`），与数组顺序解耦。
func defaultEffortFor(declared []string, preferred string) string {
	for _, id := range declared {
		if id == preferred {
			return preferred
		}
	}
	return effortOn
}

// reasoningInfo 返回小浣熊模型的思考档位切片副本与默认档。
// 所有模型统一声明 [off, on]（与 `extra_body.thinking.type` 唯一有效通道一致），
// 默认档为 `on`（实测与服务端默认行为等价）。
func reasoningInfo() ([]string, string) {
	efforts := make([]string, len(reasoningEfforts))
	copy(efforts, reasoningEfforts)
	return efforts, defaultEffortFor(reasoningEfforts, defaultEffort)
}

// 凭据与手机号的加密常量。
const (
	// phoneCipherSecret 是手机号传输层加密密钥。
	//
	// ⚠️ 这是**公开常量**（客户端把它硬编码在前端 bundle 里），只用于防止手机号明文
	// 出现在日志/代理里，**不是安全边界**。
	phoneCipherSecret = "senseraccoon2023"
	// phoneCipherKeyBytes 是 AES-128 的密钥长度（16 字节，写成 aes-256 会因长度不足抛错）。
	phoneCipherKeyBytes = 16
	// phoneIVBytes 是 CFB 模式的 IV 长度。
	phoneIVBytes = 16
)

// 扫码票据与设备身份常量。
const (
	// qrTicketMaxExpirySec 是票据有效期上界（服务端给超过 1 小时按 1 小时算）。
	qrTicketMaxExpirySec = 3600
	// qrPollMinIntervalSec 是轮询间隔下界（官方前端夹到 1 秒，照抄以免服务端给 0 时页面空转）。
	qrPollMinIntervalSec = 1
	// qrPollMaxIntervalSec 是轮询间隔上界。
	qrPollMaxIntervalSec = 60
	// authorizeStateBytes 是回环授权的 CSRF state 字节数（64 位小写 hex）。
	authorizeStateBytes = 32
	// authorizeCallbackMaxLength 是回调 URL 的总长度上限。
	//
	// 取 4096 而不是官方的 8192：Node 的 maxHeaderSize 8192 在 URL 长到约 8160 时
	// 就会先回 431，写 8192 等于一条永远走不到的死代码。4096 既真的在 431 之前，
	// 又远高于任何正常回调长度。
	authorizeCallbackMaxLength = 4096
	// authorizeCodeMaxLength 是单枚授权码的长度上限。
	authorizeCodeMaxLength = 4096
)

// tokenPattern 抹掉长令牌串（裸 JWT 与长随机串）。
var tokenPattern = regexp.MustCompile(`[A-Za-z0-9_-]{16,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}|[A-Za-z0-9_.-]{24,}`)

// Options 配置 Provider 的可注入依赖；零值即为生产默认值。
type Options struct {
	// HTTPClient 为空时使用本包内置的流式友好客户端（不设总超时，由 Context 控制）。
	HTTPClient *http.Client
	// Now 为空时取 time.Now，仅用于测试注入与时间计算。
	Now func() time.Time
	// OpenBrowser 为空时调用 browser.OpenURL 打开系统默认浏览器。
	OpenBrowser func(rawURL string) error
	// LoginTimeout 是扫码登录的总时长，非正数取 5 分钟。
	LoginTimeout time.Duration
	// PollInterval 是轮询间隔兜底，非正数取 2 秒。
	PollInterval time.Duration
	// CatalogTTL 是模型目录缓存时长，非正数取 5 分钟。
	CatalogTTL time.Duration
	// Budget 为空时使用进程内默认的调用预算（不落盘）。
	Budget *CallBudget
}

// Provider 是 Raccoon 渠道适配器，实现 core.Provider。
//
// 实例除目录缓存、模型元数据映射与调用预算外无状态；凭据由参数传入，故同一实例
// 可并发处理多个账号。
type Provider struct {
	httpClient   *http.Client
	now          func() time.Time
	openBrowser  func(rawURL string) error
	loginTimeout time.Duration
	pollInterval time.Duration
	catalog      *core.ModelCatalogCache
	budget       *CallBudget

	mu     sync.Mutex
	models map[string]modelMeta
	// confirmed 记录已做过业务会话确认的 access_token。
	//
	// ⚠️ 用 **token 本身** 作键、不用账号 id：续期后 token 变了就必须重新确认，
	// 而账号 id 不变 —— 拿 id 去重会跳过续期后的必要确认。
	confirmed map[string]struct{}
}

// NewProvider 创建 Raccoon 渠道适配器；返回实例可直接注册进 core.Registry。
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
	interval := opts.PollInterval
	if interval <= 0 {
		interval = defaultQrPollInterval
	}
	budget := opts.Budget
	if budget == nil {
		budget = NewCallBudget(CallBudgetOptions{Now: nowFn})
	}
	return &Provider{
		httpClient:   client,
		now:          nowFn,
		openBrowser:  open,
		loginTimeout: timeout,
		pollInterval: interval,
		catalog:      core.NewModelCatalogCache(opts.CatalogTTL),
		budget:       budget,
		models:       make(map[string]modelMeta),
		confirmed:    make(map[string]struct{}),
	}
}

// ID 返回渠道标识。
func (p *Provider) ID() string { return providerID }

// 编译期断言：Provider 必须始终满足 core.Provider 契约（接口变更在此处即报错）。
var _ core.Provider = (*Provider)(nil)

// DisplayName 返回渠道展示名。
func (p *Provider) DisplayName() string { return displayName }

// Login 执行浏览器授权登录并返回加密前的凭据正文。
func (p *Provider) Login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	return p.login(ctx, onProgress)
}

// Refresh 用 refresh_token 静默续期。
func (p *Provider) Refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.refresh(ctx, acc, cred)
}

// ProbeQuota 查询积分余额与调用预算信息。
func (p *Provider) ProbeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.probeQuota(ctx, acc, cred)
}

// ListModels 拉取远端模型目录，失败时回落到内置兜底表。
func (p *Provider) ListModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.listModels(ctx, acc, cred)
}

// Stream 发起一次 OpenAI 兼容流式对话。
func (p *Provider) Stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.stream(ctx, acc, cred, req)
}

// markModels 记录最近一次成功目录的模型元数据（图片能力与输出上限）。
func (p *Provider) markModels(entries []modelMeta) {
	next := make(map[string]modelMeta, len(entries))
	for _, entry := range entries {
		if entry.ID != "" {
			next[entry.ID] = entry
		}
	}
	p.mu.Lock()
	p.models = next
	p.mu.Unlock()
}

// supportsImage 判断该模型是否支持图片输入（默认支持，只禁黑名单里的纯文本模型）。
func (p *Provider) supportsImage(modelID string) bool {
	return supportsImage(modelID)
}

// maxConfirmedTokens 限制进程内已确认令牌去重集合的最大容量，兜底防无界增长。
const maxConfirmedTokens = 1024

// markConfirmed 记录一次成功的业务会话确认。
func (p *Provider) markConfirmed(token string) {
	if token == "" {
		return
	}
	p.mu.Lock()
	if len(p.confirmed) >= maxConfirmedTokens {
		nowMs := p.now().UnixMilli()
		for tok := range p.confirmed {
			if exp := jwtExpiresAtMs(tok); exp > 0 && exp <= nowMs {
				delete(p.confirmed, tok)
			}
		}
		if len(p.confirmed) >= maxConfirmedTokens {
			clear(p.confirmed)
		}
	}
	p.confirmed[token] = struct{}{}
	p.mu.Unlock()
}

// isConfirmed 判断该令牌是否已成功确认过。
func (p *Provider) isConfirmed(token string) bool {
	p.mu.Lock()
	_, ok := p.confirmed[token]
	p.mu.Unlock()
	return ok
}

// ForgetConfirmed 清除某个令牌的确认记录（凭据被替换或登出时调用）。
//
// 续期换到新令牌后，旧令牌的确认记录已无意义；清理它可让进程内去重集合不随
// 长时间运行的进程无界增长。
func (p *Provider) ForgetConfirmed(token string) {
	if token == "" {
		return
	}
	p.mu.Lock()
	delete(p.confirmed, token)
	p.mu.Unlock()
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

// redactSecrets 抹掉文本里的令牌，供错误信息与日志复用。
func redactSecrets(text string) string {
	return tokenPattern.ReplaceAllString(text, "[已隐藏]")
}

// truncateRunes 按字符（而非字节）截断文本，不会切断中文。
func truncateRunes(s string, maxRunes int) string {
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes])
}

// sleepCtx 等待指定时长，可被 ctx 取消。
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// resolveRateLimitCooldown 决定 429 限流的冷却时长：至少 3 小时；服务端
// `Retry-After` 更长时以它为准（封顶 24 小时，防畸形超大值把账号锁死）。
func resolveRateLimitCooldown(retryAfter time.Duration) time.Duration {
	value := retryAfter
	if value < rateLimitCooldown {
		value = rateLimitCooldown
	}
	if value > retryAfterMax {
		value = retryAfterMax
	}
	return value
}

// buildEndpoint 拼接 apiBase 与前缀/路径。
func buildEndpoint(prefix, path string) string {
	return apiBase + prefix + path
}

// itoa 是 strconv.Itoa 的薄封装（避免与 fmt 混用导致不一致）。
func itoa(value int) string {
	return strconv.Itoa(value)
}
