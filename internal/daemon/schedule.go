// daemon 级定时任务服务：装配 schedule.Engine、会话投递宿主、RPC 接口与模型工具后端。
//
// 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/index.ts 与
// packages/schedule/tool-schedule/src/index.ts（MIT License, Copyright (c) 2026 DeepSeek）。
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/schedule"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/ljx5346-pixel/L-Agent/internal/tools"
)

const scheduleInboxSuffix = ".schedule-inbox.json"

type scheduleService struct {
	d        *deps
	logger   *slog.Logger
	sessions *sessionService

	mu     sync.Mutex
	engine *schedule.Engine
	host   *sessionScheduleHost
}

func newScheduleService(d *deps, sessions *sessionService) *scheduleService {
	return &scheduleService{
		d:        d,
		logger:   d.logger.With("module", "schedule"),
		sessions: sessions,
	}
}

func (*scheduleService) Name() string { return "schedule" }

func (s *scheduleService) Start(ctx context.Context) error {
	host := newSessionScheduleHost(s.d, s.sessions, s.logger)
	engine, err := schedule.NewEngine(s.d.schedule, host, schedule.Config{
		Logger:    s.logger,
		OnChanged: s.publishChanged,
	})
	if err != nil {
		return err
	}
	if err := engine.Start(ctx); err != nil {
		return err
	}
	s.mu.Lock()
	s.host = host
	s.engine = engine
	s.mu.Unlock()
	engine.NotifyActivationProviderReady()
	return nil
}

func (s *scheduleService) Stop(ctx context.Context) error {
	s.mu.Lock()
	engine := s.engine
	host := s.host
	s.mu.Unlock()

	if host != nil {
		host.beginStop()
	}
	var err error
	if engine != nil {
		err = engine.Close(ctx)
	}
	if host != nil {
		host.waitStopped(ctx)
	}
	return err
}

func (s *scheduleService) engineInstance() (*schedule.Engine, error) {
	s.mu.Lock()
	engine := s.engine
	s.mu.Unlock()
	if engine == nil {
		return nil, rpc.InternalError("定时任务服务尚未启动")
	}
	return engine, nil
}

func (s *scheduleService) publishChanged() {
	s.d.bus.Publish(api.TopicScheduleChanged, api.Empty{})
}

func (s *scheduleService) onSessionIdle(sessionID string) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.onSessionIdle(sessionID)
	}
}

func (s *scheduleService) drainInjectedNotices(sessionID string) []string {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host == nil {
		return nil
	}
	return host.drainInjectedNotices(sessionID)
}

func (s *scheduleService) stopSessionTasks(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	engine := s.engine
	s.mu.Unlock()
	if engine == nil {
		return nil
	}
	return engine.StopSessionTasks(ctx, sessionID)
}

func (s *scheduleService) removeSessionAgent(sessionID string) {
	s.mu.Lock()
	host := s.host
	s.mu.Unlock()
	if host != nil {
		host.removeAgent(sessionID)
	}
}

func (s *scheduleService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.ScheduleDeliveryLimits, func(context.Context, *rpc.Conn, api.Empty) (api.ScheduleDeliveryLimitsResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleDeliveryLimitsResult{}, err
		}
		limits := engine.DeliveryLimits()
		return api.ScheduleDeliveryLimitsResult{
			NewSessionIntervalSeconds: limits.NewSessionIntervalSeconds,
		}, nil
	})

	rpc.Register(r, api.ScheduleCreate, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleCreateParams) (api.ScheduleCatalogEntry, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleCatalogEntry{}, err
		}
		var target *schedule.TargetRequest
		if p.Target != nil {
			t := toScheduleTargetReq(*p.Target)
			target = &t
		}
		entry, err := engine.Create(ctx, schedule.CreateRequest{
			Title:  p.Title,
			Prompt: p.Prompt,
			Timing: schedule.RawTiming(p.Timing),
			Target: target,
		}, "")
		if err != nil {
			return api.ScheduleCatalogEntry{}, mapScheduleRPCError(err)
		}
		return toAPIScheduleEntry(entry), nil
	})

	rpc.Register(r, api.ScheduleList, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleListParams) (api.ScheduleListResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleListResult{}, err
		}
		res, err := engine.List(ctx, schedule.ListRequest{
			Active: p.Active,
			Limit:  p.Limit,
			Offset: p.Offset,
		})
		if err != nil {
			return api.ScheduleListResult{}, mapScheduleRPCError(err)
		}
		items := make([]api.ScheduleCatalogEntry, len(res.Items))
		for i, item := range res.Items {
			items[i] = toAPIScheduleEntry(item)
		}
		return api.ScheduleListResult{
			Items:  items,
			Shown:  res.Shown,
			Total:  res.Total,
			Limit:  res.Limit,
			Offset: res.Offset,
		}, nil
	})

	rpc.Register(r, api.ScheduleCatalog, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ScheduleCatalogResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleCatalogResult{}, err
		}
		entries, err := engine.Catalog(ctx)
		if err != nil {
			return api.ScheduleCatalogResult{}, mapScheduleRPCError(err)
		}
		items := make([]api.ScheduleCatalogEntry, len(entries))
		for i, item := range entries {
			items[i] = toAPIScheduleEntry(item)
		}
		return api.ScheduleCatalogResult{Items: items}, nil
	})

	rpc.Register(r, api.ScheduleView, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleViewParams) (api.ScheduleViewResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleViewResult{}, err
		}
		res, err := engine.View(ctx, p.ID)
		if err != nil {
			return api.ScheduleViewResult{}, mapScheduleRPCError(err)
		}
		if res.Entry != nil {
			entry := toAPIScheduleEntry(*res.Entry)
			return api.ScheduleViewResult{Entry: &entry, ID: entry.ID}, nil
		}
		return api.ScheduleViewResult{ID: res.ID, Code: res.Code}, nil
	})

	rpc.Register(r, api.ScheduleHistory, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleHistoryParams) (api.ScheduleHistoryResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleHistoryResult{}, err
		}
		res, err := engine.History(ctx, schedule.HistoryRequest{
			ID:     p.ID,
			Limit:  p.Limit,
			Before: p.Before,
		})
		if err != nil {
			return api.ScheduleHistoryResult{}, mapScheduleRPCError(err)
		}
		if res.Page != nil {
			records := make([]api.ScheduleDeliveryRecord, len(res.Page.Records))
			for i, rec := range res.Page.Records {
				prompt := ""
				if rec.Prompt != nil {
					prompt = *rec.Prompt
				}
				records[i] = api.ScheduleDeliveryRecord{
					ScheduledAt:     rec.ScheduledAt,
					DeliveredAt:     rec.DeliveredAt,
					MessageID:       rec.MessageID,
					TargetSessionID: rec.TargetSessionID,
					Prompt:          prompt,
				}
			}
			page := api.ScheduleHistoryPage{
				ID:                        res.Page.ID,
				Records:                   records,
				EarlierRecordsUnavailable: res.Page.EarlierRecordsUnavailable,
				EarlierRecordsPruned:      res.Page.EarlierRecordsPruned,
				Retention: api.ScheduleDeliveryRetention{
					Days:    res.Page.Retention.Days,
					Records: res.Page.Retention.Records,
				},
				NextBefore: res.Page.NextBefore,
			}
			return api.ScheduleHistoryResult{Page: &page, ID: page.ID}, nil
		}
		return api.ScheduleHistoryResult{ID: res.ID, Code: res.Code}, nil
	})

	rpc.Register(r, api.ScheduleRun, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleRunParams) (api.ScheduleRunResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleRunResult{}, err
		}
		res, err := engine.Run(ctx, p.ID)
		if err != nil {
			return api.ScheduleRunResult{}, mapScheduleRPCError(err)
		}
		if res.Entry != nil {
			entry := toAPIScheduleEntry(*res.Entry)
			return api.ScheduleRunResult{Entry: &entry, ID: entry.ID}, nil
		}
		return api.ScheduleRunResult{ID: res.ID, Code: res.Code}, nil
	})

	rpc.Register(r, api.ScheduleDeleteInactive, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ScheduleDeleteInactiveResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleDeleteInactiveResult{}, err
		}
		res, err := engine.DeleteInactive(ctx)
		if err != nil {
			return api.ScheduleDeleteInactiveResult{}, mapScheduleRPCError(err)
		}
		return api.ScheduleDeleteInactiveResult{Deleted: res.Deleted}, nil
	})

	rpc.Register(r, api.ScheduleEdit, func(ctx context.Context, _ *rpc.Conn, p api.ScheduleEditParams) (api.ScheduleEditResult, error) {
		engine, err := s.engineInstance()
		if err != nil {
			return api.ScheduleEditResult{}, err
		}
		req := schedule.EditRequest{
			ID:     p.ID,
			Action: schedule.EditAction(p.Action),
			ExpectedUpdatedAt: schedule.RevisionCheck{
				Present: p.ExpectedUpdatedAt.Present,
				Value:   p.ExpectedUpdatedAt.Value,
			},
		}
		if p.Patch != nil {
			patch := &schedule.Patch{
				Title:  p.Patch.Title,
				Prompt: p.Patch.Prompt,
				Active: p.Patch.Active,
			}
			if len(bytes.TrimSpace(p.Patch.Timing)) > 0 {
				t := schedule.RawTiming(p.Patch.Timing)
				patch.Timing = &t
			}
			if p.Patch.Target != nil {
				t := toScheduleTargetReq(*p.Patch.Target)
				patch.Target = &t
			}
			req.Patch = patch
		}
		res, err := engine.Edit(ctx, req, "")
		if err != nil {
			return api.ScheduleEditResult{}, mapScheduleRPCError(err)
		}
		if res.Entry != nil {
			entry := toAPIScheduleEntry(*res.Entry)
			return api.ScheduleEditResult{Entry: &entry, ID: entry.ID}, nil
		}
		if res.Deleted {
			return api.ScheduleEditResult{ID: res.ID, Deleted: true}, nil
		}
		return api.ScheduleEditResult{ID: res.ID, Code: res.Code}, nil
	})

	rpc.Register(r, api.ScheduleTargets, func(ctx context.Context, _ *rpc.Conn, _ api.Empty) (api.ScheduleTargetsResult, error) {
		return s.listTargets(ctx)
	})
}

// listTargets 返回所有可接收定时提醒的非子会话目标，供桌面端任务表单选择。
func (s *scheduleService) listTargets(ctx context.Context) (api.ScheduleTargetsResult, error) {
	workspaces, err := s.d.workspaces.List(ctx)
	if err != nil {
		return api.ScheduleTargetsResult{}, mapStoreError(err)
	}
	seen := make(map[string]struct{})
	items := make([]api.ScheduleTargetSessionInfo, 0)
	for _, ws := range workspaces {
		rows, err := s.d.sessions.ListByWorkspace(ctx, ws.Path, store.SessionQuery{})
		if err != nil {
			s.logger.Warn("枚举工作区会话失败，已跳过", "workspace", ws.Path, "err", err)
			continue
		}
		for _, row := range rows {
			if row.Mode == store.SessionModeSubagent {
				continue
			}
			if _, dup := seen[row.ID]; dup {
				continue
			}
			seen[row.ID] = struct{}{}
			meta := sessionListMeta(row)
			items = append(items, api.ScheduleTargetSessionInfo{
				ID:            row.ID,
				WorkspacePath: row.WorkspacePath,
				Title:         meta.Title,
				Mode:          row.Mode,
				Status:        row.Status,
				UpdatedAt:     row.UpdatedAt,
			})
		}
	}
	slices.SortFunc(items, func(a, b api.ScheduleTargetSessionInfo) int {
		if a.UpdatedAt != b.UpdatedAt {
			if a.UpdatedAt > b.UpdatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	})
	return api.ScheduleTargetsResult{
		CanCreateSession: s.sessions != nil,
		Sessions:         items,
	}, nil
}

// ---------- tools.ScheduleBackend 适配 ----------

func (s *scheduleService) NewSessionIntervalSeconds() int {
	s.mu.Lock()
	engine := s.engine
	s.mu.Unlock()
	if engine == nil {
		return schedule.DefaultNewSessionIntervalSeconds
	}
	return engine.DeliveryLimits().NewSessionIntervalSeconds
}

func (s *scheduleService) CreateTask(ctx context.Context, req tools.ScheduleCreateRequest, actorSessionID string) (tools.ScheduleModelTask, error) {
	engine, err := s.engineInstance()
	if err != nil {
		return tools.ScheduleModelTask{}, err
	}
	target := toScheduleTargetReqFromTool(req.Target)
	entry, err := engine.Create(ctx, schedule.CreateRequest{
		Title:  req.Title,
		Prompt: req.Prompt,
		Timing: schedule.NewRRuleTiming(req.RRule),
		Target: &target,
	}, actorSessionID)
	if err != nil {
		return tools.ScheduleModelTask{}, mapScheduleToolError(err)
	}
	return toToolsModelTask(entry)
}

func (s *scheduleService) ListTasks(ctx context.Context, req tools.ScheduleListRequest) (tools.ScheduleListResponse, error) {
	engine, err := s.engineInstance()
	if err != nil {
		return tools.ScheduleListResponse{}, err
	}
	res, err := engine.List(ctx, schedule.ListRequest{
		Active: req.Active,
		Limit:  req.Limit,
		Offset: req.Offset,
	})
	if err != nil {
		return tools.ScheduleListResponse{}, mapScheduleToolError(err)
	}
	items := make([]tools.ScheduleModelTask, len(res.Items))
	for i, entry := range res.Items {
		item, convErr := toToolsModelTask(entry)
		if convErr != nil {
			return tools.ScheduleListResponse{}, convErr
		}
		items[i] = item
	}
	return tools.ScheduleListResponse{
		Items:  items,
		Shown:  res.Shown,
		Total:  res.Total,
		Limit:  res.Limit,
		Offset: res.Offset,
	}, nil
}

func (s *scheduleService) ViewTask(ctx context.Context, id string) (tools.ScheduleViewResponse, error) {
	engine, err := s.engineInstance()
	if err != nil {
		return tools.ScheduleViewResponse{}, err
	}
	res, err := engine.View(ctx, id)
	if err != nil {
		return tools.ScheduleViewResponse{}, mapScheduleToolError(err)
	}
	if res.Entry != nil {
		task, convErr := toToolsModelTask(*res.Entry)
		if convErr != nil {
			return tools.ScheduleViewResponse{}, convErr
		}
		return tools.ScheduleViewResponse{Task: &task, ID: task.ID}, nil
	}
	return tools.ScheduleViewResponse{ID: res.ID, Code: res.Code}, nil
}

func (s *scheduleService) EditTask(ctx context.Context, req tools.ScheduleEditRequest, actorSessionID string) (tools.ScheduleEditResponse, error) {
	engine, err := s.engineInstance()
	if err != nil {
		return tools.ScheduleEditResponse{}, err
	}
	eReq := schedule.EditRequest{
		ID:     req.ID,
		Action: schedule.EditAction(req.Action),
		ExpectedUpdatedAt: schedule.RevisionCheck{
			Present: req.ExpectedUpdatedAt.Present,
			Value:   req.ExpectedUpdatedAt.Value,
		},
	}
	if req.Patch != nil {
		patch := &schedule.Patch{
			Title:  req.Patch.Title,
			Prompt: req.Patch.Prompt,
			Active: req.Patch.Active,
		}
		if req.Patch.RRule != nil {
			t := schedule.NewRRuleTiming(*req.Patch.RRule)
			patch.Timing = &t
		}
		if req.Patch.Target != nil {
			t := toScheduleTargetReqFromTool(*req.Patch.Target)
			patch.Target = &t
		}
		eReq.Patch = patch
	}
	res, err := engine.Edit(ctx, eReq, actorSessionID)
	if err != nil {
		return tools.ScheduleEditResponse{}, mapScheduleToolError(err)
	}
	if res.Entry != nil {
		task, convErr := toToolsModelTask(*res.Entry)
		if convErr != nil {
			return tools.ScheduleEditResponse{}, convErr
		}
		return tools.ScheduleEditResponse{Task: &task, ID: task.ID}, nil
	}
	if res.Deleted {
		return tools.ScheduleEditResponse{ID: res.ID, Deleted: true}, nil
	}
	return tools.ScheduleEditResponse{ID: res.ID, Code: res.Code}, nil
}

// ---------- 错误与模型转换 ----------

func mapScheduleRPCError(err error) error {
	if err == nil {
		return nil
	}
	var inErr *schedule.InputError
	if errors.As(err, &inErr) {
		return &rpc.Error{
			Code:    api.ErrScheduleInputInvalid,
			Message: inErr.Message,
			Data:    api.ScheduleInputErrorData{Code: string(inErr.Code)},
		}
	}
	var archErr *schedule.TargetArchivedError
	if errors.As(err, &archErr) {
		return &rpc.Error{
			Code:    api.ErrScheduleTargetArchived,
			Message: archErr.Message,
			Data:    api.ScheduleTargetArchivedData{SessionID: archErr.SessionID},
		}
	}
	var logErr *schedule.LogError
	if errors.As(err, &logErr) {
		return rpc.InternalError(logErr.Message)
	}
	if errors.Is(err, schedule.ErrServiceStopping) || errors.Is(err, schedule.ErrRuntimeStopping) {
		return rpc.InternalError(err.Error())
	}
	return err
}

func mapScheduleToolError(err error) error {
	if err == nil {
		return nil
	}
	var inErr *schedule.InputError
	if errors.As(err, &inErr) {
		return &tools.ScheduleInputError{
			Code:    string(inErr.Code),
			Message: inErr.Message,
		}
	}
	return err
}

func toScheduleTargetReq(in api.ScheduleTargetRequest) schedule.TargetRequest {
	out := schedule.TargetRequest{
		Kind:      in.Kind,
		SessionID: in.SessionID,
	}
	if in.Create != nil {
		out.Create = &schedule.SessionCreateSpecInput{
			Cwd:         in.Create.Cwd,
			AgentPreset: in.Create.AgentPreset,
		}
	}
	return out
}

func toScheduleTargetReqFromTool(in tools.ScheduleTargetInfo) schedule.TargetRequest {
	out := schedule.TargetRequest{
		Kind:      in.Kind,
		SessionID: in.SessionID,
	}
	if in.Create != nil {
		spec := &schedule.SessionCreateSpecInput{}
		if in.Create.Cwd != "" {
			cwd := in.Create.Cwd
			spec.Cwd = &cwd
		}
		if in.Create.AgentPreset != "" {
			preset := in.Create.AgentPreset
			spec.AgentPreset = &preset
		}
		out.Create = spec
	}
	return out
}

func toAPIScheduleEntry(in schedule.CatalogEntry) api.ScheduleCatalogEntry {
	rec := in.Record
	out := api.ScheduleCatalogEntry{
		ID:                  rec.ID,
		Kind:                rec.Kind,
		Title:               rec.Title,
		Prompt:              rec.Prompt,
		ScheduledAt:         rec.ScheduledAt,
		InvolvedSessionIDs:  slices.Clone(in.InvolvedSessionIDs),
		Status:              in.Status,
		CreatedAt:           in.CreatedAt,
		UpdatedAt:           in.UpdatedAt,
		ExecutionActive:     in.ExecutionActive,
		DeliveryFloorEndsAt: in.DeliveryFloorEndsAt,
	}
	if out.InvolvedSessionIDs == nil {
		out.InvolvedSessionIDs = []string{}
	}
	switch rec.Kind {
	case store.ScheduleKindAfter:
		v := rec.AfterSeconds
		out.AfterSeconds = &v
	case store.ScheduleKindEvery:
		v := rec.EverySeconds
		out.EverySeconds = &v
	case store.ScheduleKindDaily:
		out.Time = rec.Time
		out.TimeZone = rec.TimeZone
	case store.ScheduleKindWeekly:
		out.Time = rec.Time
		out.TimeZone = rec.TimeZone
		out.Weekdays = slices.Clone(rec.Weekdays)
	case store.ScheduleKindCron:
		out.Expression = rec.Expression
		out.TimeZone = rec.TimeZone
	case store.ScheduleKindRRule:
		out.RRule = rec.RRule
	}
	target := api.ScheduleTarget{
		Kind:      in.Target.Kind,
		SessionID: in.Target.SessionID,
	}
	if in.Target.Kind == store.ScheduleTargetNewOnce || in.Target.Kind == store.ScheduleTargetNew {
		target.Create = &api.ScheduleSessionCreateSpec{
			Cwd:         in.Target.Create.Cwd,
			AgentPreset: in.Target.Create.AgentPreset,
		}
	}
	out.Target = target
	if in.LastDelivery != nil {
		out.LastDelivery = &api.ScheduleDeliveryReceipt{
			ScheduledAt:     in.LastDelivery.ScheduledAt,
			DeliveredAt:     in.LastDelivery.DeliveredAt,
			MessageID:       in.LastDelivery.MessageID,
			TargetSessionID: in.LastDelivery.TargetSessionID,
		}
	}
	return out
}

func toToolsModelTask(in schedule.CatalogEntry) (tools.ScheduleModelTask, error) {
	rec := in.Record
	local, err := schedule.FormatScheduleLocalTime(rec, rec.ScheduledAt)
	if err != nil {
		return tools.ScheduleModelTask{}, err
	}
	out := tools.ScheduleModelTask{
		ID:               rec.ID,
		Kind:             rec.Kind,
		Title:            rec.Title,
		Prompt:           rec.Prompt,
		ScheduledAt:      rec.ScheduledAt,
		ScheduledAtLocal: local,
		Status:           in.Status,
		UpdatedAt:        in.UpdatedAt,
	}
	switch rec.Kind {
	case store.ScheduleKindAfter:
		v := rec.AfterSeconds
		out.AfterSeconds = &v
	case store.ScheduleKindEvery:
		v := rec.EverySeconds
		out.EverySeconds = &v
	case store.ScheduleKindDaily:
		out.Time = rec.Time
		out.TimeZone = rec.TimeZone
	case store.ScheduleKindWeekly:
		out.Time = rec.Time
		out.TimeZone = rec.TimeZone
		out.Weekdays = slices.Clone(rec.Weekdays)
	case store.ScheduleKindCron:
		out.Expression = rec.Expression
		out.TimeZone = rec.TimeZone
	case store.ScheduleKindRRule:
		out.RRule = rec.RRule
	}
	target := tools.ScheduleTargetInfo{
		Kind:      in.Target.Kind,
		SessionID: in.Target.SessionID,
	}
	if in.Target.Kind == store.ScheduleTargetNewOnce || in.Target.Kind == store.ScheduleTargetNew {
		target.Create = &tools.ScheduleCreateSpec{
			Cwd:         in.Target.Create.Cwd,
			AgentPreset: in.Target.Create.AgentPreset,
		}
	}
	out.Target = target
	if in.LastDelivery != nil {
		out.LastDelivery = &tools.ScheduleDeliverySummary{
			ScheduledAt:     in.LastDelivery.ScheduledAt,
			DeliveredAt:     in.LastDelivery.DeliveredAt,
			TargetSessionID: in.LastDelivery.TargetSessionID,
		}
	}
	return out, nil
}

// ---------- schedule.Host & schedule.LiveAgent 宿主适配 ----------

func delegationDepthOfSession(row store.Session) int {
	if row.Mode == store.SessionModeSubagent {
		return 1
	}
	return 0
}

type sessionScheduleHost struct {
	d        *deps
	sessions *sessionService
	logger   *slog.Logger

	mu       sync.Mutex
	agents   map[string]*sessionScheduleAgent
	stopping bool
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

func newSessionScheduleHost(d *deps, sessions *sessionService, logger *slog.Logger) *sessionScheduleHost {
	return &sessionScheduleHost{
		d:        d,
		sessions: sessions,
		logger:   logger,
		agents:   make(map[string]*sessionScheduleAgent),
		stopCh:   make(chan struct{}),
	}
}

func (h *sessionScheduleHost) beginStop() {
	h.mu.Lock()
	if h.stopping {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	close(h.stopCh)
	for _, agent := range h.agents {
		agent.notifyWake()
	}
	h.mu.Unlock()
}

func (h *sessionScheduleHost) waitStopped(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		h.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (h *sessionScheduleHost) GetLiveAgent(sessionID string) (schedule.LiveAgent, bool) {
	h.mu.Lock()
	agent, ok := h.agents[sessionID]
	h.mu.Unlock()
	if !ok {
		return nil, false
	}
	return agent, true
}

func (h *sessionScheduleHost) StatSession(ctx context.Context, sessionID string) (*schedule.SessionInfo, error) {
	row, err := h.d.sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	return &schedule.SessionInfo{
		SessionID:       row.ID,
		DelegationDepth: delegationDepthOfSession(row),
	}, nil
}

func (h *sessionScheduleHost) IsSessionArchived(string) bool {
	// 当前宿主未实现工作区会话归档表；删除会话时已主动清理活动任务。
	return false
}

func (h *sessionScheduleHost) CanCreateSession() bool {
	return h.sessions != nil
}

func (h *sessionScheduleHost) CreateSession(ctx context.Context, req schedule.SessionCreateRequest) error {
	if h.sessions == nil {
		return schedule.ErrNoSessionCreator
	}
	cwd := strings.TrimSpace(req.Cwd)
	if cwd == "" {
		workspaces, err := h.d.workspaces.List(ctx)
		if err != nil {
			return err
		}
		if len(workspaces) == 0 {
			return errors.New("schedule: no workspace available to create target session")
		}
		cwd = workspaces[0].Path
	}
	tier := ""
	if preset := strings.TrimSpace(req.AgentPreset); preset != "" {
		if _, ok := h.d.cfg.Get().Tiers[preset]; ok {
			tier = preset
		}
	}
	_, err := h.sessions.createSessionWithID(ctx, api.SessionCreateParams{
		WorkspacePath: cwd,
		Tier:          tier,
		Mode:          api.SessionModeInteractive,
	}, "", req.SessionID)
	return err
}

func (h *sessionScheduleHost) ActivateSession(ctx context.Context, sessionID string) (schedule.LiveAgent, error) {
	h.mu.Lock()
	if existing, ok := h.agents[sessionID]; ok {
		h.mu.Unlock()
		return existing, nil
	}
	h.mu.Unlock()

	row, err := h.d.sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", schedule.ErrSessionNotFound, sessionID)
		}
		return nil, err
	}

	h.mu.Lock()
	if existing, ok := h.agents[sessionID]; ok {
		h.mu.Unlock()
		return existing, nil
	}
	agent := newSessionScheduleAgent(h, row.ID, delegationDepthOfSession(row))
	h.agents[sessionID] = agent
	h.mu.Unlock()
	return agent, nil
}

func (h *sessionScheduleHost) JoinWorkspace(ctx context.Context, sessionID, cwd string) error {
	if strings.TrimSpace(cwd) == "" {
		return nil
	}
	// CreateSession 已将会话挂载到对应工作目录；无对应注册工作区时按原版契约静默忽略。
	_ = sessionID
	return nil
}

func (h *sessionScheduleHost) NameSession(ctx context.Context, agent schedule.LiveAgent, title string) error {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" || agent == nil {
		return nil
	}
	row, err := h.d.sessions.Get(ctx, agent.SessionID())
	if err != nil {
		return err
	}
	if strings.TrimSpace(row.Title) != "" {
		return nil
	}
	if err := h.d.sessions.UpdateTitle(ctx, row.ID, trimmed); err != nil {
		return err
	}
	h.sessions.publishUpdated(ctx, row.ID)
	return nil
}

func (h *sessionScheduleHost) onSessionIdle(sessionID string) {
	h.mu.Lock()
	agent := h.agents[sessionID]
	h.mu.Unlock()
	if agent == nil {
		return
	}
	agent.notifyWake()
	agent.checkIdle()
}

func (h *sessionScheduleHost) drainInjectedNotices(sessionID string) []string {
	h.mu.Lock()
	agent := h.agents[sessionID]
	h.mu.Unlock()
	if agent == nil {
		return nil
	}
	return agent.drainNextStep()
}

func (h *sessionScheduleHost) removeAgent(sessionID string) {
	h.mu.Lock()
	agent := h.agents[sessionID]
	delete(h.agents, sessionID)
	h.mu.Unlock()
	if agent != nil {
		agent.markRemoved()
	}
	_ = os.Remove(scheduleInboxPath(sessionID))
}

func (h *sessionScheduleHost) isStopping() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.stopping
}

// ---------- sessionScheduleAgent：持久化收件箱与空闲驱动泵 ----------

type persistedScheduleInbox struct {
	NextTurn []schedule.InboxMessage `json:"nextTurn"`
	NextStep []schedule.InboxMessage `json:"nextStep"`
}

type sessionScheduleAgent struct {
	host            *sessionScheduleHost
	sessionID       string
	delegationDepth int

	mu             sync.Mutex
	nextTurn       []schedule.InboxMessage
	nextStep       []schedule.InboxMessage
	followupQueued bool
	pumping        bool
	removed        bool
	idleCh         chan struct{}
	wakeCh         chan struct{}
}

func newSessionScheduleAgent(host *sessionScheduleHost, sessionID string, delegationDepth int) *sessionScheduleAgent {
	a := &sessionScheduleAgent{
		host:            host,
		sessionID:       sessionID,
		delegationDepth: delegationDepth,
		wakeCh:          make(chan struct{}, 1),
	}
	a.loadInbox()
	return a
}

func scheduleInboxPath(sessionID string) string {
	return filepath.Join(session.SessionsDir(), sessionID+scheduleInboxSuffix)
}

func (a *sessionScheduleAgent) loadInbox() {
	data, err := os.ReadFile(scheduleInboxPath(a.sessionID))
	if err != nil {
		return
	}
	var doc persistedScheduleInbox
	if err := json.Unmarshal(data, &doc); err != nil {
		a.host.logger.Warn("读取定时任务收件箱失败，已忽略", "session", a.sessionID, "err", err)
		return
	}
	a.nextTurn = doc.NextTurn
	a.nextStep = doc.NextStep
}

func (a *sessionScheduleAgent) persistInboxLocked() error {
	path := scheduleInboxPath(a.sessionID)
	if len(a.nextTurn) == 0 && len(a.nextStep) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	doc := persistedScheduleInbox{
		NextTurn: slices.Clone(a.nextTurn),
		NextStep: slices.Clone(a.nextStep),
	}
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (a *sessionScheduleAgent) SessionID() string    { return a.sessionID }
func (a *sessionScheduleAgent) DelegationDepth() int { return a.delegationDepth }

func (a *sessionScheduleAgent) statusLocked() schedule.AgentStatus {
	if a.pumping || a.followupQueued || a.host.sessions.run(a.sessionID) != nil {
		return schedule.AgentStatusRunning
	}
	return schedule.AgentStatusIdle
}

func (a *sessionScheduleAgent) Status() schedule.AgentStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.statusLocked()
}

func (a *sessionScheduleAgent) PendingInbox() []schedule.InboxMessage {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]schedule.InboxMessage, 0, len(a.nextTurn)+len(a.nextStep))
	out = append(out, a.nextTurn...)
	out = append(out, a.nextStep...)
	return out
}

func (a *sessionScheduleAgent) RemoveInbox(messageID string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	removed := false
	nextTurn := a.nextTurn[:0]
	for _, msg := range a.nextTurn {
		if msg.ID == messageID {
			removed = true
			continue
		}
		nextTurn = append(nextTurn, msg)
	}
	a.nextTurn = nextTurn
	nextStep := a.nextStep[:0]
	for _, msg := range a.nextStep {
		if msg.ID == messageID {
			removed = true
			continue
		}
		nextStep = append(nextStep, msg)
	}
	a.nextStep = nextStep
	if len(a.nextTurn) == 0 && !a.pumping {
		a.followupQueued = false
		a.closeIdleLocked()
	}
	return removed
}

func (a *sessionScheduleAgent) Followup(msg schedule.ScheduleMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.removed {
		return errors.New("schedule: session has been removed")
	}
	a.nextTurn = append(a.nextTurn, schedule.InboxMessage{
		ID:         msg.ID,
		Text:       msg.Text,
		SourceKind: msg.SourceKind,
	})
	a.followupQueued = true
	return nil
}

func (a *sessionScheduleAgent) Inject(msg schedule.ScheduleMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.removed {
		return errors.New("schedule: session has been removed")
	}
	a.nextStep = append(a.nextStep, schedule.InboxMessage{
		ID:         msg.ID,
		Text:       msg.Text,
		SourceKind: msg.SourceKind,
	})
	return nil
}

func (a *sessionScheduleAgent) Flush(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	a.mu.Lock()
	if a.removed {
		a.mu.Unlock()
		return false, nil
	}
	if err := a.persistInboxLocked(); err != nil {
		if len(a.nextTurn) > 0 && !a.pumping {
			a.followupQueued = false
			a.closeIdleLocked()
		}
		a.mu.Unlock()
		return false, err
	}
	shouldPump := a.followupQueued && len(a.nextTurn) > 0 && !a.pumping && !a.host.isStopping()
	if shouldPump {
		a.pumping = true
		a.followupQueued = false
		a.host.wg.Add(1)
		go a.pumpLoop()
	}
	a.mu.Unlock()
	a.notifyWake()
	return true, nil
}

func (a *sessionScheduleAgent) WhenIdle() <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.statusLocked() == schedule.AgentStatusIdle {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	if a.idleCh == nil {
		a.idleCh = make(chan struct{})
	}
	return a.idleCh
}

func (a *sessionScheduleAgent) closeIdleLocked() {
	if a.idleCh != nil {
		close(a.idleCh)
		a.idleCh = nil
	}
}

func (a *sessionScheduleAgent) checkIdle() {
	a.mu.Lock()
	if a.statusLocked() == schedule.AgentStatusIdle {
		a.closeIdleLocked()
	}
	a.mu.Unlock()
}

func (a *sessionScheduleAgent) notifyWake() {
	select {
	case a.wakeCh <- struct{}{}:
	default:
	}
}

func (a *sessionScheduleAgent) markRemoved() {
	a.mu.Lock()
	a.removed = true
	a.nextTurn = nil
	a.nextStep = nil
	a.followupQueued = false
	a.closeIdleLocked()
	a.mu.Unlock()
	a.notifyWake()
}

func (a *sessionScheduleAgent) drainNextStep() []string {
	a.mu.Lock()
	if len(a.nextStep) == 0 {
		a.mu.Unlock()
		return nil
	}
	texts := make([]string, len(a.nextStep))
	for i, msg := range a.nextStep {
		texts[i] = msg.Text
	}
	a.nextStep = nil
	if err := a.persistInboxLocked(); err != nil {
		a.host.logger.Warn("持久化定时变更通知清理失败", "session", a.sessionID, "err", err)
	}
	a.mu.Unlock()
	return texts
}

func (a *sessionScheduleAgent) pumpLoop() {
	defer func() {
		a.mu.Lock()
		a.pumping = false
		a.followupQueued = false
		if a.statusLocked() == schedule.AgentStatusIdle {
			a.closeIdleLocked()
		}
		a.mu.Unlock()
		a.host.wg.Done()
	}()

	for {
		if a.host.isStopping() {
			return
		}
		a.mu.Lock()
		if a.removed || len(a.nextTurn) == 0 {
			a.mu.Unlock()
			return
		}
		msg := a.nextTurn[0]
		a.mu.Unlock()

		// 若目标会话正在执行其他轮次，等待 endRun 唤醒后再试。
		if a.host.sessions.run(a.sessionID) != nil {
			select {
			case <-a.wakeCh:
			case <-a.host.stopCh:
				return
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}

		row, err := a.host.d.sessions.Get(context.Background(), a.sessionID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				a.mu.Lock()
				a.nextTurn = nil
				_ = a.persistInboxLocked()
				a.mu.Unlock()
				return
			}
			a.host.logger.Warn("读取定时投递目标会话失败", "session", a.sessionID, "err", err)
			return
		}

		run, err := a.host.sessions.beginRun(
			a.host.sessions.backgroundContext(),
			row,
			a.host.sessions.policyFor(row.Mode),
			nil,
		)
		if err != nil {
			var rpcErr *rpc.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == api.ErrSessionRunning {
				select {
				case <-a.wakeCh:
				case <-a.host.stopCh:
					return
				case <-time.After(200 * time.Millisecond):
				}
				continue
			}
			a.host.logger.Warn("启动定时提醒会话轮次失败", "session", a.sessionID, "err", err)
			return
		}

		func() {
			defer a.host.sessions.endRun(run)
			if _, runErr := a.host.sessions.execute(run, row, msg.Text, nil); runErr != nil {
				a.host.logger.Warn("定时提醒执行结束但未正常完成", "session", a.sessionID, "err", runErr)
			}
		}()

		a.mu.Lock()
		a.removeTurnMessageLocked(msg.ID)
		if err := a.persistInboxLocked(); err != nil {
			a.host.logger.Warn("清理已消费的定时提醒收件箱失败", "session", a.sessionID, "err", err)
		}
		a.mu.Unlock()
	}
}

func (a *sessionScheduleAgent) removeTurnMessageLocked(messageID string) {
	kept := a.nextTurn[:0]
	for _, msg := range a.nextTurn {
		if msg.ID == messageID {
			continue
		}
		kept = append(kept, msg)
	}
	a.nextTurn = kept
}
