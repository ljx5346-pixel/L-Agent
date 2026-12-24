// Package codearts 实现华为云 CodeArts（码道）渠道适配器。
//
// 本包实现 internal/providers/core 的 Provider 接口，协议要点如下
// （翻译/取证自 JetHub 的 docs/agent-notes/providers-codearts.md、src/oauth.ts、
// src/login.ts、src/models.ts、src/codearts-credits.ts 与 src/llm-adapter.ts）：
//
//   - 登录：华为云 IAM portal 授权 + PKCE（code_challenge_method 固定 "SHA-256"，
//     非 RFC 缩写 S256），授权回调落在本机回环端口（端口 ≥ 10000，低端口会被
//     portal 拒绝）；授权码向 STS /v1/oauth2/tokens 换取 AK/SK/security_token，
//     该请求必须带 DPoP（ES256）证明，`iat` 需回退 60 秒，否则本机时钟偏快会让
//     STS 以「DPoP proof issued in the future」拒绝整个登录。
//   - 续期：华为 STS 的 refresh_token **一次性轮换**，用一次即作废；`STS5.1806`
//     （已被消费）与 `invalid_grant` 必须归终态，否则账号会静默停在「可续期」上
//     反复失败，直到用户主动查额度才暴露。
//   - 请求签名：SDK-HMAC-SHA256。`Agent-Type` / `X-Language` 必须在签名**之后**
//     追加，进入 canonical request 会得到 401 APIG.0301 验签失败（实测）。
//   - 目录：`/v1/model/builtin` 与 opengw `gateway/config` 两个端点都**不下发**
//     上下文窗口，窗口取本包静态表，查不到时用具名兜底 524288（取偏小一侧：
//     偏小只是偏早压缩，偏大会让未知模型直接上游溢出）。
//   - 推理：OpenAI 兼容 SSE，推理内容在 `delta.reasoning_content`；单次输出上限
//     必须自行钳制，后端默认上限会把长工具参数截断成非法 JSON。
//
// 本包只依赖 internal/llm、internal/store、internal/providers/core 与
// internal/providers/browser，不依赖 internal/core 与 internal/daemon。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package codearts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// providerID 是 CodeArts 渠道标识，与 core.ProviderCodearts 取值一致。
const providerID = "codearts"

// displayName 是界面展示用的渠道名称。
const displayName = "CodeArts"

// 协议端点与常量；host 与路径均取自 JetHub 的实测记录，不做域名回退推断。
const (
	// stsTokenEndpoint 是华为云 STS 的 OAuth 令牌端点（授权码与续期共用）。
	stsTokenEndpoint = "https://sts.cn-north-4.myhuaweicloud.com/v1/oauth2/tokens"
	// oauthClientID 是 CodeArts Agent 的 OAuth client_id（即其 URI scheme）。
	oauthClientID = "codearts-agent"
	// oauthRedirectPath 是本地回环回调路径，与授权请求的 redirect_uri 必须逐字一致。
	oauthRedirectPath = "/oauth/callback"
	// portalAuthorizeBase 是新式 IAM OAuth 的授权端点。
	portalAuthorizeBase = "https://codearts.huaweicloud.com/portal/authorize"
	// portalLoginBase 是授权完成后的结果页，换取成功与否都会跳过去。
	portalLoginBase = "https://codearts.huaweicloud.com/portal/login"
	// loginPluginName 与 loginPluginVersion 是 portal 期望的插件名与版本（逆向常量）。
	loginPluginName    = "snap_AIIDE"
	loginPluginVersion = "5.2.0"
	// oauthTheme 是授权页主题（2 = Dark），locale 与界面语言对齐。
	oauthTheme  = "2"
	oauthLocale = "zh-cn"
	// snapEngineURL 是 snap-access 网关基址，额度与常规模型目录都在此域。
	snapEngineURL = "https://snap-access.cn-north-4.myhuaweicloud.com"
	// snapModelBuiltinURL 是常规模型目录端点（Agent-Type 路由必需）。
	snapModelBuiltinURL = snapEngineURL + "/v1/model/builtin"
	// packageInfoPath 是账户/套餐与积分明细端点。
	packageInfoPath = "/snap-manager/v1/statistics/plugin"
	// gatewayConfigURL 是 opengw 的 benefit 模型清单端点，也是 `maas_type` 的唯一权威来源。
	gatewayConfigURL = "https://opengw.developer.huaweicloud.com/api/v1/gateway/config"
	// chatAPIBase 是推理端点前缀，实际路径再拼 `/chat/completions`。
	chatAPIBase = snapEngineURL + "/api/v2"
	// signExtraAgentType 与 signExtraLanguage 是签名后追加的业务头，不参与签名计算。
	signExtraAgentType = "PromptCenter"
	signExtraLanguage  = "zh-cn"
)

// 请求预算：token 端点较慢（与真实插件一致取 60 秒），其余读接口 30 秒。
const (
	defaultTokenTimeout       = 60 * time.Second
	defaultRequestTimeout     = 30 * time.Second
	defaultLoginTimeout       = 180 * time.Second
	defaultMaxResponseBytes   = 8 << 20
	minCallbackPort           = 10_000
	defaultCallbackPortStart  = 18_080
	defaultCallbackPortCount  = 20
	dpopIatSkewBackoffSeconds = 60
)

// Options 配置 Provider 的可注入依赖；零值即为生产默认值。
type Options struct {
	// HTTPClient 为空时使用本包内置的流式友好客户端（不设总超时，由 Context 控制）。
	HTTPClient *http.Client
	// Now 为空时取 time.Now，仅用于测试注入与时间戳计算。
	Now func() time.Time
	// OpenBrowser 为空时调用 browser.OpenURL 打开系统默认浏览器。
	OpenBrowser func(rawURL string) error
	// LoginTimeout 是等待用户完成浏览器授权的总时长，非正数取 180 秒。
	LoginTimeout time.Duration
	// CallbackPorts 是回环回调端口候选列表；为空时从 18080 起取 20 个。
	// 真实插件要求端口 ≥ 10000，故本包不接受低于该值的候选。
	CallbackPorts []int
	// CatalogTTL 是模型目录缓存时长，非正数取 5 分钟。
	CatalogTTL time.Duration
}

// Provider 是 CodeArts 渠道适配器，实现 core.Provider。
//
// 实例除目录缓存与 benefit 模型集合外无状态，可并发调用；benefit 集合由最近一次
// 成功的 gateway/config 目录拉取写入，仅用于决定推理请求是否签入 `maas_type: benefit`。
type Provider struct {
	httpClient    *http.Client
	now           func() time.Time
	openBrowser   func(rawURL string) error
	loginTimeout  time.Duration
	callbackPorts []int
	catalog       *core.ModelCatalogCache

	mu            sync.Mutex
	benefitModels map[string]struct{}
}

// NewProvider 创建 CodeArts 渠道适配器；返回实例可直接注册进 core.Registry。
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
	loginTimeout := opts.LoginTimeout
	if loginTimeout <= 0 {
		loginTimeout = defaultLoginTimeout
	}
	ports := make([]int, 0, len(opts.CallbackPorts))
	for _, port := range opts.CallbackPorts {
		if port >= minCallbackPort && port <= 65535 {
			ports = append(ports, port)
		}
	}
	if len(ports) == 0 {
		for i := 0; i < defaultCallbackPortCount; i++ {
			ports = append(ports, defaultCallbackPortStart+i)
		}
	}
	return &Provider{
		httpClient:    client,
		now:           nowFn,
		openBrowser:   open,
		loginTimeout:  loginTimeout,
		callbackPorts: ports,
		catalog:       core.NewModelCatalogCache(opts.CatalogTTL),
		benefitModels: make(map[string]struct{}),
	}
}

// ID 返回渠道标识。
func (p *Provider) ID() string { return providerID }

// 编译期断言：Provider 必须始终满足 core.Provider 契约（接口变更在此处即报错）。
var _ core.Provider = (*Provider)(nil)

// DisplayName 返回渠道展示名。
func (p *Provider) DisplayName() string { return displayName }

// Login 执行华为云 IAM portal 授权流程并返回加密前的凭据正文。
func (p *Provider) Login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	return p.login(ctx, onProgress)
}

// Refresh 使用一次性 refresh_token 换取新的 AK/SK/security_token。
func (p *Provider) Refresh(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.RefreshResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.refresh(ctx, acc, cred)
}

// ProbeQuota 查询账户积分余额与套餐周期到期时刻。
func (p *Provider) ProbeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.probeQuota(ctx, acc, cred)
}

// ListModels 拉取 CodeArts 远端模型目录，失败时回落到内置静态表。
func (p *Provider) ListModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.listModels(ctx, acc, cred)
}

// Stream 发起一次流式对话，把上游 SSE 转成 llm.StreamEvent 序列。
func (p *Provider) Stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.stream(ctx, acc, cred, req)
}

// markBenefitModels 记录 gateway/config 下发的 benefit 模型集合；
// 传 nil 表示「确认无 benefit 模型」，用于清空陈旧集合（远端成功但列表为空是合法状态）。
func (p *Provider) markBenefitModels(ids []string) {
	next := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = struct{}{}
		}
	}
	p.mu.Lock()
	p.benefitModels = next
	p.mu.Unlock()
}

// isBenefitModel 判断该模型是否由远端 gateway/config 确认为 benefit 通道注册。
func (p *Provider) isBenefitModel(modelID string) bool {
	p.mu.Lock()
	_, ok := p.benefitModels[modelID]
	p.mu.Unlock()
	return ok
}

// sessionIDForAccount 返回稳定的推理会话标识，供上游前缀缓存与审计串联。
func sessionIDForAccount(accountID string) string {
	if accountID == "" {
		return "myagent-codearts"
	}
	return "myagent-codearts-" + accountID
}

// chatID 生成一次请求的随机标识，避免上游把并发请求当成同一条会话。
func chatID() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "myagent-chat"
	}
	return hex.EncodeToString(buf[:])
}
