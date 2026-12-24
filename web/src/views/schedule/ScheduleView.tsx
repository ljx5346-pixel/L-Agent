/**
 * 定时任务管理视图：搜索、状态筛选、两种创建入口、详情与批量清理。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/TaskManagerPage.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。布局按定稿设计 d-cf7fbad4a4de729c：
 * 左侧为搜索框、状态页签与任务列表，右侧为所选任务的详情；业务分支逐项沿用原版，
 * 包括空态、加载失败、清除已结束任务、会话中创建与手动创建两种入口。
 *
 * 对外只暴露挂载所需的组件与导航回调，供 S12 挂接窗口。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Clock, Plus, Search, Trash2 } from '../../components';
import type { ScheduleCatalogEntry, ScheduleStatus } from '../../api/schedule';
import {
  clearEndedTasks,
  retryCatalog,
  setDeleteReporter,
  useScheduleCatalog,
  type CatalogDeleteOutcome,
} from './catalog';
import { t } from './copy';
import { formatScheduleFrequency, nextRunParts, systemFrequencyZone } from './format';
import { TaskDetail, initialNewDraft, useRelativeClock } from './TaskDetail';
import type { StoredDraft, TaskDetailTab } from './TaskDetail';
import { TaskMenu } from './TaskMenu';
import type { MenuEntry } from './TaskMenu';
import { taskNextRunAt, taskSessionId } from './record';
import { useScheduleTargets } from './targets';
import './schedule.css';

type StatusFilter = 'all' | ScheduleStatus;

/** 状态筛选页签顺序按定稿设计：全部、已开启、已暂停、已结束。 */
const STATUS_FILTERS: readonly StatusFilter[] = ['all', 'active', 'paused', 'ended'];

export interface ScheduleViewProps {
  /**
   * 新建入口：打开新会话并要求模型创建任务，沿用原版提示词，不直接代建。
   * 未提供时按钮仍显示，但点击不产生动作（S12 挂接前）。
   */
  readonly onNewTask?: () => void;
  /** 打开关联会话；不可用或未挂接时按钮禁用。 */
  readonly onOpenSession?: (id: string) => void;
  /** 删除落定后通知上层（页面级提示由 S12 统一展示）。 */
  readonly onDeleteReported?: (outcome: CatalogDeleteOutcome) => void;
}

/** 页面级删除提示状态：同一结果只播报一次。 */
interface PageNotice {
  readonly key: string;
  readonly text: string;
  readonly danger?: boolean;
}

/**
 * 渲染定时任务管理视图。
 * @param props - 会话入口与导航回调。
 * @returns 任务列表与详情两栏视图。
 */
export function ScheduleView({ onNewTask, onOpenSession, onDeleteReported }: ScheduleViewProps) {
  const catalog = useScheduleCatalog();
  const { records, status, deleting } = catalog;
  const { targets, projects, sessionTitles, availableSessionIds } = useScheduleTargets();
  const [search, setSearch] = useState('');
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('active');
  const [selectedId, setSelectedId] = useState<string | null>(null);
  const [manualOpen, setManualOpen] = useState(false);
  const [detailTab, setDetailTab] = useState<TaskDetailTab>('rule');
  const [createMenuOpen, setCreateMenuOpen] = useState(false);
  const [clearMenuOpen, setClearMenuOpen] = useState(false);
  const [clearConfirm, setClearConfirm] = useState(false);
  const [clearing, setClearing] = useState(false);
  const [confirmId, setConfirmId] = useState<string | null>(null);
  const [drafts, setDrafts] = useState<Record<string, StoredDraft | undefined>>({});
  const [notice, setNotice] = useState<PageNotice | null>(null);
  const [newDraft, setNewDraft] = useState(initialNewDraft);
  const [newDraftBaseline, setNewDraftBaseline] = useState(initialNewDraft);
  // 行内展示剩余时间，因此读取共享时钟，而不是挂载时采样一次。
  const now = useRelativeClock();

  const rowRef = useRef<HTMLButtonElement | null>(null);
  const headingRef = useRef<HTMLHeadingElement>(null);
  const clearTriggerRef = useRef<HTMLButtonElement | null>(null);
  // 打开确认框时置位：其落定后的移除可能在对话框归还焦点前就移除触发器，其他窗口的清理同样如此。
  const clearFocusPending = useRef(false);
  // 移除落定时置位：被 schedule.changed 取代的回读可能在对话框关闭后才发布行，那时触发器已消失。
  const clearSettled = useRef(false);

  const selected = selectedId === null ? undefined : records.find((record) => record.id === selectedId);
  const confirming = confirmId === null ? undefined : records.find((record) => record.id === confirmId);
  // 批量操作的目标与数量取自完整目录，而不是筛选后的行：它清除所有已结束任务。
  const endedCount = useMemo(() => records.filter((record) => record.status === 'ended').length, [records]);
  const rows = useMemo(() => {
    const query = search.trim().toLowerCase();
    return records
      .filter((record) => (
        (statusFilter === 'all' || record.status === statusFilter)
        && (record.prompt.toLowerCase().includes(query)
          || (taskSessionId(record) ?? '').toLowerCase().includes(query)
          || record.title.toLowerCase().includes(query))
      ))
      .slice()
      .sort((left, right) => Date.parse(taskNextRunAt(left)) - Date.parse(taskNextRunAt(right)));
  }, [records, search, statusFilter]);

  const emptyTitle = search.trim() !== ''
    ? 'list.noMatches'
    : statusFilter === 'paused'
      ? 'list.emptyPaused'
      : statusFilter === 'ended'
        ? 'list.emptyInactive'
        : statusFilter === 'active' ? 'list.emptyActive' : 'list.empty';
  const frequencyZone = useMemo(() => systemFrequencyZone(), []);

  useEffect(() => {
    // 详情会聚焦自己的面板；没有选中项时焦点回到打开它的控件，控件已消失则回到页面标题。
    // 打开的确认框在关闭前拥有焦点，即使刷新把选中的任务从目录里移除。
    if (selectedId !== null || manualOpen || clearConfirm) {
      return;
    }
    if (rowRef.current !== null) {
      const target = rowRef.current.isConnected ? rowRef.current : headingRef.current;
      target?.focus();
      rowRef.current = null;
    }
  }, [selectedId, manualOpen, clearConfirm]);

  useEffect(() => {
    if (status !== 'ready') {
      return;
    }
    if (selectedId !== null && selected === undefined) {
      setSelectedId(null);
    }
    if (confirmId !== null && confirming === undefined) {
      setConfirmId(null);
    }
  }, [status, selectedId, selected, confirmId, confirming]);

  // 对话框会把焦点还给打开它时捕获的元素；确认期间触发器可能被移除或重建，
  // 因此这里把焦点指向当前控件，控件已消失则指向页面标题。
  useEffect(() => {
    if (clearConfirm) {
      return;
    }
    if (clearFocusPending.current) {
      clearFocusPending.current = false;
      const trigger = clearTriggerRef.current;
      if (trigger?.isConnected === true) {
        trigger.focus();
        return;
      }
      clearSettled.current = false;
      headingRef.current?.focus();
      return;
    }
    if (!clearSettled.current || endedCount > 0 || document.activeElement !== document.body) {
      return;
    }
    clearSettled.current = false;
    headingRef.current?.focus();
  }, [clearConfirm, endedCount]);

  useEffect(() => {
    if (notice === null) {
      return undefined;
    }
    const timer = window.setTimeout(() => { setNotice(null); }, 3000);
    return () => { window.clearTimeout(timer); };
  }, [notice]);

  const closeDetails = useCallback((): void => {
    setSelectedId(null);
    setManualOpen(false);
  }, []);

  const createManually = (trigger: HTMLButtonElement | null): void => {
    rowRef.current = trigger;
    const baseline = initialNewDraft();
    setNewDraftBaseline(baseline);
    setNewDraft(baseline);
    setSelectedId(null);
    setManualOpen(true);
    setDetailTab('rule');
  };

  const reportDelete = useCallback((outcome: CatalogDeleteOutcome): void => {
    onDeleteReported?.(outcome);
    if (outcome === 'deleted') {
      setNotice({ key: `deleted-${Date.now()}`, text: t('toast.deleted') });
    } else if (outcome === 'failed') {
      setNotice({ key: `failed-${Date.now()}`, text: t('toast.deleteFailed'), danger: true });
    }
  }, [onDeleteReported]);

  // 删除落定后详情可能已卸载，因此把页面级提示的接收方登记到数据源，由它统一上报结果。
  useEffect(() => {
    setDeleteReporter(reportDelete);
    return () => { setDeleteReporter(null); };
  }, [reportDelete]);

  const confirmClearEnded = (): void => {
    // 清理进行中确认按钮仍可聚焦，因此第二次点击要在这里忽略，而不是靠 disabled。
    if (clearing) {
      return;
    }
    setClearing(true);
    void clearEndedTasks().then((outcome) => {
      clearSettled.current = true;
      setClearing(false);
      setClearConfirm(false);
      if (!outcome.cleared) {
        setNotice({ key: `clear-failed-${Date.now()}`, text: t('toast.clearFailed'), danger: true });
        return;
      }
      setNotice(outcome.count === 0
        ? { key: `cleared-none-${Date.now()}`, text: t('toast.clearedNone') }
        : { key: `cleared-${Date.now()}`, text: t(outcome.count === 1 ? 'toast.cleared.one' : 'toast.cleared.other', { count: outcome.count }) });
    });
  };

  const clearMenuItems: readonly MenuEntry[] = [
    {
      id: 'clear-inactive',
      label: t(clearing ? 'clear.pending' : 'clear.action'),
      icon: <Trash2 size={14} />,
      danger: true,
      disabled: clearing || status !== 'ready',
    },
  ];

  const openSession = useCallback((id: string): void => {
    if (availableSessionIds.includes(id)) {
      onOpenSession?.(id);
    }
  }, [availableSessionIds, onOpenSession]);

  const renderRow = (record: ScheduleCatalogEntry) => {
    const nextRunAt = taskNextRunAt(record);
    const nextRun = nextRunParts(nextRunAt, now);
    return (
      <li key={record.id}>
        <button
          type="button"
          className={[
            'ma-schedule-row',
            selectedId === record.id ? 'ma-schedule-row--selected' : '',
            record.status !== 'active' ? 'ma-schedule-row--inactive' : '',
          ].filter(Boolean).join(' ')}
          aria-label={record.title}
          aria-expanded={selectedId === record.id}
          onClick={(event) => {
            rowRef.current = event.currentTarget;
            setManualOpen(false);
            setSelectedId(record.id);
            setDetailTab('rule');
          }}
        >
          <span className="ma-schedule-row-glyph" aria-hidden="true"><Clock size={16} /></span>
          <span className="ma-schedule-row-content">
            <span className="ma-schedule-row-title">{record.title}</span>
            <span className="ma-schedule-row-summary">
              {record.status !== 'active' && (
                <span className="ma-schedule-row-meta">{t(`status.${record.status}`)}</span>
              )}
              <span className="ma-schedule-row-meta">{formatScheduleFrequency(record, frequencyZone)}</span>
              {record.status === 'active' && (
                <span className="ma-schedule-row-meta">
                  {t('list.nextPrefix')}
                  <time dateTime={nextRunAt}>{nextRun.absolute}</time>
                  {' '}
                  <span className="ma-schedule-row-relative">{nextRun.relative}</span>
                </span>
              )}
            </span>
          </span>
        </button>
      </li>
    );
  };

  const detailDraftProps = selected === undefined
    ? undefined
    : {
      storedDraft: drafts[selected.id],
      onStoreDraft: (value: StoredDraft | undefined) => {
        setDrafts((current) => ({ ...current, [selected.id]: value }));
      },
    };

  return (
    <section
      className="ma-schedule"
      aria-label={t('title')}
      data-testid="task-manager-page"
      onKeyDown={(event) => {
        // 已关闭下拉的 Escape 已被菜单的文档捕获监听消费；确认框自己的 Escape 会到达本处理器之后，
        // 因此用 clearConfirm 守卫避免同时关闭详情。
        if (event.key !== 'Escape' || event.defaultPrevented || confirmId !== null || clearConfirm
          || (selectedId === null && !manualOpen)) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        closeDetails();
      }}
    >
      <header className="ma-schedule-header">
        <h1 ref={headingRef} tabIndex={-1}>{t('title')}</h1>
        <div className="ma-schedule-creation-actions">
          <span className="ma-schedule-create-group" role="group" aria-label={t('host.create')}>
            <button
              type="button"
              className="ma-schedule-button ma-schedule-button--primary"
              onClick={() => { onNewTask?.(); }}
            >
              <Plus size={13} />
              {t('new.action')}
            </button>
            <TaskMenu
              open={createMenuOpen}
              onClose={() => { setCreateMenuOpen(false); }}
              align="end"
              portal
              autoFocus
              items={[
                {
                  id: 'chat-create',
                  label: t('host.chatCreate'),
                  icon: <Clock size={14} />,
                },
                {
                  id: 'manual-create',
                  label: t('host.manualCreate'),
                  icon: <Plus size={14} />,
                },
              ]}
              onSelect={(id) => {
                setCreateMenuOpen(false);
                if (id === 'chat-create') {
                  onNewTask?.();
                } else {
                  createManually(null);
                }
              }}
              anchor={(
                <button
                  type="button"
                  className="ma-schedule-button ma-schedule-button--primary ma-schedule-create-more"
                  aria-label={t('host.createMethod')}
                  aria-haspopup="menu"
                  aria-expanded={createMenuOpen}
                  onClick={() => { setCreateMenuOpen((value) => !value); }}
                >
                  <span aria-hidden="true">▾</span>
                </button>
              )}
            />
          </span>
        </div>
      </header>

      <div className="ma-schedule-body">
      <div className="ma-schedule-list-pane">
        <div className="ma-schedule-page-scroll">
          <div className="ma-schedule-page-content">
            <div className="ma-schedule-search">
              <Search size={15} aria-hidden="true" />
              <input
                type="search"
                aria-label={t('search.label')}
                placeholder={t('search.placeholder')}
                value={search}
                onChange={(event) => { setSearch(event.target.value); }}
              />
              {search !== '' && (
                <button
                  type="button"
                  className="ma-schedule-search-clear"
                  aria-label={t('search.clear')}
                  onClick={() => { setSearch(''); }}
                >
                  ×
                </button>
              )}
            </div>

            <div className="ma-schedule-filters">
              <div className="ma-schedule-filter-tabs" role="group" aria-label={t('statusFilter.label')}>
                {STATUS_FILTERS.map((value) => (
                  <button
                    key={value}
                    type="button"
                    className={['ma-schedule-filter-tab', statusFilter === value ? 'ma-schedule-filter-tab--active' : ''].filter(Boolean).join(' ')}
                    aria-pressed={statusFilter === value}
                    onClick={() => { setStatusFilter(value); }}
                  >
                    {t(value === 'all' ? 'statusFilter.all' : `status.${value}`)}
                  </button>
                ))}
              </div>
              {statusFilter !== 'active' && endedCount > 0 && (
                <TaskMenu
                  open={clearMenuOpen}
                  onClose={() => { setClearMenuOpen(false); }}
                  align="end"
                  portal
                  items={clearMenuItems}
                  onSelect={() => {
                    setClearMenuOpen(false);
                    clearFocusPending.current = true;
                    setClearConfirm(true);
                  }}
                  anchor={(
                    <button
                      ref={clearTriggerRef}
                      type="button"
                      className="ma-schedule-button ma-schedule-catalog-more"
                      aria-label={t('list.more')}
                      title={t('list.more')}
                      aria-haspopup="menu"
                      aria-expanded={clearMenuOpen}
                      aria-busy={clearing}
                      onClick={() => { setClearMenuOpen((value) => !value); }}
                    >
                      <span aria-hidden="true">⋯</span>
                    </button>
                  )}
                />
              )}
            </div>

            <div className="ma-schedule-list">
              {status === 'loading' && rows.length === 0 && (
                <div className="ma-schedule-empty" role="status" aria-label={t('list.loading')}>
                  <span className="ma-schedule-dot" aria-hidden="true" />
                </div>
              )}
              {status === 'error' && (rows.length > 0
                ? (
                  <div className="ma-schedule-notice">
                    <p role="alert">{t('list.error')}</p>
                    <button type="button" className="ma-schedule-button" onClick={() => { void retryCatalog(); }}>
                      {t('list.retry')}
                    </button>
                  </div>
                )
                : (
                  <div className="ma-schedule-empty">
                    <p role="alert" className="ma-schedule-empty-title">{t('list.error')}</p>
                    <button type="button" className="ma-schedule-button ma-schedule-empty-action" onClick={() => { void retryCatalog(); }}>
                      {t('list.retry')}
                    </button>
                  </div>
                ))}
              {status === 'ready' && rows.length === 0 && (
                <div className="ma-schedule-empty" role="status">
                  <h2>{t(emptyTitle)}</h2>
                  <button
                    type="button"
                    className="ma-schedule-button ma-schedule-empty-action"
                    onClick={(event) => { createManually(event.currentTarget); }}
                  >
                    {t('empty.action')}
                  </button>
                </div>
              )}
              <ul className="ma-schedule-list-rows" aria-label={t('list.label')} aria-busy={status === 'loading'}>
                {rows.map(renderRow)}
              </ul>
            </div>
          </div>
        </div>
      </div>

      {manualOpen ? (
        <TaskDetail
          status={status}
          deleting={deleting}
          tab={detailTab}
          onTabChange={setDetailTab}
          confirmId={confirmId}
          onConfirm={setConfirmId}
          onDeleted={closeDetails}
          onClose={closeDetails}
          draft={newDraft}
          draftBaseline={newDraftBaseline}
          onDraftChange={setNewDraft}
          onCreated={(created) => {
            setManualOpen(false);
            setNewDraft(initialNewDraft());
            setSearch('');
            setStatusFilter('all');
            setSelectedId(created.id);
            setDetailTab('rule');
          }}
          projects={projects}
          targets={targets}
          sessionTitles={sessionTitles}
          availableSessionIds={availableSessionIds}
          onOpenSession={openSession}
        />
      ) : selected !== undefined && (
        <TaskDetail
          task={selected}
          authoritative
          status={status}
          deleting={deleting}
          tab={detailTab}
          onTabChange={setDetailTab}
          confirmId={confirmId}
          onConfirm={setConfirmId}
          onDeleted={closeDetails}
          onClose={closeDetails}
          projects={projects}
          targets={targets}
          sessionTitles={sessionTitles}
          availableSessionIds={availableSessionIds}
          onOpenSession={openSession}
          {...(detailDraftProps ?? {})}
        />
      )}
      </div>

      {clearConfirm && (
        <div
          className="ma-schedule-scrim"
          role="presentation"
          onClick={(event) => {
            // 关闭等待移除落定：确认框是唯一说明操作仍在进行的地方。
            if (event.target === event.currentTarget && !clearing) {
              setClearConfirm(false);
            }
          }}
        >
          <div className="ma-schedule-confirm" role="dialog" aria-modal="true" aria-label={t('clear.title', { count: endedCount })}>
            <h3>{t('clear.title', { count: endedCount })}</h3>
            <p>{t('clear.description')}</p>
            <footer className="ma-schedule-confirm-actions">
              <button
                type="button"
                className="ma-schedule-button"
                disabled={clearing}
                onClick={() => { setClearConfirm(false); }}
              >
                {t('delete.cancel')}
              </button>
              <button
                type="button"
                className="ma-schedule-button ma-schedule-button--danger"
                aria-disabled={clearing}
                onClick={confirmClearEnded}
              >
                {t(clearing ? 'clear.pending' : 'clear.confirm')}
              </button>
            </footer>
          </div>
        </div>
      )}

      {notice !== null && (
        <output
          key={notice.key}
          className={['ma-schedule-toast', notice.danger === true ? 'ma-schedule-toast--danger' : ''].filter(Boolean).join(' ')}
          role={notice.danger === true ? 'alert' : 'status'}
        >
          {notice.text}
        </output>
      )}
    </section>
  );
}

/** 供 S12 挂接时直接引用的视图名称。 */
export const ScheduleManagerView = ScheduleView;
