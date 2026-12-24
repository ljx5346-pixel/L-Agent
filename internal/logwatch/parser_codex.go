package logwatch

import (
	"encoding/json"
	"fmt"
	"strings"
)

// codexParser 解析 codex exec --json 的 JSONL 事件流。
// codex 会并发派发多条命令，item.completed 的结果必须靠条目 id 回指 item.started 打印过的命令，
// 因此解析器持有条目 id 到调用摘要与结构化信息的映射，条目完成后即移除。
type codexParser struct {
	pending map[string]pendingCall
	// anonFileChanges 记录无 ID 的 file_change 开始事件数量，供同构的完成事件去重。
	anonFileChanges int
}

type codexEvent struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Item     *codexItem      `json:"item"`
	Usage    *codexUsage     `json:"usage"`
	Message  string          `json:"message"`
	Error    *codexErrorBody `json:"error"`
}

type codexItem struct {
	ID               string            `json:"id"`
	Type             string            `json:"type"`
	Text             string            `json:"text"`
	Command          string            `json:"command"`
	AggregatedOutput string            `json:"aggregated_output"`
	ExitCode         *int              `json:"exit_code"`
	Status           string            `json:"status"`
	Changes          []codexFileChange `json:"changes"`
	Server           string            `json:"server"`
	Tool             string            `json:"tool"`
	Error            string            `json:"error"`
	// Diff 与 Patch 是部分版本附带的改动原文；未提供时保持空串，不生成伪造补丁。
	Diff  string `json:"diff"`
	Patch string `json:"patch"`
	// DurationMs 是部分版本附带的执行耗时；未提供时为空指针，不补零。
	DurationMs *int64 `json:"duration_ms"`
}

type codexFileChange struct {
	Path  string `json:"path"`
	Kind  string `json:"kind"`
	Diff  string `json:"diff"`
	Patch string `json:"patch"`
}

type codexUsage struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
}

type codexErrorBody struct {
	Message string `json:"message"`
}

func (p *codexParser) Parse(raw string) []Line {
	var ev codexEvent
	if err := json.Unmarshal([]byte(trimLine(raw)), &ev); err != nil || ev.Type == "" {
		return rawParser{}.Parse(raw)
	}

	b := builderFor(raw)
	switch ev.Type {
	case "thread.started":
		// 新会话开始时清空上一轮可能残留的未配对命令，防止跨会话错配
		p.pending = make(map[string]pendingCall)
		p.anonFileChanges = 0
		b.add(KindStatus, LevelInfo, fmt.Sprintf("会话启动 thread: %s", shortID(ev.ThreadID)))
	case "turn.started":
		// 每轮开始无额外信息量，静默消费以免打断执行主线
	case "turn.completed":
		b.addDetail(KindStatus, LevelDim, codexUsageSummary(ev.Usage), &Detail{Usage: usageFromCodex(ev.Usage)})
	case "turn.failed", "error":
		msg := ev.Message
		if ev.Error != nil && ev.Error.Message != "" {
			msg = ev.Error.Message
		}
		if msg == "" {
			msg = "未提供错误详情"
		}
		b.fail("执行失败: " + msg)
	case "item.started", "item.updated", "item.completed":
		p.renderItem(b, ev)
	default:
		return rawParser{}.Parse(raw)
	}
	return b.out
}

func (p *codexParser) renderItem(b *builder, ev codexEvent) {
	item := ev.Item
	if item == nil {
		return
	}
	phase := strings.TrimPrefix(ev.Type, "item.")

	switch item.Type {
	case "command_execution":
		p.renderCommand(b, item, phase)
	case "file_change":
		p.renderFileChange(b, item, phase)
	case "reasoning":
		if phase == "completed" {
			b.text(KindThinking, LevelDim, item.Text)
		}
	case "agent_message":
		if phase == "completed" {
			b.text(KindText, LevelInfo, item.Text)
		}
	case "mcp_tool_call":
		p.renderMcpToolCall(b, item, phase)
	default:
		// 未专门适配的条目类型（如 todo_list、web_search）在开始时保留一行，保证新版本增补事件时不丢失可见性
		if phase == "started" {
			b.add(KindTool, LevelInfo, "工具 "+firstNonEmpty(item.Type, "unknown"))
		}
	}
}

func (p *codexParser) renderCommand(b *builder, item *codexItem, phase string) {
	d := commandDigest(item.Command)
	switch phase {
	case "started":
		detail := commandDetail(item.Command)
		rememberPending(p.pending, item.ID, pendingCall{summary: d, detail: detail})
		b.addDetail(KindTool, LevelInfo, "Exec "+d, detail)
	case "completed":
		call := takePending(p.pending, item.ID, pendingCall{summary: d, detail: commandDetail(item.Command)})
		detail := mergeDetail(call.detail, &Detail{
			Command:    strings.TrimSpace(item.Command),
			Output:     item.AggregatedOutput,
			ExitCode:   item.ExitCode,
			DurationMs: durationPtr(item.DurationMs),
		})
		b.outputDetail(item.AggregatedOutput, detail)
		if codexItemFailed(item) {
			b.failDetail(fmt.Sprintf("命令失败%s ← %s", codexExitSuffix(item), call.summary), detail)
			return
		}
		b.addDetail(KindStatus, LevelInfo, "命令完成 ← "+call.summary, detail)
	}
}

// renderFileChange 输出文件变更条目：开始时逐条打印，只有完成事件时同样补出；
// 有补丁原文才携带补丁，仅有路径的变更只传路径。
func (p *codexParser) renderFileChange(b *builder, item *codexItem, phase string) {
	switch phase {
	case "started":
		detail := codexChangesDetail(item)
		if pendingKey(item.ID) == "" {
			p.anonFileChanges++
		} else {
			rememberPending(p.pending, item.ID, pendingCall{summary: item.Type, detail: detail})
		}
		p.renderChanges(b, item)
	case "completed":
		key := pendingKey(item.ID)
		if key != "" {
			if _, ok := p.pending[key]; ok {
				delete(p.pending, key)
				return
			}
		} else if p.anonFileChanges > 0 {
			// 同一匿名条目在开始事件已打印过变更，完成事件不重复输出
			p.anonFileChanges--
			return
		}
		// 只有完成事件（未见过开始事件）的记录仍要保留可见性
		p.renderChanges(b, item)
	}
}

func (p *codexParser) renderChanges(b *builder, item *codexItem) {
	patch := firstNonEmpty(item.Patch, item.Diff)
	for _, change := range item.Changes {
		lineDetail := &Detail{
			Files: normalizeFiles([]string{change.Path}),
			Patch: firstNonEmpty(change.Patch, change.Diff, patch),
		}
		if lineDetail.empty() {
			continue
		}
		b.addDetail(KindTool, LevelInfo, fmt.Sprintf("%s %s", codexChangeLabel(change.Kind), change.Path), lineDetail)
	}
}

// codexChangesDetail 汇总一次文件变更条目的全部路径与补丁原文。
func codexChangesDetail(item *codexItem) *Detail {
	d := &Detail{
		Files: normalizeFiles(itemChangesPaths(item)),
		Patch: firstNonEmpty(item.Patch, item.Diff),
	}
	if len(item.Changes) > 0 {
		parts := make([]string, 0, len(item.Changes))
		for _, change := range item.Changes {
			if patch := firstNonEmpty(change.Patch, change.Diff); patch != "" {
				parts = append(parts, patch)
			}
		}
		if len(parts) > 0 && d.Patch == "" {
			d.Patch = strings.Join(parts, "\n")
		}
	}
	if d.empty() {
		return nil
	}
	return d
}

func itemChangesPaths(item *codexItem) []string {
	if item == nil || len(item.Changes) == 0 {
		return nil
	}
	paths := make([]string, 0, len(item.Changes))
	for _, change := range item.Changes {
		paths = append(paths, change.Path)
	}
	return paths
}

func (p *codexParser) renderMcpToolCall(b *builder, item *codexItem, phase string) {
	name := firstNonEmpty(item.Tool, item.Type)
	if item.Server != "" {
		name = item.Server + "/" + name
	}
	switch phase {
	case "started":
		rememberPending(p.pending, item.ID, pendingCall{summary: name})
		b.add(KindTool, LevelInfo, "MCP "+name)
	case "completed":
		call := takePending(p.pending, item.ID, pendingCall{summary: name})
		detail := mergeDetail(call.detail, &Detail{Output: item.AggregatedOutput, DurationMs: durationPtr(item.DurationMs)})
		b.outputDetail(item.AggregatedOutput, detail)
		if item.Error != "" || strings.EqualFold(item.Status, "failed") {
			b.failDetail(fmt.Sprintf("MCP 调用失败: %s ← %s", firstNonEmpty(item.Error, "未提供错误详情"), call.summary), detail)
			return
		}
		b.addDetail(KindStatus, LevelInfo, "MCP 调用完成 ← "+call.summary, detail)
	}
}

// codexItemFailed 判定条目是否为失败：状态为 failed 或退出码非零。
func codexItemFailed(item *codexItem) bool {
	if strings.EqualFold(item.Status, "failed") {
		return true
	}
	return item.ExitCode != nil && *item.ExitCode != 0
}

func codexExitSuffix(item *codexItem) string {
	if item.ExitCode == nil {
		return ""
	}
	return fmt.Sprintf(" (exit %d)", *item.ExitCode)
}

func codexChangeLabel(kind string) string {
	switch strings.ToLower(kind) {
	case "add":
		return "Write"
	case "delete":
		return "Delete"
	default:
		return "Edit"
	}
}

func codexUsageSummary(u *codexUsage) string {
	if u == nil {
		return "本轮执行完成"
	}
	summary := fmt.Sprintf("本轮完成 Tokens: %d (in: %d, out: %d, 其中推理 %d)",
		u.InputTokens+u.OutputTokens, u.InputTokens, u.OutputTokens, u.ReasoningOutputTokens)
	if u.CachedInputTokens > 0 {
		summary += fmt.Sprintf("，缓存命中 %d", u.CachedInputTokens)
	}
	return summary
}
