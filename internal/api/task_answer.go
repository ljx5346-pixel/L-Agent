package api

import (
	"encoding/json"
)

// TaskAnswer 按 requestId 直接回答挂起中的 self 任务提问（ask_user），
// 走 session.answer 同一条 resolveQuestion 通道；与 task.message 的区别见 TaskAnswerParams 注释。
var TaskAnswer = Method[TaskAnswerParams, TaskAnswerResult]{"task.answer"}

// TaskAnswerParams 是 task.answer 的入参。
// task.message 把补充指令压入 self 执行器下一轮 Turn 的输入队列，无法唤醒正阻塞在
// ask_user 工具调用里的任务；task.answer 直接命中 ask_user 等待的那个应答通道
// （sessionRun.resolveQuestion），requestId 来自 task.wait/task.get 返回的
// TaskHealth.Question.RequestID。
type TaskAnswerParams struct {
	// WorkspacePath 是已绑定的工作目录，服务端据此核对目标 runId 归属。
	WorkspacePath string `json:"workspacePath"`
	// RunID 是下发任务的运行标识。
	RunID string `json:"runId"`
	// SessionID 可选，用于核对目标执行会话，不能指定发起会话。
	SessionID string `json:"sessionId,omitempty"`
	// RequestID 是待回答的提问请求标识（TaskHealth.Question.RequestID）。
	RequestID string `json:"requestId"`
	// Answer 是要回填给 ask_user 工具调用的回答正文；提问带 options 时建议原样填入其中一项。
	Answer string `json:"answer"`
}

// TaskAnswerResult 是 task.answer 的返回结果。
type TaskAnswerResult struct {
	RunID     string `json:"runId"`
	SessionID string `json:"sessionId"`
	RequestID string `json:"requestId"`
	// Resolved 为 true 表示应答已写入通道，ask_user 调用会在当前轮次内返回。
	Resolved bool `json:"resolved"`
}

func (p *TaskAnswerParams) UnmarshalJSON(raw []byte) error {
	return decodeMessageFields(raw, map[string]*string{
		"workspacePath": &p.WorkspacePath, "runId": &p.RunID, "sessionId": &p.SessionID,
		"requestId": &p.RequestID, "answer": &p.Answer,
	})
}

// DecodeTaskAnswerTool 只接受模型可提供的字段，工作区和来源由工具后端绑定。
func DecodeTaskAnswerTool(raw json.RawMessage) (TaskAnswerParams, error) {
	var p TaskAnswerParams
	err := decodeMessageFields(raw, map[string]*string{
		"run_id": &p.RunID, "request_id": &p.RequestID, "answer": &p.Answer,
	})
	return p, err
}
