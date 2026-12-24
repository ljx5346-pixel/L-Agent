// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy-adapter.ts 的 SSE 消费逻辑。
package buddy

import (
	"bufio"
	"errors"
	"io"
	"strings"
)

// sseFrame 是一条完整的 SSE 事件（多行 data 已按规范用换行拼接）。
type sseFrame struct {
	// Event 是 event 字段取值；上游对话流不使用该字段。
	Event string
	// Data 是 data 字段的拼接结果。
	Data string
}

// sseReader 按 SSE 规范逐帧读取响应体。
//
// 只有遇到空行才产出一帧：上游的单个事件可能被拆成多行 data，逐行返回会把一条 JSON
// 切成几段、逐段解析失败（表现为内容凭空丢失）。
type sseReader struct {
	scanner *bufio.Scanner
	done    bool
}

// newSSEReader 创建 SSE 读取器；单行上限 16 MiB，覆盖超长工具参数块。
func newSSEReader(r io.Reader) *sseReader {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), maxSSELineBytes)
	return &sseReader{scanner: scanner}
}

// Next 读取下一条完整事件；流结束时返回 io.EOF。
func (r *sseReader) Next() (sseFrame, error) {
	if r.done {
		return sseFrame{}, io.EOF
	}

	var (
		event     string
		dataLines []string
		hasField  bool
	)
	for r.scanner.Scan() {
		line := strings.TrimSuffix(r.scanner.Text(), "\r")
		if line == "" {
			if hasField || len(dataLines) > 0 {
				return sseFrame{Event: event, Data: strings.Join(dataLines, "\n")}, nil
			}
			continue
		}
		// 以冒号开头的行是注释（上游常用来发心跳保活）。
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if !found {
			field, value = line, ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}
		hasField = true
		switch field {
		case "event":
			event = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}

	r.done = true
	if err := r.scanner.Err(); err != nil && !errors.Is(err, io.EOF) {
		return sseFrame{}, err
	}
	if hasField || len(dataLines) > 0 {
		return sseFrame{Event: event, Data: strings.Join(dataLines, "\n")}, nil
	}
	return sseFrame{}, io.EOF
}
