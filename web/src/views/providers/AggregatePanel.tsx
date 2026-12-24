/**
 * 聚合路由面板（对照 JetHub AggregatePanel）：
 * - 模型卡片平铺，支持搜索（兼容 aggregate/ 前缀与归一化匹配），默认折叠；
 * - 模型头读取后端下发的 blocker，全部不能参与轮换时给醒目警示徽标与恢复提示；
 * - 候选三态门控（allowed / rejected / default_rejected），写入严格按四行表分表（写白名单不动拒绝表）；
 * - 未知/畸形 state 回落为不参与并显示「状态未知」，不冒充参与轮换；
 * - 到期优先模式提供「探测临期顺序」（页面可见时每 2 分钟自动刷新），逐条展示实测到期；
 * - 自定义顺序模式把候选分成「参与轮换（可拖拽，松手即保存）」与「未参与轮换」两段（已移除上下箭头）；
 * - 「移到…」菜单目标按名称升序，独立成新模型执行规范化与保留键/空键/超长/同名冲突校验，提交带 fromCanonicalId；
 * - 支持一键「拒绝非临期」、强制刷新（force: true 绕过 60 秒 TTL）、补丁与手工角标、规则说明折叠区与页脚说明。
 * RPC 契约对齐 internal/api/api.go 与 internal/daemon/providers.go。
 */
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { probeAggregateExpiry } from '../../api/client';
import { errorText, parseProbeExpiryResult } from '../../api/parse';
import {
  AGGREGATE_ORDER_EXPIRY,
  AGGREGATE_ORDER_MANUAL,
  BLOCKER_ALL_DEFAULT_REJECTED,
  BLOCKER_ALL_REJECTED,
  BLOCKER_MIXED,
  BLOCKER_NONE,
  CANDIDATE_STATE_ALLOWED,
  CANDIDATE_STATE_DEFAULT_REJECTED,
  CANDIDATE_STATE_REJECTED,
  EXPIRY_AT_NEVER,
  EXPIRY_AT_UNUSABLE,
  EXPIRY_STATUS_EXPIRING,
  EXPIRY_STATUS_NEVER,
  EXPIRY_STATUS_UNKNOWN,
  EXPIRY_STATUS_UNUSABLE,
  type AggregateCatalogItem,
  type AggregateExpiryCandidate,
  type AggregateUpdateParams,
  type CandidateState,
  type JsonValue,
  type ModelBlocker,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Layers,
  RefreshCw,
  Search,
  Tag,
  X,
  type TagVariant,
} from '../../components';

type Tone = TagVariant;

/** 到期优先模式下的自动重探间隔；页面不可见时跳过，避免后台持续打上游余额接口。 */
const EXPIRY_REPROBE_MS = 2 * 60 * 1000;

/** 网关目录里聚合逻辑模型的 ID 前缀。 */
const AGGREGATE_MODEL_PREFIX = 'aggregate/';

/** 与后端 canonical.go excludedAliases 对齐的保留别名，不可作为独立新模型键。 */
const EXCLUDED_MERGE_KEYS = new Set([
  'default-model',
  'fast-model',
  'balanced-model',
  'primary-model',
  'deep-model',
  'auto',
]);

/** 后端手工合并 target 长度上限（internal/daemon/providers.go）。 */
const MAX_MERGE_TARGET_LEN = 128;

/** 「手工」角标 title。 */
const MANUAL_MERGE_BADGE_TITLE = '由你手动合并到此模型，可在菜单中恢复自动';

/** 「补丁」角标 title。 */
const PATCH_BADGE_TITLE = '这条候选来自显式映射补丁（不是字面推导出来的）—— 规格要求对这种来源人工核查一次。';

/** 「移到…」确认前的风险提示。 */
const MANUAL_MERGE_RISK_TEXT = '提示：不同渠道的同名模型，上下文窗口 / 思考档位可能不同，合并后轮换到小窗口候选时可能受影响。';

type FlagTable = Record<string, Record<string, Record<string, boolean>>>;
type OrderTable = Record<string, string[]>;
type MergeTable = Record<string, Record<string, string>>;

/** 候选点击动作：按 JetHub 四行表分流，写白名单与写拒绝表严格隔离。 */
export type CandidateToggleAction =
  | { kind: 'clear_rejected'; canonicalId: string; provider: string; realId: string }
  | { kind: 'set_allowed'; canonicalId: string; provider: string; realId: string; allowed: boolean }
  | { kind: 'set_rejected'; canonicalId: string; provider: string; realId: string; rejected: true };

/** 聚合配置的工作副本；四张表与管理界面一一对应。 */
export interface AggregateDraft {
  orderMode: string;
  merges: MergeTable;
  allowed: FlagTable;
  rejections: FlagTable;
  order: OrderTable;
}

export interface AggregatePanelProps {
  loaded: boolean;
  loading: boolean;
  saving: boolean;
  rejectBusy?: boolean;
  error: string;
  notice?: string;
  draft: AggregateDraft | null;
  /** 聚合目录摘要（含后端 blocker 与候选三态），来自 providers.aggregate.get。 */
  catalogModels: readonly AggregateCatalogItem[];
  providerName: (provider: string) => string;
  providerAvailability: (provider: string, model: string) => { label: string; tone: Tone };
  onModeChange: (mode: string) => void;
  onCandidateAction: (action: CandidateToggleAction) => void;
  onDropCandidate: (
    modelKey: string,
    sourceKey: string,
    targetKey: string,
    position: 'before' | 'after',
    order: readonly string[],
  ) => void;
  onSetMerge: (provider: string, realId: string, target: string | null, fromCanonicalId: string) => void;
  onClearMerges: () => void;
  onRejectNonExpiring: () => void;
  onReloadCatalog: (force: boolean) => void;
  onDismissNotice?: () => void;
}

interface CandidateView {
  realName: string;
  free: boolean;
  price: number;
  priceKnown: boolean;
  /** 候选键，形如 <渠道标识>/<真实模型 ID>，与聚合引擎的顺序表键一致。 */
  key: string;
  provider: string;
  realId: string;
  /** 未知/畸形状态记为空串，渲染与轮换均按「不参与」处理。 */
  state: CandidateState | '';
  /** 后端目录里该候选所属渠道是否已接入临期折算。 */
  expiryWired: boolean;
  /** 后端目录里该候选所属渠道当前是否有可用账号。 */
  available: boolean;
  /** 候选归属来源：id / name / patch / user。 */
  via: string;
  /** 是否靠显式映射补丁归一。 */
  viaPatch: boolean;
  /** 是否为兜底渠道（恒排在所有非兜底候选之后）。 */
  fallback: boolean;
}

interface ModelView {
  key: string;
  name: string;
  blocker: ModelBlocker | '';
  candidates: CandidateView[];
}

interface ExpiryEntry {
  provider: string;
  realId: string;
  expiryAt: number;
  price: number;
  status: string;
  error: string;
}

interface ExpiryProbeState {
  loading: boolean;
  error: string;
  /** 上次探测完成时刻，Unix 毫秒；0 表示本次会话尚未探测。 */
  probedAt: number;
  entries: Record<string, ExpiryEntry>;
}

interface MoveMenuState {
  fromKey: string;
  provider: string;
  realId: string;
  via: string;
  top: number;
  left: number;
}

function candidateKeyOf(provider: string, realId: string): string {
  return `${provider}/${realId}`;
}

/**
 * 归一化候选门控三态：未知或畸形值一律返回空串（不参与），绝不冒充 allowed。
 */
export function candidateStateOf(value: unknown): CandidateState | '' {
  if (value === CANDIDATE_STATE_ALLOWED) {
    return CANDIDATE_STATE_ALLOWED;
  }
  if (value === CANDIDATE_STATE_REJECTED) {
    return CANDIDATE_STATE_REJECTED;
  }
  if (value === CANDIDATE_STATE_DEFAULT_REJECTED) {
    return CANDIDATE_STATE_DEFAULT_REJECTED;
  }
  return '';
}

/**
 * 门控四行表（对照 JetHub aggregate-panel-logic.js）：
 * - rejected → 参与：清该模型该渠道拒绝层（clear_rejected）
 * - default_rejected → 参与：写白名单 allowed=true
 * - allowed + expiryWired=true → 不参与：写拒绝表 rejected=true
 * - allowed + expiryWired=false → 不参与：写白名单 allowed=false（不得写拒绝表）
 * - 未知/畸形状态 → 按「当前未参与 ⇒ 手工打开」写白名单 allowed=true
 * 写白名单与写拒绝表严格隔离，互不修改对方表。
 */
export function candidateToggleAction(
  canonicalId: string,
  candidate: Pick<CandidateView, 'provider' | 'realId' | 'state' | 'expiryWired'>,
  resolvedState?: CandidateState | '',
): CandidateToggleAction {
  const state = resolvedState !== undefined ? resolvedState : candidate.state;
  if (state === CANDIDATE_STATE_REJECTED) {
    return {
      kind: 'clear_rejected',
      canonicalId,
      provider: candidate.provider,
      realId: candidate.realId,
    };
  }
  if (state === CANDIDATE_STATE_ALLOWED) {
    return candidate.expiryWired === false
      ? {
          kind: 'set_allowed',
          canonicalId,
          provider: candidate.provider,
          realId: candidate.realId,
          allowed: false,
        }
      : {
          kind: 'set_rejected',
          canonicalId,
          provider: candidate.provider,
          realId: candidate.realId,
          rejected: true,
        };
  }
  return {
    kind: 'set_allowed',
    canonicalId,
    provider: candidate.provider,
    realId: candidate.realId,
    allowed: true,
  };
}

/** 候选显示态（文案 / title / 按压态 / 色调），含 allowed + 未接入与未知状态特化。 */
export function describeCandidateState(
  candidate: Pick<CandidateView, 'state' | 'expiryWired'>,
): { label: string; title: string; pressed: boolean; tone: Tone } {
  switch (candidate.state) {
    case CANDIDATE_STATE_REJECTED:
      return {
        label: '已拒绝',
        title: '你拒绝了这个渠道参与该模型的轮换。点击恢复参与。',
        pressed: false,
        tone: 'err',
      };
    case CANDIDATE_STATE_DEFAULT_REJECTED:
      return {
        label: '无临期积分 · 未参与',
        title: '该渠道没有临期积分折算，默认不参与轮换。点击手工打开（打开后它会排在所有能算出临期的候选之后）。',
        pressed: false,
        tone: 'neutral',
      };
    case CANDIDATE_STATE_ALLOWED:
      if (candidate.expiryWired === false) {
        return {
          label: '参与（无临期信息）',
          title: '该渠道没有临期积分折算，但你已经手工打开它参与轮换。它没有临期值，故排在所有能算出临期的候选之后（手工模式下可拖动调整它在前面的位置）。',
          pressed: true,
          tone: 'ok',
        };
      }
      return {
        label: '参与轮换',
        title: '该渠道参与这个模型的轮换。点击可拒绝。',
        pressed: true,
        tone: 'ok',
      };
    default:
      return {
        label: '状态未知',
        title: '宿主返回的候选状态无法识别（可能是版本不匹配）。点击将按「手工打开」处理。',
        pressed: false,
        tone: 'warn',
      };
  }
}

/**
 * 虚拟模型 key 规范化（与 JetHub normalizeAggregateKey 及后端 canonical.go normalizeModelKey 逐格一致）：
 * 小写、去首尾空白、取最后一个 / 之后、去 :free 后缀、去 sn- 前缀、点转 -、空白转 -。
 */
export function normalizeAggregateKey(raw: unknown): string {
  let s = String(raw ?? '').trim().toLowerCase();
  const slash = s.lastIndexOf('/');
  if (slash >= 0) {
    s = s.slice(slash + 1);
  }
  s = s.replace(/:free$/, '');
  s = s.replace(/^sn-/, '');
  s = s.replace(/\./g, '-');
  s = s.replace(/\s+/g, '-');
  return s;
}

/** 独立成新模型的目标键规范化与校验（空键 / 保留键含 auto / 超长 / 同名冲突）。 */
export function standaloneMergeTarget(
  rawTarget: string,
  models: readonly Pick<ModelView, 'key'>[],
): { key: string; conflict: boolean; reason: string } {
  const key = normalizeAggregateKey(rawTarget);
  if (key === '') {
    return { key, conflict: true, reason: '模型键不能为空或无法生成有效键' };
  }
  if (key.length > MAX_MERGE_TARGET_LEN) {
    return { key, conflict: true, reason: `模型键过长（上限 ${MAX_MERGE_TARGET_LEN} 字）` };
  }
  if (EXCLUDED_MERGE_KEYS.has(key)) {
    return { key, conflict: true, reason: `key「${key}」是保留名，不能独立成新模型` };
  }
  if (models.some((model) => model.key === key)) {
    return { key, conflict: true, reason: `已存在同名聚合模型「${key}」，请改用「移到」该模型` };
  }
  return { key, conflict: false, reason: '' };
}

/** 搜索词归一化：空白、点、下划线、斜杠统一转连字符。 */
export function normalizeAggregateSearchKey(raw: unknown): string {
  if (typeof raw !== 'string') {
    return '';
  }
  return raw.trim().toLowerCase().replace(/[\s._/]+/g, '-');
}

/** 按搜索词过滤聚合模型（支持可选 aggregate/ 前缀与归一化子串匹配）。 */
export function filterModelsForPanel<T extends { name: string; key: string }>(
  models: readonly T[],
  query: unknown,
): T[] {
  const raw = typeof query === 'string' ? query.trim().toLowerCase().replace(/^aggregate\//, '') : '';
  if (raw.length === 0) {
    return [...models];
  }
  const normalizedQuery = normalizeAggregateSearchKey(raw);
  return models.filter((model) => {
    for (const field of [model.name, model.key]) {
      if (field.trim().toLowerCase().includes(raw)) {
        return true;
      }
      if (normalizedQuery.length > 0 && normalizeAggregateSearchKey(field).includes(normalizedQuery)) {
        return true;
      }
    }
    return false;
  });
}

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

function formatTimeHm(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatDuration(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  if (days > 0) {
    return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`;
  }
  if (hours > 0) {
    return minutes > 0 ? `${hours} 小时 ${minutes} 分` : `${hours} 小时`;
  }
  if (minutes > 0) {
    return `${minutes} 分钟`;
  }
  return '不到 1 分钟';
}

/** 探测到的到期时刻转可读文案：-1 查不到、哨兵值长期、其余按剩余时间报。 */
function expiryText(entry: ExpiryEntry, now: number): string {
  switch (entry.status) {
    case EXPIRY_STATUS_UNUSABLE:
      return '查不到';
    case EXPIRY_STATUS_NEVER:
      return '长期';
    case EXPIRY_STATUS_EXPIRING: {
      const diff = entry.expiryAt - now;
      return diff <= 0 ? '已过期' : `${formatDuration(diff)}后到期`;
    }
    case EXPIRY_STATUS_UNKNOWN:
      return '?';
    default:
      if (entry.expiryAt === EXPIRY_AT_UNUSABLE) {
        return '查不到';
      }
      if (entry.expiryAt === EXPIRY_AT_NEVER) {
        return '长期';
      }
      return '?';
  }
}

function expiryTone(entry: ExpiryEntry): Tone {
  switch (entry.status) {
    case EXPIRY_STATUS_EXPIRING:
      return 'accent';
    case EXPIRY_STATUS_UNUSABLE:
    default:
      return 'neutral';
  }
}

function blockerMeta(blocker: ModelBlocker | ''): { label: string; hint: string; tone: Tone } | null {
  switch (blocker) {
    case BLOCKER_ALL_REJECTED:
      return {
        label: '全部被拒',
        hint: '该模型下所有候选都被你拒绝了，请求会直接报「没有可用候选」。至少恢复一条即可重新轮换。',
        tone: 'err',
      };
    case BLOCKER_ALL_DEFAULT_REJECTED:
      return {
        label: '无临期全拒',
        hint: '该模型下所有候选都来自未接入临期折算的渠道，默认不参与轮换。手工打开其中一条即可参与。',
        tone: 'warn',
      };
    case BLOCKER_MIXED:
      return {
        label: '均未参与',
        hint: '该模型下既有被拒绝的候选，也有默认不参与的候选，当前没有任何候选参与轮换。',
        tone: 'err',
      };
    default:
      return null;
  }
}

/** 未知状态不计入 allowed / rejected / default_rejected。 */
function deriveBlocker(candidates: readonly CandidateView[]): ModelBlocker | '' {
  if (candidates.length === 0) {
    return '';
  }
  if (candidates.some((c) => c.state === CANDIDATE_STATE_ALLOWED)) {
    return '';
  }
  const hasRejected = candidates.some((c) => c.state === CANDIDATE_STATE_REJECTED);
  const hasDefault = candidates.some((c) => c.state === CANDIDATE_STATE_DEFAULT_REJECTED);
  if (hasRejected && hasDefault) {
    return BLOCKER_MIXED;
  }
  if (hasDefault) {
    return BLOCKER_ALL_DEFAULT_REJECTED;
  }
  if (hasRejected) {
    return BLOCKER_ALL_REJECTED;
  }
  return '';
}

/** auto 从具名模型动态取并集，旧配置里残留的候选也不能作为可操作的目录项。 */
function buildModels(catalog: readonly AggregateCatalogItem[]): ModelView[] {
  return catalog.flatMap((item): ModelView[] => {
    const key = item.id.startsWith(AGGREGATE_MODEL_PREFIX) ? item.id.slice(AGGREGATE_MODEL_PREFIX.length) : item.id;
    if (!key || key === 'auto') return [];
    const candidates: CandidateView[] = item.candidates.map((c) => ({
      ...c,
      key: candidateKeyOf(c.provider, c.realId),
      state: candidateStateOf(c.state),
      via: c.via ?? '',
      viaPatch: c.viaPatch === true,
      fallback: c.fallback === true,
    }));
    const rawBlocker = item.blocker === BLOCKER_NONE ? '' : (item.blocker as ModelBlocker | '');
    const blocker =
      rawBlocker === BLOCKER_ALL_REJECTED ||
      rawBlocker === BLOCKER_ALL_DEFAULT_REJECTED ||
      rawBlocker === BLOCKER_MIXED
        ? rawBlocker
        : deriveBlocker(candidates);
    return [{ key, name: item.name || key, blocker, candidates }];
  });
}

function candidateExpiryKey(entry: ExpiryEntry | undefined): number {
  if (!entry || entry.status !== EXPIRY_STATUS_EXPIRING || entry.expiryAt === EXPIRY_AT_UNUSABLE) {
    return Number.POSITIVE_INFINITY;
  }
  return Number.isFinite(entry.expiryAt) && entry.expiryAt > 0 ? entry.expiryAt : Number.POSITIVE_INFINITY;
}

function candidatePriceKey(candidate: CandidateView, entry: ExpiryEntry | undefined): number {
  if (candidate.free) {
    return 0;
  }
  if (candidate.priceKnown && Number.isFinite(candidate.price)) {
    return candidate.price;
  }
  if (entry && Number.isFinite(entry.price)) {
    return entry.price;
  }
  return Number.POSITIVE_INFINITY;
}

/**
 * 面板侧候选排序（对齐 JetHub rankCandidatesForPanel）：
 * 手工位次（仅手工模式）→ 兜底置后 → 临期升序（-1/长期均排尾，不把非 allowed 统一沉底）→ 倍率升序 → 渠道名升序。
 */
function rankCandidates(
  candidates: readonly CandidateView[],
  rankMap: ReadonlyMap<string, number> | null,
  probe: ExpiryProbeState | undefined,
): CandidateView[] {
  return [...candidates].sort((a, b) => {
    if (rankMap !== null) {
      const rankA = rankMap.get(a.key) ?? Number.POSITIVE_INFINITY;
      const rankB = rankMap.get(b.key) ?? Number.POSITIVE_INFINITY;
      if (rankA !== rankB) {
        return rankA - rankB;
      }
    }
    if (a.fallback !== b.fallback) {
      return a.fallback ? 1 : -1;
    }
    if (probe && probe.probedAt > 0) {
      const entryA = probe.entries[a.key];
      const entryB = probe.entries[b.key];
      const expA = candidateExpiryKey(entryA);
      const expB = candidateExpiryKey(entryB);
      if (expA !== expB) {
        return expA - expB;
      }
      const priceA = candidatePriceKey(a, entryA);
      const priceB = candidatePriceKey(b, entryB);
      if (priceA !== priceB) {
        return priceA - priceB;
      }
    }
    return a.provider.localeCompare(b.provider);
  });
}

/** 拖拽指针落在目标元素的上半还是下半，决定插到目标前还是后。 */
function dropPositionFromPointer(clientY: number, rect: DOMRect | undefined): 'before' | 'after' {
  if (!rect || !rect.height) {
    return 'before';
  }
  return clientY > rect.top + rect.height / 2 ? 'after' : 'before';
}

function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    return navigator.clipboard.writeText(text).then(
      () => true,
      // WebView2 局部权限受限时回退到选区复制
      () => fallbackCopy(text),
    );
  }
  return Promise.resolve(fallbackCopy(text));
}

function fallbackCopy(text: string): boolean {
  if (typeof document === 'undefined') {
    return false;
  }
  const el = document.createElement('textarea');
  el.value = text;
  el.setAttribute('readonly', 'true');
  el.style.position = 'fixed';
  el.style.opacity = '0';
  el.style.pointerEvents = 'none';
  document.body.appendChild(el);
  el.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } finally {
    document.body.removeChild(el);
  }
  return ok;
}

interface CopyButtonProps {
  text: string;
  label: string;
  disabled?: boolean;
}

function CopyButton({ text, label, disabled = false }: CopyButtonProps) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
    };
  }, []);

  const handleCopy = () => {
    void copyTextToClipboard(text).then((ok) => {
      if (!ok) {
        return;
      }
      setCopied(true);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        setCopied(false);
      }, 1800);
    });
  };

  return (
    <Button
      size="sm"
      variant="secondary"
      icon={copied ? <Check size={13} /> : <Copy size={13} />}
      disabled={disabled || text === ''}
      onClick={handleCopy}
    >
      {copied ? '已复制' : label}
    </Button>
  );
}

export function AggregatePanel({
  loaded,
  loading,
  saving,
  rejectBusy = false,
  error,
  notice = '',
  draft,
  catalogModels,
  providerName,
  providerAvailability,
  onModeChange,
  onCandidateAction,
  onDropCandidate,
  onSetMerge,
  onClearMerges,
  onRejectNonExpiring,
  onReloadCatalog,
  onDismissNotice,
}: AggregatePanelProps) {
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const [rulesOpen, setRulesOpen] = useState(false);
  const [searchQuery, setSearchQuery] = useState('');
  const [probes, setProbes] = useState<Record<string, ExpiryProbeState>>({});
  const [now, setNow] = useState(() => Date.now());
  const [moveMenu, setMoveMenu] = useState<MoveMenuState | null>(null);
  const [moveQuery, setMoveQuery] = useState('');
  const [customTarget, setCustomTarget] = useState('');
  const [dragging, setDragging] = useState<{ modelKey: string; candidateKey: string } | null>(null);
  const [dropTarget, setDropTarget] = useState<{ modelKey: string; candidateKey: string; pos: 'before' | 'after' } | null>(null);

  const mountedRef = useRef(true);
  const manual = draft !== null && draft.orderMode === AGGREGATE_ORDER_MANUAL;
  const models = useMemo(() => buildModels(catalogModels), [catalogModels]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    // 到期剩余天数随分钟粒度变化，30 秒刷新一次即可，不必逐秒重渲染。
    const timer = window.setInterval(() => {
      setNow(Date.now());
    }, 30_000);
    return () => {
      window.clearInterval(timer);
    };
  }, []);

  useEffect(() => {
    if (moveMenu === null) {
      return;
    }
    const close = (event: MouseEvent) => {
      const target = event.target as HTMLElement | null;
      if (target?.closest('.ma-providers__move-menu') || target?.closest('.ma-providers__move-trigger')) {
        return;
      }
      setMoveMenu(null);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setMoveMenu(null);
      }
    };
    window.addEventListener('mousedown', close);
    window.addEventListener('keydown', onKey);
    return () => {
      window.removeEventListener('mousedown', close);
      window.removeEventListener('keydown', onKey);
    };
  }, [moveMenu]);

  const probing = useRef(false);
  const probeExpiry = useCallback(async () => {
    if (probing.current || !models.length) return;
    probing.current = true;
    setProbes(prev => Object.fromEntries(models.map(({ key }) => [key, {
      loading: true, error: '', probedAt: prev[key]?.probedAt ?? 0, entries: prev[key]?.entries ?? {},
    }])));
    try {
      const parsed = parseProbeExpiryResult(await probeAggregateExpiry({ model: 'auto' }));
      if (!parsed) throw new Error('临期探测返回结构与契约不符');
      if (!mountedRef.current) return;
      const entries: Record<string, ExpiryEntry> = {};
      for (const candidate of parsed.candidates) {
        entries[candidateKeyOf(candidate.provider, candidate.realId)] = {
          provider: candidate.provider, realId: candidate.realId, expiryAt: candidate.expiryAt,
          price: candidate.free ? 0 : candidate.priceKnown ? candidate.price : Infinity,
          status: candidate.status, error: candidate.error ?? '',
        };
      }
      const result = { loading: false, error: '', probedAt: Date.now(), entries };
      setProbes(Object.fromEntries(models.map(({ key }) => [key, result])));
    } catch (err) {
      if (mountedRef.current) {
        setProbes(prev => Object.fromEntries(Object.entries(prev).map(([key, value]) =>
          [key, { ...value, loading: false, error: errorText(err) }])));
      }
    } finally {
      probing.current = false;
    }
  }, [models]);

  const previousMode = useRef(manual);
  useEffect(() => {
    if (previousMode.current && !manual) void probeExpiry();
    previousMode.current = manual;
  }, [manual, probeExpiry]);

  // 到期优先模式下每 2 分钟自动重探一次；页面不可见时跳过，避免后台标签页持续打上游。
  useEffect(() => {
    if (manual || models.length === 0) {
      return;
    }
    const tick = () => {
      if (typeof document !== 'undefined' && document.visibilityState === 'hidden') {
        return;
      }
      void probeExpiry();
    };
    const timer = window.setInterval(tick, EXPIRY_REPROBE_MS);
    return () => {
      window.clearInterval(timer);
    };
  }, [manual, models.length, probeExpiry]);

  const visibleModels = useMemo(() => {
    const filtered = filterModelsForPanel(models, searchQuery);
    if (manual) {
      return filtered;
    }
    return filtered.map((model) => {
      const probe = probes[model.key];
      if (!probe || probe.probedAt === 0) {
        return model;
      }
      return { ...model, candidates: rankCandidates(model.candidates, null, probe) };
    });
  }, [manual, models, probes, searchQuery]);

  const probeFor = (modelKey: string): ExpiryProbeState | undefined => probes[modelKey];

  const toggleCollapsed = (modelKey: string) => {
    setCollapsed((prev) => ({ ...prev, [modelKey]: prev[modelKey] === false }));
  };

  const openMoveMenu = (
    event: React.MouseEvent<HTMLButtonElement>,
    fromKey: string,
    provider: string,
    realId: string,
    via: string,
  ) => {
    if (moveMenu && moveMenu.fromKey === fromKey && moveMenu.provider === provider && moveMenu.realId === realId) {
      setMoveMenu(null);
      return;
    }
    const rect = event.currentTarget.getBoundingClientRect();
    const menuWidth = 300;
    const menuHeight = 340;
    const left = Math.max(12, Math.min(rect.right - menuWidth, window.innerWidth - menuWidth - 12));
    const top = rect.bottom + 4 + menuHeight > window.innerHeight ? Math.max(12, rect.top - menuHeight - 4) : rect.bottom + 4;
    setMoveQuery('');
    // 「独立成新模型」的目标键默认预填归一化后的候选键，用户只需确认或改名。
    setCustomTarget(normalizeAggregateKey(realId) || realId);
    setMoveMenu({ fromKey, provider, realId, via, top, left });
  };

  if (draft === null) {
    return (
      <div className="ma-providers__placeholder">
        {loading ? '正在读取聚合路由配置…' : loaded ? '聚合路由配置为空' : error !== '' ? `读取聚合路由配置失败：${error}` : '尚未读取聚合路由配置'}
      </div>
    );
  }

  const mergeCount = Object.values(draft.merges).reduce((sum, byRealId) => sum + Object.keys(byRealId).length, 0);
  const probingAll = models.some((model) => probes[model.key]?.loading === true);
  const lastProbeAt = models.reduce((max, model) => Math.max(max, probes[model.key]?.probedAt ?? 0), 0);
  const blockerTotal = models.reduce((sum, model) => sum + (model.blocker !== '' ? 1 : 0), 0);

  const filteredTargets = moveMenu
    ? models
        .filter((m) => {
          if (m.key === moveMenu.fromKey) {
            return false;
          }
          const q = moveQuery.trim().toLowerCase();
          return q === '' || m.key.toLowerCase().includes(q) || m.name.toLowerCase().includes(q);
        })
        .sort((a, b) => a.name.localeCompare(b.name))
    : [];

  const moveIsUserMerged = moveMenu ? moveMenu.via === 'user' : false;
  // 「独立成新模型」目标键规范化与冲突检测（空键 / 保留键含 auto / 超长 / 同名冲突）。
  const standalone = standaloneMergeTarget(customTarget, models);
  const standaloneConflict = standalone.conflict;
  const standaloneReason = standalone.reason;

  const renderCandidateRow = (
    model: ModelView,
    candidate: CandidateView,
    index: number,
    listLength: number,
    inRotation: boolean,
    rotationOrderKeys: readonly string[],
  ): ReactNode => {
    const availability = providerAvailability(candidate.provider, candidate.realId);
    const isMerged = candidate.via === 'user';
    const stateDesc = describeCandidateState(candidate);
    const probe = probeFor(model.key);
    const entry = probe?.entries[candidate.key];
    const isDragging = dragging?.modelKey === model.key && dragging.candidateKey === candidate.key;
    const isDrop =
      dropTarget?.modelKey === model.key &&
      dropTarget.candidateKey === candidate.key &&
      dragging !== null &&
      dragging.modelKey === model.key &&
      dragging.candidateKey !== candidate.key;
    const draggable = manual && inRotation && !saving && listLength > 1;
    return (
      <li
        key={candidate.key}
        className="ma-providers__candidate"
        draggable={draggable}
        data-dragging={isDragging ? 'true' : undefined}
        data-drop-before={isDrop && dropTarget?.pos === 'before' ? 'true' : undefined}
        data-drop-after={isDrop && dropTarget?.pos === 'after' ? 'true' : undefined}
        onDragStart={
          draggable
            ? (event) => {
                setDragging({ modelKey: model.key, candidateKey: candidate.key });
                try {
                  event.dataTransfer.setData('text/plain', candidate.key);
                } catch {
                  // 忽略部分 WebView2 环境下的 dataTransfer 限制
                }
                event.dataTransfer.effectAllowed = 'move';
              }
            : undefined
        }
        onDragEnd={
          draggable
            ? () => {
                setDragging(null);
                setDropTarget(null);
              }
            : undefined
        }
        onDragOver={
          draggable
            ? (event) => {
                const source = dragging;
                if (!source || source.modelKey !== model.key || source.candidateKey === candidate.key) {
                  return;
                }
                event.preventDefault();
                event.dataTransfer.dropEffect = 'move';
                const pos = dropPositionFromPointer(event.clientY, event.currentTarget.getBoundingClientRect());
                setDropTarget((prev) =>
                  prev && prev.modelKey === model.key && prev.candidateKey === candidate.key && prev.pos === pos
                    ? prev
                    : { modelKey: model.key, candidateKey: candidate.key, pos },
                );
              }
            : undefined
        }
        onDrop={
          draggable
            ? (event) => {
                event.preventDefault();
                const source = dragging;
                const pos = dropPositionFromPointer(event.clientY, event.currentTarget.getBoundingClientRect());
                setDragging(null);
                setDropTarget(null);
                if (!source || source.modelKey !== model.key || source.candidateKey === candidate.key) {
                  return;
                }
                // 松手即保存：拖动结果直接落到顺序表并提交，不额外要求点「保存配置」。
                onDropCandidate(model.key, source.candidateKey, candidate.key, pos, rotationOrderKeys);
              }
            : undefined
        }
      >
        {manual && inRotation && (
          <span className="ma-providers__drag-handle" title="拖动调整轮换顺序（松手即保存）" aria-hidden="true">
            ⠿
          </span>
        )}
        <span className="ma-providers__candidate-order">{manual && inRotation ? index + 1 : '·'}</span>
        <span className="ma-providers__candidate-provider">{providerName(candidate.provider)}</span>
        <code className="ma-providers__candidate-model" title={candidate.realName}>{candidate.realId}</code>
        {candidate.free || (candidate.priceKnown && candidate.price === 0) ? (
          <Tag variant="ok">免费</Tag>
        ) : candidate.priceKnown && (
          <Tag variant="neutral">x{candidate.price}</Tag>
        )}
        <Tag variant={availability.tone}>{availability.label}</Tag>
        {candidate.viaPatch && (
          <span title={PATCH_BADGE_TITLE}>
            <Tag variant="warn">补丁</Tag>
          </span>
        )}
        {isMerged && (
          <span title={MANUAL_MERGE_BADGE_TITLE}>
            <Tag variant="accent">手工</Tag>
          </span>
        )}
        {entry !== undefined && (
          <span title={entry.error !== '' ? entry.error : `实测到期：${expiryText(entry, now)}`}>
            <Tag variant={expiryTone(entry)}>{expiryText(entry, now)}</Tag>
          </span>
        )}
        <span className="ma-providers__spacer" />
        <button
          type="button"
          className="ma-providers__move-trigger"
          title="把这条候选移到其它聚合模型，或独立成新模型"
          disabled={saving}
          onClick={(event) => openMoveMenu(event, model.key, candidate.provider, candidate.realId, candidate.via)}
        >
          移到…
        </button>
        <button
          type="button"
          className="ma-providers__move-trigger"
          aria-pressed={stateDesc.pressed}
          title={stateDesc.title}
          disabled={saving}
          onClick={() => onCandidateAction(candidateToggleAction(model.key, candidate))}
        >
          <Tag variant={stateDesc.tone}>{stateDesc.label}</Tag>
        </button>
      </li>
    );
  };

  return (
    <div className="ma-providers__aggregate">
      <div className="ma-providers__aggregate-bar">
        <div className="ma-providers__segmented" role="group" aria-label="选路模式">
          <button
            type="button"
            className={['ma-providers__segmented-btn', manual ? '' : 'ma-providers__segmented-btn--active'].filter(Boolean).join(' ')}
            aria-pressed={!manual}
            disabled={saving || loading}
            onClick={() => (manual ? onModeChange(AGGREGATE_ORDER_EXPIRY) : void probeExpiry())}
          >
            到期优先
          </button>
          <button
            type="button"
            className={['ma-providers__segmented-btn', manual ? 'ma-providers__segmented-btn--active' : ''].filter(Boolean).join(' ')}
            aria-pressed={manual}
            disabled={saving || loading}
            onClick={() => (manual ? void probeExpiry() : onModeChange(AGGREGATE_ORDER_MANUAL))}
          >
            自定义顺序
          </button>
        </div>
        <Button
          size="sm"
          variant="secondary"
          aria-expanded={rulesOpen}
          onClick={() => setRulesOpen((open) => !open)}
        >
          规则说明
        </Button>
        <span className="ma-providers__spacer" />
        {!manual && (
          <Button
            size="sm"
            variant="secondary"
            icon={<RefreshCw size={13} />}
            loading={probingAll}
            title="按候选实测余额派生的到期时刻排序；页面可见时每 2 分钟自动重探"
            onClick={() => void probeExpiry()}
          >
            探测临期顺序
          </Button>
        )}
        <Button
          size="sm"
          variant="secondary"
          disabled={saving || rejectBusy}
          loading={rejectBusy}
          title="把所有没有临期积分折算的渠道恢复为「默认不参与轮换」的初始状态（已接入折算的渠道不受影响）"
          onClick={onRejectNonExpiring}
        >
          拒绝非临期
        </Button>
        {mergeCount > 0 && (
          <Button
            size="sm"
            variant="secondary"
            disabled={saving}
            onClick={() => {
              if (window.confirm(`确定清空全部 ${mergeCount} 条手工合并规则，恢复自动归并吗？`)) {
                onClearMerges();
              }
            }}
          >
            恢复默认归并 ({mergeCount})
          </Button>
        )}
        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          loading={loading}
          disabled={saving}
          title="重新读取各渠道的模型目录（绕过 60 秒缓存）"
          onClick={() => onReloadCatalog(true)}
        >
          重新读取目录
        </Button>
      </div>

      {rulesOpen && (
        <div className="ma-providers__aggregate-probe-note">
          <p>把同一个模型在各渠道的条目聚合成一个名字，请求时按「积分最快作废」自动选渠道。</p>
          <p>三层开关互不影响：关渠道（各渠道自己的面板）、关模型（模型选择器）、以及本页子列表里逐条控制某个候选是否参与轮换（只影响这一个模型）。</p>
          <p>本通道无需登录、没有账号池；积分与限流由各渠道自己管理。</p>
          <p>没有临期积分折算的渠道默认不参与轮换（它们也出现在目录里，展开模型后可逐条手工打开）。</p>
          <p>「自定义顺序」模式下可拖动候选调整顺序。手工打开的「无临期积分」候选排在所有能算出临期的候选之后（两者没有可比较的到期时间），这种混合顺序是正常的。</p>
        </div>
      )}

      {models.length > 0 && (
        <div className="ma-providers__aggregate-bar">
          <Search size={14} aria-hidden="true" />
          <input
            type="search"
            className="ma-providers__move-input"
            aria-label="搜索聚合模型"
            placeholder="搜索聚合模型（支持 aggregate/ 前缀与归一化匹配）"
            value={searchQuery}
            onChange={(event) => setSearchQuery(event.target.value)}
          />
          <Tag variant="neutral">
            {searchQuery.trim() === ''
              ? `${models.length} 个聚合模型`
              : `${visibleModels.length} / ${models.length} 个聚合模型`}
          </Tag>
        </div>
      )}

      {error !== '' && <div className="ma-providers__notice ma-providers__notice--err">{error}</div>}
      {notice !== '' && (
        <div className="ma-providers__notice ma-providers__notice--ok">
          <span>{notice}</span>
          {onDismissNotice && (
            <button type="button" className="ma-providers__notice-close" aria-label="关闭提示" onClick={onDismissNotice}>
              <X size={13} />
            </button>
          )}
        </div>
      )}
      {!manual && lastProbeAt > 0 && (
        <div className="ma-providers__aggregate-probe-note">
          实测到期更新于 {formatTimeHm(lastProbeAt)}，页面可见时每 2 分钟自动重探；点「探测临期顺序」可立即刷新。
        </div>
      )}
      {blockerTotal > 0 && (
        <div className="ma-providers__notice ma-providers__notice--warn">
          <AlertTriangle size={14} />
          <span>
            有 {blockerTotal} 个聚合模型当前没有任何候选参与轮换，选中它们会直接报「没有可用候选」。展开模型卡片可恢复某条候选。
          </span>
        </div>
      )}

      {models.length === 0 ? (
        <div className="ma-providers__empty">
          <span className="ma-providers__empty-icon" aria-hidden="true">
            <Layers size={22} />
          </span>
          <div className="ma-providers__empty-title">暂无聚合模型</div>
          <div className="ma-providers__empty-desc">
            至少有一家供应商登录并启用账号后，聚合通道才会汇总出逻辑模型清单。
          </div>
        </div>
      ) : visibleModels.length === 0 ? (
        <div className="ma-providers__empty">
          <div className="ma-providers__empty-title">没有匹配的聚合模型</div>
          <div className="ma-providers__empty-desc">可尝试换一个关键词或清空搜索框。</div>
        </div>
      ) : (
        visibleModels.map((model) => {
          const isCollapsed = collapsed[model.key] !== false;
          const blocker = blockerMeta(model.blocker);
          const probe = probeFor(model.key);
          const manualOrder = draft.order[model.key] ?? [];
          const rankMap = manual ? new Map(manualOrder.map((key, idx) => [key, idx])) : null;
          const rotationRaw = model.candidates.filter((candidate) => candidate.state === CANDIDATE_STATE_ALLOWED);
          const rotation = manual ? rankCandidates(rotationRaw, rankMap, probe) : rotationRaw;
          const rotationKeys = rotation.map((candidate) => candidate.key);
          const inactive = model.candidates.filter((candidate) => candidate.state !== CANDIDATE_STATE_ALLOWED);
          const allowedCount = rotation.length;
          return (
            <section key={model.key} className="ma-providers__model">
              <header className="ma-providers__model-head">
                <button
                  type="button"
                  className="ma-providers__models-fold"
                  aria-expanded={!isCollapsed}
                  aria-label={`${isCollapsed ? '展开' : '折叠'} ${model.name}`}
                  onClick={() => toggleCollapsed(model.key)}
                >
                  {isCollapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                </button>
                <span className="ma-providers__model-name">{model.name}</span>
                <code className="ma-providers__model-key">
                  {AGGREGATE_MODEL_PREFIX}
                  {model.key}
                </code>
                {blocker !== null && (
                  <span title={blocker.hint}>
                    <Tag variant={blocker.tone} icon={<AlertTriangle size={11} />}>
                      {blocker.label}
                    </Tag>
                  </span>
                )}
                {probe?.loading === true && (
                  <Tag variant="accent" icon={<RefreshCw size={11} className="ma-icon--spin" />}>
                    探测中
                  </Tag>
                )}
                <span className="ma-providers__spacer" />
                <Tag variant="neutral">
                  参与供应 {allowedCount} / {model.candidates.length}
                </Tag>
                <CopyButton text={`${AGGREGATE_MODEL_PREFIX}${model.key}`} label="复制模型 ID" />
              </header>

              {blocker !== null && (
                <div className={`ma-providers__model-blocker ma-providers__model-blocker--${blocker.tone}`}>
                  <AlertTriangle size={13} />
                  <span>{blocker.hint}</span>
                </div>
              )}
              {probe !== undefined && probe.error !== '' && (
                <div className="ma-providers__notice ma-providers__notice--err">临期探测失败：{probe.error}</div>
              )}

              {isCollapsed ? null : model.candidates.length === 0 ? (
                <div className="ma-providers__model-empty">该模型下暂无可调整的候选渠道。</div>
              ) : manual ? (
                <>
                  <div className="ma-providers__candidate-section">
                    <span className="ma-providers__candidate-section-name">参与轮换</span>
                    <span className="ma-providers__candidate-section-count">{rotation.length}</span>
                    {rotation.length > 1 && <span className="ma-providers__candidate-section-hint">拖动调整顺序，松手即保存</span>}
                  </div>
                  {rotation.length === 0 ? (
                    <div className="ma-providers__model-empty">当前没有参与轮换的候选，请在下方「未参与轮换」里打开一条。</div>
                  ) : (
                    <ul className="ma-providers__candidates">
                      {rotation.map((candidate, index) => renderCandidateRow(model, candidate, index, rotation.length, true, rotationKeys))}
                    </ul>
                  )}
                  {inactive.length > 0 && (
                    <>
                      <div className="ma-providers__candidate-section">
                        <span className="ma-providers__candidate-section-name">未参与轮换</span>
                        <span className="ma-providers__candidate-section-count">{inactive.length}</span>
                      </div>
                      <ul className="ma-providers__candidates">
                        {inactive.map((candidate, index) => renderCandidateRow(model, candidate, index, inactive.length, false, rotationKeys))}
                      </ul>
                    </>
                  )}
                </>
              ) : (
                <ul className="ma-providers__candidates">
                  {model.candidates.map((candidate, index) =>
                    renderCandidateRow(model, candidate, index, model.candidates.length, candidate.state === CANDIDATE_STATE_ALLOWED, rotationKeys),
                  )}
                </ul>
              )}
            </section>
          );
        })
      )}

      <footer className="ma-providers__aggregate-probe-note">
        <p>为什么没有签到 / 重置 / 新建账号按钮：本通道不持有账号与积分。</p>
        <p>候选如何得出：字面推导（id / name 双通道）+ 显式映射补丁。</p>
        <p>如何核查：展开任一模型，逐条看渠道与真实 modelId；不同意就关掉那一行。</p>
      </footer>

      {moveMenu && (
        <div
          className="ma-providers__move-menu"
          style={{ top: moveMenu.top, left: moveMenu.left }}
          role="menu"
          aria-label="合并模型目标菜单"
        >
          <div className="ma-providers__move-head">
            <span>移动 {moveMenu.realId}</span>
            <button type="button" className="ma-providers__notice-close" aria-label="关闭" onClick={() => setMoveMenu(null)}>
              <X size={13} />
            </button>
          </div>
          <input
            type="text"
            className="ma-providers__move-input"
            placeholder="筛选已有聚合模型…"
            aria-label="筛选目标聚合模型"
            value={moveQuery}
            onChange={(event) => setMoveQuery(event.target.value)}
            autoFocus
          />
          <div className="ma-providers__move-list">
            {filteredTargets.length === 0 ? (
              <div className="ma-providers__move-empty">无匹配的已有聚合模型</div>
            ) : (
              filteredTargets.map((target) => (
                <button
                  key={target.key}
                  type="button"
                  className="ma-providers__move-item"
                  onClick={() => {
                    // 不同渠道同名模型的上下文窗口 / 思考档位可能不同，合并前必须让用户确认。
                    if (window.confirm(`确定把 ${moveMenu.realId} 移到聚合模型「${target.key}」吗？\n\n${MANUAL_MERGE_RISK_TEXT}`)) {
                      onSetMerge(moveMenu.provider, moveMenu.realId, target.key, moveMenu.fromKey);
                      setMoveMenu(null);
                    }
                  }}
                >
                  <span>{target.name}</span>
                  <code>{target.key}</code>
                </button>
              ))
            )}
          </div>
          <div className="ma-providers__move-footer">
            <div className="ma-providers__move-custom">
              <input
                type="text"
                className="ma-providers__move-input"
                placeholder="新模型键（独立成新模型）"
                aria-label="独立成新模型的模型键"
                aria-invalid={standaloneConflict || undefined}
                value={customTarget}
                onChange={(event) => setCustomTarget(event.target.value)}
                onKeyDown={(event) => {
                  if (event.key === 'Enter' && !standaloneConflict) {
                    if (window.confirm(`确定把 ${moveMenu.realId} 独立成新模型「${standalone.key}」吗？\n\n${MANUAL_MERGE_RISK_TEXT}`)) {
                      onSetMerge(moveMenu.provider, moveMenu.realId, standalone.key, moveMenu.fromKey);
                      setMoveMenu(null);
                    }
                  }
                }}
              />
              <Button
                size="sm"
                variant="secondary"
                disabled={standaloneConflict}
                title={standaloneReason === '' ? `独立成新模型「${standalone.key}」` : standaloneReason}
                onClick={() => {
                  if (!standaloneConflict) {
                    if (window.confirm(`确定把 ${moveMenu.realId} 独立成新模型「${standalone.key}」吗？\n\n${MANUAL_MERGE_RISK_TEXT}`)) {
                      onSetMerge(moveMenu.provider, moveMenu.realId, standalone.key, moveMenu.fromKey);
                      setMoveMenu(null);
                    }
                  }
                }}
              >
                独立
              </Button>
            </div>
            {standaloneReason !== '' && <div className="ma-providers__move-hint">{standaloneReason}</div>}
            {moveIsUserMerged && (
              <Button
                size="sm"
                variant="secondary"
                onClick={() => {
                  onSetMerge(moveMenu.provider, moveMenu.realId, null, moveMenu.fromKey);
                  setMoveMenu(null);
                }}
              >
                恢复自动归并
              </Button>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

/* 类型再导出，便于父级只从本模块引用聚合相关类型。 */
export type { AggregateCatalogItem, AggregateExpiryCandidate, AggregateUpdateParams, CandidateState, JsonValue };
