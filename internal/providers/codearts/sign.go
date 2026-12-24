// 华为云 SDK-HMAC-SHA256 请求签名。
//
// 翻译自 JetHub（MIT License, Copyright (c) 2026 Jet）的 src/sign.ts。
//
// 签名覆盖：method、uri（带尾斜杠）、query 原串、参与签名的头、正文 SHA-256。
// 两条实测约束（JetHub providers-codearts.md 记录）：
//   - `host` 由运行时按实际连接目标生成，手工设置会被网关忽略或拒绝，故只进签名不进请求头；
//   - `Agent-Type` / `X-Language` 一旦进入 canonical request 与 SignedHeaders，网关
//     即以 401 APIG.0301 验签失败，必须在签名之后追加。
package codearts

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// huaweiSigner 保存一次请求的签名输入。
type huaweiSigner struct {
	ak            string
	sk            string
	securityToken string
	now           func() time.Time
}

// sign 计算并返回需要写入请求的完整头集合（含 Authorization）。
// extraSignedHeaders 参与 canonical 计算与 SignedHeaders，调用方必须原样随请求发送。
func (s huaweiSigner) sign(method, rawURL string, body []byte, extraSignedHeaders map[string]string) (http.Header, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return nil, fmt.Errorf("解析签名地址失败: %w", err)
	}
	uri := u.Path
	if uri == "" {
		uri = "/"
	}
	if !strings.HasSuffix(uri, "/") {
		uri += "/"
	}
	query := u.RawQuery
	payloadHash := sha256Hex(body)

	headers := make(map[string]string, 8)
	headers["host"] = u.Host
	headers["x-sdk-date"] = s.now().UTC().Format("20060102T150405Z")
	headers["x-sdk-content-sha256"] = payloadHash
	headers["x-security-token"] = s.securityToken
	for k, v := range extraSignedHeaders {
		headers[strings.ToLower(k)] = v
	}
	if !strings.EqualFold(method, http.MethodGet) {
		headers["content-type"] = "application/json"
	}

	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)

	var headerBlock strings.Builder
	for i, name := range names {
		if i > 0 {
			headerBlock.WriteByte('\n')
		}
		headerBlock.WriteString(name)
		headerBlock.WriteByte(':')
		headerBlock.WriteString(headers[name])
	}

	canonicalRequest := strings.Join([]string{
		strings.ToUpper(method),
		uri,
		query,
		headerBlock.String(),
		"",
		strings.Join(names, ";"),
		payloadHash,
	}, "\n")

	stringToSign := "SDK-HMAC-SHA256\n" + headers["x-sdk-date"] + "\n" + sha256Hex([]byte(canonicalRequest))
	signature := hmacSHA256Hex([]byte(s.sk), []byte(stringToSign))

	out := make(http.Header, len(headers)+1)
	for k, v := range headers {
		out.Set(k, v)
	}
	out.Set("Authorization", fmt.Sprintf("SDK-HMAC-SHA256 Access=%s,SignedHeaders=%s,Signature=%s",
		s.ak, strings.Join(names, ";"), signature))
	return out, nil
}

// sha256Hex 返回正文的小写十六进制 SHA-256 摘要。
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hmacSHA256Hex 返回 HMAC-SHA256 的小写十六进制摘要。
func hmacSHA256Hex(key, data []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// applySignHeaders 把签名结果写入请求头，跳过 host（由运行时按实际连接目标生成）。
func applySignHeaders(req *http.Request, signed http.Header) {
	for k, values := range signed {
		if strings.EqualFold(k, "host") {
			continue
		}
		for _, v := range values {
			req.Header.Set(k, v)
		}
	}
}
