package logwatch

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// myAgentParser 解析 MyAgent 会话 JSONL 与执行器事件。
// 事件信封为 {seq, ts, type, data}，负载结构与 internal/session 的事件定义一致，
// 此处按字段独立解码以保持本包不依赖 session。
type myAgentParser struct {
	pending map[string]pendingCall
}

type myAgentEvent struct {
	Seq  int64           `json:"seq"`
	TS   int64           `json:"ts"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type myAgentSessionMeta struct {
	SessionID     string `json:"session_id"`
	WorkspacePath string `json:"workspace_path"`
	Title         string `json:"title"`
	Mode          string `json:"mode"`
	Tier          string `json:"tier"`
}

type myAgentTurnStart struct {
	TurnID int    `json:"turn_id"`
	Input  string `json:"input"`
}

type myAgentTurnEnd struct {
	TurnID int    `json:"turn_id"`
	Reason string `json:"reason"`
	Error  string `json:"error"`
	Steps  int    `json:"steps"`
	Usage  struct {
		InputTokens      int64 `json:"input_tokens"`
		OutputTokens     int64 `json:"output_tokens"`
		CacheReadTokens  int64 `json:"cache_read_tokens"`
		CacheWriteTokens int64 `json:"cache_write_tokens"`
	} `json:"usage"`
}

type myAgentUserMessage struct {
	Content string `json:"content"`
}

type myAgentAssistantMessage struct {
	Content      string            `json:"content"`
	Reasoning    string            `json:"reasoning"`
	ToolCalls    []myAgentToolCall `json:"tool_calls"`
	FinishReason string            `json:"finish_reason"`
}

type myAgentToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type myAgentToolResult struct {
	ToolCallID  string `json:"tool_call_id"`
	Name        string `json:"name"`
	Content     string `json:"content"`
	IsError     bool   `json:"is_error"`
	SpilledPath string `json:"spilled_path"`
}

type myAgentApproval struct {
	RequestID string `json:"request_id"`
	Tool      string `json:"tool"`
	Summary   string `json:"summary"`
	Decision  string `json:"decision"`
	Reason    string `json:"reason"`
}

type myAgentContextSummary struct {
	UptoSeq int64  `json:"upto_seq"`
	Summary string `json:"summary"`
}

func (p *myAgentParser) Parse(raw string) []Line {
	var ev myAgentEvent
	if err := json.Unmarshal([]byte(trimLine(raw)), &ev); err != nil || ev.Type == "" {
		return rawParser{}.Parse(raw)
	}

	b := builderFor(raw)
	if ev.TS > 0 {
		b.ts = time.UnixMilli(ev.TS)
	}

	switch ev.Type {
	case "session.meta":
		var meta myAgentSessionMeta
		if err := json.Unmarshal(ev.Data, &meta); err != nil {
			return rawParser{}.Parse(raw)
		}
		p.pending = make(map[string]pendingCall)
		parts := []string{fmt.Sprintf("会话启动 session: %s", shortID(meta.SessionID))}
		if meta.WorkspacePath != "" {
			parts = append(parts, "工作区: "+meta.WorkspacePath)
		}
		if meta.Mode != "" {
			parts = append(parts, "模式: "+meta.Mode)
		}
		if meta.Tier != "" {
			parts = append(parts, "档位: "+meta.Tier)
		}
		b.add(KindStatus, LevelInfo, strings.Join(parts, " │ "))
	case "turn.start":
		var start myAgentTurnStart
		if err := json.Unmarshal(ev.Data, &start); err != nil {
			return rawParser{}.Parse(raw)
		}
		b.add(KindStatus, LevelDim, fmt.Sprintf("第 %d 轮开始", start.TurnID))
		b.text(KindText, LevelInfo, start.Input)
	case "turn.end":
		var end myAgentTurnEnd
		if err := json.Unmarshal(ev.Data, &end); err != nil {
			return rawParser{}.Parse(raw)
		}
		if end.Reason == "error" || end.Error != "" {
			b.fail(fmt.Sprintf("第 %d 轮失败: %s", end.TurnID, firstNonEmpty(end.Error, end.Reason)))
			break
		}
		parts := []string{fmt.Sprintf("第 %d 轮结束 (%s)", end.TurnID, firstNonEmpty(end.Reason, "completed"))}
		if end.Steps > 0 {
			parts = append(parts, fmt.Sprintf("步骤: %d", end.Steps))
		}
		parts = append(parts, fmt.Sprintf("Tokens: in %d / out %d", end.Usage.InputTokens, end.Usage.OutputTokens))
		usage := &Usage{
			InputTokens:      end.Usage.InputTokens,
			OutputTokens:     end.Usage.OutputTokens,
			CacheReadTokens:  end.Usage.CacheReadTokens,
			CacheWriteTokens: end.Usage.CacheWriteTokens,
		}
		if *usage == (Usage{}) {
			usage = nil
		}
		b.addDetail(KindStatus, LevelDim, strings.Join(parts, " │ "), &Detail{Usage: usage})
	case "message.user":
		var msg myAgentUserMessage
		if err := json.Unmarshal(ev.Data, &msg); err != nil {
			return rawParser{}.Parse(raw)
		}
		b.text(KindText, LevelInfo, msg.Content)
	case "message.assistant":
		var msg myAgentAssistantMessage
		if err := json.Unmarshal(ev.Data, &msg); err != nil {
			return rawParser{}.Parse(raw)
		}
		b.text(KindThinking, LevelDim, msg.Reasoning)
		b.text(KindText, LevelInfo, msg.Content)
		for _, call := range msg.ToolCalls {
			summary := "Tool " + firstNonEmpty(call.Name, "tool")
			args := json.RawMessage(call.Arguments)
			if d := argDigest(args); d != "" {
				summary += " " + d
			}
			detail := detailFromArgs(args)
			rememberPending(p.pending, call.ID, pendingCall{summary: summary, detail: detail})
			b.addDetail(KindTool, LevelInfo, summary, detail)
		}
	case "tool.result":
		var res myAgentToolResult
		if err := json.Unmarshal(ev.Data, &res); err != nil {
			return rawParser{}.Parse(raw)
		}
		call := takePending(p.pending, res.ToolCallID, pendingCall{summary: firstNonEmpty(res.Name, "tool")})
		backRef := call.summary
		detail := mergeDetail(call.detail, &Detail{Output: res.Content})
		b.outputDetail(res.Content, detail)
		if res.SpilledPath != "" {
			b.addDetail(KindStatus, LevelDim, "超长输出已落盘: "+res.SpilledPath, &Detail{Files: normalizeFiles([]string{res.SpilledPath})})
		}
		if res.IsError {
			b.failDetail("工具失败 ← "+backRef, detail)
			break
		}
		b.addDetail(KindStatus, LevelInfo, "工具完成 ← "+backRef, detail)
	case "approval.decision":
		var ap myAgentApproval
		if err := json.Unmarshal(ev.Data, &ap); err != nil {
			return rawParser{}.Parse(raw)
		}
		summary := fmt.Sprintf("审批 %s: %s", firstNonEmpty(ap.Decision, "unknown"), firstNonEmpty(ap.Tool, "unknown"))
		if ap.Summary != "" {
			summary += " " + digest(ap.Summary)
		}
		level := LevelInfo
		if strings.EqualFold(ap.Decision, "deny") {
			level = LevelWarn
		}
		b.add(KindStatus, level, summary)
	case "context.summary":
		var cs myAgentContextSummary
		if err := json.Unmarshal(ev.Data, &cs); err != nil {
			return rawParser{}.Parse(raw)
		}
		b.add(KindStatus, LevelDim, fmt.Sprintf("上下文已压缩至序号 %d", cs.UptoSeq))
		b.text(KindThinking, LevelDim, cs.Summary)
	default:
		return rawParser{}.Parse(raw)
	}
	return b.out
}
