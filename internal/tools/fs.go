package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// readDefaultLimit 是 read 工具未指定 limit 时返回的默认行数。
const readDefaultLimit = 200

// binarySniffBytes 是判定二进制文件时读取的头部字节数。
const binarySniffBytes = 8000

type readTool struct{ ts *toolset }

func (t *readTool) Name() string { return ToolRead }

func (t *readTool) Description() string {
	return "读取文本文件内容，按行带行号输出；支持 offset（1-based 起始行）与 limit（默认 200 行）。二进制文件会被拒绝。"
}

func (t *readTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": { "type": "string", "description": "文件路径，相对路径相对工作目录" },
    "encoding": ` + textEncodingSchema + `,
    "offset": { "type": "integer", "description": "起始行号，1-based，默认 1" },
    "limit": { "type": "integer", "description": "最多返回的行数，默认 200" }
  },
  "required": ["path"]
}`)
}

func (t *readTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Path     string `json:"path"`
		Encoding string `json:"encoding"`
		Offset   int    `json:"offset"`
		Limit    int    `json:"limit"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("path", args.Path); err != nil {
		return "", err
	}
	if args.Offset <= 0 {
		args.Offset = 1
	}
	if args.Limit <= 0 {
		args.Limit = readDefaultLimit
	}

	path := t.ts.resolve(args.Path)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	reader, err := textReader(f, args.Encoding)
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return "", err
	}
	content, err := reader.decode(data)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}

	lines := splitLines(content)
	start := args.Offset - 1
	if start >= len(lines) {
		return fmt.Sprintf("%s 共 %d 行，起始行 %d 超出范围。", path, len(lines), args.Offset), nil
	}
	end := start + args.Limit
	if end > len(lines) {
		end = len(lines)
	}

	var b strings.Builder
	for i := start; i < end; i++ {
		fmt.Fprintf(&b, "%d\t%s\n", i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "\n... 已显示第 %d-%d 行，共 %d 行；继续读取请使用 offset=%d ...\n",
			start+1, end, len(lines), end+1)
	}
	return b.String(), nil
}

type writeTool struct{ ts *toolset }

func (t *writeTool) Name() string { return ToolWrite }

func (t *writeTool) Description() string {
	return "把 content 写入指定文件，自动创建父目录；先写同目录临时文件再原子替换，中断时不会留下半截文件。"
}

func (t *writeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": { "type": "string", "description": "文件路径，相对路径相对工作目录" },
    "content": { "type": "string", "description": "写入文件的完整内容" }
  },
  "required": ["path", "content"]
}`)
}

func (t *writeTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("path", args.Path); err != nil {
		return "", err
	}

	path := t.ts.resolve(args.Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("创建父目录失败: %w", err)
	}
	if err := writeFileAtomic(path, []byte(args.Content)); err != nil {
		return "", err
	}
	return fmt.Sprintf("已写入 %s（%d 字节）", path, len(args.Content)), nil
}

type editTool struct{ ts *toolset }

func (t *editTool) Name() string { return ToolEdit }

func (t *editTool) Description() string {
	return "在文件中把 old_string 精确替换为 new_string；未命中或非唯一（未开启 replace_all）时报错。"
}

func (t *editTool) Parameters() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": { "type": "string", "description": "文件路径，相对路径相对工作目录" },
    "old_string": { "type": "string", "description": "待替换的原文，必须与文件内容逐字符一致" },
    "new_string": { "type": "string", "description": "替换后的新文本" },
    "replace_all": { "type": "boolean", "description": "为 true 时替换全部命中，否则要求唯一命中" }
  },
  "required": ["path", "old_string", "new_string"]
}`)
}

func (t *editTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var args struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decodeArgs(raw, &args); err != nil {
		return "", err
	}
	if err := requireText("path", args.Path); err != nil {
		return "", err
	}
	if args.OldString == "" {
		return "", fmt.Errorf("参数 old_string 不能为空")
	}
	if args.OldString == args.NewString {
		return "", fmt.Errorf("old_string 与 new_string 相同，无需替换")
	}

	path := t.ts.resolve(args.Path)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if isBinary(data) {
		return "", fmt.Errorf("拒绝编辑二进制文件: %s", path)
	}

	content := string(data)
	count := strings.Count(content, args.OldString)
	if count == 0 {
		return "", fmt.Errorf("未找到 old_string，请确认文件内容与缩进逐字符一致: %s", path)
	}
	if count > 1 && !args.ReplaceAll {
		return "", fmt.Errorf("old_string 在文件中出现 %d 次，未开启 replace_all 时要求唯一命中: %s", count, path)
	}

	updated := strings.ReplaceAll(content, args.OldString, args.NewString)
	if err := writeFileAtomic(path, []byte(updated)); err != nil {
		return "", err
	}
	return fmt.Sprintf("已编辑 %s，替换 %d 处", path, count), nil
}

// writeFileAtomic 先写同目录临时文件再改名覆盖，避免进程中断留下半截文件。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("写临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("替换文件 %s 失败: %w", path, err)
	}
	return nil
}

// isBinary 依据头部字节判定二进制内容：含 NUL 字节或非合法 UTF-8 即视为二进制。
func isBinary(data []byte) bool {
	head := data
	if len(head) > binarySniffBytes {
		head = head[:binarySniffBytes]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return true
	}
	// 头部被截断时可能切在多字节字符中间，故允许尾部不完整序列。
	return !utf8.Valid(head) && !isTruncatedValidUTF8(head)
}

func isTruncatedValidUTF8(head []byte) bool {
	for i := 1; i <= 3 && i < len(head); i++ {
		if utf8.Valid(head[:len(head)-i]) {
			return true
		}
	}
	return false
}

func splitLines(content string) []string {
	if content == "" {
		return nil
	}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(content, "\n")
	// 末尾换行会产生一个空行，去掉以免行号虚增。
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
