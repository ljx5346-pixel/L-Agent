package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 通用任务 RPC 入口：复用 dispatch 服务的受理、查询、列表与取消，
// runId 贯穿全部入口；所有操作限定到请求指定的工作区，拒绝跨工作区访问。

// taskSubmit 实现 task.submit：校验 prompt 与 promptFile 二选一，文件路径按绑定工作区解析，
// 其余受理与旧 dispatch.submit 走同一条链路，普通任务不要求清单与切片。
func (s *dispatchService) taskSubmit(ctx context.Context, p api.TaskSubmitParams) (api.TaskRecord, error) {
	workspace := strings.TrimSpace(p.WorkspacePath)
	if workspace == "" {
		return api.TaskRecord{}, rpc.InvalidParams("workspacePath 不能为空")
	}
	project, err := normalizeWorkspace(workspace)
	if err != nil {
		return api.TaskRecord{}, err
	}
	prompt, err := resolveTaskPrompt(project, p.Prompt, p.PromptFile)
	if err != nil {
		return api.TaskRecord{}, err
	}
	rec, created, submitErr := s.submitRequest(ctx, dispatchRequest{
		Tier:         p.Tier,
		Executor:     p.Executor,
		Coord:        p.Coord,
		ListID:       p.ListID,
		SliceID:      p.SliceID,
		Project:      project,
		Scratchpad:   p.Scratchpad,
		Prompt:       prompt,
		Title:        p.Title,
		TimeoutSec:   p.TimeoutSec,
		RequestID:    p.RequestID,
		Origin:       store.DispatchOriginRPC,
		Metadata:     string(p.Metadata),
		ResultMode:   p.ResultMode,
		ResultSchema: p.ResultSchema,
		ModelSource:  p.ModelSource,
		ModelID:      p.ModelID,
		Reasoning:    p.Reasoning,
	})
	if submitErr != nil {
		return api.TaskRecord{}, submitErr
	}
	// 按 runId 重新读取记录，确保返回的是当前持久化状态；未新建时标记命中回执。
	latest, getErr := s.d.dispatches.Get(ctx, rec.RunID)
	if getErr != nil {
		return api.TaskRecord{}, mapDispatchGetError(getErr, rec.RunID)
	}
	return toTaskRecord(latest, nil, !created), nil
}

// resolveTaskPrompt 在 prompt 与 promptFile 之间二选一：同时提供或都为空均拒绝，
// 相对文件路径按绑定的工作区解析，读取后保留原文文本（不拼接 HTML、不注入 DOM）。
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
	return toTaskRecord(rec, resultJSON, false), nil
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

	// 排队项：条件更新为取消，后续队列推进不会再启动它。
	if rec.Status == store.DispatchStatusQueued {
		cancelled, ok, cancelErr := s.d.dispatches.FinishIfActive(ctx, runID, store.DispatchFinish{
			Status:       store.DispatchStatusCancelled,
			ExitCode:     dispatchExitAbnormal,
			ErrorMessage: "排队任务被取消",
			FinishedAt:   time.Now().UnixMilli(),
		})
		if cancelErr != nil {
			return api.TaskRecord{}, mapStoreError(cancelErr)
		}
		if ok {
			s.publishTaskUpdated(cancelled)
			s.publishTaskFinished(cancelled, store.DispatchFinish{Status: cancelled.ResultStatus, ErrorMessage: cancelled.ErrorMessage})
			s.notifyStatus()
		}
		return toTaskRecord(cancelled, nil, false), nil
	}

	// 运行项：交由既有取消路径处理，终态由执行器收尾写回，WIP 只释放一次。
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

// checkWorkspaceScope 校验请求指定的工作区与记录所属工作区一致，不一致即拒绝跨工作区访问。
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
		return rpc.InvalidParams("工作区与任务记录不一致，拒绝跨工作区访问")
	}
	return nil
}
