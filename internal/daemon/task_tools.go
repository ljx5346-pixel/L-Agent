package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
	"github.com/ljx5346-pixel/L-Agent/internal/tools"
)

// taskMetaParentSessionKey 是服务端写入 metadata 的发起会话键，用于核对会话归属与隔离结果。
const taskMetaParentSessionKey = "parentSessionId"

// isReservedTaskMetadataKey 判断键名是否属于服务端保留字段，拒绝调用方在请求体中伪造来源。
func isReservedTaskMetadataKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "parentsessionid", "parent_session_id",
		"sourcesessionid", "source_session_id",
		"origin", "workspacepath", "workspace_path":
		return true
	default:
		return false
	}
}

// attachSourceSessionMetadata 把服务端绑定的发起会话标识合入已校验的业务元数据 JSON。
func attachSourceSessionMetadata(metaJSON, sourceSessionID string) (string, error) {
	sid := strings.TrimSpace(sourceSessionID)
	if sid == "" {
		return metaJSON, nil
	}
	obj := make(map[string]json.RawMessage)
	if trimmed := strings.TrimSpace(metaJSON); trimmed != "" && trimmed != "{}" {
		if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
			return "", rpc.InvalidParams("metadata 必须是 JSON 对象")
		}
	}
	encodedSID, err := json.Marshal(sid)
	if err != nil {
		return "", rpc.InternalError(err.Error())
	}
	obj[taskMetaParentSessionKey] = encodedSID
	raw, err := json.Marshal(obj)
	if err != nil {
		return "", rpc.InternalError(err.Error())
	}
	if len(raw) > api.TaskMaxMetadataBytes {
		return "", rpc.InvalidParams(fmt.Sprintf("metadata 超过 %d 字节上限", api.TaskMaxMetadataBytes))
	}
	return string(raw), nil
}

// taskSourceSessionID 从持久化的 metadata 中提取服务端写入的发起会话标识。
func taskSourceSessionID(metaJSON string) string {
	trimmed := strings.TrimSpace(metaJSON)
	if trimmed == "" || trimmed == "{}" {
		return ""
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return ""
	}
	raw, ok := obj[taskMetaParentSessionKey]
	if !ok {
		return ""
	}
	var sid string
	if err := json.Unmarshal(raw, &sid); err != nil {
		return ""
	}
	return strings.TrimSpace(sid)
}

// checkTaskSessionScope 校验任务记录是否归属于指定发起会话，拒绝跨会话取回、等待或取消。
func checkTaskSessionScope(sessionID string, rec store.Dispatch) error {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return nil
	}
	owner := taskSourceSessionID(rec.Metadata)
	if owner == "" || !strings.EqualFold(owner, sid) {
		return rpc.InvalidParams("任务不属于当前发起会话，拒绝越权访问或取消")
	}
	return nil
}

// taskCatalog 实现 task.catalog：返回内置 self 与外部执行器模板、档位及模型目录。
func (s *dispatchService) taskCatalog(ctx context.Context) (api.TaskCatalogResult, error) {
	cfg := s.d.cfg.Get()
	defaultTimeout := cfg.Dispatch.DefaultTimeoutSec
	if defaultTimeout <= 0 {
		defaultTimeout = api.DefaultDispatchTimeoutSec
	}

	templates, listErr := executor.ListTemplates(ctx, s.d.executors)
	if listErr != nil {
		return api.TaskCatalogResult{}, rpc.InternalError(fmt.Sprintf("查询执行器模板失败：%v", listErr))
	}
	executors := make([]api.TaskExecutorCatalogItem, 0, len(templates)+1)
	executors = append(executors, api.TaskExecutorCatalogItem{
		Name:           dispatchExecutorSelf,
		Kind:           dispatchExecutorSelf,
		LogFormat:      "myagent",
		ResultMode:     api.TaskResultModeText,
		RequireSchema:  false,
		WSL:            false,
		IdleTimeoutSec: defaultTimeout,
	})
	for _, item := range templates {
		name, tpl := item.Name, item.Template
		idleSec := tpl.IdleTimeoutSec
		if idleSec <= 0 {
			idleSec = store.DefaultExecutorIdleTimeoutSec
		}
		executors = append(executors, api.TaskExecutorCatalogItem{
			Name:           name,
			Kind:           "external",
			Command:        tpl.Command,
			PromptMode:     tpl.PromptMode,
			LogFormat:      tpl.LogFormat,
			ResultMode:     tpl.ResultMode,
			RequireSchema:  tpl.RequireSchema,
			WSL:            tpl.WSL,
			IdleTimeoutSec: idleSec,
		})
	}

	tiers := api.TiersListResult{}
	models := api.SessionModelsResult{
		Aggregate: []api.SessionModelOption{},
		Providers: []api.ProviderModels{},
		Official:  []api.OfficialEndpointModels{},
	}
	if s.sessions != nil {
		tiers = s.sessions.tiers()
		if m, err := s.sessions.sessionModels(ctx); err == nil {
			models = m
		}
	}

	return api.TaskCatalogResult{
		DefaultExecutor:   dispatchExecutorSelf,
		DefaultTier:       tiers.Default,
		DefaultTimeoutSec: defaultTimeout,
		MaxConcurrent:     cfg.Dispatch.MaxConcurrent,
		ResultModes: []string{
			api.TaskResultModeText,
			api.TaskResultModeDevPro,
			api.TaskResultModeJSONSchema,
		},
		Executors: executors,
		Tiers:     tiers.Items,
		Models:    models,
	}, nil
}

// dispatchBackend 把下发服务适配为 tools.DispatchBackend，并按会话绑定工作区与发起会话。
type dispatchBackend struct {
	svc           *dispatchService
	workspacePath string
	sessionID     string
}

// newDispatchBackend 用下发服务构造工具侧的下发后端。
func newDispatchBackend(svc *dispatchService) tools.DispatchBackend {
	return &dispatchBackend{svc: svc}
}

// bindSessionDispatchBackend 把下发后端绑定到具体交互会话的工作区与会话标识，
// 确保所有查询、列表、等待、提交与取消都在服务端核对已绑定范围。
func bindSessionDispatchBackend(base tools.DispatchBackend, workspacePath, sessionID string) tools.DispatchBackend {
	if base == nil {
		return nil
	}
	if b, ok := base.(*dispatchBackend); ok {
		return &dispatchBackend{
			svc:           b.svc,
			workspacePath: strings.TrimSpace(workspacePath),
			sessionID:     strings.TrimSpace(sessionID),
		}
	}
	return &scopedDispatchBackend{
		inner:         base,
		workspacePath: strings.TrimSpace(workspacePath),
		sessionID:     strings.TrimSpace(sessionID),
	}
}

// scopedDispatchBackend 为自定义 DispatchBackend 注入并校验工具上下文。
type scopedDispatchBackend struct {
	inner         tools.DispatchBackend
	workspacePath string
	sessionID     string
}

func (s *scopedDispatchBackend) wrapCtx(ctx context.Context) context.Context {
	dc, _ := tools.DispatchContextFrom(ctx)
	return tools.WithDispatchContext(ctx, tools.DispatchContext{
		TargetProject: dc.TargetProject,
		WorkspacePath: s.workspacePath,
		SessionID:     s.sessionID,
	})
}

func (s *scopedDispatchBackend) CatalogDispatch(ctx context.Context) (tools.DispatchCatalog, error) {
	return s.inner.CatalogDispatch(s.wrapCtx(ctx))
}

func (s *scopedDispatchBackend) SubmitDispatch(ctx context.Context, req tools.DispatchSubmitRequest) (tools.DispatchStatus, error) {
	return s.inner.SubmitDispatch(s.wrapCtx(ctx), req)
}

func (s *scopedDispatchBackend) GetDispatch(ctx context.Context, runID string, includeResult bool) (tools.DispatchStatus, error) {
	return s.inner.GetDispatch(s.wrapCtx(ctx), runID, includeResult)
}

func (s *scopedDispatchBackend) ListDispatches(ctx context.Context, req tools.DispatchListRequest) (tools.DispatchListResult, error) {
	return s.inner.ListDispatches(s.wrapCtx(ctx), req)
}

func (s *scopedDispatchBackend) WaitDispatches(ctx context.Context, req tools.DispatchWaitRequest) (tools.DispatchWaitResult, error) {
	return s.inner.WaitDispatches(s.wrapCtx(ctx), req)
}

func (s *scopedDispatchBackend) QueryDispatch(ctx context.Context, runID string, wait bool) (tools.DispatchStatus, error) {
	return s.inner.QueryDispatch(s.wrapCtx(ctx), runID, wait)
}

func (s *scopedDispatchBackend) CancelDispatch(ctx context.Context, runID string) (tools.DispatchStatus, error) {
	return s.inner.CancelDispatch(s.wrapCtx(ctx), runID)
}

func (s *scopedDispatchBackend) AnswerDispatch(ctx context.Context, runID, requestID, answer string) (tools.DispatchStatus, error) {
	return s.inner.AnswerDispatch(s.wrapCtx(ctx), runID, requestID, answer)
}

func (s *scopedDispatchBackend) GetDecision(ctx context.Context, req tools.DispatchDecisionRequest) (tools.DispatchDecision, error) {
	return s.inner.GetDecision(s.wrapCtx(ctx), req)
}

func (s *scopedDispatchBackend) SubmitReview(ctx context.Context, req tools.DispatchReviewRequest) (tools.DispatchReviewRecord, error) {
	return s.inner.SubmitReview(s.wrapCtx(ctx), req)
}

// resolveScope 核对服务端绑定范围与工具上下文：
// 1. 服务端已绑定工作区/会话时，若工具上下文与之不一致则拒绝；
// 2. 发起会话必须在 state.db 中存在、为 interactive 模式且归属同一工作区，阻止执行器与子会话递归分发。
func (b *dispatchBackend) resolveScope(ctx context.Context) (string, string, error) {
	if b == nil || b.svc == nil {
		return "", "", rpc.InternalError("下发后端未初始化")
	}
	dc, hasDC := tools.DispatchContextFrom(ctx)

	ws := strings.TrimSpace(b.workspacePath)
	if ws == "" && hasDC {
		ws = strings.TrimSpace(dc.WorkspacePath)
	}
	if ws == "" {
		return "", "", rpc.InvalidParams("工具上下文缺少工作区绑定")
	}
	normWS, err := normalizeWorkspace(ws)
	if err != nil {
		return "", "", err
	}
	if hasDC && strings.TrimSpace(dc.WorkspacePath) != "" {
		ctxWS, ctxErr := store.NormalizePath(dc.WorkspacePath)
		if ctxErr != nil {
			return "", "", rpc.InvalidParams(ctxErr.Error())
		}
		if !strings.EqualFold(normWS, ctxWS) {
			return "", "", rpc.InvalidParams("工具上下文与发起会话的来源工作区不一致")
		}
	}

	sid := strings.TrimSpace(b.sessionID)
	if sid == "" && hasDC {
		sid = strings.TrimSpace(dc.SessionID)
	}
	if sid == "" {
		return "", "", rpc.InvalidParams("工具上下文缺少发起会话标识")
	}
	if hasDC && strings.TrimSpace(dc.SessionID) != "" && !strings.EqualFold(sid, strings.TrimSpace(dc.SessionID)) {
		return "", "", rpc.InvalidParams("工具上下文发起会话与已绑定会话不一致，拒绝伪造来源")
	}

	sess, getErr := b.svc.d.sessions.Get(ctx, sid)
	if getErr != nil {
		return "", "", mapStoreError(getErr)
	}
	if sess.Mode != store.SessionModeInteractive {
		return "", "", rpc.InvalidParams("仅交互主会话允许调用任务下发工具，禁止执行器与子会话递归分发")
	}
	if !strings.EqualFold(sess.WorkspacePath, normWS) {
		return "", "", rpc.InvalidParams("会话所属工作区与绑定的来源工作区不一致")
	}
	// 来源校验只约束发起会话。目标项目独立决定任务目录和计划归属。
	if dc.TargetProject != "" {
		target, err := normalizeWorkspace(dc.TargetProject)
		return target, sess.ID, err
	}
	return normWS, sess.ID, nil
}

// taskMessageTool 与 dispatch 共用已绑定的后端，执行器和子会话不注册此工具。
type taskMessageTool struct{ backend *dispatchBackend }

func (*taskMessageTool) Name() string { return "task_message" }

func (*taskMessageTool) Description() string {
	return "向本会话下发的运行中 self 任务补充文本指令。排队后在下一次模型调用前接收，不能代替审批或提问回答。"
}

func (*taskMessageTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"},"content":{"type":"string"}},"required":["run_id","content"],"additionalProperties":false}`)
}

func (t *taskMessageTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	p, err := api.DecodeTaskMessageTool(raw)
	if err != nil {
		return "", err
	}
	ws, sid, err := t.backend.resolveScope(ctx)
	if err != nil {
		return "", err
	}
	p.WorkspacePath = ws
	result, err := t.backend.svc.taskMessage(ctx, p, sid)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("补充指令已排队，尚未确认消费。runId=%s inputId=%s", result.RunID, result.InputID), nil
}

// taskAnswerTool 与 dispatch 共用已绑定的后端，执行器和子会话不注册此工具。
// 与 task_message 的区别：task_message 只投递到下一轮 Turn 的输入队列，无法唤醒正
// 阻塞在 ask_user 提问卡片上的任务；task_answer 才是 ask_user 真正等待的应答通道。
type taskAnswerTool struct{ backend *dispatchBackend }

func (*taskAnswerTool) Name() string { return "task_answer" }

func (*taskAnswerTool) Description() string {
	return "按 requestId 直接回答本会话下发的运行中 self 任务挂起的 ask_user 提问，requestId 取自 task_wait/task_get 返回的 pending[].health.question。"
}

func (*taskAnswerTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"},"request_id":{"type":"string"},"answer":{"type":"string"}},"required":["run_id","request_id","answer"],"additionalProperties":false}`)
}

func (t *taskAnswerTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	p, err := api.DecodeTaskAnswerTool(raw)
	if err != nil {
		return "", err
	}
	ws, sid, err := t.backend.resolveScope(ctx)
	if err != nil {
		return "", err
	}
	p.WorkspacePath = ws
	result, err := t.backend.svc.taskAnswer(ctx, p, sid)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("提问已回答。runId=%s requestId=%s", result.RunID, result.RequestID), nil
}

// CatalogDispatch 实现 tools.DispatchBackend：返回可用执行器与模型目录。
func (b *dispatchBackend) CatalogDispatch(ctx context.Context) (tools.DispatchCatalog, error) {
	if _, _, err := b.resolveScope(ctx); err != nil {
		return tools.DispatchCatalog{}, err
	}
	cat, err := b.svc.taskCatalog(ctx)
	if err != nil {
		return tools.DispatchCatalog{}, err
	}
	out := tools.DispatchCatalog{
		DefaultExecutor:   cat.DefaultExecutor,
		DefaultTier:       cat.DefaultTier,
		DefaultTimeoutSec: cat.DefaultTimeoutSec,
		MaxConcurrent:     cat.MaxConcurrent,
		ResultModes:       cat.ResultModes,
		Executors:         make([]tools.DispatchExecutorInfo, 0, len(cat.Executors)),
		Tiers:             make([]tools.DispatchTierInfo, 0, len(cat.Tiers)),
		AggregateModels:   make([]string, 0, len(cat.Models.Aggregate)),
		ProviderModels:    make([]tools.DispatchProviderModels, 0, len(cat.Models.Providers)),
		OfficialModels:    make([]tools.DispatchOfficialModels, 0, len(cat.Models.Official)),
	}
	for _, ex := range cat.Executors {
		out.Executors = append(out.Executors, tools.DispatchExecutorInfo{
			Name:           ex.Name,
			Kind:           ex.Kind,
			Command:        ex.Command,
			PromptMode:     ex.PromptMode,
			LogFormat:      ex.LogFormat,
			ResultMode:     ex.ResultMode,
			RequireSchema:  ex.RequireSchema,
			WSL:            ex.WSL,
			IdleTimeoutSec: ex.IdleTimeoutSec,
		})
	}
	for _, t := range cat.Tiers {
		out.Tiers = append(out.Tiers, tools.DispatchTierInfo{
			Name:          t.Name,
			Endpoint:      t.Endpoint,
			Channel:       t.Channel,
			Model:         t.Model,
			Reasoning:     t.Reasoning,
			ContextWindow: t.ContextWindow,
		})
	}
	for _, m := range cat.Models.Aggregate {
		out.AggregateModels = append(out.AggregateModels, m.ID)
	}
	for _, p := range cat.Models.Providers {
		ids := make([]string, 0, len(p.Models))
		for _, m := range p.Models {
			ids = append(ids, m.ID)
		}
		out.ProviderModels = append(out.ProviderModels, tools.DispatchProviderModels{
			Provider:        p.Provider,
			DisplayName:     p.DisplayName,
			HealthyAccounts: p.HealthyAccounts,
			Models:          ids,
		})
	}
	for _, ep := range cat.Models.Official {
		ids := make([]string, 0, len(ep.Models))
		for _, m := range ep.Models {
			ids = append(ids, m.ID)
		}
		out.OfficialModels = append(out.OfficialModels, tools.DispatchOfficialModels{
			EndpointID: ep.EndpointID,
			Name:       ep.Name,
			Models:     ids,
		})
	}
	return out, nil
}

// PlanDispatch 按目标工作区规划整份清单，保持工具层不依赖服务端协议类型。
func (b *dispatchBackend) PlanDispatch(ctx context.Context, list string, raw json.RawMessage) (string, error) {
	ws, _, err := b.resolveScope(ctx)
	if err != nil {
		return "", err
	}
	p := api.TaskPlanParams{WorkspacePath: ws, ListID: list}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p.Tasks); err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	out, err := b.svc.planTasks(ctx, p)
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(out)
	return string(data), err
}

// SubmitDispatch 实现 tools.DispatchBackend：校验绑定工作区与发起会话后提交任务。
// 结构化指派只选择目录档位，执行命令由服务端解析。
func (b *dispatchBackend) SubmitDispatch(ctx context.Context, req tools.DispatchSubmitRequest) (tools.DispatchStatus, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	if strings.TrimSpace(req.Project) != "" {
		wsPath, err = normalizeWorkspace(req.Project)
		if err != nil {
			return tools.DispatchStatus{}, err
		}
	}
	prompt, err := resolveTaskPrompt(wsPath, req.Prompt, req.PromptFile)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	facts, err := decodeTaskFacts(req.Facts)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	delegation, err := decodeDelegation(req.Delegation)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	rec, created, submitErr := b.svc.submitRequest(ctx, dispatchRequest{
		ListID:         req.ListID,
		SliceID:        req.SliceID,
		TaskID:         req.TaskID,
		TaskUID:        req.TaskUID,
		TaskKind:       req.TaskKind,
		ParentRunID:    req.ParentRunID,
		UserAssignment: req.UserAssignment, AgentAssignment: req.AgentAssignment,
		Facts:           facts,
		Delegation:      delegation,
		Project:         wsPath,
		Scratchpad:      req.Scratchpad,
		Prompt:          prompt,
		Title:           req.Title,
		TimeoutSec:      req.TimeoutSec,
		RequestID:       req.RequestID,
		Origin:          store.DispatchOriginTool,
		SourceSessionID: sessionID,
		Metadata:        string(req.Metadata),
		ResultMode:      req.ResultMode,
		ResultSchema:    req.ResultSchema,
	})
	if submitErr != nil {
		return tools.DispatchStatus{}, submitErr
	}
	latest, getErr := b.svc.d.dispatches.Get(ctx, rec.RunID)
	if getErr != nil {
		return tools.DispatchStatus{}, mapDispatchGetError(getErr, rec.RunID)
	}
	var resultJSON json.RawMessage
	if !api.TaskStatusActive(latest.Status) {
		resultJSON = readResultJSON(latest.ResultPath)
	}
	// 提交后带回服务端实际选中的模型与理由，发起会话无需另查即可核对档位。
	return b.statusWithDecision(ctx, latest, resultJSON, !created)
}

// statusWithDecision 把存储记录转成工具摘要，并合入服务端选型快照中的模型与理由。
func (b *dispatchBackend) statusWithDecision(ctx context.Context, rec store.Dispatch, resultJSON json.RawMessage, reused bool) (tools.DispatchStatus, error) {
	out := toToolDispatchStatusFromTask(toTaskRecord(rec, resultJSON, reused))
	frozen := b.svc.optionalSelection(ctx, rec.RunID)
	out.SelectionMode = frozen.SelectionMode
	if frozen.Selected != nil {
		out.ModelFamily, out.ModelVersion = frozen.Selected.ModelFamily, frozen.Selected.Version
	}
	out.DecisionReason = frozen.Reason
	return out, nil
}

// decodeTaskFacts 解析工具传入的任务事实对象原文；缺省返回 nil，交由服务端按默认事实选型。
// 夹带执行器、档位、模型或授权字段一律拒绝，避免绕过服务端选型。
func decodeTaskFacts(raw json.RawMessage) (*api.TaskFacts, error) {
	trimmed := trimRawJSON(raw)
	if trimmed == nil {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, rpc.InvalidParams("facts 必须是 JSON 对象")
	}
	if err := rejectSelectionMetadata(trimmed); err != nil {
		return nil, err
	}
	var facts api.TaskFacts
	if err := json.Unmarshal(trimmed, &facts); err != nil {
		return nil, rpc.InvalidParams("facts 解析失败：" + err.Error())
	}
	return &facts, nil
}

// decodeDelegation 解析工具传入的委派快照对象原文；缺省返回 nil，由服务端补齐正文摘要。
// 夹带执行器、档位、模型或授权字段一律拒绝。
func decodeDelegation(raw json.RawMessage) (*api.DelegationSnapshot, error) {
	trimmed := trimRawJSON(raw)
	if trimmed == nil {
		return nil, nil
	}
	if trimmed[0] != '{' {
		return nil, rpc.InvalidParams("delegation 必须是 JSON 对象")
	}
	if err := rejectSelectionMetadata(trimmed); err != nil {
		return nil, err
	}
	var delegation api.DelegationSnapshot
	if err := json.Unmarshal(trimmed, &delegation); err != nil {
		return nil, rpc.InvalidParams("delegation 解析失败：" + err.Error())
	}
	return &delegation, nil
}

// trimRawJSON 去掉 JSON 原文首尾空白，把空值与 null 视为未提供。
func trimRawJSON(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	return trimmed
}

// GetDispatch 实现 tools.DispatchBackend：按 runId 获取目标工作区与发起会话内的任务详情。
func (b *dispatchBackend) GetDispatch(ctx context.Context, runID string, includeResult bool) (tools.DispatchStatus, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	id := strings.TrimSpace(runID)
	if id == "" {
		return tools.DispatchStatus{}, rpc.InvalidParams("runId 不能为空")
	}
	rec, getErr := b.svc.d.dispatches.Get(ctx, id)
	if getErr != nil {
		return tools.DispatchStatus{}, mapDispatchGetError(getErr, id)
	}
	if wsErr := checkWorkspaceScope(wsPath, rec.WorkspacePath); wsErr != nil {
		return tools.DispatchStatus{}, wsErr
	}
	if sessErr := checkTaskSessionScope(sessionID, rec); sessErr != nil {
		return tools.DispatchStatus{}, sessErr
	}
	var resultJSON json.RawMessage
	if includeResult {
		resultJSON = readResultJSON(rec.ResultPath)
	}
	return b.statusWithDecision(ctx, rec, resultJSON, false)
}

// AnswerDispatch 实现 tools.DispatchBackend：按 requestId 直接回答绑定范围内运行中
// self 任务挂起的 ask_user 提问，复用 taskAnswer 命中的同一条 resolveQuestion 通道。
func (b *dispatchBackend) AnswerDispatch(ctx context.Context, runID, requestID, answer string) (tools.DispatchStatus, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	if _, answerErr := b.svc.taskAnswer(ctx, api.TaskAnswerParams{
		WorkspacePath: wsPath,
		RunID:         strings.TrimSpace(runID),
		RequestID:     strings.TrimSpace(requestID),
		Answer:        answer,
	}, sessionID); answerErr != nil {
		return tools.DispatchStatus{}, answerErr
	}
	latest, getErr := b.svc.d.dispatches.Get(ctx, strings.TrimSpace(runID))
	if getErr != nil {
		return tools.DispatchStatus{}, mapDispatchGetError(getErr, runID)
	}
	return toToolDispatchStatusFromTask(toTaskRecord(latest, nil, false)), nil
}

// ListDispatches 实现 tools.DispatchBackend：列出当前发起会话在目标工作区内的任务分页结果。
func (b *dispatchBackend) ListDispatches(ctx context.Context, req tools.DispatchListRequest) (tools.DispatchListResult, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchListResult{}, err
	}
	limit := req.Limit
	if limit == 0 {
		limit = api.TaskDefaultListLimit
	}
	if limit < 0 || limit > api.TaskMaxListLimit {
		return tools.DispatchListResult{}, rpc.InvalidParams(fmt.Sprintf("limit 须在 1..%d 之间，实际为 %d", api.TaskMaxListLimit, req.Limit))
	}
	if req.Offset < 0 || req.Offset > api.TaskMaxListOffset {
		return tools.DispatchListResult{}, rpc.InvalidParams(fmt.Sprintf("offset 须在 0..%d 之间，实际为 %d", api.TaskMaxListOffset, req.Offset))
	}
	status := strings.TrimSpace(req.Status)
	switch status {
	case "", api.DispatchStatusQueued, api.DispatchStatusRunning, api.DispatchStatusDone,
		api.DispatchStatusFailed, api.DispatchStatusTimeout, api.DispatchStatusCancelled:
	default:
		return tools.DispatchListResult{}, rpc.InvalidParams(fmt.Sprintf("status 非法：%q", req.Status))
	}
	requestID := strings.TrimSpace(req.RequestID)
	if requestID != "" {
		if err := validateRequestID(requestID); err != nil {
			return tools.DispatchListResult{}, err
		}
	}

	matched, err := b.svc.listSessionTasks(ctx, wsPath, sessionID, status, requestID)
	if err != nil {
		return tools.DispatchListResult{}, err
	}
	total := len(matched)
	out := tools.DispatchListResult{
		Items:  make([]tools.DispatchStatus, 0),
		Total:  total,
		Offset: req.Offset,
		Limit:  limit,
	}
	if req.Offset >= total {
		return out, nil
	}
	end := req.Offset + limit
	if end > total {
		end = total
	}
	for _, item := range matched[req.Offset:end] {
		out.Items = append(out.Items, toToolDispatchStatusFromTask(toTaskRecord(item, nil, false)))
	}
	return out, nil
}

// listSessionTasks 分批扫描工作区任务并过滤出指定发起会话创建的记录。
func (s *dispatchService) listSessionTasks(ctx context.Context, wsPath, sessionID, status, requestID string) ([]store.Dispatch, error) {
	const batchSize = api.TaskMaxListLimit
	matched := make([]store.Dispatch, 0)
	for offset := 0; offset <= api.TaskMaxListOffset; offset += batchSize {
		batch, total, err := s.d.dispatches.ListByWorkspaceFiltered(ctx, wsPath, status, requestID, offset, batchSize)
		if err != nil {
			return nil, mapStoreError(err)
		}
		for _, item := range batch {
			if strings.EqualFold(taskSourceSessionID(item.Metadata), sessionID) {
				matched = append(matched, item)
			}
		}
		if len(batch) < batchSize || offset+len(batch) >= total {
			break
		}
	}
	return matched, nil
}

// WaitDispatches 实现 tools.DispatchBackend：挂起等待目标工作区与发起会话内的单条或多条任务。
func (b *dispatchBackend) WaitDispatches(ctx context.Context, req tools.DispatchWaitRequest) (tools.DispatchWaitResult, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchWaitResult{}, err
	}
	res, waitErr := b.svc.waitTasks(ctx, api.TaskWaitParams{
		WorkspacePath: wsPath,
		RunID:         req.RunID,
		RunIDs:        req.RunIDs,
		Mode:          req.Mode,
		TimeoutSec:    req.TimeoutSec,
		IncludeResult: req.IncludeResult,
	}, taskWaitScope{
		workspacePath:    wsPath,
		requireWorkspace: true,
		sessionID:        sessionID,
	})
	if waitErr != nil {
		return tools.DispatchWaitResult{}, waitErr
	}
	out := tools.DispatchWaitResult{
		Mode:      res.Mode,
		Completed: make([]tools.DispatchStatus, 0, len(res.Completed)),
		Pending:   make([]tools.DispatchStatus, 0, len(res.Pending)),
		TimedOut:  res.TimedOut,
	}
	for _, rec := range res.Completed {
		out.Completed = append(out.Completed, toToolDispatchStatusFromTask(rec))
	}
	for _, rec := range res.Pending {
		out.Pending = append(out.Pending, toToolDispatchStatusFromTask(rec))
	}
	return out, nil
}

// QueryDispatch 实现 tools.DispatchBackend：保留旧 status 动作语义，同时受工作区与会话边界约束。
func (b *dispatchBackend) QueryDispatch(ctx context.Context, runID string, wait bool) (tools.DispatchStatus, error) {
	if !wait {
		return b.GetDispatch(ctx, runID, true)
	}
	res, err := b.WaitDispatches(ctx, tools.DispatchWaitRequest{
		RunID: runID,
		Mode:  api.TaskWaitModeAll,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return b.GetDispatch(context.WithoutCancel(ctx), runID, true)
		}
		return tools.DispatchStatus{}, err
	}
	if len(res.Completed) > 0 {
		return res.Completed[0], nil
	}
	if len(res.Pending) > 0 {
		return res.Pending[0], nil
	}
	return b.GetDispatch(ctx, runID, true)
}

// CancelDispatch 实现 tools.DispatchBackend：核对工作区与发起会话归属后取消目标任务。
func (b *dispatchBackend) CancelDispatch(ctx context.Context, runID string) (tools.DispatchStatus, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchStatus{}, err
	}
	id := strings.TrimSpace(runID)
	if id == "" {
		return tools.DispatchStatus{}, rpc.InvalidParams("runId 不能为空")
	}
	rec, getErr := b.svc.d.dispatches.Get(ctx, id)
	if getErr != nil {
		return tools.DispatchStatus{}, mapDispatchGetError(getErr, id)
	}
	if wsErr := checkWorkspaceScope(wsPath, rec.WorkspacePath); wsErr != nil {
		return tools.DispatchStatus{}, wsErr
	}
	if sessErr := checkTaskSessionScope(sessionID, rec); sessErr != nil {
		return tools.DispatchStatus{}, sessErr
	}
	cancelled, cancelErr := b.svc.taskCancel(ctx, api.TaskCancelParams{
		RunID:         id,
		WorkspacePath: wsPath,
	})
	if cancelErr != nil {
		return tools.DispatchStatus{}, cancelErr
	}
	return toToolDispatchStatusFromTask(cancelled), nil
}

// GetDecision 实现 tools.DispatchBackend：返回目标工作区与会话内一次运行的选型决策证据。
// 发起会话只能查询自己在目标项目下发的运行。
func (b *dispatchBackend) GetDecision(ctx context.Context, req tools.DispatchDecisionRequest) (tools.DispatchDecision, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchDecision{}, err
	}
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		return tools.DispatchDecision{}, rpc.InvalidParams("runId 不能为空")
	}
	rec, getErr := b.svc.d.dispatches.Get(ctx, runID)
	if getErr != nil {
		return tools.DispatchDecision{}, mapDispatchGetError(getErr, runID)
	}
	if wsErr := checkWorkspaceScope(wsPath, rec.WorkspacePath); wsErr != nil {
		return tools.DispatchDecision{}, wsErr
	}
	if sessErr := checkTaskSessionScope(sessionID, rec); sessErr != nil {
		return tools.DispatchDecision{}, sessErr
	}
	detail, err := b.selectionService().getDecisionWithCaller(ctx, reviewCaller{boundSessionID: sessionID}, api.SelectionDecisionGetParams{
		WorkspacePath: wsPath,
		RunID:         runID,
	})
	if err != nil {
		return tools.DispatchDecision{}, err
	}
	return toToolDispatchDecision(detail), nil
}

// selectionService 复用选型服务的决策查询与评价提交实现，
// 避免在工具适配层重复校验与事件发布逻辑。
func (b *dispatchBackend) selectionService() *selectionService {
	return &selectionService{d: b.svc.d, dispatches: b.svc}
}

// SubmitReview 实现 tools.DispatchBackend：以主 Agent 身份提交结构化验收评价。
// 幂等键由调用方提供，重复回报命中同一键时返回既有记录而不重复加分；跨会话写入被拒绝。
func (b *dispatchBackend) SubmitReview(ctx context.Context, req tools.DispatchReviewRequest) (tools.DispatchReviewRecord, error) {
	wsPath, sessionID, err := b.resolveScope(ctx)
	if err != nil {
		return tools.DispatchReviewRecord{}, err
	}
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		return tools.DispatchReviewRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	// 工具入口只能提交主 Agent 评价；用户纠正必须经桌面端，不能由委派会话伪造。
	kind := strings.ToLower(strings.TrimSpace(req.ReviewerKind))
	if kind == "" {
		kind = api.ReviewerKindMainAgent
	}
	if kind != api.ReviewerKindMainAgent {
		return tools.DispatchReviewRecord{}, rpc.InvalidParams("委派会话只能提交主 Agent 评价，用户纠正请经桌面端提交")
	}
	rec, getErr := b.svc.d.dispatches.Get(ctx, runID)
	if getErr != nil {
		return tools.DispatchReviewRecord{}, mapDispatchGetError(getErr, runID)
	}
	if wsErr := checkWorkspaceScope(wsPath, rec.WorkspacePath); wsErr != nil {
		return tools.DispatchReviewRecord{}, wsErr
	}
	if sessErr := checkTaskSessionScope(sessionID, rec); sessErr != nil {
		return tools.DispatchReviewRecord{}, sessErr
	}
	saved, err := b.selectionService().submitReviewWithCaller(ctx, reviewCaller{boundSessionID: sessionID}, api.SelectionReviewSubmitParams{
		WorkspacePath:           wsPath,
		RunID:                   runID,
		IdempotencyKey:          strings.TrimSpace(req.IdempotencyKey),
		DeliveryStatus:          strings.TrimSpace(req.DeliveryStatus),
		Responsibility:          strings.TrimSpace(req.Responsibility),
		Remediation:             strings.TrimSpace(req.Remediation),
		RemediationRounds:       req.RemediationRounds,
		RemediationFilesChanged: req.RemediationFilesChanged,
		RemediationElapsedSec:   req.RemediationElapsedSec,
		ReviewerKind:            kind,
		Criteria:                toAPICriteria(req.Criteria),
		Evidence:                toAPIEvidence(req.Evidence),
		Summary:                 req.Summary,
		Notes:                   req.Notes,
		CorrectsReviewID:        req.CorrectsReviewID,
		Void:                    req.Void,
		VoidReason:              req.VoidReason,
	})
	if err != nil {
		return tools.DispatchReviewRecord{}, err
	}
	return toToolDispatchReview(saved), nil
}

// toAPICriteria 把工具侧验收条目转换为服务端契约结构。
func toAPICriteria(items []tools.DispatchReviewCriterion) []api.ReviewCriterionResult {
	if len(items) == 0 {
		return nil
	}
	out := make([]api.ReviewCriterionResult, 0, len(items))
	for _, item := range items {
		out = append(out, api.ReviewCriterionResult{
			Criterion: item.Criterion, Passed: item.Passed, Evidence: item.Evidence, Note: item.Note,
		})
	}
	return out
}

// toAPIEvidence 把工具侧客观证据转换为服务端契约结构。
func toAPIEvidence(ev *tools.DispatchReviewEvidence) *api.ReviewEvidence {
	if ev == nil {
		return nil
	}
	out := &api.ReviewEvidence{
		BuildPassed: ev.BuildPassed, TestsPassed: ev.TestsPassed,
		FilesChanged: ev.FilesChanged, ExitCode: ev.ExitCode,
		ElapsedSec: ev.ElapsedSec, LogExcerpt: ev.LogExcerpt,
	}
	for _, cmd := range ev.VerifyCommands {
		out.VerifyCommands = append(out.VerifyCommands, api.VerifyCommandEvidence{
			Cmd: cmd.Cmd, ExitCode: cmd.ExitCode, Summary: cmd.Summary,
		})
	}
	return out
}

// toToolDispatchDecision 把服务端决策证据转换为工具侧结构，避免 tools 反向依赖 api。
func toToolDispatchDecision(d api.SelectionDecisionDetail) tools.DispatchDecision {
	out := tools.DispatchDecision{
		RunID: d.RunID, TaskUID: d.TaskUID, TaskKind: d.TaskKind, TaskID: d.TaskID,
		WorkspacePath: d.WorkspacePath, Status: d.Status, ResultStatus: d.ResultStatus,
		SelectionMode: d.SelectionMode, Frozen: d.Frozen,
	}
	if d.Decision != nil {
		snap := d.Decision
		out.PolicyVersion = snap.PolicyVersion
		out.Reason = snap.Reason
		out.NoCandidateReason = snap.NoCandidateReason
		out.ManualOverride = snap.ManualOverride
		out.Escalated = snap.Escalated
		out.FallbackUsed = snap.FallbackUsed
		out.SelectedFinalScore = snap.SelectedFinalScore
		if snap.Selected != nil {
			out.Selected = &tools.DispatchDecisionCandidate{
				Executor: snap.Selected.Executor, TierName: snap.Selected.TierName,
				Provider: snap.Selected.Provider, ModelID: snap.Selected.ModelID,
				Reasoning: snap.Selected.Reasoning, Version: snap.Selected.Version,
				Eligible: true,
			}
		}
		for _, c := range snap.Candidates {
			item := tools.DispatchDecisionCandidate{
				Executor: c.Candidate.Executor, TierName: c.Candidate.TierName,
				Provider: c.Candidate.Provider, ModelID: c.Candidate.ModelID,
				Reasoning: c.Candidate.Reasoning, Version: c.Candidate.Version,
				Eligible: c.Eligible, ExcludedReasons: c.ExcludedReasons,
				FinalScore: c.FinalScore, CostKnown: c.Cost.Known,
				CostAmount: c.Cost.Amount, Reason: c.Reason,
			}
			out.Candidates = append(out.Candidates, item)
		}
	}
	if d.Review != nil {
		review := toToolDispatchReview(*d.Review)
		out.Review = &review
	}
	return out
}

// toToolDispatchReview 把服务端评价记录转换为工具侧结构。
func toToolDispatchReview(rec api.TaskReviewRecord) tools.DispatchReviewRecord {
	out := tools.DispatchReviewRecord{
		ReviewID: rec.ReviewID, Revision: rec.Revision, PreviousReviewID: rec.PreviousReviewID,
		RunID: rec.RunID, TaskUID: rec.TaskUID,
		ExecutionStatus: rec.ExecutionStatus, DeliveryStatus: rec.DeliveryStatus,
		ReviewStatus: rec.ReviewStatus, Grade: rec.Grade, CountsTowardSample: rec.CountsTowardSample,
		Responsibility: rec.Responsibility, Remediation: rec.Remediation,
		ReviewerKind: rec.ReviewerKind, ReviewerID: rec.ReviewerID,
		IsUserCorrection: rec.IsUserCorrection, Voided: rec.Voided, VoidReason: rec.VoidReason,
		Summary: rec.Summary, Notes: rec.Notes, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
	}
	for _, c := range rec.Criteria {
		out.Criteria = append(out.Criteria, tools.DispatchReviewCriterion{
			Criterion: c.Criterion, Passed: c.Passed, Evidence: c.Evidence, Note: c.Note,
		})
	}
	if ev := rec.Evidence; ev != nil {
		item := &tools.DispatchReviewEvidence{
			BuildPassed: ev.BuildPassed, TestsPassed: ev.TestsPassed,
			FilesChanged: ev.FilesChanged, ExitCode: ev.ExitCode,
			ElapsedSec: ev.ElapsedSec, LogExcerpt: ev.LogExcerpt,
		}
		for _, cmd := range ev.VerifyCommands {
			item.VerifyCommands = append(item.VerifyCommands, tools.DispatchVerifyCommand{
				Cmd: cmd.Cmd, ExitCode: cmd.ExitCode, Summary: cmd.Summary,
			})
		}
		out.Evidence = item
	}
	return out
}

// toToolDispatchStatusFromTask 把通用任务记录转换为工具侧摘要。
func toToolDispatchStatusFromTask(rec api.TaskRecord) tools.DispatchStatus {
	execName := strings.TrimSpace(rec.Executor)
	if execName == "" {
		execName = dispatchExecutorSelf
	}
	st := tools.DispatchStatus{
		RunID:        rec.RunID,
		Title:        rec.Title,
		Executor:     execName,
		Tier:         rec.Tier,
		SessionID:    rec.SessionID,
		ListID:       rec.ListID,
		SliceID:      rec.SliceID,
		RequestID:    rec.RequestID,
		Seq:          rec.Seq,
		Reused:       rec.Reused,
		Status:       rec.Status,
		ResultStatus: rec.ResultStatus,
		ExitCode:     rec.ExitCode,
		FilesChanged: rec.FilesChanged,
		LogPath:      rec.LogPath,
		ResultPath:   rec.ResultPath,
		ErrorMessage: rec.ErrorMessage,
		ElapsedSec:   rec.ElapsedSec,
		Final:        !api.TaskStatusActive(rec.Status),
	}
	if len(rec.ResultJSON) > 0 {
		st.ResultJSON = string(rec.ResultJSON)
	}
	st.Health = toToolDispatchHealth(rec.Health)
	return st
}

// toToolDispatchHealth 把 TaskHealth（含挂起提问原文）转换为工具侧的轻量结构，
// 避免 tools 包反向 import daemon/api。
func toToolDispatchHealth(h *api.TaskHealth) *tools.DispatchHealth {
	if h == nil {
		return nil
	}
	out := &tools.DispatchHealth{
		State:          h.State,
		Phase:          h.Phase,
		IdleSec:        h.IdleSec,
		LastLogSnippet: h.LastLogSnippet,
		Detail:         h.Detail,
	}
	if h.Question != nil {
		out.Question = &tools.DispatchQuestion{
			RequestID: h.Question.RequestID,
			Question:  h.Question.Question,
			Options:   h.Question.Options,
		}
	}
	return out
}
