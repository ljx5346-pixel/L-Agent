package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

func (s *designService) runtimeManager() (*designrt.Manager, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runtime == nil {
		return nil, rpc.InternalError("设计运行时服务尚未就绪")
	}
	return s.runtime, nil
}

func (s *designService) registerRuntimeRPC(r *rpc.Router) {
	rpc.Register(r, api.DesignRuntimeOpen, func(ctx context.Context, _ *rpc.Conn, p api.DesignRuntimeOpenParams) (api.DesignRuntimeOpenResult, error) {
		return s.openRuntime(ctx, p)
	})
	rpc.Register(r, api.DesignRuntimeClose, func(ctx context.Context, _ *rpc.Conn, p api.DesignRuntimeCloseParams) (api.DesignRuntimeStatusResult, error) {
		return s.closeRuntime(ctx, p)
	})
	rpc.Register(r, api.DesignRuntimeStatus, func(ctx context.Context, _ *rpc.Conn, p api.DesignRuntimeStatusParams) (api.DesignRuntimeStatusResult, error) {
		return s.runtimeStatus(ctx, p)
	})
	rpc.Register(r, api.DesignRuntimeBuild, func(ctx context.Context, _ *rpc.Conn, p api.DesignRuntimeBuildParams) (api.DesignRuntimeBuildResult, error) {
		return s.buildRuntime(ctx, p)
	})
	rpc.Register(r, api.DesignRuntimeDiagnostics, func(ctx context.Context, _ *rpc.Conn, p api.DesignRuntimeDiagnosticsParams) (api.DesignRuntimeDiagnosticsResult, error) {
		return s.runtimeDiagnostics(ctx, p)
	})
}

func (s *designService) openRuntime(ctx context.Context, p api.DesignRuntimeOpenParams) (api.DesignRuntimeOpenResult, error) {
	mgr, err := s.runtimeManager()
	if err != nil {
		return api.DesignRuntimeOpenResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignRuntimeOpenResult{}, mapDesignError(err)
	}
	res, err := mgr.Open(ctx, rec, designrt.OpenOptions{
		LeaseOwner:     p.LeaseOwner,
		AllowedOrigins: p.AllowedOrigins,
		Offline:        p.Offline,
		Async:          p.Async,
	})
	if err != nil {
		return api.DesignRuntimeOpenResult{}, mapDesignRuntimeError(err)
	}
	return api.DesignRuntimeOpenResult{
		LeaseID:                   res.LeaseID,
		DesignRuntimeStatusResult: toDesignRuntimeStatus(res.Status),
	}, nil
}

func (s *designService) closeRuntime(ctx context.Context, p api.DesignRuntimeCloseParams) (api.DesignRuntimeStatusResult, error) {
	mgr, err := s.runtimeManager()
	if err != nil {
		return api.DesignRuntimeStatusResult{}, err
	}
	if strings.TrimSpace(p.LeaseID) != "" {
		st, err := mgr.CloseLease(p.LeaseID, p.Immediate)
		if err != nil {
			return api.DesignRuntimeStatusResult{}, mapDesignRuntimeError(err)
		}
		return toDesignRuntimeStatus(st), nil
	}
	if strings.TrimSpace(p.ID) == "" {
		return api.DesignRuntimeStatusResult{}, rpc.InvalidParams("leaseId 与 id 不能同时为空")
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignRuntimeStatusResult{}, mapDesignError(err)
	}
	st, err := mgr.CloseDraft(rec)
	if err != nil {
		return api.DesignRuntimeStatusResult{}, mapDesignRuntimeError(err)
	}
	return toDesignRuntimeStatus(st), nil
}

func (s *designService) runtimeStatus(ctx context.Context, p api.DesignRuntimeStatusParams) (api.DesignRuntimeStatusResult, error) {
	mgr, err := s.runtimeManager()
	if err != nil {
		return api.DesignRuntimeStatusResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignRuntimeStatusResult{}, mapDesignError(err)
	}
	return toDesignRuntimeStatus(mgr.Status(rec)), nil
}

func (s *designService) buildRuntime(ctx context.Context, p api.DesignRuntimeBuildParams) (api.DesignRuntimeBuildResult, error) {
	mgr, err := s.runtimeManager()
	if err != nil {
		return api.DesignRuntimeBuildResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignRuntimeBuildResult{}, mapDesignError(err)
	}
	res, err := mgr.Build(ctx, rec, designrt.BuildOptions{
		Offline:   p.Offline,
		Sourcemap: p.Sourcemap,
	})
	if err != nil {
		// 构建失败但已有结构化诊断时返回结构化结果，便于调用方直接定位错误并保留旧产物；
		// 仅在上下文取消、管理器关闭或环境不可用且无产物时返回 RPC 错误。
		if errors.Is(err, designrt.ErrBuildFailed) {
			return toDesignRuntimeBuildResult(res), nil
		}
		return api.DesignRuntimeBuildResult{}, mapDesignRuntimeError(err)
	}
	return toDesignRuntimeBuildResult(res), nil
}

func (s *designService) runtimeDiagnostics(ctx context.Context, p api.DesignRuntimeDiagnosticsParams) (api.DesignRuntimeDiagnosticsResult, error) {
	mgr, err := s.runtimeManager()
	if err != nil {
		return api.DesignRuntimeDiagnosticsResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignRuntimeDiagnosticsResult{}, mapDesignError(err)
	}
	return toDesignRuntimeDiagnostics(mgr.Diagnostics(rec)), nil
}

func (s *designService) onRuntimeStatus(st designrt.Status) {
	s.d.bus.Publish(api.TopicDesignRuntimeStatus, toDesignRuntimeStatus(st))
}

func (s *designService) onRuntimeHMR(ev designrt.HMREvent) {
	s.d.bus.Publish(api.TopicDesignRuntimeHMR, api.DesignRuntimeHMREvent{
		ID:               ev.ID,
		WorkspacePath:    ev.WorkspacePath,
		Event:            ev.Event,
		Files:            slices.Clone(ev.Files),
		SourceGeneration: ev.SourceGeneration,
		Timestamp:        ev.Timestamp,
	})
}

func (s *designService) onRuntimeBuild(res designrt.BuildResult) {
	s.d.bus.Publish(api.TopicDesignRuntimeBuild, api.DesignRuntimeBuildEvent{
		ID:                 res.ID,
		WorkspacePath:      res.WorkspacePath,
		Success:            res.Success,
		SourceGeneration:   res.SourceGeneration,
		ArtifactGeneration: res.ArtifactGeneration,
		HasArtifact:        res.HasArtifact,
		ArtifactDir:        res.ArtifactDir,
		ArtifactStale:      res.ArtifactStale,
		DurationMs:         res.DurationMs,
		Files:              slices.Clone(res.Files),
		Diagnostics:        toAPIDiagnostics(res.Diagnostics),
		Timestamp:          time.Now().UnixMilli(),
	})
}

func (s *designService) onRuntimeDiagnostics(snap designrt.DiagnosticsSnapshot) {
	s.d.bus.Publish(api.TopicDesignRuntimeDiagnostics, toDesignRuntimeDiagnostics(snap))
}

func mapDesignRuntimeError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, designrt.ErrEnvUnavailable):
		return rpc.NewError(api.ErrDesignEnvUnavailable, err.Error())
	case errors.Is(err, designrt.ErrBuildFailed):
		return rpc.NewError(api.ErrDesignBuildFailed, err.Error())
	case errors.Is(err, designrt.ErrNotRunning), errors.Is(err, designrt.ErrStartFailed), errors.Is(err, designrt.ErrClosed):
		return rpc.NewError(api.ErrDesignRuntimeUnavailable, err.Error())
	case errors.Is(err, designrt.ErrInvalidParam):
		return rpc.InvalidParams(err.Error())
	}
	return mapDesignError(err)
}

func toDesignRuntimeStatus(st designrt.Status) api.DesignRuntimeStatusResult {
	var issue *api.DesignRuntimeEnvIssue
	if st.EnvIssue != nil {
		issue = &api.DesignRuntimeEnvIssue{
			Kind:    st.EnvIssue.Kind,
			Message: st.EnvIssue.Message,
			Retry:   st.EnvIssue.Retry,
		}
	}
	var lastBuild *api.DesignRuntimeBuildInfo
	if st.LastBuild != nil {
		lastBuild = &api.DesignRuntimeBuildInfo{
			Generation:  st.LastBuild.Generation,
			Success:     st.LastBuild.Success,
			DurationMs:  st.LastBuild.DurationMs,
			Files:       slices.Clone(st.LastBuild.Files),
			ArtifactDir: st.LastBuild.ArtifactDir,
			FinishedAt:  st.LastBuild.FinishedAt,
			Error:       st.LastBuild.Error,
		}
	}
	return api.DesignRuntimeStatusResult{
		ID:                 st.ID,
		WorkspacePath:      st.WorkspacePath,
		Dir:                st.Dir,
		Framework:          st.Framework,
		AdaptMode:          st.AdaptMode,
		Adapted:            st.Adapted,
		Status:             st.Status,
		DevURL:             st.DevURL,
		Host:               st.Host,
		Port:               st.Port,
		SourceGeneration:   st.SourceGeneration,
		ArtifactGeneration: st.ArtifactGeneration,
		HasArtifact:        st.HasArtifact,
		ArtifactDir:        st.ArtifactDir,
		ArtifactStale:      st.ArtifactStale,
		LeaseCount:         st.LeaseCount,
		EnvIssue:           issue,
		Diagnostics:        toAPIDiagnostics(st.Diagnostics),
		LastBuild:          lastBuild,
		UpdatedAt:          st.UpdatedAt,
	}
}

func toDesignRuntimeBuildResult(res designrt.BuildResult) api.DesignRuntimeBuildResult {
	var issue *api.DesignRuntimeEnvIssue
	if res.EnvIssue != nil {
		issue = &api.DesignRuntimeEnvIssue{
			Kind:    res.EnvIssue.Kind,
			Message: res.EnvIssue.Message,
			Retry:   res.EnvIssue.Retry,
		}
	}
	return api.DesignRuntimeBuildResult{
		ID:                 res.ID,
		WorkspacePath:      res.WorkspacePath,
		Success:            res.Success,
		SourceGeneration:   res.SourceGeneration,
		ArtifactGeneration: res.ArtifactGeneration,
		HasArtifact:        res.HasArtifact,
		ArtifactDir:        res.ArtifactDir,
		ArtifactStale:      res.ArtifactStale,
		DurationMs:         res.DurationMs,
		Files:              slices.Clone(res.Files),
		EnvIssue:           issue,
		Diagnostics:        toAPIDiagnostics(res.Diagnostics),
	}
}

func toDesignRuntimeDiagnostics(snap designrt.DiagnosticsSnapshot) api.DesignRuntimeDiagnosticsResult {
	var issue *api.DesignRuntimeEnvIssue
	if snap.EnvIssue != nil {
		issue = &api.DesignRuntimeEnvIssue{
			Kind:    snap.EnvIssue.Kind,
			Message: snap.EnvIssue.Message,
			Retry:   snap.EnvIssue.Retry,
		}
	}
	logs := make([]api.DesignRuntimeLogEntry, 0, len(snap.RecentLogs))
	for _, entry := range snap.RecentLogs {
		logs = append(logs, api.DesignRuntimeLogEntry{
			Level:     entry.Level,
			Message:   entry.Message,
			Timestamp: entry.Timestamp,
		})
	}
	return api.DesignRuntimeDiagnosticsResult{
		ID:                 snap.ID,
		WorkspacePath:      snap.WorkspacePath,
		Status:             snap.Status,
		SourceGeneration:   snap.SourceGeneration,
		ArtifactGeneration: snap.ArtifactGeneration,
		HasArtifact:        snap.HasArtifact,
		ArtifactDir:        snap.ArtifactDir,
		ArtifactStale:      snap.ArtifactStale,
		EnvIssue:           issue,
		Diagnostics:        toAPIDiagnostics(snap.Diagnostics),
		RecentLogs:         logs,
	}
}

func toAPIDiagnostics(diags []designrt.Diagnostic) []api.DesignRuntimeDiagnostic {
	out := make([]api.DesignRuntimeDiagnostic, 0, len(diags))
	for _, d := range diags {
		out = append(out, api.DesignRuntimeDiagnostic{
			Phase:      d.Phase,
			Code:       d.Code,
			Message:    d.Message,
			File:       d.File,
			Line:       d.Line,
			Column:     d.Column,
			Frame:      d.Frame,
			Generation: d.Generation,
			Timestamp:  d.Timestamp,
		})
	}
	return out
}

func (s *designService) ensureTemplateAfterCreate(recDir, framework string) {
	if s.logger != nil {
		s.logger.Debug("已为新建设计稿释放初始模板", "dir", recDir, "framework", framework)
	}
}

func wrapStopDesignRuntimeErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("关闭全部设计稿运行实例失败: %w", err)
}
