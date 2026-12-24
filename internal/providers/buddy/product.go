// 本文件部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/product.ts。
package buddy

import (
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
)

// 渠道标识取自 core 的常量表：两个产品共用同一份协议实现，只有产品配置不同。
const (
	providerBuddy     = core.ProviderBuddy
	providerWorkbuddy = core.ProviderWorkbuddy
)

// 腾讯系控制面端点路径，逆向自 CodeBuddy IDE（genie 扩展）的 external-link-v2 流程。
const (
	pathAuthState     = "/v2/plugin/auth/state"
	pathAuthToken     = "/v2/plugin/auth/token"
	pathAuthRefresh   = "/v2/plugin/auth/token/refresh"
	pathLoginAccount  = "/v2/plugin/login/account"
	pathConfig        = "/v3/config"
	pathScopedModels  = "/console/enterprises/personal/models"
	pathChatComplete  = "/v2/chat/completions"
	pathUserResource  = "/v2/billing/meter/get-user-resource"
	enterpriseScope   = "personal"
	platformQueryKey  = "platform"
	refreshSourceName = "ide-main"
	deploymentType    = "SaaS"
)

// 登录轮询的错误码：11217 表示 token 尚未就绪，12151 表示账户信息尚未完成，两者都继续轮询。
const (
	codeTokenNotReady   = 11217
	codeAccountNotReady = 12151
)

// HTTP 头名。三枚 X-Conversation-* 与 X-IDE-* 属出站形态对齐，改动前先读 adapter.go 的包注释。
const (
	headerDomain              = "X-Domain"
	headerEnterpriseID        = "X-Enterprise-Id"
	headerTenantID            = "X-Tenant-Id"
	headerNoAuthorization     = "X-No-Authorization"
	headerNoUserID            = "X-No-User-Id"
	headerNoEnterpriseID      = "X-No-Enterprise-Id"
	headerNoDepartmentInfo    = "X-No-Department-Info"
	headerRefreshToken        = "X-Refresh-Token"
	headerAuthRefreshSource   = "X-Auth-Refresh-Source"
	headerProduct             = "X-Product"
	headerProductCode         = "X-Product-Code"
	headerConversationID      = "X-Conversation-ID"
	headerConversationRequest = "X-Conversation-Request-ID"
	headerConversationMessage = "X-Conversation-Message-ID"
	headerAgentPurpose        = "X-Agent-Purpose"
	headerIDEName             = "X-IDE-Name"
	headerIDEType             = "X-IDE-Type"
	headerIDEVersion          = "X-IDE-Version"
)

// userAgentRule 按模型 id 前缀分档出站 UA：国际版的 GPT/Gemini/Claude 线与国内系模型线
// 归属不同客户端形态，后台按 UA 分列计费，故不能让两个产品共用同一个 UA。
type userAgentRule struct {
	Prefix    string
	UserAgent string
}

// fallbackModel 是内置兜底目录中的一个模型。
//
// 兜底表不含计费字段，故由兜底表产出的模型一律不算免费（不猜价格）。
type fallbackModel struct {
	ID               string
	Name             string
	ContextWindow    int
	MaxOutputTokens  int
	ReasoningEfforts []string
	DefaultEffort    string
	SupportsImages   bool
}

// product 描述一个 CodeBuddy 系产品的全部差异配置。
//
// 协议代码只读本结构，不按产品 id 分支——这是「两个产品互不硬编码干扰」的实现约束。
type product struct {
	// ID 是渠道标识，同时用作 core 侧的 provider 键。
	ID string
	// DisplayName 是渠道卡片与错误文案里展示的名称。
	DisplayName string
	// Platform 是 auth/state 的 platform 查询参数取值。
	Platform string
	// Endpoint 是控制面与对话端点的共同前缀。
	Endpoint string
	// APIDomain 是 X-Domain 头取值（请求的身份域名，必须与 Endpoint 一致）。
	APIDomain string
	// ProductCode 是 X-Product-Code 取值。
	ProductCode string
	// UserAgent 是未命中模型族规则时的出站 UA。
	UserAgent string
	// UserAgentRules 按模型 id 前缀覆盖 UA，先命中先返回。
	UserAgentRules []userAgentRule
	// AttributionName 是 X-Product 与 X-IDE-Name/Type 的归属名。
	AttributionName string
	// ClientVersion 是 X-IDE-Version 取值。
	ClientVersion string
	// AppendSessionParams 为真时登录 URL 需追加 version 与 loginSessionId。
	AppendSessionParams bool
	// PluginVersion 是登录 URL 追加的版本号。
	PluginVersion string
	// FallbackModels 是远端目录不可用时的内置规范目录。
	FallbackModels []fallbackModel
}

// buddyProduct 返回中国版（CodeBuddy，platform=ide）配置。
func buddyProduct() product {
	return product{
		ID:              providerBuddy,
		DisplayName:     "Buddy",
		Platform:        "ide",
		Endpoint:        "https://copilot.tencent.com",
		APIDomain:       "copilot.tencent.com",
		ProductCode:     "codebuddy",
		UserAgent:       "CodeBuddyIDE/1.106.1",
		AttributionName: "CodeBuddy",
		ClientVersion:   "1.106.1",
		FallbackModels:  codebuddyFallbackModels,
	}
}

// workbuddyProduct 返回国际版（WorkBuddy AI，platform=workbuddy-ai）配置。
func workbuddyProduct() product {
	return product{
		ID:          providerWorkbuddy,
		DisplayName: "Workbuddy",
		Platform:    "workbuddy-ai",
		Endpoint:    "https://www.workbuddy.ai",
		APIDomain:   "www.workbuddy.ai",
		ProductCode: "workbuddy",
		UserAgent:   "WorkBuddy/5.5.2 WorkBuddy AI/5.5.2 CLI/5.5.2",
		UserAgentRules: []userAgentRule{
			{Prefix: "gpt-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy AI/5.5.2 CLI/5.5.2"},
			{Prefix: "gemini-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy AI/5.5.2 CLI/5.5.2"},
			{Prefix: "claude-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy AI/5.5.2 CLI/5.5.2"},
			{Prefix: "glm-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy/5.5.2 CLI/5.5.2"},
			{Prefix: "hy", UserAgent: "WorkBuddy/5.5.2 WorkBuddy/5.5.2 CLI/5.5.2"},
			{Prefix: "kimi-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy/5.5.2 CLI/5.5.2"},
			{Prefix: "minimax-", UserAgent: "WorkBuddy/5.5.2 WorkBuddy/5.5.2 CLI/5.5.2"},
		},
		AttributionName:     "WorkBuddy",
		ClientVersion:       "5.5.2",
		AppendSessionParams: true,
		PluginVersion:       "5.5.2",
		FallbackModels:      workbuddyFallbackModels,
	}
}

// userAgentFor 按模型族解析出站 UA；未命中规则时回落到产品默认 UA。
func (p product) userAgentFor(modelID string) string {
	for _, rule := range p.UserAgentRules {
		if strings.HasPrefix(strings.ToLower(modelID), rule.Prefix) {
			return rule.UserAgent
		}
	}
	return p.UserAgent
}

// fallbackModelOf 在内置兜底目录中查找模型元数据。
func (p product) fallbackModelOf(modelID string) (fallbackModel, bool) {
	for _, m := range p.FallbackModels {
		if m.ID == modelID {
			return m, true
		}
	}
	return fallbackModel{}, false
}

// effortsFor 返回内置目录声明的可选思考档位。
//
// 权威来源是远端 reasoning.supportedEfforts；此处只覆盖远端未下发兜底表的场合，
// 且调用方在发请求前必须再用远端目录校正一次，否则会把不受支持的档位发上游（400）。
func (p product) effortsFor(modelID string) []string {
	if meta, ok := p.fallbackModelOf(modelID); ok {
		return meta.ReasoningEfforts
	}
	return nil
}

// defaultEffort 返回内置目录声明的默认思考档位；空串表示该模型只有固定档位。
func (p product) defaultEffort(modelID string) string {
	if meta, ok := p.fallbackModelOf(modelID); ok {
		return meta.DefaultEffort
	}
	return ""
}

// fallbackDisplayName 用内置目录的展示名兜底远端未下发 name 的场合。
func (p product) fallbackDisplayName(modelID string) string {
	if meta, ok := p.fallbackModelOf(modelID); ok && meta.Name != "" {
		return meta.Name
	}
	return modelID
}

// codebuddyFallbackModels 是中国版的内置规范目录（/v3/config 的 craft agent 白名单中
// 逐个用真实请求验证可用的模型；远端下发的非对话模型如 codewise-* 一律不收录）。
var codebuddyFallbackModels = []fallbackModel{
	{ID: "hy4-preview", Name: "Hy4 preview", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "hy3", Name: "Hy3", ContextWindow: 192_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"low", "high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "hy3-x", Name: "Hy3", ContextWindow: 192_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"low", "high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "deepseek-v4-pro", Name: "Deepseek-V4-Pro", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "high", "xhigh"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "deepseek-v4-flash", Name: "Deepseek-V4-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 50_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "glm-5.3", Name: "GLM-5.3", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "glm-5.3-flash", Name: "GLM-5.3-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "glm-5.2", Name: "GLM-5.2", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"high", "xhigh"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "glm-5.1", Name: "GLM-5.1", ContextWindow: 200_000, MaxOutputTokens: 48_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "glm-5v-turbo", Name: "GLM-5V-Turbo", ContextWindow: 200_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "kimi-k3-1", Name: "Kimi-K3-1", ContextWindow: 1_000_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "kimi-k2.8-preview", Name: "Kimi-K2.8-Preview", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "kimi-k2.7", Name: "Kimi-K2.7", ContextWindow: 256_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "kimi-k2.6", Name: "Kimi-K2.6", ContextWindow: 256_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "minimax-m3", Name: "MiniMax-M3", ContextWindow: 512_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
}

// workbuddyFallbackModels 是国际版的内置规范目录（取自 IDE 本地缓存的模型选择器清单，
// 顺序即 IDE 展示顺序，不要随意重排）。
var workbuddyFallbackModels = []fallbackModel{
	{ID: "default-model", Name: "Auto", ContextWindow: 176_000, MaxOutputTokens: 24_000, SupportsImages: true},
	{ID: "fast-model", Name: "Fast", ContextWindow: 200_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "balanced-model", Name: "Balanced", ContextWindow: 256_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "primary-model", Name: "Primary", ContextWindow: 272_000, MaxOutputTokens: 72_000, ReasoningEfforts: []string{"high"}, SupportsImages: true},
	{ID: "deep-model", Name: "Deep", ContextWindow: 176_000, MaxOutputTokens: 24_000, SupportsImages: true},
	{ID: "hy4-preview-f", Name: "Hy4 preview", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "hy4-preview", Name: "Hy4 preview", ContextWindow: 1_000_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "hy3", Name: "Hy3", ContextWindow: 192_000, MaxOutputTokens: 64_000, ReasoningEfforts: []string{"low", "high"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "deepseek-v4.1-flash", Name: "Deepseek-V4.1-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "deepseek-v4.1-flash-sg", Name: "Deepseek-V4.1-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-6-astra", Name: "GPT-6-Astra", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.6-sol", Name: "GPT-5.6-Sol", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.6-terra", Name: "GPT-5.6-Terra", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.6-luna", Name: "GPT-5.6-Luna", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.5", Name: "GPT-5.5", ContextWindow: 1_000_000, MaxOutputTokens: 128_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.4", Name: "GPT-5.4", ContextWindow: 272_000, MaxOutputTokens: 72_000, ReasoningEfforts: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "gpt-5.3-codex", Name: "GPT-5.3-Codex", ContextWindow: 272_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "gemini-3.5-flash", Name: "Gemini-3.5-Flash", ContextWindow: 1_000_000, MaxOutputTokens: 65_536, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "glm-5.3", Name: "GLM-5.3", ContextWindow: 1_000_000, MaxOutputTokens: 48_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "glm-5.2", Name: "GLM-5.2", ContextWindow: 1_000_000, MaxOutputTokens: 48_000, ReasoningEfforts: []string{"high", "xhigh"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "kimi-k3", Name: "Kimi-K3", ContextWindow: 1_000_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
	{ID: "kimi-k2.8-preview", Name: "Kimi-K2.8-Preview", ContextWindow: 1_000_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"low", "high", "max"}, DefaultEffort: "high", SupportsImages: true},
	{ID: "kimi-k2.6", Name: "Kimi-K2.6", ContextWindow: 256_000, MaxOutputTokens: 32_000, ReasoningEfforts: []string{"medium"}, SupportsImages: true},
}
