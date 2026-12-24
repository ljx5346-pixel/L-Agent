/**
 * 定时任务前端数据层：RPC 调用、响应归一化与错误分类。
 *
 * 移植自 DeepSeek Harness（DSH）packages/schedule/schedule/src/types.ts 与
 * packages/schedule/schedule/src/delivery-history.ts（MIT License, Copyright (c) 2026 DeepSeek）。
 * RPC 方法名、入参与返回结构对齐 internal/api/schedule.go；请求经 client.ts 既有 rpc() 发出。
 *
 * 说明：本地桥接（internal/desktop/bridge.go）的 rpcHTTPError 保留了 data，但 client.ts 的
 * RpcClientError 只携带 code 与 message，schedule/input-invalid 的 data.code 因此取不到。
 * 这里按原版 inputCorrection 的唯一必要分支（not_future 与其余规则错误）用 message 关键字分类，
 * 与 internal/schedule/rules 中 not_future 的文案（"…strictly in the future." /
 * "This task has no future occurrence. Set a future schedule before resuming it."）一致。
 */
import { RpcClientError, rpc } from './client';
import { asRecord, readArray, readBoolean, readNumber, readString } from './parse';

export const SCHEDULE_ENDPOINTS = {
  deliveryLimits: 'schedule.deliveryLimits',
  create: 'schedule.create',
  list: 'schedule.list',
  catalog: 'schedule.catalog',
  view: 'schedule.view',
  history: 'schedule.history',
  run: 'schedule.run',
  deleteInactive: 'schedule.deleteInactive',
  edit: 'schedule.edit',
  targets: 'schedule.targets',
} as const;

/** 定时任务事件主题，对应 api.TopicScheduleChanged。 */
export const SCHEDULE_TOPIC_CHANGED = 'schedule.changed';

/** 与 internal/api/schedule.go 对齐的错误码。 */
export const SCHEDULE_ERR_INPUT_INVALID = -32080;
export const SCHEDULE_ERR_TARGET_ARCHIVED = -32081;

/** 非变更性查询或拒绝结果码。 */
export const SCHEDULE_CODE_NOT_FOUND = 'schedule_not_found';
export const SCHEDULE_CODE_CONFLICT = 'schedule_conflict';
export const SCHEDULE_CODE_EXECUTION_PENDING = 'schedule_execution_pending';
export const SCHEDULE_CODE_CURSOR_NOT_FOUND = 'delivery_cursor_not_found';

export type ScheduleKind = 'after' | 'at' | 'every' | 'daily' | 'weekly' | 'cron' | 'rrule';
export type ScheduleStatus = 'active' | 'paused' | 'ended';
export type ScheduleTargetKind = 'session' | 'new_once' | 'new';

/** 新建会话目标的可选创建参数；省略的字段由宿主取默认值。 */
export interface ScheduleSessionCreateSpec {
  cwd?: string;
  agentPreset?: string;
}

/** 任务落盘后的投递目标；宿主以扁平结构输出，new_once 同时带保留的 sessionId。 */
export interface ScheduleTarget {
  kind: ScheduleTargetKind | (string & {});
  sessionId?: string;
  create?: ScheduleSessionCreateSpec;
}

/** 创建与编辑请求中的投递目标入参。 */
export type ScheduleTargetRequest =
  | { kind: 'session'; sessionId: string }
  | { kind: 'new_once'; create?: ScheduleSessionCreateSpec }
  | { kind: 'new'; create?: ScheduleSessionCreateSpec };

/** 单次已确认的收件箱投递回执。 */
export interface ScheduleDeliveryReceipt {
  scheduledAt: string;
  deliveredAt: string;
  messageId: string;
  targetSessionId: string;
}

/** 投递历史中的单条记录，附带发送时提示词快照。 */
export interface ScheduleDeliveryRecord extends ScheduleDeliveryReceipt {
  prompt?: string;
}

/** 投递历史保留窗口配置。 */
export interface ScheduleDeliveryRetention {
  days: number;
  records: number;
}

/** 面向桌面端的扁平定时任务视图，字段对齐 api.ScheduleCatalogEntry。 */
export interface ScheduleCatalogEntry {
  id: string;
  kind: ScheduleKind;
  title: string;
  prompt: string;
  afterSeconds?: number;
  everySeconds?: number;
  time?: string;
  timeZone?: string;
  weekdays?: number[];
  expression?: string;
  rrule?: string;
  scheduledAt: string;
  target: ScheduleTarget;
  involvedSessionIds: string[];
  status: ScheduleStatus;
  createdAt?: string;
  updatedAt?: string;
  executionActive?: boolean;
  deliveryFloorEndsAt?: string;
  lastDelivery?: ScheduleDeliveryReceipt;
}

export interface ScheduleDailyInput {
  time: string;
  time_zone: string;
}

export interface ScheduleWeeklyInput {
  time: string;
  time_zone: string;
  weekdays: number[];
}

export interface ScheduleCronInput {
  expression: string;
  time_zone: string;
}

export interface ScheduleLocalAtInput {
  date: string;
  time: string;
  time_zone: string;
}

export type ScheduleAtInput = string | ScheduleLocalAtInput;

/** 创建与编辑接受的类型化时间规则。 */
export type ScheduleTiming =
  | { kind: 'after'; after_seconds: number }
  | { kind: 'at'; at: ScheduleAtInput }
  | { kind: 'every'; every_seconds: number }
  | { kind: 'daily'; daily: ScheduleDailyInput }
  | { kind: 'weekly'; weekly: ScheduleWeeklyInput }
  | { kind: 'cron'; cron: ScheduleCronInput }
  | { kind: 'rrule'; rrule: string };

export interface ScheduleCreateRequest {
  title: string;
  prompt: string;
  timing: ScheduleTiming;
  target?: ScheduleTargetRequest;
}

/** 原子更新的可选字段集合；省略的字段保持存储值。 */
export interface SchedulePatch {
  title?: string;
  prompt?: string;
  timing?: ScheduleTiming;
  target?: ScheduleTargetRequest;
  active?: boolean;
}

/** 编辑请求：更新携带补丁，删除不带补丁；expectedUpdatedAt 为 null 表示显式空修订。 */
export interface ScheduleEditRequest {
  id: string;
  action: 'update' | 'delete';
  patch?: SchedulePatch;
  expectedUpdatedAt?: string | null;
}

export interface ScheduleDeliveryHistoryRequest {
  id: string;
  limit: number;
  before?: string;
}

export interface ScheduleDeliveryHistoryPage {
  id: string;
  records: ScheduleDeliveryRecord[];
  earlierRecordsUnavailable: boolean;
  earlierRecordsPruned: boolean;
  retention: ScheduleDeliveryRetention;
  nextBefore?: string;
}

export interface ScheduleListResult {
  items: ScheduleCatalogEntry[];
  shown: number;
  total: number;
  limit: number;
  offset: number;
}

export interface ScheduleTargetSessionInfo {
  id: string;
  workspacePath: string;
  title: string;
  mode: string;
  status: string;
  updatedAt: number;
}

export interface ScheduleTargetsResult {
  canCreateSession: boolean;
  sessions: ScheduleTargetSessionInfo[];
}

/** 查询结果：命中时给出条目，未找到或游标失效时给出 code。 */
export type ScheduleViewOutcome =
  | { kind: 'entry'; entry: ScheduleCatalogEntry }
  | { kind: 'miss'; id: string; code: string };

export type ScheduleHistoryOutcome =
  | { kind: 'page'; page: ScheduleDeliveryHistoryPage }
  | { kind: 'miss'; id: string; code: string };

export type ScheduleRunOutcome =
  | { kind: 'entry'; entry: ScheduleCatalogEntry }
  | { kind: 'pending'; id: string }
  | { kind: 'miss'; id: string };

export type ScheduleEditOutcome =
  | { kind: 'entry'; entry: ScheduleCatalogEntry }
  | { kind: 'deleted'; id: string }
  | { kind: 'conflict'; id: string }
  | { kind: 'missing'; id: string };

/** 输入错误分类；与原版 inputCorrection 的映射一致。 */
export type ScheduleInputCode = 'not_future' | 'invalid_rule' | 'other';

/** 定时任务 RPC 失败；transport 表示未拿到宿主应答。 */
export class ScheduleRequestError extends Error {
  readonly code: number;
  readonly inputCode: ScheduleInputCode;
  readonly httpStatus?: number;

  constructor(code: number, message: string, inputCode: ScheduleInputCode, httpStatus?: number) {
    super(message);
    this.name = 'ScheduleRequestError';
    this.code = code;
    this.inputCode = inputCode;
    this.httpStatus = httpStatus;
  }
}

function optionalString(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined;
}

function nonEmptyString(value: unknown): string | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined;
}

function classifyInput(message: string): ScheduleInputCode {
  if (/future/i.test(message)) {
    return 'not_future';
  }
  // invalid_prompt / subagent_session / internal_error 在原版回落到保存失败提示。
  if (/prompt|title|subagent|internal/i.test(message)) {
    return 'other';
  }
  return 'invalid_rule';
}

function toRequestError(cause: unknown): unknown {
  if (cause instanceof ScheduleRequestError) {
    return cause;
  }
  if (cause instanceof RpcClientError) {
    const inputCode = cause.code === SCHEDULE_ERR_INPUT_INVALID ? classifyInput(cause.message) : 'other';
    return new ScheduleRequestError(cause.code, cause.message, inputCode, cause.httpStatus);
  }
  return cause;
}

async function invoke<P extends object, R>(endpoint: string, payload: P, signal?: AbortSignal): Promise<R> {
  try {
    return await rpc<P, R>(endpoint, payload, signal ? { signal } : undefined);
  } catch (cause) {
    throw toRequestError(cause);
  }
}

function parseCreateSpec(value: unknown): ScheduleSessionCreateSpec | undefined {
  const record = asRecord(value);
  if (!record) {
    return undefined;
  }
  const spec: ScheduleSessionCreateSpec = {};
  const cwd = optionalString(record.cwd);
  if (cwd !== undefined) {
    spec.cwd = cwd;
  }
  const agentPreset = optionalString(record.agentPreset);
  if (agentPreset !== undefined) {
    spec.agentPreset = agentPreset;
  }
  return spec;
}

function parseTarget(value: unknown): ScheduleTarget | null {
  const record = asRecord(value);
  const kind = readString(record?.kind);
  if (!record || kind === undefined) {
    return null;
  }
  const target: ScheduleTarget = { kind };
  const sessionId = optionalString(record.sessionId);
  if (sessionId !== undefined) {
    target.sessionId = sessionId;
  }
  const create = parseCreateSpec(record.create);
  if (create !== undefined) {
    target.create = create;
  }
  return target;
}

function parseReceipt(value: unknown): ScheduleDeliveryReceipt | undefined {
  const record = asRecord(value);
  if (!record) {
    return undefined;
  }
  const scheduledAt = readString(record.scheduledAt);
  const deliveredAt = readString(record.deliveredAt);
  const messageId = readString(record.messageId);
  const targetSessionId = readString(record.targetSessionId);
  if (scheduledAt === undefined || deliveredAt === undefined || messageId === undefined || targetSessionId === undefined) {
    return undefined;
  }
  return { scheduledAt, deliveredAt, messageId, targetSessionId };
}

function parseDeliveryRecord(value: unknown): ScheduleDeliveryRecord | null {
  const receipt = parseReceipt(value);
  if (!receipt) {
    return null;
  }
  const record = asRecord(value);
  const prompt = optionalString(record?.prompt);
  return prompt === undefined ? receipt : { ...receipt, prompt };
}

const SCHEDULE_KINDS: readonly string[] = ['after', 'at', 'every', 'daily', 'weekly', 'cron', 'rrule'];
const SCHEDULE_STATUSES: readonly string[] = ['active', 'paused', 'ended'];

function parseWeekdays(value: unknown): number[] | undefined {
  const items = readArray(value);
  if (!items) {
    return undefined;
  }
  const days = items.filter((item): item is number => typeof item === 'number' && Number.isInteger(item) && item >= 1 && item <= 7);
  return [...new Set(days)].sort((left, right) => left - right);
}

export function parseCatalogEntry(value: unknown): ScheduleCatalogEntry | null {
  const record = asRecord(value);
  if (!record) {
    return null;
  }
  const id = nonEmptyString(record.id);
  const kind = readString(record.kind);
  const title = readString(record.title);
  const prompt = readString(record.prompt);
  const scheduledAt = readString(record.scheduledAt);
  const status = readString(record.status);
  const target = parseTarget(record.target);
  if (
    id === undefined || kind === undefined || !SCHEDULE_KINDS.includes(kind) || title === undefined
    || prompt === undefined || scheduledAt === undefined || status === undefined
    || !SCHEDULE_STATUSES.includes(status) || target === null
  ) {
    return null;
  }
  const entry: ScheduleCatalogEntry = {
    id,
    kind: kind as ScheduleKind,
    title,
    prompt,
    scheduledAt,
    target,
    involvedSessionIds: (readArray(record.involvedSessionIds) ?? []).filter((item): item is string => typeof item === 'string'),
    status: status as ScheduleStatus,
  };
  const afterSeconds = readNumber(record.afterSeconds);
  if (afterSeconds !== undefined) {
    entry.afterSeconds = afterSeconds;
  }
  const everySeconds = readNumber(record.everySeconds);
  if (everySeconds !== undefined) {
    entry.everySeconds = everySeconds;
  }
  const time = optionalString(record.time);
  if (time !== undefined) {
    entry.time = time;
  }
  const timeZone = optionalString(record.timeZone);
  if (timeZone !== undefined) {
    entry.timeZone = timeZone;
  }
  const weekdays = parseWeekdays(record.weekdays);
  if (weekdays !== undefined) {
    entry.weekdays = weekdays;
  }
  const expression = optionalString(record.expression);
  if (expression !== undefined) {
    entry.expression = expression;
  }
  const rrule = optionalString(record.rrule);
  if (rrule !== undefined) {
    entry.rrule = rrule;
  }
  const createdAt = optionalString(record.createdAt);
  if (createdAt !== undefined) {
    entry.createdAt = createdAt;
  }
  const updatedAt = optionalString(record.updatedAt);
  if (updatedAt !== undefined) {
    entry.updatedAt = updatedAt;
  }
  if (readBoolean(record.executionActive) === true) {
    entry.executionActive = true;
  }
  const deliveryFloorEndsAt = nonEmptyString(record.deliveryFloorEndsAt);
  if (deliveryFloorEndsAt !== undefined) {
    entry.deliveryFloorEndsAt = deliveryFloorEndsAt;
  }
  const lastDelivery = parseReceipt(record.lastDelivery);
  if (lastDelivery !== undefined) {
    entry.lastDelivery = lastDelivery;
  }
  return entry;
}

function invalidResponse(endpoint: string): ScheduleRequestError {
  return new ScheduleRequestError(-32603, `定时任务响应格式不符合契约（${endpoint}）`, 'other');
}

function parseCode(value: unknown): string | undefined {
  return nonEmptyString(value);
}

/** 读取全量任务目录，对应 schedule.catalog。 */
export async function scheduleCatalog(signal?: AbortSignal): Promise<ScheduleCatalogEntry[]> {
  const result = await invoke<Record<string, never>, unknown>(SCHEDULE_ENDPOINTS.catalog, {}, signal);
  const items = readArray(asRecord(result)?.items);
  if (!items) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.catalog);
  }
  return items.map(parseCatalogEntry).filter((entry): entry is ScheduleCatalogEntry => entry !== null);
}

/** 读取宿主级分页任务列表，对应 schedule.list。 */
export async function scheduleList(params: { active?: boolean; limit?: number; offset?: number }, signal?: AbortSignal): Promise<ScheduleListResult> {
  const result = await invoke<Record<string, unknown>, unknown>(SCHEDULE_ENDPOINTS.list, { ...params }, signal);
  const record = asRecord(result);
  const items = readArray(record?.items);
  if (!record || !items) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.list);
  }
  return {
    items: items.map(parseCatalogEntry).filter((entry): entry is ScheduleCatalogEntry => entry !== null),
    shown: readNumber(record.shown) ?? items.length,
    total: readNumber(record.total) ?? items.length,
    limit: readNumber(record.limit) ?? 0,
    offset: readNumber(record.offset) ?? 0,
  };
}

/** 读取单个任务，对应 schedule.view；未找到时返回非变更性的 code。 */
export async function scheduleView(id: string, signal?: AbortSignal): Promise<ScheduleViewOutcome> {
  const result = await invoke<{ id: string }, unknown>(SCHEDULE_ENDPOINTS.view, { id }, signal);
  const record = asRecord(result);
  const code = parseCode(record?.code);
  if (record && code !== undefined) {
    return { kind: 'miss', id: readString(record.id) ?? id, code };
  }
  const entry = parseCatalogEntry(result);
  if (!entry) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.view);
  }
  return { kind: 'entry', entry };
}

/** 读取一页最新在前的投递历史，对应 schedule.history。 */
export async function scheduleHistory(request: ScheduleDeliveryHistoryRequest, signal?: AbortSignal): Promise<ScheduleHistoryOutcome> {
  const payload: Record<string, unknown> = { id: request.id, limit: request.limit };
  if (request.before !== undefined) {
    payload.before = request.before;
  }
  const result = await invoke<Record<string, unknown>, unknown>(SCHEDULE_ENDPOINTS.history, payload, signal);
  const record = asRecord(result);
  const code = parseCode(record?.code);
  if (record && code !== undefined) {
    return { kind: 'miss', id: readString(record.id) ?? request.id, code };
  }
  const records = readArray(record?.records);
  if (!record || !records) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.history);
  }
  const retention = asRecord(record.retention);
  const page: ScheduleDeliveryHistoryPage = {
    id: readString(record.id) ?? request.id,
    records: records.map(parseDeliveryRecord).filter((item): item is ScheduleDeliveryRecord => item !== null),
    earlierRecordsUnavailable: readBoolean(record.earlierRecordsUnavailable) === true,
    earlierRecordsPruned: readBoolean(record.earlierRecordsPruned) === true,
    retention: {
      days: readNumber(retention?.days) ?? 0,
      records: readNumber(retention?.records) ?? 0,
    },
  };
  const nextBefore = nonEmptyString(record.nextBefore);
  if (nextBefore !== undefined) {
    page.nextBefore = nextBefore;
  }
  return { kind: 'page', page };
}

/** 创建任务，对应 schedule.create；失败时抛出 ScheduleRequestError。 */
export async function scheduleCreate(request: ScheduleCreateRequest): Promise<ScheduleCatalogEntry> {
  const payload: Record<string, unknown> = {
    title: request.title,
    prompt: request.prompt,
    timing: request.timing,
  };
  if (request.target !== undefined) {
    payload.target = request.target;
  }
  const result = await invoke<Record<string, unknown>, unknown>(SCHEDULE_ENDPOINTS.create, payload);
  const entry = parseCatalogEntry(result);
  if (!entry) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.create);
  }
  return entry;
}

/** 更新或删除任务，对应 schedule.edit。 */
export async function scheduleEdit(request: ScheduleEditRequest): Promise<ScheduleEditOutcome> {
  const payload: Record<string, unknown> = { id: request.id, action: request.action };
  if (request.patch !== undefined) {
    payload.patch = request.patch;
  }
  // 省略表示不比较修订；null 表示显式空修订，与 Go 侧 ScheduleRevisionCheck 的区分一致。
  if (request.expectedUpdatedAt !== undefined) {
    payload.expectedUpdatedAt = request.expectedUpdatedAt;
  }
  const result = await invoke<Record<string, unknown>, unknown>(SCHEDULE_ENDPOINTS.edit, payload);
  const record = asRecord(result);
  if (!record) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.edit);
  }
  if (readBoolean(record.deleted) === true) {
    return { kind: 'deleted', id: readString(record.id) ?? request.id };
  }
  const code = parseCode(record.code);
  if (code !== undefined) {
    const id = readString(record.id) ?? request.id;
    return code === SCHEDULE_CODE_CONFLICT ? { kind: 'conflict', id } : { kind: 'missing', id };
  }
  const entry = parseCatalogEntry(result);
  if (!entry) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.edit);
  }
  return { kind: 'entry', entry };
}

/** 立即执行一次任务，对应 schedule.run。 */
export async function scheduleRun(id: string): Promise<ScheduleRunOutcome> {
  const result = await invoke<{ id: string }, unknown>(SCHEDULE_ENDPOINTS.run, { id });
  const record = asRecord(result);
  if (!record) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.run);
  }
  const code = parseCode(record.code);
  if (code !== undefined) {
    const outcomeId = readString(record.id) ?? id;
    return code === SCHEDULE_CODE_EXECUTION_PENDING ? { kind: 'pending', id: outcomeId } : { kind: 'miss', id: outcomeId };
  }
  const entry = parseCatalogEntry(result);
  if (!entry) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.run);
  }
  return { kind: 'entry', entry };
}

/** 删除全部已结束任务，返回宿主实际删除的条数。 */
export async function scheduleDeleteInactive(): Promise<number> {
  const result = await invoke<Record<string, never>, unknown>(SCHEDULE_ENDPOINTS.deleteInactive, {});
  return readNumber(asRecord(result)?.deleted) ?? 0;
}

/** 读取当前生效的新建会话最小投递间隔（秒）。 */
export async function scheduleDeliveryLimits(signal?: AbortSignal): Promise<number> {
  const result = await invoke<Record<string, never>, unknown>(SCHEDULE_ENDPOINTS.deliveryLimits, {}, signal);
  return readNumber(asRecord(result)?.newSessionIntervalSeconds) ?? 0;
}

function parseTargetSession(value: unknown): ScheduleTargetSessionInfo | null {
  const record = asRecord(value);
  const id = nonEmptyString(record?.id);
  if (!record || id === undefined) {
    return null;
  }
  return {
    id,
    workspacePath: readString(record.workspacePath) ?? '',
    title: readString(record.title) ?? '',
    mode: readString(record.mode) ?? '',
    status: readString(record.status) ?? '',
    updatedAt: readNumber(record.updatedAt) ?? 0,
  };
}

/** 读取可接收定时投递的已有会话与能否新建会话，对应 schedule.targets。 */
export async function scheduleTargets(signal?: AbortSignal): Promise<ScheduleTargetsResult> {
  const result = await invoke<Record<string, never>, unknown>(SCHEDULE_ENDPOINTS.targets, {}, signal);
  const record = asRecord(result);
  if (!record) {
    throw invalidResponse(SCHEDULE_ENDPOINTS.targets);
  }
  const sessions = (readArray(record.sessions) ?? [])
    .map(parseTargetSession)
    .filter((item): item is ScheduleTargetSessionInfo => item !== null);
  return {
    canCreateSession: readBoolean(record.canCreateSession) === true,
    sessions,
  };
}
