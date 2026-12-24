// 宿主级定时任务管理引擎：启动恢复、串行化读写、原子编辑、变更通知与归档准入。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/index.ts
//（MIT License, Copyright (c) 2026 DeepSeek）。

package schedule

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/schedule/rules"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// Engine 是宿主级定时任务服务，负责管理接口、变更通知并驱动 Runtime 调度投递。
// 读操作与管理写操作均不激活冷会话，只有真实投递与重启恢复才激活或新建目标会话。
type Engine struct {
	repo         store.ScheduleRepo
	host         Host
	limits       RuntimeLimits
	logger       *slog.Logger
	now          func() time.Time
	onChanged    func()
	newID        func(prefix string) string
	newMessageID func() string

	fifo    *fifoSerializer
	notices *noticeQueue

	mu       sync.RWMutex
	started  bool
	stopping bool
	tasks    map[string]store.ScheduleTask
	runtime  *Runtime
}

// NewEngine 构造定时任务管理引擎；构造阶段仅校验配置，不执行 I/O 或启动定时器。
func NewEngine(repo store.ScheduleRepo, host Host, cfg Config) (*Engine, error) {
	if repo == nil {
		return nil, errors.New("schedule: nil ScheduleRepo")
	}
	limits, err := ValidateConfig(cfg)
	if err != nil {
		return nil, err
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	newID := cfg.NewID
	if newID == nil {
		newID = func(prefix string) string { return prefix + "-" + newUUID() }
	}
	newMessageID := cfg.NewMessageID
	if newMessageID == nil {
		newMessageID = newUUID
	}
	return &Engine{
		repo:         repo,
		host:         host,
		limits:       limits,
		logger:       logger,
		now:          now,
		onChanged:    cfg.OnChanged,
		newID:        newID,
		newMessageID: newMessageID,
		fifo:         newFIFOSerializer(),
		notices:      newNoticeQueue(),
		tasks:        make(map[string]store.ScheduleTask),
	}, nil
}

// Start 载入并校验全部持久任务，随后装配并启动单定时器调度运行时。
// 若持久化数据损坏，Start 直接报错且不改写库中数据、不启动定时器。
func (e *Engine) Start(ctx context.Context) error {
	e.mu.Lock()
	if e.started {
		e.mu.Unlock()
		return nil
	}
	if e.stopping {
		e.mu.Unlock()
		return ErrServiceStopping
	}
	e.mu.Unlock()

	loaded, err := loadAndValidateTasks(ctx, e.repo)
	if err != nil {
		return err
	}

	e.mu.Lock()
	if e.stopping {
		e.mu.Unlock()
		return ErrServiceStopping
	}
	e.tasks = loaded
	rt := NewRuntime(
		e.host,
		e.snapshotTasks,
		e.serialize,
		e.commitTask,
		e.emitChanged,
		e.limits,
		e.logger,
		e.now,
		e.newID,
		e.newMessageID,
	)
	e.runtime = rt
	e.started = true
	e.mu.Unlock()

	if ctx.Err() == nil {
		rt.RequestDrive()
	}
	return nil
}

// Close 停止定时器并按顺序排空正在进行的投递、串行管理操作与异步变更通知。
func (e *Engine) Close(ctx context.Context) error {
	e.mu.Lock()
	e.stopping = true
	rt := e.runtime
	e.mu.Unlock()

	e.fifo.stop()

	var firstErr error
	if rt != nil {
		if err := rt.Dispose(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if err := e.fifo.drain(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	if err := e.notices.close(ctx); err != nil && firstErr == nil {
		firstErr = err
	}
	return firstErr
}

// NotifyActivationProviderReady 在宿主的会话激活提供方就绪后调用，唤醒积压的到期任务。
func (e *Engine) NotifyActivationProviderReady() {
	e.mu.RLock()
	rt := e.runtime
	stopping := e.stopping
	e.mu.RUnlock()
	if rt != nil && !stopping {
		rt.RequestDrive()
	}
}

// DeliveryLimits 返回当前生效的新建会话最小投递间隔（秒），不触发会话激活。
func (e *Engine) DeliveryLimits() DeliveryLimits {
	return DeliveryLimits{
		NewSessionIntervalSeconds: int(e.limits.NewSessionInterval / time.Second),
	}
}

// Create 创建一条宿主定时任务；actorSessionID 为发起创建的 Agent 会话标识，人工调用传空串。
func (e *Engine) Create(ctx context.Context, req CreateRequest, actorSessionID string) (CatalogEntry, error) {
	if err := e.ensureStarted(); err != nil {
		return CatalogEntry{}, err
	}
	id := e.newID("schedule")
	now := e.now()
	nowMS := now.UnixMilli()
	record, err := CreateRecord(id, req.Title, req.Prompt, req.Timing, nowMS)
	if err != nil {
		return CatalogEntry{}, err
	}
	targetReq := TargetRequest{Kind: store.ScheduleTargetNewOnce}
	if req.Target != nil {
		targetReq = *req.Target
	}
	target, err := e.resolveTarget(ctx, targetReq)
	if err != nil {
		return CatalogEntry{}, err
	}

	var entry CatalogEntry
	err = e.serialize(ctx, func(txCtx context.Context) error {
		if err := txCtx.Err(); err != nil {
			return err
		}
		if err := e.validateTarget(txCtx, target); err != nil {
			return err
		}
		if err := txCtx.Err(); err != nil {
			return err
		}
		createdAt := rules.FormatInstant(nowMS)
		task := store.ScheduleTask{
			Record:             record,
			Target:             target,
			InvolvedSessionIDs: involvedSessions(actorSessionID, target, nil),
			Status:             store.ScheduleStatusActive,
			CreatedAt:          createdAt,
			UpdatedAt:          createdAt,
			DeliveryHistory: store.ScheduleDeliveryHistory{
				Records:                   []store.ScheduleDeliveryRecord{},
				EarlierRecordsUnavailable: false,
				EarlierRecordsPruned:      false,
			},
		}
		saved, err := e.repo.Create(txCtx, task)
		if err != nil {
			return mapStoreError(err)
		}
		e.setTask(saved)
		e.emitChanged()
		e.requestDrive()
		e.queueNotification(saved, actorSessionID, ChangeCreated)
		entry = e.entry(saved)
		return nil
	})
	return entry, err
}

// List 按原版排序过滤并分页返回宿主级定时任务列表，不激活目标会话。
func (e *Engine) List(ctx context.Context, req ListRequest) (ListResult, error) {
	limit, offset, err := resolveListPage(req)
	if err != nil {
		return ListResult{}, err
	}
	if err := e.ensureStarted(); err != nil {
		return ListResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ListResult{}, err
	}
	all := e.entries()
	filtered := make([]CatalogEntry, 0, len(all))
	for _, item := range all {
		if req.Active != nil && (item.Status == store.ScheduleStatusActive) != *req.Active {
			continue
		}
		filtered = append(filtered, item)
	}
	total := len(filtered)
	var page []CatalogEntry
	if offset >= total {
		page = []CatalogEntry{}
	} else {
		end := offset + limit
		if end > total {
			end = total
		}
		page = slices.Clone(filtered[offset:end])
	}
	return ListResult{
		Items:  page,
		Shown:  len(page),
		Total:  total,
		Limit:  limit,
		Offset: offset,
	}, nil
}

// Catalog 返回全部宿主级定时任务（按活动优先、到期升序排列），不激活目标会话。
func (e *Engine) Catalog(ctx context.Context) ([]CatalogEntry, error) {
	if err := e.ensureStarted(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return e.entries(), nil
}

// View 读取单条定时任务视图，不激活目标会话。
func (e *Engine) View(ctx context.Context, id string) (ViewResult, error) {
	if err := e.ensureStarted(); err != nil {
		return ViewResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ViewResult{}, err
	}
	task, ok := e.getTask(id)
	if !ok {
		return ViewResult{ID: id, Code: CodeScheduleNotFound}, nil
	}
	entry := e.entry(task)
	return ViewResult{ID: id, Entry: &entry}, nil
}

// Edit 原子执行任务更新或删除；expectedUpdatedAt 不一致时返回 CodeScheduleConflict。
func (e *Engine) Edit(ctx context.Context, req EditRequest, actorSessionID string) (EditResult, error) {
	if err := e.ensureStarted(); err != nil {
		return EditResult{}, err
	}
	if req.Action != EditActionUpdate && req.Action != EditActionDelete {
		return EditResult{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("unsupported edit action %q.", req.Action),
		}
	}
	if req.Action == EditActionUpdate && (req.Patch == nil || req.Patch.IsEmpty()) {
		return EditResult{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: "An update patch requires at least one field.",
		}
	}

	var resolvedTarget *store.ScheduleTarget
	if req.Action == EditActionUpdate && req.Patch.Target != nil {
		target, err := e.resolveTarget(ctx, *req.Patch.Target)
		if err != nil {
			return EditResult{}, err
		}
		resolvedTarget = &target
	}

	var result EditResult
	err := e.serialize(ctx, func(txCtx context.Context) error {
		if err := txCtx.Err(); err != nil {
			return err
		}
		current, ok := e.getTask(req.ID)
		if !ok {
			result = EditResult{ID: req.ID, Code: CodeScheduleNotFound}
			return nil
		}
		if !revisionMatches(req.ExpectedUpdatedAt, current.UpdatedAt) {
			result = EditResult{ID: req.ID, Code: CodeScheduleConflict}
			return nil
		}

		var expectedPtr *string
		if current.UpdatedAt != "" {
			v := current.UpdatedAt
			expectedPtr = &v
		}

		if req.Action == EditActionDelete {
			if err := e.repo.Delete(txCtx, req.ID, expectedPtr); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					result = EditResult{ID: req.ID, Code: CodeScheduleNotFound}
					return nil
				}
				if errors.Is(err, store.ErrConflict) {
					result = EditResult{ID: req.ID, Code: CodeScheduleConflict}
					return nil
				}
				return err
			}
			e.deleteTasks(req.ID)
			e.emitChanged()
			e.requestDrive()
			e.queueNotification(current, actorSessionID, ChangeDeleted)
			result = EditResult{ID: req.ID, Deleted: true}
			return nil
		}

		patch := *req.Patch
		effectiveTarget := current.Target
		if resolvedTarget != nil {
			effectiveTarget = *resolvedTarget
		}
		if resolvedTarget != nil || patch.Timing != nil || (patch.Active != nil && *patch.Active) {
			if err := e.validateTarget(txCtx, effectiveTarget); err != nil {
				return err
			}
			if err := txCtx.Err(); err != nil {
				return err
			}
		}

		nextTask, err := revisedTask(current, patch, resolvedTarget, actorSessionID, e.now().UnixMilli())
		if err != nil {
			return err
		}
		saved, err := e.repo.Save(txCtx, nextTask, expectedPtr)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				result = EditResult{ID: req.ID, Code: CodeScheduleNotFound}
				return nil
			}
			if errors.Is(err, store.ErrConflict) {
				result = EditResult{ID: req.ID, Code: CodeScheduleConflict}
				return nil
			}
			return mapStoreError(err)
		}
		e.setTask(saved)
		e.emitChanged()
		e.requestDrive()
		e.queueNotification(saved, actorSessionID, ChangeUpdated)
		entry := e.entry(saved)
		result = EditResult{ID: req.ID, Entry: &entry}
		return nil
	})
	return result, err
}

// Run 手动立即投递一次任务而不移动其计划发生时间；若任务正在执行或处于最小间隔内返回 CodeScheduleExecutionPending。
func (e *Engine) Run(ctx context.Context, id string) (RunResult, error) {
	if err := e.ensureStarted(); err != nil {
		return RunResult{}, err
	}
	e.mu.RLock()
	rt := e.runtime
	e.mu.RUnlock()
	if rt == nil {
		return RunResult{}, errors.New("Schedule runtime is unavailable")
	}
	task, admitted, err := rt.RunNow(ctx, id)
	if err != nil {
		return RunResult{}, err
	}
	if task == nil {
		return RunResult{ID: id, Code: CodeScheduleNotFound}, nil
	}
	if !admitted {
		return RunResult{ID: id, Code: CodeScheduleExecutionPending}, nil
	}
	entry := e.entry(*task)
	return RunResult{ID: id, Entry: &entry}, nil
}

// DeleteInactive 批量删除所有已结束（ended）任务及其投递历史，保留活动和暂停任务。
// 已结束任务不持有定时器义务，因此不重算定时器也不向会话发送变更通知。
func (e *Engine) DeleteInactive(ctx context.Context) (DeleteInactiveResult, error) {
	if err := e.ensureStarted(); err != nil {
		return DeleteInactiveResult{}, err
	}
	var out DeleteInactiveResult
	err := e.serialize(ctx, func(txCtx context.Context) error {
		if err := txCtx.Err(); err != nil {
			return err
		}
		var endedIDs []string
		for _, task := range e.snapshotTasks() {
			if task.Status == store.ScheduleStatusEnded {
				endedIDs = append(endedIDs, task.Record.ID)
			}
		}
		if len(endedIDs) == 0 {
			out = DeleteInactiveResult{Deleted: 0}
			return nil
		}
		deleted, err := e.repo.DeleteEnded(txCtx)
		if err != nil {
			// 批量删除失败时状态可能不确定，通知观察者重新拉取目录。
			e.emitChanged()
			return fmt.Errorf("schedule ended-task removal failed: %w", err)
		}
		e.deleteTasks(endedIDs...)
		e.emitChanged()
		out = DeleteInactiveResult{Deleted: deleted}
		return nil
	})
	return out, err
}

// SessionActivity 返回仍指向指定会话的活动任务摘要，供工作区归档准入检查使用。
func (e *Engine) SessionActivity(ctx context.Context, sessionID string) ([]SessionActivityItem, error) {
	if err := e.ensureStarted(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	active := e.activeSessionTasks(sessionID)
	items := make([]SessionActivityItem, len(active))
	for i, task := range active {
		items[i] = SessionActivityItem{ID: task.Record.ID, Label: task.Record.Title}
	}
	return items, nil
}

// StopSessionTasks 在串行队列内移除所有投递到指定会话的活动任务并广播删除通知，供工作区归档停止调用。
func (e *Engine) StopSessionTasks(ctx context.Context, sessionID string) error {
	if err := e.ensureStarted(); err != nil {
		return err
	}
	return e.serialize(ctx, func(txCtx context.Context) error {
		if err := txCtx.Err(); err != nil {
			return err
		}
		active := e.activeSessionTasks(sessionID)
		if len(active) == 0 {
			return nil
		}
		var removed []store.ScheduleTask
		for _, task := range active {
			if err := e.repo.Delete(txCtx, task.Record.ID, nil); err != nil && !errors.Is(err, store.ErrNotFound) {
				e.emitChanged()
				if len(removed) > 0 {
					e.requestDrive()
				}
				return fmt.Errorf("schedule stop failed: %w", err)
			}
			e.deleteTasks(task.Record.ID)
			removed = append(removed, task)
		}
		e.emitChanged()
		e.requestDrive()
		for _, task := range removed {
			e.queueNotification(task, sessionID, ChangeDeleted)
		}
		return nil
	})
}

// LinkImportedAutomation 透传建立迁移导入自动化草稿与定时任务的关联映射。
func (e *Engine) LinkImportedAutomation(ctx context.Context, importedID, taskID string) (store.ScheduleImportLink, error) {
	if err := e.ensureStarted(); err != nil {
		return store.ScheduleImportLink{}, err
	}
	link, err := e.repo.LinkImportedAutomation(ctx, importedID, taskID)
	if err != nil {
		return store.ScheduleImportLink{}, mapStoreError(err)
	}
	return link, nil
}

// ImportedAutomationLink 透传读取迁移导入自动化草稿与定时任务的关联映射。
func (e *Engine) ImportedAutomationLink(ctx context.Context, importedID string) (store.ScheduleImportLink, error) {
	if err := e.ensureStarted(); err != nil {
		return store.ScheduleImportLink{}, err
	}
	return e.repo.ImportedAutomationLink(ctx, importedID)
}

func (e *Engine) ensureStarted() error {
	e.mu.RLock()
	started := e.started
	stopping := e.stopping
	e.mu.RUnlock()
	if stopping {
		return ErrServiceStopping
	}
	if !started {
		return errors.New("schedule: engine is not started")
	}
	return nil
}

func (e *Engine) snapshotTasks() []store.ScheduleTask {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]store.ScheduleTask, 0, len(e.tasks))
	for _, task := range e.tasks {
		out = append(out, CloneTask(task))
	}
	return out
}

func (e *Engine) getTask(id string) (store.ScheduleTask, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	task, ok := e.tasks[id]
	if !ok {
		return store.ScheduleTask{}, false
	}
	return CloneTask(task), true
}

func (e *Engine) setTask(task store.ScheduleTask) {
	e.mu.Lock()
	e.tasks[task.Record.ID] = CloneTask(task)
	e.mu.Unlock()
}

func (e *Engine) deleteTasks(ids ...string) {
	e.mu.Lock()
	for _, id := range ids {
		delete(e.tasks, id)
	}
	e.mu.Unlock()
}

func (e *Engine) commitTask(ctx context.Context, task store.ScheduleTask) error {
	saved, err := e.repo.Save(ctx, task, nil)
	if err != nil {
		return mapStoreError(err)
	}
	e.setTask(saved)
	e.emitChanged()
	return nil
}

func (e *Engine) requestDrive() {
	e.mu.RLock()
	rt := e.runtime
	e.mu.RUnlock()
	if rt != nil {
		rt.RequestDrive()
	}
}

func (e *Engine) activeSessionTasks(sessionID string) []store.ScheduleTask {
	all := e.snapshotTasks()
	var active []store.ScheduleTask
	for _, task := range all {
		if task.Status == store.ScheduleStatusActive &&
			task.Target.Kind != store.ScheduleTargetNew &&
			task.Target.SessionID == sessionID {
			active = append(active, task)
		}
	}
	return active
}

func (e *Engine) entries() []CatalogEntry {
	all := e.snapshotTasks()
	out := make([]CatalogEntry, len(all))
	for i, task := range all {
		out[i] = e.entry(task)
	}
	slices.SortFunc(out, CompareEntries)
	return out
}

func (e *Engine) entry(task store.ScheduleTask) CatalogEntry {
	e.mu.RLock()
	rt := e.runtime
	e.mu.RUnlock()

	var (
		execActive bool
		floorEndAt string
	)
	if rt != nil {
		execActive = rt.IsExecutionActive(task.Record.ID)
		if endMS, ok := rt.DeliveryFloorEnd(task); ok {
			floorEndAt = rules.FormatInstant(endMS)
		}
	}
	var last *store.ScheduleDeliveryReceipt
	if task.LastDelivery != nil {
		cp := *task.LastDelivery
		last = &cp
	}
	return CatalogEntry{
		Record:              CloneRecord(task.Record),
		Target:              CloneTarget(task.Target),
		InvolvedSessionIDs:  slices.Clone(task.InvolvedSessionIDs),
		Status:              task.Status,
		CreatedAt:           task.CreatedAt,
		UpdatedAt:           task.UpdatedAt,
		ExecutionActive:     execActive,
		DeliveryFloorEndsAt: floorEndAt,
		LastDelivery:        last,
	}
}

func (e *Engine) emitChanged() {
	if e.onChanged == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.logger.Warn(fmt.Sprintf("schedule: schedule/changed listener failed: %v", r))
		}
	}()
	e.onChanged()
}

func (e *Engine) resolveTarget(ctx context.Context, req TargetRequest) (store.ScheduleTarget, error) {
	switch req.Kind {
	case store.ScheduleTargetSession:
		if req.SessionID == "" || strings.TrimSpace(req.SessionID) != req.SessionID {
			return store.ScheduleTarget{}, &InputError{
				Code:    ErrCodeInvalidRule,
				Message: "target.sessionId must be a non-empty string without surrounding whitespace.",
			}
		}
		if req.Create != nil {
			return store.ScheduleTarget{}, &InputError{
				Code:    ErrCodeInvalidRule,
				Message: "session target must not specify create options.",
			}
		}
		target := store.ScheduleTarget{Kind: store.ScheduleTargetSession, SessionID: req.SessionID}
		if err := e.validateTarget(ctx, target); err != nil {
			return store.ScheduleTarget{}, err
		}
		return target, nil
	case store.ScheduleTargetNewOnce:
		if err := e.requireSessionCreation(); err != nil {
			return store.ScheduleTarget{}, err
		}
		spec, err := parseCreateSpec(req.Create)
		if err != nil {
			return store.ScheduleTarget{}, err
		}
		return store.ScheduleTarget{
			Kind:      store.ScheduleTargetNewOnce,
			SessionID: e.newID("session"),
			Create:    spec,
		}, nil
	case store.ScheduleTargetNew:
		if err := e.requireSessionCreation(); err != nil {
			return store.ScheduleTarget{}, err
		}
		spec, err := parseCreateSpec(req.Create)
		if err != nil {
			return store.ScheduleTarget{}, err
		}
		return store.ScheduleTarget{
			Kind:   store.ScheduleTargetNew,
			Create: spec,
		}, nil
	default:
		return store.ScheduleTarget{}, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("schedule: unknown target %q", req.Kind),
		}
	}
}

func (e *Engine) validateTarget(ctx context.Context, target store.ScheduleTarget) error {
	if target.Kind == store.ScheduleTargetNew {
		return e.requireSessionCreation()
	}
	if e.host != nil && e.host.IsSessionArchived(target.SessionID) {
		return &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("target Session %q is archived.", target.SessionID),
		}
	}
	if e.host != nil {
		if agent, ok := e.host.GetLiveAgent(target.SessionID); ok {
			if agent.DelegationDepth() > 0 {
				return &InputError{Code: ErrCodeSubagentSession, Message: SubagentSessionRefusal}
			}
			return nil
		}
	}
	if e.host == nil {
		if target.Kind == store.ScheduleTargetNewOnce {
			return e.requireSessionCreation()
		}
		return &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("target Session %q does not exist.", target.SessionID),
		}
	}
	info, err := e.host.StatSession(ctx, target.SessionID)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("target Session %q does not exist or cannot be inspected.", target.SessionID),
			Cause:   err,
		}
	}
	if info == nil {
		if target.Kind == store.ScheduleTargetNewOnce {
			return e.requireSessionCreation()
		}
		return &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("target Session %q does not exist.", target.SessionID),
		}
	}
	if info.DelegationDepth > 0 {
		return &InputError{Code: ErrCodeSubagentSession, Message: SubagentSessionRefusal}
	}
	return nil
}

func (e *Engine) requireSessionCreation() error {
	if e.host == nil || !e.host.CanCreateSession() {
		return &InputError{
			Code:    ErrCodeInvalidRule,
			Message: "This Host cannot create Sessions; choose an existing Session target.",
		}
	}
	return nil
}

func (e *Engine) queueNotification(task store.ScheduleTask, actorSessionID string, change ChangeKind) {
	snapshot := CloneTask(task)
	e.notices.enqueue(func() {
		e.notify(snapshot, actorSessionID, change)
	})
}

func (e *Engine) notify(task store.ScheduleTask, actorSessionID string, change ChangeKind) {
	if e.host == nil {
		return
	}
	text := RenderChangeNotice(change, task.Record.ID, task.Record.Title)
	for _, sessionID := range task.InvolvedSessionIDs {
		if sessionID == actorSessionID {
			continue
		}
		agent, ok := e.host.GetLiveAgent(sessionID)
		if !ok {
			continue
		}
		needsFlush := agent.Status() == AgentStatusIdle
		msg := ScheduleMessage{
			ID:         e.newMessageID(),
			Text:       text,
			SourceKind: MessageSourceSchedule,
		}
		if err := agent.Inject(msg); err != nil {
			e.logger.Warn(fmt.Sprintf("schedule: could not notify Session %q: %v", sessionID, err))
			continue
		}
		// 运行中的会话会自行落盘注入消息，仅在空闲会话时显式 flush 以避免管理写依赖模型延迟。
		if needsFlush {
			flushed, err := agent.Flush(context.Background())
			if err != nil {
				e.logger.Warn(fmt.Sprintf("schedule: could not notify Session %q: %v", sessionID, err))
			} else if !flushed {
				e.logger.Warn(fmt.Sprintf("schedule: could not notify Session %q: Session persistence did not acknowledge the schedule notice", sessionID))
			}
		}
	}
}

func (e *Engine) serialize(ctx context.Context, work func(context.Context) error) error {
	return e.fifo.do(ctx, work)
}

func resolveListPage(req ListRequest) (int, int, error) {
	limit := DefaultListLimit
	if req.Limit != nil {
		limit = *req.Limit
	}
	offset := 0
	if req.Offset != nil {
		offset = *req.Offset
	}
	if limit < 1 || limit > MaxListLimit || offset < 0 {
		return 0, 0, &InputError{
			Code:    ErrCodeInvalidRule,
			Message: fmt.Sprintf("limit must be 1-%d and offset must be a non-negative integer.", MaxListLimit),
		}
	}
	return limit, offset, nil
}

func parseCreateSpec(spec *SessionCreateSpecInput) (store.ScheduleSessionCreateSpec, error) {
	if spec == nil {
		return store.ScheduleSessionCreateSpec{}, nil
	}
	var out store.ScheduleSessionCreateSpec
	if spec.Cwd != nil {
		if *spec.Cwd == "" || strings.TrimSpace(*spec.Cwd) != *spec.Cwd {
			return store.ScheduleSessionCreateSpec{}, &InputError{
				Code:    ErrCodeInvalidRule,
				Message: "target create cwd and agentPreset must be non-empty when present.",
			}
		}
		out.Cwd = *spec.Cwd
	}
	if spec.AgentPreset != nil {
		if *spec.AgentPreset == "" || strings.TrimSpace(*spec.AgentPreset) != *spec.AgentPreset {
			return store.ScheduleSessionCreateSpec{}, &InputError{
				Code:    ErrCodeInvalidRule,
				Message: "target create cwd and agentPreset must be non-empty when present.",
			}
		}
		out.AgentPreset = *spec.AgentPreset
	}
	return out, nil
}

func involvedSessions(actorSessionID string, target store.ScheduleTarget, previous []string) []string {
	out := make([]string, 0, len(previous)+2)
	add := func(id string) {
		if id == "" || slices.Contains(out, id) {
			return
		}
		out = append(out, id)
	}
	for _, id := range previous {
		add(id)
	}
	add(actorSessionID)
	if target.Kind != store.ScheduleTargetNew {
		add(target.SessionID)
	}
	return out
}

// revisedAt 确保每次变更的 updatedAt 严格晚于已有修订，防止同毫秒写入或时钟回拨绕过乐观锁。
func revisedAt(task store.ScheduleTask, nowMS int64) string {
	ts := nowMS
	if task.UpdatedAt != "" {
		if prev, err := rules.ParseInstant(task.UpdatedAt); err == nil && prev+1 > ts {
			ts = prev + 1
		}
	}
	return rules.FormatInstant(ts)
}

func revisedTask(
	current store.ScheduleTask,
	patch Patch,
	target *store.ScheduleTarget,
	actorSessionID string,
	nowMS int64,
) (store.ScheduleTask, error) {
	nextTarget := current.Target
	if target != nil {
		nextTarget = *target
	}
	resume := patch.Active != nil && *patch.Active
	record, err := UpdateRecord(current.Record, patch, nowMS, resume)
	if err != nil {
		return store.ScheduleTask{}, err
	}
	changedRule := !recordRuleEqual(record, current.Record)
	retargeted := target != nil && nextTarget != current.Target

	status := current.Status
	if patch.Active != nil && !*patch.Active {
		status = store.ScheduleStatusPaused
	} else if resume || (changedRule && current.Status == store.ScheduleStatusEnded) {
		status = store.ScheduleStatusActive
	}

	out := CloneTask(current)
	out.Record = record
	out.Target = nextTarget
	out.InvolvedSessionIDs = involvedSessions(actorSessionID, nextTarget, current.InvolvedSessionIDs)
	out.Status = status
	out.UpdatedAt = revisedAt(current, nowMS)
	if changedRule || retargeted {
		out.PendingDelivery = nil
	}
	return out, nil
}

func recordRuleEqual(a, b store.ScheduleRecord) bool {
	return a.ID == b.ID &&
		a.Kind == b.Kind &&
		a.AfterSeconds == b.AfterSeconds &&
		a.EverySeconds == b.EverySeconds &&
		a.Time == b.Time &&
		a.TimeZone == b.TimeZone &&
		slices.Equal(a.Weekdays, b.Weekdays) &&
		a.Expression == b.Expression &&
		a.RRule == b.RRule &&
		a.ScheduledAt == b.ScheduledAt
}

func revisionMatches(expected RevisionCheck, currentUpdatedAt string) bool {
	if !expected.Present {
		return true
	}
	if expected.Value == nil {
		return currentUpdatedAt == ""
	}
	return currentUpdatedAt == *expected.Value
}

func mapStoreError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrScheduleInput) {
		return &InputError{Code: ErrCodeInvalidRule, Message: err.Error(), Cause: err}
	}
	if errors.Is(err, store.ErrCorruptSchedule) {
		return &LogError{Code: "corrupt_schedule_log", Message: err.Error(), Cause: err}
	}
	return err
}

// fifoSerializer 维护严格 FIFO 串行槽位，所有管理写与定时投递共享同一顺序队列。
type fifoSerializer struct {
	mu       sync.Mutex
	active   bool
	stopping bool
	waiters  []chan struct{}
	idle     chan struct{}
}

func newFIFOSerializer() *fifoSerializer {
	return &fifoSerializer{}
}

func (s *fifoSerializer) do(ctx context.Context, work func(context.Context) error) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return ErrServiceStopping
	}
	if !s.active {
		s.active = true
		s.mu.Unlock()
	} else {
		ch := make(chan struct{})
		s.waiters = append(s.waiters, ch)
		s.mu.Unlock()

		select {
		case <-ch:
		case <-ctx.Done():
			s.mu.Lock()
			removed := false
			for i, w := range s.waiters {
				if w == ch {
					s.waiters = append(s.waiters[:i], s.waiters[i+1:]...)
					removed = true
					break
				}
			}
			s.mu.Unlock()
			if !removed {
				// 已被前驱唤醒，须立即归还槽位以免死锁。
				<-ch
				s.release()
			}
			return ctx.Err()
		}
	}

	defer s.release()
	return work(ctx)
}

func (s *fifoSerializer) release() {
	s.mu.Lock()
	if len(s.waiters) > 0 {
		next := s.waiters[0]
		s.waiters = s.waiters[1:]
		s.mu.Unlock()
		close(next)
		return
	}
	s.active = false
	idle := s.idle
	s.idle = nil
	s.mu.Unlock()
	if idle != nil {
		close(idle)
	}
}

func (s *fifoSerializer) stop() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
}

func (s *fifoSerializer) drain(ctx context.Context) error {
	s.mu.Lock()
	if !s.active && len(s.waiters) == 0 {
		s.mu.Unlock()
		return nil
	}
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	idle := s.idle
	s.mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// noticeQueue 按提交顺序异步执行关联会话变更通知，避免管理操作阻塞在会话落盘上。
type noticeQueue struct {
	mu      sync.Mutex
	queue   []func()
	running bool
	closed  bool
	idle    chan struct{}
}

func newNoticeQueue() *noticeQueue {
	return &noticeQueue{}
}

func (q *noticeQueue) enqueue(fn func()) {
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	q.queue = append(q.queue, fn)
	if !q.running {
		q.running = true
		go q.run()
	}
	q.mu.Unlock()
}

func (q *noticeQueue) run() {
	for {
		q.mu.Lock()
		if len(q.queue) == 0 {
			q.running = false
			idle := q.idle
			q.idle = nil
			q.mu.Unlock()
			if idle != nil {
				close(idle)
			}
			return
		}
		fn := q.queue[0]
		q.queue = q.queue[1:]
		q.mu.Unlock()
		fn()
	}
}

func (q *noticeQueue) close(ctx context.Context) error {
	q.mu.Lock()
	q.closed = true
	if !q.running && len(q.queue) == 0 {
		q.mu.Unlock()
		return nil
	}
	if q.idle == nil {
		q.idle = make(chan struct{})
	}
	idle := q.idle
	q.mu.Unlock()

	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
