/**
 * 本地设计工作台前端数据层：经桌面宿主 /api/design/* 桥接访问稿件列表、预览打开/状态与释放，
 * 以当前窗口工作目录为边界，并解析宿主经 SSE 转发的 design.preview.* 事件负载。
 * 类型与 internal/api/design*.go 逐字段对齐；所有请求路径、字段、枚举均来自服务端契约。
 */
import { getBridgeConfig, rpc } from './client';
import { asRecord, errorText, readBoolean, readNumber, readString } from './parse';
import { RPC_METHODS } from './types';

/** 设计稿预览事件主题，对应 api.TopicDesignPreview* 与 api.TopicDesignRuntime*。 */
export const TOPIC_DESIGN_PREVIEW_OPEN = 'design.preview.open' as const;
export const TOPIC_DESIGN_PREVIEW_STATUS = 'design.preview.status' as const;
export const TOPIC_DESIGN_PREVIEW_CLOSED = 'design.preview.closed' as const;
export const TOPIC_DESIGN_RUNTIME_STATUS = 'design.runtime.status' as const;
export const TOPIC_DESIGN_RUNTIME_BUILD = 'design.runtime.build' as const;
export const TOPIC_DESIGN_RUNTIME_DIAGNOSTICS = 'design.runtime.diagnostics' as const;

/** 设计稿框架与适配模式取值，对应 api.DesignFramework 与 DesignAdaptMode 常量。 */
export type DesignFramework = 'react' | 'vue' | 'html';
export type DesignAdaptMode = 'project' | 'standalone';

/** 预览来源服务模式，对应 api.DesignPreviewMode*。 */
export type DesignServingMode = 'live' | 'static' | 'status' | 'historical';

/** 设计稿列表摘要，对应 api.DesignSummary。 */
export interface DesignSummary {
  id: string;
  name: string;
  workspacePath: string;
  dir: string;
  entry: string;
  revision: number;
  artifactGeneration: number;
  framework: DesignFramework;
  language: string;
  adaptMode: DesignAdaptMode;
  /** 最近修改时间，Unix 毫秒。 */
  updatedAt: number;
}

/** 诊断条目，对应 api.DesignRuntimeDiagnostic。 */
export interface DesignDiagnostic {
  code: string;
  severity: string;
  message: string;
  file: string;
  line: number;
  column: number;
  frame?: string;
  source?: string;
}

/** 运行环境缺项，对应 api.DesignRuntimeEnvIssue。 */
export interface DesignEnvIssue {
  kind: string;
  message: string;
  retry: boolean;
}

/** 预览打开结果，对应 api.DesignPreviewOpenResult（仅取前端使用的字段）。 */
export interface DesignPreviewOpenResult {
  id: string;
  name: string;
  workspacePath: string;
  revision: number;
  historical: boolean;
  previewKey: string;
  openId: string;
  leaseId: string;
  url: string;
  origin: string;
  servingMode: DesignServingMode;
  status: string;
  openedIn: string;
  claimedBy: string;
  deduplicated: boolean;
  hasArtifact: boolean;
  artifactDir: string;
  artifactEntry: string;
  sourceGeneration: number;
  artifactGeneration: number;
  artifactStale: boolean;
  envIssue: DesignEnvIssue | null;
  diagnostics: DesignDiagnostic[];
  updatedAt: number;
}

/** 预览状态快照，对应 api.DesignPreviewStatusResult。 */
export interface DesignPreviewStatus {
  id: string;
  workspacePath: string;
  revision: number;
  historical: boolean;
  previewKey: string;
  url: string;
  origin: string;
  servingMode: DesignServingMode;
  status: string;
  activeClients: number;
  browserClients: number;
  embedClients: number;
  hasArtifact: boolean;
  artifactDir: string;
  artifactEntry: string;
  sourceGeneration: number;
  artifactGeneration: number;
  artifactStale: boolean;
  envIssue: DesignEnvIssue | null;
  diagnostics: DesignDiagnostic[];
  updatedAt: number;
}

/** 认领结果，对应 api.DesignPreviewClaimResult。 */
export interface DesignPreviewClaimResult {
  claimed: boolean;
  openId: string;
  url: string;
  leaseId: string;
  reason: string;
}

/** design.preview.open 事件负载，对应 api.DesignPreviewOpenEvent。 */
export interface DesignPreviewOpenEvent {
  openId: string;
  id: string;
  name: string;
  workspacePath: string;
  revision: number;
  historical: boolean;
  previewKey: string;
  sessionId: string;
  page: string;
  url: string;
  origin: string;
  artifactDir: string;
  artifactEntry: string;
  timestamp: number;
}

/** design.preview.status 事件负载（与状态快照同构）。 */
export type DesignPreviewStatusEvent = DesignPreviewStatus;

/** design.preview.closed 事件负载，对应 api.DesignPreviewClosedEvent。 */
export interface DesignPreviewClosedEvent {
  id: string;
  workspacePath: string;
  revision: number;
  historical: boolean;
  previewKey: string;
  reason: string;
  timestamp: number;
}

/** 桥接请求公共字段：当前窗口工作目录，宿主据此限定可访问稿件。 */
export interface DesignBridgeScope {
  workspacePath: string;
}

interface BridgeDesignResponse {
  result?: unknown;
  error?: { code?: unknown; message?: unknown };
}

const DESIGN_BRIDGE_PREFIX = '/api/design';

/** 宿主在目录已被另一 L 窗口占用时返回的错误提示片段，前端据此把 409 冲突与其他绑定失败区分开。 */
const DESIGN_WORKSPACE_CONFLICT_HINT = '已在另一个 L 窗口打开';

/** 宿主在 bootstrap 阶段告知的窗口标识与来源，只驻留内存，不写入持久化布局。 */
interface DesignHostInfo {
  windowId: string;
  /** 宿主自身来源（生产为本地桥接基址、开发为 dev-url），用于校验预览消息来源。 */
  origin: string;
}

const designHost: DesignHostInfo = { windowId: '', origin: '' };

/** 记录当前桌面窗口实例标识，供认领预览事件时回传宿主校验。 */
export function configureDesignHost(next: { windowId?: string; origin?: string }): void {
  if (typeof next.windowId === 'string') {
    designHost.windowId = next.windowId.trim();
  }
  if (typeof next.origin === 'string') {
    designHost.origin = next.origin.trim();
  }
}

/** 返回宿主自身来源（bootstrap 下发），未下发时回退当前页面来源。 */
export function designHostOrigin(): string {
  if (designHost.origin !== '') {
    return designHost.origin;
  }
  return typeof window === 'undefined' ? '' : window.location.origin;
}

/** 返回宿主下发的本窗口实例标识；独立子窗据此被宿主识别为已授权窗口。 */
export function designHostWindowId(): string {
  return designHost.windowId;
}

function buildDesignUrl(path: string): string {
  return `${getBridgeConfig().baseUrl}${DESIGN_BRIDGE_PREFIX}${path}`;
}

function bridgeHeaders(): Record<string, string> {
  const token = getBridgeConfig().token;
  const headers: Record<string, string> = { 'Content-Type': 'application/json' };
  if (token) {
    headers['X-MyAgent-Token'] = token;
  }
  return headers;
}

async function callDesignBridge<T>(path: string, body: Record<string, unknown>, signal?: AbortSignal): Promise<T> {
  // host 携带页面自身来源，windowId 携带本窗口实例标识；宿主据此校验请求确实来自预期窗口。
  const payload = {
    ...body,
    host: typeof window === 'undefined' ? '' : window.location.origin,
    windowId: designHost.windowId,
  };
  const res = await fetch(buildDesignUrl(path), {
    method: 'POST',
    headers: bridgeHeaders(),
    body: JSON.stringify(payload),
    signal,
  });
  let envelope: BridgeDesignResponse | null = null;
  try {
    envelope = (await res.json()) as BridgeDesignResponse;
  } catch {
    // 非 JSON 响应在下方统一按状态码报错。
  }
  if (envelope?.error) {
    const message = readString(envelope.error.message) ?? `设计稿请求失败（HTTP ${res.status}）`;
    throw new Error(message);
  }
  if (!res.ok) {
    throw new Error(`设计稿请求失败（HTTP ${res.status}）`);
  }
  return envelope?.result as T;
}

function optionalString(rec: Record<string, unknown>, key: string): string {
  return readString(rec[key]) ?? '';
}

function parseDiagnosticList(raw: unknown): DesignDiagnostic[] {
  if (!Array.isArray(raw)) {
    return [];
  }
  const out: DesignDiagnostic[] = [];
  for (const item of raw) {
    const rec = asRecord(item);
    if (!rec) {
      continue;
    }
    const message = readString(rec.message) ?? '';
    if (message === '') {
      continue;
    }
    const diagnostic: DesignDiagnostic = {
      code: optionalString(rec, 'code'),
      severity: optionalString(rec, 'severity'),
      message,
      file: optionalString(rec, 'file'),
      line: readNumber(rec.line) ?? 0,
      column: readNumber(rec.column) ?? 0,
    };
    const frame = readString(rec.frame);
    if (frame !== undefined && frame !== '') {
      diagnostic.frame = frame;
    }
    const source = readString(rec.source);
    if (source !== undefined && source !== '') {
      diagnostic.source = source;
    }
    out.push(diagnostic);
  }
  return out;
}

function parseEnvIssue(raw: unknown): DesignEnvIssue | null {
  const rec = asRecord(raw);
  if (!rec) {
    return null;
  }
  const message = readString(rec.message) ?? '';
  if (message === '') {
    return null;
  }
  return {
    kind: readString(rec.kind) ?? '',
    message,
    retry: readBoolean(rec.retry) ?? false,
  };
}

function parseServingMode(value: unknown): DesignServingMode {
  const mode = readString(value);
  if (mode === 'live' || mode === 'static' || mode === 'status' || mode === 'historical') {
    return mode;
  }
  return 'status';
}

function parseFramework(value: unknown): DesignFramework {
  const framework = readString(value);
  if (framework === 'react' || framework === 'vue' || framework === 'html') {
    return framework;
  }
  return 'html';
}

/** 解析 design.list 结果；结构不符时返回 null 由调用方按空列表降级并提示。 */
export function parseDesignList(value: unknown): DesignSummary[] | null {
  const rec = asRecord(value);
  const rawItems = rec?.items;
  if (!Array.isArray(rawItems)) {
    return null;
  }
  const out: DesignSummary[] = [];
  for (const raw of rawItems) {
    const item = asRecord(raw);
    const id = readString(item?.id);
    if (!item || !id) {
      continue;
    }
    out.push({
      id,
      name: readString(item.name) ?? id,
      workspacePath: optionalString(item, 'workspacePath'),
      dir: optionalString(item, 'dir'),
      entry: optionalString(item, 'entry'),
      revision: readNumber(item.revision) ?? 0,
      artifactGeneration: readNumber(item.artifactGeneration) ?? 0,
      framework: parseFramework(item.framework),
      language: optionalString(item, 'language'),
      adaptMode: optionalString(item, 'adaptMode') === 'project' ? 'project' : 'standalone',
      updatedAt: readNumber(item.updatedAt) ?? 0,
    });
  }
  return out;
}

/** 解析 design.preview.open 结果。 */
export function parseDesignPreviewOpenResult(value: unknown): DesignPreviewOpenResult | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const id = readString(rec.id) ?? '';
  if (id === '') {
    return null;
  }
  return {
    id,
    name: readString(rec.name) ?? id,
    workspacePath: optionalString(rec, 'workspacePath'),
    revision: readNumber(rec.revision) ?? 0,
    historical: readBoolean(rec.historical) ?? false,
    previewKey: optionalString(rec, 'previewKey'),
    openId: optionalString(rec, 'openId'),
    leaseId: optionalString(rec, 'leaseId'),
    url: optionalString(rec, 'url'),
    origin: optionalString(rec, 'origin'),
    servingMode: parseServingMode(rec.servingMode),
    status: optionalString(rec, 'status'),
    openedIn: optionalString(rec, 'openedIn'),
    claimedBy: optionalString(rec, 'claimedBy'),
    deduplicated: readBoolean(rec.deduplicated) ?? false,
    hasArtifact: readBoolean(rec.hasArtifact) ?? false,
    artifactDir: optionalString(rec, 'artifactDir'),
    artifactEntry: optionalString(rec, 'artifactEntry'),
    sourceGeneration: readNumber(rec.sourceGeneration) ?? 0,
    artifactGeneration: readNumber(rec.artifactGeneration) ?? 0,
    artifactStale: readBoolean(rec.artifactStale) ?? false,
    envIssue: parseEnvIssue(rec.envIssue),
    diagnostics: parseDiagnosticList(rec.diagnostics),
    updatedAt: readNumber(rec.updatedAt) ?? 0,
  };
}

/** 解析 design.preview.status 结果（也用于 design.preview.status 事件负载）。 */
export function parseDesignPreviewStatus(value: unknown): DesignPreviewStatus | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const id = readString(rec.id) ?? '';
  if (id === '') {
    return null;
  }
  return {
    id,
    workspacePath: optionalString(rec, 'workspacePath'),
    revision: readNumber(rec.revision) ?? 0,
    historical: readBoolean(rec.historical) ?? false,
    previewKey: optionalString(rec, 'previewKey'),
    url: optionalString(rec, 'url'),
    origin: optionalString(rec, 'origin'),
    servingMode: parseServingMode(rec.servingMode),
    status: optionalString(rec, 'status'),
    activeClients: readNumber(rec.activeClients) ?? 0,
    browserClients: readNumber(rec.browserClients) ?? 0,
    embedClients: readNumber(rec.embedClients) ?? 0,
    hasArtifact: readBoolean(rec.hasArtifact) ?? false,
    artifactDir: optionalString(rec, 'artifactDir'),
    artifactEntry: optionalString(rec, 'artifactEntry'),
    sourceGeneration: readNumber(rec.sourceGeneration) ?? 0,
    artifactGeneration: readNumber(rec.artifactGeneration) ?? 0,
    artifactStale: readBoolean(rec.artifactStale) ?? false,
    envIssue: parseEnvIssue(rec.envIssue),
    diagnostics: parseDiagnosticList(rec.diagnostics),
    updatedAt: readNumber(rec.updatedAt) ?? 0,
  };
}

/** 解析 design.preview.claim 结果。 */
export function parseDesignPreviewClaimResult(value: unknown): DesignPreviewClaimResult | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const openId = readString(rec.openId) ?? '';
  if (openId === '') {
    return null;
  }
  return {
    claimed: readBoolean(rec.claimed) ?? false,
    openId,
    url: optionalString(rec, 'url'),
    leaseId: optionalString(rec, 'leaseId'),
    reason: optionalString(rec, 'reason'),
  };
}

/** 解析 design.preview.open 事件负载。 */
export function parseDesignPreviewOpenEvent(value: unknown): DesignPreviewOpenEvent | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const openId = readString(rec.openId) ?? '';
  const id = readString(rec.id) ?? '';
  if (openId === '' || id === '') {
    return null;
  }
  return {
    openId,
    id,
    name: readString(rec.name) ?? id,
    workspacePath: optionalString(rec, 'workspacePath'),
    revision: readNumber(rec.revision) ?? 0,
    historical: readBoolean(rec.historical) ?? false,
    previewKey: optionalString(rec, 'previewKey'),
    sessionId: optionalString(rec, 'sessionId'),
    page: optionalString(rec, 'page'),
    url: optionalString(rec, 'url'),
    origin: optionalString(rec, 'origin'),
    artifactDir: optionalString(rec, 'artifactDir'),
    artifactEntry: optionalString(rec, 'artifactEntry'),
    timestamp: readNumber(rec.timestamp) ?? 0,
  };
}

/** 解析 design.preview.closed 事件负载。 */
export function parseDesignPreviewClosedEvent(value: unknown): DesignPreviewClosedEvent | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const previewKey = readString(rec.previewKey) ?? '';
  if (previewKey === '') {
    return null;
  }
  return {
    id: readString(rec.id) ?? '',
    workspacePath: optionalString(rec, 'workspacePath'),
    revision: readNumber(rec.revision) ?? 0,
    historical: readBoolean(rec.historical) ?? false,
    previewKey,
    reason: optionalString(rec, 'reason'),
    timestamp: readNumber(rec.timestamp) ?? 0,
  };
}

/** 列出当前工作区的设计稿。 */
export async function designList(
  scope: DesignBridgeScope,
  options?: { signal?: AbortSignal },
): Promise<DesignSummary[]> {
  const raw = await callDesignBridge<unknown>('/list', { workspacePath: scope.workspacePath }, options?.signal);
  const items = parseDesignList(raw);
  if (!items) {
    throw new Error('设计稿列表格式异常');
  }
  return items;
}

/** design.create 参数，对应 internal/api/design.go 的 DesignCreateParams。 */
export interface DesignCreateParams {
  workspacePath: string;
  name: string;
  framework: DesignFramework;
  language?: string;
  adaptMode?: DesignAdaptMode;
  targetPackage?: string;
  packageManager?: string;
  styling?: string;
  entry?: string;
  pages?: string[];
}

/** 在当前工作区新建一份本地设计稿（不隐式创建独立稿）。 */
export async function designCreate(
  params: DesignCreateParams,
  options?: { signal?: AbortSignal },
): Promise<DesignDetail> {
  const workspacePath = params.workspacePath.trim();
  if (workspacePath === '') {
    throw new Error('请先打开工作目录，再新建本地设计稿');
  }
  const raw = await rpc<Record<string, unknown>, unknown>(
    RPC_METHODS.DesignCreate,
    {
      workspacePath,
      name: params.name.trim(),
      framework: params.framework,
      language: params.language ?? '',
      adaptMode: params.adaptMode ?? 'standalone',
      targetPackage: params.targetPackage ?? '',
      packageManager: params.packageManager ?? '',
      styling: params.styling ?? '',
      entry: params.entry ?? '',
      pages: params.pages ?? [],
    },
    options,
  );
  const parsed = parseDesignDetail(raw);
  if (!parsed) {
    throw new Error('新建设计稿结果格式异常');
  }
  return parsed;
}

/** 预览打开目标，对应 api.DesignPreviewTarget*。 */
export type DesignPreviewTarget = 'auto' | 'desktop' | 'browser' | 'none';

/** 打开或聚焦指定设计稿的独立预览源；target 取 none 时由桌面端自行嵌入展示，browser 时唤起系统浏览器。 */
export async function designPreviewOpen(
  scope: DesignBridgeScope & {
    id: string;
    revision?: number;
    sessionId?: string;
    page?: string;
    target?: DesignPreviewTarget;
    forceBrowser?: boolean;
    offline?: boolean;
    async?: boolean;
  },
  options?: { signal?: AbortSignal },
): Promise<DesignPreviewOpenResult> {
  const raw = await callDesignBridge<unknown>(
    '/open',
    {
      workspacePath: scope.workspacePath,
      id: scope.id,
      revision: scope.revision ?? 0,
      sessionId: scope.sessionId ?? '',
      page: scope.page ?? '',
      target: scope.target ?? 'none',
      forceBrowser: scope.forceBrowser ?? false,
      offline: scope.offline ?? false,
      async: scope.async ?? false,
    },
    options?.signal,
  );
  const parsed = parseDesignPreviewOpenResult(raw);
  if (!parsed) {
    throw new Error('预览打开结果格式异常');
  }
  return parsed;
}

/** 认领 design.preview.open 事件并获取可嵌入的预览地址与租约。 */
export async function designPreviewClaim(
  scope: DesignBridgeScope & {
    openId: string;
    id?: string;
    revision?: number;
  },
  options?: { signal?: AbortSignal },
): Promise<DesignPreviewClaimResult> {
  const raw = await callDesignBridge<unknown>(
    '/claim',
    {
      workspacePath: scope.workspacePath,
      openId: scope.openId,
      id: scope.id ?? '',
      revision: scope.revision ?? 0,
    },
    options?.signal,
  );
  const parsed = parseDesignPreviewClaimResult(raw);
  if (!parsed) {
    throw new Error('预览认领结果格式异常');
  }
  return parsed;
}

/** 查询指定设计稿或修订的预览状态。 */
export async function designPreviewStatus(
  scope: DesignBridgeScope & { id: string; revision?: number },
  options?: { signal?: AbortSignal },
): Promise<DesignPreviewStatus> {
  const raw = await callDesignBridge<unknown>(
    '/status',
    {
      workspacePath: scope.workspacePath,
      id: scope.id,
      revision: scope.revision ?? 0,
    },
    options?.signal,
  );
  const parsed = parseDesignPreviewStatus(raw);
  if (!parsed) {
    throw new Error('预览状态格式异常');
  }
  return parsed;
}

/** 释放本窗口持有的预览租约。 */
export async function designPreviewCloseLease(
  scope: DesignBridgeScope & { leaseId: string },
  options?: { signal?: AbortSignal },
): Promise<void> {
  await callDesignBridge<unknown>(
    '/lease/close',
    { workspacePath: scope.workspacePath, leaseId: scope.leaseId },
    options?.signal,
  );
}

/**
 * 告知桌面宿主本窗口实际打开并确认的工作目录，宿主据此限定设计稿接口边界。
 * 必须在 workspace.open 成功后调用，切换目录前旧项目的稿件不会进入新窗口。
 * 目标目录已被另一 L 窗口占用时宿主返回 409 冲突并激活对方窗口，此时向上抛出该冲突，
 * 供调用方停留在选目录页；其余绑定失败仍按原逻辑吞掉，不阻断进入工作区。
 */
export async function designBindWorkspace(workspacePath: string): Promise<{ workspace: string; windowId: string } | null> {
  try {
    const raw = await callDesignBridge<unknown>('/session', { workspacePath });
    const rec = asRecord(raw);
    if (!rec) {
      return null;
    }
    return {
      workspace: readString(rec.workspace) ?? workspacePath,
      windowId: readString(rec.windowId) ?? '',
    };
  } catch (err) {
    if (errorText(err).includes(DESIGN_WORKSPACE_CONFLICT_HINT)) {
      throw err;
    }
    // 绑定失败不阻断进入工作区，后续设计稿请求会按宿主空边界被拒绝并提示。
    return null;
  }
}

/** 判断绑定工作目录失败是否属于“该目录已被另一 L 窗口占用”的单占冲突。 */
export function isDesignWorkspaceConflict(err: unknown): boolean {
  return errorText(err).includes(DESIGN_WORKSPACE_CONFLICT_HINT);
}

/** 把设计稿桥接错误统一转为可展示文本。 */
export function designErrorText(err: unknown): string {
  return errorText(err);
}

/** 比较两个工作区路径是否指向同一目录：忽略大小写、斜杠方向与末尾分隔符。 */
export function sameWorkspacePath(a: string, b: string): boolean {
  const norm = (value: string) => value.trim().replace(/\\/g, '/').replace(/\/+$/, '').toLowerCase();
  const left = norm(a);
  const right = norm(b);
  return left !== '' && left === right;
}

/** 只接受本机回环 http(s) 预览地址，拒绝任意远端页面被嵌入桌面窗口。 */
export function isTrustedPreviewUrl(raw: string): boolean {
  if (raw === '') {
    return false;
  }
  let parsed: URL;
  try {
    parsed = new URL(raw);
  } catch {
    return false;
  }
  if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
    return false;
  }
  const host = parsed.hostname.toLowerCase();
  return host === '127.0.0.1' || host === 'localhost' || host === '[::1]' || host === '::1';
}

/** 从预览地址解析来源；解析失败返回空串。 */
export function previewOriginOf(raw: string): string {
  try {
    return new URL(raw).origin;
  } catch {
    return '';
  }
}

/* ==================== 运行时认领缓存与预览事件订阅 ==================== */

/** 已认领预览的运行时信息，只在当前窗口内存中保留，不写入布局。 */
export interface ClaimedPreview {
  url: string;
  leaseId: string;
  origin: string;
  openId: string;
  revision: number;
  historical: boolean;
  name: string;
  page: string;
}

const claimedPreviews = new Map<string, ClaimedPreview>();

/** 记住 design.preview.open 事件认领得到的预览地址与租约，供设计稿窗口直接嵌入。 */
export function rememberClaimedPreview(openId: string, preview: ClaimedPreview): void {
  if (openId.trim() === '') {
    return;
  }
  claimedPreviews.set(openId, preview);
}

/** 取出并移除指定认领标识对应的预览；已被消费或不存在时返回 null。 */
export function takeClaimedPreview(openId: string | undefined): ClaimedPreview | null {
  if (!openId) {
    return null;
  }
  const hit = claimedPreviews.get(openId);
  if (!hit) {
    return null;
  }
  claimedPreviews.delete(openId);
  return hit;
}

/** 丢弃指定稿件所有已认领但未被窗口消费的预览，切换工作目录时调用。 */
export function clearClaimedPreviews(): void {
  claimedPreviews.clear();
}

/** 从 bootstrap 返回体中读取宿主窗口标识与来源并登记，供认领事件与来源校验使用。 */
export function configureDesignHostFromBootstrap(info: unknown): void {
  const rec = asRecord(info);
  const windowId = readString(rec?.windowId);
  const origin = readString(rec?.origin);
  if (windowId !== undefined || origin !== undefined) {
    configureDesignHost({
      ...(windowId !== undefined ? { windowId } : {}),
      ...(origin !== undefined ? { origin } : {}),
    });
  }
}

/** 读取稿件历史版本与方案列表（design.info 历史详情），供 S14 多版本预览使用。 */
export interface DesignVersion {
  revision: number;
  digest: string;
  /** 快照保存时间，Unix 毫秒。 */
  savedAt: number;
  entry: string;
  pages: string[];
  source: DesignSource;
  hasArtifact: boolean;
}

export interface DesignScheme {
  id: string;
  name: string;
  revision: number;
  /** 仅分叉方案携带来源；原稿无此字段。 */
  origin?: DesignSource;
  /** 该方案最近一次由用户确认的不可变修订；尚未确认时省略。 */
  confirmed?: DesignConfirmedInfo;
}

/** 方案已确认的不可变修订，对应 api.DesignConfirmedInfo。 */
export interface DesignConfirmedInfo {
  schemeId: string;
  name: string;
  revision: number;
  digest: string;
  /** 用户确认时间，Unix 毫秒。 */
  confirmedAt: number;
}

/** design.confirmed 的返回，对应 api.DesignConfirmedDetail。 */
export interface DesignConfirmedDetail extends DesignConfirmedInfo {
  workspacePath: string;
  entry: string;
  pages: string[];
  hasArtifact: boolean;
}

export interface DesignSource {
  kind: string;
  designId?: string;
  revision?: number;
}

/** 稿件详情与历史详情公共字段，对应 api.DesignDetail / api.DesignHistoryDetail。 */
export interface DesignDetail {
  id: string;
  name: string;
  workspacePath: string;
  dir: string;
  manifestPath: string;
  entry: string;
  pages: string[];
  revision: number;
  artifactGeneration: number;
  framework: DesignFramework;
  language: string;
  adaptMode: DesignAdaptMode;
  targetPackage?: string;
  packageManager?: string;
  styling?: string;
  source: DesignSource;
  createdAt: number;
  updatedAt: number;
}

export interface DesignHistoryDetail extends DesignDetail {
  versions: DesignVersion[];
  /** 包括当前稿和同工作区内具备分叉关系的方案。 */
  schemes: DesignScheme[];
  /** 当前稿最近一次由用户确认的不可变修订；尚未确认时省略。 */
  confirmed?: DesignConfirmedInfo;
}

function parseDesignSource(raw: unknown): DesignSource {
  const rec = asRecord(raw);
  return {
    kind: readString(rec?.kind) ?? '',
    ...(typeof readString(rec?.designId) === 'string' ? { designId: readString(rec?.designId) } : {}),
    ...(readNumber(rec?.revision) !== undefined ? { revision: readNumber(rec?.revision) } : {}),
  };
}

function parseDesignDetailBase(rec: Record<string, unknown>): DesignDetail {
  const id = readString(rec.id) ?? '';
  const rawPages = Array.isArray(rec.pages) ? rec.pages : [];
  const pages: string[] = [];
  for (const item of rawPages) {
    const page = readString(item);
    if (page !== undefined) {
      pages.push(page);
    }
  }
  const targetPackage = readString(rec.targetPackage);
  const packageManager = readString(rec.packageManager);
  const styling = readString(rec.styling);
  return {
    id,
    name: readString(rec.name) ?? id,
    workspacePath: optionalString(rec, 'workspacePath'),
    dir: optionalString(rec, 'dir'),
    manifestPath: optionalString(rec, 'manifestPath'),
    entry: optionalString(rec, 'entry'),
    pages,
    revision: readNumber(rec.revision) ?? 0,
    artifactGeneration: readNumber(rec.artifactGeneration) ?? 0,
    framework: parseFramework(rec.framework),
    language: optionalString(rec, 'language'),
    adaptMode: optionalString(rec, 'adaptMode') === 'project' ? 'project' : 'standalone',
    ...(targetPackage !== undefined && targetPackage !== '' ? { targetPackage } : {}),
    ...(packageManager !== undefined && packageManager !== '' ? { packageManager } : {}),
    ...(styling !== undefined && styling !== '' ? { styling } : {}),
    source: parseDesignSource(rec.source),
    createdAt: readNumber(rec.createdAt) ?? 0,
    updatedAt: readNumber(rec.updatedAt) ?? 0,
  };
}

function parseConfirmedInfo(raw: unknown): DesignConfirmedInfo | null {
  const rec = asRecord(raw);
  if (!rec) {
    return null;
  }
  const schemeId = readString(rec.schemeId) ?? '';
  const revision = readNumber(rec.revision);
  if (schemeId === '' || revision === undefined || revision < 1) {
    return null;
  }
  return {
    schemeId,
    name: readString(rec.name) ?? schemeId,
    revision: Math.floor(revision),
    digest: optionalString(rec, 'digest'),
    confirmedAt: readNumber(rec.confirmedAt) ?? 0,
  };
}

/** 解析 design.confirm / design.confirmed 返回，对应 api.DesignConfirmedInfo。 */
export function parseDesignConfirmedInfo(value: unknown): DesignConfirmedInfo | null {
  return parseConfirmedInfo(value);
}

/** 解析 design.confirmed 返回，对应 api.DesignConfirmedDetail。 */
export function parseDesignConfirmedDetail(value: unknown): DesignConfirmedDetail | null {
  const rec = asRecord(value);
  const info = parseConfirmedInfo(rec);
  if (!rec || !info) {
    return null;
  }
  const pages: string[] = [];
  for (const raw of Array.isArray(rec.pages) ? rec.pages : []) {
    const page = readString(raw);
    if (page !== undefined) {
      pages.push(page);
    }
  }
  return {
    ...info,
    workspacePath: optionalString(rec, 'workspacePath'),
    entry: optionalString(rec, 'entry'),
    pages,
    hasArtifact: readBoolean(rec.hasArtifact) ?? false,
  };
}

/** 解析 design.info 历史详情；缺少 id 时返回 null 由调用方提示格式异常。 */
export function parseDesignHistoryDetail(value: unknown): DesignHistoryDetail | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const base = parseDesignDetailBase(rec);
  if (base.id === '') {
    return null;
  }
  const versions: DesignVersion[] = [];
  for (const raw of Array.isArray(rec.versions) ? rec.versions : []) {
    const item = asRecord(raw);
    if (!item) {
      continue;
    }
    const revision = readNumber(item.revision);
    if (revision === undefined || revision < 1) {
      continue;
    }
    const rawPages = Array.isArray(item.pages) ? item.pages : [];
    const pages: string[] = [];
    for (const page of rawPages) {
      const text = readString(page);
      if (text !== undefined) {
        pages.push(text);
      }
    }
    versions.push({
      revision,
      digest: optionalString(item, 'digest'),
      savedAt: readNumber(item.savedAt) ?? 0,
      entry: optionalString(item, 'entry'),
      pages,
      source: parseDesignSource(item.source),
      hasArtifact: readBoolean(item.hasArtifact) ?? false,
    });
  }
  const schemes: DesignScheme[] = [];
  for (const raw of Array.isArray(rec.schemes) ? rec.schemes : []) {
    const item = asRecord(raw);
    const id = readString(item?.id);
    if (!item || !id) {
      continue;
    }
    const origin = parseDesignSource(item.origin);
    const confirmed = parseConfirmedInfo(item.confirmed);
    schemes.push({
      id,
      name: readString(item.name) ?? id,
      revision: readNumber(item.revision) ?? 0,
      ...(asRecord(item.origin) ? { origin } : {}),
      ...(confirmed ? { confirmed } : {}),
    });
  }
  const detailConfirmed = parseConfirmedInfo(rec.confirmed);
  return { ...base, versions, schemes, ...(detailConfirmed ? { confirmed: detailConfirmed } : {}) };
}

/** 解析 design.snapshot / design.restore / design.fork 返回的稿件详情。 */
export function parseDesignDetail(value: unknown): DesignDetail | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const base = parseDesignDetailBase(rec);
  return base.id === '' ? null : base;
}

export async function designHistory(
  scope: DesignBridgeScope & { id: string },
  options?: { signal?: AbortSignal },
): Promise<DesignHistoryDetail> {
  const raw = await callDesignBridge<unknown>(
    '/history',
    { workspacePath: scope.workspacePath, id: scope.id },
    options?.signal,
  );
  const parsed = parseDesignHistoryDetail(raw);
  if (!parsed) {
    throw new Error('设计稿历史格式异常');
  }
  return parsed;
}

/** 为当前稿保存一次版本快照，需携带调用者最后看到的修订。 */
export async function designSnapshot(
  scope: DesignBridgeScope & { id: string; expectedRevision: number },
  options?: { signal?: AbortSignal },
): Promise<DesignDetail> {
  const raw = await callDesignBridge<unknown>(
    '/snapshot',
    { workspacePath: scope.workspacePath, id: scope.id, expectedRevision: scope.expectedRevision },
    options?.signal,
  );
  const parsed = parseDesignDetail(raw);
  if (!parsed) {
    throw new Error('设计稿快照结果格式异常');
  }
  return parsed;
}

/** 把稿件恢复到指定历史版本（先保存当前变更再形成新修订）。 */
export async function designRestore(
  scope: DesignBridgeScope & { id: string; expectedRevision: number; revision: number },
  options?: { signal?: AbortSignal },
): Promise<DesignDetail> {
  const raw = await callDesignBridge<unknown>(
    '/restore',
    {
      workspacePath: scope.workspacePath,
      id: scope.id,
      expectedRevision: scope.expectedRevision,
      revision: scope.revision,
    },
    options?.signal,
  );
  const parsed = parseDesignDetail(raw);
  if (!parsed) {
    throw new Error('设计稿恢复结果格式异常');
  }
  return parsed;
}

/** 从指定历史版本分叉出独立方案稿件，可指定新显示名。 */
export async function designFork(
  scope: DesignBridgeScope & { id: string; expectedRevision: number; revision: number; name?: string },
  options?: { signal?: AbortSignal },
): Promise<DesignDetail> {
  const raw = await callDesignBridge<unknown>(
    '/fork',
    {
      workspacePath: scope.workspacePath,
      id: scope.id,
      expectedRevision: scope.expectedRevision,
      revision: scope.revision,
      name: scope.name ?? '',
    },
    options?.signal,
  );
  const parsed = parseDesignDetail(raw);
  if (!parsed) {
    throw new Error('设计稿分叉结果格式异常');
  }
  return parsed;
}

/**
 * 把稿件已封存的修订记录为用户确认的不可变定稿（design.confirm）。
 * revision 为 0 时先封存在手改动再确认当前修订；大于 0 时只确认所选已封存修订，需带 expectedRevision 防并发覆盖。
 */
export async function designConfirm(
  scope: DesignBridgeScope & { id: string; expectedRevision: number; revision?: number },
  options?: { signal?: AbortSignal },
): Promise<DesignConfirmedInfo> {
  const raw = await rpc<Record<string, unknown>, unknown>(
    'design.confirm',
    {
      workspacePath: scope.workspacePath,
      id: scope.id,
      expectedRevision: scope.expectedRevision,
      revision: scope.revision ?? 0,
    },
    options,
  );
  const parsed = parseDesignConfirmedInfo(raw);
  if (!parsed) {
    throw new Error('设计稿确认结果格式异常');
  }
  return parsed;
}

/** 按方案读取当前已确认的不可变定稿修订；未确认或快照缺失时返回 not found，不回退到最新稿。 */
export async function designConfirmed(
  scope: DesignBridgeScope & { id: string },
  options?: { signal?: AbortSignal },
): Promise<DesignConfirmedDetail> {
  const raw = await rpc<Record<string, unknown>, unknown>(
    'design.confirmed',
    { workspacePath: scope.workspacePath, id: scope.id },
    options,
  );
  const parsed = parseDesignConfirmedDetail(raw);
  if (!parsed) {
    throw new Error('读取已确认定稿结果格式异常');
  }
  return parsed;
}

/** 取消稿件当前的定稿确认；不影响已保存的历史快照，原本未确认时也视为成功。 */
export interface DesignUnconfirmResult {
  schemeId: string;
  wasConfirmed: boolean;
}

export async function designUnconfirm(
  scope: DesignBridgeScope & { id: string },
  options?: { signal?: AbortSignal },
): Promise<DesignUnconfirmResult> {
  const raw = await rpc<Record<string, unknown>, unknown>(
    'design.unconfirm',
    { workspacePath: scope.workspacePath, id: scope.id },
    options,
  );
  const rec = asRecord(raw);
  return {
    schemeId: readString(rec?.schemeId) ?? scope.id,
    wasConfirmed: readBoolean(rec?.wasConfirmed) ?? false,
  };
}

/** design.confirm / design.confirmed / design.unconfirm 的 RPC 名，与 internal/api/design_history.go 对齐。 */
export const RPC_DESIGN_CONFIRM = 'design.confirm' as const;
export const RPC_DESIGN_CONFIRMED = 'design.confirmed' as const;
export const RPC_DESIGN_UNCONFIRM = 'design.unconfirm' as const;
