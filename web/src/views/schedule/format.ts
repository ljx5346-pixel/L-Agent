/**
 * 定时任务的频率、时区与下次运行文本格式化。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/schedule-format.ts
 * （MIT License, Copyright (c) 2026 DeepSeek）。
 * 界面只维护简体中文，区域标签固定为 zh-CN，因此不再按语言切换是否输出年份。
 */
import type { ScheduleCatalogEntry } from '../../api/schedule';
import { copy } from './copy';
import { cronPreview, parseCron } from './cron';
import { hostFrequencyKind, ruleFields } from './record';
import { zoneOffsetMs } from './tz';

type TimeUnit = 'day' | 'hour' | 'minute' | 'second';

const SECOND_UNIT = { unit: 'second' as TimeUnit, seconds: 1 };
const UNIT_SECONDS: readonly { unit: TimeUnit; seconds: number }[] = [
  { unit: 'day', seconds: 86_400 },
  { unit: 'hour', seconds: 3_600 },
  { unit: 'minute', seconds: 60 },
  SECOND_UNIT,
];

const WEEKDAY_KEYS = [
  'frequency.weekday.1', 'frequency.weekday.2', 'frequency.weekday.3', 'frequency.weekday.4',
  'frequency.weekday.5', 'frequency.weekday.6', 'frequency.weekday.7',
] as const;

/** 频率文案的插值参数：值可能是数字，也可能是已本地化的单位词。 */
type FrequencyParams = Readonly<Record<string, string | number>>;

function unitLabel(unit: TimeUnit, value: number): string {
  return copy(`unit.${unit}.${value === 1 ? 'one' : 'other'}`);
}

function frequencyText(key: Parameters<typeof copy>[0], params: FrequencyParams): string {
  return copy(key, params);
}

/**
 * 用本地化名称连接存储的 ISO 星期集合。
 * @param weekdays - 唯一升序的 ISO 星期（周一为 1）。
 * @returns 例如「一、三」。
 */
export function formatWeekdays(weekdays: readonly number[]): string {
  return weekdays
    .map((weekday) => copy(WEEKDAY_KEYS[weekday - 1] ?? 'frequency.weekday.1'))
    .join(copy('frequency.weekday.join'));
}

/** 时区的稳定 UTC 偏移标签；无法解析时返回 undefined。 */
function zoneOffsetLabel(zone: string, at: number): string | undefined {
  let minutes: number;
  try {
    minutes = zoneOffsetMs(at, zone) / 60_000;
  } catch {
    return undefined;
  }
  if (!Number.isFinite(minutes)) {
    return undefined;
  }
  const absolute = Math.abs(minutes);
  const hours = String(Math.floor(absolute / 60)).padStart(2, '0');
  const remainder = String(Math.abs(minutes) % 60).padStart(2, '0');
  return `${copy('time.utcPrefix')}${minutes < 0 ? '-' : '+'}${hours}:${remainder}`;
}

/**
 * 用运行时的 ICU 数据本地化一个 IANA 时区，前缀其当前 UTC 偏移。
 * @param zone - IANA 时区名。
 * @param at - 用于解析当前偏移与名称的时刻。
 * @returns 偏移与本地化时区名。
 */
export function zoneLabel(zone: string, at = Date.now()): string {
  const offset = zoneOffsetLabel(zone, at);
  try {
    const name = new Intl.DateTimeFormat(copy('time.locale'), {
      timeZone: zone, timeZoneName: 'longGeneric',
    }).formatToParts(at).find((part) => part.type === 'timeZoneName')?.value;
    if (offset === undefined) {
      return name ?? zone;
    }
    return name === undefined || /^GMT(?:[+-]|$)/.test(name) ? offset : `${offset} · ${name}`;
  } catch {
    return offset === undefined ? zone : `${offset} · ${zone}`;
  }
}

/**
 * 命名一个时区，并在它是本机时区时加上系统标记。
 * @param zone - IANA 时区名。
 * @param system - 本机当前 IANA 时区。
 * @param at - 用于解析当前偏移与名称的时刻。
 * @returns 偏移与本地化名称，本机时区追加「（系统）」。
 */
export function zoneName(zone: string, system: string, at = Date.now()): string {
  const name = zoneLabel(zone, at);
  return zone === system ? `${name}${copy('rule.zone.system')}` : name;
}

/** 运行时能枚举 IANA 时区时返回清单，否则返回 undefined。 */
function timeZoneInventory(): readonly string[] | undefined {
  try {
    return Intl.supportedValuesOf('timeZone');
  } catch {
    // 枚举属于可选引擎能力，缺失时由最小回退清单覆盖。
    return undefined;
  }
}

/** 无法枚举时区时的最小回退清单。 */
const FALLBACK_ZONES: readonly string[] = ['UTC'];

/**
 * 时区菜单提供的候选项：本机时区在前，其余按当前偏移与规范名排序。
 * @param stored - 当前规则存储的时区。
 * @param system - 本机当前 IANA 时区。
 * @param at - 用于解析偏移的时刻。
 * @returns 去重后的时区清单。
 */
export function zoneChoices(stored: string, system: string, at = Date.now()): readonly string[] {
  const inventory = timeZoneInventory();
  const zones = inventory === undefined ? FALLBACK_ZONES : [...FALLBACK_ZONES, ...inventory];
  const choices = [...new Set([...zones, stored])].filter((zone) => zone !== system);
  // 每个时区只解析一次偏移：在比较器里解析会为数百个时区构造大量格式化器。
  const ordered = choices
    .map((zone) => {
      try {
        return { zone, offset: zoneOffsetMs(at, zone) };
      } catch {
        return { zone, offset: Number.POSITIVE_INFINITY };
      }
    })
    .sort((left, right) => {
      if (left.offset !== right.offset) {
        return left.offset - right.offset;
      }
      return left.zone < right.zone ? -1 : 1;
    })
    .map((entry) => entry.zone);
  return [system, ...ordered];
}

/**
 * 任务的墙上时钟规则所使用的时区；一次性与固定间隔任务不存储规则时区。
 * @param record - 任务条目。
 * @returns 存储的 IANA 时区，或 undefined。
 */
export function recordTimeZone(record: ScheduleCatalogEntry): string | undefined {
  if (record.kind === 'rrule') {
    return /^DTSTART;TZID=([^:]+):/m.exec(record.rrule ?? '')?.[1];
  }
  switch (record.kind) {
    case 'after':
    case 'at':
    case 'every':
      return undefined;
    case 'daily':
    case 'weekly':
    case 'cron':
      return record.timeZone;
    default:
      return undefined;
  }
}

/** 时区上下文：与本机时区相同时省略时区名，否则按标签命名。 */
export interface FrequencyZone {
  readonly system: string;
  readonly label: (zone: string) => string;
}

/** 构造本机时区上下文，供列表与详情共用。 */
export function systemFrequencyZone(): FrequencyZone {
  return {
    system: Intl.DateTimeFormat().resolvedOptions().timeZone,
    label: (zone) => zoneLabel(zone),
  };
}

/** 本地时钟文本省略小数秒与零秒。 */
function clockLabel(time: string): string {
  return time.replace(/\.\d+$/, '').replace(/:00$/, '');
}

/**
 * 格式化任务的确切重复方式，不改动精度与时区。
 * @param record - 任务条目。
 * @param zone - 本机时区上下文；缺省时由 ICU 本地化存储时区。
 * @returns 本地化的频率文本。
 */
export function formatScheduleFrequency(record: ScheduleCatalogEntry, zone?: FrequencyZone): string {
  if (record.kind === 'rrule') {
    const rrule = record.rrule ?? '';
    const kind = hostFrequencyKind(rrule);
    if (kind === 'custom') {
      return copy('frequency.hostCustom');
    }
    const fields = ruleFields(rrule);
    if (kind === 'once') {
      return copy('frequency.once');
    }
    // hostFrequencyKind 对缺少 DTSTART 时钟的规则返回 custom，此处时钟必然存在。
    const clock = (/T(\d{6})/.exec(rrule) as RegExpExecArray)[1] as string;
    const hour = String(Number(fields.get('BYHOUR') ?? clock.slice(0, 2))).padStart(2, '0');
    const minute = String(Number(fields.get('BYMINUTE') ?? clock.slice(2, 4))).padStart(2, '0');
    const time = clockLabel(`${hour}:${minute}:${clock.slice(4)}`);
    const timeZone = recordTimeZone(record) ?? 'UTC';
    const interval = Number(fields.get('INTERVAL') ?? 1);
    const withZone = (text: string): string => (zone?.system === timeZone
      ? text
      : copy('frequency.hostZone', { rule: text, timeZone: zone?.label(timeZone) ?? zoneLabel(timeZone) }));
    if (kind === 'weekly') {
      const days = ['MO', 'TU', 'WE', 'TH', 'FR', 'SA', 'SU'];
      const weekdays = (fields.get('BYDAY') ?? '').split(',').map((day) => days.indexOf(day) + 1).filter((day) => day > 0);
      return withZone(copy(interval === 1 ? 'frequency.weeklyLocal' : 'frequency.hostWeeklyInterval', {
        weekdays: formatWeekdays(weekdays), time, interval,
      }));
    }
    if (kind === 'daily') {
      return withZone(copy(interval === 1 ? 'frequency.dailyLocal' : 'frequency.hostDailyInterval', { time, interval }));
    }
    if (kind === 'minutely' || kind === 'hourly') {
      const unit: TimeUnit = kind === 'minutely' ? 'minute' : 'hour';
      return copy('frequency.every', { value: interval, unit: unitLabel(unit, interval) });
    }
    const days = (fields.get('BYMONTHDAY') ?? '').split(',')[0] as string;
    return withZone(copy(interval === 1 ? 'frequency.hostMonthly' : 'frequency.hostMonthlyInterval', {
      days, time, interval,
    }));
  }
  switch (record.kind) {
    case 'after':
    case 'at':
      return copy('frequency.once');
    case 'cron': {
      const parsed = parseCron(record.expression ?? '', record.timeZone ?? 'UTC');
      if (parsed.kind === 'accepted') {
        const rule = cronPreview(parsed.rule);
        if (zone === undefined) {
          return copy('frequency.cronRule', { rule, timeZone: zoneLabel(record.timeZone ?? 'UTC') });
        }
        return zone.system === record.timeZone
          ? rule
          : copy('frequency.cronRule', { rule, timeZone: zone.label(record.timeZone ?? 'UTC') });
      }
      if (zone === undefined) {
        return copy('frequency.cron', { timeZone: zoneLabel(record.timeZone ?? 'UTC') });
      }
      return zone.system === record.timeZone
        ? copy('frequency.cronLocal')
        : copy('frequency.cron', { timeZone: zone.label(record.timeZone ?? 'UTC') });
    }
    case 'daily': {
      const time = clockLabel(record.time ?? '');
      if (zone === undefined) {
        return copy('frequency.daily', { time, timeZone: zoneLabel(record.timeZone ?? 'UTC') });
      }
      return zone.system === record.timeZone
        ? copy('frequency.dailyLocal', { time })
        : copy('frequency.daily', { time, timeZone: zone.label(record.timeZone ?? 'UTC') });
    }
    case 'weekly': {
      const params = { weekdays: formatWeekdays(record.weekdays ?? []), time: clockLabel(record.time ?? '') };
      if (zone === undefined) {
        return copy('frequency.weekly', { ...params, timeZone: zoneLabel(record.timeZone ?? 'UTC') });
      }
      return zone.system === record.timeZone
        ? copy('frequency.weeklyLocal', params)
        : copy('frequency.weekly', { ...params, timeZone: zone.label(record.timeZone ?? 'UTC') });
    }
    case 'every': {
      const seconds = record.everySeconds ?? 0;
      let selected: { unit: TimeUnit; seconds: number } = SECOND_UNIT;
      for (const candidate of UNIT_SECONDS) {
        if (seconds % candidate.seconds !== 0) {
          continue;
        }
        selected = candidate;
        break;
      }
      const value = seconds / selected.seconds;
      return copy('frequency.every', { value, unit: unitLabel(selected.unit, value) });
    }
    default:
      return frequencyText('frequency.hostCustom', {});
  }
}

/**
 * 把下次运行时刻格式化为本地化的月日与时钟文本。
 * @param scheduledAt - 持久化的 UTC 目标时刻。
 * @param timeZone - 任务自身规则的时区；一次性任务省略，按浏览器时区显示。
 * @returns 例如「12月25日 17:00」，跨年时带年份。
 */
export function formatScheduleNextRun(scheduledAt: string, timeZone?: string): string {
  const at = Date.parse(scheduledAt);
  if (Number.isNaN(at)) {
    return scheduledAt;
  }
  const zone = timeZone === undefined ? {} : { timeZone };
  const yearOf = new Intl.DateTimeFormat('en-US', { year: 'numeric', ...zone });
  return new Intl.DateTimeFormat(copy('time.locale'), {
    ...(yearOf.format(at) === yearOf.format(Date.now()) ? {} : { year: 'numeric' as const }),
    month: 'short',
    day: 'numeric',
    hour: 'numeric',
    minute: '2-digit',
    ...zone,
  }).format(at);
}

/**
 * 把下次运行时刻格式化为设备时区的绝对时间文本。
 * @param scheduledAt - 持久化的 UTC 目标时刻。
 * @returns 例如「12月25日 17:00」。
 */
export function formatScheduleAbsolute(scheduledAt: string): string {
  const at = Date.parse(scheduledAt);
  if (Number.isNaN(at)) {
    return scheduledAt;
  }
  return new Intl.DateTimeFormat(copy('time.locale'), {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    // hour12: false 在部分引擎里会把午夜渲染为 24:00，故显式使用 h23。
    hourCycle: 'h23',
  }).format(at);
}

/**
 * 格式化受限动作恢复可用的时刻，精确到秒；跨天才补月日。
 * @param at - 动作恢复可用的时刻（毫秒）。
 * @param now - 当前时刻（毫秒）。
 * @returns 例如「15:51:37」或「12月20日 15:51:37」。
 */
export function formatAvailableAt(at: number, now: number): string {
  const today = new Date(at).toDateString() === new Date(now).toDateString();
  return new Intl.DateTimeFormat(copy('time.locale'), {
    ...(today ? {} : { month: 'short' as const, day: 'numeric' as const }),
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hourCycle: 'h23',
  }).format(at);
}

/**
 * 把下次运行时刻格式化为绝对时间与相对倒计时两段文本。
 * @param scheduledAt - 持久化的 UTC 目标时刻。
 * @param now - 当前时刻（毫秒）。
 * @returns 绝对时间文本，以及带括号的相对倒计时。
 */
export function nextRunParts(scheduledAt: string, now: number): { readonly absolute: string; readonly relative: string } {
  return {
    absolute: formatScheduleAbsolute(scheduledAt),
    relative: `(${formatScheduleRelative(scheduledAt, now)})`,
  };
}

/**
 * 用最大的自然时间单位格式化相对倒计时。
 * @param scheduledAt - 持久化的 UTC 目标时刻。
 * @param now - 当前时刻（毫秒）。
 * @returns 例如「2 小时后」「已逾期 3 分钟」。
 */
export function formatScheduleRelative(scheduledAt: string, now: number): string {
  const difference = Date.parse(scheduledAt) - now;
  if (difference === 0) {
    return copy('relative.now');
  }
  const absoluteSeconds = Math.abs(difference) / 1_000;
  const selected = UNIT_SECONDS.find((candidate) => absoluteSeconds >= candidate.seconds) ?? SECOND_UNIT;
  const value = Math.max(1, difference > 0
    ? Math.ceil(absoluteSeconds / selected.seconds)
    : Math.floor(absoluteSeconds / selected.seconds));
  const unit = unitLabel(selected.unit, value);
  return copy(difference > 0 ? 'relative.future' : 'relative.overdue', { value, unit });
}


