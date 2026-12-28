package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/migrate"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/backup"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/buddy"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/codearts"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/gateway"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/qwenwork"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/raccoon"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/trae"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// providerService 装配渠道中心：6 家渠道适配器、账号池、续期调度、聚合通道、
// Token 账本与独立本地网关，并注册 M3 的全部 RPC 方法。
// 该服务同时是状态栏额度池与今日用量的数据源，字段组装见 services.go。
type providerService struct {
	d      *deps
	logger *slog.Logger
	status *statusService

	mu               sync.Mutex
	creds            store.CredentialStore
	pool             *core.Pool
	registry         *core.Registry
	scheduler        *core.RefreshScheduler
	engine           *aggregate.Engine
	ledger           *ledger.Service
	backup           *backup.Service
	gateway          *gateway.Server
	balancer         *core.SessionBalancer
	autoCheckin      *core.AutoCheckinScheduler
	settingsMu       sync.Mutex
	settings         api.ProvidersSettingsResult
	baseCtx          context.Context
	cancel           context.CancelFunc
	started          bool
	endpoints        *endpointService
	balanceRefreshMu sync.Mutex
	// catalogBroadcastMu 保护目录落地广播的去抖计时器，受 catalogBroadcastStopped 控制。
	catalogBroadcastMu      sync.Mutex
	catalogBroadcastTimer   *time.Timer
	catalogBroadcastStopped bool
}

// providersSettingsPath 是渠道中心全局开关的持久化文件路径。
func providersSettingsPath() string {
	return filepath.Join(paths.Home(), "provider-settings.json")
}

// autoCheckinStatePath 是每日自动签到当日记录的持久化文件路径。
func autoCheckinStatePath() string {
	return filepath.Join(paths.Home(), "auto-checkin.json")
}

// defaultProvidersSettings 返回全局开关默认值：会话均衡与自动签到默认开启，原生搜索默认关闭。
func defaultProvidersSettings() api.ProvidersSettingsResult {
	return api.ProvidersSettingsResult{
		SessionBalance:      true,
		AutoCheckin:         true,
		NativeSearch:        false,
		AutoCheckinExcluded: []string{},
	}
}

// loadProvidersSettings 读取持久化的全局开关；文件不存在或损坏时回落默认值。
func loadProvidersSettings() api.ProvidersSettingsResult {
	out := defaultProvidersSettings()
	raw, err := os.ReadFile(providersSettingsPath())
	if err != nil {
		return out
	}
	var stored struct {
		SessionBalance      *bool    `json:"sessionBalance"`
		AutoCheckin         *bool    `json:"autoCheckin"`
		NativeSearch        *bool    `json:"nativeSearch"`
		AutoCheckinExcluded []string `json:"autoCheckinExcluded"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		return out
	}
	if stored.SessionBalance != nil {
		out.SessionBalance = *stored.SessionBalance
	}
	if stored.AutoCheckin != nil {
		out.AutoCheckin = *stored.AutoCheckin
	}
	if stored.NativeSearch != nil {
		out.NativeSearch = *stored.NativeSearch
	}
	out.AutoCheckinExcluded = sanitizeExcludedProviders(stored.AutoCheckinExcluded)
	return out
}

// sanitizeExcludedProviders 去重、去空白并保留首次出现顺序。
func sanitizeExcludedProviders(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]struct{}, len(list))
	for _, item := range list {
		id := strings.TrimSpace(item)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

// saveProvidersSettings 原子写回全局开关文件。
func saveProvidersSettings(settings api.ProvidersSettingsResult) error {
	settings.AutoCheckinExcluded = sanitizeExcludedProviders(settings.AutoCheckinExcluded)
	raw, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	path := providersSettingsPath()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "provider-settings.*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// currentSettings 返回当前内存中的全局开关副本。
func (s *providerService) currentSettings() api.ProvidersSettingsResult {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	out := s.settings
	out.AutoCheckinExcluded = append([]string{}, s.settings.AutoCheckinExcluded...)
	return out
}

// newProviderService 创建渠道中心服务；状态栏数据源由 daemon 装配后注入。
func newProviderService(d *deps, status *statusService) *providerService {
	return &providerService{
		d:      d,
		logger: d.logger.With("module", "providers"),
		status: status,
	}
}

func (*providerService) Name() string { return "providers" }

// Start 装配渠道中心全部组件，按配置启动本地独立网关与后台静默续期调度器。
func (s *providerService) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	baseCtx, cancel := context.WithCancel(ctx)
	s.baseCtx = baseCtx
	s.cancel = cancel
	s.catalogBroadcastMu.Lock()
	s.catalogBroadcastStopped = false
	s.catalogBroadcastMu.Unlock()
	s.mu.Unlock()

	creds := store.NewCredentialStore(paths.Home())
	pool := core.NewPool(s.d.providers, creds)
	settings := loadProvidersSettings()
	balancer := core.NewSessionBalancer()
	balancer.SetEnabled(settings.SessionBalance)
	pool.SetSessionBalancer(balancer)
	registry := core.NewRegistry(pool, nil)
	// 选号实时读余额：注入后 ResolveAccount 按当前时刻现算临期/永久分桶，
	// 不再依赖账号元数据里可能几小时前的 quota_json 快照（对照 JetHub
	// buddy-balance-selector.ts「缓存原料、绝不冻结分类」）。缓存三档 TTL 与
	// JetHub balance-cache.ts 一致：成功 120s、失败 15s、陈旧兼顶 15m。
	pool.SetProviderLookup(registry, core.NewQuotaCache(core.QuotaCacheOptions{}))
	scheduler := core.NewRefreshScheduler(pool, registry, core.RefreshSchedulerOptions{
		OnLog: func(level, msg string) {
			if level == "warn" || level == "error" {
				s.logger.Warn("静默续期调度", "detail", msg)
			}
		},
	})
	registry.SetScheduler(scheduler)

	engine, err := aggregate.New(aggregate.Options{
		Registry: registry,
		Pool:     pool,
		Repo:     s.d.providers,
		// 路由追踪落盘：非阻塞队列 + 错误文本脱敏，落盘失败静默吞掉。
		OnTrace: aggregate.TraceRoute,
		// 目录落地广播：后台预热与后台刷新都是异步落地，不广播的话前端不会重读目录，
		// 用户必须自己再开一次选择器才能看到新模型（对照 JetHub aggregate-adapter.ts:1318-1324）。
		// 经去抖合并后发布与账号变动同一条 providers.changed 通知。
		OnCatalogLanded: func(string) { s.scheduleCatalogLandedBroadcast() },
	})
	if err != nil {
		cancel()
		return fmt.Errorf("装配聚合通道失败: %w", err)
	}

	ledgerSvc, err := ledger.New(ledger.Options{
		Repo: s.d.ledger,
		OnUpdated: func(u ledger.Update) {
			s.d.bus.Publish(api.TopicLedgerUpdated, api.LedgerUpdatedEvent{
				Day:   u.Day,
				Usage: toAPILedgerUsage(u.Today),
			})
			s.notifyStatus()
		},
		OnComm: func(e ledger.CommEntry) {
			s.d.bus.Publish(api.TopicLedgerComm, api.LedgerCommEvent{Item: toAPICommEntry(e)})
		},
		AccountName: func(ctx context.Context, accountID string) string {
			acc, getErr := s.d.providers.GetAccount(ctx, accountID)
			if getErr != nil {
				return ""
			}
			return acc.Nickname
		},
		CreditSnapshot: func(ctx context.Context, providers []string) (ledger.CreditSnapshot, error) {
			return s.creditSnapshot(ctx, providers)
		},
		// 任务启动时就要能确定要盯哪些渠道：分项表是运行后才写入的，等它就来不及采基线了
		// （对照 JetHub task-credits.ts 的 creditProvidersFor）。聚合渠道运行时才知道转发到谁，
		// 故按该会话模型的候选清单展开；取不到清单时回落已启用渠道，保证基线不空。
		CreditProviders: func(taskID string) []string {
			return s.creditProvidersForTask(taskID)
		},
		OnWarn: func(msg string, args ...any) { s.logger.Warn(msg, args...) },
	})
	if err != nil {
		cancel()
		return fmt.Errorf("装配 Token 账本失败: %w", err)
	}
	// 启动即淘汰超 90 天的历史日明细：长期不写入的库也不能无限增长。
	if pruned, pruneErr := ledgerSvc.PruneDailyTree(baseCtx); pruneErr != nil {
		s.logger.Warn("淘汰超期日明细失败", "err", pruneErr)
	} else if pruned > 0 {
		s.logger.Info("已淘汰超期日明细", "rows", pruned)
	}

	backupSvc, err := backup.New(pool)
	if err != nil {
		cancel()
		return fmt.Errorf("装配备份服务失败: %w", err)
	}

	cfg := s.d.cfg.Get()
	gw, err := gateway.New(gateway.Options{
		Config: cfg.Gateway,
		Engine: engine,
		Ledger: ledgerSvc,
		Logger: gateway.Logger{
			Info:  func(msg string) { s.logger.Info(msg) },
			Warn:  func(msg string) { s.logger.Warn(msg) },
			Error: func(msg string) { s.logger.Error(msg) },
		},
	})
	if err != nil {
		// 网关配置非法只降级：渠道中心其余能力仍可用，状态里带上失败原因。
		s.logger.Error("初始化本地网关失败", "err", err)
		gw = nil
	}

	// 账号池的状态变动经事件总线推给界面，续期与活动日志同时推送 provider.refresh_log。
	pool.SetHooks(core.PoolHooks{
		OnModelsChanged: func(string) { engine.InvalidateCatalogs(); s.publishProvidersChanged() },
		OnProviderChanged: func(provider string, _ bool) {
			s.logger.Info("渠道启停已更新", "provider", provider)
		},
		OnAccountAdded: func(acc store.ProviderAccount) {
			registry.InvalidateProviderModels(acc.Provider)
			engine.InvalidateCatalogs()
			s.publishProvidersChanged()
		},
		OnAccountUpdated: func(store.ProviderAccount) { s.publishProvidersChanged() },
		OnAccountDeleted: func(provider, _ string) {
			registry.InvalidateProviderModels(provider)
			engine.InvalidateCatalogs()
			s.publishProvidersChanged()
		},
		OnRefreshLog: func(entry store.RefreshLog) {
			s.d.bus.Publish(api.TopicRefreshLog, api.RefreshLogEvent{Item: toRefreshLogItem(entry)})
		},
	})

	s.mu.Lock()
	s.creds = creds
	s.pool = pool
	s.registry = registry
	s.scheduler = scheduler
	s.engine = engine
	s.ledger = ledgerSvc
	s.backup = backupSvc
	s.gateway = gw
	s.balancer = balancer
	s.started = true
	s.mu.Unlock()

	s.settingsMu.Lock()
	s.settings = settings
	s.settingsMu.Unlock()
	checkinScheduler := s.newAutoCheckinScheduler()
	s.mu.Lock()
	s.autoCheckin = checkinScheduler
	s.mu.Unlock()

	if err := registerAllProviders(registry); err != nil {
		s.logger.Warn("注册渠道适配器失败", "err", err)
	}

	// 状态栏的额度池与今日用量由本服务提供。
	if s.status != nil {
		s.status.RegisterSource(s)
	}

	scheduler.Start(baseCtx)
	// 每日自动签到调度器：启动 30 秒后检查当日是否已签到，失败时允许后续重试。
	// 冷启动目录预热与自动签到均异步执行，不阻塞渠道中心启动。
	checkinScheduler.Start(baseCtx)
	s.startCatalogPrewarm(baseCtx, engine)
	if cfg.Gateway.Enabled && gw != nil {
		if startErr := gw.Start(); startErr != nil {
			s.logger.Warn("本地网关启动失败，渠道中心其余能力仍可用", "err", startErr)
		}
	} else if !cfg.Gateway.Enabled {
		s.logger.Info("配置中未启用本地网关，跳过监听")
	}
	return nil
}

// newAutoCheckinScheduler 装配每日自动签到调度器：读取全局开关与排除列表，
// 遍历已启用且支持签到的渠道并复用 checkin 执行签到。
func (s *providerService) newAutoCheckinScheduler() *core.AutoCheckinScheduler {
	return core.NewAutoCheckinScheduler(core.AutoCheckinOptions{
		StatePath: autoCheckinStatePath(),
		Enabled: func() bool {
			return s.currentSettings().AutoCheckin
		},
		Excluded: func() []string {
			return s.currentSettings().AutoCheckinExcluded
		},
		ListProviders: func(ctx context.Context) ([]string, error) {
			s.mu.Lock()
			pool := s.pool
			s.mu.Unlock()
			if pool == nil {
				return nil, providerServiceUnavailable()
			}
			ids := make([]string, 0, len(core.SupportedProviders()))
			for _, id := range core.SupportedProviders() {
				if !core.SupportsDailyCheckin(id) {
					continue
				}
				enabled, err := pool.IsProviderEnabled(ctx, id)
				if err != nil {
					return nil, err
				}
				if !enabled {
					continue
				}
				accounts, err := pool.ListAccounts(ctx, id)
				if err != nil {
					return nil, err
				}
				for _, acc := range accounts {
					if acc.Enabled && acc.Status != store.AccountStatusDisabled {
						ids = append(ids, id)
						break
					}
				}
			}
			return ids, nil
		},
		Claim: func(ctx context.Context, provider string) core.AutoCheckinOutcome {
			res, err := s.checkin(ctx, api.ProvidersCheckinParams{Provider: provider})
			if err != nil {
				if core.IsUnsupportedCheckin(err.Error()) {
					return core.AutoCheckinOutcome{Success: false, Text: "无签到接口"}
				}
				return core.AutoCheckinOutcome{Success: false, Text: "出错：" + core.FriendlyHintOf(err)}
			}
			claimed, already, failed := 0, 0, 0
			for _, item := range res.Items {
				if item.Error != "" {
					failed++
					continue
				}
				if item.Claimed {
					claimed++
				} else if item.AlreadyClaimed {
					already++
				}
			}
			parts := make([]string, 0, 3)
			if claimed > 0 {
				parts = append(parts, fmt.Sprintf("%d 个领取成功", claimed))
			}
			if already > 0 {
				parts = append(parts, fmt.Sprintf("%d 个今天已领", already))
			}
			if failed > 0 {
				parts = append(parts, fmt.Sprintf("%d 个失败", failed))
			}
			if len(parts) == 0 {
				return core.AutoCheckinOutcome{Success: false, Text: "无可领"}
			}
			return core.AutoCheckinOutcome{Success: claimed+already > 0, Text: strings.Join(parts, "，")}
		},
		Log: func(level, message string) {
			if level == "warn" {
				s.logger.Warn("自动签到", "detail", message)
				return
			}
			s.logger.Info("自动签到", "detail", message)
		},
	})
}

// catalogPrewarmDelays 是冷启动有界目录预热的轮次间隔：
// 首轮立即执行，后续间隔 35s 与 75s 均大于目录缓存与失败冷却的 30 秒闸门。
var catalogPrewarmDelays = []time.Duration{0, 35 * time.Second, 75 * time.Second}

// startCatalogPrewarm 在 daemon 启动后异步执行有界目录预热（带 30 秒失败闸门，不阻塞启动）。
// 每轮对全部已注册渠道触发一次目录读取，单渠道失败只记日志不影响其余渠道。
func (s *providerService) startCatalogPrewarm(ctx context.Context, engine *aggregate.Engine) {
	if engine == nil {
		return
	}
	go func() {
		delay := catalogPrewarmDelays[0]
		for round := 0; round < len(catalogPrewarmDelays); round++ {
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
			if ctx.Err() != nil {
				return
			}
			warmCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := engine.Snapshot(warmCtx)
			cancel()
			if err != nil && ctx.Err() == nil {
				s.logger.Warn("冷启动目录预热失败", "round", round+1, "err", err)
			}
			if round+1 < len(catalogPrewarmDelays) {
				delay = catalogPrewarmDelays[round+1]
			}
		}
	}()
}

// registerAllProviders 按缺省卡片顺序注册本轮 6 家渠道适配器。
func registerAllProviders(registry *core.Registry) error {
	adapters := []core.Provider{
		buddy.NewWorkbuddyProvider(buddy.Options{}),
		buddy.NewBuddyProvider(buddy.Options{}),
		qwenwork.NewProvider(qwenwork.Options{}),
		trae.NewProvider(trae.Options{}),
		codearts.NewProvider(codearts.Options{}),
		raccoon.NewProvider(raccoon.Options{}),
	}
	var firstErr error
	for _, adapter := range adapters {
		if err := registry.Register(adapter); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("注册渠道 %s: %w", adapter.ID(), err)
		}
	}
	return firstErr
}

// Stop 按逆序优雅停止：本地网关 → 续期调度器 → 进行中的登录任务。
func (s *providerService) Stop(ctx context.Context) error {
	s.mu.Lock()
	if !s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = false
	gw, scheduler, registry, cancel := s.gateway, s.scheduler, s.registry, s.cancel
	autoCheckin := s.autoCheckin
	s.autoCheckin = nil
	s.mu.Unlock()

	s.stopCatalogLandedBroadcast()
	if autoCheckin != nil {
		autoCheckin.Stop()
	}
	if gw != nil {
		if err := gw.Close(); err != nil {
			s.logger.Warn("关闭本地网关失败", "err", err)
		}
	}
	if scheduler != nil {
		scheduler.Stop()
	}
	if registry != nil {
		for _, ticket := range registry.ListActiveLogins() {
			registry.CancelLogin(ticket.LoginID)
		}
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

// WIP 不参与状态栏 WIP 汇总；本服务的状态栏字段见 services.go 中的 Fields。
func (s *providerService) NotifyChanged() { s.notifyStatus() }

// notifyStatus 发布 status.changed 让状态栏重读快照。
func (s *providerService) notifyStatus() {
	if s.status != nil {
		s.status.NotifyChanged()
	}
}

// catalogLandedDebounce 是目录落地广播的去抖窗口。
// 一轮预热会连续落地多家渠道（JetHub 实测一轮最坏 7 秒级），若每家都发一次通知，
// 前端会被反复触发重读（广播风暴）。窗口取 1.5 秒：足够把一轮预热的多家落地合并成一次
// 通知，又远小于用户感知「新模型出现」的延迟（目录 TTL 是 60 秒）。
const catalogLandedDebounce = 1500 * time.Millisecond

// scheduleCatalogLandedBroadcast 安排一次去抖后的目录落地广播。
//
// 语义（对照 JetHub catalog-broadcast.ts 的「同 tick 合并 + 派发期间保持合并标记」）：
//   - 窗口内的多次调用只排一次通知，最后一次调用把计时器重置，保证窗口末尾才广播；
//   - 广播本身走计时器回调，不同步执行 ⇒ 监听者重读目录又触发落地时不会重入；
//   - 广播期间不持锁，且重启计时器时会先停旧计时器，不会留下两轮并发广播。
//
// 只发通知、不带目录内容：前端收到 providers.changed 后自己重读目录（通知不是数据同步）。
func (s *providerService) scheduleCatalogLandedBroadcast() {
	s.catalogBroadcastMu.Lock()
	if s.catalogBroadcastStopped {
		s.catalogBroadcastMu.Unlock()
		return
	}
	if s.catalogBroadcastTimer != nil {
		s.catalogBroadcastTimer.Stop()
	}
	s.catalogBroadcastTimer = time.AfterFunc(catalogLandedDebounce, func() {
		s.catalogBroadcastMu.Lock()
		stopped := s.catalogBroadcastStopped
		s.catalogBroadcastTimer = nil
		s.catalogBroadcastMu.Unlock()
		if stopped {
			return
		}
		s.publishProvidersChanged()
	})
	s.catalogBroadcastMu.Unlock()
}

// stopCatalogLandedBroadcast 在服务停止时取消尚未发出的目录落地广播，
// 避免停服后还去读渠道总览并往总线推事件。
func (s *providerService) stopCatalogLandedBroadcast() {
	s.catalogBroadcastMu.Lock()
	s.catalogBroadcastStopped = true
	if s.catalogBroadcastTimer != nil {
		s.catalogBroadcastTimer.Stop()
		s.catalogBroadcastTimer = nil
	}
	s.catalogBroadcastMu.Unlock()
}

// publishProvidersChanged 读取渠道总览并发布 providers.changed，供界面直接重绘卡片。
func (s *providerService) publishProvidersChanged() {
	s.mu.Lock()
	registry := s.registry
	s.mu.Unlock()
	if registry == nil {
		return
	}
	snap, err := registry.Overview(context.Background())
	if err != nil {
		s.logger.Warn("读取渠道总览失败，跳过 providers.changed", "err", err)
		return
	}
	s.d.bus.Publish(api.TopicProvidersChanged, api.ProvidersChangedEvent{
		Providers: toProviderCards(snap.Providers),
	})
	s.notifyStatus()
}

// RegisterRPC 注册 M3 渠道中心的全部 RPC 方法。
func (s *providerService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.ProvidersCheckin, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersCheckinParams) (api.ProvidersCheckinResult, error) {
		if p.Provider == "" && p.AccountID == "" {
			return api.ProvidersCheckinResult{}, rpc.InvalidParams("须指定渠道或账号")
		}
		return s.checkin(ctx, p)
	})
	rpc.Register(r, api.ProvidersCheckinAll, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersCheckinResult, error) {
		return s.checkin(ctx, api.ProvidersCheckinParams{})
	})
	rpc.Register(r, api.ProvidersPermanentLockSet, func(ctx context.Context, _ *rpc.Conn, p api.ProviderPermanentLockParams) (api.ProviderPermanentLockResult, error) {
		return s.setPermanentLock(ctx, p)
	})
	rpc.Register(r, api.ProvidersProviderOrderSet, func(ctx context.Context, _ *rpc.Conn, p api.ProviderOrderSetParams) (api.Empty, error) {
		return api.Empty{}, s.setProviderOrder(ctx, p)
	})
	rpc.Register(r, api.ProvidersOnboardingClaim, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersOnboardingClaimParams) (api.ProvidersOnboardingClaimResult, error) {
		return s.claimOnboarding(ctx, p)
	})
	rpc.Register(r, api.ProvidersBalances, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersBalancesParams) (api.ProvidersBalancesResult, error) {
		return s.balances(ctx, p.Force)
	})
	rpc.Register(r, api.ProvidersModelsList, func(ctx context.Context, _ *rpc.Conn, p api.ProviderModelsListParams) (api.ProviderModelsListResult, error) {
		return s.listProviderModels(ctx, p.Provider)
	})
	rpc.Register(r, api.ProvidersModelsSetDisabled, func(ctx context.Context, _ *rpc.Conn, p api.ProviderModelSetDisabledParams) (api.Empty, error) {
		s.mu.Lock()
		pool := s.pool
		s.mu.Unlock()
		if pool == nil {
			return api.Empty{}, providerServiceUnavailable()
		}
		return api.Empty{}, mapProviderError(pool.SetModelDisabled(ctx, p.Provider, p.ModelID, p.Disabled))
	})
	rpc.Register(r, api.ProvidersModelsSetDisabledBatch, func(ctx context.Context, _ *rpc.Conn, p api.ProviderModelsSetDisabledBatchParams) (api.Empty, error) {
		s.mu.Lock()
		pool, registry := s.pool, s.registry
		s.mu.Unlock()
		if pool == nil || registry == nil {
			return api.Empty{}, providerServiceUnavailable()
		}
		if len(p.ModelIDs) == 0 {
			models, err := registry.ListProviderModels(ctx, p.Provider)
			if err != nil {
				return api.Empty{}, mapProviderError(err)
			}
			for _, model := range models {
				p.ModelIDs = append(p.ModelIDs, model.ID)
			}
		}
		return api.Empty{}, mapProviderError(pool.SetModelsDisabledBatch(ctx, p.Provider, p.ModelIDs, p.Disabled))
	})
	rpc.Register(r, api.ProvidersModelsClearDead, func(ctx context.Context, _ *rpc.Conn, p api.ProviderModelParams) (api.Empty, error) {
		s.mu.Lock()
		pool := s.pool
		s.mu.Unlock()
		if pool == nil {
			return api.Empty{}, providerServiceUnavailable()
		}
		return api.Empty{}, mapProviderError(pool.ClearDeadModel(ctx, p.Provider, p.ModelID))
	})
	rpc.Register(r, api.ProvidersOverview, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersOverviewResult, error) {
		return s.overview(ctx)
	})
	rpc.Register(r, api.ProvidersGatewayStatus, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersGatewayStatusResult, error) {
		return s.gatewayStatus()
	})
	rpc.Register(r, api.ProvidersGatewayUpdate, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersGatewayUpdateParams) (api.ProvidersGatewayStatusResult, error) {
		return s.gatewayUpdate(p)
	})
	rpc.Register(r, api.ProvidersGatewayModels, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersGatewayModelsResult, error) {
		return s.gatewayModels(ctx)
	})
	rpc.Register(r, api.ProvidersGatewayEfforts, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersGatewayEffortsResult, error) {
		return s.gatewayEfforts(ctx)
	})
	rpc.Register(r, api.ProviderSetEnabled, func(ctx context.Context, _ *rpc.Conn, p api.ProviderSetEnabledParams) (api.Empty, error) {
		return api.Empty{}, s.setProviderEnabled(ctx, p)
	})
	rpc.Register(r, api.AccountSetEnabled, func(ctx context.Context, _ *rpc.Conn, p api.AccountSetEnabledParams) (api.Empty, error) {
		return api.Empty{}, s.setAccountEnabled(ctx, p)
	})
	rpc.Register(r, api.AccountDelete, func(ctx context.Context, _ *rpc.Conn, p api.AccountDeleteParams) (api.Empty, error) {
		return api.Empty{}, s.deleteAccount(ctx, p)
	})
	rpc.Register(r, api.AccountRefresh, func(ctx context.Context, _ *rpc.Conn, p api.AccountRefreshParams) (api.AccountActionResult, error) {
		return s.refreshAccount(ctx, p)
	})
	rpc.Register(r, api.AccountProbe, func(ctx context.Context, _ *rpc.Conn, p api.AccountProbeParams) (api.AccountActionResult, error) {
		return s.probeAccount(ctx, p)
	})
	rpc.Register(r, api.AccountReorder, func(ctx context.Context, _ *rpc.Conn, p api.AccountReorderParams) (api.Empty, error) {
		return api.Empty{}, s.reorderAccounts(ctx, p)
	})
	rpc.Register(r, api.AccountSetProxy, func(ctx context.Context, _ *rpc.Conn, p api.AccountSetProxyParams) (api.Empty, error) {
		return api.Empty{}, s.setAccountProxy(ctx, p)
	})
	rpc.Register(r, api.AccountTest, func(ctx context.Context, _ *rpc.Conn, p api.AccountTestParams) (api.AccountTestResult, error) {
		return s.testAccount(ctx, p)
	})
	rpc.Register(r, api.AccountRetest, func(ctx context.Context, _ *rpc.Conn, p api.AccountRetestParams) (api.AccountRetestResult, error) {
		return s.retestAccount(ctx, p)
	})
	rpc.Register(r, api.AccountReset, func(ctx context.Context, _ *rpc.Conn, p api.AccountResetParams) (api.AccountResetResult, error) {
		return s.resetAccount(ctx, p)
	})
	rpc.Register(r, api.AccountLoginStart, func(_ context.Context, _ *rpc.Conn, p api.AccountLoginStartParams) (api.AccountLoginTicket, error) {
		return s.startLogin(p)
	})
	rpc.Register(r, api.AccountLoginCancel, func(_ context.Context, _ *rpc.Conn, p api.AccountLoginCancelParams) (api.Empty, error) {
		return api.Empty{}, s.cancelLogin(p)
	})
	rpc.Register(r, api.ProvidersRefreshAll, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersRefreshAllParams) (api.ProvidersRefreshAllResult, error) {
		return s.refreshAll(ctx, p)
	})
	rpc.Register(r, api.AggregateGet, func(ctx context.Context, _ *rpc.Conn, p api.AggregateGetParams) (api.AggregateResult, error) {
		return s.aggregateGet(ctx, p)
	})
	rpc.Register(r, api.AggregateUpdate, func(ctx context.Context, _ *rpc.Conn, p api.AggregateUpdateParams) (api.AggregateResult, error) {
		return s.aggregateUpdate(ctx, p)
	})
	rpc.Register(r, api.AggregateProbeExpiry, func(ctx context.Context, _ *rpc.Conn, p api.AggregateProbeExpiryParams) (api.AggregateProbeExpiryResult, error) {
		return s.aggregateProbeExpiry(ctx, p)
	})
	rpc.Register(r, api.AggregateRejectNonExpiring, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.AggregateRejectNonExpiringResult, error) {
		return s.aggregateRejectNonExpiring(ctx)
	})
	rpc.Register(r, api.AggregateClearRejected, func(ctx context.Context, _ *rpc.Conn, p api.AggregateClearRejectedParams) (api.AggregateRejectionsResult, error) {
		return s.aggregateClearRejected(ctx, p)
	})
	rpc.Register(r, api.AggregateActiveProvider, func(ctx context.Context, _ *rpc.Conn, p api.AggregateActiveProviderParams) (api.AggregateActiveProviderResult, error) {
		return s.aggregateActiveProvider(ctx, p)
	})
	rpc.Register(r, api.AggregateSetMerge, func(ctx context.Context, _ *rpc.Conn, p api.AggregateSetMergeParams) (api.AggregateTablesResult, error) {
		return s.aggregateSetMerge(ctx, p)
	})
	rpc.Register(r, api.AggregateClearMerges, func(ctx context.Context, _ *rpc.Conn, p api.AggregateClearMergesParams) (api.AggregateTablesResult, error) {
		return s.aggregateClearMerges(ctx, p)
	})
	rpc.Register(r, api.ProvidersSettingsGet, func(_ context.Context, _ *rpc.Conn, _ api.Empty) (api.ProvidersSettingsResult, error) {
		return s.currentSettings(), nil
	})
	rpc.Register(r, api.ProvidersSettingsSet, func(ctx context.Context, _ *rpc.Conn, p api.ProvidersSettingsSetParams) (api.ProvidersSettingsResult, error) {
		return s.updateProvidersSettings(ctx, p)
	})
	rpc.Register(r, api.LedgerSummary, func(ctx context.Context, _ *rpc.Conn, p api.LedgerSummaryParams) (api.LedgerSummaryResult, error) {
		return s.ledgerSummary(ctx, p)
	})
	rpc.Register(r, api.LedgerDailyHeatmap, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.LedgerDailyHeatmapResult, error) {
		return s.ledgerDailyHeatmap(ctx)
	})
	rpc.Register(r, api.LedgerDailyDetail, func(ctx context.Context, _ *rpc.Conn, p api.LedgerDailyParams) (api.LedgerDailyDetailResult, error) {
		return s.ledgerDailyDetail(ctx, p)
	})
	rpc.Register(r, api.LedgerDailyDelete, func(ctx context.Context, _ *rpc.Conn, p api.LedgerDailyParams) (api.LedgerDailyDeleteResult, error) {
		return s.ledgerDailyDelete(ctx, p)
	})
	rpc.Register(r, api.LedgerDailyExportCSV, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.LedgerDailyExportResult, error) {
		return s.ledgerDailyExportCSV(ctx)
	})
	rpc.Register(r, api.BackupExport, func(ctx context.Context, _ *rpc.Conn, p api.BackupExportParams) (api.BackupExportResult, error) {
		return s.backupExport(ctx, p)
	})
	rpc.Register(r, api.BackupImport, func(ctx context.Context, _ *rpc.Conn, p api.BackupImportParams) (api.BackupImportResult, error) {
		return s.backupImport(ctx, p)
	})
	rpc.Register(r, api.TasksList, func(ctx context.Context, _ *rpc.Conn, p api.TasksListParams) (api.TasksListResult, error) {
		return s.tasksList(ctx, p)
	})
	rpc.Register(r, api.TasksDetail, func(ctx context.Context, _ *rpc.Conn, p api.TasksDetailParams) (api.TasksDetailResult, error) {
		return s.tasksDetail(ctx, p)
	})
	rpc.Register(r, api.TasksMark, func(ctx context.Context, _ *rpc.Conn, p api.TasksMarkParams) (api.Empty, error) {
		return api.Empty{}, s.tasksMark(ctx, p)
	})
	rpc.Register(r, api.CommList, func(_ context.Context, _ *rpc.Conn, p api.CommListParams) (api.CommListResult, error) {
		return s.commList(p), nil
	})
	rpc.Register(r, api.CommExport, func(_ context.Context, _ *rpc.Conn, p api.CommListParams) (api.CommExportResult, error) {
		return s.commExport(p), nil
	})
	rpc.Register(r, api.RefreshLogsList, func(ctx context.Context, _ *rpc.Conn, p api.RefreshLogsListParams) (api.RefreshLogsListResult, error) {
		return s.refreshLogs(ctx, p)
	})
	rpc.Register(r, api.MigratePreview, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.MigratePreviewResult, error) {
		return s.migratePreview(ctx)
	})
	rpc.Register(r, api.MigrateRun, func(ctx context.Context, _ *rpc.Conn, p api.MigrateRunParams) (api.MigrateRunResult, error) {
		return s.migrateRun(ctx, p)
	})
}

func (s *providerService) listProviderModels(ctx context.Context, provider string) (api.ProviderModelsListResult, error) {
	s.mu.Lock()
	registry := s.registry
	s.mu.Unlock()
	if registry == nil {
		return api.ProviderModelsListResult{}, providerServiceUnavailable()
	}
	ids := core.SupportedProviders()
	if provider != "" {
		ids = []string{provider}
	}
	result := api.ProviderModelsListResult{Providers: make([]api.ProviderModelsListItem, 0, len(ids))}
	for _, id := range ids {
		models, err := registry.ListProviderModels(ctx, id)
		if err != nil && provider != "" {
			return result, mapProviderError(err)
		}
		item := api.ProviderModelsListItem{Provider: id, Models: make([]api.ProviderModelStatus, 0, len(models))}
		if err != nil {
			item.Error = err.Error()
		}
		for _, model := range models {
			item.Models = append(item.Models, api.ProviderModelStatus(model))
		}
		result.Providers = append(result.Providers, item)
	}
	return result, nil
}

// overview 汇总网关状态、6 家渠道卡片、全部账号与今日用量。
func (s *providerService) overview(ctx context.Context) (api.ProvidersOverviewResult, error) {
	s.mu.Lock()
	registry, gw, ledgerSvc := s.registry, s.gateway, s.ledger
	s.mu.Unlock()
	if registry == nil {
		return api.ProvidersOverviewResult{}, providerServiceUnavailable()
	}
	snap, err := registry.Overview(ctx)
	if err != nil {
		return api.ProvidersOverviewResult{}, mapProviderError(err)
	}
	res := api.ProvidersOverviewResult{
		ExpiringWindowDays: core.ExpiringWindowDays(),
		Providers:          toProviderCards(snap.Providers),
		Accounts:           toAccountInfos(snap.Accounts),
	}
	if gw != nil {
		res.Gateway = toGatewayStatus(gw.Status())
	}
	if ledgerSvc != nil {
		if usage, usageErr := ledgerSvc.TodayTotal(ctx); usageErr == nil {
			res.TodayUsage = toAPILedgerUsage(usage)
		}
	}
	return res, nil
}

// gatewayStatus 返回网关运行态、地址、allow_lan、令牌路径与脱敏/明文令牌。
func (s *providerService) gatewayStatus() (api.ProvidersGatewayStatusResult, error) {
	s.mu.Lock()
	gw := s.gateway
	s.mu.Unlock()
	if gw == nil {
		return api.ProvidersGatewayStatusResult{}, providerServiceUnavailable()
	}
	return api.ProvidersGatewayStatusResult{Status: toGatewayStatus(gw.Status())}, nil
}

// gatewayUpdate 动态切换 enabled 与 allow_lan，先落盘 config.yaml 再热切换监听。
func (s *providerService) gatewayUpdate(p api.ProvidersGatewayUpdateParams) (api.ProvidersGatewayStatusResult, error) {
	s.mu.Lock()
	gw := s.gateway
	s.mu.Unlock()
	if gw == nil {
		return api.ProvidersGatewayStatusResult{}, providerServiceUnavailable()
	}
	if p.Enabled == nil && p.AllowLan == nil {
		return api.ProvidersGatewayStatusResult{}, rpc.InvalidParams("enabled 与 allowLan 至少提供一个")
	}
	var next store.GatewayConfig
	if err := s.d.cfg.Update(func(c *store.Config) {
		if p.Enabled != nil {
			c.Gateway.Enabled = *p.Enabled
		}
		if p.AllowLan != nil {
			c.Gateway.AllowLan = *p.AllowLan
			if *p.AllowLan {
				c.Gateway.Host = "0.0.0.0"
			} else if c.Gateway.Host == "0.0.0.0" {
				c.Gateway.Host = store.DefaultGatewayHost
			}
		}
		next = c.Gateway
	}); err != nil {
		return api.ProvidersGatewayStatusResult{}, mapProviderError(err)
	}
	if err := gw.Apply(next); err != nil {
		return api.ProvidersGatewayStatusResult{}, rpc.InternalError(err.Error())
	}
	s.publishProvidersChanged()
	return api.ProvidersGatewayStatusResult{Status: toGatewayStatus(gw.Status())}, nil
}

// gatewayModels 返回网关当前暴露的模型清单，按供应商分组并附带 supports_vision 标记。
func (s *providerService) gatewayModels(ctx context.Context) (api.ProvidersGatewayModelsResult, error) {
	s.mu.Lock()
	gw := s.gateway
	s.mu.Unlock()
	if gw == nil {
		return api.ProvidersGatewayModelsResult{}, providerServiceUnavailable()
	}
	groups, err := gw.Models(ctx)
	if err != nil {
		return api.ProvidersGatewayModelsResult{}, mapProviderError(err)
	}
	res := api.ProvidersGatewayModelsResult{Providers: make([]api.GatewayProviderModels, 0, len(groups))}
	for _, group := range groups {
		item := api.GatewayProviderModels{
			Provider:    group.Provider,
			DisplayName: group.DisplayName,
			Models:      make([]api.GatewayModelEntry, 0, len(group.Models)),
		}
		for _, m := range group.Models {
			item.Models = append(item.Models, api.GatewayModelEntry{
				ID:             m.ID,
				Provider:       m.Provider,
				Model:          m.Model,
				Name:           m.Name,
				SupportsVision: m.SupportsVision,
				SupportsTools:  m.SupportsTools,
				ContextWindow:  m.ContextWindow,
			})
		}
		res.Providers = append(res.Providers, item)
	}
	return res, nil
}

// gatewayEfforts 返回各模型的思考档位映射对照表。
func (s *providerService) gatewayEfforts(ctx context.Context) (api.ProvidersGatewayEffortsResult, error) {
	s.mu.Lock()
	gw := s.gateway
	s.mu.Unlock()
	if gw == nil {
		return api.ProvidersGatewayEffortsResult{}, providerServiceUnavailable()
	}
	data, canonical, err := gw.Efforts(ctx)
	if err != nil {
		return api.ProvidersGatewayEffortsResult{}, mapProviderError(err)
	}
	res := api.ProvidersGatewayEffortsResult{
		Object:    "list",
		Canonical: canonical,
		Data:      make([]api.GatewayModelReasoningEfforts, 0, len(data)),
	}
	for _, m := range data {
		entry := api.GatewayModelReasoningEfforts{
			ID:            m.ID,
			Default:       m.Default,
			OpenAIEfforts: m.OpenAIEfforts,
			Efforts:       make([]api.GatewayReasoningEffort, 0, len(m.Efforts)),
			Resolutions:   make([]api.GatewayReasoningEffortResolution, 0, len(m.Resolutions)),
		}
		for _, e := range m.Efforts {
			entry.Efforts = append(entry.Efforts, api.GatewayReasoningEffort{ID: e.ID, Name: e.Name, Canonical: e.Canonical})
		}
		for _, r := range m.Resolutions {
			entry.Resolutions = append(entry.Resolutions, api.GatewayReasoningEffortResolution{
				Requested: r.Requested,
				Outcome:   r.Outcome,
				Applied:   r.Applied,
			})
		}
		res.Data = append(res.Data, entry)
	}
	return res, nil
}

// setProviderEnabled 切换单家渠道的启停并广播 providers.changed。
func (s *providerService) setProviderEnabled(ctx context.Context, p api.ProviderSetEnabledParams) error {
	s.mu.Lock()
	pool, engine := s.pool, s.engine
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	provider := strings.TrimSpace(p.Provider)
	if err := pool.SetProviderEnabled(ctx, provider, p.Enabled); err != nil {
		return mapProviderError(err)
	}
	// 渠道启停影响可用候选，目录缓存必须失效，否则聚合列表仍按旧状态展示。
	if engine != nil {
		engine.InvalidateCatalogs()
	}
	s.publishProvidersChanged()
	return nil
}

// setAccountEnabled 启用或停用单个账号。
func (s *providerService) setAccountEnabled(ctx context.Context, p api.AccountSetEnabledParams) error {
	s.mu.Lock()
	pool, registry, engine := s.pool, s.registry, s.engine
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	acc, err := pool.GetAccount(ctx, strings.TrimSpace(p.AccountID))
	if err != nil {
		return mapProviderError(err)
	}
	if registry != nil {
		registry.InvalidateProviderModels(acc.Provider)
	}
	if engine != nil {
		engine.InvalidateCatalogs()
	}
	if _, err := pool.SetAccountEnabled(ctx, strings.TrimSpace(p.AccountID), p.Enabled); err != nil {
		return mapProviderError(err)
	}
	return nil
}

// deleteAccount 删除账号元数据与本地加密凭据。
func (s *providerService) deleteAccount(ctx context.Context, p api.AccountDeleteParams) error {
	s.mu.Lock()
	pool, engine := s.pool, s.engine
	s.mu.Unlock()
	if pool == nil {
		return providerServiceUnavailable()
	}
	if err := pool.DeleteAccount(ctx, strings.TrimSpace(p.AccountID)); err != nil {
		return mapProviderError(err)
	}
	if engine != nil {
		engine.InvalidateCatalogs()
	}
	return nil
}

// refreshAccount 对单个账号执行一次静默续期。
func (s *providerService) refreshAccount(ctx context.Context, p api.AccountRefreshParams) (api.AccountActionResult, error) {
	s.mu.Lock()
	scheduler, pool := s.scheduler, s.pool
	s.mu.Unlock()
	if scheduler == nil || pool == nil {
		return api.AccountActionResult{}, providerServiceUnavailable()
	}
	accountID := strings.TrimSpace(p.AccountID)
	if accountID == "" {
		return api.AccountActionResult{}, rpc.InvalidParams("accountId 不能为空")
	}
	// 先确认账号存在：否则调度器只会返回一条「账号不存在」的失败结果，界面拿不到错误码。
	if _, err := pool.GetAccount(ctx, accountID); err != nil {
		return api.AccountActionResult{}, mapProviderError(err)
	}
	outcome := scheduler.RefreshAccount(ctx, accountID)
	return api.AccountActionResult{
		AccountID: accountID,
		Action:    api.RefreshActionRefresh,
		Status:    toRefreshStatus(outcome.Status),
		Message:   friendlyOutcomeMessage(outcome.Message, outcome.Status),
		ExpiresAt: outcome.ExpiresAt,
	}, nil
}

// probeAccount 探测单个账号当前额度并写回账号元数据。
func (s *providerService) probeAccount(ctx context.Context, p api.AccountProbeParams) (api.AccountActionResult, error) {
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return api.AccountActionResult{}, providerServiceUnavailable()
	}
	accountID := strings.TrimSpace(p.AccountID)
	if accountID == "" {
		return api.AccountActionResult{}, rpc.InvalidParams("accountId 不能为空")
	}
	acc, err := pool.GetAccount(ctx, accountID)
	if err != nil {
		return api.AccountActionResult{}, mapProviderError(err)
	}
	prov, ok := registry.Get(acc.Provider)
	if !ok {
		return api.AccountActionResult{}, providerNotFound(acc.Provider)
	}
	quota, err := pool.ProbeAccount(ctx, prov, accountID)
	if err != nil {
		return api.AccountActionResult{
			AccountID: accountID,
			Action:    api.RefreshActionProbe,
			Status:    api.RefreshStatusFailed,
			Message:   core.FriendlyHintOf(err),
		}, nil
	}
	message := "额度探测成功"
	if quota != nil && !quota.Unknown {
		message = fmt.Sprintf("剩余 %.2f / %.2f %s", quota.Remaining, quota.Total, quota.Unit)
	}
	updated, getErr := pool.GetAccount(ctx, accountID)
	expiresAt := int64(0)
	if getErr == nil {
		expiresAt = updated.ExpiresAt
	}
	return api.AccountActionResult{
		AccountID: accountID,
		Action:    api.RefreshActionProbe,
		Status:    api.RefreshStatusOK,
		Message:   message,
		ExpiresAt: expiresAt,
	}, nil
}

// startLogin 启动交互式登录并把步骤进度经 provider.login 事件推送。
func (s *providerService) startLogin(p api.AccountLoginStartParams) (api.AccountLoginTicket, error) {
	s.mu.Lock()
	registry, baseCtx := s.registry, s.baseCtx
	s.mu.Unlock()
	if registry == nil {
		return api.AccountLoginTicket{}, providerServiceUnavailable()
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	provider := strings.TrimSpace(p.Provider)
	ticket, err := registry.StartLogin(baseCtx, provider, strings.TrimSpace(p.AccountID), func(ev core.LoginEvent) {
		s.d.bus.Publish(api.TopicProviderLogin, api.LoginStepEvent{
			LoginID:      ev.LoginID,
			Provider:     ev.Provider,
			Step:         ev.Step,
			Message:      ev.Message,
			VerifyURL:    ev.VerifyURL,
			UserCode:     ev.UserCode,
			QRData:       ev.QRData,
			Done:         ev.Done,
			Error:        ev.Error,
			FriendlyHint: ev.FriendlyHint,
		})
		// 登录结束意味着账号集合变化：重绘渠道卡片并刷新状态栏额度。
		if ev.Done {
			s.publishProvidersChanged()
		}
	})
	if err != nil {
		return api.AccountLoginTicket{}, mapProviderError(err)
	}
	return api.AccountLoginTicket{LoginID: ticket.LoginID, Provider: ticket.Provider, Status: ticket.Status}, nil
}

// cancelLogin 取消进行中的登录会话。
func (s *providerService) cancelLogin(p api.AccountLoginCancelParams) error {
	s.mu.Lock()
	registry := s.registry
	s.mu.Unlock()
	if registry == nil {
		return providerServiceUnavailable()
	}
	loginID := strings.TrimSpace(p.LoginID)
	if loginID == "" {
		return rpc.InvalidParams("loginId 不能为空")
	}
	if !registry.CancelLogin(loginID) {
		return codedError{
			code: api.ErrLoginInProgress,
			msg:  fmt.Sprintf("登录流程 %s 不存在或已结束", loginID),
		}
	}
	return nil
}

// refreshAll 批量续期指定渠道（为空表示全部渠道）的全部账号。
func (s *providerService) refreshAll(ctx context.Context, p api.ProvidersRefreshAllParams) (api.ProvidersRefreshAllResult, error) {
	s.mu.Lock()
	scheduler := s.scheduler
	s.mu.Unlock()
	if scheduler == nil {
		return api.ProvidersRefreshAllResult{}, providerServiceUnavailable()
	}
	summary := scheduler.RefreshAll(ctx, strings.TrimSpace(p.Provider))
	return api.ProvidersRefreshAllResult{
		Total:     summary.Total,
		Succeeded: summary.Succeeded,
		Failed:    summary.Failed,
		Skipped:   summary.Skipped,
	}, nil
}

// aggregateGet 读取聚合路由配置。
//
// p.Force 为 true 时先走引擎的目录失效入口再读（S07 提供的 InvalidateCatalogs），
// 让面板的「刷新」按钮真的重新拉一遍渠道目录。JetHub 把这个缺陷明确记在契约注释里：
// 不传 force 时「刷新」实际是「读 60 秒缓存」—— 用户在渠道侧改了模型后点刷新看不到变化，
// 故刷新按钮必须传 true，而其余调用方（含会话模型列表）继续走缓存，否则每次读配置都会
// 全渠道扇出上游请求。
func (s *providerService) aggregateGet(ctx context.Context, p api.AggregateGetParams) (api.AggregateResult, error) {
	s.mu.Lock()
	engine := s.engine
	s.mu.Unlock()
	if engine == nil {
		return api.AggregateResult{}, providerServiceUnavailable()
	}
	if p.Force {
		// 清得过宽（全部渠道目录、窗口与临期缓存）但成本可控：重建只依赖目录，
		// 且只有用户显式点刷新才会走到这里。
		engine.InvalidateCatalogs()
	}
	settings, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateResult{}, mapProviderError(err)
	}
	return s.toAggregateResultWithModels(ctx, settings), nil
}

// aggregateUpdate 增量更新聚合路由配置：未提供的字段保持不变。
func (s *providerService) aggregateUpdate(ctx context.Context, p api.AggregateUpdateParams) (api.AggregateResult, error) {
	s.mu.Lock()
	engine := s.engine
	s.mu.Unlock()
	if engine == nil {
		return api.AggregateResult{}, providerServiceUnavailable()
	}
	current, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateResult{}, mapProviderError(err)
	}
	next := current
	if p.OrderMode != nil {
		mode := strings.ToLower(strings.TrimSpace(*p.OrderMode))
		switch mode {
		case api.AggregateOrderExpiry, api.AggregateOrderManual:
			next.OrderMode = mode
		default:
			return api.AggregateResult{}, rpc.InvalidParams(fmt.Sprintf("orderMode 只接受 expiry 或 manual，实际为 %q", *p.OrderMode))
		}
	}
	for _, field := range []struct {
		name string
		raw  json.RawMessage
		dst  *json.RawMessage
	}{
		{"merges", p.Merges, &next.Merges},
		{"allowed", p.Allowed, &next.Allowed},
		{"rejections", p.Rejections, &next.Rejections},
		{"order", p.Order, &next.Order},
	} {
		if field.raw == nil {
			continue
		}
		if !json.Valid(field.raw) {
			return api.AggregateResult{}, rpc.InvalidParams(field.name + " 必须是合法 JSON")
		}
		*field.dst = field.raw
	}
	saved, err := engine.UpdateSettings(ctx, next)
	if err != nil {
		return api.AggregateResult{}, mapProviderError(err)
	}
	return s.toAggregateResultWithModels(ctx, saved), nil
}

// aggregateProbeExpiry 按逻辑模型逐候选实时探测临期额度与状态。
func (s *providerService) aggregateProbeExpiry(ctx context.Context, p api.AggregateProbeExpiryParams) (api.AggregateProbeExpiryResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateProbeExpiryResult{}, providerServiceUnavailable()
	}
	model := strings.TrimSpace(p.Model)
	if model == "" {
		return api.AggregateProbeExpiryResult{}, rpc.InvalidParams("model 不能为空")
	}
	probed, err := engine.ProbeExpiry(ctx, model)
	if err != nil {
		if errors.Is(err, aggregate.ErrModelNotFound) {
			return api.AggregateProbeExpiryResult{}, rpc.InvalidParams(core.FriendlyHintOf(err))
		}
		return api.AggregateProbeExpiryResult{}, mapProviderError(err)
	}
	out := api.AggregateProbeExpiryResult{
		Model:      probed.Model,
		Candidates: make([]api.AggregateExpiryCandidate, 0, len(probed.Candidates)),
	}
	for _, c := range probed.Candidates {
		out.Candidates = append(out.Candidates, api.AggregateExpiryCandidate{
			Provider:   c.Provider,
			RealID:     c.RealID,
			Price:      c.Price,
			PriceKnown: c.PriceKnown,
			Free:       c.Free,
			State:      c.State,
			ExpiryAt:   c.ExpiryAt,
			Status:     c.Status,
			Error:      c.Error,
		})
	}
	return out, nil
}

// aggregateRejectNonExpiring 一键「拒绝非临期」：把未接入临期折算的渠道上、留在白名单里的
// 候选全部清掉，让它们回到「默认不参与轮换」的初始态（用户仍可逐条手工打开）。
//
// 「该保留哪些渠道」直接问 aggregate.IsWiredExpiryProvider（已接入临期折算的渠道，不含兜底渠道），
// 不在本层另抄一份渠道名清单：那样会随「新接入一个渠道」静默漂移，这个按钮会开始清掉
// 已接入渠道的白名单，而那些白名单是有意义的（用户可能手工打开了某条已接入候选）。
// 清掉 0 条也回成功：幂等点击不是错误（面板据 Cleared 决定提示文案）。
func (s *providerService) aggregateRejectNonExpiring(ctx context.Context) (api.AggregateRejectNonExpiringResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateRejectNonExpiringResult{}, providerServiceUnavailable()
	}
	current, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateRejectNonExpiringResult{}, mapProviderError(err)
	}
	allowed := store.AggregateFlagTable{}
	_ = json.Unmarshal(current.Allowed, &allowed)

	cleared := 0
	next := store.AggregateFlagTable{}
	for canonicalID, byProvider := range allowed {
		keptProviders := map[string]map[string]bool{}
		for provider, byRealID := range byProvider {
			if aggregate.IsWiredExpiryProvider(provider) {
				keptProviders[provider] = byRealID
				continue
			}
			cleared += len(byRealID)
		}
		if len(keptProviders) > 0 {
			next[canonicalID] = keptProviders
		}
	}
	out := api.AggregateRejectNonExpiringResult{Cleared: cleared, Allowed: current.Allowed}
	if cleared == 0 {
		// 幂等点击不写盘：避免把一次空点击变成一次整体替换。
		return out, nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return api.AggregateRejectNonExpiringResult{}, rpc.InternalError(fmt.Sprintf("编码白名单失败：%v", err))
	}
	saved, err := s.saveAggregateTables(ctx, engine, func(settings *store.AggregateSettings) {
		settings.Allowed = raw
	})
	if err != nil {
		return api.AggregateRejectNonExpiringResult{}, err
	}
	out.Allowed = saved.Allowed
	return out, nil
}

// aggregateClearRejected 按虚拟模型或按渠道批量清空拒绝表。
// canonicalId 与 provider 同时给出时清掉该虚拟模型下该渠道的整层记录（D4 降级的恢复路径，
// 判据见 store.ClearRejectionLayer）；都省略即清空全表。
func (s *providerService) aggregateClearRejected(ctx context.Context, p api.AggregateClearRejectedParams) (api.AggregateRejectionsResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateRejectionsResult{}, providerServiceUnavailable()
	}
	canonicalID, err := optionalTrimmed(p.CanonicalID, "canonicalId")
	if err != nil {
		return api.AggregateRejectionsResult{}, err
	}
	provider, err := optionalTrimmed(p.Provider, "provider")
	if err != nil {
		return api.AggregateRejectionsResult{}, err
	}
	current, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateRejectionsResult{}, mapProviderError(err)
	}
	rejections := store.AggregateFlagTable{}
	_ = json.Unmarshal(current.Rejections, &rejections)

	next := store.AggregateFlagTable{}
	switch {
	case canonicalID != "" && provider != "":
		next = store.ClearRejectionLayer(rejections, canonicalID, provider)
	case canonicalID == "" && provider == "":
		// 空表：全部清空。
	default:
		for key, byProvider := range rejections {
			if canonicalID != "" && key != canonicalID {
				next[key] = byProvider
				continue
			}
			kept := map[string]map[string]bool{}
			for name, byRealID := range byProvider {
				if provider != "" && name != provider {
					kept[name] = byRealID
				}
			}
			if len(kept) > 0 {
				next[key] = kept
			}
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return api.AggregateRejectionsResult{}, rpc.InternalError(fmt.Sprintf("编码拒绝表失败：%v", err))
	}
	saved, err := s.saveAggregateTables(ctx, engine, func(settings *store.AggregateSettings) {
		settings.Rejections = raw
	})
	if err != nil {
		return api.AggregateRejectionsResult{}, err
	}
	return api.AggregateRejectionsResult{Rejections: saved.Rejections, Allowed: saved.Allowed}, nil
}

// aggregateActiveProvider 返回最近一次成功转发落到的渠道，供用量徽标使用。
// 数据来自引擎内存里的最近路由追踪（RecentTraces，最新在前），
// 纯内存读、零网络零余额查询 —— 徽标在同步渲染路径上要它，查网络会让界面抖动。
// 只认「有落点渠道且无失败原因」的追踪：失败分支与零输出记录同样带 Provider，
// 把它们算进来会让徽标指向一个其实没在服务你的渠道。
// 无历史时回空串而不是报错：徽标是可选装饰，为它报错会在输入区弹出无意义的错误。
func (s *providerService) aggregateActiveProvider(ctx context.Context, p api.AggregateActiveProviderParams) (api.AggregateActiveProviderResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateActiveProviderResult{}, nil
	}
	canonicalID := strings.TrimSpace(p.CanonicalID)
	for _, trace := range engine.RecentTraces() {
		if trace.Provider == "" || trace.Err != "" {
			continue
		}
		if canonicalID != "" && trace.LogicalModel != canonicalID {
			continue
		}
		return api.AggregateActiveProviderResult{Provider: trace.Provider}, nil
	}
	return api.AggregateActiveProviderResult{}, nil
}

// aggregateSetMerge 设置或清除某候选的手工合并目标，返回四张表供前端精确校正。
//
// 必带 fromCanonicalId 归属迁移：候选换到新虚拟模型 key 后，拒绝表 / 白名单 / 顺序表里
// 挂在旧 key 下的该候选条目必须在同一次写入里迁到新 key，否则用户对该候选的拒绝、允许与
// 排位会随归属变化静默丢失 —— 整表覆盖做不到这件事。
// 目标规范化后属排除集（含 auto）或超长一律拒绝，不静默落盘一个永不生效的映射。
func (s *providerService) aggregateSetMerge(ctx context.Context, p api.AggregateSetMergeParams) (api.AggregateTablesResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateTablesResult{}, providerServiceUnavailable()
	}
	provider := strings.TrimSpace(p.Provider)
	realID := strings.TrimSpace(p.RealID)
	if provider == "" || realID == "" {
		return api.AggregateTablesResult{}, rpc.InvalidParams("provider 与 realId 必填")
	}
	target := strings.TrimSpace(p.Target)
	to := ""
	if target != "" {
		if len(target) > 128 {
			return api.AggregateTablesResult{}, rpc.InvalidParams("target 过长（上限 128 字）")
		}
		key, ok := aggregate.NormalizeMergeTarget(target)
		if !ok {
			return api.AggregateTablesResult{}, rpc.InvalidParams(fmt.Sprintf("target 非法（归一后为空或属于排除别名），实际为 %q", target))
		}
		to = key
	}
	from := strings.TrimSpace(p.FromCanonicalID)

	current, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateTablesResult{}, mapProviderError(err)
	}
	merges := store.AggregateMergeTable{}
	_ = json.Unmarshal(current.Merges, &merges)
	if to != "" {
		if merges[provider] == nil {
			merges[provider] = map[string]string{}
		}
		merges[provider][realID] = to
	} else if byRealID, ok := merges[provider]; ok {
		delete(byRealID, realID)
		if len(byRealID) == 0 {
			delete(merges, provider)
		}
	}
	mergesRaw, err := json.Marshal(merges)
	if err != nil {
		return api.AggregateTablesResult{}, rpc.InternalError(fmt.Sprintf("编码合并表失败：%v", err))
	}

	// 归属迁移：新 key 未知（恢复自动归并时目标由推导决定）则无从迁，跳过。
	// 旧 key 与新 key 相同时无须迁移（键域未变）。
	var allowedNext, rejectionsNext store.AggregateFlagTable
	var orderNext store.AggregateOrderTable
	migrate := from != "" && to != "" && from != to
	if migrate {
		allowedNext = moveFlagEntry(decodeFlagTable(current.Allowed), from, to, provider, realID)
		rejectionsNext = moveFlagEntry(decodeFlagTable(current.Rejections), from, to, provider, realID)
		orderNext = moveOrderEntry(decodeOrderTable(current.Order), from, to, provider, realID)
	}

	saved, err := s.saveAggregateTables(ctx, engine, func(settings *store.AggregateSettings) {
		settings.Merges = mergesRaw
		if !migrate {
			return
		}
		settings.Allowed = mustMarshalTable(allowedNext)
		settings.Rejections = mustMarshalTable(rejectionsNext)
		settings.Order = mustMarshalTable(orderNext)
	})
	if err != nil {
		return api.AggregateTablesResult{}, err
	}
	return api.AggregateTablesResult{
		Merges:     saved.Merges,
		Rejections: saved.Rejections,
		Allowed:    saved.Allowed,
		Order:      saved.Order,
	}, nil
}

// aggregateClearMerges 清空手工合并映射，支持只清一个渠道（省略即全部）。
//
// 不做归属迁移：各表里已挂在新 key 下的条目原样保留（清空合并表不该顺手丢用户的门控设置）。
// provider 显式给了空串（而非省略）一律拒绝：字段名写错时不能静默清空全表。
func (s *providerService) aggregateClearMerges(ctx context.Context, p api.AggregateClearMergesParams) (api.AggregateTablesResult, error) {
	engine := s.currentEngine()
	if engine == nil {
		return api.AggregateTablesResult{}, providerServiceUnavailable()
	}
	provider, err := optionalTrimmed(p.Provider, "provider")
	if err != nil {
		return api.AggregateTablesResult{}, err
	}
	current, err := engine.GetSettings(ctx)
	if err != nil {
		return api.AggregateTablesResult{}, mapProviderError(err)
	}
	next := store.AggregateMergeTable{}
	if provider != "" {
		merges := store.AggregateMergeTable{}
		_ = json.Unmarshal(current.Merges, &merges)
		for name, byRealID := range merges {
			if name != provider {
				next[name] = byRealID
			}
		}
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return api.AggregateTablesResult{}, rpc.InternalError(fmt.Sprintf("编码合并表失败：%v", err))
	}
	saved, err := s.saveAggregateTables(ctx, engine, func(settings *store.AggregateSettings) {
		settings.Merges = raw
	})
	if err != nil {
		return api.AggregateTablesResult{}, err
	}
	return api.AggregateTablesResult{
		Merges:     saved.Merges,
		Rejections: saved.Rejections,
		Allowed:    saved.Allowed,
		Order:      saved.Order,
	}, nil
}

// saveAggregateTables 读出当前配置、按 mutate 改动后交给引擎清洗写入，并清掉候选序缓存。
// 门控/顺序/合并四张表任一变更都要清候选序缓存（指纹也会兜住，清掉是为了立刻生效并释放内存）。
func (s *providerService) saveAggregateTables(ctx context.Context, engine *aggregate.Engine, mutate func(*store.AggregateSettings)) (store.AggregateSettings, error) {
	current, err := engine.GetSettings(ctx)
	if err != nil {
		return store.AggregateSettings{}, mapProviderError(err)
	}
	next := current
	mutate(&next)
	saved, err := engine.UpdateSettings(ctx, next)
	if err != nil {
		return store.AggregateSettings{}, mapProviderError(err)
	}
	engine.ClearChoiceCache()
	return saved, nil
}

// optionalTrimmed 读取可选字符串参数的规整值；给出空白串时按非法参数拒绝
// （省略该维度才是「不筛选」，传空串多半是字段写错，静默清空全表比报错更糟）。
func optionalTrimmed(raw *string, name string) (string, error) {
	if raw == nil {
		return "", nil
	}
	value := strings.TrimSpace(*raw)
	if value == "" {
		return "", rpc.InvalidParams(name + " 必须是非空字符串或省略")
	}
	return value, nil
}

// decodeFlagTable 解析拒绝表 / 白名单；形状不符的条目丢弃（与 store 层写入清洗同口径）。
func decodeFlagTable(raw json.RawMessage) store.AggregateFlagTable {
	table := store.AggregateFlagTable{}
	_ = json.Unmarshal(raw, &table)
	return table
}

// decodeOrderTable 解析手工顺序表。
func decodeOrderTable(raw json.RawMessage) store.AggregateOrderTable {
	table := store.AggregateOrderTable{}
	_ = json.Unmarshal(raw, &table)
	return table
}

// mustMarshalTable 编码门控/顺序表；纯数据结构编码不会失败，失败时退化空对象。
func mustMarshalTable(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return raw
}

// moveFlagEntry 把某候选的门控条目从旧虚拟模型 key 迁到新 key（拒绝表与白名单同形）。
// 旧 key 下没有该条目时原样返回：不凭空在新 key 下加一条用户没设过的记录。
// 迁移是「搬」不是「抄」：旧 key 下那份要删掉，否则候选在新旧两个 key 下都挂着门控记录，
// 用户以后合并回头时会被旧记录意外命中。空层逐级清理，不留 { m: {} } 这类噪音。
func moveFlagEntry(table store.AggregateFlagTable, from, to, provider, realID string) store.AggregateFlagTable {
	// 深拷贝整表：调用方给的表可能仍被当前配置引用，就地删会串改它。
	next := deepCopyFlagTable(table)
	fromProviders, ok := next[from]
	if !ok {
		return next
	}
	fromRealIDs, ok := fromProviders[provider]
	if !ok || !fromRealIDs[realID] {
		return next
	}
	// 先在旧 key 下去掉该候选，再在新 key 下写入 —— 顺序反过来会被自己覆盖。
	delete(fromRealIDs, realID)
	if len(fromRealIDs) == 0 {
		delete(fromProviders, provider)
	}
	if len(fromProviders) == 0 {
		delete(next, from)
	}
	destProviders := next[to]
	if destProviders == nil {
		destProviders = map[string]map[string]bool{}
		next[to] = destProviders
	}
	destRealIDs := destProviders[provider]
	if destRealIDs == nil {
		destRealIDs = map[string]bool{}
		destProviders[provider] = destRealIDs
	}
	destRealIDs[realID] = true
	return next
}

// deepCopyFlagTable 深拷贝门控表，避免就地形变调用方仍持有的表。
func deepCopyFlagTable(table store.AggregateFlagTable) store.AggregateFlagTable {
	next := make(store.AggregateFlagTable, len(table))
	for key, byProvider := range table {
		providers := make(map[string]map[string]bool, len(byProvider))
		for name, byRealID := range byProvider {
			realIDs := make(map[string]bool, len(byRealID))
			for id, flag := range byRealID {
				realIDs[id] = flag
			}
			providers[name] = realIDs
		}
		next[key] = providers
	}
	return next
}

// moveOrderEntry 把某候选在手工顺序表里的位次从旧虚拟模型 key 迁到新 key。
// 迁到新 key 时追加在末尾（不覆盖新 key 下已有的排位）；旧 key 的数组去掉该项后为空即丢键。
func moveOrderEntry(table store.AggregateOrderTable, from, to, provider, realID string) store.AggregateOrderTable {
	next := store.AggregateOrderTable{}
	for key, list := range table {
		next[key] = list
	}
	entry := store.AggregateOrderKey(provider, realID)
	fromList, ok := next[from]
	if !ok || !slices.Contains(fromList, entry) {
		return next
	}
	rest := make([]string, 0, len(fromList))
	for _, item := range fromList {
		if item != entry {
			rest = append(rest, item)
		}
	}
	if len(rest) == 0 {
		delete(next, from)
	} else {
		next[from] = rest
	}
	dest := next[to]
	if !slices.Contains(dest, entry) {
		next[to] = append(append([]string{}, dest...), entry)
	}
	return next
}

// updateProvidersSettings 合并更新渠道中心全局开关并立即作用于会话均衡与自动签到。
func (s *providerService) updateProvidersSettings(ctx context.Context, p api.ProvidersSettingsSetParams) (api.ProvidersSettingsResult, error) {
	next := s.currentSettings()
	if p.SessionBalance != nil {
		next.SessionBalance = *p.SessionBalance
	}
	if p.AutoCheckin != nil {
		next.AutoCheckin = *p.AutoCheckin
	}
	if p.NativeSearch != nil {
		next.NativeSearch = *p.NativeSearch
	}
	if p.AutoCheckinExcluded != nil {
		next.AutoCheckinExcluded = sanitizeExcludedProviders(p.AutoCheckinExcluded)
	}
	if err := saveProvidersSettings(next); err != nil {
		return api.ProvidersSettingsResult{}, rpc.InternalError(fmt.Sprintf("保存渠道全局开关失败：%v", err))
	}
	s.settingsMu.Lock()
	s.settings = next
	s.settingsMu.Unlock()
	s.mu.Lock()
	balancer := s.balancer
	autoCheckin := s.autoCheckin
	s.mu.Unlock()
	if balancer != nil {
		balancer.SetEnabled(next.SessionBalance)
	}
	if autoCheckin != nil && next.AutoCheckin {
		// 打开自动签到开关时若今日尚未签到，立即尝试一轮（不阻塞 RPC 返回）。
		go func() {
			_, _ = autoCheckin.RunIfDue(context.Background())
		}()
	}
	out := next
	out.AutoCheckinExcluded = append([]string{}, next.AutoCheckinExcluded...)
	return out, nil
}

// toAggregateResultWithModels 在聚合配置结果中附带目录摘要（每个逻辑模型的
// blocker 与候选三态 state），目录读取失败时只省略摘要不阻断配置读取。
func (s *providerService) toAggregateResultWithModels(ctx context.Context, settings store.AggregateSettings) api.AggregateResult {
	res := toAggregateResult(settings)
	res.Models = []api.AggregateModelSummary{}
	engine := s.currentEngine()
	if engine == nil {
		return res
	}
	snap, err := engine.Snapshot(ctx)
	if err != nil {
		return res
	}
	for _, m := range snap.Models {
		summary := api.AggregateModelSummary{
			ID:         m.ID,
			Name:       m.Name,
			Blocker:    m.Blocker,
			Candidates: make([]api.AggregateCandidateSummary, 0, len(m.Candidates)),
		}
		for _, c := range m.Candidates {
			summary.Candidates = append(summary.Candidates, api.AggregateCandidateSummary{
				Provider:    c.Provider,
				RealID:      c.RealID,
				RealName:    c.RealName,
				Price:       c.Price,
				PriceKnown:  c.PriceKnown,
				Free:        c.Free,
				State:       c.State,
				ExpiryWired: c.ExpiryWired,
				Available:   c.Available,
				Via:         c.Via,
				// 补丁条目必须人工核查，角标是那个提醒；判据与 canonical.go 的 viaPatch 同源。
				ViaPatch: aggregate.IsPatchVia(c.Via),
				Fallback: aggregate.IsFallbackProvider(c.Provider),
			})
		}
		res.Models = append(res.Models, summary)
	}
	return res
}

// ledgerSummary 按范围返回用量看板数据。
func (s *providerService) ledgerSummary(ctx context.Context, p api.LedgerSummaryParams) (api.LedgerSummaryResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.LedgerSummaryResult{}, providerServiceUnavailable()
	}
	summary, err := ledgerSvc.Summary(ctx, p.Range)
	if err != nil {
		return api.LedgerSummaryResult{}, mapProviderError(err)
	}
	return toLedgerSummaryResult(summary), nil
}

// ledgerDailyHeatmap 返回最近 90 天每日总请求、总 Token 与均值/P50/P90 性能分布。
func (s *providerService) ledgerDailyHeatmap(ctx context.Context) (api.LedgerDailyHeatmapResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.LedgerDailyHeatmapResult{}, providerServiceUnavailable()
	}
	heatmap, err := ledgerSvc.DailyHeatmap(ctx)
	if err != nil {
		return api.LedgerDailyHeatmapResult{}, mapTaskError(err)
	}
	out := api.LedgerDailyHeatmapResult{
		From:  heatmap.From,
		To:    heatmap.To,
		Days:  make([]api.LedgerDailyHeatmapDay, 0, len(heatmap.Days)),
		Total: toAPIDailyHeatmapDay(heatmap.Total),
	}
	for _, day := range heatmap.Days {
		out.Days = append(out.Days, toAPIDailyHeatmapDay(day))
	}
	return out, nil
}

// ledgerDailyDetail 返回指定日期按「来源 → 供应商 → 账号 → 模型」层级聚合的树与性能分布。
func (s *providerService) ledgerDailyDetail(ctx context.Context, p api.LedgerDailyParams) (api.LedgerDailyDetailResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.LedgerDailyDetailResult{}, providerServiceUnavailable()
	}
	day := strings.TrimSpace(p.Day)
	if day == "" {
		return api.LedgerDailyDetailResult{}, rpc.InvalidParams("day 不能为空，格式 YYYY-MM-DD")
	}
	detail, err := ledgerSvc.DailyDetail(ctx, day)
	if err != nil {
		return api.LedgerDailyDetailResult{}, mapTaskError(err)
	}
	return api.LedgerDailyDetailResult{
		Day:     detail.Day,
		Sources: toAPIDailyTreeNodes(detail.Sources),
		Totals:  toAPIDailyTreeNode(detail.Totals),
		HasData: detail.HasData,
	}, nil
}

// ledgerDailyDelete 删除指定日期的全部历史聚合记录。
func (s *providerService) ledgerDailyDelete(ctx context.Context, p api.LedgerDailyParams) (api.LedgerDailyDeleteResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.LedgerDailyDeleteResult{}, providerServiceUnavailable()
	}
	day := strings.TrimSpace(p.Day)
	if day == "" {
		return api.LedgerDailyDeleteResult{}, rpc.InvalidParams("day 不能为空，格式 YYYY-MM-DD")
	}
	deleted, err := ledgerSvc.DeleteDaily(ctx, day)
	if err != nil {
		return api.LedgerDailyDeleteResult{}, mapTaskError(err)
	}
	return api.LedgerDailyDeleteResult{Day: day, Deleted: deleted}, nil
}

// ledgerDailyExportCSV 返回 90 天每日汇总的带 UTF-8 BOM CSV 文本与文件名。
func (s *providerService) ledgerDailyExportCSV(ctx context.Context) (api.LedgerDailyExportResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.LedgerDailyExportResult{}, providerServiceUnavailable()
	}
	filename, csvText, err := ledgerSvc.ExportDailyCSV(ctx)
	if err != nil {
		return api.LedgerDailyExportResult{}, mapTaskError(err)
	}
	return api.LedgerDailyExportResult{Filename: filename, CSV: csvText}, nil
}

// backupExport 导出选中（或全部）账号、凭据、黑名单、永久锁与聚合配置，可选口令加密。
func (s *providerService) backupExport(ctx context.Context, p api.BackupExportParams) (api.BackupExportResult, error) {
	s.mu.Lock()
	backupSvc := s.backup
	s.mu.Unlock()
	if backupSvc == nil {
		return api.BackupExportResult{}, providerServiceUnavailable()
	}
	res, err := backupSvc.Export(ctx, backup.ExportRequest{AccountIDs: p.AccountIDs, Passphrase: p.Passphrase})
	if err != nil {
		return api.BackupExportResult{}, mapBackupError(err)
	}
	return api.BackupExportResult{
		Filename:  res.Filename,
		Content:   res.Content,
		Encrypted: res.Encrypted,
		Accounts:  res.Accounts,
		Warnings:  res.Warnings,
	}, nil
}

// backupImport 解析备份包并按 merge / replace 恢复，成功后广播 providers.changed。
func (s *providerService) backupImport(ctx context.Context, p api.BackupImportParams) (api.BackupImportResult, error) {
	s.mu.Lock()
	backupSvc := s.backup
	s.mu.Unlock()
	if backupSvc == nil {
		return api.BackupImportResult{}, providerServiceUnavailable()
	}
	if strings.TrimSpace(p.Content) == "" {
		return api.BackupImportResult{}, rpc.InvalidParams("content 不能为空")
	}
	res, err := backupSvc.Import(ctx, backup.ImportRequest{
		Content:    p.Content,
		Passphrase: p.Passphrase,
		Mode:       p.Mode,
	})
	if err != nil {
		return api.BackupImportResult{}, mapBackupError(err)
	}
	// 导入会改动账号集合与目录缓存：失效后广播 providers.changed 让界面重绘。
	if engine := s.currentEngine(); engine != nil {
		engine.InvalidateCatalogs()
	}
	s.mu.Lock()
	registry := s.registry
	s.mu.Unlock()
	if registry != nil {
		for _, provider := range core.SupportedProviders() {
			registry.InvalidateProviderModels(provider)
		}
	}
	s.publishProvidersChanged()
	return api.BackupImportResult{
		Mode:               res.Mode,
		Imported:           res.Imported,
		Updated:            res.Updated,
		Skipped:            res.Skipped,
		Credentials:        res.Credentials,
		Expired:            res.Expired,
		MissingCredentials: res.MissingCredentials,
		Warnings:           res.Warnings,
	}, nil
}

// mapBackupError 把备份包的格式与口令错误映射为可直接展示的 RPC 错误。
func mapBackupError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, backup.ErrWrongPassphrase):
		return rpc.InvalidParams(backup.ErrWrongPassphrase.Error())
	case errors.Is(err, backup.ErrFormat):
		return rpc.InvalidParams(err.Error())
	case errors.Is(err, store.ErrInvalidConfig):
		return rpc.InvalidConfig(err.Error())
	default:
		return mapProviderError(err)
	}
}

// creditProvidersForTask 返回任务启动时就要盯的渠道清单。
//
// 对照 JetHub task-credits.ts 的 creditProvidersFor：直连渠道就是它自己；聚合渠道
// 运行时才知道转发到谁，故按该会话模型的候选清单展开（聚合候选里已接入临期折算的
// 那些渠道）。会话行取不到或模型不是聚合来源时回落全部已注册渠道——宁可多采几家，
// 也不能让基线采样一个账号都采不到（那样任务全程 reconciled=false）。
func (s *providerService) creditProvidersForTask(taskID string) []string {
	s.mu.Lock()
	registry, engine := s.registry, s.engine
	s.mu.Unlock()
	if registry == nil {
		return nil
	}
	fallback := func() []string {
		providers := registry.List()
		out := make([]string, 0, len(providers))
		for _, prov := range providers {
			out = append(out, prov.ID())
		}
		return out
	}
	row, err := s.d.sessions.Get(context.Background(), strings.TrimSpace(taskID))
	if err != nil {
		return fallback()
	}
	source := strings.ToLower(strings.TrimSpace(row.ModelSource))
	modelID := strings.TrimSpace(row.ModelID)
	if source == "" {
		// 档位模式：模型由档位表的 channel 决定；channel 不是聚合时就是那一家渠道。
		tier, ok := s.d.cfg.Get().Tiers[strings.TrimSpace(row.Tier)]
		if !ok || strings.TrimSpace(tier.Channel) == "" {
			return fallback()
		}
		source = strings.ToLower(strings.TrimSpace(tier.Channel))
		modelID = strings.TrimSpace(tier.Model)
	} else if source == store.ModelSourceTier {
		tier, ok := s.d.cfg.Get().Tiers[strings.TrimSpace(row.Tier)]
		if !ok || strings.TrimSpace(tier.Channel) == "" {
			return fallback()
		}
		source = strings.ToLower(strings.TrimSpace(tier.Channel))
		modelID = strings.TrimSpace(tier.Model)
	}
	if source == api.ModelSourceOfficial {
		// 官方端点不走渠道账号池，没有可对账的余额。
		return nil
	}
	if source != api.ModelSourceAggregate {
		if provider := strings.TrimSpace(source); provider != "" {
			return []string{provider}
		}
		return fallback()
	}
	if engine == nil {
		return fallback()
	}
	models, err := engine.ListModels(context.Background())
	if err != nil {
		return fallback()
	}
	key := aggregate.ResolveModelName(modelID)
	seen := make(map[string]struct{}, 8)
	out := make([]string, 0, 8)
	for _, m := range models {
		if m.ID != key {
			continue
		}
		for _, cand := range m.Candidates {
			if cand.State != aggregate.StateAllowed {
				continue
			}
			if _, dup := seen[cand.Provider]; dup {
				continue
			}
			seen[cand.Provider] = struct{}{}
			out = append(out, cand.Provider)
		}
		break
	}
	if len(out) == 0 {
		return fallback()
	}
	return out
}

// creditSnapshot 取一批渠道全部账号的当前余额与逐包明细，供任务对账器逐包比对。
// 单个渠道探测失败只让该渠道缺席，不影响其余渠道。
//
// ⚠️ 这里刻意直接调适配器的 ProbeQuota，而不是账号池的 ProbeAccount：
// 采样每两分钟一次，ProbeAccount 会写回账号元数据并追加活动日志，
// 高频采样会把续期日志刷成噪声，也会让对账的旁路动作改动主流程状态。
func (s *providerService) creditSnapshot(ctx context.Context, providers []string) (ledger.CreditSnapshot, error) {
	s.mu.Lock()
	pool, registry := s.pool, s.registry
	s.mu.Unlock()
	if pool == nil || registry == nil {
		return nil, providerServiceUnavailable()
	}
	nowMs := time.Now().UnixMilli()
	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		out = ledger.CreditSnapshot{}
	)
	// 各渠道并行采样（对照 JetHub task-credits.ts 的 Promise.all），避免单个慢渠道把后续渠道拖超时。
	for _, rawProvider := range providers {
		provider := strings.TrimSpace(rawProvider)
		if provider == "" {
			continue
		}
		prov, ok := registry.Get(provider)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(provider string, prov core.Provider) {
			defer wg.Done()
			accounts, err := pool.ListAccounts(ctx, provider)
			if err != nil {
				return
			}
			rows := make([]ledger.CreditAccountSample, 0, len(accounts))
			for _, acc := range accounts {
				if !acc.Enabled || acc.Status == store.AccountStatusDisabled {
					continue
				}
				cred, loadErr := pool.LoadCredential(acc)
				if loadErr != nil || len(cred) == 0 {
					continue
				}
				quota, probeErr := prov.ProbeQuota(ctx, acc, cred)
				if probeErr != nil || quota == nil || quota.Unknown {
					// 查不到的账号不要出现在快照里：缺席表示沿用上一次状态。
					continue
				}
				quota.Normalize(nowMs)
				rows = append(rows, ledger.CreditAccountSample{
					AccountID: acc.ID,
					Total:     quota.Remaining,
					Packages:  toCreditPackages(quota.Packages),
				})
			}
			if len(rows) > 0 {
				mu.Lock()
				out[provider] = rows
				mu.Unlock()
			}
		}(provider, prov)
	}
	wg.Wait()
	return out, nil
}

// toCreditPackages 把渠道额度里的资源包明细转为对账器的逐包读数。
func toCreditPackages(packages []core.QuotaPackage) []ledger.CreditPackage {
	out := make([]ledger.CreditPackage, 0, len(packages))
	for _, pkg := range packages {
		out = append(out, ledger.CreditPackage{
			Name:      pkg.Name,
			Remaining: pkg.Remaining,
			Total:     pkg.Total,
			Active:    pkg.Active,
			ExpiresAt: pkg.ExpiresAt,
		})
	}
	return out
}

// tasksList 按时间范围与关键字返回任务卡片与渠道估算消耗汇总。
func (s *providerService) tasksList(ctx context.Context, p api.TasksListParams) (api.TasksListResult, error) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.TasksListResult{}, providerServiceUnavailable()
	}
	res, err := ledgerSvc.TaskList(ctx, ledger.TaskListQuery{
		Range:    p.Range,
		DateFrom: p.DateFrom,
		DateTo:   p.DateTo,
		Query:    p.Query,
	})
	if err != nil {
		return api.TasksListResult{}, mapTaskError(err)
	}
	out := api.TasksListResult{
		Range:          res.Range,
		From:           res.From,
		To:             res.To,
		Tasks:          make([]api.TaskRunInfo, 0, len(res.Tasks)),
		ProviderTotals: make([]api.TaskProviderTotalRow, 0, len(res.ProviderTotals)),
	}
	for _, t := range res.Tasks {
		out.Tasks = append(out.Tasks, toAPITaskRun(t))
	}
	for _, t := range res.ProviderTotals {
		out.ProviderTotals = append(out.ProviderTotals, api.TaskProviderTotalRow{
			Provider:         t.Provider,
			EstimatedCredits: t.EstimatedCredits,
			Requests:         t.Requests,
			Errors:           t.Errors,
			InputTokens:      t.InputTokens,
			OutputTokens:     t.OutputTokens,
		})
	}
	return out, nil
}

// tasksDetail 返回单任务按渠道/账号/模型的分项明细。
func (s *providerService) tasksDetail(ctx context.Context, p api.TasksDetailParams) (api.TasksDetailResult, error) {
	taskID := strings.TrimSpace(p.TaskID)
	if taskID == "" {
		return api.TasksDetailResult{}, rpc.InvalidParams("task_id 不能为空")
	}
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.TasksDetailResult{}, providerServiceUnavailable()
	}
	rows, err := ledgerSvc.TaskDetail(ctx, taskID)
	if err != nil {
		return api.TasksDetailResult{}, mapTaskError(err)
	}
	out := api.TasksDetailResult{TaskID: taskID, Breakdown: make([]api.TaskBreakdownRow, 0, len(rows))}
	for _, b := range rows {
		out.Breakdown = append(out.Breakdown, api.TaskBreakdownRow{
			Provider:         b.Provider,
			Model:            b.Model,
			AccountID:        b.AccountID,
			AccountNickname:  b.AccountNickname,
			Requests:         b.Requests,
			Errors:           b.Errors,
			InputTokens:      b.InputTokens,
			OutputTokens:     b.OutputTokens,
			CacheReadTokens:  b.CacheReadTokens,
			CacheWriteTokens: b.CacheWriteTokens,
			ReasoningTokens:  b.ReasoningTokens,
			DurationMs:       b.DurationMs,
			EstimatedCredits: b.EstimatedCredits,
			UpdatedAt:        b.UpdatedAt,
		})
	}
	return out, nil
}

// tasksMark 手动覆写任务状态，用于标记异常僵尸任务。
func (s *providerService) tasksMark(ctx context.Context, p api.TasksMarkParams) error {
	taskID := strings.TrimSpace(p.TaskID)
	if taskID == "" {
		return rpc.InvalidParams("task_id 不能为空")
	}
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return providerServiceUnavailable()
	}
	if err := ledgerSvc.MarkTaskStatus(ctx, taskID, p.Status); err != nil {
		return mapTaskError(err)
	}
	return nil
}

// commList 返回最近实时通信流水。
func (s *providerService) commList(p api.CommListParams) api.CommListResult {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return api.CommListResult{Items: []api.CommEntryInfo{}}
	}
	entries := ledgerSvc.ListComm(toCommFilter(p))
	out := api.CommListResult{Items: make([]api.CommEntryInfo, 0, len(entries))}
	for _, e := range entries {
		out.Items = append(out.Items, toAPICommEntry(e))
	}
	return out
}

// commExport 把实时通信流水导出为带 UTF-8 BOM 的 CSV。
func (s *providerService) commExport(p api.CommListParams) api.CommExportResult {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	filename := "ledger-comm-" + time.Now().Format("20060102-150405") + ".csv"
	if ledgerSvc == nil {
		return api.CommExportResult{Filename: filename, CSV: "\ufeff"}
	}
	return api.CommExportResult{Filename: filename, CSV: ledgerSvc.ExportCommCSV(toCommFilter(p))}
}

func toCommFilter(p api.CommListParams) ledger.CommFilter {
	return ledger.CommFilter{
		Source:   p.Source,
		Provider: p.Provider,
		Query:    p.Query,
		Limit:    p.Limit,
	}
}

// mapTaskError 把任务追踪的仓储错误映射为 RPC 错误：不再复制 mapProviderError 的账号错误语义。
func mapTaskError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, store.ErrInvalidConfig):
		return rpc.InvalidConfig(err.Error())
	case errors.Is(err, store.ErrNotFound):
		return rpc.InvalidParams(err.Error())
	default:
		return rpc.InternalError(err.Error())
	}
}

// toAPITaskRun 把账本任务行转为 RPC 契约结构。
func toAPITaskRun(t ledger.TaskRunRow) api.TaskRunInfo {
	return api.TaskRunInfo{
		ListID:           t.ListID,
		SliceID:          t.SliceID,
		Tier:             t.Tier,
		TaskKey:          t.TaskKey,
		Routes:           t.Routes,
		TaskID:           t.TaskID,
		Title:            t.Title,
		Description:      t.Description,
		Source:           t.Source,
		Status:           t.Status,
		ManualStatus:     t.ManualStatus,
		ResumeCount:      t.ResumeCount,
		WorkMs:           t.WorkMs,
		Requests:         t.Requests,
		Errors:           t.Errors,
		InputTokens:      t.InputTokens,
		OutputTokens:     t.OutputTokens,
		CacheReadTokens:  t.CacheReadTokens,
		CacheWriteTokens: t.CacheWriteTokens,
		ReasoningTokens:  t.ReasoningTokens,
		EstimatedCredits: t.EstimatedCredits,
		UsedCredits:      t.UsedCredits,
		ExpiredCredits:   t.ExpiredCredits,
		Reconciled:       t.Reconciled,
		StartedAt:        t.StartedAt,
		EndedAt:          t.EndedAt,
		UpdatedAt:        t.UpdatedAt,
	}
}

// toAPIPerfStats 把账本性能分布转为 RPC 契约结构；无样本的字段保持 nil。
func toAPIPerfStats(p ledger.PerfStats) api.LedgerPerfStats {
	return api.LedgerPerfStats{
		AvgTTFTMs: p.AvgTTFTMs,
		P50TTFTMs: p.P50TTFTMs,
		P90TTFTMs: p.P90TTFTMs,
		AvgTps:    p.AvgTps,
		P50Tps:    p.P50Tps,
		P90Tps:    p.P90Tps,
	}
}

// toAPIDailyHeatmapDay 把账本的热力图单日汇总转为 RPC 契约结构。
func toAPIDailyHeatmapDay(d ledger.DailyHeatmapDay) api.LedgerDailyHeatmapDay {
	return api.LedgerDailyHeatmapDay{
		Day:             d.Day,
		Requests:        d.Requests,
		Errors:          d.Errors,
		Usage:           toAPILedgerUsage(d.Usage),
		ReasoningTokens: d.ReasoningTokens,
		Perf:            toAPIPerfStats(d.Perf),
	}
}

// toAPIDailyTreeNode 把账本的层级树节点转为 RPC 契约结构。
func toAPIDailyTreeNode(n ledger.DailyTreeNode) api.LedgerDailyTreeNode {
	return api.LedgerDailyTreeNode{
		Key:             n.Key,
		Label:           n.Label,
		Requests:        n.Requests,
		Errors:          n.Errors,
		Usage:           toAPILedgerUsage(n.Usage),
		ReasoningTokens: n.ReasoningTokens,
		Perf:            toAPIPerfStats(n.Perf),
		Children:        toAPIDailyTreeNodes(n.Children),
	}
}

// toAPIDailyTreeNodes 递归转换层级树节点列表。
func toAPIDailyTreeNodes(nodes []ledger.DailyTreeNode) []api.LedgerDailyTreeNode {
	if len(nodes) == 0 {
		return nil
	}
	out := make([]api.LedgerDailyTreeNode, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, toAPIDailyTreeNode(n))
	}
	return out
}

// toAPICommEntry 把账本实时流水条目转为 RPC 契约结构。
func toAPICommEntry(e ledger.CommEntry) api.CommEntryInfo {
	return api.CommEntryInfo{
		ID:               e.ID,
		Ts:               e.Ts,
		Source:           e.Source,
		Provider:         e.Provider,
		AccountID:        e.AccountID,
		AccountNickname:  e.AccountNickname,
		Model:            e.Model,
		TaskID:           e.TaskID,
		TaskTitle:        e.TaskTitle,
		Status:           e.Status,
		ErrorMsg:         e.ErrorMsg,
		TTFTMs:           e.TTFTMs,
		DurationMs:       e.DurationMs,
		InputTokens:      e.InputTokens,
		OutputTokens:     e.OutputTokens,
		CacheReadTokens:  e.CacheReadTokens,
		CacheWriteTokens: e.CacheWriteTokens,
		ReasoningTokens:  e.ReasoningTokens,
		TokPerSec:        e.TokPerSec,
	}
}

// beginSessionTask 在会话 Turn 开始时登记任务；已有记录时按人工续跑累加次数。
func (s *providerService) beginSessionTask(taskID, title string) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	exists, err := ledgerSvc.HasTask(ctx, taskID)
	if err == nil && exists {
		if err := ledgerSvc.ResumeTask(ctx, ledger.TaskStart{
			TaskID: taskID, Title: title, Source: ledger.TaskSourceSession,
		}); err != nil {
			s.logger.Warn("记录会话续跑失败", "session", taskID, "err", err)
		}
		return
	}
	if err := ledgerSvc.StartTask(ctx, ledger.TaskStart{
		TaskID: taskID, Title: title, Source: ledger.TaskSourceSession,
	}); err != nil {
		s.logger.Warn("记录会话任务开始失败", "session", taskID, "err", err)
	}
}

// endSessionTask 在会话 Turn 结束时记录终态与本轮有效工作时长。
func (s *providerService) endSessionTask(taskID, status string, workMs int64) {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := ledgerSvc.EndTask(ctx, ledger.TaskEnd{TaskID: taskID, Status: status, WorkMs: workMs}); err != nil {
		s.logger.Warn("记录会话任务结束失败", "session", taskID, "err", err)
	}
}

// refreshLogs 分页返回续期与活动日志。
func (s *providerService) refreshLogs(ctx context.Context, p api.RefreshLogsListParams) (api.RefreshLogsListResult, error) {
	items, err := s.d.providers.ListRefreshLogs(ctx, store.RefreshLogFilter{
		Provider:  strings.TrimSpace(p.Provider),
		Status:    strings.TrimSpace(p.Status),
		AccountID: strings.TrimSpace(p.AccountID),
		BeforeTs:  p.BeforeTs,
		Limit:     p.Limit,
	})
	if err != nil {
		return api.RefreshLogsListResult{}, mapProviderError(err)
	}
	res := api.RefreshLogsListResult{Items: make([]api.RefreshLogItem, 0, len(items))}
	for _, item := range items {
		res.Items = append(res.Items, toRefreshLogItem(item))
	}
	return res, nil
}

// migratePreview 返回只读迁移预览，不产生任何写入。
func (s *providerService) migratePreview(ctx context.Context) (api.MigratePreviewResult, error) {
	res, err := migrate.Preview(ctx, migrateOptions())
	if err != nil {
		return api.MigratePreviewResult{}, rpc.InternalError(fmt.Sprintf("预览迁移失败：%v", err))
	}
	return toMigratePreview(res), nil
}

// migrateRun 执行只读幂等迁移；dryRun 为真时只返回预览计数。
func (s *providerService) migrateRun(ctx context.Context, p api.MigrateRunParams) (api.MigrateRunResult, error) {
	if p.DryRun {
		preview, err := migrate.Preview(ctx, migrateOptions())
		if err != nil {
			return api.MigrateRunResult{}, rpc.InternalError(fmt.Sprintf("预览迁移失败：%v", err))
		}
		return api.MigrateRunResult{
			Status:      migrate.StatusDone,
			Providers:   preview.Providers,
			Accounts:    preview.Accounts,
			LedgerDays:  preview.LedgerDays,
			Automations: preview.Automations,
			Contacts:    preview.Contacts,
			Warnings:    []string{},
		}, nil
	}
	s.mu.Lock()
	creds := s.creds
	s.mu.Unlock()
	if creds == nil {
		return api.MigrateRunResult{}, providerServiceUnavailable()
	}
	res, err := migrate.RunWithDB(ctx, s.d.db, creds, migrateOptions())
	if err != nil {
		return api.MigrateRunResult{}, rpc.InternalError(fmt.Sprintf("执行迁移失败：%v", err))
	}
	// 迁移会写入渠道与账号，必须刷新目录缓存并重绘卡片。
	if engine := s.currentEngine(); engine != nil {
		engine.InvalidateCatalogs()
	}
	s.publishProvidersChanged()
	return toMigrateRun(res), nil
}

// currentEngine 返回当前聚合引擎实例。
func (s *providerService) currentEngine() *aggregate.Engine {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.engine
}

// migrateOptions 返回缺省的迁移来源；目标位置固定为当前进程的数据根目录。
func migrateOptions() migrate.Options {
	return migrate.Options{}
}

// meterSessionTurn 把一轮会话的用量写入 Token 账本。
// 会话档位指向本机网关时由网关在请求路径上记账，此处跳过以避免重复双计。
func (s *providerService) meterSessionTurn(row store.Session, usage llm.Usage) {
	if usage.InputTokens <= 0 && usage.OutputTokens <= 0 {
		return
	}
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return
	}

	tier, ok := s.d.cfg.Get().Tiers[row.Tier]
	if !ok {
		return
	}
	if s.meteredByGateway(tier.Endpoint) {
		return
	}
	provider := strings.TrimSpace(tier.Channel)
	if provider == "" {
		provider = strings.TrimSpace(tier.Endpoint)
	}
	model := strings.TrimSpace(tier.Model)
	if provider == "" || model == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := ledgerSvc.Record(ctx, ledger.UsageRecord{
		Provider: provider,
		Model:    model,
		TaskID:   row.TaskID,
		Title:    row.Title,
		Usage:    usage,
	}); err != nil {
		s.logger.Warn("记录会话用量失败", "session", row.ID, "err", err)
	}
}

// meteredByGateway 判断档位端点是否指向本机网关：指向时该笔请求已由网关在请求路径上记账。
// 判定同时接受令牌文件一致与「回环地址 + 同一端口」两种证据，
// 因为网关 host 写成 localhost 而端点写 127.0.0.1 时，两者其实是同一个监听。
func (s *providerService) meteredByGateway(endpoint string) bool {
	cfg := s.d.cfg.Get()
	ep, ok := cfg.LLM.Endpoints[endpoint]
	if !ok {
		return false
	}
	if sameCredentialFile(ep.APIKeyFile, cfg.Gateway.APIKeyFile) {
		return true
	}
	return sameLoopbackEndpoint(ep.BaseURL, cfg.Gateway.Host, cfg.Gateway.Port)
}

// sameCredentialFile 比较两个令牌文件路径是否指向同一文件；展开 ~ 后按不区分大小写比较。
func sameCredentialFile(a, b string) bool {
	left, right := strings.TrimSpace(a), strings.TrimSpace(b)
	if left == "" || right == "" {
		return false
	}
	return strings.EqualFold(expandHomePath(left), expandHomePath(right))
}

// expandHomePath 把路径开头的 ~ 展开为当前用户主目录，并统一分隔符。
func expandHomePath(p string) string {
	if !strings.HasPrefix(p, "~") {
		return filepath.Clean(p)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.Getenv("USERPROFILE")
	}
	rest := strings.TrimLeft(strings.TrimPrefix(p, "~"), `/\`)
	if rest == "" {
		return filepath.Clean(home)
	}
	return filepath.Clean(filepath.Join(home, rest))
}

// sameLoopbackEndpoint 判断端点基址与本机网关是否为同一监听：都必须是回环地址且端口相同。
func sameLoopbackEndpoint(baseURL, host string, port int) bool {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Hostname() == "" {
		return false
	}
	if u.Port() == "" || u.Port() != strconv.Itoa(port) {
		return false
	}
	return isLoopbackHost(u.Hostname()) && isLoopbackHost(host)
}

// isLoopbackHost 判断主机名是否属于本机回环。
func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.TrimSpace(host)) {
	case "127.0.0.1", "localhost", "::1", "[::1]":
		return true
	default:
		return false
	}
}

// providerServiceUnavailable 返回 -32043：渠道中心或本地网关不可用。
func providerServiceUnavailable() error {
	return codedError{code: api.ErrGatewayUnavailable, msg: "渠道中心尚未就绪，请稍后重试"}
}

// providerNotFound 返回 -32040：渠道不在本轮 6 家范围内或未注册。
func providerNotFound(provider string) error {
	return codedError{code: api.ErrProviderNotFound, msg: fmt.Sprintf("渠道 %s 不存在或未注册", provider)}
}

// accountNotFound 返回 -32041：账号不存在。
func accountNotFound(accountID string) error {
	return codedError{code: api.ErrAccountNotFound, msg: fmt.Sprintf("账号 %s 不存在", accountID)}
}

// mapProviderError 把渠道中心的哨兵错误映射为 RPC 错误码与友好中文提示。
func mapProviderError(err error) error {
	if err == nil {
		return nil
	}
	var coded codedError
	if errors.As(err, &coded) {
		return err
	}
	switch {
	case errors.Is(err, core.ErrProviderNotFound):
		return codedError{code: api.ErrProviderNotFound, msg: core.FriendlyHintOf(err)}
	case errors.Is(err, core.ErrAccountNotFound), errors.Is(err, store.ErrNotFound):
		return codedError{code: api.ErrAccountNotFound, msg: core.FriendlyHintOf(err)}
	case errors.Is(err, core.ErrLoginInProgress):
		return codedError{code: api.ErrLoginInProgress, msg: core.FriendlyHintOf(err)}
	case errors.Is(err, store.ErrInvalidConfig):
		return rpc.InvalidConfig(err.Error())
	}
	var pe *core.ProviderError
	if errors.As(err, &pe) {
		return rpc.InternalError(core.FriendlyHintOf(err))
	}
	return rpc.InternalError(err.Error())
}

// toRefreshStatus 把渠道内部的续期结果映射为 RPC 契约的状态取值。
func toRefreshStatus(status string) string {
	switch status {
	case core.LogStatusOK:
		return api.RefreshStatusOK
	case core.LogStatusSkipped:
		return api.RefreshStatusSkipped
	default:
		return api.RefreshStatusFailed
	}
}

// friendlyOutcomeMessage 为失败与跳过结果补齐可展示的中文说明。
func friendlyOutcomeMessage(message, status string) string {
	message = strings.TrimSpace(message)
	if message != "" {
		return message
	}
	switch status {
	case core.LogStatusOK:
		return "续期成功"
	case core.LogStatusSkipped:
		return "该账号当前无需续期"
	default:
		return "续期失败，请查看续期日志"
	}
}

// ===== 结构转换 =====

// toProviderCards 把注册中心的总览卡片转为 RPC 契约结构。
func toProviderCards(items []core.ProviderSummary) []api.ProviderCard {
	cards := make([]api.ProviderCard, 0, len(items))
	for _, item := range items {
		cards = append(cards, api.ProviderCard{
			SupportsCheckin:       item.SupportsCheckin,
			SupportsOnboarding:    item.SupportsOnboarding,
			SupportsPermanentLock: item.SupportsPermanentLock,
			PermanentLocked:       item.PermanentLocked,
			EnabledModelCount:     item.EnabledModelCount,
			TotalModelCount:       item.TotalModelCount,
			Provider:              item.Provider,
			DisplayName:           item.DisplayName,
			Enabled:               item.Enabled,
			OrderIndex:            item.OrderIndex,
			AccountCount:          item.AccountCount,
			HealthyCount:          item.HealthyCount,
			EnabledCount:          item.EnabledCount,
			Quota:                 api.ProviderQuotaSummary{Remaining: item.Quota.Remaining, Total: item.Quota.Total, Unit: item.Quota.Unit, Unknown: item.Quota.Unknown},
			LastRefreshAt:         item.LastRefreshAt,
			LastError:             item.LastError,
		})
	}
	return cards
}

// toAccountInfos 把账号元数据转为 RPC 契约结构；凭据正文永不下发。
func toAccountInfos(items []store.ProviderAccount) []api.AccountInfo {
	out := make([]api.AccountInfo, 0, len(items))
	for _, a := range items {
		out = append(out, api.AccountInfo{
			ID:            a.ID,
			Provider:      a.Provider,
			Nickname:      a.Nickname,
			Enabled:       a.Enabled,
			Status:        a.Status,
			Refreshable:   a.Refreshable,
			LastError:     a.LastError,
			CreatedAt:     a.CreatedAt,
			ExpiresAt:     a.ExpiresAt,
			LastRefreshAt: a.LastRefreshAt,
			OrderIndex:    a.OrderIndex,
			ProxyURL:      core.MaskProxyURL(a.ProxyURL),
			RateLimits:    a.RateLimitsJSON,
			Quota:         a.QuotaJSON,
			Meta:          a.MetaJSON,
		})
	}
	return out
}

// toGatewayStatus 把网关运行状态转为 RPC 契约结构。
func toGatewayStatus(st gateway.Status) api.GatewayStatus {
	return api.GatewayStatus{
		Enabled:     st.Enabled,
		Running:     st.Running,
		Host:        st.Host,
		Port:        st.Port,
		AllowLan:    st.AllowLan,
		BaseURL:     st.BaseURL,
		TokenMasked: st.TokenMasked,
		Token:       st.Token,
		APIKeyFile:  st.APIKeyFile,
		Error:       st.Error,
	}
}

// toAPILedgerUsage 把账本用量转为 RPC 契约结构。
func toAPILedgerUsage(u ledger.Usage) api.LedgerUsageSummary {
	return api.LedgerUsageSummary{
		Requests:         u.Requests,
		InputTokens:      u.InputTokens,
		OutputTokens:     u.OutputTokens,
		CacheReadTokens:  u.CacheReadTokens,
		CacheWriteTokens: u.CacheWriteTokens,
	}
}

// toAggregateResult 把聚合配置转为 RPC 契约结构。
func toAggregateResult(s store.AggregateSettings) api.AggregateResult {
	return api.AggregateResult{
		OrderMode:  s.OrderMode,
		Merges:     s.Merges,
		Allowed:    s.Allowed,
		Rejections: s.Rejections,
		Order:      s.Order,
		UpdatedAt:  s.UpdatedAt,
	}
}

// toRefreshLogItem 把续期日志转为 RPC 契约结构。
func toRefreshLogItem(l store.RefreshLog) api.RefreshLogItem {
	return api.RefreshLogItem{
		ID:        l.ID,
		Ts:        l.Ts,
		Provider:  l.Provider,
		AccountID: l.AccountID,
		Action:    l.Action,
		Status:    l.Status,
		Summary:   l.Summary,
		Detail:    l.Detail,
	}
}

// toLedgerSummaryResult 把账本汇总转为 RPC 契约结构。
func toLedgerSummaryResult(s ledger.Summary) api.LedgerSummaryResult {
	res := api.LedgerSummaryResult{
		Range:      s.Range,
		From:       s.From,
		To:         s.To,
		Total:      toAPILedgerUsage(s.Total),
		Daily:      make([]api.LedgerDailyPoint, 0, len(s.Daily)),
		ByProvider: make([]api.LedgerProviderRow, 0, len(s.ByProvider)),
		ByModel:    make([]api.LedgerModelRow, 0, len(s.ByModel)),
		ByTask:     make([]api.LedgerTaskRow, 0, len(s.ByTask)),
	}
	for _, p := range s.Daily {
		res.Daily = append(res.Daily, api.LedgerDailyPoint{Day: p.Day, LedgerUsageSummary: toAPILedgerUsage(p.Usage)})
	}
	for _, p := range s.ByProvider {
		res.ByProvider = append(res.ByProvider, api.LedgerProviderRow{Provider: p.Provider, LedgerUsageSummary: toAPILedgerUsage(p.Usage)})
	}
	for _, m := range s.ByModel {
		res.ByModel = append(res.ByModel, api.LedgerModelRow{
			Provider: m.Provider, Model: m.Model, LedgerUsageSummary: toAPILedgerUsage(m.Usage),
		})
	}
	for _, t := range s.ByTask {
		res.ByTask = append(res.ByTask, api.LedgerTaskRow{
			TaskID: t.TaskID, Title: t.Title, Provider: t.Provider, Model: t.Model,
			LedgerUsageSummary: toAPILedgerUsage(t.Usage),
			FirstTs:            t.FirstTs,
			LastTs:             t.LastTs,
		})
	}
	return res
}

// toMigratePreview 把迁移预览转为 RPC 契约结构。
func toMigratePreview(r migrate.PreviewResult) api.MigratePreviewResult {
	res := api.MigratePreviewResult{
		Providers:   r.Providers,
		Accounts:    r.Accounts,
		LedgerDays:  r.LedgerDays,
		Automations: r.Automations,
		Contacts:    r.Contacts,
		Sources:     make([]api.MigrateSourcePreview, 0, len(r.Sources)),
	}
	for _, s := range r.Sources {
		res.Sources = append(res.Sources, api.MigrateSourcePreview{
			Name:   s.Name,
			Path:   s.Path,
			Exists: s.Exists,
			Items:  s.Items,
			Note:   s.Note,
		})
	}
	return res
}

// toMigrateRun 把迁移执行结果转为 RPC 契约结构。
func toMigrateRun(r migrate.RunResult) api.MigrateRunResult {
	warnings := r.Warnings
	if warnings == nil {
		warnings = []string{}
	}
	return api.MigrateRunResult{
		Status:      r.Status,
		Providers:   r.Providers,
		Accounts:    r.Accounts,
		LedgerDays:  r.LedgerDays,
		Automations: r.Automations,
		Contacts:    r.Contacts,
		Warnings:    warnings,
	}
}
