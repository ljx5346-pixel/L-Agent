/**
 * 单个任务的详情：规则表单、运行记录、编辑保存、立即执行、暂停恢复与删除确认。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/TaskDetail.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。原版把草稿保存在框架 store 里跨导航保留，
 * 本项目由管理页持有草稿状态并传入，新建与已有任务共用同一可编辑页。
 */
import { useEffect, useMemo, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import { Clock, Loader2, PauseCircle, Play, Trash2, X } from '../../components';
import type { ScheduleCatalogEntry, SchedulePatch } from '../../api/schedule';
import {
  createTask,
  deleteTask,
  editTask,
  loadNewSessionInterval,
  retryCatalog,
  runTask,
  type HostEditFailure,
  type HostRunFailure,
  type TaskCreateOutcome,
} from './catalog';
import { t } from './copy';
import { DeliveryHistory } from './DeliveryHistory';
import {
  draftTarget,
  newTaskDraft,
  reapplyTaskDraft,
  taskDraft,
  taskDraftIssue,
  taskDraftPatch,
} from './draft';
import type { ProjectChoices, TaskEditorDraft } from './draft';
import { timingFromDraft } from './editorTiming';
import { formatAvailableAt, nextRunParts, recordTimeZone } from './format';
import { NewSessionLimit } from './NewSessionLimit';
import { sessionLinkStateOf } from './targets';
import type { ScheduleTargetsSnapshot } from './targets';
import { TaskEditorFields } from './TaskEditorFields';
import { taskNextRunAt, taskSessionId } from './record';

/** 详情页的两个视图。 */
export type TaskDetailTab = 'rule' | 'records';

/** 失败提示：宿主拒绝编辑或运行的原因，创建失败原因，或关联行已消失。 */
type DetailFailure = HostEditFailure | HostRunFailure | 'detail.missing' | 'host.createError';

export interface TaskDetailProps {
  /** 要展示的存储任务；新建时省略。 */
  readonly task?: ScheduleCatalogEntry | undefined;
  /** 存储任务是否仍在权威目录中。 */
  readonly authoritative?: boolean;
  /** 目录查询状态；加载中会禁用已存任务的操作。 */
  readonly status: 'loading' | 'ready' | 'error';
  /** 正在删除的任务标识。 */
  readonly deleting: readonly string[];
  /** 当前视图。 */
  readonly tab: TaskDetailTab;
  readonly onTabChange: (tab: TaskDetailTab) => void;
  /** 已请求删除确认的任务标识。 */
  readonly confirmId: string | null;
  readonly onConfirm: (id: string | null) => void;
  /** 删除落定后离开详情。 */
  readonly onDeleted: () => void;
  /** 关闭详情；没有列表可返回时不传。 */
  readonly onClose?: () => void;
  /** 新建任务的表单草稿与变更回调，由管理页持有以在详情切换时保留输入。 */
  readonly draft?: TaskEditorDraft;
  /** 新建草稿的基线（未改动时的初始值），用于判断是否有改动。 */
  readonly draftBaseline?: TaskEditorDraft;
  readonly onDraftChange?: (draft: TaskEditorDraft) => void;
  /** 编辑任务时保留的草稿，按任务标识索引。 */
  readonly storedDraft?: StoredDraft | undefined;
  readonly onStoreDraft?: (draft: StoredDraft | undefined) => void;
  /** 新建成功后回调，携带宿主返回的任务。 */
  readonly onCreated?: (task: ScheduleCatalogEntry) => void;
  readonly projects: ProjectChoices;
  readonly targets: ScheduleTargetsSnapshot;
  readonly sessionTitles: Readonly<Record<string, string>>;
  readonly availableSessionIds: readonly string[];
  /** 打开关联会话。 */
  readonly onOpenSession: (id: string) => void;
}

/** 页面为一条任务保留的表单状态。 */
export interface StoredDraft {
  readonly draft: TaskEditorDraft;
  /** 该草稿基于的存储任务修订。 */
  readonly base: ScheduleCatalogEntry | undefined;
  readonly pending?: boolean;
  readonly failure?: HostEditFailure | 'host.createError';
}

/** 新建任务的基线草稿，供「是否有改动」的比较。 */
export function initialNewDraft(): TaskEditorDraft {
  return newTaskDraft();
}

/**
 * 渲染一条新建或已有任务的规则表单或运行记录。
 * @param props - 任务、目录状态、视图、确认框与动作。
 * @returns 详情区域及其删除确认对话框。
 */
export function TaskDetail(props: TaskDetailProps): ReactNode {
  return <TaskDetailView key={props.task === undefined ? 'new' : `task:${props.task.id}`} {...props} />;
}

function TaskDetailView(props: TaskDetailProps): ReactNode {
  const {
    task, authoritative = false, status, deleting, tab, onTabChange, confirmId, onConfirm,
    onDeleted, onClose, onCreated, projects, targets, sessionTitles,
    availableSessionIds, onOpenSession,
  } = props;
  const isNew = task === undefined;
  const stored = isNew ? undefined : props.storedDraft;
  const [localInitial] = useState<TaskEditorDraft>(() => newTaskDraft());
  // 管理页传入基线与草稿时以传入值为准（切换任务后仍保留输入），否则用本组件的局部状态。
  const initial = props.draftBaseline ?? localInitial;
  const [localDraft, setLocalDraft] = useState<TaskEditorDraft>(localInitial);
  const newDraft = props.draft ?? localDraft;
  const setNewDraft = (value: TaskEditorDraft): void => {
    setLocalDraft(value);
    props.onDraftChange?.(value);
  };
  const base = stored?.base ?? task;
  const input = stored?.draft ?? (isNew ? newDraft : taskDraft(task));
  const draft = isNew && input.cwd === '' ? { ...input, cwd: projects.defaultCwd } : input;
  const changes = useMemo<SchedulePatch | undefined>(
    () => (base === undefined ? undefined : taskDraftPatch(draft, base)),
    [draft, base],
  );
  const dirty = base === undefined
    ? JSON.stringify(draft) !== JSON.stringify({ ...initial, cwd: initial.cwd || projects.defaultCwd })
    : changes !== undefined && Object.keys(changes).length > 0;
  const issue = dirty ? taskDraftIssue(draft, changes) : undefined;
  const valid = issue === undefined;

  const [actionPending, setActionPending] = useState(false);
  const [actionFailure, setActionFailure] = useState<DetailFailure | null>(null);
  const [menuOpen, setMenuOpen] = useState(false);
  const moreRef = useRef<HTMLButtonElement>(null);
  const panelRef = useRef<HTMLElement>(null);
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    panelRef.current?.focus({ preventScroll: true });
    return () => { mounted.current = false; };
  }, []);

  const floorEndsAt = task?.deliveryFloorEndsAt === undefined ? undefined : Date.parse(task.deliveryFloorEndsAt);
  // 在投递下界结束时刻额外采样一次，让「立即执行」在下界一过就可用，而不是等到下一个周期。
  const now = useRelativeClock(floorEndsAt);
  const deletingTask = task !== undefined && deleting.includes(task.id);
  const saving = stored?.pending === true;
  const pending = actionPending || saving;
  const busy = pending || deletingTask || (task !== undefined && status === 'loading');
  const executionActive = task?.executionActive === true;
  const deliveryFloor = floorEndsAt !== undefined && floorEndsAt > now;
  const linkedId = task === undefined ? undefined : taskSessionId(task);
  const linkedText = linkedId === undefined ? '' : sessionTitles[linkedId] ?? linkedId;
  const linkedState = linkedId === undefined ? 'unavailable' : sessionLinkStateOf(linkedId, targets);
  // 宿主拒绝向已归档目标投递；当前宿主未实现归档，保留判定以免将来漏掉限制。
  const targetArchived = task !== undefined && task.target.kind !== 'new' && linkedState === 'archived';
  const runHeld = busy || dirty || executionActive || targetArchived || !authoritative;
  const failure: DetailFailure | null = !pending && dirty && base !== undefined && task !== undefined
    && base.updatedAt !== task.updatedAt
    ? 'host.conflict'
    : actionFailure ?? stored?.failure ?? null;
  const nextRunAt = task === undefined ? '' : taskNextRunAt(task);
  const next = task === undefined ? undefined : nextRunParts(nextRunAt, now);

  const setDraft = (value: TaskEditorDraft): void => {
    setActionFailure(null);
    if (isNew) {
      setNewDraft(value);
      return;
    }
    props.onStoreDraft?.({
      draft: value,
      base,
      ...(stored?.failure === 'host.conflict' ? { failure: stored.failure } : {}),
    });
  };

  const reset = (): void => {
    setActionFailure(null);
    if (isNew) {
      setNewDraft({ ...initial, cwd: initial.cwd || projects.defaultCwd });
      return;
    }
    props.onStoreDraft?.(undefined);
  };

  const save = async (): Promise<void> => {
    setActionFailure(null);
    if (isNew) {
      setActionPending(true);
      const outcome: TaskCreateOutcome = await createTask({
        title: draft.title.trim(),
        prompt: draft.prompt.trim(),
        timing: timingFromDraft(draft, true),
        target: draftTarget(draft),
      });
      if (!mounted.current) {
        return;
      }
      setActionPending(false);
      if ('created' in outcome) {
        setNewDraft(initial);
        onCreated?.(outcome.created);
      } else {
        setActionFailure(outcome.failed);
      }
      return;
    }
    const existing = task as ScheduleCatalogEntry;
    // 补丁与修订检查都基于草稿的基线，冲突复核后基线会更新为宿主最新值。
    const existingBase = base ?? existing;
    props.onStoreDraft?.({ draft, base, pending: true });
    const outcome = await editTask({
      id: existing.id,
      action: 'update',
      patch: taskDraftPatch(draft, existingBase, true),
      expectedUpdatedAt: existingBase.updatedAt ?? null,
    });
    if (!mounted.current) {
      return;
    }
    if (outcome === 'saved') {
      props.onStoreDraft?.(undefined);
      panelRef.current?.focus({ preventScroll: true });
      return;
    }
    props.onStoreDraft?.({ draft, base, failure: outcome.failed });
  };

  const setActive = async (target: ScheduleCatalogEntry): Promise<void> => {
    setActionPending(true);
    const outcome = await editTask({
      id: target.id,
      action: 'update',
      patch: { active: target.status !== 'active' },
      expectedUpdatedAt: target.updatedAt ?? null,
    });
    if (!mounted.current) {
      return;
    }
    setActionPending(false);
    setActionFailure(outcome === 'saved' ? null : outcome.failed);
  };

  const run = async (id: string): Promise<void> => {
    setMenuOpen(false);
    setActionPending(true);
    const outcome = await runTask(id);
    if (!mounted.current) {
      return;
    }
    setActionPending(false);
    setActionFailure(outcome === 'queued' ? null : outcome.failed);
  };

  const confirmDelete = (target: ScheduleCatalogEntry): void => {
    onConfirm(null);
    setActionPending(true);
    void deleteTask(target.id).then((outcome) => {
      // 删除结果由数据源上报页面级提示；此处只负责离开详情。
      if (!mounted.current) {
        if (outcome === 'deleted') {
          props.onStoreDraft?.(undefined);
          onDeleted();
        }
        return;
      }
      setActionPending(false);
      if (outcome === 'deleted') {
        props.onStoreDraft?.(undefined);
        onDeleted();
      }
    });
  };

  const savingLabel = saving
    ? t(isNew ? 'host.creating' : 'rule.saving')
    : t(isNew ? 'host.create' : 'rule.save');

  return (
    <>
      <aside
        ref={panelRef}
        tabIndex={-1}
        className="ma-schedule-detail"
        aria-busy={pending || deletingTask}
        aria-label={t(isNew ? 'host.manualCreate' : 'detail.label')}
        onKeyDown={(event) => {
          if (pending && event.key === 'Escape' && !event.defaultPrevented) {
            event.preventDefault();
            event.stopPropagation();
          }
        }}
      >
        <div className="ma-schedule-detail-tabs">
          {isNew
            ? <h2 className="ma-schedule-create-title">{t('host.manualCreate')}</h2>
            : (
              <div className="ma-schedule-tabs" role="tablist" aria-label={t('detail.tabs')}>
                {(['rule', 'records'] as const).map((value) => (
                  <button
                    key={value}
                    type="button"
                    role="tab"
                    tabIndex={tab === value ? 0 : -1}
                    aria-selected={tab === value}
                    className={['ma-schedule-tab', tab === value ? 'ma-schedule-tab--active' : ''].filter(Boolean).join(' ')}
                    onKeyDown={(event) => {
                      if (event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
                        return;
                      }
                      if (!['ArrowLeft', 'ArrowRight', 'Home', 'End'].includes(event.key)) {
                        return;
                      }
                      event.preventDefault();
                      const index = event.key === 'Home' ? 0 : event.key === 'End' ? 1 : value === 'rule' ? 1 : 0;
                      onTabChange(index === 0 ? 'rule' : 'records');
                      const button = event.currentTarget.parentElement?.children[index];
                      if (button instanceof HTMLButtonElement) {
                        button.focus();
                      }
                    }}
                    onClick={() => { onTabChange(value); }}
                  >
                    {t(value === 'rule' ? 'detail.rule' : 'detail.records')}
                  </button>
                ))}
              </div>
            )}
          <div className="ma-schedule-detail-actions">
            {task !== undefined && (
              <>
                <button
                  type="button"
                  className="ma-schedule-icon-button"
                  disabled={busy || dirty || executionActive || task.status === 'ended' || !authoritative}
                  aria-label={t(task.status === 'active' ? 'host.pause' : 'host.resume')}
                  title={t(task.status === 'active' ? 'host.pause' : 'host.resume')}
                  onClick={() => { void setActive(task); }}
                >
                  {task.status === 'active' ? <PauseCircle size={16} /> : <Play size={16} />}
                </button>
                <button
                  ref={moreRef}
                  type="button"
                  className="ma-schedule-icon-button"
                  aria-label={t('detail.more')}
                  aria-haspopup="menu"
                  aria-expanded={menuOpen}
                  onClick={() => { setMenuOpen((value) => !value); }}
                >
                  <span aria-hidden="true">⋯</span>
                </button>
                {menuOpen && (
                  <div className="ma-schedule-detail-menu" role="menu" aria-label={t('detail.more')}>
                    <button
                      type="button"
                      role="menuitem"
                      disabled={runHeld || deliveryFloor}
                      title={deliveryFloor && !runHeld
                        ? t('host.runAfterInterval', { time: formatAvailableAt(floorEndsAt as number, now) })
                        : undefined}
                      onClick={() => { void run(task.id); }}
                    >
                      <Play size={14} />
                      {t('host.run')}
                    </button>
                    <button
                      type="button"
                      role="menuitem"
                      className="ma-schedule-menu-danger"
                      disabled={busy || dirty || executionActive || !authoritative}
                      onClick={() => {
                        // 对话框会把焦点还给打开它的控件，因此先落到更多按钮，而不是被移除的菜单行。
                        moreRef.current?.focus();
                        setMenuOpen(false);
                        onConfirm(task.id);
                      }}
                    >
                      <Trash2 size={14} />
                      {t('delete.action')}
                    </button>
                  </div>
                )}
              </>
            )}
            {onClose !== undefined && (
              <button
                type="button"
                className="ma-schedule-icon-button"
                aria-label={t(isNew ? 'host.closeCreate' : 'detail.close')}
                disabled={pending}
                onClick={onClose}
              >
                <X size={16} />
              </button>
            )}
          </div>
        </div>

        <div className="ma-schedule-detail-scroll" role={isNew ? undefined : 'tabpanel'} tabIndex={0}>
          {status === 'error' && (
            <div className="ma-schedule-notice">
              <p role="alert">{t('list.error')}</p>
              <button type="button" className="ma-schedule-button" onClick={() => { void retryCatalog(); }}>
                {t('list.retry')}
              </button>
            </div>
          )}
          {tab === 'rule' && (
            <>
              {task !== undefined && (
                <>
                  <header className="ma-schedule-detail-header">
                    <h2 className="ma-schedule-readonly-name">{task.title}</h2>
                  </header>
                  <div className="ma-schedule-next-run">
                    <p>
                      <Clock size={15} />
                      {task.status === 'active'
                        ? (
                          <>
                            {t('detail.nextRun')}{' '}
                            <time dateTime={nextRunAt}>{next?.absolute}</time>{' '}
                            <span className="ma-schedule-next-run-relative">{next?.relative}</span>
                          </>
                        )
                        : t(`status.${task.status}`)}
                    </p>
                  </div>
                  {linkedId !== undefined && linkedState !== 'available' && task.target.kind === 'session' && (
                    <p className="ma-schedule-detail-notice" role="status">
                      {t(linkedState === 'archived'
                        ? 'detail.sessionArchived'
                        : linkedState === 'loading' ? 'detail.sessionLoading' : 'detail.sessionUnavailable')}
                    </p>
                  )}
                  {/* 被拒绝的执行会说明同一原因，因此排队或执行中只在这里提示一次。 */}
                  {executionActive && failure !== 'host.executionPending' && (
                    <p className="ma-schedule-detail-notice" role="status">{t('host.executionActive')}</p>
                  )}
                  {dirty && !authoritative && status === 'ready' && !deletingTask && failure !== 'detail.missing' && (
                    <p className="ma-schedule-detail-notice" role="status">{t('detail.missing')}</p>
                  )}
                </>
              )}
              {/* 被拒绝的执行属于可预期的等待，既不是宿主故障也不是输入错误。 */}
              {failure === 'host.conflict'
                ? (
                  <div className="ma-schedule-notice ma-schedule-notice--conflict">
                    <p role="alert">{t(failure)}</p>
                    {changes !== undefined && dirty && task !== undefined && authoritative && status === 'ready' && (
                      <button
                        type="button"
                        className="ma-schedule-button"
                        disabled={busy}
                        onClick={() => {
                          props.onStoreDraft?.({ draft: reapplyTaskDraft(draft, task, changes), base: task });
                          setActionFailure(null);
                          panelRef.current?.focus({ preventScroll: true });
                        }}
                      >
                        {t('host.reapply')}
                      </button>
                    )}
                  </div>
                )
                : failure === 'host.executionPending'
                  ? <p className="ma-schedule-detail-notice" role="status">{t(failure)}</p>
                  : failure !== null && <p className="ma-schedule-save-failure" role="alert">{t(failure)}</p>}
              <TaskEditorFields
                draft={draft}
                onChange={setDraft}
                projects={projects}
                disabled={pending || executionActive || deletingTask}
                original={base}
              />
              {draft.target === 'new' && <NewSessionLimit load={loadNewSessionInterval} />}
              {failure === null && issue !== undefined && issue !== 'incomplete' && (
                <p className="ma-schedule-save-failure" role="status">{t(issue)}</p>
              )}
            </>
          )}
          {tab === 'records' && task !== undefined && (
            <DeliveryHistory
              id={task.id}
              latestMessageId={task.lastDelivery?.messageId}
              timeZone={recordTimeZone(task)}
              onOpenSession={onOpenSession}
              sessionTitles={sessionTitles}
              availableSessionIds={availableSessionIds}
            />
          )}
        </div>

        {task !== undefined && (task.target.kind !== 'new' || linkedId !== undefined) && (
          <footer className="ma-schedule-session-footer">
            <span>{t(task.target.kind === 'new' ? 'host.latestConversation' : 'detail.session')}</span>
            {linkedId === undefined || (task.target.kind === 'new_once' && linkedState === 'unavailable')
              ? <span className="ma-schedule-session-empty">{t('host.sessionAfterFirstRun')}</span>
              : (
                <button
                  type="button"
                  className="ma-schedule-button"
                  disabled={linkedState !== 'available'}
                  aria-label={linkedText === linkedId
                    ? t('detail.openSession')
                    : t('detail.openSessionTitle', { title: linkedText })}
                  onClick={() => { onOpenSession(linkedId); }}
                >
                  {linkedText}
                </button>
              )}
          </footer>
        )}

        {(tab === 'rule' || dirty) && (
          <footer className="ma-schedule-save-footer">
            <span className="ma-schedule-save-notice">{dirty ? t('rule.unsaved') : ''}</span>
            <button
              type="button"
              className="ma-schedule-button"
              disabled={pending || (task !== undefined && !dirty && failure === null)}
              onClick={() => { reset(); if (isNew) { onClose?.(); } }}
            >
              {t('rule.cancel')}
            </button>
            <button
              type="button"
              className="ma-schedule-button ma-schedule-button--primary"
              disabled={busy || !dirty || !valid || failure === 'host.conflict'
                || (task !== undefined && (!authoritative || executionActive))}
              onClick={() => { void save(); }}
            >
              {pending && <Loader2 size={14} />}
              {savingLabel}
            </button>
          </footer>
        )}
      </aside>

      {task !== undefined && (
        <ConfirmDeleteDialog
          open={confirmId === task.id}
          prompt={task.prompt}
          busy={busy}
          onCancel={() => { onConfirm(null); }}
          onConfirm={() => { confirmDelete(task); }}
        />
      )}
    </>
  );
}

/** 删除确认对话框：展示任务内容并等待确认。 */
function ConfirmDeleteDialog({
  open, prompt, busy, onCancel, onConfirm,
}: {
  readonly open: boolean;
  readonly prompt: string;
  readonly busy: boolean;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}) {
  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onCancel();
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => { window.removeEventListener('keydown', onKeyDown, true); };
  }, [open, onCancel]);

  if (!open) {
    return null;
  }
  return (
    <div className="ma-schedule-scrim" role="presentation" onClick={(event) => {
      if (event.target === event.currentTarget) {
        onCancel();
      }
    }}>
      <div className="ma-schedule-confirm" role="dialog" aria-modal="true" aria-label={t('delete.title')}>
        <h3>{t('delete.title')}</h3>
        <p>{t('delete.description')}</p>
        <p className="ma-schedule-confirm-prompt">{prompt}</p>
        <footer className="ma-schedule-confirm-actions">
          <button type="button" className="ma-schedule-button" onClick={onCancel}>{t('delete.cancel')}</button>
          <button
            type="button"
            className="ma-schedule-button ma-schedule-button--danger"
            disabled={busy}
            onClick={onConfirm}
          >
            {t('delete.confirm')}
          </button>
        </footer>
      </div>
    </div>
  );
}

/** 相对时间参考时钟的周期（毫秒），与列表共用同一节拍。 */
export const RELATIVE_CLOCK_PERIOD_MS = 30_000;

/** 定时器可表示的最长延时，约 24.8 天；更长的延时立即触发。 */
const TIMER_LIMIT_MS = 2 ** 31 - 1;

/**
 * 按固定周期重采样的当前时刻，可在给定时刻额外采样一次。
 * @param wakeAt - 需要额外采样的时刻（毫秒）；已过去的时刻立即采样。
 * @returns 当前时刻（毫秒）。
 */
export function useRelativeClock(wakeAt?: number): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = window.setInterval(() => { setNow(Date.now()); }, RELATIVE_CLOCK_PERIOD_MS);
    return () => { window.clearInterval(timer); };
  }, []);
  useEffect(() => {
    if (wakeAt === undefined || wakeAt - Date.now() > TIMER_LIMIT_MS) {
      return undefined;
    }
    // Date.now() 可能略滞后于定时器时钟，因此采样值不早于 wakeAt。
    const timer = window.setTimeout(() => { setNow(Math.max(Date.now(), wakeAt)); }, Math.max(0, wakeAt - Date.now()));
    return () => { window.clearTimeout(timer); };
  }, [wakeAt]);
  return now;
}
