package session

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

const (
	// DefaultCompactRatio 是触发上下文自动压缩的默认窗口占比阈值。
	DefaultCompactRatio = 0.8
	// DefaultKeepRecentSteps 是压缩时默认保留的最近完整 Step 数量。
	DefaultKeepRecentSteps = 1
)

const compactSystemPrompt = `你负责为正在进行中的 Agent 会话生成高信息密度的上下文摘要，用于替代早期对话历史。
请严格保留以下关键事实，使用简洁中文分条输出：
1. 当前任务目标、约束条件与用户明确要求；
2. 已完成的关键操作、已修改或新建的文件路径与核心结论；
3. 尚未解决的问题、报错信息与下一步计划；
4. 重要命令输出或落盘文件路径（如有）。
只陈述历史中已发生的事实，不要编造未执行的步骤。`

// CompactConfig 描述上下文自动压缩所需的模型与阈值配置。
type CompactConfig struct {
	Client          llm.Client
	Model           string
	ReasoningEffort string
	ContextWindow   int
	CompactRatio    float64
	KeepRecentSteps int
}

// CompactResult 描述一次上下文压缩检查与执行的结果。
type CompactResult struct {
	Compacted       bool
	EstimatedTokens int
	UptoSeq         int64
	Summary         string
	Event           Event
	Usage           llm.Usage
}

// EstimateTokens 估算当前有效上下文的 Token 总量。
// 优先基于最近一次 message.assistant 的真实 InputTokens（含其 OutputTokens）加上后续新增事件的字符估算；
// 若历史中尚无真实用量，则对推导后的完整消息按字符估算。
func EstimateTokens(systemPrompt string, events []Event) int {
	var uptoSeq int64
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != EventContextSummary {
			continue
		}
		var cs ContextSummary
		if err := events[i].DecodeData(&cs); err == nil {
			uptoSeq = cs.UptoSeq
			break
		}
	}

	// 仅在有效历史范围（seq > uptoSeq）内查找最近一条携带 InputTokens 的模型响应。
	lastUsageIdx := -1
	var baseTokens int
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if uptoSeq > 0 && ev.Seq <= uptoSeq {
			break
		}
		if ev.Type != EventAssistantMessage {
			continue
		}
		var a AssistantMessage
		if err := ev.DecodeData(&a); err != nil {
			continue
		}
		if a.Usage != nil && a.Usage.InputTokens > 0 {
			lastUsageIdx = i
			baseTokens = a.Usage.InputTokens
			if a.Usage.OutputTokens > 0 {
				baseTokens += a.Usage.OutputTokens
			} else {
				baseTokens += estimateAssistantTokens(a)
			}
			break
		}
	}

	if lastUsageIdx >= 0 {
		total := baseTokens
		for i := lastUsageIdx + 1; i < len(events); i++ {
			total += estimateEventTokens(events[i])
		}
		return total
	}

	msgs := DeriveMessages(systemPrompt, events)
	total := 0
	for _, m := range msgs {
		total += estimateMessageTokens(m)
	}
	return total
}

// NeedsCompact 判断当前会话估算 Token 数是否已达到模型窗口的 compactRatio 阈值。
func NeedsCompact(systemPrompt string, events []Event, contextWindow int, compactRatio float64) bool {
	if contextWindow <= 0 {
		return false
	}
	if compactRatio <= 0 || compactRatio > 1 {
		compactRatio = DefaultCompactRatio
	}
	estimated := EstimateTokens(systemPrompt, events)
	return float64(estimated) >= float64(contextWindow)*compactRatio
}

// CompactIfNeeded 在当前上下文估算占比达到 compactRatio 时执行压缩，并追加 context.summary 事件。
func CompactIfNeeded(ctx context.Context, log *Log, systemPrompt string, cfg CompactConfig) (CompactResult, error) {
	if log == nil {
		return CompactResult{}, errors.New("session: 会话日志不能为空")
	}
	events := log.Events(0)
	estimated := EstimateTokens(systemPrompt, events)
	ratio := cfg.CompactRatio
	if ratio <= 0 || ratio > 1 {
		ratio = DefaultCompactRatio
	}
	if cfg.ContextWindow <= 0 || float64(estimated) < float64(cfg.ContextWindow)*ratio {
		return CompactResult{
			Compacted:       false,
			EstimatedTokens: estimated,
		}, nil
	}
	res, err := compactEvents(ctx, log, events, estimated, cfg)
	return res, err
}

// Compact 主动执行一次上下文压缩：保留最近完整 Step，将其余较早 Step 交给模型生成摘要并写入 context.summary。
func Compact(ctx context.Context, log *Log, systemPrompt string, cfg CompactConfig) (CompactResult, error) {
	if log == nil {
		return CompactResult{}, errors.New("session: 会话日志不能为空")
	}
	events := log.Events(0)
	estimated := EstimateTokens(systemPrompt, events)
	return compactEvents(ctx, log, events, estimated, cfg)
}

type conversationSegment struct {
	isStep bool
	events []Event
}

func compactEvents(ctx context.Context, log *Log, events []Event, estimated int, cfg CompactConfig) (CompactResult, error) {
	if cfg.Client == nil {
		return CompactResult{}, errors.New("session: 压缩所需的 llm.Client 不能为空")
	}
	keepSteps := cfg.KeepRecentSteps
	if keepSteps <= 0 {
		keepSteps = DefaultKeepRecentSteps
	}

	prevSummary, prevUptoSeq := latestSummary(events)
	olderEvents, newUptoSeq := selectCompactableEvents(events, prevUptoSeq, keepSteps)
	if len(olderEvents) == 0 || newUptoSeq <= prevUptoSeq {
		return CompactResult{
			Compacted:       false,
			EstimatedTokens: estimated,
		}, nil
	}

	transcript := renderCompactTranscript(prevSummary, olderEvents)
	req := llm.ChatRequest{
		Model: cfg.Model,
		Messages: []llm.Message{
			{Role: llm.RoleSystem, Content: compactSystemPrompt},
			{Role: llm.RoleUser, Content: transcript},
		},
		ReasoningEffort: cfg.ReasoningEffort,
	}

	stream, err := cfg.Client.Stream(ctx, req)
	if err != nil {
		return CompactResult{}, fmt.Errorf("session: 发起上下文压缩请求失败: %w", err)
	}
	defer stream.Close()

	var (
		summaryBuf strings.Builder
		usage      llm.Usage
	)
	for {
		se, err := stream.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx.Err() != nil {
				return CompactResult{}, ctx.Err()
			}
			return CompactResult{}, fmt.Errorf("session: 读取上下文压缩响应失败: %w", err)
		}
		switch se.Type {
		case llm.EventTextDelta:
			summaryBuf.WriteString(se.Text)
		case llm.EventUsage:
			if se.Usage != nil {
				usage = *se.Usage
			}
		}
	}

	summaryText := strings.TrimSpace(summaryBuf.String())
	if summaryText == "" {
		return CompactResult{}, errors.New("session: 模型返回了空上下文摘要")
	}

	ev, err := log.Append(EventContextSummary, ContextSummary{
		UptoSeq: newUptoSeq,
		Summary: summaryText,
	})
	if err != nil {
		return CompactResult{}, err
	}

	return CompactResult{
		Compacted:       true,
		EstimatedTokens: estimated,
		UptoSeq:         newUptoSeq,
		Summary:         summaryText,
		Event:           ev,
		Usage:           usage,
	}, nil
}

func latestSummary(events []Event) (string, int64) {
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != EventContextSummary {
			continue
		}
		var cs ContextSummary
		if err := events[i].DecodeData(&cs); err == nil {
			return strings.TrimSpace(cs.Summary), cs.UptoSeq
		}
	}
	return "", 0
}

// selectCompactableEvents 将 prevUptoSeq 之后的对话事件按 Step 切分，保留最近 keepSteps 个完整 Step
// 以及尾部待处理的最新用户输入，返回需要压缩的较早事件集合及其截止序号。
func selectCompactableEvents(events []Event, prevUptoSeq int64, keepSteps int) ([]Event, int64) {
	segments := groupConversationSegments(events, prevUptoSeq)
	if len(segments) == 0 {
		return nil, 0
	}

	// 从末尾向前定位需要保留的起始分段索引：保留最近 keepSteps 个完整 Step，
	// 位于其后的 trailing message.user（新一轮刚输入的问题）也一并保留。
	keptStepCount := 0
	keepFrom := len(segments)
	for i := len(segments) - 1; i >= 0; i-- {
		if segments[i].isStep {
			keptStepCount++
			keepFrom = i
			if keptStepCount >= keepSteps {
				break
			}
		} else if keptStepCount == 0 {
			keepFrom = i
		}
	}

	// 若历史中没有任何完整 Step 可保留，且前段无较早事件，则不压缩。
	if keepFrom <= 0 {
		return nil, 0
	}

	var older []Event
	for i := 0; i < keepFrom; i++ {
		older = append(older, segments[i].events...)
	}
	if len(older) == 0 {
		return nil, 0
	}
	return older, older[len(older)-1].Seq
}

// groupConversationSegments 将有效历史中的对话事件按 Step（assistant + 其后全部 tool.result）
// 与独立 user 消息分组，避免压缩切分破坏 tool_call / tool_result 的成对关系。
func groupConversationSegments(events []Event, prevUptoSeq int64) []conversationSegment {
	var segments []conversationSegment
	for _, ev := range events {
		if prevUptoSeq > 0 && ev.Seq <= prevUptoSeq {
			continue
		}
		switch ev.Type {
		case EventUserMessage:
			segments = append(segments, conversationSegment{
				isStep: false,
				events: []Event{ev},
			})
		case EventAssistantMessage:
			segments = append(segments, conversationSegment{
				isStep: true,
				events: []Event{ev},
			})
		case EventToolResult:
			if n := len(segments); n > 0 && segments[n-1].isStep {
				segments[n-1].events = append(segments[n-1].events, ev)
			} else {
				segments = append(segments, conversationSegment{
					isStep: true,
					events: []Event{ev},
				})
			}
		}
	}
	return segments
}

func renderCompactTranscript(prevSummary string, events []Event) string {
	var b strings.Builder
	b.WriteString("请将以下较早的会话历史压缩为摘要：\n\n")
	if prevSummary != "" {
		b.WriteString("### 已有历史摘要\n")
		b.WriteString(prevSummary)
		b.WriteString("\n\n")
	}
	b.WriteString("### 待压缩的新增历史\n")
	for _, ev := range events {
		switch ev.Type {
		case EventUserMessage:
			var u UserMessage
			if err := ev.DecodeData(&u); err != nil {
				continue
			}
			fmt.Fprintf(&b, "[#%d user]\n%s\n\n", ev.Seq, u.Content)

		case EventAssistantMessage:
			var a AssistantMessage
			if err := ev.DecodeData(&a); err != nil {
				continue
			}
			fmt.Fprintf(&b, "[#%d assistant]\n", ev.Seq)
			if a.Content != "" {
				b.WriteString(a.Content)
				b.WriteByte('\n')
			}
			for _, tc := range a.ToolCalls {
				fmt.Fprintf(&b, "- tool_call %s(%s): %s\n", tc.Name, tc.ID, tc.Arguments)
			}
			b.WriteByte('\n')

		case EventToolResult:
			var tr ToolResult
			if err := ev.DecodeData(&tr); err != nil {
				continue
			}
			status := "ok"
			if tr.IsError {
				status = "error"
			}
			fmt.Fprintf(&b, "[#%d tool_result %s(%s) %s]\n%s\n", ev.Seq, tr.Name, tr.ToolCallID, status, tr.Content)
			if tr.SpilledPath != "" {
				fmt.Fprintf(&b, "(落盘路径: %s)\n", tr.SpilledPath)
			}
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func estimateEventTokens(ev Event) int {
	switch ev.Type {
	case EventUserMessage:
		var u UserMessage
		if err := ev.DecodeData(&u); err == nil {
			return estimateTextTokens(u.Content) + 4
		}
	case EventAssistantMessage:
		var a AssistantMessage
		if err := ev.DecodeData(&a); err == nil {
			return estimateAssistantTokens(a)
		}
	case EventToolResult:
		var tr ToolResult
		if err := ev.DecodeData(&tr); err == nil {
			return estimateTextTokens(tr.Name) + estimateTextTokens(tr.Content) + 8
		}
	}
	return 0
}

func estimateAssistantTokens(a AssistantMessage) int {
	total := estimateTextTokens(a.Content) + estimateTextTokens(a.Reasoning) + 4
	for _, tc := range a.ToolCalls {
		total += estimateTextTokens(tc.Name) + estimateTextTokens(tc.Arguments) + 8
	}
	return total
}

func estimateMessageTokens(m llm.Message) int {
	total := estimateTextTokens(m.Content) + estimateTextTokens(m.Reasoning) + estimateTextTokens(m.Name) + 4
	for _, tc := range m.ToolCalls {
		total += estimateTextTokens(tc.Name) + estimateTextTokens(tc.Arguments) + 8
	}
	return total
}

// estimateTextTokens 按中英文混合特征保守估算文本 Token 数：
// ASCII 字符约 4 字节 1 Token，非 ASCII 字符（如中文）约 1 字符 1 Token。
func estimateTextTokens(s string) int {
	if s == "" {
		return 0
	}
	var asciiBytes, nonASCIIRunes int
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			asciiBytes++
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		nonASCIIRunes++
		i += size
	}
	tokens := (asciiBytes+3)/4 + nonASCIIRunes
	if tokens == 0 {
		return 1
	}
	return tokens
}
