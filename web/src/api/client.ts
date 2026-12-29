import {
  ALL_EVENT_TOPICS,
  ERR_INTERNAL,
  RPC_METHODS,
  type AccountActionResult,
  type AccountDeleteParams,
  type AccountLoginCancelParams,
  type AccountLoginStartParams,
  type AccountLoginTicket,
  type AccountProbeParams,
  type AccountRefreshParams,
  type AccountSetEnabledParams,
  type AggregateClearMergesParams,
  type AggregateClearRejectedParams,
  type AggregateGetParams,
  type AggregateRejectNonExpiringResult,
  type AggregateRejectionsResult,
  type AggregateResult,
  type AggregateSetMergeParams,
  type AggregateTablesResult,
  type AggregateUpdateParams,
  type ApiEvent,
  type BootstrapInfo,
  type Empty,
  type CLIAccountItem,
  type CLIAccountsListParams,
  type CLIAccountsListResult,
  type CLIAccountsSaveParams,
  type CLIAccountsSwitchParams,
  type CLIAccountsDeleteParams,
  type ExecutorsListResult,
  type ExecutorsTierCostClearParams,
  type ExecutorsTierDeleteParams,
  type ExecutorsTierSaveParams,
  type ExecutorsTierSetReadinessParams,
  type ExecutorTierItem,
  type JsonValue,
  type ExecutorsSessionCancelParams,
  type ExecutorsSessionGetParams,
  type ExecutorsSessionGetResult,
  type ExecutorsSessionResetParams,
  type ExecutorsSessionSendParams,
  type ExecutorsSessionSendResult,
  type LedgerRange,
  type LedgerSummaryResult,
  type MigratePreviewResult,
  type MigrateRunParams,
  type MigrateRunResult,
  type ProviderSetEnabledParams,
  type ProvidersOverviewResult,
  type ProvidersRefreshAllParams,
  type ProvidersRefreshAllResult,
  type RefreshLogsListParams,
  type RefreshLogsListResult,
  type RpcEnvelopeResponse,
  type RpcMethodMap,
} from './types';

const TOKEN_HEADER = 'X-MyAgent-Token';

interface BridgeConfig {
  baseUrl: string;
  token: string;
}

function normalizeBaseUrl(raw: string): string {
  return raw.trim().replace(/\/+$/, '');
}

function readInitialBridgeConfig(): BridgeConfig {
  if (typeof window === 'undefined') {
    return { baseUrl: '', token: '' };
  }
  const params = new URLSearchParams(window.location.search);
  const bridge = params.get('bridge') ?? '';
  const token = params.get('token') ?? '';
  return {
    baseUrl: normalizeBaseUrl(bridge),
    token: token.trim(),
  };
}

const config: BridgeConfig = readInitialBridgeConfig();

/** RPC 与本地桥接调用错误。 */
export class RpcClientError extends Error {
  readonly code: number;
  readonly httpStatus?: number;
  readonly data?: JsonValue;

  constructor(code: number, message: string, httpStatus?: number, data?: JsonValue) {
    super(message);
    this.name = 'RpcClientError';
    this.code = code;
    this.httpStatus = httpStatus;
    this.data = data;
  }
}

/** 读取当前桥接基址与访问令牌（供调试或显式覆盖）。 */
export function getBridgeConfig(): Readonly<BridgeConfig> {
  return { ...config };
}

/** 手动更新桥接配置（例如联调场景动态切换地址或令牌）。 */
export function configureBridge(next: Partial<BridgeConfig>): void {
  if (typeof next.baseUrl === 'string') {
    config.baseUrl = normalizeBaseUrl(next.baseUrl);
  }
  if (typeof next.token === 'string') {
    config.token = next.token.trim();
  }
}

function buildUrl(path: string): string {
  return `${config.baseUrl}${path}`;
}

function buildHeaders(extra?: Record<string, string>): Record<string, string> {
  const headers: Record<string, string> = { ...extra };
  if (config.token) {
    headers[TOKEN_HEADER] = config.token;
  }
  return headers;
}

/**
 * 拉取宿主初始启动参数（initialPath / gallery / connected）。
 * 访问令牌由宿主写在页面地址上，本请求也需携带。
 */
export async function bootstrap(signal?: AbortSignal): Promise<BootstrapInfo> {
  const res = await fetch(buildUrl('/api/bootstrap'), {
    method: 'GET',
    headers: buildHeaders(),
    signal,
  });

  if (!res.ok) {
    const detail = await res.text().catch(() => '');
    throw new RpcClientError(
      -32603,
      detail || `bootstrap 请求失败（HTTP ${res.status}）`,
      res.status,
    );
  }

  return (await res.json()) as BootstrapInfo;
}

/**
 * 通过 /api/rpc 透传调用 daemon JSON-RPC 方法，自动附带 X-MyAgent-Token。
 */
export async function rpc<M extends keyof RpcMethodMap>(
  method: M,
  params?: RpcMethodMap[M]['params'],
  options?: { signal?: AbortSignal },
): Promise<RpcMethodMap[M]['result']>;
export async function rpc<P = Record<string, never>, R = unknown>(
  method: string,
  params?: P,
  options?: { signal?: AbortSignal },
): Promise<R>;
export async function rpc<P = Record<string, never>, R = unknown>(
  method: string,
  params?: P,
  options?: { signal?: AbortSignal },
): Promise<R> {
  const res = await fetch(buildUrl('/api/rpc'), {
    method: 'POST',
    headers: buildHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({
      method,
      params: params ?? {},
    }),
    signal: options?.signal,
  });

  let envelope: RpcEnvelopeResponse<R> | null = null;
  try {
    envelope = (await res.json()) as RpcEnvelopeResponse<R>;
  } catch {
    // 非 JSON 错误体在下方统一处理
  }

  // 读取响应体期间也可能切换筛选条件，不能把取消误报成空结果或解析失败。
  options?.signal?.throwIfAborted();
  if (envelope?.error) {
    const { code, message, data } = envelope.error;
    throw new RpcClientError(code, message, res.status, data);
  }

  if (!res.ok) {
    throw new RpcClientError(
      -32603,
      `RPC ${method} 请求失败（HTTP ${res.status}）`,
      res.status,
    );
  }

  return (envelope?.result ?? ({} as R)) as R;
}

/** 用户取消系统选择框时返回空串。 */
export async function chooseFolder(): Promise<string> {
  const res = await fetch(buildUrl('/api/window/folder'), {
    method: 'POST',
    headers: buildHeaders(),
  });
  if (!res.ok) {
    const detail = await res.json().catch(() => null);
    throw new Error(detail?.error?.message || '无法打开系统选择框，请粘贴目录路径');
  }
  return (await res.json()).path;
}

export async function clipboardFiles(): Promise<string[]> {
  const response = await fetch(buildUrl('/api/window/clipboard-files'), {
    method: 'POST',
    headers: buildHeaders(),
  });
  if (!response.ok) throw new Error('无法读取剪贴板文件路径');
  return response.json();
}

export async function readSliceDetail(listPath: string, detailPath: string, signal: AbortSignal): Promise<string> {
  const response = await fetch(buildUrl('/api/window/slice-detail'), {
    method: 'POST',
    headers: buildHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({ listPath, detailPath }),
    signal,
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error?.message || '读取委派详情失败');
  return result.text;
}

export async function desktopTarget(target: string, action: 'open' | 'copy' | 'reveal'): Promise<string> {
  return windowPath('target', JSON.stringify({ target, action }), 'application/json');
}

export async function savePasteImage(image: Blob): Promise<string> {
  return windowPath('paste-image', image, 'image/png');
}

async function windowPath(endpoint: string, body: string | Blob, type: string): Promise<string> {
  const response = await fetch(buildUrl('/api/window/' + endpoint), {
    method: 'POST', headers: buildHeaders({ 'Content-Type': type }), body,
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error?.message || '桌面操作失败');
  return result.path;
}

export type WorkspaceApp = 'vscode' | 'explorer';

export async function openWorkspaceIn(app: WorkspaceApp, workspacePath: string): Promise<void> {
  const res = await fetch(buildUrl(`/api/window/${app}`), {
    method: 'POST',
    headers: buildHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({ path: workspacePath }),
  });
  if (!res.ok) {
    const detail = await res.json().catch(() => null);
    throw new Error(detail?.error?.message || (app === 'vscode' ? '请检查 VS Code 是否已安装' : '无法启动文件资源管理器'));
  }
}

export async function controlWindow(action: 'state' | 'drag' | 'minimize' | 'toggle' | 'close'): Promise<{ maximized: boolean }> {
  const res = await fetch(buildUrl('/api/window/control?action=' + action), {
    method: 'POST',
    headers: buildHeaders(),
  });
  if (!res.ok) throw new Error('窗口操作失败');
  return res.json();
}

/** 更新原生 WebView2 窗口标题（/api/window/title）。 */
export async function setWindowTitle(title: string, signal?: AbortSignal): Promise<void> {
  const res = await fetch(buildUrl('/api/window/title'), {
    method: 'POST',
    headers: buildHeaders({ 'Content-Type': 'application/json' }),
    body: JSON.stringify({ title }),
    signal,
  });

  if (!res.ok) {
    const detail = await res.text().catch(() => '');
    throw new RpcClientError(
      -32603,
      detail || `更新窗口标题失败（HTTP ${res.status}）`,
      res.status,
    );
  }
}

/**
 * 通知桌面宿主在新原生窗口中打开指定工作目录（POST /api/window/new），供 Ctrl+W n 使用。
 */
export async function openNewWindow(workspacePath: string, signal?: AbortSignal): Promise<void> {
  let res: Response;
  try {
    res = await fetch(buildUrl('/api/window/new'), {
      method: 'POST',
      headers: buildHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ path: workspacePath }),
      signal,
    });
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new RpcClientError(-32603, `无法连接桌面宿主以打开新窗口：${msg}`);
  }

  let envelope: RpcEnvelopeResponse<unknown> | null = null;
  let rawText = '';
  try {
    rawText = await res.text();
    if (rawText.trim() !== '') {
      envelope = JSON.parse(rawText) as RpcEnvelopeResponse<unknown>;
    }
  } catch {
    // 非 JSON 响应走下方文本兜底。
  }

  if (envelope?.error) {
    throw new RpcClientError(
      envelope.error.code,
      envelope.error.message || `打开新窗口失败（错误码 ${envelope.error.code}）`,
      res.status,
    );
  }

  if (!res.ok) {
    const message =
      res.status === 404
        ? '当前桌面宿主尚未提供打开新窗口接口（HTTP 404）'
        : rawText.trim() || `打开新窗口失败（HTTP ${res.status}）`;
    throw new RpcClientError(-32603, message, res.status);
  }
}

export interface WindowSwitchResult {
  switched: boolean;
  focusedExisting?: boolean;
  workspace?: string;
}

/**
 * 通知桌面宿主切换工作目录（POST /api/window/switch）。
 * 宿主按“拉起新进程 + 优雅关闭当前窗口”执行重启切换；空串表示切回选择工作目录初始页；
 * 若目标目录已被其他窗口占用，宿主会置顶激活对方并返回 focusedExisting: true，本窗保持打开。
 */
export async function switchWindowWorkspace(
  workspacePath: string,
  signal?: AbortSignal,
): Promise<WindowSwitchResult> {
  let res: Response;
  try {
    res = await fetch(buildUrl('/api/window/switch'), {
      method: 'POST',
      headers: buildHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({ path: workspacePath }),
      signal,
    });
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    throw new RpcClientError(-32603, `无法连接桌面宿主以切换工作目录：${msg}`);
  }

  let rawText = '';
  let parsed: unknown = null;
  try {
    rawText = await res.text();
    if (rawText.trim() !== '') {
      parsed = JSON.parse(rawText) as unknown;
    }
  } catch {
    // 非 JSON 响应走下方文本兜底。
  }

  if (typeof parsed === 'object' && parsed !== null && 'error' in parsed) {
    const errObj = (parsed as RpcEnvelopeResponse<unknown>).error;
    if (errObj) {
      throw new RpcClientError(
        errObj.code,
        errObj.message || `切换工作目录失败（错误码 ${errObj.code}）`,
        res.status,
      );
    }
  }

  if (!res.ok) {
    const message =
      res.status === 404
        ? '当前桌面宿主尚未提供切换工作目录接口（HTTP 404）'
        : rawText.trim() || `切换工作目录失败（HTTP ${res.status}）`;
    throw new RpcClientError(-32603, message, res.status);
  }

  if (typeof parsed === 'object' && parsed !== null) {
    const rec = parsed as Record<string, unknown>;
    return {
      switched: Boolean(rec.switched),
      ...(rec.focusedExisting !== undefined ? { focusedExisting: Boolean(rec.focusedExisting) } : {}),
      ...(typeof rec.workspace === 'string' ? { workspace: rec.workspace } : {}),
    };
  }

  return { switched: false };
}

/* ==================== M3 渠道中心强类型调用辅助 ==================== */

interface RpcCallOptions {
  signal?: AbortSignal;
}

/** 读取渠道中心总览：网关状态、6 家渠道卡片、全部账号与今日用量。 */
export function overview(options?: RpcCallOptions): Promise<ProvidersOverviewResult> {
  return rpc(RPC_METHODS.ProvidersOverview, undefined, options);
}

/** 切换单家渠道的启停。 */
export function setProviderEnabled(
  params: ProviderSetEnabledParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.ProviderSetEnabled, params, options);
}

/** 启用或停用单个账号。 */
export function setAccountEnabled(
  params: AccountSetEnabledParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.AccountSetEnabled, params, options);
}

/** 移除账号元数据与本地加密凭据。 */
export function deleteAccount(
  params: AccountDeleteParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.AccountDelete, params, options);
}

/** 对单个账号执行一次静默续期。 */
export function refreshAccount(
  params: AccountRefreshParams,
  options?: RpcCallOptions,
): Promise<AccountActionResult> {
  return rpc(RPC_METHODS.AccountRefresh, params, options);
}

/** 探测单个账号当前额度。 */
export function probeAccount(
  params: AccountProbeParams,
  options?: RpcCallOptions,
): Promise<AccountActionResult> {
  return rpc(RPC_METHODS.AccountProbe, params, options);
}

/** 启动步骤化交互式登录；进度经 provider.login 事件推送。 */
export function startAccountLogin(
  params: AccountLoginStartParams,
  options?: RpcCallOptions,
): Promise<AccountLoginTicket> {
  return rpc(RPC_METHODS.AccountLoginStart, params, options);
}

/** 取消进行中的登录会话。 */
export function cancelAccountLogin(
  params: AccountLoginCancelParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.AccountLoginCancel, params, options);
}

/** 批量续期指定渠道（为空表示全部渠道）的全部账号。 */
export function refreshAllProviders(
  params: ProvidersRefreshAllParams,
  options?: RpcCallOptions,
): Promise<ProvidersRefreshAllResult> {
  return rpc(RPC_METHODS.ProvidersRefreshAll, params, options);
}

/** 读取聚合路由配置；force 为 true 时绕过渠道目录的 60 秒 TTL 缓存。 */
export function getAggregate(
  params?: AggregateGetParams,
  options?: RpcCallOptions,
): Promise<AggregateResult> {
  return rpc(RPC_METHODS.AggregateGet, params ?? {}, options);
}

/**
 * 增量更新聚合路由配置；只把本次确实要改的键放进 params，
 * 省略的表保持服务端原值（服务端把 nil 的 RawMessage 视为不变）。
 */
export function updateAggregate(
  params: AggregateUpdateParams,
  options?: RpcCallOptions,
): Promise<AggregateResult> {
  return rpc(RPC_METHODS.AggregateUpdate, params, options);
}

/** 一键把未接入临期折算渠道的白名单条目恢复为默认不参与。 */
export function rejectNonExpiringAggregate(
  options?: RpcCallOptions,
): Promise<AggregateRejectNonExpiringResult> {
  return rpc(RPC_METHODS.AggregateRejectNonExpiring, {}, options);
}

/** 按虚拟模型或渠道清空拒绝表；两者同时给出时清掉该虚拟模型下该渠道整层记录。 */
export function clearAggregateRejected(
  params: AggregateClearRejectedParams,
  options?: RpcCallOptions,
): Promise<AggregateRejectionsResult> {
  return rpc(RPC_METHODS.AggregateClearRejected, params, options);
}

/** 设置或清除某候选的手工合并目标，并迁移旧虚拟模型 key 下的门控条目。 */
export function setAggregateMerge(
  params: AggregateSetMergeParams,
  options?: RpcCallOptions,
): Promise<AggregateTablesResult> {
  return rpc(RPC_METHODS.AggregateSetMerge, params, options);
}

/** 清空手工合并映射；省略 provider 表示清空全部渠道。 */
export function clearAggregateMerges(
  params?: AggregateClearMergesParams,
  options?: RpcCallOptions,
): Promise<AggregateTablesResult> {
  return rpc(RPC_METHODS.AggregateClearMerges, params ?? {}, options);
}

/** 按范围读取用量看板数据。 */
export function getLedgerSummary(
  range: LedgerRange,
  options?: RpcCallOptions,
): Promise<LedgerSummaryResult> {
  return rpc(RPC_METHODS.LedgerSummary, { range }, options);
}

/** 分页读取续期与活动日志。 */
export function listRefreshLogs(
  params: RefreshLogsListParams,
  options?: RpcCallOptions,
): Promise<RefreshLogsListResult> {
  return rpc(RPC_METHODS.RefreshLogsList, params, options);
}

/** 只读预览可导入的迁移来源与条目数，不产生任何写入。 */
export function previewMigrate(options?: RpcCallOptions): Promise<MigratePreviewResult> {
  return rpc(RPC_METHODS.MigratePreview, undefined, options);
}

/** 执行只读幂等迁移；dryRun 为 true 时只返回预览计数。 */
export function runMigrate(
  params: MigrateRunParams,
  options?: RpcCallOptions,
): Promise<MigrateRunResult> {
  return rpc(RPC_METHODS.MigrateRun, params, options);
}

/** 网关 /v1/models 的一个模型条目。 */
export interface GatewayModelItem {
  id: string;
  ownedBy: string;
  name: string;
  /** 聚合模型下当前参与轮换的候选键，形如 <渠道标识>/<真实模型 ID>；直连渠道条目为空数组。 */
  candidates: string[];
}

/**
 * 直接向本机网关读取模型目录：聚合出的逻辑模型清单没有对应的 RPC 方法，
 * 只有网关的 OpenAI 兼容接口暴露它。基址与访问令牌取自 providers.overview 的网关状态。
 */
export async function listGatewayModels(
  baseUrl: string,
  token: string,
  options?: { signal?: AbortSignal },
): Promise<GatewayModelItem[]> {
  const res = await fetch(`${normalizeBaseUrl(baseUrl)}/models`, {
    method: 'GET',
    headers: token === '' ? {} : { Authorization: `Bearer ${token}` },
    signal: options?.signal,
  });
  if (!res.ok) {
    throw new RpcClientError(-32603, `读取网关模型目录失败（HTTP ${res.status}）`, res.status);
  }

  const payload: unknown = await res.json();
  const items: GatewayModelItem[] = [];
  if (typeof payload !== 'object' || payload === null || !('data' in payload)) {
    return items;
  }
  const data = (payload as { data: unknown }).data;
  if (!Array.isArray(data)) {
    return items;
  }
  for (const raw of data) {
    if (typeof raw !== 'object' || raw === null) {
      continue;
    }
    const rec = raw as Record<string, unknown>;
    const id = typeof rec.id === 'string' ? rec.id : '';
    if (id === '') {
      continue;
    }
    const candidates: string[] = [];
    if (Array.isArray(rec.candidates)) {
      for (const candidate of rec.candidates) {
        if (typeof candidate === 'string') {
          candidates.push(candidate);
        }
      }
    }
    items.push({
      id,
      ownedBy: typeof rec.owned_by === 'string' ? rec.owned_by : '',
      name: typeof rec.name === 'string' && rec.name !== '' ? rec.name : id,
      candidates,
    });
  }
  return items;
}

export interface SubscribeEventsOptions {
  onOpen?: () => void;
  onError?: (err: Event) => void;
}

function parseSseEvent(raw: string, fallbackTopic?: string): ApiEvent | null {
  if (!raw) {
    return null;
  }
  try {
    const parsed: unknown = JSON.parse(raw);
    if (
      typeof parsed === 'object' &&
      parsed !== null &&
      'topic' in parsed &&
      typeof (parsed as { topic: unknown }).topic === 'string'
    ) {
      const obj = parsed as { topic: string; seq?: unknown; data?: unknown };
      return {
        topic: obj.topic,
        seq: typeof obj.seq === 'number' ? obj.seq : 0,
        data: obj.data,
      };
    }
    if (fallbackTopic) {
      return {
        topic: fallbackTopic,
        seq: 0,
        data: parsed,
      };
    }
    return null;
  } catch {
    return null;
  }
}

interface SharedSseSubscriber {
  onEvent: (event: ApiEvent) => void;
  onOpen?: () => void;
  onError?: (err: Event) => void;
}

interface SharedSseHub {
  url: string;
  source: EventSource;
  subscribers: Set<SharedSseSubscriber>;
  listeners: Array<{ topic: string; handler: EventListener }>;
}

let sharedSseHub: SharedSseHub | null = null;

function disposeSharedSseHub(hub: SharedSseHub): void {
  for (const { topic, handler } of hub.listeners) {
    hub.source.removeEventListener(topic, handler);
  }
  hub.source.onmessage = null;
  hub.source.onopen = null;
  hub.source.onerror = null;
  hub.source.close();
  if (sharedSseHub === hub) {
    sharedSseHub = null;
  }
}

function acquireSharedSseHub(url: string): SharedSseHub {
  if (sharedSseHub && sharedSseHub.url === url) {
    return sharedSseHub;
  }
  if (sharedSseHub && sharedSseHub.subscribers.size === 0) {
    disposeSharedSseHub(sharedSseHub);
  }
  const source = new EventSource(url);
  const subscribers = new Set<SharedSseSubscriber>();
  const listeners: Array<{ topic: string; handler: EventListener }> = [];

  const dispatch = (event: ApiEvent) => {
    for (const sub of [...subscribers]) {
      sub.onEvent(event);
    }
  };

  source.onopen = () => {
    for (const sub of [...subscribers]) {
      sub.onOpen?.();
    }
  };
  source.onerror = (err: Event) => {
    for (const sub of [...subscribers]) {
      sub.onError?.(err);
    }
  };
  source.onmessage = (msg: MessageEvent<string>) => {
    const event = parseSseEvent(msg.data);
    if (event) {
      dispatch(event);
    }
  };

  for (const topic of ALL_EVENT_TOPICS) {
    const handler: EventListener = (rawEvent: Event) => {
      const msg = rawEvent as MessageEvent<string>;
      const event = parseSseEvent(msg.data, topic);
      if (event) {
        dispatch(event);
      }
    };
    source.addEventListener(topic, handler);
    listeners.push({ topic, handler });
  }

  const hub: SharedSseHub = { url, source, subscribers, listeners };
  sharedSseHub = hub;
  return hub;
}

/**
 * 通过共享 EventSource 订阅 /api/events?token=... 实时事件流，返回取消订阅函数。
 * 多个页面/组件复用同一条 SSE 长连接，最后一个订阅者退订时自动关闭连接。
 */
export function subscribeEvents(
  onEvent: (event: ApiEvent) => void,
  options?: SubscribeEventsOptions,
): () => void {
  const query = config.token ? `?token=${encodeURIComponent(config.token)}` : '';
  const url = buildUrl(`/api/events${query}`);
  const hub = acquireSharedSseHub(url);

  const subscriber: SharedSseSubscriber = {
    onEvent,
    onOpen: options?.onOpen,
    onError: options?.onError,
  };
  hub.subscribers.add(subscriber);
  if (hub.source.readyState === EventSource.OPEN && options?.onOpen) {
    queueMicrotask(() => {
      if (hub.subscribers.has(subscriber)) {
        options.onOpen?.();
      }
    });
  }

  return () => {
    hub.subscribers.delete(subscriber);
    if (hub.subscribers.size === 0) {
      disposeSharedSseHub(hub);
    }
  };
}

/**
 * 只订阅一个事件主题：桥接把每个事件作为未命名 message 帧推送，
 * 因此这里按 topic 过滤，避免为单个主题建立整条主题监听的订阅。
 * @param topic - 需要的事件主题。
 * @param onEvent - 该主题的事件回调。
 * @returns 取消订阅函数。
 */
export function subscribeTopic(topic: string, onEvent: (event: ApiEvent) => void): () => void {
  return subscribeEvents((event) => {
    if (event.topic === topic) {
      onEvent(event);
    }
  });
}

export function sessionModels(params: import('./types').Empty, options?: RpcCallOptions): Promise<import('./types').SessionModelsResult> {
  return rpc(RPC_METHODS.SessionModels, params, options);
}

export function sessionSetModel(params: import('./types').SessionSetModelParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.SessionSetModel, params, options);
}

export function endpointsList(params: import('./types').Empty, options?: RpcCallOptions): Promise<import('./types').EndpointsListResult> {
  return rpc(RPC_METHODS.EndpointsList, params, options);
}

export function endpointsSave(params: import('./types').EndpointsSaveParams, options?: RpcCallOptions): Promise<import('./types').OfficialEndpointInfo> {
  return rpc(RPC_METHODS.EndpointsSave, params, options);
}

export function endpointsDelete(params: import('./types').EndpointsDeleteParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.EndpointsDelete, params, options);
}

export function endpointsTest(params: import('./types').EndpointsTestParams, options?: RpcCallOptions): Promise<import('./types').EndpointsTestResult> {
  return rpc(RPC_METHODS.EndpointsTest, params, options);
}

export function endpointsModels(params: import('./types').EndpointsModelsParams, options?: RpcCallOptions): Promise<import('./types').EndpointsModelsResult> {
  return rpc(RPC_METHODS.EndpointsModels, params, options);
}

export function endpointsBalance(params: import('./types').EndpointsBalanceParams, options?: RpcCallOptions): Promise<import('./types').EndpointsBalanceResult> {
  return rpc(RPC_METHODS.EndpointsBalance, params, options);
}

export function configMigrateLocal(params: import('./types').Empty, options?: RpcCallOptions): Promise<import('./types').TiersListResult> {
  return rpc(RPC_METHODS.ConfigMigrateLocal, params, options);
}

export function providersModelsList(params: import('./types').ProviderModelsListParams, options?: RpcCallOptions): Promise<import('./types').ProviderModelsListResult> {
  return rpc(RPC_METHODS.ProvidersModelsList, params, options);
}

export function providersModelsSetDisabled(params: import('./types').ProviderModelSetDisabledParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.ProvidersModelsSetDisabled, params, options);
}

export function providersModelsSetDisabledBatch(params: import('./types').ProviderModelsSetDisabledBatchParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.ProvidersModelsSetDisabledBatch, params, options);
}

export function providersModelsClearDead(params: import('./types').ProviderModelParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.ProvidersModelsClearDead, params, options);
}

export function providersBalances(params: import('./types').ProvidersBalancesParams, options?: RpcCallOptions): Promise<import('./types').ProvidersBalancesResult> {
  return rpc(RPC_METHODS.ProvidersBalances, params, options);
}

export function providersCheckin(params: import('./types').ProvidersCheckinParams, options?: RpcCallOptions): Promise<import('./types').ProvidersCheckinResult> {
  return rpc(RPC_METHODS.ProvidersCheckin, params, options);
}

export function providersCheckinAll(params: import('./types').Empty, options?: RpcCallOptions): Promise<import('./types').ProvidersCheckinResult> {
  return rpc(RPC_METHODS.ProvidersCheckinAll, params, options);
}

export function tasksList(params: import('./types').TasksListParams, options?: RpcCallOptions): Promise<import('./types').TasksListResult> {
  return rpc(RPC_METHODS.TasksList, params, options);
}

export function tasksDetail(params: import('./types').TasksDetailParams, options?: RpcCallOptions): Promise<import('./types').TasksDetailResult> {
  return rpc(RPC_METHODS.TasksDetail, params, options);
}

export function tasksMark(params: import('./types').TasksMarkParams, options?: RpcCallOptions): Promise<import('./types').Empty> {
  return rpc(RPC_METHODS.TasksMark, params, options);
}

export function commList(params: import('./types').CommListParams, options?: RpcCallOptions): Promise<import('./types').CommListResult> {
  return rpc(RPC_METHODS.CommList, params, options);
}

export function commExport(params: import('./types').CommListParams, options?: RpcCallOptions): Promise<import('./types').CommExportResult> {
  return rpc(RPC_METHODS.CommExport, params, options);
}

/* ==================== T009 渠道调度、聚合、网关、日账本与备份强类型调用辅助 ==================== */

/** 开启或关闭指定渠道的永久积分锁。 */
export function setPermanentLock(
  params: import('./types').ProviderPermanentLockParams,
  options?: RpcCallOptions,
): Promise<import('./types').ProviderPermanentLockResult> {
  return rpc(RPC_METHODS.ProvidersPermanentLockSet, params, options);
}

/** 持久化渠道自定义展示顺序。 */
export function setProviderOrder(
  params: import('./types').ProviderOrderSetParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.ProvidersProviderOrderSet, params, options);
}

/** 领取渠道一次性新手/登录奖励。 */
export function claimOnboarding(
  params: import('./types').ProvidersOnboardingClaimParams,
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersOnboardingClaimResult> {
  return rpc(RPC_METHODS.ProvidersOnboardingClaim, params, options);
}

/** 持久化某渠道下账号优先级顺序。 */
export function reorderAccounts(
  params: import('./types').AccountReorderParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.AccountReorder, params, options);
}

/** 设置或清空单账号出口代理 URL。 */
export function setAccountProxy(
  params: import('./types').AccountSetProxyParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.AccountSetProxy, params, options);
}

/** 用最小对话请求实测账号推理连通性与耗时。 */
export function testAccount(
  params: import('./types').AccountTestParams,
  options?: RpcCallOptions,
): Promise<import('./types').AccountTestResult> {
  return rpc(RPC_METHODS.AccountTest, params, options);
}

/** 重测限流账号（单个或某渠道全部限流账号），成功则清除限流记录。 */
export function retestAccount(
  params: import('./types').AccountRetestParams,
  options?: RpcCallOptions,
): Promise<import('./types').AccountRetestResult> {
  return rpc(RPC_METHODS.AccountRetest, params, options);
}

/** 无网络请求直接清除单个账号或某渠道全部账号的限流冷却。 */
export function resetAccount(
  params: import('./types').AccountResetParams,
  options?: RpcCallOptions,
): Promise<import('./types').AccountResetResult> {
  return rpc(RPC_METHODS.AccountReset, params, options);
}

/** 按逻辑模型实时探测各候选的临期额度。 */
export function probeAggregateExpiry(
  params: import('./types').AggregateProbeExpiryParams,
  options?: RpcCallOptions,
): Promise<import('./types').AggregateProbeExpiryResult> {
  return rpc(RPC_METHODS.AggregateProbeExpiry, params, options);
}

/** 读取渠道中心全局开关。 */
export function getProvidersSettings(
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersSettingsResult> {
  return rpc(RPC_METHODS.ProvidersSettingsGet, undefined, options);
}

/** 合并更新渠道中心全局开关；省略的字段保持不变。 */
export function setProvidersSettings(
  params: import('./types').ProvidersSettingsSetParams,
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersSettingsResult> {
  return rpc(RPC_METHODS.ProvidersSettingsSet, params, options);
}

/** 读取本地网关运行状态。 */
export function getGatewayStatus(
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersGatewayStatusResult> {
  return rpc(RPC_METHODS.ProvidersGatewayStatus, undefined, options);
}

/** 运行时启停本地网关或切换局域网访问；省略的字段保持不变。 */
export function updateGateway(
  params: import('./types').ProvidersGatewayUpdateParams,
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersGatewayStatusResult> {
  return rpc(RPC_METHODS.ProvidersGatewayUpdate, params, options);
}

/** 读取网关按供应商分组的模型清单。 */
export function getGatewayModels(
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersGatewayModelsResult> {
  return rpc(RPC_METHODS.ProvidersGatewayModels, undefined, options);
}

/** 读取各模型的思考档位映射对照表。 */
export function getGatewayEfforts(
  options?: RpcCallOptions,
): Promise<import('./types').ProvidersGatewayEffortsResult> {
  return rpc(RPC_METHODS.ProvidersGatewayEfforts, undefined, options);
}

/** 读取最近 90 天每日汇总与性能分布。 */
export function getDailyHeatmap(
  options?: RpcCallOptions,
): Promise<import('./types').LedgerDailyHeatmapResult> {
  return rpc(RPC_METHODS.LedgerDailyHeatmap, undefined, options);
}

/** 读取某一天的层级聚合树与性能分布。 */
export function getDailyDetail(
  params: import('./types').LedgerDailyParams,
  options?: RpcCallOptions,
): Promise<import('./types').LedgerDailyDetailResult> {
  return rpc(RPC_METHODS.LedgerDailyDetail, params, options);
}

/** 删除某一天的全部历史聚合记录。 */
export function deleteDailyLedger(
  params: import('./types').LedgerDailyParams,
  options?: RpcCallOptions,
): Promise<import('./types').LedgerDailyDeleteResult> {
  return rpc(RPC_METHODS.LedgerDailyDelete, params, options);
}

/** 导出 90 天每日汇总 CSV。 */
export function exportDailyCsv(
  options?: RpcCallOptions,
): Promise<import('./types').LedgerDailyExportResult> {
  return rpc(RPC_METHODS.LedgerDailyExportCSV, undefined, options);
}

/** 导出渠道账号与配置备份；passphrase 非空时加密。 */
export function exportBackup(
  params: import('./types').BackupExportParams,
  options?: RpcCallOptions,
): Promise<import('./types').BackupExportResult> {
  return rpc(RPC_METHODS.BackupExport, params, options);
}

/** 从备份包恢复渠道账号与配置。 */
export function importBackup(
  params: import('./types').BackupImportParams,
  options?: RpcCallOptions,
): Promise<import('./types').BackupImportResult> {
  return rpc(RPC_METHODS.BackupImport, params, options);
}

/**
 * 拼装会话附件的直读地址，供 <img src> 直接加载。
 * 宿主桥接按 ?token= 校验访问权限，会话 ID 与附件 ID 必须整体转义后才能拼进路径。
 */
export function sessionAttachmentUrl(sessionId: string, attachmentId: string): string {
  return buildUrl(
    `/api/sessions/${encodeURIComponent(sessionId)}/attachments/${encodeURIComponent(attachmentId)}?token=${encodeURIComponent(config.token)}`,
  );
}

/* ==================== 下发器管理强类型调用辅助 ==================== */

/** 读取全部已接入下发器的模型、评分与就绪状态；只读接口。 */
export async function executorsList(
  options?: RpcCallOptions,
): Promise<ExecutorsListResult> {
  const result = await rpc(RPC_METHODS.ExecutorsList, undefined, options);
  if (!Array.isArray(result.hosts) || result.hosts.some(host =>
    !Array.isArray(host.templates) || host.templates.some(template =>
      !Array.isArray(template.tiers) || template.tiers.some(tier =>
        !tier.tierName || (tier.overrides != null && !Array.isArray(tier.overrides)),
      ),
    ),
  )) {
    throw new RpcClientError(ERR_INTERNAL, '下发器列表格式不符合契约');
  }
  return result;
}

/** 切换单个下发器档位的就绪状态（ready / disabled / stopped）。 */
export function executorsTierSetReadiness(
  params: ExecutorsTierSetReadinessParams,
  options?: RpcCallOptions,
): Promise<ExecutorTierItem> {
  return rpc(RPC_METHODS.ExecutorsTierSetReadiness, params, options);
}

/** 新增或更新单个下发器档位的配置、评分与就绪状态。 */
export function executorsTierSave(
  params: ExecutorsTierSaveParams,
  options?: RpcCallOptions,
): Promise<ExecutorTierItem> {
  return rpc(RPC_METHODS.ExecutorsTierSave, params, options);
}

/** 返回清除后该键生效的配置，可能来自渠道默认值，不能用于替换档位默认值。 */
export function executorsTierCostClear(
  params: ExecutorsTierCostClearParams,
  options?: RpcCallOptions,
): Promise<ExecutorTierItem> {
  return rpc(RPC_METHODS.ExecutorsTierCostClear, params, options);
}

/** 删除单个下发器档位。 */
export function executorsTierDelete(
  params: ExecutorsTierDeleteParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.ExecutorsTierDelete, params, options);
}

/** 按工具列出已保存的 CLI 登录账号快照；tool 为空时返回全部工具。 */
export function cliAccountsList(
  params: CLIAccountsListParams,
  options?: RpcCallOptions,
): Promise<CLIAccountsListResult> {
  return rpc(RPC_METHODS.CLIAccountsList, params, options);
}

/** 把某工具当前生效的登录凭证另存为一个命名账号快照。 */
export function cliAccountsSave(
  params: CLIAccountsSaveParams,
  options?: RpcCallOptions,
): Promise<CLIAccountItem> {
  return rpc(RPC_METHODS.CLIAccountsSave, params, options);
}

/** 切换某工具当前生效的登录账号；占用检查未通过时服务端会拒绝，不会强切。 */
export function cliAccountsSwitch(
  params: CLIAccountsSwitchParams,
  options?: RpcCallOptions,
): Promise<Record<string, never>> {
  return rpc(RPC_METHODS.CLIAccountsSwitch, params, options);
}

/** 删除一个账号快照；当前生效的账号不可删除。 */
export function cliAccountsDelete(
  params: CLIAccountsDeleteParams,
  options?: RpcCallOptions,
): Promise<Record<string, never>> {
  return rpc(RPC_METHODS.CLIAccountsDelete, params, options);
}

/** 拉取下发器管理会话快照；afterSeq 大于 0 时只取增量事件。 */
export function executorsSessionGet(
  params: ExecutorsSessionGetParams,
  options?: RpcCallOptions,
): Promise<ExecutorsSessionGetResult> {
  return rpc(RPC_METHODS.ExecutorsSessionGet, params, options);
}

/** 同时删除管理会话的持久化日志，运行中的会话会被服务端拒绝。 */
export function executorsSessionReset(
  params: ExecutorsSessionResetParams,
  options?: RpcCallOptions,
): Promise<ExecutorsSessionGetResult> {
  return rpc(RPC_METHODS.ExecutorsSessionReset, params, options);
}

/** 向下发器管理会话发送一条自然语言指令，返回本轮命中的档位与模型。 */
export function executorsSessionSend(
  params: ExecutorsSessionSendParams,
  options?: RpcCallOptions,
): Promise<ExecutorsSessionSendResult> {
  return rpc(RPC_METHODS.ExecutorsSessionSend, params, options);
}

/** 取消下发器管理会话当前运行中的轮次。 */
export function executorsSessionCancel(
  params: ExecutorsSessionCancelParams,
  options?: RpcCallOptions,
): Promise<Empty> {
  return rpc(RPC_METHODS.ExecutorsSessionCancel, params, options);
}
