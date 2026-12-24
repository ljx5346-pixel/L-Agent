package llm

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	// maxSSELineBytes 限制单行 SSE 数据长度（16 MiB），避免超长参数块导致扫描失败或内存溢出。
	maxSSELineBytes = 16 << 20
	// maxErrorBodyBytes 限制非 2xx 响应体读取上限，防止异常响应页占用过多内存。
	maxErrorBodyBytes = 32 * 1024
	// maxErrorSummaryRunes 限制结构化错误摘要字符数。
	maxErrorSummaryRunes = 256
)

// newStreamingHTTPClient 创建适用于长连接 SSE 流式响应的 HTTP 客户端。
// 不设置全局 Client.Timeout，避免长输出过程被总超时强行截断；生命周期由请求 Context 控制。
func newStreamingHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{Transport: transport}
}

// resolveAPIKey 优先返回直接配置的 api_key，否则从 api_key_file（支持 ~ 展开）读取并去空白。
func resolveAPIKey(apiKey, apiKeyFile string) (string, error) {
	if k := strings.TrimSpace(apiKey); k != "" {
		return k, nil
	}
	file := strings.TrimSpace(apiKeyFile)
	if file == "" {
		return "", nil
	}
	path := expandUserHome(file)
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("llm: 读取 api_key_file %s: %w", path, err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// expandUserHome 展开路径开头的 ~ 为当前用户主目录。
func expandUserHome(p string) string {
	if p == "~" {
		return userHomeDir()
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(userHomeDir(), p[2:])
	}
	return p
}

func userHomeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return os.Getenv("USERPROFILE")
}

// readAPIError 从非 2xx HTTP 响应中提取状态码与可读摘要，构造结构化 APIError。
func readAPIError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	body := string(raw)
	summary := extractErrorSummary(raw)
	if summary == "" {
		summary = strings.TrimSpace(resp.Status)
	}
	return &APIError{
		StatusCode: resp.StatusCode,
		Summary:    summary,
		Body:       body,
	}
}

func extractErrorSummary(raw []byte) string {
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if len(envelope.Error) > 0 {
			var obj struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(envelope.Error, &obj) == nil && strings.TrimSpace(obj.Message) != "" {
				return truncateRunes(collapseSpace(obj.Message), maxErrorSummaryRunes)
			}
			var str string
			if json.Unmarshal(envelope.Error, &str) == nil && strings.TrimSpace(str) != "" {
				return truncateRunes(collapseSpace(str), maxErrorSummaryRunes)
			}
		}
		if strings.TrimSpace(envelope.Message) != "" {
			return truncateRunes(collapseSpace(envelope.Message), maxErrorSummaryRunes)
		}
	}
	return truncateRunes(collapseSpace(string(raw)), maxErrorSummaryRunes)
}

func collapseSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}

type sseEvent struct {
	Name string
	Data string
}

type sseReader struct {
	scanner *bufio.Scanner
	done    bool
}

func newSSEReader(r io.Reader) *sseReader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxSSELineBytes)
	return &sseReader{scanner: sc}
}

// Next 读取下一条完整的 SSE 事件，流结束时返回 io.EOF。
func (r *sseReader) Next() (sseEvent, error) {
	if r.done {
		return sseEvent{}, io.EOF
	}

	var eventName string
	var dataLines []string
	hasField := false

	for r.scanner.Scan() {
		line := strings.TrimSuffix(r.scanner.Text(), "\r")
		if line == "" {
			if hasField || len(dataLines) > 0 {
				return sseEvent{
					Name: eventName,
					Data: strings.Join(dataLines, "\n"),
				}, nil
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}

		field, value, found := strings.Cut(line, ":")
		if !found {
			field = line
			value = ""
		} else {
			value = strings.TrimPrefix(value, " ")
		}

		hasField = true
		switch field {
		case "event":
			eventName = value
		case "data":
			dataLines = append(dataLines, value)
		}
	}

	r.done = true
	if err := r.scanner.Err(); err != nil {
		if errors.Is(err, io.EOF) {
			if hasField || len(dataLines) > 0 {
				return sseEvent{
					Name: eventName,
					Data: strings.Join(dataLines, "\n"),
				}, nil
			}
			return sseEvent{}, io.EOF
		}
		return sseEvent{}, err
	}

	if hasField || len(dataLines) > 0 {
		return sseEvent{
			Name: eventName,
			Data: strings.Join(dataLines, "\n"),
		}, nil
	}
	return sseEvent{}, io.EOF
}
