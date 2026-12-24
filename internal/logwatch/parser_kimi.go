package logwatch

import (
	"encoding/json"
	"strings"
)

// kimiParser 解析 Kimi Code CLI 的 stream-json 输出。
// 事件以 role 区分：meta 为会话元信息，assistant 为回复正文、思考块与工具调用，tool 为工具结果并通过 tool_call_id 回指调用。
// 只有 tool 结果、缺少对应 assistant 调用时仍按自身字段呈现；未知 role 保留原文。
type kimiParser struct {
	pending map[string]pendingCall
}

type kimiEvent struct {
	Role             string          `json:"role"`
	Type             string          `json:"type"`
	Version          string          `json:"version"`
	Command          string          `json:"command"`
	Content          string          `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	ToolCalls        []kimiToolCall  `json:"tool_calls"`
	ToolCallID       string          `json:"tool_call_id"`
	Message          string          `json:"message"`
	Error            json.RawMessage `json:"error"`
}

type kimiToolCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (p *kimiParser) Parse(raw string) []Line {
	var ev kimiEvent
	if err := json.Unmarshal([]byte(trimLine(raw)), &ev); err != nil || ev.Role == "" {
		return rawParser{}.Parse(raw)
	}

	b := builderFor(raw)
	switch ev.Role {
	case "meta":
		p.renderMeta(b, ev)
	case "assistant":
		p.renderAssistant(b, ev)
	case "tool":
		p.renderTool(b, ev)
	case "error":
		b.fail("执行错误: " + firstNonEmpty(ev.Message, contentText(ev.Error), "未提供错误详情"))
	default:
		return rawParser{}.Parse(raw)
	}
	return b.out
}

func (p *kimiParser) renderMeta(b *builder, ev kimiEvent) {
	switch ev.Type {
	case "system.version":
		// 新会话开始时清空上一轮可能残留的未配对调用，防止跨会话错配
		p.pending = make(map[string]pendingCall)
		b.add(KindStatus, LevelInfo, "会话启动 v"+firstNonEmpty(ev.Version, "unknown"))
	case "session.resume_hint":
		b.add(KindStatus, LevelDim, "恢复会话: "+ev.Command)
	}
}

func (p *kimiParser) renderAssistant(b *builder, ev kimiEvent) {
	b.text(KindThinking, LevelDim, ev.ReasoningContent)
	b.text(KindText, LevelInfo, ev.Content)

	for _, call := range ev.ToolCalls {
		name := firstNonEmpty(call.Function.Name, "tool")
		summary := "Tool " + name
		args := json.RawMessage(call.Function.Arguments)
		// arguments 为字符串化 JSON，解析失败时退化为原文摘要
		if d := argDigest(args); d != "" {
			summary += " " + d
		}
		detail := detailFromArgs(args)
		rememberPending(p.pending, call.ID, pendingCall{summary: summary, detail: detail})
		b.addDetail(KindTool, LevelInfo, summary, detail)
	}
}

func (p *kimiParser) renderTool(b *builder, ev kimiEvent) {
	call := takePending(p.pending, ev.ToolCallID, pendingCall{summary: "tool"})
	detail := mergeDetail(call.detail, &Detail{Output: ev.Content})
	b.outputDetail(ev.Content, detail)

	trimmed := strings.TrimSpace(ev.Content)
	failed := strings.HasPrefix(strings.ToLower(trimmed), "error") || strings.HasPrefix(strings.ToLower(trimmed), "<error")
	if failed {
		b.failDetail("工具失败 ← "+call.summary, detail)
		return
	}
	b.addDetail(KindStatus, LevelInfo, "工具完成 ← "+call.summary, detail)
}
