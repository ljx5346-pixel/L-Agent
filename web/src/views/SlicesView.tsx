import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AssistantMarkdown } from './session/chat/AssistantMarkdown';
import { readSliceDetail, rpc } from '../api/client';
import {
  errorText,
  parseDispatchRecord,
  parseSessionMeta,
  parseSliceList,
  parseSlicesChangedEvent,
  readArray,
} from '../api/parse';
import {
  isExternalTaskExecutor,
  DISPATCH_STATUS_CANCELLED,
  DISPATCH_STATUS_DONE,
  DISPATCH_STATUS_FAILED,
  DISPATCH_STATUS_QUEUED,
  DISPATCH_STATUS_RUNNING,
  DISPATCH_STATUS_TIMEOUT,
  RPC_METHODS,
  TOPIC_DISPATCH_FINISHED,
  TOPIC_DISPATCH_UPDATED,
  TOPIC_SLICES_CHANGED,
  TOPIC_SESSION_UPDATED,
  type SessionMeta,
  type DispatchRecord,
  type SliceEntry,
  type SliceList,
} from '../api/types';
import {
  Activity,
  AlertTriangle,
  Archive,
  FolderOpen,
  Button,
  CheckCircle2,
  Clock,
  ChevronDown,
  ChevronRight,
  FileText,
  Input,
  Layers,
  MessageSquare,
  Search,
  StatusGlyph,
  Tag,
  XCircle,
  type StatusKind,
  type TagVariant,
} from '../components';
import { useWidePane } from './useWidePane';
import { InfoTip } from '../components/InfoTip';
import './SlicesView.css';

/** 任务清单窗口向 App 暴露的入口：App 把清单与下发相关事件转发到已打开的任务清单窗口。 */
export interface SlicesViewHandle {
  applyEvent(topic: string, data: unknown): void;
  reload(): void;
}

/** 从任务清单跳转到任务档案时携带的定位信息；缺 taskUid 时由外层按 runId 或清单编号解析。 */
export interface SliceArchiveTarget {
  taskUid?: string;
  listId?: string;
  taskId: string;
  runId?: string;
}

export interface SlicesViewProps {
  workspacePath: string;
  /** 注册或注销任务清单窗口入口；App 在窗口卸载或切换目录时传入 null。 */
  registerHandle: (handle: SlicesViewHandle | null) => void;
  /** 重连与事件溢出后由 App 递增，触发全量重拉。 */
  reloadToken: number;
  /** 外部运行：打开或聚焦按 runId 隔离的日志窗口；内部运行：复用其会话窗口。 */
  onOpenLog: (run: DispatchRecord) => void;
  /** 按任务标识跳转到对应的任务档案详情；独立窗口可省略。 */
  onOpenArchive?: (target: SliceArchiveTarget) => void;
  onNotify: (title: string, body: string) => void;
}

type SliceFilterKind = 'all' | 'running' | 'done' | 'failed' | 'other';

/**
 * 清单状态列直接使用清单文件里的符号标记（✅ 已完成、🚀 已下发、📤 已备、⏳ 待办等），
 * 这里映射为统一状态类型；未知标记按待做处理。
 */
function sliceStatusKind(status: string): StatusKind {
  const text = status.trim();
  if (text.includes('🚀') || text === 'running') {
    return 'running';
  }
  if (text.includes('✅') || text.includes('✔') || text === 'done') {
    return 'done';
  }
  if (text.includes('⏳') || text.includes('📤') || text === 'waiting') {
    return 'waiting';
  }
  if (text.includes('❌') || text.includes('✗') || text === 'failed') {
    return 'failed';
  }
  if (text.includes('⏸') || text === 'paused') {
    return 'paused';
  }
  return 'todo';
}

/** 去除清单状态前导 emoji，配合矢量 StatusGlyph 展示干净的状态文案。 */
function cleanSliceStatusLabel(status: string): string {
  const cleaned = status
    .replace(/[✅✔🚀⏳📤❌✗⏸️]/gu, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (cleaned !== '') {
    return cleaned;
  }
  switch (sliceStatusKind(status)) {
    case 'done': return '已完成';
    case 'running': return '已下发';
    case 'failed': return '失败';
    case 'paused': return '已暂停';
    case 'waiting': return '待办';
    default: return '待办';
  }
}

function statusTagVariant(kind: StatusKind): TagVariant {
  switch (kind) {
    case 'running':
    case 'loading':
      return 'accent';
    case 'done':
      return 'ok';
    case 'waiting':
    case 'retry':
      return 'warn';
    case 'failed':
      return 'err';
    default:
      return 'neutral';
  }
}

function externalRun(run: DispatchRecord | undefined): boolean {
  return run !== undefined && isExternalTaskExecutor(run.executor);
}

/** 同一执行会话续跑不会产生新的下发记录，仅在清单中叠加后续状态，保留历史退出码和日志。 */
function sliceRow(entry: SliceEntry, session?: SessionMeta): SliceEntry & { resumed?: boolean } {
  const run = entry.latestRun;
  if (!run || !session || session.taskId !== run.taskKey || !run.finishedAt ||
      session.updatedAt <= run.finishedAt || externalRun(run) || run.status === DISPATCH_STATUS_DONE) return entry;
  const status = session.status === 'done' ? DISPATCH_STATUS_DONE
    : session.status === 'cancelled' ? DISPATCH_STATUS_CANCELLED
    : ['running', 'waiting_approval', 'waiting_input'].includes(session.status) ? DISPATCH_STATUS_RUNNING : null;
  if (!status) return entry;
  return { ...entry, resumed: true, latestRun: { ...run, status, errorMessage: '', resultStatus: '' } };
}

function effectiveBucket(entry: SliceEntry): 'running' | 'done' | 'failed' | 'other' {
  const run = entry.latestRun;
  if (run) {
    if (run.status === DISPATCH_STATUS_RUNNING || run.status === DISPATCH_STATUS_QUEUED) {
      return 'running';
    }
    if (run.status === DISPATCH_STATUS_TIMEOUT || run.status === DISPATCH_STATUS_FAILED || run.status === DISPATCH_STATUS_CANCELLED) {
      return 'failed';
    }
    if (run.status === DISPATCH_STATUS_DONE) {
      return 'done';
    }
    return 'other';
  }
  const docKind = sliceStatusKind(entry.status);
  if (docKind === 'done') {
    return 'done';
  }
  if (docKind === 'running') return 'running';
  if (docKind === 'failed') {
    return 'failed';
  }
  return 'other';
}

function runStatusKind(run: DispatchRecord): StatusKind {
  switch (run.status) {
    case DISPATCH_STATUS_RUNNING:
      return 'running';
    case DISPATCH_STATUS_QUEUED:
      return 'waiting';
    case DISPATCH_STATUS_DONE:
      return 'done';
    case DISPATCH_STATUS_FAILED:
      return 'failed';
    case DISPATCH_STATUS_TIMEOUT:
      return 'waiting';
    case DISPATCH_STATUS_CANCELLED:
      return 'paused';
    default:
      return 'todo';
  }
}

function runStatusText(run: DispatchRecord): string {
  switch (run.status) {
    case DISPATCH_STATUS_RUNNING:
      return '运行中';
    case DISPATCH_STATUS_QUEUED:
      return '等待执行';
    case DISPATCH_STATUS_DONE:
      return `退出码 ${run.exitCode} · ${run.filesChanged} 文件`;
    case DISPATCH_STATUS_FAILED:
      return `失败 · 退出码 ${run.exitCode}`;
    case DISPATCH_STATUS_TIMEOUT:
      return '空闲超时';
    case DISPATCH_STATUS_CANCELLED:
      return '已取消';
    default:
      return run.status;
  }
}

/** 结构化结果状态标签：done 绿、partial 黄、blocked 红。 */
function resultTagVariant(status: string): TagVariant {
  if (status === 'done') {
    return 'ok';
  }
  if (status === 'partial') {
    return 'warn';
  }
  return 'err';
}

function formatElapsed(seconds: number): string {
  const total = Math.max(0, Math.round(seconds));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const rest = total % 60;
  const pad = (value: number) => String(value).padStart(2, '0');
  return hours > 0 ? `${hours}:${pad(minutes)}:${pad(rest)}` : `${pad(minutes)}:${pad(rest)}`;
}

/** 把反引号包住的片段渲染成行内代码，只影响显示。 */
function withCode(text: string) {
  return text.split(/`([^`]+)`/).map((part, index) => (index % 2 === 1 ? <code key={index}>{part}</code> : part));
}

/** 清单描述列内含 <br> 换行标记，展示时压成单行文本。 */
function plainText(text: string): string {
  return text.replace(/<br\s*\/?>/gi, ' ').replace(/\s+/g, ' ').trim();
}

interface RunBadgeProps {
  run: DispatchRecord | undefined;
  now: number;
}

function RunBadge({ run, now }: RunBadgeProps) {
  if (!run) {
    return <span className="ma-slices__run-empty">无下发记录</span>;
  }
  const running = run.status === DISPATCH_STATUS_RUNNING;
  const active = running || run.status === DISPATCH_STATUS_QUEUED;
  const kind = runStatusKind(run);
  const elapsed = running ? (now - run.startedAt) / 1000 : run.elapsedSec;
  // 已完成（含失败/取消/超时）的任务把执行耗时也带出来，排队中没有有效耗时故不展示。
  const finished = !active;
  const showElapsed = active || (finished && run.elapsedSec > 0);
  return (
    <span title={runStatusText(run)} className={`ma-slices__run-pill ma-slices__run-pill--${statusTagVariant(kind)}`}>
      <StatusGlyph status={kind} spinning={running} />
      <span className="ma-slices__run-text">{runStatusText(run)}</span>
      {showElapsed && (
        <span className="ma-slices__run-time" title={finished ? `执行耗时 ${formatElapsed(elapsed)}` : undefined}>
          {formatElapsed(elapsed)}
        </span>
      )}
    </span>
  );
}

function DelegationDetail({ listPath, detailPath }: { listPath: string; detailPath: string }) {
  const [body, setBody] = useState<string>();
  const [error, setError] = useState('');

  useEffect(() => {
    const controller = new AbortController();
    readSliceDetail(listPath, detailPath, controller.signal)
      .then(setBody)
      .catch((err) => {
        if (!controller.signal.aborted) setError(errorText(err));
      });
    return () => controller.abort();
  }, [listPath, detailPath]);

  if (error) return <span role="alert">{error}</span>;
  if (body === undefined) return <>正在读取…</>;
  return body.trim() ? <AssistantMarkdown text={body} compact /> : <>委派任务详情文件为空</>;
}

export function SlicesView({
  workspacePath,
  registerHandle,
  reloadToken,
  onOpenLog,
  onOpenArchive,
}: SlicesViewProps) {
  const { paneRef, wide } = useWidePane();
  const [sessions, setSessions] = useState<Map<string, SessionMeta>>(new Map());
  const [lists, setLists] = useState<SliceList[]>([]);
  const [activeListId, setActiveListId] = useState('');
  const [selectedId, setSelectedId] = useState('');
  const [filterKind, setFilterKind] = useState<SliceFilterKind>('all');
  const [searchQuery, setSearchQuery] = useState('');
  const [loaded, setLoaded] = useState(false);
  const [note, setNote] = useState('');
  const [now, setNow] = useState(() => Date.now());

  const mountedRef = useRef(true);
  const loadingRef = useRef(false);
  const pendingRefresh = useRef(false);
  const activeListIdRef = useRef('');

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    activeListIdRef.current = activeListId;
  }, [activeListId]);

  const refresh = useCallback(async () => {
    if (loadingRef.current) {
      // 运行结束可能发生在上一次查询期间，合并通知后再取一次最新记录。
      pendingRefresh.current = true;
      return;
    }
    loadingRef.current = true;
    try {
      const res = await rpc(RPC_METHODS.SlicesList, { workspacePath });
      if (!mountedRef.current) {
        return;
      }
      const items: SliceList[] = [];
      for (const raw of readArray(res.items) ?? []) {
        const list = parseSliceList(raw);
        if (list) {
          items.push(list);
        }
      }
      setLists(items);
      setLoaded(true);
      setNote('');
      // 服务端先返回已归档清单、后返回进行中清单；默认选中最新一份进行中清单（没有则选最新归档），已选清单仍在时保持不变。
      const keepList = items.find((item) => item.filePath === activeListIdRef.current);
      const target = keepList ?? [...items].reverse().find((item) => !item.archived) ?? items[items.length - 1];
      const nextListId = target?.filePath ?? '';
      activeListIdRef.current = nextListId;
      setActiveListId(nextListId);

      if (!keepList) setSelectedId('');
    } catch (err) {
      if (mountedRef.current) {
        setLoaded(true);
        setNote(`读取任务清单失败：${errorText(err)}`);
      }
    } finally {
      loadingRef.current = false;
      if (pendingRefresh.current && mountedRef.current) {
        pendingRefresh.current = false;
        void refresh();
      }
    }
  }, [workspacePath]);

  useEffect(() => {
    void refresh();
  }, [refresh]);

  useEffect(() => {
    if (reloadToken > 0) {
      void refresh();
    }
  }, [reloadToken, refresh]);

  const applyEvent = useCallback(
    (topic: string, data: unknown) => {
      switch (topic) {
        case TOPIC_SESSION_UPDATED: {
          const meta = parseSessionMeta(data);
          if (meta?.taskId) setSessions(prev => {
            if ((prev.get(meta.id)?.updatedAt ?? 0) > meta.updatedAt) return prev;
            return new Map(prev).set(meta.id, meta);
          });
          return;
        }
        case TOPIC_SLICES_CHANGED: {
          const payload = parseSlicesChangedEvent(data);
          // 多窗口可同时打开不同目录，只刷新本窗口所属目录的清单。
          if (payload && payload.workspacePath !== workspacePath) {
            return;
          }
          void refresh();
          return;
        }
        case TOPIC_DISPATCH_UPDATED: {
          const record = parseDispatchRecord(data);
          if (!record || (record.workspacePath !== '' && record.workspacePath.toLowerCase() !== workspacePath.toLowerCase())) {
            return;
          }
          void refresh();
          return;
        }
        case TOPIC_DISPATCH_FINISHED: {
          void refresh();
          return;
        }
        default:
          return;
      }
    },
    [refresh, workspacePath],
  );

  useEffect(() => {
    registerHandle({ applyEvent, reload: refresh });
    return () => {
      registerHandle(null);
    };
  }, [registerHandle, applyEvent, refresh]);

  const activeList = useMemo(
    () => lists.find((item) => item.filePath === activeListId) ?? null,
    [lists, activeListId],
  );

  // 只对当前清单里失败的内部任务查询关联会话，避免为历史清单加载完整会话日志。
  const failedSessions = useMemo(() => (activeList?.slices ?? []).flatMap(entry => {
    const run = entry.latestRun;
    return run?.sessionId && !externalRun(run) && effectiveBucket(entry) === 'failed' ? [run.sessionId] : [];
  }).sort().join(','), [activeList]);
  useEffect(() => {
    if (!failedSessions) return;
    let cancelled = false;
    const ids = new Set(failedSessions.split(','));
    void rpc(RPC_METHODS.SessionList, { workspacePath }).then(res => {
      if (cancelled) return;
      setSessions(prev => {
        const next = new Map(prev);
        for (const raw of res.items ?? []) {
          const meta = parseSessionMeta(raw);
          if (meta && ids.has(meta.id) && (next.get(meta.id)?.updatedAt ?? 0) <= meta.updatedAt) next.set(meta.id, meta);
        }
        return next;
      });
    }).catch(err => {
      if (!cancelled) setNote(`读取任务续跑状态失败：${errorText(err)}`);
    });
    return () => { cancelled = true; };
  }, [failedSessions, workspacePath, reloadToken]);

  const slices = useMemo(() => (activeList?.slices ?? []).map(entry =>
    sliceRow(entry, sessions.get(entry.latestRun?.sessionId ?? ''))), [activeList, sessions]);

  const ongoingLists = useMemo(() => lists.filter((item) => !item.archived), [lists]);
  const archivedLists = useMemo(() => lists.filter((item) => item.archived), [lists]);
  const viewingArchived = activeList?.archived === true;
  const scopeLists = viewingArchived ? archivedLists : ongoingLists;

  // 切换进行中 / 已归档范围：选中该范围内最新的一份清单。
  const switchScope = (archived: boolean) => {
    const pool = archived ? archivedLists : ongoingLists;
    const target = pool[pool.length - 1];
    if (!target || target.filePath === activeListId) {
      return;
    }
    setActiveListId(target.filePath);
    setSelectedId('');
    setFilterKind('all');
    setSearchQuery('');
  };

  const stats = useMemo(() => {
    let running = 0;
    let done = 0;
    let failed = 0;
    for (const item of slices) {
      const bucket = effectiveBucket(item);
      if (bucket === 'running') {
        running += 1;
      } else if (bucket === 'done') {
        done += 1;
      } else if (bucket === 'failed') {
        failed += 1;
      }
    }
    return {
      total: slices.length,
      running,
      done,
      failed,
      other: slices.length - running - done - failed,
    };
  }, [slices]);

  const filteredSlices = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    return slices.filter((item) => {
      if (filterKind !== 'all' && effectiveBucket(item) !== filterKind) {
        return false;
      }
      if (q === '') {
        return true;
      }
      return (
        item.id.toLowerCase().includes(q) ||
        plainText(item.description).toLowerCase().includes(q) ||
        item.category.toLowerCase().includes(q) ||
        item.model.toLowerCase().includes(q) ||
        item.coord.toLowerCase().includes(q) ||
        item.agent.toLowerCase().includes(q)
      );
    });
  }, [slices, filterKind, searchQuery]);

  // 队列中的记录尚未开始计时，不展示已耗时。
  const hasRunning = useMemo(
    () => slices.some((item) => !item.resumed && item.latestRun?.status === DISPATCH_STATUS_RUNNING),
    [slices],
  );

  useEffect(() => {
    if (!hasRunning) {
      return;
    }
    setNow(Date.now());
    const timer = window.setInterval(() => {
      setNow(Date.now());
    }, 1000);
    return () => {
      window.clearInterval(timer);
    };
  }, [hasRunning]);

  const hasDispatch = slices.some((item) => item.latestRun);
  const focused = filteredSlices.find((row) => row.id === selectedId)
    ?? filteredSlices.find((row) => effectiveBucket(row) === 'failed')
    ?? filteredSlices.find((row) => effectiveBucket(row) === 'running')
    ?? filteredSlices[0];

  const renderDetails = (row: ReturnType<typeof sliceRow>) => {
    const run = row.latestRun;
    const external = externalRun(run);
    const canOpen = external ? run?.runId : run?.sessionId.trim();
    return (
      <dl className="ma-slices__details">
        <dt>任务类别</dt><dd>{row.category || '—'}</dd>
        <dt>{external ? '日志文件' : run ? '会话' : '最近运行'}</dt>
        <dd>
          {run && canOpen ? (
            <Button size="sm" icon={external ? <FileText size={13} /> : <MessageSquare size={13} />} onClick={() => onOpenLog(run)}>
              {external ? '查看日志' : '打开会话'}
            </Button>
          ) : run ? '暂不可用' : '暂无下发记录'}
        </dd>
        {onOpenArchive && (run || activeList?.listId) && (
          <>
            <dt>任务档案</dt>
            <dd>
              <Button
                size="sm"
                icon={<Archive size={13} />}
                onClick={() => onOpenArchive({
                  taskUid: run?.taskUid,
                  listId: activeList?.listId || run?.listId,
                  taskId: row.id,
                  runId: run?.runId,
                })}
              >
                查看档案
              </Button>
            </dd>
          </>
        )}
        {row.detailPath && <>
          <dt className="ma-slices__delegation">委派任务详情</dt>
          <dd className="ma-slices__delegation">
            <DelegationDetail key={row.detailPath} listPath={activeListId} detailPath={row.detailPath} />
          </dd>
        </>}
        {row.remark && <><dt>备注</dt><dd>{withCode(row.remark)}</dd></>}
        <dt>执行方式</dt><dd>{[row.model, row.coord, row.agent, row.granularity && `粒度 ${row.granularity}`].filter(Boolean).join(' · ') || '—'}</dd>
        {row.dirStack && <><dt>技术栈</dt><dd>{withCode(row.dirStack)}</dd></>}
        <dt>文件范围</dt><dd>{withCode(row.fileScope || '—')}</dd>
        {run && !row.resumed && <><dt>运行结果</dt><dd>{run.resultStatus && <Tag variant={resultTagVariant(run.resultStatus)}>{run.resultStatus}</Tag>} 改动 {run.filesChanged} 个文件 · {run.resultPath || '暂无结果文件'}</dd></>}
      </dl>
    );
  };
  const statuses = [
    { key: 'all', label: '全部', count: stats.total, icon: Layers },
    { key: 'other', label: '待办 / 暂停', count: stats.other, icon: Clock },
    { key: 'running', label: '运行中', count: stats.running, icon: Activity },
    { key: 'failed', label: '失败 / 超时 / 取消', count: stats.failed, icon: XCircle },
    { key: 'done', label: '已完成', count: stats.done, icon: CheckCircle2 },
  ] as const;

  return (
    <div ref={paneRef} className="ma-slices">
      <header className="ma-slices__topbar">
        <FileText size={16} aria-hidden="true" />
        <h2 className="ma-slices__title">任务清单</h2>
        <div className="ma-slices__scope" role="tablist" aria-label="清单范围">
          <button
            type="button"
            role="tab"
            aria-selected={!viewingArchived}
            disabled={!ongoingLists.length}
            onClick={() => switchScope(false)}
          >
            进行中 <strong>{ongoingLists.length}</strong>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={viewingArchived}
            data-archived="true"
            disabled={!archivedLists.length}
            onClick={() => switchScope(true)}
          >
            <FolderOpen size={13} aria-hidden="true" />已归档 <strong>{archivedLists.length}</strong>
          </button>
        </div>
        <select
          className="ma-slices__picker"
          aria-label="切换任务清单"
          value={activeListId}
          disabled={!lists.length}
          onChange={(event) => {
            setActiveListId(event.target.value);
            setSelectedId('');
            setFilterKind('all');
            setSearchQuery('');
          }}
        >
          {!lists.length && <option value="">任务清单</option>}
          {scopeLists.map((list) => (
            <option key={list.filePath} value={list.filePath}>{list.fileName}</option>
          ))}
        </select>
      </header>
      {activeList?.archived && (
        <div className="ma-slices__banner" role="status">
          <FolderOpen size={14} aria-hidden="true" />
          <span>该清单已归档，仅供查看</span>
          {activeList.archiveName && <code>{activeList.archiveName}</code>}
        </div>
      )}
      {!!lists.length && (
        <div className="ma-slices__tools">
          <div className="ma-slices__filters" role="group" aria-label="按任务状态筛选">
            {statuses.map(({ key, label, count, icon: Icon }) => (
              <button
                key={key}
                type="button"
                data-status={key}
                aria-pressed={filterKind === key}
                onClick={() => setFilterKind(filterKind === key ? 'all' : key)}
              >
                <Icon size={13} />{label} <strong>{count}</strong>
              </button>
            ))}
          </div>
          <Input
            type="search"
            icon={<Search size={14} />}
            aria-label="搜索任务"
            placeholder="编号、描述、类别、模型或角色"
            value={searchQuery}
            onChange={(event) => setSearchQuery(event.target.value)}
          />
        </div>
      )}
      {note && <div className="ma-slices__note"><AlertTriangle size={14} aria-hidden="true" />{note}</div>}
      <div className="ma-slices__workspace">
        <div className="ma-slices__list">
          {!!filteredSlices.length && (
            <div className="ma-slices__columns" aria-hidden="true">
              <span>编号</span><span>任务</span><span>{hasDispatch ? '当前状态' : '清单状态'}</span><span>执行模型</span><span>{hasDispatch ? '最近运行' : '任务类别'}</span>
            </div>
          )}
          {filteredSlices.map((row) => {
            const run = row.latestRun;
            const kind = run ? runStatusKind(run) : sliceStatusKind(row.status);
            const error = effectiveBucket(row) === 'failed' ? run?.errorMessage : '';
            const expanded = row.id === (wide ? focused?.id : selectedId);
            const [title, ...body] = row.description.split(/<br\s*\/?>|\r?\n/i);
            const description = body.join(' ');
            return (
              <article key={row.id} className="ma-slices__row" data-expanded={expanded}>
                <button
                  type="button"
                  className="ma-slices__summary"
                  aria-expanded={wide ? undefined : expanded}
                  aria-pressed={wide ? expanded : undefined}
                  onClick={() => {
                    setSelectedId(!wide && expanded ? '' : row.id);
                  }}
                >
                  <span className="ma-slices__id">
                    {!wide && (expanded ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />)}
                    {row.id}
                  </span>
                  <span className="ma-slices__task">
                    <strong>{withCode(title || row.id)}</strong>
                    {description && <span title={description}>{withCode(description)}</span>}
                  </span>
                  <Tag variant={!run && kind === 'waiting' ? 'neutral' : statusTagVariant(kind)} icon={<StatusGlyph status={kind} spinning={kind === 'running'} />}>
                    {run ? (run.status === DISPATCH_STATUS_DONE ? '已完成' : run.status === DISPATCH_STATUS_FAILED ? '失败' : runStatusText(run)) : cleanSliceStatusLabel(row.status)}
                  </Tag>
                  <span className="ma-slices__model">{row.model || '—'}</span>
                  {row.resumed ? <span>会话续跑</span> : hasDispatch ? <RunBadge run={run} now={now} /> : <span>{row.category || '—'}</span>}
                </button>
                {error && <div className="ma-slices__actions"><span role="alert">{error}</span></div>}
                {!wide && expanded && renderDetails(row)}
              </article>
            );
          })}
          {!filteredSlices.length && (
            <div className="ma-slices__empty">
              {!loaded ? '正在读取任务清单…' : !lists.length ? (
                <>
                  <Layers size={24} aria-hidden="true" />
                  <strong>
                    当前目录没有任务清单{' '}
                    <InfoTip
                      label="清单查找位置"
                      text="查找 Document/开发文档/任务清单-*.md 与 Document/归档/*/任务清单-*.md（同时兼容历史 切片清单-*.md）"
                    />
                  </strong>
                </>
              ) : !slices.length ? '清单中没有任务条目' : (
                <>
                  没有符合当前筛选条件的任务
                  <Button size="sm" onClick={() => {
                    setFilterKind('all');
                    setSearchQuery('');
                  }}>清除筛选</Button>
                </>
              )}
            </div>
          )}
        </div>
        {wide && focused && (
          <aside key={focused.id} className="ma-slices__inspector" aria-label="任务详情">
            <h3 className="ma-slices__inspector-title">{focused.id} · 任务详情</h3>
            <p>{withCode(plainText(focused.description))}</p>
            {effectiveBucket(focused) === 'failed' && focused.latestRun?.errorMessage && <div className="ma-slices__note">{focused.latestRun.errorMessage}</div>}
            {renderDetails(focused)}
          </aside>
        )}
      </div>
    </div>
  );
}
