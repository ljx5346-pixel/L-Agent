// 数值转换小工具（与 helpers.go 的 JSON 读取分层）。
//
// 单独一个文件是因为这些函数只做「文本 → 数值」，与 JSON 结构解析是两件事：
// 上游会把同一个数字在不同端点上返回成 number / "123" / "1.5" 三种形态。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package raccoon

import "strconv"

// parseInt 解析十进制整数；非法输入返回 0。
func parseInt(text string) int {
	value, err := strconv.Atoi(trimNumeric(text))
	if err != nil {
		return 0
	}
	return value
}

// parseFloat 解析十进制浮点数；非法输入返回错误。
func parseFloat(text string) (float64, error) {
	return strconv.ParseFloat(trimNumeric(text), 64)
}

// formatFloat 把浮点数格式化成最短可读形式（`0.75`、`1`）。
func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// trimNumeric 去掉数值文本两端空白与常见装饰（如全角空格）。
func trimNumeric(text string) string {
	start, end := 0, len(text)
	for start < end && isSpaceByte(text[start]) {
		start++
	}
	for end > start && isSpaceByte(text[end-1]) {
		end--
	}
	return text[start:end]
}

// isSpaceByte 判断字节是否为空白（含制表/换行/全角空格的首字节）。
func isSpaceByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == 0xE3
}
