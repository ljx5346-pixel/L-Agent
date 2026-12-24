// Package qwenwork 实现千问办公（Qwenwork）渠道适配器。
//
// 千问办公是 Qoder 中国版的换皮产品，**只共用账号体系**（登录、续期、用户信息）
// 与模型目录，推理与积分是独立实现。协议要点如下（翻译/取证自 JetHub 的
// docs/agent-notes/providers-qwenwork.md、src/qwenwork-mint.ts、
// src/qwenwork-adapter.ts、src/qoder.ts、src/qoder-catalog.ts 与 src/qoder-credits.ts）：
//
//   - 登录：设备码 + PKCE，授权页、轮询、续期全部在 https://gateway.qwenwork.cn；
//     所有 gateway 请求都带 `X-QwenWork-*` 头族（与官方客户端一致）。
//   - 推理：两步协议。先 `POST /api/desktop-sessions` 用**账号**凭据换会话密钥，
//     再用该密钥打 `{base_url}/v1/chat/completions`（标准 OpenAI SSE）。
//     `base_url` 由服务端下发（实测 api9.qwenwork.cn），**不得写死**，只校验是 https
//     且可解析 —— 域名会随服务端调度变化。
//   - 会话密钥状态机：无缓存或距过期不足安全余量走必需 mint；寿命过半走提前续换，
//     续换失败继续用旧密钥并在 30 秒内不再试；同账号并发合并成一次 mint；
//     过期时刻用 `now + ttl_ms`（相对量）而非 `expires_at_ms`（绝对量），避免本机时钟
//     偏差导致每个请求都重换。
//   - 积分：走 `GET /api/v1/adapter/user/wallets`（/sash/ 对该产品真机 404），
//     一个钱包 = 一个积分包，`remaining = total = balance`（上游只给余额，不编造总额）。
//   - 429 是短背压不是额度用尽：实测约 33 秒恢复、响应头无 retry-after，
//     故同账号退避重试优先于换号。
//
// 本包只依赖 internal/llm、internal/store、internal/providers/core 与
// internal/providers/browser，不依赖 internal/core 与 internal/daemon；
// 也**不**依赖 internal/providers/codearts，不额外暴露 qoder 渠道。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package qwenwork

import (
	"context"
	"net/http"
	"regexp"
	"runtime"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// secretTokenPattern 与 bearerPattern 用于把凭据原文从日志与错误信息里抹掉。
var (
	secretTokenPattern = regexp.MustCompile(`sk-mm-v1\.[A-Za-z0-9._~+/=-]+`)
	bearerPattern      = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/=-]{8,}`)
)

// providerID 是千问办公的渠道标识，与 core.ProviderQwenwork 取值一致。
const providerID = "qwenwork"

// displayName 是界面展示用的渠道名称。
const displayName = "千问办公 (Qwenwork)"

// 协议端点与产品常量（取证自 QoderWork 2.0.1 逆向与本机运行日志）。
const (
	// gatewayBase 是授权页、轮询、续期与开放接口的共同域名。
	gatewayBase = "https://gateway.qwenwork.cn"
	// deviceSelectPath 是设备码授权页路径（挂 gatewayBase）。
	deviceSelectPath = "/device/selectAccounts"
	// pollPath 是设备码轮询路径（挂 gatewayBase）。
	pollPath = "/api/v1/deviceToken/poll"
	// refreshPath 是设备码续期路径（挂 gatewayBase）。
	refreshPath = "/api/v1/deviceToken/refresh"
	// userInfoPath 是用户信息路径（挂 gatewayBase），用于补昵称。
	userInfoPath = "/api/v1/userinfo"
	// mintPath 是会话密钥端点路径（挂 gatewayBase）。
	mintPath = "/api/desktop-sessions"
	// modelListPath 是模型目录端点路径（挂 gatewayBase）。
	modelListPath = "/api/v2/model/list?Encode=1"
	// walletsPath 是积分钱包端点路径（挂 gatewayBase）。
	walletsPath = "/api/v1/adapter/user/wallets"
	// chatPath 是推理路径，拼在会话密钥响应下发的 base_url 之后。
	chatPath = "/v1/chat/completions"
	// clientID 是千问办公的 OAuth client_id（产品常量，允许出现在代码里）。
	clientID = "e883ade2-e6e3-4d6d-adf7-f92ceff5fdcb"
	// redirectURI 是授权页的回跳协议；设备码流程并不真的接收它，只是照抄官方参数。
	redirectURI = "qwenwork-cn://"
	// catalogScene 是模型目录的场景键：千问办公的模型只在 qwork 场景，
	// `chat` 场景恒为空。
	catalogScene = "qwork"
	// loginPageBase 与 loginPageBizVariant 是登录页包装参数（官方客户端先开 sign-in 页）。
	loginPageBase       = gatewayBase + "/users/sign-in"
	loginPageBizVariant = "qoderwork"
	// appVersion 是 `X-QwenWork-Version` 实测值；Release-Version 假定与之同值。
	appVersion = "2.0.1"
)

// 登录与轮询参数（对齐官方客户端常量）。
const (
	// loginTimeout 是等待用户完成授权的总时长（源码 5 分钟）。
	loginTimeout = 5 * time.Minute
	// pollInterval 是设备码轮询间隔（源码 1 秒）。
	pollInterval = 1 * time.Second
	// pollMaxFailures 是轮询连续网络失败上限；本实现放宽到 5 以容忍抖动。
	pollMaxFailures = 5
	// requestTimeout 是单次 HTTP 请求预算。
	requestTimeout = 30 * time.Second
	// catalogTTL 是模型目录缓存时长。
	catalogTTL = 5 * time.Minute
	// maxResponseBytes 限制单次非流式响应体读取上限。
	maxResponseBytes = 8 << 20
	// maxOutputTokens 是单次请求的输出上限兜底值；无档位模型不传 reasoning_effort。
	maxOutputTokens = 65_536
)

// Options 配置 Provider 的可注入依赖；零值即为生产默认值。
type Options struct {
	// HTTPClient 为空时使用本包内置的流式友好客户端。
	HTTPClient *http.Client
	// Now 为空时取 time.Now，仅用于测试注入与时间计算。
	Now func() time.Time
	// OpenBrowser 为空时调用 browser.OpenURL 打开系统默认浏览器。
	OpenBrowser func(rawURL string) error
	// LoginTimeout 是等待用户完成授权的总时长，非正数取 5 分钟。
	LoginTimeout time.Duration
	// PollInterval 是设备码轮询间隔，非正数取 1 秒。
	PollInterval time.Duration
}

// Provider 是千问办公渠道适配器，实现 core.Provider。
//
// 实例持有会话密钥缓存与 in-flight 合并表，生命周期应与账号池一致；凭据本身不驻留
// 在结构体内，每个调用由参数传入，故同一实例可并发处理多个账号。
type Provider struct {
	httpClient   *http.Client
	now          func() time.Time
	openBrowser  func(rawURL string) error
	loginTimeout time.Duration
	pollInterval time.Duration
	catalog      *core.ModelCatalogCache
	sessions     *sessionManager
}

// NewProvider 创建千问办公渠道适配器。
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
		interval = pollInterval
	}
	p := &Provider{
		httpClient:   client,
		now:          nowFn,
		openBrowser:  open,
		loginTimeout: timeout,
		pollInterval: interval,
		catalog:      core.NewModelCatalogCache(catalogTTL),
	}
	p.sessions = newSessionManager(p.now)
	return p
}

// ID 返回渠道标识。
func (p *Provider) ID() string { return providerID }

// 编译期断言：Provider 必须始终满足 core.Provider 契约（接口变更在此处即报错）。
var _ core.Provider = (*Provider)(nil)

// DisplayName 返回渠道展示名。
func (p *Provider) DisplayName() string { return displayName }

// Login 执行设备码授权流程并返回加密前的凭据正文。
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

// ProbeQuota 查询 wallets 积分余额。
func (p *Provider) ProbeQuota(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) (*core.QuotaInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.probeQuota(ctx, acc, cred)
}

// ListModels 拉取 qwork 场景的远端模型目录，失败时回落到内置表。
func (p *Provider) ListModels(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
) ([]core.ModelInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.listModels(ctx, acc, cred)
}

// Stream 先 mint 会话密钥，再打 OpenAI 兼容流式端点。
func (p *Provider) Stream(
	ctx context.Context,
	acc store.ProviderAccount,
	cred core.Credential,
	req llm.ChatRequest,
) (llm.Stream, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.stream(ctx, acc, cred, req)
}

// extraHeaders 返回官方客户端所有 gateway 请求都带的 `X-QwenWork-*` 头族。
//
// 真机实测 mint 请求不带这族头照样回 201，但实现仍全带（与官方客户端一致，
// 属保守选择）。`Build` / `Channel` / `App-Mode` 的真值未取到，是占位猜测值。
func extraHeaders() map[string]string {
	return map[string]string{
		"X-QwenWork-Version":         appVersion,
		"X-QwenWork-Release-Version": appVersion,
		"X-QwenWork-Build":           "0",
		"X-QwenWork-Platform":        platformName(),
		"X-QwenWork-Arch":            runtime.GOARCH,
		"X-QwenWork-Channel":         "stable",
		"X-QwenWork-App-Mode":        "desktop",
	}
}

// platformName 返回官方客户端的平台口径：win32 → win、darwin → mac，其余原样。
func platformName() string {
	switch runtime.GOOS {
	case "windows":
		return "win"
	case "darwin":
		return "mac"
	default:
		return runtime.GOOS
	}
}

// applyExtraHeaders 把产品头族写进请求头（不覆盖已存在的 Authorization 等业务头）。
func applyExtraHeaders(req *http.Request) {
	for k, v := range extraHeaders() {
		req.Header.Set(k, v)
	}
}

// redactSecrets 抹掉文本里可能出现的凭据与会话密钥，供错误信息复用。
//
// 会话密钥形如 `sk-mm-v1.…`；`Bearer <长串>` 一并替换。日志与错误里不得出现原文。
func redactSecrets(text string) string {
	out := secretTokenPattern.ReplaceAllString(text, "sk-mm-v1.[已隐藏]")
	out = bearerPattern.ReplaceAllString(out, "Bearer [已隐藏]")
	return out
}
