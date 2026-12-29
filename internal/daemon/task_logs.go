package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 任务日志观测：托管运行复用 logwatchService 的直推流（openPush 登记、按 runId 关联），
// 独立观察按文件路径走 open（允许目标文件尚未创建）。两种入口都限定到请求绑定的工作区。

// taskLogsOpen 实现 task.logs.open：runId 非空时复用托管运行的直推流，否则按路径独立跟随文件。
func (s *logwatchService) taskLogsOpen(p api.TaskLogsOpenParams) (api.LogStreamMeta, error) {
	workspace, err := normalizeTaskLogWorkspace(p.WorkspacePath)
	if err != nil {
		return api.LogStreamMeta{}, err
	}
	if streamID := strings.TrimSpace(p.StreamID); streamID != "" {
		stream := s.lookupStream(streamID)
		if stream == nil {
			return api.LogStreamMeta{}, logwatchNotFound(streamID)
		}
		meta := stream.snapshot()
		if !strings.EqualFold(meta.WorkspacePath, workspace) {
			return api.LogStreamMeta{}, rpc.InvalidParams("工作区与日志流不一致，拒绝跨工作区访问日志")
		}
		s.resumeDetached(streamID)
		return meta, nil
	}
	runID := strings.TrimSpace(p.RunID)
	if runID != "" {
		return s.openRunLog(workspace, runID, p)
	}
	path := strings.TrimSpace(p.Path)
	if path == "" {
		return api.LogStreamMeta{}, rpc.InvalidParams("runId 与 path 至少提供一个")
	}
	// 同一工作区下已打开的文件跟随流直接复用，重新订阅时历史序号保持连续。
	if existing := s.lookupByPath(workspace, path); existing != nil {
		return existing.snapshot(), nil
	}
	return s.open(api.LogwatchOpenParams{
		Path:          path,
		Format:        p.Format,
		Title:         p.Title,
		WorkspacePath: workspace,
	})
}

// openRunLog 按 runId 定位托管运行的日志流：未登记时复用该运行的日志路径打开文件跟随。
func (s *logwatchService) openRunLog(workspace, runID string, p api.TaskLogsOpenParams) (api.LogStreamMeta, error) {
	rec, err := s.d.dispatches.Get(context.Background(), runID)
	if err != nil {
		return api.LogStreamMeta{}, mapDispatchGetError(err, runID)
	}
	if !strings.EqualFold(rec.WorkspacePath, workspace) {
		return api.LogStreamMeta{}, rpc.InvalidParams("工作区与任务记录不一致，拒绝跨工作区访问日志")
	}
	if streamID, ok := s.lookupByRun(runID); ok {
		s.resumeDetached(streamID)
		if stream := s.lookupStream(streamID); stream != nil {
			return stream.snapshot(), nil
		}
	}
	// 运行已登记但流被显式关闭或未登记（如重启恢复）：按记录中的日志路径独立跟随。
	if strings.TrimSpace(rec.LogPath) == "" {
		return api.LogStreamMeta{}, rpc.InvalidParams(fmt.Sprintf("运行 %s 没有日志路径", runID))
	}
	title := strings.TrimSpace(p.Title)
	if title == "" {
		title = firstNonEmptyLog(rec.Title, rec.SliceID, runID)
	}
	return s.open(api.LogwatchOpenParams{
		Path:          rec.LogPath,
		Format:        p.Format,
		Title:         title,
		WorkspacePath: workspace,
		RunID:         runID,
	})
}

// taskLogsTail 实现 task.logs.tail：按 streamId 或 runId 定位日志流，返回序号大于 afterSeq 的行。
func (s *logwatchService) taskLogsTail(p api.TaskLogsTailParams) (api.LogwatchTailResult, error) {
	workspace, err := normalizeTaskLogWorkspace(p.WorkspacePath)
	if err != nil {
		return api.LogwatchTailResult{}, err
	}
	stream, err := s.resolveTaskLogStream(workspace, p.StreamID, p.RunID)
	if err != nil {
		return api.LogwatchTailResult{}, err
	}
	return logTailPage(stream.f, p.AfterSeq, p.Limit)
}

// taskLogsClose 实现 task.logs.close：只释放该订阅，托管运行继续执行，可重新打开查看。
func (s *logwatchService) taskLogsClose(p api.TaskLogsCloseParams) error {
	workspace, err := normalizeTaskLogWorkspace(p.WorkspacePath)
	if err != nil {
		return err
	}
	id := strings.TrimSpace(p.StreamID)
	if id == "" {
		runID := strings.TrimSpace(p.RunID)
		if runID == "" {
			return rpc.InvalidParams("streamId 与 runId 至少提供一个")
		}
		resolved, ok := s.lookupByRun(runID)
		if !ok {
			return logwatchNotFound(runID)
		}
		id = resolved
	}
	stream := s.lookupStream(id)
	if stream == nil {
		return logwatchNotFound(id)
	}
	if meta := stream.snapshot(); !strings.EqualFold(meta.WorkspacePath, workspace) {
		return rpc.InvalidParams("工作区与日志流不一致，拒绝跨工作区关闭日志")
	}
	return s.close(id)
}

// resolveTaskLogStream 按 streamId 或 runId 找到日志流，并校验其工作区归属。
func (s *logwatchService) resolveTaskLogStream(workspace, streamID, runID string) (*logStream, error) {
	id := strings.TrimSpace(streamID)
	if id == "" {
		run := strings.TrimSpace(runID)
		if run == "" {
			return nil, rpc.InvalidParams("streamId 与 runId 至少提供一个")
		}
		resolved, ok := s.lookupByRun(run)
		if !ok {
			// 运行未登记流时按记录中的日志路径临时打开，供断线后继续读取；标记为隐式流由空闲超时自动回收。
			meta, err := s.openRunLog(workspace, run, api.TaskLogsOpenParams{WorkspacePath: workspace})
			if err != nil {
				return nil, err
			}
			id = meta.StreamID
			if implicitStream := s.lookupStream(id); implicitStream != nil {
				implicitStream.setImplicit()
			}
		} else {
			id = resolved
		}
	}
	stream := s.lookupStream(id)
	if stream == nil {
		return nil, logwatchNotFound(id)
	}
	stream.touch()
	meta := stream.snapshot()
	if !strings.EqualFold(meta.WorkspacePath, workspace) {
		return nil, rpc.InvalidParams("工作区与日志流不一致，拒绝跨工作区访问日志")
	}
	return stream, nil
}

// normalizeTaskLogWorkspace 校验并归一化日志观测绑定的工作区目录。
func normalizeTaskLogWorkspace(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", rpc.InvalidParams("workspacePath 不能为空")
	}
	norm, err := store.NormalizePath(trimmed)
	if err != nil {
		return "", rpc.InvalidParams(err.Error())
	}
	return norm, nil
}

// firstNonEmptyLog 返回首个非空字符串，供标题缺省值依次回落。
func firstNonEmptyLog(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
