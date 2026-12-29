// Package api 定义 daemon 与 TUI 之间的 RPC 契约，只含数据结构与常量。
package api

import "encoding/json"

// ProtocolVersion 是协议版本，客户端与服务端不一致时服务端拒绝握手。
const ProtocolVersion = 1

// Method 是带参数与结果类型的 RPC 方法描述符。
type Method[P, R any] struct{ Name string }

// Empty 表示无参数或无结果。
type Empty struct{}

// NotifyEvent 是事件通知的 JSON-RPC 方法名，参数为 Event。
const NotifyEvent = "event"

// Event 是服务端推送的事件。
type Event struct {
	Topic string `json:"topic"`
	// Seq 是服务端内单调递增的事件序号。
	Seq  uint64          `json:"seq"`
	Data json.RawMessage `json:"data"`
}

// 错误码：-32700 至 -32603 为 JSON-RPC 标准错误，其余为 MyAgent 自定义。
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternal       = -32603

	ErrNotHandshaken   = -32000
	ErrProtocolVersion = -32001
	ErrPathNotDir      = -32010
	ErrInvalidConfig   = -32011

	ErrSessionNotFound = -32020
	ErrSessionRunning  = -32021
	ErrTierUnavailable = -32022
	ErrRequestNotFound = -32023

	// M2：下发与日志观测。
	ErrDispatchNotFound = -32030
	ErrLogWatchNotFound = -32031

	// M3：渠道中心。
	ErrProviderNotFound   = -32040
	ErrAccountNotFound    = -32041
	ErrLoginInProgress    = -32042
	ErrGatewayUnavailable = -32043

	// M4：内置终端与统一执行器框架。
	ErrTerminalNotFound         = -32050
	ErrTerminalStartFailed      = -32051
	ErrExecutorTemplateNotFound = -32052
	ErrTaskConflict             = -32053
	ErrTaskResultUnsupported    = -32054

	// 官方 API 端点管理。
	ErrEndpointNotFound = -32060
)

// 客户端类型，用于 HelloParams.Client。
const (
	ClientTUI     = "tui"
	ClientCLI     = "cli"
	ClientDesktop = "desktop"
)

// 皮肤取值：night 夜航，paper 纸白，celadon 青瓷。
const (
	SkinNight   = "night"
	SkinPaper   = "paper"
	SkinCeladon = "celadon"
)

// 事件主题。
const (
	TopicConfigChanged    = "config.changed"
	TopicWorkspaceChanged = "workspace.changed"
	TopicStatusChanged    = "status.changed"
	TopicDaemonStopping   = "daemon.stopping"
	TopicEventsOverflow   = "events.overflow"

	TopicSessionCreated  = "session.created"
	TopicSessionUpdated  = "session.updated"
	TopicSessionStream   = "session.stream"
	TopicSessionEvent    = "session.event"
	TopicSessionApproval = "session.approval"
	TopicSessionQuestion = "session.question"

	TopicDispatchUpdated  = "dispatch.updated"
	TopicDispatchFinished = "dispatch.finished"
	TopicSlicesChanged    = "slices.changed"
	TopicLogwatchLine     = "logwatch.line"
	TopicLogwatchStatus   = "logwatch.status"

	// M3：渠道中心。
	TopicProvidersChanged = "providers.changed"
	TopicProviderLogin    = "provider.login"
	TopicLedgerUpdated    = "ledger.updated"
	TopicLedgerComm       = "ledger.comm"
	TopicRefreshLog       = "provider.refresh_log"

	// M4：内置终端。
	TopicTerminalOutput = "terminal.output"
	TopicTerminalStatus = "terminal.status"
	TopicTerminalList   = "terminal.list"

	// M4：任务下发。
	TopicTaskUpdated  = "task.updated"
	TopicTaskFinished = "task.finished"

	// 多窗口精准下发：请求冲突目录的占用窗口把焦点切到自身。
	TopicWindowFocus = "window.focus"
)

// 会话模式，与 state.db.sessions.mode 的取值一致。
const (
	SessionModeInteractive = "interactive"
	SessionModeExecutor    = "executor"
	SessionModeSubagent    = "subagent"
)

// 会话状态，与 state.db.sessions.status 的取值一致。
const (
	SessionStatusIdle            = "idle"
	SessionStatusRunning         = "running"
	SessionStatusWaitingApproval = "waiting_approval"
	SessionStatusWaitingInput    = "waiting_input"
	SessionStatusDone            = "done"
	SessionStatusFailed          = "failed"
	SessionStatusCancelled       = "cancelled"
)

// SessionStreamKind 是流式增量的类别。
const (
	SessionStreamText      = "text"
	SessionStreamReasoning = "reasoning"
	SessionStreamReset     = "reset"
)

// 审批决策；always 表示放行并记入本会话白名单。
const (
	ApprovalAllow  = "allow"
	ApprovalAlways = "always"
	ApprovalDeny   = "deny"
)

// 方法描述符。
var (
	SystemHello    = Method[HelloParams, HelloResult]{"system.hello"}
	SystemPing     = Method[Empty, Empty]{"system.ping"}
	SystemStatus   = Method[Empty, StatusResult]{"system.status"}
	SystemShutdown = Method[Empty, Empty]{"system.shutdown"}

	EventsSubscribe = Method[SubscribeParams, Empty]{"events.subscribe"}

	WorkspaceList     = Method[Empty, WorkspaceListResult]{"workspace.list"}
	WorkspaceOpen     = Method[WorkspaceOpenParams, WorkspaceItem]{"workspace.open"}
	WorkspaceFavorite = Method[WorkspaceFavoriteParams, Empty]{"workspace.favorite"}
	WorkspaceRemove   = Method[WorkspaceRemoveParams, Empty]{"workspace.remove"}

	ConfigGet         = Method[Empty, ConfigResult]{"config.get"}
	ConfigSetApproval = Method[SetApprovalParams, Empty]{"config.setApproval"}
	ConfigSetSkin     = Method[SetSkinParams, Empty]{"config.setSkin"}

	LayoutGet  = Method[LayoutGetParams, LayoutGetResult]{"layout.get"}
	LayoutSave = Method[LayoutSaveParams, Empty]{"layout.save"}

	StatusSnapshot = Method[Empty, StatusSnapshotResult]{"status.snapshot"}

	SessionList          = Method[SessionListParams, SessionListResult]{"session.list"}
	SessionCreate        = Method[SessionCreateParams, SessionMeta]{"session.create"}
	SessionGet           = Method[SessionGetParams, SessionGetResult]{"session.get"}
	SessionSend          = Method[SessionSendParams, Empty]{"session.send"}
	SessionCancel        = Method[SessionCancelParams, Empty]{"session.cancel"}
	SessionFork          = Method[SessionForkParams, SessionMeta]{"session.fork"}
	SessionDelete        = Method[SessionDeleteParams, Empty]{"session.delete"}
	SessionApprove       = Method[SessionApproveParams, Empty]{"session.approve"}
	SessionAnswer        = Method[SessionAnswerParams, Empty]{"session.answer"}
	SessionSetTier       = Method[SessionSetTierParams, Empty]{"session.setTier"}
	SessionModels        = Method[Empty, SessionModelsResult]{"session.models"}
	SessionSetModel      = Method[SessionSetModelParams, Empty]{"session.set_model"}
	SessionAttachmentGet = Method[SessionAttachmentGetParams, SessionAttachmentGetResult]{"session.attachment.get"}

	TiersList = Method[Empty, TiersListResult]{"tiers.list"}

	// 官方 API 端点管理与旧配置本地化迁移。
	EndpointsList      = Method[Empty, EndpointsListResult]{"endpoints.list"}
	EndpointsSave      = Method[EndpointsSaveParams, OfficialEndpointInfo]{"endpoints.save"}
	EndpointsDelete    = Method[EndpointsDeleteParams, Empty]{"endpoints.delete"}
	EndpointsTest      = Method[EndpointsTestParams, EndpointsTestResult]{"endpoints.test"}
	EndpointsModels    = Method[EndpointsModelsParams, EndpointsModelsResult]{"endpoints.models"}
	EndpointsBalance   = Method[EndpointsBalanceParams, EndpointsBalanceResult]{"endpoints.balance"}
	ConfigMigrateLocal = Method[Empty, TiersListResult]{"config.migrate_local"}

	DispatchSubmit = Method[DispatchSubmitParams, DispatchRecord]{"dispatch.submit"}
	DispatchCancel = Method[DispatchCancelParams, DispatchRecord]{"dispatch.cancel"}
	DispatchList   = Method[DispatchListParams, DispatchListResult]{"dispatch.list"}
	DispatchGet    = Method[DispatchGetParams, DispatchRecord]{"dispatch.get"}

	// 通用任务下发：提交、查询、列表与取消，runId 贯穿全部入口。
	TaskSubmit = Method[TaskSubmitParams, TaskRecord]{"task.submit"}
	TaskGet    = Method[TaskGetParams, TaskRecord]{"task.get"}
	TaskList   = Method[TaskListParams, TaskListResult]{"task.list"}
	TaskCancel = Method[TaskCancelParams, TaskRecord]{"task.cancel"}

	SlicesList = Method[SlicesListParams, SlicesListResult]{"slices.list"}

	LogwatchOpen  = Method[LogwatchOpenParams, LogStreamMeta]{"logwatch.open"}
	LogwatchClose = Method[LogwatchCloseParams, Empty]{"logwatch.close"}
	LogwatchList  = Method[LogwatchListParams, LogwatchListResult]{"logwatch.list"}
	LogwatchTail  = Method[LogwatchTailParams, LogwatchTailResult]{"logwatch.tail"}

	// M3：渠道中心与本地网关。
	ProvidersOverview = Method[Empty, ProvidersOverviewResult]{"providers.overview"}
	// 本地网关运行时控制与只读视图。
	ProvidersGatewayStatus          = Method[Empty, ProvidersGatewayStatusResult]{"providers.gateway.status"}
	ProvidersGatewayUpdate          = Method[ProvidersGatewayUpdateParams, ProvidersGatewayStatusResult]{"providers.gateway.update"}
	ProvidersGatewayModels          = Method[Empty, ProvidersGatewayModelsResult]{"providers.gateway.models"}
	ProvidersGatewayEfforts         = Method[Empty, ProvidersGatewayEffortsResult]{"providers.gateway.efforts"}
	ProvidersModelsList             = Method[ProviderModelsListParams, ProviderModelsListResult]{"providers.models.list"}
	ProvidersModelsSetDisabled      = Method[ProviderModelSetDisabledParams, Empty]{"providers.models.set_disabled"}
	ProvidersModelsSetDisabledBatch = Method[ProviderModelsSetDisabledBatchParams, Empty]{"providers.models.set_disabled_batch"}
	ProvidersModelsClearDead        = Method[ProviderModelParams, Empty]{"providers.models.clear_dead"}
	ProvidersBalances               = Method[ProvidersBalancesParams, ProvidersBalancesResult]{"providers.balances"}
	ProvidersCheckin                = Method[ProvidersCheckinParams, ProvidersCheckinResult]{"providers.checkin"}
	ProvidersCheckinAll             = Method[Empty, ProvidersCheckinResult]{"providers.checkin_all"}
	ProvidersPermanentLockSet       = Method[ProviderPermanentLockParams, ProviderPermanentLockResult]{"providers.permanent_lock.set"}
	ProvidersProviderOrderSet       = Method[ProviderOrderSetParams, Empty]{"providers.provider_order.set"}
	ProvidersOnboardingClaim        = Method[ProvidersOnboardingClaimParams, ProvidersOnboardingClaimResult]{"providers.onboarding.claim"}

	ProviderSetEnabled = Method[ProviderSetEnabledParams, Empty]{"providers.set_enabled"}
	AccountSetEnabled  = Method[AccountSetEnabledParams, Empty]{"providers.account.set_enabled"}
	AccountDelete      = Method[AccountDeleteParams, Empty]{"providers.account.delete"}
	AccountRefresh     = Method[AccountRefreshParams, AccountActionResult]{"providers.account.refresh"}
	AccountProbe       = Method[AccountProbeParams, AccountActionResult]{"providers.account.probe"}
	AccountReorder     = Method[AccountReorderParams, Empty]{"providers.account.reorder"}
	AccountSetProxy    = Method[AccountSetProxyParams, Empty]{"providers.account.set_proxy"}
	AccountTest        = Method[AccountTestParams, AccountTestResult]{"providers.account.test"}
	AccountRetest      = Method[AccountRetestParams, AccountRetestResult]{"providers.account.retest"}
	AccountReset       = Method[AccountResetParams, AccountResetResult]{"providers.account.reset"}

	AccountLoginStart  = Method[AccountLoginStartParams, AccountLoginTicket]{"providers.account.login.start"}
	AccountLoginCancel = Method[AccountLoginCancelParams, Empty]{"providers.account.login.cancel"}

	ProvidersRefreshAll = Method[ProvidersRefreshAllParams, ProvidersRefreshAllResult]{"providers.refresh_all"}

	// AggregateGet 读取聚合路由配置；params.force 为 true 时绕过渠道目录的 60 秒 TTL 缓存。
	AggregateGet    = Method[AggregateGetParams, AggregateResult]{"providers.aggregate.get"}
	AggregateUpdate = Method[AggregateUpdateParams, AggregateResult]{"providers.aggregate.update"}
	// AggregateProbeExpiry 按候选真实模型实时探测临期额度，供面板「按临期排序」使用。
	AggregateProbeExpiry = Method[AggregateProbeExpiryParams, AggregateProbeExpiryResult]{"providers.aggregate.probe_expiry"}
	// AggregateRejectNonExpiring 一键把未接入临期折算的渠道的白名单条目恢复为默认不参与。
	AggregateRejectNonExpiring = Method[Empty, AggregateRejectNonExpiringResult]{"providers.aggregate.reject_non_expiring"}
	// AggregateClearRejected 按虚拟模型或按渠道批量清空拒绝表；两者同时给出即清掉该虚拟模型下
	// 该渠道的整层拒绝记录（D4「拒绝键失配 ⇒ 渠道级拒绝」降级后的恢复写路径），
	// 免得前端只能整表覆盖去做这件事。
	AggregateClearRejected = Method[AggregateClearRejectedParams, AggregateRejectionsResult]{"providers.aggregate.clear_rejected"}
	// AggregateActiveProvider 返回最近一次成功转发落到的渠道，纯内存读。
	AggregateActiveProvider = Method[AggregateActiveProviderParams, AggregateActiveProviderResult]{"providers.aggregate.active_provider"}
	// AggregateSetMerge 设置或清除某候选的手工合并目标，并迁移旧虚拟模型 key 下的门控条目。
	AggregateSetMerge = Method[AggregateSetMergeParams, AggregateTablesResult]{"providers.aggregate.set_merge"}
	// AggregateClearMerges 清空手工合并映射，支持只清一个渠道。
	AggregateClearMerges = Method[AggregateClearMergesParams, AggregateTablesResult]{"providers.aggregate.clear_merges"}
	// ProvidersSettingsGet 与 ProvidersSettingsSet 读写渠道中心全局开关。
	ProvidersSettingsGet = Method[Empty, ProvidersSettingsResult]{"providers.settings.get"}
	ProvidersSettingsSet = Method[ProvidersSettingsSetParams, ProvidersSettingsResult]{"providers.settings.set"}

	LedgerSummary = Method[LedgerSummaryParams, LedgerSummaryResult]{"providers.ledger.summary"}

	// UTC+8 90 天日账本：热力图、按日下钻、按日删除与每日汇总导出。
	LedgerDailyHeatmap   = Method[Empty, LedgerDailyHeatmapResult]{"providers.ledger.daily_heatmap"}
	LedgerDailyDetail    = Method[LedgerDailyParams, LedgerDailyDetailResult]{"providers.ledger.daily_detail"}
	LedgerDailyDelete    = Method[LedgerDailyParams, LedgerDailyDeleteResult]{"providers.ledger.delete_day"}
	LedgerDailyExportCSV = Method[Empty, LedgerDailyExportResult]{"providers.ledger.export_daily_csv"}

	// 渠道账号与配置的口令加密备份与恢复。
	BackupExport = Method[BackupExportParams, BackupExportResult]{"providers.backup.export"}
	BackupImport = Method[BackupImportParams, BackupImportResult]{"providers.backup.import"}

	// 按任务追踪中心与按通信实时流水。
	TasksList   = Method[TasksListParams, TasksListResult]{"providers.tasks.list"}
	TasksDetail = Method[TasksDetailParams, TasksDetailResult]{"providers.tasks.detail"}
	TasksMark   = Method[TasksMarkParams, Empty]{"providers.tasks.mark"}
	CommList    = Method[CommListParams, CommListResult]{"providers.comm.list"}
	CommExport  = Method[CommListParams, CommExportResult]{"providers.comm.export"}

	RefreshLogsList = Method[RefreshLogsListParams, RefreshLogsListResult]{"providers.logs.list"}

	MigratePreview = Method[Empty, MigratePreviewResult]{"migrate.preview"}
	MigrateRun     = Method[MigrateRunParams, MigrateRunResult]{"migrate.run"}

	// M4：内置终端与主Agent 选项。
	TerminalList          = Method[TerminalListParams, TerminalListResult]{"terminal.list"}
	TerminalHistory       = Method[TerminalHistoryParams, TerminalHistoryResult]{"terminal.history"}
	TerminalCreate        = Method[TerminalCreateParams, TerminalMeta]{"terminal.create"}
	TerminalWrite         = Method[TerminalWriteParams, Empty]{"terminal.write"}
	TerminalResize        = Method[TerminalResizeParams, Empty]{"terminal.resize"}
	TerminalClose         = Method[TerminalCloseParams, Empty]{"terminal.close"}
	TerminalRestart       = Method[TerminalRestartParams, TerminalMeta]{"terminal.restart"}
	TerminalPresets       = Method[Empty, TerminalPresetsResult]{"terminal.presets"}
	TerminalPresetSave    = Method[TerminalPreset, Empty]{"terminal.preset.save"}
	TerminalPresetSuggest = Method[TerminalSuggestion, TerminalPreset]{"terminal.preset.suggest"}
	TerminalSnapshot      = Method[TerminalSnapshotParams, TerminalSnapshotResult]{"terminal.snapshot"}

	MainAgentOptions = Method[Empty, MainAgentOptionsResult]{"main_agent.options"}

	// 多窗口精准下发：目录单占登记与工作区最长前缀解析。
	WindowClaim            = Method[WindowClaimParams, WindowClaimResult]{"window.claim"}
	WindowExitTasks        = Method[Empty, WindowExitTasksResult]{"window.exit_tasks"}
	WindowResolveWorkspace = Method[WindowResolveWorkspaceParams, WindowResolveWorkspaceResult]{"window.resolve_workspace"}
)

type HelloParams struct {
	Protocol int    `json:"protocol"`
	Client   string `json:"client"`
	Pid      int    `json:"pid"`
}

type HelloResult struct {
	Protocol int    `json:"protocol"`
	Version  string `json:"version"`
	Pid      int    `json:"pid"`
}

type StatusResult struct {
	Version string `json:"version"`
	Pid     int    `json:"pid"`
	// StartedAt 是服务启动时间，Unix 毫秒。
	StartedAt int64  `json:"startedAt"`
	Home      string `json:"home"`
}

type SubscribeParams struct {
	Topics []string `json:"topics"`
}

type WorkspaceItem struct {
	Path     string `json:"path"`
	Favorite bool   `json:"favorite"`
	// LastOpenedAt 是最近打开时间，Unix 毫秒。
	LastOpenedAt int64 `json:"lastOpenedAt"`
	// Exists 表示该目录当前在磁盘上是否仍存在。
	Exists bool `json:"exists"`
}

type WorkspaceListResult struct {
	Items []WorkspaceItem `json:"items"`
}

type WorkspaceOpenParams struct {
	Path string `json:"path"`
}

type WorkspaceFavoriteParams struct {
	Path string `json:"path"`
	On   bool   `json:"on"`
}

type WorkspaceRemoveParams struct {
	Path string `json:"path"`
}

type SetApprovalParams struct {
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
}

type ConfigResult struct {
	ApprovalPolicy string `json:"approvalPolicy,omitempty"`
	Skin           string `json:"skin"`
}

type SetSkinParams struct {
	Skin string `json:"skin"`
}

type LayoutGetParams struct {
	Path string `json:"path"`
}

// LayoutGetResult 的 Data 是布局 JSON；该目录尚无布局时为空。
type LayoutGetResult struct {
	Data json.RawMessage `json:"data"`
}

type LayoutSaveParams struct {
	Path string          `json:"path"`
	Data json.RawMessage `json:"data"`
}

// StatusFieldPart 描述状态栏复合字段内的可独立点击子项。
type StatusFieldPart struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	Count *int   `json:"count,omitempty"`
}

// StatusField 是状态栏的一个字段。
type StatusField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	// Level 是语义级别，由 TUI 映射为颜色。
	Level string `json:"level"`
	// Parts 为复合字段提供可选的结构化子项，前端无需按展示文案切分。
	Parts []StatusFieldPart `json:"parts,omitempty"`
}

type StatusSnapshotResult struct {
	Fields []StatusField `json:"fields"`
	// WIP 是当前工作目录下正在运行的下发任务数，供状态栏 WIP 项展示；无工作目录时为 0。
	WIP int `json:"wip"`
}

// SessionMeta 是一个会话的索引元数据，对应 state.db.sessions 的一行。
type SessionMeta struct {
	ID string `json:"id"`
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string `json:"workspacePath"`
	Title         string `json:"title"`
	// Mode 取 interactive、executor 或 subagent。
	Mode string `json:"mode"`
	// Tier 是档位简称。
	Tier string `json:"tier"`
	// ModelSource 取 aggregate、provider、official 或 tier。
	ModelSource string `json:"modelSource"`
	// ModelID 是实际模型标识，如 aggregate/deepseek-v4-1-flash、official:<id>/<model>。
	ModelID string `json:"modelId"`
	// Reasoning 是该会话的推理强度。
	Reasoning string `json:"reasoning"`
	// ContextWindow 与自动压缩使用同一上限。列表查询不逐条解析模型目录。
	ContextWindow int `json:"contextWindow,omitempty"`
	// LastRoute 记录最近一轮实际命中的来源、供应商、账号与模型。
	LastRoute json.RawMessage `json:"lastRoute"`
	// Status 取 idle、running、waiting_approval、waiting_input、done、failed 或 cancelled。
	Status string `json:"status"`
	// ParentID 与 ForkSeq 表示由父会话的该事件序号分叉而来；非分叉会话为空串与 0。
	ParentID string `json:"parentId"`
	ForkSeq  int64  `json:"forkSeq"`
	TaskID   string `json:"taskId"`
	// EventCount 是已写入会话日志的事件条数。
	EventCount   int64 `json:"eventCount"`
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	// CreatedAt 与 UpdatedAt 是 Unix 毫秒。
	CreatedAt int64 `json:"createdAt"`
	UpdatedAt int64 `json:"updatedAt"`
}

type SessionListParams struct {
	WorkspacePath string `json:"workspacePath"`
	// 窗格初始化只查指定会话，未命中时回退到最近一条。
	InitialOnly bool   `json:"initialOnly,omitempty"`
	PreferredID string `json:"preferredId,omitempty"`
}

type SessionListResult struct {
	Items []SessionMeta `json:"items"`
}

type SessionCreateParams struct {
	WorkspacePath string `json:"workspacePath"`
	Tier          string `json:"tier"`
	Mode          string `json:"mode"`
	Title         string `json:"title"`
	// ModelSource、ModelID 与 Reasoning 显式指定模型坐标；非空时跳过默认档位校验并持久化。
	ModelSource string `json:"modelSource,omitempty"`
	ModelID     string `json:"modelId,omitempty"`
	Reasoning   string `json:"reasoning,omitempty"`
	// MainAgent 表示以 MyAgent 默认注入环境创建主Agent 会话；为 true 时
	// InjectSkills 与 AllowTools 覆盖配置中的默认值，留空则取配置默认。
	MainAgent bool `json:"mainAgent"`
	// InjectSkills 是要注入的技能名，仅 MainAgent 为 true 时生效。
	InjectSkills []string `json:"injectSkills,omitempty"`
	// AllowTools 是要放行的工具名，仅 MainAgent 为 true 时生效；为空表示开放全部内置工具。
	AllowTools []string `json:"allowTools,omitempty"`
}

type SessionGetParams struct {
	ID string `json:"id"`
	// AfterSeq 只返回序号大于它的日志事件；为 0 时返回全部。
	AfterSeq int64 `json:"afterSeq"`
}

// SessionGetResult 携带会话元数据与增量日志，待处理审批与提问供 TUI 重建界面。
type SessionGetResult struct {
	Meta      SessionMeta       `json:"meta"`
	Events    []json.RawMessage `json:"events"`
	Approvals []ApprovalRequest `json:"approvals"`
	Questions []QuestionRequest `json:"questions"`
}

// AttachmentInput 是 session.send 传入的单个附件输入，支持 base64 数据或本地文件路径。
type AttachmentInput struct {
	Name       string `json:"name,omitempty"`
	MediaType  string `json:"mediaType,omitempty"`
	DataBase64 string `json:"dataBase64,omitempty"`
	Path       string `json:"path,omitempty"`
}

// AttachmentMeta 是会话附件的对外元信息摘要。
type AttachmentMeta struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	MediaType string `json:"mediaType"`
	Size      int64  `json:"size"`
	IsImage   bool   `json:"isImage"`
}

// SessionAttachmentGetParams 是 session.attachment.get 的请求参数。
type SessionAttachmentGetParams struct {
	SessionID    string `json:"sessionId"`
	AttachmentID string `json:"attachmentId"`
}

// SessionAttachmentGetResult 是 session.attachment.get 的返回结果。
type SessionAttachmentGetResult struct {
	MediaType  string `json:"mediaType"`
	Name       string `json:"name"`
	DataBase64 string `json:"dataBase64"`
}

type SessionSendParams struct {
	// 留空时使用配置默认值，执行器始终使用 bypass。
	ApprovalPolicy string            `json:"approvalPolicy,omitempty"`
	ID             string            `json:"id"`
	Content        string            `json:"content"`
	Attachments    []AttachmentInput `json:"attachments,omitempty"`
}

type SessionCancelParams struct {
	ID string `json:"id"`
}

type SessionForkParams struct {
	ID string `json:"id"`
	// Seq 是分叉点，复制序号不大于它的事件到新会话。
	Seq   int64  `json:"seq"`
	Title string `json:"title"`
}

type SessionDeleteParams struct {
	ID string `json:"id"`
}

type SessionApproveParams struct {
	ID        string `json:"id"`
	RequestID string `json:"requestId"`
	// Decision 取 allow、always 或 deny。
	Decision string `json:"decision"`
}

type SessionAnswerParams struct {
	ID        string `json:"id"`
	RequestID string `json:"requestId"`
	Answer    string `json:"answer"`
}

type SessionSetTierParams struct {
	ID   string `json:"id"`
	Tier string `json:"tier"`
}

// 会话模型来源取值，与 state.db.sessions.model_source 一致。
const (
	ModelSourceAggregate = "aggregate"
	ModelSourceProvider  = "provider"
	ModelSourceOfficial  = "official"
	ModelSourceTier      = "tier"
)

// SessionModelOption 是 session.models 返回的一个可选模型。
type SessionModelOption struct {
	// ID 是可直接写入 session.set_model 的完整模型标识。
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"contextWindow"`
	Reasoning     string `json:"reasoning"`
}

// ProviderModels 是某家渠道的可选模型与健康账号数。
type ProviderModels struct {
	Provider        string               `json:"provider"`
	DisplayName     string               `json:"displayName"`
	HealthyAccounts int                  `json:"healthyAccounts"`
	Models          []SessionModelOption `json:"models"`
}

// OfficialEndpointModels 是一个官方端点的可选模型。
type OfficialEndpointModels struct {
	EndpointID string               `json:"endpointId"`
	Name       string               `json:"name"`
	Protocol   string               `json:"protocol"`
	BaseURL    string               `json:"baseUrl"`
	Models     []SessionModelOption `json:"models"`
}

// SessionModelsResult 是 session.models 的聚合结果。
type SessionModelsResult struct {
	Aggregate           []SessionModelOption     `json:"aggregate"`
	Providers           []ProviderModels         `json:"providers"`
	Official            []OfficialEndpointModels `json:"official"`
	LegacyJetHubWarning bool                     `json:"legacy_jethub_warning"`
}

// SessionSetModelParams 是 session.set_model 的参数。
type SessionSetModelParams struct {
	ID          string `json:"id"`
	ModelSource string `json:"modelSource"`
	ModelID     string `json:"modelId"`
	Reasoning   string `json:"reasoning"`
}

// SessionLastRoute 记录会话最近一轮实际命中的模型路由，供界面透明展示。
type SessionLastRoute struct {
	// RequestedModel 用于区分实际模型相同的不同聚合路由。
	RequestedModel string `json:"requestedModel,omitempty"`
	ContextWindow  int    `json:"contextWindow,omitempty"`
	// Source 取 aggregate、provider、official 或 tier。
	Source string `json:"source"`
	// DisplayName 是来源展示名，如「聚合通道」「WorkBuddy」「官方：DeepSeek 官方 API」。
	DisplayName string `json:"displayName"`
	// Model 是实际调用的模型 ID。
	Model string `json:"model"`
	// Provider 是实际命中的渠道标识；官方端点为 official:<id>。
	Provider string `json:"provider"`
	// ProviderName 是渠道或端点的展示名。
	ProviderName string `json:"providerName"`
	// AccountID 与 AccountName 是实际命中的账号；官方端点无账号时为空。
	AccountID   string `json:"accountId"`
	AccountName string `json:"accountName"`
}

// ApprovalRequest 是一条挂起中的工具审批，可由 session.get 重拉，也可经 session.approve 应答。
type ApprovalRequest struct {
	RequestID string `json:"requestId"`
	Tool      string `json:"tool"`
	// Slice 是调用所属切片或模式标签，用于审批块标题行。
	Slice string `json:"slice"`
	// Summary 是参数摘要，Command 是 shell 类工具的原始命令。
	Summary string `json:"summary"`
	Command string `json:"command"`
}

// QuestionRequest 是一条挂起中的 ask_user 提问。
type QuestionRequest struct {
	RequestID string   `json:"requestId"`
	Question  string   `json:"question"`
	Options   []string `json:"options"`
}

// TierInfo 是一个可用档位，默认档位由 TiersListResult.Default 指出。
type TierInfo struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint"`
	Channel       string `json:"channel"`
	Model         string `json:"model"`
	Reasoning     string `json:"reasoning"`
	ContextWindow int    `json:"contextWindow"`
}

type TiersListResult struct {
	Items   []TierInfo `json:"items"`
	Default string     `json:"default"`
}

// SessionCreatedEvent 是 session.created 与 session.updated 的负载。
type SessionCreatedEvent struct {
	Meta SessionMeta `json:"meta"`
}

// SessionStreamEvent 是 session.stream 的负载，reset 撤回当前步骤尚未落盘的增量。
type SessionStreamEvent struct {
	SessionID string `json:"sessionId"`
	Kind      string `json:"kind"`
	Delta     string `json:"delta"`
}

// SessionEventPayload 是 session.event 的负载；Event 为会话日志事件原文。
type SessionEventPayload struct {
	SessionID string          `json:"sessionId"`
	Event     json.RawMessage `json:"event"`
}

// SessionApprovalEvent 是 session.approval 的负载，携带一条新的挂起审批。
type SessionApprovalEvent struct {
	SessionID string `json:"sessionId"`
	ApprovalRequest
}

// SessionQuestionEvent 是 session.question 的负载，携带一条新的挂起提问。
type SessionQuestionEvent struct {
	SessionID string `json:"sessionId"`
	QuestionRequest
}

// 下发运行状态，与 state.db.dispatches.status 的取值一致。
const (
	DispatchStatusRunning   = "running"
	DispatchStatusQueued    = "queued"
	DispatchStatusDone      = "done"
	DispatchStatusFailed    = "failed"
	DispatchStatusTimeout   = "timeout"
	DispatchStatusCancelled = "cancelled"
)

// 下发结果状态，与执行器结构化结果的 status 枚举一致；空串表示尚无结果。
const (
	DispatchResultDone    = "done"
	DispatchResultPartial = "partial"
	DispatchResultBlocked = "blocked"
)

// DefaultDispatchTimeoutSec 是下发任务的空闲超时秒数默认值，与表 5-2 一致。
const DefaultDispatchTimeoutSec = 900

// LogwatchStreamStatus 是日志跟随流的状态取值。
const (
	LogwatchStatusWaiting   = "waiting"
	LogwatchStatusFollowing = "following"
	LogwatchStatusClosed    = "closed"
	LogwatchStatusError     = "error"
)

// LogLine 的级别取值。
const (
	LogLevelInfo  = "info"
	LogLevelWarn  = "warn"
	LogLevelError = "error"
	LogLevelDebug = "debug"
	LogLevelDim   = "dim"
)

// LogLine 的类别取值。
const (
	LogKindText     = "text"
	LogKindTool     = "tool"
	LogKindThinking = "thinking"
	LogKindStatus   = "status"
	LogKindError    = "error"
	LogKindRaw      = "raw"
)

// DispatchSubmitParams 是 dispatch.submit 的参数，字段与表 5-2 一一对应。
type DispatchSubmitParams struct {
	UserAssignment  *UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *AgentAssignment `json:"agentAssignment,omitempty"`

	RequestID string `json:"requestId,omitempty"`
	// Tier 是档位简称，为空时取配置的默认档位。
	Tier string `json:"tier"`
	// ListID 与 SliceID 组成任务身份的清单编号与切片编号部分。
	ListID  string `json:"listId"`
	SliceID string `json:"sliceId"`
	// Project 是项目根绝对路径，同时作为任务的工作目录。
	Project string `json:"project"`
	// Scratchpad 是日志与结果落盘目录。
	Scratchpad string `json:"scratchpad"`
	// PromptFile 是下发 prompt 文件路径。
	PromptFile string `json:"promptFile"`
	// Title 是任务标题；为空时从切片清单取该切片描述。
	Title string `json:"title"`
	// TimeoutSec 是空闲超时秒数，非正数时取 DefaultDispatchTimeoutSec。
	TimeoutSec int `json:"timeoutSec"`
	// Executor 是执行器模板名（对应 config.yaml 的 executors 段），为空时按内置默认值处理。
	Executor string `json:"executor,omitempty"`
	// Coord 是整段下发坐标，按空白切分为参数后原样并入命令行；为空时取切片清单中的执行坐标。
	// 仅兼容旧入口，请求中的坐标或档位字段不得授予自动路径的手动选型权限。
	Coord string `json:"coord,omitempty"`
	// TaskUID 与 TaskKind 区分独立任务与清单任务；TaskID 为新任务编号，与旧 SliceID 并存。
	TaskUID  string `json:"taskUid,omitempty"`
	TaskKind string `json:"taskKind,omitempty"`
	TaskID   string `json:"taskId,omitempty"`
	// Facts 与 Delegation 携带任务客观特征与委派正文快照。
	Facts      *TaskFacts          `json:"facts,omitempty"`
	Delegation *DelegationSnapshot `json:"delegation,omitempty"`
}

// DispatchRecord 是一条下发运行记录，对应 state.db.dispatches 的一行外加结果摘要。
type DispatchRecord struct {
	RunID string `json:"runId"`
	// TaskKey 是任务身份「项目名/清单编号/切片编号」。
	TaskKey string `json:"taskKey"`
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string `json:"workspacePath"`
	ListID        string `json:"listId"`
	SliceID       string `json:"sliceId"`
	Title         string `json:"title"`
	Tier          string `json:"tier"`
	SessionID     string `json:"sessionId"`
	LogPath       string `json:"logPath"`
	ResultPath    string `json:"resultPath"`
	// Status 取 running、done、failed、timeout 或 cancelled。
	Status string `json:"status"`
	// ExitCode 是执行器退出码，尚未结束时为 -1。
	ExitCode int `json:"exitCode"`
	// FilesChanged 是结果中 files_changed 的条目数。
	FilesChanged int `json:"filesChanged"`
	// ResultStatus 取 done、partial、blocked 或空串。
	ResultStatus string `json:"resultStatus"`
	ErrorMessage string `json:"errorMessage"`
	// StartedAt 与 FinishedAt 是 Unix 毫秒；FinishedAt 为 0 表示尚未结束。
	StartedAt  int64 `json:"startedAt"`
	FinishedAt int64 `json:"finishedAt"`
	// ElapsedSec 是执行耗时秒数。
	ElapsedSec float64 `json:"elapsedSec"`
	// ResultJSON 是结果文件原文摘要，未产出结果时为空。
	ResultJSON json.RawMessage `json:"resultJson,omitempty"`

	// ===== S01 任务受理字段（旧字段与旧契约保持不变）=====

	// RequestID 是调用方提供的幂等键；未提供时为空串，该键不参与冲突判定。
	RequestID string `json:"requestId,omitempty"`
	// Origin 标识受理入口，取 rpc、tool 或 cli；旧行为空串。
	Origin string `json:"origin,omitempty"`
	// Executor 是实际选择的执行器名。
	Executor string `json:"executor,omitempty"`
	// Metadata 是可选业务元数据 JSON。
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// Seq 是受理顺序号，排队按它先到先服务。
	Seq int64 `json:"seq,omitempty"`
	// ===== 智能任务选型与任务档案扩展字段（旧记录缺省仍可读取）=====
	TaskUID       string                     `json:"taskUid,omitempty"`
	TaskKind      string                     `json:"taskKind,omitempty"`
	TaskID        string                     `json:"taskId,omitempty"`
	ParentRunID   string                     `json:"parentRunId,omitempty"`
	Attempt       int                        `json:"attempt,omitempty"`
	SelectionMode string                     `json:"selectionMode,omitempty"`
	Decision      *SelectionDecisionSnapshot `json:"decision,omitempty"`
	// DeliveryStatus 与 ReviewStatus 独立于 Status，分别表达交付结果与评价状态。
	DeliveryStatus string            `json:"deliveryStatus,omitempty"`
	ReviewStatus   string            `json:"reviewStatus,omitempty"`
	ReviewGrade    string            `json:"reviewGrade,omitempty"`
	LatestReview   *TaskReviewRecord `json:"latestReview,omitempty"`
}

// TaskSubmitParams 是通用任务提交的入参；prompt 与 promptFile 二选一。
type TaskSubmitParams struct {
	UserAssignment  *UserAssignment  `json:"userAssignment,omitempty"`
	AgentAssignment *AgentAssignment `json:"agentAssignment,omitempty"`

	// WorkspacePath 是任务工作目录，服务端内部归一化；查询、列表与取消都以此限定范围。
	WorkspacePath string `json:"workspacePath"`
	// RequestID 是重试受理用的幂等键；同键同参返回原运行，同键异参报冲突。
	RequestID string `json:"requestId,omitempty"`
	// Prompt 与 PromptFile 二选一；PromptFile 为相对路径时按 WorkspacePath 解析。
	Prompt     string `json:"prompt"`
	PromptFile string `json:"promptFile"`
	// Title 是任务标题；为空时取切片描述或任务摘要。
	Title string `json:"title"`
	// Executor 是执行器模板名；为空按 self 处理。
	Executor string `json:"executor,omitempty"`
	// Tier 是档位简称；为空取配置默认档位。
	Tier string `json:"tier"`
	// Coord 是执行坐标原文，按空白切分为参数。
	Coord string `json:"coord,omitempty"`
	// TimeoutSec 是空闲超时秒数；非正数取 DefaultDispatchTimeoutSec。
	TimeoutSec int `json:"timeoutSec"`
	// ListID 与 SliceID 可选，提供时用于关联切片视图；普通任务留空。
	ListID  string `json:"listId,omitempty"`
	SliceID string `json:"sliceId,omitempty"`
	// Scratchpad 是日志与结果落盘目录；为空时按工作区与运行隔离补齐。
	Scratchpad string `json:"scratchpad,omitempty"`
	// Metadata 是可选的业务元数据对象。
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// ModelSource、ModelID 与 Reasoning 显式指定模型坐标，与 Tier 二选一。
	ModelSource string `json:"modelSource,omitempty"`
	ModelID     string `json:"modelId,omitempty"`
	Reasoning   string `json:"reasoning,omitempty"`
	// ResultMode 是结果模式：text（默认）、dev-pro 或 json_schema。
	ResultMode string `json:"resultMode,omitempty"`
	// ResultSchema 是 json_schema 模式下的自定义 JSON Schema。
	ResultSchema json.RawMessage `json:"resultSchema,omitempty"`
	// ===== 智能任务选型与任务档案扩展字段（不包含任何手动选型授权标志）=====
	// 以上 Tier、Coord、ModelSource、ModelID、Reasoning 仅保留旧 JSON 兼容，请求声明不能授予手动选型权限。
	// TaskUID 是跨项目稳定任务标识；独立任务独立生成，清单任务按工作区+清单+任务编号归组。
	TaskUID string `json:"taskUid,omitempty"`
	// TaskKind 取 list 或 standalone。
	TaskKind string `json:"taskKind,omitempty"`
	// TaskID 是清单内任务编号（新术语），与旧 SliceID 并存兼容。
	TaskID string `json:"taskId,omitempty"`
	// ParentRunID 在返工、接力或重选时指向上一次运行。
	ParentRunID string `json:"parentRunId,omitempty"`
	// Facts 是主 Agent 提交的客观任务事实，供服务端按策略选型。
	Facts *TaskFacts `json:"facts,omitempty"`
	// Delegation 保存委派正文、技术栈、依赖、参考文件及验收条件快照。
	Delegation *DelegationSnapshot `json:"delegation,omitempty"`
}

// TaskGetParams 是按 runId 取回一条运行记录。
type TaskGetParams struct {
	RunID string `json:"runId"`
	// WorkspacePath 非空时限定到该工作区，跨工作区访问被拒绝。
	WorkspacePath string `json:"workspacePath,omitempty"`
	// IncludeResult 为 true 时附带结果文件原文，默认只返回摘要。
	IncludeResult bool `json:"includeResult,omitempty"`
	// IncludeDecision、IncludeReview 与 IncludeDelegation 控制是否附带选型决策、评价与委派快照。
	IncludeDecision   bool `json:"includeDecision,omitempty"`
	IncludeReview     bool `json:"includeReview,omitempty"`
	IncludeDelegation bool `json:"includeDelegation,omitempty"`
}

// TaskListParams 是任务列表的分页入参。
type TaskListParams struct {
	WorkspacePath string `json:"workspacePath"`
	// Status 按状态过滤；为空返回全部。
	Status string `json:"status,omitempty"`
	// Offset 与 Limit 控制分页；Limit 非正数取默认上限，超过上限被拒绝。
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
	// RequestID 按幂等键过滤，便于核对回执。
	RequestID string `json:"requestId,omitempty"`
	// 以下为可选的任务档案筛选字段，省略时保持旧列表语义。
	TaskUID        string `json:"taskUid,omitempty"`
	TaskKind       string `json:"taskKind,omitempty"`
	ListID         string `json:"listId,omitempty"`
	TaskID         string `json:"taskId,omitempty"`
	SliceID        string `json:"sliceId,omitempty"`
	Category       string `json:"category,omitempty"`
	DeliveryStatus string `json:"deliveryStatus,omitempty"`
	ReviewStatus   string `json:"reviewStatus,omitempty"`
	SelectionMode  string `json:"selectionMode,omitempty"`
	ModelFamily    string `json:"modelFamily,omitempty"`
	ModelVersion   string `json:"modelVersion,omitempty"`
}

// TaskListResult 是任务列表分页结果。
type TaskListResult struct {
	Items  []TaskRecord `json:"items"`
	Total  int          `json:"total"`
	Offset int          `json:"offset"`
	Limit  int          `json:"limit"`
}

// TaskCancelParams 是任务取消入参；排队项取消后不得再启动执行。
type TaskCancelParams struct {
	RunID string `json:"runId"`
	// WorkspacePath 非空时限定到该工作区，越权取消被拒绝。
	WorkspacePath string `json:"workspacePath,omitempty"`
}

// TaskRecord 是通用任务下发的对外记录，字段与 DispatchRecord 对齐并带受理顺序号。
type TaskRecord struct {
	RunID string `json:"runId"`
	// TaskKey 是任务身份；普通任务无清单时按任务标识生成。
	TaskKey string `json:"taskKey"`
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string `json:"workspacePath"`
	ListID        string `json:"listId,omitempty"`
	SliceID       string `json:"sliceId,omitempty"`
	Title         string `json:"title"`
	Tier          string `json:"tier"`
	SessionID     string `json:"sessionId"`
	LogPath       string `json:"logPath"`
	ResultPath    string `json:"resultPath"`
	// Status 取 queued、running、done、failed、timeout、cancelled 或 interrupted。
	Status       string  `json:"status"`
	ExitCode     int     `json:"exitCode"`
	FilesChanged int     `json:"filesChanged"`
	ResultStatus string  `json:"resultStatus"`
	ErrorMessage string  `json:"errorMessage"`
	StartedAt    int64   `json:"startedAt"`
	FinishedAt   int64   `json:"finishedAt"`
	ElapsedSec   float64 `json:"elapsedSec"`
	// ResultJSON 是结果文件原文摘要，未产出结果时为空。
	ResultJSON json.RawMessage `json:"resultJson,omitempty"`
	// RequestID 是本次受理使用的幂等键；未提供时为空串。
	RequestID string `json:"requestId,omitempty"`
	// RequestFingerprint 是受理参数归一化后的摘要。
	RequestFingerprint string `json:"requestFingerprint,omitempty"`
	// Origin 取 rpc、tool 或 cli。
	Origin string `json:"origin,omitempty"`
	// Executor 是实际选择的执行器名。
	Executor string `json:"executor"`
	// Metadata 是可选业务元数据 JSON。
	Metadata json.RawMessage `json:"metadata,omitempty"`
	// Seq 是受理顺序号，排队按它先到先服务。
	Seq int64 `json:"seq"`
	// Reused 表示本次提交命中同一请求键的已有回执，未新建运行。
	Reused bool `json:"reused"`
	// Health 是运行中任务的实时活性快照，仅在 task.wait 等探活返回中按需填充。
	Health *TaskHealth `json:"health,omitempty"`
	// ===== 智能任务选型与任务档案扩展字段（旧任务缺少时仍可读取）=====
	// Status（执行状态）、DeliveryStatus（交付状态）与 ReviewStatus（评价状态）相互独立，
	// 可分别表达执行成功（done）、交付部分完成（partial）和未评价（unreviewed）。
	TaskUID        string                     `json:"taskUid,omitempty"`
	TaskKind       string                     `json:"taskKind,omitempty"`
	TaskID         string                     `json:"taskId,omitempty"`
	ParentRunID    string                     `json:"parentRunId,omitempty"`
	Attempt        int                        `json:"attempt,omitempty"`
	SelectionMode  string                     `json:"selectionMode,omitempty"`
	ModelFamily    string                     `json:"modelFamily,omitempty"`
	ModelVersion   string                     `json:"modelVersion,omitempty"`
	Facts          *TaskFacts                 `json:"facts,omitempty"`
	Delegation     *DelegationSnapshot        `json:"delegation,omitempty"`
	Decision       *SelectionDecisionSnapshot `json:"decision,omitempty"`
	DeliveryStatus string                     `json:"deliveryStatus,omitempty"`
	ReviewStatus   string                     `json:"reviewStatus,omitempty"`
	ReviewGrade    string                     `json:"reviewGrade,omitempty"`
	LatestReview   *TaskReviewRecord          `json:"latestReview,omitempty"`
}

// TaskUpdatedEvent 是 task.updated 的负载。
type TaskUpdatedEvent struct {
	Record TaskRecord `json:"record"`
}

// TaskFinishedEvent 是 task.finished 的负载；字段与 dispatch.finished 对齐，并带 runId 与请求键。
type TaskFinishedEvent struct {
	DispatchFinishedEvent
	RequestID   string `json:"requestId,omitempty"`
	StatusFinal string `json:"finalStatus,omitempty"`
}

type DispatchCancelParams struct {
	RunID string `json:"runId"`
}

type DispatchListParams struct {
	WorkspacePath string `json:"workspacePath"`
}

type DispatchListResult struct {
	Items []DispatchRecord `json:"items"`
}

type DispatchGetParams struct {
	RunID string `json:"runId"`
}

// DispatchFinishedEvent 是 dispatch.finished 的负载，携带本次下发的终态摘要。
type DispatchFinishedEvent struct {
	RunID string `json:"runId"`
	// ExitCode 是执行器退出码。
	ExitCode int `json:"exitCode"`
	// Status 取 done、partial、blocked，表示结构化结果的状态。
	Status       string  `json:"status"`
	FilesChanged int     `json:"filesChanged"`
	LogPath      string  `json:"logPath"`
	ResultPath   string  `json:"resultPath"`
	ElapsedSec   float64 `json:"elapsedSec"`
	// Error 是失败原因，正常结束时为空。
	Error string `json:"error"`
	// StderrDetail 是执行器 stderr 的尾部摘要，供界面直接展示。
	StderrDetail string `json:"stderrDetail"`
}

// SlicesListParams 是 slices.list 的参数。
type SlicesListParams struct {
	WorkspacePath string `json:"workspacePath"`
}

type SlicesListResult struct {
	Items []SliceList `json:"items"`
}

// SliceList 是一份切片清单及其全部切片条目。
type SliceList struct {
	// ListID 是切片清单编号，如 T004。
	ListID string `json:"listId"`
	// FileName 是清单文件名，不含目录。
	FileName string `json:"fileName"`
	// FilePath 是清单文件绝对路径。
	FilePath string `json:"filePath"`
	// Archived 为真表示该清单已归档（位于 Document/归档/<批次>/）；ArchiveName 是批次目录名。
	Archived    bool         `json:"archived"`
	ArchiveName string       `json:"archiveName,omitempty"`
	Slices      []SliceEntry `json:"slices"`
}

// SliceEntry 是切片清单表格的一行，叠加该切片最近一次下发记录。
type SliceEntry struct {
	ID    string `json:"id"`
	Order int    `json:"order"`
	// Description 是切片描述列原文。
	Description string `json:"description"`
	DirStack    string `json:"dirStack"`
	FileScope   string `json:"fileScope"`
	Agent       string `json:"agent"`
	// Granularity 是切片粒度分值。
	Granularity int    `json:"granularity"`
	Category    string `json:"category"`
	Model       string `json:"model"`
	// Coord 是执行坐标。
	Coord string `json:"coord"`
	// Status 是清单中的状态符号。
	Status string `json:"status"`
	Remark string `json:"remark"`
	// DetailPath 是委派详情文件绝对路径，未拆分委派时为空。
	DetailPath string `json:"detailPath"`
	// LatestRun 是该切片最近一次下发记录，从未下发时为 nil。
	LatestRun *DispatchRecord `json:"latestRun,omitempty"`
}

// SlicesChangedEvent 是 slices.changed 的负载。
type SlicesChangedEvent struct {
	WorkspacePath string `json:"workspacePath"`
}

// LogwatchOpenParams 是 logwatch.open 的参数。
type LogwatchOpenParams struct {
	// Path 是待跟随的日志文件路径。
	Path string `json:"path"`
	// Format 是日志格式，取 auto、codex、claude、agy、agy-wsl、kimi、myagent、plain 或 raw；为空按 auto 处理。
	Format string `json:"format"`
	Title  string `json:"title"`
	// WorkspacePath 是该日志所属工作目录，用于按目录列出跟随流。
	WorkspacePath string `json:"workspacePath"`
	// RunID 是关联的下发记录，手动打开的日志留空。
	RunID string `json:"runId"`
}

// LogStreamMeta 是一条日志跟随流的元数据。
type LogStreamMeta struct {
	StreamID string `json:"streamId"`
	Path     string `json:"path"`
	Format   string `json:"format"`
	Title    string `json:"title"`
	// WorkspacePath 是归一化后的工作目录路径。
	WorkspacePath string `json:"workspacePath"`
	RunID         string `json:"runId"`
	// Status 取 waiting、following、closed 或 error。
	Status string `json:"status"`
	// NextSeq 是下一个可读行的序号，客户端据此续读。
	NextSeq int64 `json:"nextSeq"`
}

type LogwatchCloseParams struct {
	StreamID string `json:"streamId"`
}

type LogwatchListParams struct {
	// WorkspacePath 为空时返回全部跟随流。
	WorkspacePath string `json:"workspacePath"`
}

type LogwatchListResult struct {
	Items []LogStreamMeta `json:"items"`
}

type LogwatchTailParams struct {
	StreamID string `json:"streamId"`
	// AfterSeq 只返回序号大于它的行；为 0 时从缓冲区最早一行开始。
	AfterSeq int64 `json:"afterSeq"`
	// Limit 限制返回行数，非正数时由服务端取默认上限。
	Limit int `json:"limit"`
}

type LogwatchTailResult struct {
	// HasMore 表示本页因帧大小提前截断，须从末行序号续读。
	HasMore bool      `json:"hasMore,omitempty"`
	Lines   []LogLine `json:"lines"`
}

// LogLine 是一条已解析的日志行。
type LogLine struct {
	// Seq 是该流内单调递增的行序号。
	Seq int64 `json:"seq"`
	// Timestamp 是来源事件自带的时间，Unix 毫秒；来源未提供时为 0，不伪造接收时间。
	Timestamp int64 `json:"timestamp"`
	// ReceivedAt 是跟随器接收到该行的本地时间，Unix 毫秒，与来源时间分开。
	ReceivedAt int64 `json:"receivedAt"`
	// Level 取 info、warn、error、debug 或 dim。
	Level string `json:"level"`
	// Kind 取 text、tool、thinking、status、error 或 raw。
	Kind string `json:"kind"`
	// Summary 是解析后可读的一行摘要。
	Summary string `json:"summary"`
	// Raw 是原始行原文。
	Raw     string `json:"raw"`
	IsError bool   `json:"isError"`
	// Detail 是原始事件确有依据的结构化信息；来源未提供时为空。
	Detail *LogLineDetail `json:"detail,omitempty"`
}

// LogwatchLineEvent 是 logwatch.line 的负载。
type LogwatchLineEvent struct {
	StreamID string  `json:"streamId"`
	Line     LogLine `json:"line"`
}

// LogwatchStatusEvent 是 logwatch.status 的负载。
type LogwatchStatusEvent struct {
	StreamID string `json:"streamId"`
	// Status 取 waiting、following、closed 或 error。
	Status  string `json:"status"`
	Message string `json:"message"`
}

// ===== M3：渠道中心与本地网关 =====

// 渠道标识；本轮移植范围收窄为 6 家，与架构设计 8.2 节的收窄口径一致。
const (
	ProviderWorkbuddy = "workbuddy"
	ProviderBuddy     = "buddy"
	ProviderQwenwork  = "qwenwork"
	ProviderTrae      = "trae"
	ProviderCodearts  = "codearts"
	ProviderRaccoon   = "raccoon"
)

// ProviderIDs 按界面卡片缺省顺序列出 6 家渠道，调用方不得原地修改返回值。
func ProviderIDs() []string {
	return []string{ProviderWorkbuddy, ProviderBuddy, ProviderQwenwork, ProviderTrae, ProviderCodearts, ProviderRaccoon}
}

// 账号状态取值，与 provider_accounts.status 的取值一致。
const (
	AccountStatusOK         = "ok"
	AccountStatusExpired    = "expired"
	AccountStatusInvalid    = "invalid"
	AccountStatusDisabled   = "disabled"
	AccountStatusRefreshing = "refreshing"
)

// 聚合路由排序模式，与 aggregate_settings.order_mode 的取值一致。
const (
	AggregateOrderExpiry = "expiry"
	AggregateOrderManual = "manual"
)

// 登录步骤事件的状态取值。
const (
	LoginStatusRunning = "running"
	LoginStatusDone    = "done"
	LoginStatusError   = "error"
	LoginStatusCancel  = "cancelled"
)

// 续期日志的动作与结果取值。
const (
	RefreshActionRefresh = "refresh"
	RefreshActionProbe   = "probe"
	RefreshActionSwitch  = "switch"
	RefreshActionLogin   = "login"
	RefreshActionMigrate = "migrate"

	RefreshStatusOK      = "ok"
	RefreshStatusFailed  = "failed"
	RefreshStatusSkipped = "skipped"
)

// 账本汇总范围取值，对应 providers.ledger.summary 的 range 参数。
const (
	LedgerRangeToday = "today"
	LedgerRange7d    = "7d"
	LedgerRange30d   = "30d"
	LedgerRangeAll   = "all"
)

// DefaultGatewayPort 是独立本地网关的缺省端口，与本机 DSH 的 8326 错开。
const DefaultGatewayPort = 8327

// GatewayStatus 是本地网关的运行状态；Token 为掩码后的访问令牌，CopyToken 是可复制的明文令牌。
type GatewayStatus struct {
	Enabled bool   `json:"enabled"`
	Running bool   `json:"running"`
	Host    string `json:"host"`
	Port    int    `json:"port"`
	// AllowLan 表示是否允许局域网访问（true 时监听 0.0.0.0）。
	AllowLan bool `json:"allowLan"`
	// BaseURL 是 OpenAI 兼容基址，形如 http://127.0.0.1:8327/v1。
	BaseURL string `json:"baseUrl"`
	// TokenMasked 是掩码后的访问令牌，用于界面展示。
	TokenMasked string `json:"tokenMasked"`
	// Token 是可直接复制的完整访问令牌，仅在 providers.overview 中下发。
	Token string `json:"token"`
	// APIKeyFile 是访问令牌文件路径。
	APIKeyFile string `json:"apiKeyFile"`
	// Error 是网关启动失败的原因，正常运行时为空串。
	Error string `json:"error"`
}

// ProvidersGatewayStatusResult 是 providers.gateway.status 的结果。
type ProvidersGatewayStatusResult struct {
	Status GatewayStatus `json:"status"`
}

// ProvidersGatewayUpdateParams 是 providers.gateway.update 的参数；nil 字段保持不变。
type ProvidersGatewayUpdateParams struct {
	Enabled  *bool `json:"enabled"`
	AllowLan *bool `json:"allowLan"`
}

// GatewayModelEntry 是网关暴露的一个模型条目，按供应商分组时附带 supports_vision 标记。
type GatewayModelEntry struct {
	ID             string `json:"id"`
	Provider       string `json:"provider"`
	Model          string `json:"model"`
	Name           string `json:"name"`
	SupportsVision bool   `json:"supports_vision"`
	SupportsTools  bool   `json:"supports_tools"`
	ContextWindow  int    `json:"context_window"`
}

// GatewayProviderModels 是一组供应商下的模型清单。
type GatewayProviderModels struct {
	Provider    string              `json:"provider"`
	DisplayName string              `json:"displayName"`
	Models      []GatewayModelEntry `json:"models"`
	Error       string              `json:"error,omitempty"`
}

// ProvidersGatewayModelsResult 是 providers.gateway.models 的结果。
type ProvidersGatewayModelsResult struct {
	Providers []GatewayProviderModels `json:"providers"`
}

// GatewayReasoningEffort 是一个真实思考档位及其规范名写法。
type GatewayReasoningEffort struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Canonical string `json:"canonical,omitempty"`
}

// GatewayReasoningEffortResolution 描述某个规范档位打到模型上的结局。
type GatewayReasoningEffortResolution struct {
	Requested string `json:"requested"`
	Outcome   string `json:"outcome"`
	Applied   string `json:"applied,omitempty"`
}

// GatewayModelReasoningEfforts 是一个模型的思考档位映射对照。
type GatewayModelReasoningEfforts struct {
	ID            string                             `json:"id"`
	Efforts       []GatewayReasoningEffort           `json:"efforts"`
	Default       string                             `json:"default,omitempty"`
	OpenAIEfforts []string                           `json:"openai_efforts"`
	Resolutions   []GatewayReasoningEffortResolution `json:"resolutions"`
}

// ProvidersGatewayEffortsResult 是 providers.gateway.efforts 的结果。
type ProvidersGatewayEffortsResult struct {
	Object    string                         `json:"object"`
	Canonical []string                       `json:"canonical"`
	Data      []GatewayModelReasoningEfforts `json:"data"`
}

// ProviderCard 是渠道中心的一张渠道卡片。
type ProviderCard struct {
	SupportsCheckin bool `json:"supportsCheckin"`
	// SupportsOnboarding 表示该渠道支持领取一次性新手/登录奖励。
	SupportsOnboarding bool `json:"supports_onboarding"`
	// SupportsPermanentLock 表示该渠道支持「锁定永久积分」保护。
	SupportsPermanentLock bool `json:"supports_permanent_lock"`
	// PermanentLocked 表示该渠道当前是否已开启永久积分锁。
	PermanentLocked   bool   `json:"permanent_locked"`
	EnabledModelCount int    `json:"enabledModelCount"`
	TotalModelCount   int    `json:"totalModelCount"`
	Provider          string `json:"provider"`
	// DisplayName 是渠道展示名。
	DisplayName string `json:"displayName"`
	Enabled     bool   `json:"enabled"`
	OrderIndex  int    `json:"orderIndex"`
	// AccountCount 是该渠道的全部账号数。
	AccountCount int `json:"accountCount"`
	// HealthyCount 是状态为 ok 且启用的账号数。
	HealthyCount int `json:"healthyCount"`
	// EnabledCount 是启用的账号数。
	EnabledCount int `json:"enabledCount"`
	// Quota 是该渠道账号额度汇总。
	Quota ProviderQuotaSummary `json:"quota"`
	// LastRefreshAt 是该渠道最近一次成功续期时间，Unix 毫秒；0 表示从未续期。
	LastRefreshAt int64 `json:"lastRefreshAt"`
	// LastError 是该渠道最近一次失败摘要，正常时为空串。
	LastError string `json:"lastError"`
}

type ProviderModelParams struct {
	Provider string `json:"provider"`
	ModelID  string `json:"modelId"`
}

type ProviderModelSetDisabledParams struct {
	Provider string `json:"provider"`
	ModelID  string `json:"modelId"`
	Disabled bool   `json:"disabled"`
}

type ProviderModelsSetDisabledBatchParams struct {
	Provider string   `json:"provider"`
	ModelIDs []string `json:"modelIds"`
	Disabled bool     `json:"disabled"`
}

type ProviderModelsListParams struct {
	Provider string `json:"provider"`
}

type ProviderModelStatus struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"context_window"`
	Reasoning     bool   `json:"reasoning"`
	Disabled      bool   `json:"disabled"`
	Dead          bool   `json:"dead"`
	DeadReason    string `json:"dead_reason"`
	DeadAt        int64  `json:"dead_at"`
}

type ProviderModelsListItem struct {
	Provider string                `json:"provider"`
	Models   []ProviderModelStatus `json:"models"`
	Error    string                `json:"error,omitempty"`
}

type ProviderModelsListResult struct {
	Providers []ProviderModelsListItem `json:"providers"`
}

type ProvidersBalancesParams struct {
	// Force 为真时才联网更新额度，否则只读本地快照。
	Force bool `json:"force"`
}

type ProviderBalanceAccount struct {
	Status      string           `json:"status"`
	ID          string           `json:"id"`
	Nickname    string           `json:"nickname"`
	Enabled     bool             `json:"enabled"`
	ExpiresAt   int64            `json:"expiresAt"`
	Refreshable bool             `json:"refreshable"`
	OrderIndex  int              `json:"order_index"`
	ProxyURL    string           `json:"proxy_url"`
	RateLimits  map[string]int64 `json:"rateLimits"`
	Quota       json.RawMessage  `json:"quota"`
	Error       string           `json:"error,omitempty"`
}

type ProviderBalanceRow struct {
	Provider      string                   `json:"provider"`
	Name          string                   `json:"name"`
	Enabled       bool                     `json:"enabled"`
	EnabledModels []string                 `json:"enabledModels"`
	Accounts      []ProviderBalanceAccount `json:"accounts"`
	Error         string                   `json:"error,omitempty"`
}

type OfficialBalanceRow struct {
	// Unqueried 表示当前端点尚无可用快照，不能据此判定账户不可用。
	Unqueried bool                   `json:"unqueried,omitempty"`
	ID        string                 `json:"id"`
	Name      string                 `json:"name"`
	Result    EndpointsBalanceResult `json:"result"`
}

type ProvidersBalancesResult struct {
	ExpiringWindowDays int                  `json:"expiringWindowDays"`
	Providers          []ProviderBalanceRow `json:"providers"`
	Official           []OfficialBalanceRow `json:"official"`
}

type ProvidersCheckinParams struct {
	Provider  string `json:"provider"`
	AccountID string `json:"accountId"`
}

type ProviderCheckinItem struct {
	Provider       string  `json:"provider"`
	AccountID      string  `json:"accountId"`
	Claimed        bool    `json:"claimed"`
	AlreadyClaimed bool    `json:"alreadyClaimed"`
	Amount         float64 `json:"amount"`
	Unit           string  `json:"unit"`
	Message        string  `json:"message"`
	Error          string  `json:"error,omitempty"`
}

type ProvidersCheckinResult struct {
	Items  []ProviderCheckinItem `json:"items"`
	Totals map[string]float64    `json:"totals"`
}

// ProviderPermanentLockParams 是 providers.permanent_lock.set 的参数。
type ProviderPermanentLockParams struct {
	Provider string `json:"provider"`
	Locked   bool   `json:"locked"`
}

// ProviderPermanentLockResult 是永久积分锁开关的最新状态。
type ProviderPermanentLockResult struct {
	Provider   string `json:"provider"`
	Locked     bool   `json:"locked"`
	WindowDays int    `json:"window_days,omitempty"`
}

// ProviderOrderSetParams 是 providers.provider_order.set 的参数。
type ProviderOrderSetParams struct {
	Providers []string `json:"providers"`
}

// ProvidersOnboardingClaimParams 是 providers.onboarding.claim 的参数。
type ProvidersOnboardingClaimParams struct {
	Provider  string `json:"provider"`
	AccountID string `json:"accountId"`
}

// ProvidersOnboardingClaimResult 是一次性新手/登录奖励的领取结果。
type ProvidersOnboardingClaimResult struct {
	Provider       string  `json:"provider"`
	AccountID      string  `json:"accountId"`
	Claimed        bool    `json:"claimed"`
	AlreadyClaimed bool    `json:"alreadyClaimed"`
	Amount         float64 `json:"amount"`
	Unit           string  `json:"unit"`
	Message        string  `json:"message"`
	Error          string  `json:"error,omitempty"`
}

// ProviderQuotaSummary 是渠道额度汇总，单位与各渠道自身口径一致。
type ProviderQuotaSummary struct {
	// Remaining 是剩余额度；Unknown 为 true 时该值无意义。
	Remaining float64 `json:"remaining"`
	// Total 是总额度；Unknown 为 true 时该值无意义。
	Total float64 `json:"total"`
	// Unit 是额度单位，如 credit、usd、request。
	Unit string `json:"unit"`
	// Unknown 表示渠道未提供额度信息。
	Unknown bool `json:"unknown"`
}

// AccountInfo 是账号的非敏感元数据；凭据正文永不下发。
type AccountInfo struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Nickname string `json:"nickname"`
	Enabled  bool   `json:"enabled"`
	// Status 取 ok、expired、invalid、disabled 或 refreshing。
	Status string `json:"status"`
	// Refreshable 表示该账号支持静默续期。
	Refreshable bool   `json:"refreshable"`
	LastError   string `json:"lastError"`
	// CreatedAt 是 Unix 毫秒。
	CreatedAt int64 `json:"createdAt"`
	// ExpiresAt 是凭据到期时间，Unix 毫秒；0 表示永久或未知。
	ExpiresAt int64 `json:"expiresAt"`
	// LastRefreshAt 是最近一次成功续期时间，Unix 毫秒；0 表示从未续期。
	LastRefreshAt int64 `json:"lastRefreshAt"`
	// OrderIndex 是该账号在渠道内的优先级顺序。
	OrderIndex int `json:"order_index"`
	// ProxyURL 是脱敏后的出口代理 URL，空串表示未配置。
	ProxyURL string `json:"proxy_url"`
	// RateLimits 是该账号的限流快照。
	RateLimits json.RawMessage `json:"rateLimits"`
	Quota      json.RawMessage `json:"quota"`
	Meta       json.RawMessage `json:"meta"`
}

// AccountReorderParams 是 providers.account.reorder 的参数。
type AccountReorderParams struct {
	Provider   string   `json:"provider"`
	AccountIDs []string `json:"accountIds"`
}

// AccountSetProxyParams 是 providers.account.set_proxy 的参数。
type AccountSetProxyParams struct {
	AccountID string `json:"accountId"`
	ProxyURL  string `json:"proxyUrl"`
}

// AccountTestParams 是 providers.account.test 的参数。
type AccountTestParams struct {
	AccountID string `json:"accountId"`
	ModelID   string `json:"modelId,omitempty"`
}

// AccountTestResult 是用最小对话请求实测推理连通性的结果。
type AccountTestResult struct {
	OK        bool   `json:"ok"`
	LatencyMs int64  `json:"latency_ms"`
	Reply     string `json:"reply"`
	Error     string `json:"error"`
}

// AccountRetestParams 是 providers.account.retest 的参数；AccountID 与 Provider 二选一。
type AccountRetestParams struct {
	AccountID string `json:"accountId,omitempty"`
	Provider  string `json:"provider,omitempty"`
}

// AccountRetestItem 是单个限流账号的重测结果。
type AccountRetestItem struct {
	AccountID string `json:"accountId"`
	ModelID   string `json:"modelId"`
	OK        bool   `json:"ok"`
	Cleared   bool   `json:"cleared"`
	LatencyMs int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
}

// AccountRetestResult 是重测结果汇总。
type AccountRetestResult struct {
	Items        []AccountRetestItem `json:"items"`
	ClearedCount int                 `json:"clearedCount"`
}

// AccountResetParams 是 providers.account.reset 的参数；AccountID 与 Provider 二选一。
type AccountResetParams struct {
	AccountID string `json:"accountId,omitempty"`
	Provider  string `json:"provider,omitempty"`
}

// AccountResetResult 是限流冷却清除结果。
type AccountResetResult struct {
	ClearedCount int `json:"clearedCount"`
}

// LedgerUsageSummary 是一组请求的 Token 用量。
type LedgerUsageSummary struct {
	Requests         int64 `json:"requests"`
	InputTokens      int64 `json:"inputTokens"`
	OutputTokens     int64 `json:"outputTokens"`
	CacheReadTokens  int64 `json:"cacheReadTokens"`
	CacheWriteTokens int64 `json:"cacheWriteTokens"`
}

// LedgerDailyPoint 是按日用量序列的一个点，Day 格式 YYYY-MM-DD。
type LedgerDailyPoint struct {
	Day string `json:"day"`
	LedgerUsageSummary
}

// LedgerProviderRow 是按渠道汇总的一行。
type LedgerProviderRow struct {
	Provider string `json:"provider"`
	LedgerUsageSummary
}

// LedgerModelRow 是按模型汇总的一行。
type LedgerModelRow struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	LedgerUsageSummary
}

// LedgerTaskRow 是按任务身份汇总的一行；Provider 与 Model 仅在该任务只用了一个渠道一个模型时非空。
type LedgerTaskRow struct {
	TaskID   string `json:"taskId"`
	Title    string `json:"title"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	LedgerUsageSummary
	FirstTs int64 `json:"firstTs"`
	LastTs  int64 `json:"lastTs"`
}

// ProvidersOverviewResult 是渠道中心总览：网关状态、渠道卡片、账号详情与今日用量。
type ProvidersOverviewResult struct {
	Gateway GatewayStatus `json:"gateway"`
	// ExpiringWindowDays 是临期积分判定窗口（天），用于前端分档 Tooltip 说明。
	ExpiringWindowDays int `json:"expiringWindowDays"`
	// Providers 按设置顺序列出 6 家渠道的卡片。
	Providers []ProviderCard `json:"providers"`
	// Accounts 是全部账号详情，按渠道与创建时间排序。
	Accounts []AccountInfo `json:"accounts"`
	// TodayUsage 是今日总用量。
	TodayUsage LedgerUsageSummary `json:"todayUsage"`
}

// ProviderSetEnabledParams 是 providers.set_enabled 的参数。
type ProviderSetEnabledParams struct {
	Provider string `json:"provider"`
	Enabled  bool   `json:"enabled"`
}

// AccountSetEnabledParams 是 providers.account.set_enabled 的参数。
type AccountSetEnabledParams struct {
	AccountID string `json:"accountId"`
	Enabled   bool   `json:"enabled"`
}

// AccountDeleteParams 是 providers.account.delete 的参数。
type AccountDeleteParams struct {
	AccountID string `json:"accountId"`
}

// AccountRefreshParams 是 providers.account.refresh 的参数。
type AccountRefreshParams struct {
	AccountID string `json:"accountId"`
}

// AccountProbeParams 是 providers.account.probe 的参数。
type AccountProbeParams struct {
	AccountID string `json:"accountId"`
}

// AccountActionResult 是单账号动作（续期、探测）的结果摘要。
type AccountActionResult struct {
	AccountID string `json:"accountId"`
	// Action 取 refresh、probe、switch、login 之一。
	Action string `json:"action"`
	// Status 取 ok、failed 或 skipped。
	Status string `json:"status"`
	// Message 是可直接展示的结论摘要。
	Message string `json:"message"`
	// ExpiresAt 是动作后的凭据到期时间，Unix 毫秒；0 表示未知。
	ExpiresAt int64 `json:"expiresAt"`
}

// AccountLoginStartParams 是 providers.account.login.start 的参数。
type AccountLoginStartParams struct {
	Provider string `json:"provider"`
	// AccountID 为空表示新增账号，非空表示重新登录到既有账号。
	AccountID string `json:"accountId"`
}

// AccountLoginTicket 是登录流程启动后的句柄，步骤进度经 provider.login 事件推送。
type AccountLoginTicket struct {
	LoginID  string `json:"loginId"`
	Provider string `json:"provider"`
	// Status 取 running、done、error 或 cancelled。
	Status string `json:"status"`
}

// AccountLoginCancelParams 是 providers.account.login.cancel 的参数。
type AccountLoginCancelParams struct {
	LoginID string `json:"loginId"`
}

// LoginStepEvent 是 provider.login 的负载：步骤化登录进度。
type LoginStepEvent struct {
	LoginID  string `json:"loginId"`
	Provider string `json:"provider"`
	// Step 是步骤序号，从 1 开始。
	Step    int    `json:"step"`
	Message string `json:"message"`
	// VerifyURL 是需要用户在浏览器中打开的验证地址，无则空串。
	VerifyURL string `json:"verifyUrl"`
	// UserCode 是需要用户填写的设备码，无则空串。
	UserCode string `json:"userCode"`
	// QRData 是二维码载荷，无则空串。
	QRData string `json:"qrData"`
	// Done 表示该步骤之后登录已结束。
	Done bool `json:"done"`
	// Error 是失败原因，成功时为空串。
	Error string `json:"error"`
	// FriendlyHint 是面向用户的中文提示，可直接展示。
	FriendlyHint string `json:"friendlyHint"`
}

// ProvidersRefreshAllParams 是 providers.refresh_all 的参数。
type ProvidersRefreshAllParams struct {
	// Provider 为空表示全部启用渠道。
	Provider string `json:"provider"`
}

// ProvidersRefreshAllResult 是批量续期的结果摘要。
type ProvidersRefreshAllResult struct {
	// Total 是参与本轮的账号数。
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

// AggregateGetParams 是 providers.aggregate.get 的参数。
type AggregateGetParams struct {
	// Force 为 true 时绕过渠道目录的 60 秒 TTL 缓存重新读取（面板「刷新」按钮专用）。
	// 只有显式刷新才绕缓存：其余调用方继续走缓存，否则每次读配置都会全渠道扇出上游。
	Force bool `json:"force"`
}

// AggregateResult 是聚合路由配置的读取与写入结果。
type AggregateResult struct {
	// OrderMode 取 expiry 或 manual。
	OrderMode string `json:"orderMode"`
	// Merges 是手工合并映射：provider → realId → 目标虚拟模型 key。
	Merges json.RawMessage `json:"merges"`
	// Allowed 是显式允许参与轮换的候选。
	Allowed json.RawMessage `json:"allowed"`
	// Rejections 是拒绝参与轮换的候选。
	Rejections json.RawMessage `json:"rejections"`
	// Order 是手工排序表：虚拟模型 → 有序候选键数组。
	Order json.RawMessage `json:"order"`
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64 `json:"updatedAt"`
	// Models 是聚合目录摘要：含每个逻辑模型的 blocker 与候选三态 state。
	Models []AggregateModelSummary `json:"models"`
}

// AggregateModelSummary 是聚合目录里的一个逻辑模型摘要。
type AggregateModelSummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Blocker 取 none、all_rejected、all_default_rejected 或 mixed。
	Blocker    string                      `json:"blocker"`
	Candidates []AggregateCandidateSummary `json:"candidates"`
}

// AggregateCandidateSummary 是逻辑模型下的单条候选摘要。
type AggregateCandidateSummary struct {
	Provider    string  `json:"provider"`
	RealID      string  `json:"realId"`
	RealName    string  `json:"realName"`
	Price       float64 `json:"price"`
	PriceKnown  bool    `json:"priceKnown"`
	Free        bool    `json:"free"`
	State       string  `json:"state"`
	ExpiryWired bool    `json:"expiryWired"`
	Available   bool    `json:"available"`
	// Via 是候选归属来源，取 id、name、patch 或 user，与 aggregate/canonical.go 的判据同源。
	Via string `json:"via"`
	// ViaPatch 表示该候选靠显式补丁归一：规格要求补丁条目必须人工核查，
	// 前端据此渲染「⚠️ 补丁」角标作为提醒，不得省掉。
	ViaPatch bool `json:"viaPatch"`
	// Fallback 表示该候选所属渠道是兜底渠道（恒排在所有非兜底候选之后）。
	Fallback bool `json:"fallback"`
}

// AggregateRejectionsResult 是拒绝表与白名单的读写结果：前端据两张表渲染候选三态。
// 两者必须同时回：只回拒绝表会让白名单条目在下一次点击前一直是陈旧值。
type AggregateRejectionsResult struct {
	Rejections json.RawMessage `json:"rejections"`
	Allowed    json.RawMessage `json:"allowed"`
}

// AggregateTablesResult 是四张表（合并/拒绝/白名单/顺序）的读写结果。
// 合并表改变候选归属，四张表都可能随之变化，故一起回，供前端精确校正本地状态。
type AggregateTablesResult struct {
	Merges     json.RawMessage `json:"merges"`
	Rejections json.RawMessage `json:"rejections"`
	Allowed    json.RawMessage `json:"allowed"`
	Order      json.RawMessage `json:"order"`
}

// AggregateRejectNonExpiringResult 是一键「拒绝非临期」的结果。
type AggregateRejectNonExpiringResult struct {
	// Cleared 是被清掉的白名单候选条数；0 不是错误（幂等点击）。
	Cleared int             `json:"cleared"`
	Allowed json.RawMessage `json:"allowed"`
}

// AggregateClearRejectedParams 是 providers.aggregate.clear_rejected 的参数：
// 字段为 nil 表示该维度不参与筛选（都省略即清空全表）。
// canonicalId 与 provider 同时给出时清掉该虚拟模型下该渠道的整层记录 —— 这正是 D4
// 「拒绝键全失配 ⇒ 渠道级拒绝」降级后的恢复写路径：只删当前 realId 会让漂移的旧键继续
// 满足降级判据，界面显示「参与轮换」而宿主仍拒绝。
type AggregateClearRejectedParams struct {
	CanonicalID *string `json:"canonicalId"`
	Provider    *string `json:"provider"`
}

// AggregateActiveProviderParams 是 providers.aggregate.active_provider 的参数。
type AggregateActiveProviderParams struct {
	// CanonicalID 为空表示不限虚拟模型，回最近一次成功转发的渠道。
	CanonicalID string `json:"canonicalId"`
}

// AggregateActiveProviderResult 是最近一次成功转发的落点渠道；无历史时为空串。
type AggregateActiveProviderResult struct {
	// Provider 为空表示没有历史（前端据此不渲染用量徽标），不是错误。
	Provider string `json:"provider"`
}

// AggregateSetMergeParams 是 providers.aggregate.set_merge 的参数。
type AggregateSetMergeParams struct {
	Provider string `json:"provider"`
	RealID   string `json:"realId"`
	// Target 为空表示恢复自动归并；非空为手工合并的目标虚拟模型键。
	Target string `json:"target"`
	// FromCanonicalID 是该候选此刻所属的虚拟模型 key：候选换归属时，
	// 拒绝/白名单/顺序表里挂在旧 key 下的该候选条目要随同一次写入迁到新 key。
	FromCanonicalID string `json:"fromCanonicalId"`
}

// AggregateClearMergesParams 是 providers.aggregate.clear_merges 的参数。
type AggregateClearMergesParams struct {
	// Provider 为 nil 表示清空全部渠道；给出空串视为字段写错，按非法参数拒绝。
	Provider *string `json:"provider"`
}

// AggregateProbeExpiryParams 是 providers.aggregate.probe_expiry 的参数。
type AggregateProbeExpiryParams struct {
	// Model 是逻辑模型键，可带 aggregate/ 前缀。
	Model string `json:"model"`
}

// AggregateProbeExpiryResult 是实时临期探测结果。
type AggregateProbeExpiryResult struct {
	Model      string                     `json:"model"`
	Candidates []AggregateExpiryCandidate `json:"candidates"`
}

// AggregateExpiryCandidate 是单条候选的临期探测结果。
type AggregateExpiryCandidate struct {
	Provider   string  `json:"provider"`
	RealID     string  `json:"realId"`
	Price      float64 `json:"price"`
	PriceKnown bool    `json:"priceKnown"`
	Free       bool    `json:"free"`
	State      string  `json:"state"`
	// ExpiryAt 是实际到期时刻：-1 不可用、MaxInt64 长期无到期、0 未知、其余为 Unix 毫秒。
	ExpiryAt int64  `json:"expiryAt"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

// ProvidersSettingsResult 是渠道中心全局开关的读写结果。
type ProvidersSettingsResult struct {
	// SessionBalance 是会话亲和均衡总开关，默认开启。
	SessionBalance bool `json:"sessionBalance"`
	// AutoCheckin 是每日自动签到总开关，默认开启。
	AutoCheckin bool `json:"autoCheckin"`
	// NativeSearch 是原生搜索开关，默认关闭。
	NativeSearch bool `json:"nativeSearch"`
	// AutoCheckinExcluded 是按渠道排除自动签到的渠道标识列表。
	AutoCheckinExcluded []string `json:"autoCheckinExcluded"`
}

// ProvidersSettingsSetParams 是 providers.settings.set 的参数；nil 字段保持不变。
type ProvidersSettingsSetParams struct {
	SessionBalance      *bool    `json:"sessionBalance"`
	AutoCheckin         *bool    `json:"autoCheckin"`
	NativeSearch        *bool    `json:"nativeSearch"`
	AutoCheckinExcluded []string `json:"autoCheckinExcluded"`
}

// AggregateUpdateParams 是 providers.aggregate.update 的参数；RawMessage 为 nil 的字段保持不变。
type AggregateUpdateParams struct {
	OrderMode  *string         `json:"orderMode"`
	Merges     json.RawMessage `json:"merges"`
	Allowed    json.RawMessage `json:"allowed"`
	Rejections json.RawMessage `json:"rejections"`
	Order      json.RawMessage `json:"order"`
}

// LedgerSummaryParams 是 providers.ledger.summary 的参数。
type LedgerSummaryParams struct {
	// Range 取 today、7d、30d 或 all；为空按 today 处理。
	Range string `json:"range"`
}

// LedgerSummaryResult 是按范围汇总的用量看板数据。
type LedgerSummaryResult struct {
	// Range 是实际生效的范围取值。
	Range string `json:"range"`
	// From 与 To 是生效的日期区间，格式 YYYY-MM-DD。
	From string `json:"from"`
	To   string `json:"to"`
	// Total 是区间总用量。
	Total LedgerUsageSummary `json:"total"`
	// Daily 是按日序列，无数据的日期补零，供折线图直接使用。
	Daily []LedgerDailyPoint `json:"daily"`
	// ByProvider 是按渠道汇总，用量倒序。
	ByProvider []LedgerProviderRow `json:"byProvider"`
	// ByModel 是按模型汇总，用量倒序。
	ByModel []LedgerModelRow `json:"byModel"`
	// ByTask 是按任务汇总，最近使用倒序。
	ByTask []LedgerTaskRow `json:"byTask"`
}

// RefreshLogsListParams 是 providers.logs.list 的参数。
type RefreshLogsListParams struct {
	// Provider 与 Status 为空表示不筛选。
	Provider  string `json:"provider"`
	Status    string `json:"status"`
	AccountID string `json:"accountId"`
	// BeforeTs 只返回早于它的记录，用于翻页；0 表示不限。
	BeforeTs int64 `json:"beforeTs"`
	// Limit 是返回条数上限，非正数时由服务端取默认上限。
	Limit int `json:"limit"`
}

// RefreshLogsListResult 是续期与活动日志的一页结果。
type RefreshLogsListResult struct {
	Items []RefreshLogItem `json:"items"`
}

// RefreshLogItem 是一条续期或活动日志。
type RefreshLogItem struct {
	ID uint64 `json:"id"`
	// Ts 是 Unix 毫秒。
	Ts        int64  `json:"ts"`
	Provider  string `json:"provider"`
	AccountID string `json:"accountId"`
	Action    string `json:"action"`
	Status    string `json:"status"`
	Summary   string `json:"summary"`
	Detail    string `json:"detail"`
}

// RefreshLogEvent 是 provider.refresh_log 的负载，携带刚落库的一条活动日志。
type RefreshLogEvent struct {
	Item RefreshLogItem `json:"item"`
}

// MigrateSourcePreview 是一个迁移来源的只读预览。
type MigrateSourcePreview struct {
	// Name 是来源标识，如 state、token-ledger、auto-checkin、contacts。
	Name string `json:"name"`
	// Path 是来源文件绝对路径。
	Path string `json:"path"`
	// Exists 表示来源文件是否存在。
	Exists bool `json:"exists"`
	// Items 是预计导入的条目数。
	Items int `json:"items"`
	// Note 是对不可导入内容的说明，正常时为空串。
	Note string `json:"note"`
}

// MigratePreviewResult 是 migrate.preview 的只读结果，不产生任何写入。
type MigratePreviewResult struct {
	// Sources 逐项列出迁移来源。
	Sources []MigrateSourcePreview `json:"sources"`
	// Providers 是预计导入的渠道启停条目数。
	Providers int `json:"providers"`
	// Accounts 是预计导入的账号数。
	Accounts int `json:"accounts"`
	// LedgerDays 是预计导入的账本日期数。
	LedgerDays int `json:"ledgerDays"`
	// Automations 是预计导入的自动化任务草稿数。
	Automations int `json:"automations"`
	// Contacts 是预计导入的通讯录条目数。
	Contacts int `json:"contacts"`
}

// MigrateRunParams 是 migrate.run 的参数。
type MigrateRunParams struct {
	// DryRun 为 true 时只计算将要导入的条目数，不写库。
	DryRun bool `json:"dryRun"`
}

// MigrateRunResult 是迁移执行结果的摘要。
type MigrateRunResult struct {
	// Status 取 done 或 partial。
	Status string `json:"status"`
	// Providers、Accounts、LedgerDays、Automations、Contacts 是各区段实际完成的条目数。
	Providers   int `json:"providers"`
	Accounts    int `json:"accounts"`
	LedgerDays  int `json:"ledgerDays"`
	Automations int `json:"automations"`
	Contacts    int `json:"contacts"`
	// Warnings 是逐条收集的跳过或降级原因。
	Warnings []string `json:"warnings"`
}

// LedgerUpdatedEvent 是 ledger.updated 的负载，携带受影响日期的今日用量。
type LedgerUpdatedEvent struct {
	Day   string             `json:"day"`
	Usage LedgerUsageSummary `json:"usage"`
}

// TaskRunInfo 是任务列表中的一张任务卡片，对应 task_runs 的一行。
type TaskRunInfo struct {
	ListID           string  `json:"list_id,omitempty"`
	SliceID          string  `json:"slice_id,omitempty"`
	Tier             string  `json:"tier,omitempty"`
	TaskKey          string  `json:"task_key,omitempty"`
	Routes           string  `json:"routes,omitempty"`
	TaskID           string  `json:"task_id"`
	Title            string  `json:"title"`
	Description      string  `json:"description"`
	Source           string  `json:"source"`
	Status           string  `json:"status"`
	ManualStatus     string  `json:"manual_status"`
	ResumeCount      int64   `json:"resume_count"`
	WorkMs           int64   `json:"work_ms"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	EstimatedCredits float64 `json:"estimated_credits"`
	// UsedCredits 与 ExpiredCredits 是逐包余额对账得出的真实消耗与到期作废。
	UsedCredits float64 `json:"used_credits"`
	// ExpiredCredits 是采样区间内到期作废的额度，不计入真实消耗。
	ExpiredCredits float64 `json:"expired_credits"`
	// Reconciled 为假表示没采到余额快照，界面继续展示 estimated_credits 的估算值。
	Reconciled bool  `json:"reconciled"`
	StartedAt  int64 `json:"started_at"`
	EndedAt    int64 `json:"ended_at"`
	UpdatedAt  int64 `json:"updated_at"`
}

// TaskProviderTotalRow 是任务中心顶部按渠道汇总的估算消耗。
type TaskProviderTotalRow struct {
	Provider         string  `json:"provider"`
	EstimatedCredits float64 `json:"estimated_credits"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
}

// TasksListParams 是 providers.tasks.list 的参数。
type TasksListParams struct {
	Range    string `json:"range"`
	DateFrom string `json:"date_from"`
	DateTo   string `json:"date_to"`
	Query    string `json:"query"`
}

// TasksListResult 是任务列表与渠道消耗汇总。
type TasksListResult struct {
	Range          string                 `json:"range"`
	From           string                 `json:"from"`
	To             string                 `json:"to"`
	Tasks          []TaskRunInfo          `json:"tasks"`
	ProviderTotals []TaskProviderTotalRow `json:"provider_totals"`
}

// TasksDetailParams 是 providers.tasks.detail 的参数。
type TasksDetailParams struct {
	TaskID string `json:"task_id"`
}

// TaskBreakdownRow 是单任务在某个渠道/账号/模型上的分项明细。
type TaskBreakdownRow struct {
	Provider         string  `json:"provider"`
	Model            string  `json:"model"`
	AccountID        string  `json:"account_id"`
	AccountNickname  string  `json:"account_nickname"`
	Requests         int64   `json:"requests"`
	Errors           int64   `json:"errors"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	DurationMs       int64   `json:"duration_ms"`
	EstimatedCredits float64 `json:"estimated_credits"`
	UpdatedAt        int64   `json:"updated_at"`
}

// TasksDetailResult 是单任务分项明细列表。
type TasksDetailResult struct {
	TaskID    string             `json:"task_id"`
	Breakdown []TaskBreakdownRow `json:"breakdown"`
}

// TasksMarkParams 是 providers.tasks.mark 的参数。
type TasksMarkParams struct {
	TaskID string `json:"task_id"`
	Status string `json:"status"`
}

// CommListParams 是 providers.comm.list 与 providers.comm.export 的参数。
type CommListParams struct {
	Source   string `json:"source"`
	Provider string `json:"provider"`
	Query    string `json:"query"`
	Limit    int    `json:"limit"`
}

// CommEntryInfo 是一条实时通信流水。
type CommEntryInfo struct {
	ID               int64   `json:"id"`
	Ts               int64   `json:"ts"`
	Source           string  `json:"source"`
	Provider         string  `json:"provider"`
	AccountID        string  `json:"account_id"`
	AccountNickname  string  `json:"account_nickname"`
	Model            string  `json:"model"`
	TaskID           string  `json:"task_id"`
	TaskTitle        string  `json:"task_title"`
	Status           string  `json:"status"`
	ErrorMsg         string  `json:"error_msg"`
	TTFTMs           int64   `json:"ttft_ms"`
	DurationMs       int64   `json:"duration_ms"`
	InputTokens      int64   `json:"input_tokens"`
	OutputTokens     int64   `json:"output_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	ReasoningTokens  int64   `json:"reasoning_tokens"`
	TokPerSec        float64 `json:"tok_per_sec"`
}

// CommListResult 是最近实时通信流水列表。
type CommListResult struct {
	Items []CommEntryInfo `json:"items"`
}

// CommExportResult 是 CSV 导出结果。
type CommExportResult struct {
	Filename string `json:"filename"`
	CSV      string `json:"csv"`
}

// LedgerPerfStats 是性能分布的均值与分位数；无样本的字段为 null，界面显示「—」而不是 0。
type LedgerPerfStats struct {
	AvgTTFTMs *float64 `json:"avg_ttft_ms"`
	P50TTFTMs *float64 `json:"p50_ttft_ms"`
	P90TTFTMs *float64 `json:"p90_ttft_ms"`
	AvgTps    *float64 `json:"avg_tps"`
	P50Tps    *float64 `json:"p50_tps"`
	P90Tps    *float64 `json:"p90_tps"`
}

// LedgerDailyParams 是按日账本查询的参数；Day 格式 YYYY-MM-DD，按 UTC+8 日界。
type LedgerDailyParams struct {
	Day string `json:"day"`
}

// LedgerDailyHeatmapDay 是热力图里的一天：每日总请求、总 Token 与性能分布。
type LedgerDailyHeatmapDay struct {
	Day             string             `json:"day"`
	Requests        int64              `json:"requests"`
	Errors          int64              `json:"errors"`
	Usage           LedgerUsageSummary `json:"usage"`
	ReasoningTokens int64              `json:"reasoning_tokens"`
	Perf            LedgerPerfStats    `json:"perf"`
}

// LedgerDailyHeatmapResult 是最近 90 天每日汇总；From 与 To 是实际生效的日期区间。
type LedgerDailyHeatmapResult struct {
	From  string                  `json:"from"`
	To    string                  `json:"to"`
	Days  []LedgerDailyHeatmapDay `json:"days"`
	Total LedgerDailyHeatmapDay   `json:"total"`
}

// LedgerDailyTreeNode 是「来源 → 供应商 → 账号 → 模型」层级树的一个节点。
// Children 为空表示该层已是叶子（模型行）；Usage 与 Perf 恒为本层小计。
type LedgerDailyTreeNode struct {
	Key             string                `json:"key"`
	Label           string                `json:"label"`
	Requests        int64                 `json:"requests"`
	Errors          int64                 `json:"errors"`
	Usage           LedgerUsageSummary    `json:"usage"`
	ReasoningTokens int64                 `json:"reasoning_tokens"`
	Perf            LedgerPerfStats       `json:"perf"`
	Children        []LedgerDailyTreeNode `json:"children,omitempty"`
}

// LedgerDailyDetailResult 是某一天的层级聚合树与性能分布。
type LedgerDailyDetailResult struct {
	Day     string                `json:"day"`
	Sources []LedgerDailyTreeNode `json:"sources"`
	Totals  LedgerDailyTreeNode   `json:"totals"`
	HasData bool                  `json:"has_data"`
}

// LedgerDailyDeleteResult 是按日删除的结果。
type LedgerDailyDeleteResult struct {
	Day     string `json:"day"`
	Deleted int64  `json:"deleted"`
}

// LedgerDailyExportResult 是 90 天每日汇总的 CSV 导出结果；CSV 带 UTF-8 BOM。
type LedgerDailyExportResult struct {
	Filename string `json:"filename"`
	CSV      string `json:"csv"`
}

// BackupExportParams 是 providers.backup.export 的参数。
type BackupExportParams struct {
	// AccountIDs 为空表示导出全部账号。
	AccountIDs []string `json:"accountIds"`
	// Passphrase 非空时用 PBKDF2-HMAC-SHA256 + AES-256-GCM 加密导出。
	Passphrase string `json:"passphrase"`
}

// BackupExportResult 是备份导出结果；Content 是可直接落盘的 JSON 文本。
type BackupExportResult struct {
	Filename  string   `json:"filename"`
	Content   string   `json:"content"`
	Encrypted bool     `json:"encrypted"`
	Accounts  int      `json:"accounts"`
	Warnings  []string `json:"warnings"`
}

// BackupImportParams 是 providers.backup.import 的参数。
type BackupImportParams struct {
	// Content 是备份文件的 JSON 文本。
	Content string `json:"content"`
	// Passphrase 是加密备份包的口令；明文包可留空。
	Passphrase string `json:"passphrase"`
	// Mode 取 merge（按供应商+账号去重合并）或 replace（覆盖），为空按 replace。
	Mode string `json:"mode"`
}

// BackupImportResult 是备份导入结果的计数。
type BackupImportResult struct {
	Mode string `json:"mode"`
	// Imported 是新增账号数；Updated 是被覆盖更新数；Skipped 是合并时跳过的账号数。
	Imported    int `json:"imported"`
	Updated     int `json:"updated"`
	Skipped     int `json:"skipped"`
	Credentials int `json:"credentials"`
	// Expired 是导入账号中凭据已过期的条数；MissingCredentials 是导入后没有凭据的账号数。
	Expired            int      `json:"expired"`
	MissingCredentials int      `json:"missingCredentials"`
	Warnings           []string `json:"warnings"`
}

// LedgerCommEvent 是 ledger.comm 的负载，携带一条刚产生的实时通信流水。
type LedgerCommEvent struct {
	Item CommEntryInfo `json:"item"`
}

// ProvidersChangedEvent 是 providers.changed 的负载，携带变动后的渠道卡片供界面直接重绘。
type ProvidersChangedEvent struct {
	Providers []ProviderCard `json:"providers"`
}

// ===== M4：内置终端与主Agent 选择 =====

// 终端实例的运行状态。
const (
	TerminalStatusRunning = "running"
	TerminalStatusExited  = "exited"
	TerminalStatusFailed  = "failed"
	TerminalStatusClosed  = "closed"
)

// TerminalMeta 是一个终端实例的元数据，对应一个 ConPTY 会话。
type TerminalMeta struct {
	// TermID 是终端实例标识，由服务进程分配。
	TermID string `json:"termId"`
	// WorkspacePath 是归一化后的工作目录路径，同时是该终端子进程的工作目录。
	WorkspacePath string `json:"workspacePath"`
	Title         string `json:"title"`
	// PresetID 是启动所用的预设标识，自定义命令启动时为空。
	PresetID string `json:"presetId"`
	// Command 与 Args 是实际启动的命令行。
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Cols    int      `json:"cols"`
	Rows    int      `json:"rows"`
	// Status 取 running、exited、failed 或 closed。
	Status string `json:"status"`
	// ExitCode 是子进程退出码，仍在运行时为 -1。
	ExitCode int `json:"exitCode"`
	// Seq 是已输出的最大序号，客户端据此续读历史缓冲。
	Seq int64 `json:"seq"`
	// StartedAt 是 Unix 毫秒。
	StartedAt int64 `json:"startedAt"`
}

// TerminalListParams 是 terminal.list 的参数。
type TerminalListParams struct {
	// WorkspacePath 为空时返回全部工作目录下的终端。
	WorkspacePath string `json:"workspacePath"`
}

type TerminalListResult struct {
	Items []TerminalMeta `json:"items"`
}

type TerminalHistoryParams struct {
	WorkspacePath string `json:"workspacePath"`
	// 空来源合并当前目录下的内置会话和所有工具。
	Source string         `json:"source,omitempty"`
	Before *HistoryCursor `json:"before,omitempty"`
	// 增量查询包含边界毫秒，避免同一时刻写入的记录遗漏。
	Since int64 `json:"since,omitempty"`
}

type HistoryCursor struct {
	UpdatedAt int64  `json:"updatedAt"`
	PresetID  string `json:"presetId"`
	ID        string `json:"id"`
}

type ToolConversation struct {
	Status   string `json:"status,omitempty"`
	PresetID string `json:"presetId"`
	ID       string `json:"id"`
	Title    string `json:"title"`
	// 工具索引中的最后更新时间，Unix 毫秒。
	UpdatedAt int64 `json:"updatedAt"`
}

type TerminalHistorySource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Icon string `json:"icon"`
}

type TerminalHistoryResult struct {
	// 仅首页附带可筛选的启动入口，翻页复用首页的图标。
	Sources  []TerminalHistorySource `json:"sources,omitempty"`
	Next     *HistoryCursor          `json:"next,omitempty"`
	Items    []ToolConversation      `json:"items"`
	Warnings []string                `json:"warnings"`
}

// TerminalCreateParams 是 terminal.create 的参数。
// PresetID 与 Command 二选一：给出 PresetID 时取预设的命令行，否则用 Command 与 Args。
type TerminalCreateParams struct {
	// ResumeID 仅用于当前工作目录下工具预设的历史会话。
	ResumeID      string   `json:"resumeId,omitempty"`
	WorkspacePath string   `json:"workspacePath"`
	PresetID      string   `json:"presetId"`
	Title         string   `json:"title"`
	Command       string   `json:"command"`
	Args          []string `json:"args"`
	// InitialCommand 是 Shell 终端启动后自动写入其标准输入并回车执行的命令；
	// 优先于 tool 类预设自身生成的命令行，留空时按预设推导。
	InitialCommand string `json:"initialCommand,omitempty"`
	Cols           int    `json:"cols"`
	Rows           int    `json:"rows"`
}

type TerminalWriteParams struct {
	QueueWaitMs int64  `json:"queueWaitMs,omitempty"`
	Pending     int    `json:"pending,omitempty"`
	TermID      string `json:"termId"`
	// Data 是原样写入终端输入端的字节内容，含转义序列。
	Data string `json:"data"`
}

type TerminalResizeParams struct {
	TermID string `json:"termId"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

type TerminalCloseParams struct {
	TermID string `json:"termId"`
}

// TerminalRestartParams 是 terminal.restart 的参数；TermID 指定要重启的终端。
type TerminalRestartParams struct {
	TermID string `json:"termId"`
}

// TerminalSuggestion 仅生成可编辑草稿，不保存或启动程序。
type TerminalSuggestion struct {
	Instruction string         `json:"instruction"`
	Draft       TerminalPreset `json:"draft"`
}

// TerminalPreset 是终端快捷启动项。
type TerminalPreset struct {
	// History 为空时由服务按程序名选择历史来源。
	History string            `json:"history,omitempty"`
	Visible bool              `json:"visible"`
	Icon    string            `json:"icon"`
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	// Kind 取 shell（终端载体）或 tool（在载体内运行的 CLI 工具）。
	Kind string `json:"kind"`
}

// TerminalPresetsResult 是终端预设与缺省 shell 设置。
type TerminalPresetsResult struct {
	Presets []TerminalPreset `json:"presets"`
	// DefaultShell 与 DefaultArgs 是新建无预设终端时的缺省命令行。
	DefaultShell string   `json:"defaultShell"`
	DefaultArgs  []string `json:"defaultArgs"`
	// ScrollbackBytes 是每个终端保留的历史输出字节数。
	ScrollbackBytes int `json:"scrollbackBytes"`
}

// TerminalSnapshotParams 是 terminal.snapshot 的参数，用于拉取指定终端的历史缓冲输出。
type TerminalSnapshotParams struct {
	TermID string `json:"termId"`
	// AfterSeq 只返回序号大于它的输出；为 0 时返回缓冲内的全部输出。
	AfterSeq int64 `json:"afterSeq"`
}

// TerminalSnapshotResult 携带终端历史输出与当前元数据。
type TerminalSnapshotResult struct {
	Meta TerminalMeta `json:"meta"`
	// Data 是拼接后的历史输出原文，可能被滚回上限截断。
	Data string `json:"data"`
}

// TerminalOutputEvent 是 terminal.output 的负载。
type TerminalOutputEvent struct {
	TermID        string `json:"termId"`
	WorkspacePath string `json:"workspacePath"`
	// Data 是本次新增的输出片段。
	Data string `json:"data"`
	// Seq 是该片段在终端流内的单调递增序号。
	Seq int64 `json:"seq"`
}

// TerminalStatusEvent 是 terminal.status 的负载。
type TerminalStatusEvent struct {
	TermID        string `json:"termId"`
	WorkspacePath string `json:"workspacePath"`
	// Status 取 running、exited、failed 或 closed。
	Status string `json:"status"`
	// ExitCode 是子进程退出码，仍在运行时为 -1。
	ExitCode int `json:"exitCode"`
	// Error 是异常退出或启动失败的原因，正常时为空串。
	Error string `json:"error"`
}

// TerminalListChangedEvent 是 terminal.list 的负载，携带变动后的终端列表供界面直接重绘。
type TerminalListChangedEvent struct {
	WorkspacePath string         `json:"workspacePath"`
	Items         []TerminalMeta `json:"items"`
}

// ExternalMainAgentPreset 是外部宿主工具担任主Agent 时的启动项。
type ExternalMainAgentPreset struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Tool 取 claude、agy、codex 或自定义标识。
	Tool    string   `json:"tool"`
	Model   string   `json:"model"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
}

// MainAgentOptionsResult 是 main_agent.options 的结果：
// MyAgent 档位列表、默认注入的技能与工具，以及外部主Agent 预设。
type MainAgentOptionsResult struct {
	// Tiers 是 MyAgent 担任主Agent 时可选的档位列表。
	Tiers []TierInfo `json:"tiers"`
	// DefaultTier 是配置中的默认档位简称。
	DefaultTier string `json:"defaultTier"`
	// DefaultSkills 与 DefaultTools 是 MyAgent 担任主Agent 时的默认注入；
	// DefaultTools 为空表示开放全部内置工具（含 dispatch）。
	DefaultSkills []string `json:"defaultSkills"`
	DefaultTools  []string `json:"defaultTools"`
	// ExternalPresets 是外部主Agent 启动候选。
	ExternalPresets []ExternalMainAgentPreset `json:"externalPresets"`
}

// ===== 官方 API 端点管理 =====

// OfficialEndpointModel 是官方端点模型清单的一项。
type OfficialEndpointModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"contextWindow"`
	Reasoning     string `json:"reasoning"`
}

// OfficialEndpointInfo 是一个已配置的官方端点；API Key 仅以 has_key/masked_key 摘要下发。
type OfficialEndpointInfo struct {
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	Preset           string                  `json:"preset"`
	Protocol         string                  `json:"protocol"`
	BaseURL          string                  `json:"baseUrl"`
	Enabled          bool                    `json:"enabled"`
	HasKey           bool                    `json:"has_key"`
	MaskedKey        string                  `json:"masked_key"`
	Models           []OfficialEndpointModel `json:"models"`
	DefaultReasoning string                  `json:"defaultReasoning"`
	SupportsBalance  bool                    `json:"supportsBalance"`
	CreatedAt        int64                   `json:"createdAt"`
	UpdatedAt        int64                   `json:"updatedAt"`
}

// OfficialEndpointTemplate 是内置只读模板，供前端一键添加。
type OfficialEndpointTemplate struct {
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	Preset           string                  `json:"preset"`
	Protocol         string                  `json:"protocol"`
	BaseURL          string                  `json:"baseUrl"`
	Models           []OfficialEndpointModel `json:"models"`
	DefaultReasoning string                  `json:"defaultReasoning"`
	SupportsBalance  bool                    `json:"supportsBalance"`
}

type EndpointsListResult struct {
	Endpoints []OfficialEndpointInfo     `json:"endpoints"`
	Templates []OfficialEndpointTemplate `json:"templates"`
}

type EndpointsSaveParams struct {
	ID               string                  `json:"id"`
	Name             string                  `json:"name"`
	Preset           string                  `json:"preset"`
	Protocol         string                  `json:"protocol"`
	BaseURL          string                  `json:"baseUrl"`
	APIKey           string                  `json:"apiKey,omitempty"`
	Enabled          *bool                   `json:"enabled,omitempty"`
	Models           []OfficialEndpointModel `json:"models,omitempty"`
	DefaultReasoning string                  `json:"defaultReasoning,omitempty"`
	SupportsBalance  *bool                   `json:"supportsBalance,omitempty"`
}

type EndpointsDeleteParams struct {
	ID string `json:"id"`
}

type EndpointsTestParams struct {
	ID       string `json:"id"`
	Protocol string `json:"protocol"`
	BaseURL  string `json:"baseUrl"`
	APIKey   string `json:"apiKey,omitempty"`
}

type EndpointsTestResult struct {
	OK        bool     `json:"ok"`
	LatencyMs int64    `json:"latency_ms"`
	Models    []string `json:"models"`
	Error     string   `json:"error"`
}

type EndpointsModelsParams struct {
	ID string `json:"id"`
}

type EndpointsModelsResult struct {
	Models []string `json:"models"`
	Error  string   `json:"error,omitempty"`
}

type EndpointsBalanceParams struct {
	ID string `json:"id"`
}

// EndpointBalance 是官方账户余额的一个币种条目。
type EndpointBalance struct {
	Currency        string `json:"currency"`
	TotalBalance    string `json:"total_balance"`
	GrantedBalance  string `json:"granted_balance"`
	ToppedUpBalance string `json:"topped_up_balance"`
}

type EndpointsBalanceResult struct {
	IsAvailable bool              `json:"is_available"`
	Balances    []EndpointBalance `json:"balances"`
	Error       string            `json:"error,omitempty"`
}

// WindowFocusEvent 是 window.focus 的负载，指示被请求方把焦点切到指定桌面窗口。
type WindowFocusEvent struct {
	WindowID      string `json:"windowId"`
	WorkspacePath string `json:"workspacePath"`
}

// WindowExitTasksResult 仅统计当前窗口的工作区，最后一个桌面窗口退出时覆盖全部工作区。
type WindowExitTasksResult struct {
	Sessions   int `json:"sessions"`
	Dispatches int `json:"dispatches"`
}

// WindowClaimParams 是 window.claim 的参数；WorkspacePath 为空表示释放当前占用的目录。
type WindowClaimParams struct {
	WindowID        string `json:"windowId"`
	WorkspacePath   string `json:"workspacePath"`
	FocusOnConflict bool   `json:"focusOnConflict"`
}

// WindowClaimResult 是 window.claim 的结果；Conflict 为 true 时 OwnerWindowID 指向占用窗口。
type WindowClaimResult struct {
	Claimed       bool   `json:"claimed"`
	Conflict      bool   `json:"conflict"`
	OwnerWindowID string `json:"ownerWindowId"`
	WorkspacePath string `json:"workspacePath"`
}

// WindowResolveWorkspaceParams 是 window.resolve_workspace 的参数。
type WindowResolveWorkspaceParams struct {
	Path string `json:"path"`
}

// WindowResolveWorkspaceResult 是 window.resolve_workspace 的结果；
// Matched 为 true 时 WindowID 指向登记该工作区的在线窗口。
type WindowResolveWorkspaceResult struct {
	WorkspacePath string `json:"workspacePath"`
	Matched       bool   `json:"matched"`
	WindowID      string `json:"windowId"`
}
