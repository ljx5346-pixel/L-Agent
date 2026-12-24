package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// 任务结果契约的取值，供任务下发入口选择输出约束。
const (
	// ResultModeText 是默认文本结果：直接返回最终正文，不追加 JSON 输出要求。
	ResultModeText = "text"
	// ResultModeDevPro 是 dev-pro 六字段结果契约，沿用 codex-result.schema.json 校验。
	ResultModeDevPro = "dev-pro"
	// ResultModeJSONSchema 是调用方显式给出的 JSON Schema 结果契约。
	ResultModeJSONSchema = "json_schema"
)

// ErrInvalidContract 表示结果契约本身非法，应在发起模型调用前拒绝。
var ErrInvalidContract = errors.New("executor: 非法结果约束")

// ResultContract 描述一次执行的结果输出契约：文本、dev-pro 六字段或自定义 JSON Schema。
// 实例在解析时完成 JSON Schema 编译，可在多个 goroutine 间只读复用。
type ResultContract struct {
	mode     string
	schema   json.RawMessage
	resolved *jsonschema.Resolved
}

// Outcome 是一次执行按结果契约校验后的输出。
type Outcome struct {
	// Mode 取 ResultMode* 之一。
	Mode string
	// Text 是模型最终正文原文，三种模式均保留。
	Text string
	// Result 仅 dev-pro 模式填充，为通过六字段校验的结构化结果。
	Result *Result
	// Raw 是 dev-pro 或自定义 JSON Schema 模式下通过校验的 JSON 对象原文。
	Raw json.RawMessage
}

// DevProContract 返回 dev-pro 六字段结果契约。
func DevProContract() *ResultContract {
	return &ResultContract{mode: ResultModeDevPro}
}

// ParseResultContract 解析结果模式与可选 JSON Schema。
// 空模式按文本处理；json_schema 模式必须先编译成功，编译失败返回包装 ErrInvalidContract 的错误，
// 调用方据此在发起模型调用前拒绝非法自定义约束。
func ParseResultContract(mode string, schema json.RawMessage) (*ResultContract, error) {
	normalized := strings.ToLower(strings.TrimSpace(mode))
	switch normalized {
	case "", ResultModeText:
		return &ResultContract{mode: ResultModeText}, nil
	case ResultModeDevPro, "devpro":
		return DevProContract(), nil
	case ResultModeJSONSchema, "json-schema", "jsonschema":
		return compileJSONSchemaContract(schema)
	default:
		return nil, fmt.Errorf("%w: 结果模式 %q 不受支持，只接受 text、dev-pro 或 json_schema", ErrInvalidContract, mode)
	}
}

// compileJSONSchemaContract 解析并编译自定义 JSON Schema。
func compileJSONSchemaContract(raw json.RawMessage) (*ResultContract, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%w: json_schema 模式必须提供 JSON Schema", ErrInvalidContract)
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("%w: JSON Schema 顶层必须是 JSON 对象", ErrInvalidContract)
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(trimmed, &schema); err != nil {
		return nil, fmt.Errorf("%w: 解析 JSON Schema 失败: %v", ErrInvalidContract, err)
	}
	if schema.Type != "" && schema.Type != "object" {
		return nil, fmt.Errorf("%w: JSON Schema 顶层 type 必须是 object", ErrInvalidContract)
	}
	if len(schema.Types) > 0 && !containsString(schema.Types, "object") {
		return nil, fmt.Errorf("%w: JSON Schema 顶层 type 必须包含 object", ErrInvalidContract)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("%w: 编译 JSON Schema 失败: %v", ErrInvalidContract, err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, trimmed); err != nil {
		return nil, fmt.Errorf("%w: 解析 JSON Schema 失败: %v", ErrInvalidContract, err)
	}
	return &ResultContract{
		mode:     ResultModeJSONSchema,
		schema:   json.RawMessage(compact.Bytes()),
		resolved: resolved,
	}, nil
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}

// Mode 返回规范化后的结果模式。
func (c *ResultContract) Mode() string {
	if c == nil {
		return ResultModeText
	}
	return c.mode
}

// Structured 表示该契约要求模型在最终正文中给出结构化 JSON。
func (c *ResultContract) Structured() bool {
	if c == nil {
		return false
	}
	return c.mode == ResultModeDevPro || c.mode == ResultModeJSONSchema
}

// SchemaJSON 返回自定义 JSON Schema 原文；非 json_schema 模式返回 nil。
func (c *ResultContract) SchemaJSON() json.RawMessage {
	if c == nil || c.mode != ResultModeJSONSchema {
		return nil
	}
	return c.schema
}

// SystemPromptSuffix 返回需要追加到系统提示末尾的结构化输出约束段落；
// 文本模式不需要追加，返回空串。
func (c *ResultContract) SystemPromptSuffix() string {
	if c == nil {
		return ""
	}
	switch c.mode {
	case ResultModeDevPro:
		return SystemPromptSuffix()
	case ResultModeJSONSchema:
		return strings.TrimSpace(`
## 结构化输出约束

结束回复时必须在正文末尾给出一个符合下列 JSON Schema 的 JSON 对象，允许包裹在 JSON 代码块中，
也允许在代码块之外附加说明文字，但不得省略该对象：

` + string(c.schema) + `

约束细则：
- 顶层必须是 JSON 对象，并满足上面 JSON Schema 的全部约束；
- 不得把过程日志或工具输出当作最终结果对象。
`)
	default:
		return ""
	}
}

// CorrectionPrompt 生成校验失败后的纠错提示，要求只补正结果对象，不重跑任务。
func (c *ResultContract) CorrectionPrompt(cause error) string {
	if c == nil || !c.Structured() {
		return ""
	}
	if c.mode == ResultModeDevPro {
		return CorrectionPrompt(cause)
	}
	reason := "回复中未找到完整的 JSON 对象"
	if cause != nil && !errors.Is(cause, ErrNoJSONObject) {
		reason = cause.Error()
	}
	return fmt.Sprintf(`上一轮回复的结构化结果未通过校验：%s

请不要重述已完成的分析，直接在回复末尾重新给出一个符合下列 JSON Schema 的完整 JSON 对象，
只修正被指出的问题，其余字段按上一轮的实际结果如实填写：

%s`, reason, string(c.schema))
}

// Validate 按契约从最终正文提取并校验结果。
// 文本模式直接返回正文；dev-pro 沿用 ExtractAndValidate；自定义 JSON Schema 先提取最后一个
// 完整 JSON 对象，再按编译好的 schema 校验。
func (c *ResultContract) Validate(text string) (*Outcome, error) {
	if c == nil || c.mode == ResultModeText {
		return &Outcome{Mode: ResultModeText, Text: text}, nil
	}
	if c.mode == ResultModeDevPro {
		res, err := ExtractAndValidate(text)
		if err != nil {
			return nil, err
		}
		raw, err := json.Marshal(res)
		if err != nil {
			return nil, fmt.Errorf("executor: 编码结构化结果失败: %w", err)
		}
		return &Outcome{Mode: ResultModeDevPro, Text: text, Result: res, Raw: raw}, nil
	}

	raw, ok := lastJSONObject(text)
	if !ok {
		return nil, ErrNoJSONObject
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, invalidf("JSON Schema 结果解析失败: %v", err)
	}
	if _, ok := value.(map[string]any); !ok {
		return nil, invalidf("JSON Schema 结果顶层必须是 JSON 对象")
	}
	if c.resolved == nil {
		return nil, fmt.Errorf("%w: JSON Schema 尚未编译", ErrInvalidContract)
	}
	if err := c.resolved.Validate(value); err != nil {
		return nil, invalidf("JSON Schema 校验失败: %v", err)
	}
	return &Outcome{
		Mode: ResultModeJSONSchema,
		Text: text,
		Raw:  json.RawMessage(raw),
	}, nil
}

// BusinessSummary 从校验后的结果对象中提取业务完成状态与改动文件数。
// 仅当结果对象显式带有合法 status 或 files_changed 时才填充，缺失时保持零值。
func BusinessSummary(outcome *Outcome) (status string, filesChanged int) {
	if outcome == nil {
		return "", 0
	}
	if outcome.Result != nil {
		return outcome.Result.Status, len(outcome.Result.FilesChanged)
	}
	if len(outcome.Raw) == 0 {
		return "", 0
	}
	var obj struct {
		Status       string   `json:"status"`
		FilesChanged []string `json:"files_changed"`
	}
	if err := json.Unmarshal(outcome.Raw, &obj); err != nil {
		return "", 0
	}
	switch obj.Status {
	case StatusDone, StatusPartial, StatusBlocked:
		status = obj.Status
	}
	return status, len(obj.FilesChanged)
}
