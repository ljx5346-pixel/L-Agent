import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { tasksDetail, tasksList, tasksMark } from '../../api/client';
import { errorText } from '../../api/parse';
import type { TaskBreakdownRow, TaskProviderTotalRow, TaskRunInfo } from '../../api/types';
import { AlertTriangle } from '../../components';
import './TaskCenterTab.css';

export interface TaskCenterTabProps {
  providerName: (provider: string) => string;
  reloadToken?: number;
  onNotify?: (title: string, body: string) => void;
}

type TaskRangeKey = 'today' | 'yesterday' | 'before' | '7d' | '30d' | 'all' | 'custom';

interface DetailState {
  loading: boolean;
  error: string;
  rows: TaskBreakdownRow[];
}

const RANGE_OPTIONS: readonly { key: TaskRangeKey; label: string }[] = [
  { key: 'today', label: '今日' },
  { key: 'yesterday', label: '昨日' },
  { key: 'before', label: '前日' },
  { key: '7d', label: '近 7 天' },
  { key: '30d', label: '近 30 天' },
  { key: 'custom', label: '指定日期' },
  { key: 'all', label: '全部' },
];

const MARK_STATUS_OPTIONS: readonly { value: string; label: string }[] = [
  { value: 'done', label: '已完成' },
  { value: 'partial', label: '部分完成' },
  { value: 'blocked', label: '阻塞' },
  { value: 'failed', label: '失败' },
  { value: 'timeout', label: '超时' },
  { value: 'cancelled', label: '已取消' },
];

// 账本按东八区日历日统计，不能直接使用桌面系统时区。
function ledgerDay(offset = 0) {
  return new Date(Date.now() + (8 + offset * 24) * 3600000).toISOString().slice(0, 10);
}

function formatWorkDuration(ms: number) {
  const minutes = Math.floor(ms / 60000);
  return minutes >= 60 ? Math.floor(minutes / 60) + 'h' + String(minutes % 60).padStart(2, '0') + 'm'
    : minutes ? minutes + 'm' + String(Math.floor(ms / 1000) % 60).padStart(2, '0') + 's' : Math.floor(ms / 1000) + 's';
}

function compact(value: number) {
  if (value < 100000) return formatCount(value);
  const unit = value >= 1000000 ? 1000000 : 1000;
  return Number((value / unit).toFixed(2)) + (unit === 1000 ? 'K' : 'M');
}

function tokens(input: number, output: number, cached: number) {
  return <span title={`输入 ${formatCount(input)} · 缓存命中 ${formatCount(cached)} · 输出 ${formatCount(output)}`}>
    📥 {compact(input)} <span className="token-muted">(⚡{input ? Math.round(cached / input * 100) : 0}%)</span> · 📤 {compact(output)}
  </span>;
}

function formatCount(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  return value.toLocaleString('zh-CN');
}

function formatCredits(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return '0';
  }
  if (value < 0.01) {
    return value.toFixed(4);
  }
  if (value < 10) {
    return value.toFixed(2);
  }
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 });
}

export function TaskCenterTab({ providerName, reloadToken = 0, onNotify }: TaskCenterTabProps) {
  const [range, setRange] = useState<TaskRangeKey>('today');
  const [dateFrom, setDateFrom] = useState(() => ledgerDay());

  const [tasks, setTasks] = useState<TaskRunInfo[]>([]);
  const [providerTotals, setProviderTotals] = useState<TaskProviderTotalRow[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const [expandedIds, setExpandedIds] = useState<Record<string, boolean>>({});
  const [details, setDetails] = useState<Record<string, DetailState>>({});
  const [markingId, setMarkingId] = useState('');

  const mountedRef = useRef(true);
  const seqRef = useRef(0);
  const expandedRef = useRef<Record<string, boolean>>(expandedIds);
  expandedRef.current = expandedIds;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadDetail = useCallback(async (taskId: string, silent = false) => {
    if (!silent) {
      setDetails((prev) => ({
        ...prev,
        [taskId]: { loading: true, error: '', rows: prev[taskId]?.rows ?? [] },
      }));
    }
    try {
      const res = await tasksDetail({ task_id: taskId });
      if (!mountedRef.current) {
        return;
      }
      setDetails((prev) => ({
        ...prev,
        [taskId]: {
          loading: false,
          error: '',
          rows: Array.isArray(res.breakdown) ? res.breakdown : [],
        },
      }));
    } catch (err) {
      if (!mountedRef.current) {
        return;
      }
      setDetails((prev) => ({
        ...prev,
        [taskId]: {
          loading: false,
          error: errorText(err),
          rows: prev[taskId]?.rows ?? [],
        },
      }));
    }
  }, []);

  const loadList = useCallback(
    async (silent = false) => {
      const seq = seqRef.current + 1;
      seqRef.current = seq;
      if (!silent) {
        setLoading(true);
      }
      try {
        const res = await tasksList({
          range: range === '30d' || range === 'before' ? 'custom' : range,
          date_from: range === 'before' ? ledgerDay(-2) : range === '30d' ? ledgerDay(-29) : range === 'custom' ? dateFrom : '',
          date_to: range === 'before' ? ledgerDay(-2) : range === '30d' ? ledgerDay() : range === 'custom' ? dateFrom : '',
          query: '',
        });
        if (!mountedRef.current || seq !== seqRef.current) {
          return;
        }
        const nextTasks = Array.isArray(res.tasks) ? res.tasks : [];
        setTasks(nextTasks);
        setProviderTotals(Array.isArray(res.provider_totals) ? res.provider_totals : []);
        setLoaded(true);
        setError('');

        // 若有已展开的任务卡片，在静默/手动刷新时同步更新其分项明细。
        for (const task of nextTasks) {
          if (expandedRef.current[task.task_id]) {
            void loadDetail(task.task_id, true);
          }
        }
      } catch (err) {
        if (!mountedRef.current || seq !== seqRef.current) {
          return;
        }
        setLoaded(true);
        setError(errorText(err));
      } finally {
        if (mountedRef.current && seq === seqRef.current && !silent) {
          setLoading(false);
        }
      }
    },
    [dateFrom, loadDetail, range],
  );

  useEffect(() => {
    void loadList(false);
  }, [loadList, reloadToken]);

  const hasRunning = useMemo(
    () => tasks.some((task) => task.status === 'running'),
    [tasks],
  );

  // 列表中存在 running 任务时每 5 秒自动静默刷新。
  useEffect(() => {
    if (!hasRunning) {
      return;
    }
    const timer = window.setInterval(() => {
      void loadList(true);
    }, 5000);
    return () => {
      window.clearInterval(timer);
    };
  }, [hasRunning, loadList]);

  const toggleExpand = useCallback(
    (taskId: string) => {
      const next = !expandedRef.current[taskId];
      if (next) void loadDetail(taskId, Boolean(details[taskId]?.rows.length));
      setExpandedIds(prev => ({ ...prev, [taskId]: next }));
    },
    [details, loadDetail],
  );

  const handleMarkStatus = useCallback(
    async (taskId: string, nextStatus: string) => {
      if (nextStatus === '') {
        return;
      }
      setMarkingId(taskId);
      try {
        await tasksMark({ task_id: taskId, status: nextStatus });
        await loadList(true);
      } catch (err) {
        const msg = errorText(err);
        onNotify?.('更新任务状态失败', msg);
        if (mountedRef.current) {
          setError(msg);
        }
      } finally {
        if (mountedRef.current) {
          setMarkingId('');
        }
      }
    },
    [loadList, onNotify],
  );

  const totals = tasks.reduce((sum, task) => ({
    input: sum.input + task.input_tokens,
    output: sum.output + task.output_tokens,
    cached: sum.cached + task.cache_read_tokens,
    requests: sum.requests + task.requests,
  }), { input: 0, output: 0, cached: 0, requests: 0 });

  return (
    <div className="token-tasks">
      <div className="token-filters">
        {RANGE_OPTIONS.map(option => (
          <button key={option.key} type="button" aria-pressed={range === option.key}
            onClick={() => setRange(option.key)}>{option.label}</button>
        ))}
        {range === 'custom' && <input type="date" aria-label="指定日期" value={dateFrom}
          onChange={event => setDateFrom(event.target.value || ledgerDay())} />}
        <span className="token-summary">{tasks.length} 个任务 · {tokens(totals.input, totals.output, totals.cached)} · {formatCount(totals.requests)} 次请求</span>
      </div>
      {providerTotals.length > 0 && <div className="token-credits">
        <strong>各渠道消耗积分</strong>
        {providerTotals.map(item => <span key={item.provider}>{item.provider} 约 {formatCredits(item.estimated_credits)} 积分</span>)}
      </div>}
      {error && <div role="alert">{error}</div>}
      {!tasks.length && !error && <div className="token-empty">{loading || !loaded ? '正在读取…' : '暂无任务记录'}</div>}
      {tasks.map(task => {
        const expanded = Boolean(expandedIds[task.task_id]);
        const detail = details[task.task_id];
        const breakdownRows = detail?.rows ?? [];
        const slice = [task.list_id, task.slice_id].filter(Boolean).join('/');
        const title = task.title && task.title !== task.task_id ? task.title : task.description || '未命名会话';
        const routes = task.routes?.split(',').map(route => route.split('·').map(part => part.trim()).filter(Boolean).join(' · ')).join('、');
        const status = task.status === 'done' ? '完成' : task.status === 'running' ? '进行中'
          : MARK_STATUS_OPTIONS.find(option => option.value === task.status)?.label;
        const credits = task.reconciled ? task.used_credits : task.estimated_credits;
        return (
          <article className="token-card" key={task.task_id}>
            <button className="token-row" type="button" aria-expanded={expanded} onClick={() => toggleExpand(task.task_id)}>
              <span className="token-arrow">{expanded ? '▾' : '▸'}</span>
              <span className="token-label">
                <span className="token-title" title={title}>
                  <strong>{slice || title}</strong>
                  {slice && <span>{title}</span>}
                </span>
                <span className="token-muted" title={task.routes}>{routes || '—'}</span>
              </span>
              <span className="token-data">
                <span>{slice && status && <small data-status={task.status}>{status}</small>}
                  {slice && task.tier && <small>{task.tier}</small>}
                  {tokens(task.input_tokens, task.output_tokens, task.cache_read_tokens)}
                </span>
                <span className="token-muted" title={task.reconciled ? '实际对账' : '估算积分'}>
                  {formatCount(task.requests)} 次　{slice && task.work_ms > 0 ? '⏱ ' + formatWorkDuration(task.work_ms) + '　' : ''}💰 约 {formatCredits(credits)} 积分
                </span>
              </span>
            </button>
            {expanded && <div className="token-detail">
              <label>标记状态 <select disabled={markingId === task.task_id} value={task.manual_status || ''}
                onChange={event => void handleMarkStatus(task.task_id, event.target.value)}>
                <option value="" disabled>选择状态</option>
                {MARK_STATUS_OPTIONS.map(item => <option key={item.value} value={item.value}>{item.label}</option>)}
              </select></label>
              {detail?.error && <div role="alert"><AlertTriangle size={14} />{detail.error}</div>}
              {!detail?.error && !breakdownRows.length && (
                <div className="token-muted">{detail?.loading ? '正在读取…' : '暂无明细'}</div>
              )}
              {breakdownRows.map((row, idx) => (
                <section className="token-breakdown" key={`${row.provider}:${row.account_id}:${row.model}:${idx}`}>
                  <div className="token-route">
                    <strong>{row.provider ? providerName(row.provider) : '—'}</strong>
                    <span>{row.account_nickname || row.account_id || '—'}</span>
                    {row.account_nickname && row.account_id && (
                      <code className="token-muted" title={row.account_id}>
                        {row.account_id.length <= 8 ? row.account_id : `…${row.account_id.slice(-8)}`}
                      </code>
                    )}
                    <code>{row.model || '—'}</code>
                  </div>
                  <dl className="token-metrics">
                    <div><dt>请求 / 错误</dt><dd>{formatCount(row.requests)} / {formatCount(row.errors)}</dd></div>
                    <div><dt>输入</dt><dd>{formatCount(row.input_tokens)}</dd></div>
                    <div><dt>输出</dt><dd>{formatCount(row.output_tokens)}</dd></div>
                    <div><dt>缓存读 / 写</dt><dd>{formatCount(row.cache_read_tokens)} / {formatCount(row.cache_write_tokens)}</dd></div>
                    <div><dt>推理</dt><dd>{formatCount(row.reasoning_tokens)}</dd></div>
                    <div><dt>耗时</dt><dd>{formatWorkDuration(row.duration_ms)}</dd></div>
                    <div><dt>估算积分</dt><dd>{formatCredits(row.estimated_credits)}</dd></div>
                  </dl>
                </section>
              ))}
            </div>}
          </article>
        );
      })}
    </div>
  );
}
