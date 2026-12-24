package logwatch

import (
	"encoding/json"
	"fmt"
	"strings"
)

// claudeParser 解析 Claude Code 的 stream-json 事件流。
// tool_result 通过 tool_use_id 回指 tool_use，解析器持有调用 id 到调用摘要与结构化信息的映射；
// 只有 tool_result 没有对应 tool_use 时仍按自身字段呈现，不伪造缺失的调用信息。
type claudeParser struct {
	pending map[string]pendingCall
}

func newClaudeParser() *claudeParser {
	return &claudeParser{pending: make(map[string]pendingCall)}
}

type claudeEvent struct {
	Type         string         `json:"type"`
	Subtype      string         `json:"subtype"`
	SessionID    string         `json:"session_id"`
	CWD          string         `json:"cwd"`
	Model        string         `json:"model"`
	Message      *claudeMessage `json:"message"`
	IsError      bool           `json:"is_error"`
	Result       string         `json:"result"`
	DurationMs   int64          `json:"duration_ms"`
	NumTurns     int            `json:"num_turns"`
	TotalCostUSD float64        `json:"total_cost_usd"`
	Usage        *claudeUsage   `json:"usage"`
}

type claudeMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadTokens          int64 `json:"cache_read_tokens"`
	CacheWriteTokens         int64 `json:"cache_write_tokens"`
}

type claudeBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

func (p *claudeParser) Parse(raw string) []Line {
	var ev claudeEvent
	if err := json.Unmarshal([]byte(trimLine(raw)), &ev); err != nil || ev.Type == "" {
		return rawParser{}.Parse(raw)
	}

	b := builderFor(raw)
	switch ev.Type {
	case "system":
		b.add(KindStatus, LevelInfo, claudeInitSummary(ev))
	case "assistant":
		p.renderBlocks(b, ev)
	case "user":
		p.renderBlocks(b, ev)
	case "result":
		p.renderResult(b, ev)
	default:
		return rawParser{}.Parse(raw)
	}
	return b.out
}

func claudeInitSummary(ev claudeEvent) string {
	parts := []string{fmt.Sprintf("会话初始化 session: %s", shortID(ev.SessionID))}
	if ev.CWD != "" {
		parts = append(parts, "工作区: "+ev.CWD)
	}
	if ev.Model != "" {
		parts = append(parts, "模型: "+ev.Model)
	}
	return strings.Join(parts, " │ ")
}

// renderBlocks 展开一条消息的内容块：正文、思考、工具调用与工具结果。
func (p *claudeParser) renderBlocks(b *builder, ev claudeEvent) {
	if ev.Message == nil {
		return
	}
	for _, block := range decodeClaudeBlocks(ev.Message.Content) {
		switch block.Type {
		case "text":
			b.text(KindText, LevelInfo, block.Text)
		case "thinking":
			b.text(KindThinking, LevelDim, firstNonEmpty(block.Thinking, block.Text))
		case "tool_use":
			p.renderToolUse(b, block)
		case "tool_result":
			p.renderToolResult(b, block)
		default:
			if block.Text != "" {
				b.text(KindText, LevelInfo, block.Text)
			}
		}
	}
}

func (p *claudeParser) renderToolUse(b *builder, block claudeBlock) {
	summary := "Tool " + firstNonEmpty(block.Name, "unknown")
	if d := argDigest(block.Input); d != "" {
		summary += " " + d
	}
	detail := detailFromArgs(block.Input)
	rememberPending(p.pending, block.ID, pendingCall{summary: summary, detail: detail})
	b.addDetail(KindTool, LevelInfo, summary, detail)
}

func (p *claudeParser) renderToolResult(b *builder, block claudeBlock) {
	output := contentText(block.Content)
	call := takePending(p.pending, block.ToolUseID, pendingCall{summary: "tool"})
	detail := mergeDetail(call.detail, &Detail{Output: output})
	b.outputDetail(output, detail)
	if block.IsError {
		b.failDetail("工具失败 ← "+call.summary, detail)
		return
	}
	b.addDetail(KindStatus, LevelInfo, "工具完成 ← "+call.summary, detail)
}

func (p *claudeParser) renderResult(b *builder, ev claudeEvent) {
	if ev.IsError || (ev.Subtype != "" && ev.Subtype != "success") {
		b.fail("执行失败: " + firstNonEmpty(ev.Result, ev.Subtype, "未提供错误详情"))
		return
	}
	parts := []string{"任务完成"}
	if ev.NumTurns > 0 {
		parts = append(parts, fmt.Sprintf("轮次: %d", ev.NumTurns))
	}
	if ev.DurationMs > 0 {
		parts = append(parts, fmt.Sprintf("耗时: %.2fs", float64(ev.DurationMs)/1000))
	}
	if ev.TotalCostUSD > 0 {
		parts = append(parts, fmt.Sprintf("费用: $%.4f", ev.TotalCostUSD))
	}
	if ev.Usage != nil {
		parts = append(parts, fmt.Sprintf("Tokens: in %d / out %d", ev.Usage.InputTokens, ev.Usage.OutputTokens))
	}
	detail := &Detail{
		Output:     ev.Result,
		DurationMs: durationMsPtr(ev.DurationMs),
		Usage:      usageFromClaude(ev.Usage),
	}
	b.addDetail(KindStatus, LevelInfo, strings.Join(parts, " │ "), detail)
}

// decodeClaudeBlocks 把消息内容解码为内容块；内容为纯字符串时视为单个文本块。
func decodeClaudeBlocks(content json.RawMessage) []claudeBlock {
	if len(content) == 0 {
		return nil
	}
	var s string
	if err := json.Unmarshal(content, &s); err == nil {
		return []claudeBlock{{Type: "text", Text: s}}
	}
	var blocks []claudeBlock
	if err := json.Unmarshal(content, &blocks); err != nil {
		return nil
	}
	return blocks
}

// agyParser 解析 agy 的 stream-json 输出。
// agy 新版输出与 Claude Code 同构（system/assistant/user/result），旧版以 event 键区分 init/step_update/result/error，
// 两种形态都接受，event 形态优先。
type agyParser struct {
	claude *claudeParser
}

func newAgyParser() *agyParser {
	return &agyParser{claude: newClaudeParser()}
}

type agyEvent struct {
	Event          string      `json:"event"`
	ConversationID string      `json:"conversation_id"`
	Init           *agyInit    `json:"init"`
	StepUpdate     *agyStep    `json:"step_update"`
	Result         *agyResult  `json:"result"`
	Error          *agyErrBody `json:"error"`
}

type agyInit struct {
	Cwd            string `json:"cwd"`
	PermissionMode string `json:"permission_mode"`
}

type agyStep struct {
	StepIndex       int          `json:"step_index"`
	State           string       `json:"state"`
	StepType        string       `json:"step_type"`
	ToolName        string       `json:"tool_name"`
	TextDelta       string       `json:"text_delta"`
	DurationSeconds *float64     `json:"duration_seconds"`
	ToolInfo        *agyToolInfo `json:"tool_info"`
	Usage           *agyUsage    `json:"usage"`
}

type agyToolInfo struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Error      string          `json:"error"`
	// ExitCode 与 DurationSeconds 只在来源提供时出现。
	ExitCode        *int     `json:"exit_code"`
	DurationSeconds *float64 `json:"duration_seconds"`
}

type agyResult struct {
	Status          string    `json:"status"`
	Response        string    `json:"response"`
	DurationSeconds *float64  `json:"duration_seconds"`
	Usage           *agyUsage `json:"usage"`
}

type agyUsage struct {
	InputTokens    int64 `json:"input_tokens"`
	OutputTokens   int64 `json:"output_tokens"`
	ThinkingTokens int64 `json:"thinking_tokens"`
	TotalTokens    int64 `json:"total_tokens"`
}

type agyErrBody struct {
	Message string `json:"message"`
}

func (p *agyParser) Parse(raw string) []Line {
	obj, ok := decodeObject(raw)
	if !ok || fieldString(obj, "event") == "" {
		return p.claude.Parse(raw)
	}

	var ev agyEvent
	if err := json.Unmarshal([]byte(trimLine(raw)), &ev); err != nil {
		return rawParser{}.Parse(raw)
	}

	b := builderFor(raw)
	switch ev.Event {
	case "init":
		parts := []string{fmt.Sprintf("会话初始化 会话: %s", shortID(ev.ConversationID))}
		if ev.Init != nil && ev.Init.Cwd != "" {
			parts = append(parts, "工作区: "+ev.Init.Cwd)
		}
		b.add(KindStatus, LevelInfo, strings.Join(parts, " │ "))
	case "step_update":
		p.renderStep(b, ev.StepUpdate)
	case "result":
		p.renderResult(b, ev.Result)
	case "error":
		msg := "未知异常"
		if ev.Error != nil && ev.Error.Message != "" {
			msg = ev.Error.Message
		}
		b.fail("执行错误: " + msg)
	default:
		return rawParser{}.Parse(raw)
	}
	return b.out
}

func (p *agyParser) renderStep(b *builder, step *agyStep) {
	if step == nil {
		return
	}
	switch strings.ToLower(step.StepType) {
	case "user_input":
		b.text(KindText, LevelInfo, step.TextDelta)
	case "tool":
		p.renderToolStep(b, step)
	case "agent_response":
		b.text(KindText, LevelInfo, step.TextDelta)
		if strings.EqualFold(step.State, "DONE") && step.Usage != nil {
			b.addDetail(KindStatus, LevelDim, agyUsageSummary(step.Usage, step.DurationSeconds),
				&Detail{Usage: usageFromAgy(step.Usage), DurationMs: durationFromSeconds(step.DurationSeconds)})
		}
	default:
		b.text(KindText, LevelInfo, step.TextDelta)
	}
}

func (p *agyParser) renderToolStep(b *builder, step *agyStep) {
	name := step.ToolName
	if name == "" && step.ToolInfo != nil {
		name = step.ToolInfo.Name
	}
	name = firstNonEmpty(name, "tool")
	// agy 旧版工具步骤以 step_index 区分同一步骤的 ACTIVE 与 DONE 事件，按它配对并发步骤。
	callID := fmt.Sprintf("step-%d", step.StepIndex)

	switch strings.ToUpper(step.State) {
	case "ACTIVE":
		summary := "Tool " + name
		var detail *Detail
		if step.ToolInfo != nil {
			if d := argDigest(step.ToolInfo.Parameters); d != "" {
				summary += " " + d
			}
			detail = detailFromArgs(step.ToolInfo.Parameters)
		}
		rememberPending(p.claude.pending, callID, pendingCall{summary: name, detail: detail})
		b.addDetail(KindTool, LevelInfo, summary, detail)
	case "DONE":
		fallback := pendingCall{summary: name}
		call := takePending(p.claude.pending, callID, fallback)
		var detail *Detail
		if step.ToolInfo != nil {
			detail = &Detail{
				Output:     step.ToolInfo.Output,
				ExitCode:   step.ToolInfo.ExitCode,
				DurationMs: durationFromSeconds(firstNonNilFloat(step.ToolInfo.DurationSeconds, step.DurationSeconds)),
			}
		} else {
			detail = &Detail{DurationMs: durationFromSeconds(step.DurationSeconds)}
		}
		detail = mergeDetail(call.detail, detail)
		if step.ToolInfo != nil {
			b.outputDetail(step.ToolInfo.Output, detail)
			if step.ToolInfo.Error != "" {
				b.failDetail(fmt.Sprintf("工具失败: %s ← %s", step.ToolInfo.Error, name), detail)
				return
			}
		}
		b.addDetail(KindStatus, LevelInfo, fmt.Sprintf("工具完成%s ← %s", agyDurationSuffix(step.DurationSeconds), name), detail)
	}
}

func (p *agyParser) renderResult(b *builder, res *agyResult) {
	if res == nil {
		return
	}
	status := firstNonEmpty(res.Status, "SUCCESS")
	if !strings.EqualFold(status, "SUCCESS") {
		b.fail("执行失败: " + status)
		return
	}
	parts := []string{"任务完成", "状态: " + status}
	if res.Usage != nil {
		parts = append(parts, fmt.Sprintf("Tokens: %d (in: %d, out: %d, think: %d)",
			res.Usage.TotalTokens, res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.ThinkingTokens))
	}
	detail := &Detail{
		Output:     res.Response,
		DurationMs: durationFromSeconds(res.DurationSeconds),
		Usage:      usageFromAgy(res.Usage),
	}
	b.addDetail(KindStatus, LevelInfo, strings.Join(parts, " │ "), detail)
}

func agyUsageSummary(u *agyUsage, duration *float64) string {
	summary := fmt.Sprintf("Tokens: %d (in: %d, out: %d, think: %d)",
		u.TotalTokens, u.InputTokens, u.OutputTokens, u.ThinkingTokens)
	return summary + agyDurationSuffix(duration)
}

func agyDurationSuffix(duration *float64) string {
	if duration == nil || *duration <= 0 {
		return ""
	}
	return fmt.Sprintf(" %.2fs", *duration)
}

func firstNonNilFloat(values ...*float64) *float64 {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}
