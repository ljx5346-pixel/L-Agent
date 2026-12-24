/**
 * 时区与本地时刻换算工具。
 *
 * 移植自 DeepSeek Harness（DSH）packages/util/time/src/instant.ts（MIT License, Copyright (c) 2026 DeepSeek）。
 * 原版基于 Temporal polyfill；本项目不新增依赖，用 Intl 时区偏移等价实现：
 * 重叠时段取较早时刻（earlier 语义），缺口时段的本地时间视为不存在。
 */

export const DAY_MS = 86_400_000;

/** 四位年份可表示范围的上下界，与后端 rules.FormatInstant 的校验一致。 */
export const MIN_INSTANT_MS = Date.parse('0001-01-01T00:00:00.000Z');
export const MAX_INSTANT_MS = Date.parse('9999-12-31T23:59:59.999Z');

const IANA_TIME_ZONE = /^[A-Za-z][A-Za-z0-9_+.-]*(?:\/[A-Za-z0-9_+.-]+)+$/;
const LOCAL_DATE = /^(\d{4})-(\d{2})-(\d{2})$/;
const LOCAL_TIME = /^(\d{2}):(\d{2}):(\d{2})(?:\.(\d{1,3}))?$/;

export type TimeZoneResult =
  | { readonly kind: 'accepted'; readonly timeZone: string }
  | { readonly kind: 'rejected'; readonly reason: 'blank' | 'padded' | 'not_area_location' | 'unsupported' };

export interface LocalCalendarTime {
  readonly year: number;
  readonly month: number;
  readonly day: number;
  readonly hour: number;
  readonly minute: number;
  readonly second: number;
}

export type LocalCalendarResult =
  | { readonly kind: 'accepted'; readonly time: LocalCalendarTime }
  | { readonly kind: 'rejected' };

const offsetFormatters = new Map<string, Intl.DateTimeFormat>();

function offsetFormatter(zone: string): Intl.DateTimeFormat {
  const cached = offsetFormatters.get(zone);
  if (cached !== undefined) {
    return cached;
  }
  const formatter = new Intl.DateTimeFormat('en-US', { timeZone: zone, timeZoneName: 'longOffset' });
  offsetFormatters.set(zone, formatter);
  return formatter;
}

/**
 * 读取某时刻在某时区的 UTC 偏移（毫秒）。
 * @param epoch - UTC 毫秒。
 * @param zone - 已规范化的 `UTC` 或 IANA 时区名。
 * @returns 该时刻的偏移毫秒数，东区为正。
 */
export function zoneOffsetMs(epoch: number, zone: string): number {
  if (zone === 'UTC') {
    return 0;
  }
  const name = offsetFormatter(zone).formatToParts(epoch).find((part) => part.type === 'timeZoneName')?.value ?? 'GMT';
  if (name === 'GMT') {
    return 0;
  }
  const match = /^GMT([+-])(\d{2}):(\d{2})$/.exec(name);
  if (match === null) {
    return 0;
  }
  const minutes = Number(match[2]) * 60 + Number(match[3]);
  return (match[1] === '-' ? -minutes : minutes) * 60_000;
}

/**
 * 把 UTC 时刻换算为「按 UTC 容器承载的本地日历时间」。
 * @param epoch - UTC 毫秒。
 * @param zone - 时区名。
 * @returns 与 `Date` 的 UTC 取值字段等价的本地壁钟毫秒。
 */
export function wallOf(epoch: number, zone: string): number {
  return epoch + zoneOffsetMs(epoch, zone);
}

/**
 * 把本地壁钟时间解析为 UTC 时刻；重叠取较早，缺口返回 undefined。
 * @param wall - UTC 容器承载的本地壁钟毫秒。
 * @param zone - 时区名。
 * @returns 解析出的 UTC 毫秒，或本地时间不存在时的 undefined。
 */
export function localInstant(wall: number, zone: string): number | undefined {
  if (zone === 'UTC') {
    return wall;
  }
  const before = zoneOffsetMs(wall - DAY_MS, zone);
  const after = zoneOffsetMs(wall + DAY_MS, zone);
  for (const offset of [Math.max(before, after), Math.min(before, after)]) {
    const target = wall - offset;
    if (zoneOffsetMs(target, zone) === offset) {
      return target;
    }
  }
  return undefined;
}

/**
 * 校验并规范化时区名。
 * @param value - 候选 `UTC` 或 IANA Area/Location 名。
 * @returns 规范化结果，或拒绝原因。
 */
export function canonicalizeTimeZone(value: string): TimeZoneResult {
  if (value.length === 0) {
    return { kind: 'rejected', reason: 'blank' };
  }
  if (value.trim() !== value) {
    return { kind: 'rejected', reason: 'padded' };
  }
  if (value !== 'UTC' && !IANA_TIME_ZONE.test(value)) {
    return { kind: 'rejected', reason: 'not_area_location' };
  }
  let canonical: string;
  try {
    canonical = new Intl.DateTimeFormat('en-US', { timeZone: value }).resolvedOptions().timeZone;
  } catch {
    return { kind: 'rejected', reason: 'unsupported' };
  }
  if (canonical !== 'UTC' && !IANA_TIME_ZONE.test(canonical)) {
    return { kind: 'rejected', reason: 'not_area_location' };
  }
  return { kind: 'accepted', timeZone: canonical };
}

/**
 * 解析 `YYYY-MM-DD` 与 `HH:MM:SS` 组成的本地日历时间。
 * @param date - 四位年份 ISO 日期。
 * @param time - 时:分:秒，可带 1 至 3 位小数秒。
 * @returns 真实存在的日历时间，或拒绝。
 */
export function parseLocalCalendar(date: string, time: string): LocalCalendarResult {
  const dateMatch = LOCAL_DATE.exec(date);
  const timeMatch = LOCAL_TIME.exec(time);
  if (dateMatch === null || timeMatch === null) {
    return { kind: 'rejected' };
  }
  const calendar: LocalCalendarTime = {
    year: Number(dateMatch[1]),
    month: Number(dateMatch[2]),
    day: Number(dateMatch[3]),
    hour: Number(timeMatch[1]),
    minute: Number(timeMatch[2]),
    second: Number(timeMatch[3]),
  };
  if (!isRealCalendarTime(calendar)) {
    return { kind: 'rejected' };
  }
  return { kind: 'accepted', time: calendar };
}

/**
 * 判断本地日历字段是否构成真实存在的日期时间（拒绝 2 月 30 日等归一化结果）。
 * @param time - 本地日历字段。
 * @returns 是否为真实日历时间。
 */
export function isRealCalendarTime(time: LocalCalendarTime): boolean {
  const { year, month, day, hour, minute, second } = time;
  if (year < 1 || year > 9999 || month < 1 || month > 12 || day < 1 || day > 31) {
    return false;
  }
  if (hour < 0 || hour > 23 || minute < 0 || minute > 59 || second < 0 || second > 59) {
    return false;
  }
  const probe = new Date(Date.UTC(year, month - 1, day, hour, minute, second));
  return probe.getUTCFullYear() === year && probe.getUTCMonth() === month - 1 && probe.getUTCDate() === day
    && probe.getUTCHours() === hour && probe.getUTCMinutes() === minute && probe.getUTCSeconds() === second;
}

/**
 * 把本地日历字段解析为 UTC 时刻。
 * @param time - 本地日历字段。
 * @param zone - 时区名。
 * @returns UTC 毫秒；本地时间落在缺口时返回 undefined。
 */
export function resolveLocalInstant(time: LocalCalendarTime, zone: string): number | undefined {
  const wall = Date.UTC(time.year, time.month - 1, time.day, time.hour, time.minute, time.second);
  if (!Number.isFinite(wall)) {
    return undefined;
  }
  return localInstant(wall, zone);
}

/**
 * 把 UTC 毫秒格式化为本地日期与时钟字段。
 * @param epoch - UTC 毫秒。
 * @param zone - 时区名。
 * @returns 该时区的本地日期与时间字段。
 */
export function localFieldsOf(epoch: number, zone: string): LocalCalendarTime {
  const wall = wallOf(epoch, zone);
  const date = new Date(wall);
  return {
    year: date.getUTCFullYear(),
    month: date.getUTCMonth() + 1,
    day: date.getUTCDate(),
    hour: date.getUTCHours(),
    minute: date.getUTCMinutes(),
    second: date.getUTCSeconds(),
  };
}

/**
 * 把 UTC 毫秒格式化为指定时区的 `YYYY-MM-DDTHH:MM:SS` 文本。
 * @param epoch - UTC 毫秒。
 * @param zone - 时区名。
 * @returns 该时区的本地日期时间文本。
 */
export function formatLocalWall(epoch: number, zone: string): string {
  const fields = localFieldsOf(epoch, zone);
  const pad = (value: number, width = 2): string => String(value).padStart(width, '0');
  return `${pad(fields.year, 4)}-${pad(fields.month)}-${pad(fields.day)}T${pad(fields.hour)}:${pad(fields.minute)}:${pad(fields.second)}`;
}
