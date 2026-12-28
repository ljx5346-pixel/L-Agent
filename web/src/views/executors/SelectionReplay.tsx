/**
 * 选型模拟对比（只读）：
 * - 以相同任务集合、取样时点与可用性快照，对比旧版策略、新版策略与关闭历史学习后的选型差异；
 * - 汇总各模型分配数量、累计相对成本、无解与无法还原数量，并展示模拟时间与样本覆盖率；
 * - 下钻到单个运行，展示候选、阈值、差异原因与证据不足项，区分无法还原与结果未变化；
 * - 只调用 selection.replay 只读模拟，不保存策略、不写入评价、不发起真实任务，也不改动历史实际选择与用户指定记录。
 */
import { Fragment, useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { errorText } from '../../api/parse';
import {
  createSelectionQuery,
  selectionOutcome,
  selectionPolicyList,
  selectionReplay,
} from '../../api/selection';
import type {
  CandidateDecision,
  ModelCandidateKey,
  RelativeCost,
  SelectionDecisionSnapshot,
  SelectionPolicyVersionItem,
  SelectionReplayItem,
  SelectionReplayParams,
  SelectionReplayRPCResult,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  ChevronDown,
  ChevronRight,
  Info,
  Play,
  RefreshCw,
  Tag,
  type TagVariant,
} from '../../components';
import './SelectionReplay.css';

/** 与服务端 SelectionMaxReplayLimit 一致的取样上限。 */
const MAX_REPLAY_LIMIT = 200;
const PAGE_SIZE_OPTIONS = [50, 100, 200] as const;

const DELIVERY_LABELS: Record<string, string> = {
  '': '未确认',
  done: '已完成交付',
  partial: '部分完成',
  blocked: '阻塞未完成',
  failed: '交付失败',
};

const EXCLUSION_LABELS: Record<string, string> = {
  not_ready: '档位未就绪',
  disabled: '已禁用',
  stopped: '已停用',
  missing_capability: '缺少必需能力',
  below_threshold: '低于质量门槛',
  over_budget: '超出单次预算',
  dominated: '被更优候选支配',
  missing_cost: '缺少相对成本',
  missing_score: '缺少有效评分',
  missing_version: '缺少模型版本',
  excluded_by_policy: '策略排除',
  excluded_by_retry: '重试已排除',
  rate_limited: '渠道限流',
  manual_denied: '手动授权被拒',
};

type ReplaySide = 'baseline' | 'proposed';
type ItemFilter = 'all' | 'changed' | 'unchanged' | 'no_candidate' | 'unrestorable' | 'no_learning';

const FILTER_OPTIONS: ReadonlyArray<{ value: ItemFilter; label: string }> = [
  { value: 'all', label: '全部运行' },
  { value: 'changed', label: '选中结果已变化' },
  { value: 'unchanged', label: '结果未变化' },
  { value: 'no_candidate', label: '出现无可用候选' },
  { value: 'unrestorable', label: '无法还原' },
  { value: 'no_learning', label: '关闭历史学习会改选' },
];

/** 与服务端模拟入参对应的界面查询快照，只有提交或翻页时才重新请求。 */
interface ReplayQuery {
  workspace: string;
  baselineVersion: string;
  compareVersion: string;
  asOfMs: number;
  category: string;
  runIds: string;
  limit: number;
  offset: number;
}

export interface SelectionReplayProps {
  /** 当前工作目录；留空表示跨项目取样。 */
  workspacePath?: string;
  /** 断线重连或事件溢出后递增，按当前条件重新模拟。 */
  reloadToken?: number;
  className?: string;
}

function candidateKey(candidate?: ModelCandidateKey | null): string {
  if (!candidate) return '';
  return [
    candidate.executor ?? '',
    candidate.tierName ?? '',
    candidate.provider ?? '',
    candidate.accountId ?? '',
    candidate.modelId ?? '',
    candidate.version ?? '',
    candidate.reasoning ?? '',
    candidate.coord ?? '',
  ].join('|');
}

function candidateLabel(candidate?: ModelCandidateKey | null): string {
  if (!candidate) return '未选中';
  const head = [candidate.executor, candidate.tierName].filter(Boolean).join(' / ');
  const model = [candidate.modelId || candidate.modelFamily, candidate.version].filter(Boolean).join('@');
  const tail = [model, candidate.reasoning].filter(Boolean).join(' · ');
  if (head && tail) return `${head}（${tail}）`;
  return head || tail || candidate.coord || '未命名档位';
}

function formatAmount(amount?: number | null): string {
  if (amount == null || !Number.isFinite(amount)) return '未知';
  return amount >= 10 ? amount.toFixed(2) : amount.toFixed(3).replace(/0+$/, '').replace(/\.$/, '');
}

function formatCost(cost?: RelativeCost | null): string {
  if (!cost || !cost.known || cost.amount == null || !Number.isFinite(cost.amount)) return '未知';
  const amount = formatAmount(cost.amount);
  return cost.unit ? `${amount} ${cost.unit}` : amount;
}

function formatSignedAmount(amount?: number | null): string {
  if (amount == null || !Number.isFinite(amount)) return '—';
  if (Math.abs(amount) < 1e-9) return '0';
  const sign = amount > 0 ? '+' : '-';
  return `${sign}${formatAmount(Math.abs(amount))}`;
}

function formatScore(value?: number | null, known = true): string {
  if (!known || value == null || !Number.isFinite(value)) return '未知';
  return value.toFixed(2);
}

function formatSignedScore(value?: number | null): string {
  if (value == null || !Number.isFinite(value)) return '—';
  if (Math.abs(value) < 1e-9) return '0.00';
  return `${value > 0 ? '+' : ''}${value.toFixed(2)}`;
}

function formatPercent(rate?: number | null): string {
  if (rate == null || !Number.isFinite(rate)) return '未知';
  return `${(rate * 100).toFixed(1).replace(/\.0$/, '')}%`;
}

function formatTime(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return '—';
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) return '—';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function parseAsOfInput(raw: string): { ms: number; error: string } {
  const value = raw.trim();
  if (value === '') return { ms: 0, error: '' };
  const ms = Date.parse(value);
  if (!Number.isFinite(ms) || ms < 0) return { ms: 0, error: '取样时点格式无效，请重新选择。' };
  if (ms > Date.now()) return { ms: 0, error: '取样时点不能晚于当前时刻，避免把未来数据当作历史样本。' };
  return { ms, error: '' };
}

function parseRunIds(raw: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const part of raw.split(/[\s,;，；]+/)) {
    const id = part.trim();
    if (id === '' || seen.has(id)) continue;
    seen.add(id);
    out.push(id);
  }
  return out.slice(0, MAX_REPLAY_LIMIT);
}

function buildParams(query: ReplayQuery): SelectionReplayParams {
  const params: SelectionReplayParams = {
    includeCandidates: true,
    limit: Math.min(Math.max(query.limit, 1), MAX_REPLAY_LIMIT),
    offset: query.offset,
  };
  const workspace = query.workspace.trim();
  if (workspace !== '') params.workspacePath = workspace;
  const baseline = Number(query.baselineVersion);
  if (query.baselineVersion !== '' && Number.isInteger(baseline) && baseline > 0) params.policyVersion = baseline;
  const compare = Number(query.compareVersion);
  if (query.compareVersion !== '' && Number.isInteger(compare) && compare > 0) params.comparePolicyVersion = compare;
  if (query.asOfMs > 0) params.asOfMs = query.asOfMs;
  const category = query.category.trim();
  if (category !== '') params.category = category;
  const runIds = parseRunIds(query.runIds);
  if (runIds.length > 0) params.runIds = runIds;
  return params;
}

function snapshotOf(item: SelectionReplayItem, side: ReplaySide): SelectionDecisionSnapshot | undefined {
  return side === 'baseline' ? item.baseline : item.proposed;
}

function isRestorable(item: SelectionReplayItem): boolean {
  return Boolean(item.baseline && item.proposed);
}

function matchFilter(item: SelectionReplayItem, filter: ItemFilter): boolean {
  switch (filter) {
    case 'changed':
      return item.changed;
    case 'unchanged':
      return isRestorable(item) && !item.changed;
    case 'no_candidate':
      return selectionOutcome(item.baseline) === 'no_candidate' || selectionOutcome(item.proposed) === 'no_candidate';
    case 'unrestorable':
      return !isRestorable(item);
    case 'no_learning':
      return item.notes === 'no_learning_diff';
    default:
      return true;
  }
}

function itemTags(item: SelectionReplayItem): Array<{ label: string; variant: TagVariant }> {
  const tags: Array<{ label: string; variant: TagVariant }> = [];
  if (!isRestorable(item)) {
    tags.push({ label: '无法还原', variant: 'err' });
  } else if (item.changed) {
    tags.push({ label: '已改选', variant: 'warn' });
  } else {
    tags.push({ label: '结果未变化', variant: 'ok' });
  }
  if (selectionOutcome(item.proposed) === 'no_candidate') tags.push({ label: '新版无可用候选', variant: 'err' });
  if (selectionOutcome(item.baseline) === 'no_candidate') tags.push({ label: '旧版无可用候选', variant: 'warn' });
  if (item.notes === 'no_learning_diff') tags.push({ label: '关闭学习会改选', variant: 'accent' });
  if (item.baseline?.manualOverride || item.proposed?.manualOverride) tags.push({ label: '用户指定', variant: 'warn' });
  return tags;
}

function diffReason(item: SelectionReplayItem): string {
  if (!isRestorable(item)) return '该运行缺少可复算的选型快照，无法还原对比结果，不代表结果未变化。';
  const base = item.baseline as SelectionDecisionSnapshot;
  const next = item.proposed as SelectionDecisionSnapshot;
  const parts: string[] = [];
  if (item.changed) {
    parts.push(`选中结果由「${candidateLabel(base.selected)}」变为「${candidateLabel(next.selected)}」`);
  } else {
    parts.push('新旧策略选中同一候选，结果未变化');
  }
  if (item.costDelta != null) parts.push(`相对成本变化 ${formatSignedAmount(item.costDelta)}`);
  if (item.scoreDelta != null) parts.push(`最终分变化 ${formatSignedScore(item.scoreDelta)}`);
  if (item.notes === 'no_learning_diff') parts.push('关闭历史学习后结果将改选');
  if (next.noCandidateReason) parts.push(`新版无可用候选：${next.noCandidateReason}`);
  if (base.noCandidateReason) parts.push(`旧版无可用候选：${base.noCandidateReason}`);
  return parts.join('；');
}

/** 汇总单个策略版本的模型分配与无解数量；无法还原的快照单独计数，不参与分配。 */
function summarizeSide(items: SelectionReplayItem[], side: ReplaySide) {
  const buckets = new Map<string, { label: string; count: number }>();
  let noCandidate = 0;
  let unknown = 0;
  let unrestorable = 0;
  for (const item of items) {
    const snapshot = snapshotOf(item, side);
    if (!snapshot) {
      unrestorable += 1;
      continue;
    }
    const outcome = selectionOutcome(snapshot);
    if (outcome === 'selected') {
      const key = candidateKey(snapshot.selected);
      const existing = buckets.get(key);
      if (existing) existing.count += 1;
      else buckets.set(key, { label: candidateLabel(snapshot.selected), count: 1 });
    } else if (outcome === 'no_candidate') {
      noCandidate += 1;
    } else {
      unknown += 1;
    }
  }
  const rows = Array.from(buckets.values()).sort(
    (a, b) => b.count - a.count || a.label.localeCompare(b.label),
  );
  return { rows, noCandidate, unknown, unrestorable };
}

/** 汇总选中候选的证据不足项，不推算实际通过率。 */
function evidenceGaps(snapshot?: SelectionDecisionSnapshot | null): string[] {
  const gaps: string[] = [];
  if (!snapshot) return gaps;
  if (!snapshot.selected) return gaps;
  if (!snapshot.candidates || snapshot.candidates.length === 0) {
    gaps.push('未包含候选明细，无法核对证据');
    return gaps;
  }
  const selectedKey = candidateKey(snapshot.selected);
  const selected = snapshot.candidates.find((row) => candidateKey(row.candidate) === selectedKey);
  if (!selected) {
    gaps.push('候选明细中未找到选中档位');
    return gaps;
  }
  if (!selected.scoreKnown) gaps.push('缺少有效评分');
  if (selected.estimatedUsed) gaps.push('含估算评分');
  const samples = selected.correction?.samples;
  if (samples && !samples.sufficient) {
    gaps.push(`历史样本不足（有效 ${formatAmount(samples.effectiveSamples)}）`);
  }
  if (selected.missingMetrics && selected.missingMetrics.length > 0) {
    gaps.push(`缺失指标：${selected.missingMetrics.join('、')}`);
  }
  if (snapshot.selectedDelta == null) gaps.push('未记录历史修正值');
  if (snapshot.selectedFinalScore == null) gaps.push('未记录最终分');
  return gaps;
}

function SnapshotBlock({ title, snapshot }: { title: string; snapshot?: SelectionDecisionSnapshot | null }) {
  const outcome = selectionOutcome(snapshot);
  return (
    <section className="ma-replay__snap">
      <header className="ma-replay__snap-head">
        <h5>{title}</h5>
        {snapshot?.policyVersion ? <Tag>策略 v{snapshot.policyVersion}</Tag> : null}
        {snapshot?.manualOverride ? <Tag variant="warn">用户指定</Tag> : null}
        {snapshot?.escalated ? <Tag variant="warn">已升档</Tag> : null}
        {snapshot?.fallbackUsed ? <Tag variant="warn">已兜底</Tag> : null}
      </header>
      {!snapshot ? (
        <p className="ma-replay__muted">无法还原：该版本没有返回选型快照。</p>
      ) : (
        <>
          <div className="ma-replay__snap-outcome">
            {outcome === 'selected' ? (
              <span className="ma-replay__selected">{candidateLabel(snapshot.selected)}</span>
            ) : outcome === 'no_candidate' ? (
              <span className="ma-replay__no-candidate" role="status">
                <AlertTriangle size={13} aria-hidden="true" />
                <span>无可用候选：{snapshot.noCandidateReason}</span>
              </span>
            ) : (
              <span className="ma-replay__muted">未记录明确选中结果</span>
            )}
          </div>
          <dl className="ma-replay__kpi">
            <div>
              <dt>基分</dt>
              <dd>{formatScore(snapshot.selectedBaseScore, snapshot.selectedBaseScore != null)}</dd>
            </div>
            <div>
              <dt>历史修正</dt>
              <dd>{formatSignedScore(snapshot.selectedDelta)}</dd>
            </div>
            <div>
              <dt>最终分</dt>
              <dd><strong>{formatScore(snapshot.selectedFinalScore, snapshot.selectedFinalScore != null)}</strong></dd>
            </div>
            <div>
              <dt>质量门槛</dt>
              <dd>{formatScore(snapshot.threshold, snapshot.threshold != null)}</dd>
            </div>
            <div>
              <dt>单次预算</dt>
              <dd>{formatScore(snapshot.budget, snapshot.budget != null)}</dd>
            </div>
            <div>
              <dt>相对成本</dt>
              <dd>{formatCost(snapshot.selectedCost)}</dd>
            </div>
          </dl>
          <div className="ma-replay__meta-line">
            {snapshot.decidedAt ? <span>决策时间：{formatTime(snapshot.decidedAt)}</span> : null}
            {snapshot.asOfMs ? <span>取样截止：{formatTime(snapshot.asOfMs)}</span> : null}
          </div>
          {snapshot.reason ? <p className="ma-replay__reason">选型理由：{snapshot.reason}</p> : null}
        </>
      )}
    </section>
  );
}

function CandidateTable({ snapshot, side }: { snapshot?: SelectionDecisionSnapshot | null; side: ReplaySide }) {
  const candidates: CandidateDecision[] = snapshot?.candidates ?? [];
  if (candidates.length === 0) {
    return (
      <p className="ma-replay__muted">
        {side === 'baseline' ? '旧版' : '新版'}快照未包含候选明细，无法核对候选、阈值与排除原因。
      </p>
    );
  }
  const selectedKey = candidateKey(snapshot?.selected);
  return (
    <div className="ma-replay__table-wrap">
      <table className="ma-replay__table ma-replay__cand-table">
        <thead>
          <tr>
            <th>候选档位</th>
            <th>可用性</th>
            <th className="ma-replay__num">基分</th>
            <th className="ma-replay__num">历史修正</th>
            <th className="ma-replay__num">最终分</th>
            <th className="ma-replay__num">门槛 / 预算</th>
            <th className="ma-replay__num">相对成本</th>
            <th className="ma-replay__num">排名</th>
            <th>缺失与说明</th>
          </tr>
        </thead>
        <tbody>
          {candidates.map((row) => {
            const key = candidateKey(row.candidate);
            const isSelected = selectedKey !== '' && key === selectedKey;
            const samples = row.correction?.samples;
            return (
              <tr key={key || candidateLabel(row.candidate)} className={isSelected ? 'is-selected' : undefined}>
                <th scope="row">
                  <div className="ma-replay__cand-name">{candidateLabel(row.candidate)}</div>
                  <div className="ma-replay__inline-tags">
                    {isSelected && <Tag variant="ok">选中</Tag>}
                    {row.readiness && <Tag>就绪度 {row.readiness}</Tag>}
                    {row.scoreKnown ? null : <Tag variant="warn">评分未知</Tag>}
                    {row.estimatedUsed && <Tag variant="warn">含估算</Tag>}
                  </div>
                </th>
                <td>
                  {row.eligible ? (
                    <Tag variant="ok">可用</Tag>
                  ) : (
                    <>
                      <Tag variant="err">已排除</Tag>
                      {row.excludedReasons && row.excludedReasons.length > 0 && (
                        <div className="ma-replay__inline-tags">
                          {row.excludedReasons.map((code) => (
                            <Tag key={code} variant="err">{EXCLUSION_LABELS[code] ?? code}</Tag>
                          ))}
                        </div>
                      )}
                    </>
                  )}
                </td>
                <td className="ma-replay__num ma-replay__mono">{formatScore(row.baseScore, row.scoreKnown)}</td>
                <td className="ma-replay__num ma-replay__mono">
                  {row.correction ? formatSignedScore(row.correction.delta) : '—'}
                  {row.correction?.clamped && <div className="ma-replay__cand-sub">已截断到上限</div>}
                  {samples && !samples.sufficient && (
                    <div className="ma-replay__cand-sub">
                      样本不足：有效 {formatAmount(samples.effectiveSamples)}
                    </div>
                  )}
                </td>
                <td className="ma-replay__num ma-replay__mono">{formatScore(row.finalScore, row.finalScore != null)}</td>
                <td className="ma-replay__num ma-replay__mono">
                  <div>{formatScore(row.threshold, row.threshold != null)}</div>
                  <div>{formatScore(row.budget, row.budget != null)}</div>
                </td>
                <td className="ma-replay__num ma-replay__mono">{formatCost(row.cost)}</td>
                <td className="ma-replay__num ma-replay__mono">{row.rank != null ? `#${row.rank}` : '—'}</td>
                <td>
                  {row.missingMetrics && row.missingMetrics.length > 0 && (
                    <div className="ma-replay__cand-sub">缺失指标：{row.missingMetrics.join('、')}</div>
                  )}
                  {row.dominatedBy && <div className="ma-replay__cand-sub">被 {row.dominatedBy} 支配</div>}
                  {row.exclusionDetails && row.exclusionDetails.length > 0 && (
                    <div className="ma-replay__cand-sub">{row.exclusionDetails.join('；')}</div>
                  )}
                  {row.reason && <div className="ma-replay__cand-sub">说明：{row.reason}</div>}
                  {!row.missingMetrics?.length && !row.dominatedBy && !row.reason && !row.exclusionDetails?.length && (
                    <span className="ma-replay__muted">—</span>
                  )}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}

function ReplayItemDetail({ item }: { item: SelectionReplayItem }) {
  const [view, setView] = useState<ReplaySide>('proposed');
  const gaps = useMemo(
    () => ({ baseline: evidenceGaps(item.baseline), proposed: evidenceGaps(item.proposed) }),
    [item.baseline, item.proposed],
  );
  const activeGaps = view === 'baseline' ? gaps.baseline : gaps.proposed;
  const activeSnapshot = snapshotOf(item, view);
  return (
    <div className="ma-replay__detail">
      <div className="ma-replay__detail-meta">
        <span>运行：<code>{item.runId}</code></span>
        {item.taskUid && <span>任务：<code>{item.taskUid}</code></span>}
        {item.taskId && <span>任务编号：{item.taskId}</span>}
        {item.sliceId && <span>切片：{item.sliceId}</span>}
        {item.listId && <span>清单：{item.listId}</span>}
        {item.category && <span>类别：{item.category}</span>}
        <span>实际选择（保留）：{candidateLabel(item.actualCandidate)}</span>
        {item.actualDelivery !== undefined && (
          <span>实际交付：{DELIVERY_LABELS[item.actualDelivery ?? ''] ?? item.actualDelivery}</span>
        )}
        {item.actualGrade && <span>实际等级：{item.actualGrade}</span>}
      </div>
      <p className="ma-replay__diff-reason">
        <Info size={13} aria-hidden="true" />
        <span>{diffReason(item)}</span>
      </p>
      <div className="ma-replay__snap-grid">
        <SnapshotBlock title="旧版（基线）结果" snapshot={item.baseline} />
        <SnapshotBlock title="新版（对比）结果" snapshot={item.proposed} />
      </div>
      <div className="ma-replay__cand-head">
        <div className="ma-replay__scope" role="tablist" aria-label="候选明细版本">
          <button
            type="button"
            role="tab"
            aria-selected={view === 'proposed'}
            onClick={() => setView('proposed')}
          >
            新版候选
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={view === 'baseline'}
            onClick={() => setView('baseline')}
          >
            旧版候选
          </button>
        </div>
        <div className="ma-replay__gaps">
          {activeGaps.length === 0 ? (
            <Tag variant="ok">证据完整</Tag>
          ) : (
            activeGaps.map((gap) => <Tag key={gap} variant="warn">{gap}</Tag>)
          )}
        </div>
      </div>
      <CandidateTable snapshot={activeSnapshot} side={view} />
      {item.notes === 'no_learning_diff' && (
        <p className="ma-replay__muted">
          该运行在新版策略下关闭历史学习会改选；服务端只给出差异标记，不单独返回关闭学习后的完整快照。
        </p>
      )}
    </div>
  );
}

export function SelectionReplay({ workspacePath, reloadToken = 0, className }: SelectionReplayProps) {
  const [workspace, setWorkspace] = useState(workspacePath ?? '');
  const [baselineVersion, setBaselineVersion] = useState('');
  const [compareVersion, setCompareVersion] = useState('');
  const [asOfInput, setAsOfInput] = useState('');
  const [category, setCategory] = useState('');
  const [runIdsText, setRunIdsText] = useState('');
  const [limitInput, setLimitInput] = useState<number>(PAGE_SIZE_OPTIONS[0]);
  const [filter, setFilter] = useState<ItemFilter>('all');

  const [versions, setVersions] = useState<SelectionPolicyVersionItem[]>([]);
  const [versionsError, setVersionsError] = useState('');

  const [applied, setApplied] = useState<ReplayQuery>(() => ({
    workspace: workspacePath ?? '',
    baselineVersion: '',
    compareVersion: '',
    asOfMs: 0,
    category: '',
    runIds: '',
    limit: PAGE_SIZE_OPTIONS[0],
    offset: 0,
  }));
  const [result, setResult] = useState<SelectionReplayRPCResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [executedAt, setExecutedAt] = useState<number | null>(null);
  const [expanded, setExpanded] = useState<string[]>([]);

  const queryRef = useRef(createSelectionQuery());
  const lastWorkspaceRef = useRef(workspacePath ?? '');
  const lastReloadRef = useRef(reloadToken);

  // 已提交的查询变化时执行只读模拟；旧请求由 createSelectionQuery 取消，过期响应不落地。
  useEffect(() => {
    const query = queryRef.current;
    setLoading(true);
    setError('');
    query.run(
      (signal) => selectionReplay(buildParams(applied), signal),
      (res) => {
        setResult(res);
        setExecutedAt(Date.now());
        setLoading(false);
      },
      (err) => {
        setResult(null);
        setLoading(false);
        setError(`模拟查询失败：${errorText(err)}`);
      },
    );
  }, [applied]);

  useEffect(() => () => {
    queryRef.current.cancel();
  }, []);

  // 加载已提交的策略版本列表供选择；列表失败只影响版本下拉，不阻断手动输入。
  useEffect(() => {
    const controller = new AbortController();
    setVersionsError('');
    void selectionPolicyList(controller.signal)
      .then((list) => {
        if (controller.signal.aborted) return;
        setVersions([...list.versions].sort((a, b) => b.version - a.version));
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setVersionsError(`策略版本列表加载失败：${errorText(err)}`);
      });
    return () => controller.abort();
  }, [reloadToken]);

  // 外层切换工作目录时同步默认取样范围并重新模拟。
  useEffect(() => {
    const next = workspacePath ?? '';
    if (lastWorkspaceRef.current === next) return;
    lastWorkspaceRef.current = next;
    setWorkspace(next);
    setExpanded([]);
    setApplied((prev) => ({ ...prev, workspace: next, offset: 0 }));
  }, [workspacePath]);

  // 断线重连或事件溢出后按当前条件重新模拟。
  useEffect(() => {
    if (lastReloadRef.current === reloadToken) return;
    lastReloadRef.current = reloadToken;
    setApplied((prev) => ({ ...prev }));
  }, [reloadToken]);

  const handleRun = useCallback(() => {
    const asOf = parseAsOfInput(asOfInput);
    if (asOf.error !== '') {
      setError(asOf.error);
      return;
    }
    const limit = Math.min(Math.max(Math.trunc(limitInput) || PAGE_SIZE_OPTIONS[0], 1), MAX_REPLAY_LIMIT);
    setExpanded([]);
    setApplied({
      workspace,
      baselineVersion,
      compareVersion,
      asOfMs: asOf.ms,
      category,
      runIds: runIdsText,
      limit,
      offset: 0,
    });
  }, [asOfInput, baselineVersion, category, compareVersion, limitInput, runIdsText, workspace]);

  const handlePage = useCallback((nextOffset: number) => {
    setExpanded([]);
    setApplied((prev) => ({ ...prev, offset: Math.max(nextOffset, 0) }));
  }, []);

  const toggleExpanded = useCallback((runId: string) => {
    setExpanded((prev) => (prev.includes(runId) ? prev.filter((id) => id !== runId) : [...prev, runId]));
  }, []);

  const items = result?.items ?? [];
  const visibleItems = useMemo(
    () => items.filter((item) => matchFilter(item, filter)),
    [items, filter],
  );
  const baselineSummary = useMemo(() => summarizeSide(items, 'baseline'), [items]);
  const proposedSummary = useMemo(() => summarizeSide(items, 'proposed'), [items]);
  const restorableCount = useMemo(() => items.filter(isRestorable).length, [items]);
  const notComputedCount = result ? Math.max(result.total - items.length, 0) : 0;

  const versionLabel = (item: SelectionPolicyVersionItem) => {
    const name = item.policy.name ? ` · ${item.policy.name}` : '';
    const time = item.updatedAt ? ` · ${formatTime(item.updatedAt)}` : '';
    return `v${item.version}${name}${time}`;
  };

  const pageStart = result && result.items.length > 0 ? applied.offset + 1 : 0;
  const pageEnd = result ? applied.offset + result.items.length : 0;
  const hasPrev = applied.offset > 0;
  const hasNext = result ? applied.offset + applied.limit < result.total && result.items.length > 0 : false;

  const classes = ['ma-replay', className].filter(Boolean).join(' ');

  return (
    <div className={classes}>
      <header className="ma-replay__header">
        <div className="ma-replay__title-wrap">
          <Play size={15} aria-hidden="true" />
          <h3>选型模拟对比</h3>
          <Tag variant="accent">只读模拟</Tag>
        </div>
        <p className="ma-replay__hint">
          以相同任务集合、取样时点与可用性快照复算旧版、新版与关闭历史学习三种结果；只调用模拟查询，
          不保存策略、不写入评价、不发起真实任务，也不覆盖历史实际选择与用户指定记录。
        </p>
      </header>

      <section className="ma-replay__filters" aria-label="模拟取样条件">
        <label className="ma-replay__field">
          <span>工作目录（留空为跨项目）</span>
          <input
            type="text"
            value={workspace}
            placeholder="例如 D:\\WorkSpace\\MyAgent"
            onChange={(event) => setWorkspace(event.target.value)}
          />
        </label>
        <label className="ma-replay__field">
          <span>旧版（基线）策略</span>
          <select value={baselineVersion} onChange={(event) => setBaselineVersion(event.target.value)}>
            <option value="">最新已提交版本</option>
            {versions.map((item) => (
              <option key={item.version} value={String(item.version)}>{versionLabel(item)}</option>
            ))}
          </select>
        </label>
        <label className="ma-replay__field">
          <span>新版（对比）策略</span>
          <select value={compareVersion} onChange={(event) => setCompareVersion(event.target.value)}>
            <option value="">与旧版相同（只看学习影响）</option>
            {versions.map((item) => (
              <option key={item.version} value={String(item.version)}>{versionLabel(item)}</option>
            ))}
          </select>
        </label>
        <label className="ma-replay__field">
          <span>取样时点（留空为当前）</span>
          <input
            type="datetime-local"
            value={asOfInput}
            onChange={(event) => setAsOfInput(event.target.value)}
          />
        </label>
        <label className="ma-replay__field">
          <span>任务类别（可选）</span>
          <input
            type="text"
            value={category}
            placeholder="例如 backend"
            onChange={(event) => setCategory(event.target.value)}
          />
        </label>
        <label className="ma-replay__field ma-replay__field--wide">
          <span>指定运行编号（可选，逗号或换行分隔，最多 {MAX_REPLAY_LIMIT} 条）</span>
          <input
            type="text"
            value={runIdsText}
            placeholder="留空时按历史有效样本取样"
            onChange={(event) => setRunIdsText(event.target.value)}
          />
        </label>
        <label className="ma-replay__field ma-replay__field--narrow">
          <span>每页取样数</span>
          <select
            value={String(limitInput)}
            onChange={(event) => setLimitInput(Number(event.target.value) || PAGE_SIZE_OPTIONS[0])}
          >
            {PAGE_SIZE_OPTIONS.map((size) => (
              <option key={size} value={String(size)}>{size} 条</option>
            ))}
          </select>
        </label>
        <div className="ma-replay__actions">
          <Button variant="primary" size="sm" icon={<Play size={12} />} loading={loading} onClick={handleRun}>
            运行模拟
          </Button>
          <Button
            size="sm"
            icon={<RefreshCw size={12} />}
            disabled={loading}
            onClick={() => handlePage(applied.offset)}
          >
            刷新当前结果
          </Button>
        </div>
      </section>

      {versionsError !== '' && (
        <p className="ma-replay__notice ma-replay__notice--warn" role="status">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{versionsError}（仍可留空使用最新版本，或按服务端返回结果核对。）</span>
        </p>
      )}
      {error !== '' && (
        <p className="ma-replay__notice ma-replay__notice--err" role="alert">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{error}</span>
        </p>
      )}

      {result && (
        <div className="ma-replay__meta">
          <span>模拟执行时间：{formatTime(executedAt ?? undefined)}</span>
          <span>取样时点：{result.asOfMs ? formatTime(result.asOfMs) : '未限定（当前时点）'}</span>
          <span>策略版本：v{result.baselineVersion} → v{result.proposedVersion}</span>
          <span>取样运行：{result.total} 条</span>
          <span>可复算明细：{items.length} 条</span>
          <span>未返回明细：{notComputedCount} 条</span>
          <span>已改选：{result.changedCount} 条</span>
          <span>关闭学习改选：{result.noLearningChangedCount} 条</span>
          {result.readOnly && <Tag variant="accent">只读</Tag>}
        </div>
      )}

      {loading && !result && (
        <p className="ma-replay__loading" role="status">正在按取样范围复算新旧策略结果…</p>
      )}

      {result && (
        <>
          <div className="ma-replay__cards">
            <section className="ma-replay__card">
              <header className="ma-replay__card-head">
                <h4>旧版（基线）结果</h4>
                <Tag>策略 v{result.baselineVersion}</Tag>
              </header>
              <dl className="ma-replay__kpi">
                <div>
                  <dt>样本覆盖率</dt>
                  <dd>{formatPercent(result.baselineCoverageRate)}</dd>
                </div>
                <div>
                  <dt title="仅累计选中且成本已知的候选，不代表实际支出">累计相对成本</dt>
                  <dd>{formatAmount(result.baselineTheoreticalCost)}</dd>
                </div>
                <div>
                  <dt>无解数量</dt>
                  <dd>{baselineSummary.noCandidate}</dd>
                </div>
                <div>
                  <dt>无法还原</dt>
                  <dd>{baselineSummary.unrestorable}</dd>
                </div>
              </dl>
              <div className="ma-replay__alloc">
                <h5>模型分配（明细 {items.length} 条）</h5>
                {baselineSummary.rows.length === 0 ? (
                  <p className="ma-replay__muted">可复算明细内没有选中记录。</p>
                ) : (
                  <ul>
                    {baselineSummary.rows.map((row) => (
                      <li key={row.label}>
                        <span className="ma-replay__alloc-name">{row.label}</span>
                        <span className="ma-replay__alloc-count">{row.count} 条</span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            </section>

            <section className="ma-replay__card">
              <header className="ma-replay__card-head">
                <h4>新版（对比）结果</h4>
                <Tag variant={result.changedCount > 0 ? 'warn' : 'ok'}>策略 v{result.proposedVersion}</Tag>
              </header>
              <dl className="ma-replay__kpi">
                <div>
                  <dt>样本覆盖率</dt>
                  <dd>{formatPercent(result.coverageRate)}</dd>
                </div>
                <div>
                  <dt title="仅累计选中且成本已知的候选，不代表实际支出">累计相对成本</dt>
                  <dd>
                    {formatAmount(result.theoreticalCost)}
                    <span className="ma-replay__delta">
                      （{formatSignedAmount(result.theoreticalCost - result.baselineTheoreticalCost)}）
                    </span>
                  </dd>
                </div>
                <div>
                  <dt>无解数量</dt>
                  <dd>{proposedSummary.noCandidate}</dd>
                </div>
                <div>
                  <dt>无法还原</dt>
                  <dd>{proposedSummary.unrestorable}</dd>
                </div>
              </dl>
              <div className="ma-replay__alloc">
                <h5>模型分配（明细 {items.length} 条）</h5>
                {proposedSummary.rows.length === 0 ? (
                  <p className="ma-replay__muted">可复算明细内没有选中记录。</p>
                ) : (
                  <ul>
                    {proposedSummary.rows.map((row) => (
                      <li key={row.label}>
                        <span className="ma-replay__alloc-name">{row.label}</span>
                        <span className="ma-replay__alloc-count">{row.count} 条</span>
                      </li>
                    ))}
                  </ul>
                )}
              </div>
            </section>

            <section className="ma-replay__card">
              <header className="ma-replay__card-head">
                <h4>禁用历史修正</h4>
                <Tag variant={result.noLearningChangedCount > 0 ? 'warn' : 'neutral'}>关闭学习对照</Tag>
              </header>
              <dl className="ma-replay__kpi">
                <div>
                  <dt>关闭学习后改选</dt>
                  <dd>{result.noLearningChangedCount}</dd>
                </div>
                <div>
                  <dt>可复算明细</dt>
                  <dd>{items.length}</dd>
                </div>
                <div>
                  <dt>无法还原</dt>
                  <dd>{Math.max(items.length - restorableCount, 0)}</dd>
                </div>
              </dl>
              <p className="ma-replay__muted">
                服务端只返回关闭历史学习后与新版结果不同的条数，并逐条标注「关闭学习会改选」，不单独返回关闭学习后的完整快照，
                因此不在此推算该口径的模型分配与成本。
              </p>
            </section>
          </div>

          <div className="ma-replay__list-head">
            <div className="ma-replay__list-title">
              <h4>逐条运行对比</h4>
              <span className="ma-replay__muted">
                第 {pageStart}–{pageEnd} 条 / 共 {result.total} 条取样运行，可复算 {items.length} 条
              </span>
            </div>
            <div className="ma-replay__list-tools">
              <label className="ma-replay__field ma-replay__field--inline">
                <span>筛选</span>
                <select value={filter} onChange={(event) => setFilter(event.target.value as ItemFilter)}>
                  {FILTER_OPTIONS.map((option) => (
                    <option key={option.value} value={option.value}>{option.label}</option>
                  ))}
                </select>
              </label>
              <div className="ma-replay__pager">
                <Button
                  size="sm"
                  disabled={!hasPrev || loading}
                  onClick={() => handlePage(Math.max(applied.offset - applied.limit, 0))}
                >
                  上一页
                </Button>
                <Button size="sm" disabled={!hasNext || loading} onClick={() => handlePage(applied.offset + applied.limit)}>
                  下一页
                </Button>
              </div>
            </div>
          </div>

          {visibleItems.length === 0 ? (
            <p className="ma-replay__empty">
              {items.length === 0
                ? result.total > 0
                  ? '取样的运行都缺少可复算的选型快照，无法还原对比结果。'
                  : '取样范围内没有可复算的历史运行记录。'
                : '当前筛选条件下没有匹配的运行。'}
            </p>
          ) : (
            <div className="ma-replay__table-wrap">
              <table className="ma-replay__table">
                <thead>
                  <tr>
                    <th aria-label="展开候选明细" />
                    <th>运行 / 任务</th>
                    <th>实际选择（保留）</th>
                    <th>旧版选中</th>
                    <th>新版选中</th>
                    <th className="ma-replay__num">成本 Δ</th>
                    <th className="ma-replay__num">最终分 Δ</th>
                    <th>状态</th>
                  </tr>
                </thead>
                <tbody>
                  {visibleItems.map((item) => {
                    const open = expanded.includes(item.runId);
                    const tags = itemTags(item);
                    return (
                      <Fragment key={item.runId}>
                        <tr className={open ? 'is-open' : undefined}>
                          <td>
                            <button
                              type="button"
                              className="ma-replay__row-btn"
                              aria-expanded={open}
                              aria-label={open ? `收起 ${item.runId} 的候选明细` : `展开 ${item.runId} 的候选明细`}
                              onClick={() => toggleExpanded(item.runId)}
                            >
                              {open ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
                            </button>
                          </td>
                          <td>
                            <div className="ma-replay__run-id">{item.runId}</div>
                            <div className="ma-replay__run-sub">
                              {[item.taskId || item.sliceId, item.listId, item.category].filter(Boolean).join(' · ') || '未记录任务信息'}
                            </div>
                          </td>
                          <td>{candidateLabel(item.actualCandidate)}</td>
                          <td>{candidateLabel(item.baseline?.selected)}</td>
                          <td>{candidateLabel(item.proposed?.selected)}</td>
                          <td className="ma-replay__num ma-replay__mono">{formatSignedAmount(item.costDelta)}</td>
                          <td className="ma-replay__num ma-replay__mono">{formatSignedScore(item.scoreDelta)}</td>
                          <td>
                            <div className="ma-replay__inline-tags">
                              {tags.map((tag) => (
                                <Tag key={tag.label} variant={tag.variant}>{tag.label}</Tag>
                              ))}
                            </div>
                          </td>
                        </tr>
                        {open && (
                          <tr className="ma-replay__detail-row">
                            <td colSpan={8}>
                              <ReplayItemDetail item={item} />
                            </td>
                          </tr>
                        )}
                      </Fragment>
                    );
                  })}
                </tbody>
              </table>
            </div>
          )}

          <p className="ma-replay__footnote">
            缺失的成本、评分与样本保持未知，不推算实际通过率；模拟结果不等同于实际质量，也不改变已发生的历史运行与用户指定记录。
          </p>
        </>
      )}
    </div>
  );
}
