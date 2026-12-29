import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { rpc } from '../api/client';
import { errorText, parseWorkspaceList } from '../api/parse';
import {
  createSelectionQuery,
  isTaskReviewEvaluated,
  selectionArchiveGet,
  selectionArchiveList,
  subscribeSelectionEvents,
} from '../api/selection';
import {
  RPC_METHODS,
  TOPIC_SELECTION_ARCHIVE_CHANGED,
  TOPIC_SELECTION_DECISION_CHANGED,
  TOPIC_TASK_REVIEW_CHANGED,
  type SelectionArchiveDetail,
  type SelectionArchiveItem,
  type SelectionArchiveListParams,
  type SelectionArchiveRun,
  type WorkspaceItem,
} from '../api/types';
import {
  AlertTriangle,
  Button,
  ChevronRight,
  Clock,
  FileText,
  FolderOpen,
  Input,
  Layers,
  RefreshCw,
  Search,
  StatusGlyph,
  Tag,
} from '../components';
import {
  REMEDIATION_LABELS,
  SelectionDetail,
  extractRunCost,
  formatDuration,
  formatTimestamp,
  reviewBadgeMeta,
  runStatusMeta,
} from './SelectionDetail';
import { useWidePane } from './useWidePane';
import './TaskArchive.css';

/** 与服务端 internal/api/task.go 和 selection_rpc.go 保持一致的分页与查询边界。 */
const ARCHIVE_DEFAULT_LIMIT = 50;
const ARCHIVE_MAX_LIMIT = 200;
const ARCHIVE_MAX_OFFSET = 100000;
const ARCHIVE_MAX_QUERY_LEN = 120;
const PAGE_SIZE_OPTIONS = [20, 50, 100, 200] as const;

export interface TaskArchiveHandle {
  reload(): void;
  selectTask(taskUid: string, runId?: string): void;
}

export interface TaskArchiveProps {
  /** 当前工作目录（可选）；留空时默认展示跨项目全部档案。 */
  workspacePath?: string;
  /** 外部跳转定位的任务档案标识（例如从任务清单跳入）。 */
  initialTaskUid?: string;
  /** 外部跳转定位的具体运行标识。 */
  initialRunId?: string;
  /** 断线重连或事件溢出后递增，触发重新拉取。 */
  reloadToken?: number;
  registerHandle?: (handle: TaskArchiveHandle | null) => void;
  onNotify?: (title: string, body: string) => void;
  /** 可选：打开指定运行的日志或会话窗口。 */
  onOpenRun?: (run: SelectionArchiveRun, task: SelectionArchiveItem) => void;
  className?: string;
}

type ProjectScope = 'all' | 'current';
type KindFilter = 'all' | 'standalone' | 'list';

function workspaceBasename(path?: string): string {
  if (!path) return '未记录项目';
  const trimmed = path.trim().replace(/[\\/]+$/, '');
  if (!trimmed) return path;
  const parts = trimmed.split(/[\\/]/);
  return parts[parts.length - 1] || trimmed;
}

function parseDateStartMs(value: string): number {
  if (!value) return 0;
  const parsed = Date.parse(`${value}T00:00:00`);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function parseDateEndMs(value: string): number {
  if (!value) return 0;
  const parsed = Date.parse(`${value}T23:59:59.999`);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : 0;
}

function isStandaloneItem(item: SelectionArchiveItem): boolean {
  return item.kind === 'standalone' || !item.listId;
}

function summarizeRuns(runs: SelectionArchiveRun[]) {
  let knownCostTotal = 0;
  let knownCostCount = 0;
  let costUnit = '';
  let remediatedCount = 0;
  let evaluatedCount = 0;
  let voidedCount = 0;

  runs.forEach((run) => {
    const cost = extractRunCost(run);
    if (cost.known && cost.amount != null) {
      knownCostTotal += cost.amount;
      knownCostCount += 1;
      if (!costUnit && cost.unit) costUnit = cost.unit;
    }
    // 仅统计验收记录中的补救，用户指定与自动降级均可能发生在首次执行前。
    if (run.review?.remediation && run.review.remediation !== 'none') remediatedCount += 1;

    if (run.review?.voided || run.review?.reviewStatus === 'voided') {
      voidedCount += 1;
    } else if (isTaskReviewEvaluated(run.review)) {
      evaluatedCount += 1;
    }
  });

  const formattedTotal =
    knownCostCount === 0
      ? '未知'
      : `${knownCostTotal >= 10 ? knownCostTotal.toFixed(2) : knownCostTotal.toFixed(3).replace(/0+$/, '').replace(/\.$/, '')}${costUnit ? ` ${costUnit}` : ''}`;

  return {
    knownCostTotal,
    knownCostCount,
    formattedTotal,
    remediatedCount,
    evaluatedCount,
    voidedCount,
  };
}

function runTakeoverTags(run: SelectionArchiveRun, index: number): string[] {
  const tags: string[] = [];
  if (index > 0) tags.push('再次运行');
  const decision = run.decisions?.[run.decisions.length - 1];
  if (decision?.snapshot?.authSource === 'main_agent') tags.push('主 Agent 指派');
  else if (decision?.manualOverride || decision?.snapshot?.manualOverride) tags.push('用户指定');
  if (decision?.snapshot?.escalated) tags.push('升档');
  if (decision?.snapshot?.fallbackUsed) tags.push('兜底');
  if (run.review?.remediation && run.review.remediation !== 'none') {
    tags.push(REMEDIATION_LABELS[run.review.remediation] ?? run.review.remediation);
  }
  return Array.from(new Set(tags));
}

export function TaskArchive({
  workspacePath,
  initialTaskUid,
  initialRunId,
  reloadToken = 0,
  registerHandle,
  onNotify,
  onOpenRun,
  className,
}: TaskArchiveProps) {
  const { paneRef, wide } = useWidePane();

  const [evidenceRun, setEvidenceRun] = useState('');
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [projectScope, setProjectScope] = useState<ProjectScope>('all');
  const [projectFilter, setProjectFilter] = useState('');
  const [kindFilter, setKindFilter] = useState<KindFilter>('all');
  const [listIdFilter, setListIdFilter] = useState('');
  const [categoryFilter, setCategoryFilter] = useState('');
  const [stackFilter, setStackFilter] = useState('');
  const [versionFilter, setVersionFilter] = useState('');
  const [dateFrom, setDateFrom] = useState('');
  const [dateTo, setDateTo] = useState('');
  const [offset, setOffset] = useState(0);
  const [limit, setLimit] = useState<number>(ARCHIVE_DEFAULT_LIMIT);

  // 列表与已知项目
  const [workspaces, setWorkspaces] = useState<WorkspaceItem[]>([]);
  const [items, setItems] = useState<SelectionArchiveItem[]>([]);
  const [total, setTotal] = useState(0);
  const [listLoading, setListLoading] = useState(true);
  const [listError, setListError] = useState('');

  // 选中任务与详情
  const [selectedTaskUid, setSelectedTaskUid] = useState(initialTaskUid ?? '');
  const [selectedRunId, setSelectedRunId] = useState(initialRunId ?? '');
  const [detail, setDetail] = useState<SelectionArchiveDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState('');
  const [detailOpenMobile, setDetailOpenMobile] = useState(Boolean(initialTaskUid));

  const listQueryRef = useRef(createSelectionQuery());
  const detailQueryRef = useRef(createSelectionQuery());
  const preferredRunRef = useRef(initialRunId ?? '');

  // 加载已知项目列表供跨项目下拉检索
  useEffect(() => {
    const controller = new AbortController();
    void rpc(RPC_METHODS.WorkspaceList, {}, { signal: controller.signal })
      .then((res) => {
        if (controller.signal.aborted) return;
        const parsed = parseWorkspaceList(res);
        if (parsed) setWorkspaces(parsed);
      })
      .catch(() => {
        // 忽略项目建议列表失败，用户仍可手动输入路径或留空查全部。
      });
    return () => controller.abort();
  }, [reloadToken]);

  // 响应外部跳转定位（例如 S16 从任务清单点击某任务进入档案）
  useEffect(() => {
    if (!initialTaskUid) return;
    setSelectedTaskUid(initialTaskUid);
    if (initialRunId) {
      preferredRunRef.current = initialRunId;
      setSelectedRunId(initialRunId);
    }
    setDetailOpenMobile(true);
  }, [initialTaskUid, initialRunId]);

  const timeRangeError = useMemo(() => {
    const after = parseDateStartMs(dateFrom);
    const before = parseDateEndMs(dateTo);
    if (after > 0 && before > 0 && after > before) {
      return '开始日期不能晚于结束日期';
    }
    return '';
  }, [dateFrom, dateTo]);

  const queryParams = useMemo<SelectionArchiveListParams>(() => {
    const safeLimit = Math.min(ARCHIVE_MAX_LIMIT, Math.max(1, limit));
    const safeOffset = Math.min(ARCHIVE_MAX_OFFSET, Math.max(0, offset));
    const resolvedWorkspace =
      projectScope === 'current' && workspacePath
        ? workspacePath
        : projectFilter.trim() || undefined;
    const resolvedListId =
      kindFilter === 'standalone'
        ? 'standalone'
        : listIdFilter.trim() || undefined;
    const createdAfter = parseDateStartMs(dateFrom);
    const createdBefore = parseDateEndMs(dateTo);

    return {
      ...(resolvedWorkspace ? { workspacePath: resolvedWorkspace } : {}),
      ...(categoryFilter.trim() ? { category: categoryFilter.trim().slice(0, ARCHIVE_MAX_QUERY_LEN) } : {}),
      ...(stackFilter.trim() ? { stack: stackFilter.trim().slice(0, ARCHIVE_MAX_QUERY_LEN) } : {}),
      ...(versionFilter.trim() ? { version: versionFilter.trim().slice(0, ARCHIVE_MAX_QUERY_LEN) } : {}),
      ...(resolvedListId ? { listId: resolvedListId } : {}),
      ...(kindFilter === 'list' ? { listOnly: true } : {}),
      ...(createdAfter > 0 ? { createdAfter } : {}),
      ...(createdBefore > 0 ? { createdBefore } : {}),
      offset: safeOffset,
      limit: safeLimit,
    };
  }, [
    projectScope,
    workspacePath,
    projectFilter,
    kindFilter,
    listIdFilter,
    categoryFilter,
    stackFilter,
    versionFilter,
    dateFrom,
    dateTo,
    offset,
    limit,
  ]);

  const loadList = useCallback(() => {
    if (timeRangeError) {
      setListError(timeRangeError);
      setListLoading(false);
      return;
    }
    setListLoading(true);
    setListError('');
    listQueryRef.current.run(
      (signal) => selectionArchiveList(queryParams, signal),
      (result) => {
        setItems(result.items);
        setTotal(result.total);
        setListLoading(false);
        setListError('');
        setSelectedTaskUid((prev) => {
          if (prev) return prev;
          return result.items[0]?.taskUid ?? '';
        });
      },
      (err) => {
        setListLoading(false);
        setListError(`读取任务档案失败：${errorText(err)}`);
      },
    );
  }, [queryParams, timeRangeError]);

  const loadDetail = useCallback((taskUid: string) => {
    if (!taskUid) {
      setDetail(null);
      setDetailLoading(false);
      setDetailError('');
      return;
    }
    setDetailLoading(true);
    setDetailError('');
    detailQueryRef.current.run(
      (signal) => selectionArchiveGet({ taskUid }, signal),
      (result) => {
        setDetail(result);
        setDetailLoading(false);
        setDetailError('');
        setSelectedRunId((prev) => {
          const preferred = preferredRunRef.current;
          if (preferred && result.runs.some((r) => r.runId === preferred)) {
            preferredRunRef.current = '';
            return preferred;
          }
          if (prev && result.runs.some((r) => r.runId === prev)) {
            return prev;
          }
          return result.runs[result.runs.length - 1]?.runId ?? '';
        });
      },
      (err) => {
        setDetailLoading(false);
        setDetailError(`读取档案详情失败：${errorText(err)}`);
      },
    );
  }, []);

  useEffect(() => {
    loadList();
    const listQuery = listQueryRef.current;
    return () => listQuery.cancel();
  }, [loadList, reloadToken]);

  useEffect(() => {
    loadDetail(selectedTaskUid);
    const detailQuery = detailQueryRef.current;
    return () => detailQuery.cancel();
  }, [selectedTaskUid, loadDetail, reloadToken]);

  useEffect(() => {
    return subscribeSelectionEvents((event) => {
      if (
        event.topic === TOPIC_SELECTION_ARCHIVE_CHANGED ||
        event.topic === TOPIC_SELECTION_DECISION_CHANGED ||
        event.topic === TOPIC_TASK_REVIEW_CHANGED
      ) {
        loadList();
        if (selectedTaskUid && (!event.data.taskUid || event.data.taskUid === selectedTaskUid)) {
          loadDetail(selectedTaskUid);
        }
      }
    });
  }, [loadList, loadDetail, selectedTaskUid]);

  useEffect(() => {
    if (!registerHandle) return;
    registerHandle({
      reload: () => {
        loadList();
        if (selectedTaskUid) loadDetail(selectedTaskUid);
      },
      selectTask: (taskUid: string, runId?: string) => {
        setSelectedTaskUid(taskUid);
        if (runId) {
          preferredRunRef.current = runId;
          setSelectedRunId(runId);
        }
        setDetailOpenMobile(true);
      },
    });
    return () => registerHandle(null);
  }, [registerHandle, loadList, loadDetail, selectedTaskUid]);

  const visibleItems = useMemo(() => {
    if (kindFilter === 'list') {
      return items.filter((item) => !isStandaloneItem(item));
    }
    return items;
  }, [items, kindFilter]);

  const hasActiveFilters = Boolean(
    projectScope === 'current' ||
    projectFilter.trim() ||
    kindFilter !== 'all' ||
    listIdFilter.trim() ||
    categoryFilter.trim() ||
    stackFilter.trim() ||
    versionFilter.trim() ||
    dateFrom ||
    dateTo,
  );

  const resetFilters = () => {
    setProjectScope('all');
    setProjectFilter('');
    setKindFilter('all');
    setListIdFilter('');
    setCategoryFilter('');
    setStackFilter('');
    setVersionFilter('');
    setDateFrom('');
    setDateTo('');
    setOffset(0);
  };

  const handleSelectTask = (taskUid: string) => {
    if (taskUid !== selectedTaskUid) {
      preferredRunRef.current = '';
      setSelectedRunId('');
      setSelectedTaskUid(taskUid);
    }
    setDetailOpenMobile(true);
  };

  const handleSelectNewRun = (newRunId: string) => {
    preferredRunRef.current = newRunId;
    setSelectedRunId(newRunId);
    if (selectedTaskUid) {
      loadDetail(selectedTaskUid);
    }
  };

  const activeRun = useMemo(() => {
    if (!detail?.runs.length) return undefined;
    return detail.runs.find((run) => run.runId === selectedRunId) ?? detail.runs[detail.runs.length - 1];
  }, [detail, selectedRunId]);

  const runSummary = useMemo(() => summarizeRuns(detail?.runs ?? []), [detail]);

  const currentPage = Math.floor(offset / limit) + 1;
  const totalPages = Math.max(1, Math.ceil(total / limit));
  const canPrev = offset > 0;
  const canNext = offset + limit < total && offset + limit <= ARCHIVE_MAX_OFFSET;

  const detailWorkspacePath = detail?.task.workspacePath || workspacePath || '';
  const showDetailPane = wide || detailOpenMobile;

  return (
    <div ref={paneRef} className={['ma-archive', className].filter(Boolean).join(' ')}>
      <header className="ma-archive__topbar">
        <div className="ma-archive__title-wrap">
          <Layers size={16} aria-hidden="true" />
          <h2 className="ma-archive__title">任务档案</h2>
          <span className="ma-archive__count">共 {total} 项</span>
        </div>

        <div className="ma-archive__scope" role="tablist" aria-label="项目范围">
          <button
            type="button"
            role="tab"
            aria-selected={projectScope === 'all'}
            onClick={() => {
              setProjectScope('all');
              setOffset(0);
            }}
          >
            全部项目
          </button>
          {workspacePath && (
            <button
              type="button"
              role="tab"
              aria-selected={projectScope === 'current'}
              onClick={() => {
                setProjectScope('current');
                setOffset(0);
              }}
            >
              <FolderOpen size={13} aria-hidden="true" />当前项目
            </button>
          )}
        </div>

        <div className="ma-archive__scope" role="tablist" aria-label="任务形态">
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'all'}
            onClick={() => {
              setKindFilter('all');
              setOffset(0);
            }}
          >
            全部
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'standalone'}
            onClick={() => {
              setKindFilter('standalone');
              setOffset(0);
            }}
          >
            独立任务
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={kindFilter === 'list'}
            onClick={() => {
              setKindFilter('list');
              setOffset(0);
            }}
          >
            清单任务
          </button>
        </div>

        <div className="ma-archive__topbar-right">
          <Button size="sm" aria-expanded={filtersOpen} onClick={() => setFiltersOpen(open => !open)}>
            {filtersOpen ? '收起筛选' : '筛选'}
          </Button>
          {hasActiveFilters && (
            <Button size="sm" onClick={resetFilters}>清除筛选</Button>
          )}
          <Button
            size="sm"
            icon={<RefreshCw size={13} />}
            loading={listLoading}
            onClick={() => {
              loadList();
              if (selectedTaskUid) loadDetail(selectedTaskUid);
            }}
          >
            刷新
          </Button>
        </div>
      </header>

      {filtersOpen && <section className="ma-archive__filters" aria-label="档案检索条件">
        {projectScope === 'all' && (
          <div className="ma-archive__filter-field">
            <Input
              aria-label="按项目路径筛选"
              icon={<FolderOpen size={13} />}
              list="ma-archive-workspaces"
              placeholder="项目路径（留空查全部）"
              value={projectFilter}
              onChange={(e) => {
                setProjectFilter(e.target.value);
                setOffset(0);
              }}
            />
            <datalist id="ma-archive-workspaces">
              {workspaces.map((ws) => (
                <option key={ws.path} value={ws.path}>{workspaceBasename(ws.path)}</option>
              ))}
            </datalist>
          </div>
        )}
        {kindFilter !== 'standalone' && (
          <div className="ma-archive__filter-field">
            <Input
              aria-label="按清单编号筛选"
              icon={<FileText size={13} />}
              placeholder="清单编号（listId）"
              maxLength={ARCHIVE_MAX_QUERY_LEN}
              value={listIdFilter}
              onChange={(e) => {
                setListIdFilter(e.target.value);
                setOffset(0);
              }}
            />
          </div>
        )}
        <div className="ma-archive__filter-field">
          <Input
            aria-label="按任务类别筛选"
            icon={<Search size={13} />}
            placeholder="任务类别"
            maxLength={ARCHIVE_MAX_QUERY_LEN}
            value={categoryFilter}
            onChange={(e) => {
              setCategoryFilter(e.target.value);
              setOffset(0);
            }}
          />
        </div>
        <div className="ma-archive__filter-field">
          <Input
            aria-label="按技术栈筛选"
            placeholder="技术栈"
            maxLength={ARCHIVE_MAX_QUERY_LEN}
            value={stackFilter}
            onChange={(e) => {
              setStackFilter(e.target.value);
              setOffset(0);
            }}
          />
        </div>
        <div className="ma-archive__filter-field">
          <Input
            aria-label="按模型版本筛选"
            placeholder="模型版本"
            maxLength={ARCHIVE_MAX_QUERY_LEN}
            value={versionFilter}
            onChange={(e) => {
              setVersionFilter(e.target.value);
              setOffset(0);
            }}
          />
        </div>
        <div className="ma-archive__date-range">
          <input
            type="date"
            aria-label="建档起始日期"
            value={dateFrom}
            onChange={(e) => {
              setDateFrom(e.target.value);
              setOffset(0);
            }}
          />
          <span aria-hidden="true">至</span>
          <input
            type="date"
            aria-label="建档结束日期"
            value={dateTo}
            onChange={(e) => {
              setDateTo(e.target.value);
              setOffset(0);
            }}
          />
        </div>
      </section>}

      {listError && (
        <div className="ma-archive__banner ma-archive__banner--err" role="alert">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{listError}</span>
        </div>
      )}

      <div className="ma-archive__workspace">
        <div className="ma-archive__list-col">
          <div className="ma-archive__list" role="list" aria-label="跨项目任务档案列表">
            {visibleItems.map((item) => {
              const standalone = isStandaloneItem(item);
              const latest = item.latestStatus ? runStatusMeta(item.latestStatus) : null;
              const selected = item.taskUid === selectedTaskUid;
              const displayNo = standalone ? (item.taskNo || item.taskUid) : [item.listId, item.taskId || item.taskNo].filter(Boolean).join(' / ');
              return (
                <article
                  key={item.taskUid}
                  role="listitem"
                  className="ma-archive__row"
                  data-selected={selected}
                >
                  <button
                    type="button"
                    className="ma-archive__row-btn"
                    aria-pressed={selected}
                    onClick={() => handleSelectTask(item.taskUid)}
                  >
                    <div className="ma-archive__row-top">
                      <Tag variant={standalone ? 'accent' : 'neutral'}>
                        {standalone ? '独立任务' : '清单'}
                      </Tag>
                      <span className="ma-archive__row-id">{displayNo}</span>
                      <span className="ma-archive__row-project" title={item.workspacePath}>
                        {workspaceBasename(item.workspacePath)}
                      </span>
                    </div>
                    <div className="ma-archive__row-title">
                      {item.title || displayNo || item.taskUid}
                    </div>
                    <div className="ma-archive__row-meta">
                      {item.category && <Tag>{item.category}</Tag>}
                      {latest && <Tag variant={latest.variant}>{latest.label}</Tag>}
                      {item.latestTier ? <Tag>{item.latestTier}</Tag> : item.listPath && (
                        <Tag>清单 · {[item.listedStatus, item.listedModel].filter(Boolean).join(' ') || '未标记'}</Tag>
                      )}
                      {item.version && <Tag>版本 {item.version}</Tag>}
                      <span className="ma-archive__row-time">
                        {formatTimestamp(item.updatedAt || item.createdAt)}
                      </span>
                    </div>
                  </button>
                </article>
              );
            })}

            {visibleItems.length === 0 && (
              <div className="ma-archive__empty">
                {listLoading ? (
                  '正在读取任务档案…'
                ) : listError ? (
                  '档案读取失败，请检查服务连接后重试。'
                ) : (
                  <>
                    <Layers size={24} aria-hidden="true" />
                    <strong>{hasActiveFilters ? '没有符合条件的任务档案' : '暂无任务档案记录'}</strong>
                    {hasActiveFilters && (
                      <Button size="sm" onClick={resetFilters}>清除筛选</Button>
                    )}
                  </>
                )}
              </div>
            )}
          </div>

          <footer className="ma-archive__pager" aria-label="档案分页">
            <span className="ma-archive__pager-info">
              {total > 0
                ? kindFilter === 'list' && !listIdFilter.trim()
                  ? `本页清单 ${visibleItems.length} 条（第 ${offset + 1}–${Math.min(offset + items.length, total)} / 共 ${total} 条）`
                  : `第 ${offset + 1}–${Math.min(offset + items.length, total)} 条 / 共 ${total} 条`
                : '共 0 条'}
            </span>
            <div className="ma-archive__pager-controls">
              <select
                aria-label="每页条数"
                value={limit}
                onChange={(e) => {
                  const nextLimit = Math.min(ARCHIVE_MAX_LIMIT, Math.max(1, Number(e.target.value) || ARCHIVE_DEFAULT_LIMIT));
                  setLimit(nextLimit);
                  setOffset(0);
                }}
              >
                {PAGE_SIZE_OPTIONS.map((size) => (
                  <option key={size} value={size}>{size} 条/页</option>
                ))}
              </select>
              <Button
                size="sm"
                disabled={!canPrev || listLoading}
                onClick={() => setOffset(Math.max(0, offset - limit))}
              >
                上一页
              </Button>
              <span className="ma-archive__pager-page">{currentPage} / {totalPages}</span>
              <Button
                size="sm"
                disabled={!canNext || listLoading}
                onClick={() => setOffset(Math.min(ARCHIVE_MAX_OFFSET, offset + limit))}
              >
                下一页
              </Button>
            </div>
          </footer>
        </div>

        {showDetailPane && (
          <aside className="ma-archive__detail" aria-label="任务档案与决策详情">
            {!wide && (
              <div className="ma-archive__mobile-bar">
                <Button size="sm" onClick={() => setDetailOpenMobile(false)}>收起详情</Button>
              </div>
            )}

            {detailError && (
              <div className="ma-archive__banner ma-archive__banner--err" role="alert">
                <AlertTriangle size={14} aria-hidden="true" />
                <span>{detailError}</span>
              </div>
            )}

            {!selectedTaskUid ? (
              <div className="ma-archive__empty">
                <FileText size={24} aria-hidden="true" />
                <strong>选择任务查看清单信息、执行结果与验收记录</strong>
              </div>
            ) : detailLoading && !detail ? (
              <div className="ma-archive__empty">正在加载任务档案详情…</div>
            ) : detail ? (
              <div className="ma-archive__detail-inner">
                {/* 任务档案概览 */}
                <section className="ma-archive__summary-card">
                  <div className="ma-archive__summary-head">
                    <div className="ma-archive__inline-tags">
                      <Tag variant={isStandaloneItem(detail.task) ? 'accent' : 'neutral'}>
                        {isStandaloneItem(detail.task) ? '独立任务' : '清单任务'}
                      </Tag>
                      {detail.task.listId && <Tag>清单：{detail.task.listId}</Tag>}
                      {(detail.task.taskId || detail.task.taskNo) && (
                        <Tag>编号：{detail.task.taskId || detail.task.taskNo}</Tag>
                      )}
                      {detail.task.category && <Tag>{detail.task.category}</Tag>}
                      {detail.task.stack && <Tag>{detail.task.stack}</Tag>}
                      {detail.task.version && <Tag>版本 {detail.task.version}</Tag>}
                    </div>
                    <code className="ma-archive__uid">{detail.task.taskUid}</code>
                  </div>
                  <h3 className="ma-archive__detail-title">
                    {detail.task.title || detail.task.taskId || detail.task.taskNo || detail.task.taskUid}
                  </h3>
                  <div className="ma-archive__detail-sub">
                    <span>项目：<code>{detail.task.workspacePath || '—'}</code></span>
                    {detail.task.listPath && (
                      <span title={detail.task.listPath}>
                        清单记录 · {detail.task.listedStatus || '未标记'} {detail.task.listedModel || ''}
                      </span>
                    )}
                    <span>{detail.runs.length ? '建档' : '清单时间'}：{formatTimestamp(detail.task.createdAt)}</span>
                    {detail.runs.length > 0 && <span>更新：{formatTimestamp(detail.task.updatedAt)}</span>}
                  </div>

                  {detail.runs.length > 0 && <dl className="ma-archive__kpi">
                    <div>
                      <dt>历次运行</dt>
                      <dd><strong>{detail.total}</strong> 次</dd>
                    </div>
                    <div>
                      <dt>有补救记录</dt>
                      <dd><strong>{runSummary.remediatedCount}</strong> 次</dd>
                    </div>
                    <div>
                      <dt>验收评价</dt>
                      <dd>
                        有效 {runSummary.evaluatedCount}
                        {runSummary.voidedCount > 0 ? ` · 撤回 ${runSummary.voidedCount}` : ''}
                      </dd>
                    </div>
                    <div>
                      <dt>累计相对成本</dt>
                      <dd>
                        <strong>{runSummary.formattedTotal}</strong>
                        {detail.runs.length > 0 && runSummary.knownCostCount > 0 && runSummary.knownCostCount < detail.runs.length && (
                          <span className="ma-archive__kpi-note">（{runSummary.knownCostCount}/{detail.runs.length} 次已知）</span>
                        )}
                      </dd>
                    </div>
                  </dl>}
                </section>

                {/* 历次运行、返工与接管、验收 */}
                <section className="ma-archive__runs" aria-label="历次运行记录">
                  <div className="ma-archive__runs-head">
                    <h4>历次运行 ({detail.runs.length})</h4>
                    {detail.runs.length > 0 && <span className="ma-archive__runs-hint">选择运行查看详情</span>}
                  </div>
                  {detail.runs.length === 0 ? (
                    <div className="ma-archive__empty-inline">{detail.task.listPath ? '仅有清单记录，未找到对应的下发记录。清单状态不计入模型验收统计。' : '该任务暂无运行记录。'}</div>
                  ) : (
                    <div className="ma-archive__run-list">
                      {detail.runs.map((run, index) => {
                        const selected = activeRun?.runId === run.runId;
                        const status = runStatusMeta(run.status);
                        const review = reviewBadgeMeta(run.review);
                        const cost = extractRunCost(run);
                        const takeovers = runTakeoverTags(run, index);
                        return (
                          <div
                            key={run.runId}
                            className="ma-archive__run-item"
                            data-selected={selected}
                          >
                            <button
                              type="button"
                              className="ma-archive__run-btn"
                              aria-pressed={selected}
                              onClick={() => setSelectedRunId(run.runId)}
                            >
                              <div className="ma-archive__run-main">
                                <span className="ma-archive__run-attempt">第 {index + 1} 次</span>
                                <code className="ma-archive__run-id">{run.runId}</code>
                                {run.taskUid && run.taskUid !== detail.task.taskUid && <Tag>独立下发</Tag>}
                                <Tag variant={status.variant} icon={<StatusGlyph status={status.kind} spinning={status.kind === 'running'} />}>
                                  {status.label}
                                </Tag>
                                <Tag variant={review.variant}>{review.label}</Tag>
                                {takeovers.map((label) => (
                                  <Tag key={label} variant="warn">{label}</Tag>
                                ))}
                              </div>
                              <div className="ma-archive__run-meta">
                                <span>
                                  {[run.executor, run.tier, run.modelId, run.reasoning].filter(Boolean).join(' / ') || run.coord || '—'}
                                </span>
                                <span>
                                  <Clock size={12} aria-hidden="true" /> {formatDuration(run.elapsedSec)}
                                </span>
                                <span>改 {run.filesChanged} 文件</span>
                                <span>退出码 {run.exitCode}</span>
                                <span>
                                  相对成本 {cost.known && cost.amount != null ? `${cost.amount.toFixed(3).replace(/0+$/, '').replace(/\.$/, '')}${cost.unit ? ` ${cost.unit}` : ''}` : '未知'}
                                </span>
                                <span>{formatTimestamp(run.startedAt)}</span>
                              </div>
                              {run.errorMessage && (
                                <div className="ma-archive__run-error">{run.errorMessage}</div>
                              )}
                            </button>
                            {onOpenRun && (
                              <Button
                                size="sm"
                                className="ma-archive__open-run"
                                icon={<ChevronRight size={13} />}
                                onClick={() => onOpenRun(run, detail.task)}
                              >
                                查看运行
                              </Button>
                            )}
                          </div>
                        );
                      })}
                    </div>
                  )}
                </section>

                {activeRun && (
                  <details
                    key={activeRun.runId}
                    className="ma-archive__evidence"
                    open={evidenceRun === activeRun.runId}
                    onToggle={event => setEvidenceRun(event.currentTarget.open ? activeRun.runId : '')}
                  >
                    <summary>选型依据与验收详情</summary>
                    {evidenceRun === activeRun.runId && (
                      <SelectionDetail
                        workspacePath={detailWorkspacePath}
                        runId={activeRun.runId}
                        currentWorkspacePath={workspacePath}
                        archiveTask={activeRun.taskUid === detail.task.taskUid ? detail.task : undefined}
                        archiveRun={activeRun}
                        onChanged={() => {
                          loadList();
                          loadDetail(detail.task.taskUid);
                        }}
                        onSelectRun={handleSelectNewRun}
                        onNotify={onNotify}
                      />
                    )}
                  </details>
                )}
              </div>
            ) : null}
          </aside>
        )}
      </div>
    </div>
  );
}
