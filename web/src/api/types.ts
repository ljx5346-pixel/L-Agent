/**
 * 桌面桥接、RPC 与事件契约以 internal/api 下的 JSON 字段为准。
 */

/** 协议版本，对应 api.ProtocolVersion。 */
export const PROTOCOL_VERSION = 1 as const;

/** 事件通知方法名，对应 api.NotifyEvent。 */
export const NOTIFY_EVENT = 'event' as const;

/** 错误码常量，对应 internal/api/api.go。 */
export const ERR_PARSE = -32700 as const;
export const ERR_INVALID_REQUEST = -32600 as const;
export const ERR_METHOD_NOT_FOUND = -32601 as const;
export const ERR_INVALID_PARAMS = -32602 as const;
export const ERR_INTERNAL = -32603 as const;

export const ERR_NOT_HANDSHAKEN = -32000 as const;
export const ERR_PROTOCOL_VERSION = -32001 as const;
export const ERR_PATH_NOT_DIR = -32010 as const;
export const ERR_INVALID_CONFIG = -32011 as const;

export const ERR_SESSION_NOT_FOUND = -32020 as const;
export const ERR_SESSION_RUNNING = -32021 as const;
export const ERR_TIER_UNAVAILABLE = -32022 as const;
export const ERR_REQUEST_NOT_FOUND = -32023 as const;

export const ERR_DISPATCH_NOT_FOUND = -32030 as const;
export const ERR_LOG_WATCH_NOT_FOUND = -32031 as const;

/** M3 渠道中心错误码。 */
export const ERR_PROVIDER_NOT_FOUND = -32040 as const;
export const ERR_ACCOUNT_NOT_FOUND = -32041 as const;
export const ERR_LOGIN_IN_PROGRESS = -32042 as const;
export const ERR_GATEWAY_UNAVAILABLE = -32043 as const;

/** M4 内置终端与统一执行器框架错误码。 */
export const ERR_TERMINAL_NOT_FOUND = -32050 as const;
export const ERR_TERMINAL_START_FAILED = -32051 as const;
export const ERR_EXECUTOR_TEMPLATE_NOT_FOUND = -32052 as const;

export type ApiErrorCode =
  | typeof ERR_PARSE
  | typeof ERR_INVALID_REQUEST
  | typeof ERR_METHOD_NOT_FOUND
  | typeof ERR_INVALID_PARAMS
  | typeof ERR_INTERNAL
  | typeof ERR_NOT_HANDSHAKEN
  | typeof ERR_PROTOCOL_VERSION
  | typeof ERR_PATH_NOT_DIR
  | typeof ERR_INVALID_CONFIG
  | typeof ERR_SESSION_NOT_FOUND
  | typeof ERR_SESSION_RUNNING
  | typeof ERR_TIER_UNAVAILABLE
  | typeof ERR_REQUEST_NOT_FOUND
  | typeof ERR_DISPATCH_NOT_FOUND
  | typeof ERR_LOG_WATCH_NOT_FOUND
  | typeof ERR_PROVIDER_NOT_FOUND
  | typeof ERR_ACCOUNT_NOT_FOUND
  | typeof ERR_LOGIN_IN_PROGRESS
  | typeof ERR_GATEWAY_UNAVAILABLE
  | typeof ERR_TERMINAL_NOT_FOUND
  | typeof ERR_TERMINAL_START_FAILED
  | typeof ERR_EXECUTOR_TEMPLATE_NOT_FOUND;

/** 客户端类型，对应 api.ClientTUI / api.ClientCLI。 */
export const CLIENT_TUI = 'tui' as const;
export const CLIENT_CLI = 'cli' as const;
export type ClientType = typeof CLIENT_TUI | typeof CLIENT_CLI;

/** 皮肤取值：night 夜航，paper 纸白，celadon 青瓷。 */
export const SKIN_NIGHT = 'night' as const;
export const SKIN_PAPER = 'paper' as const;
export const SKIN_CELADON = 'celadon' as const;
export type Skin = typeof SKIN_NIGHT | typeof SKIN_PAPER | typeof SKIN_CELADON;

/** 切换皮肤时的轮换顺序与展示名。 */
export const SKIN_ORDER: readonly Skin[] = [SKIN_NIGHT, SKIN_PAPER, SKIN_CELADON];
export const SKIN_LABELS: Record<Skin, string> = { night: '夜航', paper: '纸白', celadon: '青瓷' };

export function cycleSkin(skin: Skin): Skin {
  return SKIN_ORDER[(SKIN_ORDER.indexOf(skin) + 1) % SKIN_ORDER.length] ?? SKIN_NIGHT;
}

/** 服务端与宿主桥接事件主题。 */
export const TOPIC_CONFIG_CHANGED = 'config.changed' as const;
export const TOPIC_WORKSPACE_CHANGED = 'workspace.changed' as const;
export const TOPIC_STATUS_CHANGED = 'status.changed' as const;
export const TOPIC_DAEMON_STOPPING = 'daemon.stopping' as const;
export const TOPIC_EVENTS_OVERFLOW = 'events.overflow' as const;

export const TOPIC_SESSION_CREATED = 'session.created' as const;
export const TOPIC_SESSION_UPDATED = 'session.updated' as const;
export const TOPIC_SESSION_STREAM = 'session.stream' as const;
export const TOPIC_SESSION_EVENT = 'session.event' as const;
export const TOPIC_SESSION_APPROVAL = 'session.approval' as const;
export const TOPIC_SESSION_QUESTION = 'session.question' as const;

export const TOPIC_DISPATCH_UPDATED = 'dispatch.updated' as const;
export const TOPIC_DISPATCH_FINISHED = 'dispatch.finished' as const;
export const TOPIC_TASK_UPDATED = 'task.updated' as const;
export const TOPIC_TASK_FINISHED = 'task.finished' as const;
export const TOPIC_SELECTION_POLICY_CHANGED = 'selection.policy.changed' as const;
export const TOPIC_SELECTION_DECISION_CHANGED = 'selection.decision.changed' as const;
export const TOPIC_SELECTION_ARCHIVE_CHANGED = 'selection.archive.changed' as const;
export const TOPIC_TASK_REVIEW_CHANGED = 'task.review.changed' as const;
export const TOPIC_SLICES_CHANGED = 'slices.changed' as const;
export const TOPIC_LOGWATCH_LINE = 'logwatch.line' as const;
export const TOPIC_LOGWATCH_STATUS = 'logwatch.status' as const;

/** M3 渠道中心事件主题。 */
export const TOPIC_PROVIDERS_CHANGED = 'providers.changed' as const;
export const TOPIC_PROVIDER_LOGIN = 'provider.login' as const;
export const TOPIC_LEDGER_COMM = 'ledger.comm' as const;
export const TOPIC_LEDGER_UPDATED = 'ledger.updated' as const;
export const TOPIC_REFRESH_LOG = 'provider.refresh_log' as const;

/** M4 内置终端事件主题。 */
export const TOPIC_TERMINAL_OUTPUT = 'terminal.output' as const;
export const TOPIC_TERMINAL_STATUS = 'terminal.status' as const;
export const TOPIC_TERMINAL_LIST = 'terminal.list' as const;

/** 宿主桥接连接状态事件（桌面端技术方案 表 3-1）。 */
export const TOPIC_BRIDGE_CONNECTED = 'bridge.connected' as const;
export const TOPIC_BRIDGE_DISCONNECTED = 'bridge.disconnected' as const;
export const TOPIC_BRIDGE_RECONNECTED = 'bridge.reconnected' as const;

/** 下发器管理会话事件主题，对应 internal/api/executors_session.go。 */
export const TOPIC_EXECUTORS_SESSION_STREAM = 'executors.session.stream' as const;
export const TOPIC_EXECUTORS_SESSION_EVENT = 'executors.session.event' as const;

export type ApiEventTopic =
  | typeof TOPIC_CONFIG_CHANGED
  | typeof TOPIC_WORKSPACE_CHANGED
  | typeof TOPIC_STATUS_CHANGED
  | typeof TOPIC_DAEMON_STOPPING
  | typeof TOPIC_EVENTS_OVERFLOW
  | typeof TOPIC_SESSION_CREATED
  | typeof TOPIC_SESSION_UPDATED
  | typeof TOPIC_SESSION_STREAM
  | typeof TOPIC_SESSION_EVENT
  | typeof TOPIC_SESSION_APPROVAL
  | typeof TOPIC_SESSION_QUESTION
  | typeof TOPIC_DISPATCH_UPDATED
  | typeof TOPIC_DISPATCH_FINISHED
  | typeof TOPIC_TASK_UPDATED
  | typeof TOPIC_TASK_FINISHED
  | typeof TOPIC_SELECTION_POLICY_CHANGED
  | typeof TOPIC_SELECTION_DECISION_CHANGED
  | typeof TOPIC_SELECTION_ARCHIVE_CHANGED
  | typeof TOPIC_TASK_REVIEW_CHANGED
  | typeof TOPIC_SLICES_CHANGED
  | typeof TOPIC_LOGWATCH_LINE
  | typeof TOPIC_LOGWATCH_STATUS
  | typeof TOPIC_PROVIDERS_CHANGED
  | typeof TOPIC_PROVIDER_LOGIN
  | typeof TOPIC_LEDGER_COMM
  | typeof TOPIC_LEDGER_UPDATED
  | typeof TOPIC_REFRESH_LOG
  | typeof TOPIC_TERMINAL_OUTPUT
  | typeof TOPIC_TERMINAL_STATUS
  | typeof TOPIC_TERMINAL_LIST
  | typeof TOPIC_BRIDGE_CONNECTED
  | typeof TOPIC_BRIDGE_DISCONNECTED
  | typeof TOPIC_BRIDGE_RECONNECTED;

export const ALL_EVENT_TOPICS: readonly ApiEventTopic[] = [
  TOPIC_CONFIG_CHANGED,
  TOPIC_WORKSPACE_CHANGED,
  TOPIC_STATUS_CHANGED,
  TOPIC_DAEMON_STOPPING,
  TOPIC_EVENTS_OVERFLOW,
  TOPIC_SESSION_CREATED,
  TOPIC_SESSION_UPDATED,
  TOPIC_SESSION_STREAM,
  TOPIC_SESSION_EVENT,
  TOPIC_SESSION_APPROVAL,
  TOPIC_SESSION_QUESTION,
  TOPIC_DISPATCH_UPDATED,
  TOPIC_DISPATCH_FINISHED,
  TOPIC_TASK_UPDATED,
  TOPIC_TASK_FINISHED,
  TOPIC_SELECTION_POLICY_CHANGED,
  TOPIC_SELECTION_DECISION_CHANGED,
  TOPIC_SELECTION_ARCHIVE_CHANGED,
  TOPIC_TASK_REVIEW_CHANGED,
  TOPIC_SLICES_CHANGED,
  TOPIC_LOGWATCH_LINE,
  TOPIC_LOGWATCH_STATUS,
  TOPIC_PROVIDERS_CHANGED,
  TOPIC_PROVIDER_LOGIN,
  TOPIC_LEDGER_COMM,
  TOPIC_LEDGER_UPDATED,
  TOPIC_REFRESH_LOG,
  TOPIC_BRIDGE_CONNECTED,
  TOPIC_BRIDGE_DISCONNECTED,
  TOPIC_BRIDGE_RECONNECTED,
  TOPIC_TERMINAL_OUTPUT,
  TOPIC_TERMINAL_STATUS,
  TOPIC_TERMINAL_LIST,
] as const;

/** 会话模式，对应 state.db.sessions.mode。 */
export const SESSION_MODE_INTERACTIVE = 'interactive' as const;
export const SESSION_MODE_EXECUTOR = 'executor' as const;
export const SESSION_MODE_SUBAGENT = 'subagent' as const;

/** 内置执行器模板名；留空的旧记录同样归为 self。外部模板一律走独立日志窗口。 */
export const TASK_EXECUTOR_SELF = 'self' as const;

/** 是否由外部执行器托管；只有这时才创建按运行隔离的日志窗口。 */
export function isExternalTaskExecutor(executor: string | undefined | null): boolean {
  const name = (executor ?? '').trim().toLowerCase();
  return name !== '' && name !== TASK_EXECUTOR_SELF;
}

export type SessionMode =
  | typeof SESSION_MODE_INTERACTIVE
  | typeof SESSION_MODE_EXECUTOR
  | typeof SESSION_MODE_SUBAGENT;

/** 会话状态，对应 state.db.sessions.status。 */
export const SESSION_STATUS_IDLE = 'idle' as const;
export const SESSION_STATUS_RUNNING = 'running' as const;
export const SESSION_STATUS_WAITING_APPROVAL = 'waiting_approval' as const;
export const SESSION_STATUS_WAITING_INPUT = 'waiting_input' as const;
export const SESSION_STATUS_DONE = 'done' as const;
export const SESSION_STATUS_FAILED = 'failed' as const;
export const SESSION_STATUS_CANCELLED = 'cancelled' as const;

export type SessionStatus =
  | typeof SESSION_STATUS_IDLE
  | typeof SESSION_STATUS_RUNNING
  | typeof SESSION_STATUS_WAITING_APPROVAL
  | typeof SESSION_STATUS_WAITING_INPUT
  | typeof SESSION_STATUS_DONE
  | typeof SESSION_STATUS_FAILED
  | typeof SESSION_STATUS_CANCELLED;

/** 流式增量类别。 */
export const SESSION_STREAM_TEXT = 'text' as const;
export const SESSION_STREAM_REASONING = 'reasoning' as const;

export const SESSION_STREAM_RESET = 'reset' as const;

export type SessionStreamKind =
  | typeof SESSION_STREAM_RESET
  | typeof SESSION_STREAM_TEXT
  | typeof SESSION_STREAM_REASONING;

/** 审批决策。 */
export const APPROVAL_ALLOW = 'allow' as const;
export const APPROVAL_ALWAYS = 'always' as const;
export const APPROVAL_DENY = 'deny' as const;

export type ApprovalDecision =
  | typeof APPROVAL_ALLOW
  | typeof APPROVAL_ALWAYS
  | typeof APPROVAL_DENY;

/** 下发运行状态，对应 state.db.dispatches.status。 */
export const DISPATCH_STATUS_RUNNING = 'running' as const;
/** 已受理、等待空闲执行位；只有运行记录能把它推进为 running 或取消终态。 */
export const DISPATCH_STATUS_QUEUED = 'queued' as const;
export const DISPATCH_STATUS_DONE = 'done' as const;
export const DISPATCH_STATUS_FAILED = 'failed' as const;
export const DISPATCH_STATUS_TIMEOUT = 'timeout' as const;
export const DISPATCH_STATUS_CANCELLED = 'cancelled' as const;

export type DispatchStatus =
  | typeof DISPATCH_STATUS_RUNNING
  | typeof DISPATCH_STATUS_QUEUED
  | typeof DISPATCH_STATUS_DONE
  | typeof DISPATCH_STATUS_FAILED
  | typeof DISPATCH_STATUS_TIMEOUT
  | typeof DISPATCH_STATUS_CANCELLED;

/** 下发结构化结果状态枚举；空串表示尚无结果。 */
export const DISPATCH_RESULT_DONE = 'done' as const;
export const DISPATCH_RESULT_PARTIAL = 'partial' as const;
export const DISPATCH_RESULT_BLOCKED = 'blocked' as const;

export type DispatchResultStatus =
  | typeof DISPATCH_RESULT_DONE
  | typeof DISPATCH_RESULT_PARTIAL
  | typeof DISPATCH_RESULT_BLOCKED;

/** 下发任务的默认空闲超时秒数（表 5-2）。 */
export const DEFAULT_DISPATCH_TIMEOUT_SEC = 900 as const;

/** 日志跟随流状态取值。 */
export const LOGWATCH_STATUS_WAITING = 'waiting' as const;
export const LOGWATCH_STATUS_FOLLOWING = 'following' as const;
export const LOGWATCH_STATUS_CLOSED = 'closed' as const;
export const LOGWATCH_STATUS_ERROR = 'error' as const;

export type LogwatchStreamStatus =
  | typeof LOGWATCH_STATUS_WAITING
  | typeof LOGWATCH_STATUS_FOLLOWING
  | typeof LOGWATCH_STATUS_CLOSED
  | typeof LOGWATCH_STATUS_ERROR;

/** 日志行级别取值。 */
export const LOG_LEVEL_INFO = 'info' as const;
export const LOG_LEVEL_WARN = 'warn' as const;
export const LOG_LEVEL_ERROR = 'error' as const;
export const LOG_LEVEL_DEBUG = 'debug' as const;
export const LOG_LEVEL_DIM = 'dim' as const;

export type LogLevel =
  | typeof LOG_LEVEL_INFO
  | typeof LOG_LEVEL_WARN
  | typeof LOG_LEVEL_ERROR
  | typeof LOG_LEVEL_DEBUG
  | typeof LOG_LEVEL_DIM;

/** 日志行类别取值。 */
export const LOG_KIND_TEXT = 'text' as const;
export const LOG_KIND_TOOL = 'tool' as const;
export const LOG_KIND_THINKING = 'thinking' as const;
export const LOG_KIND_STATUS = 'status' as const;
export const LOG_KIND_ERROR = 'error' as const;
export const LOG_KIND_RAW = 'raw' as const;

export type LogKind =
  | typeof LOG_KIND_TEXT
  | typeof LOG_KIND_TOOL
  | typeof LOG_KIND_THINKING
  | typeof LOG_KIND_STATUS
  | typeof LOG_KIND_ERROR
  | typeof LOG_KIND_RAW;

export const RPC_METHODS = {
  SessionModels: 'session.models',
  SessionSetModel: 'session.set_model',
  EndpointsList: 'endpoints.list',
  EndpointsSave: 'endpoints.save',
  EndpointsDelete: 'endpoints.delete',
  EndpointsTest: 'endpoints.test',
  EndpointsModels: 'endpoints.models',
  EndpointsBalance: 'endpoints.balance',
  ConfigMigrateLocal: 'config.migrate_local',
  ProvidersModelsList: 'providers.models.list',
  ProvidersModelsSetDisabled: 'providers.models.set_disabled',
  ProvidersModelsSetDisabledBatch: 'providers.models.set_disabled_batch',
  ProvidersModelsClearDead: 'providers.models.clear_dead',
  ProvidersBalances: 'providers.balances',
  ProvidersCheckin: 'providers.checkin',
  ProvidersCheckinAll: 'providers.checkin_all',
  ProvidersPermanentLockSet: 'providers.permanent_lock.set',
  ProvidersProviderOrderSet: 'providers.provider_order.set',
  ProvidersOnboardingClaim: 'providers.onboarding.claim',
  ProvidersGatewayStatus: 'providers.gateway.status',
  ProvidersGatewayUpdate: 'providers.gateway.update',
  ProvidersGatewayModels: 'providers.gateway.models',
  ProvidersGatewayEfforts: 'providers.gateway.efforts',
  TasksList: 'providers.tasks.list',
  TasksDetail: 'providers.tasks.detail',
  TasksMark: 'providers.tasks.mark',
  CommList: 'providers.comm.list',
  CommExport: 'providers.comm.export',
  SystemHello: 'system.hello',
  SystemPing: 'system.ping',
  SystemStatus: 'system.status',
  SystemShutdown: 'system.shutdown',

  EventsSubscribe: 'events.subscribe',

  WorkspaceList: 'workspace.list',
  WorkspaceOpen: 'workspace.open',
  WorkspaceFavorite: 'workspace.favorite',
  WorkspaceRemove: 'workspace.remove',

  ConfigGet: 'config.get',
  ConfigSetApproval: 'config.setApproval',
  ConfigSetSkin: 'config.setSkin',

  LayoutGet: 'layout.get',
  LayoutSave: 'layout.save',

  StatusSnapshot: 'status.snapshot',

  SessionList: 'session.list',
  SessionCreate: 'session.create',
  SessionGet: 'session.get',
  SessionSend: 'session.send',
  TaskMessage: 'task.message',
  SessionSuggestions: 'session.suggestions',
  SessionCancel: 'session.cancel',
  SessionFork: 'session.fork',
  SessionDelete: 'session.delete',
  SessionApprove: 'session.approve',
  SessionAnswer: 'session.answer',
  SessionSetTier: 'session.setTier',
  SessionAttachmentGet: 'session.attachment.get',

  TiersList: 'tiers.list',

  DispatchSubmit: 'dispatch.submit',
  DispatchCancel: 'dispatch.cancel',
  DispatchList: 'dispatch.list',
  DispatchGet: 'dispatch.get',

  TaskSubmit: 'task.submit',
  SelectionPolicyList: 'selection.policy.list',
  SelectionPolicyGet: 'selection.policy.get',
  SelectionPolicySave: 'selection.policy.save',
  SelectionArchiveList: 'selection.archive.list',
  SelectionArchiveGet: 'selection.archive.get',
  SelectionDecisionGet: 'selection.decision.get',
  SelectionRanks: 'selection.ranks',
  SelectionReplay: 'selection.replay',
  TaskReviewSubmit: 'task.review.submit',
  TaskReselect: 'task.reselect',
  TaskSubmitManual: 'task.submit_manual',
  TaskGet: 'task.get',
  TaskList: 'task.list',
  TaskCancel: 'task.cancel',
  TaskLogsOpen: 'task.logs.open',
  TaskLogsTail: 'task.logs.tail',
  TaskLogsClose: 'task.logs.close',

  SlicesList: 'slices.list',

  LogwatchOpen: 'logwatch.open',
  LogwatchClose: 'logwatch.close',
  LogwatchList: 'logwatch.list',
  LogwatchTail: 'logwatch.tail',

  ProvidersOverview: 'providers.overview',
  ProviderSetEnabled: 'providers.set_enabled',
  AccountSetEnabled: 'providers.account.set_enabled',
  AccountDelete: 'providers.account.delete',
  AccountRefresh: 'providers.account.refresh',
  AccountProbe: 'providers.account.probe',
  AccountReorder: 'providers.account.reorder',
  AccountSetProxy: 'providers.account.set_proxy',
  AccountTest: 'providers.account.test',
  AccountRetest: 'providers.account.retest',
  AccountReset: 'providers.account.reset',
  AccountLoginStart: 'providers.account.login.start',
  AccountLoginCancel: 'providers.account.login.cancel',
  ProvidersRefreshAll: 'providers.refresh_all',
  AggregateGet: 'providers.aggregate.get',
  AggregateUpdate: 'providers.aggregate.update',
  AggregateProbeExpiry: 'providers.aggregate.probe_expiry',
  AggregateRejectNonExpiring: 'providers.aggregate.reject_non_expiring',
  AggregateClearRejected: 'providers.aggregate.clear_rejected',
  AggregateActiveProvider: 'providers.aggregate.active_provider',
  AggregateSetMerge: 'providers.aggregate.set_merge',
  AggregateClearMerges: 'providers.aggregate.clear_merges',
  ProvidersSettingsGet: 'providers.settings.get',
  ProvidersSettingsSet: 'providers.settings.set',
  LedgerSummary: 'providers.ledger.summary',
  LedgerDailyHeatmap: 'providers.ledger.daily_heatmap',
  LedgerDailyDetail: 'providers.ledger.daily_detail',
  LedgerDailyDelete: 'providers.ledger.delete_day',
  LedgerDailyExportCSV: 'providers.ledger.export_daily_csv',
  BackupExport: 'providers.backup.export',
  BackupImport: 'providers.backup.import',
  RefreshLogsList: 'providers.logs.list',
  MigratePreview: 'migrate.preview',
  MigrateRun: 'migrate.run',

  TerminalList: 'terminal.list',
  TerminalHistory: 'terminal.history',
  TerminalCreate: 'terminal.create',
  TerminalWrite: 'terminal.write',
  TerminalResize: 'terminal.resize',
  TerminalClose: 'terminal.close',
  TerminalRestart: 'terminal.restart',
  TerminalPresets: 'terminal.presets',
  TerminalPresetSave: 'terminal.preset.save',
  TerminalPresetSuggest: 'terminal.preset.suggest',
  TerminalSnapshot: 'terminal.snapshot',

  MainAgentOptions: 'main_agent.options',

  ExecutorsList: 'executors.list',
  ExecutorsTierSetReadiness: 'executors.tier.set_readiness',
  ExecutorsTierSave: 'executors.tier.save',
  ExecutorsTierCostClear: 'executors.tier.cost_clear',
  ExecutorsTierDelete: 'executors.tier.delete',
  ExecutorsSessionGet: 'executors.session.get',
  ExecutorsSessionSend: 'executors.session.send',
  ExecutorsSessionCancel: 'executors.session.cancel',

  CLIAccountsList: 'cli_accounts.list',
  CLIAccountsSave: 'cli_accounts.save',
  CLIAccountsSwitch: 'cli_accounts.switch',
  CLIAccountsDelete: 'cli_accounts.delete',
  ExecutorsSessionReset: 'executors.session.reset',

  DesignCreate: 'design.create',
} as const;

export type RpcMethodName = (typeof RPC_METHODS)[keyof typeof RPC_METHODS];

/** 无参数或无结果占位类型，对应 api.Empty。 */
export type Empty = Record<string, never>;

/** JSON 原始值。 */
export type JsonValue =
  | string
  | number
  | boolean
  | null
  | JsonValue[]
  | { [key: string]: JsonValue };

/** 服务端推送的事件包装，对应 api.Event。 */
export interface ApiEvent<T = unknown> {
  topic: ApiEventTopic | (string & {});
  seq: number;
  data: T;
}

/** 本地桥接 /api/bootstrap 返回体（桌面端技术方案 表 3-1）。 */
export interface BootstrapInfo {
  initialPath: string;
  gallery: boolean;
  connected: boolean;
}

/** 本地桥接 /api/rpc 错误对象。 */
export interface RpcErrorBody {
  code: number;
  message: string;
  data?: JsonValue;
}

/** 本地桥接 /api/rpc 请求与响应包装。 */
export interface RpcEnvelopeRequest<P = unknown> {
  method: string;
  params?: P;
}

export interface RpcEnvelopeResponse<R = unknown> {
  result?: R;
  error?: RpcErrorBody;
}

/* ==================== M0 方法参数与结果 ==================== */

export interface HelloParams {
  protocol: number;
  client: ClientType | string;
  pid: number;
}

export interface HelloResult {
  protocol: number;
  version: string;
  pid: number;
}

export interface StatusResult {
  version: string;
  pid: number;
  /** 服务启动时间，Unix 毫秒。 */
  startedAt: number;
  home: string;
}

export interface SubscribeParams {
  topics: string[];
}

export interface WorkspaceItem {
  path: string;
  favorite: boolean;
  /** 最近打开时间，Unix 毫秒。 */
  lastOpenedAt: number;
  /** 该目录当前在磁盘上是否仍存在。 */
  exists: boolean;
}

export interface WorkspaceListResult {
  items: WorkspaceItem[];
}

export interface WorkspaceOpenParams {
  path: string;
}

export interface WorkspaceFavoriteParams {
  path: string;
  on: boolean;
}

export interface WorkspaceRemoveParams {
  path: string;
}

export type ApprovalPolicy = 'ask' | 'allowlist' | 'bypass';

export interface ConfigResult {
  approvalPolicy: ApprovalPolicy;
  skin: Skin;
}

export interface SetSkinParams {
  skin: Skin;
}

export interface LayoutGetParams {
  path: string;
}

export interface LayoutGetResult {
  data: JsonValue | null;
}

export interface LayoutSaveParams {
  path: string;
  data: JsonValue;
}

export type StatusFieldLevel = '' | 'ok' | 'warn' | 'err' | 'accent' | 'dim';

export interface StatusFieldPart {
  key: string;
  label: string;
  value: string;
  count?: number;
}

export interface StatusField {
  key: string;
  label: string;
  value: string;
  level: StatusFieldLevel | (string & {});
  parts?: StatusFieldPart[];
}

export interface StatusSnapshotResult {
  fields: StatusField[];
  /** 当前工作目录下正在运行的下发任务数，无工作目录时为 0。 */
  wip: number;
}

/* ==================== M1 会话与档位参数与结果 ==================== */

export interface SessionMeta {
  id: string;
  workspacePath: string;
  title: string;
  mode: SessionMode;
  tier: string;
  modelSource: string;
  modelId: string;
  reasoning: string;
  /** 会话详情及运行中的状态通知携带，列表不逐项加载模型目录。 */
  contextWindow?: number;
  lastRoute: SessionLastRoute | null;
  status: SessionStatus;
  parentId: string;
  forkSeq: number;
  taskId: string;
  eventCount: number;
  inputTokens: number;
  outputTokens: number;
  createdAt: number;
  updatedAt: number;
}

export interface SessionListParams {
  workspacePath: string;
  initialOnly?: boolean;
  preferredId?: string;
}

export interface SessionListResult {
  items: SessionMeta[];
}

export interface SessionCreateParams {
  workspacePath: string;
  tier: string;
  mode: SessionMode;
  title: string;
  /**
   * 以 MyAgent 默认注入环境创建主Agent 会话；省略等价于 false。
   * 为 true 时 injectSkills 与 allowTools 覆盖配置默认值，留空则取配置默认。
   */
  mainAgent?: boolean;
  /** 要注入的技能名，仅 mainAgent 为 true 时生效。 */
  injectSkills?: string[];
  /** 要放行的工具名，仅 mainAgent 为 true 时生效；为空表示开放全部内置工具。 */
  allowTools?: string[];
}

export interface SessionGetParams {
  id: string;
  /** 只返回序号大于它的日志事件；为 0 时返回全部。 */
  afterSeq: number;
}

export interface ApprovalRequest {
  requestId: string;
  tool: string;
  slice: string;
  summary: string;
  command: string;
}

export interface QuestionRequest {
  requestId: string;
  question: string;
  options: string[];
}

export interface SessionGetResult {
  meta: SessionMeta;
  events: SessionLogEvent[];
  approvals: ApprovalRequest[];
  questions: QuestionRequest[];
}

export interface TaskMessageParams {
  workspacePath: string;
  runId: string;
  sessionId: string;
  content: string;
}

export interface TaskMessageResult {
  runId: string;
  sessionId: string;
  /** 消费时随 message.user 回传，未投递时随 turn.end 回传。 */
  inputId: string;
  queued: boolean;
}

export interface SessionSendParams {
  approvalPolicy?: ApprovalPolicy;
  id: string;
  content: string;
  /** 本次发送随附的附件；省略等价于不带附件。 */
  attachments?: SessionAttachmentInput[];
}

/** session.send 传入的单个附件输入，对应 api.AttachmentInput；dataBase64 与 path 二选一。 */
export interface SessionAttachmentInput {
  name?: string;
  mediaType?: string;
  dataBase64?: string;
  path?: string;
}

/** 会话附件的对外元信息摘要，对应 api.AttachmentMeta。 */
export interface SessionAttachmentMeta {
  id: string;
  name: string;
  mediaType: string;
  size: number;
  isImage: boolean;
}

/** session.attachment.get 的请求参数，对应 api.SessionAttachmentGetParams。 */
export interface SessionAttachmentGetParams {
  sessionId: string;
  attachmentId: string;
}

/** session.attachment.get 的返回结果，对应 api.SessionAttachmentGetResult。 */
export interface SessionAttachmentGetResult {
  mediaType: string;
  name: string;
  dataBase64: string;
}

export interface SessionCancelParams {
  id: string;
}

export interface SessionForkParams {
  id: string;
  seq: number;
  title: string;
}

export interface SessionDeleteParams {
  id: string;
}

export interface SessionApproveParams {
  id: string;
  requestId: string;
  decision: ApprovalDecision;
}

export interface SessionAnswerParams {
  id: string;
  requestId: string;
  answer: string;
}

export interface SessionSetTierParams {
  id: string;
  tier: string;
}

export interface TierInfo {
  name: string;
  endpoint: string;
  channel: string;
  model: string;
  reasoning: string;
  contextWindow: number;
}

export interface TiersListResult {
  items: TierInfo[];
  default: string;
}

/* ==================== 会话事件负载（internal/api/api.go） ==================== */

export interface SessionCreatedEvent {
  meta: SessionMeta;
}

export interface SessionStreamEvent {
  sessionId: string;
  kind: SessionStreamKind;
  delta: string;
}

export interface SessionEventPayload {
  sessionId: string;
  event: SessionLogEvent;
}

export interface SessionApprovalEvent extends ApprovalRequest {
  sessionId: string;
}

export interface SessionQuestionEvent extends QuestionRequest {
  sessionId: string;
}

/* ==================== 会话日志事件（internal/session/event.go） ==================== */

export type SessionLogEventType =
  | 'session.meta'
  | 'turn.start'
  | 'turn.end'
  | 'message.user'
  | 'message.assistant'
  | 'tool.result'
  | 'context.summary'
  | 'approval.decision'
  | 'todo.updated';

export interface LLMUsage {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
}

export interface LLMToolCall {
  id: string;
  name: string;
  arguments: string;
}

export interface SessionLogEvent<T = unknown> {
  seq: number;
  ts: number;
  type: SessionLogEventType | (string & {});
  data: T;
}

export interface SessionMetaLogData {
  session_id?: string;
  workspace_path: string;
  title?: string;
  mode: SessionMode;
  tier: string;
  task_id?: string;
  parent_id?: string;
  fork_seq?: number;
}

export interface TurnStartLogData {
  run_id?: string;
  turn_id?: number;
  input?: string;
}

export interface TurnEndLogData {
  undelivered?: string[];
  turn_id?: number;
  reason: 'completed' | 'cancelled' | 'error' | (string & {});
  error?: string;
  steps?: number;
  usage?: LLMUsage;
}

export interface UserMessageLogData {
  input_id?: string;
  content: string;
  /** 随本条用户消息落库的附件记录，键名为蛇形，与 RPC 侧 AttachmentMeta 的驼峰键名不同。 */
  attachments?: SessionEventAttachment[];
}

/** message.user 事件里的附件记录，对应 session.Attachment。 */
export interface SessionEventAttachment {
  id: string;
  name: string;
  media_type: string;
  size: number;
  is_image: boolean;
  rel_path: string;
}

export interface AssistantMessageLogData {
  content?: string;
  reasoning?: string;
  tool_calls?: LLMToolCall[];
  usage?: LLMUsage;
  finish_reason?: string;
}

export interface ToolResultLogData {
  tool_call_id: string;
  name: string;
  content: string;
  is_error?: boolean;
  spilled_path?: string;
}

export interface ContextSummaryLogData {
  upto_seq: number;
  summary: string;
}

export interface ApprovalDecisionLogData {
  request_id?: string;
  tool: string;
  summary?: string;
  decision: ApprovalDecision;
  reason?: string;
}

export interface TodoItem {
  id?: string;
  content: string;
  status: string;
}

export interface TodoUpdatedLogData {
  items: TodoItem[];
}

/* ==================== M2 下发、切片与日志观测（internal/api/api.go） ==================== */

export interface DispatchSubmitParams {
  tier: string;
  listId: string;
  sliceId: string;
  project: string;
  scratchpad: string;
  promptFile: string;
  title: string;
  timeoutSec: number;
}

/** 旧运行可能只有 sliceId。执行完成不代表交付通过或已评价。 */
interface TaskSelectionFields {
  taskUid?: string;
  taskKind?: 'list' | 'standalone';
  taskId?: string;
  parentRunId?: string;
  attempt?: number;
  selectionMode?: SelectionMode;
  decision?: SelectionDecisionSnapshot;
  deliveryStatus?: DeliveryStatus;
  reviewStatus?: ReviewStatus;
  reviewGrade?: ReviewGrade;
  latestReview?: TaskReviewRecord;
}

export interface DispatchRecord extends TaskSelectionFields {
  runId: string;
  taskKey: string;
  workspacePath: string;
  listId: string;
  sliceId: string;
  title: string;
  tier: string;
  sessionId: string;
  logPath: string;
  resultPath: string;
  status: DispatchStatus;
  exitCode: number;
  filesChanged: number;
  resultStatus: DispatchResultStatus | '';
  errorMessage: string;
  startedAt: number;
  finishedAt: number;
  elapsedSec: number;
  resultJson?: JsonValue;
  /** 受理入口（rpc / tool / cli）；旧记录为空串，不能据此推断是否内部执行。 */
  origin?: string;
  /** 实际执行器名；self（或旧记录留空）复用会话，其他模板走外部日志窗口。 */
  executor?: string;
  /** 受理顺序号；排队记录按它先到先服务。 */
  seq?: number;
}

export interface DispatchCancelParams {
  runId: string;
}

export interface DispatchListParams {
  workspacePath: string;
}

export interface DispatchListResult {
  items: DispatchRecord[];
}

export interface DispatchGetParams {
  runId: string;
}

export type DispatchUpdatedEvent = DispatchRecord;

export interface DispatchFinishedEvent {
  runId: string;
  exitCode: number;
  status: DispatchResultStatus | '';
  filesChanged: number;
  logPath: string;
  resultPath: string;
  elapsedSec: number;
  error: string;
  stderrDetail: string;
}

/** task.submit 的强类型入参，对应 internal/api/api.go 的 TaskSubmitParams。 */
export interface TaskSubmitParams {
  taskUid?: string;
  taskKind?: 'list' | 'standalone';
  taskId?: string;
  parentRunId?: string;
  facts?: TaskFacts;
  delegation?: DelegationSnapshot;
  workspacePath: string;
  requestId?: string;
  prompt: string;
  promptFile: string;
  title: string;
  executor?: string;
  tier: string;
  coord?: string;
  timeoutSec: number;
  listId?: string;
  sliceId?: string;
  scratchpad?: string;
  metadata?: JsonValue;
  modelSource?: string;
  modelId?: string;
  reasoning?: string;
  resultMode?: string;
  resultSchema?: JsonValue;
}

/** 通用任务受理记录；终态以运行记录为准，日志里的错误行不参与判定。 */
export interface TaskRecord extends TaskSelectionFields {
  modelFamily?: string;
  modelVersion?: string;
  facts?: TaskFacts;
  delegation?: DelegationSnapshot;
  requestFingerprint?: string;
  health?: JsonValue;
  runId: string;
  taskKey: string;
  workspacePath: string;
  listId?: string;
  sliceId?: string;
  title: string;
  tier: string;
  sessionId: string;
  logPath: string;
  resultPath: string;
  status: DispatchStatus;
  exitCode: number;
  filesChanged: number;
  resultStatus: DispatchResultStatus | '';
  errorMessage: string;
  startedAt: number;
  finishedAt: number;
  elapsedSec: number;
  resultJson?: JsonValue;
  requestId?: string;
  origin?: string;
  executor: string;
  metadata?: JsonValue;
  seq?: number;
  reused?: boolean;
}

export type SelectionMode = 'auto' | 'manual' | 'legacy';
export type MetricScoreSource = ExecutorScoreSource | 'estimated' | 'unknown' | 'missing';
export type DeliveryStatus = '' | 'done' | 'partial' | 'blocked' | 'failed';
export type ReviewStatus = 'unreviewed' | 'reviewed' | 'corrected' | 'voided';
/** N 表示不计入模型能力样本，不能据此推断通过或失败。 */
export type ReviewGrade = 'A' | 'B' | 'C' | 'D' | 'E' | 'N';
export type RankBoard = 'capability' | 'track_record' | 'value';
export type RetryAction = 'none' | 'rework_same_tier' | 'switch_channel' | 'escalate_tier'
  | 'return_spec' | 'manual_takeover' | 'abort';
export type ReviewResponsibility = 'unknown' | 'model' | 'spec' | 'rate_limit'
  | 'upstream' | 'cancelled' | 'timeout' | 'tooling';

export interface MetricValue {
  /** 未填与实测 0 分不同，展示时同时检查 known。 */
  value?: number;
  known: boolean;
  source?: MetricScoreSource;
  sourceNote?: string;
  updatedAt?: number;
}

export interface RelativeCost {
  /** 正小数相对成本，缺失时不能用旧整数价格代替。 */
  amount?: number;
  known: boolean;
  unit?: string;
  /** 仅用于追溯旧价格映射。 */
  legacyPrice?: number;
  source?: string;
  sourceNote?: string;
}

export interface DelegationSnapshot {
  prompt?: string;
  promptFile?: string;
  promptHash?: string;
  promptBytes?: number;
  listFile?: string;
  listTitle?: string;
  detailFile?: string;
  detailArchived?: boolean;
  techStack?: string[];
  filesScope?: string[];
  readFiles?: string[];
  dependencies?: string[];
  acceptance?: string[];
  capturedAt?: number;
}

export interface TaskFacts {
  category?: string;
  taskType?: string;
  techStack?: string[];
  complexity?: number;
  difficulty?: string;
  granularity?: number;
  importance?: string;
  scopeFileCount?: number;
  crossModule?: boolean;
  hasReferenceImpl?: boolean;
  referenceFiles?: string[];
  dependencies?: string[];
  requiredCapabilities?: string[];
  acceptanceCriteria?: string[];
  verificationMode?: string;
  verificationStrict?: boolean;
  riskLevel?: string;
  specClarity?: number;
  delegationNote?: string;
  tags?: string[];
  extra?: JsonValue;
}

export interface ModelCandidateKey {
  executor?: string;
  provider?: string;
  accountId?: string;
  modelFamily?: string;
  modelId?: string;
  tierName?: string;
  reasoning?: string;
  /** 模型版本，与策略版本独立。 */
  version?: string;
  coord?: string;
}

export interface EffectiveSampleSummary {
  rawCount: number;
  attributedCount: number;
  /** 按反馈权重和衰减计算，允许小数。 */
  effectiveSamples: number;
  distinctTasks: number;
  passCount: number;
  failCount: number;
  partialCount: number;
  netPassRatio: number;
  bucketLabel?: string;
  maxCorrection: number;
  sufficient: boolean;
  asOfMs?: number;
}

export interface ScoreCorrectionDetail {
  baseScore: number;
  delta: number;
  adjustedScore: number;
  clamped: boolean;
  samples: EffectiveSampleSummary;
  decayApplied: boolean;
  scopeKey?: string;
  evidenceRunIds?: string[];
  revisionRefs?: string[];
  reason?: string;
  policyVersion?: number;
}

export interface CandidateDecision {
  candidate: ModelCandidateKey;
  eligible: boolean;
  excludedReasons?: string[];
  exclusionDetails?: string[];
  readiness?: string;
  cost: RelativeCost;
  baseScore?: number;
  scoreKnown: boolean;
  estimatedUsed: boolean;
  missingMetrics?: string[];
  metricSources?: Record<string, MetricScoreSource>;
  correction?: ScoreCorrectionDetail;
  finalScore?: number;
  threshold?: number;
  budget?: number;
  valueRatio?: number;
  rank?: number;
  dominatedBy?: string;
  reason?: string;
}

export interface SelectionDecisionSnapshot {
  decisionId?: string;
  runId?: string;
  taskUid?: string;
  selectionMode?: SelectionMode;
  /** 由服务端根据实际连接身份写入，仅供审计。 */
  authorized?: boolean;
  authSource?: string;
  authNote?: string;
  manualOverride?: boolean;
  policyVersion?: number;
  policyHash?: string;
  decidedAt?: number;
  /** 历史取样截止点，Unix 毫秒。 */
  asOfMs?: number;
  selected?: ModelCandidateKey;
  selectedBaseScore?: number;
  selectedDelta?: number;
  selectedFinalScore?: number;
  selectedCost?: RelativeCost;
  threshold?: number;
  budget?: number;
  escalated?: boolean;
  escalationCap?: number;
  fallbackUsed?: boolean;
  /** 选型成功执行但无可用候选时的原因。 */
  noCandidateReason?: string;
  reason?: string;
  taskFactsSnapshot?: TaskFacts;
  candidates?: CandidateDecision[];
  legacyCoord?: string;
  replayed?: boolean;
}

export interface VerifyCommandEvidence {
  cmd: string;
  exitCode?: number;
  summary?: string;
}

export interface ReviewCriterionResult {
  criterion: string;
  /** 缺省表示未验证，false 表示验证失败。 */
  passed?: boolean;
  evidence?: string;
  note?: string;
}

export interface ReviewEvidence {
  buildPassed?: boolean;
  testsPassed?: boolean;
  verifyCommands?: VerifyCommandEvidence[];
  filesChanged?: string[];
  exitCode?: number;
  elapsedSec?: number;
  logExcerpt?: string;
  artifactRefs?: string[];
}

export interface TaskReviewRecord {
  reviewId?: string;
  revision?: number;
  previousReviewId?: string;
  idempotencyKey?: string;
  runId: string;
  taskUid?: string;
  actualCandidate?: ModelCandidateKey;
  executionStatus?: string;
  deliveryStatus?: DeliveryStatus;
  reviewStatus?: ReviewStatus;
  grade?: ReviewGrade;
  countsTowardSample?: boolean;
  responsibility?: ReviewResponsibility;
  remediation?: string;
  reviewerKind?: string;
  reviewerId?: string;
  isUserCorrection?: boolean;
  voided?: boolean;
  voidReason?: string;
  criteria?: ReviewCriterionResult[];
  evidence?: ReviewEvidence;
  summary?: string;
  notes?: string;
  createdAt?: number;
  updatedAt?: number;
  supersededAt?: number;
}

export interface SelectionObjectiveWeights {
  quality: number;
  cost: number;
  trackRecord: number;
  latency: number;
}

export interface CategorySelectionRule {
  category: string;
  metricWeights?: Record<string, number>;
  requiredCapabilities?: string[];
  baseThreshold: number;
  maxThreshold: number;
  baseBudget: number;
  maxBudget: number;
  difficultyThresholdScale: number;
  importanceBudgetScale: number;
  referenceDiscount: number;
  dependencyBoost: number;
  allowSubjectiveEscalation: boolean;
  maxSubjectiveBoost: number;
}

export interface SampleCapBucket {
  minSamples: number;
  /** 省略表示该档无上限。 */
  maxSamples?: number;
  maxDelta: number;
  label: string;
}

export interface FeedbackCorrectionPolicy {
  enabled: boolean;
  minSamples: number;
  buckets?: SampleCapBucket[];
  halfLifeDays: number;
  versionDecayFactor: number;
  gradeWeights?: Record<string, number>;
  countedResponsibilities?: string[];
  dedupeByTaskTier: boolean;
  includePartialAsPassWeight: number;
}

export interface RetryEscalationPolicy {
  maxReworkSameTier: number;
  maxChannelSwitches: number;
  maxEscalations: number;
  maxTotalAttempts: number;
  maxBudgetOverrunRatio: number;
  maxThresholdStep: number;
  allowAutoDowngrade: boolean;
}

export interface LegacyPriceMapping {
  formula?: string;
  scale: number;
  baselineTotal: number;
  preserveOriginal: boolean;
  note?: string;
}

export interface SelectionPolicyConfig {
  version: number;
  name?: string;
  description?: string;
  baselineTotal: number;
  enabled: boolean;
  weights: SelectionObjectiveWeights;
  categories?: Record<string, CategorySelectionRule>;
  defaultCategory: CategorySelectionRule;
  feedback: FeedbackCorrectionPolicy;
  retry: RetryEscalationPolicy;
  legacyPriceMap: LegacyPriceMapping;
  scoreSourceWeights?: Record<string, number>;
  allowEstimatedScores: boolean;
  updatedAt?: number;
  updatedBy?: string;
  changeNote?: string;
  policyHash?: string;
}

/** 选型回放/模拟模式，对应 internal/api/selection_rpc.go。 */
export const REPLAY_MODE_HISTORICAL = 'historical' as const;
export const REPLAY_MODE_CURRENT_POLICY = 'current_policy' as const;
export type ReplayMode = typeof REPLAY_MODE_HISTORICAL | typeof REPLAY_MODE_CURRENT_POLICY;

/** 单条回放记录的可还原状态。 */
export const REPLAY_RESTORE_EXACT = 'exact' as const;
export const REPLAY_RESTORE_PARTIAL = 'partial' as const;
export const REPLAY_RESTORE_UNRESTORABLE = 'unrestorable' as const;
export type ReplayRestoreStatus =
  | typeof REPLAY_RESTORE_EXACT
  | typeof REPLAY_RESTORE_PARTIAL
  | typeof REPLAY_RESTORE_UNRESTORABLE;

export interface SelectionReplayParams {
  workspacePath?: string;
  policyVersion?: number;
  /** 内联基线策略，优先于 policyVersion。 */
  policy?: SelectionPolicyConfig;
  comparePolicyVersion?: number;
  /** 内联新策略，优先于 comparePolicyVersion。 */
  comparePolicy?: SelectionPolicyConfig;
  taskUids?: string[];
  runIds?: string[];
  category?: string;
  asOfMs?: number;
  disableFeedback?: boolean;
  includeCandidates?: boolean;
  offset?: number;
  limit?: number;
}

export interface SelectionReplayRPCParams extends SelectionReplayParams {
  /** 省略时服务端按 current_policy 处理；historical 模式不接受策略覆盖或对比参数。 */
  mode?: ReplayMode;
}

export interface SelectionReplayItem {
  runId: string;
  taskUid?: string;
  listId?: string;
  taskId?: string;
  sliceId?: string;
  category?: string;
  actualCandidate?: ModelCandidateKey;
  actualDelivery?: string;
  actualGrade?: string;
  baseline?: SelectionDecisionSnapshot;
  proposed?: SelectionDecisionSnapshot;
  changed: boolean;
  costDelta?: number;
  scoreDelta?: number;
  /** no_learning_diff / unrestorable / manual_override / rework_same_tier。 */
  notes?: string;
}

export interface SelectionReplayRPCItem extends SelectionReplayItem {
  restorable?: boolean;
  restoreStatus?: ReplayRestoreStatus;
  restoreReason?: string;
  missingItems?: string[];
  actualSelectionMode?: SelectionMode;
  actualManualOverride?: boolean;
  actualCost?: RelativeCost;
  actualPolicyVersion?: number;
  /** 受理时的决策时间和取样截止时间，均为 Unix 毫秒。 */
  actualDecidedAt?: number;
  actualAsOfMs?: number;
  autoRecommended?: SelectionDecisionSnapshot;
  noLearning?: SelectionDecisionSnapshot;
  /** 理论成本减实际成本，仅双方都已知时返回。 */
  actualVsProposedCostDelta?: number;
  actualVsBaselineCostDelta?: number;
  baselineNoCandidate?: boolean;
  proposedNoCandidate?: boolean;
  evidenceCovered?: boolean;
  evidenceMissingItems?: string[];
}

export interface SelectionReplayResult {
  baselineVersion: number;
  proposedVersion: number;
  asOfMs?: number;
  /** 本次取样的运行数，可能大于可复算的明细数。 */
  total: number;
  changedCount: number;
  items: SelectionReplayItem[];
  readOnly: boolean;
}

export interface ModelRankRow {
  rank: number;
  candidate: ModelCandidateKey;
  readiness?: string;
  cost: RelativeCost;
  capabilityScore?: number;
  trackRecordScore?: number;
  valueScore?: number;
  /** 服务端取平均运行耗时，单位为秒。 */
  efficiencyScore?: number;
  reliabilityRate?: number;
  coverageRate?: number;
  reworkRate?: number;
  /** 平均补救耗时，单位为秒。 */
  reworkCost?: number;
  sampleCount: number;
  effectiveSamples: number;
  sampleSufficient: boolean;
  estimatedUsed: boolean;
  missingMetrics?: string[];
  correction?: ScoreCorrectionDetail;
  predictedOnly?: boolean;
}

export interface ModelRankBoard {
  board: RankBoard;
  category?: string;
  policyVersion: number;
  asOfMs?: number;
  rows: ModelRankRow[];
}

export interface SelectionPolicyVersionItem {
  version: number;
  updatedAt?: number;
  policyHash?: string;
  policy: SelectionPolicyConfig;
}

export interface SelectionPolicyListResult {
  versions: SelectionPolicyVersionItem[];
}

export interface SelectionPolicyGetParams {
  /** 省略或 0 读取最新已提交版本。 */
  version?: number;
}

export interface SelectionPolicySaveParams {
  policy: SelectionPolicyConfig;
  idempotencyKey?: string;
  updatedBy?: string;
  changeNote?: string;
}

export interface SelectionArchiveListParams {
  listOnly?: boolean;
  /** 省略时检索全部项目。 */
  workspacePath?: string;
  category?: string;
  stack?: string;
  version?: string;
  /** standalone 仅查独立任务。 */
  listId?: string;
  /** 创建时间区间起点，Unix 毫秒。 */
  createdAfter?: number;
  /** 创建时间区间终点，Unix 毫秒。 */
  createdBefore?: number;
  offset?: number;
  limit?: number;
}

export interface SelectionArchiveItem {
  latestStatus?: string;
  latestTier?: string;
  listedModel?: string;
  listedStatus?: string;
  listPath?: string;
  taskUid: string;
  workspacePath?: string;
  listId?: string;
  taskId?: string;
  taskNo?: string;
  title?: string;
  kind?: string;
  category?: string;
  stack?: string;
  version?: string;
  createdAt?: number;
  updatedAt?: number;
}

export interface SelectionArchiveListResult {
  items: SelectionArchiveItem[];
  total: number;
  offset: number;
  limit: number;
}

export interface SelectionArchiveGetParams {
  taskUid: string;
}

export interface SelectionArchiveInvocation {
  runId?: string;
  requestId?: string;
  sourcePath?: string;
  prompt?: string;
  executor?: string;
  tier?: string;
  coord?: string;
  recordedAt?: number;
}

export interface SelectionArchiveDecision {
  runId?: string;
  revision: number;
  policyVersion?: string;
  manualOverride?: boolean;
  reason?: string;
  decidedAt?: number;
  recordedAt?: number;
  snapshot?: SelectionDecisionSnapshot;
  costJson?: JsonValue;
}

export interface SelectionArchiveRun {
  runId: string;
  taskUid?: string;
  requestId?: string;
  executor?: string;
  tier?: string;
  coord?: string;
  modelSource?: string;
  modelId?: string;
  reasoning?: string;
  status?: string;
  resultStatus?: string;
  exitCode: number;
  filesChanged: number;
  errorMessage?: string;
  startedAt?: number;
  finishedAt?: number;
  elapsedSec?: number;
  invocations?: SelectionArchiveInvocation[];
  decisions?: SelectionArchiveDecision[];
  review?: TaskReviewRecord;
}

export interface SelectionArchiveDetail {
  task: SelectionArchiveItem;
  runs: SelectionArchiveRun[];
  total: number;
}

export interface SelectionDecisionGetParams {
  workspacePath: string;
  runId: string;
}

export interface SelectionDecisionDetail {
  runId: string;
  taskUid?: string;
  taskKind?: 'list' | 'standalone';
  taskId?: string;
  workspacePath?: string;
  status?: string;
  resultStatus?: string;
  selectionMode?: SelectionMode;
  /** false 表示旧运行没有固化的选型快照。 */
  frozen: boolean;
  decision?: SelectionDecisionSnapshot;
  delegation?: DelegationSnapshot;
  review?: TaskReviewRecord;
  reviewHistory?: TaskReviewRecord[];
}

export interface SelectionRanksParams {
  board?: RankBoard;
  workspacePath?: string;
  category?: string;
  stack?: string;
  version?: string;
  policyVersion?: number;
  asOfMs?: number;
  offset?: number;
  limit?: number;
}

export interface SelectionRanksResult {
  board: ModelRankBoard;
  total: number;
  offset: number;
  limit: number;
}

export interface SelectionReplayRPCResult extends SelectionReplayResult {
  items: SelectionReplayRPCItem[];
  mode?: ReplayMode;
  /** 服务端本次取样的统一截止时间，Unix 毫秒。 */
  effectiveAsOfMs?: number;
  policyVersions?: number[];
  offset?: number;
  limit?: number;
  /** 还原、覆盖和成本统计仅针对当前页，total 则为筛选后的全部运行数。 */
  restorableCount?: number;
  partialCount?: number;
  unrestorableCount?: number;
  manualOverrideCount?: number;
  baselineNoCandidateCount?: number;
  proposedNoCandidateCount?: number;
  evidenceCoverageRate?: number;
  evidenceCoveredCount?: number;
  missingEvidenceCount?: number;
  coverageRate: number;
  baselineCoverageRate: number;
  /** 仅累计选中且成本已知的候选，不代表实际支出。 */
  theoreticalCost: number;
  baselineTheoreticalCost: number;
  actualCostTotal?: number;
  actualCostKnownCount?: number;
  theoreticalVsActualCostDelta?: number;
  baselineVsActualCostDelta?: number;
  noLearningChangedCount: number;
}

export interface TaskReselectCounts {
  totalAttempts: number;
  reworkSameTier: number;
  channelSwitches: number;
  escalations: number;
}

export interface TaskReselectParams {
  workspacePath: string;
  parentRunId: string;
  action?: RetryAction;
  reason?: string;
  responsibility?: ReviewResponsibility;
  summary?: string;
  unfinished?: string[];
  modifiedFiles?: string[];
  extraPrompt?: string;
  requestId?: string;
  timeoutSec?: number;
  /** 仅手动指定时传入，需同时提交 manualReason 并由服务端校验窗口归属。 */
  manualCandidate?: ModelCandidateKey;
  manualReason?: string;
}

export interface TaskReselectResult {
  parentRunId: string;
  taskUid?: string;
  action: string;
  reason?: string;
  retried: boolean;
  reused?: boolean;
  stopped: boolean;
  stopReason?: string;
  attempt?: number;
  countsTowardSample: boolean;
  escalationLevel?: number;
  excludedKeys?: string[];
  excludedPools?: string[];
  counts: TaskReselectCounts;
  record?: TaskRecord;
  decision?: SelectionDecisionSnapshot;
}

export interface TaskSubmitManualParams extends TaskSubmitParams {
  requestId: string;
  candidate: ModelCandidateKey & { executor: string; tierName: string };
  reason: string;
}

export interface SelectionReviewSubmitParams {
  workspacePath?: string;
  runId: string;
  idempotencyKey?: string;
  deliveryStatus?: DeliveryStatus;
  responsibility?: ReviewResponsibility;
  remediation?: string;
  remediationRounds?: number;
  remediationFilesChanged?: number;
  remediationElapsedSec?: number;
  /** 服务端缺省按主 Agent 处理，桌面用户纠正须显式传 user。 */
  reviewerKind?: 'main_agent' | 'user';
  reviewerId?: string;
  reviewerVersion?: string;
  criteria?: ReviewCriterionResult[];
  evidence?: ReviewEvidence;
  summary?: string;
  notes?: string;
  actualCandidate?: ModelCandidateKey;
  /** 被纠正的评价标识，修订和撤回均保留历史。 */
  correctsReviewId?: string;
  void?: boolean;
  voidReason?: string;
}

export interface SelectionPolicyChangedEvent {
  version: number;
  policyHash?: string;
  updatedAt?: number;
  updatedBy?: string;
  changeNote?: string;
}

export interface SelectionDecisionChangedEvent {
  runId: string;
  taskUid?: string;
  workspacePath?: string;
  selectionMode?: SelectionMode;
  policyVersion?: number;
  action?: string;
  reason?: string;
  manualOverride?: boolean;
  decidedAt?: number;
}

export interface SelectionArchiveChangedEvent {
  taskUid?: string;
  runId?: string;
  workspacePath?: string;
  kind?: string;
  recordedAt?: number;
}

export interface TaskReviewChangedEvent {
  runId: string;
  taskUid?: string;
  workspacePath?: string;
  reviewId?: string;
  revision?: number;
  reviewStatus?: ReviewStatus;
  grade?: ReviewGrade;
  reviewerKind?: string;
  updatedAt?: number;
}

export type SelectionEvent =
  | (ApiEvent<SelectionPolicyChangedEvent> & { topic: typeof TOPIC_SELECTION_POLICY_CHANGED })
  | (ApiEvent<SelectionDecisionChangedEvent> & { topic: typeof TOPIC_SELECTION_DECISION_CHANGED })
  | (ApiEvent<SelectionArchiveChangedEvent> & { topic: typeof TOPIC_SELECTION_ARCHIVE_CHANGED })
  | (ApiEvent<TaskReviewChangedEvent> & { topic: typeof TOPIC_TASK_REVIEW_CHANGED });

export interface TaskGetParams {
  runId: string;
  workspacePath?: string;
  includeResult?: boolean;
  includeDecision?: boolean;
  includeReview?: boolean;
  includeDelegation?: boolean;
}

export interface TaskCancelParams {
  runId: string;
  workspacePath: string;
}

export interface TaskUpdatedEvent {
  record: TaskRecord;
}

export interface TaskFinishedEvent extends DispatchFinishedEvent {
  requestId?: string;
  finalStatus?: DispatchStatus;
}

export interface SlicesListParams {
  workspacePath: string;
}

export interface SliceEntry {
  id: string;
  order: number;
  description: string;
  dirStack: string;
  fileScope: string;
  agent: string;
  granularity: number;
  category: string;
  model: string;
  coord: string;
  status: string;
  remark: string;
  detailPath: string;
  latestRun?: DispatchRecord;
}

export interface SliceList {
  listId: string;
  fileName: string;
  filePath: string;
  /** 为 true 表示清单已归档（位于 Document/归档/<批次>/）。 */
  archived: boolean;
  archiveName: string;
  slices: SliceEntry[];
}

export interface SlicesListResult {
  items: SliceList[];
}

export interface SlicesChangedEvent {
  workspacePath: string;
}

/** 独立观察支持 plain 文本模板；任务托管流由服务端按模板决定，不向客户端索取格式。 */
export type LogwatchFormat =
  | ''
  | 'auto'
  | 'codex'
  | 'claude'
  | 'agy'
  | 'agy-wsl'
  | 'kimi'
  | 'myagent'
  | 'plain'
  | 'raw';

export interface LogwatchOpenParams {
  path: string;
  format: LogwatchFormat | (string & {});
  title: string;
  workspacePath: string;
  runId: string;
}

export interface LogStreamMeta {
  streamId: string;
  path: string;
  format: string;
  title: string;
  workspacePath: string;
  runId: string;
  status: LogwatchStreamStatus;
  nextSeq: number;
}

export interface LogwatchCloseParams {
  streamId: string;
}

export interface LogwatchListParams {
  workspacePath: string;
}

export interface LogwatchListResult {
  items: LogStreamMeta[];
}

export interface LogwatchTailParams {
  streamId: string;
  afterSeq: number;
  limit: number;
}

/** task.logs.open：streamId 续订已有流；runId 用托管直推流；否则按 path 独立跟随文件。 */
export interface TaskLogsOpenParams {
  workspacePath: string;
  streamId?: string;
  runId?: string;
  path?: string;
  format?: LogwatchFormat | (string & {});
  title?: string;
}

export interface TaskLogsTailParams {
  workspacePath: string;
  streamId?: string;
  runId?: string;
  afterSeq: number;
  limit: number;
}

/** 关闭只释放观察；不关闭托管进程，也不改变任务记录状态。 */
export interface TaskLogsCloseParams {
  workspacePath: string;
  streamId?: string;
  runId?: string;
}

/** 日志行真实附带的结构化信息；所有字段可选，缺失即不展示，不使用零值占位。 */
export interface LogLineDetail {
  command?: string;
  output?: string;
  exitCode?: number;
  files?: string[];
  patch?: string;
  durationMs?: number;
  usage?: LogTokenUsage;
}

export interface LogTokenUsage {
  inputTokens?: number;
  outputTokens?: number;
  cacheReadTokens?: number;
  cacheWriteTokens?: number;
  reasoningTokens?: number;
  totalTokens?: number;
}

export interface LogLine {
  seq: number;
  timestamp: number;
  receivedAt?: number;
  level: LogLevel;
  kind: LogKind;
  summary: string;
  raw: string;
  isError: boolean;
  detail?: LogLineDetail;
}

export interface LogwatchTailResult {
  /** 帧大小限制导致当前页提前结束。 */
  hasMore?: boolean;
  lines: LogLine[];
}

export interface LogwatchLineEvent {
  streamId: string;
  line: LogLine;
}

export interface LogwatchStatusEvent {
  streamId: string;
  status: LogwatchStreamStatus;
  message: string;
}

/* ==================== M3 渠道中心与本地网关（internal/api/api.go） ==================== */

/** 渠道标识；本轮移植范围收窄为 6 家。 */
export const PROVIDER_WORKBUDDY = 'workbuddy' as const;
export const PROVIDER_BUDDY = 'buddy' as const;
export const PROVIDER_QWENWORK = 'qwenwork' as const;
export const PROVIDER_TRAE = 'trae' as const;
export const PROVIDER_CODEARTS = 'codearts' as const;
export const PROVIDER_RACCOON = 'raccoon' as const;

export type ProviderId =
  | typeof PROVIDER_WORKBUDDY
  | typeof PROVIDER_BUDDY
  | typeof PROVIDER_QWENWORK
  | typeof PROVIDER_TRAE
  | typeof PROVIDER_CODEARTS
  | typeof PROVIDER_RACCOON;

/** 按界面卡片缺省顺序列出 6 家渠道，对应 api.ProviderIDs()。 */
export const PROVIDER_IDS: readonly ProviderId[] = [
  PROVIDER_WORKBUDDY,
  PROVIDER_BUDDY,
  PROVIDER_QWENWORK,
  PROVIDER_TRAE,
  PROVIDER_CODEARTS,
  PROVIDER_RACCOON,
] as const;

/** 账号状态取值，与 provider_accounts.status 的取值一致。 */
export const ACCOUNT_STATUS_OK = 'ok' as const;
export const ACCOUNT_STATUS_EXPIRED = 'expired' as const;
export const ACCOUNT_STATUS_INVALID = 'invalid' as const;
export const ACCOUNT_STATUS_DISABLED = 'disabled' as const;
export const ACCOUNT_STATUS_REFRESHING = 'refreshing' as const;

export type AccountStatus =
  | typeof ACCOUNT_STATUS_OK
  | typeof ACCOUNT_STATUS_EXPIRED
  | typeof ACCOUNT_STATUS_INVALID
  | typeof ACCOUNT_STATUS_DISABLED
  | typeof ACCOUNT_STATUS_REFRESHING;

/** 聚合路由排序模式，与 aggregate_settings.order_mode 的取值一致。 */
export const AGGREGATE_ORDER_EXPIRY = 'expiry' as const;
export const AGGREGATE_ORDER_MANUAL = 'manual' as const;

export type AggregateOrderMode = typeof AGGREGATE_ORDER_EXPIRY | typeof AGGREGATE_ORDER_MANUAL;

/** 登录步骤事件的状态取值。 */
export const LOGIN_STATUS_RUNNING = 'running' as const;
export const LOGIN_STATUS_DONE = 'done' as const;
export const LOGIN_STATUS_ERROR = 'error' as const;
export const LOGIN_STATUS_CANCELLED = 'cancelled' as const;

export type LoginStatus =
  | typeof LOGIN_STATUS_RUNNING
  | typeof LOGIN_STATUS_DONE
  | typeof LOGIN_STATUS_ERROR
  | typeof LOGIN_STATUS_CANCELLED;

/** 续期日志的动作与结果取值。 */
export const REFRESH_ACTION_REFRESH = 'refresh' as const;
export const REFRESH_ACTION_PROBE = 'probe' as const;
export const REFRESH_ACTION_SWITCH = 'switch' as const;
export const REFRESH_ACTION_LOGIN = 'login' as const;
export const REFRESH_ACTION_MIGRATE = 'migrate' as const;

export const REFRESH_STATUS_OK = 'ok' as const;
export const REFRESH_STATUS_FAILED = 'failed' as const;
export const REFRESH_STATUS_SKIPPED = 'skipped' as const;

export type RefreshAction =
  | typeof REFRESH_ACTION_REFRESH
  | typeof REFRESH_ACTION_PROBE
  | typeof REFRESH_ACTION_SWITCH
  | typeof REFRESH_ACTION_LOGIN
  | typeof REFRESH_ACTION_MIGRATE;

export type RefreshStatus =
  | typeof REFRESH_STATUS_OK
  | typeof REFRESH_STATUS_FAILED
  | typeof REFRESH_STATUS_SKIPPED;

/** 账本汇总范围取值，对应 providers.ledger.summary 的 range 参数。 */
export const LEDGER_RANGE_TODAY = 'today' as const;
export const LEDGER_RANGE_7D = '7d' as const;
export const LEDGER_RANGE_30D = '30d' as const;
export const LEDGER_RANGE_ALL = 'all' as const;

export type LedgerRange =
  | typeof LEDGER_RANGE_TODAY
  | typeof LEDGER_RANGE_7D
  | typeof LEDGER_RANGE_30D
  | typeof LEDGER_RANGE_ALL;

/** 独立本地网关的缺省端口，与本机 DSH 的 8326 错开。 */
export const DEFAULT_GATEWAY_PORT = 8327 as const;

/** 聚合候选门控状态取值，对应 aggregate 的 StateAllowed / StateRejected / StateDefaultRejected。 */
export const CANDIDATE_STATE_ALLOWED = 'allowed' as const;
export const CANDIDATE_STATE_REJECTED = 'rejected' as const;
export const CANDIDATE_STATE_DEFAULT_REJECTED = 'default_rejected' as const;

export type CandidateState =
  | typeof CANDIDATE_STATE_ALLOWED
  | typeof CANDIDATE_STATE_REJECTED
  | typeof CANDIDATE_STATE_DEFAULT_REJECTED;

/** 逻辑模型阻塞状态取值，对应 aggregate 的 BlockerNone / BlockerAllRejected / BlockerAllDefaultRejected / BlockerMixed。 */
export const BLOCKER_NONE = 'none' as const;
export const BLOCKER_ALL_REJECTED = 'all_rejected' as const;
export const BLOCKER_ALL_DEFAULT_REJECTED = 'all_default_rejected' as const;
export const BLOCKER_MIXED = 'mixed' as const;

export type ModelBlocker =
  | typeof BLOCKER_NONE
  | typeof BLOCKER_ALL_REJECTED
  | typeof BLOCKER_ALL_DEFAULT_REJECTED
  | typeof BLOCKER_MIXED;

/** 临期探测的状态取值，对应 aggregate 的 ExpiryStatus*。 */
export const EXPIRY_STATUS_UNUSABLE = 'unusable' as const;
export const EXPIRY_STATUS_EXPIRING = 'expiring' as const;
export const EXPIRY_STATUS_NEVER = 'never' as const;
export const EXPIRY_STATUS_UNKNOWN = 'unknown' as const;

export type ExpiryStatus =
  | typeof EXPIRY_STATUS_UNUSABLE
  | typeof EXPIRY_STATUS_EXPIRING
  | typeof EXPIRY_STATUS_NEVER
  | typeof EXPIRY_STATUS_UNKNOWN;

/** 临期探测的哨兵值：-1 表示本轮不可用，Number.MAX_SAFE_INTEGER 表示长期无到期，0 表示未知。 */
export const EXPIRY_AT_UNUSABLE = -1 as const;
export const EXPIRY_AT_NEVER: number = Number.MAX_SAFE_INTEGER;
export const EXPIRY_AT_UNKNOWN = 0 as const;

/** 备份导入模式取值，对应 providers.backup.import 的 mode。 */
export const BACKUP_MODE_MERGE = 'merge' as const;
export const BACKUP_MODE_REPLACE = 'replace' as const;

export type BackupMode = typeof BACKUP_MODE_MERGE | typeof BACKUP_MODE_REPLACE;

/** 本地网关的运行状态；token 为可复制的明文令牌，tokenMasked 用于界面展示。 */
export interface GatewayStatus {
  enabled: boolean;
  running: boolean;
  host: string;
  port: number;
  /** 是否允许局域网访问（true 时监听 0.0.0.0）。 */
  allowLan: boolean;
  /** OpenAI 兼容基址，形如 http://127.0.0.1:8327/v1。 */
  baseUrl: string;
  tokenMasked: string;
  token: string;
  /** 访问令牌文件路径。 */
  apiKeyFile: string;
  /** 网关启动失败的原因，正常运行时为空串。 */
  error: string;
}

/** 渠道额度汇总，单位与各渠道自身口径一致。 */
export interface ProviderQuotaSummary {
  /** 剩余额度；unknown 为 true 时该值无意义。 */
  remaining: number;
  /** 总额度；unknown 为 true 时该值无意义。 */
  total: number;
  /** 额度单位，如 credit、usd、request。 */
  unit: string;
  /** 渠道未提供额度信息。 */
  unknown: boolean;
}

/** 渠道中心的一张渠道卡片。 */
export interface ProviderCard {
  supportsCheckin: boolean;
  /** 该渠道支持领取一次性新手/登录奖励。 */
  supports_onboarding: boolean;
  /** 该渠道支持「锁定永久积分」保护。 */
  supports_permanent_lock: boolean;
  /** 该渠道当前是否已开启永久积分锁。 */
  permanent_locked: boolean;
  enabledModelCount: number;
  totalModelCount: number;
  provider: ProviderId | (string & {});
  displayName: string;
  enabled: boolean;
  orderIndex: number;
  /** 该渠道的全部账号数。 */
  accountCount: number;
  /** 状态为 ok 且启用的账号数。 */
  healthyCount: number;
  /** 启用的账号数。 */
  enabledCount: number;
  quota: ProviderQuotaSummary;
  /** 最近一次成功续期时间，Unix 毫秒；0 表示从未续期。 */
  lastRefreshAt: number;
  /** 最近一次失败摘要，正常时为空串。 */
  lastError: string;
}

/** 账号的非敏感元数据；凭据正文永不下发。 */
export interface AccountInfo {
  id: string;
  provider: ProviderId | (string & {});
  nickname: string;
  enabled: boolean;
  status: AccountStatus | (string & {});
  /** 该账号支持静默续期。 */
  refreshable: boolean;
  lastError: string;
  /** Unix 毫秒。 */
  createdAt: number;
  /** 凭据到期时间，Unix 毫秒；0 表示永久或未知。 */
  expiresAt: number;
  /** 最近一次成功续期时间，Unix 毫秒；0 表示从未续期。 */
  lastRefreshAt: number;
  /** 该账号在渠道内的优先级顺序。 */
  order_index: number;
  /** 脱敏后的出口代理 URL，空串表示未配置。 */
  proxy_url: string;
  /** 限流快照，形状由渠道决定（扁平对象或 { modelRateLimits }）；空为 null。 */
  rateLimits: JsonValue | null;
  /** 额度快照；空为 null。 */
  quota: JsonValue | null;
  /** 渠道自定义元信息；空为 null。 */
  meta: JsonValue | null;
}

/** 一组请求的 Token 用量。 */
export interface LedgerUsageSummary {
  requests: number;
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
}

/** 按日用量序列的一个点，day 格式 YYYY-MM-DD。 */
export interface LedgerDailyPoint extends LedgerUsageSummary {
  day: string;
}

/** 按渠道汇总的一行。 */
export interface LedgerProviderRow extends LedgerUsageSummary {
  provider: string;
}

/** 按模型汇总的一行。 */
export interface LedgerModelRow extends LedgerUsageSummary {
  provider: string;
  model: string;
}

/** 按任务身份汇总的一行；provider 与 model 仅在该任务只用了一个渠道一个模型时非空。 */
export interface LedgerTaskRow extends LedgerUsageSummary {
  taskId: string;
  title: string;
  provider: string;
  model: string;
  firstTs: number;
  lastTs: number;
}

/** 渠道中心总览：网关状态、渠道卡片、账号详情与今日用量。 */
export interface ProvidersOverviewResult {
  gateway: GatewayStatus;
  /** 临期积分判定窗口（天）。 */
  expiringWindowDays?: number;
  /** 按设置顺序列出 6 家渠道的卡片。 */
  providers: ProviderCard[];
  /** 全部账号详情，按渠道与创建时间排序。 */
  accounts: AccountInfo[];
  /** 今日总用量。 */
  todayUsage: LedgerUsageSummary;
}

export interface ProviderSetEnabledParams {
  provider: ProviderId | (string & {});
  enabled: boolean;
}

export interface AccountSetEnabledParams {
  accountId: string;
  enabled: boolean;
}

export interface AccountDeleteParams {
  accountId: string;
}

export interface AccountRefreshParams {
  accountId: string;
}

export interface AccountProbeParams {
  accountId: string;
}

/** 单账号动作（续期、探测）的结果摘要。 */
export interface AccountActionResult {
  accountId: string;
  /** 取 refresh、probe、switch 或 login。 */
  action: RefreshAction | (string & {});
  /** 取 ok、failed 或 skipped。 */
  status: RefreshStatus | (string & {});
  /** 可直接展示的结论摘要。 */
  message: string;
  /** 动作后的凭据到期时间，Unix 毫秒；0 表示未知。 */
  expiresAt: number;
}

export interface AccountLoginStartParams {
  provider: ProviderId | (string & {});
  /** 为空表示新增账号，非空表示重新登录到既有账号。 */
  accountId: string;
}

/** 登录流程启动后的句柄，步骤进度经 provider.login 事件推送。 */
export interface AccountLoginTicket {
  loginId: string;
  provider: ProviderId | (string & {});
  status: LoginStatus | (string & {});
}

export interface AccountLoginCancelParams {
  loginId: string;
}

/** provider.login 的负载：步骤化登录进度。 */
export interface LoginStepEvent {
  loginId: string;
  provider: ProviderId | (string & {});
  /** 步骤序号，从 1 开始。 */
  step: number;
  message: string;
  /** 需要用户在浏览器中打开的验证地址，无则空串。 */
  verifyUrl: string;
  /** 需要用户填写的设备码，无则空串。 */
  userCode: string;
  /** 二维码载荷，无则空串。 */
  qrData: string;
  /** 该步骤之后登录已结束。 */
  done: boolean;
  /** 失败原因，成功时为空串。 */
  error: string;
  /** 面向用户的中文提示，可直接展示。 */
  friendlyHint: string;
}

export interface ProvidersRefreshAllParams {
  /** 为空表示全部启用渠道。 */
  provider: string;
}

/** 批量续期的结果摘要。 */
export interface ProvidersRefreshAllResult {
  /** 参与本轮的账号数。 */
  total: number;
  succeeded: number;
  failed: number;
  skipped: number;
}

/** providers.aggregate.get 的参数；force 为 true 时绕过渠道目录的 60 秒 TTL 缓存。 */
export interface AggregateGetParams {
  force?: boolean;
}

/** 聚合路由配置的读取与写入结果；四张表为 JSON 原样透传，尚无配置行时为空对象。 */
export interface AggregateResult {
  orderMode: AggregateOrderMode | (string & {});
  /** 手工合并映射：provider → realId → 目标虚拟模型 key。 */
  merges: JsonValue | null;
  /** 显式允许参与轮换的候选：虚拟模型 → provider → realId → true。 */
  allowed: JsonValue | null;
  /** 拒绝参与轮换的候选，形状与 allowed 相同。 */
  rejections: JsonValue | null;
  /** 手工排序表：虚拟模型 → 有序候选键数组。 */
  order: JsonValue | null;
  /** Unix 毫秒。 */
  updatedAt: number;
  /** 聚合目录摘要：含每个逻辑模型的 blocker 与候选三态 state；目录读取失败时为空数组。 */
  models: AggregateCatalogItem[];
}

/** 聚合目录里的一个逻辑模型摘要。 */
export interface AggregateCatalogItem {
  id: string;
  name: string;
  /** 取 none、all_rejected、all_default_rejected 或 mixed。 */
  blocker: ModelBlocker | (string & {});
  candidates: AggregateCatalogCandidate[];
}

/** 逻辑模型下的单条候选摘要。 */
export interface AggregateCatalogCandidate {
  provider: string;
  realId: string;
  realName: string;
  /** 从展示名解析出的计费倍率；priceKnown 为 false 时该值无意义。 */
  price: number;
  /** 展示名里带倍率标注。 */
  priceKnown: boolean;
  /** 该候选此刻免费。 */
  free: boolean;
  /** 取 allowed、rejected 或 default_rejected。 */
  state: CandidateState | (string & {});
  /** 该渠道是否已接入临期折算。 */
  expiryWired: boolean;
  /** 该候选所属渠道当前是否有可用账号。 */
  available: boolean;
  /** 候选归属来源，取 id、name、patch 或 user。 */
  via: string;
  /** 是否靠显式映射补丁归一（前端据此渲染「补丁」角标提醒人工核查）。 */
  viaPatch: boolean;
  /** 是否属于兜底渠道（恒排在所有非兜底候选之后）。 */
  fallback: boolean;
}

/** 拒绝表与白名单的读写结果，供前端精确校正本地两张表。 */
export interface AggregateRejectionsResult {
  rejections: JsonValue | null;
  allowed: JsonValue | null;
}

/** 四张表（合并/拒绝/白名单/顺序）的读写结果。 */
export interface AggregateTablesResult {
  merges: JsonValue | null;
  rejections: JsonValue | null;
  allowed: JsonValue | null;
  order: JsonValue | null;
}

/** 一键「拒绝非临期」的结果。 */
export interface AggregateRejectNonExpiringResult {
  cleared: number;
  allowed: JsonValue | null;
}

/** providers.aggregate.clear_rejected 的参数；省略的维度不参与筛选。 */
export interface AggregateClearRejectedParams {
  canonicalId?: string;
  provider?: string;
}

/** providers.aggregate.active_provider 的参数。 */
export interface AggregateActiveProviderParams {
  canonicalId?: string;
}

/** 最近一次成功转发落到的渠道；无历史时为空串。 */
export interface AggregateActiveProviderResult {
  provider: string;
}

/** providers.aggregate.set_merge 的参数；target 为空表示恢复自动归并。 */
export interface AggregateSetMergeParams {
  provider: string;
  realId: string;
  target: string;
  fromCanonicalId: string;
}

/** providers.aggregate.clear_merges 的参数；省略 provider 表示清空全部渠道。 */
export interface AggregateClearMergesParams {
  provider?: string;
}

/** providers.aggregate.probe_expiry 的参数；model 是逻辑模型键，可带 aggregate/ 前缀。 */
export interface AggregateProbeExpiryParams {
  model: string;
}

/** 单条候选的实时临期探测结果。 */
export interface AggregateExpiryCandidate {
  provider: string;
  realId: string;
  price: number;
  priceKnown: boolean;
  free: boolean;
  state: CandidateState | (string & {});
  /** 实际到期时刻：-1 不可用、Number.MAX_SAFE_INTEGER 长期无到期、0 未知、其余为 Unix 毫秒。 */
  expiryAt: number;
  /** 取 unusable、expiring、never 或 unknown。 */
  status: ExpiryStatus | (string & {});
  /** 探测失败的友好提示，成功时为空串。 */
  error?: string;
}

/** 按逻辑模型汇总的实时临期探测结果。 */
export interface AggregateProbeExpiryResult {
  model: string;
  candidates: AggregateExpiryCandidate[];
}

/** 渠道中心全局开关的读写结果。 */
export interface ProvidersSettingsResult {
  /** 会话亲和均衡总开关，默认开启。 */
  sessionBalance: boolean;
  /** 每日自动签到总开关，默认开启。 */
  autoCheckin: boolean;
  /** 原生搜索开关，默认关闭。 */
  nativeSearch: boolean;
  /** 按渠道排除自动签到的渠道标识列表。 */
  autoCheckinExcluded: string[];
}

/** providers.settings.set 的参数；省略的字段保持不变。 */
export interface ProvidersSettingsSetParams {
  sessionBalance?: boolean;
  autoCheckin?: boolean;
  nativeSearch?: boolean;
  /** 传数组即整体覆盖排除列表；省略表示不改。 */
  autoCheckinExcluded?: string[];
}

/** providers.gateway.status 与 providers.gateway.update 的结果。 */
export interface ProvidersGatewayStatusResult {
  status: GatewayStatus;
}

/** providers.gateway.update 的参数；省略的字段保持不变。 */
export interface ProvidersGatewayUpdateParams {
  enabled?: boolean;
  allowLan?: boolean;
}

/** 网关暴露的一个模型条目，按供应商分组时附带能力标记。 */
export interface GatewayModelEntry {
  id: string;
  provider: string;
  model: string;
  name: string;
  supports_vision: boolean;
  supports_tools: boolean;
  context_window: number;
}

/** 一组供应商下的模型清单。 */
export interface GatewayProviderModels {
  provider: string;
  displayName: string;
  models: GatewayModelEntry[];
  error?: string;
}

/** providers.gateway.models 的结果。 */
export interface ProvidersGatewayModelsResult {
  providers: GatewayProviderModels[];
}

/** 一个真实思考档位及其规范名写法。 */
export interface GatewayReasoningEffort {
  id: string;
  name: string;
  canonical?: string;
}

/** 某个规范档位打到模型上的结局。 */
export interface GatewayReasoningEffortResolution {
  requested: string;
  outcome: string;
  applied?: string;
}

/** 一个模型的思考档位映射对照。 */
export interface GatewayModelReasoningEfforts {
  id: string;
  efforts: GatewayReasoningEffort[];
  default?: string;
  openai_efforts: string[];
  resolutions: GatewayReasoningEffortResolution[];
}

/** providers.gateway.efforts 的结果。 */
export interface ProvidersGatewayEffortsResult {
  object: string;
  canonical: string[];
  data: GatewayModelReasoningEfforts[];
}

/** providers.permanent_lock.set 的参数。 */
export interface ProviderPermanentLockParams {
  provider: string;
  locked: boolean;
}

/** 永久积分锁开关的最新状态。 */
export interface ProviderPermanentLockResult {
  provider: string;
  locked: boolean;
  /** 临期窗口天数；服务端未下发时为 0。 */
  window_days?: number;
}

/** providers.provider_order.set 的参数。 */
export interface ProviderOrderSetParams {
  providers: string[];
}

/** providers.onboarding.claim 的参数。 */
export interface ProvidersOnboardingClaimParams {
  provider: string;
  accountId: string;
}

/** 一次性新手/登录奖励的领取结果。 */
export interface ProvidersOnboardingClaimResult {
  provider: string;
  accountId: string;
  claimed: boolean;
  alreadyClaimed: boolean;
  amount: number;
  unit: string;
  message: string;
  error?: string;
}

/** providers.account.reorder 的参数。 */
export interface AccountReorderParams {
  provider: string;
  accountIds: string[];
}

/** providers.account.set_proxy 的参数。 */
export interface AccountSetProxyParams {
  accountId: string;
  /** 出口代理 URL；空串表示清空。 */
  proxyUrl: string;
}

/** providers.account.test 的参数。 */
export interface AccountTestParams {
  accountId: string;
  /** 显式指定测试模型；留空时由服务端挑选。 */
  modelId?: string;
}

/** 用最小对话请求实测推理连通性的结果。 */
export interface AccountTestResult {
  ok: boolean;
  latency_ms: number;
  reply: string;
  error: string;
}

/** providers.account.retest 的参数；accountId 与 provider 二选一。 */
export interface AccountRetestParams {
  accountId?: string;
  provider?: string;
}

/** 单个限流账号的重测结果。 */
export interface AccountRetestItem {
  accountId: string;
  modelId: string;
  ok: boolean;
  cleared: boolean;
  latency_ms: number;
  error?: string;
}

/** 重测结果汇总。 */
export interface AccountRetestResult {
  items: AccountRetestItem[];
  clearedCount: number;
}

/** providers.account.reset 的参数；accountId 与 provider 二选一。 */
export interface AccountResetParams {
  accountId?: string;
  provider?: string;
}

/** 限流冷却清除结果。 */
export interface AccountResetResult {
  clearedCount: number;
}

/**
 * providers.aggregate.update 的参数；省略的字段保持不变，
 * 因此只把本次确实要改的键传给服务端，切勿显式传 null 覆盖未改的表。
 */
export interface AggregateUpdateParams {
  orderMode?: AggregateOrderMode;
  merges?: JsonValue;
  allowed?: JsonValue;
  rejections?: JsonValue;
  order?: JsonValue;
}

export interface LedgerSummaryParams {
  /** 取 today、7d、30d 或 all；为空按 today 处理。 */
  range: LedgerRange | '';
}

/** 按范围汇总的用量看板数据。 */
export interface LedgerSummaryResult {
  /** 实际生效的范围取值。 */
  range: LedgerRange | (string & {});
  /** 生效的日期区间，格式 YYYY-MM-DD。 */
  from: string;
  to: string;
  /** 区间总用量。 */
  total: LedgerUsageSummary;
  /** 按日序列，无数据的日期补零，供趋势图直接使用。 */
  daily: LedgerDailyPoint[];
  /** 按渠道汇总，用量倒序。 */
  byProvider: LedgerProviderRow[];
  /** 按模型汇总，用量倒序。 */
  byModel: LedgerModelRow[];
  /** 按任务汇总，最近使用倒序。 */
  byTask: LedgerTaskRow[];
}

export interface RefreshLogsListParams {
  /** provider 与 status 为空表示不筛选。 */
  provider: string;
  status: string;
  accountId: string;
  /** 只返回早于它的记录，用于翻页；0 表示不限。 */
  beforeTs: number;
  /** 返回条数上限，非正数时由服务端取默认上限。 */
  limit: number;
}

/** 续期与活动日志的一页结果。 */
export interface RefreshLogsListResult {
  items: RefreshLogItem[];
}

/** 一条续期或活动日志。 */
export interface RefreshLogItem {
  id: number;
  /** Unix 毫秒。 */
  ts: number;
  provider: string;
  accountId: string;
  action: RefreshAction | (string & {});
  status: RefreshStatus | (string & {});
  summary: string;
  detail: string;
}

/** provider.refresh_log 的负载，携带刚落库的一条活动日志。 */
export interface RefreshLogEvent {
  item: RefreshLogItem;
}

/** 一个迁移来源的只读预览。 */
export interface MigrateSourcePreview {
  /** 来源标识，如 state、credentials、token-ledger、auto-checkin、contacts。 */
  name: string;
  /** 来源文件绝对路径。 */
  path: string;
  /** 来源文件是否存在。 */
  exists: boolean;
  /** 预计导入的条目数。 */
  items: number;
  /** 对不可导入内容的说明，正常时为空串。 */
  note: string;
}

/** migrate.preview 的只读结果，不产生任何写入。 */
export interface MigratePreviewResult {
  sources: MigrateSourcePreview[];
  /** 预计导入的渠道启停条目数。 */
  providers: number;
  /** 预计导入的账号数。 */
  accounts: number;
  /** 预计导入的账本日期数。 */
  ledgerDays: number;
  /** 预计导入的自动化任务草稿数。 */
  automations: number;
  /** 预计导入的通讯录条目数。 */
  contacts: number;
}

export interface MigrateRunParams {
  /** 为 true 时只计算将要导入的条目数，不写库。 */
  dryRun: boolean;
}

/** 迁移执行结果的摘要。 */
export interface MigrateRunResult {
  /** 取 done 或 partial。 */
  status: string;
  /** 各区段实际完成的条目数。 */
  providers: number;
  accounts: number;
  ledgerDays: number;
  automations: number;
  contacts: number;
  /** 逐条收集的跳过或降级原因。 */
  warnings: string[];
}

/** ledger.updated 的负载，携带受影响日期的今日用量。 */
export interface LedgerUpdatedEvent {
  day: string;
  usage: LedgerUsageSummary;
}

/** providers.changed 的负载，携带变动后的渠道卡片供界面直接重绘。 */
export interface ProvidersChangedEvent {
  providers: ProviderCard[];
}

/* ==================== UTC+8 90 天日账本（internal/api/api.go） ==================== */

/** 性能分布的均值与分位数；无样本的字段为 null，界面显示「—」而不是 0。 */
export interface LedgerPerfStats {
  avg_ttft_ms: number | null;
  p50_ttft_ms: number | null;
  p90_ttft_ms: number | null;
  avg_tps: number | null;
  p50_tps: number | null;
  p90_tps: number | null;
}

/** 按日账本查询的参数；day 格式 YYYY-MM-DD，按 UTC+8 日界。 */
export interface LedgerDailyParams {
  day: string;
}

/** 热力图里的一天：每日总请求、总 Token 与性能分布。 */
export interface LedgerDailyHeatmapDay {
  day: string;
  requests: number;
  errors: number;
  usage: LedgerUsageSummary;
  reasoning_tokens: number;
  perf: LedgerPerfStats;
}

/** 最近 90 天每日汇总；from 与 to 是实际生效的日期区间。 */
export interface LedgerDailyHeatmapResult {
  from: string;
  to: string;
  days: LedgerDailyHeatmapDay[];
  total: LedgerDailyHeatmapDay;
}

/** 「来源 → 供应商 → 账号 → 模型」层级树的一个节点；children 为空表示该层已是叶子。 */
export interface LedgerDailyTreeNode {
  key: string;
  label: string;
  requests: number;
  errors: number;
  usage: LedgerUsageSummary;
  reasoning_tokens: number;
  perf: LedgerPerfStats;
  children?: LedgerDailyTreeNode[];
}

/** 某一天的层级聚合树与性能分布。 */
export interface LedgerDailyDetailResult {
  day: string;
  sources: LedgerDailyTreeNode[];
  totals: LedgerDailyTreeNode;
  has_data: boolean;
}

/** 按日删除的结果。 */
export interface LedgerDailyDeleteResult {
  day: string;
  deleted: number;
}

/** 90 天每日汇总的 CSV 导出结果；csv 带 UTF-8 BOM。 */
export interface LedgerDailyExportResult {
  filename: string;
  csv: string;
}

/* ==================== 口令加密备份与恢复（internal/api/api.go） ==================== */

/** providers.backup.export 的参数。 */
export interface BackupExportParams {
  /** 为空表示导出全部账号。 */
  accountIds: string[];
  /** 非空时用 PBKDF2-HMAC-SHA256 + AES-256-GCM 加密导出。 */
  passphrase: string;
}

/** 备份导出结果；content 是可直接落盘的 JSON 文本。 */
export interface BackupExportResult {
  filename: string;
  content: string;
  encrypted: boolean;
  accounts: number;
  warnings: string[];
}

/** providers.backup.import 的参数。 */
export interface BackupImportParams {
  /** 备份文件的 JSON 文本。 */
  content: string;
  /** 加密备份包的口令；明文包可留空。 */
  passphrase: string;
  /** 取 merge（按供应商+账号去重合并）或 replace（覆盖），为空按 replace。 */
  mode: BackupMode | '';
}

/** 备份导入结果的计数。 */
export interface BackupImportResult {
  mode: BackupMode | (string & {});
  /** 新增账号数。 */
  imported: number;
  /** 被覆盖更新数。 */
  updated: number;
  /** 合并时跳过的账号数。 */
  skipped: number;
  credentials: number;
  /** 导入账号中凭据已过期的条数。 */
  expired: number;
  /** 导入后没有凭据的账号数。 */
  missingCredentials: number;
  warnings: string[];
}

/** 强类型方法映射，便于按方法名推导参数与返回类型。 */
export interface RpcMethodMap {
  'session.models': { params: Empty; result: SessionModelsResult };
  'session.set_model': { params: SessionSetModelParams; result: Empty };
  'endpoints.list': { params: Empty; result: EndpointsListResult };
  'endpoints.save': { params: EndpointsSaveParams; result: OfficialEndpointInfo };
  'endpoints.delete': { params: EndpointsDeleteParams; result: Empty };
  'endpoints.test': { params: EndpointsTestParams; result: EndpointsTestResult };
  'endpoints.models': { params: EndpointsModelsParams; result: EndpointsModelsResult };
  'endpoints.balance': { params: EndpointsBalanceParams; result: EndpointsBalanceResult };
  'config.migrate_local': { params: Empty; result: TiersListResult };
  'providers.models.list': { params: ProviderModelsListParams; result: ProviderModelsListResult };
  'providers.models.set_disabled': { params: ProviderModelSetDisabledParams; result: Empty };
  'providers.models.set_disabled_batch': { params: ProviderModelsSetDisabledBatchParams; result: Empty };
  'providers.models.clear_dead': { params: ProviderModelParams; result: Empty };
  'providers.balances': { params: ProvidersBalancesParams; result: ProvidersBalancesResult };
  'providers.checkin': { params: ProvidersCheckinParams; result: ProvidersCheckinResult };
  'providers.checkin_all': { params: Empty; result: ProvidersCheckinResult };
  'providers.permanent_lock.set': { params: ProviderPermanentLockParams; result: ProviderPermanentLockResult };
  'providers.provider_order.set': { params: ProviderOrderSetParams; result: Empty };
  'providers.onboarding.claim': { params: ProvidersOnboardingClaimParams; result: ProvidersOnboardingClaimResult };
  'providers.gateway.status': { params: Empty; result: ProvidersGatewayStatusResult };
  'providers.gateway.update': { params: ProvidersGatewayUpdateParams; result: ProvidersGatewayStatusResult };
  'providers.gateway.models': { params: Empty; result: ProvidersGatewayModelsResult };
  'providers.gateway.efforts': { params: Empty; result: ProvidersGatewayEffortsResult };
  'providers.tasks.list': { params: TasksListParams; result: TasksListResult };
  'providers.tasks.detail': { params: TasksDetailParams; result: TasksDetailResult };
  'providers.tasks.mark': { params: TasksMarkParams; result: Empty };
  'providers.comm.list': { params: CommListParams; result: CommListResult };
  'providers.comm.export': { params: CommListParams; result: CommExportResult };
  'system.hello': { params: HelloParams; result: HelloResult };
  'system.ping': { params: Empty; result: Empty };
  'system.status': { params: Empty; result: StatusResult };
  'system.shutdown': { params: Empty; result: Empty };

  'events.subscribe': { params: SubscribeParams; result: Empty };

  'workspace.list': { params: Empty; result: WorkspaceListResult };
  'workspace.open': { params: WorkspaceOpenParams; result: WorkspaceItem };
  'workspace.favorite': { params: WorkspaceFavoriteParams; result: Empty };
  'workspace.remove': { params: WorkspaceRemoveParams; result: Empty };

  'config.get': { params: Empty; result: ConfigResult };
  'config.setApproval': { params: { approvalPolicy: ApprovalPolicy }; result: Empty };
  'config.setSkin': { params: SetSkinParams; result: Empty };

  'layout.get': { params: LayoutGetParams; result: LayoutGetResult };
  'layout.save': { params: LayoutSaveParams; result: Empty };

  'status.snapshot': { params: Empty; result: StatusSnapshotResult };

  'session.list': { params: SessionListParams; result: SessionListResult };
  'session.create': { params: SessionCreateParams; result: SessionMeta };
  'session.get': { params: SessionGetParams; result: SessionGetResult };
  'session.send': { params: SessionSendParams; result: Empty };
  'task.message': { params: TaskMessageParams; result: TaskMessageResult };
  'session.suggestions': {
    params: { id: string; trigger: '/' | '@'; query: string };
    result: { name: string; description?: string }[];
  };
  'session.cancel': { params: SessionCancelParams; result: Empty };
  'session.fork': { params: SessionForkParams; result: SessionMeta };
  'session.delete': { params: SessionDeleteParams; result: Empty };
  'session.approve': { params: SessionApproveParams; result: Empty };
  'session.answer': { params: SessionAnswerParams; result: Empty };
  'session.setTier': { params: SessionSetTierParams; result: Empty };
  'session.attachment.get': {
    params: SessionAttachmentGetParams;
    result: SessionAttachmentGetResult;
  };

  'tiers.list': { params: Empty; result: TiersListResult };

  'dispatch.submit': { params: DispatchSubmitParams; result: DispatchRecord };
  'dispatch.cancel': { params: DispatchCancelParams; result: DispatchRecord };
  'dispatch.list': { params: DispatchListParams; result: DispatchListResult };
  'dispatch.get': { params: DispatchGetParams; result: DispatchRecord };

  'slices.list': { params: SlicesListParams; result: SlicesListResult };

  'logwatch.open': { params: LogwatchOpenParams; result: LogStreamMeta };
  'logwatch.close': { params: LogwatchCloseParams; result: Empty };
  'logwatch.list': { params: LogwatchListParams; result: LogwatchListResult };
  'logwatch.tail': { params: LogwatchTailParams; result: LogwatchTailResult };

  'task.submit': { params: TaskSubmitParams; result: TaskRecord };
  'selection.policy.list': { params: Empty; result: SelectionPolicyListResult };
  'selection.policy.get': { params: SelectionPolicyGetParams; result: SelectionPolicyVersionItem };
  'selection.policy.save': { params: SelectionPolicySaveParams; result: SelectionPolicyVersionItem };
  'selection.archive.list': { params: SelectionArchiveListParams; result: SelectionArchiveListResult };
  'selection.archive.get': { params: SelectionArchiveGetParams; result: SelectionArchiveDetail };
  'selection.decision.get': { params: SelectionDecisionGetParams; result: SelectionDecisionDetail };
  'selection.ranks': { params: SelectionRanksParams; result: SelectionRanksResult };
  'selection.replay': { params: SelectionReplayRPCParams; result: SelectionReplayRPCResult };
  'task.review.submit': { params: SelectionReviewSubmitParams; result: TaskReviewRecord };
  'task.reselect': { params: TaskReselectParams; result: TaskReselectResult };
  'task.submit_manual': { params: TaskSubmitManualParams; result: TaskRecord };
  'task.get': { params: TaskGetParams; result: TaskRecord };
  'task.cancel': { params: TaskCancelParams; result: TaskRecord };
  'task.logs.open': { params: TaskLogsOpenParams; result: LogStreamMeta };
  'task.logs.tail': { params: TaskLogsTailParams; result: LogwatchTailResult };
  'task.logs.close': { params: TaskLogsCloseParams; result: Empty };

  'providers.overview': { params: Empty; result: ProvidersOverviewResult };
  'providers.set_enabled': { params: ProviderSetEnabledParams; result: Empty };
  'providers.account.set_enabled': { params: AccountSetEnabledParams; result: Empty };
  'providers.account.delete': { params: AccountDeleteParams; result: Empty };
  'providers.account.refresh': { params: AccountRefreshParams; result: AccountActionResult };
  'providers.account.probe': { params: AccountProbeParams; result: AccountActionResult };
  'providers.account.reorder': { params: AccountReorderParams; result: Empty };
  'providers.account.set_proxy': { params: AccountSetProxyParams; result: Empty };
  'providers.account.test': { params: AccountTestParams; result: AccountTestResult };
  'providers.account.retest': { params: AccountRetestParams; result: AccountRetestResult };
  'providers.account.reset': { params: AccountResetParams; result: AccountResetResult };
  'providers.account.login.start': { params: AccountLoginStartParams; result: AccountLoginTicket };
  'providers.account.login.cancel': { params: AccountLoginCancelParams; result: Empty };
  'providers.refresh_all': { params: ProvidersRefreshAllParams; result: ProvidersRefreshAllResult };
  'providers.aggregate.get': { params: AggregateGetParams; result: AggregateResult };
  'providers.aggregate.update': { params: AggregateUpdateParams; result: AggregateResult };
  'providers.aggregate.probe_expiry': { params: AggregateProbeExpiryParams; result: AggregateProbeExpiryResult };
  'providers.aggregate.reject_non_expiring': { params: Empty; result: AggregateRejectNonExpiringResult };
  'providers.aggregate.clear_rejected': { params: AggregateClearRejectedParams; result: AggregateRejectionsResult };
  'providers.aggregate.active_provider': { params: AggregateActiveProviderParams; result: AggregateActiveProviderResult };
  'providers.aggregate.set_merge': { params: AggregateSetMergeParams; result: AggregateTablesResult };
  'providers.aggregate.clear_merges': { params: AggregateClearMergesParams; result: AggregateTablesResult };
  'providers.settings.get': { params: Empty; result: ProvidersSettingsResult };
  'providers.settings.set': { params: ProvidersSettingsSetParams; result: ProvidersSettingsResult };
  'providers.ledger.summary': { params: LedgerSummaryParams; result: LedgerSummaryResult };
  'providers.ledger.daily_heatmap': { params: Empty; result: LedgerDailyHeatmapResult };
  'providers.ledger.daily_detail': { params: LedgerDailyParams; result: LedgerDailyDetailResult };
  'providers.ledger.delete_day': { params: LedgerDailyParams; result: LedgerDailyDeleteResult };
  'providers.ledger.export_daily_csv': { params: Empty; result: LedgerDailyExportResult };
  'providers.backup.export': { params: BackupExportParams; result: BackupExportResult };
  'providers.backup.import': { params: BackupImportParams; result: BackupImportResult };
  'providers.logs.list': { params: RefreshLogsListParams; result: RefreshLogsListResult };
  'migrate.preview': { params: Empty; result: MigratePreviewResult };
  'migrate.run': { params: MigrateRunParams; result: MigrateRunResult };

  'terminal.list': { params: TerminalListParams; result: TerminalListResult };
  'terminal.history': {
    params: { workspacePath: string; source: string; before?: HistoryCursor; since?: number };
    result: { items: HistoryItem[]; warnings: string[]; next?: HistoryCursor; sources?: HistorySource[] };
  };
  'terminal.create': { params: TerminalCreateParams; result: TerminalMeta };
  'terminal.write': { params: TerminalWriteParams; result: Empty };
  'terminal.resize': { params: TerminalResizeParams; result: Empty };
  'terminal.close': { params: TerminalCloseParams; result: Empty };
  'terminal.restart': { params: TerminalRestartParams; result: TerminalMeta };
  'terminal.presets': { params: Empty; result: TerminalPresetsResult };
  'terminal.preset.save': { params: TerminalPreset; result: Empty };
  'terminal.preset.suggest': { params: { instruction: string; draft: TerminalPreset }; result: TerminalPreset };
  'terminal.snapshot': { params: TerminalSnapshotParams; result: TerminalSnapshotResult };

  'main_agent.options': { params: Empty; result: MainAgentOptionsResult };
  'executors.list': { params: Empty; result: ExecutorsListResult };
  'executors.tier.set_readiness': { params: ExecutorsTierSetReadinessParams; result: ExecutorTierItem };
  'executors.tier.save': { params: ExecutorsTierSaveParams; result: ExecutorTierItem };
  'executors.tier.cost_clear': { params: ExecutorsTierCostClearParams; result: ExecutorTierItem };
  'executors.tier.delete': { params: ExecutorsTierDeleteParams; result: Empty };
  'executors.session.get': { params: ExecutorsSessionGetParams; result: ExecutorsSessionGetResult };
  'executors.session.send': { params: ExecutorsSessionSendParams; result: ExecutorsSessionSendResult };
  'executors.session.cancel': { params: ExecutorsSessionCancelParams; result: Empty };
  'executors.session.reset': { params: ExecutorsSessionResetParams; result: ExecutorsSessionGetResult };
}

/* ==================== M4 内置终端与主Agent 选择（internal/api/api.go） ==================== */

/** 终端实例的运行状态。 */
export const TERMINAL_STATUS_RUNNING = 'running' as const;
export const TERMINAL_STATUS_EXITED = 'exited' as const;
export const TERMINAL_STATUS_FAILED = 'failed' as const;
export const TERMINAL_STATUS_CLOSED = 'closed' as const;

export type TerminalStatus =
  | typeof TERMINAL_STATUS_RUNNING
  | typeof TERMINAL_STATUS_EXITED
  | typeof TERMINAL_STATUS_FAILED
  | typeof TERMINAL_STATUS_CLOSED;

/** 一个终端实例的元数据，对应一个 ConPTY 会话。 */
export interface TerminalMeta {
  /** 终端实例标识，由服务进程分配。 */
  termId: string;
  /** 归一化后的工作目录路径，同时是该终端子进程的工作目录。 */
  workspacePath: string;
  title: string;
  /** 启动所用的预设标识，自定义命令启动时为空。 */
  presetId: string;
  /** 实际启动的命令行。 */
  command: string;
  args: string[];
  cols: number;
  rows: number;
  status: TerminalStatus | (string & {});
  /** 子进程退出码，仍在运行时为 -1。 */
  exitCode: number;
  /** 已输出的最大序号，客户端据此续读历史缓冲。 */
  seq: number;
  /** Unix 毫秒。 */
  startedAt: number;
}

export interface ToolConversation {
  presetId: string;
  id: string;
  title: string;
  /** 工具索引中的最后更新时间，Unix 毫秒。 */
  updatedAt: number;
}

export type HistoryItem = ToolConversation & { status?: SessionStatus };
export type HistorySource = Pick<TerminalPreset, 'id' | 'name' | 'icon'>;

export type HistoryCursor = Pick<HistoryItem, 'updatedAt' | 'presetId' | 'id'>;

export interface TerminalListParams {
  /** 为空时返回全部工作目录下的终端。 */
  workspacePath: string;
}

export interface TerminalListResult {
  items: TerminalMeta[];
}

/** presetId 与 command 二选一：给出 presetId 时取预设命令行，否则用 command 与 args。 */
export interface TerminalCreateParams {
  resumeId?: string;
  workspacePath: string;
  presetId: string;
  title: string;
  command: string;
  args: string[];
  /**
   * Shell 终端启动后自动写入其标准输入并回车执行的命令；
   * 优先于 tool 类预设自身生成的命令行，留空时按预设推导。
   */
  initialCommand?: string;
  cols: number;
  rows: number;
}

export interface TerminalWriteParams {
  termId: string;
  queueWaitMs?: number;
  pending?: number;
  /** 原样写入终端输入端的字节内容，含转义序列。 */
  data: string;
}

export interface TerminalResizeParams {
  termId: string;
  cols: number;
  rows: number;
}

export interface TerminalCloseParams {
  termId: string;
}

export interface TerminalRestartParams {
  termId: string;
}

/** 终端预设的类别：终端载体（Shell）或在载体内运行的 CLI 工具。 */
export const TERMINAL_PRESET_KIND_SHELL = 'shell' as const;
export const TERMINAL_PRESET_KIND_TOOL = 'tool' as const;

export type TerminalPresetKind =
  | typeof TERMINAL_PRESET_KIND_SHELL
  | typeof TERMINAL_PRESET_KIND_TOOL;

/** 终端快捷启动项，来自 config.yaml 的 terminal.presets。 */
export interface TerminalPreset {
  history?: string;
  visible: boolean;
  icon: string;
  id: string;
  name: string;
  command: string;
  args: string[];
  env: Record<string, string>;
  /** 取 shell（终端载体）或 tool（在载体内运行的 CLI 工具）。 */
  kind: TerminalPresetKind;
}

/** 终端预设与缺省 shell 设置。 */
export interface TerminalPresetsResult {
  presets: TerminalPreset[];
  /** 新建无预设终端时的缺省命令行。 */
  defaultShell: string;
  defaultArgs: string[];
  /** 每个终端保留的历史输出字节数。 */
  scrollbackBytes: number;
}

export interface TerminalSnapshotParams {
  termId: string;
  /** 只返回序号大于它的输出；为 0 时返回缓冲内的全部输出。 */
  afterSeq: number;
}

export interface TerminalSnapshotResult {
  meta: TerminalMeta;
  /** 拼接后的历史输出原文，可能被滚回上限截断。 */
  data: string;
}

/** terminal.output 的负载。 */
export interface TerminalOutputEvent {
  termId: string;
  workspacePath: string;
  /** 本次新增的输出片段。 */
  data: string;
  /** 该片段在终端流内的单调递增序号。 */
  seq: number;
}

/** terminal.status 的负载。 */
export interface TerminalStatusEvent {
  termId: string;
  workspacePath: string;
  status: TerminalStatus | (string & {});
  /** 子进程退出码，仍在运行时为 -1。 */
  exitCode: number;
  /** 异常退出或启动失败的原因，正常时为空串。 */
  error: string;
}

/** terminal.list 的负载，携带变动后的终端列表供界面直接重绘。 */
export interface TerminalListChangedEvent {
  workspacePath: string;
  items: TerminalMeta[];
}

/** 外部宿主工具担任主Agent 时的启动项。 */
export interface ExternalMainAgentPreset {
  id: string;
  name: string;
  /** 取 claude、agy、codex 或自定义标识。 */
  tool: string;
  model: string;
  command: string;
  args: string[];
}

/** main_agent.options 的结果：MyAgent 档位列表、默认注入的技能与工具，以及外部主Agent 预设。 */
export interface MainAgentOptionsResult {
  /** MyAgent 担任主Agent 时可选的档位列表。 */
  tiers: TierInfo[];
  /** 配置中的默认档位简称。 */
  defaultTier: string;
  /** MyAgent 担任主Agent 时的默认注入；defaultTools 为空表示开放全部内置工具（含 dispatch）。 */
  defaultSkills: string[];
  defaultTools: string[];
  /** 外部主Agent 启动候选。 */
  externalPresets: ExternalMainAgentPreset[];
}

export interface SessionModelOption {
  id: string;
  name: string;
  contextWindow: number;
  reasoning: string;
}

export interface ProviderModels {
  provider: string;
  displayName: string;
  healthyAccounts: number;
  models: SessionModelOption[];
}

export interface OfficialEndpointModels {
  endpointId: string;
  name: string;
  protocol: string;
  baseUrl: string;
  models: SessionModelOption[];
}

export interface SessionModelsResult {
  aggregate: SessionModelOption[];
  providers: ProviderModels[];
  official: OfficialEndpointModels[];
  legacy_jethub_warning: boolean;
}

export interface SessionSetModelParams {
  id: string;
  modelSource: string;
  modelId: string;
  reasoning: string;
}

export interface SessionLastRoute {
  source: string;
  displayName: string;
  model: string;
  provider: string;
  providerName: string;
  accountId: string;
  accountName: string;
}

export interface ProviderModelParams {
  provider: string;
  modelId: string;
}

export interface ProviderModelSetDisabledParams {
  provider: string;
  modelId: string;
  disabled: boolean;
}

export interface ProviderModelsSetDisabledBatchParams {
  provider: string;
  modelIds: string[];
  disabled: boolean;
}

export interface ProviderModelsListParams {
  provider: string;
}

export interface ProviderModelStatus {
  id: string;
  name: string;
  context_window: number;
  reasoning: boolean;
  disabled: boolean;
  dead: boolean;
  dead_reason: string;
  dead_at: number;
}

export interface ProviderModelsListItem {
  provider: string;
  models: ProviderModelStatus[];
  error?: string;
}

export interface ProviderModelsListResult {
  providers: ProviderModelsListItem[];
}

export interface ProvidersBalancesParams {
  force: boolean;
}

/** 账号余额分档取值，对应 core.BalanceTier。 */
export const BALANCE_TIER_UNKNOWN = '' as const;
export const BALANCE_TIER_DAILY = 'daily' as const;
export const BALANCE_TIER_EXPIRING = 'expiring' as const;
export const BALANCE_TIER_PERMANENT = 'permanent' as const;
export const BALANCE_TIER_FREE = 'free' as const;
export const BALANCE_TIER_EXHAUSTED = 'exhausted' as const;

export type BalanceTier =
  | typeof BALANCE_TIER_UNKNOWN
  | typeof BALANCE_TIER_DAILY
  | typeof BALANCE_TIER_EXPIRING
  | typeof BALANCE_TIER_PERMANENT
  | typeof BALANCE_TIER_FREE
  | typeof BALANCE_TIER_EXHAUSTED;

/** 资源包的原始明细，对应 core.QuotaPackage；供界面悬停展示与选号动态重算使用。 */
export interface QuotaPackage {
  name: string;
  remaining: number;
  total: number;
  used: number;
  active: boolean;
  /** 到期时刻，Unix 毫秒；0 表示无到期或未知。 */
  expiresAt: number;
}

/** 单个账号的额度快照与余额分档信息，对应 core.QuotaInfo；账号上的 quota 字段按此结构解析。 */
export interface QuotaInfo {
  remaining: number;
  total: number;
  percent: number;
  unit: string;
  unknown: boolean;
  /** 额度重置时刻，Unix 毫秒；0 表示未知。 */
  resetAt: number;
  tier: BalanceTier | (string & {});
  /** 临期窗口内再不用就作废的余额。 */
  expiringBalance: number;
  /** 临期余额的到期时刻，Unix 毫秒；0 表示未知。 */
  expiringAt: number;
  /** 有到期日但仍在临期窗口之外的余额。 */
  longTermBalance: number;
  /** 无到期日的永久余额。 */
  permanentBalance: number;
  /** 每日或周期发放的余额。 */
  dailyBalance: number;
  /** 快照采集时刻，Unix 毫秒。 */
  updatedAt: number;
  packages: QuotaPackage[];
  /** 渠道自定义的附加信息，形状由渠道决定。 */
  extra: JsonValue | null;
}

export interface ProviderBalanceAccount {
  status?: string;
  id: string;
  nickname: string;
  enabled: boolean;
  expiresAt: number;
  refreshable: boolean;
  /** 该账号在渠道内的优先级顺序。 */
  order_index: number;
  /** 脱敏后的出口代理 URL，空串表示未配置。 */
  proxy_url: string;
  rateLimits: Record<string, number>;
  quota: JsonValue | null;
  error?: string;
}

export interface ProviderBalanceRow {
  provider: string;
  name: string;
  enabled: boolean;
  enabledModels: string[];
  accounts: ProviderBalanceAccount[];
  error?: string;
}

export interface OfficialBalanceRow {
  unqueried?: boolean;
  id: string;
  name: string;
  result: EndpointsBalanceResult;
}

export interface ProvidersBalancesResult {
  expiringWindowDays?: number;
  providers: ProviderBalanceRow[];
  official: OfficialBalanceRow[];
}

export interface ProvidersCheckinParams {
  provider: string;
  accountId: string;
}

export interface ProviderCheckinItem {
  provider: string;
  accountId: string;
  claimed: boolean;
  alreadyClaimed: boolean;
  amount: number;
  unit: string;
  message: string;
  error?: string;
}

export interface ProvidersCheckinResult {
  items: ProviderCheckinItem[];
  totals: Record<string, number>;
}

export interface TaskRunInfo {
  list_id?: string;
  slice_id?: string;
  tier?: string;
  task_key?: string;
  routes?: string;
  task_id: string;
  title: string;
  description: string;
  source: string;
  status: string;
  manual_status: string;
  resume_count: number;
  work_ms: number;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  estimated_credits: number;
  /** 逐包余额对账得出的真实消耗。 */
  used_credits: number;
  /** 采样区间内到期作废的额度，不计入真实消耗。 */
  expired_credits: number;
  /** 为假表示没采到余额快照，界面继续展示 estimated_credits 的估算值。 */
  reconciled: boolean;
  started_at: number;
  ended_at: number;
  updated_at: number;
}

export interface TaskProviderTotalRow {
  provider: string;
  estimated_credits: number;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
}

export interface TasksListParams {
  range: string;
  date_from: string;
  date_to: string;
  query: string;
}

export interface TasksListResult {
  range: string;
  from: string;
  to: string;
  tasks: TaskRunInfo[];
  provider_totals: TaskProviderTotalRow[];
}

export interface TasksDetailParams {
  task_id: string;
}

export interface TaskBreakdownRow {
  provider: string;
  model: string;
  account_id: string;
  account_nickname: string;
  requests: number;
  errors: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  duration_ms: number;
  estimated_credits: number;
  updated_at: number;
}

export interface TasksDetailResult {
  task_id: string;
  breakdown: TaskBreakdownRow[];
}

export interface TasksMarkParams {
  task_id: string;
  status: string;
}

export interface CommListParams {
  source: string;
  provider: string;
  query: string;
  limit: number;
}

export interface CommEntryInfo {
  id: number;
  ts: number;
  source: string;
  provider: string;
  account_id: string;
  account_nickname: string;
  model: string;
  task_id: string;
  task_title: string;
  status: string;
  error_msg: string;
  ttft_ms: number;
  duration_ms: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  cache_write_tokens: number;
  reasoning_tokens: number;
  tok_per_sec: number;
}

export interface CommListResult {
  items: CommEntryInfo[];
}

export interface CommExportResult {
  filename: string;
  csv: string;
}

export interface LedgerCommEvent {
  item: CommEntryInfo;
}

export interface OfficialEndpointModel {
  id: string;
  name: string;
  contextWindow: number;
  reasoning: string;
}

export interface OfficialEndpointInfo {
  id: string;
  name: string;
  preset: string;
  protocol: string;
  baseUrl: string;
  enabled: boolean;
  has_key: boolean;
  masked_key: string;
  models: OfficialEndpointModel[];
  defaultReasoning: string;
  supportsBalance: boolean;
  createdAt: number;
  updatedAt: number;
}

export interface OfficialEndpointTemplate {
  id: string;
  name: string;
  preset: string;
  protocol: string;
  baseUrl: string;
  models: OfficialEndpointModel[];
  defaultReasoning: string;
  supportsBalance: boolean;
}

export interface EndpointsListResult {
  endpoints: OfficialEndpointInfo[];
  templates: OfficialEndpointTemplate[];
}

export interface EndpointsSaveParams {
  id: string;
  name: string;
  preset: string;
  protocol: string;
  baseUrl: string;
  apiKey?: string;
  enabled?: boolean;
  models?: OfficialEndpointModel[];
  defaultReasoning?: string;
  supportsBalance?: boolean;
}

export interface EndpointsDeleteParams {
  id: string;
}

export interface EndpointsTestParams {
  id: string;
  protocol: string;
  baseUrl: string;
  apiKey?: string;
}

export interface EndpointsTestResult {
  ok: boolean;
  latency_ms: number;
  models: string[];
  error: string;
}

export interface EndpointsModelsParams {
  id: string;
}

export interface EndpointsModelsResult {
  models: string[];
  error?: string;
}

export interface EndpointsBalanceParams {
  id: string;
}

export interface EndpointBalance {
  currency: string;
  total_balance: string;
  granted_balance: string;
  topped_up_balance: string;
}

export interface EndpointsBalanceResult {
  is_available: boolean;
  balances: EndpointBalance[];
  error?: string;
}

/* ==================== 下发器管理（internal/api/executors_list.go、executors_session.go） ==================== */

/** 宿主类别：外部 CLI 执行器与 self 内部档位。 */
export const EXECUTOR_HOST_EXTERNAL_CLI = 'external_cli' as const;
export const EXECUTOR_HOST_SELF = 'self' as const;

/** 评分来源类型：榜单实测、用户给定与折算推导。 */
export const EXECUTOR_SCORE_SOURCE_MEASURED = 'measured' as const;
export const EXECUTOR_SCORE_SOURCE_USER_GIVEN = 'user_given' as const;
export const EXECUTOR_SCORE_SOURCE_FOLDED = 'folded' as const;

export type ExecutorScoreSource =
  | typeof EXECUTOR_SCORE_SOURCE_MEASURED
  | typeof EXECUTOR_SCORE_SOURCE_USER_GIVEN
  | typeof EXECUTOR_SCORE_SOURCE_FOLDED;

/** 就绪状态：只有 ready 可参与选型。 */
export const EXECUTOR_READINESS_READY = 'ready' as const;
export const EXECUTOR_READINESS_DISABLED = 'disabled' as const;
export const EXECUTOR_READINESS_STOPPED = 'stopped' as const;

export type ExecutorReadiness =
  | typeof EXECUTOR_READINESS_READY
  | typeof EXECUTOR_READINESS_DISABLED
  | typeof EXECUTOR_READINESS_STOPPED;

/** executors.list 的结果，按宿主类别 → 模板 → 档位三层聚合。 */
export interface ExecutorsListResult {
  hosts: ExecutorHostGroup[];
}

export interface ExecutorsTierSetReadinessParams {
  templateName: string;
  tierName: string;
  readiness: string;
}

export interface ExecutorTierSelectionFields {
  provider?: string;
  accountId?: string;
  modelFamily?: string;
  modelId?: string;
  version?: string;
  reasoning?: string;
  /** 保存覆盖时省略表示继承，显式传 known=false 表示成本未知。 */
  relativeCost?: RelativeCost;
  metricSources?: Record<string, MetricScoreSource>;
  metricScores?: Record<string, MetricValue>;
  /** 保存时空数组清空能力，省略则保留原配置。 */
  capabilities?: string[];
}

export interface ExecutorsTierSaveParams extends ExecutorTierSelectionFields {
  templateName: string;
  tierName: string;
  coord: string;
  price: number;
  tokenQuota: number;
  intelligenceIndex: number;
  sweAtlasQna: number | null;
  terminalBench: number | null;
  frontierCode: number | null;
  scoreSource: string;
  scoreSourceNote?: string;
  readiness: string;
}

export interface ExecutorsTierCostClearParams {
  templateName: string;
  tierName: string;
  provider?: string;
  accountId?: string;
}

export interface ExecutorsTierDeleteParams {
  templateName: string;
  tierName: string;
}

/** 渠道或账号维度的档位覆盖配置，读取优先级高于档位默认值。 */
export interface ExecutorTierOverride extends ExecutorTierSelectionFields {
  policyVersion?: number;
}


/** CLI 登录账号切换：claude、codex 两个工具的登录凭证快照，对应 internal/api/cli_accounts.go。 */
export const CLI_ACCOUNT_TOOL_CLAUDE = 'claude' as const;
export const CLI_ACCOUNT_TOOL_CODEX = 'codex' as const;

export interface CLIAccountItem {
  plan?: string;
  id: string;
  tool: string;
  label: string;
  isActive: boolean;
  createdAt: number;
  lastSwitchedAt: number;
}

export interface CLIAccountsListParams {
  tool: string;
}

export interface CLIAccountsListResult {
  items: CLIAccountItem[];
  busyByTool?: Record<string, boolean>;
}

export interface CLIAccountsSaveParams {
  tool: string;
  label: string;
}

export interface CLIAccountsSwitchParams {
  tool: string;
  targetId: string;
}

export interface CLIAccountsDeleteParams {
  id: string;
}

export interface ExecutorHostGroup {
  hostKind: string;
  templates: ExecutorTemplateItem[];
}

/** 一个下发器模板及其下的全部档位评分；命令参数与环境变量不进入列表视图。 */
export interface ExecutorTemplateItem {
  name: string;
  hostKind: string;
  /** 为 true 表示 executor_templates 中没有同名行，只有评分可用。 */
  templateMissing?: boolean;
  command?: string;
  promptMode?: string;
  logFormat?: string;
  resultMode?: string;
  requireSchema: boolean;
  wsl: boolean;
  idleTimeoutSec: number;
  /** Unix 毫秒；模板行缺失时为 0。 */
  updatedAt: number;
  tiers: ExecutorTierItem[];
}

/** 一个档位的执行坐标、评分与就绪状态；三项编码跑分为 null 表示缺分，与实测 0 分不同。 */
export interface ExecutorTierItem extends ExecutorTierSelectionFields {
  sampleSummary?: EffectiveSampleSummary;
  policyVersion?: number;
  overrides?: ExecutorTierOverride[];
  tierName: string;
  coord: string;
  price: number;
  tokenQuota: number;
  intelligenceIndex: number;
  sweAtlasQna: number | null;
  terminalBench: number | null;
  frontierCode: number | null;
  scoreSource: string;
  scoreSourceNote?: string;
  readiness: string;
  /** Unix 毫秒。 */
  updatedAt: number;
}

export interface ExecutorsSessionGetParams {
  /** 为空时由服务端使用默认管理会话 ID。 */
  sessionId?: string;
  /** 大于 0 时只返回序号严格大于该值的事件，供增量拉取。 */
  afterSeq?: number;
}

/** executors.session.get 的结果，events 与 SessionLogEvent 同形。 */
export interface ExecutorsSessionGetResult {
  sessionId: string;
  status: string;
  tier: string;
  model?: string;
  toolNames: string[];
  lastSeq: number;
  events: SessionLogEvent[];
}

export interface ExecutorsSessionSendParams {
  sessionId?: string;
  content: string;
}

export interface ExecutorsSessionSendResult {
  sessionId: string;
  status: string;
  tier: string;
  model: string;
}

export interface ExecutorsSessionCancelParams {
  sessionId?: string;
}

export interface ExecutorsSessionResetParams {
  sessionId?: string;
}

/** executors.session.stream 的负载。 */
export interface ExecutorsSessionStreamEvent {
  sessionId: string;
  kind: SessionStreamKind;
  delta: string;
}

/** executors.session.event 的负载；event 为 session.Event 原样透传。 */
export interface ExecutorsSessionEventPayload {
  sessionId: string;
  event: SessionLogEvent;
}
