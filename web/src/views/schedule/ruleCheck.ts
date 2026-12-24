/**
 * 表单侧的时间规则校验，与宿主拒绝口径一致。
 *
 * 移植自 DeepSeek Harness（DSH）packages/util/time/src/rrule.ts 的校验部分
 * （MIT License, Copyright (c) 2026 DeepSeek）。前端校验只作交互提示，最终以宿主结果为准。
 */
import { canonicalizeTimeZone, isRealCalendarTime, resolveLocalInstant } from './tz';

/** 规则被拒绝的原因，对应原版 RecurrenceRejection。 */
export type RuleRejection = 'syntax' | 'time_zone' | 'density';

export type RuleCheck = { readonly kind: 'accepted' } | { readonly kind: 'rejected'; readonly reason: RuleRejection };

const ACCEPTED: RuleCheck = { kind: 'accepted' };

const MAX_RRULE_COUNT = 1_000;
const MAX_PERIOD_CANDIDATES = 10_080;
const MAX_SET_POSITIONS = 31;
const MIN_RRULE_YEAR = 100;
const WEEKDAYS = ['MO', 'TU', 'WE', 'TH', 'FR', 'SA', 'SU'] as const;
const SUPPORTED_PARTS: readonly string[] = [
  'FREQ', 'INTERVAL', 'COUNT', 'UNTIL', 'WKST', 'BYSECOND', 'BYMINUTE', 'BYHOUR', 'BYDAY', 'BYMONTHDAY',
  'BYYEARDAY', 'BYWEEKNO', 'BYMONTH', 'BYSETPOS',
];
const LIST_RANGES: readonly (readonly [string, number, number])[] = [
  ['BYSECOND', 0, 59], ['BYMINUTE', 0, 59], ['BYHOUR', 0, 23], ['BYMONTHDAY', -31, 31],
  ['BYYEARDAY', -366, 366], ['BYWEEKNO', -53, 53], ['BYMONTH', 1, 12], ['BYSETPOS', -366, 366],
];
const TIME_PARTS: readonly string[] = ['BYHOUR', 'BYMINUTE', 'BYSECOND'];

const DTSTART_UTC = /^DTSTART:\d{8}T\d{6}Z$/;
const DTSTART_ZONED = /^DTSTART;TZID=[^:;]+:\d{8}T\d{6}$/;
const BASIC_UTC = /^\d{8}T\d{6}Z$/;
const UNSIGNED_INTEGER = /^\d+$/;
const SIGNED_INTEGER = /^[+-]?\d+$/;
const WEEKDAY_SELECTOR = /^(?:[+-]?(?:[1-9]|[1-4]\d|5[0-3]))?(?:MO|TU|WE|TH|FR|SA|SU)$/;

class RuleError extends Error {
  constructor(readonly reason: RuleRejection) {
    super(reason);
  }
}

interface RuleValues {
  readonly frequency: string;
  readonly interval: number;
  readonly count: number | undefined;
  readonly lists: ReadonlyMap<string, readonly number[]>;
  readonly byDayEntries: number;
  readonly byDayOrdinals: number;
  readonly hasByDay: boolean;
}

function basicTime(text: string): number {
  const year = Number(text.slice(0, 4));
  const month = Number(text.slice(4, 6));
  const day = Number(text.slice(6, 8));
  const hour = Number(text.slice(9, 11));
  const minute = Number(text.slice(11, 13));
  const second = Number(text.slice(13, 15));
  if (year < MIN_RRULE_YEAR || !isRealCalendarTime({ year, month, day, hour, minute, second })) {
    throw new RuleError('syntax');
  }
  return Date.UTC(year, month - 1, day, hour, minute, second);
}

function recurrenceLines(value: string): readonly [string, string] {
  const lines = value.replace(/\r\n/g, '\n').trim().split('\n').map((line) => line.trim()).filter(Boolean);
  if (lines.length !== 2) {
    throw new RuleError('syntax');
  }
  const [startLine, ruleLine] = lines as [string, string];
  if (!startLine.startsWith('DTSTART') || !ruleLine.startsWith('RRULE:')) {
    throw new RuleError('syntax');
  }
  return [startLine, ruleLine];
}

function parseStart(line: string): { readonly timeZone: string; readonly start: number } {
  if (DTSTART_UTC.test(line)) {
    return { timeZone: 'UTC', start: basicTime(line.slice(-16, -1)) };
  }
  if (!DTSTART_ZONED.test(line)) {
    throw new RuleError('syntax');
  }
  const zone = canonicalizeTimeZone(line.slice('DTSTART;TZID='.length, -16));
  if (zone.kind === 'rejected') {
    throw new RuleError('time_zone');
  }
  return { timeZone: zone.timeZone, start: basicTime(line.slice(-15)) };
}

function ruleParts(line: string): Map<string, string> {
  const parts = new Map<string, string>();
  for (const component of line.slice('RRULE:'.length).split(';')) {
    const separator = component.indexOf('=');
    const key = component.slice(0, separator);
    const text = component.slice(separator + 1);
    if (separator <= 0 || text.length === 0 || parts.has(key) || !SUPPORTED_PARTS.includes(key)) {
      throw new RuleError('syntax');
    }
    parts.set(key, text);
  }
  return parts;
}

function frequencyOf(text: string | undefined): string {
  if (text === undefined) {
    throw new RuleError('syntax');
  }
  if (text === 'SECONDLY') {
    throw new RuleError('density');
  }
  if (!['MINUTELY', 'HOURLY', 'DAILY', 'WEEKLY', 'MONTHLY', 'YEARLY'].includes(text)) {
    throw new RuleError('syntax');
  }
  return text;
}

function positiveValue(text: string | undefined, max: number): number | undefined {
  if (text === undefined) {
    return undefined;
  }
  const value = Number(text);
  if (!UNSIGNED_INTEGER.test(text) || value < 1 || value > max) {
    throw new RuleError('syntax');
  }
  return value;
}

function listValues(text: string, min: number, max: number): number[] {
  const signed = min < 0;
  const values = text.split(',').map((item) => {
    const value = Number(item);
    if (!(signed ? SIGNED_INTEGER : UNSIGNED_INTEGER).test(item) || value < min || value > max || (signed && value === 0)) {
      throw new RuleError('syntax');
    }
    return value;
  });
  if (new Set(values).size !== values.length) {
    throw new RuleError('syntax');
  }
  return values;
}

function byDayOf(text: string | undefined): { entries: number; ordinals: number } | undefined {
  if (text === undefined) {
    return undefined;
  }
  const selectors = text.split(',');
  const seen = new Set<string>();
  let ordinals = 0;
  for (const selector of selectors) {
    if (!WEEKDAY_SELECTOR.test(selector)) {
      throw new RuleError('syntax');
    }
    const ordinal = selector.slice(0, -2);
    seen.add(`${Number(ordinal)}${selector.slice(-2)}`);
    if (ordinal.length > 0) {
      ordinals += 1;
    }
  }
  if (seen.size !== selectors.length) {
    throw new RuleError('syntax');
  }
  return { entries: selectors.length, ordinals };
}

function ruleValues(parts: ReadonlyMap<string, string>): RuleValues {
  const frequency = frequencyOf(parts.get('FREQ'));
  const interval = positiveValue(parts.get('INTERVAL'), Number.MAX_SAFE_INTEGER) ?? 1;
  const count = positiveValue(parts.get('COUNT'), MAX_RRULE_COUNT);
  const until = parts.get('UNTIL');
  if (until !== undefined) {
    if (!BASIC_UTC.test(until)) {
      throw new RuleError('syntax');
    }
    basicTime(until.slice(0, -1));
  }
  const weekStart = parts.get('WKST');
  if (weekStart !== undefined && !WEEKDAYS.includes(weekStart as typeof WEEKDAYS[number])) {
    throw new RuleError('syntax');
  }
  const lists = new Map<string, readonly number[]>();
  for (const [key, min, max] of LIST_RANGES) {
    const text = parts.get(key);
    if (text !== undefined) {
      lists.set(key, listValues(text, min, max));
    }
  }
  const byDay = byDayOf(parts.get('BYDAY'));
  return {
    frequency,
    interval,
    count,
    lists,
    byDayEntries: byDay?.entries ?? 0,
    byDayOrdinals: byDay?.ordinals ?? 0,
    hasByDay: byDay !== undefined,
  };
}

function checkCombination(values: RuleValues, hasUntil: boolean): void {
  const { frequency, lists, byDayOrdinals } = values;
  if (values.count !== undefined && hasUntil) {
    throw new RuleError('syntax');
  }
  if ((lists.get('BYSECOND')?.length ?? 1) > 1) {
    throw new RuleError('density');
  }
  if ((frequency === 'MINUTELY' || frequency === 'HOURLY') && (lists.size > 0 || values.hasByDay)) {
    throw new RuleError('syntax');
  }
  for (const key of ['BYWEEKNO', 'BYYEARDAY']) {
    if (lists.has(key) && frequency !== 'YEARLY') {
      throw new RuleError('syntax');
    }
  }
  if (lists.has('BYMONTHDAY') && frequency !== 'MONTHLY' && frequency !== 'YEARLY') {
    throw new RuleError('syntax');
  }
  if (byDayOrdinals > 0 && frequency !== 'MONTHLY' && frequency !== 'YEARLY') {
    throw new RuleError('syntax');
  }
  if (byDayOrdinals > 0 && lists.has('BYWEEKNO')) {
    throw new RuleError('syntax');
  }
  if (lists.has('BYSETPOS') && lists.size === 1 && !values.hasByDay) {
    throw new RuleError('syntax');
  }
}

function startDefaults(values: RuleValues, start: number): Map<string, string> {
  const defaults = new Map<string, string>();
  const { frequency, lists } = values;
  if (frequency === 'MINUTELY' || frequency === 'HOURLY') {
    return defaults;
  }
  const date = new Date(start);
  if (!lists.has('BYHOUR')) {
    defaults.set('BYHOUR', String(date.getUTCHours()));
  }
  if (!lists.has('BYMINUTE')) {
    defaults.set('BYMINUTE', String(date.getUTCMinutes()));
  }
  if (!lists.has('BYSECOND')) {
    defaults.set('BYSECOND', String(date.getUTCSeconds()));
  }
  if (values.hasByDay || lists.has('BYMONTHDAY') || lists.has('BYYEARDAY') || lists.has('BYWEEKNO')) {
    return defaults;
  }
  if (frequency === 'WEEKLY') {
    defaults.set('BYDAY', WEEKDAYS[(date.getUTCDay() + 6) % 7] as string);
  }
  if (frequency === 'MONTHLY' || frequency === 'YEARLY') {
    defaults.set('BYMONTHDAY', String(date.getUTCDate()));
  }
  if (frequency === 'YEARLY' && !lists.has('BYMONTH')) {
    defaults.set('BYMONTH', String(date.getUTCMonth() + 1));
  }
  return defaults;
}

function byDayDays(values: RuleValues, perWeekday: number): number {
  return values.hasByDay ? values.byDayOrdinals + perWeekday * (values.byDayEntries - values.byDayOrdinals) : Infinity;
}

function periodDays(values: RuleValues): number {
  const { lists } = values;
  const size = (key: string): number => lists.get(key)?.length ?? Infinity;
  const months = lists.get('BYMONTH')?.length;
  switch (values.frequency) {
    case 'MINUTELY':
    case 'HOURLY':
    case 'DAILY':
      return 1;
    case 'WEEKLY':
      return Math.min(7, byDayDays(values, 1));
    case 'MONTHLY':
      return Math.min(31, size('BYMONTHDAY'), byDayDays(values, 5));
    case 'YEARLY':
      if (months === undefined) {
        return Math.min(366, size('BYYEARDAY'), 12 * size('BYMONTHDAY'), 9 * size('BYWEEKNO'), byDayDays(values, 53));
      }
      return Math.min(
        31 * months,
        size('BYYEARDAY'),
        months * size('BYMONTHDAY'),
        9 * size('BYWEEKNO'),
        months * byDayDays(values, 5),
      );
    default:
      return 1;
  }
}

function checkCost(values: RuleValues, rejectIneffectiveSetPositions: boolean): void {
  const times = TIME_PARTS.reduce((product, key) => product * (values.lists.get(key)?.length ?? 1), 1);
  const candidates = periodDays(values) * times;
  if (candidates > MAX_PERIOD_CANDIDATES) {
    throw new RuleError('density');
  }
  const positions = values.lists.get('BYSETPOS') ?? [];
  if (rejectIneffectiveSetPositions && candidates === 1 && positions.length > 0) {
    throw new RuleError('syntax');
  }
  if (positions.length > MAX_SET_POSITIONS) {
    throw new RuleError('syntax');
  }
  if (positions.some((position) => Math.abs(position) > candidates)) {
    throw new RuleError('syntax');
  }
}

/**
 * 校验一条 RRULE 文本的语法、时区与计算密度。
 * @param value - 一行 DTSTART 加一行 RRULE 的内容。
 * @param rejectIneffectiveSetPositions - 新建或变更时是否拒绝无实际筛选效果的 BYSETPOS。
 * @returns 校验结论。
 */
export function checkRRule(value: string, rejectIneffectiveSetPositions: boolean): RuleCheck {
  try {
    const [startLine, ruleLine] = recurrenceLines(value);
    const { timeZone, start } = parseStart(startLine);
    const date = new Date(start);
    if (resolveLocalInstant({
      year: date.getUTCFullYear(),
      month: date.getUTCMonth() + 1,
      day: date.getUTCDate(),
      hour: date.getUTCHours(),
      minute: date.getUTCMinutes(),
      second: date.getUTCSeconds(),
    }, timeZone) === undefined) {
      throw new RuleError('syntax');
    }
    const parts = ruleParts(ruleLine);
    const values = ruleValues(parts);
    checkCombination(values, parts.has('UNTIL'));
    const recurrenceParts = new Map([...parts, ...startDefaults(values, start)]);
    const recurrenceValues = ruleValues(recurrenceParts);
    checkCost(recurrenceValues, rejectIneffectiveSetPositions);
    return ACCEPTED;
  } catch (error) {
    if (error instanceof RuleError) {
      return { kind: 'rejected', reason: error.reason };
    }
    throw error;
  }
}
