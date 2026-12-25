/**
 * 桌面宿主独立窗口（副屏）前端数据层：经 S14 提供的 /api/window/popout/* 桥接
 * 打开、就绪、聚焦、控制、读取边界、重新停靠与关闭独立窗口，并解析宿主经 SSE 推送的
 * popout.* 与 window.display_changed 事件负载。
 * - 只承载目标内容（首批仅 design），不复制主界面，也不保存第二份活动稿；
 * - 位置、尺寸与恢复意图由主窗口按工作区持久化，本模块只负责与宿主通信；
 * - 主窗口与副屏窗口之间用同源 BroadcastChannel 传递稿件状态与选区回传，不落盘、不跨项目。
 */
import { getBridgeConfig } from './client';
import { designHostWindowId } from './design';
import { asRecord, readBoolean, readNumber, readString } from './parse';

/** 宿主推送的独立窗口与多屏事件主题，对应 internal/desktop/conn.go 的 TopicPopout*。 */
export const TOPIC_POPOUT_OPENED = 'popout.opened' as const;
export const TOPIC_POPOUT_READY = 'popout.ready' as const;
export const TOPIC_POPOUT_FAILED = 'popout.failed' as const;
export const TOPIC_POPOUT_BOUNDS = 'popout.bounds' as const;
export const TOPIC_POPOUT_CLOSED = 'popout.closed' as const;
export const TOPIC_WINDOW_DISPLAY_CHANGED = 'window.display_changed' as const;

/** 独立窗口控制动作，对应 popout_windows.go 的 control 分支。 */
export type PopoutAction = 'state' | 'drag' | 'minimize' | 'maximize' | 'restore' | 'toggle' | 'focus' | 'close';

/** 屏幕物理像素矩形；坐标允许为负（主屏左侧或上方的副屏），不得强制非负。 */
export interface WindowRect {
  x: number;
  y: number;
  width: number;
  height: number;
}

/** 显示器信息，对应 monitor_windows.go 的 MonitorInfo。 */
export interface MonitorInfo {
  id: string;
  bounds: WindowRect;
  workArea: WindowRect;
  dpi: number;
  scale: number;
  primary: boolean;
}

/** 窗口边界快照，对应 monitor_windows.go 的 WindowBoundsState。 */
export interface PopoutBoundsState {
  normalRect: WindowRect;
  monitor: MonitorInfo;
  maximized: boolean;
  minimized: boolean;
  focused: boolean;
  visible: boolean;
}

/** 独立窗口快照，对应 popout_windows.go 的 PopoutWindowInfo。 */
export interface PopoutWindowInfo {
  popoutId: string;
  windowId: string;
  hwnd: number;
  kind: string;
  paneId: string;
  designId: string;
  designRevision: number;
  workspacePath: string;
  title: string;
  navReady: boolean;
  appReady: boolean;
  ready: boolean;
  bounds: PopoutBoundsState;
}

/** 打开/复用独立窗口的响应，对应 PopoutOpenResult。 */
export interface PopoutOpenResult {
  created: boolean;
  idempotent: boolean;
  migrated: boolean;
  window: PopoutWindowInfo;
}

/** 打开或恢复独立窗口时提交的位置与尺寸；省略字段由宿主按当前显示器推导。 */
export interface PopoutBoundsInput {
  x?: number;
  y?: number;
  width?: number;
  height?: number;
  maximized?: boolean;
  monitorId?: string;
}

/** 宿主在 bootstrap 阶段下发的独立窗口身份；仅驻留内存，不写入持久化布局。 */
export interface PopoutHostInfo {
  isPopout: boolean;
  windowId: string;
  popoutId: string;
  paneId: string;
  kind: string;
  designId: string;
  designRevision: number;
  /** 其余窗格类型的专属标识符（sessionId、termId、logRunId 等），由后端 bootstrap 响应透传。 */
  paneProps: Record<string, string>;
  workspacePath: string;
  origin: string;
}

const popoutHost: PopoutHostInfo = {
  isPopout: false,
  windowId: '',
  popoutId: '',
  paneId: '',
  kind: '',
  designId: '',
  designRevision: 0,
  paneProps: {},
  workspacePath: '',
  origin: '',
};

function pageOrigin(): string {
  return typeof window === 'undefined' ? '' : window.location.origin;
}

/** 读取宿主下发的窗口身份；主窗口 isPopout 为 false。 */
export function popoutHostInfo(): Readonly<PopoutHostInfo> {
  return { ...popoutHost };
}

/** 当前窗口是否为宿主管理的独立窗口。 */
export function isPopoutWindow(): boolean {
  return popoutHost.isPopout;
}

/** 把 bootstrap 返回的 paneProps 字段安全地解析为字符串字典，非法或非字符串值一律丢弃。 */
function parsePaneProps(raw: unknown): Record<string, string> {
  const rec = asRecord(raw);
  if (!rec) {
    return {};
  }
  const out: Record<string, string> = {};
  for (const [key, value] of Object.entries(rec)) {
    if (typeof value === 'string' && value !== '') {
      out[key] = value;
    }
  }
  return out;
}

/**
 * 从 bootstrap 返回体登记窗口身份：主窗口只记录窗口标识，
 * 独立子窗额外记录承载目标（窗格、稿件与修订），子窗据此只渲染目标内容。
 */
export function configurePopoutHostFromBootstrap(info: unknown): PopoutHostInfo {
  const rec = asRecord(info);
  const windowId = readString(rec?.windowId);
  const origin = readString(rec?.origin);
  const workspace = readString(rec?.workspace);
  if (windowId !== undefined) {
    popoutHost.windowId = windowId.trim();
  }
  if (origin !== undefined) {
    popoutHost.origin = origin.trim();
  }
  if (workspace !== undefined) {
    popoutHost.workspacePath = workspace.trim();
  }
  popoutHost.isPopout = readBoolean(rec?.isPopout) ?? false;
  popoutHost.popoutId = readString(rec?.popoutId)?.trim() ?? '';
  popoutHost.paneId = readString(rec?.paneId)?.trim() ?? '';
  popoutHost.kind = readString(rec?.kind)?.trim() ?? '';
  popoutHost.designId = readString(rec?.designId)?.trim() ?? '';
  popoutHost.paneProps = parsePaneProps(rec?.paneProps);
  const revision = readNumber(rec?.designRevision);
  popoutHost.designRevision = revision !== undefined && Number.isFinite(revision) && revision > 0
    ? Math.floor(revision)
    : 0;
  return { ...popoutHost };
}

function buildPopoutUrl(path: string): string {
  return `${getBridgeConfig().baseUrl}${path}`;
}

function popoutHeaders(): Record<string, string> {
  const headers: Record<string, string> = { 'Content-Type': 'application/json' };
  const token = getBridgeConfig().token;
  if (token) {
    headers['X-MyAgent-Token'] = token;
  }
  return headers;
}

/**
 * 独立子窗按自身页面地址上的 popoutId 向宿主取回带窗口身份的启动参数。
 * 跨源请求的 Referer 只带来源不带查询串，宿主无法从 Referer 推断身份，必须显式回传。
 * 主窗口地址不含 popoutId 时返回 null，调用方继续走常规启动流程。
 */
export async function popoutBootstrap(): Promise<unknown | null> {
  if (typeof window === 'undefined') {
    return null;
  }
  const popoutId = new URLSearchParams(window.location.search).get('popoutId')?.trim() ?? '';
  if (popoutId === '') {
    return null;
  }
  const headers: Record<string, string> = {};
  const token = getBridgeConfig().token;
  if (token) {
    headers['X-MyAgent-Token'] = token;
  }
  const res = await fetch(`${buildPopoutUrl('/api/bootstrap')}?popoutId=${encodeURIComponent(popoutId)}`, {
    method: 'GET',
    headers,
  });
  if (!res.ok) {
    throw new Error(`独立窗口启动参数获取失败（HTTP ${res.status}）`);
  }
  return (await res.json()) as unknown;
}

interface PopoutEnvelope {
  error?: { code?: unknown; message?: unknown };
}

async function callPopoutBridge<T>(path: string, body: Record<string, unknown>): Promise<T> {
  // host 与 windowId 由宿主交叉校验：主窗口用自身标识，子窗用宿主下发的独立窗口标识。
  const payload = {
    ...body,
    host: pageOrigin(),
    windowId: popoutHost.windowId !== '' ? popoutHost.windowId : designHostWindowId(),
  };
  let res: Response;
  try {
    res = await fetch(buildPopoutUrl(path), {
      method: 'POST',
      headers: popoutHeaders(),
      body: JSON.stringify(payload),
    });
  } catch (err) {
    const message = err instanceof Error ? err.message : String(err);
    throw new Error(`无法连接桌面宿主：${message}`);
  }
  let parsed: unknown = null;
  try {
    parsed = await res.json();
  } catch {
    // 非 JSON 响应在下方统一按状态码报错。
  }
  const envelope = asRecord(parsed) as PopoutEnvelope | null;
  if (envelope?.error) {
    throw new Error(readString(envelope.error.message) ?? `独立窗口请求失败（HTTP ${res.status}）`);
  }
  if (!res.ok) {
    throw new Error(
      res.status === 404
        ? '当前桌面宿主不支持独立窗口'
        : res.status === 503
          ? '独立窗口宿主尚未就绪'
          : `独立窗口请求失败（HTTP ${res.status}）`,
    );
  }
  return parsed as T;
}

function parseRect(raw: unknown): WindowRect {
  const rec = asRecord(raw);
  return {
    x: Math.round(readNumber(rec?.x) ?? 0),
    y: Math.round(readNumber(rec?.y) ?? 0),
    width: Math.max(0, Math.round(readNumber(rec?.width) ?? 0)),
    height: Math.max(0, Math.round(readNumber(rec?.height) ?? 0)),
  };
}

function parseMonitor(raw: unknown): MonitorInfo {
  const rec = asRecord(raw);
  return {
    id: readString(rec?.id) ?? '',
    bounds: parseRect(rec?.bounds),
    workArea: parseRect(rec?.workArea),
    dpi: Math.round(readNumber(rec?.dpi) ?? 96),
    scale: readNumber(rec?.scale) ?? 1,
    primary: readBoolean(rec?.primary) ?? false,
  };
}

function parseBounds(raw: unknown): PopoutBoundsState {
  const rec = asRecord(raw);
  return {
    normalRect: parseRect(rec?.normalRect),
    monitor: parseMonitor(rec?.monitor),
    maximized: readBoolean(rec?.maximized) ?? false,
    minimized: readBoolean(rec?.minimized) ?? false,
    focused: readBoolean(rec?.focused) ?? false,
    visible: readBoolean(rec?.visible) ?? false,
  };
}

/** 解析宿主返回的独立窗口快照；字段缺失时返回 null 由调用方按失败处理。 */
export function parsePopoutWindow(raw: unknown): PopoutWindowInfo | null {
  const rec = asRecord(raw);
  const popoutId = readString(rec?.popoutId)?.trim() ?? '';
  const windowId = readString(rec?.windowId)?.trim() ?? '';
  if (popoutId === '' || windowId === '') {
    return null;
  }
  return {
    popoutId,
    windowId,
    hwnd: readNumber(rec?.hwnd) ?? 0,
    kind: readString(rec?.kind) ?? '',
    paneId: readString(rec?.paneId) ?? '',
    designId: readString(rec?.designId) ?? '',
    designRevision: readNumber(rec?.designRevision) ?? 0,
    workspacePath: readString(rec?.workspacePath) ?? '',
    title: readString(rec?.title) ?? '',
    navReady: readBoolean(rec?.navReady) ?? false,
    appReady: readBoolean(rec?.appReady) ?? false,
    ready: readBoolean(rec?.ready) ?? false,
    bounds: parseBounds(rec?.bounds),
  };
}

function requireWindow(raw: unknown): PopoutWindowInfo {
  const info = parsePopoutWindow(raw);
  if (!info) {
    throw new Error('宿主返回的独立窗口信息不完整');
  }
  return info;
}

/** popout.opened / popout.ready / popout.failed / popout.bounds / popout.closed 的公共负载。 */
export interface PopoutEvent {
  popoutId: string;
  windowId: string;
  paneId: string;
  designId: string;
  /** popout.ready 的阶段：loaded 为页面加载完成，ready 为内容初始化完成。 */
  stage: string;
  appReady: boolean;
  navReady: boolean;
  reason: string;
  message: string;
  bounds: PopoutBoundsState | null;
  monitor: MonitorInfo | null;
}

/** 解析独立窗口生命周期事件负载；缺少 popoutId 时返回 null。 */
export function parsePopoutEvent(raw: unknown): PopoutEvent | null {
  const rec = asRecord(raw);
  const popoutId = readString(rec?.popoutId)?.trim() ?? '';
  if (popoutId === '') {
    return null;
  }
  const boundsRec = asRecord(rec?.bounds);
  return {
    popoutId,
    windowId: readString(rec?.windowId) ?? '',
    paneId: readString(rec?.paneId) ?? '',
    designId: readString(rec?.designId) ?? '',
    stage: readString(rec?.stage) ?? '',
    appReady: readBoolean(rec?.appReady) ?? false,
    navReady: readBoolean(rec?.navReady) ?? false,
    reason: readString(rec?.reason) ?? '',
    message: readString(rec?.message) ?? '',
    bounds: boundsRec ? parseBounds(boundsRec) : null,
    monitor: asRecord(rec?.monitor) ? parseMonitor(rec?.monitor) : null,
  };
}

/** window.display_changed 事件负载：显示器清单与仍在活动的独立窗口。 */
export interface DisplayChangedEvent {
  reason: string;
  monitors: MonitorInfo[];
  popouts: PopoutWindowInfo[];
}

/** 解析显示器变化事件；负载不合法时返回 null。 */
export function parseDisplayChangedEvent(raw: unknown): DisplayChangedEvent | null {
  const rec = asRecord(raw);
  if (!rec) {
    return null;
  }
  const monitors: MonitorInfo[] = [];
  for (const item of Array.isArray(rec.monitors) ? rec.monitors : []) {
    monitors.push(parseMonitor(item));
  }
  const popouts: PopoutWindowInfo[] = [];
  for (const item of Array.isArray(rec.popouts) ? rec.popouts : []) {
    const info = parsePopoutWindow(item);
    if (info) {
      popouts.push(info);
    }
  }
  return {
    reason: readString(rec.reason) ?? '',
    monitors,
    popouts,
  };
}

/**
 * 打开或复用独立窗口：同一工作区同稿同修订已有窗口时宿主只聚焦原窗口（幂等），
 * 不指定任意 URL；位置与尺寸按宿主校验后的可见区域落位。
 */
export async function popoutOpen(params: {
  workspacePath: string;
  paneId: string;
  popoutId?: string;
  kind?: string;
  designId?: string;
  revision?: number;
  title?: string;
  bounds?: PopoutBoundsInput;
  /** 其余窗格类型需要的标识符（sessionId、termId、logRunId 等），原样透传给独立窗口的启动地址。 */
  paneProps?: Record<string, string>;
}): Promise<PopoutOpenResult> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/open', {
    workspacePath: params.workspacePath,
    paneId: params.paneId,
    popoutId: params.popoutId ?? params.paneId,
    kind: params.kind ?? 'design',
    designId: params.designId ?? '',
    revision: params.revision ?? 0,
    title: params.title ?? '',
    ...(params.bounds ? { bounds: params.bounds } : {}),
    ...(params.paneProps && Object.keys(params.paneProps).length > 0 ? { paneProps: params.paneProps } : {}),
  });
  const rec = asRecord(raw);
  return {
    created: readBoolean(rec?.created) ?? false,
    idempotent: readBoolean(rec?.idempotent) ?? false,
    migrated: readBoolean(rec?.migrated) ?? false,
    window: requireWindow(rec?.window),
  };
}

/** 子窗内容初始化完成后回报就绪；失败时传 ok=false 让宿主关闭子窗并通知主窗口。 */
export async function popoutReady(params: {
  workspacePath: string;
  popoutId: string;
  ok: boolean;
  error?: string;
}): Promise<PopoutWindowInfo | null> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/ready', {
    workspacePath: params.workspacePath,
    popoutId: params.popoutId,
    ok: params.ok,
    ...(params.error ? { error: params.error } : {}),
  });
  const rec = asRecord(raw);
  return parsePopoutWindow(rec?.window);
}

/** 聚焦已存在的独立窗口（重复打开同稿时复用副屏窗口，不增窗）。 */
export async function popoutFocus(params: { workspacePath: string; popoutId: string }): Promise<PopoutWindowInfo> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/focus', {
    workspacePath: params.workspacePath,
    popoutId: params.popoutId,
  });
  return requireWindow(asRecord(raw)?.window);
}

/** 控制独立窗口（最小化、最大化、还原、聚焦、拖动、关闭等）。 */
export async function popoutControl(params: {
  popoutId: string;
  action: PopoutAction;
  workspacePath?: string;
}): Promise<PopoutWindowInfo> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/control', {
    popoutId: params.popoutId,
    action: params.action,
    ...(params.workspacePath ? { workspacePath: params.workspacePath } : {}),
  });
  return requireWindow(asRecord(raw)?.window);
}

/** 读取或更新独立窗口边界；仅在恢复位置时由主窗口提交，不覆盖用户全局显示设置。 */
export async function popoutBounds(params: {
  workspacePath: string;
  popoutId: string;
  bounds?: PopoutBoundsInput;
}): Promise<{ window: PopoutWindowInfo; migrated: boolean }> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/bounds', {
    workspacePath: params.workspacePath,
    popoutId: params.popoutId,
    ...(params.bounds ? { bounds: params.bounds } : {}),
  });
  const rec = asRecord(raw);
  return {
    window: requireWindow(rec?.window),
    migrated: readBoolean(rec?.migrated) ?? false,
  };
}

/** 重新停靠：宿主关闭子窗并把焦点交还主窗口，主窗口据此把窗格放回来源位置。 */
export async function popoutDock(params: { workspacePath: string; popoutId: string }): Promise<void> {
  await callPopoutBridge<unknown>('/api/window/popout/dock', {
    workspacePath: params.workspacePath,
    popoutId: params.popoutId,
  });
}

/** 关闭独立窗口并给出关闭原因（user、api、dock 等）。 */
export async function popoutClose(params: {
  popoutId: string;
  reason?: string;
  workspacePath?: string;
}): Promise<void> {
  await callPopoutBridge<unknown>('/api/window/popout/close', {
    popoutId: params.popoutId,
    reason: params.reason ?? 'api',
    ...(params.workspacePath ? { workspacePath: params.workspacePath } : {}),
  });
}

/** 读取单个独立窗口当前状态；窗口已不存在时宿主返回 404。 */
export async function popoutState(params: { popoutId: string }): Promise<PopoutWindowInfo> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/state', { popoutId: params.popoutId });
  return requireWindow(asRecord(raw)?.window);
}

/** 列出宿主当前管理的全部独立窗口。 */
export async function popoutList(): Promise<PopoutWindowInfo[]> {
  const raw = await callPopoutBridge<unknown>('/api/window/popout/list', {});
  const rec = asRecord(raw);
  const out: PopoutWindowInfo[] = [];
  for (const item of Array.isArray(rec?.windows) ? rec.windows : []) {
    const info = parsePopoutWindow(item);
    if (info) {
      out.push(info);
    }
  }
  return out;
}

/** 更新独立窗口标题；标题随稿件名与版本变化由子窗自己维护。 */
export async function popoutSetTitle(params: { popoutId: string; title: string }): Promise<void> {
  const res = await fetch(buildPopoutUrl('/api/window/title'), {
    method: 'POST',
    headers: popoutHeaders(),
    body: JSON.stringify({
      title: params.title,
      popoutId: params.popoutId,
      windowId: popoutHost.windowId,
    }),
  });
  if (!res.ok) {
    throw new Error(`更新独立窗口标题失败（HTTP ${res.status}）`);
  }
}

/* ==================== 主窗口与副屏窗口的同源状态通道 ==================== */

/** 副屏窗口向主窗口上报的内容状态；主窗口据此持久化并在回停时原样恢复。 */
export interface PopoutStateMessage {
  type: 'popout-state';
  popoutId: string;
  paneId: string;
  title: string;
  props: Record<string, string | number | boolean | undefined>;
}

/** 副屏窗口把元素选区交回主窗口，由主窗口写入关联会话草稿（选区结构见 designReference）。 */
export interface PopoutSelectionMessage {
  type: 'popout-selection';
  popoutId: string;
  paneId: string;
  sessionId: string;
  selection: unknown;
}

/** 副屏窗口上报预览上下文，供主窗口判断会话草稿中的元素引用是否仍然有效。 */
export interface PopoutContextMessage {
  type: 'popout-context';
  popoutId: string;
  paneId: string;
  context: { designId: string; revision: number; historical: boolean; generation: number } | null;
}

/** 副屏窗口启动时向主窗口索要承载信息（关联会话、上次视口与缩放、当前修订）。 */
export interface PopoutHelloMessage {
  type: 'popout-hello';
  popoutId: string;
  paneId: string;
}

/** 主窗口回给副屏窗口的承载信息；只含视图恢复与选区回传目标，不复制主界面状态。 */
export interface PopoutHostMessage {
  type: 'popout-host';
  popoutId: string;
  paneId: string;
  title: string;
  revision: number;
  prefs: { viewport?: string; width?: number; zoom?: number };
  sessionTargets: Array<{ sessionId: string; title: string }>;
}

export type PopoutChannelMessage =
  | PopoutStateMessage
  | PopoutSelectionMessage
  | PopoutContextMessage
  | PopoutHelloMessage
  | PopoutHostMessage;

function channelName(workspacePath: string): string {
  // 通道按工作区隔离，位置与状态记忆不跨项目串用。
  const normalized = workspacePath.trim().replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
  return `myagent-popout:${normalized}`;
}

/**
 * 订阅主窗口与副屏窗口之间的同源消息通道；宿主不可用或浏览器不支持时返回空实现，
 * 不影响原画布继续操作。
 */
export function subscribePopoutChannel(
  workspacePath: string,
  onMessage: (message: PopoutChannelMessage) => void,
): () => void {
  if (typeof BroadcastChannel === 'undefined' || workspacePath.trim() === '') {
    return () => undefined;
  }
  const channel = new BroadcastChannel(channelName(workspacePath));
  const handler = (event: MessageEvent<unknown>) => {
    const rec = asRecord(event.data);
    const type = readString(rec?.type);
    const popoutId = readString(rec?.popoutId)?.trim() ?? '';
    const paneId = readString(rec?.paneId)?.trim() ?? '';
    if (popoutId === '' || paneId === '' || type === undefined) {
      return;
    }
    if (type === 'popout-state') {
      const propsRec = asRecord(rec?.props) ?? {};
      const props: Record<string, string | number | boolean | undefined> = {};
      for (const [key, value] of Object.entries(propsRec)) {
        if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
          props[key] = value;
        }
      }
      onMessage({ type, popoutId, paneId, title: readString(rec?.title) ?? '', props });
      return;
    }
    if (type === 'popout-selection') {
      onMessage({
        type,
        popoutId,
        paneId,
        sessionId: readString(rec?.sessionId) ?? '',
        selection: rec?.selection,
      });
      return;
    }
    if (type === 'popout-context') {
      const ctx = asRecord(rec?.context);
      onMessage({
        type,
        popoutId,
        paneId,
        context: ctx
          ? {
              designId: readString(ctx.designId) ?? '',
              revision: readNumber(ctx.revision) ?? 0,
              historical: readBoolean(ctx.historical) ?? false,
              generation: readNumber(ctx.generation) ?? 0,
            }
          : null,
      });
      return;
    }
    if (type === 'popout-hello') {
      onMessage({ type, popoutId, paneId });
      return;
    }
    if (type === 'popout-host') {
      const prefsRec = asRecord(rec?.prefs);
      const targets: Array<{ sessionId: string; title: string }> = [];
      for (const item of Array.isArray(rec?.sessionTargets) ? rec.sessionTargets : []) {
        const tRec = asRecord(item);
        const sessionId = readString(tRec?.sessionId)?.trim() ?? '';
        if (sessionId !== '') {
          targets.push({ sessionId, title: readString(tRec?.title) ?? sessionId });
        }
      }
      onMessage({
        type,
        popoutId,
        paneId,
        title: readString(rec?.title) ?? '',
        revision: Math.max(0, Math.floor(readNumber(rec?.revision) ?? 0)),
        prefs: {
          ...(readString(prefsRec?.viewport) !== undefined ? { viewport: readString(prefsRec?.viewport) } : {}),
          ...(readNumber(prefsRec?.width) !== undefined ? { width: readNumber(prefsRec?.width) } : {}),
          ...(readNumber(prefsRec?.zoom) !== undefined ? { zoom: readNumber(prefsRec?.zoom) } : {}),
        },
        sessionTargets: targets,
      });
    }
  };
  channel.addEventListener('message', handler);
  return () => {
    channel.removeEventListener('message', handler);
    channel.close();
  };
}

/** 向同工作区的另一窗口发送状态消息；通道不可用时静默丢弃。 */
export function postPopoutChannel(workspacePath: string, message: PopoutChannelMessage): void {
  if (typeof BroadcastChannel === 'undefined' || workspacePath.trim() === '') {
    return;
  }
  const channel = new BroadcastChannel(channelName(workspacePath));
  try {
    channel.postMessage(message);
  } catch {
    // 通道异常不影响当前窗口继续操作。
  } finally {
    channel.close();
  }
}
