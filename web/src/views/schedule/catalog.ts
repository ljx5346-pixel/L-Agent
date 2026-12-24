/**
 * 定时任务目录数据源：全量读取、乐观删除、事件失效与共享动作。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/catalog-source.ts、
 * clear-ended.ts、DeleteToast.tsx 与 index.ts 的宿主接线
 * （MIT License, Copyright (c) 2026 DeepSeek）。
 *
 * 数据源在模块级只有一个实例：管理页（S10）与会话任务页签（S11）读同一份记录，
 * 任一处的创建、删除与刷新都会同时更新另一处。事件订阅走桌面桥接的 /api/events，
 * 因此本视图不依赖上层转发即可在任务变化后自动刷新。
 */
import { useSyncExternalStore } from 'react';
import {
  SCHEDULE_ERR_INPUT_INVALID,
  SCHEDULE_TOPIC_CHANGED,
  ScheduleRequestError,
  scheduleCatalog,
  scheduleCreate,
  scheduleDeleteInactive,
  scheduleDeliveryLimits,
  scheduleEdit,
  scheduleRun,
  type ScheduleCatalogEntry,
  type ScheduleCreateRequest,
  type ScheduleEditRequest,
} from '../../api/schedule';
import { subscribeTopic } from '../../api/client';
import { TOPIC_BRIDGE_RECONNECTED } from '../../api/types';

/** 单次删除的落定结果；`pending` 表示同一条任务已在删除中。 */
export type CatalogDeleteOutcome = 'deleted' | 'failed' | 'pending';

/** 目录查询与变更状态，供目录组件订阅。 */
export interface CatalogSnapshot {
  readonly records: readonly ScheduleCatalogEntry[];
  readonly status: 'loading' | 'ready' | 'error';
  /** 正在删除的任务标识。 */
  readonly deleting: readonly string[];
  /** 是否已有一次权威读取成功过，用于区分首次加载与刷新。 */
  readonly settled: boolean;
  /** 已发出的读取请求计数；调用方用它要求一次比自己所见的更新的读取。 */
  readonly readRequest: number;
  /** 当前记录所来自的读取请求序号；读取失败时保持不变。 */
  readonly readSettled: number;
}

/** 保存任务时的失败原因，对应原版 HostEditFailure。 */
export type HostEditFailure = 'host.saveError' | 'host.conflict' | 'host.notFuture' | 'host.invalidRule' | 'detail.missing';

/** 立即执行时的失败原因，对应原版 HostRunFailure。 */
export type HostRunFailure = 'host.runError' | 'host.executionPending' | 'detail.missing';

/** 新建任务的结果：成功返回条目，失败保留原因。 */
export type TaskCreateOutcome =
  | { readonly created: ScheduleCatalogEntry }
  | { readonly failed: 'host.createError' | 'host.notFuture' | 'host.invalidRule' };

/** 批量清除已结束任务的结果。 */
export type ClearEndedOutcome =
  | { readonly cleared: true; readonly count: number }
  | { readonly cleared: false };

const INITIAL: CatalogSnapshot = {
  records: [],
  status: 'loading',
  deleting: [],
  settled: false,
  readRequest: 0,
  readSettled: 0,
};

let snapshot: CatalogSnapshot = INITIAL;
const listeners = new Set<() => void>();
let disposers: readonly (() => void)[] = [];
let epoch = 0;
let lifecycle = 0;
let batching = false;
let inFlight: Promise<void> | undefined;
let inFlightRequest = 0;
// 页面级删除提示的唯一接收方；未挂载管理页时为空，结果仍由调用方处理。
let deleteReporter: ((outcome: CatalogDeleteOutcome) => void) | null = null;

function publish(next: CatalogSnapshot): void {
  snapshot = next;
  for (const listener of listeners) {
    listener();
  }
}

async function read(request: number, current: number): Promise<void> {
  let records: ScheduleCatalogEntry[];
  try {
    records = await scheduleCatalog();
  } catch {
    // 传输异常与宿主失败走同一条可见的重试路径。
    if (current === epoch) {
      publish({ ...snapshot, status: 'error' });
    }
    return;
  }
  if (current !== epoch) {
    return;
  }
  publish({ ...snapshot, records, status: 'ready', settled: true, readSettled: request });
}

/**
 * 请求一次权威读取；同一提交内的多次请求共享一次读取，直到有更新的一次发起。
 * @param supersede - 为 true 时不共享在途读取，直接发起新读取。
 * @param since - 调用方已见的请求序号；在途读取必须比它更新才会被共享。
 * @returns 读取落定后兑现的 Promise。
 */
function refresh(supersede = false, since = 0): Promise<void> {
  const request = snapshot.readRequest + 1;
  publish({ ...snapshot, status: 'loading', readRequest: request });
  if (!supersede && batching && inFlight !== undefined && inFlightRequest > since) {
    return inFlight;
  }
  if (!batching) {
    batching = true;
    void Promise.resolve().then(() => { batching = false; });
  }
  const current = ++epoch;
  const pending = read(request, current);
  inFlightRequest = request;
  inFlight = pending;
  // 只有本次读取可以清理句柄：更新的请求可能已替换它，而那个句柄仍需可共享。
  void pending.finally(() => {
    if (inFlight === pending) {
      inFlight = undefined;
    }
  });
  return pending;
}

function invalidate(): void {
  void refresh(true);
}

/** 在删除流程中把页面级提示回调登记为当前实现。 */
export function setDeleteReporter(reporter: ((outcome: CatalogDeleteOutcome) => void) | null): void {
  deleteReporter = reporter;
}

function reportDeleteOutcome(outcome: CatalogDeleteOutcome): void {
  deleteReporter?.(outcome);
}

/**
 * 删除一条任务，并在宿主确认后重新读取目录。
 * @param id - 任务标识。
 * @returns `deleted`、`failed`，或同一条任务已在删除中的 `pending`。
 */
export async function deleteTask(id: string): Promise<CatalogDeleteOutcome> {
  if (snapshot.deleting.includes(id)) {
    return 'pending';
  }
  const started = lifecycle;
  publish({ ...snapshot, deleting: [...snapshot.deleting, id] });
  let ok = false;
  try {
    await scheduleEdit({ id, action: 'delete' });
    ok = true;
  } catch {
    // 请求被拒绝不足以断言持久记录已改变。
    if (started === lifecycle) {
      publish({ ...snapshot, deleting: snapshot.deleting.filter((value) => value !== id) });
    }
    reportDeleteOutcome('failed');
    return 'failed';
  }
  if (started !== lifecycle) {
    reportDeleteOutcome(ok ? 'deleted' : 'failed');
    return ok ? 'deleted' : 'failed';
  }
  publish({ ...snapshot, deleting: snapshot.deleting.filter((value) => value !== id) });
  // 删除已改变权威状态，因此确认后重新读取，而不是复用此前发出的读取。
  await refresh(true);
  reportDeleteOutcome('deleted');
  return 'deleted';
}

/**
 * 要求一次比调用方所见更新的目录读取。
 * @param since - 调用方已见的请求序号，缺省为 0 表示共享任意在途读取。
 * @returns 读取落定后兑现的 Promise。
 */
export function retryCatalog(since = 0): Promise<void> {
  return refresh(false, since);
}

/**
 * 保留宿主已确认的创建结果，直到下一次成功的目录读取。
 * @param record - 新建任务。
 */
export function retainCreated(record: ScheduleCatalogEntry): void {
  // 创建之前发出的读取不能覆盖其已确认的结果。
  epoch += 1;
  if (!snapshot.records.some((item) => item.id === record.id)) {
    publish({ ...snapshot, records: [...snapshot.records, record] });
  }
}

function inputFailureOf(error: unknown): 'host.notFuture' | 'host.invalidRule' | undefined {
  if (!(error instanceof ScheduleRequestError) || error.code !== SCHEDULE_ERR_INPUT_INVALID) {
    return undefined;
  }
  if (error.inputCode === 'not_future') {
    return 'host.notFuture';
  }
  return error.inputCode === 'invalid_rule' ? 'host.invalidRule' : undefined;
}

/**
 * 保存一次编辑并刷新目录。
 * @param request - 任务、变更与起始修订。
 * @returns `saved`，或未能生效的原因。
 */
export async function editTask(request: ScheduleEditRequest): Promise<'saved' | { readonly failed: HostEditFailure }> {
  let outcome;
  try {
    outcome = await scheduleEdit(request);
  } catch (error) {
    return { failed: inputFailureOf(error) ?? 'host.saveError' };
  }
  await refresh(true);
  if (outcome.kind === 'entry') {
    return 'saved';
  }
  return { failed: outcome.kind === 'conflict' ? 'host.conflict' : 'detail.missing' };
}

/**
 * 立即执行一次任务并刷新目录。
 * @param id - 任务标识。
 * @returns `queued`，或未能入队的原因。
 */
export async function runTask(id: string): Promise<'queued' | { readonly failed: HostRunFailure }> {
  let outcome;
  try {
    outcome = await scheduleRun(id);
  } catch {
    return { failed: 'host.runError' };
  }
  await refresh(true);
  if (outcome.kind === 'entry') {
    return 'queued';
  }
  return { failed: outcome.kind === 'pending' ? 'host.executionPending' : 'detail.missing' };
}

/**
 * 直接经宿主创建任务，不发起模型请求。
 * @param request - 创建入参。
 * @returns 新建的条目，或失败原因。
 */
export async function createTask(request: ScheduleCreateRequest): Promise<TaskCreateOutcome> {
  let entry: ScheduleCatalogEntry;
  try {
    entry = await scheduleCreate(request);
  } catch (error) {
    return { failed: inputFailureOf(error) ?? 'host.createError' };
  }
  retainCreated(entry);
  await refresh(true);
  return { created: entry };
}

/**
 * 读取当前生效的新建会话最小投递间隔。
 * @returns 秒数；读取失败返回 undefined。
 */
export async function loadNewSessionInterval(): Promise<number | undefined> {
  try {
    return await scheduleDeliveryLimits();
  } catch {
    return undefined;
  }
}

/**
 * 删除全部已结束任务并回读目录；删除目标由宿主决定，不依赖界面上的行快照。
 * @returns 清除结果与宿主实际删除的条数。
 */
export async function clearEndedTasks(): Promise<ClearEndedOutcome> {
  let count: number;
  try {
    count = await scheduleDeleteInactive();
  } catch {
    // 请求被拒绝不足以断言哪些行已改变。
    return { cleared: false };
  }
  await refresh(true);
  return { cleared: true, count };
}

function subscribeCatalog(listener: () => void): () => void {
  listeners.add(listener);
  if (listeners.size === 1) {
    lifecycle += 1;
    // 任务变化与桥接重连都让目录失效；事件流由桌面桥接推送，无需上层转发。
    const unsubscribeChanged = subscribeTopic(SCHEDULE_TOPIC_CHANGED, () => { invalidate(); });
    const unsubscribeReconnect = subscribeTopic(TOPIC_BRIDGE_RECONNECTED, () => { invalidate(); });
    disposers = [unsubscribeChanged, unsubscribeReconnect];
    invalidate();
  }
  return () => {
    listeners.delete(listener);
    if (listeners.size !== 0) {
      return;
    }
    for (const dispose of disposers) {
      dispose();
    }
    disposers = [];
    epoch += 1;
    lifecycle += 1;
    snapshot = { ...snapshot, deleting: [] };
  };
}

function getSnapshot(): CatalogSnapshot {
  return snapshot;
}

/** 读取共享目录状态；组件只订阅，不持有第二份事实源。 */
export function useScheduleCatalog(): CatalogSnapshot {
  return useSyncExternalStore(subscribeCatalog, getSnapshot, getSnapshot);
}

/** 供测试或调试读取当前快照，不触发订阅。 */
export function peekCatalog(): CatalogSnapshot {
  return snapshot;
}
