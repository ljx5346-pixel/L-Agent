// 微信 iLink 协议客户端错误定义与归类。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/weixin-api.mjs 与 src/channels/shared/image-prompt.mjs。
package api

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	safeProviderCodePattern = regexp.MustCompile(`^-?[A-Za-z0-9_.:-]{1,160}$`)
	permissionCodePattern   = regexp.MustCompile(`(?i)(?:permission|forbidden|unauthor|access.?denied)`)
	tooLargeCodePattern     = regexp.MustCompile(`(?i)(?:too.?large|size.?limit)`)
	rateLimitCodePattern    = regexp.MustCompile(`(?i)(?:rate.?limit|too.?many)`)
)

// WeixinApiError 表示微信 iLink 协议调用或响应校验失败。
type WeixinApiError struct {
	Code         string
	Message      string
	Status       int
	ProviderCode string
	Duration     time.Duration
	Timeout      time.Duration
	Cause        error
}

func (e *WeixinApiError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "weixin api error"
}

func (e *WeixinApiError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ArtifactError 表示微信结果文件或图片投递阶段的分类错误。
type ArtifactError struct {
	Code         string
	Message      string
	Status       int
	ProviderCode string
	Cause        error
}

func (e *ArtifactError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "weixin artifact error"
}

func (e *ArtifactError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ImagePromptError 表示入站图片下载、体积或格式校验错误，携带面向用户的安全提示。
type ImagePromptError struct {
	Code        string
	Message     string
	UserMessage string
	Cause       error
}

func (e *ImagePromptError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "image prompt error"
}

func (e *ImagePromptError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ImageDownloadLimitMessage 返回与原版一致的图片体积超限提示文案。
func ImageDownloadLimitMessage(maxBytes int64) string {
	maxMB := math.Round(float64(maxBytes)/(1024*1024)*100) / 100
	return fmt.Sprintf("图片超过原图接收上限 %s MB，请压缩后重试，或在通用设置的附件中调整上限。", strconv.FormatFloat(maxMB, 'f', -1, 64))
}

// ErrorCode 从错误链中提取首个可识别的协议、附件或图片错误码。
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *WeixinApiError
	if errors.As(err, &apiErr) && apiErr.Code != "" {
		return apiErr.Code
	}
	var artErr *ArtifactError
	if errors.As(err, &artErr) && artErr.Code != "" {
		return artErr.Code
	}
	var imgErr *ImagePromptError
	if errors.As(err, &imgErr) && imgErr.Code != "" {
		return imgErr.Code
	}
	return ""
}

// ErrorStatus 从错误链中提取 HTTP 状态码（无则返回 0）。
func ErrorStatus(err error) int {
	if err == nil {
		return 0
	}
	var artErr *ArtifactError
	if errors.As(err, &artErr) && artErr.Status > 0 {
		return artErr.Status
	}
	var apiErr *WeixinApiError
	if errors.As(err, &apiErr) && apiErr.Status > 0 {
		return apiErr.Status
	}
	return 0
}

// ErrorProviderCode 从错误链中提取上游业务错误码。
func ErrorProviderCode(err error) string {
	if err == nil {
		return ""
	}
	var artErr *ArtifactError
	if errors.As(err, &artErr) && artErr.ProviderCode != "" {
		return artErr.ProviderCode
	}
	var apiErr *WeixinApiError
	if errors.As(err, &apiErr) && apiErr.ProviderCode != "" {
		return apiErr.ProviderCode
	}
	return ""
}

func safeProviderCode(raw string) string {
	code := strings.TrimSpace(raw)
	if code != "" && safeProviderCodePattern.MatchString(code) {
		return code
	}
	return ""
}

// RejectedProviderResponse 按字段顺序检查 iLink 响应中的 ret/errcode 是否表示业务拒绝。
// 未被拒绝时返回空字符串；被拒绝时返回清洗后的业务错误码或 "rejected"。
func RejectedProviderResponse(fields ...*Scalar) string {
	for _, field := range fields {
		if field == nil || !field.Set {
			continue
		}
		if field.IsZero() {
			continue
		}
		if field.IsNull {
			return "rejected"
		}
		if code := safeProviderCode(field.String()); code != "" {
			return code
		}
		return "rejected"
	}
	return ""
}

func weixinArtifactError(cause error, fallback string) error {
	if cause == nil {
		if fallback == "" {
			fallback = "artifact-provider-rejected"
		}
		msg := "Weixin could not prepare the file for delivery."
		if fallback == "artifact-provider-rejected" {
			msg = "Weixin rejected the file message."
		}
		return &ArtifactError{Code: fallback, Message: msg}
	}
	var existing *ArtifactError
	if errors.As(cause, &existing) && strings.HasPrefix(existing.Code, "artifact-") {
		return cause
	}
	if fallback == "" {
		fallback = "artifact-provider-rejected"
	}

	status := ErrorStatus(cause)
	providerCode := safeProviderCode(ErrorProviderCode(cause))
	causeCode := ErrorCode(cause)

	code := fallback
	message := "Weixin could not prepare the file for delivery."
	switch {
	case status == 401 || status == 403 || providerCode == "401" || providerCode == "403" || permissionCodePattern.MatchString(providerCode):
		code = "artifact-permission-required"
		message = "Weixin denied permission to send the file."
	case status == 413 || providerCode == "413" || tooLargeCodePattern.MatchString(providerCode):
		code = "artifact-too-large"
		message = "The file exceeds Weixin's size limit."
	case status == 429 || providerCode == "429" || rateLimitCodePattern.MatchString(providerCode):
		code = "artifact-rate-limited"
		message = "Weixin rate-limited file delivery."
	case causeCode == "upload-timeout":
		code = "artifact-upload-timeout"
		message = "Weixin file upload stalled; the file message was not sent."
	case fallback == "artifact-provider-rejected":
		message = "Weixin rejected the file message."
	}

	return &ArtifactError{
		Code:         code,
		Message:      message,
		Status:       status,
		ProviderCode: providerCode,
		Cause:        cause,
	}
}

func uncertainWeixinDelivery(cause error) error {
	return &ArtifactError{
		Code:         "artifact-delivery-uncertain",
		Message:      "Weixin file delivery result is uncertain",
		Status:       ErrorStatus(cause),
		ProviderCode: safeProviderCode(ErrorProviderCode(cause)),
		Cause:        cause,
	}
}

func classifyWeixinFinalDeliveryError(err error, ctxErr error, ctxCause error) error {
	if ctxErr != nil {
		if ctxCause != nil {
			return ctxCause
		}
		return ctxErr
	}
	status := ErrorStatus(err)
	code := ErrorCode(err)
	if code == "network-error" || code == "timeout" || code == "invalid-response" || (status >= 500 && status < 600) {
		return uncertainWeixinDelivery(err)
	}
	return weixinArtifactError(err, "artifact-provider-rejected")
}
