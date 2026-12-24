/**
 * 90 天按日热力图页签（对照 JetHub token-ledger-panel）：
 * - 渲染 GitHub 风格 90 天每日热力图，按日总 Token 分档着色，悬停显示日期、请求数、总 Token 与性能分布；
 * - 点击任意一天调用 providers.ledger.daily_detail 展开「来源 → 供应商 → 账号 → 模型」层级聚合树，
 *   各节点展示请求数、Token、首字延迟均值与 P50/P90 吞吐分布；
 * - 提供「删除此日」（二次确认后调用 providers.ledger.delete_day）与「导出每日汇总 CSV」
 *   （调用 providers.ledger.export_daily_csv 触发浏览器下载）。
 * RPC 契约对齐 internal/api/api.go 与 internal/daemon/providers.go。
 */
import { totalTokens } from './ledgerUsage';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { deleteDailyLedger, exportDailyCsv, getDailyDetail, getDailyHeatmap } from '../../api/client';
import { errorText, parseDailyDelete, parseDailyDetail, parseDailyExport, parseDailyHeatmap } from '../../api/parse';
import type {
  LedgerDailyDetailResult,
  LedgerDailyHeatmapDay,
  LedgerDailyHeatmapResult,
  LedgerDailyTreeNode,
  LedgerPerfStats,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  ChevronDown,
  ChevronRight,
  Download,
  RefreshCw,
  Table,
  Tag,
  Trash2,
  type TableColumn,
} from '../../components';

export interface DailyHeatmapTabProps {
  providerName: (provider: string) => string;
  reloadToken?: number;
  onNotify?: (title: string, body: string) => void;
}

/** 热力图保留窗口（天），与后端 store.LedgerRetentionDays 一致。 */
const HEATMAP_DAYS = 90;

/** UTC+8 日键，与服务端 store.DayString / LedgerZone 的切日口径一致。 */
function utc8TodayKey(nowMs: number): string {
  const shifted = new Date(nowMs + 8 * 60 * 60 * 1000);
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${shifted.getUTCFullYear()}-${pad(shifted.getUTCMonth() + 1)}-${pad(shifted.getUTCDate())}`;
}

function parseDayKey(day: string): number | null {
  const match = /^(\d{4})-(\d{2})-(\d{2})$/.exec(day);
  if (match === null) {
    return null;
  }
  const year = Number(match[1]);
  const month = Number(match[2]);
  const date = Number(match[3]);
  const ts = Date.UTC(year, month - 1, date);
  return Number.isNaN(ts) ? null : ts;
}

function formatDayKey(ts: number): string {
  const d = new Date(ts);
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${d.getUTCFullYear()}-${pad(d.getUTCMonth() + 1)}-${pad(d.getUTCDate())}`;
}

function formatCount(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  return value.toLocaleString('zh-CN');
}

function formatTokens(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  const abs = Math.abs(value);
  if (abs >= 1_000_000) {
    return `${(value / 1_000_000).toFixed(1)}M`;
  }
  if (abs >= 1_000) {
    return `${(value / 1_000).toFixed(1)}K`;
  }
  return String(Math.round(value));
}

function formatMs(value: number | null): string {
  if (value === null || !Number.isFinite(value)) {
    return '—';
  }
  if (value >= 1000) {
    return `${(value / 1000).toFixed(2)} s`;
  }
  return `${Math.round(value)} ms`;
}

function formatTps(value: number | null): string {
  if (value === null || !Number.isFinite(value)) {
    return '—';
  }
  return `${value.toFixed(1)} tok/s`;
}

function sourceLabel(source: string): string {
  switch (source) {
    case 'direct':
      return '进程直连';
    case 'gateway':
      return '本地网关';
    case 'official':
      return '官方 API';
    default:
      return source === '' ? '未知来源' : source;
  }
}

interface HeatCell {
  day: string;
  isToday: boolean;
  requests: number;
  tokens: number;
  level: number;
  row: LedgerDailyHeatmapDay | undefined;
}

/** 补齐缺失日期并按当前窗口最大日用量分 0–4 档，与服务端补零口径一致。 */
function buildHeatCells(
  days: readonly LedgerDailyHeatmapDay[],
  from: string,
  to: string,
  today: string,
): HeatCell[] {
  const byDay = new Map(days.map((row) => [row.day, row]));
  let start = parseDayKey(from);
  const end = parseDayKey(to);
  if (start === null || end === null || end < start) {
    // 后端未给出有效区间时，按今天往前推 90 天兜底。
    const todayTs = parseDayKey(today);
    if (todayTs === null) {
      return [];
    }
    start = todayTs - (HEATMAP_DAYS - 1) * 86_400_000;
    const cells: HeatCell[] = [];
    for (let i = 0; i < HEATMAP_DAYS; i += 1) {
      const day = formatDayKey(start + i * 86_400_000);
      const row = byDay.get(day);
      cells.push({
        day,
        isToday: day === today,
        requests: row?.requests ?? 0,
        tokens: row ? totalTokens(row.usage) : 0,
        level: 0,
        row,
      });
    }
    return applyLevels(cells);
  }
  const cells: HeatCell[] = [];
  for (let ts = start; ts <= end; ts += 86_400_000) {
    const day = formatDayKey(ts);
    const row = byDay.get(day);
    cells.push({
      day,
      isToday: day === today,
      requests: row?.requests ?? 0,
      tokens: row ? totalTokens(row.usage) : 0,
      level: 0,
      row,
    });
  }
  return applyLevels(cells);
}

function applyLevels(cells: HeatCell[]): HeatCell[] {
  const maxTokens = cells.reduce((max, cell) => Math.max(max, cell.tokens), 0);
  if (maxTokens <= 0) {
    return cells;
  }
  return cells.map((cell) => ({
    ...cell,
    level: cell.tokens > 0 ? Math.min(4, Math.max(1, Math.ceil((cell.tokens / maxTokens) * 4))) : 0,
  }));
}

function perfTooltip(perf: LedgerPerfStats): string {
  return [
    `均值 TTFT ${formatMs(perf.avg_ttft_ms)} · P50 ${formatMs(perf.p50_ttft_ms)} · P90 ${formatMs(perf.p90_ttft_ms)}`,
    `均值 ${formatTps(perf.avg_tps)} · P50 ${formatTps(perf.p50_tps)} · P90 ${formatTps(perf.p90_tps)}`,
  ].join('\n');
}

function heatCellTitle(cell: HeatCell): string {
  if (cell.row === undefined) {
    return `${cell.day}：暂无用量`;
  }
  const perf = cell.row.perf;
  return [
    `${cell.day}`,
    `请求 ${formatCount(cell.row.requests)} 次（错误 ${formatCount(cell.row.errors)}）`,
    `总 Token ${formatTokens(cell.tokens)}`,
    `TTFT 均值 ${formatMs(perf.avg_ttft_ms)} · P50 ${formatMs(perf.p50_ttft_ms)} · P90 ${formatMs(perf.p90_ttft_ms)}`,
    `吞吐 均值 ${formatTps(perf.avg_tps)} · P50 ${formatTps(perf.p50_tps)} · P90 ${formatTps(perf.p90_tps)}`,
  ].join('\n');
}

function downloadCsv(filename: string, csv: string): void {
  const blob = new Blob([csv], { type: 'text/csv;charset=utf-8;' });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  anchor.style.display = 'none';
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

interface TreeRow {
  node: LedgerDailyTreeNode;
  depth: number;
  /** 从根到本节点的路径键，避免不同分支下同名节点（如模型键）共用展开状态。 */
  pathKey: string;
}

/** 把「来源 → 供应商 → 账号 → 模型」层级树按展开状态摊平成表格行。 */
function flattenTree(
  nodes: readonly LedgerDailyTreeNode[],
  expanded: Record<string, boolean>,
  depth = 0,
  parentPath = '',
  out: TreeRow[] = [],
): TreeRow[] {
  for (const node of nodes) {
    const pathKey = `${parentPath}/${node.key}`;
    out.push({ node, depth, pathKey });
    const children = node.children ?? [];
    if (children.length > 0 && expanded[pathKey] === true) {
      flattenTree(children, expanded, depth + 1, pathKey, out);
    }
  }
  return out;
}

export function DailyHeatmapTab({ providerName, reloadToken = 0, onNotify }: DailyHeatmapTabProps) {
  const [heatmap, setHeatmap] = useState<LedgerDailyHeatmapResult | null>(null);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [today, setToday] = useState(() => utc8TodayKey(Date.now()));

  const [selectedDay, setSelectedDay] = useState('');
  const [detail, setDetail] = useState<LedgerDailyDetailResult | null>(null);
  const [detailLoading, setDetailLoading] = useState(false);
  const [detailError, setDetailError] = useState('');
  const [expandedNodes, setExpandedNodes] = useState<Record<string, boolean>>({});
  const [deleting, setDeleting] = useState(false);
  const [exporting, setExporting] = useState(false);

  const mountedRef = useRef(true);
  const heatmapSeqRef = useRef(0);
  const detailSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    // 跨日时刷新「今天」高亮，避免页面常驻后仍把昨天当今天。
    const timer = window.setInterval(() => {
      setToday(utc8TodayKey(Date.now()));
    }, 60_000);
    return () => {
      window.clearInterval(timer);
    };
  }, []);

  const loadHeatmap = useCallback(async () => {
    const seq = heatmapSeqRef.current + 1;
    heatmapSeqRef.current = seq;
    setLoading(true);
    try {
      const raw = await getDailyHeatmap();
      if (!mountedRef.current || seq !== heatmapSeqRef.current) {
        return;
      }
      const parsed = parseDailyHeatmap(raw);
      if (parsed === null) {
        setError('日账本热力图返回结构与契约不符');
        return;
      }
      setHeatmap(parsed);
      setLoaded(true);
      setError('');
      setToday(utc8TodayKey(Date.now()));
    } catch (err) {
      if (mountedRef.current && seq === heatmapSeqRef.current) {
        setLoaded(true);
        setError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === heatmapSeqRef.current) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadHeatmap();
  }, [loadHeatmap, reloadToken]);

  const loadDetail = useCallback(async (day: string) => {
    const seq = detailSeqRef.current + 1;
    detailSeqRef.current = seq;
    setDetailLoading(true);
    setDetailError('');
    try {
      const raw = await getDailyDetail({ day });
      if (!mountedRef.current || seq !== detailSeqRef.current) {
        return;
      }
      const parsed = parseDailyDetail(raw);
      if (parsed === null) {
        setDetailError('日账本明细返回结构与契约不符');
        return;
      }
      setDetail(parsed);
      setExpandedNodes({});
    } catch (err) {
      if (mountedRef.current && seq === detailSeqRef.current) {
        setDetailError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === detailSeqRef.current) {
        setDetailLoading(false);
      }
    }
  }, []);

  const selectDay = useCallback(
    (day: string) => {
      if (day === selectedDay) {
        // 再点同一天收起明细，避免误操作删除。
        detailSeqRef.current += 1;
        setSelectedDay('');
        setDetail(null);
        setDetailError('');
        return;
      }
      setSelectedDay(day);
      setDetail(null);
      void loadDetail(day);
    },
    [loadDetail, selectedDay],
  );

  const handleDeleteDay = useCallback(async () => {
    if (selectedDay === '') {
      return;
    }
    if (!window.confirm(`确定删除 ${selectedDay} 的全部历史聚合记录吗？\n删除后当日各维度的日账本明细不可恢复（实时通信流水不受影响）。`)) {
      return;
    }
    setDeleting(true);
    try {
      const raw = await deleteDailyLedger({ day: selectedDay });
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseDailyDelete(raw);
      const removed = parsed?.deleted ?? 0;
      onNotify?.('已删除日账本记录', `${selectedDay} 共删除 ${removed} 条聚合记录。`);
      setSelectedDay('');
      setDetail(null);
      setDetailError('');
      await loadHeatmap();
    } catch (err) {
      const msg = errorText(err);
      onNotify?.('删除日账本记录失败', msg);
      if (mountedRef.current) {
        setDetailError(msg);
      }
    } finally {
      if (mountedRef.current) {
        setDeleting(false);
      }
    }
  }, [loadHeatmap, onNotify, selectedDay]);

  const handleExport = useCallback(async () => {
    setExporting(true);
    try {
      const raw = await exportDailyCsv();
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseDailyExport(raw);
      if (parsed === null) {
        onNotify?.('导出每日汇总 CSV 失败', '返回结构与契约不符');
        return;
      }
      downloadCsv(parsed.filename !== '' ? parsed.filename : 'token-ledger-daily.csv', parsed.csv);
    } catch (err) {
      onNotify?.('导出每日汇总 CSV 失败', errorText(err));
    } finally {
      if (mountedRef.current) {
        setExporting(false);
      }
    }
  }, [onNotify]);

  const cells = useMemo(
    () => (heatmap === null ? [] : buildHeatCells(heatmap.days, heatmap.from, heatmap.to, today)),
    [heatmap, today],
  );

  // 热力图按列（周）排布：首列从窗口起点所在周的周日开始，留出前导空格。
  const weeks = useMemo(() => {
    const out: (HeatCell | null)[][] = [];
    if (cells.length === 0) {
      return out;
    }
    const firstTs = parseDayKey(cells[0]?.day ?? '');
    const firstWeekday = firstTs === null ? 0 : new Date(firstTs).getUTCDay();
    let current: (HeatCell | null)[] = Array.from({ length: firstWeekday }, () => null);
    for (const cell of cells) {
      current.push(cell);
      if (current.length === 7) {
        out.push(current);
        current = [];
      }
    }
    if (current.length > 0) {
      while (current.length < 7) {
        current.push(null);
      }
      out.push(current);
    }
    return out;
  }, [cells]);

  const monthLabels = useMemo(() => {
    const labels: { index: number; label: string }[] = [];
    let lastMonth = '';
    weeks.forEach((week, index) => {
      const firstCell = week.find((cell): cell is HeatCell => cell !== null);
      if (firstCell === undefined) {
        return;
      }
      const month = firstCell.day.slice(0, 7);
      if (month !== lastMonth) {
        lastMonth = month;
        labels.push({ index, label: firstCell.day.slice(5, 7) });
      }
    });
    return labels;
  }, [weeks]);

  const totalTokensAll = heatmap === null ? 0 : totalTokens(heatmap.total.usage);
  const activeDays = heatmap === null ? 0 : heatmap.days.filter((day) => day.requests > 0).length;

  const treeRows = useMemo(
    () => (detail === null ? [] : flattenTree(detail.sources, expandedNodes)),
    [detail, expandedNodes],
  );

  const treeColumns = useMemo<readonly TableColumn<TreeRow>[]>(
    () => [
      {
        key: 'name',
        title: '来源 / 供应商 / 账号 / 模型',
        render: ({ node, depth, pathKey }) => {
          const children = node.children ?? [];
          const hasChildren = children.length > 0;
          const expanded = expandedNodes[pathKey] === true;
          const label =
            depth === 0
              ? sourceLabel(node.label)
              : depth === 1
                ? providerName(node.label)
                : node.label;
          return (
            <span className="ma-providers__heatmap-node" style={{ paddingLeft: `${depth * 16}px` }}>
              {hasChildren ? (
                <button
                  type="button"
                  className="ma-providers__models-fold"
                  aria-expanded={expanded}
                  aria-label={`${expanded ? '折叠' : '展开'} ${label}`}
                  onClick={() =>
                    setExpandedNodes((prev) => ({ ...prev, [pathKey]: !expanded }))
                  }
                >
                  {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                </button>
              ) : (
                <span className="ma-providers__heatmap-leaf" aria-hidden="true" />
              )}
              <span>{label}</span>
            </span>
          );
        },
      },
      {
        key: 'requests',
        title: '请求 / 错误',
        align: 'right',
        render: ({ node }) => `${formatCount(node.requests)} / ${formatCount(node.errors)}`,
      },
      {
        key: 'tokens',
        title: '总 Token',
        align: 'right',
        render: ({ node }) => formatTokens(totalTokens(node.usage)),
      },
      {
        key: 'ttft',
        title: '首字延迟（均值 / P50 / P90）',
        align: 'right',
        render: ({ node }) =>
          `${formatMs(node.perf.avg_ttft_ms)} / ${formatMs(node.perf.p50_ttft_ms)} / ${formatMs(node.perf.p90_ttft_ms)}`,
      },
      {
        key: 'tps',
        title: '吞吐（均值 / P50 / P90）',
        align: 'right',
        render: ({ node }) =>
          `${formatTps(node.perf.avg_tps)} / ${formatTps(node.perf.p50_tps)} / ${formatTps(node.perf.p90_tps)}`,
      },
    ],
    [expandedNodes, providerName],
  );

  return (
    <div className="ma-providers__heatmap">
      <div className="ma-providers__usage-bar">
        <span className="ma-providers__chart-title">最近 90 天每日 Token 用量</span>
        {heatmap !== null && (
          <span className="ma-providers__chart-range">
            {heatmap.from} ~ {heatmap.to} · 活跃 {activeDays} 天 · 合计 {formatTokens(totalTokensAll)}
          </span>
        )}
        <span className="ma-providers__spacer" />
        <Button
          size="sm"
          variant="secondary"
          icon={<Download size={13} />}
          loading={exporting}
          title="导出最近 90 天每日汇总 CSV（UTF-8 BOM）"
          onClick={() => void handleExport()}
        >
          导出每日汇总 CSV
        </Button>
        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          loading={loading}
          onClick={() => void loadHeatmap()}
        >
          刷新
        </Button>
      </div>

      {error !== '' && (
        <div className="ma-providers__notice ma-providers__notice--err">
          <AlertTriangle size={14} />
          <span>读取 90 天日账本失败：{error}</span>
        </div>
      )}

      <section className="ma-providers__chart-card">
        {cells.length === 0 ? (
          <div className="ma-providers__chart-empty">{loading || !loaded ? '正在读取 90 天日账本…' : '最近 90 天暂无用量记录'}</div>
        ) : (
          <>
            <div className="ma-providers__heatmap-grid" role="img" aria-label={`最近 90 天每日 Token 用量热力图，共 ${cells.length} 天`}>
              <div className="ma-providers__heatmap-months" aria-hidden="true">
                {weeks.map((_, index) => {
                  const hit = monthLabels.find((item) => item.index === index);
                  return (
                    <span key={`m-${index}`} className="ma-providers__heatmap-month">
                      {hit === undefined ? '' : `${hit.label}月`}
                    </span>
                  );
                })}
              </div>
              <div className="ma-providers__heatmap-body">
                <div className="ma-providers__heatmap-weekdays" aria-hidden="true">
                  <span>一</span>
                  <span>三</span>
                  <span>五</span>
                  <span>日</span>
                </div>
                <div className="ma-providers__heatmap-weeks">
                  {weeks.map((week, weekIndex) => (
                    <div key={`w-${weekIndex}`} className="ma-providers__heatmap-week">
                      {week.map((cell, dayIndex) => {
                        if (cell === null) {
                          return <span key={`e-${weekIndex}-${dayIndex}`} className="ma-providers__heatmap-cell ma-providers__heatmap-cell--empty" />;
                        }
                        const selected = cell.day === selectedDay;
                        return (
                          <button
                            key={cell.day}
                            type="button"
                            className={[
                              'ma-providers__heatmap-cell',
                              `ma-providers__heatmap-cell--l${cell.level}`,
                              cell.isToday ? 'ma-providers__heatmap-cell--today' : '',
                              selected ? 'ma-providers__heatmap-cell--selected' : '',
                            ]
                              .filter(Boolean)
                              .join(' ')}
                            title={heatCellTitle(cell)}
                            aria-label={heatCellTitle(cell)}
                            aria-pressed={selected}
                            onClick={() => selectDay(cell.day)}
                          />
                        );
                      })}
                    </div>
                  ))}
                </div>
              </div>
            </div>
            <div className="ma-providers__legend">
              <span className="ma-providers__legend-item">少</span>
              {[0, 1, 2, 3, 4].map((level) => (
                <span key={level} className={`ma-providers__legend-dot ma-providers__heatmap-dot--l${level}`} />
              ))}
              <span className="ma-providers__legend-item">多</span>
              <span className="ma-providers__legend-item ma-providers__heatmap-legend-hint">
                按日总 Token 分档；悬停查看请求数与性能分布，点击任意一天下钻明细
              </span>
            </div>
          </>
        )}
      </section>

      {selectedDay !== '' && (
        <section className="ma-providers__chart-card ma-providers__heatmap-detail">
          <header className="ma-providers__chart-head">
            <span className="ma-providers__chart-title">{selectedDay} 明细</span>
            {detail !== null && detail.totals.requests > 0 && (
              <span className="ma-providers__chart-range">
                请求 {formatCount(detail.totals.requests)} 次 · 合计 {formatTokens(totalTokens(detail.totals.usage))}
              </span>
            )}
            <span className="ma-providers__spacer" />
            <Button
              size="sm"
              variant="secondary"
              icon={<RefreshCw size={13} />}
              loading={detailLoading}
              onClick={() => void loadDetail(selectedDay)}
            >
              刷新明细
            </Button>
            <Button
              size="sm"
              variant="danger-outline"
              icon={<Trash2 size={13} />}
              loading={deleting}
              onClick={() => void handleDeleteDay()}
            >
              删除此日
            </Button>
          </header>

          {detailError !== '' && (
            <div className="ma-providers__notice ma-providers__notice--err">
              <AlertTriangle size={14} />
              <span>读取当日明细失败：{detailError}</span>
            </div>
          )}

          {detailLoading && detail === null ? (
            <div className="ma-providers__placeholder">正在读取 {selectedDay} 的层级明细…</div>
          ) : detail === null ? null : !detail.has_data ? (
            <div className="ma-providers__placeholder">{selectedDay} 暂无日账本聚合记录</div>
          ) : (
            <>
              <div className="ma-providers__heatmap-totals" title={perfTooltip(detail.totals.perf)}>
                <Tag variant="neutral">合计请求 {formatCount(detail.totals.requests)}</Tag>
                <Tag variant="accent">合计 Token {formatTokens(totalTokens(detail.totals.usage))}</Tag>
                <Tag variant="neutral">首字均值 {formatMs(detail.totals.perf.avg_ttft_ms)}</Tag>
                <Tag variant="neutral">P50 {formatMs(detail.totals.perf.p50_ttft_ms)}</Tag>
                <Tag variant="neutral">P90 {formatMs(detail.totals.perf.p90_ttft_ms)}</Tag>
                <Tag variant="neutral">吞吐 P50 {formatTps(detail.totals.perf.p50_tps)}</Tag>
                <Tag variant="neutral">吞吐 P90 {formatTps(detail.totals.perf.p90_tps)}</Tag>
              </div>
              <Table
                columns={treeColumns}
                rows={treeRows}
                rowKey={({ pathKey }) => pathKey}
                emptyText="当日暂无来源明细"
              />
            </>
          )}
        </section>
      )}
    </div>
  );
}

/* 导出格式说明：CSV 由服务端生成（含 UTF-8 BOM），这里只负责触发浏览器下载。 */
export type { LedgerDailyHeatmapResult, LedgerPerfStats };
