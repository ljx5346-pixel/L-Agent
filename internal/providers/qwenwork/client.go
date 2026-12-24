// 本包内的字节读取与流式 HTTP 客户端辅助。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/openai-compat.ts
// 中「长连接不设总超时」的客户端构造取舍。
package qwenwork

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// bytesReader 把字节切片包装成 io.Reader（避免各处重复 import bytes）。
func bytesReader(body []byte) io.Reader {
	return bytes.NewReader(body)
}

// newStreamingHTTPClient 创建适用于长连接 SSE 的 HTTP 客户端。
//
// 不设全局 Client.Timeout：长输出被总超时强行截断会表现为「回答写到一半停住」；
// 生命周期一律由请求 Context 控制，这里的超时只覆盖建连与响应头阶段。
func newStreamingHTTPClient() *http.Client {
	return &http.Client{
		Transport: core.NewAccountProxyTransport(&http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
			IdleConnTimeout:       90 * time.Second,
		}),
	}
}
