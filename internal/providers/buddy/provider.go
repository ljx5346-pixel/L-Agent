// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy-auth.ts。
package buddy

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 目录缓存的缺省有效期。
const (
	// catalogSuccessTTL 是远端模型目录的成功缓存时长：目录变更频率以天计，
	// 且每次拉取要打两个端点，故不宜频繁刷新。
	catalogSuccessTTL = 10 * time.Minute
	// catalogFailureTTL 是拉取失败后的短缓存时长：失败多为上游抖动，
	// 缓存过久会让模型选择器长期停在兜底目录上。
	catalogFailureTTL = 15 * time.Second
	// defaultLoginTimeout 是登录轮询的缺省总超时。
	defaultLoginTimeout = 5 * time.Minute
)

// Options 配置渠道适配器的可注入部分；零值表示全部取缺省实现。
//
// 单独成结构是为了让两个产品共用同一套协议代码：产品差异全部来自 product，
// 本结构只承载运行环境（HTTP 客户端、浏览器拉起、时钟）替换。
type Options struct {
	// HTTPClient 为空时使用内置客户端。
	HTTPClient *http.Client
	// OpenBrowser 为空时使用系统默认浏览器；返回的 error 只用于诊断，
	// 拉起失败不会中断登录（用户仍可复制链接手动打开）。
	OpenBrowser func(rawURL string) error
	// Now 为空时使用 time.Now。
	Now func() time.Time
	// LoginTimeout 是登录轮询总超时，缺省 5 分钟。
	LoginTimeout time.Duration
	// PollInterval 是登录态轮询间隔，缺省 1 秒。
	PollInterval time.Duration
}

// provider 是 buddy / workbuddy 两个渠道的共用实现。
//
// 两个实例各持一份 product 与各自的目录缓存，互不干扰；协议代码只读 product，
// 不按产品 id 分支，避免同一语义出现两套判据。
type provider struct {
	product      product
	http         *http.Client
	now          func() time.Time
	openBrowser  func(rawURL string) error
	loginTimeout time.Duration
	pollEvery    time.Duration
	// sessionKey 是外发请求的 prompt_cache_key：每个渠道实例一个值，该渠道的所有
	// 账号与请求共用，服务端据此启用前缀缓存（缺它则命中恒为 0，费用差约 17 倍）。
	sessionKey string

	modelsMu    sync.Mutex
	modelsCache map[string]cachedCatalog
	// remoteMeta 是最近一次目录拉取得到的逐模型元数据（思考档位与输出上限）。
	// 请求构造读它：远端声明的档位才允许发，否则服务端按非法参数直接 400。
	remoteMeta map[string]remoteModel
}

// cachedCatalog 是一条账号维度的模型目录缓存。
type cachedCatalog struct {
	models  []core.ModelInfo
	at      time.Time
	ttl     time.Duration
	failure bool
}

// NewBuddyProvider 创建 Buddy（中国版 CodeBuddy）渠道适配器。
func NewBuddyProvider(opts Options) core.Provider {
	return newProvider(buddyProduct(), opts)
}

// NewWorkbuddyProvider 创建 Workbuddy（国际版 WorkBuddy AI）渠道适配器。
func NewWorkbuddyProvider(opts Options) core.Provider {
	return newProvider(workbuddyProduct(), opts)
}

// newProvider 按产品配置装配适配器。
func newProvider(p product, opts Options) *provider {
	client := opts.HTTPClient
	if client == nil {
		client = newHTTPClient()
	}
	openBrowser := opts.OpenBrowser
	if openBrowser == nil {
		openBrowser = browser.OpenURL
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	timeout := opts.LoginTimeout
	if timeout <= 0 {
		timeout = defaultLoginTimeout
	}
	pollEvery := opts.PollInterval
	if pollEvery <= 0 {
		pollEvery = loginPollInterval
	}
	return &provider{
		product:      p,
		http:         client,
		now:          now,
		openBrowser:  openBrowser,
		loginTimeout: timeout,
		pollEvery:    pollEvery,
		sessionKey:   randomUUID(),
		modelsCache:  make(map[string]cachedCatalog),
		remoteMeta:   make(map[string]remoteModel),
	}
}

// ID 返回渠道唯一标识。
func (p *provider) ID() string {
	return p.product.ID
}

// DisplayName 返回界面展示的渠道名称。
func (p *provider) DisplayName() string {
	return p.product.DisplayName
}

// Login 执行交互式登录流程，经 onProgress 推送步骤化进度。
func (p *provider) Login(ctx context.Context, onProgress core.ProgressFunc) (*core.LoginResult, error) {
	return p.login(ctx, onProgress)
}

// Refresh 使用既有凭据执行静默续期。
func (p *provider) Refresh(ctx context.Context, acc store.ProviderAccount,
	cred core.Credential) (*core.RefreshResult, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.refresh(ctx, acc, cred)
}

// ProbeQuota 探测指定账号当前额度与可用状态。
func (p *provider) ProbeQuota(ctx context.Context, acc store.ProviderAccount,
	cred core.Credential) (*core.QuotaInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.probeQuota(ctx, acc.ID, cred)
}

// ListModels 返回指定账号可访问的模型目录，带账号维度的短时缓存。
//
// 缓存挂在账号上而不是渠道上：不同账号（尤其企业版与个人版）下发的模型集合不同，
// 共用一份缓存会把一个账号的目录当成所有人的真相。
func (p *provider) ListModels(ctx context.Context, acc store.ProviderAccount,
	cred core.Credential) ([]core.ModelInfo, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	key := firstNonEmpty(acc.ID, defaultCacheKey)

	p.modelsMu.Lock()
	cached, ok := p.modelsCache[key]
	p.modelsMu.Unlock()
	if ok && p.now().Sub(cached.at) < cached.ttl {
		return cloneModels(cached.models), nil
	}

	models, err := p.listModels(ctx, cred)
	if err != nil {
		// 失败也写短缓存：模型选择器每次打开都会拉目录，不缓存会让一次上游抖动
		// 变成持续的重试风暴。
		p.storeCatalog(key, nil, catalogFailureTTL, true)
		return nil, err
	}
	p.storeCatalog(key, cloneModels(models), catalogSuccessTTL, false)
	return models, nil
}

// InvalidateModels 清空目录缓存（凭据变化或用户手动刷新时调用）；accountID 为空表示全清。
func (p *provider) InvalidateModels(accountID string) {
	p.modelsMu.Lock()
	if accountID == "" {
		p.modelsCache = make(map[string]cachedCatalog)
	} else {
		delete(p.modelsCache, accountID)
	}
	p.modelsMu.Unlock()
}

// Stream 使用指定账号凭据发起一次流式对话请求。
func (p *provider) Stream(ctx context.Context, acc store.ProviderAccount, cred core.Credential,
	req llm.ChatRequest) (llm.Stream, error) {
	ctx = core.WithAccountProxy(ctx, acc.ProxyURL)
	return p.stream(ctx, acc, cred, req)
}

// defaultCacheKey 是账号 id 为空时使用的缓存键。
const defaultCacheKey = "_default"

// storeCatalog 写入目录缓存。
func (p *provider) storeCatalog(accountKey string, models []core.ModelInfo, ttl time.Duration, failure bool) {
	p.modelsMu.Lock()
	p.modelsCache[accountKey] = cachedCatalog{models: models, at: p.now(), ttl: ttl, failure: failure}
	p.modelsMu.Unlock()
}

// cloneModels 复制模型清单，避免调用方原地修改缓存内容。
func cloneModels(models []core.ModelInfo) []core.ModelInfo {
	if models == nil {
		return nil
	}
	out := make([]core.ModelInfo, len(models))
	copy(out, models)
	for i := range out {
		if out[i].InputModalities != nil {
			modalities := make([]string, len(out[i].InputModalities))
			copy(modalities, out[i].InputModalities)
			out[i].InputModalities = modalities
		}
	}
	return out
}
