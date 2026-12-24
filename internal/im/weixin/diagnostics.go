// 微信渠道连接错误归类、诊断详情白名单清洗、参考号生成与最近消息错误分类。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/connection-error.mjs、src/channels/weixin/diagnostic-details.mjs、
// src/channels/shared/diagnostic-details.mjs、src/channels/shared/connection-error.mjs、
// src/channels/shared/config-read-error.mjs、src/channels/shared/message-failure.mjs 与
// src/channels/weixin/weixin-bridge.mjs（发送错误包装分支）。
package weixin

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

const (
	weixinPluginVersion         = "1.1.0"
	diagnosticDedupeWindow      = 60 * time.Second
	diagnosticRecentLimit       = 128
	diagnosticChainLimit        = 16
	promptSubmitUnconfirmedText = "消息提交请求超时，未能确认消息是否已送达 DSH。请稍后到 DSH 查看该会话状态，不要立即重复提交；若持续发生，请将参考号提供给管理员。"
)

// Logger 抽象微信生命周期与运行时日志输出接口。
type Logger interface {
	Error(msg string, args ...any)
	Warn(msg string, args ...any)
	Info(msg string, args ...any)
	Debug(msg string, args ...any)
}

type nopLogger struct{}

func (nopLogger) Error(string, ...any) {}
func (nopLogger) Warn(string, ...any)  {}
func (nopLogger) Info(string, ...any)  {}
func (nopLogger) Debug(string, ...any) {}

func ensureLogger(l Logger) Logger {
	if l == nil {
		return nopLogger{}
	}
	return l
}

// CodedError 表示携带稳定业务错误码的错误。
type CodedError struct {
	Code         string
	Message      string
	Status       int
	ProviderCode string
	Method       string
	Details      *DiagnosticDetails
	Cause        error
}

func (e *CodedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Code != "" {
		return e.Code
	}
	return "weixin error"
}

func (e *CodedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

var weixinErrorMessages = map[string]string{
	"credential-read-failed":           "无法读取现有登录凭据。请检查 DSH 凭据存储。",
	"credential-save-failed":           "登录凭据无法写入 DSH 凭据存储。请检查凭据存储是否可写。",
	"account-config-save-failed":       "账号配置无法写入本机。请检查 DSH_HOME 目录权限。",
	"runtime-prepare-failed":           "无法初始化账号状态或工作区。请检查 DSH_HOME 和工作区目录。",
	"harness-connect-failed":           "插件无法连接当前 Harness，请检查宿主是否已就绪。",
	"harness-timeout":                  "Harness 健康检查超时。请确认 dsh web 未阻塞。",
	"harness-auth-required":            "Harness 健康检查需要身份认证。请检查代理、网关或自定义鉴权配置。",
	"harness-proxy-auth-required":      "本机 Harness 请求被代理要求认证。请让回环地址绕过代理，并检查 NO_PROXY 配置。",
	"harness-loopback-forbidden":       "Harness 异常拒绝了回环地址的健康检查。请检查 HTTP 代理、Harness 源码版本和构建产物。",
	"harness-host-untrusted":           "Harness 的 Host 信任检查拒绝了非回环地址请求。请检查 harnessBaseUrl 与 trustedHosts 配置。",
	"harness-request-forbidden":        "健康检查收到了非 Harness 标准的 403 拒绝响应。请检查代理或网关配置。",
	"harness-api-not-found":            "找不到 Harness 健康检查接口。请确认 Harness 与插件版本兼容。",
	"harness-http-failed":              "Harness 健康检查返回服务错误。请查看 DSH 日志。",
	"harness-response-invalid":         "Harness 返回了无法识别的响应。请确认 Harness 与插件版本兼容。",
	"harness-rpc-rejected":             "Harness 拒绝了健康检查请求。请查看 DSH 日志。",
	"harness-check-unknown-failed":     "Harness 健康检查发生未知错误。请查看 DSH 日志。",
	"connection-start-failed":          "消息连接初始化失败。请查看 DSH 日志后重试。",
	"network-error":                    "暂时无法访问微信服务。",
	"timeout":                          "微信服务请求超时。",
	"http-error":                       "微信服务请求失败（HTTP {status}）。",
	"invalid-response":                 "微信服务返回了无法解析的响应。",
	"invalid-qr":                       "微信服务没有返回有效二维码。",
	"untrusted-qr":                     "微信服务返回了不受信任的扫码地址。",
	"invalid-base-url":                 "微信服务返回了无效的连接地址。",
	"untrusted-base-url":               "微信服务返回了不受信任的连接地址。",
	"untrusted-endpoint":               "拒绝访问不受信任的微信服务地址。",
	"invalid-login-status":             "微信服务返回了无法识别的扫码状态。",
	"incomplete-login":                 "微信授权成功，但返回的账号凭据不完整。",
	"qr-request-rejected":              "微信服务拒绝了二维码申请。",
	"qr-encode-failed":                 "已取得扫码地址，但本机二维码图片生成失败。",
	"qr-start-failed":                  "无法生成微信二维码。",
	"provision-attempt-not-found":      "这次微信绑定任务已不存在，请重新读取状态或生成二维码。",
	"provision-state-invalid":          "这次微信绑定任务当前不能提交配对码，请重新读取状态。",
	"missing-token":                    "登录凭据缺失，请移除账号后重新扫码。",
	"stale-token":                      "微信登录凭据已失效，请移除账号后重新扫码。",
	"credential-remove-failed":         "无法从 DSH 凭据存储移除微信登录凭据。",
	"account-config-remove-failed":     "微信账号配置移除失败。",
	"account-state-read-failed":        "无法读取微信账号状态文件。",
	"account-state-write-failed":       "无法保存微信账号状态文件。",
	"account-state-cleanup-failed":     "微信账号已移除，但本机状态文件清理失败。",
	"workspace-save-failed":            "无法保存微信工作区设置。",
	"workspace-cleanup-failed":         "微信账号已移除，但工作区设置清理失败。",
	"start-rejected":                   "微信账号连接启动失败。",
	"updates-rejected":                 "微信消息同步请求被拒绝。",
	"stop-rejected":                    "微信服务未确认停止通知。",
	"connection-stop-failed":           "微信消息连接停止时发生错误。",
	"status-read-failed":               "无法读取微信连接状态，请重新读取；之前的操作可能已完成。",
	"activation-unknown-failed":        "微信激活过程中发生未知错误。",
	"weixin-operation-failed":          "微信操作发生未知错误。",
	"weixin-startup-config-invalid":    "微信配置格式错误，请检查 config.json 和 workspaces.json 后重启 DSH。",
	"weixin-startup-permission-denied": "微信配置访问权限不足，请检查数据目录权限后重启 DSH。",
	"weixin-startup-failed":            "微信初始化失败，请查看 DSH 启动日志。",
	"connection-failed":                "微信连接未就绪。",
	"rollback-failed":                  "微信操作失败后，原账号状态恢复失败。",
	"workspace-not-absolute":           "请输入工作区绝对路径。",
	"workspace-not-found":              "工作区目录不存在。",
	"workspace-not-directory":          "工作区路径不是目录。",
	"workspace-bot-not-found":          "找不到要修改的机器人。",
	"agent-preset-invalid":             "Agent Preset 无效。",
	"agent-preset-unavailable":         "Agent Preset 不存在或不可用。",
	"model-selection-invalid":          "模型无效。",
	"model-selection-unavailable":      "模型不存在或不可用。",
	"model-reasoning-unavailable":      "当前模型不支持所选思考强度，请重新选择。",
	"context-enhancement-invalid":      "上下文增强设置无效。",
}

type stageResourcePair struct {
	Stage    string
	Resource string
}

var weixinCodeStages = map[string]stageResourcePair{
	"credential-read-failed":       {Stage: "credential.read", Resource: "credential-store"},
	"credential-save-failed":       {Stage: "credential.save", Resource: "credential-store"},
	"credential-remove-failed":     {Stage: "credential.remove", Resource: "credential-store"},
	"missing-token":                {Stage: "credential.read", Resource: "credential-store"},
	"account-config-save-failed":   {Stage: "account.save", Resource: "account-config"},
	"account-config-remove-failed": {Stage: "account.remove", Resource: "account-config"},
	"account-state-read-failed":    {Stage: "state.load", Resource: "account-state"},
	"account-state-write-failed":   {Stage: "state.write", Resource: "account-state"},
	"account-state-cleanup-failed": {Stage: "state.cleanup", Resource: "account-state"},
	"workspace-save-failed":        {Stage: "workspace.write", Resource: "workspace-config"},
	"workspace-cleanup-failed":     {Stage: "workspace.cleanup", Resource: "workspace-config"},
	"qr-encode-failed":             {Stage: "qr.encode"},
	"qr-request-rejected":          {Stage: "qr.begin"},
	"start-rejected":               {Stage: "connection.start"},
	"updates-rejected":             {Stage: "connection.poll"},
	"stop-rejected":                {Stage: "connection.stop"},
	"rollback-failed":              {Stage: "rollback"},
	"runtime-prepare-failed":       {Stage: "runtime.prepare"},
	"connection-start-failed":      {Stage: "connection.start"},
	"status-read-failed":           {Stage: "status.read"},
}

// ConfigIssueLabels 定义配置校验问题的公开中文说明。
var ConfigIssueLabels = map[string]string{
	"expected-object":         "应为 JSON 对象。",
	"expected-array":          "应为 JSON 数组。",
	"unsupported-version":     "配置版本缺失或不受当前插件支持。",
	"invalid-string":          "字段缺失或不是非空字符串。",
	"invalid-identifier":      "标识符格式不符合要求。",
	"identity-mismatch":       "标识符与 accountId 派生结果不一致。",
	"duplicate-identity":      "账号标识重复。",
	"invalid-api-url":         "微信服务地址不是有效 URL。",
	"untrusted-api-url":       "微信服务地址必须使用受信任的 HTTPS 域名和端口。",
	"invalid-workspace-path":  "工作区路径必须是当前操作系统的绝对路径。",
	"invalid-agent-preset":    "Agent Preset 标识无效。",
	"invalid-model-selection": "模型设置须包含有效的 provider、model 和可选 reasoningEffort。",
	"invalid-delivery-target": "投递目标的标识、结构或路由不符合当前配置版本要求。",
	"unexpected-field":        "当前配置版本不允许此字段。",
}

var (
	allowedOperations = toSet(
		"bot.bind-credentials", "bot.bind-native", "bot.bind-mailbox", "bot.mailbox.update", "bot.auth.start", "bot.auth.poll",
		"permissions.status", "bot.session-binding.get", "bot.session-binding.set", "bot.session.list", "connection.test", "message.receive", "message.send",
		"connector.configure", "connector.reconnect", "connector.test", "connector.remove", "startup", "connection.restore", "connection.monitor", "connection.close", "connection.status",
		"provision.begin", "provision.poll", "provision.verify", "provision.cancel", "bot.reconnect", "bot.delete",
		"bot.workspace.set", "bot.model.set", "bot.agent-preset.set", "bot.context-enhancement.set", "bot.access-policy.set", "bot.alias.set",
	)
	allowedStages = toSet(
		"session.prepare", "prompt.prepare", "interaction.open", "prompt.submit", "reply.wait",
		"credential.verify", "permission.check", "sdk.load", "operation", "message.receive", "message.send", "connection.test", "startup.load",
		"qr.begin", "qr.encode", "qr.poll", "qr.verify", "qr.cancel", "credential.read", "credential.save", "credential.remove",
		"account.save", "account.remove", "state.load", "state.write", "state.cleanup", "workspace.write", "workspace.cleanup",
		"runtime.prepare", "activation", "harness.check", "connection.start", "connection.poll", "connection.stop", "status.read", "rollback", "management.request",
	)
	allowedReasons = toSet(
		"session-log-corrupt",
		"stream-closed-before-open", "stream-failed-before-open", "stream-failed",
		"ENOTFOUND", "EAI_AGAIN", "ECONNREFUSED", "ECONNRESET", "EHOSTUNREACH", "ENETUNREACH", "ETIMEDOUT", "EPIPE",
		"UND_ERR_CONNECT_TIMEOUT", "UND_ERR_HEADERS_TIMEOUT", "UND_ERR_BODY_TIMEOUT", "UND_ERR_SOCKET",
		"CERT_HAS_EXPIRED", "CERT_NOT_YET_VALID", "DEPTH_ZERO_SELF_SIGNED_CERT", "SELF_SIGNED_CERT_IN_CHAIN",
		"UNABLE_TO_VERIFY_LEAF_SIGNATURE", "UNABLE_TO_GET_ISSUER_CERT_LOCALLY", "ERR_TLS_CERT_ALTNAME_INVALID", "ERR_SSL_WRONG_VERSION_NUMBER",
		"ENOENT", "EACCES", "EPERM", "ENOSPC", "EROFS", "ENOTDIR", "EISDIR", "EBUSY", "EIO", "EXDEV", "EMFILE", "ENFILE", "EEXIST",
		"ERR_INVALID_ARG_TYPE", "ERR_INVALID_ARG_VALUE", "ERR_OUT_OF_RANGE", "ERR_BUFFER_OUT_OF_BOUNDS",
		"ERR_ZLIB_INITIALIZATION_FAILED", "ERR_STREAM_DESTROYED", "ERR_STREAM_PREMATURE_CLOSE",
		"Z_STREAM_ERROR", "Z_DATA_ERROR", "Z_MEM_ERROR", "Z_BUF_ERROR", "Z_VERSION_ERROR",
		"MODULE_NOT_FOUND", "ERR_MODULE_NOT_FOUND",
		"unknown", "multiple-causes", "timeout", "http-error", "provider-rejected", "invalid-response",
		"ERR_PROXY_CONNECTION_FAILED", "ERR_TLS_HANDSHAKE_TIMEOUT", "ERR_SSL_TLSV1_ALERT_INTERNAL_ERROR", "ERR_NETWORK_ACCESS_DENIED",
		"AUTHENTICATIONFAILED", "EAUTH", "invalid-json", "invalid-config", "read-only",
	)
	allowedResources        = toSet("credential-store", "account-config", "account-state", "workspace-config", "workspace-directory")
	allowedRPCMethods       = toSet("host.describe", "workspace.list", "workspace.create", "session.list", "session.create", "session.adopt", "session.history", "session.prompt", "session.rename", "session.cancel", "session.models", "session.permissions", "session.selectModel", "llm.models")
	allowedTransports       = toSet("host-api", "http", "websocket")
	allowedSubmissionStates = toSet("not-submitted", "accepted", "unknown")
	allowedConfigFiles      = toSet("config.json", "workspaces.json")
	allowedChannels         = toSet("weixin", "feishu", "dingtalk", "wecom", "qq", "slack", "telegram", "discord", "whatsapp", "wecom-app", "imessage", "email", "office")
	allowedErrorTypes       = toSet("Error", "TypeError", "RangeError", "ReferenceError", "SyntaxError", "AggregateError", "DOMException", "AxiosError", "TimeoutError", "AbortError")
	allowedHosts            = toSet("ilinkai.weixin.qq.com", "oapi.dingtalk.com", "api.dingtalk.com", "api.telegram.org", "discord.com", "slack.com", "open.feishu.cn", "qyapi.weixin.qq.com")
	allowedRollbacks        = toSet("succeeded", "failed", "not-attempted", "unknown")
	allowedPlatforms        = toSet("darwin", "linux", "win32", "freebsd")

	configFieldPattern         = regexp.MustCompile(`^(?:\$|version|accounts(?:\[\d{1,10}\](?:\.(?:accountId|ownerUserId|botId|tokenRef|baseUrl))?)?|(?:workspaces|agentPresets|models)(?:\[\d{1,10}\]\.(?:key|value))?|deliveryTargets(?:\[\d{1,10}\]\.(?:key|targets(?:\[\d{1,10}\])?))?)$`)
	referenceIDPattern         = regexp.MustCompile(`^(?:(?:WX|DT|IM)-CONN|MF)-[A-F0-9]{8}$`)
	occurredAtPattern          = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$`)
	numericProviderCodePattern = regexp.MustCompile(`^-?\d{1,12}$`)
	semverPattern              = regexp.MustCompile(`^\d+\.\d+\.\d+(?:-[A-Za-z0-9.-]+)?$`)
	safeFailureRefPattern      = regexp.MustCompile(`^[A-Z0-9-]{6,40}$`)
	safeFailureReasonPattern   = regexp.MustCompile(`^[A-Za-z0-9_/-]{1,64}$`)
	safeDiagTokenPattern       = regexp.MustCompile(`^-?[A-Za-z0-9_.:-]{1,160}$`)
	certReasonPattern          = regexp.MustCompile(`CERT|TLS|SSL|ISSUER|SIGNATURE`)
	timeoutReasonPattern       = regexp.MustCompile(`TIMEOUT`)

	diagnosticMessageShapes = []*regexp.Regexp{
		regexp.MustCompile(`^(?:[A-Za-z_$][\w$]*\.)*[A-Za-z_$][\w$]* is not a (?:function|constructor)$`),
		regexp.MustCompile(`^String required as first argument$`),
		regexp.MustCompile(`^Cannot read propert(?:y|ies) .{1,100}$`),
		regexp.MustCompile(`(?i)^(?:invalid|incorrect|unexpected|unknown|bad)\s+[A-Za-z][A-Za-z0-9 _-]{2,80}$`),
		regexp.MustCompile(`^[A-Za-z][A-Za-z0-9 _-]{2,60}(?: not multiple of block size| failed)$`),
	}
	diagnosticMessageDeny   = regexp.MustCompile(`(?i)(?:token|secret|password|passwd|authorization|bearer|cookie)`)
	diagnosticMessageURL    = regexp.MustCompile(`(?i)\b(?:[a-z][a-z0-9+.-]*://)\S*`)
	diagnosticMessageEmail  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`)
	diagnosticMessageOpaque = regexp.MustCompile(`\b[A-Za-z0-9_\-+/=]{32,}\b`)

	ownedReasons = map[string]string{
		"harness-interaction-timeout": "timeout",
		"harness-response-invalid":    "invalid-response",
		"connect-timeout":             "timeout",
		"telegram-timeout":            "timeout",
		"cli-timeout":                 "timeout",
		"provider-timeout":            "timeout",
		"telegram-response-invalid":   "invalid-response",
		"office-protocol-mismatch":    "invalid-response",
	}
)

func toSet(items ...string) map[string]struct{} {
	s := make(map[string]struct{}, len(items))
	for _, it := range items {
		s[it] = struct{}{}
	}
	return s
}

func inSet(s map[string]struct{}, v string) bool {
	if v == "" {
		return false
	}
	_, ok := s[v]
	return ok
}

// DiagnosticDetails 表示允许跨管理边界暴露给前端的脱敏诊断详情字段集。
type DiagnosticDetails struct {
	Channel           string   `json:"channel,omitempty"`
	Operation         string   `json:"operation,omitempty"`
	Stage             string   `json:"stage,omitempty"`
	Reason            string   `json:"reason,omitempty"`
	Reasons           []string `json:"reasons,omitempty"`
	Resource          string   `json:"resource,omitempty"`
	Method            string   `json:"method,omitempty"`
	Transport         string   `json:"transport,omitempty"`
	SubmissionState   string   `json:"submissionState,omitempty"`
	LastFailureReason string   `json:"lastFailureReason,omitempty"`
	ErrorTypes        []string `json:"errorTypes,omitempty"`
	QREncoder         string   `json:"qrEncoder,omitempty"`
	QRRenderer        string   `json:"qrRenderer,omitempty"`
	DurationMs        *int64   `json:"durationMs,omitempty"`
	TimeoutMs         *int64   `json:"timeoutMs,omitempty"`
	Attempts          *int     `json:"attempts,omitempty"`
	PluginVersion     string   `json:"pluginVersion,omitempty"`
	Platform          string   `json:"platform,omitempty"`
	Host              string   `json:"host,omitempty"`
	ProxyConfigured   *bool    `json:"proxyConfigured,omitempty"`
	Truncated         bool     `json:"truncated,omitempty"`
	File              string   `json:"file,omitempty"`
	Field             string   `json:"field,omitempty"`
	Issue             string   `json:"issue,omitempty"`
	ReferenceID       string   `json:"referenceId,omitempty"`
	OccurredAt        string   `json:"occurredAt,omitempty"`
	HTTPStatus        int      `json:"httpStatus,omitempty"`
	ProviderCode      string   `json:"providerCode,omitempty"`
	Rollback          string   `json:"rollback,omitempty"`
	CauseMessage      string   `json:"causeMessage,omitempty"`
	Hint              string   `json:"hint,omitempty"`
}

func (d DiagnosticDetails) IsZero() bool {
	return d.Channel == "" && d.Operation == "" && d.Stage == "" && d.Reason == "" &&
		len(d.Reasons) == 0 && d.Resource == "" && d.Method == "" && d.Transport == "" &&
		d.SubmissionState == "" && d.LastFailureReason == "" && len(d.ErrorTypes) == 0 &&
		d.QREncoder == "" && d.QRRenderer == "" && d.DurationMs == nil && d.TimeoutMs == nil &&
		d.Attempts == nil && d.PluginVersion == "" && d.Platform == "" && d.Host == "" &&
		d.ProxyConfigured == nil && !d.Truncated && d.File == "" && d.Field == "" &&
		d.Issue == "" && d.ReferenceID == "" && d.OccurredAt == "" && d.HTTPStatus == 0 &&
		d.ProviderCode == "" && d.Rollback == "" && d.CauseMessage == "" && d.Hint == ""
}

func (d DiagnosticDetails) Clone() DiagnosticDetails {
	out := d
	if len(d.Reasons) > 0 {
		out.Reasons = append([]string(nil), d.Reasons...)
	}
	if len(d.ErrorTypes) > 0 {
		out.ErrorTypes = append([]string(nil), d.ErrorTypes...)
	}
	if d.DurationMs != nil {
		v := *d.DurationMs
		out.DurationMs = &v
	}
	if d.TimeoutMs != nil {
		v := *d.TimeoutMs
		out.TimeoutMs = &v
	}
	if d.Attempts != nil {
		v := *d.Attempts
		out.Attempts = &v
	}
	if d.ProxyConfigured != nil {
		v := *d.ProxyConfigured
		out.ProxyConfigured = &v
	}
	return out
}

// PublicError 表示脱敏后的公开连接/操作错误对象。
type PublicError struct {
	Code    string             `json:"code"`
	Message string             `json:"message"`
	Details *DiagnosticDetails `json:"details,omitempty"`
}

func (e *PublicError) Clone() *PublicError {
	if e == nil {
		return nil
	}
	cp := &PublicError{
		Code:    e.Code,
		Message: e.Message,
	}
	if e.Details != nil {
		det := e.Details.Clone()
		cp.Details = &det
	}
	return cp
}

// ReportedError 表示经 WeixinDiagnostics.Report 归类并生成参考号后的错误。
type ReportedError struct {
	Code        string
	Message     string
	PublicError *PublicError
	// HTTP 错误链可能含带配对码的轮询 URL，宿主只向管理端提供公开诊断。
	Cause error `json:"-"`
}

func (e *ReportedError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.PublicError != nil && e.PublicError.Message != "" {
		return e.PublicError.Message
	}
	return "weixin operation failed"
}

func (e *ReportedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// StageError 在知道失败资源的边界处标注阶段与资源信息。
type StageError struct {
	Code     string
	Stage    string
	Resource string
	Details  DiagnosticDetails
	Cause    error
}

func (e *StageError) Error() string {
	if e == nil {
		return ""
	}
	return "Weixin operation failed"
}

func (e *StageError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ConfigReadError 在配置文件读取或结构校验边界附加结构化元数据，不泄漏原始文件内容。
type ConfigReadError struct {
	Message  string
	Reason   string
	Resource string
	Field    string
	Issue    string
	Cause    error
}

func (e *ConfigReadError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message != "" {
		return e.Message
	}
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "config read error"
}

func (e *ConfigReadError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ConfigValidationError 构造配置文件字段校验错误。
func ConfigValidationError(message, field, issue string) error {
	return &ConfigReadError{
		Message: message,
		Reason:  "invalid-config",
		Field:   field,
		Issue:   issue,
	}
}

// WithConfigResource 为配置读取/解析错误绑定资源类别（如 account-config、workspace-config）。
func WithConfigResource(err error, resource string) error {
	if err == nil {
		return nil
	}
	var existing *ConfigReadError
	if errors.As(err, &existing) {
		cp := *existing
		cp.Resource = resource
		if cp.Reason == "" && isJSONSyntaxError(err) {
			cp.Reason = "invalid-json"
		}
		return &cp
	}
	reason := ""
	if isJSONSyntaxError(err) {
		reason = "invalid-json"
	}
	return &ConfigReadError{
		Message:  err.Error(),
		Reason:   reason,
		Resource: resource,
		Cause:    err,
	}
}

func isJSONSyntaxError(err error) bool {
	var synErr *json.SyntaxError
	if errors.As(err, &synErr) {
		return true
	}
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &typeErr)
}

// KnownWeixinErrorCode 判断错误码是否属于微信渠道已知公开错误码集合。
func KnownWeixinErrorCode(code string) bool {
	if code == "" {
		return false
	}
	_, ok := weixinErrorMessages[code]
	return ok
}

// WeixinStageError 在业务边界处包装阶段错误；已报告的错误保持原样返回。
func WeixinStageError(code string, cause error, stage string) error {
	var rep *ReportedError
	if cause != nil && errors.As(cause, &rep) && rep.PublicError != nil {
		return cause
	}
	normalizedCode := "weixin-operation-failed"
	if KnownWeixinErrorCode(code) {
		normalizedCode = code
	}
	defaults := weixinCodeStages[normalizedCode]
	resolvedStage := stage
	if resolvedStage == "" {
		resolvedStage = defaults.Stage
	}
	return &StageError{
		Code:     normalizedCode,
		Stage:    resolvedStage,
		Resource: defaults.Resource,
		Cause:    cause,
	}
}

// SafeDiagnosticMessage 仅放行匹配已知本地库诊断形态且不含任何敏感词/URL/长不透明串的纯 ASCII 消息。
func SafeDiagnosticMessage(value string) string {
	if value == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		if r <= 0x1f || r == 0x7f {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	text := strings.Join(strings.Fields(b.String()), " ")
	if text == "" {
		return ""
	}
	for i := 0; i < len(text); i++ {
		if text[i] < 0x20 || text[i] > 0x7e {
			return ""
		}
	}
	matched := false
	for _, shape := range diagnosticMessageShapes {
		if shape.MatchString(text) {
			matched = true
			break
		}
	}
	if !matched {
		return ""
	}
	if diagnosticMessageDeny.MatchString(text) ||
		diagnosticMessageURL.MatchString(text) ||
		diagnosticMessageEmail.MatchString(text) ||
		diagnosticMessageOpaque.MatchString(text) {
		return ""
	}
	return text
}

// NormalizeWeixinDiagnosticDetails 按白名单规则清洗诊断详情，拒绝未授权字段值越过管理边界。
func NormalizeWeixinDiagnosticDetails(value DiagnosticDetails) DiagnosticDetails {
	var out DiagnosticDetails
	if inSet(allowedOperations, value.Operation) {
		out.Operation = value.Operation
	}
	if inSet(allowedStages, value.Stage) {
		out.Stage = value.Stage
	}
	if inSet(allowedReasons, value.Reason) {
		out.Reason = value.Reason
	}
	if inSet(allowedResources, value.Resource) {
		out.Resource = value.Resource
	}
	if inSet(allowedRPCMethods, value.Method) {
		out.Method = value.Method
	}
	if inSet(allowedTransports, value.Transport) {
		out.Transport = value.Transport
	}
	if inSet(allowedSubmissionStates, value.SubmissionState) {
		out.SubmissionState = value.SubmissionState
	}
	if inSet(allowedReasons, value.LastFailureReason) {
		out.LastFailureReason = value.LastFailureReason
	}
	if inSet(allowedChannels, value.Channel) {
		out.Channel = value.Channel
	}
	if len(value.ErrorTypes) > 0 {
		seen := make(map[string]struct{}, len(value.ErrorTypes))
		for _, t := range value.ErrorTypes {
			if !inSet(allowedErrorTypes, t) {
				continue
			}
			if _, dup := seen[t]; dup {
				continue
			}
			seen[t] = struct{}{}
			out.ErrorTypes = append(out.ErrorTypes, t)
		}
	}
	if value.QREncoder == "qrcode" {
		out.QREncoder = value.QREncoder
	}
	if value.QRRenderer == "png" {
		out.QRRenderer = value.QRRenderer
	}
	if len(value.Reasons) > 0 {
		seen := make(map[string]struct{}, len(value.Reasons))
		for _, r := range value.Reasons {
			if !inSet(allowedReasons, r) || r == "unknown" || r == "multiple-causes" {
				continue
			}
			if _, dup := seen[r]; dup {
				continue
			}
			seen[r] = struct{}{}
			out.Reasons = append(out.Reasons, r)
			if len(out.Reasons) >= 16 {
				break
			}
		}
	}
	if value.DurationMs != nil && *value.DurationMs >= 0 {
		v := *value.DurationMs
		out.DurationMs = &v
	}
	if value.TimeoutMs != nil && *value.TimeoutMs >= 0 {
		v := *value.TimeoutMs
		out.TimeoutMs = &v
	}
	if value.Attempts != nil && *value.Attempts >= 0 {
		v := *value.Attempts
		out.Attempts = &v
	}
	if inSet(allowedPlatforms, value.Platform) {
		out.Platform = value.Platform
	}
	if inSet(allowedHosts, value.Host) {
		out.Host = value.Host
	}
	if value.ProxyConfigured != nil {
		v := *value.ProxyConfigured
		out.ProxyConfigured = &v
	}
	if value.Truncated {
		out.Truncated = true
	}
	if inSet(allowedConfigFiles, value.File) {
		out.File = value.File
	}
	if value.Field != "" && configFieldPattern.MatchString(value.Field) {
		out.Field = value.Field
	}
	if value.Issue != "" {
		if _, ok := ConfigIssueLabels[value.Issue]; ok {
			out.Issue = value.Issue
		}
	}
	if value.ReferenceID != "" && referenceIDPattern.MatchString(value.ReferenceID) {
		out.ReferenceID = value.ReferenceID
	}
	if value.OccurredAt != "" && occurredAtPattern.MatchString(value.OccurredAt) {
		if _, err := time.Parse("2006-01-02T15:04:05.000Z", value.OccurredAt); err == nil {
			out.OccurredAt = value.OccurredAt
		}
	}
	if value.HTTPStatus >= 100 && value.HTTPStatus <= 599 {
		out.HTTPStatus = value.HTTPStatus
	}
	if value.ProviderCode != "" && numericProviderCodePattern.MatchString(value.ProviderCode) {
		out.ProviderCode = value.ProviderCode
	}
	if value.PluginVersion != "" && len(value.PluginVersion) <= 64 && semverPattern.MatchString(value.PluginVersion) {
		out.PluginVersion = value.PluginVersion
	}
	if inSet(allowedRollbacks, value.Rollback) {
		out.Rollback = value.Rollback
	}
	if value.CauseMessage != "" {
		if msg := SafeDiagnosticMessage(value.CauseMessage); msg != "" {
			out.CauseMessage = msg
		}
	}
	if h := strings.TrimSpace(value.Hint); h != "" {
		out.Hint = truncateRunes(h, 500)
	}
	return out
}

func runtimePlatform() string {
	switch runtime.GOOS {
	case "windows":
		return "win32"
	case "darwin", "linux", "freebsd":
		return runtime.GOOS
	default:
		return ""
	}
}

// OperationStage 将操作标识映射为默认诊断阶段。
func OperationStage(operation string) string {
	switch operation {
	case "connector.test", "connection.test":
		return "connection.test"
	case "connector.configure", "bot.bind-credentials", "bot.bind-mailbox":
		return "credential.verify"
	case "connector.reconnect", "connection.restore", "bot.reconnect":
		return "connection.start"
	case "connector.remove", "bot.delete":
		return "account.remove"
	case "startup":
		return "startup.load"
	case "connection.monitor":
		return "connection.poll"
	case "connection.status":
		return "status.read"
	case "connection.close":
		return "connection.stop"
	case "provision.begin", "bot.auth.start":
		return "qr.begin"
	case "provision.poll", "bot.auth.poll":
		return "qr.poll"
	case "provision.verify":
		return "qr.verify"
	case "provision.cancel":
		return "qr.cancel"
	case "permissions.status", "bot.bind-native":
		return "permission.check"
	case "message.send":
		return "message.send"
	case "message.receive":
		return "message.receive"
	default:
		return "operation"
	}
}

// ConnectionHint 根据底层原因与 HTTP 状态生成通用排障提示。
func ConnectionHint(details DiagnosticDetails) string {
	if details.Stage == "qr.encode" {
		return "本机二维码图片生成失败，请重试；若持续失败，请复制诊断信息并检查 DSH 运行环境。"
	}
	r := details.Reason
	switch r {
	case "multiple-causes":
		return "检测到多个底层原因，请展开诊断详情逐项检查。"
	case "ENOTFOUND", "EAI_AGAIN":
		return "服务域名解析失败，请检查运行 DSH 的机器的 DNS 和网络设置。"
	case "ECONNREFUSED":
		return "目标拒绝连接，请检查服务地址、端口和访问限制。"
	case "ECONNRESET", "EPIPE", "UND_ERR_SOCKET":
		return "连接已中断，请检查网络和目标服务状态。"
	case "ENETUNREACH", "EHOSTUNREACH", "ERR_NETWORK_ACCESS_DENIED":
		return "目标网络不可达，请检查运行 DSH 的机器的网络出口和访问限制。"
	}
	if certReasonPattern.MatchString(r) {
		return "TLS 或证书校验失败，请检查系统时间、证书链和网络设置。"
	}
	if timeoutReasonPattern.MatchString(r) || r == "ETIMEDOUT" || r == "timeout" {
		return "请求超时，请检查目标服务和网络；诊断详情中可查看已知的耗时。"
	}
	if r == "ERR_PROXY_CONNECTION_FAILED" || details.HTTPStatus == 407 {
		return "代理连接或认证失败，请检查 DSH 进程使用的代理配置。"
	}
	if r == "EAUTH" || r == "AUTHENTICATIONFAILED" {
		return "服务认证失败，请检查账号和授权信息。"
	}
	if r == "EACCES" || r == "EPERM" || r == "EROFS" {
		return "操作权限不足，请检查对应资源的访问权限。"
	}
	if r == "ENOSPC" {
		return "磁盘空间不足，请释放空间后重试。"
	}
	if r == "ENOENT" {
		return "所需文件或本地工具不存在，请检查安装和配置。"
	}
	if r == "invalid-json" || r == "invalid-response" {
		return "数据格式无效，请按失败阶段检查服务响应或本地配置。"
	}
	if details.HTTPStatus == 429 {
		return "服务正在限流，请稍后重试。"
	}
	if details.HTTPStatus == 401 || details.HTTPStatus == 403 {
		return "服务拒绝了请求，请检查凭据、权限或访问限制；HTTP 状态本身不能确认登录失效。"
	}
	if details.HTTPStatus >= 500 {
		return "目标服务暂时异常，请稍后重试。"
	}
	if details.HTTPStatus > 0 {
		return "目标服务返回了 HTTP 错误，请查看诊断详情。"
	}
	return "暂未识别具体原因，请复制诊断信息，并查看相同参考号的 DSH 日志。"
}

func weixinHintFor(code string, details DiagnosticDetails) string {
	if code == "qr-encode-failed" {
		return ConnectionHint(details)
	}
	if details.Rollback == "failed" || details.Rollback == "unknown" {
		return "原账号状态尚未确认，请重新读取状态，并反馈诊断信息。"
	}
	if details.Rollback == "succeeded" {
		return "操作未完成，已恢复之前的本机状态。请处理上述问题后重试。"
	}
	if strings.HasPrefix(code, "harness-") {
		return "请确认当前 DSH 宿主已就绪，并检查 Harness 与插件实际运行版本及宿主日志。"
	}
	if details.Reason == "read-only" {
		return "凭据由只读来源提供，请在启动 DSH 的配置中检查该来源。"
	}
	if details.Reason == "ENOTFOUND" || details.Reason == "EAI_AGAIN" {
		return "微信服务域名解析失败，请检查运行 DSH 的机器的网络和 DNS 设置后重试。"
	}
	if details.Reason == "EACCES" || details.Reason == "EPERM" || details.Reason == "EROFS" {
		return "请检查 DSH 数据目录和对应文件的读写权限。"
	}
	if details.Reason == "ENOSPC" {
		return "磁盘空间不足，请释放空间后重试。"
	}
	if strings.HasPrefix(code, "weixin-startup-") && details.File != "" {
		var parts []string
		if details.Reason == "invalid-json" {
			parts = append(parts, "JSON 语法无效。")
		} else if details.Issue != "" {
			if label := ConfigIssueLabels[details.Issue]; label != "" {
				parts = append(parts, label)
			}
		}
		parts = append(parts, fmt.Sprintf("请检查微信渠道数据目录中的 %s，修复后重启 DSH；“重新读取”不会重新加载配置。", details.File))
		if details.Field != "" {
			parts = append(parts, "字段位置中的序号从 0 开始，按文件中的条目顺序计数，不包含真实账号标识。")
		}
		return strings.Join(parts, " ")
	}
	if details.Reason == "invalid-json" && details.Resource != "" {
		return "本机文件格式无效，请检查对应配置或状态文件；不要清空登录凭据。"
	}
	if regexp.MustCompile(`CERT|TLS|SSL`).MatchString(details.Reason) {
		return "请检查运行 DSH 的机器的系统时间、证书和网络设置。"
	}
	if code == "stale-token" || code == "missing-token" {
		return "请移除失效接入并重新扫码绑定。"
	}
	if details.HTTPStatus == 429 {
		return "微信服务限流，请稍后重试。"
	}
	if details.HTTPStatus == 401 || details.HTTPStatus == 403 {
		return "访问被拒绝，请检查服务访问限制；HTTP 状态本身不能确认登录凭据已失效。"
	}
	if code == "network-error" || code == "timeout" || details.Reason == "multiple-causes" {
		return ConnectionHint(details)
	}
	return "请按参考号查看 DSH 日志，并复制诊断信息反馈。"
}

type evidenceErrorRecord struct {
	Type         string   `json:"type"`
	Reason       string   `json:"reason,omitempty"`
	Reasons      []string `json:"reasons,omitempty"`
	HTTPStatus   int      `json:"httpStatus,omitempty"`
	ProviderCode string   `json:"providerCode,omitempty"`
	HasCause     bool     `json:"hasCause"`
	HasErrors    bool     `json:"hasErrors"`
}

type connectionEvidence struct {
	Chain   []error
	Errors  []evidenceErrorRecord
	Details DiagnosticDetails
}

func connectionErrorChain(err error) ([]error, bool) {
	if err == nil {
		return nil, false
	}
	queue := []error{err}
	var chain []error
	truncated := false
	for len(queue) > 0 && len(chain) < diagnosticChainLimit {
		curr := queue[0]
		queue = queue[1:]
		if curr == nil {
			continue
		}
		chain = append(chain, curr)
		if multi, ok := curr.(interface{ Unwrap() []error }); ok {
			children := multi.Unwrap()
			if len(children) > diagnosticChainLimit {
				truncated = true
				children = children[:diagnosticChainLimit]
			}
			queue = append(queue, children...)
			continue
		}
		if next := errors.Unwrap(curr); next != nil {
			queue = append(queue, next)
		}
	}
	if len(queue) > 0 {
		truncated = true
	}
	return chain, truncated
}

func singleErrorCode(err error) string {
	switch e := err.(type) {
	case *ReportedError:
		return e.Code
	case *StageError:
		return e.Code
	case *CodedError:
		return e.Code
	case *sendWrappedError:
		return e.Code
	case *api.WeixinApiError:
		return e.Code
	case *api.ArtifactError:
		return e.Code
	case *api.ImagePromptError:
		return e.Code
	}
	if coder, ok := err.(interface{ ErrorCode() string }); ok {
		return coder.ErrorCode()
	}
	return ""
}

func extractErrorCode(err error) string {
	chain, _ := connectionErrorChain(err)
	for _, item := range chain {
		if c := singleErrorCode(item); c != "" {
			return c
		}
	}
	return ""
}

func singleErrorReason(err error) string {
	code := singleErrorCode(err)
	if mapped, ok := ownedReasons[code]; ok {
		return mapped
	}
	if inSet(allowedReasons, code) {
		return code
	}
	if cfgErr, ok := err.(*ConfigReadError); ok && cfgErr.Reason != "" {
		return cfgErr.Reason
	}
	if _, ok := err.(*json.SyntaxError); ok {
		return "invalid-json"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	// 外层已逐项遍历错误链，直接匹配当前节点以免重复提取内层原因。
	switch e := err.(type) {
	case *net.DNSError:
		return "ENOTFOUND"
	case x509.CertificateInvalidError:
		if e.Reason == x509.Expired {
			return "CERT_HAS_EXPIRED"
		}
		return "UNABLE_TO_VERIFY_LEAF_SIGNATURE"
	case x509.UnknownAuthorityError:
		return "UNABLE_TO_GET_ISSUER_CERT_LOCALLY"
	case x509.HostnameError:
		return "ERR_TLS_CERT_ALTNAME_INVALID"
	case tls.RecordHeaderError:
		return "ERR_SSL_WRONG_VERSION_NUMBER"
	}
	if errno, ok := err.(syscall.Errno); ok {
		switch errno {
		case syscall.ENOENT:
			return "ENOENT"
		case syscall.EACCES:
			return "EACCES"
		case syscall.EPERM:
			return "EPERM"
		case syscall.EEXIST:
			return "EEXIST"
		case syscall.ENOTDIR:
			return "ENOTDIR"
		case syscall.EISDIR:
			return "EISDIR"
		case syscall.ENOSPC:
			return "ENOSPC"
		case syscall.EROFS:
			return "EROFS"
		case syscall.EPIPE:
			return "EPIPE"
		case syscall.ECONNREFUSED, syscall.Errno(10061):
			return "ECONNREFUSED"
		case syscall.ECONNRESET, syscall.Errno(10054):
			return "ECONNRESET"
		case syscall.ENETUNREACH, syscall.Errno(10051):
			return "ENETUNREACH"
		case syscall.EHOSTUNREACH, syscall.Errno(10065):
			return "EHOSTUNREACH"
		case syscall.ETIMEDOUT, syscall.Errno(10060):
			return "ETIMEDOUT"
		}
	}
	if errors.Is(err, os.ErrNotExist) && errors.Unwrap(err) == nil {
		return "ENOENT"
	}
	if errors.Is(err, os.ErrPermission) && errors.Unwrap(err) == nil {
		return "EACCES"
	}
	if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
		return "timeout"
	}
	return ""
}

func singleHTTPStatus(err error) int {
	switch e := err.(type) {
	case *CodedError:
		return e.Status
	case *sendWrappedError:
		return e.Status
	case *api.WeixinApiError:
		return e.Status
	case *api.ArtifactError:
		return e.Status
	}
	return 0
}

func singleProviderCode(err error) string {
	switch e := err.(type) {
	case *CodedError:
		return e.ProviderCode
	case *sendWrappedError:
		return e.ProviderCode
	case *api.WeixinApiError:
		return e.ProviderCode
	case *api.ArtifactError:
		return e.ProviderCode
	}
	return ""
}

func extractConnectionEvidence(err error) connectionEvidence {
	chain, truncated := connectionErrorChain(err)
	records := make([]evidenceErrorRecord, 0, len(chain))
	var allReasons []string
	seenReason := make(map[string]struct{})
	var firstHTTPStatus int
	var firstProviderCode string
	var firstStage string
	var firstMethod string
	var firstSubmissionState string
	var firstDurationMs *int64
	var firstTimeoutMs *int64
	var firstAttempts *int
	var firstTransport, firstHost, firstLastFailure string

	addReason := func(r string) {
		if r == "" || r == "unknown" || r == "multiple-causes" || !inSet(allowedReasons, r) {
			return
		}
		if _, dup := seenReason[r]; dup {
			return
		}
		seenReason[r] = struct{}{}
		allReasons = append(allReasons, r)
	}

	for _, item := range chain {
		_, hasMulti := item.(interface{ Unwrap() []error })
		hasCause := !hasMulti && errors.Unwrap(item) != nil

		var det DiagnosticDetails
		if ce, ok := item.(*CodedError); ok {
			if ce.Details != nil {
				det = NormalizeWeixinDiagnosticDetails(*ce.Details)
			}
			if firstMethod == "" && inSet(allowedRPCMethods, ce.Method) {
				firstMethod = ce.Method
			}
		}
		if se, ok := item.(*StageError); ok {
			if firstStage == "" && se.Stage != "" {
				firstStage = se.Stage
			}
			if det.IsZero() {
				det = NormalizeWeixinDiagnosticDetails(se.Details)
			}
		}
		if apiErr, ok := item.(*api.WeixinApiError); ok {
			if firstDurationMs == nil && apiErr.Duration > 0 {
				ms := apiErr.Duration.Milliseconds()
				firstDurationMs = &ms
			}
			if firstTimeoutMs == nil && apiErr.Timeout > 0 {
				ms := apiErr.Timeout.Milliseconds()
				firstTimeoutMs = &ms
			}
		}

		norm := NormalizeWeixinDiagnosticDetails(DiagnosticDetails{
			Reason:       singleErrorReason(item),
			HTTPStatus:   singleHTTPStatus(item),
			ProviderCode: singleProviderCode(item),
		})
		reason := norm.Reason
		if reason == "" {
			reason = det.Reason
		}
		if reason == "multiple-causes" {
			for _, r := range det.Reasons {
				addReason(r)
			}
		} else {
			addReason(reason)
		}

		httpStatus := norm.HTTPStatus
		if httpStatus == 0 {
			httpStatus = det.HTTPStatus
		}
		if firstHTTPStatus == 0 && httpStatus > 0 {
			firstHTTPStatus = httpStatus
		}

		provCode := norm.ProviderCode
		if provCode == "" {
			provCode = det.ProviderCode
		}
		if firstProviderCode == "" && provCode != "" {
			firstProviderCode = provCode
		}
		if firstStage == "" && det.Stage != "" {
			firstStage = det.Stage
		}
		if firstMethod == "" && det.Method != "" {
			firstMethod = det.Method
		}
		if firstSubmissionState == "" && det.SubmissionState != "" {
			firstSubmissionState = det.SubmissionState
		}
		if firstTransport == "" {
			firstTransport = det.Transport
		}
		if firstHost == "" {
			firstHost = det.Host
		}
		if firstAttempts == nil {
			firstAttempts = det.Attempts
		}
		if firstLastFailure == "" {
			firstLastFailure = det.LastFailureReason
		}
		if firstDurationMs == nil {
			firstDurationMs = det.DurationMs
		}
		if firstTimeoutMs == nil {
			firstTimeoutMs = det.TimeoutMs
		}

		records = append(records, evidenceErrorRecord{
			Type:         "Error",
			Reason:       reason,
			Reasons:      det.Reasons,
			HTTPStatus:   httpStatus,
			ProviderCode: provCode,
			HasCause:     hasCause,
			HasErrors:    hasMulti,
		})
	}

	var precise []string
	for _, r := range allReasons {
		if r != "timeout" && r != "http-error" && r != "provider-rejected" && r != "invalid-response" {
			precise = append(precise, r)
		}
	}
	reasons := allReasons
	if len(precise) > 0 {
		reasons = precise
	}

	finalReason := "unknown"
	var finalReasons []string
	if len(reasons) > 1 {
		finalReason = "multiple-causes"
		finalReasons = reasons
	} else if len(reasons) == 1 {
		finalReason = reasons[0]
	}

	details := NormalizeWeixinDiagnosticDetails(DiagnosticDetails{
		Reason:            finalReason,
		Reasons:           finalReasons,
		HTTPStatus:        firstHTTPStatus,
		ProviderCode:      firstProviderCode,
		Method:            firstMethod,
		Transport:         firstTransport,
		Host:              firstHost,
		Attempts:          firstAttempts,
		LastFailureReason: firstLastFailure,
		Stage:             firstStage,
		SubmissionState:   firstSubmissionState,
		DurationMs:        firstDurationMs,
		TimeoutMs:         firstTimeoutMs,
		Truncated:         truncated,
	})
	return connectionEvidence{
		Chain:   chain,
		Errors:  records,
		Details: details,
	}
}

// DiagnosticContext 描述报告一次连接或生命周期错误时的上下文。
type DiagnosticContext struct {
	BotID             string
	AttemptID         string
	Operation         string
	Stage             string
	Resource          string
	Reason            string
	Code              string
	Rollback          string
	ParentReferenceID string
	Automatic         bool
	Warning           bool
	PublicError       *PublicError
}

type recentDiagnosticEntry struct {
	key         string
	timeMs      int64
	publicError *PublicError
	retries     int
	botID       string
}

// DiagnosticsOptions 配置微信诊断报告器。
type DiagnosticsOptions struct {
	Logger Logger
	Now    func() time.Time
}

// WeixinDiagnostics 负责微信连接与生命周期错误的归类、去重、参考号生成与日志落盘。
type WeixinDiagnostics struct {
	logger Logger
	now    func() time.Time

	mu     sync.Mutex
	recent []*recentDiagnosticEntry
}

// NewWeixinDiagnostics 创建微信连接诊断报告器（参考号前缀 WX-CONN）。
func NewWeixinDiagnostics(opts DiagnosticsOptions) *WeixinDiagnostics {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &WeixinDiagnostics{
		logger: ensureLogger(opts.Logger),
		now:    nowFn,
	}
}

func newDiagnosticRefID(prefix string) string {
	var buf [4]byte
	if _, err := rand.Read(buf[:]); err != nil {
		ms := uint32(time.Now().UnixNano())
		buf[0] = byte(ms >> 24)
		buf[1] = byte(ms >> 16)
		buf[2] = byte(ms >> 8)
		buf[3] = byte(ms)
	}
	return fmt.Sprintf("%s-%s", prefix, strings.ToUpper(hex.EncodeToString(buf[:])))
}

// Report 归类并记录一次错误，返回携带脱敏 PublicError 的 *ReportedError。
func (d *WeixinDiagnostics) Report(cause error, ctx DiagnosticContext) *ReportedError {
	var prior *ReportedError
	if cause != nil && errors.As(cause, &prior) && prior.PublicError != nil {
		return prior
	}

	evidence := extractConnectionEvidence(cause)

	var selectedCode string
	var staged *StageError
	var cfgErr *ConfigReadError
	for _, item := range evidence.Chain {
		if selectedCode == "" {
			c := singleErrorCode(item)
			if KnownWeixinErrorCode(c) {
				selectedCode = c
			}
		}
		if staged == nil {
			if se, ok := item.(*StageError); ok {
				staged = se
			}
		}
		if cfgErr == nil {
			if ce, ok := item.(*ConfigReadError); ok {
				cfgErr = ce
			}
		}
	}

	code := selectedCode
	if code == "" {
		if KnownWeixinErrorCode(ctx.Code) {
			code = ctx.Code
		} else {
			code = "weixin-operation-failed"
		}
	}

	defaults := weixinCodeStages[code]
	stage := ""
	if staged != nil && staged.Stage != "" {
		stage = staged.Stage
	} else if defaults.Stage != "" {
		stage = defaults.Stage
	} else if strings.HasPrefix(code, "harness-") {
		stage = "harness.check"
	} else if ctx.Stage != "" {
		stage = ctx.Stage
	} else if evidence.Details.Stage != "" {
		stage = evidence.Details.Stage
	} else {
		stage = OperationStage(ctx.Operation)
	}

	resource := ""
	if staged != nil && staged.Resource != "" {
		resource = staged.Resource
	} else if defaults.Resource != "" {
		resource = defaults.Resource
	} else if cfgErr != nil && cfgErr.Resource != "" {
		resource = cfgErr.Resource
	} else if ctx.Resource != "" {
		resource = ctx.Resource
	}

	file := ""
	if cfgErr != nil {
		switch cfgErr.Resource {
		case "account-config":
			file = "config.json"
		case "workspace-config":
			file = "workspaces.json"
		}
	}

	reason := evidence.Details.Reason
	if reason == "" || reason == "unknown" {
		if cfgErr != nil && cfgErr.Reason != "" {
			reason = cfgErr.Reason
		} else if ctx.Reason != "" {
			reason = ctx.Reason
		} else {
			reason = "unknown"
		}
	}

	rawDetails := evidence.Details
	rawDetails.Channel = "weixin"
	rawDetails.Operation = ctx.Operation
	rawDetails.Stage = stage
	rawDetails.Resource = resource
	rawDetails.Reason = reason
	rawDetails.Rollback = ctx.Rollback
	rawDetails.PluginVersion = weixinPluginVersion
	rawDetails.Platform = runtimePlatform()
	if file != "" {
		rawDetails.File = file
	}
	if cfgErr != nil {
		if cfgErr.Field != "" {
			rawDetails.Field = cfgErr.Field
		}
		if cfgErr.Issue != "" {
			rawDetails.Issue = cfgErr.Issue
		}
	}
	details := NormalizeWeixinDiagnosticDetails(rawDetails)

	var message string
	if code == "weixin-startup-config-invalid" && details.File != "" {
		message = fmt.Sprintf("微信配置格式错误：%s。请查看诊断详情，修复后重启 DSH。", details.File)
	} else if code == "http-error" {
		statusText := "?"
		if details.HTTPStatus > 0 {
			statusText = strconv.Itoa(details.HTTPStatus)
		}
		message = strings.ReplaceAll(weixinErrorMessages[code], "{status}", statusText)
	} else if tpl, ok := weixinErrorMessages[code]; ok {
		message = tpl
	} else {
		message = "微信操作发生未知错误。"
	}
	if ctx.PublicError != nil && ctx.PublicError.Message != "" && !KnownWeixinErrorCode(selectedCode) && ctx.PublicError.Code != "" {
		code = ctx.PublicError.Code
		message = ctx.PublicError.Message
	}

	hint := weixinHintFor(code, details)
	dedupeKeyBytes, _ := json.Marshal([]any{
		ctx.BotID, ctx.AttemptID, details.Operation, details.Stage, code,
		details.Reason, details.Reasons, details.HTTPStatus, details.ProviderCode,
		details.Resource, details.File, details.Field, details.Issue,
	})
	dedupeKey := string(dedupeKeyBytes)
	now := d.now()
	nowMs := now.UnixMilli()

	d.mu.Lock()
	var prev *recentDiagnosticEntry
	for _, entry := range d.recent {
		if entry.key == dedupeKey {
			prev = entry
			break
		}
	}
	if ctx.Automatic && prev != nil && nowMs-prev.timeMs < diagnosticDedupeWindow.Milliseconds() {
		prev.retries++
		cached := prev.publicError.Clone()
		d.mu.Unlock()
		return &ReportedError{
			Code:        cached.Code,
			Message:     cached.Message,
			PublicError: cached,
			Cause:       cause,
		}
	}
	var prevRetries int
	var prevRefID string
	if prev != nil && prev.retries > 0 && prev.publicError != nil && prev.publicError.Details != nil {
		prevRetries = prev.retries
		prevRefID = prev.publicError.Details.ReferenceID
	}

	details.ReferenceID = newDiagnosticRefID("WX-CONN")
	details.OccurredAt = now.UTC().Format("2006-01-02T15:04:05.000Z")
	details.Hint = hint

	pubErr := &PublicError{
		Code:    code,
		Message: message,
		Details: &details,
	}
	if ctx.Automatic {
		if prev != nil {
			prev.timeMs = nowMs
			prev.publicError = pubErr.Clone()
			prev.retries = 0
			prev.botID = ctx.BotID
		} else {
			if len(d.recent) >= diagnosticRecentLimit {
				d.recent = d.recent[1:]
			}
			d.recent = append(d.recent, &recentDiagnosticEntry{
				key:         dedupeKey,
				timeMs:      nowMs,
				publicError: pubErr.Clone(),
				retries:     0,
				botID:       ctx.BotID,
			})
		}
	}
	d.mu.Unlock()

	if prevRetries > 0 && prevRefID != "" {
		d.writeLog("warn", map[string]any{
			"event":       "connection-retries",
			"referenceId": prevRefID,
			"retries":     prevRetries,
		})
	}

	eventName := "connection-failure"
	level := "error"
	if ctx.Warning {
		eventName = "connection-warning"
		level = "warn"
	}
	logRecord := map[string]any{
		"event":       eventName,
		"code":        code,
		"channel":     details.Channel,
		"stage":       details.Stage,
		"reason":      details.Reason,
		"referenceId": details.ReferenceID,
		"occurredAt":  details.OccurredAt,
		"hint":        details.Hint,
		"errors":      evidence.Errors,
	}
	if details.Operation != "" {
		logRecord["operation"] = details.Operation
	}
	if details.Resource != "" {
		logRecord["resource"] = details.Resource
	}
	if details.HTTPStatus > 0 {
		logRecord["httpStatus"] = details.HTTPStatus
	}
	if details.ProviderCode != "" {
		logRecord["providerCode"] = details.ProviderCode
	}
	if referenceIDPattern.MatchString(ctx.ParentReferenceID) {
		logRecord["parentReferenceId"] = ctx.ParentReferenceID
	}
	d.writeLog(level, logRecord)

	return &ReportedError{
		Code:        pubErr.Code,
		Message:     pubErr.Message,
		PublicError: pubErr.Clone(),
		Cause:       cause,
	}
}

// Clear 清理指定 botID（未传则全部）的自动重试去重缓存，并输出累计重试日志。
func (d *WeixinDiagnostics) Clear(botID ...string) {
	filterBot := ""
	hasFilter := len(botID) > 0 && botID[0] != ""
	if hasFilter {
		filterBot = botID[0]
	}

	type retryFlush struct {
		refID   string
		retries int
	}
	var flushes []retryFlush

	d.mu.Lock()
	kept := d.recent[:0]
	for _, entry := range d.recent {
		if hasFilter && entry.botID != filterBot {
			kept = append(kept, entry)
			continue
		}
		if entry.retries > 0 && entry.publicError != nil && entry.publicError.Details != nil {
			flushes = append(flushes, retryFlush{
				refID:   entry.publicError.Details.ReferenceID,
				retries: entry.retries,
			})
		}
	}
	d.recent = kept
	d.mu.Unlock()

	for _, f := range flushes {
		d.writeLog("info", map[string]any{
			"event":       "connection-retries",
			"referenceId": f.refID,
			"retries":     f.retries,
		})
	}
}

// Outcome 在激活或删除回滚结束后更新已报告错误的回滚结论与提示语。
func (d *WeixinDiagnostics) Outcome(err error, rollback string) {
	if !inSet(allowedRollbacks, rollback) {
		return
	}
	var rep *ReportedError
	if err == nil || !errors.As(err, &rep) || rep.PublicError == nil || rep.PublicError.Details == nil {
		return
	}
	rep.PublicError.Details.Rollback = rollback
	if rollback == "succeeded" {
		rep.PublicError.Details.Hint = "操作未完成，已恢复之前的本机状态。请处理上述问题后重试。"
	} else {
		rep.PublicError.Details.Hint = "原账号状态尚未确认，请重新读取状态，并反馈诊断信息。"
	}
	d.writeLog("info", map[string]any{
		"event":       "connection-outcome",
		"referenceId": rep.PublicError.Details.ReferenceID,
		"rollback":    rollback,
	})
}

func (d *WeixinDiagnostics) writeLog(level string, record map[string]any) {
	raw, err := json.Marshal(record)
	if err != nil {
		return
	}
	line := "[dsh-weixin] " + string(raw)
	switch level {
	case "warn":
		d.logger.Warn(line)
	case "info":
		d.logger.Info(line)
	default:
		d.logger.Error(line)
	}
}

// ==================== 最近消息错误（与连接错误严格分离） ====================

var providerFailureMap = map[string]string{
	"AUTH":                         "MODEL_AUTH",
	"MISSING_CREDENTIAL":           "MODEL_AUTH",
	"INVALID_CREDENTIAL":           "MODEL_AUTH",
	"QUOTA":                        "MODEL_QUOTA",
	"RATE_LIMIT":                   "MODEL_RATE_LIMIT",
	"CONTEXT_WINDOW_EXCEEDED":      "MODEL_CONTEXT_LIMIT",
	"UNKNOWN_MODEL":                "MODEL_UNAVAILABLE",
	"NO_ADAPTER":                   "MODEL_UNAVAILABLE",
	"UNSUPPORTED_OPTION":           "MODEL_CONFIG",
	"UNSUPPORTED_REASONING_EFFORT": "MODEL_CONFIG",
	"TIMEOUT":                      "MODEL_TIMEOUT",
	"TRANSPORT":                    "MODEL_TRANSPORT",
	"SERVER":                       "MODEL_SERVICE",
	"STREAM_CLOSED":                "MODEL_STREAM",
	"MALFORMED_RESPONSE":           "MODEL_STREAM",
	"EMPTY_RESPONSE":               "MODEL_EMPTY_REPLY",
	"CONTENT_FILTER":               "MODEL_CONTENT_REJECTED",
	"UNSUPPORTED_CONTENT":          "MODEL_CONFIG",
}

var messageFailureCopy = map[string]string{
	"HARNESS_INTERACTION_TIMEOUT": "与 DSH 的交互通道在 30 秒内未就绪，本条消息尚未提交执行。请稍后重试。",
	"HARNESS_CONNECT":             "无法连接处理服务，消息尚未提交。请确认 DeepSeek Harness 正在运行后重试。",
	"HARNESS_TIMEOUT":             "处理服务响应超时，消息尚未开始处理。请稍后重试。",
	"HARNESS_RESULT_UNCERTAIN":    "暂时无法确认任务状态，任务可能已经开始。请先等待或发送 /stop，不要立即重复提交。",
	"HARNESS_ACCESS":              "处理服务拒绝了机器人连接。请管理员检查 Harness 地址、代理或访问配置后重试。",
	"HARNESS_PROTOCOL":            "机器人与 DeepSeek Harness 的接口不兼容。请管理员检查 Harness 地址并更新相关版本。",
	"HARNESS_SERVICE":             "DeepSeek Harness 暂时无法完成请求，请稍后重试。",
	"MODEL_REPLY_TIMEOUT":         "等待模型回复超时，任务可能仍在运行。请先等待或发送 /stop，不要立即重复提交。",
	"MODEL_AUTH":                  "模型凭据缺失或已失效。请管理员检查模型配置后重试。",
	"MODEL_QUOTA":                 "模型额度或余额不足，本次任务未完成。请管理员补充额度或切换模型后重试。",
	"MODEL_RATE_LIMIT":            "模型服务正在限流，本次任务未完成。请稍后重试。",
	"MODEL_CONTEXT_LIMIT":         "当前会话内容超过模型上下文上限。请发送 /compact 或 /new 后重试。",
	"MODEL_UNAVAILABLE":           "当前模型不存在或不支持所选配置。请发送 /models，再用 /model <序号> 为当前聊天重新选择。若要修改后续新会话的默认模型，请到 DSH 设置 → IM机器人 → 对应机器人卡片修改。",
	"MODEL_CONFIG":                "当前模型不支持这类内容或所选配置。请调整内容、模型或推理等级后重试。",
	"MODEL_TIMEOUT":               "模型服务响应超时，本次任务未完成。请稍后重试。",
	"MODEL_TRANSPORT":             "暂时无法连接模型服务，本次任务未完成。请稍后重试。",
	"MODEL_SERVICE":               "模型服务暂时异常，本次任务未完成。请稍后重试。",
	"MODEL_STREAM":                "模型回复中断或格式异常，本次任务未完成。请重试。",
	"MODEL_EMPTY_REPLY":           "模型没有返回可显示的内容。请重试；若持续发生，请切换模型。",
	"MODEL_CONTENT_REJECTED":      "模型拒绝处理当前内容。请调整问题内容后重试。",
	"MODEL_OUTPUT_LIMIT":          "模型达到输出长度上限，但没有生成可显示的结果。请缩小任务范围后重试。",
	"TURN_BLOCKED":                "本轮处理被阻止，未能完成。请在 DSH 中查看会话状态和相关提示。",
	"TURN_INTERRUPTED":            "任务被意外中断，本次未完成。请重试。",
	"SESSION_NOT_FOUND":           "当前会话已不存在。请发送 /new 创建新会话后重试。",
	"SESSION_UNREADABLE":          "当前会话日志已损坏，无法继续读取。请先到 DSH 查看任务状态，再发送 /new 创建新会话；原会话记录会保留。",
	"SESSION_ARCHIVED":            "当前会话已归档，无法继续处理。有命令权限时可发送 /new 创建新会话；否则请联系管理员在 DSH 中取消归档，或为你开启命令权限。",
	"SESSION_BUSY":                "当前会话仍在处理上一项任务。请等待完成，或发送 /stop 后重试。",
	"SESSION_STALE":               "工作区或会话状态刚刚发生变化。请重新发送这条消息。",
	"WORKSPACE_UNAVAILABLE":       "当前工作区不存在或暂不可用。请重新选择工作区后重试。",
	"PRESET_UNAVAILABLE":          "当前 Agent Preset 无法使用。请发送 /presetlist 查看可用项，使用 /preset <序号或 ID> 重新选择，再发送 /new 创建新会话后重试。如需继续原会话，请联系管理员恢复原 Preset。",
	"CHANNEL_PERMISSION":          "回复已经生成，但机器人没有发送权限。请联系管理员检查渠道权限或重新绑定机器人。",
	"CHANNEL_RATE_LIMIT":          "回复已经生成，但当前渠道正在限流，暂时无法发送。请稍后重试。",
	"CHANNEL_DELIVERY_UNCERTAIN":  "回复发送结果未能确认。请先检查聊天内是否已经收到，不要立即重复提交。",
	"CHANNEL_DELIVERY":            "回复已经生成，但当前渠道暂时无法发送。请稍后重试。",
	"INPUT_INVALID":               "当前消息包含无法处理的图片或文件。请调整后重新发送。",
	"REQUEST_TIMEOUT":             "请求超时，当前操作结果尚未确认。请先检查任务状态或聊天记录，不要立即重复提交。",
	"NETWORK_ERROR":               "网络请求失败，当前操作结果尚未确认。请先检查任务状态或聊天记录，不要立即重复提交。",
	"INTERNAL_UNKNOWN":            "任务未完成，暂时无法确定原因。请重试；若持续发生，请将参考号提供给管理员。",
}

// MessageFailure 表示账号最近一次消息收发或会话处理失败（区别于账号级连接错误）。
type MessageFailure struct {
	Code        string             `json:"code"`
	Reason      string             `json:"reason"`
	Message     string             `json:"message"`
	ReferenceID string             `json:"referenceId"`
	At          int64              `json:"at"`
	Details     *DiagnosticDetails `json:"details,omitempty"`
}

func (f *MessageFailure) Clone() *MessageFailure {
	if f == nil {
		return nil
	}
	cp := *f
	if f.Details != nil {
		det := f.Details.Clone()
		cp.Details = &det
	}
	return &cp
}

// MessageFailureOptions 配置 ClassifyMessageFailure 的可选覆盖参数。
type MessageFailureOptions struct {
	UserMessage string
	Reason      string
	ReferenceID string
	At          int64
}

// CreateFailureReferenceID 生成形如 MF-XXXXXXXX 的消息失败参考号。
func CreateFailureReferenceID() string {
	return newDiagnosticRefID("MF")
}

func safeFailureReason(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !safeFailureReasonPattern.MatchString(s) {
		return ""
	}
	s = strings.ToUpper(s)
	s = strings.ReplaceAll(s, "-", "_")
	s = strings.ReplaceAll(s, "/", "_")
	return s
}

func classifyFailureCode(err error, details DiagnosticDetails) string {
	code := extractErrorCode(err)
	if code == "harness-turn-failed" {
		prov := strings.ToUpper(strings.TrimSpace(details.ProviderCode))
		if mapped, ok := providerFailureMap[prov]; ok {
			return mapped
		}
	}
	if code == "harness-interaction-timeout" {
		return "HARNESS_INTERACTION_TIMEOUT"
	}

	var method string
	if ce, ok := err.(*CodedError); ok {
		method = ce.Method
	}
	uncertain := false
	if details.SubmissionState == "" {
		uncertain = method == "session.prompt" || method == "session.history"
	} else {
		uncertain = details.SubmissionState != "not-submitted"
	}

	switch code {
	case "harness-connect-failed":
		if uncertain {
			return "HARNESS_RESULT_UNCERTAIN"
		}
		return "HARNESS_CONNECT"
	case "harness-timeout":
		if uncertain {
			return "HARNESS_RESULT_UNCERTAIN"
		}
		return "HARNESS_TIMEOUT"
	case "harness-reply-timeout":
		return "MODEL_REPLY_TIMEOUT"
	case "harness-auth-required", "harness-proxy-auth-required", "harness-loopback-forbidden", "harness-host-untrusted", "harness-request-forbidden":
		return "HARNESS_ACCESS"
	case "harness-api-not-found", "harness-response-invalid", "gateway/input-invalid":
		return "HARNESS_PROTOCOL"
	case "harness-turn-failed":
		return "INTERNAL_UNKNOWN"
	case "harness-http-failed", "harness-rpc-rejected":
		return "HARNESS_SERVICE"
	case "model-unavailable", "session/model-unavailable":
		return "MODEL_UNAVAILABLE"
	case "model-empty-response":
		return "MODEL_EMPTY_REPLY"
	case "model-max-tokens":
		return "MODEL_OUTPUT_LIMIT"
	case "turn-blocked":
		return "TURN_BLOCKED"
	case "turn-interrupted", "turn-aborted":
		return "TURN_INTERRUPTED"
	case "session-not-found", "session/not-found":
		return "SESSION_NOT_FOUND"
	case "session-unreadable":
		return "SESSION_UNREADABLE"
	case "session-archived":
		return "SESSION_ARCHIVED"
	case "agent-busy":
		return "SESSION_BUSY"
	case "workspace-session-stale":
		return "SESSION_STALE"
	}
	if strings.HasPrefix(code, "workspace-") {
		return "WORKSPACE_UNAVAILABLE"
	}
	if strings.HasPrefix(code, "agent-preset-") || strings.HasPrefix(code, "agent-preset/") {
		return "PRESET_UNAVAILABLE"
	}
	if strings.HasPrefix(code, "image-") || strings.HasPrefix(code, "inbound-file-") || code == "attachment-error" {
		return "INPUT_INVALID"
	}

	status := details.HTTPStatus
	if status == 0 {
		status = api.ErrorStatus(err)
	}
	if status == 401 || status == 403 ||
		code == "channel-permission" || code == "permission-required" ||
		code == "artifact-permission-required" || code == "forbidden" || code == "stale-token" {
		return "CHANNEL_PERMISSION"
	}
	if status == 429 || code == "channel-rate-limit" || code == "rate-limited" || code == "artifact-rate-limited" {
		return "CHANNEL_RATE_LIMIT"
	}
	if code == "channel-delivery-uncertain" || code == "delivery-uncertain" || code == "artifact-delivery-uncertain" {
		return "CHANNEL_DELIVERY_UNCERTAIN"
	}
	if code == "channel-delivery-failed" || strings.HasPrefix(code, "artifact-") || code == "network-error" {
		return "CHANNEL_DELIVERY"
	}
	return "INTERNAL_UNKNOWN"
}

func classifyTransportFailureCode(err error, details DiagnosticDetails) string {
	if errors.Is(err, context.Canceled) || extractErrorCode(err) == "cancelled" {
		return "INTERNAL_UNKNOWN"
	}
	reasons := []string{details.Reason}
	if details.Reason == "multiple-causes" {
		reasons = details.Reasons
	}
	if len(reasons) == 0 {
		return "INTERNAL_UNKNOWN"
	}
	isTimeout := func(r string) bool {
		return r == "timeout" || r == "ETIMEDOUT" || strings.HasSuffix(r, "_TIMEOUT")
	}
	allTimeout := true
	for _, r := range reasons {
		if !isTimeout(r) {
			allTimeout = false
			break
		}
	}
	if allTimeout {
		return "REQUEST_TIMEOUT"
	}
	isNetwork := func(r string) bool {
		if isTimeout(r) {
			return true
		}
		switch r {
		case "ENOTFOUND", "EAI_AGAIN", "ECONNREFUSED", "ECONNRESET", "EPIPE", "UND_ERR_SOCKET",
			"ENETUNREACH", "EHOSTUNREACH", "ERR_NETWORK_ACCESS_DENIED", "ERR_PROXY_CONNECTION_FAILED":
			return true
		}
		return certReasonPattern.MatchString(r)
	}
	for _, r := range reasons {
		if !isNetwork(r) {
			return "INTERNAL_UNKNOWN"
		}
	}
	return "NETWORK_ERROR"
}

// ClassifyMessageFailure 将消息收发或会话轮次异常归类为可展示的最近消息错误。
func ClassifyMessageFailure(err error, opts MessageFailureOptions) *MessageFailure {
	safeReason := safeFailureReason(opts.Reason)
	details := extractConnectionEvidence(err).Details
	classified := classifyFailureCode(err, details)
	businessCode := classified
	if classified == "INTERNAL_UNKNOWN" && safeReason != "" && strings.TrimSpace(opts.UserMessage) != "" {
		businessCode = "INPUT_INVALID"
	}
	code := businessCode
	if businessCode == "INTERNAL_UNKNOWN" {
		code = classifyTransportFailureCode(err, details)
	}
	if code == "REQUEST_TIMEOUT" || code == "NETWORK_ERROR" {
		details.Hint = ConnectionHint(details)
	}
	if details.Stage != "" || details.SubmissionState != "" {
		details.PluginVersion = weixinPluginVersion
		details.Platform = runtimePlatform()
	}

	message := messageFailureCopy[code]
	if code == "HARNESS_RESULT_UNCERTAIN" && extractErrorCode(err) == "harness-timeout" && details.Stage == "prompt.submit" {
		message = promptSubmitUnconfirmedText
	}
	if code == "INTERNAL_UNKNOWN" || code == "REQUEST_TIMEOUT" || code == "NETWORK_ERROR" {
		if details.SubmissionState == "not-submitted" {
			switch code {
			case "REQUEST_TIMEOUT":
				message = "消息提交前的操作超时，本条消息尚未提交执行。请稍后重试。"
			case "NETWORK_ERROR":
				message = "消息提交前的网络请求失败，本条消息尚未提交执行。请检查连接后重试。"
			default:
				message = "消息在提交前处理失败，尚未提交执行。请重试；若持续发生，请将参考号提供给管理员。"
			}
		} else if details.SubmissionState != "" {
			message = "消息已尝试提交，但任务结果尚未确认。请先到 DSH 查看状态，不要立即重复提交；若持续发生，请将参考号提供给管理员。"
		}
	}

	finalMsg := strings.TrimSpace(opts.UserMessage)
	if finalMsg == "" {
		finalMsg = message
	}

	reason := safeReason
	if reason == "" {
		reason = safeFailureReason(extractErrorCode(err))
	}
	if reason == "" {
		reason = code
	}

	refID := opts.ReferenceID
	if !safeFailureRefPattern.MatchString(refID) {
		refID = CreateFailureReferenceID()
	}
	at := opts.At
	if at <= 0 {
		at = time.Now().UnixMilli()
	}

	var detPtr *DiagnosticDetails
	if code == "INTERNAL_UNKNOWN" || (details.Reason != "" && details.Reason != "unknown") ||
		details.HTTPStatus > 0 || details.ProviderCode != "" || details.Method != "" ||
		details.Stage != "" || details.SubmissionState != "" {
		detCopy := NormalizeWeixinDiagnosticDetails(details)
		if !detCopy.IsZero() {
			detPtr = &detCopy
		}
	}

	return &MessageFailure{
		Code:        code,
		Reason:      reason,
		Message:     finalMsg,
		ReferenceID: refID,
		At:          at,
		Details:     detPtr,
	}
}

// MessageFailureText 生成带错误码与参考号的微信用户可见提示文本。
func MessageFailureText(f *MessageFailure) string {
	if f == nil {
		return ""
	}
	return fmt.Sprintf("%s\n\n错误码：%s；参考号：%s", f.Message, f.Code, f.ReferenceID)
}

// ChannelDeliveryFailure 将渠道下发错误包装为带 message.send 阶段的投递分类错误。
func ChannelDeliveryFailure(err error, uncertain bool) error {
	status := singleHTTPStatus(err)
	if status == 0 {
		status = api.ErrorStatus(err)
	}
	code := "channel-delivery-failed"
	switch {
	case status == 401 || status == 403:
		code = "channel-permission"
	case status == 429:
		code = "channel-rate-limit"
	case uncertain:
		code = "channel-delivery-uncertain"
	}
	return &CodedError{
		Code:         code,
		Message:      "Channel message delivery failed",
		Status:       status,
		ProviderCode: api.ErrorProviderCode(err),
		Details:      &DiagnosticDetails{Stage: "message.send"},
		Cause:        err,
	}
}

// PublicMessageFailure 清洗并截断最近消息错误以安全暴露给管理状态快照。
func PublicMessageFailure(value *MessageFailure) *MessageFailure {
	if value == nil || value.Code == "" || value.Reason == "" || value.Message == "" || value.ReferenceID == "" || value.At <= 0 {
		return nil
	}
	out := &MessageFailure{
		Code:        truncateRunes(value.Code, 64),
		Reason:      truncateRunes(value.Reason, 64),
		Message:     truncateRunes(value.Message, 500),
		ReferenceID: truncateRunes(value.ReferenceID, 40),
		At:          value.At,
	}
	if value.Details != nil {
		raw := *value.Details
		if raw.ReferenceID == "" {
			raw.ReferenceID = value.ReferenceID
		}
		norm := NormalizeWeixinDiagnosticDetails(raw)
		if !norm.IsZero() {
			out.Details = &norm
		}
	}
	return out
}

// SendDiagnosticParams 描述构造微信文本发送诊断串的上下文。
type SendDiagnosticParams struct {
	BaseURL         string
	Text            string
	Chunk           string
	ChunkIndex      int
	ChunkCount      int
	MaxMessageChars int
	ContextToken    string
	RunID           string
}

type sendWrappedError struct {
	Code         string
	Status       int
	ProviderCode string
	Diagnostic   string
	Cause        error
}

func (e *sendWrappedError) Error() string {
	return fmt.Sprintf("Weixin text delivery failed (%s)", e.Diagnostic)
}

func (e *sendWrappedError) Unwrap() error {
	return e.Cause
}

func safeDiagnosticToken(raw string) string {
	token := strings.TrimSpace(raw)
	if token != "" && safeDiagTokenPattern.MatchString(token) {
		return token
	}
	return "-"
}

func weixinAPIHost(baseURL string) string {
	u, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || u.Hostname() == "" {
		return "-"
	}
	return safeDiagnosticToken(strings.ToLower(u.Hostname()))
}

// WeixinSendError 对齐 weixin-bridge.mjs 的 weixinSendError，附加脱敏的分段与协议诊断串。
func WeixinSendError(err error, params SendDiagnosticParams) error {
	status := api.ErrorStatus(err)
	errCode := extractErrorCode(err)
	provCode := safeDiagnosticToken(api.ErrorProviderCode(err))

	httpField := "-"
	if status > 0 {
		httpField = strconv.Itoa(status)
	} else if errCode == "send-rejected" {
		httpField = "2xx"
	}

	hasCtxToken := "no"
	if params.ContextToken != "" {
		hasCtxToken = "yes"
	}
	hasRunID := "no"
	if params.RunID != "" {
		hasRunID = "yes"
	}

	chunkRunes := len([]rune(params.Chunk))
	totalRunes := len([]rune(params.Text))
	causeToken := safeDiagnosticToken(errCode)

	diag := strings.Join([]string{
		"endpoint=sendmessage",
		"host=" + weixinAPIHost(params.BaseURL),
		fmt.Sprintf("chunk=%d/%d", params.ChunkIndex+1, params.ChunkCount),
		fmt.Sprintf("chunkChars=%d", chunkRunes),
		fmt.Sprintf("chunkUtf8Bytes=%d", len(params.Chunk)),
		fmt.Sprintf("totalChars=%d", totalRunes),
		fmt.Sprintf("totalUtf8Bytes=%d", len(params.Text)),
		fmt.Sprintf("limitChars=%d", params.MaxMessageChars),
		"contextToken=" + hasCtxToken,
		"runId=" + hasRunID,
		"http=" + httpField,
		"provider=" + provCode,
		"cause=" + causeToken,
	}, " ")

	wrappedCode := causeToken
	if wrappedCode == "-" {
		wrappedCode = "weixin-send-failed"
	}
	finalProv := ""
	if provCode != "-" {
		finalProv = provCode
	}
	return &sendWrappedError{
		Code:         wrappedCode,
		Status:       status,
		ProviderCode: finalProv,
		Diagnostic:   diag,
		Cause:        err,
	}
}

// WeixinSendFailureOptions 提取发送包装错误中的诊断串与 -2 提示，供 ClassifyMessageFailure 使用。
func WeixinSendFailureOptions(err error, proactive bool) MessageFailureOptions {
	curr := err
	for depth := 0; curr != nil && depth < 5; depth++ {
		if sw, ok := curr.(*sendWrappedError); ok && sw.Diagnostic != "" {
			var lines []string
			if proactive {
				lines = append(lines, "微信主动消息发送失败。长轮询在线不代表消息可以发送。")
			} else {
				lines = append(lines, "回复已经生成，但微信发送失败，可能只收到部分内容。请将下面的诊断信息完整反馈给管理员。")
			}
			if sw.ProviderCode == "-2" {
				lines = append(lines, "iLink 拒绝发送，可能涉及会话有效期、发送额度或消息内容。可让接收者发一条消息后重试；不要通过反复发送心跳尝试续期。")
			}
			lines = append(lines, "微信发送诊断："+sw.Diagnostic)
			return MessageFailureOptions{
				Reason:      "weixin-send-failed",
				UserMessage: strings.Join(lines, "\n"),
			}
		}
		curr = errors.Unwrap(curr)
	}
	return MessageFailureOptions{}
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}
