// JSON / URL / 字符串读取的公共小工具。
//
// 这些函数都刻意做成「宽容读入、形状不符就返回零值」：上游在不同网关下发的键名
// 与类型并不稳定（同一字段可能是字符串也可能是数字，PascalCase 与 camelCase 混用），
// 解析层硬失败会把「字段改名」放大成「整个渠道不可用」。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package trae

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// callbackQuery 是回调 URL 的查询参数集合（薄封装，便于测试替换）。
type callbackQuery map[string]string

// get 返回参数值，缺失时返回空串。
func (q callbackQuery) get(key string) string {
	return q[key]
}

// parseQuery 解析回调 URL 的查询参数。
//
// 允许传入相对形式（`/authorize?...`），补全成完整 URL 再解析。
func parseQuery(rawURL string) (callbackQuery, error) {
	candidate := strings.TrimSpace(rawURL)
	if candidate == "" {
		return nil, errors.New("回调 URL 为空")
	}
	if !strings.HasPrefix(candidate, "http://") && !strings.HasPrefix(candidate, "https://") {
		candidate = "http://127.0.0.1" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil {
		return nil, err
	}
	out := make(callbackQuery, len(parsed.Query()))
	for key, values := range parsed.Query() {
		if len(values) > 0 {
			out[key] = values[0]
		}
	}
	return out, nil
}

// urlUnescape 做一次 percent-decoding；非法编码时返回 error。
func urlUnescape(raw string) (string, error) {
	return url.QueryUnescape(raw)
}

// parseRawObject 把 JSON 字节解成「键 → 原始值」的表；非法输入返回空表。
func parseRawObject(raw json.RawMessage) map[string]json.RawMessage {
	if len(raw) == 0 {
		return map[string]json.RawMessage{}
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return map[string]json.RawMessage{}
	}
	return out
}

// asObject 把原始值解成嵌套对象；不是对象时返回 nil。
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

// readString 读字符串字段（兼容后端把数字返回成 number 的形态）。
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
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		var number json.Number = json.Number(strings.TrimSpace(asString))
		if value, convErr := number.Int64(); convErr == nil {
			return value
		}
	}
	return 0
}

// readBool 读布尔字段；**字段缺失返回 nil**（「上游没说」与「上游说 false」是
// 两回事，调用方据此决定是否过滤），只有明确的布尔语义才返回非 nil。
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
	var asString string
	if err := json.Unmarshal(raw, &asString); err == nil {
		switch strings.ToLower(strings.TrimSpace(asString)) {
		case "true", "1":
			value := true
			return &value
		case "false", "0":
			value := false
			return &value
		}
		return nil
	}
	var asNumber json.Number
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		if value, convErr := asNumber.Int64(); convErr == nil {
			switch value {
			case 1:
				boolean := true
				return &boolean
			case 0:
				boolean := false
				return &boolean
			}
		}
	}
	return nil
}

// readRaw 取字段的原始字节；缺失返回 nil。
func readRaw(source map[string]json.RawMessage, key string) json.RawMessage {
	if source == nil {
		return nil
	}
	return source[key]
}

// firstNonEmpty 返回第一个非空串。
//
// 注意不能写成 `a || b || c` 式的短路拼接：`readString` 取不到时返回**空串**而不是
// 零值指针，空串会短路掉后续来源。这里逐个显式判空。
func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// firstNonZero 返回第一个非零整数。
func firstNonZero(values ...int64) int64 {
	for _, value := range values {
		if value != 0 {
			return value
		}
	}
	return 0
}

// jwtExpiresAtMs 解码 JWT 的 `exp` 并换算成毫秒。
//
// **只解码、不验签**：这里只关心「什么时候该续期」，签名由服务端校验。
// 任何解析失败都返回 0（= 未知），让调用方降级成「无过期信息」而不是崩掉。
func jwtExpiresAtMs(token string) int64 {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) < 2 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return 0
	}
	switch exp := payload["exp"].(type) {
	case float64:
		if exp <= 0 {
			return 0
		}
		return int64(exp) * 1000
	case json.Number:
		value, convErr := exp.Int64()
		if convErr != nil || value <= 0 {
			return 0
		}
		return value * 1000
	}
	return 0
}

// latin1ToUTF8 把按 latin-1 误读的字节串还原成 UTF-8。
func latin1ToUTF8(raw string) string {
	runes := make([]rune, 0, len(raw))
	for _, char := range raw {
		if char > 0xFF {
			return ""
		}
		runes = append(runes, char)
	}
	return string(runes)
}

// isPrintable 判断字符串里是否只有可见字符（排除控制字符）。
func isPrintable(text string) bool {
	for _, char := range text {
		if char < 32 {
			return false
		}
	}
	return true
}

// containsCJK 判断字符串里是否含中日韩统一表意文字。
func containsCJK(text string) bool {
	for _, char := range text {
		if char >= 0x4E00 && char <= 0x9FFF {
			return true
		}
	}
	return false
}

// containsFold 判断 text 是否包含 sub（忽略 ASCII 大小写）。
func containsFold(text, sub string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(sub))
}

// truncateText 按字符截断字节串，供错误详情复用（不会切断中文）。
func truncateText(raw []byte, maxRunes int) string {
	return truncateRunes(strings.TrimSpace(string(raw)), maxRunes)
}
