/**
 * 引导式与自定义规则编辑器到类型化时间规则的投影。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/editor-timing.ts
 * （MIT License, Copyright (c) 2026 DeepSeek）。
 * 原版用 `Cron.parse` / `RRule.parse` 校验并规范化；本项目在前端保留同一套校验口径，
 * 最终仍以宿主校验结果为准。
 */
import type { ScheduleCatalogEntry, ScheduleTiming } from '../../api/schedule';
import { parseCron } from './cron';
import { hostFrequencyKind, ruleFields } from './record';
import { formatLocalWall, parseLocalCalendar, resolveLocalInstant, wallOf } from './tz';

/** 引导式控件覆盖的周期，外加无损的自定义编辑。 */
export type FrequencyPreset = 'once' | 'minutely' | 'hourly' | 'daily' | 'weekly' | 'monthly' | 'advanced';

/** 决定一条类型化时间规则的可编辑取值。 */
export interface TimingDraft {
  readonly frequency: FrequencyPreset;
  /** 正整数文本；输入非法时保持原文本以便提示。 */
  readonly interval: string;
  /** 所选时区内的本地起始时间 `YYYY-MM-DDTHH:MM:SS`。 */
  readonly start: string;
  readonly timeZone: string;
  /** 自定义模式的规则文本，或存储的原始重复规则。 */
  readonly rrule: string;
  /** 存储的类型化时间规则；自定义模式保留原值，引导式编辑用它锚定到当前周期。 */
  readonly retainedTiming?: ScheduleTiming;
  readonly weekdays: readonly number[];
  /** 每月日期；当月没有该日时在月末运行。 */
  readonly monthDay: number;
  /** 每日时钟时间 `HH:MM`。 */
  readonly dailyTime: string;
}

const WEEKDAY = ['MO', 'TU', 'WE', 'TH', 'FR', 'SA', 'SU'] as const;
const FREQUENCY = {
  minutely: 'MINUTELY', hourly: 'HOURLY', daily: 'DAILY', weekly: 'WEEKLY', monthly: 'MONTHLY',
} as const;

function startInZone(timeZone: string, at: number): string {
  return formatLocalWall(at, timeZone);
}

/**
 * 新任务的初始表单值：一小时后的单次规则。
 * @returns 引导式时间草稿。
 */
export function defaultTiming(): TimingDraft {
  const date = new Date(Date.now() + 60 * 60_000);
  const local = new Date(date.getTime() - date.getTimezoneOffset() * 60_000);
  const start = `${local.toISOString().slice(0, 16)}:00`;
  const day = Number(start.slice(8, 10));
  const weekday = (new Date(`${start.slice(0, 10)}T00:00:00Z`).getUTCDay() + 6) % 7 + 1;
  return {
    frequency: 'once',
    interval: '1',
    start,
    timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone,
    rrule: '',
    weekdays: [weekday],
    monthDay: day,
    dailyTime: start.slice(11, 16),
  };
}

/**
 * 把引导式取值格式化为 DTSTART 与 RRULE 两行内容；自定义模式原样返回。
 * @param draft - 引导式取值或自定义文本。
 * @param intervalFromNow - 为 true 时固定间隔锚定到当前分钟、编辑过的周期性规则锚定到当前周期；
 * 为 false 时保留草稿锚点。
 * @returns RFC 5545 内容行。
 */
export function rruleFromDraft(draft: TimingDraft, intervalFromNow = false): string {
  if (draft.frequency === 'advanced') {
    return draft.rrule;
  }
  const now = Date.now();
  const anchor = intervalFromNow && (draft.frequency === 'minutely' || draft.frequency === 'hourly')
    ? startInZone(draft.timeZone, Math.floor(now / 60_000) * 60_000)
    : draft.start;
  const time = draft.frequency === 'daily' ? `${draft.dailyTime}:00` : anchor.slice(11);
  let start = `${anchor.slice(0, 10)}T${time}`.replace(/[-:]/g, '');
  let rule: string;
  switch (draft.frequency) {
    case 'once':
      rule = 'FREQ=DAILY;COUNT=1';
      break;
    case 'minutely':
    case 'hourly':
      rule = `FREQ=${FREQUENCY[draft.frequency]};INTERVAL=${draft.interval}`;
      break;
    case 'daily':
      rule = `FREQ=DAILY;INTERVAL=${draft.interval};BYHOUR=${Number(draft.dailyTime.slice(0, 2))}`
        + `;BYMINUTE=${Number(draft.dailyTime.slice(3, 5))}`;
      break;
    case 'weekly':
      rule = `FREQ=WEEKLY;INTERVAL=${draft.interval};BYDAY=${draft.weekdays.map((day) => WEEKDAY[day - 1]).join(',')}`;
      break;
    case 'monthly':
      rule = `FREQ=MONTHLY;INTERVAL=${draft.interval};BYMONTHDAY=${draft.monthDay},-1;BYSETPOS=1`;
      break;
    default:
      throw new Error(`Unsupported schedule timing: ${String(draft.frequency)}`);
  }
  if (intervalFromNow && draft.retainedTiming !== undefined
    && draft.frequency !== 'once' && draft.frequency !== 'minutely' && draft.frequency !== 'hourly') {
    const clock = draft.frequency === 'daily'
      ? ''
      : `;BYHOUR=${Number(time.slice(0, 2))};BYMINUTE=${Number(time.slice(3, 5))}`;
    // 把间隔网格锚定到当前周期，使编辑过的时钟时间在本周期内仍可能发生。
    const probe = `DTSTART;TZID=${draft.timeZone}:${startInZone(draft.timeZone, now).replace(/[-:]/g, '')}`
      + `\nRRULE:${rule}${clock};BYSECOND=${Number(time.slice(6, 8))}`;
    const next = firstOccurrenceAfter(probe, now);
    // 调用方会拒绝非法草稿；BYSSECOND 会让探针变成自定义规则，故此处保持原样。
    if (next === undefined) {
      return probe;
    }
    start = startInZone(draft.timeZone, Date.parse(next)).replace(/[-:]/g, '');
  }
  return `DTSTART;TZID=${draft.timeZone}:${start}\nRRULE:${rule}`;
}

/**
 * 计算一条 RRULE 文本在给定时刻之后的首个发生时间。
 * @param rrule - DTSTART 与 RRULE 两行内容。
 * @param after - 下界时刻（毫秒）。
 * @returns 首个严格晚于下界的 UTC 时刻文本，或没有未来发生时返回 undefined。
 */
export function firstOccurrenceAfter(rrule: string, after: number): string | undefined {
  const startMatch = /^DTSTART(?:;TZID=([^:]+))?:(\d{4})(\d{2})(\d{2})T(\d{2})(\d{2})(\d{2})Z?/m.exec(rrule);
  if (startMatch === null) {
    return undefined;
  }
  const timeZone = startMatch[1] ?? 'UTC';
  const fields = ruleFields(rrule);
  const freq = fields.get('FREQ');
  const interval = Number(fields.get('INTERVAL') ?? 1);
  if (!Number.isSafeInteger(interval) || interval < 1) {
    return undefined;
  }
  const dtstartWall = Date.UTC(
    Number(startMatch[2]), Number(startMatch[3]) - 1, Number(startMatch[4]),
    Number(startMatch[5]), Number(startMatch[6]), Number(startMatch[7]),
  );
  const startFields = new Date(dtstartWall);
  const hours = numberList(fields.get('BYHOUR'), startFields.getUTCHours());
  const minutes = numberList(fields.get('BYMINUTE'), startFields.getUTCMinutes());
  const seconds = numberList(fields.get('BYSECOND'), startFields.getUTCSeconds());
  if (hours.length === 0 || minutes.length === 0 || seconds.length === 0) {
    return undefined;
  }
  const second = seconds[0] as number;
  const byDay = fields.get('BYDAY')?.split(',').map((day) => WEEKDAY.indexOf(day as typeof WEEKDAY[number]) + 1)
    .filter((day) => day > 0) ?? [];
  const byMonthDay = fields.get('BYMONTHDAY')?.split(',').map((value) => Number(value)) ?? [];
  const localAfter = wallOf(after, timeZone);
  const startDate = new Date(dtstartWall);
  // 只向前搜索有限天数：引导式规则最长的间隔由表单输入决定，超出窗口时视为没有未来发生。
  const limitDays = freq === 'MONTHLY' ? 366 * 4 : 366 * 8;
  for (let offset = 0; offset <= limitDays; offset += 1) {
    const dayStart = Date.UTC(startDate.getUTCFullYear(), startDate.getUTCMonth(), startDate.getUTCDate() + offset);
    const day = new Date(dayStart);
    if (!matchesDay(freq, interval, startDate, day, byDay, byMonthDay)) {
      continue;
    }
    for (const hour of hours) {
      for (const minute of minutes) {
        const wall = Date.UTC(day.getUTCFullYear(), day.getUTCMonth(), day.getUTCDate(), hour, minute, second);
        if (wall < dtstartWall) {
          continue;
        }
        if (wall <= localAfter) {
          continue;
        }
        const instant = resolveLocalInstant({
          year: day.getUTCFullYear(),
          month: day.getUTCMonth() + 1,
          day: day.getUTCDate(),
          hour,
          minute,
          second,
        }, timeZone);
        if (instant === undefined) {
          continue;
        }
        if (instant > after) {
          return new Date(instant).toISOString();
        }
      }
    }
  }
  return undefined;
}

function numberList(text: string | undefined, fallback: number): number[] {
  if (text === undefined) {
    return [fallback];
  }
  const values = text.split(',').map((item) => Number(item)).filter((value) => Number.isSafeInteger(value));
  return values.length === 0 ? [fallback] : values.sort((left, right) => left - right);
}

function isoWeekdayOf(date: Date): number {
  return (date.getUTCDay() + 6) % 7 + 1;
}

function dayDifference(left: Date, right: Date): number {
  const leftDay = Date.UTC(left.getUTCFullYear(), left.getUTCMonth(), left.getUTCDate());
  const rightDay = Date.UTC(right.getUTCFullYear(), right.getUTCMonth(), right.getUTCDate());
  return Math.round((rightDay - leftDay) / 86_400_000);
}

function weekStartDay(date: Date): Date {
  return new Date(Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate() - (isoWeekdayOf(date) - 1)));
}

function matchesDay(
  freq: string | undefined,
  interval: number,
  start: Date,
  day: Date,
  byDay: readonly number[],
  byMonthDay: readonly number[],
): boolean {
  const diff = dayDifference(start, day);
  if (freq === 'DAILY') {
    return diff % interval === 0;
  }
  if (freq === 'WEEKLY') {
    // 周区间按 WKST=MO 对齐，间隔按整周计算。
    const weeks = Math.round(dayDifference(weekStartDay(start), weekStartDay(day)) / 7);
    if (weeks < 0 || weeks % interval !== 0) {
      return false;
    }
    return byDay.length === 0 || byDay.includes(isoWeekdayOf(day));
  }
  if (freq === 'MONTHLY') {
    const monthDiff = (day.getUTCFullYear() - start.getUTCFullYear()) * 12 + (day.getUTCMonth() - start.getUTCMonth());
    if (monthDiff < 0 || monthDiff % interval !== 0) {
      return false;
    }
    const lastDay = new Date(Date.UTC(day.getUTCFullYear(), day.getUTCMonth() + 1, 0)).getUTCDate();
    const dayOfMonth = day.getUTCDate();
    return byMonthDay.some((value) => (value < 0
      ? lastDay + value + 1 === dayOfMonth
      : Math.min(value, lastDay) === dayOfMonth));
  }
  return false;
}

/**
 * 只还原受支持的引导式规则；无法还原的规则保持自定义模式原样显示。
 * @param record - 待编辑的存储任务。
 * @returns 引导式取值，或原始自定义文本。
 */
export function timingFromRecord(record: ScheduleCatalogEntry): TimingDraft {
  const initial = defaultTiming();
  if (record.kind === 'cron') {
    return { ...initial, frequency: 'advanced', rrule: record.expression ?? '', timeZone: record.timeZone ?? initial.timeZone };
  }
  if (record.kind !== 'rrule') {
    let retainedTiming: ScheduleTiming;
    switch (record.kind) {
      case 'after':
      case 'at':
        retainedTiming = { kind: 'at', at: record.scheduledAt };
        break;
      case 'every':
        retainedTiming = { kind: 'every', every_seconds: record.everySeconds ?? 60 };
        break;
      case 'daily':
        retainedTiming = {
          kind: 'daily',
          daily: { time: record.time ?? '00:00:00', time_zone: record.timeZone ?? initial.timeZone },
        };
        break;
      case 'weekly':
        retainedTiming = {
          kind: 'weekly',
          weekly: {
            time: record.time ?? '00:00:00',
            time_zone: record.timeZone ?? initial.timeZone,
            weekdays: [...(record.weekdays ?? [])],
          },
        };
        break;
      default:
        retainedTiming = { kind: 'at', at: record.scheduledAt };
        break;
    }
    const scheduledAt = Date.parse(record.scheduledAt);
    let timeZone = record.kind === 'every' ? 'UTC' : record.timeZone ?? initial.timeZone;
    let start = Number.isNaN(scheduledAt) ? initial.start : startInZone(timeZone, scheduledAt);
    if (record.kind === 'after' || record.kind === 'at') {
      const local = parseLocalCalendar(start.slice(0, 10), start.slice(11));
      if (local.kind === 'rejected'
        || resolveLocalInstant(local.time, timeZone) !== Math.floor(scheduledAt / 1_000) * 1_000) {
        // 本地时间无法往返到存储时刻时，改用无歧义的 UTC 显示。
        timeZone = 'UTC';
        start = startInZone(timeZone, scheduledAt);
      }
    }
    const guided: TimingDraft = {
      ...initial,
      start,
      timeZone,
      retainedTiming,
      dailyTime: start.slice(11, 16),
      monthDay: Number(start.slice(8, 10)),
      weekdays: [isoWeekdayOf(new Date(`${start.slice(0, 10)}T00:00:00Z`))],
    };
    if (record.kind === 'after' || record.kind === 'at') {
      return { ...guided, frequency: 'once' };
    }
    const everySeconds = record.everySeconds ?? 0;
    if (record.kind === 'every' && Number.isSafeInteger(everySeconds / 60)) {
      const hourly = everySeconds % 3_600 === 0;
      return {
        ...guided,
        frequency: hourly ? 'hourly' : 'minutely',
        interval: String(everySeconds / (hourly ? 3_600 : 60)),
      };
    }
    if (record.kind === 'daily' && /^\d{2}:\d{2}:00(?:\.0+)?$/.test(record.time ?? '')) {
      return { ...guided, frequency: 'daily', dailyTime: (record.time ?? '').slice(0, 5) };
    }
    if (record.kind === 'weekly' && /^\d{2}:\d{2}:\d{2}(?:\.0+)?$/.test(record.time ?? '')) {
      return {
        ...guided,
        frequency: 'weekly',
        start: `${start.slice(0, 10)}T${(record.time ?? '').slice(0, 8)}`,
        weekdays: [...(record.weekdays ?? [])],
      };
    }
    return {
      ...initial,
      frequency: 'advanced',
      rrule: '',
      timeZone: record.timeZone ?? initial.timeZone,
      retainedTiming,
    };
  }
  const rrule = record.rrule ?? '';
  const startMatch = /^DTSTART(?:;TZID=([^:]+))?:(\d{4})(\d{2})(\d{2})T(\d{2})(\d{2})(\d{2})Z?/m.exec(rrule);
  const fields = ruleFields(rrule);
  const kind = hostFrequencyKind(rrule);
  const start = startMatch === null
    ? initial.start
    : `${startMatch[2]}-${startMatch[3]}-${startMatch[4]}T${startMatch[5]}:${startMatch[6]}:${startMatch[7]}`;
  const byDay = fields.get('BYDAY')?.split(',') ?? [];
  // 引导式每日规则只命名一个时与分，省略时沿用 DTSTART 的时钟。
  const hour = fields.get('BYHOUR') ?? start.slice(11, 13);
  const minute = fields.get('BYMINUTE') ?? start.slice(14, 16);
  const monthDay = kind === 'monthly' ? fields.get('BYMONTHDAY') : undefined;
  const startWeekday = isoWeekdayOf(new Date(`${start.slice(0, 10)}T00:00:00Z`));
  return {
    frequency: kind === 'custom' ? 'advanced' : kind,
    interval: fields.get('INTERVAL') ?? '1',
    start,
    timeZone: startMatch?.[1] ?? 'UTC',
    rrule,
    weekdays: byDay.length === 0 ? [startWeekday] : byDay.map((day) => WEEKDAY.indexOf(day as typeof WEEKDAY[number]) + 1),
    monthDay: Number.parseInt(monthDay ?? start.slice(8, 10), 10),
    dailyTime: kind === 'daily' ? `${hour.padStart(2, '0')}:${minute.padStart(2, '0')}` : start.slice(11, 16),
  };
}

/**
 * 把自定义模式的 Cron 或 RRULE 文本解析为对应的管理类型。
 * @param draft - 当前规则编辑器取值，含未改动的存储规则。
 * @param intervalFromNow - 保存时是否把间隔与编辑过的周期性规则锚定到当前时间。
 * @returns 供宿主管理接口使用的类型化时间规则。
 */
export function timingFromDraft(draft: TimingDraft, intervalFromNow = false): ScheduleTiming {
  if (draft.frequency === 'advanced') {
    if (draft.rrule.trim() === '' && draft.retainedTiming !== undefined) {
      return draft.retainedTiming;
    }
    if (!draft.rrule.trimStart().startsWith('DTSTART')) {
      const expression = draft.rrule.trim();
      const parsed = parseCron(expression, draft.timeZone);
      return {
        kind: 'cron',
        cron: {
          expression: parsed.kind === 'accepted' ? parsed.rule.expression : expression,
          time_zone: draft.timeZone,
        },
      };
    }
  }
  return { kind: 'rrule', rrule: rruleFromDraft(draft, intervalFromNow) };
}
