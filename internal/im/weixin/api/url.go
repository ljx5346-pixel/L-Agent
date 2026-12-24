// 微信 iLink 服务地址、扫码地址与 CDN 下载/上传地址校验。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs。
package api

import (
	"net/url"
	"strings"
)

// IsWeixinHost 判断主机名是否属于受信任的微信域名（weixin.qq.com 或 wechat.com 及其子域）。
func IsWeixinHost(hostname string) bool {
	normalized := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(hostname)), ".")
	return normalized == "weixin.qq.com" ||
		strings.HasSuffix(normalized, ".weixin.qq.com") ||
		normalized == "wechat.com" ||
		strings.HasSuffix(normalized, ".wechat.com")
}

// NormalizeWeixinApiBaseURL 规范化并校验微信 iLink API 根地址。
func NormalizeWeixinApiBaseURL(value string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", &WeixinApiError{
			Code:    "invalid-base-url",
			Message: "微信服务返回了无效的连接地址。",
			Cause:   err,
		}
	}
	port := u.Port()
	if strings.ToLower(u.Scheme) != "https" || !IsWeixinHost(u.Hostname()) || (port != "" && port != "443") {
		return "", &WeixinApiError{
			Code:    "untrusted-base-url",
			Message: "微信服务返回了不受信任的连接地址。",
		}
	}
	u.Scheme = "https"
	u.Host = strings.ToLower(u.Hostname())
	u.User = nil
	u.RawQuery = ""
	u.ForceQuery = false
	u.Fragment = ""
	u.RawFragment = ""
	if u.Path == "" {
		u.Path = "/"
	} else if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	return u.String(), nil
}

// NormalizeWeixinQRURL 规范化并校验微信扫码链接。
func NormalizeWeixinQRURL(value string) (string, error) {
	text := nonEmptyString(value)
	if text == "" {
		return "", &WeixinApiError{
			Code:    "invalid-qr",
			Message: "微信服务没有返回扫码地址。",
		}
	}
	u, err := url.Parse(text)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", &WeixinApiError{
			Code:    "invalid-qr",
			Message: "微信服务返回了无效的扫码地址。",
			Cause:   err,
		}
	}
	if strings.ToLower(u.Scheme) != "https" || !IsWeixinHost(u.Hostname()) {
		return "", &WeixinApiError{
			Code:    "untrusted-qr",
			Message: "微信服务返回了不受信任的扫码地址。",
		}
	}
	return u.String(), nil
}

// WeixinImageDownloadURL 根据 iLink 媒体引用构造受信任的 CDN 下载地址。
func WeixinImageDownloadURL(media *MediaRef) (string, error) {
	if media != nil {
		if query := nonEmptyString(media.EncryptQueryParam); query != "" {
			return WeixinCDNBaseURL + "/download?encrypted_query_param=" + encodeURIComponent(query), nil
		}
	}

	var fullURL string
	if media != nil {
		fullURL = nonEmptyString(media.FullURL)
	}
	if fullURL == "" {
		return "", &WeixinApiError{
			Code:    "missing-image-url",
			Message: "微信图片没有可用的下载地址。",
		}
	}
	u, err := url.Parse(fullURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", &WeixinApiError{
			Code:    "invalid-image-url",
			Message: "微信图片的下载地址无效。",
			Cause:   err,
		}
	}
	port := u.Port()
	if strings.ToLower(u.Scheme) != "https" ||
		strings.ToLower(u.Hostname()) != weixinCDNHost ||
		(port != "" && port != "443") ||
		!strings.HasPrefix(u.Path, "/c2c/") {
		return "", &WeixinApiError{
			Code:    "untrusted-image-url",
			Message: "微信图片的下载地址不受信任。",
		}
	}
	u.Scheme = "https"
	u.Host = weixinCDNHost
	u.User = nil
	u.Fragment = ""
	u.RawFragment = ""
	return u.String(), nil
}

func trustedWeixinCDNUploadURL(value string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, &WeixinApiError{
			Code:    "invalid-upload-url",
			Message: "微信服务返回了无效的文件上传地址。",
			Cause:   err,
		}
	}
	port := u.Port()
	if strings.ToLower(u.Scheme) != "https" ||
		strings.ToLower(u.Hostname()) != weixinCDNHost ||
		(port != "" && port != "443") ||
		u.Path != "/c2c/upload" ||
		u.User != nil {
		return nil, &WeixinApiError{
			Code:    "untrusted-upload-url",
			Message: "微信服务返回了不受信任的文件上传地址。",
		}
	}
	u.Scheme = "https"
	u.Host = weixinCDNHost
	u.Fragment = ""
	u.RawFragment = ""
	return u, nil
}

func weixinCDNUploadURL(uploadFullURL, uploadParam, fileKey string) (*url.URL, error) {
	if fullURL := nonEmptyString(uploadFullURL); fullURL != "" {
		return trustedWeixinCDNUploadURL(fullURL)
	}
	param := nonEmptyString(uploadParam)
	if param == "" {
		return nil, &WeixinApiError{
			Code:    "missing-upload-url",
			Message: "微信服务没有返回文件上传地址。",
		}
	}
	u, err := url.Parse(WeixinCDNBaseURL + "/upload")
	if err != nil {
		return nil, &WeixinApiError{
			Code:    "invalid-upload-url",
			Message: "微信服务返回了无效的文件上传地址。",
			Cause:   err,
		}
	}
	q := u.Query()
	q.Set("encrypted_query_param", param)
	q.Set("filekey", fileKey)
	u.RawQuery = q.Encode()
	return trustedWeixinCDNUploadURL(u.String())
}

// encodeURIComponent 等价于 ECMAScript encodeURIComponent（UTF-8 编码，空格转为 %20）。
func encodeURIComponent(s string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '!' ||
			c == '~' || c == '*' || c == '\'' || c == '(' || c == ')' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&0x0f])
		}
	}
	return b.String()
}
