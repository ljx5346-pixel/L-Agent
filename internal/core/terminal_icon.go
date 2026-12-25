package core

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// TerminalIconData 只读取公开图标。网页和跳转沿用管理会话的公网校验，图片由客户端解码后再保存。
func TerminalIconData(ctx context.Context, address string) string {
	// 图标是可选项，不让不可达的站点拖住启动参数草稿。
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	base, err := url.Parse(address)
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil {
		return ""
	}
	data, final, kind, err := readExecutorURL(ctx, address)
	var links []string
	if err == nil {
		base = final
		if icon := terminalImage(data, kind); icon != "" {
			return icon
		}
		if kind == "text/html" {
			links = pageIconLinks(data, base)
		}
	}
	links = append(links, base.ResolveReference(&url.URL{Path: "/favicon.ico"}).String())
	seen := map[string]bool{address: true}
	for _, link := range links {
		if seen[link] || ctx.Err() != nil {
			continue
		}
		seen[link] = true
		data, _, kind, err = readExecutorURL(ctx, link)
		if err == nil {
			if icon := terminalImage(data, kind); icon != "" {
				return icon
			}
		}
	}
	return ""
}

func terminalImage(data []byte, kind string) string {
	// 限制传给 WebView 的原图大小，持久化只使用缩小后的 PNG。
	if len(data) == 0 || len(data) > 512<<10 {
		return ""
	}
	mime := http.DetectContentType(data)
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "image/x-icon", "image/gif":
	default:
		if kind != "image/svg+xml" || !bytes.Contains(data, []byte("<svg")) {
			return ""
		}
		mime = kind
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

func pageIconLinks(data []byte, base *url.URL) []string {
	var links []string
	z := html.NewTokenizer(bytes.NewReader(data))
	// 官网往往按设备列出几十种尺寸，只尝试前几个候选。
	for len(links) < 4 {
		switch z.Next() {
		case html.ErrorToken:
			return links
		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			if token.Data == "body" {
				return links
			}
			if token.Data != "link" {
				continue
			}
			var rel, href string
			for _, attr := range token.Attr {
				switch attr.Key {
				case "rel":
					rel = strings.ToLower(attr.Val)
				case "href":
					href = attr.Val
				}
			}
			if href == "" || (rel != "icon" && rel != "shortcut icon" && rel != "apple-touch-icon") {
				continue
			}
			if u, err := base.Parse(href); err == nil && u.Scheme == "https" && u.User == nil {
				links = append(links, u.String())
			}
		}
	}
	return links
}
