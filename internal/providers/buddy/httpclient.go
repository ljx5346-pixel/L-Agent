// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy-oauth.ts 的 request 包装。
package buddy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// 上游控制面请求的超时与轮询参数。
const (
	// stateRequestTimeout 是 auth/state 的超时。
	//
	// 实测国际版从国内网络访问 www.workbuddy.ai 稳定耗时 5.8~7.5 秒，5 秒超时会让该步骤
	// 必失败（用户看到「无法获取登录地址」）；放宽到 10 秒覆盖该区间并留余量。
	stateRequestTimeout = 10 * time.Second
	// requestTimeout 是其余控制面请求（token/account/refresh/config/额度）的超时。
	requestTimeout = 60 * time.Second
	// loginPollInterval 是登录态轮询间隔（对齐 IDE 的 1 秒）。
	loginPollInterval = time.Second
	// maxErrorBodyBytes 限制错误响应体读取上限，防止异常响应页占满内存。
	maxErrorBodyBytes = 64 * 1024
)

// httpResult 是一次控制面请求的原始响应：状态码、原始正文与解析后的对象（可能为 nil）。
type httpResult struct {
	Status int
	Body   []byte
	JSON   map[string]any
}

// newHTTPClient 创建适用于控制面请求的 HTTP 客户端。
//
// 不设 Client.Timeout（长输出流会被总超时强行截断），超时由每类请求各自的 ctx 控制。
func newHTTPClient() *http.Client {
	return &http.Client{Transport: core.NewAccountProxyTransport(nil)}
}

// requestJSON 发起一次控制面请求并尽力解析 JSON 响应体。
//
// 先取文本再解析而不是直接 json.Unmarshal 流：凭据失效时腾讯网关回的是 HTML 错误页，
// 直接解析只会得到一条对用户毫无意义的 syntax error。
func requestJSON(ctx context.Context, client *http.Client, method, rawURL string,
	headers map[string]string, body []byte, timeout time.Duration) (*httpResult, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes<<4))
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	result := &httpResult{Status: resp.StatusCode, Body: raw}
	if len(bytes.TrimSpace(raw)) > 0 {
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) == nil {
			result.JSON = parsed
		}
	}
	return result, nil
}

// requestStream 发起一次对话请求并把响应体交给调用方逐帧消费。
//
// 与 requestJSON 分开是必需的：对话是**流式**响应，先整体读完再解析会让首字节延迟等于
// 整个回答的生成时间（长回答可达数分钟），也会把上游的心跳保活完全浪费掉。
// 非 2xx 分支仍走小上限读入完整报文，因为错误体需要整体解析才能给出准确分类。
func requestStream(ctx context.Context, client *http.Client, method, rawURL string,
	headers map[string]string, body []byte) (int, io.ReadCloser, error) {
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("构造请求失败: %w", err)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}

	resp, err := client.Do(req)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, ctxErr
		}
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

// readErrorBody 读取非 2xx 响应体（有上限），用于错误分类与诊断摘要。
func readErrorBody(status int, body io.ReadCloser) *httpResult {
	defer func() { _ = body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(body, maxErrorBodyBytes))
	result := &httpResult{Status: status, Body: raw}
	if len(bytes.TrimSpace(raw)) > 0 {
		var parsed map[string]any
		if json.Unmarshal(raw, &parsed) == nil {
			result.JSON = parsed
		}
	}
	return result
}

// responseCode 读取响应体里的业务码；缺失或非数值返回 0。
//
// 上游有时把业务码下发成字符串（"41000" / "0"），故同时接受两种形态——只认数字会让
// 「已领取」「活动未开」等分支全部失效，落进可无限重试的失败档。
func (r *httpResult) responseCode() (int, bool) {
	if r == nil || r.JSON == nil {
		return 0, false
	}
	if value, ok := r.JSON["code"]; ok {
		switch typed := value.(type) {
		case float64:
			return int(typed), true
		case string:
			trimmed := strings.TrimSpace(typed)
			var out int
			if _, err := fmt.Sscanf(trimmed, "%d", &out); err == nil {
				return out, true
			}
		}
	}
	return 0, false
}

// responseData 返回响应体的 data 段对象。
func (r *httpResult) responseData() (map[string]any, bool) {
	if r == nil || r.JSON == nil {
		return nil, false
	}
	return asObject(r.JSON["data"])
}

// responseMessage 读取响应体的 message / msg 字段。
func (r *httpResult) responseMessage() string {
	if r == nil || r.JSON == nil {
		return ""
	}
	return firstNonEmpty(readString(r.JSON, "message"), readString(r.JSON, "msg"))
}

// bodyDigest 返回响应体的可读摘要，供错误文案与诊断使用。
func (r *httpResult) bodyDigest() string {
	if r == nil {
		return ""
	}
	text := strings.TrimSpace(string(r.Body))
	if text == "" {
		return fmt.Sprintf("HTTP %d（空响应体）", r.Status)
	}
	if len(text) > 512 {
		text = text[:512] + "..."
	}
	return fmt.Sprintf("HTTP %d %s", r.Status, text)
}

// isTransportError 判断错误是否为网络层故障（可退避重试），而非上游明确拒绝。
func isTransportError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) {
		return true
	}
	return core.IsRefreshTransportFailure(err)
}

// classifyHTTPFailure 把非 2xx 响应映射为渠道标准错误。
//
// 分类顺序固定：额度耗尽 → 凭据失效 → 账号锁定 → 限流 → 其余临时故障。
// 额度与凭据必须先于限流判定：两者都回 429，落到限流会让用户白等一个不存在的重置时刻。
func classifyHTTPFailure(p product, accountID, modelID string, result *httpResult) error {
	body := ""
	if result != nil {
		body = strings.ToLower(string(result.Body))
	}
	status := 0
	if result != nil {
		status = result.Status
	}

	if isQuotaExhaustedBody(body) {
		return core.NewQuotaExhaustedError(p.ID, accountID, modelID, 0, "", fmt.Errorf("%s", result.bodyDigest()))
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || isAuthExpiredBody(body) {
		return core.NewAuthExpiredError(p.ID, accountID, "", "", fmt.Errorf("%s", result.bodyDigest()))
	}
	if isAccountLockedBody(body) {
		return core.NewAccountLockedError(p.ID, accountID, "", fmt.Errorf("%s", result.bodyDigest()))
	}
	if status == http.StatusTooManyRequests || isRateLimitedBody(body) {
		return core.NewRateLimitError(p.ID, modelID, 0, explicitResetAtMs(result), "", fmt.Errorf("%s", result.bodyDigest()))
	}
	return core.NewTransientNetworkError(p.ID, status, false, "", fmt.Errorf("%s", result.bodyDigest()))
}

// 额度耗尽、凭据失效、账号锁定与限流的报文判据。
//
// 14018 是额度耗尽（响应体常被包成 {"error":{"data":{"code":14018}}}，故嵌套层也要认）；
// 6004 是频率限流；12153 是 refresh token 已被服务端作废。
const (
	codeQuotaExhausted = 14018
	codeRateLimited    = 6004
	codeRefreshInvalid = 12153
)

// quotaExhaustedPhrases 是额度耗尽的英文文案兜底（结构化码之外的第二条通道）。
var quotaExhaustedPhrases = []string{
	"credits exhausted",
	"insufficient balance",
	"insufficient credits",
	"quota exhausted",
}

// rateLimitPhrases 是限流的文案兜底。
var rateLimitPhrases = []string{
	"rate limit",
	"too many requests",
	"frequency limit",
	"使用量已超出频率限制",
}

// accountLockedPhrases 是账号被风控或永久锁定的文案判据。
var accountLockedPhrases = []string{
	"account has been banned",
	"账号已被封禁",
	"account is locked",
	"账号已锁定",
}

// authExpiredPhrases 是凭据失效的文案兜底。
var authExpiredPhrases = []string{
	"refresh token is invalid",
	"token is invalid",
	"unauthorized",
	"登录态已失效",
}

// isQuotaExhaustedBody 判断响应是否为额度耗尽。
//
// 结构化码与文案两条通道都要走：网关包装过的响应常把码埋进 error.data 层，
// 而纯文本错误页只有文案。只留一条腿会在上游改文案或改包装时静默失效。
func isQuotaExhaustedBody(body string) bool {
	if hasCode(body, codeQuotaExhausted) {
		return true
	}
	return containsAny(body, quotaExhaustedPhrases)
}

// isRateLimitedBody 判断响应是否为限流。
func isRateLimitedBody(body string) bool {
	if hasCode(body, codeRateLimited) {
		return true
	}
	return containsAny(body, rateLimitPhrases)
}

// isAccountLockedBody 判断响应是否为账号锁定。
func isAccountLockedBody(body string) bool {
	return containsAny(body, accountLockedPhrases)
}

// isAuthExpiredBody 判断响应是否为凭据失效。
func isAuthExpiredBody(body string) bool {
	if hasCode(body, codeRefreshInvalid) {
		return true
	}
	return containsAny(body, authExpiredPhrases)
}

// containsAny 判断文本是否包含任一短语（调用方保证已转小写）。
func containsAny(text string, phrases []string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, strings.ToLower(phrase)) {
			return true
		}
	}
	return false
}

// randomUUID 生成 32 位无横线的小写十六进制随机串。
//
// 三枚 X-Conversation-* 头要求非空（上游只校验存在与非空，不校验值语义），
// 32 位无横线形态与官方客户端的 message id 同型。
func randomUUID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf[:])
}
