import {
  SESSION_STATUS_CANCELLED,
  SESSION_STATUS_DONE,
  SESSION_STATUS_FAILED,
  SESSION_STATUS_RUNNING,
  SESSION_STATUS_WAITING_APPROVAL,
  SESSION_STATUS_WAITING_INPUT,
  type SessionMeta,
} from '../api/types';
import { parseSessionMeta, readArray } from '../api/parse';
import type { StatusKind } from '../components';
import type { ScheduleCatalogEntry } from '../api/schedule';
import { taskInvolvesSession, taskNextRunAt } from './schedule';
import type { CatalogSnapshot } from './schedule';

export function parseSessionList(items: unknown): SessionMeta[] {
  return (readArray(items) ?? []).map(parseSessionMeta)
    .filter((item): item is SessionMeta => item !== null)
    .sort((a, b) => b.updatedAt - a.updatedAt);
}

export function hasSessionContent(item: SessionMeta): boolean {
  return (item.title.trim() !== '' && item.title.trim() !== item.id) ||
    item.inputTokens > 0 || item.outputTokens > 0;
}

export function upsertSession(list: SessionMeta[], meta: SessionMeta): SessionMeta[] {
  const rest = list.filter((item) => item.id !== meta.id);
  return [...rest, meta].sort((a, b) => b.updatedAt - a.updatedAt);
}

export function statusKindOf(status: string | undefined): StatusKind {
  switch (status) {
    case SESSION_STATUS_RUNNING:
      return 'running';
    case SESSION_STATUS_WAITING_APPROVAL:
    case SESSION_STATUS_WAITING_INPUT:
      return 'waiting';
    case SESSION_STATUS_DONE:
      return 'done';
    case SESSION_STATUS_FAILED:
      return 'failed';
    case SESSION_STATUS_CANCELLED:
      return 'paused';
    default:
      return 'todo';
  }
}

/**
 * 一个会话在共享目录里的已开启定时任务，供会话行标记与悬停提示共用。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/session-schedule-state.ts
 * （MIT License, Copyright (c) 2026 DeepSeek）。目录返回宿主全部任务，这里只保留指向
 * 或涉及该会话且状态为 active 的任务；尚未成功读取过一次的目录不算存在活动任务。
 */
export interface SessionScheduleFacts {
  /** 该会话是否至少有一个已开启的定时任务。 */
  readonly hasActive: boolean;
  /** 该会话的已开启任务，保持目录顺序；没有活动任务时为空数组。 */
  readonly records: readonly ScheduleCatalogEntry[];
}

const NO_SCHEDULE_RECORDS: readonly ScheduleCatalogEntry[] = [];

/**
 * 从共享目录投影出某个会话的已开启定时任务。
 * @param snapshot - 共享定时任务目录快照。
 * @param sessionId - 目标会话标识；为空串时不匹配任何任务。
 * @returns 该会话的活动任务事实。
 */
export function selectSessionScheduleFacts(
  snapshot: CatalogSnapshot,
  sessionId: string,
): SessionScheduleFacts {
  if (!snapshot.settled || sessionId === '') {
    return { hasActive: false, records: NO_SCHEDULE_RECORDS };
  }
  const records = snapshot.records.filter(
    (record) => taskInvolvesSession(record, sessionId) && record.status === 'active',
  );
  return { hasActive: records.length > 0, records };
}

/**
 * 按下次运行时刻排序：已到期的排在前，其余按时间升序，相同时保持原顺序。
 * 移植自 DSH packages/client/ui-schedule/src/client/schedule-format.ts 的 orderScheduleRecords。
 * @param records - 待排序任务，不修改入参。
 * @param now - 当前时刻（毫秒）。
 * @returns 排序后的新数组。
 */
export function orderSessionScheduleRecords(
  records: readonly ScheduleCatalogEntry[],
  now: number,
): ScheduleCatalogEntry[] {
  return records
    .map((record, index) => ({ record, index }))
    .sort((left, right) => {
      const leftTime = Date.parse(taskNextRunAt(left.record));
      const rightTime = Date.parse(taskNextRunAt(right.record));
      const leftOverdue = leftTime <= now;
      const rightOverdue = rightTime <= now;
      if (leftOverdue !== rightOverdue) {
        return Number(rightOverdue) - Number(leftOverdue);
      }
      return leftTime - rightTime || left.index - right.index;
    })
    .map(({ record }) => record);
}
