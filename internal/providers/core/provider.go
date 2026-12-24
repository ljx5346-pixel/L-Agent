// Package core 提供渠道中心核心框架：统一渠道接口、账号池与租约调度、
// 静默续期调度器、验证码池、TTL 缓存与渠道注册中心。
//
// 本包只依赖标准库、internal/llm 与 internal/store，不依赖 internal/core、
// internal/daemon 或 internal/desktop。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）。
package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 本轮支持的 6 家渠道标识，按界面缺省卡片顺序排列。
const (
	ProviderWorkbuddy = "workbuddy"
	ProviderBuddy     = "buddy"
	ProviderQwenwork  = "qwenwork"
	ProviderTrae      = "trae"
	ProviderCodearts  = "codearts"
	ProviderRaccoon   = "raccoon"
)

// supportedProviders 按缺省卡片顺序列出本轮 6 家渠道。
var supportedProviders = []string{
	ProviderWorkbuddy,
	ProviderBuddy,
	ProviderQwenwork,
	ProviderTrae,
	ProviderCodearts,
	ProviderRaccoon,
}

// defaultDisplayNames 为 6 家渠道提供缺省中文/品牌展示名，注册表无实例时作兜底。
var defaultDisplayNames = map[string]string{
	ProviderWorkbuddy: "WorkBuddy",
	ProviderBuddy:     "CodeBuddy",
	ProviderQwenwork:  "千问办公",
	ProviderTrae:      "TRAE",
	ProviderCodearts:  "CodeArts",
	ProviderRaccoon:   "小浣熊",
}

// SupportedProviders 返回本轮支持的 6 家渠道标识副本。
func SupportedProviders() []string {
	out := make([]string, len(supportedProviders))
	copy(out, supportedProviders)
	return out
}

// IsSupportedProvider 判断渠道标识是否在本轮 6 家供应商范围内。
func IsSupportedProvider(provider string) bool {
	return slices.Contains(supportedProviders, provider)
}

// DefaultDisplayName 返回渠道缺省展示名；未知标识原样返回。
func DefaultDisplayName(provider string) string {
	if name, ok := defaultDisplayNames[provider]; ok {
		return name
	}
	return provider
}

// 账号状态常量；对齐 store.AccountStatus* 并扩展终态重登与永久锁定态。
const (
	AccountStatusOK             = store.AccountStatusOK
	AccountStatusExpired        = store.AccountStatusExpired
	AccountStatusInvalid        = store.AccountStatusInvalid
	AccountStatusDisabled       = store.AccountStatusDisabled
	AccountStatusRefreshing     = store.AccountStatusRefreshing
	AccountStatusReauthRequired = "reauth_required"
	AccountStatusLocked         = "locked"
)

// 续期与活动日志的动作及结果取值，写入 store.ProviderRepo 的 refresh_logs。
const (
	ActionRefresh    = "refresh"
	ActionProbe      = "probe"
	ActionSwitch     = "switch"
	ActionLogin      = "login"
	ActionMigrate    = "migrate"
	ActionCheckin    = "checkin"
	ActionOnboarding = "onboarding"

	LogStatusOK      = "ok"
	LogStatusFailed  = "failed"
	LogStatusSkipped = "skipped"
)

// Credential 表示解密后的账号凭据 JSON 原文，由各渠道适配器自行编解码与校验形状。
type Credential = json.RawMessage

// UnmarshalCredential 把凭据 JSON 反序列化为目标结构体。
func UnmarshalCredential[T any](cred Credential) (T, error) {
	var out T
	if len(cred) == 0 {
		return out, errors.New("凭据内容为空")
	}
	if err := json.Unmarshal(cred, &out); err != nil {
		return out, fmt.Errorf("解析凭据失败: %w", err)
	}
	return out, nil
}

// MarshalCredential 把渠道凭据结构体编码为 JSON 字节。
func MarshalCredential(v any) (Credential, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("编码凭据失败: %w", err)
	}
	return Credential(raw), nil
}

// ProgressFunc 用于登录流程向调用方推送步骤化进度事件。
type ProgressFunc func(progress LoginProgress)

// Provider 是所有渠道适配器必须实现的统一接口。
// 6 家渠道包各自实现本接口，渠道之间互不引用。
type Provider interface {
	// ID 返回渠道唯一标识，如 workbuddy、buddy、qwenwork、trae、codearts、raccoon。
	ID() string
	// DisplayName 返回用于界面展示的渠道名称。
	DisplayName() string
	// Login 执行交互式登录流程，经 onProgress 推送步骤事件，成功后返回凭据与账号信息。
	Login(ctx context.Context, onProgress ProgressFunc) (*LoginResult, error)
	// Refresh 使用既有账号与凭据执行静默续期，返回更新后的凭据与到期时间。
	Refresh(ctx context.Context, acc store.ProviderAccount, cred Credential) (*RefreshResult, error)
	// ProbeQuota 探测指定账号当前额度与可用状态。
	ProbeQuota(ctx context.Context, acc store.ProviderAccount, cred Credential) (*QuotaInfo, error)
	// ListModels 返回指定账号可访问的模型目录。
	ListModels(ctx context.Context, acc store.ProviderAccount, cred Credential) ([]ModelInfo, error)
	// Stream 使用指定账号凭据发起一次流式对话请求。
	Stream(ctx context.Context, acc store.ProviderAccount, cred Credential, req llm.ChatRequest) (llm.Stream, error)
}

type CheckinResult struct {
	Claimed        bool    `json:"claimed"`
	AlreadyClaimed bool    `json:"alreadyClaimed"`
	Amount         float64 `json:"amount"`
	Unit           string  `json:"unit"`
	Message        string  `json:"message"`
}

type CheckinProvider interface {
	DailyCheckin(ctx context.Context, acc store.ProviderAccount, cred Credential) (*CheckinResult, error)
}

func SupportsDailyCheckin(providerID string) bool {
	switch providerID {
	case ProviderCodearts, ProviderBuddy, ProviderWorkbuddy, ProviderTrae, ProviderRaccoon:
		return true
	default:
		return false
	}
}

// OnboardingResult 是一次性新手/登录奖励的领取结果。
type OnboardingResult struct {
	Claimed        bool    `json:"claimed"`
	AlreadyClaimed bool    `json:"alreadyClaimed"`
	Amount         float64 `json:"amount"`
	Unit           string  `json:"unit"`
	Message        string  `json:"message"`
}

// OnboardingProvider 表示渠道支持领取一次性新手/登录奖励。
type OnboardingProvider interface {
	ClaimOnboarding(ctx context.Context, acc store.ProviderAccount, cred Credential) (*OnboardingResult, error)
}

// SupportsOnboarding 判断渠道是否支持领取一次性新手/登录奖励。
func SupportsOnboarding(providerID string) bool {
	return providerID == ProviderRaccoon
}

// SupportsPermanentLock 判断渠道是否支持「锁定永久积分」保护。
func SupportsPermanentLock(providerID string) bool {
	switch providerID {
	case ProviderBuddy, ProviderWorkbuddy, ProviderQwenwork, ProviderTrae:
		return true
	default:
		return false
	}
}

// LoginProgress 与 internal/api 的 provider.login 事件字段对齐，用于推送登录步骤。
type LoginProgress struct {
	Step         int    `json:"step"`
	Message      string `json:"message"`
	VerifyURL    string `json:"verifyUrl,omitempty"`
	UserCode     string `json:"userCode,omitempty"`
	QRData       string `json:"qrData,omitempty"`
	Done         bool   `json:"done"`
	Error        string `json:"error,omitempty"`
	FriendlyHint string `json:"friendlyHint,omitempty"`
}

// LoginResult 是 Provider.Login 成功后的产出，由注册中心落盘凭据与元数据。
type LoginResult struct {
	// AccountID 为空时由账号池生成或沿用重登目标账号 ID。
	AccountID   string          `json:"accountId,omitempty"`
	Nickname    string          `json:"nickname,omitempty"`
	Credential  Credential      `json:"-"`
	Refreshable bool            `json:"refreshable"`
	ExpiresAt   int64           `json:"expiresAt,omitempty"`
	Quota       *QuotaInfo      `json:"quota,omitempty"`
	Meta        json.RawMessage `json:"meta,omitempty"`
}

// RefreshResult 是 Provider.Refresh 成功后的产出。
type RefreshResult struct {
	// Credential 为空时保留原凭据文件不变；非空时覆盖写入 DPAPI 密文。
	Credential  Credential      `json:"-"`
	Refreshable *bool           `json:"refreshable,omitempty"`
	ExpiresAt   int64           `json:"expiresAt,omitempty"`
	Nickname    string          `json:"nickname,omitempty"`
	Quota       *QuotaInfo      `json:"quota,omitempty"`
	Meta        json.RawMessage `json:"meta,omitempty"`
}

// BalanceTier 描述账号当前余额所处的分档，供选号排序与永久积分保护使用。
type BalanceTier string

const (
	BalanceTierUnknown   BalanceTier = ""
	BalanceTierDaily     BalanceTier = "daily"
	BalanceTierExpiring  BalanceTier = "expiring"
	BalanceTierPermanent BalanceTier = "permanent"
	BalanceTierFree      BalanceTier = "free"
	BalanceTierExhausted BalanceTier = "exhausted"
)

// QuotaInfo 描述单个账号的额度快照与余额分档信息。
type QuotaInfo struct {
	Remaining        float64         `json:"remaining"`
	Total            float64         `json:"total"`
	Percent          float64         `json:"percent"`
	Unit             string          `json:"unit,omitempty"`
	Unknown          bool            `json:"unknown,omitempty"`
	ResetAt          int64           `json:"resetAt,omitempty"`
	Tier             BalanceTier     `json:"tier,omitempty"`
	ExpiringBalance  float64         `json:"expiringBalance,omitempty"`
	ExpiringAt       int64           `json:"expiringAt,omitempty"`
	LongTermBalance  float64         `json:"longTermBalance,omitempty"`
	PermanentBalance float64         `json:"permanentBalance,omitempty"`
	DailyBalance     float64         `json:"dailyBalance,omitempty"`
	UpdatedAt        int64           `json:"updatedAt,omitempty"`
	Packages         []QuotaPackage  `json:"packages,omitempty"`
	Extra            json.RawMessage `json:"extra,omitempty"`
}

// QuotaPackage 是资源包的原始明细，供界面悬停展示与选号动态重算使用。
type QuotaPackage struct {
	Name      string  `json:"name"`
	Remaining float64 `json:"remaining"`
	Total     float64 `json:"total,omitempty"`
	Used      float64 `json:"used,omitempty"`
	Active    bool    `json:"active"`
	ExpiresAt int64   `json:"expiresAt,omitempty"`
}

// Normalize 计算缺省的百分比与余额分档，保证写入与展示口径一致。
func (q *QuotaInfo) Normalize(nowMs int64) {
	if q == nil {
		return
	}
	if q.UpdatedAt == 0 {
		q.UpdatedAt = nowMs
	}
	if !q.Unknown && q.Total > 0 && q.Percent == 0 && q.Remaining >= 0 {
		pct := (q.Remaining / q.Total) * 100
		if pct > 100 {
			pct = 100
		}
		if pct < 0 {
			pct = 0
		}
		q.Percent = pct
	}
	if q.Tier == BalanceTierUnknown && !q.Unknown {
		switch {
		case q.DailyBalance > 0:
			q.Tier = BalanceTierDaily
		case q.ExpiringBalance > 0:
			q.Tier = BalanceTierExpiring
		case q.PermanentBalance > 0:
			q.Tier = BalanceTierPermanent
		case q.LongTermBalance > 0:
			q.Tier = BalanceTierPermanent
		case q.Total > 0 && q.Remaining <= 0:
			q.Tier = BalanceTierExhausted
		}
	}
}

// ModelInfo 描述渠道提供的一个可用模型。
type ModelInfo struct {
	ID                string   `json:"id"`
	DisplayName       string   `json:"displayName,omitempty"`
	Provider          string   `json:"provider,omitempty"`
	InputModalities   []string `json:"inputModalities,omitempty"`
	Free              bool     `json:"free,omitempty"`
	ContextWindow     int      `json:"contextWindow,omitempty"`
	MaxOutputTokens   int      `json:"maxOutputTokens,omitempty"`
	SupportsTools     bool     `json:"supportsTools,omitempty"`
	SupportsReasoning bool     `json:"supportsReasoning,omitempty"`
	// ReasoningEfforts 是模型声明支持的真实思考档位 id；为空表示未知。
	ReasoningEfforts []string `json:"reasoningEfforts,omitempty"`
	// DefaultReasoningEffort 是模型声明的默认思考档位；为空表示交给上游默认。
	DefaultReasoningEffort string `json:"defaultReasoningEffort,omitempty"`
}

// 渠道标准错误哨兵，使用 errors.Is 判定错误类别。
var (
	// ErrRateLimited 表示上游返回频率或并发限流，可结合 RetryAfter / ResetAt 冷却重试。
	ErrRateLimited = errors.New("渠道请求触发限流")
	// ErrAuthExpired 表示凭据或 refresh_token 已失效，需要重新登录。
	ErrAuthExpired = errors.New("账号凭据已失效")
	// ErrQuotaExhausted 表示账号额度已耗尽。
	ErrQuotaExhausted = errors.New("账号额度已耗尽")
	// ErrAccountLocked 表示账号被风控或人工永久锁定，不再参与自动选号。
	ErrAccountLocked = errors.New("账号已被锁定")
	// ErrTransientNetwork 表示临时网络、TLS、超时或上游 5xx 故障，可退避重试。
	ErrTransientNetwork = errors.New("临时网络或上游服务异常")
	// ErrProviderNotFound 表示请求的渠道未注册或不受支持。
	ErrProviderNotFound = errors.New("渠道不存在")
	// ErrAccountNotFound 表示目标账号不存在。
	ErrAccountNotFound = errors.New("账号不存在")
	// ErrNoAvailableAccount 表示当前渠道没有可参与调度的健康账号。
	ErrNoAvailableAccount = errors.New("暂无可用账号")
	// ErrLoginInProgress 表示同一渠道或账号已有进行中的登录会话。
	ErrLoginInProgress = errors.New("已有登录流程正在进行")
	// ErrPermanentLocked 表示渠道已开启永久积分锁定，拒绝消耗永久积分。
	ErrPermanentLocked = errors.New("永久积分已锁定")
)

// ProviderError 承载渠道标准错误类别、上游状态信息与面向用户的中文友好提示。
type ProviderError struct {
	Kind         error
	Provider     string
	AccountID    string
	ModelID      string
	StatusCode   int
	OAuthError   string
	Transport    bool
	RetryAfter   time.Duration
	ResetAt      int64
	Message      string
	FriendlyHint string
	Cause        error
}

func (e *ProviderError) Error() string {
	if e == nil {
		return "<nil>"
	}
	var parts []string
	if e.Provider != "" {
		parts = append(parts, e.Provider)
	}
	if e.Message != "" {
		parts = append(parts, e.Message)
	} else if e.Kind != nil {
		parts = append(parts, e.Kind.Error())
	}
	if e.Cause != nil && (e.Message == "" || !strings.Contains(e.Message, e.Cause.Error())) {
		parts = append(parts, e.Cause.Error())
	}
	if len(parts) == 0 {
		return "provider error"
	}
	return strings.Join(parts, ": ")
}

// Unwrap 同时支持匹配标准哨兵 Kind 与底层 Cause。
func (e *ProviderError) Unwrap() []error {
	if e == nil {
		return nil
	}
	var errs []error
	if e.Kind != nil {
		errs = append(errs, e.Kind)
	}
	if e.Cause != nil {
		errs = append(errs, e.Cause)
	}
	return errs
}

// NewRateLimitError 构造限流错误；retryAfter 与 resetAt 可二选一或同时提供。
func NewRateLimitError(provider, modelID string, retryAfter time.Duration, resetAt int64, hint string, cause error) *ProviderError {
	if resetAt == 0 && retryAfter > 0 {
		resetAt = time.Now().Add(retryAfter).UnixMilli()
	}
	if retryAfter <= 0 && resetAt > 0 {
		if d := time.Until(time.UnixMilli(resetAt)); d > 0 {
			retryAfter = d
		}
	}
	if hint == "" {
		if retryAfter > 0 {
			hint = fmt.Sprintf("请求触发限流，建议约 %s 后重试或等待自动切换账号", formatDurationZh(retryAfter))
		} else {
			hint = "请求触发限流，请稍后重试或切换其他可用账号"
		}
	}
	return &ProviderError{
		Kind:         ErrRateLimited,
		Provider:     provider,
		ModelID:      modelID,
		StatusCode:   429,
		RetryAfter:   retryAfter,
		ResetAt:      resetAt,
		Message:      "触发限流",
		FriendlyHint: hint,
		Cause:        cause,
	}
}

// NewAuthExpiredError 构造凭据失效错误。
func NewAuthExpiredError(provider, accountID, oauthError, hint string, cause error) *ProviderError {
	if hint == "" {
		hint = "账号登录态已失效，请在渠道中心重新登录该账号"
	}
	return &ProviderError{
		Kind:         ErrAuthExpired,
		Provider:     provider,
		AccountID:    accountID,
		OAuthError:   oauthError,
		Message:      "凭据已失效",
		FriendlyHint: hint,
		Cause:        cause,
	}
}

// NewQuotaExhaustedError 构造额度耗尽错误。
func NewQuotaExhaustedError(provider, accountID, modelID string, resetAt int64, hint string, cause error) *ProviderError {
	if hint == "" {
		hint = "该账号当前额度已耗尽，请等待配额重置、切换账号或补充额度"
	}
	return &ProviderError{
		Kind:         ErrQuotaExhausted,
		Provider:     provider,
		AccountID:    accountID,
		ModelID:      modelID,
		ResetAt:      resetAt,
		Message:      "额度已耗尽",
		FriendlyHint: hint,
		Cause:        cause,
	}
}

// NewAccountLockedError 构造账号永久锁定错误。
func NewAccountLockedError(provider, accountID, hint string, cause error) *ProviderError {
	if hint == "" {
		hint = "账号已被风控或锁定，已暂停自动调度，请检查账号状态后手动处理"
	}
	return &ProviderError{
		Kind:         ErrAccountLocked,
		Provider:     provider,
		AccountID:    accountID,
		Message:      "账号已锁定",
		FriendlyHint: hint,
		Cause:        cause,
	}
}

// NewTransientNetworkError 构造临时网络/上游故障错误。
func NewTransientNetworkError(provider string, statusCode int, transport bool, hint string, cause error) *ProviderError {
	if hint == "" {
		if transport {
			hint = "网络连接或代理异常，系统将自动退避重试"
		} else {
			hint = "上游服务暂时不可用，系统将自动退避重试"
		}
	}
	return &ProviderError{
		Kind:         ErrTransientNetwork,
		Provider:     provider,
		StatusCode:   statusCode,
		Transport:    transport,
		Message:      "临时网络或服务异常",
		FriendlyHint: hint,
		Cause:        cause,
	}
}

// RefreshFailureFromResponse 从上游 HTTP 响应体构造结构化续期失败（借鉴 JetHub refresh-failure.ts）。
// 同时读取 OAuth 标准字段 error 与业务信封字段 msg，保留状态码供终态分类器判断。
func RefreshFailureFromResponse(provider, label string, statusCode int, body map[string]any) *ProviderError {
	oauthErr := firstNonEmptyString(body, "error", "msg", "error_code")
	desc := firstNonEmptyString(body, "error_description", "message", "error_msg", "detail")
	var msg strings.Builder
	if label != "" {
		msg.WriteString(label)
		msg.WriteString("：")
	}
	fmt.Fprintf(&msg, "HTTP %d", statusCode)
	if oauthErr != "" {
		msg.WriteString(" ")
		msg.WriteString(oauthErr)
	}
	if desc != "" {
		msg.WriteString("（")
		msg.WriteString(desc)
		msg.WriteString("）")
	}
	pe := &ProviderError{
		Kind:       ErrTransientNetwork,
		Provider:   provider,
		StatusCode: statusCode,
		OAuthError: oauthErr,
		Message:    msg.String(),
	}
	if IsTerminalRefreshFailure(pe) {
		pe.Kind = ErrAuthExpired
		pe.FriendlyHint = "刷新令牌已失效，请在渠道中心重新登录该账号"
	} else if statusCode == 429 {
		pe.Kind = ErrRateLimited
		pe.FriendlyHint = "续期请求触发限流，系统将稍后自动重试"
	} else {
		pe.FriendlyHint = "续期请求暂时失败，系统将自动退避重试"
	}
	return pe
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if m == nil {
			continue
		}
		if s, ok := m[k].(string); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// IsRateLimited 判断错误是否为限流类错误。
func IsRateLimited(err error) bool {
	return errors.Is(err, ErrRateLimited)
}

// IsAuthExpired 判断错误是否为凭据失效错误。
func IsAuthExpired(err error) bool {
	return errors.Is(err, ErrAuthExpired)
}

// IsQuotaExhausted 判断错误是否为额度耗尽错误。
func IsQuotaExhausted(err error) bool {
	return errors.Is(err, ErrQuotaExhausted)
}

// IsAccountLocked 判断错误是否为账号锁定错误。
func IsAccountLocked(err error) bool {
	return errors.Is(err, ErrAccountLocked)
}

// IsTransientNetwork 判断错误是否为临时网络/上游异常。
func IsTransientNetwork(err error) bool {
	return errors.Is(err, ErrTransientNetwork)
}

// RetryAfterOf 提取限流或退避建议等待时长。
func RetryAfterOf(err error) time.Duration {
	var pe *ProviderError
	if errors.As(err, &pe) {
		if pe.RetryAfter > 0 {
			return pe.RetryAfter
		}
		if pe.ResetAt > 0 {
			if d := time.Until(time.UnixMilli(pe.ResetAt)); d > 0 {
				return d
			}
		}
	}
	return 0
}

// ResetAtOf 提取错误携带的解禁/重置毫秒时间戳，0 表示未知。
func ResetAtOf(err error) int64 {
	var pe *ProviderError
	if errors.As(err, &pe) {
		if pe.ResetAt > 0 {
			return pe.ResetAt
		}
		if pe.RetryAfter > 0 {
			return time.Now().Add(pe.RetryAfter).UnixMilli()
		}
	}
	return 0
}

// FriendlyHintOf 返回面向用户的中文提示；非结构化错误提供保守兜底。
func FriendlyHintOf(err error) string {
	if err == nil {
		return ""
	}
	var pe *ProviderError
	if errors.As(err, &pe) && pe.FriendlyHint != "" {
		return pe.FriendlyHint
	}
	switch {
	case errors.Is(err, ErrRateLimited):
		return "请求触发限流，请稍后重试或等待自动切换账号"
	case errors.Is(err, ErrAuthExpired):
		return "账号登录态已失效，请在渠道中心重新登录"
	case errors.Is(err, ErrQuotaExhausted):
		return "账号额度已耗尽，请等待重置或切换其他账号"
	case errors.Is(err, ErrAccountLocked):
		return "账号已被锁定，已暂停自动调度"
	case errors.Is(err, ErrPermanentLocked):
		return "当前渠道已锁定永久积分，未消耗永久额度"
	case errors.Is(err, ErrNoAvailableAccount):
		return "当前渠道暂无可用账号，请先登录或启用账号"
	case errors.Is(err, ErrLoginInProgress):
		return "该渠道已有登录流程正在进行中，请完成或取消后再试"
	case IsRefreshTransportFailure(err):
		return "网络连接或代理异常，请检查网络后重试"
	default:
		return err.Error()
	}
}

// 续期终态分类：完整翻译自 JetHub refresh-failure.ts。
// 原则：宁可漏判（下轮重试），绝不误判（把健康账号标死导致需重新登录）。
var (
	defaultTerminalOAuthErrors = []string{"invalid_grant"}
	transportMsgPattern        = regexp.MustCompile(`(?i)fetch failed|socket hang up|getaddrinfo|certificate|self[- ]signed|unable to verify|CERT_|EPIPE|ECONNRESET|ECONNREFUSED|ENOTFOUND|ETIMEDOUT|EHOSTUNREACH|ENETUNREACH|EOF|(?:connect|request|socket|headers)\s*(?:timed?\s*out|timeout)`)
	status5xxOr429Pattern      = regexp.MustCompile(`\b(?:5\d\d|429)\b`)
)

// IsRefreshTransportFailure 判断续期错误是否为传输层失败（连不上、TLS 证书、超时、主动取消）。
func IsRefreshTransportFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var pe *ProviderError
	if errors.As(err, &pe) && pe.Transport {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	return transportMsgPattern.MatchString(err.Error())
}

// IsTerminalRefreshFailure 判断续期错误是否为不可自愈的终态（refresh_token 已失效，必须重新登录）。
//
// 判据顺序不可颠倒（对齐 JetHub refresh-failure.ts）：
//  0. 显式标记 Transport=true 或 ctx 取消/超时 -> 恒为非终态；
//  1. 结构化 ErrAuthExpired 且非歧义状态码 -> 终态；
//  2. 结构化 OAuthError 命中词表且状态码不在黑名单（5xx/429/408/401/403）-> 终态；
//  3. 传输层失败（含 certificate has expired）-> 非终态；
//  4. HTTP 状态码黑名单（5xx/429/408/401/403）-> 非终态；
//  5. 文案精确词匹配（不认宽词 expired/revoked，避免误杀代理/网关故障）。
func IsTerminalRefreshFailure(err error, extraTerminalCodes ...string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}

	codes := defaultTerminalOAuthErrors
	if len(extraTerminalCodes) > 0 {
		codes = append(append([]string{}, defaultTerminalOAuthErrors...), extraTerminalCodes...)
	}

	var pe *ProviderError
	hasPE := errors.As(err, &pe)
	if hasPE && pe.Transport {
		return false
	}

	status := 0
	if hasPE {
		status = pe.StatusCode
	}
	statusAmbiguous := status >= 500 || status == 429 || status == 408 || status == 401 || status == 403

	if hasPE && errors.Is(pe.Kind, ErrAuthExpired) && !statusAmbiguous {
		return true
	}
	if hasPE && strings.TrimSpace(pe.OAuthError) != "" {
		if !statusAmbiguous {
			return matchesAnyWord(pe.OAuthError, codes)
		}
		return false
	}

	if IsRefreshTransportFailure(err) {
		return false
	}
	if status != 0 && statusAmbiguous {
		return false
	}
	if errors.Is(err, ErrAuthExpired) {
		return true
	}

	msg := err.Error()
	if status5xxOr429Pattern.MatchString(msg) {
		return false
	}
	return matchesAnyWord(msg, codes)
}

// IsDefinitiveRefreshRejection 判断是否为上游明确给出的结构化拒绝，
// 供多端点续期循环保留确定性错误、不被后续瞬时 5xx 覆盖。
func IsDefinitiveRefreshRejection(err error) bool {
	var pe *ProviderError
	if !errors.As(err, &pe) {
		return false
	}
	if pe.Transport || strings.TrimSpace(pe.OAuthError) == "" {
		return false
	}
	s := pe.StatusCode
	if s == 0 {
		return true
	}
	return s < 500 && s != 429 && s != 408 && s != 401 && s != 403
}

func matchesAnyWord(text string, words []string) bool {
	for _, w := range words {
		w = strings.TrimSpace(w)
		if w == "" {
			continue
		}
		re := regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(w) + `([^A-Za-z0-9_]|$)`)
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

func formatDurationZh(d time.Duration) string {
	if d < time.Second {
		return "1 秒"
	}
	secs := int64(d.Round(time.Second).Seconds())
	if secs < 60 {
		return fmt.Sprintf("%d 秒", secs)
	}
	mins := secs / 60
	rem := secs % 60
	if mins < 60 {
		if rem == 0 {
			return fmt.Sprintf("%d 分钟", mins)
		}
		return fmt.Sprintf("%d 分 %d 秒", mins, rem)
	}
	hours := mins / 60
	remMins := mins % 60
	if remMins == 0 {
		return fmt.Sprintf("%d 小时", hours)
	}
	return fmt.Sprintf("%d 小时 %d 分钟", hours, remMins)
}
