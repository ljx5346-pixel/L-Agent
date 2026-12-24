/**
 * 按通信实时请求流水页签：初始化加载最近通信流水并订阅 ledger.comm 实时事件前置插入（上限 500 条），
 * 支持按来源/渠道/关键词筛选，以及调用后端导出 UTF-8 BOM CSV 并触发浏览器下载。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { commExport, commList } from '../../api/client';
import { errorText } from '../../api/parse';
import {
  PROVIDER_IDS,
  type CommEntryInfo,
  type ProviderCard,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Input,
  RefreshCw,
  Search,
  Table,
  Tag,
  type TableColumn,
  type TagVariant,
} from '../../components';

export interface CommStreamTabProps {
  providerName: (provider: string) => string;
  providers: readonly ProviderCard[];
  registerCommListener: (handler: ((entry: CommEntryInfo) => void) | null) => void;
  reloadToken?: number;
  onNotify?: (title: string, body: string) => void;
}

const MAX_COMM_ITEMS = 500;

const SOURCE_OPTIONS: readonly { value: string; label: string }[] = [
  { value: '', label: '全部来源' },
  { value: 'direct', label: '进程直连 (direct)' },
  { value: 'gateway', label: '本地网关 (gateway)' },
  { value: 'official', label: '官方 API (official)' },
];

const STATUS_OPTIONS: readonly { value: string; label: string }[] = [
  { value: '', label: '全部状态' },
  { value: 'ok', label: '成功' },
  { value: 'failed', label: '失败' },
];

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

function formatTimeShort(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  return `${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

function formatDateTimeFull(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

function formatDurationMs(ms: number): string {
  if (ms <= 0) {
    return '0 ms';
  }
  if (ms < 1000) {
    return `${Math.round(ms)} ms`;
  }
  return `${(ms / 1000).toFixed(2)} s`;
}

function formatCount(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  return value.toLocaleString('zh-CN');
}

function maskAccountId(id: string): string {
  return id.length <= 8 ? id : `…${id.slice(-8)}`;
}

function sourceMeta(source: string): { label: string; tone: TagVariant } {
  switch (source) {
    case 'direct':
      return { label: '进程直连', tone: 'accent' };
    case 'gateway':
      return { label: '本地网关', tone: 'ok' };
    case 'official':
      return { label: '官方 API', tone: 'warn' };
    default:
      return { label: source === '' ? '未知' : source, tone: 'neutral' };
  }
}

function matchesCommFilters(
  entry: CommEntryInfo,
  filter: { source: string; provider: string; status: string; query: string },
): boolean {
  if (filter.source !== '' && entry.source !== filter.source) {
    return false;
  }
  if (filter.provider !== '' && entry.provider !== filter.provider) {
    return false;
  }
  if (filter.status !== '' && commStatusOf(entry) !== filter.status) {
    return false;
  }
  const q = filter.query.trim().toLowerCase();
  if (q === '') {
    return true;
  }
  const haystack = [
    entry.provider,
    entry.model,
    entry.account_id,
    entry.account_nickname,
    entry.task_id,
    entry.task_title,
    entry.error_msg,
    entry.source,
  ]
    .join('\n')
    .toLowerCase();
  return haystack.includes(q);
}

/** 与状态列判定口径一致：status 为 ok 且无错误信息才算成功，其余都归入失败。 */
function commStatusOf(entry: CommEntryInfo): 'ok' | 'failed' {
  return entry.status === 'ok' && entry.error_msg === '' ? 'ok' : 'failed';
}

/** 输入缓存命中率：cache_read / (input + cache_read)；分母为 0 时返回 null（界面显示「—」）。 */
function cacheHitRate(entry: CommEntryInfo): number | null {
  const cached = entry.cache_read_tokens;
  const input = entry.input_tokens + cached;
  if (!Number.isFinite(cached) || !Number.isFinite(input) || input <= 0) {
    return null;
  }
  return Math.max(0, Math.min(100, (cached / input) * 100));
}

export function CommStreamTab({
  providerName,
  providers,
  registerCommListener,
  reloadToken = 0,
  onNotify,
}: CommStreamTabProps) {
  const [source, setSource] = useState('');
  const [provider, setProvider] = useState('');
  const [status, setStatus] = useState('');
  const [keyword, setKeyword] = useState('');
  const [debouncedQuery, setDebouncedQuery] = useState('');

  const [items, setItems] = useState<CommEntryInfo[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [exporting, setExporting] = useState(false);
  const [error, setError] = useState('');

  const mountedRef = useRef(true);
  const seqRef = useRef(0);
  const filterRef = useRef({ source: '', provider: '', status: '', query: '' });
  filterRef.current = { source, provider, status, query: debouncedQuery };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    const timer = window.setTimeout(() => {
      setDebouncedQuery(keyword.trim());
    }, 250);
    return () => {
      window.clearTimeout(timer);
    };
  }, [keyword]);

  const load = useCallback(async () => {
    const seq = seqRef.current + 1;
    seqRef.current = seq;
    setLoading(true);
    try {
      const res = await commList({
        source,
        provider,
        query: debouncedQuery,
        limit: MAX_COMM_ITEMS,
      });
      if (!mountedRef.current || seq !== seqRef.current) {
        return;
      }
      setItems(Array.isArray(res.items) ? res.items.slice(0, MAX_COMM_ITEMS) : []);
      setLoaded(true);
      setError('');
    } catch (err) {
      if (!mountedRef.current || seq !== seqRef.current) {
        return;
      }
      setLoaded(true);
      setError(errorText(err));
    } finally {
      if (mountedRef.current && seq === seqRef.current) {
        setLoading(false);
      }
    }
  }, [debouncedQuery, provider, source]);

  useEffect(() => {
    void load();
  }, [load, reloadToken]);

  useEffect(() => {
    registerCommListener((entry) => {
      if (!mountedRef.current) {
        return;
      }
      if (!matchesCommFilters(entry, filterRef.current)) {
        return;
      }
      setItems((prev) => {
        if (prev.some((existing) => existing.id === entry.id)) {
          return prev;
        }
        return [entry, ...prev].slice(0, MAX_COMM_ITEMS);
      });
    });
    return () => {
      registerCommListener(null);
    };
  }, [registerCommListener]);

  const handleExport = useCallback(async () => {
    setExporting(true);
    try {
      const res = await commExport({
        source,
        provider,
        query: debouncedQuery,
        limit: MAX_COMM_ITEMS,
      });
      if (!mountedRef.current) {
        return;
      }
      const blob = new Blob([res.csv], { type: 'text/csv;charset=utf-8;' });
      const url = URL.createObjectURL(blob);
      const anchor = document.createElement('a');
      anchor.href = url;
      anchor.download = res.filename !== '' ? res.filename : 'ledger-comm.csv';
      anchor.style.display = 'none';
      document.body.appendChild(anchor);
      anchor.click();
      document.body.removeChild(anchor);
      URL.revokeObjectURL(url);
    } catch (err) {
      const msg = errorText(err);
      onNotify?.('导出通信流水失败', msg);
      if (mountedRef.current) {
        setError(msg);
      }
    } finally {
      if (mountedRef.current) {
        setExporting(false);
      }
    }
  }, [debouncedQuery, onNotify, provider, source]);

  const providerOptions = useMemo(() => {
    const known = new Set<string>(PROVIDER_IDS);
    for (const card of providers) {
      if (card.provider !== '') {
        known.add(card.provider);
      }
    }
    for (const item of items) {
      if (item.provider !== '') {
        known.add(item.provider);
      }
    }
    return [
      { value: '', label: '全部渠道' },
      ...[...known].map((id) => ({ value: id, label: providerName(id) })),
    ];
  }, [items, providerName, providers]);

  // 后端 comm.list 契约没有 status 参数，状态筛选在前端对已加载流水生效（实时事件也按同一判据过滤）。
  const visibleItems = useMemo(
    () => (status === '' ? items : items.filter((entry) => commStatusOf(entry) === status)),
    [items, status],
  );

  const columns = useMemo<readonly TableColumn<CommEntryInfo>[]>(
    () => [
      {
        key: 'ts',
        title: '时间',
        width: '132px',
        render: (entry) => (
          <span className="ma-providers__comm-time" title={formatDateTimeFull(entry.ts)}>
            {formatTimeShort(entry.ts)}
          </span>
        ),
      },
      {
        key: 'source',
        title: '来源',
        width: '96px',
        render: (entry) => {
          const meta = sourceMeta(entry.source);
          return <Tag variant={meta.tone}>{meta.label}</Tag>;
        },
      },
      {
        key: 'providerAccount',
        title: '渠道与账号',
        render: (entry) => {
          const acct =
            entry.account_nickname !== ''
              ? entry.account_nickname
              : entry.account_id !== ''
                ? maskAccountId(entry.account_id)
                : '—';
          return (
            <div className="ma-providers__comm-provider">
              <div className="ma-providers__comm-provider-main">
                <strong>{entry.provider !== '' ? providerName(entry.provider) : '—'}</strong>
                <span className="ma-providers__comm-account" title={entry.account_id || acct}>
                  {acct}
                </span>
              </div>
              {(entry.task_title !== '' || entry.task_id !== '') && (
                <span className="ma-providers__row-sub" title={entry.task_id}>
                  任务：{entry.task_title !== '' ? entry.task_title : entry.task_id}
                </span>
              )}
            </div>
          );
        },
      },
      {
        key: 'model',
        title: '模型',
        render: (entry) => <code className="ma-providers__task-model">{entry.model || '—'}</code>,
      },
      {
        key: 'status',
        title: '状态',
        render: (entry) => {
          const ok = entry.status === 'ok' && entry.error_msg === '';
          if (ok) {
            return <Tag variant="ok">成功</Tag>;
          }
          return (
            <div className="ma-providers__comm-status">
              <Tag variant="err">错误</Tag>
              {entry.error_msg !== '' && (
                <span className="ma-providers__comm-err" title={entry.error_msg}>
                  {entry.error_msg}
                </span>
              )}
            </div>
          );
        },
      },
      {
        key: 'ttft',
        title: 'TTFT',
        align: 'right',
        width: '84px',
        render: (entry) => (
          <span className="ma-providers__comm-num">
            {entry.ttft_ms > 0 ? `${formatCount(entry.ttft_ms)} ms` : '—'}
          </span>
        ),
      },
      {
        key: 'duration',
        title: '总耗时',
        align: 'right',
        width: '88px',
        render: (entry) => <span className="ma-providers__comm-num">{formatDurationMs(entry.duration_ms)}</span>,
      },
      {
        key: 'tps',
        title: 'tok/s',
        align: 'right',
        width: '90px',
        render: (entry) => (
          <span className="ma-providers__comm-num">
            {entry.tok_per_sec > 0 ? entry.tok_per_sec.toFixed(1) : '—'}
          </span>
        ),
      },
      {
        key: 'tokens',
        title: 'Token 分项（入 / 出 / 缓 / 推）',
        align: 'right',
        render: (entry) => {
          const cacheTotal = entry.cache_read_tokens + entry.cache_write_tokens;
          const detailTitle = `输入 ${formatCount(entry.input_tokens)} · 输出 ${formatCount(entry.output_tokens)} · 缓存读 ${formatCount(entry.cache_read_tokens)} · 缓存写 ${formatCount(entry.cache_write_tokens)} · 推理 ${formatCount(entry.reasoning_tokens)}`;
          return (
            <span className="ma-providers__comm-tokens" title={detailTitle}>
              {formatCount(entry.input_tokens)} / {formatCount(entry.output_tokens)} / {formatCount(cacheTotal)} /{' '}
              {formatCount(entry.reasoning_tokens)}
            </span>
          );
        },
      },
      {
        key: 'cacheHit',
        title: '缓存命中率',
        align: 'right',
        width: '96px',
        render: (entry) => {
          const rate = cacheHitRate(entry);
          if (rate === null) {
            return <span className="ma-providers__comm-num">—</span>;
          }
          return (
            <span
              className="ma-providers__comm-num"
              title={`缓存读 ${formatCount(entry.cache_read_tokens)} / 输入 ${formatCount(entry.input_tokens + entry.cache_read_tokens)}`}
            >
              {rate.toFixed(1)}%
            </span>
          );
        },
      },
    ],
    [providerName],
  );

  return (
    <div className="ma-providers__comm">
      <div className="ma-providers__filters">
        <select
          className="ma-providers__select"
          aria-label="按来源筛选"
          value={source}
          onChange={(e) => setSource(e.target.value)}
        >
          {SOURCE_OPTIONS.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          ))}
        </select>

        <select
          className="ma-providers__select"
          aria-label="按渠道筛选"
          value={provider}
          onChange={(e) => setProvider(e.target.value)}
        >
          {providerOptions.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          ))}
        </select>

        <select
          className="ma-providers__select"
          aria-label="按状态筛选"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
        >
          {STATUS_OPTIONS.map((opt) => (
            <option key={opt.value} value={opt.value}>
              {opt.label}
            </option>
          ))}
        </select>

        <div className="ma-providers__search-box">
          <Input
            icon={<Search size={14} />}
            aria-label="搜索实时流水"
            placeholder="搜索模型、账号、任务或错误"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
          />
        </div>

        <span className="ma-providers__spacer" />

        <span className="ma-providers__logs-count">
          共 {visibleItems.length} 条（上限 {MAX_COMM_ITEMS}）
        </span>

        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          loading={loading}
          onClick={() => void load()}
        >
          刷新
        </Button>

        <Button
          size="sm"
          variant="primary"
          loading={exporting}
          onClick={() => void handleExport()}
        >
          导出 CSV
        </Button>
      </div>

      {error !== '' && (
        <div className="ma-providers__notice ma-providers__notice--err">
          <AlertTriangle size={14} />
          <span>读取实时流水失败：{error}</span>
        </div>
      )}

      <Table
        columns={columns}
        rows={visibleItems}
        rowKey={(entry) => String(entry.id)}
        emptyText={loading && !loaded ? '正在读取实时通信流水…' : '暂无符合条件的实时通信流水'}
      />
    </div>
  );
}
