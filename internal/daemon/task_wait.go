package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// taskWaitProbeInterval 是 task.wait 巡检待等任务活性的周期。
	taskWaitProbeInterval = 5 * time.Second
	// taskSelfStreamStallThreshold 是 self 执行器处于 llm_streaming 阶段但零字节到达的僵死阈值。
	taskSelfStreamStallThreshold = 120 * time.Second
)

// taskWaiter 表示一条挂起中的任务等待监听。
// sig 使用容量 1 的缓冲通道：在状态落库后唤醒、在复查数据库前消费，
// 保证多个任务近同时完成或刚进入等待时都不会丢信号；watched 记录所有动态追踪的 runId。
type taskWaiter struct {
	sig     chan struct{}
	watched map[string]struct{}
}

func (w *taskWaiter) notify() {
	select {
	case w.sig <- struct{}{}:
	default:
	}
}

// taskWaitScope 约束等待操作允许访问的工作区与发起会话范围。
type taskWaitScope struct {
	workspacePath    string
	requireWorkspace bool
	// sessionID 非空时限定只能等待由该发起会话创建的任务。
	sessionID string
}

// registerWaiter 为目标 runId 集合登记等待监听，返回动态追加监听与幂等释放函数。
// 调用方必须在读取数据库终态之前先登记，并在发现接管子运行后调用 watchRun 追加监听再复查。
func (s *dispatchService) registerWaiter(runIDs []string) (*taskWaiter, func(string), func()) {
	w := &taskWaiter{
		sig:     make(chan struct{}, 1),
		watched: make(map[string]struct{}, len(runIDs)),
	}
	watchRun := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		s.waitMu.Lock()
		if s.waiters == nil {
			s.waiters = make(map[string]map[*taskWaiter]struct{})
		}
		if _, exists := w.watched[id]; !exists {
			w.watched[id] = struct{}{}
			group := s.waiters[id]
			if group == nil {
				group = make(map[*taskWaiter]struct{})
				s.waiters[id] = group
			}
			group[w] = struct{}{}
		}
		s.waitMu.Unlock()
	}
	for _, id := range runIDs {
		watchRun(id)
	}

	var once sync.Once
	unregister := func() {
		once.Do(func() {
			s.waitMu.Lock()
			for id := range w.watched {
				group := s.waiters[id]
				if group == nil {
					continue
				}
				delete(group, w)
				if len(group) == 0 {
					delete(s.waiters, id)
				}
			}
			s.waitMu.Unlock()
		})
	}
	return w, watchRun, unregister
}

// notifyWaiters 在某条任务终态写回存储后唤醒全部等待该 runId 的监听者。
func (s *dispatchService) notifyWaiters(runID string) {
	id := strings.TrimSpace(runID)
	if id == "" {
		return
	}
	s.waitMu.Lock()
	for w := range s.waiters[id] {
		w.notify()
	}
	s.waitMu.Unlock()
}

// taskWait 实现 task.wait RPC：要求明确绑定工作区，拒绝跨工作区等待。
func (s *dispatchService) taskWait(ctx context.Context, p api.TaskWaitParams) (api.TaskWaitResult, error) {
	return s.waitTasks(ctx, p, taskWaitScope{requireWorkspace: true})
}

// waitTasks 在 runStatus 基础上统一承接单条、any、all 及限时等待：
// 先登记监听再读终态，收到信号后复查全部目标，分别返回已完成与未完成集合；
// 超时或调用上下文取消都只释放监听，不取消目标任务。
func (s *dispatchService) waitTasks(ctx context.Context, p api.TaskWaitParams, scope taskWaitScope) (api.TaskWaitResult, error) {
	ids, err := normalizeWaitRunIDs(p.RunID, p.RunIDs)
	if err != nil {
		return api.TaskWaitResult{}, err
	}
	mode, err := normalizeWaitMode(p.Mode)
	if err != nil {
		return api.TaskWaitResult{}, err
	}
	timeout, err := normalizeWaitTimeout(p.TimeoutSec)
	if err != nil {
		return api.TaskWaitResult{}, err
	}
	stallTimeout, err := normalizeStallTimeout(p.StallTimeoutSec)
	if err != nil {
		return api.TaskWaitResult{}, err
	}

	workspacePath, err := resolveWaitWorkspace(p.WorkspacePath, scope)
	if err != nil {
		return api.TaskWaitResult{}, err
	}

	includeResult := true
	if p.IncludeResult != nil {
		includeResult = *p.IncludeResult
	}

	// 先登记监听，再读取持久化状态，消除「读后完成」的竞态窗口；
	// 任意路径返回（完成、超时、取消或错误）都通过 defer 释放监听。
	waiter, watchRun, unregister := s.registerWaiter(ids)
	defer unregister()

	inspect := func(qctx context.Context) ([]api.TaskRecord, []api.TaskRecord, error) {
		completed := make([]api.TaskRecord, 0, len(ids))
		pending := make([]api.TaskRecord, 0, len(ids))
		seenLeaf := make(map[string]struct{}, len(ids))
		for _, id := range ids {
			origRec, getErr := s.d.dispatches.Get(qctx, id)
			if getErr != nil {
				return nil, nil, mapDispatchGetError(getErr, id)
			}
			if workspacePath != "" {
				if wsErr := checkWorkspaceScope(workspacePath, origRec.WorkspacePath); wsErr != nil {
					return nil, nil, wsErr
				}
			}
			if scope.sessionID != "" {
				if sessErr := checkTaskSessionScope(scope.sessionID, origRec); sessErr != nil {
					return nil, nil, sessErr
				}
			}
			// 沿父运行 -> 接管子运行链追踪末端运行；发现新子运行后先补登记监听再复查，避免丢信号。
			leafRec, chain, chainErr := s.resolveRunChainLeaf(qctx, origRec.RunID)
			if chainErr != nil {
				return nil, nil, mapDispatchGetError(chainErr, origRec.RunID)
			}
			if leafRec.RunID != origRec.RunID {
				for _, cid := range chain {
					watchRun(cid)
				}
				// 补登记后再复查一次末端运行，消除「发现子运行后立即完成」的竞态窗口。
				if refreshedLeaf, refreshedChain, refErr := s.resolveRunChainLeaf(qctx, leafRec.RunID); refErr == nil {
					for _, cid := range refreshedChain {
						watchRun(cid)
					}
					leafRec = refreshedLeaf
				}
				if workspacePath != "" {
					if wsErr := checkWorkspaceScope(workspacePath, leafRec.WorkspacePath); wsErr != nil {
						return nil, nil, wsErr
					}
				}
				if scope.sessionID != "" {
					if sessErr := checkTaskSessionScope(scope.sessionID, leafRec); sessErr != nil {
						return nil, nil, sessErr
					}
				}
			}
			if _, dup := seenLeaf[leafRec.RunID]; dup {
				continue
			}
			seenLeaf[leafRec.RunID] = struct{}{}

			takeover := parseTakeoverState(leafRec.Metadata)
			pendingTakeover := !api.TaskStatusActive(leafRec.Status) && takeover.Status == takeoverStatusPending
			if pendingTakeover && !s.isTakeoverInFlight(leafRec.RunID) && !s.isStopping() &&
				takeover.RequestedAt > 0 && time.Now().UnixMilli()-takeover.RequestedAt >= 2000 {
				// 兜底自愈：若待接管状态滞留且内存中无在途协程，触发一次幂等接管以免等待方挂死。
				req := taskRetryRequest{
					WorkspacePath: leafRec.WorkspacePath,
					ParentRunID:   leafRec.RunID,
					trigger:       takeover.Trigger,
					reviewID:      takeover.ReviewID,
				}
				if req.trigger == "" {
					req.trigger = retryTriggerRecovery
				}
				s.launchAutoTakeover(req)
			}

			if !api.TaskStatusActive(leafRec.Status) && !pendingTakeover {
				var resultJSON json.RawMessage
				if includeResult {
					resultJSON = readResultJSON(leafRec.ResultPath)
				}
				item := toTaskRecord(leafRec, resultJSON, false)
				s.attachTaskLineage(qctx, &item)
				completed = append(completed, item)
			} else {
				item := toTaskRecord(leafRec, nil, false)
				s.attachTaskLineage(qctx, &item)
				pending = append(pending, item)
			}
		}
		return completed, pending, nil
	}

	completed, pending, err := inspect(ctx)
	if err != nil {
		return api.TaskWaitResult{}, err
	}
	if waitSatisfied(mode, completed, pending) {
		return api.TaskWaitResult{
			Mode:      mode,
			Completed: completed,
			Pending:   pending,
		}, nil
	}

	// 进入阻塞等待前先做一次即时活性核对（如任务已处于等人工审批/提问，或句柄已失联），
	// 避免白等一个巡检周期。
	if reason := s.probePendingTasks(ctx, pending, stallTimeout); reason != "" {
		return api.TaskWaitResult{
			Mode:        mode,
			Completed:   completed,
			Pending:     pending,
			Stalled:     true,
			ProbeReason: reason,
		}, nil
	}

	var (
		timer     *time.Timer
		timeoutCh <-chan time.Time
	)
	if timeout > 0 {
		timer = time.NewTimer(timeout)
		defer timer.Stop()
		timeoutCh = timer.C
	}

	probeTicker := time.NewTicker(taskWaitProbeInterval)
	defer probeTicker.Stop()

	for {
		select {
		case <-waiter.sig:
			completed, pending, err = inspect(ctx)
			if err != nil {
				return api.TaskWaitResult{}, err
			}
			if waitSatisfied(mode, completed, pending) {
				return api.TaskWaitResult{
					Mode:      mode,
					Completed: completed,
					Pending:   pending,
				}, nil
			}
			if reason := s.probePendingTasks(ctx, pending, stallTimeout); reason != "" {
				return api.TaskWaitResult{
					Mode:        mode,
					Completed:   completed,
					Pending:     pending,
					Stalled:     true,
					ProbeReason: reason,
				}, nil
			}
		case <-probeTicker.C:
			completed, pending, err = inspect(ctx)
			if err != nil {
				return api.TaskWaitResult{}, err
			}
			if waitSatisfied(mode, completed, pending) {
				return api.TaskWaitResult{
					Mode:      mode,
					Completed: completed,
					Pending:   pending,
				}, nil
			}
			if reason := s.probePendingTasks(ctx, pending, stallTimeout); reason != "" {
				return api.TaskWaitResult{
					Mode:        mode,
					Completed:   completed,
					Pending:     pending,
					Stalled:     true,
					ProbeReason: reason,
				}, nil
			}
		case <-timeoutCh:
			// 限时到达后再复查一次，若恰好已有任务在边界完成，按已完成结果返回，不丢回执。
			completed, pending, err = inspect(context.WithoutCancel(ctx))
			if err != nil {
				return api.TaskWaitResult{}, err
			}
			s.attachHealthSnapshots(pending)
			return api.TaskWaitResult{
				Mode:      mode,
				Completed: completed,
				Pending:   pending,
				TimedOut:  !waitSatisfied(mode, completed, pending),
			}, nil
		case <-ctx.Done():
			return api.TaskWaitResult{}, ctx.Err()
		case <-s.stopCh:
			completed, pending, err = inspect(context.Background())
			if err != nil {
				return api.TaskWaitResult{}, err
			}
			if waitSatisfied(mode, completed, pending) {
				return api.TaskWaitResult{
					Mode:      mode,
					Completed: completed,
					Pending:   pending,
				}, nil
			}
			return api.TaskWaitResult{}, rpc.InternalError("服务正在关闭，等待已终止")
		}
	}
}

// runStatus 查询一条下发记录；wait 为 true 时复用 waitTasks 阻塞到任务进入终态。
// ctx 结束时放弃等待并返回当前快照，不把等待取消上报为任务失败，也不取消目标任务。
func (s *dispatchService) runStatus(ctx context.Context, runID string, wait bool) (dispatchStatusResult, error) {
	id := strings.TrimSpace(runID)
	if id == "" {
		return dispatchStatusResult{}, rpc.InvalidParams("runId 不能为空")
	}
	if !wait {
		rec, err := s.d.dispatches.Get(ctx, id)
		if err != nil {
			return dispatchStatusResult{}, mapDispatchGetError(err, id)
		}
		return dispatchStatusResult{
			Record: toDispatchRecord(rec, readResultJSON(rec.ResultPath)),
			Final:  !api.TaskStatusActive(rec.Status),
		}, nil
	}

	waitRes, err := s.waitTasks(ctx, api.TaskWaitParams{
		RunID: id,
		Mode:  api.TaskWaitModeAll,
	}, taskWaitScope{requireWorkspace: false})
	if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return dispatchStatusResult{}, err
	}

	targetID := id
	if len(waitRes.Completed) > 0 {
		targetID = waitRes.Completed[0].RunID
	} else if len(waitRes.Pending) > 0 {
		targetID = waitRes.Pending[0].RunID
	} else if leaf, _, leafErr := s.resolveRunChainLeaf(context.Background(), id); leafErr == nil {
		targetID = leaf.RunID
	}

	rec, getErr := s.d.dispatches.Get(context.Background(), targetID)
	if getErr != nil {
		return dispatchStatusResult{}, mapDispatchGetError(getErr, targetID)
	}
	out, decErr := s.dispatchWithDecision(context.Background(), rec)
	if decErr != nil {
		out = toDispatchRecord(rec, readResultJSON(rec.ResultPath))
	} else {
		s.attachDispatchReview(context.Background(), &out)
	}
	takeover := parseTakeoverState(rec.Metadata)
	return dispatchStatusResult{
		Record: out,
		Final:  !api.TaskStatusActive(rec.Status) && takeover.Status != takeoverStatusPending,
	}, nil
}

// waitSatisfied 按等待模式判断当前已完成与未完成集合是否满足返回条件。
func waitSatisfied(mode string, completed, pending []api.TaskRecord) bool {
	switch mode {
	case api.TaskWaitModeAny:
		return len(completed) > 0
	default:
		return len(pending) == 0
	}
}

// normalizeWaitRunIDs 校验并合并 runId 与 runIds，限制集合规模并按首次出现顺序去重。
func normalizeWaitRunIDs(runID string, runIDs []string) ([]string, error) {
	rawCount := len(runIDs)
	single := strings.TrimSpace(runID)
	if single != "" {
		rawCount++
	}
	if rawCount == 0 {
		return nil, rpc.InvalidParams("runId 与 runIds 至少提供一个")
	}
	if rawCount > api.TaskMaxWaitRunIDs {
		return nil, rpc.InvalidParams(fmt.Sprintf("单次等待任务数不能超过 %d，实际为 %d", api.TaskMaxWaitRunIDs, rawCount))
	}

	seen := make(map[string]struct{}, rawCount)
	out := make([]string, 0, rawCount)
	add := func(id string) {
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	if single != "" {
		add(single)
	}
	for _, raw := range runIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, rpc.InvalidParams("runIds 中包含空的 runId")
		}
		add(id)
	}
	return out, nil
}

// normalizeWaitMode 校验并归一化等待模式；空串默认为 all。
func normalizeWaitMode(mode string) (string, error) {
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "", api.TaskWaitModeAll:
		return api.TaskWaitModeAll, nil
	case api.TaskWaitModeAny:
		return api.TaskWaitModeAny, nil
	default:
		return "", rpc.InvalidParams(fmt.Sprintf("mode 只接受 all 或 any，实际为 %q", mode))
	}
}

// normalizeWaitTimeout 校验等待限时秒数。
func normalizeWaitTimeout(timeoutSec int) (time.Duration, error) {
	if timeoutSec < 0 || timeoutSec > api.TaskMaxWaitTimeoutSec {
		return 0, rpc.InvalidParams(fmt.Sprintf("timeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxWaitTimeoutSec, timeoutSec))
	}
	return time.Duration(timeoutSec) * time.Second, nil
}

func normalizeStallTimeout(stallSec *int) (time.Duration, error) {
	if stallSec == nil {
		return time.Duration(api.TaskDefaultStallTimeoutSec) * time.Second, nil
	}
	if *stallSec < 0 || *stallSec > api.TaskMaxWaitTimeoutSec {
		return 0, rpc.InvalidParams(fmt.Sprintf("stallTimeoutSec 须在 0..%d 之间，实际为 %d", api.TaskMaxWaitTimeoutSec, *stallSec))
	}
	return time.Duration(*stallSec) * time.Second, nil
}

// probePendingTasks 逐条评估未完成任务的活性，填入 rec.Health；
// 任一条命中 orphaned、waiting_input 或 stalled 时返回对应原因，驱动 task.wait 提前返回。
func (s *dispatchService) probePendingTasks(ctx context.Context, pending []api.TaskRecord, stallTimeout time.Duration) string {
	triggerReason := ""
	for i := range pending {
		health := s.probeSingleTask(ctx, pending[i], stallTimeout)
		pending[i].Health = &health
		if triggerReason == "" {
			switch health.State {
			case api.TaskHealthOrphaned, api.TaskHealthWaitingInput, api.TaskHealthStalled:
				triggerReason = health.State
			}
		}
	}
	return triggerReason
}

// attachHealthSnapshots 为超时返回时的 pending 任务补充轻量活性快照（不做阻塞式 CPU 采样）。
func (s *dispatchService) attachHealthSnapshots(pending []api.TaskRecord) {
	for i := range pending {
		h := s.probeSingleTask(context.Background(), pending[i], 0)
		pending[i].Health = &h
	}
}

func (s *dispatchService) probeSingleTask(ctx context.Context, rec api.TaskRecord, stallTimeout time.Duration) api.TaskHealth {
	if !api.TaskStatusActive(rec.Status) && parseTakeoverState(string(rec.Metadata)).Status == takeoverStatusPending {
		return api.TaskHealth{
			State:  api.TaskHealthQueued,
			Phase:  "takeover_pending",
			Detail: "前序运行已结束，正在按策略执行自动接管与重选",
		}
	}
	if rec.Status == store.DispatchStatusQueued {
		return api.TaskHealth{
			State:  api.TaskHealthQueued,
			Phase:  "queued",
			Detail: "任务排队中，等待前序任务释放并发名额",
		}
	}

	s.mu.Lock()
	run := s.runs[rec.RunID]
	s.mu.Unlock()
	if run == nil {
		detail := "数据库状态仍为运行中，但服务内存中已无执行句柄（可能已异常终止或写回失败）"
		if childRec, _, exists, _ := s.findExistingChildRun(ctx, rec.RunID); exists {
			detail += fmt.Sprintf("；已存在接管运行 %s（%s）", childRec.RunID, childRec.Status)
		}
		return api.TaskHealth{
			State:  api.TaskHealthOrphaned,
			Phase:  "orphaned",
			Detail: detail,
		}
	}

	now := time.Now()
	lastAct, snippet, handle, extProbe, nextProbeAt := run.activitySnapshot()
	idle := now.Sub(lastAct)
	if idle < 0 {
		idle = 0
	}
	idleSec := int(idle / time.Second)

	// 1. 内置 self 执行器：直接基于内部运行状态机精准判断。
	if handle != nil && handle.run != nil {
		pendingStatus := handle.run.pendingStatus()
		if pendingStatus == store.SessionStatusWaitingApproval {
			return api.TaskHealth{
				State:          api.TaskHealthWaitingInput,
				Phase:          "waiting_approval",
				IdleSec:        idleSec,
				LastLogSnippet: snippet,
				Detail:         "self 任务正在等待人工审批，需要用户处理后才能继续",
			}
		}
		if pendingStatus == store.SessionStatusWaitingInput {
			health := api.TaskHealth{
				State:          api.TaskHealthWaitingInput,
				Phase:          "waiting_question",
				IdleSec:        idleSec,
				LastLogSnippet: snippet,
				Detail:         "self 任务正在等待人工回答提问，可调用 task_answer 按 requestId 直接作答，或在桌面端处理后继续",
			}
			if _, questions := handle.run.pending(); len(questions) > 0 {
				q := questions[0]
				health.Question = &q
			}
			return health
		}

		phase := "running"
		toolName := ""
		var lastStream time.Time
		handle.run.mu.Lock()
		runner := handle.run.runner
		handle.run.mu.Unlock()
		if runner != nil {
			phase, toolName, _, lastStream = runner.RuntimePhase()
		}
		phaseLabel := phase
		if phase == core.PhaseToolRunning && toolName != "" {
			phaseLabel = phase + ":" + toolName
		}

		// 流式接收阶段：若超过流僵死阈值（min(stallTimeout, 120s)）无任何流事件到达，直接判流僵死。
		if stallTimeout > 0 && phase == core.PhaseLLMStreaming && !lastStream.IsZero() {
			streamLimit := taskSelfStreamStallThreshold
			if stallTimeout < streamLimit {
				streamLimit = stallTimeout
			}
			if streamIdle := now.Sub(lastStream); streamIdle >= streamLimit {
				return api.TaskHealth{
					State:          api.TaskHealthStalled,
					Phase:          phaseLabel,
					IdleSec:        int(streamIdle / time.Second),
					LastLogSnippet: snippet,
					Detail:         fmt.Sprintf("self 任务处于流式接收阶段，已连续 %d 秒未收到任何流式数据，疑似连接僵死", int(streamIdle/time.Second)),
				}
			}
		}
		// 其他阶段（如工具执行/等待模型响应）超过静默阈值时报告疑似卡死。
		if stallTimeout > 0 && idle >= stallTimeout {
			return api.TaskHealth{
				State:          api.TaskHealthStalled,
				Phase:          phaseLabel,
				IdleSec:        idleSec,
				LastLogSnippet: snippet,
				Detail:         fmt.Sprintf("self 任务在阶段 %s 下已连续 %d 秒无活动", phaseLabel, idleSec),
			}
		}
		return api.TaskHealth{
			State:          api.TaskHealthActive,
			Phase:          phaseLabel,
			IdleSec:        idleSec,
			LastLogSnippet: snippet,
		}
	}

	// 2. 外部执行器（含 agy-wsl / agy / codex / claude）：
	// 未达静默阈值直接判活跃；达到静默阈值后，复核进程存活与 CPU 活跃度再做判定。
	if stallTimeout > 0 && idle >= stallTimeout && (nextProbeAt.IsZero() || !now.Before(nextProbeAt)) {
		if extProbe != nil {
			res := extProbe(ctx)
			alive := res.Alive
			cpuActive := res.CPUActive
			if !res.Alive {
				detail := "外部执行器进程树已退出但任务尚未收尾：" + res.Detail
				if childRec, _, exists, _ := s.findExistingChildRun(ctx, rec.RunID); exists {
					detail += fmt.Sprintf("；已存在接管运行 %s（%s）", childRec.RunID, childRec.Status)
				}
				return api.TaskHealth{
					State:          api.TaskHealthOrphaned,
					Phase:          "exited",
					IdleSec:        idleSec,
					ProcessAlive:   &alive,
					LastLogSnippet: snippet,
					Detail:         detail,
				}
			}
			if res.CPUActive {
				// 进程树仍在消耗 CPU（例如长编译/打包/测试），不算卡死，顺延下一个静默窗口后再复核。
				run.deferNextProbe(now.Add(stallTimeout))
				return api.TaskHealth{
					State:          api.TaskHealthActive,
					Phase:          "running_cpu_active",
					IdleSec:        idleSec,
					ProcessAlive:   &alive,
					CPUActive:      &cpuActive,
					LastLogSnippet: snippet,
					Detail:         "静默复核确认进程仍在活跃工作：" + res.Detail,
				}
			}
			return api.TaskHealth{
				State:          api.TaskHealthStalled,
				Phase:          "stalled",
				IdleSec:        idleSec,
				ProcessAlive:   &alive,
				CPUActive:      &cpuActive,
				LastLogSnippet: snippet,
				Detail:         fmt.Sprintf("已连续 %d 秒无输出且采样期间 CPU 无活跃：%s", idleSec, res.Detail),
			}
		}
		return api.TaskHealth{
			State:          api.TaskHealthStalled,
			Phase:          "stalled",
			IdleSec:        idleSec,
			LastLogSnippet: snippet,
			Detail:         fmt.Sprintf("已连续 %d 秒无执行器输出（无可用进程探针）", idleSec),
		}
	}

	return api.TaskHealth{
		State:          api.TaskHealthActive,
		Phase:          "running",
		IdleSec:        idleSec,
		LastLogSnippet: snippet,
	}
}

// resolveWaitWorkspace 归一化等待绑定的工作区；作用域已绑定工作区时拒绝请求体篡改。
func resolveWaitWorkspace(requested string, scope taskWaitScope) (string, error) {
	bound := strings.TrimSpace(scope.workspacePath)
	req := strings.TrimSpace(requested)
	if bound != "" {
		normBound, err := store.NormalizePath(bound)
		if err != nil {
			return "", rpc.InvalidParams(err.Error())
		}
		if req != "" {
			normReq, reqErr := store.NormalizePath(req)
			if reqErr != nil {
				return "", rpc.InvalidParams(reqErr.Error())
			}
			if !strings.EqualFold(normBound, normReq) {
				return "", rpc.InvalidParams("工作区与当前绑定范围不一致，拒绝跨工作区等待")
			}
		}
		return normBound, nil
	}
	if req == "" {
		if scope.requireWorkspace {
			return "", rpc.InvalidParams("workspacePath 不能为空")
		}
		return "", nil
	}
	normReq, err := store.NormalizePath(req)
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	return normReq, nil
}

// attachTaskLineage 为 task.wait 返回的记录补充任务归属、接力链、选型快照与最新有效评价。
func (s *dispatchService) attachTaskLineage(ctx context.Context, item *api.TaskRecord) {
	if s.d == nil || s.d.db == nil || item == nil || item.RunID == "" {
		return
	}
	if frozen, err := s.readSelection(ctx, item.RunID); err == nil {
		item.TaskUID = frozen.TaskUID
		item.TaskKind = frozen.TaskKind
		item.TaskID = item.SliceID
		item.ParentRunID = frozen.ParentRunID
		item.Attempt = frozen.Attempt
		item.SelectionMode = frozen.SelectionMode
		if frozen.Selected != nil {
			item.Decision = &frozen.SelectionDecisionSnapshot
			item.ModelFamily = frozen.Selected.ModelFamily
			item.ModelVersion = frozen.Selected.Version
		}
	}
	s.attachTaskReview(ctx, item)
}
