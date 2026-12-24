// Package executor 实现 self 执行器：注入结构化输出约束、提取并严格校验最终回复中的结果 JSON，
// 校验失败时自动追加纠错提示重跑。
// 本包仅依赖 internal/core、internal/llm、internal/session 与 internal/approval。
package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// status 字段的枚举取值，与 codex-result.schema.json 一致。
const (
	StatusDone    = "done"
	StatusPartial = "partial"
	StatusBlocked = "blocked"
)

// schema 中各字符串字段的建议字数上限，按 Unicode 码点计数（JSON Schema 的 maxLength 语义）。
// 按架构设计 5.1 节「超长照收」规则，这些上限只用于系统提示约束模型输出篇幅，
// 不参与校验：超长字符串原文照收，不截断、不判失败。
const (
	maxCriterionLength = 100
	maxEvidenceLength  = 200
	maxCommandLength   = 200
	maxNotesLength     = 200
)

var (
	// ErrNoJSONObject 表示回复文本中不存在任何完整的 JSON 对象。
	ErrNoJSONObject = errors.New("executor: 回复中未找到完整的 JSON 对象")
	// ErrInvalidResult 表示提取到的 JSON 对象不符合 codex-result.schema.json。
	ErrInvalidResult = errors.New("executor: 结构化结果校验失败")
)

// Acceptance 是单条验收项：criterion 说明检查点，passed 标注是否通过，evidence 给出依据。
type Acceptance struct {
	Criterion string `json:"criterion"`
	Passed    bool   `json:"passed"`
	Evidence  string `json:"evidence"`
}

// VerifyCommand 是一条已实际执行的验证命令及其退出码。
type VerifyCommand struct {
	Cmd      string `json:"cmd"`
	ExitCode int    `json:"exit_code"`
}

// Result 是执行器要求模型在结束回复中给出的结构化结果，字段与 codex-result.schema.json 一一对应。
type Result struct {
	// Status 只接受 done、partial、blocked。
	Status string `json:"status"`
	// FilesChanged 是本次新增或改动的文件路径列表。
	FilesChanged []string `json:"files_changed"`
	// Acceptance 是逐条验收结论。
	Acceptance []Acceptance `json:"acceptance"`
	// VerifyCommands 是实际执行过的验证命令；未执行任何命令时为空数组。
	VerifyCommands []VerifyCommand `json:"verify_commands"`
	// SelfFixRounds 是模型自述的自修复轮数。
	SelfFixRounds int `json:"self_fix_rounds"`
	// Notes 是补充说明。
	Notes string `json:"notes"`
}

// resultFields 是顶层对象的全部合法字段名；schema 声明 additionalProperties 为 false。
var resultFields = map[string]struct{}{
	"status": {}, "files_changed": {}, "acceptance": {},
	"verify_commands": {}, "self_fix_rounds": {}, "notes": {},
}

// acceptanceFields 与 verifyCommandFields 是两个嵌套对象的全部合法字段名。
var (
	acceptanceFields    = map[string]struct{}{"criterion": {}, "passed": {}, "evidence": {}}
	verifyCommandFields = map[string]struct{}{"cmd": {}, "exit_code": {}}
)

// ExtractAndValidate 从回复文本中提取最后一个完整的 JSON 对象并按 codex-result.schema.json 严格校验：
// 必填字段缺失、类型不符、枚举越界或出现未知字段均返回包装 ErrInvalidResult 的错误；
// 字符串超出建议字数上限时按「超长照收」规则原文保留，不截断、不判失败。
func ExtractAndValidate(text string) (*Result, error) {
	raw, ok := lastJSONObject(text)
	if !ok {
		return nil, ErrNoJSONObject
	}

	fields, err := decodeObject("顶层对象", json.RawMessage(raw))
	if err != nil {
		return nil, err
	}
	if err := rejectUnknown("顶层对象", fields, resultFields); err != nil {
		return nil, err
	}
	if err := requireFields("顶层对象", fields,
		"status", "files_changed", "acceptance", "verify_commands", "self_fix_rounds", "notes"); err != nil {
		return nil, err
	}

	res := &Result{}
	if res.Status, err = decodeString("status", fields["status"]); err != nil {
		return nil, err
	}
	switch res.Status {
	case StatusDone, StatusPartial, StatusBlocked:
	default:
		return nil, invalidf("status 只接受 done、partial、blocked，实际为 %q", res.Status)
	}

	if res.FilesChanged, err = decodeStringArray("files_changed", fields["files_changed"]); err != nil {
		return nil, err
	}
	if res.Acceptance, err = decodeAcceptance(fields["acceptance"]); err != nil {
		return nil, err
	}
	if res.VerifyCommands, err = decodeVerifyCommands(fields["verify_commands"]); err != nil {
		return nil, err
	}
	if res.SelfFixRounds, err = decodeInt("self_fix_rounds", fields["self_fix_rounds"]); err != nil {
		return nil, err
	}
	if res.Notes, err = decodeString("notes", fields["notes"]); err != nil {
		return nil, err
	}
	return res, nil
}

// lastJSONObject 返回文本中结束位置最靠后的完整 JSON 对象原文。
// 扫描识别字符串与转义，嵌套对象随外层对象一并返回；未闭合的对象不计入。
func lastJSONObject(text string) (string, bool) {
	var (
		stack    []int
		inString bool
		escaped  bool
		last     string
		found    bool
	)
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{':
			stack = append(stack, i)
		case '}':
			if len(stack) == 0 {
				continue
			}
			start := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			last = text[start : i+1]
			found = true
		}
	}
	return last, found
}

func decodeAcceptance(raw json.RawMessage) ([]Acceptance, error) {
	items, err := decodeArray("acceptance", raw)
	if err != nil {
		return nil, err
	}
	out := make([]Acceptance, 0, len(items))
	for i, item := range items {
		path := fmt.Sprintf("acceptance[%d]", i)
		fields, err := decodeObject(path, item)
		if err != nil {
			return nil, err
		}
		if err := rejectUnknown(path, fields, acceptanceFields); err != nil {
			return nil, err
		}
		if err := requireFields(path, fields, "criterion", "passed", "evidence"); err != nil {
			return nil, err
		}

		var a Acceptance
		if a.Criterion, err = decodeString(path+".criterion", fields["criterion"]); err != nil {
			return nil, err
		}
		if a.Passed, err = decodeBool(path+".passed", fields["passed"]); err != nil {
			return nil, err
		}
		if a.Evidence, err = decodeString(path+".evidence", fields["evidence"]); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func decodeVerifyCommands(raw json.RawMessage) ([]VerifyCommand, error) {
	items, err := decodeArray("verify_commands", raw)
	if err != nil {
		return nil, err
	}
	out := make([]VerifyCommand, 0, len(items))
	for i, item := range items {
		path := fmt.Sprintf("verify_commands[%d]", i)
		fields, err := decodeObject(path, item)
		if err != nil {
			return nil, err
		}
		if err := rejectUnknown(path, fields, verifyCommandFields); err != nil {
			return nil, err
		}
		if err := requireFields(path, fields, "cmd", "exit_code"); err != nil {
			return nil, err
		}

		var v VerifyCommand
		if v.Cmd, err = decodeString(path+".cmd", fields["cmd"]); err != nil {
			return nil, err
		}
		if v.ExitCode, err = decodeInt(path+".exit_code", fields["exit_code"]); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// decodeObject 把 raw 解码为字段映射；raw 不是 JSON 对象时返回错误。
func decodeObject(path string, raw json.RawMessage) (map[string]json.RawMessage, error) {
	if firstToken(raw) != '{' {
		return nil, invalidf("%s 必须是 JSON 对象", path)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, invalidf("%s 解析失败: %v", path, err)
	}
	if fields == nil {
		return nil, invalidf("%s 不能为 null", path)
	}
	return fields, nil
}

// decodeArray 把 raw 解码为元素切片；raw 不是 JSON 数组时返回错误。
func decodeArray(path string, raw json.RawMessage) ([]json.RawMessage, error) {
	if firstToken(raw) != '[' {
		return nil, invalidf("%s 必须是 JSON 数组", path)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, invalidf("%s 解析失败: %v", path, err)
	}
	return items, nil
}

func decodeStringArray(path string, raw json.RawMessage) ([]string, error) {
	items, err := decodeArray(path, raw)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for i, item := range items {
		s, err := decodeString(fmt.Sprintf("%s[%d]", path, i), item)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func decodeString(path string, raw json.RawMessage) (string, error) {
	if firstToken(raw) != '"' {
		return "", invalidf("%s 必须是字符串", path)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", invalidf("%s 解析失败: %v", path, err)
	}
	return s, nil
}

func decodeBool(path string, raw json.RawMessage) (bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if string(trimmed) != "true" && string(trimmed) != "false" {
		return false, invalidf("%s 必须是布尔值", path)
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err != nil {
		return false, invalidf("%s 解析失败: %v", path, err)
	}
	return b, nil
}

// decodeInt 解析整数；带小数或指数写法只要数值仍为整数即接受，避免模型输出 2.0 时被误判。
func decodeInt(path string, raw json.RawMessage) (int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return 0, invalidf("%s 解析失败: %v", path, err)
	}
	num, ok := v.(json.Number)
	if !ok {
		return 0, invalidf("%s 必须是整数", path)
	}
	if n, err := num.Int64(); err == nil {
		if n < math.MinInt || n > math.MaxInt {
			return 0, invalidf("%s 超出整数范围", path)
		}
		return int(n), nil
	}
	f, err := strconv.ParseFloat(num.String(), 64)
	if err != nil || f != math.Trunc(f) {
		return 0, invalidf("%s 必须是整数，实际为 %s", path, num.String())
	}
	return int(f), nil
}

// firstToken 返回 JSON 值的首个非空白字节，用于在解码前判定类型并拒绝 null。
func firstToken(raw json.RawMessage) byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0
	}
	return trimmed[0]
}

func rejectUnknown(path string, fields map[string]json.RawMessage, allowed map[string]struct{}) error {
	for name := range fields {
		if _, ok := allowed[name]; !ok {
			return invalidf("%s 含未知字段 %q", path, name)
		}
	}
	return nil
}

func requireFields(path string, fields map[string]json.RawMessage, names ...string) error {
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return invalidf("%s 缺少必填字段 %q", path, name)
		}
	}
	return nil
}

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidResult, fmt.Sprintf(format, args...))
}

// DescribeSchema 返回结果 schema 的文字说明，供系统提示与纠错提示复用。
// 其中标注的字数上限只是对模型写作篇幅的建议；校验时按「超长照收」规则不据此拦截。
func DescribeSchema() string {
	return fmt.Sprintf(`{
  "status": "done | partial | blocked",
  "files_changed": ["文件路径"],
  "acceptance": [{ "criterion": "≤%d 字", "passed": true, "evidence": "≤%d 字" }],
  "verify_commands": [{ "cmd": "≤%d 字", "exit_code": 0 }],
  "self_fix_rounds": 0,
  "notes": "≤%d 字"
}`, maxCriterionLength, maxEvidenceLength, maxCommandLength, maxNotesLength)
}
