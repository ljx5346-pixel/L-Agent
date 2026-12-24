package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/bus"
	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/preview"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const defaultPreviewClaimTimeout = 500 * time.Millisecond

type previewClaimDecision struct {
	WindowID string
}

type pendingPreviewClaim struct {
	openID        string
	workspacePath string
	id            string
	revision      int
	previewKey    string
	url           string

	mu      sync.Mutex
	claimed bool
	closed  bool
	ch      chan previewClaimDecision
}

// designPreviewCoordinator 负责按工作区投递打开事件、等待桌面认领、未认领时系统浏览器去重唤起及预览关闭通知。
type designPreviewCoordinator struct {
	logger       *slog.Logger
	bus          bus.Bus
	preview      *preview.Manager
	claimTimeout time.Duration
	openBrowser  func(string) error

	mu            sync.Mutex
	pendingClaims map[string]*pendingPreviewClaim
}

func newDesignPreviewCoordinator(logger *slog.Logger, b bus.Bus, prev *preview.Manager) *designPreviewCoordinator {
	return &designPreviewCoordinator{
		logger:        logger,
		bus:           b,
		preview:       prev,
		claimTimeout:  defaultPreviewClaimTimeout,
		openBrowser:   browser.OpenURL,
		pendingClaims: make(map[string]*pendingPreviewClaim),
	}
}

func (s *designService) previewServices() (*preview.Manager, *designPreviewCoordinator, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.preview == nil || s.previewCoord == nil {
		return nil, nil, rpc.InternalError("设计预览服务尚未就绪")
	}
	return s.preview, s.previewCoord, nil
}

func (s *designService) registerPreviewRPC(r *rpc.Router) {
	rpc.Register(r, api.DesignPreviewOpen, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewOpenParams) (api.DesignPreviewOpenResult, error) {
		return s.openPreview(ctx, p)
	})
	rpc.Register(r, api.DesignPreviewClose, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewCloseParams) (api.DesignPreviewStatusResult, error) {
		return s.closePreview(ctx, p)
	})
	rpc.Register(r, api.DesignPreviewStatus, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewStatusParams) (api.DesignPreviewStatusResult, error) {
		return s.previewStatus(ctx, p)
	})
	rpc.Register(r, api.DesignPreviewClaim, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewClaimParams) (api.DesignPreviewClaimResult, error) {
		return s.claimPreview(ctx, p)
	})
	rpc.Register(r, api.DesignPreviewBuild, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewBuildParams) (api.DesignPreviewBuildResult, error) {
		return s.buildPreview(ctx, p)
	})
	rpc.Register(r, api.DesignPreviewDiagnostics, func(ctx context.Context, _ *rpc.Conn, p api.DesignPreviewDiagnosticsParams) (api.DesignPreviewDiagnosticsResult, error) {
		return s.previewDiagnostics(ctx, p)
	})
}

func (s *designService) openPreview(ctx context.Context, p api.DesignPreviewOpenParams) (api.DesignPreviewOpenResult, error) {
	prev, coord, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewOpenResult{}, err
	}
	targetMode, err := normalizePreviewTarget(p.Target)
	if err != nil {
		return api.DesignPreviewOpenResult{}, rpc.InvalidParams(err.Error())
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignPreviewOpenResult{}, mapDesignError(err)
	}
	if _, pageErr := appendPreviewPage("http://127.0.0.1:1/", p.Page); pageErr != nil {
		return api.DesignPreviewOpenResult{}, rpc.InvalidParams(pageErr.Error())
	}

	openRes, err := prev.Open(ctx, rec, preview.OpenOptions{
		Revision:       p.Revision,
		LeaseOwner:     p.LeaseOwner,
		AllowedOrigins: p.AllowedOrigins,
		Offline:        p.Offline,
		Async:          p.Async,
	})
	if err != nil {
		return api.DesignPreviewOpenResult{}, mapDesignPreviewError(err)
	}

	finalURL, _ := appendPreviewPage(openRes.Status.URL, p.Page)
	openedIn, claimedBy, openID, dedup, launchErr := coord.dispatchOpen(ctx, rec, openRes, finalURL, p.Page, p.SessionID, targetMode, p.ForceBrowser)
	if launchErr != nil {
		return api.DesignPreviewOpenResult{}, fmt.Errorf("打开预览浏览器失败: %w", launchErr)
	}

	return toDesignPreviewOpenResult(openRes, finalURL, openID, openedIn, claimedBy, dedup), nil
}

func (s *designService) closePreview(ctx context.Context, p api.DesignPreviewCloseParams) (api.DesignPreviewStatusResult, error) {
	prev, _, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewStatusResult{}, err
	}
	if strings.TrimSpace(p.LeaseID) != "" {
		st, err := prev.CloseLease(p.LeaseID, p.Immediate)
		if err != nil {
			return api.DesignPreviewStatusResult{}, mapDesignPreviewError(err)
		}
		return toDesignPreviewStatus(st), nil
	}
	if strings.TrimSpace(p.ID) == "" {
		return api.DesignPreviewStatusResult{}, rpc.InvalidParams("leaseId 与 id 不能同时为空")
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignPreviewStatusResult{}, mapDesignError(err)
	}
	st, err := prev.CloseTarget(rec, p.Revision)
	if err != nil {
		return api.DesignPreviewStatusResult{}, mapDesignPreviewError(err)
	}
	return toDesignPreviewStatus(st), nil
}

func (s *designService) previewStatus(ctx context.Context, p api.DesignPreviewStatusParams) (api.DesignPreviewStatusResult, error) {
	prev, _, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewStatusResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignPreviewStatusResult{}, mapDesignError(err)
	}
	st, err := prev.Status(ctx, rec, p.Revision)
	if err != nil {
		return api.DesignPreviewStatusResult{}, mapDesignPreviewError(err)
	}
	return toDesignPreviewStatus(st), nil
}

func (s *designService) claimPreview(_ context.Context, p api.DesignPreviewClaimParams) (api.DesignPreviewClaimResult, error) {
	_, coord, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewClaimResult{}, err
	}
	if strings.TrimSpace(p.OpenID) == "" {
		return api.DesignPreviewClaimResult{}, rpc.InvalidParams("openId 不能为空")
	}
	res := coord.claim(p)
	if res.Claimed {
		coord.notifyClaimed(p.OpenID, strings.TrimSpace(p.WindowID))
	}
	return res, nil
}

// notifyClaimed 唤醒仍在等待桌面认领的打开请求，携带窗口标识结束等待。
func (c *designPreviewCoordinator) notifyClaimed(openID, claimedBy string) {
	c.mu.Lock()
	pc := c.pendingClaims[strings.TrimSpace(openID)]
	c.mu.Unlock()
	if pc == nil {
		return
	}
	select {
	case pc.ch <- previewClaimDecision{WindowID: claimedBy}:
	default:
	}
}

func (s *designService) buildPreview(ctx context.Context, p api.DesignPreviewBuildParams) (api.DesignPreviewBuildResult, error) {
	prev, _, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewBuildResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignPreviewBuildResult{}, mapDesignError(err)
	}
	res, buildErr := prev.Build(ctx, rec, p.Revision, preview.BuildOptions{
		Offline:   p.Offline,
		Sourcemap: p.Sourcemap,
	})
	if buildErr != nil {
		if errors.Is(buildErr, preview.ErrInvalidParam) {
			return api.DesignPreviewBuildResult{}, mapDesignPreviewError(buildErr)
		}
		// 保留结构化构建诊断和旧产物信息，方便 MCP/桌面端直接定位错误。
		if res.ID != "" {
			return toDesignPreviewBuildResult(res), nil
		}
		return api.DesignPreviewBuildResult{}, mapDesignPreviewError(buildErr)
	}
	return toDesignPreviewBuildResult(res), nil
}

func (s *designService) previewDiagnostics(ctx context.Context, p api.DesignPreviewDiagnosticsParams) (api.DesignPreviewDiagnosticsResult, error) {
	prev, _, err := s.previewServices()
	if err != nil {
		return api.DesignPreviewDiagnosticsResult{}, err
	}
	rec, err := s.store.Info(ctx, p.WorkspacePath, p.ID)
	if err != nil {
		return api.DesignPreviewDiagnosticsResult{}, mapDesignError(err)
	}
	snap, err := prev.Diagnostics(ctx, rec, p.Revision)
	if err != nil {
		return api.DesignPreviewDiagnosticsResult{}, mapDesignPreviewError(err)
	}
	return toDesignPreviewDiagnosticsResult(snap), nil
}

func (c *designPreviewCoordinator) dispatchOpen(
	ctx context.Context,
	rec catalog.Record,
	openRes preview.OpenResult,
	finalURL string,
	page string,
	sessionID string,
	targetMode string,
	forceBrowser bool,
) (openedIn, claimedBy, openID string, dedup bool, err error) {
	if targetMode == api.DesignPreviewTargetNone {
		return "none", "", "", false, nil
	}

	if targetMode == api.DesignPreviewTargetAuto || targetMode == api.DesignPreviewTargetDesktop {
		openID, claimDone := c.preview.OfferClaim(preview.ClaimOffer{
			WorkspacePath: rec.WorkspacePath,
			ID:            rec.Manifest.ID,
			Revision:      openRes.Status.Revision,
			PreviewKey:    openRes.Status.PreviewKey,
			URL:           finalURL,
			Origin:        openRes.Status.Origin,
			TTL:           c.claimTimeout,
		})
		pc := &pendingPreviewClaim{
			openID:        openID,
			workspacePath: rec.WorkspacePath,
			id:            rec.Manifest.ID,
			revision:      openRes.Status.Revision,
			previewKey:    openRes.Status.PreviewKey,
			url:           finalURL,
			ch:            make(chan previewClaimDecision, 1),
		}
		c.mu.Lock()
		c.pendingClaims[openID] = pc
		c.mu.Unlock()

		if c.bus != nil {
			c.bus.Publish(api.TopicDesignPreviewOpen, api.DesignPreviewOpenEvent{
				OpenID:        openID,
				ID:            rec.Manifest.ID,
				Name:          rec.Manifest.Name,
				WorkspacePath: rec.WorkspacePath,
				Revision:      openRes.Status.Revision,
				Historical:    openRes.Status.Historical,
				PreviewKey:    openRes.Status.PreviewKey,
				SessionID:     strings.TrimSpace(sessionID),
				Page:          strings.TrimSpace(page),
				URL:           finalURL,
				Origin:        openRes.Status.Origin,
				ArtifactDir:   openRes.Status.ArtifactDir,
				ArtifactEntry: openRes.Status.ArtifactEntry,
				Timestamp:     time.Now().UnixMilli(),
			})
		}

		timer := time.NewTimer(c.claimTimeout)
		select {
		case decision := <-pc.ch:
			timer.Stop()
			c.removePendingClaim(openID, pc)
			return "desktop", decision.WindowID, openID, false, nil
		case <-claimDone:
			timer.Stop()
			c.removePendingClaim(openID, pc)
			if claimed, ok := c.preview.ClaimedResult(openID); ok {
				return "desktop", claimed.ClaimedBy, openID, false, nil
			}
			if targetMode == api.DesignPreviewTargetDesktop {
				return "none", "", openID, false, nil
			}
		case <-timer.C:
			c.removePendingClaim(openID, pc)
			c.preview.CancelClaim(openID)
			if targetMode == api.DesignPreviewTargetDesktop {
				return "none", "", openID, false, nil
			}
		case <-ctx.Done():
			timer.Stop()
			c.removePendingClaim(openID, pc)
			c.preview.CancelClaim(openID)
			return "", "", openID, false, ctx.Err()
		}
	}

	if openRes.Target == nil {
		return "none", "", openID, false, nil
	}
	shouldLaunch, deduplicated := openRes.Target.BeginBrowserOpen(forceBrowser && targetMode == api.DesignPreviewTargetBrowser)
	if deduplicated {
		return "reused", "", openID, true, nil
	}
	if !shouldLaunch {
		return "none", "", openID, false, nil
	}

	launchErr := c.openBrowser(finalURL)
	openRes.Target.FinishBrowserOpen(launchErr == nil)
	if launchErr != nil {
		return "", "", openID, false, launchErr
	}
	return "browser", "", openID, false, nil
}

func (c *designPreviewCoordinator) removePendingClaim(openID string, pc *pendingPreviewClaim) {
	pc.mu.Lock()
	pc.closed = true
	pc.mu.Unlock()

	c.mu.Lock()
	if cur, ok := c.pendingClaims[openID]; ok && cur == pc {
		delete(c.pendingClaims, openID)
	}
	c.mu.Unlock()
}

func (c *designPreviewCoordinator) claim(p api.DesignPreviewClaimParams) api.DesignPreviewClaimResult {
	res := c.preview.Claim(preview.ClaimRequest{
		OpenID:        p.OpenID,
		WorkspacePath: p.WorkspacePath,
		ID:            p.ID,
		Revision:      p.Revision,
		WindowID:      p.WindowID,
		Origin:        p.Origin,
	})
	return api.DesignPreviewClaimResult{
		Claimed: res.Claimed,
		OpenID:  p.OpenID,
		URL:     res.URL,
		LeaseID: res.LeaseID,
		Reason:  res.Reason,
	}
}

func (s *designService) onPreviewStatus(st preview.Status) {
	if s.d != nil && s.d.bus != nil {
		s.d.bus.Publish(api.TopicDesignPreviewStatus, toDesignPreviewStatus(st))
	}
}

func (s *designService) onPreviewClosed(ev preview.ClosedEvent) {
	if s.d != nil && s.d.bus != nil {
		s.d.bus.Publish(api.TopicDesignPreviewClosed, api.DesignPreviewClosedEvent{
			ID:            ev.ID,
			WorkspacePath: ev.WorkspacePath,
			Revision:      ev.Revision,
			Historical:    ev.Historical,
			PreviewKey:    ev.PreviewKey,
			Reason:        ev.Reason,
			Timestamp:     ev.Timestamp,
		})
	}
}

func normalizePreviewTarget(raw string) (string, error) {
	t := strings.ToLower(strings.TrimSpace(raw))
	if t == "" {
		return api.DesignPreviewTargetAuto, nil
	}
	switch t {
	case api.DesignPreviewTargetAuto, api.DesignPreviewTargetDesktop, api.DesignPreviewTargetBrowser, api.DesignPreviewTargetNone:
		return t, nil
	default:
		return "", fmt.Errorf("target 只接受 auto、desktop、browser 或 none，实际为 %q", raw)
	}
}

func appendPreviewPage(baseURL, page string) (string, error) {
	trimmed := strings.TrimSpace(page)
	if trimmed == "" {
		return baseURL, nil
	}
	if strings.Contains(trimmed, "://") || strings.HasPrefix(trimmed, "//") {
		return "", errors.New("page 必须是相对路径或 hash 路由，不能包含协议或主机")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return "", errors.New("page 格式非法")
	}
	base := strings.TrimRight(baseURL, "/")
	if strings.HasPrefix(trimmed, "#") {
		return base + "/" + trimmed, nil
	}
	return base + "/" + strings.TrimPrefix(trimmed, "/"), nil
}

func workspaceMatches(expected, got string) bool {
	if expected == "" {
		return strings.TrimSpace(got) == ""
	}
	if strings.TrimSpace(got) == "" {
		return false
	}
	if normGot, err := store.NormalizePath(got); err == nil {
		if normExp, expErr := store.NormalizePath(expected); expErr == nil {
			return strings.EqualFold(normExp, normGot)
		}
	}
	return strings.EqualFold(filepath.Clean(expected), filepath.Clean(got))
}

func mapDesignPreviewError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, preview.ErrInvalidParam):
		return rpc.InvalidParams(err.Error())
	case errors.Is(err, preview.ErrNotFound):
		return rpc.NewError(api.ErrDesignNotFound, err.Error())
	case errors.Is(err, preview.ErrClosed):
		return rpc.NewError(api.ErrDesignRuntimeUnavailable, err.Error())
	}
	return mapDesignRuntimeError(err)
}

func toDesignPreviewOpenResult(res preview.OpenResult, finalURL, openID, openedIn, claimedBy string, dedup bool) api.DesignPreviewOpenResult {
	st := res.Status
	return api.DesignPreviewOpenResult{
		ID:                 st.ID,
		Name:               st.Name,
		WorkspacePath:      st.WorkspacePath,
		Revision:           st.Revision,
		Historical:         st.Historical,
		PreviewKey:         st.PreviewKey,
		OpenID:             openID,
		LeaseID:            res.LeaseID,
		URL:                finalURL,
		DevURL:             st.DevURL,
		Origin:             st.Origin,
		ServingMode:        st.ServingMode,
		Status:             st.Status,
		OpenedIn:           openedIn,
		ClaimedBy:          claimedBy,
		Deduplicated:       dedup,
		Dir:                st.Dir,
		HasArtifact:        st.HasArtifact,
		ArtifactDir:        st.ArtifactDir,
		ArtifactEntry:      st.ArtifactEntry,
		SourceGeneration:   st.SourceGeneration,
		ArtifactGeneration: st.ArtifactGeneration,
		ArtifactStale:      st.ArtifactStale,
		EnvIssue:           toAPIPreviewEnvIssue(st.EnvIssue),
		Diagnostics:        toAPIDiagnostics(st.Diagnostics),
		UpdatedAt:          st.UpdatedAt,
	}
}

func toDesignPreviewStatus(st preview.Status) api.DesignPreviewStatusResult {
	return api.DesignPreviewStatusResult{
		ID:                 st.ID,
		WorkspacePath:      st.WorkspacePath,
		Revision:           st.Revision,
		Historical:         st.Historical,
		PreviewKey:         st.PreviewKey,
		URL:                st.URL,
		DevURL:             st.DevURL,
		Origin:             st.Origin,
		ServingMode:        st.ServingMode,
		Status:             st.Status,
		ActiveClients:      st.ActiveClients,
		BrowserClients:     st.BrowserClients,
		EmbedClients:       st.EmbedClients,
		HasArtifact:        st.HasArtifact,
		ArtifactDir:        st.ArtifactDir,
		ArtifactEntry:      st.ArtifactEntry,
		SourceGeneration:   st.SourceGeneration,
		ArtifactGeneration: st.ArtifactGeneration,
		ArtifactStale:      st.ArtifactStale,
		EnvIssue:           toAPIPreviewEnvIssue(st.EnvIssue),
		Diagnostics:        toAPIDiagnostics(st.Diagnostics),
		UpdatedAt:          st.UpdatedAt,
	}
}

func toDesignPreviewBuildResult(res preview.BuildResult) api.DesignPreviewBuildResult {
	return api.DesignPreviewBuildResult{
		DesignRuntimeBuildResult: toDesignRuntimeBuildResult(res.BuildResult),
		Revision:                 res.Revision,
		Historical:               res.Historical,
		ArtifactEntry:            res.ArtifactEntry,
		SnapshotAttached:         res.SnapshotAttached,
		SnapshotDigest:           res.SnapshotDigest,
	}
}

func toDesignPreviewDiagnosticsResult(snap preview.DiagnosticsSnapshot) api.DesignPreviewDiagnosticsResult {
	return api.DesignPreviewDiagnosticsResult{
		DesignRuntimeDiagnosticsResult: toDesignRuntimeDiagnostics(snap.DiagnosticsSnapshot),
		Revision:                       snap.Revision,
		Historical:                     snap.Historical,
		URL:                            snap.URL,
		ServingMode:                    snap.ServingMode,
	}
}

func toAPIPreviewEnvIssue(in *designrt.EnvIssue) *api.DesignRuntimeEnvIssue {
	if in == nil {
		return nil
	}
	return &api.DesignRuntimeEnvIssue{
		Kind:    in.Kind,
		Message: in.Message,
		Retry:   in.Retry,
	}
}

var _ = slices.Clone[[]string]

func randomPreviewHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
