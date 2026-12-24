package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/engine"
)

type draftInstance struct {
	mgr *Manager
	key string

	// opMu 串行化启动、依赖变更重启、意外退出重启与关闭，避免子进程与监视器交错。
	opMu sync.Mutex
	// publishMu 串行化 dist 原子替换与清单代次落盘。
	publishMu sync.Mutex

	mu                 sync.Mutex
	rec                catalog.Record
	status             string
	devURL             string
	host               string
	port               int
	adapted            bool
	sourceGen          int64
	artifactGen        int64
	hasArtifact        bool
	artifactDir        string
	env                preparedRuntime
	envReady           bool
	envIssue           *EnvIssue
	allowedOrigins     []string
	offline            bool
	leases             map[string]string
	idleTimer          *time.Timer
	proc               *managedProc
	procID             uint64
	procDone           chan struct{}
	watchStop          chan struct{}
	watchDone          chan struct{}
	lastSnap           dirSnapshot
	debounceTimer      *time.Timer
	buildCancel        context.CancelFunc
	buildDone          chan struct{}
	buildInFlightGen   int64
	devDiagnostics     []Diagnostic
	buildDiagnostics   []Diagnostic
	processDiagnostics []Diagnostic
	lastBuild          *BuildInfo
	recentLogs         []LogEntry
	restartTimes       []time.Time
	restartTimer       *time.Timer
	startingDone       chan struct{}
	startingErr        error
	stopping           bool
	closed             bool
	updatedAt          int64
}

func newDraftInstance(mgr *Manager, key string, rec catalog.Record) *draftInstance {
	hasArt, distDir, artGen, _ := inspectExistingArtifact(mgr.home(), rec)
	srcGen := artGen
	if srcGen < 1 {
		srcGen = 1
	}
	return &draftInstance{
		mgr:         mgr,
		key:         key,
		rec:         rec,
		status:      StatusIdle,
		sourceGen:   srcGen,
		artifactGen: artGen,
		hasArtifact: hasArt,
		artifactDir: distDir,
		leases:      make(map[string]string),
		updatedAt:   time.Now().UnixMilli(),
	}
}

// acquireLease 登记新租约并取消空闲回收计时器。
func (inst *draftInstance) acquireLease(leaseID string, opts OpenOptions) (waitCh chan struct{}, needStart bool, snap Status) {
	inst.mu.Lock()
	defer inst.mu.Unlock()

	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	inst.stopping = false
	inst.leases[leaseID] = strings.TrimSpace(opts.LeaseOwner)
	inst.allowedOrigins = mergeOrigins(inst.allowedOrigins, opts.AllowedOrigins)
	if opts.Offline {
		inst.offline = true
	} else {
		inst.offline = false
	}

	// 正在启动中：复用同一启动流程，合并并发打开。
	if inst.startingDone != nil {
		return inst.startingDone, false, inst.statusSnapshotLocked()
	}

	// 已运行且处于可用/构建/可恢复报错状态：直接复用。
	if inst.proc != nil && inst.devURL != "" && inst.envReady {
		return nil, false, inst.statusSnapshotLocked()
	}

	// 需要启动（首次打开、已回收、离线重试或多次崩溃后重新打开）。
	startCh := make(chan struct{})
	inst.startingDone = startCh
	inst.startingErr = nil
	inst.envIssue = nil
	inst.processDiagnostics = nil
	inst.status = StatusPreparing
	inst.updatedAt = time.Now().UnixMilli()
	return startCh, true, inst.statusSnapshotLocked()
}

// releaseLease 释放租约；当最后一个租约关闭时按 immediate 立即或延迟回收进程树。
func (inst *draftInstance) releaseLease(leaseID string, immediate bool) Status {
	inst.mu.Lock()
	delete(inst.leases, leaseID)
	remaining := len(inst.leases)
	if remaining > 0 {
		snap := inst.statusSnapshotLocked()
		inst.mu.Unlock()
		return snap
	}
	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	delay := inst.mgr.idleReleaseDelay
	if !immediate && delay > 0 {
		inst.idleTimer = time.AfterFunc(delay, func() {
			inst.stopIfIdle()
		})
		snap := inst.statusSnapshotLocked()
		inst.mu.Unlock()
		return snap
	}
	inst.mu.Unlock()

	inst.stopRuntime(false)
	return inst.statusSnapshot()
}

func (inst *draftInstance) stopIfIdle() {
	inst.mu.Lock()
	if len(inst.leases) > 0 || inst.closed {
		inst.mu.Unlock()
		return
	}
	inst.idleTimer = nil
	inst.mu.Unlock()
	inst.stopRuntime(false)
}

// runStartSequence 串行执行自动落模板、准备环境、分配端口、启动 Vite 驱动与首次构建。
func (inst *draftInstance) runStartSequence(startCh chan struct{}, opts OpenOptions) {
	var startErr error
	defer func() {
		inst.mu.Lock()
		inst.startingErr = startErr
		if inst.startingDone == startCh {
			inst.startingDone = nil
		}
		inst.mu.Unlock()
		close(startCh)
	}()

	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	if inst.closed || inst.stopping || len(inst.leases) == 0 {
		inst.mu.Unlock()
		return
	}
	rec := inst.rec
	origins := slices.Clone(inst.allowedOrigins)
	offline := opts.Offline
	inst.mu.Unlock()

	if err := EnsureTemplate(rec); err != nil {
		startErr = err
		inst.recordStartFailure(nil, "template", err)
		return
	}
	cleanStaleRuntimeDirs(inst.mgr.home(), rec.Manifest.ID)

	// 检查已有产物与源码摘要，决定首次打开是否需要立即执行一次稳定构建。
	hasArt, distDir, artGen, artMeta := inspectExistingArtifact(inst.mgr.home(), rec)
	initialSnap, _ := snapshotDraft(rec.Dir, nil)

	inst.mu.Lock()
	inst.hasArtifact = hasArt
	inst.artifactDir = distDir
	if artGen > inst.artifactGen {
		inst.artifactGen = artGen
	}
	needInitialBuild := !hasArt || artMeta == nil || artMeta.SourceDigest != initialSnap.sourceDigest
	if needInitialBuild {
		if inst.sourceGen <= inst.artifactGen {
			inst.sourceGen = inst.artifactGen + 1
		}
		if inst.sourceGen < 1 {
			inst.sourceGen = 1
		}
	} else {
		inst.sourceGen = maxInt64(1, inst.artifactGen)
	}
	inst.lastSnap = initialSnap
	inst.status = StatusPreparing
	inst.updatedAt = time.Now().UnixMilli()
	prepStatus := inst.statusSnapshotLocked()
	inst.mu.Unlock()
	inst.mgr.emitStatus(prepStatus)

	prepCtx, prepCancel := context.WithTimeout(context.Background(), inst.mgr.startTimeout+2*time.Minute)
	env, issue, envErr := inst.mgr.prepareDraftEnv(prepCtx, rec, offline)
	prepCancel()
	if envErr != nil {
		startErr = envErr
		inst.recordStartFailure(issue, "env", envErr)
		return
	}

	// 记录适配告警日志，刷新包含外部项目依赖清单的基线快照。
	if len(env.ExtraWatchDeps) > 0 {
		if snapWithDeps, snapErr := snapshotDraft(rec.Dir, env.ExtraWatchDeps); snapErr == nil {
			initialSnap = snapWithDeps
		}
	}

	inst.mu.Lock()
	if inst.closed || inst.stopping || len(inst.leases) == 0 {
		inst.mu.Unlock()
		return
	}
	inst.env = env
	inst.envReady = true
	inst.envIssue = nil
	inst.adapted = env.Adapted
	inst.lastSnap = initialSnap
	for _, w := range env.Warnings {
		inst.appendLogLocked("warn", w)
	}
	inst.status = StatusStarting
	inst.updatedAt = time.Now().UnixMilli()
	startingSnap := inst.statusSnapshotLocked()
	inst.mu.Unlock()
	inst.mgr.emitStatus(startingSnap)

	if err := inst.startDevProcessLocked(rec, env, origins); err != nil {
		startErr = err
		inst.recordStartFailure(nil, "startup", err)
		return
	}

	inst.startWatcherLocked()

	if needInitialBuild {
		inst.mu.Lock()
		gen := inst.sourceGen
		digest := inst.lastSnap.sourceDigest
		inst.mu.Unlock()
		// 首次打开缺少匹配产物时立即构建一次，确保后续改错源码时已有可保留的最近成功产物。
		inst.executeBuild(context.Background(), gen, digest, BuildOptions{Offline: offline})
	} else {
		inst.mu.Lock()
		if inst.status != StatusError {
			inst.status = StatusReady
		}
		inst.updatedAt = time.Now().UnixMilli()
		readySnap := inst.statusSnapshotLocked()
		inst.mu.Unlock()
		inst.mgr.emitStatus(readySnap)
	}
}

func (inst *draftInstance) recordStartFailure(issue *EnvIssue, phase string, err error) {
	inst.mu.Lock()
	inst.envIssue = issue
	inst.status = StatusError
	inst.processDiagnostics = []Diagnostic{{
		Phase:      phase,
		Message:    err.Error(),
		Generation: inst.sourceGen,
		Timestamp:  time.Now().UnixMilli(),
	}}
	inst.updatedAt = time.Now().UnixMilli()
	snap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitStatus(snap)
}

// startDevProcessLocked 分配回环端口并启动 driver.mjs dev，等待 ready 事件就绪；调用方须持有 opMu。
func (inst *draftInstance) startDevProcessLocked(rec catalog.Record, env preparedRuntime, origins []string) error {
	inst.stopDevProcessLocked()

	port, err := inst.mgr.allocateLoopbackPort(inst.key)
	if err != nil {
		return err
	}
	args := buildDriverArgs("dev", rec, env, port, "", origins, false)
	proc, err := startManagedProc(procSpec{
		Executable: env.NodeExecutable,
		Args:       args,
		WorkDir:    rec.Dir,
		Env:        env.envVars(),
		KeepStdin:  true,
	})
	if err != nil {
		inst.mgr.releasePort(inst.key, port)
		return err
	}

	readyCh := make(chan readySignal, 1)
	procDone := make(chan struct{})

	inst.mu.Lock()
	inst.procID++
	procID := inst.procID
	inst.proc = proc
	inst.procDone = procDone
	inst.host = "127.0.0.1"
	inst.port = port
	inst.mu.Unlock()

	go inst.monitorDevProc(proc, procID, port, readyCh, procDone)

	timer := time.NewTimer(inst.mgr.startTimeout)
	defer timer.Stop()

	select {
	case sig := <-readyCh:
		if sig.err != nil {
			inst.stopDevProcessLocked()
			return sig.err
		}
		inst.mu.Lock()
		if inst.procID == procID {
			inst.devURL = sig.url
			if sig.port > 0 {
				inst.port = sig.port
			}
			inst.adapted = sig.adapted || env.Adapted
			inst.processDiagnostics = nil
			if len(inst.buildDiagnostics) == 0 && len(inst.devDiagnostics) == 0 {
				inst.status = StatusReady
			}
			inst.updatedAt = time.Now().UnixMilli()
		}
		inst.mu.Unlock()
		return nil
	case <-timer.C:
		inst.stopDevProcessLocked()
		return fmt.Errorf("%w: 等待 Vite 开发服务器就绪超时（%s）", ErrStartFailed, inst.mgr.startTimeout)
	}
}

type readySignal struct {
	url     string
	port    int
	adapted bool
	err     error
}

func (inst *draftInstance) monitorDevProc(
	proc *managedProc,
	procID uint64,
	port int,
	readyCh chan readySignal,
	procDone chan struct{},
) {
	defer close(procDone)

	var (
		readyOnce   sync.Once
		stderrMu    sync.Mutex
		stderrLines []string
		lastErrMsg  string
		wg          sync.WaitGroup
	)
	sendReady := func(sig readySignal) {
		readyOnce.Do(func() {
			readyCh <- sig
		})
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		scanLines(proc.stdout, func(line string) {
			ev, err := engine.ParseDriverEvent(line)
			if err != nil {
				trimmed := strings.TrimSpace(line)
				if trimmed != "" {
					inst.appendLog("info", trimmed)
				}
				return
			}
			switch ev.Type {
			case "ready":
				url := ev.URL
				actualPort := ev.Port
				if actualPort <= 0 {
					actualPort = port
				}
				if url == "" {
					url = fmt.Sprintf("http://127.0.0.1:%d/", actualPort)
				}
				sendReady(readySignal{url: url, port: actualPort, adapted: inst.envAdapted()})
			case "hmr":
				inst.handleDriverHMR(procID, ev)
			case "error":
				stderrMu.Lock()
				if ev.Message != "" {
					lastErrMsg = ev.Message
				}
				stderrMu.Unlock()
				inst.handleDriverError(procID, ev)
			case "recovered":
				inst.handleDriverRecovered(procID)
			case "log":
				inst.appendLog(defaultString(ev.Level, "info"), ev.Message)
			}
		})
	}()
	go func() {
		defer wg.Done()
		scanLines(proc.stderr, func(line string) {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				return
			}
			stderrMu.Lock()
			stderrLines = append(stderrLines, trimmed)
			if len(stderrLines) > 32 {
				stderrLines = stderrLines[len(stderrLines)-32:]
			}
			stderrMu.Unlock()
			inst.appendLog("warn", trimmed)
		})
	}()

	wg.Wait()
	exitCode, waitErr := proc.wait()
	inst.mgr.releasePort(inst.key, port)

	stderrMu.Lock()
	summary := lastErrMsg
	if summary == "" && len(stderrLines) > 0 {
		summary = strings.Join(tailLines(stderrLines, 6), "\n")
	}
	stderrMu.Unlock()

	if summary == "" && waitErr != nil {
		summary = waitErr.Error()
	}
	sendReady(readySignal{
		err: fmt.Errorf("%w: Vite 驱动启动失败 (exit=%d): %s", ErrStartFailed, exitCode, summary),
	})

	inst.handleUnexpectedExit(procID, exitCode, summary)
}

func (inst *draftInstance) handleDriverHMR(procID uint64, ev engine.DriverEvent) {
	// 立即同步一次文件快照，确保 HMR 事件与源码代次对齐。
	inst.pollSourceOnce()

	inst.mu.Lock()
	if inst.procID != procID || inst.stopping || inst.closed {
		inst.mu.Unlock()
		return
	}
	gen := inst.sourceGen
	hmrEv := HMREvent{
		ID:               inst.rec.Manifest.ID,
		WorkspacePath:    inst.rec.WorkspacePath,
		Event:            defaultString(ev.Event, "update"),
		Files:            slices.Clone(ev.Files),
		SourceGeneration: gen,
		Timestamp:        time.Now().UnixMilli(),
	}
	inst.mu.Unlock()

	inst.mgr.emitHMR(hmrEv)
}

func (inst *draftInstance) handleDriverError(procID uint64, ev engine.DriverEvent) {
	inst.mu.Lock()
	if inst.procID != procID || inst.stopping || inst.closed {
		inst.mu.Unlock()
		return
	}
	gen := inst.sourceGen
	diag := diagnosticFromEvent(ev, "transform", gen)
	// 丢弃针对旧代次的迟到错误事件（若当前代次已有成功产物则不回退状态）。
	if inst.artifactGen >= gen && inst.hasArtifact && !inst.isArtifactStaleLocked() {
		inst.mu.Unlock()
		return
	}
	inst.devDiagnostics = mergeDiagnostic(inst.devDiagnostics, diag)
	inst.status = StatusError
	inst.updatedAt = time.Now().UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitStatus(statusSnap)
}

func (inst *draftInstance) handleDriverRecovered(procID uint64) {
	inst.mu.Lock()
	if inst.procID != procID || inst.stopping || inst.closed {
		inst.mu.Unlock()
		return
	}
	inst.devDiagnostics = nil
	if len(inst.buildDiagnostics) == 0 && len(inst.processDiagnostics) == 0 && inst.status == StatusError {
		inst.status = StatusReady
	}
	inst.updatedAt = time.Now().UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitStatus(statusSnap)
}

func (inst *draftInstance) handleUnexpectedExit(procID uint64, exitCode int, summary string) {
	inst.mu.Lock()
	if inst.procID != procID || inst.stopping || inst.closed || len(inst.leases) == 0 {
		inst.mu.Unlock()
		return
	}
	inst.proc = nil
	inst.devURL = ""
	inst.port = 0

	msg := fmt.Sprintf("Vite 驱动进程意外退出 (exit=%d)", exitCode)
	if summary != "" {
		msg += ": " + summary
	}
	inst.processDiagnostics = []Diagnostic{{
		Phase:      "process",
		Message:    msg,
		Generation: inst.sourceGen,
		Timestamp:  time.Now().UnixMilli(),
	}}

	now := time.Now()
	cutoff := now.Add(-defaultRestartWindow)
	kept := inst.restartTimes[:0]
	for _, ts := range inst.restartTimes {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	inst.restartTimes = kept

	shouldRestart := len(inst.restartTimes) < defaultMaxAutoRestarts
	if shouldRestart {
		inst.restartTimes = append(inst.restartTimes, now)
		attempt := len(inst.restartTimes)
		backoff := time.Duration(500<<(attempt-1)) * time.Millisecond
		inst.status = StatusStarting
		if inst.restartTimer != nil {
			inst.restartTimer.Stop()
		}
		inst.restartTimer = time.AfterFunc(backoff, func() {
			go inst.autoRestart()
		})
	} else {
		inst.status = StatusError
	}
	inst.updatedAt = now.UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitStatus(statusSnap)
}

func (inst *draftInstance) autoRestart() {
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	if inst.closed || inst.stopping || len(inst.leases) == 0 || inst.proc != nil {
		inst.mu.Unlock()
		return
	}
	rec := inst.rec
	env := inst.env
	envReady := inst.envReady
	origins := slices.Clone(inst.allowedOrigins)
	offline := inst.offline
	inst.mu.Unlock()

	if !envReady {
		prepCtx, cancel := context.WithTimeout(context.Background(), inst.mgr.startTimeout+2*time.Minute)
		prepared, issue, err := inst.mgr.prepareDraftEnv(prepCtx, rec, offline)
		cancel()
		if err != nil {
			inst.recordStartFailure(issue, "env", err)
			return
		}
		env = prepared
		inst.mu.Lock()
		inst.env = env
		inst.envReady = true
		inst.mu.Unlock()
	}

	if err := inst.startDevProcessLocked(rec, env, origins); err != nil {
		inst.recordStartFailure(nil, "process", err)
		return
	}

	inst.mu.Lock()
	inst.processDiagnostics = nil
	if len(inst.buildDiagnostics) == 0 && len(inst.devDiagnostics) == 0 {
		inst.status = StatusReady
	}
	inst.updatedAt = time.Now().UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitStatus(statusSnap)
}

// startWatcherLocked 启动源码与依赖快照轮询监视器；调用方须持有 opMu。
func (inst *draftInstance) startWatcherLocked() {
	inst.mu.Lock()
	if inst.watchStop != nil || inst.closed || inst.stopping {
		inst.mu.Unlock()
		return
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	inst.watchStop = stopCh
	inst.watchDone = doneCh
	inst.mu.Unlock()

	go inst.watchLoop(stopCh, doneCh)
}

func (inst *draftInstance) stopWatcherLocked() {
	inst.mu.Lock()
	stopCh := inst.watchStop
	doneCh := inst.watchDone
	inst.watchStop = nil
	inst.watchDone = nil
	inst.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if doneCh != nil {
		<-doneCh
	}
}

func (inst *draftInstance) watchLoop(stopCh, doneCh chan struct{}) {
	defer close(doneCh)
	ticker := time.NewTicker(inst.mgr.watchInterval)
	defer ticker.Stop()

	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			inst.pollSourceOnce()
		}
	}
}

// pollSourceOnce 对比稿件当前源码与依赖快照；有变化时推进源码代次、取消旧构建并调度稳定后构建或依赖重启。
func (inst *draftInstance) pollSourceOnce() (changed bool, depsChanged bool, gen int64, digest string) {
	inst.mu.Lock()
	if inst.closed || inst.stopping {
		inst.mu.Unlock()
		return false, false, 0, ""
	}
	draftDir := inst.rec.Dir
	extraDeps := slices.Clone(inst.env.ExtraWatchDeps)
	inst.mu.Unlock()

	nextSnap, err := snapshotDraft(draftDir, extraDeps)
	if err != nil {
		return false, false, 0, ""
	}

	inst.mu.Lock()
	if inst.closed || inst.stopping {
		inst.mu.Unlock()
		return false, false, 0, ""
	}
	srcChanged, depChanged, _ := diffSnapshots(inst.lastSnap, nextSnap)
	if !srcChanged && !depChanged {
		curGen := inst.sourceGen
		curDigest := inst.lastSnap.sourceDigest
		inst.mu.Unlock()
		return false, false, curGen, curDigest
	}
	inst.lastSnap = nextSnap
	inst.sourceGen++
	gen = inst.sourceGen
	digest = nextSnap.sourceDigest
	// 源码已推进，立即取消上一代次的在途构建，防止旧代次结果拖慢或覆盖新代次。
	if inst.buildCancel != nil {
		inst.buildCancel()
	}
	inst.updatedAt = time.Now().UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	inst.mu.Unlock()

	inst.mgr.emitStatus(statusSnap)

	if depChanged {
		go inst.handleDepsChanged(gen)
	} else {
		inst.scheduleDebouncedBuild(gen, digest)
	}
	return true, depChanged, gen, digest
}

// syncSourceForExplicitBuild 同步显式构建前的磁盘源码状态，停掉冗余防抖定时器并返回最新代次与摘要。
func (inst *draftInstance) syncSourceForExplicitBuild() (int64, string) {
	inst.mu.Lock()
	draftDir := inst.rec.Dir
	extraDeps := slices.Clone(inst.env.ExtraWatchDeps)
	inst.mu.Unlock()

	nextSnap, err := snapshotDraft(draftDir, extraDeps)

	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.debounceTimer != nil {
		inst.debounceTimer.Stop()
		inst.debounceTimer = nil
	}
	if err == nil {
		if inst.lastSnap.sourceDigest == "" {
			inst.lastSnap = nextSnap
			if inst.sourceGen <= inst.artifactGen {
				inst.sourceGen = inst.artifactGen + 1
			}
		} else {
			srcChanged, depChanged, _ := diffSnapshots(inst.lastSnap, nextSnap)
			if srcChanged || depChanged {
				inst.lastSnap = nextSnap
				inst.sourceGen++
			}
		}
	}
	if inst.sourceGen < 1 {
		inst.sourceGen = 1
	}
	return inst.sourceGen, inst.lastSnap.sourceDigest
}

func (inst *draftInstance) envAdapted() bool {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.env.Adapted
}

func (inst *draftInstance) scheduleDebouncedBuild(gen int64, digest string) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.closed || inst.stopping {
		return
	}
	if inst.debounceTimer != nil {
		inst.debounceTimer.Stop()
	}
	debounce := inst.mgr.buildDebounce
	inst.debounceTimer = time.AfterFunc(debounce, func() {
		go inst.runDebouncedBuild(gen, digest)
	})
}

func (inst *draftInstance) runDebouncedBuild(gen int64, digest string) {
	inst.mu.Lock()
	if inst.closed || inst.stopping || gen != inst.sourceGen {
		inst.mu.Unlock()
		return
	}
	offline := inst.offline
	inst.mu.Unlock()

	inst.executeBuild(context.Background(), gen, digest, BuildOptions{Offline: offline})
}

// handleDepsChanged 在依赖或配置清单变化时重新准备运行环境、重启驱动并触发构建。
func (inst *draftInstance) handleDepsChanged(triggerGen int64) {
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	if inst.closed || inst.stopping || len(inst.leases) == 0 || triggerGen < inst.sourceGen {
		inst.mu.Unlock()
		return
	}
	rec := inst.rec
	origins := slices.Clone(inst.allowedOrigins)
	offline := inst.offline
	inst.status = StatusPreparing
	inst.updatedAt = time.Now().UnixMilli()
	prepSnap := inst.statusSnapshotLocked()
	inst.mu.Unlock()
	inst.mgr.emitStatus(prepSnap)

	prepCtx, cancel := context.WithTimeout(context.Background(), inst.mgr.startTimeout+2*time.Minute)
	env, issue, err := inst.mgr.prepareDraftEnv(prepCtx, rec, offline)
	cancel()
	if err != nil {
		inst.recordStartFailure(issue, "env", err)
		return
	}

	inst.mu.Lock()
	if inst.closed || inst.stopping || len(inst.leases) == 0 {
		inst.mu.Unlock()
		return
	}
	inst.env = env
	inst.envReady = true
	inst.envIssue = nil
	inst.adapted = env.Adapted
	inst.status = StatusStarting
	inst.updatedAt = time.Now().UnixMilli()
	inst.mu.Unlock()

	if err := inst.startDevProcessLocked(rec, env, origins); err != nil {
		inst.recordStartFailure(nil, "startup", err)
		return
	}

	inst.mu.Lock()
	curGen := inst.sourceGen
	curDigest := inst.lastSnap.sourceDigest
	inst.mu.Unlock()
	inst.scheduleDebouncedBuild(curGen, curDigest)
}

// executeBuild 为指定源码代次在暂存目录执行静态构建，仅在代次仍是最新时原子替换 dist。
// 迟到结果（已有更新代次）自动丢弃并清理暂存目录，失败时保留上次成功产物。
func (inst *draftInstance) executeBuild(ctx context.Context, gen int64, sourceDigest string, opts BuildOptions) BuildResult {
	inst.mu.Lock()
	if inst.closed || gen < inst.sourceGen {
		res := inst.buildResultFromStateLocked(false, 0, nil)
		inst.mu.Unlock()
		return res
	}
	rec := inst.rec
	env := inst.env
	envReady := inst.envReady
	inst.mu.Unlock()

	if !envReady {
		if err := EnsureTemplate(rec); err != nil {
			return inst.recordBuildEnvFailure(gen, nil, err)
		}
		prepared, issue, err := inst.mgr.prepareDraftEnv(ctx, rec, opts.Offline)
		if err != nil {
			return inst.recordBuildEnvFailure(gen, issue, err)
		}
		env = prepared
		inst.mu.Lock()
		inst.env = env
		inst.envReady = true
		inst.envIssue = nil
		inst.adapted = env.Adapted
		inst.mu.Unlock()
	}

	// 取消上一代次仍在进行的构建，登记本代次构建上下文。
	buildCtx, cancel := context.WithTimeout(ctx, inst.mgr.buildTimeout)
	defer cancel()

	inst.mu.Lock()
	if inst.closed || gen < inst.sourceGen {
		res := inst.buildResultFromStateLocked(false, 0, nil)
		inst.mu.Unlock()
		return res
	}
	if inst.buildCancel != nil {
		inst.buildCancel()
	}
	prevDone := inst.buildDone
	myDone := make(chan struct{})
	inst.buildCancel = cancel
	inst.buildDone = myDone
	inst.buildInFlightGen = gen
	if inst.status != StatusError {
		inst.status = StatusBuilding
	}
	inst.updatedAt = time.Now().UnixMilli()
	buildingSnap := inst.statusSnapshotLocked()
	inst.mu.Unlock()

	defer func() {
		inst.mu.Lock()
		if inst.buildDone == myDone {
			inst.buildCancel = nil
			inst.buildDone = nil
			inst.buildInFlightGen = 0
		}
		inst.mu.Unlock()
		close(myDone)
	}()

	inst.mgr.emitStatus(buildingSnap)

	if prevDone != nil {
		select {
		case <-prevDone:
		case <-buildCtx.Done():
			return inst.buildResultFromState(false, 0, nil)
		}
	}

	execRes := runStagedBuild(buildCtx, inst.mgr.home(), rec, env, gen, opts)

	if len(execRes.Logs) > 0 {
		inst.mu.Lock()
		for _, entry := range execRes.Logs {
			inst.appendLogLocked(entry.Level, entry.Message)
		}
		inst.mu.Unlock()
	}

	// 上下文被新代次取消或外部取消：丢弃暂存目录，不污染当前状态。
	if errors.Is(execRes.Err, context.Canceled) {
		if execRes.StageDir != "" {
			_ = os.RemoveAll(execRes.StageDir)
		}
		return inst.buildResultFromState(false, execRes.DurationMs, nil)
	}

	// 校验是否为迟到构建结果：在构建期间源码已推进到更新代次，直接丢弃旧结果。
	inst.mu.Lock()
	if inst.closed || gen != inst.sourceGen {
		inst.mu.Unlock()
		if execRes.StageDir != "" {
			_ = os.RemoveAll(execRes.StageDir)
		}
		return inst.buildResultFromState(false, execRes.DurationMs, nil)
	}
	inst.mu.Unlock()

	if !execRes.Success {
		inst.mu.Lock()
		if inst.closed || gen != inst.sourceGen {
			inst.mu.Unlock()
			return inst.buildResultFromState(false, execRes.DurationMs, nil)
		}
		// 保留上一次成功产物不动，记录当前代次的可定位诊断，状态置为 error。
		inst.buildDiagnostics = slices.Clone(execRes.Diagnostics)
		inst.status = StatusError
		errText := ""
		if len(execRes.Diagnostics) > 0 {
			errText = execRes.Diagnostics[0].Message
		}
		inst.lastBuild = &BuildInfo{
			Generation:  gen,
			Success:     false,
			DurationMs:  execRes.DurationMs,
			ArtifactDir: inst.artifactDir,
			FinishedAt:  time.Now().UnixMilli(),
			Error:       errText,
		}
		inst.updatedAt = time.Now().UnixMilli()
		statusSnap := inst.statusSnapshotLocked()
		diagSnap := inst.diagnosticsSnapshotLocked()
		res := inst.buildResultFromStateLocked(false, execRes.DurationMs, nil)
		inst.mu.Unlock()

		inst.mgr.emitDiagnostics(diagSnap)
		inst.mgr.emitBuild(res)
		inst.mgr.emitStatus(statusSnap)
		return res
	}

	// 串行化并按代次原子替换最后成功产物 dist。
	inst.publishMu.Lock()
	inst.mu.Lock()
	if inst.closed || gen != inst.sourceGen || (inst.hasArtifact && gen < inst.artifactGen) {
		inst.mu.Unlock()
		inst.publishMu.Unlock()
		_ = os.RemoveAll(execRes.StageDir)
		return inst.buildResultFromState(false, execRes.DurationMs, nil)
	}
	inst.mu.Unlock()

	distDir, pubErr := publishArtifactAtomic(inst.mgr.home(), rec, execRes.StageDir, gen)
	if pubErr != nil {
		_ = os.RemoveAll(execRes.StageDir)
		inst.publishMu.Unlock()

		diag := Diagnostic{
			Phase:      "build",
			Message:    fmt.Sprintf("原子发布静态产物失败: %v", pubErr),
			Generation: gen,
			Timestamp:  time.Now().UnixMilli(),
		}
		inst.mu.Lock()
		if gen == inst.sourceGen {
			inst.buildDiagnostics = []Diagnostic{diag}
			inst.status = StatusError
			inst.updatedAt = time.Now().UnixMilli()
		}
		statusSnap := inst.statusSnapshotLocked()
		diagSnap := inst.diagnosticsSnapshotLocked()
		res := inst.buildResultFromStateLocked(false, execRes.DurationMs, nil)
		inst.mu.Unlock()

		inst.mgr.emitDiagnostics(diagSnap)
		inst.mgr.emitBuild(res)
		inst.mgr.emitStatus(statusSnap)
		return res
	}

	nowMs := time.Now().UnixMilli()
	meta := artifactMetadata{
		ArtifactGeneration: gen,
		SourceGeneration:   gen,
		SourceDigest:       sourceDigest,
		BuiltAt:            nowMs,
		DurationMs:         execRes.DurationMs,
		Files:              slices.Clone(execRes.Files),
	}
	if persistErr := persistArtifactGeneration(inst.mgr.home(), rec, meta); persistErr != nil {
		inst.appendLog("warn", fmt.Sprintf("持久化 artifactGeneration 失败: %v", persistErr))
	}
	inst.publishMu.Unlock()

	inst.mu.Lock()
	inst.hasArtifact = true
	inst.artifactDir = distDir
	inst.artifactGen = gen
	inst.rec.Manifest.ArtifactGeneration = int(gen)
	// 当前最新源码已全量编译成功：清理本代次构建与转换诊断，状态自行恢复为 ready（或 idle）。
	if gen == inst.sourceGen {
		inst.buildDiagnostics = nil
		inst.devDiagnostics = nil
		if len(inst.processDiagnostics) == 0 {
			if inst.proc != nil && inst.devURL != "" {
				inst.status = StatusReady
			} else if len(inst.leases) == 0 {
				inst.status = StatusIdle
			}
		}
	}
	inst.lastBuild = &BuildInfo{
		Generation:  gen,
		Success:     true,
		DurationMs:  execRes.DurationMs,
		Files:       slices.Clone(execRes.Files),
		ArtifactDir: distDir,
		FinishedAt:  nowMs,
	}
	inst.updatedAt = nowMs
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	res := inst.buildResultFromStateLocked(true, execRes.DurationMs, execRes.Files)
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitBuild(res)
	inst.mgr.emitStatus(statusSnap)
	return res
}

func (inst *draftInstance) recordBuildEnvFailure(gen int64, issue *EnvIssue, err error) BuildResult {
	inst.mu.Lock()
	inst.envIssue = issue
	inst.buildDiagnostics = []Diagnostic{{
		Phase:      "env",
		Message:    err.Error(),
		Generation: gen,
		Timestamp:  time.Now().UnixMilli(),
	}}
	inst.status = StatusError
	inst.updatedAt = time.Now().UnixMilli()
	statusSnap := inst.statusSnapshotLocked()
	diagSnap := inst.diagnosticsSnapshotLocked()
	res := inst.buildResultFromStateLocked(false, 0, nil)
	inst.mu.Unlock()

	inst.mgr.emitDiagnostics(diagSnap)
	inst.mgr.emitBuild(res)
	inst.mgr.emitStatus(statusSnap)
	return res
}

// stopDevProcessLocked 终止当前托管的 Vite 子进程树并等待其彻底退出；调用方须持有 opMu。
func (inst *draftInstance) stopDevProcessLocked() {
	inst.mu.Lock()
	proc := inst.proc
	procDone := inst.procDone
	port := inst.port
	inst.proc = nil
	inst.procDone = nil
	inst.devURL = ""
	inst.port = 0
	if inst.restartTimer != nil {
		inst.restartTimer.Stop()
		inst.restartTimer = nil
	}
	inst.mu.Unlock()

	if proc != nil {
		proc.stop(defaultGracefulStopWait)
	}
	if procDone != nil {
		<-procDone
	}
	inst.mgr.releasePort(inst.key, port)
}

// stopRuntime 停止监视器、取消在途构建、终止 Vite 进程树并回收资源。
func (inst *draftInstance) stopRuntime(permanent bool) {
	inst.opMu.Lock()
	defer inst.opMu.Unlock()

	inst.mu.Lock()
	inst.stopping = true
	if permanent {
		inst.closed = true
		maps.DeleteFunc(inst.leases, func(string, string) bool { return true })
	}
	if inst.idleTimer != nil {
		inst.idleTimer.Stop()
		inst.idleTimer = nil
	}
	if inst.debounceTimer != nil {
		inst.debounceTimer.Stop()
		inst.debounceTimer = nil
	}
	if inst.restartTimer != nil {
		inst.restartTimer.Stop()
		inst.restartTimer = nil
	}
	if inst.buildCancel != nil {
		inst.buildCancel()
	}
	buildDone := inst.buildDone
	inst.mu.Unlock()

	inst.stopWatcherLocked()
	inst.stopDevProcessLocked()
	if buildDone != nil {
		<-buildDone
	}

	inst.mu.Lock()
	if !permanent {
		inst.stopping = false
	}
	if permanent || len(inst.leases) == 0 {
		inst.status = StatusStopped
		inst.updatedAt = time.Now().UnixMilli()
		snap := inst.statusSnapshotLocked()
		inst.mu.Unlock()
		inst.mgr.emitStatus(snap)
		return
	}
	inst.mu.Unlock()
}

func (inst *draftInstance) statusSnapshot() Status {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.statusSnapshotLocked()
}

func (inst *draftInstance) statusSnapshotLocked() Status {
	var issue *EnvIssue
	if inst.envIssue != nil {
		cp := *inst.envIssue
		issue = &cp
	}
	var lastBuild *BuildInfo
	if inst.lastBuild != nil {
		cp := *inst.lastBuild
		cp.Files = slices.Clone(inst.lastBuild.Files)
		lastBuild = &cp
	}
	return Status{
		ID:                 inst.rec.Manifest.ID,
		WorkspacePath:      inst.rec.WorkspacePath,
		Dir:                inst.rec.Dir,
		Framework:          inst.rec.Manifest.Framework,
		AdaptMode:          inst.rec.Manifest.AdaptMode,
		Adapted:            inst.adapted,
		Status:             inst.status,
		DevURL:             inst.devURL,
		Host:               inst.host,
		Port:               inst.port,
		SourceGeneration:   inst.sourceGen,
		ArtifactGeneration: inst.artifactGen,
		HasArtifact:        inst.hasArtifact,
		ArtifactDir:        inst.artifactDir,
		ArtifactStale:      inst.isArtifactStaleLocked(),
		LeaseCount:         len(inst.leases),
		EnvIssue:           issue,
		Diagnostics:        inst.combinedDiagnosticsLocked(),
		LastBuild:          lastBuild,
		UpdatedAt:          inst.updatedAt,
	}
}

func (inst *draftInstance) diagnosticsSnapshot() DiagnosticsSnapshot {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.diagnosticsSnapshotLocked()
}

func (inst *draftInstance) diagnosticsSnapshotLocked() DiagnosticsSnapshot {
	var issue *EnvIssue
	if inst.envIssue != nil {
		cp := *inst.envIssue
		issue = &cp
	}
	return DiagnosticsSnapshot{
		ID:                 inst.rec.Manifest.ID,
		WorkspacePath:      inst.rec.WorkspacePath,
		Status:             inst.status,
		SourceGeneration:   inst.sourceGen,
		ArtifactGeneration: inst.artifactGen,
		HasArtifact:        inst.hasArtifact,
		ArtifactDir:        inst.artifactDir,
		ArtifactStale:      inst.isArtifactStaleLocked(),
		EnvIssue:           issue,
		Diagnostics:        inst.combinedDiagnosticsLocked(),
		RecentLogs:         slices.Clone(inst.recentLogs),
	}
}

func (inst *draftInstance) buildResultFromState(success bool, durationMs int64, files []string) BuildResult {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.buildResultFromStateLocked(success, durationMs, files)
}

func (inst *draftInstance) buildResultFromStateLocked(success bool, durationMs int64, files []string) BuildResult {
	var issue *EnvIssue
	if inst.envIssue != nil {
		cp := *inst.envIssue
		issue = &cp
	}
	return BuildResult{
		ID:                 inst.rec.Manifest.ID,
		WorkspacePath:      inst.rec.WorkspacePath,
		Success:            success,
		SourceGeneration:   inst.sourceGen,
		ArtifactGeneration: inst.artifactGen,
		HasArtifact:        inst.hasArtifact,
		ArtifactDir:        inst.artifactDir,
		ArtifactStale:      inst.isArtifactStaleLocked(),
		DurationMs:         durationMs,
		Files:              slices.Clone(files),
		EnvIssue:           issue,
		Diagnostics:        inst.combinedDiagnosticsLocked(),
	}
}

func (inst *draftInstance) isArtifactStaleLocked() bool {
	if !inst.hasArtifact {
		return true
	}
	if inst.artifactGen < inst.sourceGen {
		return true
	}
	return len(inst.buildDiagnostics) > 0 || len(inst.devDiagnostics) > 0
}

func (inst *draftInstance) combinedDiagnosticsLocked() []Diagnostic {
	out := make([]Diagnostic, 0, len(inst.buildDiagnostics)+len(inst.devDiagnostics)+len(inst.processDiagnostics))
	for _, d := range inst.buildDiagnostics {
		out = mergeDiagnostic(out, d)
	}
	for _, d := range inst.devDiagnostics {
		out = mergeDiagnostic(out, d)
	}
	for _, d := range inst.processDiagnostics {
		out = mergeDiagnostic(out, d)
	}
	return out
}

func (inst *draftInstance) appendLog(level, message string) {
	inst.mu.Lock()
	inst.appendLogLocked(level, message)
	inst.mu.Unlock()
}

func (inst *draftInstance) appendLogLocked(level, message string) {
	msg := strings.TrimSpace(message)
	if msg == "" {
		return
	}
	inst.recentLogs = append(inst.recentLogs, LogEntry{
		Level:     defaultString(level, "info"),
		Message:   msg,
		Timestamp: time.Now().UnixMilli(),
	})
	if len(inst.recentLogs) > defaultMaxRecentLogs {
		inst.recentLogs = inst.recentLogs[len(inst.recentLogs)-defaultMaxRecentLogs:]
	}
}

func mergeOrigins(existing, extra []string) []string {
	if len(extra) == 0 {
		return existing
	}
	seen := make(map[string]struct{}, len(existing)+len(extra))
	out := make([]string, 0, len(existing)+len(extra))
	for _, o := range existing {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if _, ok := seen[o]; !ok {
			seen[o] = struct{}{}
			out = append(out, o)
		}
	}
	for _, o := range extra {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if _, ok := seen[o]; !ok {
			seen[o] = struct{}{}
			out = append(out, o)
		}
	}
	return out
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// canonicalDraftKey 用规范化目录路径作为跨工作区隔离的运行实例键。
func canonicalDraftKey(rec catalog.Record) string {
	dir := filepath.Clean(rec.Dir)
	return strings.ToLower(dir)
}
