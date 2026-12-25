package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

var (
	// ErrExecutorOutput 表示外部执行器进程虽已退出，但输出信封或流末事件明确报告了执行错误。
	ErrExecutorOutput = errors.New("executor: 外部执行器输出报错")
	// ErrMissingResult 表示外部执行器正常退出且未报错，但未提取到有效的模型回复或结果文件。
	ErrMissingResult = errors.New("executor: 未从外部执行器输出中提取到模型回复")
)

// ExtractExternalResult 按内置模板提取并校验结构化结果，保留给只按执行器名调用的一方；
// 需要按配置模板提取时用 ExtractTemplateResult。
func ExtractExternalResult(kind ExternalKind, resultPath, output string) (*Result, error) {
	tpl, ok, err := lookupTemplate(context.Background(), nil, string(kind))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedKind, kind)
	}
	return ExtractTemplateResult(tpl, resultPath, output)
}

// ExtractTemplateResult 按模板的 result_mode 提取并校验 dev-pro 六字段结果。
func ExtractTemplateResult(tpl Template, resultPath, output string) (*Result, error) {
	outcome, err := ExtractExternalOutcome(tpl, DevProContract(), resultPath, output)
	if err != nil {
		return nil, err
	}
	if outcome.Result == nil {
		return nil, ErrInvalidResult
	}
	return outcome.Result, nil
}

// ExtractExternalOutcome 按模板 result_mode 与任务结果契约提取并校验最终输出：
// file 读结果文件并仅以非工具模型输出兜底；stdout_envelope 解包整体 JSON 信封；
// stdout_stream 从事件流末尾取结果事件或最后一条模型回复，严禁将工具消息当作模型回答；
// stdout_json 校验整体 JSON；未指定契约时默认按 dev-pro 六字段处理。
func ExtractExternalOutcome(tpl Template, contract *ResultContract, resultPath, output string) (*Outcome, error) {
	if contract == nil {
		contract = DevProContract()
	}
	fileText := readOptionalFile(resultPath)

	switch tpl.ResultMode {
	case store.ResultModeFile:
		return extractOutcomeFromFile(contract, fileText, output)
	case store.ResultModeStdoutEnvelope:
		return extractOutcomeFromEnvelope(contract, output, fileText)
	case store.ResultModeStdoutStream:
		return extractOutcomeFromStream(contract, output, fileText)
	case store.ResultModeStdoutJSON:
		return extractOutcomeFromJSON(contract, output, fileText)
	default:
		if contract.Structured() {
			return extractStructuredFallback(contract, output, fileText)
		}
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
		}
		if trimmed := strings.TrimSpace(fileText); trimmed != "" {
			return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
		}
		return nil, ErrMissingResult
	}
}

func readOptionalFile(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		return ""
	}
	return string(data)
}

func extractOutcomeFromFile(contract *ResultContract, fileText, output string) (*Outcome, error) {
	if !contract.Structured() {
		if trimmed := strings.TrimSpace(fileText); trimmed != "" {
			return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
		}
		return extractStreamFallbackText(output)
	}

	var fileErr error
	if strings.TrimSpace(fileText) != "" {
		outcome, err := extractStructuredFromText(contract, fileText)
		if err == nil {
			return outcome, nil
		}
		fileErr = err
	}

	if outcome, err := extractOutcomeFromStream(contract, output, ""); err == nil {
		return outcome, nil
	} else if errors.Is(err, ErrExecutorOutput) && fileErr == nil {
		return nil, err
	} else if fileErr != nil {
		return nil, fileErr
	} else {
		return nil, err
	}
}

func extractOutcomeFromEnvelope(contract *ResultContract, output, fileText string) (*Outcome, error) {
	obj, ok := decodeEnvelopeObject(output)
	if ok {
		if err := checkEnvelopeError(obj); err != nil {
			return nil, err
		}
		if contract.Structured() {
			if raw, has := findStructuredOutput(obj); has && !isJSONNull(raw) {
				return validateContractValue(contract, raw)
			}
			var lastErr error
			for _, text := range extractEnvelopeReplyTexts(obj) {
				outcome, err := contract.Validate(text)
				if err == nil {
					return outcome, nil
				}
				lastErr = err
			}
			if strings.TrimSpace(fileText) != "" {
				if outcome, err := extractStructuredFromText(contract, fileText); err == nil {
					return outcome, nil
				}
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ErrNoJSONObject
		}

		for _, text := range extractEnvelopeReplyTexts(obj) {
			return &Outcome{Mode: ResultModeText, Text: text}, nil
		}
		if raw, has := findStructuredOutput(obj); has && !isJSONNull(raw) {
			return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(string(raw))}, nil
		}
		if trimmed := strings.TrimSpace(fileText); trimmed != "" {
			return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
		}
		return nil, ErrMissingResult
	}

	if contract.Structured() {
		return extractStructuredFallback(contract, output, fileText)
	}
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
	}
	if trimmed := strings.TrimSpace(fileText); trimmed != "" {
		return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
	}
	return nil, ErrMissingResult
}

func extractOutcomeFromJSON(contract *ResultContract, output, fileText string) (*Outcome, error) {
	obj, ok := decodeEnvelopeObject(output)
	if ok {
		if err := checkEnvelopeError(obj); err != nil {
			return nil, err
		}
		if contract.Structured() {
			if outcome, err := contract.Validate(output); err == nil {
				return outcome, nil
			}
			if outcome, err := extractOutcomeFromEnvelope(contract, output, fileText); err == nil {
				return outcome, nil
			}
			return contract.Validate(output)
		}
		for _, text := range extractEnvelopeReplyTexts(obj) {
			return &Outcome{Mode: ResultModeText, Text: text}, nil
		}
		return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(output)}, nil
	}

	if contract.Structured() {
		return extractStructuredFallback(contract, output, fileText)
	}
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
	}
	if trimmed := strings.TrimSpace(fileText); trimmed != "" {
		return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
	}
	return nil, ErrMissingResult
}

type streamEventKind int

const (
	streamEventNone streamEventKind = iota
	streamEventMeta
	streamEventTool
	streamEventAssistant
	streamEventResult
	streamEventError
)

type streamEvent struct {
	kind       streamEventKind
	text       string
	isDelta    bool
	structured json.RawMessage
	errMsg     string
}

func extractOutcomeFromStream(contract *ResultContract, output, fileText string) (*Outcome, error) {
	events, sawEvent := parseStreamEvents(output)
	if !sawEvent {
		return extractOutcomeFromEnvelope(contract, output, fileText)
	}

	// 若流末尾最后一个有效事件是执行器错误事件，直接按执行失败返回，不把错误文本当作正常答复。
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].kind == streamEventMeta {
			continue
		}
		if events[i].kind == streamEventError {
			return nil, fmt.Errorf("%w: %s", ErrExecutorOutput, events[i].errMsg)
		}
		break
	}

	var lastResultErr error
	// 1. 优先从最后一个 result 事件提取（Claude stream-json / AGY result）。
	for i := len(events) - 1; i >= 0; i-- {
		ev := events[i]
		if ev.kind != streamEventResult {
			continue
		}
		if contract.Structured() {
			if len(ev.structured) > 0 && !isJSONNull(ev.structured) {
				return validateContractValue(contract, ev.structured)
			}
			if strings.TrimSpace(ev.text) != "" {
				outcome, err := contract.Validate(ev.text)
				if err == nil {
					return outcome, nil
				}
				lastResultErr = err
			}
		} else if strings.TrimSpace(ev.text) != "" {
			return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(ev.text)}, nil
		}
		break
	}

	// 2. 回看最后一个工具/用户边界之后的助手消息块（如 Kimi 无 result 事件、或 Claude/AGY result 正文为空）。
	// 遇到任何工具消息即止，绝不越过工具消息回捞旧文本，也绝不把工具消息当作模型回答。
	trailing := trailingAssistantEvents(events)
	if len(trailing) > 0 {
		combined := joinAssistantText(trailing)
		if contract.Structured() {
			if strings.TrimSpace(combined) != "" {
				outcome, err := contract.Validate(combined)
				if err == nil {
					return outcome, nil
				}
				lastResultErr = err
			}
			for i := len(trailing) - 1; i >= 0; i-- {
				if strings.TrimSpace(trailing[i].text) == "" {
					continue
				}
				if outcome, err := contract.Validate(trailing[i].text); err == nil {
					return outcome, nil
				}
			}
		} else if strings.TrimSpace(combined) != "" {
			return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(combined)}, nil
		}
	}

	if lastResultErr != nil {
		return nil, lastResultErr
	}
	if strings.TrimSpace(fileText) != "" {
		if contract.Structured() {
			return extractStructuredFromText(contract, fileText)
		}
		return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(fileText)}, nil
	}
	if contract.Structured() {
		return nil, ErrNoJSONObject
	}
	return nil, ErrMissingResult
}

func extractStreamFallbackText(output string) (*Outcome, error) {
	events, sawEvent := parseStreamEvents(output)
	if !sawEvent {
		if trimmed := strings.TrimSpace(output); trimmed != "" {
			return &Outcome{Mode: ResultModeText, Text: trimmed}, nil
		}
		return nil, ErrMissingResult
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].kind == streamEventMeta {
			continue
		}
		if events[i].kind == streamEventError {
			return nil, fmt.Errorf("%w: %s", ErrExecutorOutput, events[i].errMsg)
		}
		break
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].kind == streamEventResult && strings.TrimSpace(events[i].text) != "" {
			return &Outcome{Mode: ResultModeText, Text: strings.TrimSpace(events[i].text)}, nil
		}
	}
	if trailing := trailingAssistantEvents(events); len(trailing) > 0 {
		if text := strings.TrimSpace(joinAssistantText(trailing)); text != "" {
			return &Outcome{Mode: ResultModeText, Text: text}, nil
		}
	}
	return nil, ErrMissingResult
}

func parseStreamEvents(output string) ([]streamEvent, bool) {
	normalized := strings.ReplaceAll(output, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	events := make([]streamEvent, 0, len(lines))
	sawEvent := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		ev := classifyStreamLine(trimmed)
		if ev.kind != streamEventNone {
			sawEvent = true
			events = append(events, ev)
		}
	}
	return events, sawEvent
}

func trailingAssistantEvents(events []streamEvent) []streamEvent {
	start := len(events)
	for i := len(events) - 1; i >= 0; i-- {
		switch events[i].kind {
		case streamEventTool, streamEventError:
			goto done
		case streamEventAssistant:
			start = i
		}
	}
done:
	if start >= len(events) {
		return nil
	}
	out := make([]streamEvent, 0, len(events)-start)
	for _, ev := range events[start:] {
		if ev.kind == streamEventAssistant && ev.text != "" {
			out = append(out, ev)
		}
	}
	return out
}

func joinAssistantText(events []streamEvent) string {
	var sb strings.Builder
	prevMessage := false
	for _, ev := range events {
		if ev.text == "" {
			continue
		}
		if ev.isDelta {
			sb.WriteString(ev.text)
			prevMessage = false
			continue
		}
		if sb.Len() > 0 && prevMessage {
			sb.WriteByte('\n')
		}
		sb.WriteString(ev.text)
		prevMessage = true
	}
	return sb.String()
}

// classifyStreamLine 按已知执行器事件协议解析单行 JSON，严格隔离工具消息、思考过程与模型答复。
func classifyStreamLine(line string) streamEvent {
	obj, ok := decodeJSONObject(line)
	if !ok {
		return streamEvent{kind: streamEventNone}
	}

	// Kimi stream-json（以 role 区分）
	switch fieldString(obj, "role") {
	case "meta":
		return streamEvent{kind: streamEventMeta}
	case "tool", "user":
		return streamEvent{kind: streamEventTool}
	case "error":
		msg := firstNonEmpty(fieldString(obj, "message"), rawStringOrText(obj["error"]), "执行器返回错误")
		return streamEvent{kind: streamEventError, errMsg: msg}
	case "assistant":
		text := fieldString(obj, "content")
		if strings.TrimSpace(text) == "" {
			return streamEvent{kind: streamEventMeta}
		}
		return streamEvent{kind: streamEventAssistant, text: text}
	}

	// AGY 旧版 stream-json（以 event 区分）
	switch fieldString(obj, "event") {
	case "init":
		return streamEvent{kind: streamEventMeta}
	case "error":
		msg := firstNonEmpty(nestedFieldString(obj, "error", "message"), fieldString(obj, "message"), "执行器返回错误")
		return streamEvent{kind: streamEventError, errMsg: msg}
	case "step_update":
		stepType := strings.ToLower(nestedFieldString(obj, "step_update", "step_type"))
		switch stepType {
		case "tool", "user_input":
			return streamEvent{kind: streamEventTool}
		case "agent_response":
			delta := nestedFieldString(obj, "step_update", "text_delta")
			if delta == "" {
				return streamEvent{kind: streamEventMeta}
			}
			isDelta := strings.EqualFold(nestedFieldString(obj, "step_update", "state"), "ACTIVE")
			return streamEvent{kind: streamEventAssistant, text: delta, isDelta: isDelta}
		default:
			return streamEvent{kind: streamEventMeta}
		}
	case "result":
		status := nestedFieldString(obj, "result", "status")
		if status != "" && !strings.EqualFold(status, "SUCCESS") {
			return streamEvent{kind: streamEventError, errMsg: "执行失败: " + status}
		}
		structured, _ := findStructuredOutput(obj)
		resp := nestedFieldString(obj, "result", "response")
		return streamEvent{kind: streamEventResult, text: resp, structured: structured}
	}

	// Claude Code / AGY 新版 / Codex（以 type 区分）
	typ := fieldString(obj, "type")
	switch typ {
	case "system":
		return streamEvent{kind: streamEventMeta}
	case "user":
		return streamEvent{kind: streamEventTool}
	case "assistant":
		if msgRole := nestedFieldString(obj, "message", "role"); msgRole != "" && msgRole != "assistant" {
			return streamEvent{kind: streamEventTool}
		}
		text := extractClaudeAssistantText(obj)
		if strings.TrimSpace(text) == "" {
			return streamEvent{kind: streamEventMeta}
		}
		return streamEvent{kind: streamEventAssistant, text: text}
	case "result":
		if fieldBool(obj, "is_error") {
			msg := firstNonEmpty(fieldString(obj, "result"), fieldString(obj, "subtype"), "执行器返回错误")
			return streamEvent{kind: streamEventError, errMsg: msg}
		}
		if sub := fieldString(obj, "subtype"); sub != "" && sub != "success" {
			msg := firstNonEmpty(fieldString(obj, "result"), sub)
			return streamEvent{kind: streamEventError, errMsg: msg}
		}
		structured, _ := findStructuredOutput(obj)
		return streamEvent{kind: streamEventResult, text: fieldString(obj, "result"), structured: structured}
	case "thread.started", "turn.started", "turn.completed":
		return streamEvent{kind: streamEventMeta}
	case "turn.failed", "error":
		msg := firstNonEmpty(fieldString(obj, "message"), nestedFieldString(obj, "error", "message"), "执行器返回错误")
		return streamEvent{kind: streamEventError, errMsg: msg}
	case "item.started", "item.updated", "item.completed":
		itemType := nestedFieldString(obj, "item", "type")
		switch itemType {
		case "agent_message":
			if typ == "item.completed" {
				text := nestedFieldString(obj, "item", "text")
				if strings.TrimSpace(text) != "" {
					return streamEvent{kind: streamEventAssistant, text: text}
				}
			}
			return streamEvent{kind: streamEventMeta}
		case "command_execution", "mcp_tool_call", "file_change":
			return streamEvent{kind: streamEventTool}
		default:
			return streamEvent{kind: streamEventMeta}
		}
	}

	// 兜底识别匿名工具消息（含 tool_use_id / tool_call_id 等），避免未知协议把工具输出误判为模型答复。
	if _, hasToolUse := obj["tool_use_id"]; hasToolUse {
		return streamEvent{kind: streamEventTool}
	}
	if _, hasToolCall := obj["tool_call_id"]; hasToolCall {
		return streamEvent{kind: streamEventTool}
	}
	return streamEvent{kind: streamEventNone}
}

func extractStructuredFromText(contract *ResultContract, text string) (*Outcome, error) {
	if obj, ok := decodeJSONObject(text); ok {
		if err := checkEnvelopeError(obj); err != nil {
			return nil, err
		}
		if raw, has := findStructuredOutput(obj); has && !isJSONNull(raw) {
			if outcome, err := validateContractValue(contract, raw); err == nil {
				return outcome, nil
			}
		}
		for _, candidate := range extractEnvelopeReplyTexts(obj) {
			if outcome, err := contract.Validate(candidate); err == nil {
				return outcome, nil
			}
		}
	}
	return contract.Validate(text)
}

func extractStructuredFallback(contract *ResultContract, output, fileText string) (*Outcome, error) {
	var lastErr error = ErrNoJSONObject
	for _, text := range []string{output, fileText} {
		if strings.TrimSpace(text) == "" {
			continue
		}
		outcome, err := extractStructuredFromText(contract, text)
		if err == nil {
			return outcome, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func validateContractValue(contract *ResultContract, raw json.RawMessage) (*Outcome, error) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return contract.Validate(s)
	}
	return contract.Validate(string(raw))
}

func checkEnvelopeError(obj map[string]json.RawMessage) error {
	if fieldBool(obj, "is_error") {
		msg := firstNonEmpty(fieldString(obj, "result"), fieldString(obj, "message"), fieldString(obj, "subtype"), "执行器返回错误")
		return fmt.Errorf("%w: %s", ErrExecutorOutput, msg)
	}
	if fieldString(obj, "type") == "result" {
		if sub := fieldString(obj, "subtype"); sub != "" && sub != "success" {
			msg := firstNonEmpty(fieldString(obj, "result"), sub)
			return fmt.Errorf("%w: %s", ErrExecutorOutput, msg)
		}
	}
	if fieldString(obj, "event") == "error" || fieldString(obj, "role") == "error" {
		msg := firstNonEmpty(fieldString(obj, "message"), nestedFieldString(obj, "error", "message"), "执行器返回错误")
		return fmt.Errorf("%w: %s", ErrExecutorOutput, msg)
	}
	return nil
}

// findStructuredOutput 定位信封中的 structured_output 字段，覆盖顶层与 result 下一层。
func findStructuredOutput(obj map[string]json.RawMessage) (json.RawMessage, bool) {
	if raw, ok := obj["structured_output"]; ok {
		return raw, true
	}
	if raw, ok := obj["result"]; ok {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
			if inner, ok := nested["structured_output"]; ok {
				return inner, true
			}
		}
	}
	return nil, false
}

// envelopeTextKeys 是各执行器输出信封中承载回复正文的常见字段名。
var envelopeTextKeys = []string{"result", "response", "content", "text", "output"}

// extractEnvelopeReplyTexts 从信封中提取模型回复文本，忽略 user/tool 消息与 thinking/tool_use 内容块。
func extractEnvelopeReplyTexts(obj map[string]json.RawMessage) []string {
	if typ := fieldString(obj, "type"); typ == "user" {
		return nil
	}
	if role := fieldString(obj, "role"); role == "user" || role == "tool" || role == "meta" {
		return nil
	}

	var texts []string
	appendText := func(s string) {
		if strings.TrimSpace(s) != "" {
			texts = append(texts, s)
		}
	}
	for _, key := range envelopeTextKeys {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		if key == "content" {
			appendText(extractClaudeContentText(raw))
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			appendText(s)
		}
	}
	if raw, ok := obj["result"]; ok {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(raw, &nested); err == nil && nested != nil {
			for _, inner := range envelopeTextKeys {
				if val, has := nested[inner]; has {
					var s string
					if err := json.Unmarshal(val, &s); err == nil {
						appendText(s)
					}
				}
			}
		}
	}
	if raw, ok := obj["message"]; ok {
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(raw, &msg); err == nil && msg != nil {
			if role := fieldString(msg, "role"); role == "" || role == "assistant" {
				if contentRaw, has := msg["content"]; has {
					appendText(extractClaudeContentText(contentRaw))
				}
				for _, inner := range []string{"text", "response", "output"} {
					if val, has := msg[inner]; has {
						var s string
						if err := json.Unmarshal(val, &s); err == nil {
							appendText(s)
						}
					}
				}
			}
		}
	}
	return texts
}

func extractClaudeAssistantText(obj map[string]json.RawMessage) string {
	raw, ok := obj["message"]
	if !ok {
		return ""
	}
	var msg map[string]json.RawMessage
	if err := json.Unmarshal(raw, &msg); err != nil || msg == nil {
		return ""
	}
	contentRaw, ok := msg["content"]
	if !ok {
		return ""
	}
	return extractClaudeContentText(contentRaw)
}

// extractClaudeContentText 仅从内容块数组中提取 type=="text" 的块（或纯字符串），
// 过滤 thinking、tool_use 与 tool_result 块，防止思维链或工具消息混入最终正文。
func extractClaudeContentText(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func decodeEnvelopeObject(text string) (map[string]json.RawMessage, bool) {
	if obj, ok := decodeJSONObject(text); ok {
		return obj, true
	}
	if raw, ok := lastJSONObject(text); ok {
		return decodeJSONObject(raw)
	}
	return nil, false
}

// decodeJSONObject 把整段文本解码为 JSON 对象；含多余内容或非对象时返回 false。
func decodeJSONObject(text string) (map[string]json.RawMessage, bool) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func fieldString(obj map[string]json.RawMessage, key string) string {
	raw, ok := obj[key]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return ""
	}
	return s
}

func fieldBool(obj map[string]json.RawMessage, key string) bool {
	raw, ok := obj[key]
	if !ok {
		return false
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return false
	}
	return b
}

func nestedFieldString(obj map[string]json.RawMessage, parent, child string) string {
	raw, ok := obj[parent]
	if !ok {
		return ""
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(raw, &nested); err != nil || nested == nil {
		return ""
	}
	return fieldString(nested, child)
}

func rawStringOrText(raw json.RawMessage) string {
	if len(raw) == 0 || isJSONNull(raw) {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

func isJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
