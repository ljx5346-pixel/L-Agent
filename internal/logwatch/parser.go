package logwatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrUnknownFormat 表示请求的日志格式不在支持范围内。
var ErrUnknownFormat = errors.New("logwatch: 不支持的日志格式")

// Parser 把一行原始日志文本解析为零或多条统一日志行。
// 实现会持有跨行状态（如工具调用与结果的配对），单个实例不可并发使用。
type Parser interface {
	Parse(raw string) []Line
}

// NewParser 返回指定格式的解析器；未知取值按 auto 处理。
func NewParser(format Format) Parser {
	switch format {
	case FormatCodex:
		return &codexParser{pending: make(map[string]pendingCall)}
	case FormatClaude, FormatAgy, FormatAgyWSL:
		// 已部署的 agy 和 agy-wsl 模板也使用 claude，按事件字段兼容两种 stream-json 报文。
		return newAgyParser()
	case FormatKimi:
		return &kimiParser{pending: make(map[string]pendingCall)}
	case FormatMyAgent:
		return &myAgentParser{pending: make(map[string]pendingCall)}
	case FormatRaw:
		return rawParser{}
	case FormatPlain:
		return plainParser{}
	default:
		return newAutoParser()
	}
}

// ParseFormat 把执行器模板的 log_format 取值解析为日志格式。
// claude 与 agy 都产出 stream-json 事件流，plain 按纯文本逐行展示（仍保留错误行识别）。
func ParseFormat(name string) (Format, error) {
	switch trimmed := Format(strings.ToLower(strings.TrimSpace(name))); trimmed {
	case "", FormatAuto:
		return FormatAuto, nil
	case FormatCodex:
		return FormatCodex, nil
	case FormatClaude:
		return FormatClaude, nil
	case FormatAgy:
		return FormatAgy, nil
	case FormatAgyWSL:
		return FormatAgyWSL, nil
	case FormatKimi:
		return FormatKimi, nil
	case FormatMyAgent:
		return FormatMyAgent, nil
	case FormatRaw:
		return FormatRaw, nil
	case FormatPlain:
		return FormatPlain, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownFormat, name)
	}
}

// autoParser 逐行判定来源格式后委托给对应解析器，各格式解析器在首次命中时创建并保留其跨行状态。
type autoParser struct {
	parsers map[Format]Parser
}

func newAutoParser() *autoParser {
	return &autoParser{parsers: make(map[Format]Parser)}
}

func (p *autoParser) Parse(raw string) []Line {
	format := DetectFormat(raw)
	if format == FormatRaw {
		return rawParser{}.Parse(raw)
	}
	sub, ok := p.parsers[format]
	if !ok {
		sub = NewParser(format)
		p.parsers[format] = sub
	}
	return sub.Parse(raw)
}

// DetectFormat 按单行 JSON 字段特征判定来源格式；非 JSON 行或无法判定时返回 raw。
func DetectFormat(raw string) Format {
	obj, ok := decodeObject(raw)
	if !ok {
		return FormatRaw
	}

	switch fieldString(obj, "role") {
	case "meta", "assistant", "tool", "error":
		return FormatKimi
	}
	switch fieldString(obj, "event") {
	case "init", "step_update", "result", "error":
		return FormatAgy
	}

	typ := fieldString(obj, "type")
	switch {
	case isMyAgentEventType(typ) && (hasField(obj, "data") || hasField(obj, "seq")):
		return FormatMyAgent
	case isCodexEventType(typ):
		return FormatCodex
	case typ == "assistant" || typ == "user":
		if hasField(obj, "message") {
			return FormatClaude
		}
	case typ == "system" || typ == "result":
		if hasField(obj, "subtype") || hasField(obj, "session_id") || hasField(obj, "is_error") {
			return FormatClaude
		}
	}
	return FormatRaw
}

func isCodexEventType(typ string) bool {
	switch typ {
	case "thread.started", "turn.started", "turn.completed", "turn.failed",
		"item.started", "item.updated", "item.completed", "error":
		return true
	default:
		return false
	}
}

func isMyAgentEventType(typ string) bool {
	switch typ {
	case "session.meta", "turn.start", "turn.end", "message.user", "message.assistant",
		"tool.result", "approval.decision", "context.summary", "todo.updated":
		return true
	default:
		return false
	}
}

// rawParser 把一行文本原样展示，并按常见关键词标记级别与错误。
type rawParser struct{}

func (rawParser) Parse(raw string) []Line {
	text := strings.TrimRight(raw, "\r\n")
	level, isErr := detectTextLevel(text)
	if strings.TrimSpace(text) == "" {
		level = LevelDim
	}
	kind := KindRaw
	if isErr {
		kind = KindError
	}
	return []Line{{Level: level, Kind: kind, Summary: text, Raw: raw, IsError: isErr}}
}

// plainParser 处理自定义外部执行器的纯文本输出：逐行展示为普通正文，仍按关键词识别错误行。
// 与 rawParser 的差别只在正文行的类别：plain 是「有内容但未结构化」的文字，raw 是无法归类的原始行。
type plainParser struct{}

func (plainParser) Parse(raw string) []Line {
	text := strings.TrimRight(raw, "\r\n")
	level, isErr := detectTextLevel(text)
	if isErr {
		return []Line{{Level: LevelError, Kind: KindError, Summary: text, Raw: raw, IsError: true}}
	}
	if strings.TrimSpace(text) == "" {
		level = LevelDim
	}
	return []Line{{Level: level, Kind: KindText, Summary: text, Raw: raw}}
}

// builder 收集一条原始行展开出的全部日志行，统一填充 Raw 与来源时间。
type builder struct {
	raw string
	ts  time.Time
	out []Line
}

func (b *builder) add(kind Kind, level Level, summary string) {
	b.out = append(b.out, Line{Timestamp: b.ts, Level: level, Kind: kind, Summary: summary, Raw: b.raw})
}

// addDetail 追加一条带结构化信息的日志行；Detail 为空时与 add 等价。
func (b *builder) addDetail(kind Kind, level Level, summary string, detail *Detail) {
	if detail.empty() {
		b.add(kind, level, summary)
		return
	}
	b.out = append(b.out, Line{Timestamp: b.ts, Level: level, Kind: kind, Summary: summary, Raw: b.raw, Detail: detail})
}

// fail 追加一条错误行，IsError 置真以供窗口侧高亮。
func (b *builder) fail(summary string) {
	b.out = append(b.out, Line{
		Timestamp: b.ts,
		Level:     LevelError,
		Kind:      KindError,
		Summary:   summary,
		Raw:       b.raw,
		IsError:   true,
	})
}

// failDetail 追加一条带结构化信息的错误行。
func (b *builder) failDetail(summary string, detail *Detail) {
	line := Line{
		Timestamp: b.ts,
		Level:     LevelError,
		Kind:      KindError,
		Summary:   summary,
		Raw:       b.raw,
		IsError:   true,
	}
	if !detail.empty() {
		line.Detail = detail
	}
	b.out = append(b.out, line)
}

// text 把多行文本按行展开为同类日志行。
func (b *builder) text(kind Kind, level Level, content string) {
	for _, line := range splitLines(content) {
		b.add(kind, level, line)
	}
}

// output 把工具输出按行展开：命中错误关键词的行标为错误行，其余按次要文字展示。
func (b *builder) output(content string) {
	b.outputDetail(content, nil)
}

// outputDetail 把工具输出按行展开，并为每行附带调用上下文的结构化信息。
func (b *builder) outputDetail(content string, detail *Detail) {
	for _, line := range splitLines(content) {
		level, isErr := detectTextLevel(line)
		if isErr {
			b.failDetail(line, detail)
			continue
		}
		if level == LevelInfo {
			level = LevelDim
		}
		b.addDetail(KindTool, level, line, detail)
	}
}

// decodeObject 把一行文本解码为 JSON 对象字段表；非对象或解码失败返回 false。
func decodeObject(raw string) (map[string]json.RawMessage, bool) {
	trimmed := trimLine(raw)
	if !strings.HasPrefix(trimmed, "{") {
		return nil, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func hasField(obj map[string]json.RawMessage, key string) bool {
	_, ok := obj[key]
	return ok
}

// fieldString 读取对象中的字符串字段；字段缺失或类型不符时返回空串。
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

// trimLine 去掉行首尾空白与 UTF-8 BOM。
func trimLine(raw string) string {
	return strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
}

// splitLines 按换行拆分文本并丢弃末尾空行；单独的 \r 也视为换行，兼容进度条式覆盖输出。
func splitLines(text string) []string {
	if text == "" {
		return nil
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	parts := strings.Split(normalized, "\n")
	for len(parts) > 0 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

var (
	errorKeywords = []string{"error", "fatal", "exception", "failed", "failure", "panic", "错误", "失败"}
	warnKeywords  = []string{"warn", "warning", "警告"}
	debugKeywords = []string{"debug", "trace", "调试"}
)

// detectTextLevel 按关键词判定文本行的级别与是否为错误行。
func detectTextLevel(text string) (Level, bool) {
	lower := strings.ToLower(text)
	for _, kw := range errorKeywords {
		if strings.Contains(lower, kw) {
			return LevelError, true
		}
	}
	for _, kw := range warnKeywords {
		if strings.Contains(lower, kw) {
			return LevelWarn, false
		}
	}
	for _, kw := range debugKeywords {
		if strings.Contains(lower, kw) {
			return LevelDebug, false
		}
	}
	return LevelInfo, false
}

// 摘要文本的最大展示宽度（字符），超出部分截断，避免超长单行（如压缩后的 JSON）淹没执行主线。
const digestWidth = 90

// digest 把任意文本压成单行摘要：换行以 ⏎ 标记，超长时截断。
func digest(text string) string {
	flat := strings.TrimSpace(text)
	flat = strings.NewReplacer("\r\n", " ⏎ ", "\n", " ⏎ ", "\r", " ⏎ ").Replace(flat)
	if runes := []rune(flat); len(runes) > digestWidth {
		return string(runes[:digestWidth]) + " …"
	}
	return flat
}

// Windows 下执行器一律以 shell 绝对路径包裹真实命令，路径本身长达百余字符且无信息量，摘要时剥掉外壳。
var shellWrapperRe = regexp.MustCompile(`(?is)^\s*"?(?:[A-Za-z]:)?[^"]*?[\\/]?(pwsh|powershell|cmd|bash|sh)(?:\.exe)?"?\s+(?:-Command|-c|-lc|/c)\s+(.+)$`)

// commandDigest 把完整命令行压缩为可读摘要：剥离 shell 包装器与外层引号，折叠换行，超长截断。
func commandDigest(command string) string {
	text := strings.TrimSpace(command)
	if text == "" {
		return "(空命令)"
	}
	if m := shellWrapperRe.FindStringSubmatch(text); m != nil {
		text = unescapeShellArg(stripOuterQuotes(strings.TrimSpace(m[2])))
	}
	return digest(text)
}

// stripOuterQuotes 剥离整段文本外层的一对引号；首尾引号不同或中间再次出现该引号时原样返回，避免破坏命令语义。
func stripOuterQuotes(text string) string {
	if len(text) < 2 {
		return text
	}
	quote := text[0]
	if quote != '"' && quote != '\'' {
		return text
	}
	if text[len(text)-1] != quote {
		return text
	}
	if strings.Contains(text[1:len(text)-1], string(quote)) {
		return text
	}
	return text[1 : len(text)-1]
}

// unescapeShellArg 还原 shell 参数中的反斜杠与引号转义；其余反斜杠（正则、路径分隔符）保持原样。
func unescapeShellArg(text string) string {
	if !strings.Contains(text, `\`) {
		return text
	}
	var sb strings.Builder
	for i := 0; i < len(text); i++ {
		if text[i] == '\\' && i+1 < len(text) {
			next := text[i+1]
			if next == '\\' || next == '"' || next == '\'' {
				sb.WriteByte(next)
				i++
				continue
			}
		}
		sb.WriteByte(text[i])
	}
	return sb.String()
}

// 按优先级挑选最能代表一次工具调用的参数名。
var keyArgNames = []string{"command", "CommandLine", "file_path", "path", "Path", "pattern", "url", "query", "description", "prompt"}

// argDigest 从工具调用参数中提取代表性字段作为摘要；参数不是对象时退化为原文摘要。
func argDigest(args json.RawMessage) string {
	if len(args) == 0 {
		return ""
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(args, &obj); err != nil {
		var s string
		if err := json.Unmarshal(args, &s); err == nil {
			return digest(s)
		}
		return digest(string(args))
	}
	for _, key := range keyArgNames {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			continue
		}
		if key == "command" || key == "CommandLine" {
			return commandDigest(s)
		}
		return digest(s)
	}
	return digest(string(args))
}

// contentText 把消息内容字段（字符串或内容块数组）统一为纯文本。
func contentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &blocks); err == nil {
		parts := make([]string, 0, len(blocks))
		for _, blk := range blocks {
			if blk.Text != "" {
				parts = append(parts, blk.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return string(raw)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// eventTime 从事件对象中读取来源自带时间（字符串 RFC3339 或数字 Unix 毫秒/秒）；无法解析时返回零值。
func eventTime(obj map[string]json.RawMessage) time.Time {
	for _, key := range []string{"timestamp", "time"} {
		raw, ok := obj[key]
		if !ok {
			continue
		}
		var text string
		if err := json.Unmarshal(raw, &text); err == nil {
			text = strings.TrimSpace(text)
			if text == "" {
				continue
			}
			for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
				if t, err := time.Parse(layout, text); err == nil {
					return t
				}
			}
			continue
		}
		var num float64
		if err := json.Unmarshal(raw, &num); err == nil && num > 0 {
			// 大于 1e11 视为 Unix 毫秒，否则按 Unix 秒处理。
			if num >= 1e11 {
				return time.UnixMilli(int64(num))
			}
			return time.Unix(int64(num), int64((num-float64(int64(num)))*1e9))
		}
	}
	return time.Time{}
}

// builderFor 创建带来源时间与原文的 builder。
func builderFor(raw string) *builder {
	b := &builder{raw: raw}
	if obj, ok := decodeObject(raw); ok {
		b.ts = eventTime(obj)
	}
	return b
}

// pendingKey 把工具调用 ID 归一化为配对表的键；空 ID 不参与配对。
func pendingKey(id string) string {
	return strings.TrimSpace(id)
}

// takePending 取出并移除一次工具调用的挂起记录；未命中时返回调用方给出的兜底值。
// 兼容只有完成事件（没有对应开始事件）的记录：调用方仍以兜底摘要与本次完成事件的自有字段呈现。
func takePending[T any](pending map[string]T, id string, fallback T) T {
	key := pendingKey(id)
	if key == "" || pending == nil {
		return fallback
	}
	recorded, ok := pending[key]
	if !ok {
		return fallback
	}
	delete(pending, key)
	return recorded
}

// rememberPending 记录一次工具调用的挂起信息；ID 为空时不记录，避免并发调用错配。
func rememberPending[T any](pending map[string]T, id string, value T) {
	key := pendingKey(id)
	if key == "" || pending == nil {
		return
	}
	pending[key] = value
}

// shortID 截取标识前 8 位用于展示，避免整条会话标识挤占行宽。
func shortID(id string) string {
	if id == "" {
		return "unknown"
	}
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}
