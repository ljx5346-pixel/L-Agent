// Raccoon 请求头与 HTTP 传输辅助。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/raccoon.ts 的
// `raccoonHeaders`。
//
// `X-Client-Platform` 对桌面端端点（登录奖励）**必需**，取值必须是
// `desktop-windows` / `desktop-macos` / `desktop-linux`；猜错会被按「异常调用」拒绝。
package raccoon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// headers 构造业务端点请求头。
//
// desktop 为 true 时补 `X-Client-Platform` / `X-Client-Version`（桌面端端点必需）；
// 其余端点也一并带上：客户端总是发送这两个头，缺了会让同一套请求看起来不像客户端。
func headers(cred credential, desktop bool) map[string]string {
	out := map[string]string{
		"Accept":             "application/json",
		"Content-Type":       "application/json",
		"Authorization":      "Bearer " + cred.AccessToken,
		"X-Org-Code":         cred.OfficeIdentity,
		"X-Raccoon-Language": languageHeader,
	}
	if desktop {
		out["X-Client-Platform"] = clientPlatform
		out["X-Client-Version"] = clientVersion
		out["User-Agent"] = clientUserAgent
	} else {
		// 非桌面端端点也带平台/版本：参考实现同样总是下发，且远端会据此判客户端形态。
		out["X-Client-Platform"] = clientPlatform
		out["X-Client-Version"] = clientVersion
	}
	if cred.DeviceID != "" {
		out["X-Client-Device-ID"] = cred.DeviceID
	}
	return out
}

// doJSON 发起一次控制面请求并读回全部响应体。
//
// 非 2xx 也返回 body（调用方要从中提取业务码与文案），只在传输层失败时返回 error。
func (p *Provider) doJSON(
	ctx context.Context,
	method, rawURL string,
	body []byte,
	extra map[string]string,
) (int, []byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	var reader io.Reader
	if len(body) > 0 {
		reader = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(reqCtx, method, rawURL, reader)
	if err != nil {
		return 0, nil, core.NewTransientNetworkError(providerID, 0, false, "构造请求失败", err)
	}
	for key, value := range extra {
		req.Header.Set(key, value)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, core.NewTransientNetworkError(providerID, 0, true,
			"连接小浣熊服务失败，请检查网络或代理后重试", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return resp.StatusCode, nil, core.NewTransientNetworkError(providerID, resp.StatusCode, true,
			"读取响应失败", readErr)
	}
	return resp.StatusCode, raw, nil
}

// isSuccessStatus 判断 HTTP 状态码是否属于 2xx。
func isSuccessStatus(status int) bool {
	return status >= 200 && status < 300
}

// retryAfterOf 从响应头解析 `Retry-After`（秒或 HTTP 日期），解析不出返回 0。
func retryAfterOf(header http.Header) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if value == "" {
		return 0
	}
	if seconds := parseInt(value); seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		if wait := time.Until(at); wait > 0 {
			return wait
		}
	}
	return 0
}
