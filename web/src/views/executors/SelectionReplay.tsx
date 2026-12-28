import { Fragment, useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { errorText } from '../../api/parse';
import {
  candidateKey,
  costAmount,
  costTrace,
  METRIC_LABELS,
  SCORE_SOURCE_LABELS,
  SELECTION_QUERY_TEXT_MAX,
  createSelectionQuery,
  selectionOutcome,
  selectionPolicyList,
  selectionReplay,
} from '../../api/selection';
import {
  REPLAY_MODE_CURRENT_POLICY,
  REPLAY_MODE_HISTORICAL,
  REPLAY_RESTORE_EXACT,
  REPLAY_RESTORE_PARTIAL,
  REPLAY_RESTORE_UNRESTORABLE,
  type CandidateDecision,
  type ModelCandidateKey,
  type RelativeCost,
  type ReplayMode,
  type ReplayRestoreStatus,
  type SelectionDecisionSnapshot,
  type SelectionPolicyVersionItem,
  type SelectionReplayRPCItem,
  type SelectionReplayRPCParams,
  type SelectionReplayRPCResult,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  ChevronDown,
  ChevronRight,
  Info,
  Play,
  Tag,
  type TagVariant,
} from '../../components';
import './ExecutorsView.css';
import './SelectionReplay.css';

/** 与服务端 SelectionMaxReplayLimit 一致的取样上限。 */
const MAX_REPLAY_LIMIT = 200;
const PAGE_SIZE_OPTIONS = [50, 100, 200] as const;

const MODE_OPTIONS: ReadonlyArray<{ id: ReplayMode; label: string; hint: string }> = [
  {
    id: REPLAY_MODE_CURRENT_POLICY,
    label: '当前重算',
    hint: '在统一截止时点与任务集上对比基线策略、对比策略与关闭历史学习',
  },
  {
    id: REPLAY_MODE_HISTORICAL,
    label: '历史复现',
    hint: '逐运行读取受理时冻结的策略与证据还原当时推荐，不引入新账号或事后评价',
  },
];

const READINESS_LABELS: Record<string, string> = {
  ready: '已启用',
  disabled: '已禁用',
  stopped: '已停用',
};

const DELIVERY_LABELS: Record<string, string> = {
  '': '未确认',
  done: '已完成交付',
  partial: '部分完成',
  blocked: '阻塞未完成',
  failed: '交付失败',
};

const SELECTION_MODE_LABELS: Record<string, string> = {
  auto: '自动选型',
  manual: '手动指定',
  legacy: '旧记录',
};

const MISSING_ITEM_LABELS: Record<string, string> = {
  task_facts: '任务特征快照',
  decision_snapshot: '决策快照',
  policy_snapshot: '冻结策略',
  candidates: '冻结候选',
  corrections: '修正证据',
  review_evidence: '有效评价证据',
  policy_eval_error: '策略求值异常',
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

type SnapshotTab = 'proposed' | 'baseline' | 'auto' | 'no_learning';
type ItemFilter =
  | 'all'
  | 'changed'
  | 'unchanged'
  | 'manual'
  | 'unrestorable'
  | 'partial'
  | 'no_candidate'
  | 'no_learning';

const FILTER_OPTIONS: ReadonlyArray<{ value: ItemFilter; label: string }> = [
  { value: 'all', label: '全部运行' },
  { value: 'changed', label: '已改选 / 有差异' },
  { value: 'unchanged', label: '结果未变化' },
  { value: 'manual', label: '手动指定' },
  { value: 'unrestorable', label: '无法还原' },
  { value: 'partial', label: '部分还原' },
  { value: 'no_candidate', label: '无可用候选' },
  { value: 'no_learning', label: '关闭学习会改选' },
];

interface ReplayQuery {
  mode: ReplayMode;
  workspace: string;
  baselineVersion: string;
  compareVersion: string;
  asOfMs: number;
  category: string;
  runIds: string[];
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

function unknownSpan(label = '未知'): ReactNode {
  return <span className="ma-sel-unknown">{label}</span>;
}

function candidateLabel(candidate?: ModelCandidateKey | null): string {
  if (!candidate) return '';
  const head = [candidate.executor, candidate.tierName].filter(Boolean).join(' / ');
  const model = [candidate.modelId || candidate.modelFamily, candidate.version].filter(Boolean).join('@');
  const account = [candidate.provider, candidate.accountId].filter(Boolean).join(' / ');
  return [head || candidate.coord, model, candidate.reasoning, account].filter(Boolean).join(' · ') || '未命名档位';
}

function renderCandidateOrUnknown(candidate?: ModelCandidateKey | null, fallback = '未知'): ReactNode {
  const label = candidateLabel(candidate);
  return label !== '' ? <span>{label}</span> : unknownSpan(fallback);
}

function renderOutcome(snapshot?: SelectionDecisionSnapshot, noCandidate = false): ReactNode {
  if (snapshot?.selected) return renderCandidateOrUnknown(snapshot.selected);
  return unknownSpan(noCandidate || snapshot?.noCandidateReason ? '无可用候选' : '未知');
}

function formatAmount(amount?: number | null): string | null {
  if (amount == null || !Number.isFinite(amount)) return null;
  return String(Number(amount.toPrecision(12)));
}

function renderCost(cost?: RelativeCost | null): ReactNode {
  const amount = costAmount(cost);
  return (
    <span title={cost ? costTrace(cost) : undefined}>
      {amount === null ? unknownSpan() : [amount, cost?.unit].filter(Boolean).join(' ')}
    </span>
  );
}

function formatSignedAmount(amount?: number | null): string | null {
  if (amount == null || !Number.isFinite(amount)) return null;
  return `${amount > 0 ? '+' : ''}${formatAmount(amount)}`;
}

function formatScore(value?: number | null, known = true): string | null {
  if (!known || value == null || !Number.isFinite(value)) return null;
  return value.toFixed(2);
}

function formatSignedScore(value?: number | null): string | null {
  if (value == null || !Number.isFinite(value)) return null;
  if (Math.abs(value) < 1e-9) return '0.00';
  return `${value > 0 ? '+' : ''}${value.toFixed(2)}`;
}

function formatPercent(rate?: number | null, hasSamples = true): string {
  if (!hasSamples || rate == null || !Number.isFinite(rate)) return '—';
  return `${(rate * 100).toFixed(1).replace(/\.0$/, '')}%`;
}

function formatTime(ms?: number): string {
  if (!ms || !Number.isFinite(ms) || ms <= 0) return '—';
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) return '—';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function missingLabel(code: string): string {
  return MISSING_ITEM_LABELS[code] ?? code;
}

function parseAsOfInput(raw: string): { ms: number; error: string } {
  const value = raw.trim();
  if (value === '') return { ms: 0, error: '' };
  const ms = Date.parse(value);
  if (!Number.isFinite(ms) || ms <= 0) return { ms: 0, error: '取样时点格式无效，请重新选择。' };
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
  return out;
}

function buildParams(query: ReplayQuery): SelectionReplayRPCParams {
  const params: SelectionReplayRPCParams = {
    mode: query.mode,
    includeCandidates: true,
    limit: Math.min(Math.max(query.limit, 1), MAX_REPLAY_LIMIT),
    offset: query.offset,
  };
  const workspace = query.workspace.trim();
  if (workspace !== '') params.workspacePath = workspace;
  // historical 模式严格还原冻结策略，不得传 policyVersion / comparePolicyVersion。
  if (query.mode === REPLAY_MODE_CURRENT_POLICY) {
    const baseline = Number(query.baselineVersion);
    if (query.baselineVersion !== '' && Number.isInteger(baseline) && baseline > 0) {
      params.policyVersion = baseline;
    }
    const compare = Number(query.compareVersion);
    if (query.compareVersion !== '' && Number.isInteger(compare) && compare > 0) {
      params.comparePolicyVersion = compare;
    }
  }
  if (query.asOfMs > 0) params.asOfMs = query.asOfMs;
  const category = query.category.trim();
  if (category !== '') params.category = category;
  if (query.runIds.length > 0) params.runIds = query.runIds;
  return params;
}

function effectiveRestoreStatus(item: SelectionReplayRPCItem): ReplayRestoreStatus {
  if (item.restoreStatus) return item.restoreStatus;
  if (item.restorable === false || item.notes === 'unrestorable') return REPLAY_RESTORE_UNRESTORABLE;
  return item.restorable ? REPLAY_RESTORE_EXACT : REPLAY_RESTORE_UNRESTORABLE;
}

function isManualItem(item: SelectionReplayRPCItem): boolean {
  return Boolean(
    item.actualManualOverride
    || item.actualSelectionMode === 'manual'
    || item.notes === 'manual_override',
  );
}

function hasKnownCost(snapshot?: SelectionDecisionSnapshot | null): boolean {
  return costAmount(snapshot?.selectedCost) !== null;
}

function matchFilter(item: SelectionReplayRPCItem, filter: ItemFilter, historical = false): boolean {
  const status = effectiveRestoreStatus(item);
  switch (filter) {
    case 'changed':
      return item.changed && status !== REPLAY_RESTORE_UNRESTORABLE;
    case 'unchanged':
      return status === REPLAY_RESTORE_EXACT && !item.changed;
    case 'manual':
      return isManualItem(item);
    case 'unrestorable':
      return status === REPLAY_RESTORE_UNRESTORABLE;
    case 'partial':
      return status === REPLAY_RESTORE_PARTIAL;
    case 'no_candidate':
      if (historical) return selectionOutcome(item.autoRecommended) === 'no_candidate';
      return Boolean(
        item.baselineNoCandidate
        || item.proposedNoCandidate
        || selectionOutcome(item.baseline) === 'no_candidate'
        || selectionOutcome(item.proposed) === 'no_candidate',
      );
    case 'no_learning':
      return item.notes === 'no_learning_diff'
        || Boolean(
          item.noLearning
          && item.proposed
          && selectionOutcome(item.noLearning) !== 'unknown'
          && selectionOutcome(item.proposed) !== 'unknown'
          && candidateKey(item.noLearning.selected) !== candidateKey(item.proposed.selected),
        );
    default:
      return true;
  }
}

function itemTags(item: SelectionReplayRPCItem, mode: ReplayMode): Array<{ label: string; variant: TagVariant }> {
  const tags: Array<{ label: string; variant: TagVariant }> = [];
  const status = effectiveRestoreStatus(item);
  if (status === REPLAY_RESTORE_UNRESTORABLE) {
    tags.push({ label: '无法还原', variant: 'err' });
  } else if (status === REPLAY_RESTORE_PARTIAL) {
    tags.push({ label: '部分还原', variant: 'warn' });
  }
  if (status !== REPLAY_RESTORE_UNRESTORABLE) {
    if (item.changed) {
      tags.push({ label: mode === REPLAY_MODE_HISTORICAL ? '与自动推荐不同' : '已改选', variant: 'warn' });
    } else if (status === REPLAY_RESTORE_EXACT) {
      tags.push({ label: '结果未变化', variant: 'ok' });
    }
  }
  if (status === REPLAY_RESTORE_UNRESTORABLE) return tags;
  if (mode === REPLAY_MODE_HISTORICAL) {
    if (selectionOutcome(item.autoRecommended) === 'no_candidate') {
      tags.push({ label: '无可用候选', variant: 'err' });
    }
  } else {
    if (item.proposedNoCandidate || selectionOutcome(item.proposed) === 'no_candidate') {
      tags.push({ label: '对比无解', variant: 'err' });
    }
    if (item.baselineNoCandidate || selectionOutcome(item.baseline) === 'no_candidate') {
      tags.push({ label: '基线无解', variant: 'warn' });
    }
  }
  if (item.notes === 'rework_same_tier') {
    tags.push({ label: '原档返工', variant: 'neutral' });
  }
  if (mode === REPLAY_MODE_CURRENT_POLICY && matchFilter(item, 'no_learning')) {
    tags.push({ label: '关闭学习会改选', variant: 'accent' });
  }
  return tags;
}

function diffReason(item: SelectionReplayRPCItem, mode: ReplayMode): { text: string; tone: 'info' | 'warn' | 'err' } {
  const status = effectiveRestoreStatus(item);
  if (status === REPLAY_RESTORE_UNRESTORABLE) {
    const missing = (item.missingItems ?? []).map(missingLabel);
    const detail = item.restoreReason
      || (missing.length > 0 ? `缺少：${missing.join('、')}` : '该运行缺少可复算的冻结快照，不代表结果未变化。');
    return { text: `无法还原：${detail}`, tone: 'err' };
  }
  const parts: string[] = [];
  if (status === REPLAY_RESTORE_PARTIAL && item.restoreReason) {
    parts.push(item.restoreReason);
  }
  if (isManualItem(item)) {
    parts.push(`用户手动指定「${candidateLabel(item.actualCandidate) || '未知'}」`);
  }
  if (item.notes === 'rework_same_tier') parts.push('原档返工，实际保留父运行档位');
  if (mode === REPLAY_MODE_HISTORICAL) {
    const auto = item.autoRecommended;
    if (auto?.selected) {
      parts.push(`当时自动推荐「${candidateLabel(auto.selected)}」`);
      if (item.actualCandidate) parts.push(item.changed ? '与实际选择不同' : '与实际选择一致');
    } else {
      parts.push(auto?.noCandidateReason || '缺少冻结的自动推荐记录');
    }
  } else {
    if (item.changed) parts.push('对比策略与基线选型结果不同');
    else if (item.baseline?.selected && item.proposed?.selected) parts.push('两种策略选中同一候选');
    if (item.baseline?.noCandidateReason) parts.push(`基线无解：${item.baseline.noCandidateReason}`);
    if (item.proposed?.noCandidateReason) parts.push(`对比无解：${item.proposed.noCandidateReason}`);
    if (matchFilter(item, 'no_learning')) parts.push('关闭历史学习后将改选');
    if (item.costDelta != null) parts.push(`对比减基线成本 ${formatSignedAmount(item.costDelta)}`);
    if (item.scoreDelta != null) parts.push(`最终分变化 ${formatSignedScore(item.scoreDelta)}`);
    if (item.actualVsBaselineCostDelta != null) parts.push(`基线减实际成本 ${formatSignedAmount(item.actualVsBaselineCostDelta)}`);
    if (item.actualVsProposedCostDelta != null) parts.push(`对比减实际成本 ${formatSignedAmount(item.actualVsProposedCostDelta)}`);
  }
  if (!parts.length) parts.push('缺少可比较的选型结果');
  return {
    text: parts.join('；'),
    tone: status === REPLAY_RESTORE_PARTIAL || item.changed || isManualItem(item) ? 'warn' : 'info',
  };
}

function summarizeDistribution(
  items: SelectionReplayRPCItem[],
  pick: (item: SelectionReplayRPCItem) => ModelCandidateKey | undefined,
  isUnavailable: (item: SelectionReplayRPCItem) => boolean,
) {
  const buckets = new Map<string, { key: string; label: string; count: number }>();
  let none = 0;
  for (const item of items) {
    if (isUnavailable(item)) {
      none += 1;
      continue;
    }
    const candidate = pick(item);
    if (!candidate) {
      none += 1;
      continue;
    }
    const key = candidateKey(candidate);
    const label = candidateLabel(candidate) || '未命名档位';
    const existing = buckets.get(key);
    if (existing) existing.count += 1;
    else buckets.set(key, { key, label, count: 1 });
  }
  const rows = Array.from(buckets.values()).sort(
    (a, b) => b.count - a.count || a.label.localeCompare(b.label),
  );
  return { rows, none };
}

function evidenceGaps(snapshot?: SelectionDecisionSnapshot | null): string[] {
  const gaps: string[] = [];
  if (!snapshot) return ['缺少快照'];
  if (!snapshot.selected) return [snapshot.noCandidateReason ? '无选中候选' : '缺少选中结果'];
  if (!snapshot.candidates || snapshot.candidates.length === 0) {
    gaps.push('未包含候选明细');
    return gaps;
  }
  const selectedKey = candidateKey(snapshot.selected);
  const selected = snapshot.candidates.find((row) => candidateKey(row.candidate) === selectedKey);
  if (!selected) {
    gaps.push('候选明细未包含选中档位');
    return gaps;
  }
  if (!selected.scoreKnown) gaps.push('缺少有效评分');
  if (selected.estimatedUsed) gaps.push('含估算评分');
  const samples = selected.correction?.samples;
  if (samples && !samples.sufficient) {
    gaps.push(`低样本（有效 ${formatAmount(samples.effectiveSamples) ?? '未知'}）`);
  }
  if (selected.missingMetrics && selected.missingMetrics.length > 0) {
    gaps.push(`缺项：${selected.missingMetrics.map(key => METRIC_LABELS[key] ?? key).join('、')}`);
  }
  if (snapshot.selectedDelta == null) gaps.push('未记录历史修正');
  if (snapshot.selectedFinalScore == null) gaps.push('未记录最终分');
  if (!snapshot.selectedCost?.known) gaps.push('成本未知');
  return gaps;
}

function SnapshotBlock({ title, snapshot }: { title: string; snapshot?: SelectionDecisionSnapshot | null }) {
  const outcome = selectionOutcome(snapshot);
  const baseScore = formatScore(snapshot?.selectedBaseScore, snapshot?.selectedBaseScore != null);
  const delta = formatSignedScore(snapshot?.selectedDelta);
  const finalScore = formatScore(snapshot?.selectedFinalScore, snapshot?.selectedFinalScore != null);
  const threshold = formatScore(snapshot?.threshold, snapshot?.threshold != null);
  const budget = formatAmount(snapshot?.budget);
  return (
    <section className="ma-replay__snap">
      <header className="ma-replay__snap-head">
        <h5>{title}</h5>
        {snapshot?.policyVersion ? <Tag>v{snapshot.policyVersion}</Tag> : null}
        {snapshot?.manualOverride ? <Tag variant="warn">手动指定</Tag> : null}
        {snapshot?.escalated ? <Tag variant="warn">已升档</Tag> : null}
        {snapshot?.fallbackUsed ? <Tag variant="warn">已兜底</Tag> : null}
      </header>
      {!snapshot ? (
        <p className="ma-replay__muted">无法还原：未返回该侧选型快照。</p>
      ) : (
        <>
          <div>
            {outcome === 'selected' ? (
              <span className="ma-replay__selected">{candidateLabel(snapshot.selected)}</span>
            ) : outcome === 'no_candidate' ? (
              <span className="ma-replay__no-candidate" role="status">
                <AlertTriangle size={13} aria-hidden="true" />
                <span>无可用候选：{snapshot.noCandidateReason}</span>
              </span>
            ) : (
              unknownSpan('未记录明确选中结果')
            )}
          </div>
          <dl className="ma-replay__snap-dl">
            <div>
              <dt>基分</dt>
              <dd>{baseScore ?? unknownSpan()}</dd>
            </div>
            <div>
              <dt>历史修正</dt>
              <dd>{delta ?? unknownSpan()}</dd>
            </div>
            <div>
              <dt>最终分</dt>
              <dd>{finalScore ?? unknownSpan()}</dd>
            </div>
            <div>
              <dt>质量门槛</dt>
              <dd>{threshold ?? unknownSpan()}</dd>
            </div>
            <div>
              <dt>单次预算</dt>
              <dd>{budget ?? unknownSpan()}</dd>
            </div>
            <div>
              <dt>相对成本</dt>
              <dd>{renderCost(snapshot.selectedCost)}</dd>
            </div>
          </dl>
          {!!(snapshot.decidedAt || snapshot.asOfMs) && (
            <p className="ma-replay__snap-foot">
              {[
                snapshot.decidedAt ? `决策 ${formatTime(snapshot.decidedAt)}` : '',
                snapshot.asOfMs ? `截止 ${formatTime(snapshot.asOfMs)}` : '',
              ].filter(Boolean).join(' · ')}
            </p>
          )}
          {snapshot.taskFactsSnapshot && (
            <p className="ma-replay__snap-foot">
              {[
                snapshot.taskFactsSnapshot.category,
                snapshot.taskFactsSnapshot.techStack?.join(' / '),
                snapshot.taskFactsSnapshot.difficulty && `难度 ${snapshot.taskFactsSnapshot.difficulty}`,
                snapshot.taskFactsSnapshot.importance && `重要性 ${snapshot.taskFactsSnapshot.importance}`,
                snapshot.taskFactsSnapshot.requiredCapabilities?.length
                  ? `要求能力 ${snapshot.taskFactsSnapshot.requiredCapabilities.join('、')}` : '',
              ].filter(Boolean).join(' · ')}
            </p>
          )}
          {snapshot.selectedCost && <p className="ma-replay__snap-foot">成本来源：{costTrace(snapshot.selectedCost)}</p>}
          {snapshot.reason && <p className="ma-replay__snap-foot">理由：{snapshot.reason}</p>}
        </>
      )}
    </section>
  );
}

function CandidateTable({ snapshot, label }: { snapshot?: SelectionDecisionSnapshot | null; label: string }) {
  const candidates: CandidateDecision[] = snapshot?.candidates ?? [];
  if (candidates.length === 0) {
    return (
      <p className="ma-replay__muted">
        {label}快照未包含候选明细，无法展开候选、门槛与排除原因。
      </p>
    );
  }
  const selectedKey = candidateKey(snapshot?.selected);
  return (
    <div className="ma-replay__cand-table">
      <div className="ma-sel-table-wrap">
        <table className="ma-sel-table">
          <thead>
            <tr>
              <th>候选档位</th>
              <th>可用性</th>
              <th className="ma-sel-num">基分</th>
              <th className="ma-sel-num">修正</th>
              <th className="ma-sel-num">最终分</th>
              <th className="ma-sel-num">门槛 / 预算</th>
              <th className="ma-sel-num">相对成本</th>
              <th className="ma-sel-center">排名</th>
              <th>缺项与说明</th>
            </tr>
          </thead>
          <tbody>
            {candidates.map((row) => {
              const key = candidateKey(row.candidate);
              const isSelected = selectedKey !== '' && key === selectedKey;
              const samples = row.correction?.samples;
              const baseScore = formatScore(row.baseScore, row.scoreKnown);
              const corrDelta = row.correction ? formatSignedScore(row.correction.delta) : null;
              const finalScore = formatScore(row.finalScore, row.scoreKnown && row.finalScore != null);
              const threshold = formatScore(row.threshold, row.threshold != null);
              const budget = formatAmount(row.budget);
              return (
                <tr
                  key={key || candidateLabel(row.candidate)}
                  className={isSelected ? 'ma-replay__cand-row-selected' : undefined}
                >
                  <th scope="row">
                    <div className="ma-replay__cand-name">{candidateLabel(row.candidate) || '未命名档位'}</div>
                    <div className="ma-sel-tags">
                      {isSelected && <Tag variant="ok">选中</Tag>}
                      {row.readiness && <Tag>{READINESS_LABELS[row.readiness] ?? row.readiness}</Tag>}
                      {!row.scoreKnown && <Tag variant="warn">缺分</Tag>}
                      {row.estimatedUsed && <Tag variant="warn">含估算</Tag>}
                    </div>
                  </th>
                  <td>
                    <div className="ma-sel-tags">
                      {row.eligible ? (
                        <Tag variant="ok">可用</Tag>
                      ) : (
                        <>
                          <Tag variant="err">已排除</Tag>
                          {(row.excludedReasons ?? []).map((code) => (
                            <Tag key={code} variant="err">{EXCLUSION_LABELS[code] ?? code}</Tag>
                          ))}
                        </>
                      )}
                    </div>
                  </td>
                  <td className="ma-sel-num">{baseScore ?? unknownSpan()}</td>
                  <td className="ma-sel-num">
                    <div>{corrDelta ?? unknownSpan('—')}</div>
                    {row.correction?.clamped && <div className="ma-replay__cand-sub">已限幅</div>}
                    {samples && !samples.sufficient && (
                      <div className="ma-replay__cand-sub">
                        低样本 {formatAmount(samples.effectiveSamples) ?? '未知'}
                      </div>
                    )}
                  </td>
                  <td className="ma-sel-num">{finalScore ?? unknownSpan()}</td>
                  <td className="ma-sel-num">
                    <span>{threshold ?? '—'}</span>
                    {' / '}
                    <span>{budget ?? '—'}</span>
                  </td>
                  <td className="ma-sel-num">{renderCost(row.cost)}</td>
                  <td className="ma-sel-center">{row.rank != null ? `#${row.rank}` : unknownSpan('—')}</td>
                  <td>
                    {row.missingMetrics && row.missingMetrics.length > 0 && (
                      <div className="ma-replay__cand-sub">缺项：{row.missingMetrics.map(key => METRIC_LABELS[key] ?? key).join('、')}</div>
                    )}
                    {row.dominatedBy && <div className="ma-replay__cand-sub">被 {row.dominatedBy} 支配</div>}
                    {row.exclusionDetails && row.exclusionDetails.length > 0 && (
                      <div className="ma-replay__cand-sub">{row.exclusionDetails.join('；')}</div>
                    )}
                    {row.metricSources && (
                      <div className="ma-replay__cand-sub">
                        {Object.entries(row.metricSources).map(([metric, source]) =>
                          `${METRIC_LABELS[metric] ?? metric} · ${SCORE_SOURCE_LABELS[source] ?? source}`
                        ).join('，')}
                      </div>
                    )}
                    {row.correction && (
                      <div className="ma-replay__cand-sub">
                        {row.correction.reason}
                        {samples && ` 有效样本 ${formatAmount(samples.effectiveSamples)} / 限幅 ±${samples.maxCorrection}`}
                        {!!row.correction.evidenceRunIds?.length && ` · 证据运行 ${row.correction.evidenceRunIds.join('、')}`}
                      </div>
                    )}
                    {row.reason && <div className="ma-replay__cand-sub">{row.reason}</div>}
                    {!row.missingMetrics?.length && !row.dominatedBy && !row.reason && !row.exclusionDetails?.length && !row.correction && !row.metricSources && (
                      unknownSpan('—')
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}

function ReplayItemDetail({ item, mode }: { item: SelectionReplayRPCItem; mode: ReplayMode }) {
  const tabs = useMemo(() => {
    if (effectiveRestoreStatus(item) === REPLAY_RESTORE_UNRESTORABLE) return [];
    if (mode === REPLAY_MODE_HISTORICAL) {
      const list: Array<{ id: SnapshotTab; label: string; snapshot?: SelectionDecisionSnapshot | null }> = [];
      if (item.autoRecommended) {
        list.push({ id: 'auto', label: '冻结自动推荐', snapshot: item.autoRecommended });
      }
      if (isManualItem(item) && item.proposed && (item.proposed.manualOverride || candidateKey(item.proposed.selected) === candidateKey(item.actualCandidate))) {
        list.push({ id: 'proposed', label: '实际手动选择', snapshot: item.proposed });
      } else if (item.baseline && !isManualItem(item)) {
        list.push({ id: 'baseline', label: '冻结实际快照', snapshot: item.baseline });
      }
      if (item.noLearning) {
        list.push({ id: 'no_learning', label: '关闭学习', snapshot: item.noLearning });
      }
      return list;
    }
    const list: Array<{ id: SnapshotTab; label: string; snapshot?: SelectionDecisionSnapshot | null }> = [
      { id: 'proposed', label: '对比策略', snapshot: item.proposed },
      { id: 'baseline', label: '基线策略', snapshot: item.baseline },
    ];
    if (item.noLearning) {
      list.push({ id: 'no_learning', label: '关闭学习', snapshot: item.noLearning });
    }
    return list;
  }, [item, mode]);

  const [view, setView] = useState<SnapshotTab>(tabs[0]?.id ?? 'proposed');
  const activeTab = tabs.find((tab) => tab.id === view) ?? tabs[0];
  const gaps = useMemo(() => evidenceGaps(activeTab?.snapshot), [activeTab?.snapshot]);
  const reason = diffReason(item, mode);
  const missingList = item.missingItems ?? [];
  const evidenceMissingList = (item.evidenceMissingItems ?? []).filter((code) => !missingList.includes(code));

  return (
    <div className="ma-replay__detail">
      <div className="ma-replay__detail-meta">
        <span>运行：<code>{item.runId}</code></span>
        {item.taskUid && <span>任务：<code>{item.taskUid}</code></span>}
        {(item.taskId || item.sliceId) && <span>编号：{item.taskId || item.sliceId}</span>}
        {item.listId && <span>清单：{item.listId}</span>}
        {item.category && <span>类别：{item.category}</span>}
        <span>
          实际来源：{SELECTION_MODE_LABELS[item.actualSelectionMode ?? ''] ?? (isManualItem(item) ? '手动指定' : '未知')}
        </span>
        <span>实际选择：{renderCandidateOrUnknown(item.actualCandidate)}</span>
        <span>实际成本：{renderCost(item.actualCost)}</span>
        {item.actualCost && <span>成本来源：{costTrace(item.actualCost)}</span>}
        {item.actualPolicyVersion ? <span>冻结策略：v{item.actualPolicyVersion}</span> : null}
        {!!item.actualDecidedAt && <span>实际决策：{formatTime(item.actualDecidedAt)}</span>}
        {!!item.actualAsOfMs && <span>实际截止：{formatTime(item.actualAsOfMs)}</span>}
        {item.evidenceCovered != null && <span>评价或修正证据：{item.evidenceCovered ? '已覆盖' : '未覆盖'}</span>}
        {item.actualDelivery !== undefined && (
          <span>交付：{DELIVERY_LABELS[item.actualDelivery ?? ''] ?? item.actualDelivery}</span>
        )}
        {item.actualGrade && <span>等级：{item.actualGrade}</span>}
      </div>

      <p
        className={
          reason.tone === 'err'
            ? 'ma-replay__diff-reason ma-replay__diff-reason--err'
            : reason.tone === 'warn'
              ? 'ma-replay__diff-reason ma-replay__diff-reason--warn'
              : 'ma-replay__diff-reason'
        }
      >
        {reason.tone === 'err'
          ? <AlertTriangle size={14} aria-hidden="true" />
          : <Info size={14} aria-hidden="true" />}
        <span>{reason.text}</span>
      </p>

      {(missingList.length > 0 || evidenceMissingList.length > 0) && (
        <div className="ma-sel-tags">
          {missingList.map((code) => (
            <Tag key={`m-${code}`} variant="err">缺失：{missingLabel(code)}</Tag>
          ))}
          {evidenceMissingList.map((code) => (
            <Tag key={`e-${code}`} variant="warn">证据缺失：{missingLabel(code)}</Tag>
          ))}
        </div>
      )}

      {tabs.length > 0 && (
        <>
          <div className="ma-replay__snap-grid">
            {tabs.map((tab) => (
              <SnapshotBlock key={tab.id} title={tab.label} snapshot={tab.snapshot} />
            ))}
          </div>

          <div className="ma-replay__cand-head">
            <div className="ma-sel-segmented" role="tablist" aria-label="候选明细口径">
              {tabs.map((tab) => (
                <button
                  key={tab.id}
                  type="button"
                  role="tab"
                  className="ma-sel-segmented__btn"
                  aria-selected={activeTab?.id === tab.id}
                  onClick={() => setView(tab.id)}
                >
                  {tab.label}
                </button>
              ))}
            </div>
            <div className="ma-sel-tags">
              {gaps.length === 0 ? (
                <Tag>选中项数据齐全</Tag>
              ) : (
                gaps.map((gap) => <Tag key={gap} variant="warn">{gap}</Tag>)
              )}
            </div>
          </div>

          {activeTab && <CandidateTable snapshot={activeTab.snapshot} label={activeTab.label} />}
        </>
      )}
    </div>
  );
}

export function SelectionReplay({ workspacePath, reloadToken = 0, className }: SelectionReplayProps) {
  const [mode, setMode] = useState<ReplayMode>(REPLAY_MODE_CURRENT_POLICY);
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

  const [applied, setApplied] = useState<ReplayQuery | null>(null);
  const [result, setResult] = useState<SelectionReplayRPCResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [executedAt, setExecutedAt] = useState<number | null>(null);
  const [expanded, setExpanded] = useState<string[]>([]);

  const queryRef = useRef(createSelectionQuery());
  const resetQuery = useCallback(() => {
    queryRef.current.cancel();
    setApplied(null);
    setResult(null);
    setLoading(false);
    setError('');
    setExpanded([]);
    setFilter('all');
  }, []);

  useEffect(() => {
    setWorkspace(workspacePath ?? '');
    resetQuery();
  }, [workspacePath, resetQuery]);

  useEffect(() => {
    if (!applied) return;
    setLoading(true);
    setResult(null);
    setExpanded([]);
    setError('');
    return queryRef.current.run(
      signal => selectionReplay(buildParams(applied), signal),
      res => {
        setResult(res);
        setExecutedAt(Date.now());
        setLoading(false);
      },
      err => {
        setLoading(false);
        setError('模拟查询失败：' + errorText(err));
      },
    );
  }, [applied, reloadToken]);

  // 加载已提交的策略版本列表供「当前重算」选择。
  useEffect(() => {
    const controller = new AbortController();
    setVersionsError('');
    void selectionPolicyList(controller.signal)
      .then((list) => {
        if (controller.signal.aborted) return;
        setVersions(list.versions);
      })
      .catch((err) => {
        if (controller.signal.aborted) return;
        setVersionsError(`策略版本列表加载失败：${errorText(err)}`);
      });
    return () => controller.abort();
  }, [reloadToken]);

  function commitQuery() {
    const asOf = parseAsOfInput(asOfInput);
    const runIds = parseRunIds(runIdsText);
    if (asOf.error || runIds.length > MAX_REPLAY_LIMIT || (runIdsText.trim() && !runIds.length)) {
      setError(asOf.error || '请填写有效运行编号，最多 ' + MAX_REPLAY_LIMIT + ' 个，或留空按范围取样。');
      return;
    }
    setFilter('all');
    setApplied({
      mode, workspace, category, runIds, limit: limitInput, offset: 0,
      baselineVersion: mode === REPLAY_MODE_CURRENT_POLICY ? baselineVersion : '',
      compareVersion: mode === REPLAY_MODE_CURRENT_POLICY ? compareVersion : '',
      asOfMs: asOf.ms,
    });
  }

  function handlePage(offset: number) {
    if (!applied || !result) return;
    // 翻页时锁定首次查询的截止时点和策略版本，避免跨页使用不同样本或策略。
    setApplied({
      ...applied,
      offset,
      asOfMs: result.effectiveAsOfMs || result.asOfMs || applied.asOfMs,
      baselineVersion: result.baselineVersion ? String(result.baselineVersion) : applied.baselineVersion,
      compareVersion: result.proposedVersion ? String(result.proposedVersion) : applied.compareVersion,
    });
  }

  const toggleExpanded = useCallback((runId: string) => {
    setExpanded((prev) => (prev.includes(runId) ? prev.filter((id) => id !== runId) : [...prev, runId]));
  }, []);

  const historical = mode === REPLAY_MODE_HISTORICAL;
  const items = useMemo(() => result?.items ?? [], [result]);
  const visibleItems = useMemo(
    () => items.filter((item) => matchFilter(item, filter, historical)),
    [items, filter, historical],
  );

  // 缺值统计与分布：没有已知成本时不把服务端默认 0 当作真实成本展示。
  const stats = useMemo(() => {
    let restorable = 0;
    let partial = 0;
    let unrestorable = 0;
    let manual = 0;
    let baselineKnownCost = 0;
    let proposedKnownCost = 0;
    let baselineNoCand = 0;
    let proposedNoCand = 0;
    for (const item of items) {
      const status = effectiveRestoreStatus(item);
      if (status === REPLAY_RESTORE_EXACT) restorable += 1;
      else if (status === REPLAY_RESTORE_PARTIAL) partial += 1;
      else unrestorable += 1;
      if (isManualItem(item)) manual += 1;
      if (hasKnownCost(item.baseline)) baselineKnownCost += 1;
      if (hasKnownCost(item.proposed)) proposedKnownCost += 1;
      if (item.baselineNoCandidate || selectionOutcome(item.baseline) === 'no_candidate') baselineNoCand += 1;
      if (item.proposedNoCandidate || selectionOutcome(item.proposed) === 'no_candidate') proposedNoCand += 1;
    }
    return {
      restorable: result?.restorableCount ?? restorable,
      partial: result?.partialCount ?? partial,
      unrestorable: result?.unrestorableCount ?? unrestorable,
      manual: result?.manualOverrideCount ?? manual,
      baselineNoCand: result?.baselineNoCandidateCount ?? baselineNoCand,
      proposedNoCand: result?.proposedNoCandidateCount ?? proposedNoCand,
      baselineKnownCost,
      proposedKnownCost,
    };
  }, [items, result]);

  const leftDist = useMemo(() => {
    if (historical) {
      return summarizeDistribution(
        items,
        (item) => item.autoRecommended?.selected,
        (item) => effectiveRestoreStatus(item) === REPLAY_RESTORE_UNRESTORABLE,
      );
    }
    return summarizeDistribution(
      items,
      (item) => item.baseline?.selected,
      (item) => effectiveRestoreStatus(item) === REPLAY_RESTORE_UNRESTORABLE,
    );
  }, [historical, items]);

  const rightDist = useMemo(() => {
    if (historical) {
      return summarizeDistribution(
        items,
        (item) => item.actualCandidate,
        () => false,
      );
    }
    return summarizeDistribution(
      items,
      (item) => item.proposed?.selected,
      (item) => effectiveRestoreStatus(item) === REPLAY_RESTORE_UNRESTORABLE,
    );
  }, [historical, items]);

  const versionLabel = (item: SelectionPolicyVersionItem) => {
    const name = item.policy.name ? ` · ${item.policy.name}` : '';
    return `v${item.version}${name}`;
  };

  const policyVersionSummary = historical
    ? result?.policyVersions?.map(v => 'v' + v).join('、') || '逐运行冻结版本'
    : result ? 'v' + result.baselineVersion + ' → v' + result.proposedVersion : '—';

  const offset = result?.offset ?? applied?.offset ?? 0;
  const limit = result?.limit || applied?.limit || limitInput;
  const pageStart = items.length > 0 ? offset + 1 : 0;
  const pageEnd = items.length > 0 ? offset + items.length : 0;
  const hasPrev = offset > 0;
  const hasNext = result && offset + limit < result.total;
  const colSpan = historical ? 7 : 9;

  const actualCostText = result && (result.actualCostKnownCount ?? 0) > 0
    ? formatAmount(result.actualCostTotal)
    : null;
  const proposedCostText = result && stats.proposedKnownCost > 0
    ? formatAmount(result.theoreticalCost)
    : null;
  const baselineCostText = result && stats.baselineKnownCost > 0
    ? formatAmount(result.baselineTheoreticalCost)
    : null;
  const deltaVsActual = formatSignedAmount(result?.theoreticalVsActualCostDelta);
  const deltaBaseVsActual = formatSignedAmount(result?.baselineVsActualCostDelta);

  const classes = ['ma-sel-view', className].filter(Boolean).join(' ');

  return (
    <section className={classes} aria-label="选型模拟对比">
      <form className="ma-sel-bar" onSubmit={event => {
        event.preventDefault();
        commitQuery();
      }}>
        <div className="ma-sel-bar__top">
          <div className="ma-sel-segmented" role="tablist" aria-label="模拟模式">
            {MODE_OPTIONS.map((option) => (
              <button
                key={option.id}
                type="button"
                role="tab"
                className="ma-sel-segmented__btn"
                aria-selected={mode === option.id}
                title={option.hint}
                onClick={() => {
                  if (mode !== option.id) {
                    resetQuery();
                    setMode(option.id);
                  }
                }}
              >
                {option.label}
              </button>
            ))}
          </div>

          <div className="ma-sel-bar__actions">
            <Tag variant="accent">只读</Tag>
            <Button
              variant="primary"
              size="sm"
              icon={<Play size={12} />}
              loading={loading}
              type="submit"
            >
              {historical ? '复现历史' : '运行模拟'}
            </Button>
          </div>
        </div>

        <div className="ma-sel-filters" aria-label="模拟范围、版本与时点" onChange={resetQuery}>
          <label className="ma-sel-field ma-sel-field--wide">
            <span>工作目录（留空为跨项目）</span>
            <input
              type="text"
              value={workspace}
              placeholder="全部工作目录"
              onChange={(event) => setWorkspace(event.target.value)}
            />
          </label>
          <label className="ma-sel-field">
            <span>任务类别</span>
            <input
              type="text"
              maxLength={SELECTION_QUERY_TEXT_MAX}
              value={category}
              placeholder="全部类别"
              onChange={(event) => setCategory(event.target.value)}
            />
          </label>
          <label className="ma-sel-field ma-sel-field--time">
            <span>取样时点（留空为当前）</span>
            <input
              type="datetime-local"
              value={asOfInput}
              onChange={(event) => setAsOfInput(event.target.value)}
            />
          </label>
          {mode === REPLAY_MODE_CURRENT_POLICY ? (
            <>
              <label className="ma-sel-field">
                <span>基线策略</span>
                <select value={baselineVersion} onChange={(event) => setBaselineVersion(event.target.value)}>
                  <option value="">最新已提交</option>
                  {versions.map((item) => (
                    <option key={item.version} value={String(item.version)}>{versionLabel(item)}</option>
                  ))}
                </select>
              </label>
              <label className="ma-sel-field">
                <span>对比策略</span>
                <select value={compareVersion} onChange={(event) => setCompareVersion(event.target.value)}>
                  <option value="">同基线</option>
                  {versions.map((item) => (
                    <option key={item.version} value={String(item.version)}>{versionLabel(item)}</option>
                  ))}
                </select>
              </label>
            </>
          ) : (
            <div className="ma-sel-field">
              <span>策略版本</span>
              <input type="text" disabled value="逐运行沿用冻结版本" />
            </div>
          )}
          <label className="ma-sel-field ma-sel-field--wide">
            <span>运行编号（最多 {MAX_REPLAY_LIMIT} 个）</span>
            <textarea
              rows={1}
              value={runIdsText}
              placeholder="逗号或换行分隔，留空按范围取样"
              onChange={(event) => setRunIdsText(event.target.value)}
            />
          </label>
          <label className="ma-sel-field ma-sel-field--narrow">
            <span>每页条数</span>
            <select
              value={String(limitInput)}
              onChange={(event) => setLimitInput(Number(event.target.value) || PAGE_SIZE_OPTIONS[0])}
            >
              {PAGE_SIZE_OPTIONS.map((size) => (
                <option key={size} value={String(size)}>{size} 条</option>
              ))}
            </select>
          </label>
        </div>
      </form>

      {versionsError !== '' && mode === REPLAY_MODE_CURRENT_POLICY && (
        <p className="ma-sel-notice ma-sel-notice--warn" role="status">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{versionsError}（留空仍可使用最新已提交版本。）</span>
        </p>
      )}
      {error !== '' && (
        <p className="ma-sel-notice ma-sel-notice--err" role="alert">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{error}</span>
        </p>
      )}

      {!applied && !error && (
        <p className="ma-sel-empty">
          {historical
            ? '选择取样范围和截止时点，按受理时冻结的策略复现自动推荐。'
            : '选择范围、策略版本和截止时点，比较基线、对比策略及关闭学习后的选型。'}
        </p>
      )}

      {loading && !result && (
        <p className="ma-sel-empty" role="status">
          正在执行{mode === REPLAY_MODE_HISTORICAL ? '历史复现' : '当前重算'}…
        </p>
      )}

      {result && result.total === 0 && (
        <p className="ma-sel-empty">取样范围内没有符合条件的历史运行。</p>
      )}

      {result && result.total > 0 && (
        <>
          <section className="ma-sel-panel" aria-label="模拟摘要">
            <div className="ma-replay__meta">
              <span>
                <strong>本页摘要 · {historical ? '历史复现' : '当前重算'}</strong>
              </span>
              <span>策略版本：{policyVersionSummary}</span>
              <span>
                取样截止：{(result.effectiveAsOfMs || result.asOfMs) ? formatTime(result.effectiveAsOfMs || result.asOfMs) : '未限定（当前）'}
              </span>
              <span>取样：{result.total} 条（本页 {items.length} 条）</span>
              <span>执行时间：{formatTime(executedAt ?? undefined)}</span>
            </div>

            <dl className="ma-replay__kpi-strip">
              <div className="ma-replay__kpi-item">
                <dt>精确还原</dt>
                <dd className={stats.restorable > 0 ? 'is-ok' : undefined}>{stats.restorable}</dd>
              </div>
              <div className="ma-replay__kpi-item">
                <dt>部分还原</dt>
                <dd className={stats.partial > 0 ? 'is-warn' : undefined}>{stats.partial}</dd>
              </div>
              <div className="ma-replay__kpi-item">
                <dt>无法还原</dt>
                <dd className={stats.unrestorable > 0 ? 'is-err' : undefined}>{stats.unrestorable}</dd>
              </div>
              <div className="ma-replay__kpi-item">
                <dt>手动指定</dt>
                <dd className={stats.manual > 0 ? 'is-warn' : undefined}>{stats.manual}</dd>
              </div>
              <div className="ma-replay__kpi-item">
                <dt>{historical ? '与自动推荐不同' : '已改选'}</dt>
                <dd className={result.changedCount > 0 ? 'is-warn' : undefined}>{result.changedCount}</dd>
              </div>
              {!historical && (
                <>
                  <div className="ma-replay__kpi-item">
                    <dt>关闭学习后改选</dt>
                    <dd>{result.noLearningChangedCount}</dd>
                  </div>
                  <div className="ma-replay__kpi-item">
                    <dt>无解（基线 / 对比）</dt>
                    <dd className={stats.baselineNoCand + stats.proposedNoCand > 0 ? 'is-err' : undefined}>
                      {stats.baselineNoCand} / {stats.proposedNoCand}
                    </dd>
                  </div>
                </>
              )}
              <div className="ma-replay__kpi-item">
                <dt>证据覆盖率</dt>
                <dd>
                  {formatPercent(result.evidenceCoverageRate, items.length > 0 && result.evidenceCoverageRate !== undefined)}
                  {result.missingEvidenceCount != null && result.missingEvidenceCount > 0 && (
                    <span className="ma-replay__kpi-sub"> 缺 {result.missingEvidenceCount}</span>
                  )}
                </dd>
              </div>
              <div className="ma-replay__kpi-item">
                <dt title="仅统计成本已知的实际运行，缺值不按零计入">实际成本合计</dt>
                <dd>
                  {actualCostText ?? unknownSpan()}
                  {(result.actualCostKnownCount ?? 0) > 0 && (
                    <span className="ma-replay__kpi-sub"> ({result.actualCostKnownCount} 条已知)</span>
                  )}
                </dd>
              </div>
              {!historical && (
                <>
                  <div className="ma-replay__kpi-item">
                    <dt title="差额只统计该策略与实际成本均已知的运行">基线理论成本</dt>
                    <dd>
                      {baselineCostText ?? unknownSpan()}
                      {deltaBaseVsActual !== null && <span className="ma-replay__kpi-sub"> 较实际 {deltaBaseVsActual}</span>}
                    </dd>
                  </div>
                  <div className="ma-replay__kpi-item">
                    <dt title="差额只统计该策略与实际成本均已知的运行">对比理论成本</dt>
                    <dd>
                      {proposedCostText ?? unknownSpan()}
                      {deltaVsActual !== null && <span className="ma-replay__kpi-sub"> 较实际 {deltaVsActual}</span>}
                    </dd>
                  </div>
                </>
              )}
            </dl>

            <details className="ma-replay__distribution">
              <summary>本页模型分配</summary>
              <div className="ma-replay__alloc-grid">
                <div className="ma-replay__alloc-col">
                  <div className="ma-replay__alloc-head">
                    <h5>{historical ? '冻结自动推荐分布' : '基线策略分配'}</h5>
                    <span className="ma-sel-unknown">
                      {historical
                        ? `已推荐 ${items.length - leftDist.none} 条`
                        : `覆盖 ${formatPercent(result.baselineCoverageRate, items.length > 0)}`}
                    </span>
                  </div>
                  {leftDist.rows.length === 0 ? (
                    <p className="ma-replay__muted">本页无可用选中记录。</p>
                  ) : (
                    <ul className="ma-replay__alloc-list">
                      {leftDist.rows.map((row) => (
                        <li key={row.key}>
                          <span className="ma-replay__alloc-name">{row.label}</span>
                          <span className="ma-replay__alloc-count">{row.count}</span>
                        </li>
                      ))}
                      {leftDist.none > 0 && (
                        <li>
                          <span className="ma-sel-unknown">无解 / 无法还原</span>
                          <span className="ma-replay__alloc-count">{leftDist.none}</span>
                        </li>
                      )}
                    </ul>
                  )}
                </div>

                <div className="ma-replay__alloc-col">
                  <div className="ma-replay__alloc-head">
                    <h5>{historical ? '实际选择分布' : '对比策略分配'}</h5>
                    <span className="ma-sel-unknown">
                      {historical
                        ? `手动 ${stats.manual} 条`
                        : `覆盖 ${formatPercent(result.coverageRate, items.length > 0)}`}
                    </span>
                  </div>
                  {rightDist.rows.length === 0 ? (
                    <p className="ma-replay__muted">本页无可用选中记录。</p>
                  ) : (
                    <ul className="ma-replay__alloc-list">
                      {rightDist.rows.map((row) => (
                        <li key={row.key}>
                          <span className="ma-replay__alloc-name">{row.label}</span>
                          <span className="ma-replay__alloc-count">{row.count}</span>
                        </li>
                      ))}
                      {rightDist.none > 0 && (
                        <li>
                          <span className="ma-sel-unknown">未知 / 无解</span>
                          <span className="ma-replay__alloc-count">{rightDist.none}</span>
                        </li>
                      )}
                    </ul>
                  )}
                </div>
              </div>
            </details>
          </section>

          <section className="ma-sel-panel" aria-label="逐条运行对比">
            <div className="ma-sel-panel__head">
              <div className="ma-sel-panel__title">
                <h4>逐条运行对比</h4>
                <span className="ma-sel-unknown">
                  第 {pageStart}–{pageEnd} 条 / 共 {result.total} 条
                </span>
              </div>
              <div className="ma-sel-panel__tools">
                <label className="ma-sel-field ma-sel-field--inline">
                  <span>本页筛选</span>
                  <select value={filter} onChange={(event) => setFilter(event.target.value as ItemFilter)}>
                    {FILTER_OPTIONS.filter(option => !historical || option.value !== 'no_learning').map((option) => (
                      <option key={option.value} value={option.value}>{option.label}</option>
                    ))}
                  </select>
                </label>
                <span className="ma-sel-pager">
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={!hasPrev || loading}
                    onClick={() => handlePage(Math.max(offset - limit, 0))}
                  >
                    上一页
                  </Button>
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={!hasNext || loading}
                    onClick={() => handlePage(offset + limit)}
                  >
                    下一页
                  </Button>
                </span>
              </div>
            </div>

            {visibleItems.length === 0 ? (
              <p className="ma-sel-empty">
                {items.length === 0
                  ? result.total > 0
                    ? '当前页运行缺少可还原的快照记录。'
                    : '取样范围内没有符合条件的历史运行。'
                  : '当前筛选条件下没有匹配的运行。'}
              </p>
            ) : (
              <div className="ma-sel-table-wrap">
                <table className="ma-sel-table">
                  <thead>
                    <tr>
                      <th aria-label="展开决策依据" />
                      <th>运行 / 任务</th>
                      <th>实际选择</th>
                      {historical ? (
                        <>
                          <th>冻结自动推荐</th>
                          <th className="ma-sel-num">推荐成本</th>
                          <th className="ma-sel-num">实际成本</th>
                        </>
                      ) : (
                        <>
                          <th>基线策略</th>
                          <th>对比策略</th>
                          <th>关闭学习</th>
                          <th className="ma-sel-num" title="对比减基线">成本 Δ</th>
                          <th className="ma-sel-num" title="对比减基线">最终分 Δ</th>
                        </>
                      )}
                      <th>还原与状态</th>
                    </tr>
                  </thead>
                  <tbody>
                    {visibleItems.map((item) => {
                      const open = expanded.includes(item.runId);
                      const status = effectiveRestoreStatus(item);
                      const tags = itemTags(item, mode);
                      const costDelta = status === REPLAY_RESTORE_UNRESTORABLE ? null : formatSignedAmount(item.costDelta);
                      const scoreDelta = status === REPLAY_RESTORE_UNRESTORABLE ? null : formatSignedScore(item.scoreDelta);
                      return (
                        <Fragment key={item.runId}>
                          <tr className={open ? 'is-open' : undefined}>
                            <td>
                              <button
                                type="button"
                                className="ma-replay__row-btn"
                                aria-expanded={open}
                                aria-label={open ? `收起 ${item.runId} 决策依据` : `展开 ${item.runId} 决策依据`}
                                onClick={() => toggleExpanded(item.runId)}
                              >
                                {open ? <ChevronDown size={13} aria-hidden="true" /> : <ChevronRight size={13} aria-hidden="true" />}
                              </button>
                            </td>
                            <td>
                              <div className="ma-replay__run-id">{item.runId}</div>
                              <div className="ma-replay__run-sub">
                                {[item.taskId || item.sliceId, item.listId, item.category].filter(Boolean).join(' · ') || '未记录任务信息'}
                              </div>
                            </td>
                            <td>
                              <div className="ma-replay__cand-cell">
                                {renderCandidateOrUnknown(item.actualCandidate)}
                                {isManualItem(item) && <span className="ma-sel-tags"><Tag variant="warn">手动指定</Tag></span>}
                              </div>
                            </td>
                            {historical ? (
                              <>
                                <td>
                                  <div className="ma-replay__cand-cell">
                                    {status === REPLAY_RESTORE_UNRESTORABLE
                                      ? unknownSpan('无法还原')
                                      : renderOutcome(item.autoRecommended)}
                                  </div>
                                </td>
                                <td className="ma-sel-num">{renderCost(item.autoRecommended?.selectedCost)}</td>
                                <td className="ma-sel-num">{renderCost(item.actualCost)}</td>
                              </>
                            ) : (
                              <>
                                <td>
                                  <div className="ma-replay__cand-cell">
                                    {status === REPLAY_RESTORE_UNRESTORABLE
                                      ? unknownSpan('无法还原')
                                      : renderOutcome(item.baseline, item.baselineNoCandidate)}
                                  </div>
                                </td>
                                <td>
                                  <div className="ma-replay__cand-cell">
                                    {status === REPLAY_RESTORE_UNRESTORABLE
                                      ? unknownSpan('无法还原')
                                      : renderOutcome(item.proposed, item.proposedNoCandidate)}
                                  </div>
                                </td>
                                <td>
                                  <div className="ma-replay__cand-cell">
                                    {status === REPLAY_RESTORE_UNRESTORABLE ? unknownSpan('无法还原') : renderOutcome(item.noLearning)}
                                  </div>
                                </td>
                                <td className="ma-sel-num">{costDelta ?? unknownSpan('—')}</td>
                                <td className="ma-sel-num">{scoreDelta ?? unknownSpan('—')}</td>
                              </>
                            )}
                            <td>
                              <div className="ma-sel-tags">
                                {tags.map((tag) => (
                                  <Tag key={tag.label} variant={tag.variant}>{tag.label}</Tag>
                                ))}
                              </div>
                            </td>
                          </tr>
                          {open && (
                            <tr className="ma-replay__detail-row">
                              <td colSpan={colSpan}>
                                <ReplayItemDetail item={item} mode={mode} />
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

            <div className="ma-sel-footer">
              <span className="ma-sel-trace">
                {historical
                  ? '自动推荐取自受理时冻结的快照，实际选择保留手动指定。'
                  : '差值为对比策略减基线策略。模拟结果仅供参考，不能代表实际交付质量。'}
              </span>
            </div>
          </section>
        </>
      )}
    </section>
  );
}

export default SelectionReplay;
