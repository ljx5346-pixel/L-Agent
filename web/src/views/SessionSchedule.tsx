/**
 * 会话内定时任务界面：页头时钟入口、会话行标记与悬停任务、创建任务卡片、定时任务触发回合卡片，
 * 以及会话内任务页签（查看与编辑归属本会话的任务）。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client 下的
 * ScheduleCatalogAction.tsx、SessionScheduleMark.tsx、SessionScheduleHover.tsx、
 * ScheduleCreateCard.tsx、ScheduleTurnCard.tsx、schedule-create-card.ts、
 * schedule-turn.ts 与 session-schedule-state.ts（MIT License, Copyright (c) 2026 DeepSeek）。
 * 布局按定稿设计 d-cf7fbad4a4de729c；表单、规则校验与数据访问全部复用 ./schedule 的导出，
 * 本文件只补充会话侧的界面与展示规则。
 */
import { useCallback, useEffect, useId, useMemo, useRef, useState } from 'react';
import type { CSSProperties, KeyboardEvent as ReactKeyboardEvent, ReactNode, RefObject } from 'react';
import { createPortal } from 'react-dom';
import { Clock, Trash2 } from '../components';
import { asRecord, readArray, readNumber, readString } from '../api/parse';
import type {
  ScheduleCatalogEntry,
  ScheduleKind,
  ScheduleStatus,
  ScheduleTarget,
} from '../api/schedule';
import {
  TaskDetail,
  deleteTask,
  formatScheduleFrequency,
  nextRunParts,
  retryCatalog,
  systemFrequencyZone,
  t,
  taskInvolvesSession,
  taskNextRunAt,
  useScheduleCatalog,
  useScheduleTargets,
  type StoredDraft,
  type TaskDetailTab,
} from './schedule';
import { orderSessionScheduleRecords, selectSessionScheduleFacts } from './sessionList';
import type { ChatFlowState, ChatItem } from './session/model';
import './schedule/schedule.css';

/** 会话内定时任务文案：键集与原版 schedule.catalog 词典一致，产品名统一为「定时任务」。 */
const COPY = {
  'trigger.label': '定时任务',
  'trigger.one': '{count} 个定时任务',
  'trigger.other': '{count} 个定时任务',
  'list.loading': '正在加载定时任务…',
  'list.error': '无法加载定时任务。',
  'list.retry': '重试',
  'list.aria': '已开启的定时任务',
  'list.nextRun': '下次运行',
  'list.open': '打开定时任务详情：{title}',
  'list.overdue': '已逾期',
  'delete.action': '删除',
  'delete.pending': '正在删除…',
  'delete.label': '删除定时任务：{title}',
  'delete.failed': '无法删除任务',
  'mark.aria': '{count} 个定时任务',
  'hover.more': '另有 {count} 个任务',
  'card.open': '打开',
  'card.openLabel': '打开任务详情：{title}',
  'card.deleted': '已删除',
  'card.unresolved': '任务信息尚未读取到',
  'reminder.title': '定时任务触发',
  'reminder.batchTitle': '定时任务触发（{count} 个任务）',
  'reminder.label': '定时任务触发',
  'reminder.batchLabel': '定时任务触发（{count} 个任务）',
  'reminder.changeLabel': '定时任务变更通知',
  'reminder.changeTitle': '定时任务变更通知',
  'reminder.changeCreated': '任务已创建',
  'reminder.changeUpdated': '任务已更新',
  'reminder.changeDeleted': '任务已删除',
  'reminder.changeOther': '任务已变更',
  'reminder.unknownTask': '任务已不可用',
  'turns.aria': '定时任务触发回合',
  'cards.aria': '本会话创建的定时任务',
  'tab.label': '定时任务',
  'tab.aria': '会话内的定时任务',
  'tab.list': '本会话的定时任务',
  'tab.loading': '正在加载定时任务…',
  'tab.error': '无法加载定时任务',
  'tab.retry': '重试',
  'tab.empty': '本会话还没有定时任务',
  'tab.emptyHint': '在对话中让智能体创建，或到定时任务页手动创建',
  'tab.missing': '任务已不可用，可能已被删除',
  'tab.back': '返回任务列表',
  'tab.manage': '打开定时任务页',
} as const;

type SessionScheduleCopyKey = keyof typeof COPY;

/**
 * 取一条会话内定时任务文案并按 `{name}` 占位符插值。
 * @param key - 文案键。
 * @param params - 插值参数。
 * @returns 本地化文本。
 */
function s(key: SessionScheduleCopyKey, params?: Readonly<Record<string, string | number>>): string {
  const template: string = COPY[key];
  if (params === undefined) {
    return template;
  }
  return template.replace(/\{(\w+)\}/g, (match, name: string) => {
    const value = params[name];
    return value === undefined ? match : String(value);
  });
}

/** 页头弹层的时钟刷新周期，与原版秒级倒计时一致。 */
const SECOND_MS = 1_000;

/** 列表相对时间的刷新周期，与任务管理页共用同一节拍。 */
const RELATIVE_CLOCK_PERIOD_MS = 30_000;

/** 悬停卡片最多列出的任务条数，超出部分以一行说明。 */
export const SESSION_HOVER_TASK_LIMIT = 2;

/** 对话中创建定时任务的内置工具名。 */
const SCHEDULE_CREATE_TOOL = 'schedule_create';

/** 任务种类取值集合，用于收窄工具结果里的规则。 */
const SCHEDULE_KINDS: readonly ScheduleKind[] = ['after', 'at', 'every', 'daily', 'weekly', 'cron', 'rrule'];

/** 相对时间参考时钟：按固定周期重采样当前时刻。 */
function useScheduleClock(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => { setNow(Date.now()); }, RELATIVE_CLOCK_PERIOD_MS);
    return () => { window.clearInterval(timer); };
  }, []);
  return now;
}

/** 指针按下时落在容器与弹层之外则关闭弹层。 */
function useDismissOnOutsidePointer(
  rootRef: RefObject<HTMLElement | null>,
  menuRef: RefObject<HTMLElement | null>,
  open: boolean,
  dismiss: () => void,
): void {
  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const onPointerDown = (event: PointerEvent): void => {
      const target = event.target as Node | null;
      if (target === null) {
        return;
      }
      if (rootRef.current?.contains(target) === true || menuRef.current?.contains(target) === true) {
        return;
      }
      dismiss();
    };
    document.addEventListener('pointerdown', onPointerDown, true);
    return () => { document.removeEventListener('pointerdown', onPointerDown, true); };
  }, [open, dismiss, rootRef, menuRef]);
}

/* ==================== 对话创建卡片与触发回合 ==================== */

/** 一条定时任务提醒记录，来自提醒消息里的 JSON 字段。 */
export interface ScheduleReminderItem {
  readonly scheduleId: string;
  readonly prompt: string;
  readonly occurrenceAt: string;
}

/** 一条定时任务相关用户消息的解析结果。 */
export type ScheduleReminderView =
  | { readonly kind: 'reminder'; readonly items: readonly ScheduleReminderItem[] }
  | { readonly kind: 'change'; readonly change: string; readonly scheduleId: string; readonly title: string };

/** 触发回合卡片模型：一条消息对应一张卡片。 */
export interface ScheduleReminderTurn {
  readonly key: string;
  readonly seq: number;
  readonly view: ScheduleReminderView;
}

/** 一条 `schedule_create` 结算结果推导出的创建卡片。 */
export interface ScheduleCreateCardModel {
  readonly callId: string;
  /** 创建时的任务标题；目录读取到该任务后以目录的最新标题为准。 */
  readonly title: string;
  /** 从结果 JSON 收窄出的任务规则，用于目录未就绪时展示与频率文案。 */
  readonly task: ScheduleCatalogEntry;
}

function parseJson(text: string): unknown {
  try {
    return JSON.parse(text) as unknown;
  } catch {
    // 流式截断的 JSON 前缀与手工编辑过的会话日志都会走到这里，卡片回退而不是抛错。
    return undefined;
  }
}

/** 取指令的第一行作为标题回退，去掉首尾空白。 */
function firstLine(text: string): string {
  const newline = text.search(/\r?\n/);
  return (newline === -1 ? text : text.slice(0, newline)).trim();
}

function narrowKind(value: string): ScheduleKind | undefined {
  return (SCHEDULE_KINDS as readonly string[]).includes(value) ? (value as ScheduleKind) : undefined;
}

function narrowStatus(value: unknown): ScheduleStatus {
  const status = readString(value);
  return status === 'paused' || status === 'ended' ? status : 'active';
}

function narrowTarget(value: unknown): ScheduleTarget {
  const rec = asRecord(value);
  const kind = readString(rec?.kind) ?? 'new';
  const sessionId = readString(rec?.sessionId);
  return sessionId === undefined ? { kind } : { kind, sessionId };
}

/**
 * 把一个不透明的值收窄为完整的任务规则。
 *
 * 该值来自会话日志里的工具结果 JSON，因此逐项检查 `formatScheduleFrequency` 会读到的字段：
 * 缺少标识或不完整规则返回 undefined，卡片按原版渲染为无任务身份。
 * @param value - 已解析的工具结果 JSON。
 * @returns 收窄后的任务条目，或 undefined。
 */
export function narrowScheduleRecord(value: unknown): ScheduleCatalogEntry | undefined {
  const rec = asRecord(value);
  if (rec === null) {
    return undefined;
  }
  const id = readString(rec.id) ?? '';
  const prompt = readString(rec.prompt) ?? '';
  const scheduledAt = readString(rec.scheduledAt) ?? '';
  const kind = narrowKind(readString(rec.kind) ?? '');
  if (id === '' || prompt === '' || scheduledAt === '' || kind === undefined) {
    return undefined;
  }
  const rawTitle = readString(rec.title) ?? '';
  const title = rawTitle.trim() !== '' ? rawTitle : firstLine(prompt);
  if (title === '') {
    return undefined;
  }
  const base: ScheduleCatalogEntry = {
    id,
    kind,
    title,
    prompt,
    scheduledAt,
    target: narrowTarget(rec.target),
    involvedSessionIds: (readArray(rec.involvedSessionIds) ?? [])
      .filter((entry): entry is string => typeof entry === 'string'),
    status: narrowStatus(rec.status),
  };
  switch (kind) {
    case 'rrule': {
      const rrule = readString(rec.rrule) ?? '';
      return rrule === '' ? undefined : { ...base, rrule };
    }
    case 'after': {
      const afterSeconds = readNumber(rec.afterSeconds);
      return afterSeconds === undefined ? undefined : { ...base, afterSeconds };
    }
    case 'at':
      return base;
    case 'every': {
      const everySeconds = readNumber(rec.everySeconds);
      return everySeconds === undefined ? undefined : { ...base, everySeconds };
    }
    case 'daily': {
      const time = readString(rec.time);
      const timeZone = readString(rec.timeZone);
      return time === undefined || timeZone === undefined ? undefined : { ...base, time, timeZone };
    }
    case 'weekly': {
      const time = readString(rec.time);
      const timeZone = readString(rec.timeZone);
      const rawWeekdays = readArray(rec.weekdays);
      const weekdays = rawWeekdays?.filter((entry): entry is number => typeof entry === 'number');
      if (time === undefined || timeZone === undefined || weekdays === undefined
        || weekdays.length !== (rawWeekdays?.length ?? 0)) {
        return undefined;
      }
      return { ...base, time, timeZone, weekdays };
    }
    case 'cron': {
      const expression = readString(rec.expression);
      const timeZone = readString(rec.timeZone);
      return expression === undefined || timeZone === undefined ? undefined : { ...base, expression, timeZone };
    }
    default:
      return undefined;
  }
}

/**
 * 收集对话流里已结算的 `schedule_create` 结果，推导出创建卡片。
 *
 * 原版由轮次定义把非错误且能收窄出任务的结算结果发布到 turn tail；本项目的对话投影把
 * 工具结果回填进过程组的步骤里，这里按同一条规则筛选，失败或无法收窄的结果不出卡片。
 * @param items - 对话流的条目。
 * @returns 按结算顺序排列的创建卡片。
 */
export function collectScheduleCreateCards(items: readonly ChatItem[]): ScheduleCreateCardModel[] {
  const cards: ScheduleCreateCardModel[] = [];
  for (const item of items) {
    if (item.type !== 'process') {
      continue;
    }
    for (const step of item.group.steps) {
      if (step.type !== 'tool' || step.toolName !== SCHEDULE_CREATE_TOOL) {
        continue;
      }
      if (step.status !== 'done' || step.isError) {
        continue;
      }
      const task = narrowScheduleRecord(parseJson(step.resultContent));
      if (task === undefined) {
        continue;
      }
      cards.push({
        callId: step.toolCallId !== '' ? step.toolCallId : `seq:${step.seq}`,
        title: task.title,
        task,
      });
    }
  }
  return cards;
}

/** 读取 `name: <JSON>` 行的字符串值，值不是 JSON 字符串时原样返回。 */
function jsonField(text: string, name: string): string {
  const line = new RegExp(`^${name}:[ \\t]*(.+)$`, 'm').exec(text)?.[1]?.trim() ?? '';
  if (line === '') {
    return '';
  }
  const parsed = parseJson(line);
  return typeof parsed === 'string' ? parsed : line;
}

/**
 * 解析一条定时任务注入的用户消息。
 *
 * 文本格式来自 internal/schedule/delivery.go 的 RenderReminderFraming、
 * RenderRecurringReminderBatchFraming 与 RenderChangeNotice；不匹配这三种格式时返回 undefined，
 * 普通用户消息保持原样。
 * @param text - 用户消息正文。
 * @returns 解析结果，或 undefined。
 */
export function parseScheduleReminder(text: string): ScheduleReminderView | undefined {
  const trimmed = text.trimStart();
  if (trimmed.startsWith('[SCHEDULE REMINDER]')) {
    const scheduleId = jsonField(trimmed, 'schedule_id_json');
    if (scheduleId === '') {
      return undefined;
    }
    return {
      kind: 'reminder',
      items: [{
        scheduleId,
        prompt: jsonField(trimmed, 'reminder_prompt_json'),
        occurrenceAt: /^occurrence_at:[ \t]*(.+)$/m.exec(trimmed)?.[1]?.trim() ?? '',
      }],
    };
  }
  if (trimmed.startsWith('[SCHEDULE REMINDER BATCH]')) {
    const raw = /^reminders_json:[ \t]*(.+)$/m.exec(trimmed)?.[1] ?? '';
    const items: ScheduleReminderItem[] = [];
    for (const entry of readArray(parseJson(raw)) ?? []) {
      const rec = asRecord(entry);
      const scheduleId = readString(rec?.schedule_id) ?? '';
      if (scheduleId === '') {
        continue;
      }
      items.push({
        scheduleId,
        prompt: readString(rec?.reminder_prompt) ?? '',
        occurrenceAt: readString(rec?.occurrence_at) ?? '',
      });
    }
    return items.length === 0 ? undefined : { kind: 'reminder', items };
  }
  if (trimmed.startsWith('[SCHEDULE CHANGE]')) {
    return {
      kind: 'change',
      change: /^change:[ \t]*(.+)$/m.exec(trimmed)?.[1]?.trim() ?? '',
      scheduleId: jsonField(trimmed, 'schedule_id_json'),
      title: jsonField(trimmed, 'schedule_title_json'),
    };
  }
  return undefined;
}

function reminderLabel(view: ScheduleReminderView): string {
  if (view.kind === 'change') {
    return s('reminder.changeLabel');
  }
  return view.items.length > 1
    ? s('reminder.batchLabel', { count: view.items.length })
    : s('reminder.label');
}

/**
 * 把对话流里的定时任务注入消息改写为简短的中文标记，并收集触发回合卡片。
 *
 * 原版由会话消息节点渲染触发回合；本项目的消息流渲染器不在本片范围内，因此这里把机器格式的
 * 注入文本改写为可读标签，并把原始解析结果交给卡片区渲染，指令原文仍保留在卡片中。
 * @param flow - 当前对话流。
 * @returns 改写后的对话流（无注入消息时为原引用）与触发回合卡片。
 */
export function rewriteScheduleReminders(
  flow: ChatFlowState,
): { readonly flow: ChatFlowState; readonly turns: readonly ScheduleReminderTurn[] } {
  const turns: ScheduleReminderTurn[] = [];
  let changed = false;
  const items = flow.items.map((item) => {
    if (item.type !== 'user') {
      return item;
    }
    const view = parseScheduleReminder(item.text);
    if (view === undefined) {
      return item;
    }
    changed = true;
    turns.push({ key: `schedule-turn:${item.id}`, seq: item.seq, view });
    return { ...item, text: reminderLabel(view) };
  });
  return { flow: changed ? { ...flow, items } : flow, turns };
}

function changeLabel(change: string): string {
  if (change === 'created') {
    return s('reminder.changeCreated');
  }
  if (change === 'updated') {
    return s('reminder.changeUpdated');
  }
  if (change === 'deleted') {
    return s('reminder.changeDeleted');
  }
  return s('reminder.changeOther');
}

export interface SessionScheduleTurnsProps {
  /** 触发回合卡片，由 `rewriteScheduleReminders` 给出。 */
  readonly turns: readonly ScheduleReminderTurn[];
  /** 打开指定任务的详情。 */
  readonly onOpenTask: (taskId: string) => void;
}

/**
 * 渲染定时任务触发回合卡片：每条注入消息一张，任务已从目录消失时标注为已删除且不再提供打开动作。
 * @param props - 卡片清单与打开任务回调。
 * @returns 卡片列表，没有触发回合时不渲染。
 */
export function SessionScheduleTurns({ turns, onOpenTask }: SessionScheduleTurnsProps): ReactNode {
  const catalog = useScheduleCatalog();
  const zone = useMemo(() => systemFrequencyZone(), []);
  if (turns.length === 0) {
    return null;
  }
  const byId = new Map(catalog.records.map((record) => [record.id, record] as const));
  return (
    <div className="ma-session-schedule-turns" aria-label={s('turns.aria')}>
      {turns.map((turn) => (
        <div key={turn.key} className="ma-session-schedule-card" data-schedule-turn={turn.view.kind}>
          <span className="ma-session-schedule-card__glyph" aria-hidden="true">
            <Clock size={16} />
          </span>
          <span className="ma-session-schedule-card__body">
            {turn.view.kind === 'change' ? (
              <>
                <span className="ma-session-schedule-card__title">{s('reminder.changeTitle')}</span>
                <span className="ma-session-schedule-card__meta">
                  {`${changeLabel(turn.view.change)} · ${turn.view.title || turn.view.scheduleId}`}
                </span>
              </>
            ) : (
              <>
                <span className="ma-session-schedule-card__title">
                  {turn.view.items.length > 1
                    ? s('reminder.batchTitle', { count: turn.view.items.length })
                    : s('reminder.title')}
                </span>
                {turn.view.items.map((item) => {
                  const record = byId.get(item.scheduleId);
                  return (
                    <span
                      key={`${turn.key}:${item.scheduleId}`}
                      className="ma-session-schedule-card__task"
                      data-session-schedule-task={item.scheduleId}
                    >
                      <span className="ma-session-schedule-card__task-name">
                        {record === undefined ? s('reminder.unknownTask') : record.title}
                      </span>
                      <span className="ma-session-schedule-card__meta">
                        {record === undefined
                          ? (catalog.settled ? s('card.deleted') : s('card.unresolved'))
                          : formatScheduleFrequency(record, zone)}
                      </span>
                      {record !== undefined && (
                        <button
                          type="button"
                          className="ma-session-schedule-card__open"
                          aria-label={s('card.openLabel', { title: record.title })}
                          onClick={() => { onOpenTask(record.id); }}
                        >
                          {s('card.open')}
                        </button>
                      )}
                      {item.prompt !== '' && (
                        <span className="ma-session-schedule-card__prompt">{item.prompt}</span>
                      )}
                    </span>
                  );
                })}
              </>
            )}
          </span>
        </div>
      ))}
    </div>
  );
}

export interface SessionScheduleCreateCardsProps {
  /** 创建卡片，由 `collectScheduleCreateCards` 给出。 */
  readonly cards: readonly ScheduleCreateCardModel[];
  /** 打开指定任务的详情。 */
  readonly onOpenTask: (taskId: string) => void;
}

/**
 * 渲染“通过对话创建定时任务”卡片。
 *
 * 与原版一致：卡片挂载时请求一次晚于自己的目录读取，只有该读取落定后才能断言任务已删除；
 * 读取未落定或失败时保留创建调用写下的规则与打开动作，读取到任务后以目录的最新标题与频率为准。
 * @param props - 卡片清单与打开任务回调。
 * @returns 卡片列表，没有创建卡片时不渲染。
 */
export function SessionScheduleCreateCards(props: SessionScheduleCreateCardsProps): ReactNode {
  if (props.cards.length === 0) {
    return null;
  }
  return <CreateCardsBody {...props} />;
}

function CreateCardsBody({ cards, onOpenTask }: SessionScheduleCreateCardsProps): ReactNode {
  const catalog = useScheduleCatalog();
  const zone = useMemo(() => systemFrequencyZone(), []);
  // 卡片带着创建调用写下的规则，因此只有卡片出现之后发出的读取才能断言某个任务已消失。
  const requestAtMount = useRef(catalog.readRequest).current;
  useEffect(() => {
    void retryCatalog(requestAtMount);
  }, [requestAtMount]);
  const records = catalog.settled && catalog.readSettled > requestAtMount ? catalog.records : undefined;
  return (
    <div className="ma-session-schedule-cards" aria-label={s('cards.aria')}>
      {cards.map((card) => {
        const current = records === undefined
          ? undefined
          : records.find((record) => record.id === card.task.id) ?? null;
        const deleted = current === null;
        const task = current ?? card.task;
        const title = current === undefined || current === null ? card.title : current.title;
        const openable = !deleted;
        return (
          <div key={card.callId} className="ma-session-schedule-card" data-tool={SCHEDULE_CREATE_TOOL}>
            <span className="ma-session-schedule-card__glyph" aria-hidden="true">
              <Clock size={18} />
            </span>
            <span className="ma-session-schedule-card__body">
              <span className="ma-session-schedule-card__title">{title}</span>
              <span className="ma-session-schedule-card__meta">
                {deleted ? s('card.deleted') : formatScheduleFrequency(task, zone)}
              </span>
            </span>
            {openable && (
              <button
                type="button"
                className="ma-session-schedule-card__open"
                aria-label={s('card.openLabel', { title })}
                onClick={() => { onOpenTask(card.task.id); }}
              >
                {s('card.open')}
              </button>
            )}
          </div>
        );
      })}
    </div>
  );
}

/* ==================== 页头时钟入口 ==================== */

export interface SessionScheduleHeaderEntryProps {
  /** 当前会话标识；为空串时不渲染入口。 */
  readonly sessionId: string;
  /** 会话是否处于打开状态；未打开时收起弹层且不渲染入口。缺省为 true。 */
  readonly active?: boolean;
  /** 打开指定任务的详情。 */
  readonly onOpenTask: (taskId: string) => void;
}

/**
 * 会话页头的定时任务时钟入口。
 *
 * 原版行为逐项保留：首次读取成功前或没有已开启的关联任务时不渲染入口；只有一个任务且读取已落定时
 * 直接打开该任务详情，多个任务时展开弹层列出全部已开启任务，可打开或删除，读取失败时给出重试。
 * @param props - 会话标识、会话是否打开与打开任务回调。
 * @returns 时钟入口及其弹层，或什么都不渲染。
 */
export function SessionScheduleHeaderEntry({
  sessionId,
  active = true,
  onOpenTask,
}: SessionScheduleHeaderEntryProps): ReactNode {
  const catalog = useScheduleCatalog();
  const { status, deleting } = catalog;
  const facts = useMemo(() => selectSessionScheduleFacts(catalog, sessionId), [catalog, sessionId]);
  const [open, setOpen] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const [deleteFailed, setDeleteFailed] = useState(false);
  const [position, setPosition] = useState<{ top: number; left: number } | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  const triggerRef = useRef<HTMLButtonElement>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  const mounted = useRef(true);
  const anchorName = `ma-session-schedule-${useId().replace(/:/g, '')}`;
  const zone = useMemo(() => systemFrequencyZone(), []);
  const dismiss = useCallback(() => { setOpen(false); }, []);

  useDismissOnOutsidePointer(rootRef, menuRef, open, dismiss);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    if (!open) {
      return undefined;
    }
    setNow(Date.now());
    const timer = window.setInterval(() => { setNow(Date.now()); }, SECOND_MS);
    return () => { window.clearInterval(timer); };
  }, [open]);

  useEffect(() => {
    if (active || !open) {
      return;
    }
    setOpen(false);
  }, [active, open]);

  // 切换会话时收起弹层并清掉删除提示，避免上一个会话的状态残留。
  useEffect(() => {
    setOpen(false);
    setDeleteFailed(false);
  }, [sessionId]);

  useEffect(() => {
    if (!deleteFailed) {
      return undefined;
    }
    const timer = window.setTimeout(() => { setDeleteFailed(false); }, 3000);
    return () => { window.clearTimeout(timer); };
  }, [deleteFailed]);

  const rows = useMemo(() => orderSessionScheduleRecords(facts.records, now), [facts.records, now]);

  useEffect(() => {
    if (!open) {
      setPosition(null);
      return undefined;
    }
    const place = (): void => {
      const anchor = triggerRef.current;
      const menu = menuRef.current;
      if (anchor === null || menu === null) {
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const width = menu.offsetWidth > 0 ? menu.offsetWidth : 336;
      const height = menu.offsetHeight > 0 ? menu.offsetHeight : 320;
      const margin = 16;
      const gap = 5;
      const left = Math.min(Math.max(rect.left, margin), Math.max(margin, window.innerWidth - width - margin));
      const below = rect.bottom + gap;
      const above = rect.top - gap - height;
      const fitsBelow = below + height <= window.innerHeight - margin;
      setPosition({
        top: fitsBelow || above < margin
          ? Math.min(below, Math.max(margin, window.innerHeight - height - margin))
          : above,
        left,
      });
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, rows.length, status]);

  if (!active) {
    return null;
  }
  // 只有一个任务且读取已落定时直接打开详情；读取未落定前保持可展开，弹层里显示加载行。
  const soleTask = status === 'ready' && facts.records.length === 1 ? facts.records[0] : undefined;
  const expandable = soleTask === undefined || open;
  // 入口只在有可打开的任务或读取失败可重试时出现：空的首读不应闪出随后消失的按钮。
  if (facts.records.length === 0 && status !== 'error') {
    return null;
  }
  const known = facts.records.length;
  const triggerLabel = known === 0
    ? s('trigger.label')
    : s(known === 1 ? 'trigger.one' : 'trigger.other', { count: known });

  const openTask = (id: string): void => {
    setOpen(false);
    onOpenTask(id);
  };

  const onKeyDown = (event: ReactKeyboardEvent<HTMLElement>): void => {
    if (event.key !== 'Escape' || !open) {
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    setOpen(false);
    triggerRef.current?.focus();
  };

  const remove = (id: string): void => {
    void deleteTask(id).then((outcome) => {
      if (outcome === 'failed' && mounted.current) {
        setDeleteFailed(true);
      }
    });
  };

  const menu = open
    ? createPortal(
      <ul
        ref={menuRef}
        className="ma-session-schedule__menu"
        style={{
          top: position?.top ?? 0,
          left: position?.left ?? 0,
          visibility: position === null ? 'hidden' : undefined,
        }}
        aria-label={s('list.aria')}
        onKeyDown={onKeyDown}
      >
        {status === 'loading' && <li className="ma-session-schedule__row" role="status">{s('list.loading')}</li>}
        {status === 'error' && (
          <li className="ma-session-schedule__row">
            <span role="alert">{s('list.error')}</span>
            <button type="button" className="ma-session-schedule__retry" onClick={() => { void retryCatalog(); }}>
              {s('list.retry')}
            </button>
          </li>
        )}
        {deleteFailed && (
          <li className="ma-session-schedule__row ma-session-schedule__row--danger" role="alert">
            {s('delete.failed')}
          </li>
        )}
        {rows.map((record) => {
          const nextRunAt = taskNextRunAt(record);
          const overdue = Date.parse(nextRunAt) <= now;
          const nextRun = nextRunParts(nextRunAt, now);
          return (
            <li
              key={record.id}
              className={[
                'ma-session-schedule__row',
                'ma-session-schedule__row--task',
                overdue ? 'ma-session-schedule__row--overdue' : '',
              ].filter(Boolean).join(' ')}
            >
              <span className="ma-session-schedule__body">
                <button
                  type="button"
                  className="ma-session-schedule__open"
                  aria-label={s('list.open', { title: record.title })}
                  onClick={() => { openTask(record.id); }}
                >
                  <span className="ma-session-schedule__title">{record.title}</span>
                </button>
                <span className={overdue ? 'ma-session-schedule__meta ma-session-schedule__meta--overdue' : 'ma-session-schedule__meta'}>
                  {formatScheduleFrequency(record, zone)}
                </span>
                <span className={overdue ? 'ma-session-schedule__next ma-session-schedule__meta--overdue' : 'ma-session-schedule__next'}>
                  <span>{`${s('list.nextRun')} `}</span>
                  <time dateTime={nextRunAt}>{nextRun.absolute}</time>
                  <span className="ma-session-schedule__relative">{nextRun.relative}</span>
                </span>
              </span>
              <button
                type="button"
                className="ma-session-schedule__delete"
                aria-label={s('delete.label', { title: record.title })}
                title={s(deleting.includes(record.id) ? 'delete.pending' : 'delete.action')}
                disabled={deleting.includes(record.id)}
                onClick={() => { remove(record.id); }}
              >
                <Trash2 size={14} />
              </button>
            </li>
          );
        })}
      </ul>,
      document.body,
    )
    : null;

  return (
    <div ref={rootRef} className="ma-session-schedule__root" style={{ anchorName } as CSSProperties} onKeyDown={onKeyDown}>
      <button
        ref={triggerRef}
        type="button"
        className="ma-session-schedule__trigger"
        data-schedule-reminder-entry=""
        aria-expanded={expandable ? open : undefined}
        aria-label={triggerLabel}
        title={triggerLabel}
        onClick={() => {
          if (expandable) {
            setNow(Date.now());
            setOpen((value) => !value);
            return;
          }
          setNow(Date.now());
          openTask(soleTask.id);
        }}
      >
        <Clock size={16} aria-hidden="true" />
      </button>
      {menu}
    </div>
  );
}

/* ==================== 会话行标记与悬停任务 ==================== */

export interface SessionScheduleMarkProps {
  /** 会话标识。 */
  readonly sessionId: string;
  /**
   * 该行当前是否处于空闲主状态；只有空闲行才在行首渲染时钟标记，避免与状态点争用同一格。
   * 缺省为 true。
   */
  readonly idle?: boolean;
}

/**
 * 会话行的定时任务时钟标记：该会话存在已开启任务时渲染。
 * 标记自身不激活会话，按下时阻止事件继续冒泡到行上。
 * @param props - 会话标识。
 * @returns 标记，或没有已开启任务时不渲染。
 */
export function SessionScheduleMark({ sessionId, idle = true }: SessionScheduleMarkProps): ReactNode {
  const catalog = useScheduleCatalog();
  const facts = useMemo(() => selectSessionScheduleFacts(catalog, sessionId), [catalog, sessionId]);
  if (!idle || !facts.hasActive) {
    return null;
  }
  return (
    <span
      className="ma-session-schedule-mark"
      data-session-schedule-mark=""
      onClick={(event) => { event.stopPropagation(); }}
    >
      <Clock size={14} aria-hidden="true" />
      <span className="ma-session-schedule-mark__label">{s('mark.aria', { count: facts.records.length })}</span>
    </span>
  );
}

/**
 * 会话行悬停卡片里的定时任务区：按到期优先列出最多两条任务，其余以一行说明。
 * 参考时钟只在挂载时采样一次，指针停留期间「下次运行」的距离文案不漂移。
 * @param props - 会话标识。
 * @returns 任务行与省略说明，或没有已开启任务时不渲染。
 */
export function SessionScheduleHoverTasks({ sessionId }: SessionScheduleMarkProps): ReactNode {
  const catalog = useScheduleCatalog();
  const facts = useMemo(() => selectSessionScheduleFacts(catalog, sessionId), [catalog, sessionId]);
  const [now] = useState(() => Date.now());
  const zone = useMemo(() => systemFrequencyZone(), []);
  if (!facts.hasActive) {
    return null;
  }
  const ordered = orderSessionScheduleRecords(facts.records, now);
  const shown = ordered.slice(0, SESSION_HOVER_TASK_LIMIT);
  const omitted = ordered.length - shown.length;
  return (
    <div className="ma-session-schedule-hover" data-session-schedule-tasks="">
      {shown.map((record) => {
        const nextRunAt = taskNextRunAt(record);
        const nextRun = nextRunParts(nextRunAt, now);
        return (
          <div className="ma-session-schedule-hover__task" key={record.id} data-session-schedule-task="">
            <span className="ma-session-schedule-hover__icon" aria-hidden="true"><Clock size={12} /></span>
            <span className="ma-session-schedule-hover__body">
              <span className="ma-session-schedule-hover__name">{record.title}</span>
              <span className="ma-session-schedule-hover__timing">
                {`${formatScheduleFrequency(record, zone)} · `}
                <time dateTime={nextRunAt}>{nextRun.absolute}</time>
                {' '}
                <span className="ma-session-schedule-hover__relative">{nextRun.relative}</span>
              </span>
            </span>
          </div>
        );
      })}
      {omitted > 0 && (
        <div className="ma-session-schedule-hover__omitted">{s('hover.more', { count: omitted })}</div>
      )}
    </div>
  );
}

/* ==================== 会话内任务页签 ==================== */

export interface SessionScheduleTabProps {
  /** 当前会话标识。 */
  readonly sessionId: string;
  /** 需要定位的任务标识；定位后由上层清空。 */
  readonly focusTaskId?: string | null;
  /** 定位请求落定后回调，让上层清掉一次性定位。 */
  readonly onFocusConsumed?: () => void;
  /** 打开任务管理页；未提供时快捷入口不显示。 */
  readonly onOpenSchedule?: () => void;
  /** 打开关联会话。 */
  readonly onOpenSession: (id: string) => void;
}

/**
 * 会话内的定时任务页签：列出归属本会话的任务，并复用任务管理页的详情组件查看、编辑与删除。
 *
 * 切换会话时清空选中与草稿，避免跨会话状态残留；被删除的任务在权威读取落定后显示缺失态，
 * 读取未落定前不误判。
 * @param props - 会话标识、一次性定位与跳转回调。
 * @returns 任务列表与详情两栏，或加载、失败、空态。
 */
export function SessionScheduleTab({
  sessionId,
  focusTaskId = null,
  onFocusConsumed,
  onOpenSchedule,
  onOpenSession,
}: SessionScheduleTabProps): ReactNode {
  const catalog = useScheduleCatalog();
  const { status, deleting, records } = catalog;
  const { targets, projects, sessionTitles, availableSessionIds } = useScheduleTargets();
  const now = useScheduleClock();
  const zone = useMemo(() => systemFrequencyZone(), []);
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [detailTab, setDetailTab] = useState<TaskDetailTab>('rule');
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const [drafts, setDrafts] = useState<Record<string, StoredDraft | undefined>>({});
  // 选中一个目录里暂时没有的任务时记下当时的读取序号：只有更晚的读取落定后才能断言任务已消失。
  const [missingBaseline, setMissingBaseline] = useState<number | null>(null);

  useEffect(() => {
    setSelectedId(null);
    setConfirmId(null);
    setDetailTab('rule');
    setDrafts({});
    setMissingBaseline(null);
  }, [sessionId]);

  useEffect(() => {
    if (focusTaskId === null || focusTaskId === '') {
      return;
    }
    setSelectedId(focusTaskId);
    setDetailTab('rule');
    onFocusConsumed?.();
  }, [focusTaskId, onFocusConsumed]);

  const rows = useMemo(
    () => orderSessionScheduleRecords(records.filter((record) => taskInvolvesSession(record, sessionId)), now),
    [records, sessionId, now],
  );
  const selected = selectedId === null ? undefined : records.find((record) => record.id === selectedId);
  const missingAnswered = catalog.settled
    && catalog.readSettled > (missingBaseline ?? catalog.readRequest);
  const missing = selectedId !== null && selected === undefined && missingAnswered;

  useEffect(() => {
    if (selectedId === null || selected !== undefined) {
      if (missingBaseline !== null) {
        setMissingBaseline(null);
      }
      return;
    }
    if (missingBaseline === null) {
      setMissingBaseline(catalog.readRequest);
    }
  }, [selectedId, selected, missingBaseline, catalog.readRequest]);

  useEffect(() => {
    // 保留的记录里没有这个任务，且还没有晚于基线的成功读取：主动请求一次，读取落定后再判定缺失。
    if (selectedId === null || selected !== undefined || missingBaseline === null || missingAnswered) {
      return;
    }
    void retryCatalog(missingBaseline);
  }, [selectedId, selected, missingBaseline, missingAnswered]);

  useEffect(() => {
    if (status !== 'ready') {
      return;
    }
    if (confirmId !== null && records.every((record) => record.id !== confirmId)) {
      setConfirmId(null);
    }
  }, [status, confirmId, records]);

  const closeDetail = useCallback((): void => {
    setSelectedId(null);
    setConfirmId(null);
    setDetailTab('rule');
  }, []);

  return (
    <div className="ma-session-schedule-tab" aria-label={s('tab.aria')}>
      <div className="ma-session-schedule-tab__list">
        <header className="ma-session-schedule-tab__head">
          <span className="ma-session-schedule-tab__heading">{s('tab.list')}</span>
          {onOpenSchedule !== undefined && (
            <button type="button" className="ma-session-schedule-tab__link" onClick={onOpenSchedule}>
              {s('tab.manage')}
            </button>
          )}
        </header>
        {status === 'loading' && rows.length === 0 && (
          <p className="ma-session-schedule-tab__note" role="status">{s('tab.loading')}</p>
        )}
        {status === 'error' && (
          <div className="ma-session-schedule-tab__note" role="alert">
            <span>{s('tab.error')}</span>
            <button type="button" className="ma-session-schedule-tab__link" onClick={() => { void retryCatalog(); }}>
              {s('tab.retry')}
            </button>
          </div>
        )}
        {status === 'ready' && rows.length === 0 && (
          <div className="ma-session-schedule-tab__empty" role="status">
            <Clock size={20} aria-hidden="true" />
            <p>{s('tab.empty')}</p>
            <p className="ma-session-schedule-tab__hint">{s('tab.emptyHint')}</p>
          </div>
        )}
        <ul className="ma-session-schedule-tab__rows" aria-label={s('tab.list')} aria-busy={status === 'loading'}>
          {rows.map((record) => {
            const nextRunAt = taskNextRunAt(record);
            const nextRun = nextRunParts(nextRunAt, now);
            const active = selectedId === record.id;
            return (
              <li key={record.id}>
                <button
                  type="button"
                  className={[
                    'ma-session-schedule-tab__row',
                    active ? 'ma-session-schedule-tab__row--selected' : '',
                    record.status !== 'active' ? 'ma-session-schedule-tab__row--inactive' : '',
                  ].filter(Boolean).join(' ')}
                  aria-expanded={active}
                  onClick={() => {
                    setSelectedId(record.id);
                    setConfirmId(null);
                    setDetailTab('rule');
                  }}
                >
                  <span className="ma-session-schedule-tab__glyph" aria-hidden="true"><Clock size={15} /></span>
                  <span className="ma-session-schedule-tab__content">
                    <span className="ma-session-schedule-tab__title">{record.title}</span>
                    <span className="ma-session-schedule-tab__summary">
                      {record.status !== 'active' && (
                        <span className="ma-session-schedule-tab__meta">{t(`status.${record.status}`)}</span>
                      )}
                      <span className="ma-session-schedule-tab__meta">{formatScheduleFrequency(record, zone)}</span>
                      {record.status === 'active' && (
                        <span className="ma-session-schedule-tab__meta">
                          {t('list.nextPrefix')}
                          <time dateTime={nextRunAt}>{nextRun.absolute}</time>
                          {' '}
                          <span>{nextRun.relative}</span>
                        </span>
                      )}
                    </span>
                  </span>
                </button>
              </li>
            );
          })}
        </ul>
      </div>

      <div className="ma-session-schedule-tab__detail-pane">
        {missing ? (
          <div className="ma-session-schedule-tab__empty" role="status">
            <Clock size={24} aria-hidden="true" />
            <p>{s('tab.missing')}</p>
            <button type="button" className="ma-session-schedule-tab__link" onClick={closeDetail}>
              {s('tab.back')}
            </button>
          </div>
        ) : selected !== undefined ? (
          // .ma-schedule 作用域给详情内的表单控件提供样式；只包详情，不影响页签外壳。
          <div className="ma-schedule ma-session-schedule-tab__detail">
            <TaskDetail
              task={selected}
              authoritative
              status={status}
              deleting={deleting}
              tab={detailTab}
              onTabChange={setDetailTab}
              confirmId={confirmId}
              onConfirm={setConfirmId}
              onDeleted={closeDetail}
              onClose={closeDetail}
              projects={projects}
              targets={targets}
              sessionTitles={sessionTitles}
              availableSessionIds={availableSessionIds}
              onOpenSession={onOpenSession}
              storedDraft={drafts[selected.id]}
              onStoreDraft={(value) => {
                setDrafts((current) => ({ ...current, [selected.id]: value }));
              }}
            />
          </div>
        ) : (
          <div className="ma-session-schedule-tab__placeholder" role="status">
            {rows.length === 0 ? s('tab.empty') : t('detail.label')}
          </div>
        )}
      </div>
    </div>
  );
}
