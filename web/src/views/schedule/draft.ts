/**
 * 任务表单草稿：初始化、校验、补丁与冲突复核。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/TaskEditorFields.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。原版从 Workspace 快照读取可选目录，
 * 本项目改为读取宿主 schedule.targets 给出的可投递会话与工作区目录。
 */
import type {
  ScheduleCatalogEntry,
  SchedulePatch,
  ScheduleTargetRequest,
  ScheduleTiming,
} from '../../api/schedule';
import type { TimingDraft } from './editorTiming';
import { defaultTiming, rruleFromDraft, timingFromDraft, timingFromRecord } from './editorTiming';
import { parseCron } from './cron';
import { checkRRule } from './ruleCheck';
import type { CopyKey } from './copy';

/** 表单局部取值；只有保存才写入任务。 */
export interface TaskEditorDraft extends TimingDraft {
  readonly title: string;
  readonly prompt: string;
  readonly target: 'session' | 'new_once' | 'new';
  readonly sessionId: string;
  readonly cwd: string;
}

/** 执行位置可选的工作区目录。 */
export interface ProjectChoices {
  readonly items: readonly { readonly value: string; readonly label: string }[];
  /** 新建会话目标默认使用的目录：默认工作区，其次第一个可用目录，再次空串。 */
  readonly defaultCwd: string;
}

/** 表单校验结果：`incomplete` 表示必填项缺失。 */
export type DraftIssue = CopyKey | 'incomplete';

/**
 * 新任务的初始草稿：不创建也不激活任何会话。
 * @returns 默认一次性规则的表单取值。
 */
export function newTaskDraft(): TaskEditorDraft {
  return { ...defaultTiming(), title: '', prompt: '', target: 'new_once', sessionId: '', cwd: '' };
}

/**
 * 用存储任务填充编辑草稿，不做规范化，避免误改未支持的存储规则。
 * @param task - 存储任务。
 * @returns 表单取值。
 */
export function taskDraft(task: ScheduleCatalogEntry): TaskEditorDraft {
  const kind = task.target.kind;
  const target: TaskEditorDraft['target'] = kind === 'session' ? 'session' : kind === 'new' ? 'new' : 'new_once';
  return {
    ...timingFromRecord(task),
    title: task.title,
    prompt: task.prompt,
    target,
    sessionId: kind === 'session' ? task.target.sessionId ?? '' : '',
    cwd: kind === 'session' ? '' : task.target.create?.cwd ?? '',
  };
}

/**
 * 校验表单，同时保留未改动过的存储规则。
 * @param draft - 当前表单取值。
 * @param changes - 已存储任务的变更补丁；省略时按新任务校验时间规则。
 * @returns 首个需要纠正的文案键、`incomplete` 或 undefined。
 */
export function taskDraftIssue(draft: TaskEditorDraft, changes?: SchedulePatch): DraftIssue | undefined {
  if (draft.title.trim() === '' || draft.prompt.trim() === '' || (draft.target === 'session' && draft.sessionId === '')) {
    return 'incomplete';
  }
  if (draft.title.trim().length > 120) {
    return 'rule.invalidTitle';
  }
  if (draft.frequency !== 'once' && draft.frequency !== 'advanced'
    && (!/^[1-9]\d*$/.test(draft.interval) || !Number.isSafeInteger(Number(draft.interval)))) {
    return 'rule.invalidInterval';
  }
  if (draft.frequency === 'weekly' && draft.weekdays.length === 0) {
    return 'rule.requiredWeekday';
  }
  if (draft.frequency === 'monthly' && (!Number.isInteger(draft.monthDay) || draft.monthDay < 1 || draft.monthDay > 31)) {
    return 'rule.invalidMonthDay';
  }
  if (draft.frequency === 'daily' && !/^(?:[01]\d|2[0-3]):[0-5]\d$/.test(draft.dailyTime)) {
    return 'rule.invalidTime';
  }
  // 未改动过的存储规则对内容型编辑仍然权威，不重新校验。
  if (changes !== undefined && changes.timing === undefined) {
    return undefined;
  }
  const timing = timingFromDraft(draft, true);
  const parsed = timing.kind === 'cron'
    ? parseCron(timing.cron.expression, timing.cron.time_zone)
    : timing.kind === 'rrule'
      ? checkRRule(timing.rrule, true)
      : undefined;
  if (parsed === undefined || parsed.kind === 'accepted') {
    return undefined;
  }
  if (parsed.reason === 'time_zone') {
    return 'rule.invalidZone';
  }
  if (parsed.reason === 'density') {
    return 'rule.tooComplex';
  }
  return draft.frequency === 'advanced' ? 'rule.invalid' : 'rule.invalidTime';
}

/**
 * 只把真正变化的字段写进补丁；未改动的时间规则不会被重写。
 * @param draft - 当前表单取值。
 * @param original - 存储任务。
 * @param intervalFromNow - 是否把间隔与编辑过的周期性规则锚定到当前时间。
 * @returns 原子更新补丁。
 */
export function taskDraftPatch(
  draft: TaskEditorDraft,
  original: ScheduleCatalogEntry,
  intervalFromNow = false,
): SchedulePatch {
  const seeded = taskDraft(original);
  const timingChanged = JSON.stringify(timingFromDraft(draft)) !== JSON.stringify(timingFromDraft(seeded));
  const targetChanged = draft.target !== seeded.target || draft.sessionId !== seeded.sessionId || draft.cwd !== seeded.cwd;
  const patch: SchedulePatch = {};
  if (draft.title.trim() !== seeded.title.trim()) {
    patch.title = draft.title.trim();
  }
  if (draft.prompt.trim() !== seeded.prompt.trim()) {
    patch.prompt = draft.prompt.trim();
  }
  if (timingChanged) {
    patch.timing = timingFromDraft(draft, intervalFromNow);
  }
  if (targetChanged) {
    patch.target = draftTarget(draft, original);
  }
  return patch;
}

/**
 * 冲突后按字段组复核：只覆盖用户实际改过的字段。
 * @param draft - 用户当前取值。
 * @param latest - 宿主最新任务。
 * @param changes - 用户改动的字段集合。
 * @returns 合并后的表单取值。
 */
export function reapplyTaskDraft(
  draft: TaskEditorDraft,
  latest: ScheduleCatalogEntry,
  changes: SchedulePatch,
): TaskEditorDraft {
  const { title, prompt, target, sessionId, cwd, ...timing } = draft;
  const {
    title: latestTitle, prompt: latestPrompt, target: latestTarget,
    sessionId: latestSessionId, cwd: latestCwd, ...latestTiming
  } = taskDraft(latest);
  return {
    ...(changes.timing === undefined ? latestTiming : timing),
    title: changes.title === undefined ? latestTitle : title,
    prompt: changes.prompt === undefined ? latestPrompt : prompt,
    ...(changes.target === undefined
      ? { target: latestTarget, sessionId: latestSessionId, cwd: latestCwd }
      : { target, sessionId, cwd }),
  };
}

/**
 * 解析显式的投递目标；目录未变时保留原有的预设。
 * @param draft - 当前表单取值。
 * @param original - 存储任务，供沿用已有预设。
 * @returns 创建与编辑请求使用的目标入参。
 */
export function draftTarget(draft: TaskEditorDraft, original?: ScheduleCatalogEntry): ScheduleTargetRequest {
  if (draft.target === 'session') {
    return { kind: 'session', sessionId: draft.sessionId };
  }
  const previous = original !== undefined && original.target.kind !== 'session' ? original.target.create : undefined;
  const create: { cwd?: string; agentPreset?: string } = {};
  if (draft.cwd !== '') {
    create.cwd = draft.cwd;
  }
  if ((previous?.cwd ?? '') === draft.cwd && previous?.agentPreset !== undefined) {
    create.agentPreset = previous.agentPreset;
  }
  return { kind: draft.target, create };
}

/** 引导式重复方式选项。 */
export type FrequencyChoice = 'weekdays' | TimingDraft['frequency'];

/**
 * 生成引导式重复方式选项的取值与文案键。
 * @returns 按菜单顺序排列的选项。
 */
export function frequencyChoices(): readonly { readonly id: FrequencyChoice; readonly labelKey: CopyKey }[] {
  return [
    { id: 'weekly', labelKey: 'rule.weekly' },
    { id: 'weekdays', labelKey: 'rule.weekdays' },
    { id: 'daily', labelKey: 'rule.daily' },
    { id: 'hourly', labelKey: 'rule.everyHours' },
    { id: 'minutely', labelKey: 'rule.everyMinutes' },
    { id: 'monthly', labelKey: 'host.frequency.monthly' },
    { id: 'once', labelKey: 'rule.once' },
    { id: 'advanced', labelKey: 'host.frequency.advanced' },
  ];
}

/**
 * 判断当前草稿是否正好是周一至周五的每周规则，用于把该组合显示为独立选项。
 * @param draft - 当前表单取值。
 * @returns 是否为周一至周五。
 */
export function isWeekdaysChoice(draft: TimingDraft): boolean {
  return draft.frequency === 'weekly' && draft.weekdays.length === 5
    && [1, 2, 3, 4, 5].every((day) => draft.weekdays.includes(day));
}

/**
 * 切换到自定义模式时填入的初始规则文本。
 * @param draft - 当前表单取值。
 * @param isNewTask - 是否为新任务；决定固定间隔是否锚定到当前分钟。
 * @returns 自定义模式文本框的初始内容。
 */
export function initialCustomRule(draft: TimingDraft, isNewTask: boolean): string {
  return rruleFromDraft(draft, isNewTask);
}

/** 供详情展示的频率文本上下文；与列表共用同一实现。 */
export type { ScheduleTiming };
