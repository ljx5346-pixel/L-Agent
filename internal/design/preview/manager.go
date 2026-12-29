package preview

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// Manager 管理全部设计稿及历史版本的独立回环预览源、租约关联与快照构建映射。
type Manager struct {
	home               func() string
	logger             *slog.Logger
	catalog            *catalog.Store
	history            *history.Store
	runtime            *designrt.Manager
	disconnectGrace    time.Duration
	initialConnectTTL  time.Duration
	browserDedupWindow time.Duration

	onStatus func(Status)
	onClosed func(ClosedEvent)

	mu            sync.RWMutex
	closed        bool
	targets       map[string]*Target
	callerLeases  map[string]string
	histBuildDiag map[string][]designrt.Diagnostic
	keyLocks      map[string]*sync.Mutex
	claimMu       sync.Mutex
	pendingClaims map[string]*pendingClaim
	claimHistory  map[string]*pendingClaim
	claimTTL      time.Duration
}

// ClaimRequest 是桌面端认领一次预览打开请求时提交的校验上下文。
type ClaimRequest struct {
	OpenID        string
	WorkspacePath string
	ID            string
	Revision      int
	WindowID      string
	Origin        string
	ClaimKey      string
}

// ClaimResult 描述一次认领的结论；重复认领返回同一租约并标记 Idempotent。
type ClaimResult struct {
	Claimed    bool
	Idempotent bool
	OpenID     string
	PreviewKey string
	URL        string
	LeaseID    string
	Origin     string
	Workspace  string
	ID         string
	Revision   int
	ClaimedBy  string
	Reason     string
}

const (
	defaultClaimTTL     = 30 * time.Second
	defaultClaimHistory = 2 * time.Minute
)

// ClaimOffer 描述一次需要桌面端认领的预览打开请求；项目、稿件、版本与请求标识共同作为认领边界。
type ClaimOffer struct {
	WorkspacePath string
	ID            string
	Revision      int
	PreviewKey    string
	URL           string
	Origin        string
	TTL           time.Duration
}

// pendingClaim 是一次打开请求的认领状态；认领成功后的短时记录用于重复认领幂等，
// 释放租约后记录转为 released，避免复用已失效的桌面租约。
type pendingClaim struct {
	openID        string
	workspacePath string
	id            string
	revision      int
	previewKey    string
	url           string
	origin        string

	claimedBy string
	leaseID   string
	claimed   bool
	released  bool
	expired   bool
	expiresAt time.Time
	done      chan struct{}
	doneOnce  sync.Once
}

// NewManager 创建独立预览源管理器。
func NewManager(cfg ManagerConfig) *Manager {
	homeFn := cfg.Home
	if homeFn == nil {
		homeFn = paths.Home
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	disconnectGrace := cfg.DisconnectGrace
	if disconnectGrace <= 0 {
		disconnectGrace = defaultDisconnectGrace
	}
	initialTTL := cfg.InitialConnectTTL
	if initialTTL <= 0 {
		initialTTL = defaultInitialConnectTTL
	}
	dedupWindow := cfg.BrowserDedupWindow
	if dedupWindow <= 0 {
		dedupWindow = defaultBrowserDedupTTL
	}
	return &Manager{
		home:               homeFn,
		logger:             logger,
		catalog:            cfg.Catalog,
		history:            cfg.History,
		runtime:            cfg.Runtime,
		disconnectGrace:    disconnectGrace,
		initialConnectTTL:  initialTTL,
		browserDedupWindow: dedupWindow,
		onStatus:           cfg.OnStatus,
		onClosed:           cfg.OnClosed,
		targets:            make(map[string]*Target),
		callerLeases:       make(map[string]string),
		histBuildDiag:      make(map[string][]designrt.Diagnostic),
		keyLocks:           make(map[string]*sync.Mutex),
		pendingClaims:      make(map[string]*pendingClaim),
		claimHistory:       make(map[string]*pendingClaim),
		claimTTL:           defaultClaimTTL,
	}
}

// OfferClaim 登记一次等待桌面端认领的打开请求，返回请求标识与认领/过期时关闭的通知通道。
// 桌面端必须按工作区、稿件、修订与 openID 同时匹配才能认领；请求在 TTL 内无人认领即过期。
func (m *Manager) OfferClaim(offer ClaimOffer) (string, <-chan struct{}) {
	ttl := offer.TTL
	if ttl <= 0 {
		ttl = m.claimTTL
	}
	openID := "open-" + randomHex(8)
	now := time.Now()
	pc := &pendingClaim{
		openID:        openID,
		workspacePath: normalizeClaimWorkspace(offer.WorkspacePath),
		id:            strings.TrimSpace(offer.ID),
		revision:      offer.Revision,
		previewKey:    offer.PreviewKey,
		url:           offer.URL,
		origin:        offer.Origin,
		expiresAt:     now.Add(ttl),
		done:          make(chan struct{}),
	}
	m.claimMu.Lock()
	if m.pendingClaims == nil {
		m.pendingClaims = make(map[string]*pendingClaim)
	}
	m.pendingClaims[openID] = pc
	m.claimMu.Unlock()
	time.AfterFunc(ttl, func() { m.expireClaim(openID, pc) })
	return openID, pc.done
}

func (m *Manager) expireClaim(openID string, pc *pendingClaim) {
	m.claimMu.Lock()
	defer m.claimMu.Unlock()
	if cur, ok := m.pendingClaims[openID]; !ok || cur != pc {
		// 已被认领转入历史的请求由自身有效期控制，到期定时器不再改写状态。
		return
	}
	delete(m.pendingClaims, openID)
	pc.expired = true
	closeOnce(pc)
	if len(m.claimHistory) > 0 {
		m.pruneClaimHistoryLocked()
	}
}

// CancelClaim 在打开请求超时未被认领时使其立即失效，迟到的认领随后被拒绝。
func (m *Manager) CancelClaim(openID string) {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return
	}
	m.claimMu.Lock()
	pc := m.pendingClaims[openID]
	if pc != nil {
		delete(m.pendingClaims, openID)
		pc.expired = true
		closeOnce(pc)
	}
	m.claimMu.Unlock()
}

func closeOnce(pc *pendingClaim) {
	if pc.done == nil {
		return
	}
	pc.doneOnce.Do(func() { close(pc.done) })
}

func (m *Manager) pruneClaimHistoryLocked() {
	now := time.Now()
	for id, pc := range m.claimHistory {
		if now.After(pc.expiresAt) {
			delete(m.claimHistory, id)
		}
	}
}

// Claim 由桌面端认领打开请求：项目、稿件、修订与请求标识必须全部匹配。
// 同一请求的重复认领返回同一租约（Idempotent=true）；过期、已被其他窗口认领或已释放的请求拒绝。
func (m *Manager) Claim(req ClaimRequest) ClaimResult {
	openID := strings.TrimSpace(req.OpenID)
	result := ClaimResult{OpenID: openID}
	if openID == "" {
		result.Reason = "openId is required"
		return result
	}
	workspace := normalizeClaimWorkspace(req.WorkspacePath)
	m.claimMu.Lock()
	pc := m.pendingClaims[openID]
	if pc == nil {
		pc = m.claimHistory[openID]
	}
	if pc == nil {
		m.claimMu.Unlock()
		result.Reason = "open request not found or expired"
		return result
	}
	if !claimWorkspaceMatches(pc.workspacePath, workspace) {
		m.claimMu.Unlock()
		result.Reason = "workspace mismatch"
		return result
	}
	if strings.TrimSpace(req.ID) != pc.id {
		m.claimMu.Unlock()
		result.Reason = "design id mismatch"
		return result
	}
	if req.Revision != pc.revision {
		m.claimMu.Unlock()
		result.Reason = "revision mismatch"
		return result
	}

	if pc.expired || time.Now().After(pc.expiresAt) {
		pc.expired = true
		if cur, ok := m.pendingClaims[openID]; ok && cur == pc {
			delete(m.pendingClaims, openID)
		}
		if cur, ok := m.claimHistory[openID]; ok && cur == pc {
			delete(m.claimHistory, openID)
		}
		m.claimMu.Unlock()
		closeOnce(pc)
		result.Reason = "open request expired"
		return result
	}
	if pc.released {
		m.claimMu.Unlock()
		result.Reason = "open request lease released"
		return result
	}
	if pc.claimed {
		// 仅同一窗口重复认领幂等返回原租约，其他窗口不得复用已认领请求。
		sameWindow := strings.TrimSpace(req.WindowID) != "" && strings.TrimSpace(req.WindowID) == pc.claimedBy
		if !sameWindow {
			m.claimMu.Unlock()
			result.Reason = "open request already claimed"
			return result
		}
		leaseID := pc.leaseID
		previewKey := pc.previewKey
		url := pc.url
		origin := pc.origin
		workspace := pc.workspacePath
		id := pc.id
		revision := pc.revision
		claimedBy := pc.claimedBy
		m.claimMu.Unlock()
		return ClaimResult{
			Claimed: true, Idempotent: true, OpenID: openID, PreviewKey: previewKey,
			URL: url, LeaseID: leaseID, Origin: origin, Workspace: workspace, ID: id, Revision: revision,
			ClaimedBy: claimedBy,
		}
	}
	pc.claimed = true
	pc.claimedBy = strings.TrimSpace(req.WindowID)
	owner := "desktop"
	if pc.claimedBy != "" {
		owner = "desktop:" + pc.claimedBy
	}
	if origin := strings.TrimSpace(req.Origin); origin != "" {
		m.AddAllowedOrigin(pc.previewKey, origin)
	}
	leaseID := m.AttachCallerLease(pc.previewKey, owner)
	pc.leaseID = leaseID
	// 认领成功后把请求转入短时历史，过期后重复认领仍可幂等返回原租约。
	if cur, ok := m.pendingClaims[openID]; ok && cur == pc {
		delete(m.pendingClaims, openID)
	}
	if m.claimHistory == nil {
		m.claimHistory = make(map[string]*pendingClaim)
	}
	pc.expiresAt = time.Now().Add(defaultClaimHistory)
	m.claimHistory[openID] = pc
	m.pruneClaimHistoryLocked()
	m.claimMu.Unlock()
	closeOnce(pc)

	if leaseID == "" {
		return ClaimResult{OpenID: openID, Reason: "preview target unavailable"}
	}
	return ClaimResult{
		Claimed: true, OpenID: openID, PreviewKey: pc.previewKey,
		URL: pc.url, LeaseID: leaseID, Origin: pc.origin,
		Workspace: pc.workspacePath, ID: pc.id, Revision: pc.revision, ClaimedBy: pc.claimedBy,
	}
}

// ClaimedResult 查询已认领请求的当前结果，供打开流程在认领通知关闭后读取窗口归属。
func (m *Manager) ClaimedResult(openID string) (ClaimResult, bool) {
	openID = strings.TrimSpace(openID)
	if openID == "" {
		return ClaimResult{}, false
	}
	m.claimMu.Lock()
	defer m.claimMu.Unlock()
	pc := m.claimHistory[openID]
	if pc == nil {
		pc = m.pendingClaims[openID]
	}
	if pc == nil || !pc.claimed || pc.expired || pc.released || pc.leaseID == "" {
		return ClaimResult{}, false
	}
	return ClaimResult{
		Claimed: true, Idempotent: true, OpenID: openID, PreviewKey: pc.previewKey,
		URL: pc.url, LeaseID: pc.leaseID, Origin: pc.origin,
		Workspace: pc.workspacePath, ID: pc.id, Revision: pc.revision, ClaimedBy: pc.claimedBy,
	}, true
}

// markClaimReleased 在桌面端释放认领租约后标记请求已释放，后续认领被拒绝且允许重新打开。
func (m *Manager) markClaimReleased(leaseID string) {
	m.claimMu.Lock()
	defer m.claimMu.Unlock()
	for _, pc := range m.claimHistory {
		if pc.leaseID == leaseID {
			pc.released = true
		}
	}
	for _, pc := range m.pendingClaims {
		if pc.leaseID == leaseID {
			pc.released = true
		}
	}
}

// ForgetClaims 关闭预览目标时清除关联的认领记录，避免旧请求继续指向已关闭的预览源。
func (m *Manager) ForgetClaims(previewKey string) {
	m.claimMu.Lock()
	defer m.claimMu.Unlock()
	for id, pc := range m.pendingClaims {
		if pc.previewKey == previewKey {
			delete(m.pendingClaims, id)
			pc.expired = true
			closeOnce(pc)
		}
	}
	for id, pc := range m.claimHistory {
		if pc.previewKey == previewKey {
			delete(m.claimHistory, id)
			pc.expired = true
		}
	}
}

// normalizeClaimWorkspace 统一工作区比较写法；空串表示独立稿，与其他路径永不相等。
func normalizeClaimWorkspace(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	cleaned := filepath.Clean(trimmed)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		cleaned = resolved
	}
	return strings.ToLower(cleaned)
}

func claimWorkspaceMatches(expected, got string) bool {
	if expected == "" {
		return got == ""
	}
	return got != "" && expected == got
}

func (m *Manager) lockForKey(key string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.keyLocks[key]
	if !ok {
		lk = &sync.Mutex{}
		m.keyLocks[key] = lk
	}
	return lk
}

// Open 打开或复用指定稿件（revision=0 为当前实时源，revision>0 为 S06 历史只读预览）的独立回环预览源。
func (m *Manager) Open(ctx context.Context, rec catalog.Record, opts OpenOptions) (OpenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OpenResult{}, err
	}
	if opts.Revision < 0 {
		return OpenResult{}, fmt.Errorf("%w: revision 不能为负数", ErrInvalidParam)
	}

	key := canonicalPreviewKey(rec, opts.Revision)
	keyLock := m.lockForKey(key)
	keyLock.Lock()
	defer keyLock.Unlock()

	if opts.Revision > 0 {
		return m.openHistoricalLocked(ctx, rec, key, opts)
	}
	return m.openLiveLocked(ctx, rec, key, opts)
}

func (m *Manager) openHistoricalLocked(ctx context.Context, rec catalog.Record, key string, opts OpenOptions) (OpenResult, error) {
	ver, buildRes, _, err := m.resolveOrBuildHistoricalArtifact(ctx, rec, opts.Revision, BuildOptions{Offline: opts.Offline}, true)
	if err != nil {
		if buildRes != nil && len(buildRes.Diagnostics) > 0 {
			m.recordHistoricalDiagnostics(key, buildRes.Diagnostics)
		}
		return OpenResult{}, err
	}
	m.clearHistoricalDiagnostics(key)

	target, err := m.ensureTarget(key, rec.Manifest.ID, rec.Manifest.Name, rec.WorkspacePath, rec.Dir, opts.Revision, true, opts.AllowedOrigins)
	if err != nil {
		return OpenResult{}, err
	}

	target.mu.Lock()
	if target.disconnectTimer != nil {
		target.disconnectTimer.Stop()
		target.disconnectTimer = nil
	}
	target.name = rec.Manifest.Name
	target.hasArtifact = ver.ArtifactDir != ""
	target.artifactDir = ver.ArtifactDir
	target.status = designrt.StatusReady
	target.sourceGen = int64(ver.Manifest.Revision)
	target.artifactGen = int64(ver.Manifest.Revision)
	target.artifactStale = false
	target.diagnostics = nil
	target.envIssue = nil
	target.updatedAt = time.Now().UnixMilli()
	leaseID := m.issueCallerLeaseLocked(target, opts.LeaseOwner)
	snap := target.statusSnapshotLocked()
	target.mu.Unlock()

	m.emitStatus(snap)
	return OpenResult{Target: target, LeaseID: leaseID, Status: snap}, nil
}

func (m *Manager) openLiveLocked(ctx context.Context, rec catalog.Record, key string, opts OpenOptions) (OpenResult, error) {
	if m.runtime == nil {
		return OpenResult{}, fmt.Errorf("%w: 运行时管理器未就绪", ErrInvalidParam)
	}

	target, err := m.ensureTarget(key, rec.Manifest.ID, rec.Manifest.Name, rec.WorkspacePath, rec.Dir, rec.Manifest.Revision, false, opts.AllowedOrigins)
	if err != nil {
		return OpenResult{}, err
	}

	target.mu.Lock()
	existingRuntimeLease := target.runtimeLeaseID
	currentStatus := target.status
	currentDevURL := target.devURL
	target.name = rec.Manifest.Name
	target.revision = rec.Manifest.Revision
	if target.disconnectTimer != nil {
		target.disconnectTimer.Stop()
		target.disconnectTimer = nil
	}
	target.mu.Unlock()

	// 尚未持有运行时租约，或异步启动尚未就绪且本次请求要求同步等待时，向 runtime 申请/升级租约。
	needAcquire := existingRuntimeLease == "" || (!opts.Async && currentDevURL == "" && (currentStatus == designrt.StatusPreparing || currentStatus == designrt.StatusStarting || currentStatus == designrt.StatusIdle || currentStatus == designrt.StatusStopped))
	if needAcquire {
		origins := mergeOriginLists(opts.AllowedOrigins, []string{target.Origin()})
		rtRes, rtErr := m.runtime.Open(ctx, rec, designrt.OpenOptions{
			LeaseOwner:     "preview:" + key,
			AllowedOrigins: origins,
			Offline:        opts.Offline,
			Async:          opts.Async,
		})
		if rtErr != nil {
			target.applyRuntimeStatus(rtRes.Status, false)
			return OpenResult{Target: target, Status: target.statusSnapshot()}, rtErr
		}

		target.mu.Lock()
		oldLease := target.runtimeLeaseID
		target.runtimeLeaseID = rtRes.LeaseID
		if target.activeClients == 0 && len(target.callerLeases) == 0 && strings.TrimSpace(opts.LeaseOwner) == "" {
			target.scheduleInitialConnectTimeoutLocked(m.initialConnectTTL)
		}
		target.mu.Unlock()

		if oldLease != "" && oldLease != rtRes.LeaseID {
			_, _ = m.runtime.CloseLease(oldLease, false)
		}
		target.applyRuntimeStatus(rtRes.Status, true)

		if rtRes.Status.HasArtifact && !rtRes.Status.ArtifactStale {
			_, _ = m.tryAttachCurrentSnapshotArtifact(ctx, rec, rtRes.Status.ArtifactDir)
		}
	} else {
		st := m.runtime.Status(rec)
		target.applyRuntimeStatus(st, false)
	}

	target.mu.Lock()
	var leaseID string
	if strings.TrimSpace(opts.LeaseOwner) != "" {
		leaseID = m.issueCallerLeaseLocked(target, opts.LeaseOwner)
		if target.initialConnectTimer != nil {
			target.initialConnectTimer.Stop()
			target.initialConnectTimer = nil
		}
	}
	snap := target.statusSnapshotLocked()
	target.mu.Unlock()

	m.emitStatus(snap)
	return OpenResult{Target: target, LeaseID: leaseID, Status: snap}, nil
}

func (m *Manager) ensureTarget(key, id, name, workspace, dir string, revision int, historical bool, allowedOrigins []string) (*Target, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if existing, ok := m.targets[key]; ok {
		existing.addAllowedOrigins(allowedOrigins)
		return existing, nil
	}
	t, err := newTarget(m, key, id, name, workspace, dir, revision, historical, allowedOrigins)
	if err != nil {
		return nil, err
	}
	m.targets[key] = t
	return t, nil
}

func (m *Manager) issueCallerLeaseLocked(t *Target, owner string) string {
	if strings.TrimSpace(owner) == "" {
		return ""
	}
	leaseID := "prev-lease-" + randomHex(8)
	t.callerLeases[leaseID] = struct{}{}
	m.mu.Lock()
	m.callerLeases[leaseID] = t.key
	m.mu.Unlock()
	return leaseID
}

// AttachCallerLease 为桌面端认领等外部持有者追加一个可独立释放的预览租约。
func (m *Manager) AttachCallerLease(previewKey, owner string) string {
	m.mu.RLock()
	t := m.targets[previewKey]
	m.mu.RUnlock()
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return ""
	}
	if t.initialConnectTimer != nil {
		t.initialConnectTimer.Stop()
		t.initialConnectTimer = nil
	}
	if t.disconnectTimer != nil {
		t.disconnectTimer.Stop()
		t.disconnectTimer = nil
	}
	return m.issueCallerLeaseLocked(t, owner)
}

// AddAllowedOrigin 动态为指定预览目标的 CSP frame-ancestors 追加受信任桌面来源。
func (m *Manager) AddAllowedOrigin(previewKey, origin string) {
	m.mu.RLock()
	t := m.targets[previewKey]
	m.mu.RUnlock()
	if t != nil {
		t.addAllowedOrigins([]string{origin})
	}
}

// CloseLease 释放一个调用方预览租约；若再无活跃客户端与调用方租约则立即或延迟回收底层运行租约。
func (m *Manager) CloseLease(leaseID string, immediate bool) (Status, error) {
	leaseID = strings.TrimSpace(leaseID)
	if leaseID == "" {
		return Status{}, fmt.Errorf("%w: leaseId 不能为空", ErrInvalidParam)
	}
	m.mu.Lock()
	key, ok := m.callerLeases[leaseID]
	if ok {
		delete(m.callerLeases, leaseID)
	}
	t := m.targets[key]
	m.mu.Unlock()
	if !ok || t == nil {
		return Status{}, ErrNotFound
	}

	t.mu.Lock()
	delete(t.callerLeases, leaseID)
	hasWorkload := t.runtimeLeaseID != "" || t.historical
	shouldReleaseNow := immediate && len(t.callerLeases) == 0 && t.activeClients == 0 && hasWorkload
	shouldScheduleGrace := !immediate && len(t.callerLeases) == 0 && t.activeClients == 0 && hasWorkload
	if shouldScheduleGrace {
		t.scheduleDisconnectReleaseLocked(m.disconnectGrace)
	}
	snap := t.statusSnapshotLocked()
	t.mu.Unlock()

	if shouldReleaseNow {
		t.releaseIfDisconnected("closed")
		snap = t.statusSnapshot()
	}
	m.markClaimReleased(leaseID)
	return snap, nil
}

// evictIfDisconnected 在无活跃客户端且无调用方租约时，安全摘除目标、关闭监听端口并释放底层运行租约。
// 严格遵循 m.mu -> t.mu 的加锁顺序，避免与 ensureTarget/CloseTarget 竞态或死锁。
func (m *Manager) evictIfDisconnected(t *Target, reason string) {
	if t == nil {
		return
	}
	m.mu.Lock()
	t.mu.Lock()
	if t.closed || t.activeClients > 0 || len(t.callerLeases) > 0 || (t.runtimeLeaseID == "" && !t.historical) {
		t.mu.Unlock()
		m.mu.Unlock()
		return
	}
	if cur, ok := m.targets[t.key]; ok && cur == t {
		delete(m.targets, t.key)
	}
	leaseID := t.runtimeLeaseID
	t.runtimeLeaseID = ""
	t.devURL = ""
	t.disconnectTimer = nil
	t.initialConnectTimer = nil
	if t.status != designrt.StatusError {
		t.status = designrt.StatusIdle
	}
	t.updatedAt = time.Now().UnixMilli()
	snap := t.statusSnapshotLocked()
	closedEv := ClosedEvent{
		ID:            t.id,
		WorkspacePath: t.workspace,
		Revision:      t.revision,
		Historical:    t.historical,
		PreviewKey:    t.key,
		Reason:        reason,
		Timestamp:     t.updatedAt,
	}
	t.mu.Unlock()
	m.mu.Unlock()

	t.closeServer()
	if leaseID != "" && m.runtime != nil {
		_, _ = m.runtime.CloseLease(leaseID, false)
	}
	m.ForgetClaims(t.key)
	m.emitStatus(snap)
	m.emitClosed(closedEv)
}

// CloseTarget 关闭指定稿件（或指定历史版本）的预览源，立即释放关联运行租约与 HTTP 端口。
func (m *Manager) CloseTarget(rec catalog.Record, revision int) (Status, error) {
	key := canonicalPreviewKey(rec, revision)
	m.mu.Lock()
	t, ok := m.targets[key]
	if ok {
		delete(m.targets, key)
		for lid, ownerKey := range m.callerLeases {
			if ownerKey == key {
				delete(m.callerLeases, lid)
			}
		}
	}
	m.mu.Unlock()

	if !ok || t == nil {
		return m.idleStatus(context.Background(), rec, revision), nil
	}

	t.mu.Lock()
	leaseID := t.runtimeLeaseID
	t.runtimeLeaseID = ""
	clear(t.callerLeases)
	t.devURL = ""
	t.status = designrt.StatusStopped
	t.updatedAt = time.Now().UnixMilli()
	snap := t.statusSnapshotLocked()
	closedEv := ClosedEvent{
		ID:            t.id,
		WorkspacePath: t.workspace,
		Revision:      t.revision,
		Historical:    t.historical,
		PreviewKey:    t.key,
		Reason:        "closed",
		Timestamp:     t.updatedAt,
	}
	t.mu.Unlock()

	t.closeServer()
	if leaseID != "" && m.runtime != nil {
		_, _ = m.runtime.CloseLease(leaseID, true)
	}
	m.ForgetClaims(t.key)
	m.emitStatus(snap)
	m.emitClosed(closedEv)
	return snap, nil
}

// Status 查询指定稿件或历史修订的当前预览状态。
func (m *Manager) Status(ctx context.Context, rec catalog.Record, revision int) (Status, error) {
	if revision < 0 {
		return Status{}, fmt.Errorf("%w: revision 不能为负数", ErrInvalidParam)
	}
	key := canonicalPreviewKey(rec, revision)
	m.mu.RLock()
	t := m.targets[key]
	m.mu.RUnlock()

	if t != nil {
		if revision == 0 && m.runtime != nil {
			t.mu.Lock()
			t.revision = rec.Manifest.Revision
			t.mu.Unlock()
			t.applyRuntimeStatus(m.runtime.Status(rec), false)
		}
		return t.statusSnapshot(), nil
	}
	if revision > 0 {
		if m.history == nil {
			return Status{}, fmt.Errorf("%w: 历史版本库未就绪", ErrInvalidParam)
		}
		v, err := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, revision)
		if err != nil {
			return Status{}, err
		}
		hasArt := v.ArtifactDir != ""
		if hasArt {
			if info, statErr := os.Stat(filepath.Join(v.ArtifactDir, "index.html")); statErr != nil || info.IsDir() {
				hasArt = false
			}
		}
		mode := ModeStatus
		if hasArt {
			mode = ModeHistorical
		}
		return Status{
			ID:                 rec.Manifest.ID,
			Name:               rec.Manifest.Name,
			WorkspacePath:      rec.WorkspacePath,
			Dir:                rec.Dir,
			Revision:           revision,
			Historical:         true,
			PreviewKey:         key,
			ServingMode:        mode,
			Status:             designrt.StatusIdle,
			HasArtifact:        hasArt,
			ArtifactDir:        v.ArtifactDir,
			ArtifactEntry:      artifactEntryPath(hasArt, v.ArtifactDir),
			SourceGeneration:   int64(v.Manifest.Revision),
			ArtifactGeneration: int64(v.Manifest.Revision),
			ArtifactStale:      !hasArt,
			Diagnostics:        m.getHistoricalDiagnostics(key),
			UpdatedAt:          v.SavedAt,
		}, nil
	}
	return m.idleStatus(ctx, rec, 0), nil
}

// Build 执行静态离线构建并将成果关联到 S06 历史快照；revision>0 时优先复用当时产物。
func (m *Manager) Build(ctx context.Context, rec catalog.Record, revision int, opts BuildOptions) (BuildResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if revision < 0 {
		return BuildResult{}, fmt.Errorf("%w: revision 不能为负数", ErrInvalidParam)
	}
	if revision > 0 {
		key := canonicalPreviewKey(rec, revision)
		ver, rtBuild, attached, err := m.resolveOrBuildHistoricalArtifact(ctx, rec, revision, opts, true)
		if err != nil {
			if rtBuild != nil {
				m.recordHistoricalDiagnostics(key, rtBuild.Diagnostics)
				return BuildResult{
					BuildResult:   *rtBuild,
					Revision:      revision,
					Historical:    true,
					ArtifactEntry: artifactEntryPath(rtBuild.HasArtifact, rtBuild.ArtifactDir),
				}, err
			}
			return BuildResult{}, err
		}
		m.clearHistoricalDiagnostics(key)
		var durationMs int64
		var files []string
		if rtBuild != nil {
			durationMs = rtBuild.DurationMs
			files = rtBuild.Files
		}
		return BuildResult{
			BuildResult: designrt.BuildResult{
				ID:                 rec.Manifest.ID,
				WorkspacePath:      rec.WorkspacePath,
				Success:            true,
				SourceGeneration:   int64(ver.Manifest.Revision),
				ArtifactGeneration: int64(ver.Manifest.Revision),
				HasArtifact:        ver.ArtifactDir != "",
				ArtifactDir:        ver.ArtifactDir,
				ArtifactStale:      ver.ArtifactDir == "",
				DurationMs:         durationMs,
				Files:              files,
				Diagnostics:        []designrt.Diagnostic{},
			},
			Revision:         revision,
			Historical:       true,
			ArtifactEntry:    artifactEntryPath(ver.ArtifactDir != "", ver.ArtifactDir),
			SnapshotAttached: attached,
			SnapshotDigest:   ver.Digest,
		}, nil
	}

	if m.runtime == nil {
		return BuildResult{}, fmt.Errorf("%w: 运行时管理器未就绪", ErrInvalidParam)
	}
	rtRes, err := m.runtime.Build(ctx, rec, designrt.BuildOptions{
		Offline:   opts.Offline,
		Sourcemap: opts.Sourcemap,
	})
	attached := false
	digest := ""
	if err == nil && rtRes.Success {
		attached, digest = m.tryAttachCurrentSnapshotArtifact(ctx, rec, rtRes.ArtifactDir)
	}
	if key := canonicalPreviewKey(rec, 0); true {
		m.mu.RLock()
		t := m.targets[key]
		m.mu.RUnlock()
		if t != nil {
			t.applyRuntimeStatus(m.runtime.Status(rec), true)
		}
	}
	return BuildResult{
		BuildResult:      rtRes,
		Revision:         rec.Manifest.Revision,
		Historical:       false,
		ArtifactEntry:    artifactEntryPath(rtRes.HasArtifact, rtRes.ArtifactDir),
		SnapshotAttached: attached,
		SnapshotDigest:   digest,
	}, err
}

// Diagnostics 返回关联目标修订的编译、构建与运行诊断。
func (m *Manager) Diagnostics(ctx context.Context, rec catalog.Record, revision int) (DiagnosticsSnapshot, error) {
	if revision < 0 {
		return DiagnosticsSnapshot{}, fmt.Errorf("%w: revision 不能为负数", ErrInvalidParam)
	}
	key := canonicalPreviewKey(rec, revision)
	m.mu.RLock()
	t := m.targets[key]
	m.mu.RUnlock()

	if revision > 0 {
		if m.history == nil {
			return DiagnosticsSnapshot{}, fmt.Errorf("%w: 历史版本库未就绪", ErrInvalidParam)
		}
		v, err := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, revision)
		if err != nil {
			return DiagnosticsSnapshot{}, err
		}
		hasArt := v.ArtifactDir != ""
		if hasArt {
			if info, statErr := os.Stat(filepath.Join(v.ArtifactDir, "index.html")); statErr != nil || info.IsDir() {
				hasArt = false
			}
		}
		diags := m.getHistoricalDiagnostics(key)
		status := designrt.StatusIdle
		mode := ModeStatus
		url := ""
		if t != nil {
			snap := t.statusSnapshot()
			url = snap.URL
			mode = snap.ServingMode
			status = snap.Status
		} else if hasArt {
			mode = ModeHistorical
			status = designrt.StatusReady
		} else if len(diags) > 0 {
			status = designrt.StatusError
		}
		return DiagnosticsSnapshot{
			DiagnosticsSnapshot: designrt.DiagnosticsSnapshot{
				ID:                 rec.Manifest.ID,
				WorkspacePath:      rec.WorkspacePath,
				Status:             status,
				SourceGeneration:   int64(v.Manifest.Revision),
				ArtifactGeneration: int64(v.Manifest.Revision),
				HasArtifact:        hasArt,
				ArtifactDir:        v.ArtifactDir,
				ArtifactStale:      !hasArt,
				Diagnostics:        diags,
				RecentLogs:         []designrt.LogEntry{},
			},
			Revision:    revision,
			Historical:  true,
			URL:         url,
			ServingMode: mode,
		}, nil
	}

	if m.runtime == nil {
		return DiagnosticsSnapshot{}, fmt.Errorf("%w: 运行时管理器未就绪", ErrInvalidParam)
	}
	rtDiag := m.runtime.Diagnostics(rec)
	url := ""
	mode := ModeStatus
	if t != nil {
		snap := t.statusSnapshot()
		url = snap.URL
		mode = snap.ServingMode
	} else if rtDiag.HasArtifact {
		mode = ModeStatic
	}
	return DiagnosticsSnapshot{
		DiagnosticsSnapshot: rtDiag,
		Revision:            rec.Manifest.Revision,
		Historical:          false,
		URL:                 url,
		ServingMode:         mode,
	}, nil
}

// HandleRuntimeStatus 接收 runtime 的状态变更推送，驱动静态回显向实时 Vite 的自动切换与错误恢复。
func (m *Manager) HandleRuntimeStatus(st designrt.Status) {
	key := strings.ToLower(filepath.Clean(st.Dir)) + "#live"
	m.mu.RLock()
	t := m.targets[key]
	m.mu.RUnlock()
	if t == nil {
		return
	}
	t.applyRuntimeStatus(st, true)
}

// HandleRuntimeBuild 接收 runtime 自动构建结果，在源码匹配 S06 快照时补充关联产物。
func (m *Manager) HandleRuntimeBuild(res designrt.BuildResult) {
	if !res.Success || m.catalog == nil || res.ArtifactDir == "" {
		return
	}
	rec, err := m.catalog.Info(context.Background(), res.WorkspacePath, res.ID)
	if err != nil {
		return
	}
	_, _ = m.tryAttachCurrentSnapshotArtifact(context.Background(), rec, res.ArtifactDir)
}

// HandleRuntimeDiagnostics 同步最新诊断到活跃预览目标。
func (m *Manager) HandleRuntimeDiagnostics(snap designrt.DiagnosticsSnapshot) {
	if m.catalog == nil {
		return
	}
	rec, err := m.catalog.Info(context.Background(), snap.WorkspacePath, snap.ID)
	if err != nil {
		return
	}
	key := canonicalPreviewKey(rec, 0)
	m.mu.RLock()
	t := m.targets[key]
	m.mu.RUnlock()
	if t == nil {
		return
	}
	t.mu.Lock()
	t.revision = rec.Manifest.Revision
	t.diagnostics = slices.Clone(snap.Diagnostics)
	t.envIssue = cloneEnvIssue(snap.EnvIssue)
	t.status = snap.Status
	t.sourceGen = snap.SourceGeneration
	t.artifactGen = snap.ArtifactGeneration
	t.hasArtifact = snap.HasArtifact
	t.artifactDir = snap.ArtifactDir
	t.artifactStale = snap.ArtifactStale
	t.updatedAt = time.Now().UnixMilli()
	t.mu.Unlock()
}

// CloseAll 停止全部独立回环预览服务器并清空租约映射。
func (m *Manager) CloseAll() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	items := make([]*Target, 0, len(m.targets))
	for key, t := range m.targets {
		items = append(items, t)
		delete(m.targets, key)
	}
	clear(m.callerLeases)
	m.mu.Unlock()

	m.claimMu.Lock()
	for id, pc := range m.pendingClaims {
		pc.expired = true
		closeOnce(pc)
		delete(m.pendingClaims, id)
	}
	clear(m.claimHistory)
	m.claimMu.Unlock()

	var wg sync.WaitGroup
	for _, t := range items {
		wg.Add(1)
		go func(target *Target) {
			defer wg.Done()
			target.mu.Lock()
			leaseID := target.runtimeLeaseID
			target.runtimeLeaseID = ""
			clear(target.callerLeases)
			target.mu.Unlock()
			target.closeServer()
			if leaseID != "" && m.runtime != nil {
				_, _ = m.runtime.CloseLease(leaseID, true)
			}
		}(t)
	}
	wg.Wait()
	return nil
}

func (t *Target) applyRuntimeStatus(st designrt.Status, broadcast bool) {
	t.mu.Lock()
	if t.closed || t.historical {
		t.mu.Unlock()
		return
	}
	prevMode := t.servingModeLocked()
	prevDevURL := t.devURL
	prevStatus := t.status

	t.status = st.Status
	t.devURL = st.DevURL
	t.hasArtifact = st.HasArtifact
	t.artifactDir = st.ArtifactDir
	t.sourceGen = st.SourceGeneration
	t.artifactGen = st.ArtifactGeneration
	t.artifactStale = st.ArtifactStale
	t.envIssue = cloneEnvIssue(st.EnvIssue)
	t.diagnostics = slices.Clone(st.Diagnostics)
	if st.UpdatedAt > 0 {
		t.updatedAt = st.UpdatedAt
	} else {
		t.updatedAt = time.Now().UnixMilli()
	}

	nextMode := t.servingModeLocked()
	recovered := (prevMode != ModeLive && nextMode == ModeLive) ||
		(prevDevURL != "" && st.DevURL != "" && prevDevURL != st.DevURL) ||
		(prevStatus == designrt.StatusError && st.Status == designrt.StatusReady && prevMode != ModeLive)
	snap := t.statusSnapshotLocked()
	t.mu.Unlock()

	if broadcast && (prevMode != nextMode || recovered) {
		t.broadcastState(recovered)
	}
	if broadcast {
		t.mgr.emitStatus(snap)
	}
}

func (t *Target) statusSnapshot() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.statusSnapshotLocked()
}

func (m *Manager) idleStatus(_ context.Context, rec catalog.Record, revision int) Status {
	key := canonicalPreviewKey(rec, revision)
	var st designrt.Status
	if m.runtime != nil {
		st = m.runtime.Status(rec)
	} else {
		st = designrt.Status{
			ID:            rec.Manifest.ID,
			WorkspacePath: rec.WorkspacePath,
			Dir:           rec.Dir,
			Status:        designrt.StatusIdle,
			UpdatedAt:     rec.Manifest.UpdatedAt,
		}
	}
	mode := ModeStatus
	if st.HasArtifact && st.ArtifactDir != "" {
		mode = ModeStatic
	}
	reportedRevision := revision
	if reportedRevision == 0 {
		reportedRevision = rec.Manifest.Revision
	}
	return Status{
		ID:                 rec.Manifest.ID,
		Name:               rec.Manifest.Name,
		WorkspacePath:      rec.WorkspacePath,
		Dir:                rec.Dir,
		Revision:           reportedRevision,
		Historical:         revision > 0,
		PreviewKey:         key,
		ServingMode:        mode,
		Status:             st.Status,
		HasArtifact:        st.HasArtifact,
		ArtifactDir:        st.ArtifactDir,
		ArtifactEntry:      artifactEntryPath(st.HasArtifact, st.ArtifactDir),
		SourceGeneration:   st.SourceGeneration,
		ArtifactGeneration: st.ArtifactGeneration,
		ArtifactStale:      st.ArtifactStale,
		EnvIssue:           cloneEnvIssue(st.EnvIssue),
		Diagnostics:        slices.Clone(st.Diagnostics),
		UpdatedAt:          st.UpdatedAt,
	}
}

func (m *Manager) recordHistoricalDiagnostics(key string, diags []designrt.Diagnostic) {
	m.mu.Lock()
	m.histBuildDiag[key] = slices.Clone(diags)
	m.mu.Unlock()
}

func (m *Manager) clearHistoricalDiagnostics(key string) {
	m.mu.Lock()
	delete(m.histBuildDiag, key)
	m.mu.Unlock()
}

func (m *Manager) getHistoricalDiagnostics(key string) []designrt.Diagnostic {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.histBuildDiag[key]) == 0 {
		return []designrt.Diagnostic{}
	}
	return slices.Clone(m.histBuildDiag[key])
}

func (m *Manager) emitStatus(st Status) {
	if m.onStatus != nil {
		m.onStatus(st)
	}
}

func (m *Manager) emitClosed(ev ClosedEvent) {
	if m.onClosed != nil {
		m.onClosed(ev)
	}
}
