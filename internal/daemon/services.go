package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/buildinfo"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// statelessService 为没有启停动作的服务提供空的 Start 与 Stop。
type statelessService struct{}

func (statelessService) Start(context.Context) error { return nil }
func (statelessService) Stop(context.Context) error  { return nil }

// systemService 提供握手结果、存活探测、服务状态与关闭请求。
type systemService struct {
	statelessService
	d *deps
}

func newSystemService(d *deps) Service { return &systemService{d: d} }

func (*systemService) Name() string { return "system" }

func (s *systemService) RegisterRPC(r *rpc.Router) {
	// 协议版本校验由 rpc 层内置完成，此处只生成握手结果。
	rpc.Register(r, api.SystemHello, func(context.Context, *rpc.Conn, api.HelloParams) (api.HelloResult, error) {
		return api.HelloResult{Protocol: api.ProtocolVersion, Version: buildinfo.Version, Pid: os.Getpid()}, nil
	})
	rpc.Register(r, api.SystemPing, func(context.Context, *rpc.Conn, api.Empty) (api.Empty, error) {
		return api.Empty{}, nil
	})
	rpc.Register(r, api.SystemStatus, func(context.Context, *rpc.Conn, api.Empty) (api.StatusResult, error) {
		return api.StatusResult{
			Version:   buildinfo.Version,
			Pid:       os.Getpid(),
			StartedAt: s.d.startedAt.UnixMilli(),
			Home:      paths.Home(),
		}, nil
	})
	// shutdown 只投递请求，关闭流程在响应写出之后才开始。
	rpc.Register(r, api.SystemShutdown, func(context.Context, *rpc.Conn, api.Empty) (api.Empty, error) {
		s.d.shutdown()
		return api.Empty{}, nil
	})
}

// workspaceService 提供工作目录与布局的读写。
type workspaceService struct {
	statelessService
	d *deps
}

func newWorkspaceService(d *deps) Service { return &workspaceService{d: d} }

func (*workspaceService) Name() string { return "workspace" }

func (s *workspaceService) list(ctx context.Context) (api.WorkspaceListResult, error) {
	items, err := s.d.workspaces.List(ctx)
	if err != nil {
		return api.WorkspaceListResult{}, err
	}
	res := api.WorkspaceListResult{Items: make([]api.WorkspaceItem, 0, len(items))}
	for _, w := range items {
		res.Items = append(res.Items, toWorkspaceItem(w))
	}
	return res, nil
}

// toWorkspaceItem 实时检查目录是否存在，Exists 不入库。
func toWorkspaceItem(w store.Workspace) api.WorkspaceItem {
	info, err := os.Stat(w.Path)
	return api.WorkspaceItem{
		Path:         w.Path,
		Favorite:     w.Favorite,
		LastOpenedAt: w.LastOpenedAt,
		Exists:       err == nil && info.IsDir(),
	}
}

// publishChanged 以 workspace.list 的结果发布 workspace.changed。
func (s *workspaceService) publishChanged(ctx context.Context) {
	res, err := s.list(ctx)
	if err != nil {
		s.d.logger.Warn("发布 workspace.changed 失败", "err", err)
		return
	}
	s.d.bus.Publish(api.TopicWorkspaceChanged, res)
}

// mapStoreError 把 store 与 llm 的哨兵错误映射为 RPC 错误码。
// 会话相关业务只经本函数转换错误，故 store.ErrNotFound 统一映射为会话不存在。
func mapStoreError(err error) error {
	switch {
	case errors.Is(err, store.ErrPathNotDir):
		return rpc.PathNotDir(err.Error())
	case errors.Is(err, store.ErrInvalidConfig):
		return rpc.InvalidConfig(err.Error())
	case errors.Is(err, store.ErrNotFound):
		return rpc.SessionNotFound(err.Error())
	case errors.Is(err, llm.ErrUnknownTier),
		errors.Is(err, llm.ErrUnknownEndpoint),
		errors.Is(err, llm.ErrUnsupportedProtocol):
		return rpc.TierUnavailable(err.Error())
	}
	return err
}

func (s *workspaceService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.WorkspaceList, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.WorkspaceListResult, error) {
		return s.list(ctx)
	})
	rpc.Register(r, api.WorkspaceOpen, func(ctx context.Context, _ *rpc.Conn, p api.WorkspaceOpenParams) (api.WorkspaceItem, error) {
		w, err := s.d.workspaces.Touch(ctx, p.Path)
		if err != nil {
			return api.WorkspaceItem{}, mapStoreError(err)
		}
		s.publishChanged(ctx)
		return toWorkspaceItem(w), nil
	})
	rpc.Register(r, api.WorkspaceFavorite, func(ctx context.Context, _ *rpc.Conn, p api.WorkspaceFavoriteParams) (api.Empty, error) {
		if err := s.d.workspaces.SetFavorite(ctx, p.Path, p.On); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		s.publishChanged(ctx)
		return api.Empty{}, nil
	})
	rpc.Register(r, api.WorkspaceRemove, func(ctx context.Context, _ *rpc.Conn, p api.WorkspaceRemoveParams) (api.Empty, error) {
		if err := s.d.workspaces.Remove(ctx, p.Path); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		s.publishChanged(ctx)
		return api.Empty{}, nil
	})
	rpc.Register(r, api.LayoutGet, func(ctx context.Context, _ *rpc.Conn, p api.LayoutGetParams) (api.LayoutGetResult, error) {
		data, err := s.d.layouts.Get(ctx, p.Path)
		if err != nil {
			return api.LayoutGetResult{}, mapStoreError(err)
		}
		return api.LayoutGetResult{Data: data}, nil
	})
	rpc.Register(r, api.LayoutSave, func(ctx context.Context, _ *rpc.Conn, p api.LayoutSaveParams) (api.Empty, error) {
		if !json.Valid(p.Data) {
			return api.Empty{}, rpc.InvalidParams("data 必须是合法 JSON")
		}
		if err := s.d.layouts.Save(ctx, p.Path, p.Data); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		return api.Empty{}, nil
	})
}

// configService 提供 config.yaml 中界面配置的读写。
type configService struct {
	statelessService
	d *deps
}

func newConfigService(d *deps) Service { return &configService{d: d} }

func (*configService) Name() string { return "config" }

func (s *configService) result() api.ConfigResult {
	cfg := s.d.cfg.Get()
	return api.ConfigResult{Skin: cfg.UI.Skin, ApprovalPolicy: cfg.Approval.DefaultPolicy}
}

func (s *configService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.ConfigGet, func(context.Context, *rpc.Conn, api.Empty) (api.ConfigResult, error) {
		return s.result(), nil
	})
	rpc.Register(r, api.ConfigSetApproval, func(_ context.Context, _ *rpc.Conn, p api.SetApprovalParams) (api.Empty, error) {
		if err := s.d.cfg.Update(func(c *store.Config) { c.Approval.DefaultPolicy = p.ApprovalPolicy }); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		s.d.bus.Publish(api.TopicConfigChanged, s.result())
		return api.Empty{}, nil
	})
	rpc.Register(r, api.ConfigSetSkin, func(_ context.Context, _ *rpc.Conn, p api.SetSkinParams) (api.Empty, error) {
		if err := s.d.cfg.Update(func(c *store.Config) { c.UI.Skin = p.Skin }); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		s.d.bus.Publish(api.TopicConfigChanged, s.result())
		return api.Empty{}, nil
	})
	rpc.Register(r, api.SystemFeaturesGet, func(context.Context, *rpc.Conn, api.Empty) (api.SystemFeaturesResult, error) {
		return api.ReadSystemFeatures(s.d.cfg), nil
	})
	rpc.Register(r, api.SystemFeaturesSet, func(_ context.Context, _ *rpc.Conn, p api.SystemFeaturesSetParams) (api.Empty, error) {
		if err := api.SaveSystemFeatures(s.d.cfg, p); err != nil {
			return api.Empty{}, mapStoreError(err)
		}
		return api.Empty{}, nil
	})
}

// StatusSource 是状态栏字段的数据源。
type StatusSource interface {
	// Fields 返回该数据源当前的全部字段，须并发安全。
	Fields() []api.StatusField
}

// WIPSource 是状态栏 WIP 项的数据源，返回本进程当前运行中的下发任务数。
// 除作为 StatusSource 提供 WIP 字段外，还单独参与 StatusSnapshotResult.WIP 的计数汇总。
type WIPSource interface {
	WIP() int
}

// statusService 汇总各 StatusSource 的字段；数据源按注册顺序排列。
type statusService struct {
	statelessService
	d *deps

	mu      sync.RWMutex
	sources []StatusSource
	// wipSources 是同时实现 WIPSource 的数据源，用于填充 StatusSnapshotResult.WIP。
	wipSources []WIPSource
}

func newStatusService(d *deps) *statusService {
	s := &statusService{d: d}
	s.RegisterSource(placeholderSource{})
	return s
}

func (*statusService) Name() string { return "status" }

// RegisterSource 追加数据源，后续里程碑的模块在 Start 阶段调用。
// 数据源同时实现 WIPSource 时一并登记，状态栏快照据此填充 WIP 计数。
func (s *statusService) RegisterSource(src StatusSource) {
	s.mu.Lock()
	s.sources = append(s.sources, src)
	if wip, ok := src.(WIPSource); ok {
		s.wipSources = append(s.wipSources, wip)
	}
	s.mu.Unlock()
}

// snapshot 按注册顺序合并各数据源的字段。同一 Key 只保留一个字段，
// 由后注册的数据源原位覆盖先注册者：后续里程碑接管某个既有字段时不会出现重复项，
// 也不会打乱状态栏的字段次序。WIP 计数取全部 WIPSource 之和。
func (s *statusService) snapshot() api.StatusSnapshotResult {
	s.mu.RLock()
	defer s.mu.RUnlock()
	res := api.StatusSnapshotResult{Fields: []api.StatusField{}}
	index := make(map[string]int)
	for _, src := range s.sources {
		for _, f := range src.Fields() {
			if i, ok := index[f.Key]; ok {
				res.Fields[i] = f
				continue
			}
			index[f.Key] = len(res.Fields)
			res.Fields = append(res.Fields, f)
		}
	}
	for _, wip := range s.wipSources {
		res.WIP += wip.WIP()
	}
	return res
}

// NotifyChanged 在任一数据源的字段变化后调用，发布 status.changed。
func (s *statusService) NotifyChanged() {
	s.d.bus.Publish(api.TopicStatusChanged, s.snapshot())
}

func (s *statusService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.StatusSnapshot, func(context.Context, *rpc.Conn, api.Empty) (api.StatusSnapshotResult, error) {
		return s.snapshot(), nil
	})
}

// placeholderSource 是 M0 的占位数据源，各字段留空，由后续里程碑的真实数据源取代。
type placeholderSource struct{}

func (placeholderSource) Fields() []api.StatusField {
	return []api.StatusField{
		{Key: "wip", Label: "WIP"},
		{Key: "quota", Label: "额度池"},
		{Key: statusFieldToday, Label: "今日用量"},
		{Key: "tasks", Label: "后台任务", Value: "0"},
		{Key: statusFieldWeixin, Label: "微信"},
	}
}

// 状态栏字段键：quota 与 today 由渠道中心服务接管 M0 占位数据源的同名字段。
const (
	statusFieldQuota    = "quota"
	statusPartAccounts  = "accounts"
	statusPartProviders = "providers"
	// statusFieldToday 是今日用量字段的键；M0 占位数据源沿用同一个键。
	statusFieldToday = "today"
	// statusFieldWeixin 是微信连接状态字段的键；由微信渠道服务接管。
	statusFieldWeixin = "weixin"
)

// 状态栏字段的语义级别，与前端 StatusFieldLevel 取值一致。
const (
	statusLevelOK   = "ok"
	statusLevelWarn = "warn"
	statusLevelErr  = "err"
)

// Fields 实现 StatusSource：实时更新额度池与今日用量两个字段。
// 额度池展示健康账号数与在线供应商数，异常时降级为 warn/err；
// 今日用量格式化为 12.4K / 1.8M 形态。WIP 等既有字段由各自数据源提供，此处不改动。
func (s *providerService) Fields() []api.StatusField {
	quotaValue, quotaLevel, quotaParts := s.quotaField()
	return []api.StatusField{
		{Key: statusFieldQuota, Label: "额度池", Value: quotaValue, Level: quotaLevel, Parts: quotaParts},
		{Key: statusFieldToday, Label: "今日用量", Value: s.todayField(), Level: statusLevelOK},
	}
}

// quotaField 汇总健康账号数与在线供应商数；无可用账号或全部渠道停用时降级为警示。
func (s *providerService) quotaField() (string, string, []api.StatusFieldPart) {
	s.mu.Lock()
	pool := s.pool
	s.mu.Unlock()
	if pool == nil {
		return "", "", nil
	}
	ctx := context.Background()
	accounts, err := pool.ListAccounts(ctx, "")
	if err != nil {
		return "", statusLevelErr, nil
	}
	configs, err := pool.ListConfigs(ctx)
	if err != nil {
		return "", statusLevelErr, nil
	}

	enabledProviders := 0
	for _, cfg := range configs {
		if cfg.Enabled {
			enabledProviders++
		}
	}
	healthy := 0
	for _, acc := range accounts {
		if acc.Enabled && acc.Status == store.AccountStatusOK {
			healthy++
		}
	}

	value := fmt.Sprintf("%d 账号 / %d 渠道", healthy, enabledProviders)
	parts := []api.StatusFieldPart{
		{Key: statusPartAccounts, Label: "账号", Value: fmt.Sprintf("%d 账号", healthy), Count: &healthy},
		{Key: statusPartProviders, Label: "渠道", Value: fmt.Sprintf("%d 渠道", enabledProviders), Count: &enabledProviders},
	}
	switch {
	case enabledProviders == 0:
		return value, statusLevelErr, parts
	case healthy == 0:
		return value, statusLevelWarn, parts
	default:
		return value, statusLevelOK, parts
	}
}

// todayField 返回格式化后的今日总 Token（12.4K / 1.8M）；账本不可用时留空。
func (s *providerService) todayField() string {
	s.mu.Lock()
	ledgerSvc := s.ledger
	s.mu.Unlock()
	if ledgerSvc == nil {
		return ""
	}
	usage, err := ledgerSvc.TodayTotal(context.Background())
	if err != nil {
		return ""
	}
	return formatTokens(usage.TotalTokens())
}

// formatTokens 把 Token 数压缩为界面可直接展示的短格式。
func formatTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%.1fK", float64(n)/1_000)
	default:
		return strconv.FormatInt(n, 10)
	}
}
