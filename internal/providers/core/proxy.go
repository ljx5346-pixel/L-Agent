// 账号级出口代理、代理地址校验与脱敏。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/proxy-mask.ts。
package core

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// proxyPasswordPattern 保留 scheme、用户名、host 与端口，只把口令替换为 ***。
var proxyPasswordPattern = regexp.MustCompile(`^(\w+://[^:@/]+):[^@/]*@`)

// MaskProxyURL 返回脱敏后的代理地址；空串表示未配置。
func MaskProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return proxyPasswordPattern.ReplaceAllString(trimmed, "$1:***@")
}

// ValidateProxyURL 校验非空代理地址仅支持 http / https / socks5。
// 空串表示清除代理，视为合法。
func ValidateProxyURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return errors.New("代理地址格式不正确，仅支持 http、https 或 socks5")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "http", "https", "socks5":
		return nil
	default:
		return errors.New("代理地址仅支持 http、https 或 socks5")
	}
}

type accountProxyContextKey struct{}

// WithAccountProxy 把账号出口代理 URL 写入上下文，供本请求的 HTTP 传输层选用。
func WithAccountProxy(ctx context.Context, proxyURL string) context.Context {
	trimmed := strings.TrimSpace(proxyURL)
	if trimmed == "" {
		return ctx
	}
	return context.WithValue(ctx, accountProxyContextKey{}, trimmed)
}

// AccountProxyFromContext 读取上下文中的账号出口代理 URL。
func AccountProxyFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	value, _ := ctx.Value(accountProxyContextKey{}).(string)
	return strings.TrimSpace(value)
}

// accountProxyTransport 按请求上下文中的代理地址动态选用带代理的 Transport；
// 未配置时回退到 base（缺省构造时带 http.ProxyFromEnvironment）。
type accountProxyTransport struct {
	base    *http.Transport
	mu      sync.Mutex
	byProxy map[string]*http.Transport
}

// NewAccountProxyTransport 包装一份基础 Transport，使其支持按账号代理转发。
// base 为 nil 时使用 http.DefaultTransport 的克隆（ProxyFromEnvironment）。
func NewAccountProxyTransport(base *http.Transport) http.RoundTripper {
	if base == nil {
		if def, ok := http.DefaultTransport.(*http.Transport); ok {
			base = def.Clone()
		} else {
			base = &http.Transport{
				Proxy: http.ProxyFromEnvironment,
				DialContext: (&net.Dialer{
					Timeout:   30 * time.Second,
					KeepAlive: 30 * time.Second,
				}).DialContext,
				TLSHandshakeTimeout:   15 * time.Second,
				ResponseHeaderTimeout: 60 * time.Second,
				IdleConnTimeout:       90 * time.Second,
			}
		}
	}
	return &accountProxyTransport{
		base:    base,
		byProxy: make(map[string]*http.Transport),
	}
}

func (t *accountProxyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	proxyURL := AccountProxyFromContext(req.Context())
	if proxyURL == "" {
		return t.base.RoundTrip(req)
	}
	transport := t.transportFor(proxyURL)
	if transport == nil {
		return t.base.RoundTrip(req)
	}
	return transport.RoundTrip(req)
}

func (t *accountProxyTransport) transportFor(raw string) *http.Transport {
	if ValidateProxyURL(raw) != nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing, ok := t.byProxy[raw]; ok {
		return existing
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	clone := t.base.Clone()
	clone.Proxy = http.ProxyURL(parsed)
	t.byProxy[raw] = clone
	return clone
}
