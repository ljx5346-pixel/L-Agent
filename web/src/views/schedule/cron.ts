/**
 * 五字段 Cron 表达式的解析、规范化与本地化描述。
 *
 * 移植自 DeepSeek Harness（DSH）packages/util/time/src/cron.ts 的字段解析与规范化部分，
 * 以及 packages/client/ui-schedule/src/client/task-cron.ts 的描述逻辑
 * （MIT License, Copyright (c) 2026 DeepSeek）。
 * 原版依赖 Temporal polyfill 求值；本项目前端只做语法校验、规范化与描述，具体发生时间由宿主计算。
 */
import { canonicalizeTimeZone } from './tz';
import { t as copy, type CopyKey, type CopyParams } from './copy';

/** 单个 Cron 字段的取值范围与规范化上界（星期日 7 折叠到 0）。 */
interface CronFieldSpec {
  readonly name: string;
  readonly min: number;
  readonly max: number;
  readonly canonicalMax: number;
}

const CRON_FIELDS: readonly CronFieldSpec[] = [
  { name: 'minute', min: 0, max: 59, canonicalMax: 59 },
  { name: 'hour', min: 0, max: 23, canonicalMax: 23 },
  { name: 'day-of-month', min: 1, max: 31, canonicalMax: 31 },
  { name: 'month', min: 1, max: 12, canonicalMax: 12 },
  { name: 'day-of-week', min: 0, max: 7, canonicalMax: 6 },
];

/** 一个已解析的 Cron 字段：匹配值、规范写法与 Vixie 星号标记。 */
interface ParsedCronField {
  readonly values: readonly number[];
  readonly canonical: string;
  /** 字段原文是否以 `*` 开头，对应 Vixie 的 DOM_STAR / DOW_STAR 判定。 */
  readonly star: boolean;
}

/** 已解析的五字段 Cron 规则。 */
export interface ParsedCron {
  /** 规范化后的五字段表达式，保留星号语义。 */
  readonly expression: string;
  readonly minutes: readonly number[];
  readonly hours: readonly number[];
  readonly daysOfMonth: readonly number[];
  readonly months: readonly number[];
  readonly daysOfWeek: readonly number[];
  readonly dayOfMonthStar: boolean;
  readonly dayOfWeekStar: boolean;
}

/** Cron 解析结果；原版以 syntax / time_zone / density 三类原因拒绝。 */
export type CronParseResult =
  | { readonly kind: 'accepted'; readonly rule: ParsedCron }
  | { readonly kind: 'rejected'; readonly reason: 'syntax' | 'time_zone' | 'density' };

/** 字段描述用的视图：匹配值、是否以星号开头、是否覆盖全量、是否无限定。 */
export interface CronFieldView {
  readonly values: readonly number[];
  readonly starred: boolean;
  readonly full: boolean;
  readonly unrestricted: boolean;
}

/** 描述用的解析视图，与 `ParsedCron` 一一对应。 */
export interface ParsedCronFields {
  readonly minutes: CronFieldView;
  readonly hours: CronFieldView;
  readonly daysOfMonth: CronFieldView;
  readonly months: CronFieldView;
  readonly daysOfWeek: CronFieldView;
}

class CronSyntaxError extends Error {}

function fieldValue(text: string, spec: CronFieldSpec): number {
  const value = Number(text);
  if (!Number.isSafeInteger(value) || value < spec.min || value > spec.max) {
    throw new CronSyntaxError(`cron.expression ${spec.name} field value ${text} is outside ${spec.min}-${spec.max}.`);
  }
  return value;
}

function fieldStep(text: string): number {
  const step = Number(text);
  if (!Number.isSafeInteger(step) || step < 1) {
    throw new CronSyntaxError('cron.expression field step must be a positive integer.');
  }
  return step;
}

function foldValue(spec: CronFieldSpec, value: number): number {
  return spec.canonicalMax !== spec.max && value === spec.max ? spec.min : value;
}

function fieldValues(raw: string, spec: CronFieldSpec): number[] {
  const matched = new Set<number>();
  for (const element of raw.split(',')) {
    if (element.length === 0) {
      throw new CronSyntaxError(`cron.expression ${spec.name} field must not contain an empty list element.`);
    }
    if (element === '*') {
      for (let value = spec.min; value <= spec.max; value += 1) {
        matched.add(value);
      }
      continue;
    }
    if (element.startsWith('*')) {
      const stepped = /^\*\/(\d+)$/.exec(element);
      if (stepped === null) {
        throw new CronSyntaxError(`cron.expression ${spec.name} field element ${element} is invalid.`);
      }
      const step = fieldStep(stepped[1] as string);
      for (let value = spec.min; value <= spec.max; value += step) {
        matched.add(value);
      }
      continue;
    }
    const parsed = /^(\d+)(?:-(\d+))?(?:\/(\d+))?$/.exec(element);
    if (parsed === null) {
      throw new CronSyntaxError(`cron.expression ${spec.name} field element ${element} is invalid.`);
    }
    const start = fieldValue(parsed[1] as string, spec);
    const end = parsed[2];
    const stepText = parsed[3];
    if (end === undefined) {
      if (stepText !== undefined) {
        throw new CronSyntaxError(`cron.expression ${spec.name} field element ${element} is invalid.`);
      }
      matched.add(start);
      continue;
    }
    const last = fieldValue(end, spec);
    if (start > last) {
      throw new CronSyntaxError(`cron.expression ${spec.name} field range ${start}-${last} is inverted.`);
    }
    const step = stepText === undefined ? 1 : fieldStep(stepText);
    for (let value = start; value <= last; value += step) {
      matched.add(value);
    }
  }
  const values = new Set<number>();
  for (const value of matched) {
    values.add(foldValue(spec, value));
  }
  return [...values].sort((left, right) => left - right);
}

function encodeField(values: readonly number[]): string {
  const first = values[0] as number;
  if (values.length === 1) {
    return String(first);
  }
  const last = values[values.length - 1] as number;
  const step = (values[1] as number) - first;
  let uniform = true;
  for (let index = 2; index < values.length; index += 1) {
    if ((values[index] as number) - (values[index - 1] as number) !== step) {
      uniform = false;
      break;
    }
  }
  if (uniform) {
    return step === 1 ? `${first}-${last}` : `${first}-${last}/${step}`;
  }
  const parts: string[] = [];
  let runStart = first;
  for (let index = 1; index < values.length; index += 1) {
    const current = values[index] as number;
    const previous = values[index - 1] as number;
    if (current === previous + 1) {
      continue;
    }
    parts.push(runStart === previous ? String(runStart) : `${runStart}-${previous}`);
    runStart = current;
  }
  const final = values[values.length - 1] as number;
  parts.push(runStart === final ? String(runStart) : `${runStart}-${final}`);
  return parts.join(',');
}

function starWalk(spec: CronFieldSpec, step: number): number[] {
  const walked = new Set<number>();
  for (let value = spec.min; value <= spec.max; value += step) {
    walked.add(foldValue(spec, value));
  }
  return [...walked].sort((left, right) => left - right);
}

function encodeStarField(values: readonly number[], spec: CronFieldSpec): string {
  if (values.length === spec.canonicalMax - spec.min + 1) {
    return '*';
  }
  const present = new Set(values);
  let bestStep: number | undefined;
  let bestWalk: number[] = [];
  for (let step = 1; step <= spec.max - spec.min + 1; step += 1) {
    const walk = starWalk(spec, step);
    if (walk.length > bestWalk.length && walk.every((value) => present.has(value))) {
      bestStep = step;
      bestWalk = walk;
    }
  }
  // 步长为 1 时覆盖整个范围，必然包含在取值集合里，因此这里不会缺少最优步长。
  const step = bestStep ?? 1;
  const walked = new Set(bestWalk);
  const remaining = values.filter((value) => !walked.has(value));
  const walkText = `*/${step}`;
  return remaining.length === 0 ? walkText : `${walkText},${encodeField(remaining)}`;
}

function parseField(raw: string, spec: CronFieldSpec): ParsedCronField {
  const values = fieldValues(raw, spec);
  const star = raw.startsWith('*');
  return {
    values,
    canonical: star ? encodeStarField(values, spec) : encodeField(values),
    star,
  };
}

function parseExpression(expression: string): ParsedCron {
  if (expression.length === 0 || expression.trim() !== expression) {
    throw new CronSyntaxError('cron.expression must be a non-empty trimmed string.');
  }
  const fields = expression.split(/\s+/);
  if (fields.length !== 5) {
    throw new CronSyntaxError('cron.expression must contain exactly five whitespace-separated fields.');
  }
  const parsed = fields.map((field, index) => parseField(field, CRON_FIELDS[index] as CronFieldSpec));
  const [minute, hour, dayOfMonth, month, dayOfWeek] = parsed as [
    ParsedCronField, ParsedCronField, ParsedCronField, ParsedCronField, ParsedCronField,
  ];
  return {
    expression: parsed.map((field) => field.canonical).join(' '),
    minutes: minute.values,
    hours: hour.values,
    daysOfMonth: dayOfMonth.values,
    months: month.values,
    daysOfWeek: dayOfWeek.values,
    dayOfMonthStar: dayOfMonth.star,
    dayOfWeekStar: dayOfWeek.star,
  };
}

/**
 * 解析五字段 Cron 表达式与其显式时区。
 * @param expression - `分 时 日 月 周` 五字段表达式。
 * @param timeZone - `UTC` 或 IANA Area/Location 时区名。
 * @returns 已规范化的规则，或语法、时区、密度拒绝。
 */
export function parseCron(expression: string, timeZone: string): CronParseResult {
  let rule: ParsedCron;
  try {
    rule = parseExpression(expression);
  } catch (error) {
    if (error instanceof CronSyntaxError) {
      return { kind: 'rejected', reason: 'syntax' };
    }
    throw error;
  }
  const zone = canonicalizeTimeZone(timeZone);
  if (zone.kind === 'rejected') {
    return { kind: 'rejected', reason: 'time_zone' };
  }
  return { kind: 'accepted', rule };
}

function viewOf(values: readonly number[], count: number, starred: boolean): CronFieldView {
  const full = values.length === count;
  return { values, starred, full, unrestricted: starred && full };
}

/**
 * 构造 Cron 描述所需的字段视图；星号标记取自规范化表达式，与存储值保持一致。
 * @param rule - 已解析的 Cron 规则。
 * @returns 各字段的匹配值与星号标记。
 */
export function cronFieldsOf(rule: ParsedCron): ParsedCronFields {
  const parts = rule.expression.split(/\s+/);
  const starred = (index: number): boolean => (parts[index] ?? '').startsWith('*');
  return {
    minutes: viewOf(rule.minutes, 60, starred(0)),
    hours: viewOf(rule.hours, 24, starred(1)),
    daysOfMonth: viewOf(rule.daysOfMonth, 31, starred(2)),
    months: viewOf(rule.months, 12, starred(3)),
    daysOfWeek: viewOf(rule.daysOfWeek, 7, starred(4)),
  };
}

const WEEKDAY_KEYS: readonly CopyKey[] = [
  'frequency.weekday.1', 'frequency.weekday.2', 'frequency.weekday.3', 'frequency.weekday.4',
  'frequency.weekday.5', 'frequency.weekday.6', 'frequency.weekday.7',
];

/** 描述中最多列出的具体时刻数，超过则改为说明分钟与小时。 */
const TIME_LIST_LIMIT = 6;

function elementAt<T>(values: readonly T[], index: number): T {
  const value = values[index];
  if (value === undefined) {
    throw new Error('cron description read an index outside its array');
  }
  return value;
}

function twoDigits(value: number): string {
  return String(value).padStart(2, '0');
}

function consecutiveRuns(values: readonly number[]): number[][] {
  const runs: number[][] = [];
  for (const value of values) {
    const run = runs[runs.length - 1];
    if (run !== undefined && elementAt(run, run.length - 1) + 1 === value) {
      run.push(value);
    } else {
      runs.push([value]);
    }
  }
  return runs;
}

function numberList(values: readonly number[]): string {
  return values.map(String).join(copy('cron.list.join'));
}

function weekdayText(values: readonly number[]): string {
  const join = copy('cron.list.join');
  const name = (day: number): string => copy('cron.weekday.name', { weekday: copy(elementAt(WEEKDAY_KEYS, day - 1)) });
  const iso = values.map((value) => (value === 0 ? 7 : value)).sort((left, right) => left - right);
  return consecutiveRuns(iso).map((run) => (run.length >= 3
    ? copy('cron.weekday.range', { from: name(elementAt(run, 0)), to: name(elementAt(run, run.length - 1)) })
    : run.map(name).join(join))).join(join);
}

function monthSuffix(values: readonly number[]): string {
  if (values.length === 12) {
    return '';
  }
  const format = new Intl.DateTimeFormat(copy('time.locale'), { month: 'long', timeZone: 'UTC' });
  const months = values.map((month) => format.format(Date.UTC(2026, month - 1, 1))).join(copy('cron.list.join'));
  return copy('cron.months', { months });
}

function dayText(fields: ParsedCronFields): { everyDay: boolean; text: string } {
  const months = monthSuffix(fields.months.values);
  const weekdays = weekdayText(fields.daysOfWeek.values);
  const days = numberList(fields.daysOfMonth.values);
  const params: CopyParams = { days, weekdays, months };
  const dayOfMonth = fields.daysOfMonth;
  const dayOfWeek = fields.daysOfWeek;
  // 宿主对星号开头字段要求「同时满足」，否则「任一满足」，所以任一侧星号都会把描述收窄为交集。
  if (dayOfMonth.starred || dayOfWeek.starred) {
    if (dayOfMonth.full && dayOfWeek.full) {
      return { everyDay: months === '', text: copy('cron.day.every', { months }) };
    }
    if (dayOfMonth.full) {
      return { everyDay: false, text: copy('cron.day.weekdays', params) };
    }
    if (dayOfWeek.full) {
      return { everyDay: false, text: copy('cron.day.monthDays', params) };
    }
    return { everyDay: false, text: copy('cron.day.bothStarred', params) };
  }
  if (dayOfMonth.full || dayOfWeek.full) {
    return { everyDay: months === '', text: copy('cron.day.every', { months }) };
  }
  return { everyDay: false, text: copy('cron.day.both', params) };
}

function hourText(values: readonly number[]): string {
  const hours = values.map(twoDigits);
  const contiguous = hours.length >= 2
    && elementAt(values, values.length - 1) - elementAt(values, 0) === values.length - 1;
  return contiguous
    ? copy('cron.hours.range', { from: elementAt(hours, 0), to: elementAt(hours, hours.length - 1) })
    : copy('cron.hours.list', { hours: hours.join(copy('cron.list.join')) });
}

function fullRangeStep(values: readonly number[], min: number, max: number): number | undefined {
  if (values.length < 2) {
    return undefined;
  }
  const first = elementAt(values, 0);
  if (first !== min) {
    return undefined;
  }
  const step = elementAt(values, 1) - first;
  for (let index = 1; index < values.length; index += 1) {
    if (elementAt(values, index) - elementAt(values, index - 1) !== step) {
      return undefined;
    }
  }
  return elementAt(values, values.length - 1) + step > max ? step : undefined;
}

function timeText(fields: ParsedCronFields): { interval: boolean; text: string; joined: string } {
  const step = fields.minutes.unrestricted ? undefined : fullRangeStep(fields.minutes.values, 0, 59);
  if (fields.hours.unrestricted) {
    if (fields.minutes.unrestricted) {
      return { interval: true, text: copy('cron.time.everyMinute'), joined: copy('cron.time.joinedEveryMinute') };
    }
    if (step !== undefined && step >= 2) {
      return {
        interval: true,
        text: copy('cron.time.everyMinutes', { step }),
        joined: copy('cron.time.joinedEveryMinutes', { step }),
      };
    }
    if (fields.minutes.values.length === 1 && elementAt(fields.minutes.values, 0) === 0) {
      return { interval: true, text: copy('cron.time.everyHour'), joined: copy('cron.time.joinedEveryHour') };
    }
    return {
      interval: false,
      text: copy('cron.time.hourlyAt', { minutes: numberList(fields.minutes.values) }),
      joined: copy('cron.time.joinedHourlyAt', { minutes: numberList(fields.minutes.values) }),
    };
  }
  const hours = hourText(fields.hours.values);
  if (fields.minutes.unrestricted) {
    const text = copy('cron.time.hoursEveryMinute', { hours });
    return { interval: false, text, joined: text };
  }
  if (step !== undefined && step >= 2) {
    const text = copy('cron.time.hoursEveryMinutes', { hours, step });
    return { interval: false, text, joined: text };
  }
  const hourStep = fullRangeStep(fields.hours.values, 0, 23);
  if (fields.minutes.values.length === 1 && elementAt(fields.minutes.values, 0) === 0
    && hourStep !== undefined && hourStep >= 2) {
    return {
      interval: true,
      text: copy('cron.time.everyNHours', { count: hourStep }),
      joined: copy('cron.time.joinedEveryNHours', { count: hourStep }),
    };
  }
  const times = fields.hours.values.flatMap((hour) => fields.minutes.values.map((minute) => `${twoDigits(hour)}:${twoDigits(minute)}`));
  const text = times.length <= TIME_LIST_LIMIT
    ? copy('cron.time.at', { times: times.join(copy('cron.list.join')) })
    : copy('cron.time.hoursAt', { hours, minutes: numberList(fields.minutes.values) });
  return { interval: false, text, joined: text };
}

/**
 * 把一条已解析的 Cron 表达式描述为一句本地化文本。
 * @param rule - 已解析的 Cron 规则。
 * @returns 例如「周一至周五 09:00」或「每 15 分钟」。
 */
export function cronPreview(rule: ParsedCron): string {
  const fields = cronFieldsOf(rule);
  const day = dayText(fields);
  const time = timeText(fields);
  return day.everyDay && time.interval ? time.text : [day.text, time.joined].join(copy('cron.part.join'));
}
