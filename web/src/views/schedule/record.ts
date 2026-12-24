/**
 * 定时任务目录的共享词汇：下次运行时刻、关联会话与 RRULE 字段读取。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/task-record.ts
 * （MIT License, Copyright (c) 2026 DeepSeek）。
 */
import type { ScheduleCatalogEntry, ScheduleStatus } from '../../api/schedule';

/** 任务的关联会话标识：复用目标给出目标会话，每次新建目标给出最近一次投递会话。 */
export function taskSessionId(
  task: Pick<ScheduleCatalogEntry, 'target' | 'lastDelivery'>,
): string | undefined {
  if (task.target.kind === 'new') {
    return task.lastDelivery?.targetSessionId;
  }
  if (task.target.kind === 'session') {
    return task.target.sessionId;
  }
  // new_once 的 sessionId 是创建时预留的目标会话。
  return task.target.sessionId ?? task.lastDelivery?.targetSessionId;
}

/** 任务是否涉及某个会话，供会话侧入口判断是否展示该任务。 */
export function taskInvolvesSession(task: ScheduleCatalogEntry, sessionId: string): boolean {
  return task.involvedSessionIds.includes(sessionId) || taskSessionId(task) === sessionId;
}

/** 任务最早可投递时刻：计划时刻与最小投递间隔下界中的较晚者，不改变存储的规则。 */
export function taskNextRunAt(
  task: Pick<ScheduleCatalogEntry, 'scheduledAt' | 'deliveryFloorEndsAt'>,
): string {
  return task.deliveryFloorEndsAt !== undefined
    && Date.parse(task.deliveryFloorEndsAt) > Date.parse(task.scheduledAt)
    ? task.deliveryFloorEndsAt
    : task.scheduledAt;
}

/**
 * 读取 RRULE 文本里 RRULE 内容行的字段。
 * @param rrule - 宿主已校验的重复规则文本。
 * @returns 字段名到字段值的映射。
 */
export function ruleFields(rrule: string): ReadonlyMap<string, string> {
  const line = /^RRULE:(.+)$/m.exec(rrule)?.[1] ?? '';
  return new Map(line.split(';').map((field) => {
    const separator = field.indexOf('=');
    return separator < 0
      ? [field, ''] as [string, string]
      : [field.slice(0, separator), field.slice(separator + 1)] as [string, string];
  }));
}

/** 表单可回填的重复方式；无法往返表单的规则保持自定义。 */
export type HostFrequencyKind = 'once' | 'minutely' | 'hourly' | 'daily' | 'weekly' | 'monthly' | 'custom';

/**
 * 判断一条 RRULE 规则能否由引导式控件还原。
 * @param rrule - 宿主保存的重复规则文本。
 * @returns 对应的引导式选项，或 custom。
 */
export function hostFrequencyKind(rrule: string): HostFrequencyKind {
  const anchor = /^DTSTART(?:;TZID=[^:]+)?:\d{8}T\d{4}(\d{2})Z?$/m.exec(rrule);
  if (anchor === null) {
    return 'custom';
  }
  const fields = ruleFields(rrule);
  const freq = fields.get('FREQ');
  if (fields.get('COUNT') === '1' && fields.size === 2 && freq === 'DAILY') {
    return 'once';
  }
  if (fields.has('COUNT') || fields.has('UNTIL') || fields.has('BYSECOND')) {
    return 'custom';
  }
  const keys = [...fields.keys()];
  const allowed = (names: readonly string[]): boolean => keys.every((key) => names.includes(key));
  if (freq === 'MINUTELY' && allowed(['FREQ', 'INTERVAL'])) {
    return 'minutely';
  }
  if (freq === 'HOURLY' && allowed(['FREQ', 'INTERVAL'])) {
    return 'hourly';
  }
  if (freq === 'DAILY' && anchor[1] === '00'
    && allowed(['FREQ', 'INTERVAL', 'BYHOUR', 'BYMINUTE', 'BYSETPOS'])
    && ((!fields.has('BYHOUR') && !fields.has('BYMINUTE') && !fields.has('BYSETPOS'))
      || (/^\d{1,2}$/.test(fields.get('BYHOUR') ?? '') && /^\d{1,2}$/.test(fields.get('BYMINUTE') ?? '')
        && (!fields.has('BYSETPOS') || fields.get('BYSETPOS') === '1')))) {
    return 'daily';
  }
  if (freq === 'WEEKLY' && allowed(['FREQ', 'INTERVAL', 'BYDAY'])
    && (fields.get('BYDAY') ?? '').split(',').every((day) => /^(MO|TU|WE|TH|FR|SA|SU)$/.test(day))) {
    return 'weekly';
  }
  if (freq === 'MONTHLY' && allowed(['FREQ', 'INTERVAL', 'BYMONTHDAY', 'BYSETPOS'])
    && fields.get('BYSETPOS') === '1' && /^\d{1,2},-1$/.test(fields.get('BYMONTHDAY') ?? '')) {
    return 'monthly';
  }
  return 'custom';
}

/** 任务状态在筛选器与行元数据里的取值集合。 */
export const TASK_STATUSES: readonly ScheduleStatus[] = ['active', 'paused', 'ended'];
