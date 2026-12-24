package session

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// DefaultSpillBytes 是工具输出触发落盘的默认字节阈值（32 KiB）。
const DefaultSpillBytes = 32768

// SpillDir 返回默认的超长工具输出落盘目录（<MYAGENT_HOME>/spill）。
func SpillDir() string {
	return filepath.Join(paths.Home(), "spill")
}

// SpillResult 描述一次工具输出落盘检查的处理结果。
type SpillResult struct {
	Content       string
	SpilledPath   string
	Spilled       bool
	OriginalBytes int
}

// SpillOutput 在工具输出超过 spillBytes 阈值时，将全文写入默认落盘目录
// spill/<sessionID>-<seq>-<tool>.txt，并返回头尾截断片段与落盘绝对路径提示。
func SpillOutput(sessionID string, seq int64, toolName, content string, spillBytes int) (SpillResult, error) {
	return SpillOutputToDir(SpillDir(), sessionID, seq, toolName, content, spillBytes)
}

// SpillOutputToDir 在工具输出超过 spillBytes 阈值时，将全文写入指定目录下的
// <sessionID>-<seq>-<tool>.txt，并返回头尾截断片段与落盘绝对路径提示。
func SpillOutputToDir(dir, sessionID string, seq int64, toolName, content string, spillBytes int) (SpillResult, error) {
	if spillBytes <= 0 {
		spillBytes = DefaultSpillBytes
	}
	if len(content) <= spillBytes {
		return SpillResult{
			Content:       content,
			OriginalBytes: len(content),
		}, nil
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SpillResult{}, fmt.Errorf("session: 创建落盘目录 %s 失败: %w", dir, err)
	}

	fileName := fmt.Sprintf("%s-%d-%s.txt",
		sanitizeFilePart(sessionID, "session"),
		seq,
		sanitizeFilePart(toolName, "tool"),
	)
	targetPath := filepath.Join(dir, fileName)
	absPath, err := filepath.Abs(targetPath)
	if err != nil {
		absPath = targetPath
	}

	if err := os.WriteFile(absPath, []byte(content), 0o600); err != nil {
		return SpillResult{}, fmt.Errorf("session: 写入落盘文件 %s 失败: %w", absPath, err)
	}

	truncated := buildSpillPreview(content, absPath, spillBytes)
	return SpillResult{
		Content:       truncated,
		SpilledPath:   absPath,
		Spilled:       true,
		OriginalBytes: len(content),
	}, nil
}

// buildSpillPreview 生成包含头尾片段与落盘绝对路径提示的截断文本，同时保证不破坏 UTF-8 字符边界。
func buildSpillPreview(content, absPath string, limit int) string {
	const noticeTemplate = "\n\n... [输出过长已截断：原始共 %d 字节，已省略中间 %d 字节；完整输出已落盘至 %s，可使用 read 工具分段读取] ...\n\n"

	// 预估提示语占用的字节数，为头尾片段留出合理配额。
	sampleNotice := fmt.Sprintf(noticeTemplate, len(content), len(content), absPath)
	budget := limit - len(sampleNotice)
	if budget < 64 {
		// 阈值极小时仍返回完整路径提示，确保模型能够定位落盘文件。
		return fmt.Sprintf("[输出过长已截断：原始共 %d 字节；完整输出已落盘至 %s，可使用 read 工具分段读取]", len(content), absPath)
	}

	headLimit := budget / 2
	tailLimit := budget - headLimit

	head := takeHeadUTF8(content, headLimit)
	tail := takeTailUTF8(content, tailLimit)
	omitted := len(content) - len(head) - len(tail)
	if omitted < 0 {
		omitted = 0
	}

	notice := fmt.Sprintf(noticeTemplate, len(content), omitted, absPath)
	return head + notice + tail
}

func takeHeadUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func takeTailUTF8(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

func sanitizeFilePart(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	cleaned := strings.Trim(b.String(), "._")
	if cleaned == "" {
		return fallback
	}
	return cleaned
}
