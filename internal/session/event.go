// Package session 提供只追加 JSONL 会话日志、消息推导、恢复与分叉、超长输出落盘与上下文自动压缩。
// 本包仅依赖 internal/llm 与 internal/paths。
package session

import (
	"encoding/json"
	"fmt"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

// 会话事件类型常量（对应 M1 技术方案表 4-1）。
const (
	EventSessionMeta      = "session.meta"
	EventTurnStart        = "turn.start"
	EventTurnEnd          = "turn.end"
	EventUserMessage      = "message.user"
	EventAssistantMessage = "message.assistant"
	EventToolResult       = "tool.result"
	EventContextSummary   = "context.summary"
	EventApprovalDecision = "approval.decision"
	EventTodoUpdated      = "todo.updated"
)

// 会话运行模式常量。
const (
	ModeInteractive = "interactive"
	ModeExecutor    = "executor"
	ModeSubagent    = "subagent"
)

// 轮次结束原因常量。
const (
	TurnReasonCompleted = "completed"
	TurnReasonCancelled = "cancelled"
	TurnReasonError     = "error"
)

// 审批决策常量。
const (
	DecisionAllow  = "allow"
	DecisionAlways = "always"
	DecisionDeny   = "deny"
)

// Event 是会话 JSONL 日志中的单条事件记录。
type Event struct {
	Seq  int64           `json:"seq"`
	TS   int64           `json:"ts"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// DecodeData 将事件负载反序列化到目标结构体。
func (e Event) DecodeData(dst any) error {
	if len(e.Data) == 0 {
		return fmt.Errorf("session: 事件 %d(%s) 负载为空", e.Seq, e.Type)
	}
	if err := json.Unmarshal(e.Data, dst); err != nil {
		return fmt.Errorf("session: 解析事件 %d(%s) 负载失败: %w", e.Seq, e.Type, err)
	}
	return nil
}

// SessionMeta 是 session.meta 事件负载，记录会话基础元信息与分叉来源。
type SessionMeta struct {
	SessionID     string `json:"session_id,omitempty"`
	WorkspacePath string `json:"workspace_path"`
	Title         string `json:"title,omitempty"`
	Mode          string `json:"mode"`
	Tier          string `json:"tier"`
	TaskID        string `json:"task_id,omitempty"`
	ParentID      string `json:"parent_id,omitempty"`
	ForkSeq       int64  `json:"fork_seq,omitempty"`
}

// TurnStart 是 turn.start 事件负载，标记一轮对话开始。
type TurnStart struct {
	// RunID 仅由下发服务绑定，手动续聊和分叉后的新轮次不继承。
	RunID  string `json:"run_id,omitempty"`
	TurnID int    `json:"turn_id,omitempty"`
	Input  string `json:"input,omitempty"`
}

// TurnEnd 是 turn.end 事件负载，标记一轮对话结束及其累计用量。
type TurnEnd struct {
	// Undelivered 标识收尾时仍未写入 message.user 的补充指令。
	Undelivered []string  `json:"undelivered,omitempty"`
	TurnID      int       `json:"turn_id,omitempty"`
	Reason      string    `json:"reason"`
	Error       string    `json:"error,omitempty"`
	Steps       int       `json:"steps,omitempty"`
	Usage       llm.Usage `json:"usage,omitempty"`
}

// UserMessage 是 message.user 事件负载，记录用户输入文本与可选附件列表。
type UserMessage struct {
	// InputID 与 task.message 的排队回执对应，首条输入没有此字段。
	InputID     string       `json:"input_id,omitempty"`
	Content     string       `json:"content"`
	Attachments []Attachment `json:"attachments,omitempty"`
}

// AssistantMessage 是 message.assistant 事件负载，记录模型回复与工具调用。
type AssistantMessage struct {
	Content      string         `json:"content,omitempty"`
	Reasoning    string         `json:"reasoning,omitempty"`
	ToolCalls    []llm.ToolCall `json:"tool_calls,omitempty"`
	Usage        *llm.Usage     `json:"usage,omitempty"`
	FinishReason string         `json:"finish_reason,omitempty"`
}

// ToolResult 是 tool.result 事件负载，记录单次工具调用的执行结果。
type ToolResult struct {
	ToolCallID  string `json:"tool_call_id"`
	Name        string `json:"name"`
	Content     string `json:"content"`
	IsError     bool   `json:"is_error,omitempty"`
	SpilledPath string `json:"spilled_path,omitempty"`
}

// ContextSummary 是 context.summary 事件负载，记录上下文压缩后的历史摘要。
type ContextSummary struct {
	UptoSeq int64  `json:"upto_seq"`
	Summary string `json:"summary"`
}

// ApprovalDecision 是 approval.decision 事件负载，记录一次审批裁决。
type ApprovalDecision struct {
	RequestID string `json:"request_id,omitempty"`
	Tool      string `json:"tool"`
	Summary   string `json:"summary,omitempty"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason,omitempty"`
}

// TodoItem 表示会话待办清单中的单条任务。
type TodoItem struct {
	ID      string `json:"id,omitempty"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// TodoUpdated 是 todo.updated 事件负载，保存本会话待办清单快照。
type TodoUpdated struct {
	Items []TodoItem `json:"items"`
}
