package tools

import (
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// 部分原生命令直接向管道写入本机代码页字节，JSON 编码前必须解码，否则替换字符不可逆。
func decodeShellOutput(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	// GB18030 兼容常见 GBK 输出且能识别四字节字符，严格校验失败时保留 OEM 回退。
	if s, err := (encodedText{encoding: "gb18030"}).decode(data); err == nil {
		return s
	}
	buf := make([]uint16, len(data))
	// Windows 的 CP_OEMCP 为 1，中文简体系统通常对应 CP936。
	n, err := windows.MultiByteToWideChar(1, 0, &data[0], int32(len(data)), &buf[0], int32(len(buf)))
	if err != nil {
		return string(data)
	}
	return string(utf16.Decode(buf[:n]))
}
