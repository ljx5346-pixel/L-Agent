// JSON / 字符串 / 信封解析的公共小工具。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
//
// 这些函数都刻意做成「宽容读入、形状不符就返回零值」：上游在不同网关下发的键名与
// 类型并不稳定（同一字段可能是字符串也可能是数字），解析层硬失败会把「字段改名」
// 放大成「整个渠道不可用」。
package raccoon

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// envelope 是业务 API 的统一响应信封（`code` 是**数字**，0 为成功）。
//
// ⚠️ 与 IAM 信封（`code` 是**字符串** `OK`，且多 `request_id`）**不是同一类型**，
// 两者必须分开解析：合在一起写会让任何一方静默失效。
type envelope struct {
	Code    int
	Message string
	Details string
	Data    map[string]json.RawMessage
	Raw     json.RawMessage
}

// iamEnvelope 是 IAM 服务的响应信封（`code` 是字符串）。
type iamEnvelope struct {
	Code      string
	Message   string
	RequestID string
	Data      map[string]json.RawMessage
}

// parseEnvelope 解析业务信封；形状不符时用 HTTP 状态码兜底成可读错误码。
//
// 非 JSON 响应（网关回 HTML 错误页）会让 `code` 落到状态码上，这样调用方至少能
// 报出「HTTP 502」而不是一句没有信息量的「解析失败」。
func parseEnvelope(raw json.RawMessage, status int) envelope {
	out := envelope{Raw: raw}
	record := asObject(raw)
	if record == nil {
		out.Code = status
		if status < 400 {
			out.Code = -1
		}
		return out
	}
	out.Code = int(readInt(record, "code"))
	if rawCode := readString(record, "code"); rawCode != "" && readInt(record, "code") == 0 {
		// 业务 API 的 code 也可能是字符串数字（少数网关形态），两者都认。
		if parsed := parseInt(rawCode); parsed != 0 {
			out.Code = parsed
		}
	}
	out.Message = firstNonEmpty(readString(record, "message"), readString(record, "details"))
	out.Details = readString(record, "details")
	out.Data = asObject(readRaw(record, "data"))
	return out
}

// ok 判断业务信封是否成功（`code == 0` 且带 data 或本来就是空 data 的成功响应）。
func (e envelope) ok() bool {
	return e.Code == 0
}

// errorText 返回信封的可读错误文本（服务端文案优先，回退错误码）。
func (e envelope) errorText(fallback string) string {
	text := firstNonEmpty(e.Message, e.Details)
	if text != "" {
		return text
	}
	if e.Code != 0 {
		return fallback + "（code=" + itoa(e.Code) + "）"
	}
	return fallback
}

// parseIAMEnvelope 解析 IAM 信封。
//
// 网关直接回 HTML / 空体时 `code` 为空 —— 用状态码兜底成 `HTTP_<status>`，否则
// 错误文案会变成「申请扫码二维码失败（）」这种没法排查的样子。
func parseIAMEnvelope(raw json.RawMessage, status int) iamEnvelope {
	record := asObject(raw)
	if record == nil {
		if status >= 400 {
			return iamEnvelope{Code: "HTTP_" + itoa(status)}
		}
		return iamEnvelope{}
	}
	code := readString(record, "code")
	if code == "" && status >= 400 {
		code = "HTTP_" + itoa(status)
	}
	return iamEnvelope{
		Code:      code,
		Message:   readString(record, "message"),
		RequestID: readString(record, "request_id"),
		Data:      asObject(readRaw(record, "data")),
	}
}

// asObject 把原始 JSON 解成「键 → 原始值」的表；不是对象时返回 nil。
func asObject(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil
	}
	return out
}

// readRaw 取字段原始字节；缺失返回 nil。
func readRaw(source map[string]json.RawMessage, key string) json.RawMessage {
	if source == nil {
		return nil
	}
	return source[key]
}

// readString 读字符串字段（兼容后端把数字/布尔返回成非字符串的形态）。
func readString(source map[string]json.RawMessage, key string) string {
	if source == nil {
		return ""
	}
	raw, ok := source[key]
	if !ok || len(raw) == 0 {
		return ""
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		return asString
	}
	var asNumber json.Number
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		return asNumber.String()
	}
	var asBool bool
	if err := json.Unmarshal(raw, &asBool); err == nil {
		if asBool {
			return "true"
		}
		return "false"
	}
	return ""
}

// readInt 读整数字段（兼容字符串形态的数字）；读不出返回 0。
func readInt(source map[string]json.RawMessage, key string) int64 {
	if source == nil {
		return 0
	}
	raw, ok := source[key]
	if !ok || len(raw) == 0 {
		return 0
	}
	var asNumber json.Number
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		if value, convErr := asNumber.Int64(); convErr == nil {
			return value
		}
		if value, convErr := asNumber.Float64(); convErr == nil {
			return int64(value)
		}
	}
	if parsed := parseInt(readString(source, key)); parsed != 0 {
		return int64(parsed)
	}
	return 0
}

// readFloat 读浮点字段（兼容字符串形态）；读不出返回 0。
func readFloat(source map[string]json.RawMessage, key string) float64 {
	if source == nil {
		return 0
	}
	raw, ok := source[key]
	if !ok || len(raw) == 0 {
		return 0
	}
	var asFloat float64
	if err := json.Unmarshal(raw, &asFloat); err == nil {
		return asFloat
	}
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		if parsed, convErr := parseFloat(asString); convErr == nil {
			return parsed
		}
	}
	return 0
}

// readBool 读布尔字段；**字段缺失返回 nil**（「上游没说」与「上游说 false」是两回事）。
func readBool(source map[string]json.RawMessage, key string) *bool {
	if source == nil {
		return nil
	}
	raw, ok := source[key]
	if !ok || len(raw) == 0 {
		return nil
	}
	var asBool bool
	if err := json.Unmarshal(raw, &asBool); err == nil {
		return &asBool
	}
	switch strings.ToLower(strings.TrimSpace(readString(source, key))) {
	case "true", "1":
		value := true
		return &value
	case "false", "0":
		value := false
		return &value
	}
	return nil
}

// readArray 取数组字段；缺失或不是数组时返回 nil 与 false。
func readArray(source map[string]json.RawMessage, key string) ([]json.RawMessage, bool) {
	raw := readRaw(source, key)
	if len(raw) == 0 {
		return nil, false
	}
	var out []json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	return out, true
}

// firstNonEmpty 返回第一个非空串。
//
// 注意不能写成链式短路：`readString` 取不到时返回**空串**而不是 nil，空串会把
// 后续来源短路掉。这里逐个显式判空。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// base64URLDecode 解码 base64url（容忍缺省 padding）。
func base64URLDecode(value string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(value, "="))
}
