import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { RpcClientError, rpc } from '../api/client';
import {
  errorText,
  parseLogLine,
  parseLogStreamMeta,
  parseLogwatchLineEvent,
  parseLogwatchStatusEvent,
  parseTaskRecord,
  parseTaskUpdatedEvent,
  readArray,
} from '../api/parse';
import {
  DISPATCH_STATUS_CANCELLED,
  DISPATCH_STATUS_DONE,
  DISPATCH_STATUS_FAILED,
  DISPATCH_STATUS_QUEUED,
  DISPATCH_STATUS_RUNNING,
  DISPATCH_STATUS_TIMEOUT,
  ERR_LOG_WATCH_NOT_FOUND,
  ERR_METHOD_NOT_FOUND,
  LOGWATCH_STATUS_CLOSED,
  LOGWATCH_STATUS_ERROR,
  LOGWATCH_STATUS_FOLLOWING,
  LOGWATCH_STATUS_WAITING,
  RPC_METHODS,
  TOPIC_DISPATCH_FINISHED,
  TOPIC_DISPATCH_UPDATED,
  TOPIC_LOGWATCH_LINE,
  TOPIC_LOGWATCH_STATUS,
  TOPIC_TASK_FINISHED,
  TOPIC_TASK_UPDATED,
  type DispatchStatus,
  type LogLine,
  type LogStreamMeta,
  type LogwatchStreamStatus,
  type TaskRecord,
} from '../api/types';
import { parseDispatchFinishedEvent } from '../api/parse';
import {
  AlertTriangle,
  Button,
  Clock,
  FileText,
  FolderOpen,
  Input,
  Logs,
  Search,
  Square,
  StatusGlyph,
  ToTray as FollowResumeIcon,
  Trash2,
  X,
  type StatusKind,
} from '../components';
import { LogEvent } from './LogEvent';
import { InfoTip } from '../components/InfoTip';
import './LogWatchView.css';

/** 独立日志文件可选解析格式，与 task.logs.open.format 一致；托管运行由服务端按模板决定。 */
const FORMAT_OPTIONS: readonly { value: string; label: string }[] = [
  { value: 'auto', label: '自动识别' },
  { value: 'codex', label: 'codex --json' },
  { value: 'claude', label: 'claude stream-json' },
  { value: 'agy', label: 'agy stream-json' },
  { value: 'agy-wsl', label: 'agy-wsl stream-json' },
  { value: 'kimi', label: 'kimi stream-json' },
  { value: 'myagent', label: 'myagent 会话事件' },
  { value: 'plain', label: '纯文本' },
  { value: 'raw', label: 'raw 原文' },
];

/** 兼容只按行数分页的服务，按每行约 200 KiB 的命令原文和输出为 16 MiB 帧留余量。 */
const TAIL_LIMIT = 64;
/** 极端情况下每页只能容纳一行，最多追完服务端的 2000 行环形缓冲。 */
const MAX_TAIL_PAGES = 2000;

export type LogWatchKind = 'managed' | 'observer';

export interface LogWatchViewHandle {
  applyEvent(topic: string, data: unknown): void;
}

export interface LogWatchViewProps {
  workspacePath: string;
  /** 旧布局持久化的流标识；服务端已重启时按 runId 或 path 重新接入。 */
  initialStreamId?: string;
  initialLogPath?: string;
  initialRunId?: string;
  initialExecutor?: string;
  initialTitle?: string;
  initialKind?: LogWatchKind;
  /** 新绑定或重连成功后回写窗格属性，使停靠、浮动与布局恢复继续绑定同一日志流。 */
  onBindStream?: (meta: LogStreamMeta, kind: LogWatchKind) => void;
  registerHandle: (handle: LogWatchViewHandle | null) => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
}

const EXECUTOR_LABELS: Record<string, string> = {
  codex: 'Codex',
  claude: 'Claude Code',
  agy: 'agy',
  'agy-wsl': 'agy-wsl',
  kimi: 'Kimi',
};

const RUN_STATUS_LABELS: Record<DispatchStatus, string> = {
  [DISPATCH_STATUS_QUEUED]: '等待执行',
  [DISPATCH_STATUS_RUNNING]: '执行中',
  [DISPATCH_STATUS_DONE]: '已完成',
  [DISPATCH_STATUS_FAILED]: '失败',
  [DISPATCH_STATUS_TIMEOUT]: '超时',
  [DISPATCH_STATUS_CANCELLED]: '已停止',
};

function runStatusKind(status: DispatchStatus): StatusKind {
  switch (status) {
    case DISPATCH_STATUS_RUNNING:
      return 'running';
    case DISPATCH_STATUS_QUEUED:
      return 'waiting';
    case DISPATCH_STATUS_DONE:
      return 'done';
    case DISPATCH_STATUS_FAILED:
      return 'failed';
    case DISPATCH_STATUS_TIMEOUT:
      return 'retry';
    case DISPATCH_STATUS_CANCELLED:
      return 'paused';
    default:
      return 'todo';
  }
}

function runStatusTone(status: DispatchStatus): 'accent' | 'ok' | 'err' | 'warn' | 'neutral' {
  switch (status) {
    case DISPATCH_STATUS_RUNNING:
      return 'accent';
    case DISPATCH_STATUS_QUEUED:
      return 'warn';
    case DISPATCH_STATUS_DONE:
      return 'ok';
    case DISPATCH_STATUS_FAILED:
      return 'err';
    case DISPATCH_STATUS_TIMEOUT:
      return 'warn';
    default:
      return 'neutral';
  }
}

function streamStatusKind(status: LogwatchStreamStatus): StatusKind {
  switch (status) {
    case LOGWATCH_STATUS_FOLLOWING:
      return 'running';
    case LOGWATCH_STATUS_WAITING:
      return 'waiting';
    case LOGWATCH_STATUS_CLOSED:
      return 'paused';
    case LOGWATCH_STATUS_ERROR:
      return 'failed';
    default:
      return 'todo';
  }
}

function streamStatusText(status: LogwatchStreamStatus): string {
  switch (status) {
    case LOGWATCH_STATUS_FOLLOWING:
      return '跟随中';
    case LOGWATCH_STATUS_WAITING:
      return '等待文件';
    case LOGWATCH_STATUS_CLOSED:
      return '已停止跟随';
    case LOGWATCH_STATUS_ERROR:
      return '读取异常';
    default:
      return status;
  }
}

function streamStatusTone(status: LogwatchStreamStatus): 'accent' | 'ok' | 'err' | 'warn' | 'neutral' {
  switch (status) {
    case LOGWATCH_STATUS_FOLLOWING:
      return 'accent';
    case LOGWATCH_STATUS_WAITING:
      return 'warn';
    case LOGWATCH_STATUS_ERROR:
      return 'err';
    default:
      return 'neutral';
  }
}

function rpcCode(err: unknown): number | undefined {
  return err instanceof RpcClientError ? err.code : undefined;
}

function streamNotFound(err: unknown): boolean {
  return rpcCode(err) === ERR_LOG_WATCH_NOT_FOUND;
}

function sameWorkspace(a: string, b: string): boolean {
  const normalize = (value: string) => value.trim().replace(/[\\/]+/g, '/').replace(/\/+$/, '').toLowerCase();
  return normalize(a) === normalize(b);
}

const MAX_LOG_LINES = 5000;

function mergeLines(current: readonly LogLine[], incoming: readonly LogLine[]): LogLine[] {
  if (incoming.length === 0) {
    return current.length === 0 ? [] : [...current];
  }
  if (incoming.length === 1 && incoming[0]!.seq > (current.at(-1)?.seq ?? 0)) {
    const next = [...current, incoming[0]!];
    return next.length > MAX_LOG_LINES ? next.slice(next.length - MAX_LOG_LINES) : next;
  }
  const bySeq = new Map<number, LogLine>();
  for (const line of current) {
    bySeq.set(line.seq, line);
  }
  for (const line of incoming) {
    bySeq.set(line.seq, line);
  }
  const sorted = [...bySeq.values()].sort((a, b) => a.seq - b.seq);
  return sorted.length > MAX_LOG_LINES ? sorted.slice(sorted.length - MAX_LOG_LINES) : sorted;
}

function lineSearchText(line: LogLine): string {
  return `${line.summary}\n${line.kind}\n${line.raw}`.toLowerCase();
}

function elapsedClock(now: number, since: number) {
  if (!since) return '—';
  const sec = Math.max(0, Math.floor((now - since) / 1000));
  return [Math.floor(sec / 3600), Math.floor(sec / 60) % 60, sec % 60]
    .map(value => String(value).padStart(2, '0')).join(':');
}

// 窗格关闭后可能收不到任务终态，只保留最近活跃的 128 个任务，避免常驻窗口无限累积。
const MAX_CLOCK_RUNS = 128;
const logProgress = new Map<string, { seq: number; updatedAt: number }>();

/** 秒钟独立刷新，避免每秒重新渲染日志列表。 */
function RunClock({ runId, startedAt, latest }: { runId: string; startedAt: number; latest?: LogLine }) {
  const [, setTick] = useState(0);
  useEffect(() => {
    // WebView2 在后台可能暂停定时器，恢复时立即刷新，避免拿旧时钟减去后台收到的新行时间。
    const refresh = () => setTick(value => value + 1);
    const timer = window.setInterval(refresh, 1000);
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', refresh);
    return () => {
      window.clearInterval(timer);
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', refresh);
    };
  }, []);
  const now = Date.now();
  // 重新挂载时补读可能分多页返回，只有超过该任务已见的最大序号才算新输出。
  const previous = logProgress.get(runId);
  const seq = latest?.seq ?? 0;
  const updatedAt = previous && seq <= previous.seq
    ? previous.updatedAt
    : latest?.timestamp || latest?.receivedAt || 0;
  useLayoutEffect(() => {
    if (!updatedAt || seq <= (logProgress.get(runId)?.seq ?? 0)) return;
    logProgress.delete(runId);
    logProgress.set(runId, { seq, updatedAt });
    if (logProgress.size > MAX_CLOCK_RUNS) logProgress.delete(logProgress.keys().next().value!);
  }, [runId, seq, updatedAt]);
  return <>
    <span className="ma-logwatch__footer-counts">已运行 {elapsedClock(now, startedAt)}</span>
    <span className="ma-logwatch__footer-counts">距上次更新 {elapsedClock(now, updatedAt)}</span>
  </>;
}

/**
 * 单窗格日志视图：一个实例只绑定一条日志流。
 * 托管运行按 runId 接入服务端直推流，独立观察按文件路径跟随；两者共用同一套行序号去重与渲染。
 */
export function LogWatchView({
  workspacePath,
  initialStreamId,
  initialLogPath,
  initialRunId,
  initialExecutor,
  initialTitle,
  initialKind,
  onBindStream,
  registerHandle,
  reloadToken,
  onNotify,
}: LogWatchViewProps) {
  const paneRef = useRef<HTMLDivElement | null>(null);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const contentRef = useRef<HTMLDivElement | null>(null);
  const lastTop = useRef(0);
  const firstRow = useRef<Element | null>(null);
  const [historyCursor, setHistoryCursor] = useState(0);
  const historyPending = useRef(false);
  const [hiddenCount, setHiddenCount] = useState(0);
  const mountedRef = useRef(true);
  const initialRef = useRef({
    workspacePath,
    streamId: initialStreamId?.trim() ?? '',
    logPath: initialLogPath?.trim() ?? '',
    runId: initialRunId?.trim() ?? '',
    executor: initialExecutor?.trim() ?? '',
    title: initialTitle?.trim() ?? '',
    kind: initialKind ?? (initialRunId?.trim() ? 'managed' : 'observer'),
  });
  const onBindStreamRef = useRef(onBindStream);
  onBindStreamRef.current = onBindStream;

  const [meta, setMeta] = useState<LogStreamMeta | null>(null);
  const metaRef = useRef<LogStreamMeta | null>(null);
  const activeRunIdRef = useRef(initialRef.current.runId);
  const [activeRunId, setActiveRunId] = useState(initialRef.current.runId);
  const kindRef = useRef<LogWatchKind>(initialRef.current.kind);
  const [kind, setKind] = useState<LogWatchKind>(initialRef.current.kind);
  const [connecting, setConnecting] = useState(
    initialRef.current.streamId !== '' || initialRef.current.runId !== '' || initialRef.current.logPath !== '',
  );
  const [lines, setLines] = useState<LogLine[]>([]);
  const [clearedSeq, setClearedSeq] = useState(0);
  const [expandedSeq, setExpandedSeq] = useState<number | null>(null);
  const [autoScroll, setAutoScroll] = useState(true);
  const autoScrollRef = useRef(true);
  const [unseen, setUnseen] = useState(0);
  const [errorOnly, setErrorOnly] = useState(false);
  const [filterQuery, setFilterQuery] = useState('');
  const [note, setNote] = useState('');
  const [run, setRun] = useState<TaskRecord | null>(null);
  const [confirmStop, setConfirmStop] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [stoppingFollow, setStoppingFollow] = useState(false);
  const [openPath, setOpenPath] = useState('');
  const [openFormat, setOpenFormat] = useState('auto');
  const [opening, setOpening] = useState(false);
  const lastSeqRef = useRef(0);
  const releaseTimersRef = useRef<Map<string, number>>(new Map());

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    autoScrollRef.current = autoScroll;
  }, [autoScroll]);

  const applyIncoming = useCallback((incoming: LogLine[], reset: boolean) => {
    if (incoming.length === 0 && !reset) {
      return;
    }
    let maxSeq = 0;
    for (const line of incoming) {
      if (line.seq > maxSeq) {
        maxSeq = line.seq;
      }
    }
    if (maxSeq > lastSeqRef.current) {
      lastSeqRef.current = maxSeq;
    }
    setLines((prev) => mergeLines(reset ? [] : prev, incoming));
  }, []);

  const applyIncomingRef = useRef(applyIncoming);
  applyIncomingRef.current = applyIncoming;

  // 历史补页以原首行的前一个序号为上界，返回实际读到的末行序号。
  const loadTail = useCallback(async (streamId: string, afterSeq: number, until = Infinity) => {
    let cursor = afterSeq;
    for (let page = 0; page < MAX_TAIL_PAGES; page += 1) {
      const res = await rpc(RPC_METHODS.TaskLogsTail, {
        workspacePath,
        streamId,
        afterSeq: cursor,
        limit: Math.min(TAIL_LIMIT, until - cursor),
      });
      if (!mountedRef.current || metaRef.current?.streamId !== streamId) {
        break;
      }
      const incoming: LogLine[] = [];
      for (const raw of readArray(res.lines) ?? []) {
        const line = parseLogLine(raw);
        if (line && line.seq <= until) {
          incoming.push(line);
        }
      }
      if (!incoming.length) break;
      const nextCursor = incoming.reduce((max, line) => Math.max(line.seq, max), cursor);
      if (nextCursor <= cursor) break;
      applyIncomingRef.current(incoming, false);
      cursor = nextCursor;
      if (cursor >= until || (!res.hasMore && incoming.length < TAIL_LIMIT)) break;
    }
    return cursor;
  }, [workspacePath]);

  const bindMeta = useCallback(
    (next: LogStreamMeta, reset: boolean, notify: boolean) => {
      const previous = metaRef.current;
      metaRef.current = next;
      setMeta(next);
      if (next.runId !== '') {
        activeRunIdRef.current = next.runId;
        setActiveRunId(next.runId);
        if (kindRef.current !== 'managed') {
          kindRef.current = 'managed';
          setKind('managed');
        }
      }
      const switched = previous === null || previous.streamId !== next.streamId;
      if (reset && switched) {
        // nextSeq 指向下一条输出，首屏只读末页，实时补读也从同一边界开始。
        lastSeqRef.current = Math.max(0, next.nextSeq - 1 - TAIL_LIMIT);
        setHistoryCursor(lastSeqRef.current);
        setHiddenCount(0);
        autoScrollRef.current = true;
        setLines([]);
        setClearedSeq(0);
        setExpandedSeq(null);
        setErrorOnly(false);
        setFilterQuery('');
        setAutoScroll(true);
        setUnseen(0);
      }
      if (notify && onBindStreamRef.current && switched) {
        onBindStreamRef.current(next, next.runId !== '' || kindRef.current === 'managed' ? 'managed' : 'observer');
      }
      void loadTail(next.streamId, lastSeqRef.current).catch((err: unknown) => {
        if (mountedRef.current && metaRef.current?.streamId === next.streamId) {
          setNote(`读取日志内容失败：${errorText(err)}`);
        }
      });
    },
    [loadTail],
  );
  const bindMetaRef = useRef(bindMeta);
  bindMetaRef.current = bindMeta;

  const openStream = useCallback(
    async (request: { streamId?: string; runId?: string; path?: string; format?: string; title?: string }) => {
      const res = await rpc(RPC_METHODS.TaskLogsOpen, {
        workspacePath,
        ...(request.streamId ? { streamId: request.streamId } : {}),
        ...(request.runId ? { runId: request.runId } : {}),
        ...(request.path ? { path: request.path } : {}),
        ...(request.format ? { format: request.format } : {}),
        ...(request.title ? { title: request.title } : {}),
      });
      const parsed = parseLogStreamMeta(res);
      if (!parsed) {
        throw new Error('服务端返回的流元数据不符合契约');
      }
      return parsed;
    },
    [workspacePath],
  );

  // 服务重启后流编号会重新分配，托管日志始终按运行标识找回对应的流。
  useEffect(() => {
    const initial = initialRef.current;
    if (initial.streamId === '' && initial.runId === '' && initial.logPath === '') {
      return;
    }
    let cancelled = false;
    void (async () => {
      try {
        let next: LogStreamMeta | null = null;
        if (initial.runId !== '') {
          next = await openStream({ runId: initial.runId, title: initial.title });
        } else if (initial.streamId !== '') {
          try {
            next = await openStream({ streamId: initial.streamId });
          } catch (err) {
            if (!streamNotFound(err) || !initial.logPath) throw err;
            next = await openStream({ path: initial.logPath, title: initial.title });
          }
        } else {
          next = await openStream({ path: initial.logPath, title: initial.title, format: 'auto' });
        }
        if (cancelled || !mountedRef.current) {
          return;
        }
        if (next.runId !== '' || kindRef.current === 'managed') {
          kindRef.current = 'managed';
          setKind('managed');
        } else {
          kindRef.current = 'observer';
          setKind('observer');
        }
        setNote('');
        setConnecting(false);
        bindMetaRef.current(next, true, true);
      } catch (err) {
        if (!cancelled && mountedRef.current) {
          setConnecting(false);
          setNote(`接入日志流失败：${errorText(err)}`);
        }
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [openStream]);

  const refreshRun = useCallback(
    async (runId: string) => {
      if (runId === '') {
        return;
      }
      try {
        const res = await rpc(RPC_METHODS.TaskGet, { runId, workspacePath });
        const parsed = parseTaskRecord(res);
        if (!parsed) {
          throw new Error('服务端返回的任务记录不符合契约');
        }
        if (mountedRef.current && activeRunIdRef.current === runId) {
          setRun(parsed);
        }
      } catch (err) {
        if (rpcCode(err) === ERR_METHOD_NOT_FOUND) {
          try {
            const legacy = await rpc(RPC_METHODS.DispatchGet, { runId });
            const parsed = parseTaskRecord(legacy);
            if (parsed && mountedRef.current && activeRunIdRef.current === runId) {
              setRun(parsed);
            }
            return;
          } catch (legacyErr) {
            if (mountedRef.current) {
              onNotify('读取任务记录失败', errorText(legacyErr));
            }
            return;
          }
        }
        if (mountedRef.current && streamNotFound(err) === false) {
          onNotify('读取任务记录失败', errorText(err));
        }
      }
    },
    [onNotify, workspacePath],
  );

  useEffect(() => {
    const runId = activeRunId;
    if (kind !== 'managed' || runId === '') {
      return;
    }
    void refreshRun(runId);
  }, [activeRunId, kind, refreshRun]);

  // 恢复订阅后可能先收到新行，补读游标必须在异步请求前固定。
  const previousReloadRef = useRef(reloadToken);
  useEffect(() => {
    if (reloadToken === previousReloadRef.current) {
      return;
    }
    previousReloadRef.current = reloadToken;
    let cancelled = false;
    void (async () => {
      const current = metaRef.current;
      const afterSeq = lastSeqRef.current;
      if (current?.status === LOGWATCH_STATUS_CLOSED && kindRef.current === 'observer') return;
      try {
        if (current) {
          let next: LogStreamMeta | null = null;
          try {
            next = await openStream({ streamId: current.streamId });
          } catch (err) {
            if (!streamNotFound(err)) {
              throw err;
            }
            const runId = activeRunIdRef.current || current.runId;
            if (runId !== '') {
              next = await openStream({ runId, title: current.title });
            } else if (current.path !== '') {
              next = await openStream({ path: current.path, title: current.title, format: current.format });
            } else {
              throw err;
            }
          }
          if (cancelled || !mountedRef.current || metaRef.current?.streamId !== current.streamId ||
              (kindRef.current === 'observer' && metaRef.current.status === LOGWATCH_STATUS_CLOSED)) {
            return;
          }
          setNote('');
          // 同一流只更新状态并续读；流标识变化（服务端重启后重建）才重新绑定窗格属性。
          if (next.streamId === current.streamId) {
            metaRef.current = next;
            setMeta(next);
            void loadTail(next.streamId, afterSeq).catch((err: unknown) => {
              if (!cancelled && mountedRef.current) {
                setNote(`续读日志失败：${errorText(err)}`);
              }
            });
          } else {
            bindMetaRef.current(next, true, true);
          }
        } else if (activeRunIdRef.current !== '') {
          const next = await openStream({ runId: activeRunIdRef.current });
          if (!cancelled && mountedRef.current) {
            bindMetaRef.current(next, true, true);
          }
        } else if (initialRef.current.logPath !== '') {
          const next = await openStream({ path: initialRef.current.logPath });
          if (!cancelled && mountedRef.current) {
            bindMetaRef.current(next, true, true);
          }
        }
      } catch (err) {
        if (!cancelled && mountedRef.current) {
          setNote(`重连日志流失败：${errorText(err)}`);
        }
      }
    })();
    if (kind === 'managed' && activeRunIdRef.current !== '') {
      void refreshRun(activeRunIdRef.current);
    }
    return () => {
      cancelled = true;
    };
  }, [loadTail, openStream, refreshRun, reloadToken]);

  // 窗格关闭只释放该观察：托管进程继续执行，重新查看时同一流仍从历史序号续接。
  const boundStreamId = meta?.streamId ?? '';
  useEffect(() => {
    if (boundStreamId === '') {
      return;
    }
    const timers = releaseTimersRef.current;
    const pending = timers.get(boundStreamId);
    if (pending !== undefined) {
      window.clearTimeout(pending);
      timers.delete(boundStreamId);
    }
    return () => {
      // StrictMode 会同步重跑挂载副作用，延后一拍释放可避免把仍需显示的观察误关。
      const timer = window.setTimeout(() => {
        timers.delete(boundStreamId);
        void rpc(RPC_METHODS.TaskLogsClose, { workspacePath, streamId: boundStreamId }).catch(() => {
          // 窗格已卸载或流已被服务端关闭时无需再提示。
        });
      }, 80);
      timers.set(boundStreamId, timer);
    };
  }, [boundStreamId, workspacePath]);

  const pendingTail = useRef(new Map<string, number>());
  const catchUp = useCallback((streamId: string) => {
    const pending = pendingTail.current;
    const cursor = lastSeqRef.current;
    // 每条流只允许一次在途补读，期间再次缺行时保留最早缺口。
    if (pending.has(streamId)) {
      pending.set(streamId, Math.min(cursor, pending.get(streamId)!));
      return;
    }
    void (async () => {
      let after = cursor;
      try {
        while (mountedRef.current && metaRef.current?.streamId === streamId) {
          pending.set(streamId, Infinity);
          await loadTail(streamId, after);
          after = pending.get(streamId)!;
          if (!Number.isFinite(after)) break;
        }
      } catch (err) {
        if (mountedRef.current && metaRef.current?.streamId === streamId && metaRef.current.status !== LOGWATCH_STATUS_CLOSED) {
          setNote(`续读日志失败：${errorText(err)}`);
        }
      } finally {
        pending.delete(streamId);
      }
    })();
  }, [loadTail]);

  const applyEvent = useCallback(
    (topic: string, data: unknown) => {
      switch (topic) {
        case TOPIC_DISPATCH_UPDATED:
        case TOPIC_TASK_UPDATED: {
          const record = topic === TOPIC_TASK_UPDATED ? parseTaskUpdatedEvent(data)?.record ?? null : parseTaskRecord(data);
          if (!record) {
            return;
          }
          const expected = activeRunIdRef.current || metaRef.current?.runId || '';
          if (expected === '' || record.runId !== expected) {
            return;
          }
          if (record.workspacePath !== '' && !sameWorkspace(record.workspacePath, workspacePath)) {
            return;
          }
          setRun(record);
          return;
        }
        case TOPIC_DISPATCH_FINISHED:
        case TOPIC_TASK_FINISHED: {
          // 终态事件只刷新当前匹配运行的记录；不创建窗格、不改变其他运行或用户的跟随状态。
          const runId = parseDispatchFinishedEvent(data)?.runId ?? '';
          const expected = activeRunIdRef.current || metaRef.current?.runId || '';
          if (expected !== '' && runId === expected) {
            void refreshRun(runId);
            if (metaRef.current) catchUp(metaRef.current.streamId);
          }
          return;
        }
        case TOPIC_LOGWATCH_LINE: {
          const streamId = metaRef.current?.streamId;
          if (!streamId) return;
          const batch = data as { lines?: unknown[]; lost?: boolean } | null;
          const items = Array.isArray(batch?.lines) ? batch.lines : [data];
          let seq = lastSeqRef.current;
          let gap = batch?.lost === true;
          const lines = items.flatMap(item => {
            const payload = parseLogwatchLineEvent(item);
            if (!payload || payload.streamId !== streamId || payload.line.seq <= seq) return [];
            if (payload.line.seq > seq + 1) gap = true;
            seq = payload.line.seq;
            return [payload.line];
          });
          // 补读必须从本批合并前的序号开始，否则批内缺口会被最高序号掩盖。
          if (gap) catchUp(streamId);
          if (!lines.length) return;
          if (!autoScrollRef.current) setUnseen(prev => prev + lines.length);
          applyIncomingRef.current(lines, false);
          return;
        }
        case TOPIC_LOGWATCH_STATUS: {
          const payload = parseLogwatchStatusEvent(data);
          if (!payload) {
            return;
          }
          if (metaRef.current?.streamId !== payload.streamId) {
            return;
          }
          const next = { ...metaRef.current, status: payload.status };
          metaRef.current = next;
          setMeta(next);
          return;
        }
        default:
          return;
      }
    },
    [workspacePath, catchUp, refreshRun],
  );

  useEffect(() => {
    registerHandle({ applyEvent });
    return () => {
      registerHandle(null);
    };
  }, [applyEvent, registerHandle]);

  const followLatest = useCallback(() => {
    const el = bodyRef.current;
    if (!el || !el.clientHeight || !autoScrollRef.current) return;
    el.scrollTop = el.scrollHeight;
    lastTop.current = el.scrollTop;
  }, []);

  useLayoutEffect(followLatest, [followLatest, lines, autoScroll, errorOnly, filterQuery, boundStreamId]);

  useLayoutEffect(() => {
    const body = bodyRef.current;
    const content = contentRef.current;
    if (!body || !content) return;
    // 后台标签页没有布局高度，重新显示和正文换行均不会触发行数据更新。
    const observer = new ResizeObserver(followLatest);
    observer.observe(body);
    observer.observe(content);
    return () => observer.disconnect();
  }, [boundStreamId, followLatest]);

  const resumeFollow = useCallback(() => {
    autoScrollRef.current = true;
    setAutoScroll(true);
    setUnseen(0);
  }, []);

  const unclearedLines = useMemo(
    () => lines.filter((line) => line.seq > clearedSeq),
    [lines, clearedSeq],
  );

  const visibleLines = useMemo(() => {
    const q = filterQuery.trim().toLowerCase();
    return unclearedLines.filter((line) => {
      if (errorOnly && !line.isError) {
        return false;
      }
      if (q === '') {
        return true;
      }
      return lineSearchText(line).includes(q);
    });
  }, [unclearedLines, errorOnly, filterQuery]);

  // 跟随时限制挂载行数，暂停时固定起点，以免新消息挤走正在阅读的行。
  const start = autoScroll ? Math.max(0, visibleLines.length - TAIL_LIMIT) : hiddenCount;
  useLayoutEffect(() => {
    const body = bodyRef.current;
    const content = contentRef.current;
    const previous = firstRow.current;
    firstRow.current = content?.firstElementChild ?? null;
    // Chromium 在 scrollTop 为零时不保留滚动锚点，补页后按原首行的位移还原阅读位置。
    if (!autoScroll && body && content && previous && previous !== firstRow.current && content.contains(previous)) {
      body.scrollTop += previous.getBoundingClientRect().top - content.getBoundingClientRect().top;
      lastTop.current = body.scrollTop;
    }
  }, [autoScroll, visibleLines, start]);

  useLayoutEffect(() => {
    setHiddenCount(0);
  }, [filterQuery, errorOnly]);

  const pauseFollow = () => {
    autoScrollRef.current = false;
    setHiddenCount(start);
    setAutoScroll(false);
  };

  const loadEarlier = useCallback(async (all: boolean) => {
    if (!boundStreamId || !historyCursor || historyPending.current || clearedSeq) return;
    historyPending.current = true;
    const after = all ? 0 : Math.max(0, historyCursor - TAIL_LIMIT);
    try {
      const last = await loadTail(boundStreamId, after, historyCursor);
      if (mountedRef.current && metaRef.current?.streamId === boundStreamId) {
        // 环形缓冲已淘汰目标页时，继续向前请求也无法取得更早的记录。
        setHistoryCursor(last === after ? 0 : after);
      }
    } catch (err) {
      if (mountedRef.current && metaRef.current?.streamId === boundStreamId) {
        setNote(`读取历史日志失败：${errorText(err)}`);
      }
    } finally {
      historyPending.current = false;
    }
  }, [boundStreamId, historyCursor, clearedSeq, loadTail]);

  // 筛选需要覆盖缓冲区中尚未翻到的日志。
  useEffect(() => {
    if (filterQuery.trim() || errorOnly) void loadEarlier(true);
  }, [filterQuery, errorOnly, loadEarlier]);

  const errorCount = useMemo(
    () => unclearedLines.filter((line) => line.isError).length,
    [unclearedLines],
  );

  const toggleExpanded = useCallback((seq: number) => {
    setExpandedSeq((prev) => (prev === seq ? null : seq));
  }, []);

  const confirmCancelRun = useCallback(async () => {
    const runId = activeRunIdRef.current;
    if (runId === '' || stopping) {
      return;
    }
    setStopping(true);
    try {
      let raw: unknown;
      try {
        raw = await rpc(RPC_METHODS.TaskCancel, { runId, workspacePath });
      } catch (err) {
        if (rpcCode(err) !== ERR_METHOD_NOT_FOUND) {
          throw err;
        }
        raw = await rpc(RPC_METHODS.DispatchCancel, { runId });
      }
      const updated = parseTaskRecord(raw);
      if (updated && mountedRef.current) {
        setRun(updated);
      }
      if (mountedRef.current) {
        setConfirmStop(false);
        setNote('');
      }
    } catch (err) {
      if (mountedRef.current) {
        onNotify('停止任务失败', errorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setStopping(false);
      }
    }
  }, [onNotify, stopping, workspacePath]);

  const stopFollowing = useCallback(async () => {
    const current = metaRef.current;
    if (!current || stoppingFollow) {
      return;
    }
    setStoppingFollow(true);
    const timer = releaseTimersRef.current.get(current.streamId);
    if (timer !== undefined) {
      window.clearTimeout(timer);
      releaseTimersRef.current.delete(current.streamId);
    }
    try {
      await rpc(RPC_METHODS.TaskLogsClose, { workspacePath, streamId: current.streamId });
    } catch (err) {
      if (!streamNotFound(err)) {
        onNotify('停止跟随失败', errorText(err));
        if (mountedRef.current) {
          setStoppingFollow(false);
        }
        return;
      }
    }
    if (mountedRef.current) {
      const next = { ...current, status: LOGWATCH_STATUS_CLOSED };
      metaRef.current = next;
      setMeta(next);
      setStoppingFollow(false);
      setNote('');
      // 显式停止跟随需要重新打开流才能继续接收。
      setConnecting(false);
    }
  }, [onNotify, stoppingFollow, workspacePath]);

  const openObservedFile = useCallback(async () => {
    const target = openPath.trim();
    if (target === '' || opening) {
      if (target === '') {
        setNote('请输入要跟随的日志文件路径');
      }
      return;
    }
    setOpening(true);
    try {
      const next = await openStream({ path: target, format: openFormat });
      if (!mountedRef.current) {
        return;
      }
      kindRef.current = 'observer';
      setKind('observer');
      setMeta(null);
      metaRef.current = null;
      setOpenPath('');
      setNote('');
      setConfirmStop(false);
      setRun(null);
      bindMetaRef.current(next, true, true);
      if (next.status === LOGWATCH_STATUS_CLOSED) {
        // 服务端正常不会对新开的观察返回 closed；保持界面与元数据一致即可。
        setNote('该日志流已停止跟随');
      }
    } catch (err) {
      if (mountedRef.current) {
        setNote(`打开日志失败：${errorText(err)}`);
      }
    } finally {
      if (mountedRef.current) {
        setOpening(false);
      }
    }
  }, [openFormat, openPath, openStream, opening]);

  const executorName = (run?.executor || initialRef.current.executor || '').trim().toLowerCase();
  const executorLabel = executorName === ''
    ? ''
    : EXECUTOR_LABELS[executorName] ?? executorName;
  const displayTitle = (run?.title || meta?.title || initialRef.current.title || '').trim() || '执行日志';
  const managed = kind === 'managed' || activeRunId !== '';
  const runActive = run !== null && (run.status === DISPATCH_STATUS_RUNNING || run.status === DISPATCH_STATUS_QUEUED);
  useEffect(() => {
    if (run && !runActive) logProgress.delete(run.runId);
  }, [run, runActive]);
  const canStopProcess = managed && runActive;
  const followingStopped = meta?.status === LOGWATCH_STATUS_CLOSED;

  const renderHeader = (showStop: boolean) => (
    <header className="ma-logwatch__header">
      <Logs size={16} aria-hidden="true" />
      <strong className="ma-logwatch__title" title={meta?.path || displayTitle}>{displayTitle}</strong>
      {executorLabel !== '' && <span className="ma-logwatch__executor">{executorLabel}</span>}
      {managed && run && (
        <span className={`ma-logwatch__status ma-logwatch__status--${runStatusTone(run.status)}`}>
          <StatusGlyph status={runStatusKind(run.status)} spinning={run.status === DISPATCH_STATUS_RUNNING} />
          <span>{RUN_STATUS_LABELS[run.status]}</span>
        </span>
      )}
      {!managed && meta && (
        <span className={`ma-logwatch__status ma-logwatch__status--${streamStatusTone(meta.status)}`}>
          <StatusGlyph status={streamStatusKind(meta.status)} spinning={meta.status === LOGWATCH_STATUS_FOLLOWING} />
          <span>{streamStatusText(meta.status)}</span>
        </span>
      )}
      {showStop && managed && canStopProcess && (
        <button
          type="button"
          className="ma-logwatch__stop"
          title="停止托管进程"
          aria-haspopup="dialog"
          onClick={() => setConfirmStop(true)}
        >
          <Square size={12} aria-hidden="true" />
          <span>停止</span>
        </button>
      )}
      {showStop && !managed && meta && !followingStopped && (
        <button
          type="button"
          className="ma-logwatch__follow-stop"
          disabled={stoppingFollow}
          title="只停止观察该文件，不操作写入文件的进程"
          onClick={() => void stopFollowing()}
        >
          <span>{stoppingFollow ? '正在停止…' : '停止跟随'}</span>
        </button>
      )}
    </header>
  );

  if (meta === null) {
    return (
      <div ref={paneRef} className="ma-logwatch" data-kind={managed ? 'managed' : 'observer'}>
        {renderHeader(false)}
        {connecting && (
          <div className="ma-logwatch__connecting" role="status">
            <StatusGlyph status="loading" />
            <span>正在接入日志流…</span>
          </div>
        )}
        {note !== '' && (
          <div className="ma-logwatch__note" role="alert">
            <AlertTriangle size={14} aria-hidden="true" />
            <span>{note}</span>
          </div>
        )}
        {!connecting && (
          <section className="ma-logwatch__start" aria-label="观察日志文件">
            <div className="ma-logwatch__open-file">
              <h3 className="ma-logwatch__section-title"><FileText size={20} aria-hidden="true" /> 打开日志文件 <InfoTip text="文件尚未创建时会自动等待。跟随日志只读取内容，不影响写入进程。" /></h3>
              <div className="ma-logwatch__open">
                <Input
                  icon={<FolderOpen size={14} />}
                  value={openPath}
                  disabled={opening}
                  aria-label="要跟随的日志文件路径"
                  placeholder="输入日志文件路径…"
                  onChange={(event) => {
                    setOpenPath(event.target.value);
                    if (note !== '') {
                      setNote('');
                    }
                  }}
                  onKeyDown={(event) => {
                    if (event.key === 'Enter') {
                      event.preventDefault();
                      event.stopPropagation();
                      void openObservedFile();
                    }
                  }}
                />
                <select
                  className="ma-logwatch__format"
                  aria-label="日志格式"
                  value={openFormat}
                  disabled={opening}
                  onChange={(event) => setOpenFormat(event.target.value)}
                >
                  {FORMAT_OPTIONS.map((option) => (
                    <option key={option.value} value={option.value}>
                      {option.label}
                    </option>
                  ))}
                </select>
                <Button
                  variant="primary"
                  size="sm"
                  loading={opening}
                  disabled={opening || openPath.trim() === ''}
                  onClick={() => void openObservedFile()}
                >
                  打开并跟随
                </Button>
              </div>
            </div>
          </section>
        )}
      </div>
    );
  }

  return (
    <div
      ref={paneRef}
      className="ma-logwatch"
      data-kind={managed ? 'managed' : 'observer'}
      data-stream-id={meta.streamId}
      data-run-id={activeRunId || undefined}
    >
      {renderHeader(true)}
      {confirmStop && managed && canStopProcess && (
        <div className="ma-logwatch__confirm" role="alertdialog" aria-label="确认停止托管进程">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>停止{executorLabel !== '' ? ` ${executorLabel}` : '此'}托管进程？已写入的改动会保留。</span>
          <button type="button" onClick={() => setConfirmStop(false)} disabled={stopping}>返回</button>
          <button type="button" className="ma-logwatch__stop" onClick={() => void confirmCancelRun()} disabled={stopping}>
            <Square size={11} aria-hidden="true" />
            <span>{stopping ? '正在停止…' : '确认停止'}</span>
          </button>
        </div>
      )}

      {!managed && !followingStopped && meta.status === LOGWATCH_STATUS_WAITING && (
        <div className="ma-logwatch__waiting">
          <Clock size={14} aria-hidden="true" />
          <span>等待日志文件创建：{meta.path}</span>
        </div>
      )}

      <div className="ma-logwatch__controls">
        <label className="ma-logwatch__search">
          <Search size={14} aria-hidden="true" />
          <input
            aria-label="搜索日志"
            placeholder="搜索摘要、类别或原文…"
            value={filterQuery}
            onChange={(event) => setFilterQuery(event.target.value)}
          />
          {filterQuery !== '' && (
            <button
              type="button"
              className="ma-logwatch__search-clear"
              aria-label="清除搜索"
              title="清除搜索"
              onClick={() => setFilterQuery('')}
            >
              <X size={13} aria-hidden="true" />
            </button>
          )}
        </label>
        <button
          type="button"
          className="ma-logwatch__toggle ma-logwatch__toggle--err"
          aria-pressed={errorOnly}
          onClick={() => setErrorOnly((prev) => !prev)}
        >
          <span>仅看错误</span>
          <b className="ma-logwatch__badge">{errorCount}</b>
        </button>
        <button
          type="button"
          className={['ma-logwatch__toggle', autoScroll ? 'ma-logwatch__toggle--accent' : 'ma-logwatch__toggle--resume'].filter(Boolean).join(' ')}
          aria-pressed={autoScroll}
          aria-label={autoScroll ? '自动滚动' : '回到最新'}
          title={autoScroll ? '新日志到达时自动贴底（点击暂停）' : '已暂停跟随（点击回到最新）'}
          onClick={() => (autoScroll ? pauseFollow() : resumeFollow())}
        >
          <FollowResumeIcon size={13} aria-hidden="true" />
          <span>{autoScroll ? '自动滚动' : '回到最新'}</span>
          {!autoScroll && unseen > 0 && <b className="ma-logwatch__badge">{unseen}</b>}
          <i className={['ma-logwatch__dot', autoScroll ? 'ma-logwatch__dot--on' : ''].filter(Boolean).join(' ')} aria-hidden="true" />
        </button>
      </div>

      {note !== '' && (
        <div className="ma-logwatch__note" role="alert">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{note}</span>
        </div>
      )}

      <div
        className="ma-logwatch__body"
        ref={bodyRef}
        role="log"
        aria-label="日志正文"
        aria-live="off"
        onScroll={(event) => {
          const el = event.currentTarget;
          if (!el.clientHeight) return;
          const up = el.scrollTop < lastTop.current;
          const down = el.scrollTop > lastTop.current;
          lastTop.current = el.scrollTop;
          // 允许一行以内的滚动误差，布局变化未向上移动时不取消跟随。
          const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
          if (up && !atBottom && autoScrollRef.current) pauseFollow();
          if (down && atBottom && !autoScrollRef.current) resumeFollow();
          if (up && el.scrollTop < 24 && !atBottom) {
            if (start > 0) setHiddenCount(Math.max(0, start - TAIL_LIMIT));
            else void loadEarlier(false);
          }
        }}
      >
        <div ref={contentRef}>
          {visibleLines.length === 0 ? (
            <div className="ma-logwatch__empty">
              <span className="ma-logwatch__empty-icon" aria-hidden="true">
                <FileText size={22} aria-hidden="true" />
              </span>
              <div className="ma-logwatch__empty-title">
                {unclearedLines.length ? '没有匹配的日志' : followingStopped ? '已停止跟随该日志' : '暂无日志内容'}
              </div>
              {unclearedLines.length ? (
                <Button size="sm" onClick={() => {
                  setFilterQuery('');
                  setErrorOnly(false);
                }}>清除筛选</Button>
              ) : (
                <div className="ma-logwatch__empty-desc">
                  {managed ? '运行输出到达后会按事件显示在这里' : followingStopped ? '已释放本次观察，任务进程不受影响' : '文件写入的新行会跟随显示在这里'}
                </div>
              )}
            </div>
          ) : (
            visibleLines.slice(start).map((line) => (
              <LogEvent
                key={line.seq}
                line={line}
                expanded={expandedSeq === line.seq}
                onToggle={toggleExpanded}
              />
            ))
          )}
        </div>
      </div>

      <footer className="ma-logwatch__footer">
        <span className="ma-logwatch__footer-status">
          {managed && run
            ? `${executorLabel || '外部执行器'} · ${RUN_STATUS_LABELS[run.status]}`
            : streamStatusText(meta.status)}
        </span>
        <span className="ma-logwatch__footer-counts">
          {filterQuery.trim() !== '' || errorOnly ? `${visibleLines.length} / ` : ''}{historyCursor && !clearedSeq ? '已加载 ' : ''}{unclearedLines.length} 条
        </span>
        {managed && run?.status === DISPATCH_STATUS_RUNNING && (
          <RunClock runId={run.runId} startedAt={run.startedAt} latest={lines.at(-1)} />
        )}
        {managed && run && !runActive && run.errorMessage !== '' && (
          <span className="ma-logwatch__footer-error" title={run.errorMessage}>{run.errorMessage}</span>
        )}
        {unclearedLines.length > 0 && (
          <button
            type="button"
            className="ma-logwatch__clear"
            title="仅清除当前窗口已显示的行，不关闭日志跟随"
            onClick={() => {
              const last = lines[lines.length - 1];
              setClearedSeq(last ? last.seq : 0);
              setLines([]);
              setHiddenCount(0);
              setExpandedSeq(null);
              setUnseen(0);
            }}
          >
            <Trash2 size={12} aria-hidden="true" />
            <span>清屏</span>
          </button>
        )}
      </footer>
    </div>
  );
}
