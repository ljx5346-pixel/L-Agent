package runtime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// Manager 并发安全地托管所有设计稿的 Vite 驱动子进程、租约、源码监视与构建发布。
type Manager struct {
	home             func() string
	logger           *slog.Logger
	idleReleaseDelay time.Duration
	buildDebounce    time.Duration
	watchInterval    time.Duration
	startTimeout     time.Duration
	buildTimeout     time.Duration

	onStatus      func(Status)
	onHMR         func(HMREvent)
	onBuild       func(BuildResult)
	onDiagnostics func(DiagnosticsSnapshot)

	engineMu sync.Mutex

	mu        sync.RWMutex
	closed    bool
	instances map[string]*draftInstance
	leases    map[string]string
	usedPorts map[int]string
}

// NewManager 创建设计稿运行时管理器。
func NewManager(cfg ManagerConfig) *Manager {
	homeFn := cfg.Home
	if homeFn == nil {
		homeFn = paths.Home
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	idleDelay := cfg.IdleReleaseDelay
	if idleDelay <= 0 {
		idleDelay = DefaultIdleReleaseDelay
	}
	debounce := cfg.BuildDebounce
	if debounce <= 0 {
		debounce = DefaultBuildDebounce
	}
	watchInterval := cfg.WatchInterval
	if watchInterval <= 0 {
		watchInterval = DefaultWatchInterval
	}
	startTimeout := cfg.StartTimeout
	if startTimeout <= 0 {
		startTimeout = DefaultStartTimeout
	}
	buildTimeout := cfg.BuildTimeout
	if buildTimeout <= 0 {
		buildTimeout = DefaultBuildTimeout
	}
	return &Manager{
		home:             homeFn,
		logger:           logger,
		idleReleaseDelay: idleDelay,
		buildDebounce:    debounce,
		watchInterval:    watchInterval,
		startTimeout:     startTimeout,
		buildTimeout:     buildTimeout,
		onStatus:         cfg.OnStatus,
		onHMR:            cfg.OnHMR,
		onBuild:          cfg.OnBuild,
		onDiagnostics:    cfg.OnDiagnostics,
		instances:        make(map[string]*draftInstance),
		leases:           make(map[string]string),
		usedPorts:        make(map[int]string),
	}
}

// Open 打开或复用设计稿的托管运行实例，返回独立租约 ID 与状态快照。
// 同一稿件的并发打开自动合并到同一启动过程；已有静态产物在环境离线或启动期间仍保留可见。
func (m *Manager) Open(ctx context.Context, rec catalog.Record, opts OpenOptions) (OpenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OpenResult{}, err
	}
	key := canonicalDraftKey(rec)
	leaseID := "lease-" + randomHex(8)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return OpenResult{}, ErrClosed
	}
	inst, ok := m.instances[key]
	if !ok {
		inst = newDraftInstance(m, key, rec)
		m.instances[key] = inst
	} else {
		inst.mu.Lock()
		inst.rec = rec
		inst.mu.Unlock()
	}
	m.leases[leaseID] = key
	m.mu.Unlock()

	waitCh, needStart, snap := inst.acquireLease(leaseID, opts)
	if needStart {
		go inst.runStartSequence(waitCh, opts)
	}

	if opts.Async || waitCh == nil {
		return OpenResult{LeaseID: leaseID, Status: snap}, nil
	}

	select {
	case <-waitCh:
	case <-ctx.Done():
		m.removeLeaseMapping(leaseID)
		inst.releaseLease(leaseID, false)
		return OpenResult{}, ctx.Err()
	}

	inst.mu.Lock()
	startErr := inst.startingErr
	finalStatus := inst.statusSnapshotLocked()
	inst.mu.Unlock()

	if startErr != nil {
		// 离线或环境缺失但已有最近成功产物时保留降级可见状态，由界面展示旧产物及重试入口。
		if finalStatus.HasArtifact && errors.Is(startErr, ErrEnvUnavailable) {
			return OpenResult{LeaseID: leaseID, Status: finalStatus}, nil
		}
		m.removeLeaseMapping(leaseID)
		inst.releaseLease(leaseID, false)
		return OpenResult{Status: finalStatus}, startErr
	}
	return OpenResult{LeaseID: leaseID, Status: finalStatus}, nil
}

// CloseLease 释放指定租约；若为该稿件的最后一个租约，则按 immediate 立即或延迟回收其进程树。
func (m *Manager) CloseLease(leaseID string, immediate bool) (Status, error) {
	leaseID = strings.TrimSpace(leaseID)
	if leaseID == "" {
		return Status{}, fmt.Errorf("%w: leaseId 不能为空", ErrInvalidParam)
	}
	m.mu.Lock()
	key, ok := m.leases[leaseID]
	if ok {
		delete(m.leases, leaseID)
	}
	inst := m.instances[key]
	m.mu.Unlock()

	if !ok || inst == nil {
		return Status{}, ErrNotRunning
	}
	return inst.releaseLease(leaseID, immediate), nil
}

// CloseDraft 关闭指定稿件的全部活跃租约并立即回收其进程树。
func (m *Manager) CloseDraft(rec catalog.Record) (Status, error) {
	key := canonicalDraftKey(rec)
	m.mu.Lock()
	inst, ok := m.instances[key]
	if ok {
		for lid, ownerKey := range m.leases {
			if ownerKey == key {
				delete(m.leases, lid)
			}
		}
	}
	m.mu.Unlock()

	if !ok || inst == nil {
		return idleStatusForRecord(m.home(), rec), nil
	}
	inst.mu.Lock()
	clear(inst.leases)
	inst.mu.Unlock()
	inst.stopRuntime(false)
	return inst.statusSnapshot(), nil
}

// Status 查询稿件的当前运行状态；未启动时检查磁盘产物并返回 idle 状态。
func (m *Manager) Status(rec catalog.Record) Status {
	key := canonicalDraftKey(rec)
	m.mu.RLock()
	inst := m.instances[key]
	m.mu.RUnlock()
	if inst == nil {
		return idleStatusForRecord(m.home(), rec)
	}
	inst.mu.Lock()
	inst.rec = rec
	snap := inst.statusSnapshotLocked()
	inst.mu.Unlock()
	return snap
}

// Diagnostics 查询稿件当前的诊断信息与近期日志。
func (m *Manager) Diagnostics(rec catalog.Record) DiagnosticsSnapshot {
	key := canonicalDraftKey(rec)
	m.mu.RLock()
	inst := m.instances[key]
	m.mu.RUnlock()
	if inst == nil {
		st := idleStatusForRecord(m.home(), rec)
		return DiagnosticsSnapshot{
			ID:                 st.ID,
			WorkspacePath:      st.WorkspacePath,
			Status:             st.Status,
			SourceGeneration:   st.SourceGeneration,
			ArtifactGeneration: st.ArtifactGeneration,
			HasArtifact:        st.HasArtifact,
			ArtifactDir:        st.ArtifactDir,
			ArtifactStale:      st.ArtifactStale,
			Diagnostics:        []Diagnostic{},
			RecentLogs:         []LogEntry{},
		}
	}
	return inst.diagnosticsSnapshot()
}

// Build 对指定稿件执行一次离线静态构建：在暂存目录完成后按代次原子替换 dist，失败保留旧产物。
func (m *Manager) Build(ctx context.Context, rec catalog.Record, opts BuildOptions) (BuildResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return BuildResult{}, err
	}
	if err := EnsureTemplate(rec); err != nil {
		return BuildResult{}, err
	}

	key := canonicalDraftKey(rec)
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return BuildResult{}, ErrClosed
	}
	inst, ok := m.instances[key]
	if !ok {
		inst = newDraftInstance(m, key, rec)
		m.instances[key] = inst
	} else {
		inst.mu.Lock()
		inst.rec = rec
		inst.mu.Unlock()
	}
	m.mu.Unlock()

	// 同步磁盘源码状态并停掉冗余防抖定时器，避免显式构建与后台防抖构建互相取消。
	gen, digest := inst.syncSourceForExplicitBuild()

	res := inst.executeBuild(ctx, gen, digest, opts)
	if !res.Success {
		if res.EnvIssue != nil {
			return res, fmt.Errorf("%w: %s", ErrEnvUnavailable, res.EnvIssue.Message)
		}
		return res, ErrBuildFailed
	}
	return res, nil
}

// CloseAll 终止全部设计稿的托管进程树并清理全部监视器与定时器；用于 daemon 退出回收。
func (m *Manager) CloseAll() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	items := make([]*draftInstance, 0, len(m.instances))
	for key, inst := range m.instances {
		items = append(items, inst)
		delete(m.instances, key)
	}
	clear(m.leases)
	clear(m.usedPorts)
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, inst := range items {
		wg.Add(1)
		go func(target *draftInstance) {
			defer wg.Done()
			target.stopRuntime(true)
		}(inst)
	}
	wg.Wait()
	return nil
}

func (m *Manager) removeLeaseMapping(leaseID string) {
	m.mu.Lock()
	delete(m.leases, leaseID)
	m.mu.Unlock()
}

func (m *Manager) emitStatus(s Status) {
	if m.onStatus != nil {
		m.onStatus(s)
	}
}

func (m *Manager) emitHMR(ev HMREvent) {
	if m.onHMR != nil {
		m.onHMR(ev)
	}
}

func (m *Manager) emitBuild(res BuildResult) {
	if m.onBuild != nil {
		m.onBuild(res)
	}
}

func (m *Manager) emitDiagnostics(snap DiagnosticsSnapshot) {
	if m.onDiagnostics != nil {
		m.onDiagnostics(snap)
	}
}

func idleStatusForRecord(home string, rec catalog.Record) Status {
	hasArt, distDir, artGen, _ := inspectExistingArtifact(home, rec)
	srcGen := artGen
	if srcGen < 1 && hasArt {
		srcGen = 1
	}
	return Status{
		ID:                 rec.Manifest.ID,
		WorkspacePath:      rec.WorkspacePath,
		Dir:                rec.Dir,
		Framework:          rec.Manifest.Framework,
		AdaptMode:          rec.Manifest.AdaptMode,
		Status:             StatusIdle,
		SourceGeneration:   srcGen,
		ArtifactGeneration: artGen,
		HasArtifact:        hasArt,
		ArtifactDir:        distDir,
		ArtifactStale:      !hasArt,
		Diagnostics:        []Diagnostic{},
		UpdatedAt:          rec.Manifest.UpdatedAt,
	}
}
