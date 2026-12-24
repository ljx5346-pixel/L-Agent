// 微信渠道 RPC 契约、事件主题与错误码定义。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// plugin-src/client/channels/weixin/api.js 与 src/channels/weixin/weixin-controller.mjs。
package api

// 微信渠道 RPC 错误码（与 schedule 的 -32080/-32081 错开）。
const (
	ErrWeixinError           = -32090
	ErrWeixinNotConnected    = -32091
	ErrWeixinTargetNotFound  = -32092
	ErrWeixinTargetAmbiguous = -32093
	ErrWeixinDeliveryFailed  = -32094
	ErrWeixinBotNotFound     = -32095
	ErrWeixinInvalidState    = -32096
)

// 微信渠道事件主题。
const (
	TopicWeixinChanged = "weixin.changed"
)

// 微信主动发送格式取值。
const (
	WeixinFormatPlain    = "plain"
	WeixinFormatMarkdown = "markdown"
)

// 微信渠道 RPC 方法描述符，覆盖 api.js、weixin-controller.mjs 公开操作与主动发送。
var (
	WeixinStatus                   = Method[Empty, WeixinSnapshot]{"weixin.status"}
	WeixinProvisionBegin           = Method[Empty, WeixinProvisioning]{"weixin.provision.begin"}
	WeixinProvisionPoll            = Method[WeixinAttemptParams, WeixinProvisioningResult]{"weixin.provision.poll"}
	WeixinProvisionVerify          = Method[WeixinVerifyParams, WeixinProvisioning]{"weixin.provision.verify"}
	WeixinProvisionCancel          = Method[WeixinAttemptParams, WeixinProvisioningResult]{"weixin.provision.cancel"}
	WeixinBotReconnect             = Method[WeixinBotParams, WeixinSnapshot]{"weixin.bot.reconnect"}
	WeixinBotTest                  = Method[WeixinBotParams, WeixinTestMessage]{"weixin.bot.test"}
	WeixinBotDelete                = Method[WeixinBotParams, WeixinSnapshot]{"weixin.bot.delete"}
	WeixinBotSetWorkspace          = Method[WeixinSetWorkspaceParams, WeixinSnapshot]{"weixin.bot.workspace.set"}
	WeixinBotSetModel              = Method[WeixinSetModelParams, WeixinSnapshot]{"weixin.bot.model.set"}
	WeixinBotSetAgentPreset        = Method[WeixinSetAgentPresetParams, WeixinSnapshot]{"weixin.bot.agentPreset.set"}
	WeixinBotSetContextEnhancement = Method[WeixinSetContextEnhancementParams, WeixinSnapshot]{"weixin.bot.contextEnhancement.set"}
	WeixinBotSetBusyMessageMode    = Method[WeixinSetBusyMessageModeParams, WeixinSnapshot]{"weixin.bot.messageMode.set"}
	WeixinBotSetAccessPolicy       = Method[WeixinSetAccessPolicyParams, WeixinSnapshot]{"weixin.bot.accessPolicy.set"}
	WeixinBotSetAlias              = Method[WeixinSetAliasParams, WeixinSnapshot]{"weixin.bot.alias.set"}
	WeixinDiagnostics              = Method[WeixinDiagnosticsParams, WeixinDiagnosticsResult]{"weixin.diagnostics"}
	WeixinSend                     = Method[WeixinSendParams, WeixinSendResult]{"weixin.send"}
)

// WeixinAttemptParams 是扫码尝试查询与取消入参。
type WeixinAttemptParams struct {
	AttemptID string `json:"attemptId"`
}

// WeixinVerifyParams 是提交配对码入参。配对码仅在内存中一次性投递，不落盘、不记日志。
type WeixinVerifyParams struct {
	AttemptID  string `json:"attemptId"`
	VerifyCode string `json:"verifyCode"`
}

// WeixinBotParams 是单账号操作通用入参。
type WeixinBotParams struct {
	BotID string `json:"botId"`
}

// WeixinSetWorkspaceParams 是设置微信机器人默认工作区入参。
type WeixinSetWorkspaceParams struct {
	BotID     string `json:"botId"`
	Workspace string `json:"workspace"`
}

// WeixinModelSelection 表示微信机器人默认模型与推理等级。
type WeixinModelSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

// WeixinSetModelParams 是设置微信机器人默认模型入参；Model 为 nil 时清除覆盖。
type WeixinSetModelParams struct {
	BotID string                `json:"botId"`
	Model *WeixinModelSelection `json:"model"`
}

// WeixinSetAgentPresetParams 是设置微信机器人 Agent 预设入参。
type WeixinSetAgentPresetParams struct {
	BotID       string `json:"botId"`
	AgentPreset string `json:"agentPreset"`
}

// WeixinContextEnhancementScope 表示单个对话类型的上下文增强开关与字段列表。
type WeixinContextEnhancementScope struct {
	Enabled  bool     `json:"enabled"`
	Fields   []string `json:"fields"`
	Guidance string   `json:"guidance"`
}

// WeixinContextEnhancementConfig 表示微信机器人的上下文增强配置。
type WeixinContextEnhancementConfig struct {
	Direct WeixinContextEnhancementScope `json:"direct"`
	Group  WeixinContextEnhancementScope `json:"group"`
}

// WeixinSetContextEnhancementParams 是设置上下文增强配置入参。
type WeixinSetContextEnhancementParams struct {
	BotID              string                         `json:"botId"`
	ContextEnhancement WeixinContextEnhancementConfig `json:"contextEnhancement"`
}

// WeixinSetBusyMessageModeParams 是设置忙碌消息模式（queue/steer）入参。
type WeixinSetBusyMessageModeParams struct {
	BotID           string `json:"botId"`
	BusyMessageMode string `json:"busyMessageMode"`
}

// WeixinAccessPolicyUser 表示访问策略中的单个用户权限条目。
type WeixinAccessPolicyUser struct {
	ID                 string `json:"id"`
	CanExecuteCommands bool   `json:"canExecuteCommands"`
}

// WeixinAccessPolicyOpen 描述开放模式下的命令权限配置。
type WeixinAccessPolicyOpen struct {
	DefaultCanExecuteCommands  bool                     `json:"defaultCanExecuteCommands"`
	CommandPermissionOverrides []WeixinAccessPolicyUser `json:"commandPermissionOverrides"`
}

// WeixinAccessPolicyAllowlist 描述白名单模式下的允许用户列表。
type WeixinAccessPolicyAllowlist struct {
	Users []WeixinAccessPolicyUser `json:"users"`
}

// WeixinAccessPolicyScope 表示私聊或群聊维度的访问策略。
type WeixinAccessPolicyScope struct {
	Mode      string                      `json:"mode"`
	Open      WeixinAccessPolicyOpen      `json:"open"`
	Allowlist WeixinAccessPolicyAllowlist `json:"allowlist"`
}

// WeixinAccessPolicy 表示微信机器人的访问控制策略。
type WeixinAccessPolicy struct {
	Direct WeixinAccessPolicyScope `json:"direct"`
	Group  WeixinAccessPolicyScope `json:"group"`
}

// WeixinSetAccessPolicyParams 是设置访问控制策略入参。
type WeixinSetAccessPolicyParams struct {
	BotID        string             `json:"botId"`
	AccessPolicy WeixinAccessPolicy `json:"accessPolicy"`
}

// WeixinSetAliasParams 是设置微信机器人别名入参。
type WeixinSetAliasParams struct {
	BotID string `json:"botId"`
	Alias string `json:"alias"`
}

// WeixinPublicError 是面向界面的脱敏微信错误对象。
type WeixinPublicError struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details,omitempty"`
}

// WeixinMessageFailure 是最近一次消息处理或发送失败的脱敏记录。
type WeixinMessageFailure struct {
	Code        string         `json:"code"`
	Reason      string         `json:"reason"`
	Message     string         `json:"message"`
	ReferenceID string         `json:"referenceId"`
	At          int64          `json:"at"`
	Details     map[string]any `json:"details,omitempty"`
}

// WeixinProvisioning 描述一次扫码绑定尝试的状态快照。
type WeixinProvisioning struct {
	AttemptID            string             `json:"attemptId"`
	Status               string             `json:"status"`
	VerificationURL      string             `json:"verificationUrl,omitempty"`
	QRCodeDataURL        string             `json:"qrCodeDataUrl,omitempty"`
	ExpiresAt            int64              `json:"expiresAt"`
	PollIntervalMs       int                `json:"pollIntervalMs"`
	VerificationRequired bool               `json:"verificationRequired,omitempty"`
	BotID                string             `json:"botId,omitempty"`
	AlreadyConnected     bool               `json:"alreadyConnected,omitempty"`
	Error                *WeixinPublicError `json:"error,omitempty"`
}

// WeixinProvisioningResult 包装可为空的扫码尝试快照。
type WeixinProvisioningResult struct {
	Provisioning *WeixinProvisioning `json:"provisioning"`
}

// WeixinTestMessage 是连接测试消息的发送结果。
type WeixinTestMessage struct {
	Sent  bool               `json:"sent"`
	Code  string             `json:"code,omitempty"`
	Error *WeixinPublicError `json:"error,omitempty"`
}

// WeixinBotIdentityInfo 描述微信机器人的展示名、别名与脱敏账号标识。
type WeixinBotIdentityInfo struct {
	Name            string `json:"name"`
	Alias           string `json:"alias,omitempty"`
	AccountIDMasked string `json:"accountIdMasked"`
}

// WeixinBotHealth 描述单个微信机器人的连接健康摘要。
type WeixinBotHealth struct {
	Status        string `json:"status"`
	Summary       string `json:"summary"`
	LastCheckedAt *int64 `json:"lastCheckedAt"`
}

// WeixinBotStats 描述单个微信机器人的消息统计。
type WeixinBotStats struct {
	MessagesReceived int64 `json:"messagesReceived"`
	MessagesReplied  int64 `json:"messagesReplied"`
}

// WeixinBotSnapshot 是面向前端的单个微信机器人完整状态快照（对齐 api.js normalizeBot）。
type WeixinBotSnapshot struct {
	BotID              string                         `json:"botId"`
	State              string                         `json:"state"`
	Connected          bool                           `json:"connected"`
	Configured         bool                           `json:"configured"`
	Workspace          string                         `json:"workspace"`
	Model              *WeixinModelSelection          `json:"model"`
	AgentPreset        string                         `json:"agentPreset,omitempty"`
	BusyMessageMode    string                         `json:"busyMessageMode"`
	ContextEnhancement WeixinContextEnhancementConfig `json:"contextEnhancement"`
	AccessPolicy       *WeixinAccessPolicy            `json:"accessPolicy,omitempty"`
	Bot                WeixinBotIdentityInfo          `json:"bot"`
	Health             WeixinBotHealth                `json:"health"`
	Stats              WeixinBotStats                 `json:"stats"`
	LastMessageError   *WeixinMessageFailure          `json:"lastMessageError"`
	Error              *WeixinPublicError             `json:"error"`
}

// WeixinSnapshotTotals 汇总已配置与已连接的机器人数量。
type WeixinSnapshotTotals struct {
	Configured int `json:"configured"`
	Connected  int `json:"connected"`
}

// WeixinChoice 描述前端模型/推理/预设目录中的单个可选项。
type WeixinChoice struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// WeixinModelCatalogItem 描述微信可用模型目录中的单个模型。
type WeixinModelCatalogItem struct {
	Provider      string         `json:"provider"`
	Model         string         `json:"model"`
	Name          string         `json:"name"`
	DefaultEffort string         `json:"defaultEffort,omitempty"`
	Efforts       []WeixinChoice `json:"efforts,omitempty"`
}

// WeixinSnapshot 是面向前端与 weixin.changed 事件的完整状态快照（对齐 api.js normalizeSnapshot）。
type WeixinSnapshot struct {
	SchemaVersion      int                      `json:"schemaVersion"`
	Revision           uint64                   `json:"revision"`
	State              string                   `json:"state"`
	Bots               []WeixinBotSnapshot      `json:"bots"`
	Totals             WeixinSnapshotTotals     `json:"totals"`
	Provisioning       *WeixinProvisioning      `json:"provisioning,omitempty"`
	TestMessage        *WeixinTestMessage       `json:"testMessage,omitempty"`
	Warnings           []WeixinPublicError      `json:"warnings,omitempty"`
	AgentPresetCatalog []WeixinChoice           `json:"agentPresetCatalog,omitempty"`
	ModelCatalog       []WeixinModelCatalogItem `json:"modelCatalog,omitempty"`
}

// WeixinDiagnosticsParams 是查询连接诊断记录入参。
type WeixinDiagnosticsParams struct {
	BotID string `json:"botId,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// WeixinDiagnosticEntry 是单条脱敏诊断日志记录。
type WeixinDiagnosticEntry struct {
	At      int64  `json:"at"`
	Level   string `json:"level"`
	BotID   string `json:"botId,omitempty"`
	Message string `json:"message"`
}

// WeixinDiagnosticsResult 返回当前机器人健康摘要与最近诊断日志。
type WeixinDiagnosticsResult struct {
	Bots    []WeixinBotSnapshot     `json:"bots"`
	Entries []WeixinDiagnosticEntry `json:"entries"`
}

// WeixinSendParams 是 myagent im send 的主动发送入参，目标由服务端按通讯录与投递目标解析。
type WeixinSendParams struct {
	Query  string `json:"query"`
	Text   string `json:"text"`
	Format string `json:"format,omitempty"`
}

// WeixinSendResult 是主动发送成功后的回执。
type WeixinSendResult struct {
	Sent     bool   `json:"sent"`
	Name     string `json:"name"`
	BotID    string `json:"botId"`
	TargetID string `json:"targetId"`
}
