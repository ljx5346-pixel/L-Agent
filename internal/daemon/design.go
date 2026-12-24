package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/design/adapt"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	"github.com/ljx5346-pixel/L-Agent/internal/design/observe"
	"github.com/ljx5346-pixel/L-Agent/internal/design/preview"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

// designService 暴露本地设计工作台稿件目录的创建、枚举、详情查询及托管运行能力。
// 稿件根按工作区真实根解析，独立稿落 L 用户数据目录，删除会话不影响稿件；
// 退出时统一回收全部设计稿托管进程树。
type designService struct {
	d       *deps
	logger  *slog.Logger
	store   *catalog.Store
	history *history.Store

	mu           sync.Mutex
	runtime      *designrt.Manager
	preview      *preview.Manager
	observe      *observe.Manager
	previewCoord *designPreviewCoordinator
	stopped      bool
}

func newDesignService(d *deps) *designService {
	store := catalog.New()
	return &designService{
		d:       d,
		logger:  d.logger.With("module", "design"),
		store:   store,
		history: history.New(store),
	}
}

func (*designService) Name() string { return "design" }

// Start 初始化设计稿运行时管理器与独立预览管理器，并接入事件回调。
func (s *designService) Start(context.Context) error {
	mgr := designrt.NewManager(designrt.ManagerConfig{
		Logger:        s.logger,
		OnStatus:      s.handleRuntimeStatus,
		OnHMR:         s.onRuntimeHMR,
		OnBuild:       s.handleRuntimeBuild,
		OnDiagnostics: s.handleRuntimeDiagnostics,
	})
	prev := preview.NewManager(preview.ManagerConfig{
		Logger:   s.logger,
		Catalog:  s.store,
		History:  s.history,
		Runtime:  mgr,
		OnStatus: s.onPreviewStatus,
		OnClosed: s.onPreviewClosed,
	})
	coord := newDesignPreviewCoordinator(s.logger, s.d.bus, prev)
	s.mu.Lock()
	s.runtime = mgr
	s.preview = prev
	s.observe = observe.NewManager(s.store, prev)
	s.previewCoord = coord
	s.stopped = false
	s.mu.Unlock()
	return nil
}

// Stop 关闭全部独立预览源与托管设计稿运行实例并回收子进程树。
func (s *designService) Stop(context.Context) error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	observer := s.observe
	prev := s.preview
	mgr := s.runtime
	s.mu.Unlock()

	var prevErr error
	// 观察页关闭时仍需向预览管理器归还独立租约。
	if observer != nil {
		observer.Close()
	}
	if prev != nil {
		prevErr = prev.CloseAll()
	}
	if mgr == nil {
		return prevErr
	}
	return errors.Join(prevErr, wrapStopDesignRuntimeErr(mgr.CloseAll()))
}

func (s *designService) handleRuntimeStatus(st designrt.Status) {
	s.mu.Lock()
	prev := s.preview
	s.mu.Unlock()
	if prev != nil {
		prev.HandleRuntimeStatus(st)
	}
	s.onRuntimeStatus(st)
}

func (s *designService) handleRuntimeBuild(res designrt.BuildResult) {
	s.mu.Lock()
	prev := s.preview
	s.mu.Unlock()
	if prev != nil {
		prev.HandleRuntimeBuild(res)
	}
	s.onRuntimeBuild(res)
}

func (s *designService) handleRuntimeDiagnostics(snap designrt.DiagnosticsSnapshot) {
	s.mu.Lock()
	prev := s.preview
	s.mu.Unlock()
	if prev != nil {
		prev.HandleRuntimeDiagnostics(snap)
	}
	s.onRuntimeDiagnostics(snap)
}

func (s *designService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.DesignList, func(ctx context.Context, _ *rpc.Conn, p api.DesignListParams) (api.DesignListResult, error) {
		records, err := s.store.List(ctx, p.WorkspacePath)
		if err != nil {
			return api.DesignListResult{}, mapDesignError(err)
		}
		res := api.DesignListResult{Items: make([]api.DesignSummary, 0, len(records))}
		for _, rec := range records {
			res.Items = append(res.Items, toDesignSummary(rec))
		}
		return res, nil
	})

	rpc.Register(r, api.DesignCreate, func(ctx context.Context, _ *rpc.Conn, p api.DesignCreateParams) (api.DesignDetail, error) {
		rec, err := s.store.Create(ctx, p.WorkspacePath, catalog.CreateInput{
			Name:           p.Name,
			Framework:      p.Framework,
			Language:       p.Language,
			AdaptMode:      p.AdaptMode,
			TargetPackage:  p.TargetPackage,
			PackageManager: p.PackageManager,
			Styling:        p.Styling,
			Entry:          p.Entry,
			Pages:          p.Pages,
			Options:        p.Options,
		})
		if err != nil {
			return api.DesignDetail{}, mapDesignError(err)
		}
		// 创建后自动释放对应框架初始模板，已有源码文件永不覆写。
		if tplErr := designrt.EnsureTemplate(rec); tplErr != nil {
			s.logger.Warn("新建设计稿释放初始模板失败", "id", rec.Manifest.ID, "err", tplErr)
		} else {
			s.ensureTemplateAfterCreate(rec.Dir, rec.Manifest.Framework)
		}
		return toDesignInfo(rec), nil
	})

	s.registerHistoryRPC(r)
	s.registerRuntimeRPC(r)
	s.registerPreviewRPC(r)
	s.registerObserveRPC(r)
	rpc.Register(r, api.DesignAdapt, func(ctx context.Context, _ *rpc.Conn, p api.DesignAdaptParams) (api.DesignAdaptResult, error) {
		return adaptResult(ctx, p)
	})
}

// adaptResult 只读检测目标前端包的技术栈与组件复用计划，错误映射到 RPC 错误码。
func adaptResult(ctx context.Context, p api.DesignAdaptParams) (api.DesignAdaptResult, error) {
	result, err := adapt.Detect(ctx, p.WorkspacePath, adapt.Options{
		TargetPath: p.TargetPath,
		Overrides: adapt.Overrides{
			TargetPackage:  p.TargetPackage,
			Framework:      p.Framework,
			PackageManager: p.PackageManager,
			LockFile:       p.LockFile,
			Styling:        p.Styling,
			UILibrary:      p.UILibrary,
			ThemeFiles:     p.ThemeFiles,
			Aliases:        p.Aliases,
			Components:     p.Components,
		},
	})
	if err != nil {
		switch {
		case errors.Is(err, adapt.ErrWorkspace):
			return api.DesignAdaptResult{}, rpc.PathNotDir(err.Error())
		case errors.Is(err, adapt.ErrInvalid), errors.Is(err, adapt.ErrUnsafePath):
			return api.DesignAdaptResult{}, rpc.InvalidParams(err.Error())
		default:
			return api.DesignAdaptResult{}, err
		}
	}
	res := api.DesignAdaptResult{
		Status:        result.Status,
		WorkspaceFile: result.WorkspaceFile,
		UILibraries:   make([]api.DesignAdaptUILib, 0, len(result.UILibraries)),
		Evidence:      make([]api.DesignAdaptFact, 0, len(result.Evidence)),
		Options:       make([]api.DesignAdaptOption, 0, len(result.Options)),
		Candidates:    make([]api.DesignAdaptCandidate, 0, len(result.Candidates)),
		Reasons:       result.Reasons,
		Unreusable:    result.Unreusable,
	}
	for _, lib := range result.UILibraries {
		res.UILibraries = append(res.UILibraries, api.DesignAdaptUILib{
			Name: lib.Name, DisplayName: lib.DisplayName, Version: lib.Version, Source: lib.Source, Local: lib.Local,
		})
	}
	for _, fact := range result.Evidence {
		res.Evidence = append(res.Evidence, api.DesignAdaptFact{
			Field: fact.Field, Value: fact.Value, Source: fact.Source, Detail: fact.Detail,
		})
	}
	for _, option := range result.Options {
		res.Options = append(res.Options, api.DesignAdaptOption{
			Field: option.Field, Label: option.Label, Current: option.Current,
			Choices: option.Choices, Description: option.Description,
		})
	}
	for _, candidate := range result.Candidates {
		res.Candidates = append(res.Candidates, api.DesignAdaptCandidate{
			Path: candidate.Path, Name: candidate.Name, Framework: candidate.Framework,
		})
	}
	plan := result.Plan
	res.Plan = api.DesignAdaptPlan{
		SchemaVersion:      plan.SchemaVersion,
		Framework:          plan.Framework,
		Language:           plan.Language,
		TargetPackage:      plan.TargetPackage,
		PackageRoot:        plan.PackageRoot,
		WorkspaceRoot:      plan.WorkspaceRoot,
		PackageManager:     plan.PackageManager,
		LockFile:           plan.LockFile,
		Entry:              plan.Entry,
		UILibrary:          plan.UILibrary,
		Styling:            plan.Styling,
		ThemeFiles:         plan.ThemeFiles,
		StyleFiles:         plan.StyleFiles,
		Themes:             plan.Themes,
		DefaultTheme:       plan.DefaultTheme,
		TokenNames:         plan.TokenNames,
		Aliases:            plan.Aliases,
		FrameworkInstances: plan.FrameworkInstances,
		Components:         make([]api.DesignAdaptComponent, 0, len(plan.Components)),
		Excluded:           make([]api.DesignAdaptExcluded, 0, len(plan.Excluded)),
	}
	for _, component := range plan.Components {
		res.Plan.Components = append(res.Plan.Components, api.DesignAdaptComponent{
			Name: component.Name, ImportedName: component.ImportedName, Package: component.Package,
			Source: component.Source, SourceRel: component.SourceRel, Kind: component.Kind, Reason: component.Reason,
		})
	}
	for _, item := range plan.Excluded {
		res.Plan.Excluded = append(res.Plan.Excluded, api.DesignAdaptExcluded{
			Path: item.Path, AbsPath: item.AbsPath, Reason: item.Reason,
		})
	}
	return res, nil
}

// mapDesignError 把 catalog 的哨兵错误映射为 RPC 错误码。
func mapDesignError(err error) error {
	switch {
	case errors.Is(err, catalog.ErrNotFound):
		return rpc.NewError(api.ErrDesignNotFound, err.Error())
	case errors.Is(err, catalog.ErrWorkspace):
		return rpc.PathNotDir(err.Error())
	case errors.Is(err, catalog.ErrConflict):
		return rpc.NewError(api.ErrDesignConflict, err.Error())
	case errors.Is(err, catalog.ErrInvalid), errors.Is(err, catalog.ErrUnsafePath):
		return rpc.InvalidParams(err.Error())
	}
	return err
}

func toDesignSummary(rec catalog.Record) api.DesignSummary {
	m := rec.Manifest
	return api.DesignSummary{
		ID:                 m.ID,
		Name:               m.Name,
		WorkspacePath:      rec.WorkspacePath,
		Dir:                rec.Dir,
		Entry:              m.Entry,
		Revision:           m.Revision,
		ArtifactGeneration: m.ArtifactGeneration,
		Framework:          m.Framework,
		Language:           m.Language,
		AdaptMode:          m.AdaptMode,
		UpdatedAt:          m.UpdatedAt,
	}
}

func toDesignInfo(rec catalog.Record) api.DesignDetail {
	m := rec.Manifest
	pages := make([]string, 0, len(m.Pages))
	pages = append(pages, m.Pages...)
	var options map[string]json.RawMessage
	if len(m.Options) > 0 {
		options = make(map[string]json.RawMessage, len(m.Options))
		for k, v := range m.Options {
			options[k] = append(json.RawMessage(nil), v...)
		}
	}
	return api.DesignDetail{
		ID:                 m.ID,
		Name:               m.Name,
		WorkspacePath:      rec.WorkspacePath,
		Dir:                rec.Dir,
		ManifestPath:       rec.ManifestPath,
		Entry:              m.Entry,
		Pages:              pages,
		Revision:           m.Revision,
		ArtifactGeneration: m.ArtifactGeneration,
		Framework:          m.Framework,
		Language:           m.Language,
		AdaptMode:          m.AdaptMode,
		TargetPackage:      m.TargetPackage,
		PackageManager:     m.PackageManager,
		Styling:            m.Styling,
		Source: api.DesignSource{
			Kind:     m.Source.Kind,
			DesignID: m.Source.DesignID,
			Revision: m.Source.Revision,
		},
		Options:   options,
		CreatedAt: m.CreatedAt,
		UpdatedAt: m.UpdatedAt,
	}
}
