import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { errorText } from '../api/parse';
import {
  createSelectionQuery,
  executorsList,
  executorsTierSetReadiness,
  isTaskReviewEvaluated,
  selectionDecisionGet,
  selectionOutcome,
  selectionReplay,
  subscribeSelectionEvents,
  taskReselect,
  taskReviewSubmit,
  taskSubmitManual,
} from '../api/selection';
import {
  DISPATCH_STATUS_CANCELLED,
  DISPATCH_STATUS_DONE,
  DISPATCH_STATUS_FAILED,
  DISPATCH_STATUS_QUEUED,
  DISPATCH_STATUS_RUNNING,
  DISPATCH_STATUS_TIMEOUT,
  EXECUTOR_READINESS_DISABLED,
  EXECUTOR_READINESS_READY,
  EXECUTOR_READINESS_STOPPED,
  TOPIC_SELECTION_DECISION_CHANGED,
  TOPIC_SELECTION_POLICY_CHANGED,
  TOPIC_TASK_REVIEW_CHANGED,
  type DeliveryStatus,
  type ExecutorHostGroup,
  type JsonValue,
  type MetricScoreSource,
  type ModelCandidateKey,
  type RelativeCost,
  type RetryAction,
  type ReviewResponsibility,
  type SelectionArchiveItem,
  type SelectionArchiveRun,
  type SelectionDecisionDetail,
  type SelectionDecisionSnapshot,
  type SelectionMode,
  type SelectionReplayItem,
  type SelectionReplayRPCResult,
  type TaskReselectResult,
  type TaskReviewRecord,
} from '../api/types';
import {
  AlertTriangle,
  Button,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Cpu,
  Dialog,
  FileText,
  Input,
  Lock,
  RefreshCw,
  StatusGlyph,
  Tag,
  Unlock,
  XCircle,
  Zap,
  type StatusKind,
  type TagVariant,
} from '../components';

export interface SelectionDetailProps {
  /** 运行所属的工作目录；跨项目档案中可能与当前桌面窗口工作目录不同。 */
  workspacePath: string;
  runId: string;
  /** 当前桌面窗口绑定的工作目录，用于提示手动例外与重选的窗口归属要求。 */
  currentWorkspacePath?: string;
  archiveTask?: SelectionArchiveItem;
  archiveRun?: SelectionArchiveRun;
  /** 提交纠正、撤回、限制候选或重选成功后通知外层档案刷新。 */
  onChanged?: () => void;
  /** 重选或单次指定生成新运行后，通知外层定位到新运行。 */
  onSelectRun?: (runId: string) => void;
  onNotify?: (title: string, body: string) => void;
}

export const SELECTION_MODE_LABELS: Record<SelectionMode, string> = {
  auto: '自动选型',
  manual: '手动指定',
  legacy: '历史兼容',
};

export const DELIVERY_STATUS_LABELS: Record<DeliveryStatus, string> = {
  '': '未确认',
  done: '已完成交付',
  partial: '部分完成',
  blocked: '阻塞未完成',
  failed: '交付失败',
};

export const REVIEW_STATUS_LABELS: Record<string, string> = {
  unreviewed: '未评价',
  reviewed: '已评价',
  corrected: '用户已纠正',
  voided: '已撤回',
};

export const REVIEW_RESPONSIBILITY_LABELS: Record<ReviewResponsibility, string> = {
  model: '模型能力',
  spec: '需求或委派不清',
  rate_limit: '限流 / 额度受限',
  upstream: '上游服务异常',
  cancelled: '用户取消',
  timeout: '执行超时',
  tooling: '工具或环境故障',
  unknown: '原因未明',
};

export const REMEDIATION_LABELS: Record<string, string> = {
  none: '无补救',
  rework_same_tier: '同档返工',
  switch_channel: '换渠道重选',
  escalate_tier: '升档接力',
  return_spec: '退回澄清需求',
  manual_takeover: '人工接管',
  abort: '终止',
};

export const EXCLUSION_REASON_LABELS: Record<string, string> = {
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

const METRIC_SOURCE_LABELS: Record<MetricScoreSource, string> = {
  measured: '实测',
  user_given: '人工',
  folded: '折算',
  estimated: '估算',
  unknown: '未知',
  missing: '缺项',
};

const MAX_REVIEW_NOTES_LEN = 8000;

interface CatalogCandidateOption {
  key: string;
  executor: string;
  tierName: string;
  coord: string;
  modelFamily: string;
  modelId: string;
  version: string;
  reasoning: string;
  provider: string;
  accountId: string;
  readiness: string;
  cost?: RelativeCost;
}

function makeRequestKey(prefix: string): string {
  const ts = Date.now().toString(36);
  const rand = Math.random().toString(36).slice(2, 8);
  return `${prefix}-${ts}-${rand}`;
}

export function candidateIdentityKey(candidate?: ModelCandidateKey | null): string {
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

export function candidateTierKey(executor?: string, tierName?: string): string {
  return `${(executor ?? '').trim()}::${(tierName ?? '').trim()}`;
}

export function formatCandidateLabel(candidate?: ModelCandidateKey | null): string {
  if (!candidate) return '—';
  const head = [candidate.executor, candidate.tierName].filter(Boolean).join(' / ');
  const model = [candidate.modelId || candidate.modelFamily, candidate.version].filter(Boolean).join('@');
  const tail = [model, candidate.reasoning].filter(Boolean).join(' · ');
  if (head && tail) return `${head}（${tail}）`;
  return head || tail || candidate.coord || '—';
}

export function formatScoreValue(value?: number | null, known = true): string {
  if (!known || value == null || !Number.isFinite(value)) return '未知';
  return value.toFixed(2);
}

export function formatSignedScore(value?: number | null): string {
  if (value == null || !Number.isFinite(value)) return '—';
  const sign = value > 0 ? '+' : '';
  return `${sign}${value.toFixed(2)}`;
}

export function formatRelativeCost(cost?: RelativeCost | null): string {
  if (!cost || !cost.known || cost.amount == null || !Number.isFinite(cost.amount)) {
    return '未知';
  }
  const amount = cost.amount >= 10 ? cost.amount.toFixed(2) : cost.amount.toFixed(3).replace(/0+$/, '').replace(/\.$/, '');
  return cost.unit ? `${amount} ${cost.unit}` : amount;
}

export function formatTimestamp(ms?: number): string {
  if (!ms || !Number.isFinite(ms)) return '—';
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) return '—';
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

export function formatDuration(sec?: number): string {
  if (sec == null || !Number.isFinite(sec) || sec <= 0) return '—';
  const total = Math.round(sec);
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const pad = (n: number) => String(n).padStart(2, '0');
  return h > 0 ? `${h}:${pad(m)}:${pad(s)}` : `${pad(m)}:${pad(s)}`;
}

function parseCostJsonAmount(costJson?: JsonValue): { known: boolean; amount?: number; unit?: string } {
  if (typeof costJson === 'number' && Number.isFinite(costJson) && costJson > 0) {
    return { known: true, amount: costJson };
  }
  if (typeof costJson === 'object' && costJson !== null && !Array.isArray(costJson)) {
    const rec = costJson as Record<string, unknown>;
    if (rec.known === true && typeof rec.amount === 'number' && Number.isFinite(rec.amount)) {
      return { known: true, amount: rec.amount, unit: typeof rec.unit === 'string' ? rec.unit : undefined };
    }
    if (typeof rec.amount === 'number' && Number.isFinite(rec.amount) && rec.amount > 0 && rec.known !== false) {
      return { known: true, amount: rec.amount, unit: typeof rec.unit === 'string' ? rec.unit : undefined };
    }
  }
  return { known: false };
}

export function extractRunCost(run: SelectionArchiveRun): { known: boolean; amount?: number; unit?: string } {
  const decisions = run.decisions ?? [];
  for (const decision of decisions) {
    const cost = decision.snapshot?.selectedCost;
    if (cost?.known && cost.amount != null && Number.isFinite(cost.amount)) {
      return { known: true, amount: cost.amount, unit: cost.unit };
    }
    const parsed = parseCostJsonAmount(decision.costJson);
    if (parsed.known) return parsed;
  }
  return { known: false };
}

export function runStatusMeta(status?: string): { label: string; kind: StatusKind; variant: TagVariant } {
  switch (status) {
    case DISPATCH_STATUS_RUNNING:
      return { label: '运行中', kind: 'running', variant: 'accent' };
    case DISPATCH_STATUS_QUEUED:
      return { label: '排队中', kind: 'waiting', variant: 'warn' };
    case DISPATCH_STATUS_DONE:
      return { label: '已结束', kind: 'done', variant: 'ok' };
    case DISPATCH_STATUS_FAILED:
      return { label: '执行失败', kind: 'failed', variant: 'err' };
    case DISPATCH_STATUS_TIMEOUT:
      return { label: '空闲超时', kind: 'waiting', variant: 'warn' };
    case DISPATCH_STATUS_CANCELLED:
      return { label: '已取消', kind: 'paused', variant: 'neutral' };
    default:
      return { label: status || '状态未知', kind: 'todo', variant: 'neutral' };
  }
}

export function reviewBadgeMeta(review?: TaskReviewRecord | null): { label: string; variant: TagVariant } {
  if (!review) return { label: '未评价', variant: 'neutral' };
  if (review.voided || review.reviewStatus === 'voided') {
    return { label: '已撤回', variant: 'warn' };
  }
  const statusLabel = REVIEW_STATUS_LABELS[review.reviewStatus ?? ''] ?? '已评价';
  const grade = review.grade ? ` · ${review.grade}` : '';
  if (review.grade === 'A' || review.grade === 'B') return { label: `${statusLabel}${grade}`, variant: 'ok' };
  if (review.grade === 'C') return { label: `${statusLabel}${grade}`, variant: 'warn' };
  if (review.grade === 'D' || review.grade === 'E') return { label: `${statusLabel}${grade}`, variant: 'err' };
  if (review.grade === 'N') return { label: `${statusLabel} · N 不计样本`, variant: 'neutral' };
  return { label: statusLabel, variant: 'accent' };
}

function readinessMeta(readiness?: string): { label: string; variant: TagVariant } {
  switch (readiness) {
    case EXECUTOR_READINESS_READY:
      return { label: '就绪', variant: 'ok' };
    case EXECUTOR_READINESS_DISABLED:
      return { label: '已禁用', variant: 'neutral' };
    case EXECUTOR_READINESS_STOPPED:
      return { label: '已停用', variant: 'warn' };
    default:
      return { label: readiness || '未知', variant: 'neutral' };
  }
}

function sameWorkspaceNormalized(a?: string, b?: string): boolean {
  if (!a || !b) return false;
  const norm = (s: string) => s.trim().replace(/[\\/]+/g, '\\').replace(/\\+$/, '').toLowerCase();
  return norm(a) === norm(b);
}

function sameSelected(a?: ModelCandidateKey | null, b?: ModelCandidateKey | null): boolean {
  if (!a && !b) return true;
  if (!a || !b) return false;
  if (a.executor || b.executor || a.tierName || b.tierName) {
    return (
      (a.executor ?? '') === (b.executor ?? '') &&
      (a.tierName ?? '') === (b.tierName ?? '') &&
      (a.provider ?? '') === (b.provider ?? '') &&
      (a.accountId ?? '') === (b.accountId ?? '') &&
      (a.modelId ?? '') === (b.modelId ?? '') &&
      (a.version ?? '') === (b.version ?? '') &&
      (a.reasoning ?? '') === (b.reasoning ?? '')
    );
  }
  return (a.coord ?? '') === (b.coord ?? '');
}

function flattenCatalog(hosts: ExecutorHostGroup[]): CatalogCandidateOption[] {
  const out: CatalogCandidateOption[] = [];
  for (const host of hosts) {
    for (const tpl of host.templates) {
      for (const tier of tpl.tiers) {
        out.push({
          key: candidateTierKey(tpl.name, tier.tierName),
          executor: tpl.name,
          tierName: tier.tierName,
          coord: tier.coord,
          modelFamily: tier.modelFamily ?? '',
          modelId: tier.modelId ?? '',
          version: tier.version ?? '',
          reasoning: tier.reasoning ?? '',
          provider: tier.provider ?? '',
          accountId: tier.accountId ?? '',
          readiness: tier.readiness,
          cost: tier.relativeCost,
        });
      }
    }
  }
  return out;
}

interface SnapshotSummaryProps {
  title: string;
  badgeText: string;
  badgeVariant: TagVariant;
  snapshot?: SelectionDecisionSnapshot | null;
  frozen?: boolean;
  emptyHint: string;
  extraHeader?: ReactNode;
  deltaHighlight?: string;
}

function SnapshotSummaryCard({
  title,
  badgeText,
  badgeVariant,
  snapshot,
  frozen = true,
  emptyHint,
  extraHeader,
  deltaHighlight,
}: SnapshotSummaryProps) {
  const outcome = selectionOutcome(snapshot);
  return (
    <section className="ma-sel__card">
      <header className="ma-sel__card-head">
        <div className="ma-sel__card-title-row">
          <h4 className="ma-sel__card-title">{title}</h4>
          <Tag variant={badgeVariant}>{badgeText}</Tag>
        </div>
        {extraHeader}
      </header>
      {!frozen || !snapshot ? (
        <p className="ma-sel__muted">{emptyHint}</p>
      ) : (
        <>
          <div className="ma-sel__outcome">
            {outcome === 'selected' ? (
              <>
                <span className="ma-sel__selected-name">{formatCandidateLabel(snapshot.selected)}</span>
                <div className="ma-sel__inline-tags">
                  {snapshot.selectionMode && (
                    <Tag variant={snapshot.selectionMode === 'manual' ? 'warn' : 'accent'}>
                      {snapshot.authSource === 'main_agent' ? '主 Agent 指派' : SELECTION_MODE_LABELS[snapshot.selectionMode]}
                    </Tag>
                  )}
                  {snapshot.manualOverride && snapshot.authSource !== 'main_agent' && <Tag>用户指定</Tag>}
                  {snapshot.escalated && <Tag variant="warn">已升档</Tag>}
                  {snapshot.fallbackUsed && <Tag variant="warn">已兜底</Tag>}
                  {snapshot.policyVersion ? <Tag>策略 v{snapshot.policyVersion}</Tag> : null}
                </div>
              </>
            ) : outcome === 'no_candidate' ? (
              <div className="ma-sel__no-candidate" role="status">
                <AlertTriangle size={14} aria-hidden="true" />
                <span>无可用候选：{snapshot.noCandidateReason}</span>
              </div>
            ) : (
              <span className="ma-sel__muted">未记录明确选中结果</span>
            )}
          </div>
          <dl className="ma-sel__metrics">
            <div>
              <dt>基分</dt>
              <dd>{formatScoreValue(snapshot.selectedBaseScore, snapshot.selectedBaseScore != null)}</dd>
            </div>
            <div>
              <dt>历史修正</dt>
              <dd className={snapshot.selectedDelta ? 'ma-sel__delta' : undefined}>
                {formatSignedScore(snapshot.selectedDelta)}
              </dd>
            </div>
            <div>
              <dt>最终分</dt>
              <dd><strong>{formatScoreValue(snapshot.selectedFinalScore, snapshot.selectedFinalScore != null)}</strong></dd>
            </div>
            <div>
              <dt>质量门槛</dt>
              <dd>{formatScoreValue(snapshot.threshold, snapshot.threshold != null)}</dd>
            </div>
            <div>
              <dt>单次预算</dt>
              <dd>{formatScoreValue(snapshot.budget, snapshot.budget != null)}</dd>
            </div>
            <div>
              <dt>相对成本</dt>
              <dd>{formatRelativeCost(snapshot.selectedCost)}</dd>
            </div>
          </dl>
          {deltaHighlight && (
            <div className="ma-sel__delta-note" role="status">
              {deltaHighlight}
            </div>
          )}
          <div className="ma-sel__meta-line">
            {snapshot.decidedAt ? <span>决策时间：{formatTimestamp(snapshot.decidedAt)}</span> : null}
            {snapshot.asOfMs ? <span>取样截止：{formatTimestamp(snapshot.asOfMs)}</span> : null}
            {snapshot.authSource ? <span>鉴权来源：{snapshot.authSource}</span> : null}
            {snapshot.legacyCoord ? <span>旧坐标：{snapshot.legacyCoord}</span> : null}
          </div>
          {snapshot.reason && <p className="ma-sel__reason">依据：{snapshot.reason}</p>}
        </>
      )}
    </section>
  );
}

export function SelectionDetail({
  workspacePath,
  runId,
  currentWorkspacePath,
  archiveTask,
  archiveRun,
  onChanged,
  onSelectRun,
  onNotify,
}: SelectionDetailProps) {
  const [detail, setDetail] = useState<SelectionDecisionDetail | null>(null);
  const [detailLoading, setDetailLoading] = useState(true);
  const [detailError, setDetailError] = useState('');

  const [replayResult, setReplayResult] = useState<SelectionReplayRPCResult | null>(null);
  const [replayLoading, setReplayLoading] = useState(false);
  const [replayError, setReplayError] = useState('');

  const [catalog, setCatalog] = useState<CatalogCandidateOption[]>([]);
  const [candidateView, setCandidateView] = useState<'original' | 'preview'>('original');
  const [showPrompt, setShowPrompt] = useState(false);
  const [showReviewHistory, setShowReviewHistory] = useState(false);
  const [actionNotice, setActionNotice] = useState<{ kind: 'ok' | 'warn' | 'err'; text: string } | null>(null);

  // 弹窗状态
  const [reviewOpen, setReviewOpen] = useState(false);
  const [reviewDelivery, setReviewDelivery] = useState<DeliveryStatus>('done');
  const [reviewResponsibility, setReviewResponsibility] = useState<ReviewResponsibility>('model');
  const [reviewRemediation, setReviewRemediation] = useState<string>('none');
  const [reviewRounds, setReviewRounds] = useState('0');
  const [reviewFiles, setReviewFiles] = useState('0');
  const [reviewElapsed, setReviewElapsed] = useState('0');
  const [reviewSummary, setReviewSummary] = useState('');
  const [reviewNotes, setReviewNotes] = useState('');
  const [reviewSubmitting, setReviewSubmitting] = useState(false);

  const [voidOpen, setVoidOpen] = useState(false);
  const [voidReason, setVoidReason] = useState('');
  const [voidSubmitting, setVoidSubmitting] = useState(false);

  const [restrictOpen, setRestrictOpen] = useState(false);
  const [restrictTargetKey, setRestrictTargetKey] = useState('');
  const [restrictReadiness, setRestrictReadiness] = useState<string>(EXECUTOR_READINESS_DISABLED);
  const [restrictSubmitting, setRestrictSubmitting] = useState(false);

  const [manualOpen, setManualOpen] = useState(false);
  const [manualCandidateKey, setManualCandidateKey] = useState('');
  const [manualReason, setManualReason] = useState('');
  const [manualTitle, setManualTitle] = useState('');
  const [manualPrompt, setManualPrompt] = useState('');
  const [manualPromptFile, setManualPromptFile] = useState('');
  const [manualSubmitting, setManualSubmitting] = useState(false);

  const [reselectOpen, setReselectOpen] = useState(false);
  const [reselectAction, setReselectAction] = useState<string>('');
  const [reselectResponsibility, setReselectResponsibility] = useState<ReviewResponsibility>('unknown');
  const [reselectReason, setReselectReason] = useState('');
  const [reselectSummary, setReselectSummary] = useState('');
  const [reselectExtraPrompt, setReselectExtraPrompt] = useState('');
  const [reselectUseManual, setReselectUseManual] = useState(false);
  const [reselectCandidateKey, setReselectCandidateKey] = useState('');
  const [reselectManualReason, setReselectManualReason] = useState('');
  const [reselectSubmitting, setReselectSubmitting] = useState(false);

  const detailQueryRef = useRef(createSelectionQuery());
  const replayQueryRef = useRef(createSelectionQuery());
  const catalogQueryRef = useRef(createSelectionQuery());
  const mountedRef = useRef(true);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const loadDetail = useCallback(() => {
    if (!runId || !workspacePath) {
      setDetail(null);
      setDetailLoading(false);
      setDetailError('缺少工作目录或运行标识，无法读取决策详情。');
      return;
    }
    setDetailLoading(true);
    setDetailError('');
    detailQueryRef.current.run(
      (signal) => selectionDecisionGet({ workspacePath, runId }, signal),
      (result) => {
        setDetail(result);
        setDetailLoading(false);
        setDetailError('');
      },
      (err) => {
        setDetailLoading(false);
        setDetailError(`读取决策详情失败：${errorText(err)}`);
      },
    );
  }, [workspacePath, runId]);

  const loadPreview = useCallback(() => {
    if (!runId) {
      setReplayResult(null);
      return;
    }
    setReplayLoading(true);
    setReplayError('');
    replayQueryRef.current.run(
      (signal) => selectionReplay({ runIds: [runId], includeCandidates: true, limit: 1 }, signal),
      (result) => {
        setReplayResult(result);
        setReplayLoading(false);
        setReplayError('');
      },
      (err) => {
        setReplayLoading(false);
        setReplayError(`刷新最新策略预览失败：${errorText(err)}`);
      },
    );
  }, [runId]);

  const loadCatalog = useCallback(() => {
    catalogQueryRef.current.run(
      (signal) => executorsList({ signal }),
      (result) => {
        setCatalog(flattenCatalog(result.hosts ?? []));
      },
      () => {
        // 目录只用于辅助就绪状态和手动选择，失败时不阻断决策证据查看。
      },
    );
  }, []);

  const refreshAll = useCallback(() => {
    loadDetail();
    loadPreview();
    loadCatalog();
  }, [loadDetail, loadPreview, loadCatalog]);

  useEffect(() => {
    setCandidateView('original');
    setShowPrompt(false);
    setActionNotice(null);
    refreshAll();
    const detailQuery = detailQueryRef.current;
    const replayQuery = replayQueryRef.current;
    const catalogQuery = catalogQueryRef.current;
    return () => {
      detailQuery.cancel();
      replayQuery.cancel();
      catalogQuery.cancel();
    };
  }, [refreshAll]);

  useEffect(() => {
    return subscribeSelectionEvents((event) => {
      if (event.topic === TOPIC_SELECTION_POLICY_CHANGED) {
        loadPreview();
        return;
      }
      if (event.topic === TOPIC_TASK_REVIEW_CHANGED) {
        // 任何样本修订或撤回都可能改变当前影响预览；若是当前运行则同时刷新评价历史。
        loadPreview();
        if (event.data.runId === runId) {
          loadDetail();
        }
        return;
      }
      if (event.topic === TOPIC_SELECTION_DECISION_CHANGED && event.data.runId === runId) {
        loadDetail();
        loadPreview();
      }
    });
  }, [runId, loadDetail, loadPreview]);

  const catalogByTier = useMemo(() => {
    const map = new Map<string, CatalogCandidateOption>();
    for (const item of catalog) {
      map.set(item.key, item);
    }
    return map;
  }, [catalog]);

  const previewItem: SelectionReplayItem | undefined = useMemo(
    () => replayResult?.items.find((item) => item.runId === runId) ?? replayResult?.items[0],
    [replayResult, runId],
  );
  const previewSnapshot = previewItem?.proposed ?? previewItem?.baseline ?? null;
  const originalSnapshot = detail?.frozen ? detail.decision ?? null : null;

  const originalCandidates = useMemo(
    () => originalSnapshot?.candidates ?? [],
    [originalSnapshot],
  );
  const previewCandidates = useMemo(
    () => previewSnapshot?.candidates ?? [],
    [previewSnapshot],
  );

  const displayedCandidates = candidateView === 'preview' ? previewCandidates : originalCandidates;
  const displayedSelected = candidateView === 'preview' ? previewSnapshot?.selected : originalSnapshot?.selected;

  const deltaComparisonNote = useMemo(() => {
    if (!originalSnapshot || !previewSnapshot) return '';
    const origDelta = originalSnapshot.selectedDelta ?? 0;
    const nextDelta = previewSnapshot.selectedDelta ?? 0;
    const selectedDiff = !sameSelected(originalSnapshot.selected, previewSnapshot.selected);
    const deltaChanged = Math.abs(origDelta - nextDelta) > 1e-6;
    const parts: string[] = [];
    if (selectedDiff) {
      parts.push('按最新策略与有效样本会改选候选');
    } else {
      parts.push('按最新策略仍选中同一候选');
    }
    if (deltaChanged) {
      parts.push(`修正值变化：原决策保留 ${formatSignedScore(origDelta)} → 当前预览 ${formatSignedScore(nextDelta)}`);
    }
    if (previewItem?.notes === 'no_learning_diff') {
      parts.push('关闭历史学习将改变选择');
    }
    return parts.join('；');
  }, [originalSnapshot, previewSnapshot, previewItem]);

  const workspaceBoundMismatch = Boolean(
    currentWorkspacePath && workspacePath && !sameWorkspaceNormalized(currentWorkspacePath, workspacePath),
  );

  const currentReview = detail?.review;
  const canVoidReview = Boolean(currentReview && !currentReview.voided && currentReview.reviewStatus !== 'voided');

  const isRunActive = detail?.status === DISPATCH_STATUS_RUNNING || detail?.status === DISPATCH_STATUS_QUEUED;
  const isRunCancelled = detail?.status === DISPATCH_STATUS_CANCELLED;

  const openReviewDialog = () => {
    const rev = detail?.review;
    setReviewDelivery(rev?.deliveryStatus ?? (detail?.resultStatus === 'done' ? 'done' : detail?.resultStatus === 'partial' ? 'partial' : detail?.resultStatus === 'blocked' ? 'blocked' : ''));
    setReviewResponsibility(rev?.responsibility ?? 'model');
    setReviewRemediation(rev?.remediation ?? 'none');
    setReviewRounds('0');
    setReviewFiles('0');
    setReviewElapsed('0');
    setReviewSummary(rev?.summary ?? '');
    setReviewNotes(rev?.notes ?? '');
    setReviewOpen(true);
  };

  const handleReviewSubmit = async () => {
    if (reviewSummary.length > MAX_REVIEW_NOTES_LEN || reviewNotes.length > MAX_REVIEW_NOTES_LEN) {
      setActionNotice({ kind: 'err', text: `摘要或备注超过 ${MAX_REVIEW_NOTES_LEN} 字上限。` });
      return;
    }
    setReviewSubmitting(true);
    try {
      const rounds = Math.max(0, Number.parseInt(reviewRounds, 10) || 0);
      const files = Math.max(0, Number.parseInt(reviewFiles, 10) || 0);
      const elapsed = Math.max(0, Number.parseFloat(reviewElapsed) || 0);
      const saved = await taskReviewSubmit({
        workspacePath,
        runId,
        idempotencyKey: makeRequestKey('user-review'),
        reviewerKind: 'user',
        deliveryStatus: reviewDelivery,
        responsibility: reviewResponsibility,
        remediation: reviewRemediation,
        remediationRounds: rounds,
        remediationFilesChanged: files,
        remediationElapsedSec: elapsed,
        summary: reviewSummary.trim(),
        notes: reviewNotes.trim(),
        ...(currentReview?.reviewId ? { correctsReviewId: currentReview.reviewId } : {}),
      });
      if (!mountedRef.current) return;
      setReviewOpen(false);
      const msg = `已提交用户纠正（修订 v${saved.revision ?? 1}，等级 ${saved.grade ?? 'N'}），最新策略预览已刷新。`;
      setActionNotice({ kind: 'ok', text: msg });
      onNotify?.('已提交用户纠正', msg);
      refreshAll();
      onChanged?.();
    } catch (err) {
      if (mountedRef.current) {
        setActionNotice({ kind: 'err', text: `提交用户纠正失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setReviewSubmitting(false);
      }
    }
  };

  const handleVoidSubmit = async () => {
    if (!currentReview) return;
    setVoidSubmitting(true);
    try {
      await taskReviewSubmit({
        workspacePath,
        runId,
        idempotencyKey: makeRequestKey('user-void'),
        reviewerKind: 'user',
        correctsReviewId: currentReview.reviewId,
        void: true,
        voidReason: voidReason.trim() || '用户撤回样本',
      });
      if (!mountedRef.current) return;
      setVoidOpen(false);
      setVoidReason('');
      const msg = '已撤回该条评价样本，当前策略预览已恢复，原决策快照仍保留当时修正值。';
      setActionNotice({ kind: 'ok', text: msg });
      onNotify?.('已撤回评价样本', msg);
      refreshAll();
      onChanged?.();
    } catch (err) {
      if (mountedRef.current) {
        setActionNotice({ kind: 'err', text: `撤回评价失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setVoidSubmitting(false);
      }
    }
  };

  const openRestrictDialog = (executor?: string, tierName?: string) => {
    const key = executor && tierName ? candidateTierKey(executor, tierName) : (catalog[0]?.key ?? '');
    const current = catalogByTier.get(key);
    setRestrictTargetKey(key);
    setRestrictReadiness(
      current?.readiness === EXECUTOR_READINESS_READY
        ? EXECUTOR_READINESS_DISABLED
        : EXECUTOR_READINESS_READY,
    );
    setRestrictOpen(true);
  };

  const handleRestrictSubmit = async () => {
    const target = catalogByTier.get(restrictTargetKey);
    if (!target) {
      setActionNotice({ kind: 'err', text: '请选择要限制或恢复的目录档位。' });
      return;
    }
    setRestrictSubmitting(true);
    try {
      await executorsTierSetReadiness({
        templateName: target.executor,
        tierName: target.tierName,
        readiness: restrictReadiness,
      });
      if (!mountedRef.current) return;
      setRestrictOpen(false);
      const stateLabel = readinessMeta(restrictReadiness).label;
      const msg = `已将 ${target.executor} / ${target.tierName} 设为「${stateLabel}」，最新策略预览已更新。`;
      setActionNotice({ kind: 'ok', text: msg });
      onNotify?.('已更新候选限制', msg);
      refreshAll();
      onChanged?.();
    } catch (err) {
      if (mountedRef.current) {
        setActionNotice({ kind: 'err', text: `更新候选就绪状态失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setRestrictSubmitting(false);
      }
    }
  };

  const openManualDialog = (executor?: string, tierName?: string) => {
    const preferredKey = executor && tierName
      ? candidateTierKey(executor, tierName)
      : (originalSnapshot?.selected?.executor && originalSnapshot.selected.tierName
        ? candidateTierKey(originalSnapshot.selected.executor, originalSnapshot.selected.tierName)
        : (catalog.find((item) => item.readiness === EXECUTOR_READINESS_READY)?.key ?? catalog[0]?.key ?? ''));
    const fallbackPrompt = detail?.delegation?.prompt ?? archiveRun?.invocations?.[0]?.prompt ?? '';
    const fallbackFile = fallbackPrompt ? '' : (detail?.delegation?.promptFile ?? detail?.delegation?.detailFile ?? archiveRun?.invocations?.[0]?.sourcePath ?? '');
    setManualCandidateKey(preferredKey);
    setManualReason('');
    setManualTitle(archiveTask?.title || detail?.taskId || `手动指定 ${runId}`);
    setManualPrompt(fallbackPrompt);
    setManualPromptFile(fallbackFile);
    setManualOpen(true);
  };

  const handleManualSubmit = async () => {
    const target = catalogByTier.get(manualCandidateKey);
    if (!target) {
      setActionNotice({ kind: 'err', text: '请选择要单次指定的执行器档位。' });
      return;
    }
    const reason = manualReason.trim();
    if (!reason) {
      setActionNotice({ kind: 'err', text: '单次手动指定必须填写确认原因。' });
      return;
    }
    const prompt = manualPrompt.trim();
    const promptFile = prompt ? '' : manualPromptFile.trim();
    if (!prompt && !promptFile) {
      setActionNotice({ kind: 'err', text: '需要委派正文或提示词文件路径才能发起单次指定。' });
      return;
    }
    setManualSubmitting(true);
    try {
      const record = await taskSubmitManual({
        workspacePath,
        requestId: makeRequestKey('manual'),
        title: manualTitle.trim() || archiveTask?.title || runId,
        prompt,
        promptFile,
        tier: '',
        timeoutSec: 0,
        taskUid: detail?.taskUid || archiveTask?.taskUid,
        taskKind: detail?.taskKind ?? (archiveTask?.kind === 'standalone' ? 'standalone' : archiveTask?.listId ? 'list' : undefined),
        listId: archiveTask?.listId || undefined,
        taskId: detail?.taskId || archiveTask?.taskId || undefined,
        sliceId: detail?.taskId || archiveTask?.taskId || undefined,
        parentRunId: runId,
        facts: originalSnapshot?.taskFactsSnapshot,
        delegation: detail?.delegation,
        candidate: {
          executor: target.executor,
          tierName: target.tierName,
          provider: target.provider || undefined,
          accountId: target.accountId || undefined,
          modelFamily: target.modelFamily || undefined,
          modelId: target.modelId || undefined,
          version: target.version || undefined,
          reasoning: target.reasoning || undefined,
          coord: target.coord || undefined,
        },
        reason,
      });
      if (!mountedRef.current) return;
      setManualOpen(false);
      const msg = `已提交单次指定运行 ${record.runId}（${target.executor} / ${target.tierName}）。`;
      setActionNotice({ kind: 'ok', text: msg });
      onNotify?.('单次指定已受理', msg);
      refreshAll();
      onChanged?.();
      if (record.runId) {
        onSelectRun?.(record.runId);
      }
    } catch (err) {
      if (mountedRef.current) {
        setActionNotice({ kind: 'err', text: `单次指定失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setManualSubmitting(false);
      }
    }
  };

  const openReselectDialog = () => {
    setReselectAction('');
    setReselectResponsibility(currentReview?.responsibility ?? 'unknown');
    setReselectReason('');
    setReselectSummary('');
    setReselectExtraPrompt('');
    setReselectUseManual(false);
    setReselectCandidateKey(catalog.find((item) => item.readiness === EXECUTOR_READINESS_READY)?.key ?? catalog[0]?.key ?? '');
    setReselectManualReason('');
    setReselectOpen(true);
  };

  const handleReselectSubmit = async () => {
    let manualCandidate: ModelCandidateKey | undefined;
    let manualReasonText: string | undefined;
    if (reselectUseManual) {
      const target = catalogByTier.get(reselectCandidateKey);
      if (!target) {
        setActionNotice({ kind: 'err', text: '请选择手动指定的档位。' });
        return;
      }
      if (!reselectManualReason.trim()) {
        setActionNotice({ kind: 'err', text: '重选并手动指定档位时必须填写确认原因。' });
        return;
      }
      manualCandidate = {
        executor: target.executor,
        tierName: target.tierName,
        provider: target.provider || undefined,
        accountId: target.accountId || undefined,
        modelFamily: target.modelFamily || undefined,
        modelId: target.modelId || undefined,
        version: target.version || undefined,
        reasoning: target.reasoning || undefined,
        coord: target.coord || undefined,
      };
      manualReasonText = reselectManualReason.trim();
    }

    setReselectSubmitting(true);
    try {
      const result: TaskReselectResult = await taskReselect({
        workspacePath,
        parentRunId: runId,
        action: (reselectAction || undefined) as RetryAction | undefined,
        responsibility: reselectResponsibility,
        reason: reselectReason.trim() || undefined,
        summary: reselectSummary.trim() || undefined,
        extraPrompt: reselectExtraPrompt.trim() || undefined,
        requestId: makeRequestKey('reselect'),
        manualCandidate,
        manualReason: manualReasonText,
      });
      if (!mountedRef.current) return;
      setReselectOpen(false);
      if (result.stopped) {
        const stopMsg = `重选未发起新运行（${REMEDIATION_LABELS[result.action] ?? result.action}）：${result.stopReason || '已达到重试限制'}（累计尝试 ${result.counts.totalAttempts} 次）`;
        setActionNotice({ kind: 'warn', text: stopMsg });
        onNotify?.('重选已停止', stopMsg);
      } else if (result.retried && result.record?.runId) {
        const okMsg = `已发起重选运行 ${result.record.runId}（动作：${REMEDIATION_LABELS[result.action] ?? result.action}${result.reused ? '，复用既有接管' : ''}）。`;
        setActionNotice({ kind: 'ok', text: okMsg });
        onNotify?.('重选已受理', okMsg);
        onSelectRun?.(result.record.runId);
      } else {
        setActionNotice({ kind: 'warn', text: `重选返回动作：${REMEDIATION_LABELS[result.action] ?? result.action}` });
      }
      refreshAll();
      onChanged?.();
    } catch (err) {
      if (mountedRef.current) {
        setActionNotice({ kind: 'err', text: `重选失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setReselectSubmitting(false);
      }
    }
  };

  const statusMeta = runStatusMeta(detail?.status ?? archiveRun?.status);
  const effectiveReviewBadge = reviewBadgeMeta(currentReview);
  const delegationPrompt = detail?.delegation?.prompt ?? archiveRun?.invocations?.[0]?.prompt ?? '';
  const reviewHistory = detail?.reviewHistory ?? [];
  const taskFacts = originalSnapshot?.taskFactsSnapshot;

  return (
    <div className="ma-sel">
      <header className="ma-sel__header">
        <div className="ma-sel__head-main">
          <div className="ma-sel__run-title">
            <Cpu size={15} aria-hidden="true" />
            <h3>运行决策详情</h3>
            <code className="ma-sel__run-id">{runId}</code>
            <Tag variant={statusMeta.variant} icon={<StatusGlyph status={statusMeta.kind} spinning={statusMeta.kind === 'running'} />}>
              {statusMeta.label}
            </Tag>
            <Tag variant={effectiveReviewBadge.variant}>{effectiveReviewBadge.label}</Tag>
            {detail?.selectionMode && (
              <Tag variant={detail.selectionMode === 'manual' ? 'warn' : 'neutral'}>
                {SELECTION_MODE_LABELS[detail.selectionMode]}
              </Tag>
            )}
          </div>
          <div className="ma-sel__actions" role="toolbar" aria-label="决策与归因操作">
            <Button size="sm" variant="primary" onClick={openReviewDialog} disabled={detailLoading}>
              用户纠正 / 评价
            </Button>
            <Button size="sm" variant="danger-outline" onClick={() => setVoidOpen(true)} disabled={!canVoidReview}>
              撤回样本
            </Button>
            <Button size="sm" icon={<Zap size={13} />} onClick={() => openManualDialog()}>
              单次指定
            </Button>
            <Button size="sm" icon={<Lock size={13} />} onClick={() => openRestrictDialog()}>
              限制候选
            </Button>
            <Button
              size="sm"
              icon={<RefreshCw size={13} />}
              onClick={openReselectDialog}
              disabled={isRunActive || isRunCancelled}
              title={isRunActive ? '运行尚未结束，无法发起重选' : isRunCancelled ? '已取消的运行不自动重选' : '按原因发起返工、换渠道或升档重选'}
            >
              重选确认
            </Button>
            <Button size="sm" icon={<RefreshCw size={13} />} onClick={refreshAll} loading={detailLoading || replayLoading}>
              刷新
            </Button>
          </div>
        </div>
        {actionNotice && (
          <div className={`ma-sel__notice ma-sel__notice--${actionNotice.kind}`} role={actionNotice.kind === 'err' ? 'alert' : 'status'}>
            {actionNotice.kind === 'ok' ? <CheckCircle2 size={14} aria-hidden="true" /> : <AlertTriangle size={14} aria-hidden="true" />}
            <span>{actionNotice.text}</span>
          </div>
        )}
        {detailError && (
          <div className="ma-sel__notice ma-sel__notice--err" role="alert">
            <XCircle size={14} aria-hidden="true" />
            <span>{detailError}</span>
          </div>
        )}
      </header>

      {detailLoading && !detail ? (
        <div className="ma-sel__loading">正在加载决策快照与评价证据…</div>
      ) : (
        <>
          {/* 原始决策 vs 最新策略影响预览 */}
          <div className="ma-sel__compare">
            <SnapshotSummaryCard
              title="原始选择"
              badgeText={detail?.frozen ? '固化快照 · 不随纠正改写' : '历史兼容 · 无快照'}
              badgeVariant={detail?.frozen ? 'accent' : 'neutral'}
              snapshot={originalSnapshot}
              frozen={Boolean(detail?.frozen)}
              emptyHint="该运行属于历史兼容记录，未固化候选评分与修正快照。"
            />
            <SnapshotSummaryCard
              title="最新策略预览"
              badgeText={replayResult ? `只读模拟 · 策略 v${replayResult.proposedVersion}` : '只读模拟'}
              badgeVariant={
                originalSnapshot && previewSnapshot && !sameSelected(originalSnapshot.selected, previewSnapshot.selected)
                  ? 'warn'
                  : 'ok'
              }
              snapshot={previewSnapshot}
              frozen={!replayError && Boolean(previewSnapshot)}
              emptyHint={replayLoading ? '正在按最新策略与有效样本计算预览…' : replayError || '暂无可复算的策略预览。'}
              deltaHighlight={deltaComparisonNote}
              extraHeader={
                replayResult ? (
                  <span className="ma-sel__preview-meta">
                    覆盖率 {Math.round(replayResult.coverageRate * 100)}%
                  </span>
                ) : null
              }
            />
          </div>

          {/* 候选逐行明细 */}
          <section className="ma-sel__section" aria-label="候选评估明细">
            <div className="ma-sel__section-head">
              <div>
                <h4>候选评估明细</h4>
                <span className="ma-sel__section-sub">
                  {candidateView === 'original'
                    ? '展示本次运行固化时的硬条件、基分、历史修正、样本依据、门槛、预算与淘汰原因（历史不可变）'
                    : '展示按当前策略、当前就绪状态与当前有效样本复算的候选评估（只读预览）'}
                </span>
              </div>
              <div className="ma-sel__segmented" role="tablist" aria-label="切换候选快照来源">
                <button
                  type="button"
                  role="tab"
                  aria-selected={candidateView === 'original'}
                  onClick={() => setCandidateView('original')}
                >
                  原始决策候选 <strong>{originalCandidates.length}</strong>
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={candidateView === 'preview'}
                  onClick={() => setCandidateView('preview')}
                >
                  最新策略预览 <strong>{previewCandidates.length}</strong>
                </button>
              </div>
            </div>

            {displayedCandidates.length === 0 ? (
              <div className="ma-sel__empty-box">
                {candidateView === 'original'
                  ? '原始记录未包含候选明细（可能为历史兼容运行）。可切换至「最新策略预览」查看当前候选评估。'
                  : replayLoading
                    ? '正在加载最新策略候选预览…'
                    : '最新策略预览暂无候选明细。'}
              </div>
            ) : (
              <div className="ma-sel__table-wrap">
                <table className="ma-sel__table">
                  <thead>
                    <tr>
                      <th>候选档位</th>
                      <th>硬条件 / 状态</th>
                      <th className="ma-sel__num">基分</th>
                      <th className="ma-sel__num">修正 / 最终分</th>
                      <th>样本依据</th>
                      <th className="ma-sel__num">门槛 / 预算 / 成本</th>
                      <th>淘汰原因与说明</th>
                      <th>操作</th>
                    </tr>
                  </thead>
                  <tbody>
                    {displayedCandidates.map((row, idx) => {
                      const isChosen = sameSelected(row.candidate, displayedSelected);
                      const tierKey = candidateTierKey(row.candidate.executor, row.candidate.tierName);
                      const live = catalogByTier.get(tierKey);
                      const snapReadiness = readinessMeta(row.readiness);
                      const liveReadiness = live ? readinessMeta(live.readiness) : null;
                      const samples = row.correction?.samples;
                      const rowKey = `${candidateIdentityKey(row.candidate) || 'cand'}-${idx}`;
                      return (
                        <tr
                          key={rowKey}
                          className={[
                            isChosen ? 'ma-sel__cand--selected' : '',
                            !row.eligible ? 'ma-sel__cand--excluded' : '',
                          ].filter(Boolean).join(' ')}
                        >
                          <td>
                            <div className="ma-sel__cand-title">
                              {row.rank ? <span className="ma-sel__rank">#{row.rank}</span> : null}
                              <strong>{row.candidate.executor || '—'} / {row.candidate.tierName || '—'}</strong>
                              {isChosen && <Tag variant="ok">已选中</Tag>}
                            </div>
                            <div className="ma-sel__cand-sub">
                              {[
                                row.candidate.modelFamily,
                                row.candidate.modelId,
                                row.candidate.version ? `v:${row.candidate.version}` : '',
                                row.candidate.reasoning,
                              ].filter(Boolean).join(' · ') || row.candidate.coord || '—'}
                            </div>
                            {(row.candidate.provider || row.candidate.accountId) && (
                              <div className="ma-sel__cand-sub">
                                {[row.candidate.provider, row.candidate.accountId].filter(Boolean).join(' / ')}
                              </div>
                            )}
                          </td>
                          <td>
                            <div className="ma-sel__inline-tags">
                              <Tag variant={row.eligible ? 'ok' : 'err'}>
                                {row.eligible ? '硬条件通过' : '已淘汰'}
                              </Tag>
                              <Tag variant={snapReadiness.variant}>{snapReadiness.label}</Tag>
                              {liveReadiness && live?.readiness !== row.readiness && (
                                <Tag variant={liveReadiness.variant}>现：{liveReadiness.label}</Tag>
                              )}
                            </div>
                            {row.estimatedUsed && <div className="ma-sel__cand-sub">含估算评分</div>}
                            {row.missingMetrics && row.missingMetrics.length > 0 && (
                              <div className="ma-sel__cand-sub">缺项：{row.missingMetrics.join('、')}</div>
                            )}
                          </td>
                          <td className="ma-sel__num">
                            <div className="ma-sel__mono">{formatScoreValue(row.baseScore, row.scoreKnown)}</div>
                            {row.metricSources && Object.keys(row.metricSources).length > 0 && (
                              <div className="ma-sel__cand-sub">
                                {Object.entries(row.metricSources)
                                  .slice(0, 3)
                                  .map(([k, src]) => `${k}:${METRIC_SOURCE_LABELS[src] ?? src}`)
                                  .join(' ')}
                              </div>
                            )}
                          </td>
                          <td className="ma-sel__num">
                            <div className="ma-sel__mono ma-sel__delta">
                              {row.correction ? formatSignedScore(row.correction.delta) : '0.00'}
                            </div>
                            <div className="ma-sel__mono">
                              <strong>{formatScoreValue(row.finalScore, row.finalScore != null)}</strong>
                            </div>
                            <div className="ma-sel__inline-tags ma-sel__inline-tags--end">
                              {row.correction?.clamped && <Tag variant="warn">限幅</Tag>}
                              {row.correction?.decayApplied && <Tag>衰减</Tag>}
                            </div>
                          </td>
                          <td>
                            {samples ? (
                              <div className="ma-sel__samples">
                                <div>
                                  有效 <strong>{samples.effectiveSamples.toFixed(1)}</strong> / 原始 {samples.rawCount}（归因 {samples.attributedCount} · {samples.distinctTasks} 任务）
                                </div>
                                <div className="ma-sel__cand-sub">
                                  通过 {samples.passCount.toFixed(1)} · 部分 {samples.partialCount.toFixed(1)} · 失败 {samples.failCount.toFixed(1)} · 净通过 {Math.round(samples.netPassRatio * 100)}%
                                </div>
                                <div className="ma-sel__inline-tags">
                                  <Tag variant={samples.sufficient ? 'ok' : 'neutral'}>
                                    {samples.sufficient ? '样本充足' : '样本不足'}
                                  </Tag>
                                  {samples.bucketLabel && (
                                    <Tag>{samples.bucketLabel}（±{samples.maxCorrection}）</Tag>
                                  )}
                                </div>
                                {row.correction?.evidenceRunIds && row.correction.evidenceRunIds.length > 0 && (
                                  <div className="ma-sel__cand-sub" title={row.correction.evidenceRunIds.join(', ')}>
                                    依据运行：{row.correction.evidenceRunIds.slice(0, 3).join(', ')}
                                    {row.correction.evidenceRunIds.length > 3 ? ` 等 ${row.correction.evidenceRunIds.length} 次` : ''}
                                  </div>
                                )}
                                {row.correction?.reason && (
                                  <div className="ma-sel__cand-sub">{row.correction.reason}</div>
                                )}
                              </div>
                            ) : (
                              <span className="ma-sel__muted">无历史样本修正</span>
                            )}
                          </td>
                          <td className="ma-sel__num">
                            <div className="ma-sel__mono">
                              门槛 {formatScoreValue(row.threshold, row.threshold != null)}
                            </div>
                            <div className="ma-sel__mono">
                              预算 {formatScoreValue(row.budget, row.budget != null)}
                            </div>
                            <div className="ma-sel__cand-sub">
                              成本 {formatRelativeCost(row.cost)}
                              {row.valueRatio != null ? ` · 性价比 ${row.valueRatio.toFixed(2)}` : ''}
                            </div>
                          </td>
                          <td>
                            {row.excludedReasons && row.excludedReasons.length > 0 ? (
                              <div className="ma-sel__exclusions">
                                <div className="ma-sel__inline-tags">
                                  {row.excludedReasons.map((code) => (
                                    <Tag key={code} variant="err">
                                      {EXCLUSION_REASON_LABELS[code] ?? code}
                                    </Tag>
                                  ))}
                                </div>
                                {row.exclusionDetails && row.exclusionDetails.length > 0 && (
                                  <div className="ma-sel__cand-sub">{row.exclusionDetails.join('；')}</div>
                                )}
                              </div>
                            ) : row.dominatedBy ? (
                              <div className="ma-sel__cand-sub">被 {row.dominatedBy} 支配</div>
                            ) : (
                              <span className="ma-sel__muted">{row.reason || '合格候选'}</span>
                            )}
                          </td>
                          <td>
                            <div className="ma-sel__row-ops">
                              {row.candidate.executor && row.candidate.tierName && live && (
                                <Button
                                  size="sm"
                                  icon={live.readiness === EXECUTOR_READINESS_READY ? <Lock size={12} /> : <Unlock size={12} />}
                                  onClick={() => openRestrictDialog(row.candidate.executor, row.candidate.tierName)}
                                >
                                  {live.readiness === EXECUTOR_READINESS_READY ? '限制' : '恢复'}
                                </Button>
                              )}
                              {row.candidate.executor && row.candidate.tierName && (
                                <Button
                                  size="sm"
                                  onClick={() => openManualDialog(row.candidate.executor, row.candidate.tierName)}
                                >
                                  指定
                                </Button>
                              )}
                            </div>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            )}
          </section>

          {/* 验收评价与修订历史 */}
          <section className="ma-sel__section" aria-label="验收评价与归因">
            <div className="ma-sel__section-head">
              <div>
                <h4>验收评价与归因</h4>
                <span className="ma-sel__section-sub">
                  用户纠正与撤回均追加新修订版本，不覆盖历史记录，不改写原始选型快照
                </span>
              </div>
              {reviewHistory.length > 0 && (
                <Button
                  size="sm"
                  icon={showReviewHistory ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                  onClick={() => setShowReviewHistory((prev) => !prev)}
                >
                  修订历史 ({reviewHistory.length})
                </Button>
              )}
            </div>

            {!currentReview ? (
              <div className="ma-sel__empty-box">
                当前运行尚未评价（未评价不代表通过或失败）。可通过上方「用户纠正 / 评价」补充人工验收与归因。
              </div>
            ) : (
              <div className="ma-sel__review-card">
                <div className="ma-sel__inline-tags">
                  <Tag variant={effectiveReviewBadge.variant}>{effectiveReviewBadge.label}</Tag>
                  <Tag variant={currentReview.countsTowardSample && isTaskReviewEvaluated(currentReview) ? 'accent' : 'neutral'}>
                    {currentReview.countsTowardSample && isTaskReviewEvaluated(currentReview) ? '计入能力样本' : '不计入样本'}
                  </Tag>
                  <Tag>{DELIVERY_STATUS_LABELS[currentReview.deliveryStatus ?? ''] ?? (currentReview.deliveryStatus || '未确认')}</Tag>
                  <Tag>
                    归因：{REVIEW_RESPONSIBILITY_LABELS[currentReview.responsibility ?? 'unknown'] ?? currentReview.responsibility ?? '原因未明'}
                  </Tag>
                  {currentReview.remediation && (
                    <Tag>补救：{REMEDIATION_LABELS[currentReview.remediation] ?? currentReview.remediation}</Tag>
                  )}
                  <Tag>
                    {currentReview.reviewerKind === 'user' || currentReview.isUserCorrection ? '用户评价' : '主 Agent 评价'}
                    {currentReview.revision ? ` · v${currentReview.revision}` : ''}
                  </Tag>
                </div>
                {currentReview.voided && (
                  <div className="ma-sel__notice ma-sel__notice--warn" role="status">
                    <AlertTriangle size={14} aria-hidden="true" />
                    <span>该评价已撤回：{currentReview.voidReason || '用户撤回样本'}</span>
                  </div>
                )}
                {currentReview.summary && <p className="ma-sel__review-text"><strong>结论：</strong>{currentReview.summary}</p>}
                {currentReview.notes && <p className="ma-sel__review-text">{currentReview.notes}</p>}
                {currentReview.criteria && currentReview.criteria.length > 0 && (
                  <ul className="ma-sel__criteria">
                    {currentReview.criteria.map((item, index) => (
                      <li key={`${item.criterion}-${index}`}>
                        <Tag variant={item.passed === true ? 'ok' : item.passed === false ? 'err' : 'neutral'}>
                          {item.passed === true ? '通过' : item.passed === false ? '未通过' : '未验证'}
                        </Tag>
                        <span className="ma-sel__criteria-text">{item.criterion}</span>
                        {item.evidence && <span className="ma-sel__cand-sub">证据：{item.evidence}</span>}
                        {item.note && <span className="ma-sel__cand-sub">说明：{item.note}</span>}
                      </li>
                    ))}
                  </ul>
                )}
                {currentReview.evidence && (
                  <div className="ma-sel__evidence">
                    <div className="ma-sel__inline-tags">
                      {currentReview.evidence.buildPassed != null && (
                        <Tag variant={currentReview.evidence.buildPassed ? 'ok' : 'err'}>
                          构建{currentReview.evidence.buildPassed ? '通过' : '失败'}
                        </Tag>
                      )}
                      {currentReview.evidence.testsPassed != null && (
                        <Tag variant={currentReview.evidence.testsPassed ? 'ok' : 'err'}>
                          测试{currentReview.evidence.testsPassed ? '通过' : '失败'}
                        </Tag>
                      )}
                      {currentReview.evidence.exitCode != null && (
                        <Tag>退出码 {currentReview.evidence.exitCode}</Tag>
                      )}
                      {currentReview.evidence.elapsedSec != null && (
                        <Tag icon={<Clock size={12} />}>{formatDuration(currentReview.evidence.elapsedSec)}</Tag>
                      )}
                    </div>
                    {currentReview.evidence.verifyCommands && currentReview.evidence.verifyCommands.length > 0 && (
                      <ul className="ma-sel__cmd-list">
                        {currentReview.evidence.verifyCommands.map((cmd, idx) => (
                          <li key={`${cmd.cmd}-${idx}`}>
                            <code>{cmd.cmd}</code>
                            {cmd.exitCode != null && (
                              <Tag variant={cmd.exitCode === 0 ? 'ok' : 'err'}>退出码 {cmd.exitCode}</Tag>
                            )}
                            {cmd.summary && <span className="ma-sel__cand-sub">{cmd.summary}</span>}
                          </li>
                        ))}
                      </ul>
                    )}
                  </div>
                )}
              </div>
            )}

            {showReviewHistory && reviewHistory.length > 0 && (
              <div className="ma-sel__history">
                <h5>评价修订历史（按版本保留，只追加不改写）</h5>
                <ul className="ma-sel__history-list">
                  {reviewHistory.map((item, idx) => {
                    const badge = reviewBadgeMeta(item);
                    return (
                      <li key={item.reviewId || `${item.runId}-rev-${item.revision ?? idx}`}>
                        <span className="ma-sel__mono">v{item.revision ?? idx + 1}</span>
                        <Tag variant={badge.variant}>{badge.label}</Tag>
                        <span>
                          {REVIEW_RESPONSIBILITY_LABELS[item.responsibility ?? 'unknown'] ?? item.responsibility ?? '原因未明'}
                        </span>
                        <span>{item.reviewerKind === 'user' || item.isUserCorrection ? '用户' : '主 Agent'}</span>
                        {item.voidReason && <span className="ma-sel__cand-sub">撤回原因：{item.voidReason}</span>}
                        {item.summary && <span className="ma-sel__cand-sub">{item.summary}</span>}
                        <span className="ma-sel__history-time">
                          {formatTimestamp(item.createdAt)}
                          {item.supersededAt ? ` · 已取代于 ${formatTimestamp(item.supersededAt)}` : ' · 当前有效'}
                        </span>
                      </li>
                    );
                  })}
                </ul>
              </div>
            )}
          </section>

          {/* 任务特征与委派快照 */}
          <section className="ma-sel__section" aria-label="委派与任务特征快照">
            <div className="ma-sel__section-head">
              <h4>委派快照与任务特征</h4>
              {delegationPrompt && (
                <Button
                  size="sm"
                  icon={showPrompt ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                  onClick={() => setShowPrompt((prev) => !prev)}
                >
                  {showPrompt ? '收起委派正文' : '展开委派正文'}
                </Button>
              )}
            </div>
            <dl className="ma-sel__kv">
              <dt>工作目录</dt>
              <dd><code>{detail?.workspacePath || workspacePath || '—'}</code></dd>
              {detail?.delegation?.listTitle && (
                <>
                  <dt>所属清单</dt>
                  <dd>{detail.delegation.listTitle} {detail.delegation.listFile ? <code>{detail.delegation.listFile}</code> : null}</dd>
                </>
              )}
              {detail?.delegation?.detailFile && (
                <>
                  <dt>委派文件</dt>
                  <dd>
                    <code>{detail.delegation.detailFile}</code>
                    {detail.delegation.detailArchived && <Tag variant="neutral">已归档</Tag>}
                  </dd>
                </>
              )}
              {taskFacts && (
                <>
                  <dt>任务特征</dt>
                  <dd>
                    <div className="ma-sel__inline-tags">
                      {taskFacts.category && <Tag>类别：{taskFacts.category}</Tag>}
                      {taskFacts.difficulty && <Tag>难度：{taskFacts.difficulty}</Tag>}
                      {taskFacts.importance && <Tag>重要性：{taskFacts.importance}</Tag>}
                      {taskFacts.riskLevel && <Tag>风险：{taskFacts.riskLevel}</Tag>}
                      {taskFacts.granularity != null && <Tag>粒度 {taskFacts.granularity}</Tag>}
                      {taskFacts.scopeFileCount != null && <Tag>涉及 {taskFacts.scopeFileCount} 文件</Tag>}
                      {taskFacts.crossModule && <Tag variant="warn">跨模块</Tag>}
                      {taskFacts.hasReferenceImpl && <Tag variant="ok">有参照样例</Tag>}
                      {taskFacts.verificationMode && <Tag>验证：{taskFacts.verificationMode}</Tag>}
                    </div>
                  </dd>
                </>
              )}
              {(detail?.delegation?.techStack?.length || taskFacts?.techStack?.length) ? (
                <>
                  <dt>技术栈</dt>
                  <dd>{(detail?.delegation?.techStack ?? taskFacts?.techStack ?? []).join('、')}</dd>
                </>
              ) : null}
              {detail?.delegation?.filesScope && detail.delegation.filesScope.length > 0 && (
                <>
                  <dt>文件范围</dt>
                  <dd className="ma-sel__code-list">
                    {detail.delegation.filesScope.map((file) => <code key={file}>{file}</code>)}
                  </dd>
                </>
              )}
              {detail?.delegation?.acceptance && detail.delegation.acceptance.length > 0 && (
                <>
                  <dt>验收条件</dt>
                  <dd>
                    <ul className="ma-sel__plain-list">
                      {detail.delegation.acceptance.map((item, idx) => <li key={idx}>{item}</li>)}
                    </ul>
                  </dd>
                </>
              )}
              {archiveRun?.invocations && archiveRun.invocations.length > 0 && (
                <>
                  <dt>委派留档</dt>
                  <dd>
                    {archiveRun.invocations.map((inv, idx) => (
                      <div key={`${inv.requestId || 'inv'}-${idx}`} className="ma-sel__cand-sub">
                        <FileText size={12} aria-hidden="true" />{' '}
                        {inv.sourcePath || '内联提示词'} · {[inv.executor, inv.tier, inv.coord].filter(Boolean).join(' / ') || '—'} · {formatTimestamp(inv.recordedAt)}
                      </div>
                    ))}
                  </dd>
                </>
              )}
            </dl>
            {showPrompt && delegationPrompt && (
              <pre className="ma-sel__prompt-box">{delegationPrompt}</pre>
            )}
          </section>
        </>
      )}

      {/* 弹窗 1：用户纠正评价 */}
      <Dialog
        open={reviewOpen}
        title="用户纠正 / 提交验收评价"
        confirmLabel={reviewSubmitting ? '提交中…' : '提交纠正'}
        confirmDisabled={reviewSubmitting}
        onConfirm={() => void handleReviewSubmit()}
        onCancel={() => !reviewSubmitting && setReviewOpen(false)}
      >
        <div className="ma-sel__form">
          <p className="ma-sel__form-hint">
            用户纠正将追加新修订版本并生效，保留历史评价记录，不修改原始选型快照；提交后即时刷新最新策略预览。
          </p>
          <label className="ma-sel__field">
            <span>交付状态</span>
            <select value={reviewDelivery} onChange={(e) => setReviewDelivery(e.target.value as DeliveryStatus)}>
              {(Object.keys(DELIVERY_STATUS_LABELS) as DeliveryStatus[]).map((key) => (
                <option key={key || 'empty'} value={key}>{DELIVERY_STATUS_LABELS[key]}</option>
              ))}
            </select>
          </label>
          <label className="ma-sel__field">
            <span>责任归因</span>
            <select value={reviewResponsibility} onChange={(e) => setReviewResponsibility(e.target.value as ReviewResponsibility)}>
              {(Object.keys(REVIEW_RESPONSIBILITY_LABELS) as ReviewResponsibility[]).map((key) => (
                <option key={key} value={key}>{REVIEW_RESPONSIBILITY_LABELS[key]}</option>
              ))}
            </select>
          </label>
          <label className="ma-sel__field">
            <span>补救方式</span>
            <select value={reviewRemediation} onChange={(e) => setReviewRemediation(e.target.value)}>
              {Object.entries(REMEDIATION_LABELS).map(([key, label]) => (
                <option key={key} value={key}>{label}</option>
              ))}
            </select>
          </label>
          {reviewRemediation !== 'none' && (
            <div className="ma-sel__field-grid">
              <Input label="补救轮次" type="number" min={0} value={reviewRounds} onChange={(e) => setReviewRounds(e.target.value)} />
              <Input label="改文件数" type="number" min={0} value={reviewFiles} onChange={(e) => setReviewFiles(e.target.value)} />
              <Input label="补救秒数" type="number" min={0} step="0.1" value={reviewElapsed} onChange={(e) => setReviewElapsed(e.target.value)} />
            </div>
          )}
          <Input
            label="评价摘要"
            value={reviewSummary}
            maxLength={MAX_REVIEW_NOTES_LEN}
            placeholder="简述本次验收结论或纠正理由"
            onChange={(e) => setReviewSummary(e.target.value)}
          />
          <label className="ma-sel__field">
            <span>详细备注</span>
            <textarea
              rows={3}
              value={reviewNotes}
              maxLength={MAX_REVIEW_NOTES_LEN}
              placeholder="补充证据、问题定位或归因说明（可选）"
              onChange={(e) => setReviewNotes(e.target.value)}
            />
          </label>
        </div>
      </Dialog>

      {/* 弹窗 2：撤回评价样本 */}
      <Dialog
        open={voidOpen}
        title="撤回该条评价样本"
        confirmLabel={voidSubmitting ? '撤回中…' : '确认撤回'}
        confirmVariant="danger"
        confirmDisabled={voidSubmitting}
        onConfirm={() => void handleVoidSubmit()}
        onCancel={() => !voidSubmitting && setVoidOpen(false)}
      >
        <div className="ma-sel__form">
          <p className="ma-sel__form-hint">
            撤回后该条评价（{currentReview?.reviewId || '当前有效版本'}，等级 {currentReview?.grade || '—'}）不再计入后续能力样本。
            最新策略预览将恢复为不含该样本的结果，原决策快照仍保留当时修正值。
          </p>
          <Input
            label="撤回原因"
            value={voidReason}
            placeholder="例如：误判归因 / 外部环境波动"
            onChange={(e) => setVoidReason(e.target.value)}
          />
        </div>
      </Dialog>

      {/* 弹窗 3：限制或恢复候选 */}
      <Dialog
        open={restrictOpen}
        title="限制或恢复候选档位"
        confirmLabel={restrictSubmitting ? '保存中…' : '确认修改'}
        confirmDisabled={restrictSubmitting || !restrictTargetKey}
        onConfirm={() => void handleRestrictSubmit()}
        onCancel={() => !restrictSubmitting && setRestrictOpen(false)}
      >
        <div className="ma-sel__form">
          <p className="ma-sel__form-hint">
            修改目录档位的就绪状态仅影响后续自动选型与最新策略预览，不改写历史选型快照。
          </p>
          <label className="ma-sel__field">
            <span>目标档位</span>
            <select value={restrictTargetKey} onChange={(e) => setRestrictTargetKey(e.target.value)}>
              {catalog.length === 0 && <option value="">暂无可用目录档位</option>}
              {catalog.map((item) => (
                <option key={item.key} value={item.key}>
                  {item.executor} / {item.tierName}（现：{readinessMeta(item.readiness).label}）
                </option>
              ))}
            </select>
          </label>
          <label className="ma-sel__field">
            <span>目标状态</span>
            <select value={restrictReadiness} onChange={(e) => setRestrictReadiness(e.target.value)}>
              <option value={EXECUTOR_READINESS_DISABLED}>已禁用（不参与自动选型）</option>
              <option value={EXECUTOR_READINESS_STOPPED}>已停用（临时暂停参与）</option>
              <option value={EXECUTOR_READINESS_READY}>就绪（恢复参与选型）</option>
            </select>
          </label>
        </div>
      </Dialog>

      {/* 弹窗 4：单次手动指定 */}
      <Dialog
        open={manualOpen}
        title="单次指定档位执行"
        confirmLabel={manualSubmitting ? '提交中…' : '确认单次指定'}
        confirmDisabled={manualSubmitting || !manualCandidateKey || !manualReason.trim()}
        onConfirm={() => void handleManualSubmit()}
        onCancel={() => !manualSubmitting && setManualOpen(false)}
      >
        <div className="ma-sel__form">
          <p className="ma-sel__form-hint">
            单次手动指定会由服务端留痕为人工例外，不改变策略配置，也不改写原运行决策快照。
          </p>
          {workspaceBoundMismatch && (
            <div className="ma-sel__notice ma-sel__notice--warn" role="status">
              <AlertTriangle size={14} aria-hidden="true" />
              <span>该任务归属其他项目目录，手动指定仅允许在已绑定对应工作区的桌面窗口提交。</span>
            </div>
          )}
          <label className="ma-sel__field">
            <span>指定档位</span>
            <select value={manualCandidateKey} onChange={(e) => setManualCandidateKey(e.target.value)}>
              {catalog.length === 0 && <option value="">暂无可用目录档位</option>}
              {catalog.map((item) => (
                <option key={item.key} value={item.key}>
                  {item.executor} / {item.tierName}
                  {item.modelId ? `（${item.modelId}${item.version ? `@${item.version}` : ''}）` : ''}
                  {` · ${readinessMeta(item.readiness).label}`}
                </option>
              ))}
            </select>
          </label>
          <Input
            label="确认原因"
            required
            value={manualReason}
            placeholder="请填写本次人工指定的原因（必填，服务端留痕）"
            onChange={(e) => setManualReason(e.target.value)}
          />
          <Input
            label="任务标题"
            value={manualTitle}
            onChange={(e) => setManualTitle(e.target.value)}
          />
          <label className="ma-sel__field">
            <span>委派正文（与提示词文件二选一）</span>
            <textarea
              rows={4}
              value={manualPrompt}
              placeholder="默认带入原运行的委派正文"
              onChange={(e) => setManualPrompt(e.target.value)}
            />
          </label>
          {!manualPrompt.trim() && (
            <Input
              label="提示词文件路径"
              value={manualPromptFile}
              placeholder="相对于任务工作区的委派详情文件路径"
              onChange={(e) => setManualPromptFile(e.target.value)}
            />
          )}
        </div>
      </Dialog>

      {/* 弹窗 5：重选确认 */}
      <Dialog
        open={reselectOpen}
        title="确认发起重选"
        confirmLabel={reselectSubmitting ? '执行中…' : '确认重选'}
        confirmDisabled={
          reselectSubmitting ||
          (reselectUseManual && (!reselectCandidateKey || !reselectManualReason.trim()))
        }
        onConfirm={() => void handleReselectSubmit()}
        onCancel={() => !reselectSubmitting && setReselectOpen(false)}
      >
        <div className="ma-sel__form">
          <p className="ma-sel__form-hint">
            针对终态运行 <code>{runId}</code> 按归因执行返工、换渠道或升档重选；服务端将校验重试上限与重复接管保护。
          </p>
          <label className="ma-sel__field">
            <span>重选动作</span>
            <select value={reselectAction} onChange={(e) => setReselectAction(e.target.value)}>
              <option value="">由服务端按原因自动判定</option>
              <option value="rework_same_tier">同档返工</option>
              <option value="switch_channel">换渠道重选</option>
              <option value="escalate_tier">升档接力</option>
              <option value="return_spec">退回澄清需求</option>
              <option value="manual_takeover">人工接管</option>
            </select>
          </label>
          <label className="ma-sel__field">
            <span>归因</span>
            <select value={reselectResponsibility} onChange={(e) => setReselectResponsibility(e.target.value as ReviewResponsibility)}>
              {(Object.keys(REVIEW_RESPONSIBILITY_LABELS) as ReviewResponsibility[]).map((key) => (
                <option key={key} value={key}>{REVIEW_RESPONSIBILITY_LABELS[key]}</option>
              ))}
            </select>
          </label>
          <Input
            label="重选原因"
            value={reselectReason}
            placeholder="例如：上游限流换渠道 / 局部验收未通过"
            onChange={(e) => setReselectReason(e.target.value)}
          />
          <Input
            label="交接摘要"
            value={reselectSummary}
            placeholder="说明已完成进度与待补项（可选）"
            onChange={(e) => setReselectSummary(e.target.value)}
          />
          <label className="ma-sel__field">
            <span>补充指令</span>
            <textarea
              rows={2}
              value={reselectExtraPrompt}
              placeholder="追加给下一次运行的补充说明（可选）"
              onChange={(e) => setReselectExtraPrompt(e.target.value)}
            />
          </label>
          <label className="ma-sel__checkbox">
            <input
              type="checkbox"
              checked={reselectUseManual}
              onChange={(e) => setReselectUseManual(e.target.checked)}
            />
            <span>本次重选同时手动指定档位（需当前窗口绑定该任务工作区）</span>
          </label>
          {reselectUseManual && (
            <>
              {workspaceBoundMismatch && (
                <div className="ma-sel__notice ma-sel__notice--warn" role="status">
                  <AlertTriangle size={14} aria-hidden="true" />
                  <span>该任务属于其他工作目录，手动指定将被服务端拒绝。</span>
                </div>
              )}
              <label className="ma-sel__field">
                <span>指定档位</span>
                <select value={reselectCandidateKey} onChange={(e) => setReselectCandidateKey(e.target.value)}>
                  {catalog.map((item) => (
                    <option key={item.key} value={item.key}>
                      {item.executor} / {item.tierName}（{readinessMeta(item.readiness).label}）
                    </option>
                  ))}
                </select>
              </label>
              <Input
                label="手动指定原因"
                required
                value={reselectManualReason}
                placeholder="请说明人工指定该档位的原因（必填）"
                onChange={(e) => setReselectManualReason(e.target.value)}
              />
            </>
          )}
        </div>
      </Dialog>
    </div>
  );
}
