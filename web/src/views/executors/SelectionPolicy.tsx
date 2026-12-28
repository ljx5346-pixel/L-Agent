/**
 * 选型策略管理：维护评分权重、类别门槛与单次预算、样本衰减限幅、返工与升档上限、旧价格映射。
 * 每次保存生成新的策略版本；保存前重新读取最新版本，版本已变化时先展示冲突再由用户决定。
 * 未知值与零值分开：数值留空表示未知，前端不补零，也不替服务端做范围校验。
 * 普通管理会话不能修改本策略，保存只经由本表单提交。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { errorText } from '../../api/parse';
import {
  createSelectionQuery,
  selectionPolicyGet,
  selectionPolicyList,
  selectionPolicySave,
  subscribeSelectionEvents,
} from '../../api/selection';
import {
  TOPIC_SELECTION_POLICY_CHANGED,
  type CategorySelectionRule,
  type SampleCapBucket,
  type SelectionPolicyConfig,
  type SelectionPolicyVersionItem,
} from '../../api/types';
import { Button, RefreshCw, Tag } from '../../components';

const CHANGE_NOTE_MAX = 500;

/** 三项编码跑分在策略中的标准指标键，与服务端 selection.Metric* 保持一致。 */
const METRIC_KEYS = [
  { key: 'swe_atlas_qna', label: 'SWE-Atlas QnA' },
  { key: 'terminal_bench', label: 'Terminal-Bench' },
  { key: 'frontier_code', label: 'FrontierCode' },
] as const;

/** 评分来源权重键；留空表示未配置，不以零值提交。 */
const SCORE_SOURCE_KEYS = [
  { key: 'measured', label: '榜单实测' },
  { key: 'folded', label: '折算推导' },
  { key: 'user_given', label: '用户给定' },
  { key: 'estimated', label: '估算' },
] as const;

interface CategoryDraft {
  /** categories 映射的键；默认类别固定为 default。 */
  key: string;
  category: string;
  baseThreshold: string;
  maxThreshold: string;
  baseBudget: string;
  maxBudget: string;
  difficultyThresholdScale: string;
  importanceBudgetScale: string;
  referenceDiscount: string;
  dependencyBoost: string;
  allowSubjectiveEscalation: boolean;
  maxSubjectiveBoost: string;
  metricWeights: Record<string, string>;
  requiredCapabilities: string;
}

interface BucketDraft {
  minSamples: string;
  /** 留空表示该档无上限。 */
  maxSamples: string;
  maxDelta: string;
  label: string;
}

interface PolicyDraft {
  name: string;
  description: string;
  baselineTotal: string;
  enabled: boolean;
  weights: { quality: string; cost: string; trackRecord: string; latency: string };
  defaultCategory: CategoryDraft;
  categories: CategoryDraft[];
  feedback: {
    enabled: boolean;
    minSamples: string;
    halfLifeDays: string;
    versionDecayFactor: string;
    dedupeByTaskTier: boolean;
    includePartialAsPassWeight: string;
    buckets: BucketDraft[];
  };
  retry: {
    maxReworkSameTier: string;
    maxChannelSwitches: string;
    maxEscalations: string;
    maxTotalAttempts: string;
    maxBudgetOverrunRatio: string;
    maxThresholdStep: string;
    allowAutoDowngrade: boolean;
  };
  legacyPriceMap: { formula: string; scale: string; baselineTotal: string; preserveOriginal: boolean; note: string };
  scoreSourceWeights: Record<string, string>;
  allowEstimatedScores: boolean;
}

function toInput(value: number | undefined | null): string {
  if (value == null || !Number.isFinite(value)) {
    return '';
  }
  return String(value);
}

function toCategoryDraft(key: string, rule: CategorySelectionRule): CategoryDraft {
  const metricWeights: Record<string, string> = {};
  for (const { key: metric } of METRIC_KEYS) {
    metricWeights[metric] = toInput(rule.metricWeights?.[metric]);
  }
  return {
    key,
    category: rule.category ?? '',
    baseThreshold: toInput(rule.baseThreshold),
    maxThreshold: toInput(rule.maxThreshold),
    baseBudget: toInput(rule.baseBudget),
    maxBudget: toInput(rule.maxBudget),
    difficultyThresholdScale: toInput(rule.difficultyThresholdScale),
    importanceBudgetScale: toInput(rule.importanceBudgetScale),
    referenceDiscount: toInput(rule.referenceDiscount),
    dependencyBoost: toInput(rule.dependencyBoost),
    allowSubjectiveEscalation: rule.allowSubjectiveEscalation === true,
    maxSubjectiveBoost: toInput(rule.maxSubjectiveBoost),
    metricWeights,
    requiredCapabilities: (rule.requiredCapabilities ?? []).join(', '),
  };
}

function toDraft(policy: SelectionPolicyConfig): PolicyDraft {
  const scoreSourceWeights: Record<string, string> = {};
  for (const { key } of SCORE_SOURCE_KEYS) {
    scoreSourceWeights[key] = toInput(policy.scoreSourceWeights?.[key]);
  }
  const categories = Object.entries(policy.categories ?? {})
    .map(([key, rule]) => toCategoryDraft(key, rule))
    .sort((a, b) => a.key.localeCompare(b.key));
  return {
    name: policy.name ?? '',
    description: policy.description ?? '',
    baselineTotal: toInput(policy.baselineTotal),
    enabled: policy.enabled === true,
    weights: {
      quality: toInput(policy.weights?.quality),
      cost: toInput(policy.weights?.cost),
      trackRecord: toInput(policy.weights?.trackRecord),
      latency: toInput(policy.weights?.latency),
    },
    defaultCategory: toCategoryDraft('default', policy.defaultCategory),
    categories,
    feedback: {
      enabled: policy.feedback?.enabled === true,
      minSamples: toInput(policy.feedback?.minSamples),
      halfLifeDays: toInput(policy.feedback?.halfLifeDays),
      versionDecayFactor: toInput(policy.feedback?.versionDecayFactor),
      dedupeByTaskTier: policy.feedback?.dedupeByTaskTier === true,
      includePartialAsPassWeight: toInput(policy.feedback?.includePartialAsPassWeight),
      buckets: (policy.feedback?.buckets ?? []).map((bucket) => ({
        minSamples: toInput(bucket.minSamples),
        maxSamples: toInput(bucket.maxSamples),
        maxDelta: toInput(bucket.maxDelta),
        label: bucket.label ?? '',
      })),
    },
    retry: {
      maxReworkSameTier: toInput(policy.retry?.maxReworkSameTier),
      maxChannelSwitches: toInput(policy.retry?.maxChannelSwitches),
      maxEscalations: toInput(policy.retry?.maxEscalations),
      maxTotalAttempts: toInput(policy.retry?.maxTotalAttempts),
      maxBudgetOverrunRatio: toInput(policy.retry?.maxBudgetOverrunRatio),
      maxThresholdStep: toInput(policy.retry?.maxThresholdStep),
      allowAutoDowngrade: policy.retry?.allowAutoDowngrade === true,
    },
    legacyPriceMap: {
      formula: policy.legacyPriceMap?.formula ?? '',
      scale: toInput(policy.legacyPriceMap?.scale),
      baselineTotal: toInput(policy.legacyPriceMap?.baselineTotal),
      preserveOriginal: policy.legacyPriceMap?.preserveOriginal === true,
      note: policy.legacyPriceMap?.note ?? '',
    },
    scoreSourceWeights,
    allowEstimatedScores: policy.allowEstimatedScores === true,
  };
}

class DraftError extends Error {}

/** 数值字段必须是有限数；留空视为未知并拒绝提交，避免前端把未知补成零。 */
function requireNumber(raw: string, label: string): number {
  const text = raw.trim();
  if (text === '') {
    throw new DraftError(`${label} 未填写，未知值不会按零提交`);
  }
  const value = Number(text);
  if (!Number.isFinite(value)) {
    throw new DraftError(`${label} 不是有限数值`);
  }
  return value;
}

function optionalNumber(raw: string): number | undefined {
  const text = raw.trim();
  if (text === '') {
    return undefined;
  }
  const value = Number(text);
  return Number.isFinite(value) ? value : undefined;
}

function parseList(raw: string): string[] {
  return raw.split(',').map((item) => item.trim()).filter((item) => item !== '');
}

function toCategoryRule(base: CategorySelectionRule, draft: CategoryDraft, label: string): CategorySelectionRule {
  const metricWeights: Record<string, number> = {};
  for (const metric of METRIC_KEYS) {
    const value = optionalNumber(draft.metricWeights[metric.key] ?? '');
    if (value !== undefined) {
      metricWeights[metric.key] = value;
    }
  }
  const capabilities = parseList(draft.requiredCapabilities);
  return {
    ...base,
    category: draft.category.trim(),
    baseThreshold: requireNumber(draft.baseThreshold, `${label} 基分门槛`),
    maxThreshold: requireNumber(draft.maxThreshold, `${label} 门槛上限`),
    baseBudget: requireNumber(draft.baseBudget, `${label} 单次预算`),
    maxBudget: requireNumber(draft.maxBudget, `${label} 预算上限`),
    difficultyThresholdScale: requireNumber(draft.difficultyThresholdScale, `${label} 难度门槛系数`),
    importanceBudgetScale: requireNumber(draft.importanceBudgetScale, `${label} 重要性预算系数`),
    referenceDiscount: requireNumber(draft.referenceDiscount, `${label} 参考实现折减`),
    dependencyBoost: requireNumber(draft.dependencyBoost, `${label} 依赖抬升`),
    allowSubjectiveEscalation: draft.allowSubjectiveEscalation,
    maxSubjectiveBoost: requireNumber(draft.maxSubjectiveBoost, `${label} 主观升档上限`),
    // 表单未覆盖的指标权重与必要能力按留空处理，避免把未知写成零。
    metricWeights: Object.keys(metricWeights).length > 0 ? metricWeights : undefined,
    requiredCapabilities: capabilities.length > 0 ? capabilities : undefined,
  };
}

function toBuckets(drafts: BucketDraft[]): SampleCapBucket[] {
  return drafts.map((draft, index) => {
    const maxSamples = optionalNumber(draft.maxSamples);
    return {
      minSamples: requireNumber(draft.minSamples, `样本档 ${index + 1} 下限`),
      maxDelta: requireNumber(draft.maxDelta, `样本档 ${index + 1} 限幅`),
      label: draft.label.trim(),
      ...(maxSamples !== undefined ? { maxSamples } : {}),
    };
  });
}

function toPolicy(base: SelectionPolicyConfig, draft: PolicyDraft): SelectionPolicyConfig {
  const categories: Record<string, CategorySelectionRule> = {};
  for (const item of draft.categories) {
    const key = item.key.trim();
    if (key === '') {
      throw new DraftError('类别覆盖的名称不能为空');
    }
    if (key === 'default') {
      throw new DraftError('类别覆盖不能使用保留名 default');
    }
    categories[key] = toCategoryRule(base.categories?.[key] ?? base.defaultCategory, item, `类别 ${key}`);
  }
  const scoreSourceWeights: Record<string, number> = {};
  for (const source of SCORE_SOURCE_KEYS) {
    const value = optionalNumber(draft.scoreSourceWeights[source.key] ?? '');
    if (value !== undefined) {
      scoreSourceWeights[source.key] = value;
    }
  }
  return {
    ...base,
    name: draft.name.trim(),
    description: draft.description.trim(),
    baselineTotal: requireNumber(draft.baselineTotal, '基准总量'),
    enabled: draft.enabled,
    weights: {
      quality: requireNumber(draft.weights.quality, '质量权重'),
      cost: requireNumber(draft.weights.cost, '成本权重'),
      trackRecord: requireNumber(draft.weights.trackRecord, '实绩权重'),
      latency: requireNumber(draft.weights.latency, '时效权重'),
    },
    defaultCategory: toCategoryRule(base.defaultCategory, draft.defaultCategory, '默认类别'),
    // 类别覆盖与来源权重必须整体覆盖，删除全部条目时也要显式提交空集合。
    categories,
    feedback: {
      // 表单不编辑的等级权重与计入责任沿用原值，避免保存时丢失既有配置。
      ...base.feedback,
      enabled: draft.feedback.enabled,
      minSamples: requireNumber(draft.feedback.minSamples, '最小有效样本'),
      halfLifeDays: requireNumber(draft.feedback.halfLifeDays, '时间衰减半衰期'),
      versionDecayFactor: requireNumber(draft.feedback.versionDecayFactor, '版本衰减系数'),
      dedupeByTaskTier: draft.feedback.dedupeByTaskTier,
      includePartialAsPassWeight: requireNumber(draft.feedback.includePartialAsPassWeight, '部分完成折算权重'),
      ...(draft.feedback.buckets.length > 0 ? { buckets: toBuckets(draft.feedback.buckets) } : {}),
    },
    retry: {
      ...base.retry,
      maxReworkSameTier: requireNumber(draft.retry.maxReworkSameTier, '同档返工上限'),
      maxChannelSwitches: requireNumber(draft.retry.maxChannelSwitches, '换渠道上限'),
      maxEscalations: requireNumber(draft.retry.maxEscalations, '升档上限'),
      maxTotalAttempts: requireNumber(draft.retry.maxTotalAttempts, '总尝试上限'),
      maxBudgetOverrunRatio: requireNumber(draft.retry.maxBudgetOverrunRatio, '超额幅度上限'),
      maxThresholdStep: requireNumber(draft.retry.maxThresholdStep, '门槛上浮步长'),
      allowAutoDowngrade: draft.retry.allowAutoDowngrade,
    },
    legacyPriceMap: {
      ...base.legacyPriceMap,
      scale: requireNumber(draft.legacyPriceMap.scale, '旧价格映射系数'),
      baselineTotal: requireNumber(draft.legacyPriceMap.baselineTotal, '旧价格映射基准总量'),
      preserveOriginal: draft.legacyPriceMap.preserveOriginal,
      ...(draft.legacyPriceMap.formula.trim() !== '' ? { formula: draft.legacyPriceMap.formula.trim() } : {}),
      ...(draft.legacyPriceMap.note.trim() !== '' ? { note: draft.legacyPriceMap.note.trim() } : {}),
    },
    // 全部清空时提交空集合，由服务端补默认来源权重，不回退到本次编辑前的旧值。
    scoreSourceWeights,
    allowEstimatedScores: draft.allowEstimatedScores,
  };
}

function formatTimestamp(ms: number | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms <= 0) {
    return '未知';
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return '未知';
  }
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function NumberField({
  label, hint, value, onChange, step = 'any', placeholder = '未知',
}: {
  label: string;
  hint?: string;
  value: string;
  onChange: (next: string) => void;
  step?: string;
  placeholder?: string;
}) {
  return (
    <label className="ma-selection-policy__field">
      <span title={hint}>{label}</span>
      <input
        type="number"
        step={step}
        placeholder={placeholder}
        value={value}
        onChange={(event) => onChange(event.target.value)}
      />
    </label>
  );
}

function CategoryFields({
  draft, label, onChange,
}: {
  draft: CategoryDraft;
  label: string;
  onChange: (next: CategoryDraft) => void;
}) {
  return (
    <>
      <NumberField
        label="基分门槛"
        hint="类别基础能力门槛，0–100"
        value={draft.baseThreshold}
        onChange={(next) => onChange({ ...draft, baseThreshold: next })}
      />
      <NumberField
        label="门槛上限"
        hint="按任务特征抬升后的门槛上限"
        value={draft.maxThreshold}
        onChange={(next) => onChange({ ...draft, maxThreshold: next })}
      />
      <NumberField
        label="单次预算"
        hint="单次任务的相对成本预算，不维护余额或窗口"
        value={draft.baseBudget}
        onChange={(next) => onChange({ ...draft, baseBudget: next })}
      />
      <NumberField
        label="预算上限"
        hint="超额时的预算上限，不超过基准总量"
        value={draft.maxBudget}
        onChange={(next) => onChange({ ...draft, maxBudget: next })}
      />
      <NumberField
        label="难度门槛系数"
        hint="主观难度对门槛的缩放系数"
        value={draft.difficultyThresholdScale}
        onChange={(next) => onChange({ ...draft, difficultyThresholdScale: next })}
      />
      <NumberField
        label="重要性预算系数"
        hint="任务重要性对预算的缩放系数"
        value={draft.importanceBudgetScale}
        onChange={(next) => onChange({ ...draft, importanceBudgetScale: next })}
      />
      <NumberField
        label="参考实现折减"
        hint="有参考实现时降低门槛的分值"
        value={draft.referenceDiscount}
        onChange={(next) => onChange({ ...draft, referenceDiscount: next })}
      />
      <NumberField
        label="依赖抬升"
        hint="每项依赖抬升门槛的分值"
        value={draft.dependencyBoost}
        onChange={(next) => onChange({ ...draft, dependencyBoost: next })}
      />
      <NumberField
        label="主观升档上限"
        hint="允许主观升档时的最大抬升分值"
        value={draft.maxSubjectiveBoost}
        onChange={(next) => onChange({ ...draft, maxSubjectiveBoost: next })}
      />
      <label className="ma-selection-policy__check">
        <input
          type="checkbox"
          checked={draft.allowSubjectiveEscalation}
          onChange={(event) => onChange({ ...draft, allowSubjectiveEscalation: event.target.checked })}
        />
        <span title="关闭时主观难度不得把门槛抬过上限">允许主观升档</span>
      </label>
      {METRIC_KEYS.map(({ key, label: metricLabel }) => (
        <NumberField
          key={key}
          label={`${metricLabel} 权重`}
          hint={`${label} 内该指标的相对权重，留空表示沿用默认权重`}
          value={draft.metricWeights[key] ?? ''}
          onChange={(next) => onChange({ ...draft, metricWeights: { ...draft.metricWeights, [key]: next } })}
        />
      ))}
      <label className="ma-selection-policy__field ma-selection-policy__field--wide">
        <span title="英文逗号分隔，留空表示不要求额外能力">必要能力</span>
        <input
          type="text"
          value={draft.requiredCapabilities}
          placeholder="无"
          onChange={(event) => onChange({ ...draft, requiredCapabilities: event.target.value })}
        />
      </label>
    </>
  );
}

export function SelectionPolicy() {
  const [versions, setVersions] = useState<SelectionPolicyVersionItem[]>([]);
  const [loaded, setLoaded] = useState<SelectionPolicyVersionItem | null>(null);
  const [viewVersion, setViewVersion] = useState('0');
  const [draft, setDraft] = useState<PolicyDraft | null>(null);
  const [changeNote, setChangeNote] = useState('');
  const [loading, setLoading] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
  const [conflict, setConflict] = useState<SelectionPolicyVersionItem | null>(null);
  const loadQueryRef = useRef(createSelectionQuery());

  const load = useCallback((version: number) => {
    setLoading(true);
    setError('');
    setConflict(null);
    return loadQueryRef.current.run(
      (signal) => selectionPolicyGet(version > 0 ? { version } : {}, signal),
      (item) => {
        setLoaded(item);
        setDraft(toDraft(item.policy));
        setViewVersion(String(item.version));
        setLoading(false);
      },
      (err) => {
        setError(errorText(err));
        setLoading(false);
      },
    );
  }, []);

  const loadVersions = useCallback(() => {
    void selectionPolicyList().then(
      (res) => setVersions(res.versions),
      () => setVersions([]),
    );
  }, []);

  useEffect(() => load(0), [load]);
  useEffect(() => {
    loadVersions();
  }, [loadVersions]);

  // 其他窗口或命令行保存了新版本时刷新版本列表，不覆盖用户正在编辑的内容。
  useEffect(() => subscribeSelectionEvents((event) => {
    if (event.topic === TOPIC_SELECTION_POLICY_CHANGED) {
      loadVersions();
    }
  }), [loadVersions]);

  const baseHash = loaded?.policyHash ?? loaded?.policy.policyHash ?? '';
  const latestVersion = useMemo(
    () => versions.reduce((max, item) => Math.max(max, item.version), 0),
    [versions],
  );
  const isLatest = loaded !== null && (latestVersion === 0 || loaded.version === latestVersion);

  const handleSave = useCallback(async (force: boolean) => {
    if (!loaded || !draft || saving) {
      return;
    }
    setError('');
    setNotice('');
    let policy: SelectionPolicyConfig;
    try {
      policy = toPolicy(loaded.policy, draft);
    } catch (err) {
      setError(err instanceof DraftError ? err.message : errorText(err));
      return;
    }
    setSaving(true);
    try {
      if (!force) {
        // 保存前重读最新版本：版本或内容已变化时先展示冲突，由用户决定是否覆盖。
        const latest = await selectionPolicyGet({});
        const latestHash = latest.policyHash ?? latest.policy.policyHash ?? '';
        if (latest.version !== loaded.version || (baseHash !== '' && latestHash !== baseHash)) {
          setConflict(latest);
          setSaving(false);
          return;
        }
      }
      const saved = await selectionPolicySave({
        policy,
        ...(changeNote.trim() !== '' ? { changeNote: changeNote.trim() } : {}),
      });
      setConflict(null);
      setChangeNote('');
      setLoaded(saved);
      setDraft(toDraft(saved.policy));
      setViewVersion(String(saved.version));
      setNotice(`已保存为策略版本 v${saved.version}（内容未变化时复用既有版本）`);
      loadVersions();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setSaving(false);
    }
  }, [baseHash, changeNote, draft, loadVersions, loaded, saving]);

  const updateCategory = (index: number, next: CategoryDraft) => {
    if (!draft) {
      return;
    }
    setDraft({
      ...draft,
      categories: draft.categories.map((item, position) => (position === index ? next : item)),
    });
  };

  if (!draft || !loaded) {
    return (
      <section className="ma-selection-policy" aria-label="选型策略">
        {error !== '' && <p className="ma-executors__error" role="alert">{error}</p>}
        {!loading && error === '' && <p className="ma-executors__notice">正在读取选型策略…</p>}
      </section>
    );
  }

  return (
    <section className="ma-selection-policy" aria-label="选型策略">
      <div className="ma-selection-policy__head">
        <div className="ma-selection-policy__meta">
          <span>{`当前编辑 v${loaded.version}`}</span>
          <span>{`内容摘要 ${baseHash !== '' ? baseHash.slice(0, 12) : '未知'}`}</span>
          <span>{`更新时间 ${formatTimestamp(loaded.updatedAt ?? loaded.policy.updatedAt)}`}</span>
          {loaded.policy.updatedBy && <span>{`更新者 ${loaded.policy.updatedBy}`}</span>}
          {isLatest ? <Tag variant="ok">最新已提交</Tag> : <Tag variant="warn">历史版本</Tag>}
        </div>
        <div className="ma-selection-policy__actions">
          <label className="ma-selection-policy__field">
            <span title="查看任一历史版本；历史版本仍可保存为新版本">查看版本</span>
            <select
              value={viewVersion}
              disabled={loading || saving}
              onChange={(event) => {
                setViewVersion(event.target.value);
                void load(Number(event.target.value));
              }}
            >
              <option value="0">最新已提交</option>
              {versions.map((item) => (
                <option key={item.version} value={String(item.version)}>
                  v{item.version}
                </option>
              ))}
            </select>
          </label>
          <Button
            size="sm"
            variant="secondary"
            icon={<RefreshCw size={12} />}
            loading={loading}
            disabled={saving}
            onClick={() => void load(Number(viewVersion))}
          >
            重新读取
          </Button>
        </div>
      </div>

      <p className="ma-selection-policy__hint">
        策略只能由本表单保存；管理会话不能代用户修改策略。每次保存生成新版本，历史决策保留当时快照。
      </p>

      {error !== '' && <p className="ma-executors__error" role="alert">{error}</p>}
      {notice !== '' && <p className="ma-selection-policy__notice" role="status">{notice}</p>}

      {conflict && (
        <div className="ma-selection-policy__conflict" role="alert">
          <strong>{`检测到版本冲突：最新已提交为 v${conflict.version}，当前编辑基于 v${loaded.version}`}</strong>
          <p>
            {`最新内容摘要 ${(conflict.policyHash ?? conflict.policy.policyHash ?? '').slice(0, 12) || '未知'}`
              + `，更新时间 ${formatTimestamp(conflict.updatedAt ?? conflict.policy.updatedAt)}`
              + `${conflict.policy.changeNote ? `，变更说明：${conflict.policy.changeNote}` : ''}。`}
            载入最新版本会放弃本次未保存的修改；仍要保存会把当前内容作为新版本提交。
          </p>
          <div className="ma-selection-policy__actions">
            <Button size="sm" variant="secondary" disabled={saving} onClick={() => void load(0)}>
              载入最新版本
            </Button>
            <Button size="sm" variant="primary" loading={saving} onClick={() => void handleSave(true)}>
              仍以当前内容保存
            </Button>
          </div>
        </div>
      )}

      <fieldset className="ma-selection-policy__group">
        <legend>基本</legend>
        <div className="ma-selection-policy__grid">
          <label className="ma-selection-policy__field ma-selection-policy__field--wide">
            <span>名称</span>
            <input
              type="text"
              value={draft.name}
              onChange={(event) => setDraft({ ...draft, name: event.target.value })}
            />
          </label>
          <NumberField
            label="基准总量"
            hint="相对成本的默认基准总量，默认 100；不继承旧额度或刷新周期"
            value={draft.baselineTotal}
            onChange={(next) => setDraft({ ...draft, baselineTotal: next })}
          />
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.enabled}
              onChange={(event) => setDraft({ ...draft, enabled: event.target.checked })}
            />
            <span>启用该策略</span>
          </label>
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.allowEstimatedScores}
              onChange={(event) => setDraft({ ...draft, allowEstimatedScores: event.target.checked })}
            />
            <span title="关闭后估算分不参与能力比较">允许估算分参与比较</span>
          </label>
          <label className="ma-selection-policy__field ma-selection-policy__field--full">
            <span>说明</span>
            <input
              type="text"
              value={draft.description}
              onChange={(event) => setDraft({ ...draft, description: event.target.value })}
            />
          </label>
        </div>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>综合目标权重</legend>
        <div className="ma-selection-policy__grid">
          <NumberField
            label="质量"
            hint="合格候选比较时的质量权重"
            value={draft.weights.quality}
            onChange={(next) => setDraft({ ...draft, weights: { ...draft.weights, quality: next } })}
          />
          <NumberField
            label="成本"
            hint="相对成本权重"
            value={draft.weights.cost}
            onChange={(next) => setDraft({ ...draft, weights: { ...draft.weights, cost: next } })}
          />
          <NumberField
            label="实绩"
            hint="历史验收实绩权重"
            value={draft.weights.trackRecord}
            onChange={(next) => setDraft({ ...draft, weights: { ...draft.weights, trackRecord: next } })}
          />
          <NumberField
            label="时效"
            hint="耗时权重"
            value={draft.weights.latency}
            onChange={(next) => setDraft({ ...draft, weights: { ...draft.weights, latency: next } })}
          />
        </div>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>默认类别</legend>
        <div className="ma-selection-policy__grid">
          <label className="ma-selection-policy__field">
            <span title="任务未命中任何类别覆盖时使用的类别名">类别名</span>
            <input
              type="text"
              value={draft.defaultCategory.category}
              onChange={(event) => setDraft({
                ...draft,
                defaultCategory: { ...draft.defaultCategory, category: event.target.value },
              })}
            />
          </label>
          <CategoryFields
            draft={draft.defaultCategory}
            label="默认类别"
            onChange={(next) => setDraft({ ...draft, defaultCategory: next })}
          />
        </div>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>类别覆盖</legend>
        {draft.categories.length === 0 && (
          <p className="ma-selection-policy__empty">暂无类别覆盖，全部任务按默认类别求值。</p>
        )}
        {draft.categories.map((item, index) => (
          <div key={`${item.key}-${index}`} className="ma-selection-policy__category">
            <div className="ma-selection-policy__category-head">
              <label className="ma-selection-policy__field">
                <span>类别名</span>
                <input
                  type="text"
                  value={item.key}
                  onChange={(event) => updateCategory(index, { ...item, key: event.target.value, category: event.target.value })}
                />
              </label>
              <Button
                size="sm"
                variant="danger"
                onClick={() => setDraft({ ...draft, categories: draft.categories.filter((_, position) => position !== index) })}
              >
                删除该类别
              </Button>
            </div>
            <div className="ma-selection-policy__grid">
              <CategoryFields draft={item} label={`类别 ${item.key}`} onChange={(next) => updateCategory(index, next)} />
            </div>
          </div>
        ))}
        <Button
          size="sm"
          variant="secondary"
          onClick={() => setDraft({
            ...draft,
            categories: [...draft.categories, { ...draft.defaultCategory, key: '', category: '' }],
          })}
        >
          新增类别覆盖
        </Button>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>历史反馈修正与样本限幅</legend>
        <div className="ma-selection-policy__grid">
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.feedback.enabled}
              onChange={(event) => setDraft({
                ...draft,
                feedback: { ...draft.feedback, enabled: event.target.checked },
              })}
            />
            <span>启用历史修正</span>
          </label>
          <NumberField
            label="最小有效样本"
            hint="达到该有效样本数后才应用修正"
            value={draft.feedback.minSamples}
            step="1"
            onChange={(next) => setDraft({ ...draft, feedback: { ...draft.feedback, minSamples: next } })}
          />
          <NumberField
            label="时间衰减半衰期（天）"
            hint="按时间衰减样本的半衰期"
            value={draft.feedback.halfLifeDays}
            onChange={(next) => setDraft({ ...draft, feedback: { ...draft.feedback, halfLifeDays: next } })}
          />
          <NumberField
            label="版本衰减系数"
            hint="跨模型版本时的衰减系数，0–1"
            value={draft.feedback.versionDecayFactor}
            onChange={(next) => setDraft({ ...draft, feedback: { ...draft.feedback, versionDecayFactor: next } })}
          />
          <NumberField
            label="部分完成折算权重"
            hint="部分完成按通过折算的权重"
            value={draft.feedback.includePartialAsPassWeight}
            onChange={(next) => setDraft({ ...draft, feedback: { ...draft.feedback, includePartialAsPassWeight: next } })}
          />
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.feedback.dedupeByTaskTier}
              onChange={(event) => setDraft({
                ...draft,
                feedback: { ...draft.feedback, dedupeByTaskTier: event.target.checked },
              })}
            />
            <span title="同一任务同一档位只计一个样本">按任务与档位去重</span>
          </label>
        </div>
        <div className="ma-selection-policy__buckets">
          <div className="ma-selection-policy__buckets-head">
            <span>有效样本区间</span>
            <span>下限</span>
            <span>上限（留空为无上限）</span>
            <span>修正限幅</span>
            <span>标签</span>
            <span>操作</span>
          </div>
          {draft.feedback.buckets.map((bucket, index) => (
            <div key={`bucket-${index}`} className="ma-selection-policy__bucket">
              <span>{`第 ${index + 1} 档`}</span>
              <input
                type="number"
                step="1"
                aria-label={`样本档 ${index + 1} 下限`}
                value={bucket.minSamples}
                onChange={(event) => setDraft({
                  ...draft,
                  feedback: {
                    ...draft.feedback,
                    buckets: draft.feedback.buckets.map((item, position) => (position === index
                      ? { ...item, minSamples: event.target.value }
                      : item)),
                  },
                })}
              />
              <input
                type="number"
                step="1"
                placeholder="无上限"
                aria-label={`样本档 ${index + 1} 上限`}
                value={bucket.maxSamples}
                onChange={(event) => setDraft({
                  ...draft,
                  feedback: {
                    ...draft.feedback,
                    buckets: draft.feedback.buckets.map((item, position) => (position === index
                      ? { ...item, maxSamples: event.target.value }
                      : item)),
                  },
                })}
              />
              <input
                type="number"
                step="0.1"
                aria-label={`样本档 ${index + 1} 修正限幅`}
                value={bucket.maxDelta}
                onChange={(event) => setDraft({
                  ...draft,
                  feedback: {
                    ...draft.feedback,
                    buckets: draft.feedback.buckets.map((item, position) => (position === index
                      ? { ...item, maxDelta: event.target.value }
                      : item)),
                  },
                })}
              />
              <input
                type="text"
                aria-label={`样本档 ${index + 1} 标签`}
                value={bucket.label}
                onChange={(event) => setDraft({
                  ...draft,
                  feedback: {
                    ...draft.feedback,
                    buckets: draft.feedback.buckets.map((item, position) => (position === index
                      ? { ...item, label: event.target.value }
                      : item)),
                  },
                })}
              />
              <Button
                size="sm"
                variant="danger"
                onClick={() => setDraft({
                  ...draft,
                  feedback: {
                    ...draft.feedback,
                    buckets: draft.feedback.buckets.filter((_, position) => position !== index),
                  },
                })}
              >
                删除
              </Button>
            </div>
          ))}
          <Button
            size="sm"
            variant="secondary"
            onClick={() => setDraft({
              ...draft,
              feedback: {
                ...draft.feedback,
                buckets: [...draft.feedback.buckets, { minSamples: '', maxSamples: '', maxDelta: '', label: '' }],
              },
            })}
          >
            新增样本档
          </Button>
        </div>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>返工与升档上限</legend>
        <div className="ma-selection-policy__grid">
          <NumberField
            label="同档返工上限"
            hint="同一档位允许返工的次数"
            value={draft.retry.maxReworkSameTier}
            step="1"
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxReworkSameTier: next } })}
          />
          <NumberField
            label="换渠道上限"
            hint="限流等场景允许换渠道的次数，不升档"
            value={draft.retry.maxChannelSwitches}
            step="1"
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxChannelSwitches: next } })}
          />
          <NumberField
            label="升档上限"
            hint="能力不足时允许升档的次数"
            value={draft.retry.maxEscalations}
            step="1"
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxEscalations: next } })}
          />
          <NumberField
            label="总尝试上限"
            hint="同一任务累计尝试次数上限"
            value={draft.retry.maxTotalAttempts}
            step="1"
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxTotalAttempts: next } })}
          />
          <NumberField
            label="超额幅度上限"
            hint="单次预算可被突破的比例上限"
            value={draft.retry.maxBudgetOverrunRatio}
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxBudgetOverrunRatio: next } })}
          />
          <NumberField
            label="门槛上浮步长"
            hint="每次升档允许抬高门槛的分值"
            value={draft.retry.maxThresholdStep}
            onChange={(next) => setDraft({ ...draft, retry: { ...draft.retry, maxThresholdStep: next } })}
          />
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.retry.allowAutoDowngrade}
              onChange={(event) => setDraft({
                ...draft,
                retry: { ...draft.retry, allowAutoDowngrade: event.target.checked },
              })}
            />
            <span title="关闭时不会自动降到更低档位">允许自动降档</span>
          </label>
        </div>
      </fieldset>

      <fieldset className="ma-selection-policy__group">
        <legend>旧价格映射与评分来源权重</legend>
        <div className="ma-selection-policy__grid">
          <NumberField
            label="旧价格映射系数"
            hint="旧整数价格折算为相对成本的系数"
            value={draft.legacyPriceMap.scale}
            onChange={(next) => setDraft({ ...draft, legacyPriceMap: { ...draft.legacyPriceMap, scale: next } })}
          />
          <NumberField
            label="映射基准总量"
            hint="旧价格折算所依据的基准总量"
            value={draft.legacyPriceMap.baselineTotal}
            onChange={(next) => setDraft({ ...draft, legacyPriceMap: { ...draft.legacyPriceMap, baselineTotal: next } })}
          />
          <label className="ma-selection-policy__check">
            <input
              type="checkbox"
              checked={draft.legacyPriceMap.preserveOriginal}
              onChange={(event) => setDraft({
                ...draft,
                legacyPriceMap: { ...draft.legacyPriceMap, preserveOriginal: event.target.checked },
              })}
            />
            <span title="保留旧整数价格原值，仅作映射溯源">保留旧价格原值</span>
          </label>
          <label className="ma-selection-policy__field">
            <span>映射公式</span>
            <input
              type="text"
              value={draft.legacyPriceMap.formula}
              placeholder="未填写"
              onChange={(event) => setDraft({
                ...draft,
                legacyPriceMap: { ...draft.legacyPriceMap, formula: event.target.value },
              })}
            />
          </label>
          <label className="ma-selection-policy__field ma-selection-policy__field--wide">
            <span>映射说明</span>
            <input
              type="text"
              value={draft.legacyPriceMap.note}
              placeholder="未填写"
              onChange={(event) => setDraft({
                ...draft,
                legacyPriceMap: { ...draft.legacyPriceMap, note: event.target.value },
              })}
            />
          </label>
          {SCORE_SOURCE_KEYS.map(({ key, label }) => (
            <NumberField
              key={key}
              label={`${label} 权重`}
              hint="该来源评分的折算权重，0–1；留空表示未配置"
              value={draft.scoreSourceWeights[key] ?? ''}
              onChange={(next) => setDraft({
                ...draft,
                scoreSourceWeights: { ...draft.scoreSourceWeights, [key]: next },
              })}
            />
          ))}
        </div>
      </fieldset>

      <div className="ma-selection-policy__footer">
        <label className="ma-selection-policy__field ma-selection-policy__field--full">
          <span title={`变更说明最多 ${CHANGE_NOTE_MAX} 字`}>变更说明</span>
          <input
            type="text"
            maxLength={CHANGE_NOTE_MAX}
            value={changeNote}
            placeholder="可留空"
            onChange={(event) => setChangeNote(event.target.value)}
          />
        </label>
        <Button size="sm" variant="primary" loading={saving} onClick={() => void handleSave(false)}>
          保存为新版本
        </Button>
      </div>
    </section>
  );
}

export default SelectionPolicy;
