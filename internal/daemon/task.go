package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 通用任务 RPC 入口：复用 dispatch 服务的受理、查询、列表与取消，
// runId 贯穿全部入口；跨项目操作沿用任务创建时指定的目标工作区。

func (s *dispatchService) taskSubmit(ctx context.Context, p api.TaskSubmitParams) (api.TaskRecord, error) {
	return s.submitTask(ctx, p, nil)
}

// submitDesktopTask 仅供独立的桌面确认入口调用。握手类型由客户端声明，还须核对当前连接占用的工作区。
func (s *dispatchService) submitDesktopTask(ctx context.Context, windows *windowService, conn *rpc.Conn, p api.TaskSubmitParams, key api.ModelCandidateKey, reason string) (api.TaskRecord, error) {
	if windows == nil || conn == nil || conn.ClientInfo().Client != api.ClientDesktop {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型仅允许已绑定的桌面窗口")
	}
	windows.mu.Lock()
	claim, ok := windows.byConn[conn]
	ownsWorkspace := ok && windows.byWorkspace[claim.normKey] == conn
	windows.mu.Unlock()
	if !ownsWorkspace || checkWorkspaceScope(p.WorkspacePath, claim.workspacePath) != nil {
		return api.TaskRecord{}, rpc.InvalidParams("当前窗口未绑定任务工作区")
	}
	if key.Executor == "" || key.TierName == "" || strings.TrimSpace(reason) == "" || strings.TrimSpace(p.RequestID) == "" {
		return api.TaskRecord{}, rpc.InvalidParams("手动选型须提供请求键、目录档位和确认原因")
	}
	return s.submitTask(ctx, p, &desktopChoice{Candidate: key, Reason: reason, WindowID: claim.windowID})
}

func (s *dispatchService) submitTask(ctx context.Context, p api.TaskSubmitParams, manual *desktopChoice) (api.TaskRecord, error) {
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return api.TaskRecord{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	rec, created, err := s.submitRequest(ctx, dispatchRequest{
		Project: p.WorkspacePath, Prompt: p.Prompt, PromptFile: p.PromptFile, Title: p.Title,
		Tier: p.Tier, Executor: p.Executor, Coord: p.Coord, ModelSource: p.ModelSource, ModelID: p.ModelID, Reasoning: p.Reasoning,
		ListID: p.ListID, SliceID: p.SliceID, TaskID: p.TaskID, TaskUID: p.TaskUID, TaskKind: p.TaskKind, ParentRunID: p.ParentRunID,
		UserAssignment: p.UserAssignment, AgentAssignment: p.AgentAssignment,
		Facts: p.Facts, Delegation: p.Delegation, manual: manual,
		RequestID: p.RequestID, Origin: store.DispatchOriginRPC, Metadata: string(p.Metadata),
		Scratchpad: p.Scratchpad, TimeoutSec: p.TimeoutSec, ResultMode: p.ResultMode, ResultSchema: p.ResultSchema,
	})
	if err != nil {
		return api.TaskRecord{}, err
	}
	out, err := s.taskGet(ctx, api.TaskGetParams{RunID: rec.RunID, WorkspacePath: p.WorkspacePath, IncludeDecision: true, IncludeDelegation: true})
	out.Reused = !created
	return out, err
}

// resolveTaskPrompt 在 prompt 与 promptFile 之间二选一：同时提供或都为空均拒绝，
// 相对文件路径按目标工作区解析，读取后保留原文文本（不拼接 HTML、不注入 DOM）。
func resolveTaskPrompt(project, prompt, promptFile string) (string, error) {
	hasPrompt := strings.TrimSpace(prompt) != ""
	hasFile := strings.TrimSpace(promptFile) != ""
	switch {
	case hasPrompt && hasFile:
		return "", rpc.InvalidParams("prompt 与 promptFile 只能二选一")
	case !hasPrompt && !hasFile:
		return "", rpc.InvalidParams("prompt 与 promptFile 至少提供一个")
	case hasPrompt:
		return prompt, nil
	}
	path := strings.TrimSpace(promptFile)
	if !filepath.IsAbs(path) {
		path = filepath.Join(project, path)
	}
	norm, err := store.NormalizePath(path)
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	info, statErr := os.Stat(norm)
	if statErr != nil || info.IsDir() {
		return "", rpc.InvalidParams(fmt.Sprintf("prompt 文件不存在：%s", norm))
	}
	raw, readErr := os.ReadFile(norm)
	if readErr != nil {
		return "", rpc.InternalError(fmt.Sprintf("读取 prompt 文件失败：%v", readErr))
	}
	body := strings.TrimSpace(string(raw))
	if body == "" {
		return "", rpc.InvalidParams(fmt.Sprintf("prompt 文件为空：%s", norm))
	}
	return body, nil
}

// taskGet 按 runId 取回任务记录；限定到请求指定的工作区，跨工作区访问被拒绝。
func (s *dispatchService) taskGet(ctx context.Context, p api.TaskGetParams) (api.TaskRecord, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.TaskRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return api.TaskRecord{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.TaskRecord{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(p.WorkspacePath, rec.WorkspacePath); err != nil {
		return api.TaskRecord{}, err
	}
	var resultJSON json.RawMessage
	if p.IncludeResult {
		resultJSON = readResultJSON(rec.ResultPath)
	}
	out := toTaskRecord(rec, resultJSON, false)
	if p.IncludeDecision || p.IncludeDelegation {
		frozen := s.optionalSelection(ctx, runID)
		out.TaskUID, out.TaskKind, out.TaskID = frozen.TaskUID, frozen.TaskKind, rec.SliceID
		out.ParentRunID, out.Attempt, out.SelectionMode = frozen.ParentRunID, frozen.Attempt, frozen.SelectionMode
		out.Facts = frozen.TaskFactsSnapshot
		if frozen.Selected != nil {
			out.ModelFamily, out.ModelVersion = frozen.Selected.ModelFamily, frozen.Selected.Version
			if p.IncludeDecision {
				out.Decision = &frozen.SelectionDecisionSnapshot
			}
		}
		if p.IncludeDelegation {
			out.Delegation = frozen.Delegation
		}
	}
	return out, nil
}

// taskList 按工作区返回任务列表，支持状态、请求键过滤与分页；
// 对 limit、offset 设上限并拒绝非法值，避免无界扫描。
func (s *dispatchService) taskList(ctx context.Context, p api.TaskListParams) (api.TaskListResult, error) {
	workspace := strings.TrimSpace(p.WorkspacePath)
	if workspace == "" {
		return api.TaskListResult{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	wsPath, err := normalizeWorkspace(workspace)
	if err != nil {
		return api.TaskListResult{}, err
	}
	limit := p.Limit
	if limit == 0 {
		limit = api.TaskDefaultListLimit
	}
	if limit < 0 || limit > api.TaskMaxListLimit {
		return api.TaskListResult{}, rpc.InvalidParams(fmt.Sprintf("limit 须在 1..%d 之间，实际为 %d", api.TaskMaxListLimit, p.Limit))
	}
	if p.Offset < 0 || p.Offset > api.TaskMaxListOffset {
		return api.TaskListResult{}, rpc.InvalidParams(fmt.Sprintf("offset 须在 0..%d 之间，实际为 %d", api.TaskMaxListOffset, p.Offset))
	}
	status := strings.TrimSpace(p.Status)
	switch status {
	case "", api.DispatchStatusQueued, api.DispatchStatusRunning, api.DispatchStatusDone,
		api.DispatchStatusFailed, api.DispatchStatusTimeout, api.DispatchStatusCancelled:
	default:
		return api.TaskListResult{}, rpc.InvalidParams(fmt.Sprintf("status 非法：%q", p.Status))
	}
	requestID := strings.TrimSpace(p.RequestID)
	if requestID != "" {
		if err := validateRequestID(requestID); err != nil {
			return api.TaskListResult{}, err
		}
	}
	items, total, err := s.d.dispatches.ListByWorkspaceFiltered(ctx, wsPath, status, requestID, p.Offset, limit)
	if err != nil {
		return api.TaskListResult{}, mapStoreError(err)
	}
	res := api.TaskListResult{
		Items:  make([]api.TaskRecord, 0, len(items)),
		Total:  total,
		Offset: p.Offset,
		Limit:  limit,
	}
	for _, item := range items {
		res.Items = append(res.Items, toTaskRecord(item, nil, false))
	}
	return res, nil
}

// taskCancel 取消一条任务：排队项只条件更新为取消、不启动执行；运行项取消句柄并回收一次 WIP；
// 越权取消（工作区不匹配）被拒绝。
func (s *dispatchService) taskCancel(ctx context.Context, p api.TaskCancelParams) (api.TaskRecord, error) {
	runID := strings.TrimSpace(p.RunID)
	if runID == "" {
		return api.TaskRecord{}, rpc.InvalidParams("runId 不能为空")
	}
	if strings.TrimSpace(p.WorkspacePath) == "" {
		return api.TaskRecord{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	rec, err := s.d.dispatches.Get(ctx, runID)
	if err != nil {
		return api.TaskRecord{}, mapDispatchGetError(err, runID)
	}
	if err := checkWorkspaceScope(p.WorkspacePath, rec.WorkspacePath); err != nil {
		return api.TaskRecord{}, err
	}

	// 工作区校验期间队列可能已推进，由统一取消入口在受理锁内判定最新状态。
	_, cancelErr := s.cancel(ctx, api.DispatchCancelParams{RunID: runID})
	if cancelErr != nil {
		return api.TaskRecord{}, cancelErr
	}
	latest, getErr := s.d.dispatches.Get(ctx, runID)
	if getErr != nil {
		return api.TaskRecord{}, mapDispatchGetError(getErr, runID)
	}
	return toTaskRecord(latest, nil, false), nil
}

// checkWorkspaceScope 校验请求指定的工作区与记录所属工作区一致，避免在错误的目标目录操作任务。
func checkWorkspaceScope(requested, recordWorkspace string) error {
	trimmed := strings.TrimSpace(requested)
	if trimmed == "" {
		return rpc.InvalidParams("workspacePath 不能为空")
	}
	norm, err := store.NormalizePath(trimmed)
	if err != nil {
		return rpc.InvalidParams(err.Error())
	}
	if !strings.EqualFold(norm, recordWorkspace) {
		return rpc.InvalidParams("目标工作区与任务记录不一致，请指定下发时使用的 workspacePath 或 project")
	}
	return nil
}
