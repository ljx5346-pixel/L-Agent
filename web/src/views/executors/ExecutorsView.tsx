import { Fragment, useCallback, useEffect, useRef, useState } from 'react';
import {
  executorsList,
  executorsSessionCancel,
  executorsSessionGet,
  executorsSessionReset,
  executorsSessionSend,
  executorsTierCostClear,
  executorsTierDelete,
  executorsTierSave,
  executorsTierSetReadiness,
  subscribeTopic,
} from '../../api/client';
import {
  asRecord,
  errorText,
  parseSessionLogEvent,
  readArray,
  readString,
} from '../../api/parse';
import {
  EXECUTOR_READINESS_DISABLED,
  EXECUTOR_READINESS_READY,
  EXECUTOR_READINESS_STOPPED,
  SESSION_STATUS_RUNNING,
  SESSION_STREAM_REASONING,
  SESSION_STREAM_RESET,
  TOPIC_EXECUTORS_SESSION_EVENT,
  TOPIC_EXECUTORS_SESSION_STREAM,
  type ExecutorHostGroup,
  type ExecutorTierSelectionFields,
  type ExecutorTierItem,
  type ExecutorTierOverride,
  type MetricScoreSource,
  type MetricValue,
  type RelativeCost,
  type SessionLogEvent,
} from '../../api/types';
import {
  Button,
  ChevronRight,
  Cpu,
  Design,
  Dialog,
  Layers,
  Loader2,
  Play,
  Plus,
  RefreshCw,
  Settings,
  Square,
  Star,
  Tag,
  Trash2,
} from '../../components';
import { ChatFlow } from '../session/chat';
import {
  appendStreamDeltaToFlow,
  applyLogEventToFlow,
  createEmptyFlowState,
  rebuildFlowFromEvents,
  type ChatFlowState,
} from '../session/model';
import { COST_SOURCE_LABELS, METRIC_LABELS, SCORE_SOURCE_LABELS, costAmount, costTrace } from '../../api/selection';
import { CLIAccountsPanel } from './CLIAccountsPanel';
import { ModelRanks } from './ModelRanks';
import { SelectionPolicy } from './SelectionPolicy';
import { SelectionReplay } from './SelectionReplay';
import './ExecutorsView.css';

/** 目前只有 claude、codex 支持账号快照切换。 */
const CLI_ACCOUNT_SWITCHABLE_TOOLS = new Set(['claude', 'codex']);

const DEFAULT_ADMIN_SESSION_ID = 'executor-admin';

const PRICE_HINT = '相对单价，数值越低，成本越低';
const QUOTA_HINT = '单个模型的相对额度上限，数值越高，可用量越大';
const COST_HINT = '正小数相对成本，参与单次预算比较；留空表示未知，不以旧整数价格代替';
const SCORE_COLUMNS = [
  { key: 'intelligenceIndex', label: '智能', hint: '智能指数，综合能力评分' },
  { key: 'sweAtlasQna', label: 'SWE', hint: 'SWE-Atlas QnA，软件工程问答评分' },
  { key: 'terminalBench', label: 'TB', hint: 'Terminal-Bench，终端任务评分' },
  { key: 'frontierCode', label: 'FC', hint: 'FrontierCode，编程能力评分' },
] as const;

const EXECUTOR_TABS = [
  { id: 'list', label: '模型与档位', Icon: Layers },
  { id: 'policy', label: '选型策略', Icon: Settings },
  { id: 'ranking', label: '模型榜单', Icon: Star },
  { id: 'replay', label: '选型模拟', Icon: Play },
  { id: 'session', label: '管理会话', Icon: Cpu },
] as const;

function revealEditor(editor: HTMLDivElement | null) {
  editor?.scrollIntoView({ block: 'nearest' });
}

const QUICK_PROMPTS = [
  '列出当前已接入的下发器，指出缺少评分的档位',
  '帮我接入一个新的外部 CLI 下发器',
  '更新某个档位的评分',
] as const;

interface ProfileDraft {
  templateName: string;
  tierName: string;
  isNew: boolean;
  /** 相对成本（正小数）；留空表示未知，不以旧整数价格代替。 */
  relativeCost: string;
  costSourceNote: string;
  /** 加载时的成本来源与旧价原值，二次保存未改数值时保留原来源。 */
  originalCostSource: string;
  originalCostAmount: string;
  originalLegacyPrice?: number;
  modelFamily: string;
  modelId: string;
  version: string;
  reasoning: string;
  capabilities: string;
  hadCapabilities: boolean;
  metricSources: Record<string, string>;
  originalMetricScores: Record<string, MetricValue>;
}

interface TierDraft extends ProfileDraft {
  coord: string;
  price: string;
  tokenQuota: string;
  intelligenceIndex: string;
  sweAtlasQna: string;
  terminalBench: string;
  frontierCode: string;
  scoreSource: string;
  scoreSourceNote: string;
  readiness: string;
}

type OverrideCostMode = 'inherit' | 'custom' | 'unknown';

interface OverrideDraft extends ProfileDraft {
  provider: string;
  accountId: string;
  costMode: OverrideCostMode;
}

function toInputStr(value: number | null): string {
  if (value === null || !Number.isFinite(value)) {
    return '';
  }
  return String(value);
}

function parseOptionalFloat(raw: string): number | null {
  const s = raw.trim();
  if (s === '') {
    return null;
  }
  const n = Number(s);
  return Number.isFinite(n) ? n : null;
}

function parseIntOrZero(raw: string): number {
  const n = Number.parseInt(raw.trim(), 10);
  return Number.isFinite(n) ? n : 0;
}

function parseFloatOrZero(raw: string): number {
  const n = Number(raw.trim());
  return Number.isFinite(n) ? n : 0;
}

const METRIC_SOURCE_OPTIONS = [
  { value: '', label: '沿用档位来源' },
  ...Object.entries(SCORE_SOURCE_LABELS).map(([value, label]) => ({ value, label })),
];

const SCORE_SOURCE_OPTIONS = [
  { value: 'measured', label: '榜单实测' },
  { value: 'user_given', label: '用户给定' },
  { value: 'folded', label: '折算推导' },
] as const;

function formatCostEcho(cost?: RelativeCost): string {
  if (!cost) return '来源未知';
  const source = cost.source ? (COST_SOURCE_LABELS[cost.source] ?? cost.source) : '来源未知';
  const parts = [source];
  if (cost.legacyPrice != null) {
    parts.push(`旧价格原值 ${cost.legacyPrice}`);
  }
  return parts.join(' · ');
}

function overrideKeyLabel(override: Pick<ExecutorTierOverride, 'provider' | 'accountId'>): string {
  const provider = (override.provider ?? '').trim();
  const accountId = (override.accountId ?? '').trim();
  if (provider && accountId) return `渠道 ${provider} / 账号 ${accountId}`;
  if (provider) return `渠道 ${provider}（默认）`;
  if (accountId) return `账号 ${accountId}`;
  return '未指定渠道或账号';
}

function renderCostPill(cost: RelativeCost | undefined) {
  const amount = costAmount(cost);
  return (
    <span
      className={amount === null ? 'ma-executors__stopped-pill' : 'ma-executors__cost-pill'}
      title={cost ? costTrace(cost) : '未配置成本'}
    >
      {amount === null ? '成本未知' : `成本 ${amount}${cost?.unit ? ' ' + cost.unit : ''}`}
    </span>
  );
}

function profileDraft(templateName: string, tierName: string, profile?: ExecutorTierSelectionFields): ProfileDraft {
  const cost = profile?.relativeCost;
  const metricSources: Record<string, string> = {};
  for (const key of Object.keys(METRIC_LABELS)) {
    metricSources[key] = profile?.metricScores?.[key]?.source ?? profile?.metricSources?.[key] ?? '';
  }
  return {
    templateName,
    tierName,
    isNew: !profile,
    relativeCost: costAmount(cost) ?? '',
    costSourceNote: cost?.sourceNote ?? '',
    originalCostSource: cost?.source ?? '',
    originalCostAmount: costAmount(cost) ?? '',
    originalLegacyPrice: cost?.legacyPrice,
    modelFamily: profile?.modelFamily ?? '',
    modelId: profile?.modelId ?? '',
    version: profile?.version ?? '',
    reasoning: profile?.reasoning ?? '',
    capabilities: profile?.capabilities?.join(', ') ?? '',
    hadCapabilities: !!profile?.capabilities?.length,
    metricSources,
    originalMetricScores: profile?.metricScores ?? {},
  };
}

function profileParams(draft: ProfileDraft, mode: OverrideCostMode): ExecutorTierSelectionFields {
  const sourceNote = draft.costSourceNote.trim() || undefined;
  let relativeCost: RelativeCost | undefined;
  if (mode === 'custom') {
    const amount = Number(draft.relativeCost);
    if (!Number.isFinite(amount) || amount <= 0) throw new Error('相对成本必须是有限的正数');
    const legacy = draft.originalCostSource === 'legacy_price' && Number(draft.originalCostAmount) === amount;
    relativeCost = {
      known: true, amount, sourceNote,
      source: legacy ? 'legacy_price' : 'user_given',
      legacyPrice: legacy ? draft.originalLegacyPrice : undefined,
    };
  } else if (mode === 'unknown') {
    relativeCost = { known: false, source: 'unknown', sourceNote };
  }

  const metricSources: Record<string, MetricScoreSource> = {};
  const metricScores: Record<string, MetricValue> = {};
  for (const [key, value] of Object.entries(draft.metricSources)) {
    const source = value as MetricScoreSource | '';
    if (source) metricSources[key] = source;
    const existing = draft.originalMetricScores[key];
    // 服务端优先采用 metricScores 中的来源，保留说明时需同时同步来源。
    if (existing) metricScores[key] = { ...existing, source: source || undefined };
  }
  const capabilities = draft.capabilities.split(/[,，]/).map(value => value.trim()).filter(Boolean);
  return {
    relativeCost,
    metricSources,
    metricScores,
    capabilities: capabilities.length || draft.hadCapabilities ? capabilities : undefined,
    modelFamily: draft.modelFamily.trim() || undefined,
    modelId: draft.modelId.trim() || undefined,
    version: draft.version.trim() || undefined,
    reasoning: draft.reasoning.trim() || undefined,
  };
}

function MetricFields({ draft, onChange }: {
  draft: ProfileDraft;
  onChange: (sources: ProfileDraft['metricSources']) => void;
}) {
  return Object.entries(METRIC_LABELS).map(([key, label]) => {
    const note = draft.originalMetricScores[key]?.sourceNote;
    return (
      <label key={key} className="ma-executors__field">
        <span>{label} 来源</span>
        <select
          value={draft.metricSources[key] ?? ''}
          onChange={event => onChange({ ...draft.metricSources, [key]: event.target.value })}
        >
          {METRIC_SOURCE_OPTIONS.map(option => (
            <option key={option.value} value={option.value}>{option.label}</option>
          ))}
        </select>
        {note && <span className="ma-executors__editor-note">{note}</span>}
      </label>
    );
  });
}

function readinessOrder(tier: ExecutorTierItem) {
  if (tier.readiness === EXECUTOR_READINESS_READY) return 0;
  return tier.readiness === EXECUTOR_READINESS_STOPPED ? 2 : 1;
}

export interface ExecutorsViewProps {
  workspacePath?: string;
  onNotify?: (title: string, body: string) => void;
}

export function ExecutorsView({ workspacePath, onNotify }: ExecutorsViewProps) {
  const [activeTab, setActiveTab] = useState<typeof EXECUTOR_TABS[number]['id']>('list');
  const [hosts, setHosts] = useState<ExecutorHostGroup[]>([]);
  const [loading, setLoading] = useState(false);
  const [listError, setListError] = useState('');
  const [togglingKey, setTogglingKey] = useState('');
  const [expanded, setExpanded] = useState<string[]>([]);
  const [draft, setDraft] = useState<TierDraft | null>(null);
  const [savingDraft, setSavingDraft] = useState(false);
  const [overrideDraft, setOverrideDraft] = useState<OverrideDraft | null>(null);
  const [savingOverride, setSavingOverride] = useState(false);
  const [clearingOverrideKey, setClearingOverrideKey] = useState('');
  const [deletingKey, setDeletingKey] = useState('');

  const [flow, setFlow] = useState<ChatFlowState>(() => createEmptyFlowState());
  const [sessionId, setSessionId] = useState(DEFAULT_ADMIN_SESSION_ID);
  const [tier, setTier] = useState('');
  const [running, setRunning] = useState(false);
  const [sending, setSending] = useState(false);
  const [confirmReset, setConfirmReset] = useState(false);
  const [resetting, setResetting] = useState(false);
  const sessionBusy = running || sending || resetting;
  const sessionRevision = useRef(0);
  const [input, setInput] = useState('');
  const [sessionError, setSessionError] = useState('');
  const mountedRef = useRef(true);
  const sessionIdRef = useRef(DEFAULT_ADMIN_SESSION_ID);
  const lastSeqRef = useRef(0);
  const flowRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    sessionIdRef.current = sessionId;
  }, [sessionId]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const listRevision = useRef(0);
  const loadList = useCallback(async () => {
    const revision = ++listRevision.current;
    setLoading(true);
    setListError('');
    try {
      const res = await executorsList();
      if (!mountedRef.current || revision !== listRevision.current) {
        return;
      }
      setHosts(res.hosts);
    } catch (err) {
      if (!mountedRef.current || revision !== listRevision.current) {
        return;
      }
      const message = errorText(err);
      setListError(message);
      onNotify?.('读取下发器列表失败', message);
    } finally {
      if (mountedRef.current && revision === listRevision.current) {
        setLoading(false);
      }
    }
  }, [onNotify]);

  const loadSession = useCallback(async () => {
    const revision = ++sessionRevision.current;
    setSessionError('');
    try {
      const res = await executorsSessionGet({ sessionId: sessionIdRef.current, afterSeq: 0 });
      if (!mountedRef.current || revision !== sessionRevision.current) {
        return;
      }
      const events: SessionLogEvent[] = [];
      for (const raw of readArray(res.events) ?? []) {
        const ev = parseSessionLogEvent(raw);
        if (ev) {
          events.push(ev);
        }
      }
      lastSeqRef.current = Math.max(lastSeqRef.current, res.lastSeq, events.at(-1)?.seq ?? 0);
      if (res.sessionId !== '') {
        sessionIdRef.current = res.sessionId;
        setSessionId(res.sessionId);
      }
      setTier(res.tier ?? '');
      setRunning(res.status === SESSION_STATUS_RUNNING);
      setFlow(rebuildFlowFromEvents(events));
    } catch (err) {
      if (!mountedRef.current || revision !== sessionRevision.current) {
        return;
      }
      setSessionError(errorText(err));
    }
  }, []);

  useEffect(() => {
    void loadList();
    void loadSession();
  }, [loadList, loadSession]);

  useEffect(() => {
    const offStream = subscribeTopic(TOPIC_EXECUTORS_SESSION_STREAM, (event) => {
      const payload = asRecord(event.data);
      if ((readString(payload?.sessionId) ?? '') !== sessionIdRef.current) {
        return;
      }
      const rawKind = readString(payload?.kind);
      const kind = rawKind === SESSION_STREAM_REASONING || rawKind === SESSION_STREAM_RESET ? rawKind : 'text';
      setFlow((prev) => appendStreamDeltaToFlow(prev, kind, readString(payload?.delta) ?? ''));
    });
    const offEvent = subscribeTopic(TOPIC_EXECUTORS_SESSION_EVENT, (event) => {
      const payload = asRecord(event.data);
      if ((readString(payload?.sessionId) ?? '') !== sessionIdRef.current) {
        return;
      }
      const ev = parseSessionLogEvent(payload?.event);
      if (!ev || ev.seq <= lastSeqRef.current) {
        return;
      }
      lastSeqRef.current = ev.seq;
      setFlow((prev) => applyLogEventToFlow(prev, ev));
      if (ev.type === 'turn.start') {
        setRunning(true);
      } else if (ev.type === 'turn.end') {
        setRunning(false);
        void loadList();
      }
    });
    return () => {
      offStream();
      offEvent();
    };
  }, [loadList]);

  useEffect(() => {
    const el = flowRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [flow.items]);

  const handleToggleReadiness = useCallback(
    async (templateName: string, row: ExecutorTierItem) => {
      const key = `${templateName}::${row.tierName}`;
      if (togglingKey !== '') {
        return;
      }
      const nextReadiness =
        row.readiness === EXECUTOR_READINESS_READY
          ? EXECUTOR_READINESS_DISABLED
          : EXECUTOR_READINESS_READY;
      setTogglingKey(key);
      setListError('');
      try {
        const updated = await executorsTierSetReadiness({
          templateName,
          tierName: row.tierName,
          readiness: nextReadiness,
        });
        if (!mountedRef.current) {
          return;
        }
        setHosts((prev) =>
          prev.map((group) => ({
            ...group,
            templates: group.templates.map((tpl) =>
              tpl.name !== templateName
                ? tpl
                : {
                    ...tpl,
                    tiers: tpl.tiers.map((item) =>
                      item.tierName === row.tierName ? { ...item, ...updated } : item,
                    ),
                  },
            ),
          })),
        );
      } catch (err) {
        if (!mountedRef.current) {
          return;
        }
        const message = errorText(err);
        setListError(message);
        onNotify?.('切换模型状态失败', message);
      } finally {
        if (mountedRef.current) {
          setTogglingKey('');
        }
      }
    },
    [onNotify, togglingKey],
  );

  const openEdit = useCallback((templateName: string, row: ExecutorTierItem) => {
    setListError('');
    setOverrideDraft(null);
    setDraft({
      ...profileDraft(templateName, row.tierName, row),
      coord: row.coord,
      price: String(row.price),
      tokenQuota: String(row.tokenQuota),
      intelligenceIndex: row.intelligenceIndex > 0 ? String(row.intelligenceIndex) : '',
      sweAtlasQna: toInputStr(row.sweAtlasQna),
      terminalBench: toInputStr(row.terminalBench),
      frontierCode: toInputStr(row.frontierCode),
      scoreSource: row.scoreSource || 'user_given',
      scoreSourceNote: row.scoreSourceNote ?? '',
      readiness: row.readiness || EXECUTOR_READINESS_READY,
    });
  }, []);

  const openNewTier = useCallback((templateName: string) => {
    setListError('');
    setOverrideDraft(null);
    setDraft({
      ...profileDraft(templateName, ''),
      coord: `${templateName} `,
      price: '1',
      tokenQuota: '60',
      intelligenceIndex: '',
      sweAtlasQna: '',
      terminalBench: '',
      frontierCode: '',
      scoreSource: 'user_given',
      scoreSourceNote: '',
      readiness: EXECUTOR_READINESS_READY,
    });
  }, []);

  const openNewOverride = useCallback((templateName: string, tierName: string) => {
    setListError('');
    setOverrideDraft({
      ...profileDraft(templateName, tierName),
      provider: '',
      accountId: '',
      costMode: 'inherit',
    });
  }, []);

  const openEditOverride = useCallback((templateName: string, tierName: string, ov: ExecutorTierOverride) => {
    setListError('');
    const cost = ov.relativeCost;
    setOverrideDraft({
      ...profileDraft(templateName, tierName, ov),
      provider: ov.provider ?? '',
      accountId: ov.accountId ?? '',
      costMode: !cost || cost.source === 'inherit' ? 'inherit' : cost.known ? 'custom' : 'unknown',
    });
  }, []);

  const handleSaveDraft = useCallback(async () => {
    if (!draft || savingDraft) {
      return;
    }
    const tierName = draft.tierName.trim();
    if (tierName === '') {
      setListError('模型/档位名称不能为空');
      return;
    }
    if (draft.isNew && hosts.some(group => group.templates.some(template =>
      template.name === draft.templateName && template.tiers.some(row => row.tierName === tierName)))) {
      setListError('档位已存在，请在对应行编辑');
      return;
    }
    setSavingDraft(true);
    setListError('');
    try {
      await executorsTierSave({
        templateName: draft.templateName,
        tierName,
        coord: draft.coord.trim(),
        price: parseIntOrZero(draft.price),
        tokenQuota: parseIntOrZero(draft.tokenQuota),
        intelligenceIndex: parseFloatOrZero(draft.intelligenceIndex),
        sweAtlasQna: parseOptionalFloat(draft.sweAtlasQna),
        terminalBench: parseOptionalFloat(draft.terminalBench),
        frontierCode: parseOptionalFloat(draft.frontierCode),
        scoreSource: draft.scoreSource || 'user_given',
        ...(draft.scoreSourceNote.trim() !== '' ? { scoreSourceNote: draft.scoreSourceNote.trim() } : {}),
        readiness: draft.readiness || EXECUTOR_READINESS_READY,
        ...profileParams(draft, draft.relativeCost.trim() ? 'custom' : 'unknown'),
      });
      if (!mountedRef.current) {
        return;
      }
      setDraft(null);
      setOverrideDraft(null);
      await loadList();
    } catch (err) {
      if (!mountedRef.current) {
        return;
      }
      const message = errorText(err);
      setListError(message);
      onNotify?.('保存模型配置失败', message);
    } finally {
      if (mountedRef.current) {
        setSavingDraft(false);
      }
    }
  }, [draft, hosts, loadList, onNotify, savingDraft]);

  const handleSaveOverride = useCallback(async (row: ExecutorTierItem) => {
    if (!overrideDraft || savingOverride) {
      return;
    }
    const provider = overrideDraft.provider.trim();
    const accountId = overrideDraft.accountId.trim();
    if (provider === '' && accountId === '') {
      setListError('渠道与账号至少填写一项才能保存覆盖配置');
      return;
    }
    if (overrideDraft.isNew && row.overrides?.some(ov =>
      (ov.provider ?? '') === provider && (ov.accountId ?? '') === accountId)) {
      setListError('该渠道与账号已有覆盖，请编辑已有配置');
      return;
    }
    setSavingOverride(true);
    setListError('');
    try {
      await executorsTierSave({
        templateName: overrideDraft.templateName,
        tierName: overrideDraft.tierName,
        coord: row.coord,
        price: row.price,
        tokenQuota: row.tokenQuota,
        intelligenceIndex: row.intelligenceIndex,
        sweAtlasQna: row.sweAtlasQna,
        terminalBench: row.terminalBench,
        frontierCode: row.frontierCode,
        scoreSource: row.scoreSource,
        scoreSourceNote: row.scoreSourceNote,
        readiness: row.readiness,
        provider: provider || undefined,
        accountId: accountId || undefined,
        ...profileParams(overrideDraft, overrideDraft.costMode),
      });
      if (!mountedRef.current) {
        return;
      }
      setOverrideDraft(null);
      await loadList();
    } catch (err) {
      if (!mountedRef.current) {
        return;
      }
      const message = errorText(err);
      setListError(message);
      onNotify?.('保存覆盖配置失败', message);
    } finally {
      if (mountedRef.current) {
        setSavingOverride(false);
      }
    }
  }, [loadList, onNotify, overrideDraft, savingOverride]);

  const handleClearOverride = useCallback(
    async (templateName: string, tierName: string, ov: ExecutorTierOverride) => {
      const provider = ov.provider ?? '';
      const accountId = ov.accountId ?? '';
      const key = `${templateName}::${tierName}::${provider}::${accountId}`;
      if (clearingOverrideKey !== '') return;
      setClearingOverrideKey(key);
      setListError('');
      try {
        await executorsTierCostClear({
          templateName,
          tierName,
          ...(provider !== '' ? { provider } : {}),
          ...(accountId !== '' ? { accountId } : {}),
        });
        if (!mountedRef.current) return;
        if (
          overrideDraft
          && overrideDraft.templateName === templateName
          && overrideDraft.tierName === tierName
          && overrideDraft.provider.trim() === provider.trim()
          && overrideDraft.accountId.trim() === accountId.trim()
        ) {
          setOverrideDraft(null);
        }
        await loadList();
      } catch (err) {
        if (!mountedRef.current) return;
        const message = errorText(err);
        setListError(message);
        onNotify?.('清除覆盖配置失败', message);
      } finally {
        if (mountedRef.current) {
          setClearingOverrideKey('');
        }
      }
    },
    [clearingOverrideKey, loadList, onNotify, overrideDraft],
  );

  const handleDeleteTier = useCallback(
    async (templateName: string, tierName: string) => {
      const key = `${templateName}::${tierName}`;
      if (deletingKey !== '') {
        return;
      }
      setDeletingKey(key);
      setListError('');
      try {
        await executorsTierDelete({ templateName, tierName });
        if (!mountedRef.current) {
          return;
        }
        if (draft && draft.templateName === templateName && draft.tierName === tierName) {
          setDraft(null);
        }
        await loadList();
      } catch (err) {
        if (!mountedRef.current) {
          return;
        }
        const message = errorText(err);
        setListError(message);
        onNotify?.('删除模型档位失败', message);
      } finally {
        if (mountedRef.current) {
          setDeletingKey('');
        }
      }
    },
    [deletingKey, draft, loadList, onNotify],
  );

  const send = useCallback(
    async (content: string) => {
      const text = content.trim();
      if (text === '' || sessionBusy || confirmReset) {
        return;
      }
      setSending(true);
      setSessionError('');
      setInput('');
      try {
        const res = await executorsSessionSend({ sessionId: sessionIdRef.current, content: text });
        if (!mountedRef.current) {
          return;
        }
        if (res.sessionId !== '') {
          sessionIdRef.current = res.sessionId;
          setSessionId(res.sessionId);
        }
        setTier(res.tier || tier);
        setRunning(res.status === SESSION_STATUS_RUNNING);
      } catch (err) {
        if (!mountedRef.current) {
          return;
        }
        const message = errorText(err);
        setSessionError(message);
        setInput(text);
        onNotify?.('发送指令失败', message);
      } finally {
        if (mountedRef.current) {
          setSending(false);
        }
      }
    },
    [onNotify, sessionBusy, confirmReset, tier],
  );

  async function resetSession() {
    if (sessionBusy) return;
    setConfirmReset(false);
    setResetting(true);
    setSessionError('');
    try {
      const res = await executorsSessionReset({ sessionId: sessionIdRef.current });
      if (!mountedRef.current) return;
      // 重置后会话 ID 不变，旧快照即使晚到也不能覆盖新对话，事件序号从头开始。
      sessionRevision.current++;
      lastSeqRef.current = 0;
      setFlow(createEmptyFlowState());
      setTier(res.tier ?? '');
      setRunning(false);
    } catch (err) {
      if (mountedRef.current) setSessionError(errorText(err));
    } finally {
      if (mountedRef.current) setResetting(false);
    }
  }

  const cancel = useCallback(async () => {
    setSessionError('');
    try {
      await executorsSessionCancel({ sessionId: sessionIdRef.current });
      if (mountedRef.current) {
        setRunning(false);
      }
    } catch (err) {
      if (mountedRef.current) {
        setSessionError(errorText(err));
      }
    }
  }, []);

  // 新接入但还没录入档位的工具排在已启用与全部停用的组之间。
  const allTemplates = hosts.flatMap((group) => group.templates).map((tpl) => {
    const enabledCount = tpl.tiers.filter((tier) => tier.readiness === EXECUTOR_READINESS_READY).length;
    return {
      ...tpl,
      enabledCount,
      order: enabledCount ? 0 : tpl.tiers.length ? 2 : 1,
      tiers: [...tpl.tiers].sort((a, b) => readinessOrder(a) - readinessOrder(b)),
    };
  }).sort((a, b) => a.order - b.order);
  const totalTiers = allTemplates.reduce((sum, tpl) => sum + tpl.tiers.length, 0);
  const readyTiers = allTemplates.reduce((sum, tpl) => sum + tpl.enabledCount, 0);
  const hasSessionMessages =
    flow.items.length > 0 || flow.approvals.length > 0 || flow.questions.length > 0 || flow.turnActive;

  const editingBusy = savingDraft || savingOverride || clearingOverrideKey !== '' || deletingKey !== '';
  const renderDraftForm = (activeDraft: TierDraft, row?: ExecutorTierItem, example?: string) => {
    const scoreSourceOptions = SCORE_SOURCE_OPTIONS.some((opt) => opt.value === activeDraft.scoreSource)
      ? SCORE_SOURCE_OPTIONS
      : [...SCORE_SOURCE_OPTIONS, { value: activeDraft.scoreSource, label: activeDraft.scoreSource }];
    const overrides = row?.overrides ?? [];
    const activeOverride = overrideDraft
      && overrideDraft.templateName === activeDraft.templateName
      && overrideDraft.tierName === activeDraft.tierName
      ? overrideDraft
      : null;

    return (
      <div ref={revealEditor} className="ma-executors__editor" inert={editingBusy}>
        <div className="ma-executors__editor-grid">
          {activeDraft.isNew && (
            <label className="ma-executors__field ma-executors__field--wide">
              <span>模型名称</span>
              <input
                type="text"
                autoFocus
                placeholder="例如 GPT-6.3 Astra high"
                value={activeDraft.tierName}
                onChange={(e) => setDraft({ ...activeDraft, tierName: e.target.value })}
              />
            </label>
          )}
          <label className="ma-executors__field ma-executors__field--full">
            <span>启动命令{example && <small>例如 {example}</small>}</span>
            <input
              type="text"
              autoFocus={!activeDraft.isNew}
              value={activeDraft.coord}
              onChange={(e) => setDraft({ ...activeDraft, coord: e.target.value })}
            />
          </label>
          <label className="ma-executors__field">
            <span title="禁用和停用都不参与选型，停用会在列表中额外标记">状态</span>
            <select
              value={activeDraft.readiness}
              onChange={(e) => setDraft({ ...activeDraft, readiness: e.target.value })}
            >
              <option value={EXECUTOR_READINESS_READY}>启用</option>
              <option value={EXECUTOR_READINESS_DISABLED}>禁用（暂不可用）</option>
              <option value={EXECUTOR_READINESS_STOPPED}>停用（列表标记）</option>
            </select>
          </label>
          <label className="ma-executors__field">
            <span title={PRICE_HINT}>单价</span>
            <input
              type="number"
              value={activeDraft.price}
              onChange={(e) => setDraft({ ...activeDraft, price: e.target.value })}
            />
          </label>
          <label className="ma-executors__field">
            <span title={QUOTA_HINT}>额度</span>
            <input
              type="number"
              value={activeDraft.tokenQuota}
              onChange={(e) => setDraft({ ...activeDraft, tokenQuota: e.target.value })}
            />
          </label>
          {SCORE_COLUMNS.map(({ key, label, hint }) => (
            <label key={key} className="ma-executors__field">
              <span title={hint}>{label}</span>
              <input
                type="number"
                step="0.1"
                placeholder="—"
                value={activeDraft[key]}
                onChange={(e) => setDraft({ ...activeDraft, [key]: e.target.value })}
              />
            </label>
          ))}
        </div>

        <div className="ma-executors__editor-section">
          <div className="ma-executors__editor-head">
            <span className="ma-executors__editor-title">档位默认成本与模型标识</span>
            <span className="ma-executors__editor-note">
              {`成本来源：${formatCostEcho(row?.relativeCost)}`}
            </span>
          </div>
          <div className="ma-executors__editor-grid">
            <label className="ma-executors__field">
              <span title={COST_HINT}>相对成本</span>
              <input
                type="number"
                step="any"
                min="0"
                placeholder="未知"
                value={activeDraft.relativeCost}
                onChange={(e) => setDraft({ ...activeDraft, relativeCost: e.target.value })}
              />
            </label>
            <label className="ma-executors__field ma-executors__field--wide">
              <span title="成本口径说明，如折算依据或补录原因">成本说明</span>
              <input
                type="text"
                placeholder="未填写"
                value={activeDraft.costSourceNote}
                onChange={(e) => setDraft({ ...activeDraft, costSourceNote: e.target.value })}
              />
            </label>
            <label className="ma-executors__field">
              <span title="模型家族，与模型版本独立">模型家族</span>
              <input
                type="text"
                placeholder="未知"
                value={activeDraft.modelFamily}
                onChange={(e) => setDraft({ ...activeDraft, modelFamily: e.target.value })}
              />
            </label>
            <label className="ma-executors__field">
              <span title="模型标识">模型 ID</span>
              <input
                type="text"
                placeholder="未知"
                value={activeDraft.modelId}
                onChange={(e) => setDraft({ ...activeDraft, modelId: e.target.value })}
              />
            </label>
            <label className="ma-executors__field">
              <span title="模型版本，与策略版本独立">模型版本</span>
              <input
                type="text"
                placeholder="未知"
                value={activeDraft.version}
                onChange={(e) => setDraft({ ...activeDraft, version: e.target.value })}
              />
            </label>
            <label className="ma-executors__field">
              <span title="实际下发的推理档">推理档</span>
              <input
                type="text"
                placeholder="未指定"
                value={activeDraft.reasoning}
                onChange={(e) => setDraft({ ...activeDraft, reasoning: e.target.value })}
              />
            </label>
            <label className="ma-executors__field ma-executors__field--wide">
              <span title="英文逗号分隔，留空表示不声明额外能力">能力</span>
              <input
                type="text"
                placeholder="无"
                value={activeDraft.capabilities}
                onChange={(e) => setDraft({ ...activeDraft, capabilities: e.target.value })}
              />
            </label>
          </div>
        </div>

        <div className="ma-executors__editor-section">
          <span className="ma-executors__editor-title">评分来源</span>
          <div className="ma-executors__editor-grid">
            <label className="ma-executors__field">
              <span title="档位整体评分来源">档位来源</span>
              <select
                value={activeDraft.scoreSource}
                onChange={(e) => setDraft({ ...activeDraft, scoreSource: e.target.value })}
              >
                {scoreSourceOptions.map((option) => (
                  <option key={option.value} value={option.value}>{option.label}</option>
                ))}
              </select>
            </label>
            <label className="ma-executors__field ma-executors__field--wide">
              <span title="榜单出处、折算公式或补录依据">来源说明</span>
              <input
                type="text"
                placeholder="未填写"
                value={activeDraft.scoreSourceNote}
                onChange={(e) => setDraft({ ...activeDraft, scoreSourceNote: e.target.value })}
              />
            </label>
            <MetricFields
              draft={activeDraft}
              onChange={metricSources => setDraft({ ...activeDraft, metricSources })}
            />
          </div>
        </div>

        <div className="ma-executors__editor-actions">
          {!activeDraft.isNew && (
            <Button
              size="sm"
              variant="danger"
              icon={<Trash2 size={12} />}
              loading={deletingKey === `${activeDraft.templateName}::${activeDraft.tierName}`}
              onClick={() => void handleDeleteTier(activeDraft.templateName, activeDraft.tierName)}
            >
              删除
            </Button>
          )}
          <div className="ma-executors__editor-right">
            <Button
              size="sm"
              variant="secondary"
              disabled={savingDraft}
              onClick={() => {
                setDraft(null);
                setOverrideDraft(null);
              }}
            >
              取消
            </Button>
            <Button size="sm" variant="primary" loading={savingDraft} disabled={!!activeOverride} onClick={() => void handleSaveDraft()}>
              保存档位默认
            </Button>
          </div>
        </div>

        {!activeDraft.isNew && (
          <div className="ma-executors__editor-section">
            <div className="ma-executors__editor-head">
              <span className="ma-executors__editor-title">
                渠道与账号覆盖
                <span className="ma-executors__editor-note">优先级：账号覆盖 &gt; 渠道默认 &gt; 档位默认</span>
              </span>
              <Button
                size="sm"
                variant="secondary"
                icon={<Plus size={12} />}
                disabled={savingOverride}
                onClick={() => openNewOverride(activeDraft.templateName, activeDraft.tierName)}
              >
                添加覆盖
              </Button>
            </div>

            {overrides.length > 0 && (
              <div className="ma-executors__override-list">
                {overrides.map((ov) => {
                  const key = `${activeDraft.templateName}::${activeDraft.tierName}::${ov.provider ?? ''}::${ov.accountId ?? ''}`;
                  const isOvEditing = activeOverride !== null
                    && !activeOverride.isNew
                    && activeOverride.provider === (ov.provider ?? '')
                    && activeOverride.accountId === (ov.accountId ?? '');
                  const meta = [
                    ov.modelId ? `模型 ${ov.modelId}` : '',
                    ov.version ? `v${ov.version}` : '',
                    ov.reasoning ? `推理 ${ov.reasoning}` : '',
                    `来源 ${formatCostEcho(ov.relativeCost)}`,
                  ].filter(Boolean).join(' · ');
                  return (
                    <div key={key} className={isOvEditing ? 'ma-executors__override-row is-editing' : 'ma-executors__override-row'}>
                      <div className="ma-executors__override-info">
                        <span className="ma-executors__override-key">{overrideKeyLabel(ov)}</span>
                        {renderCostPill(ov.relativeCost)}
                        <span className="ma-executors__override-meta">{meta}</span>
                      </div>
                      <div className="ma-executors__override-actions">
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={clearingOverrideKey === key}
                          onClick={() => openEditOverride(activeDraft.templateName, activeDraft.tierName, ov)}
                        >
                          编辑
                        </Button>
                        <Button
                          size="sm"
                          variant="danger"
                          loading={clearingOverrideKey === key}
                          disabled={clearingOverrideKey !== '' && clearingOverrideKey !== key}
                          onClick={() => void handleClearOverride(activeDraft.templateName, activeDraft.tierName, ov)}
                        >
                          清除覆盖
                        </Button>
                      </div>
                    </div>
                  );
                })}
              </div>
            )}

            {overrides.length === 0 && !activeOverride && (
              <p className="ma-executors__editor-note">当前没有渠道或账号覆盖，全部请求沿用档位默认值。</p>
            )}

            {activeOverride && row && (
              <div className="ma-executors__override-form">
                <div className="ma-executors__editor-head">
                  <span className="ma-executors__editor-title">
                    {activeOverride.isNew ? '新增覆盖' : `编辑覆盖：${overrideKeyLabel(activeOverride)}`}
                  </span>
                  {!activeOverride.isNew && (
                    <span className="ma-executors__editor-note">
                      {`原来源：${COST_SOURCE_LABELS[activeOverride.originalCostSource] ?? (activeOverride.originalCostSource || '继承上级')}`
                        + (activeOverride.originalLegacyPrice != null ? ` · 旧价格原值 ${activeOverride.originalLegacyPrice}` : '')}
                    </span>
                  )}
                </div>
                <div className="ma-executors__editor-grid">
                  <label className="ma-executors__field">
                    <span>渠道</span>
                    <input
                      type="text"
                      disabled={!activeOverride.isNew}
                      placeholder="例如 openai"
                      value={activeOverride.provider}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, provider: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span>账号</span>
                    <input
                      type="text"
                      disabled={!activeOverride.isNew}
                      placeholder="留空为渠道默认"
                      value={activeOverride.accountId}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, accountId: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span title="沿用上级只继承成本，清除覆盖会移除该键的所有配置">成本方式</span>
                    <select
                      value={activeOverride.costMode}
                      onChange={(e) => setOverrideDraft({
                        ...activeOverride,
                        costMode: e.target.value as OverrideCostMode,
                      })}
                    >
                      <option value="inherit">沿用上级</option>
                      <option value="custom">指定小数成本</option>
                      <option value="unknown">显式未知</option>
                    </select>
                  </label>
                  <label className="ma-executors__field">
                    <span title={COST_HINT}>覆盖相对成本</span>
                    <input
                      type="number"
                      step="any"
                      min="0"
                      disabled={activeOverride.costMode !== 'custom'}
                      placeholder={activeOverride.costMode === 'custom' ? '正小数' : activeOverride.costMode === 'unknown' ? '未知' : '沿用上级'}
                      value={activeOverride.costMode === 'custom' ? activeOverride.relativeCost : ''}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, relativeCost: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field ma-executors__field--wide">
                    <span>成本说明</span>
                    <input
                      type="text"
                      disabled={activeOverride.costMode === 'inherit'}
                      placeholder={activeOverride.costMode === 'inherit' ? '沿用上级' : '未填写'}
                      value={activeOverride.costMode === 'inherit' ? '' : activeOverride.costSourceNote}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, costSourceNote: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span>模型家族（可选）</span>
                    <input
                      type="text"
                      placeholder="沿用上级"
                      value={activeOverride.modelFamily}
                      onChange={e => setOverrideDraft({ ...activeOverride, modelFamily: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span>模型 ID（可选）</span>
                    <input
                      type="text"
                      placeholder="沿用上级"
                      value={activeOverride.modelId}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, modelId: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span>模型版本（可选）</span>
                    <input
                      type="text"
                      placeholder="沿用上级"
                      value={activeOverride.version}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, version: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field">
                    <span>推理档（可选）</span>
                    <input
                      type="text"
                      placeholder="沿用上级"
                      value={activeOverride.reasoning}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, reasoning: e.target.value })}
                    />
                  </label>
                  <label className="ma-executors__field ma-executors__field--wide">
                    <span>能力（可选，逗号分隔）</span>
                    <input
                      type="text"
                      placeholder="沿用上级"
                      value={activeOverride.capabilities}
                      onChange={(e) => setOverrideDraft({ ...activeOverride, capabilities: e.target.value })}
                    />
                  </label>
                  <MetricFields
                    draft={activeOverride}
                    onChange={metricSources => setOverrideDraft({ ...activeOverride, metricSources })}
                  />
                </div>
                <div className="ma-executors__editor-actions">
                  <div className="ma-executors__editor-right">
                    <Button size="sm" variant="secondary" disabled={savingOverride} onClick={() => setOverrideDraft(null)}>
                      取消
                    </Button>
                    <Button size="sm" variant="primary" loading={savingOverride} onClick={() => void handleSaveOverride(row)}>
                      保存覆盖
                    </Button>
                  </div>
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    );
  };

  return (
    <div className="ma-executors">
      <header className="ma-executors__header">
        <div className="ma-executors__tabs" role="tablist" aria-label="下发器管理视图">
          {EXECUTOR_TABS.map(({ id, label, Icon }) => (
            <button
              key={id}
              type="button"
              role="tab"
              aria-selected={activeTab === id}
              className={activeTab === id ? 'ma-executors__tab ma-executors__tab--active' : 'ma-executors__tab'}
              onClick={() => {
                if (activeTab === 'session' && id !== 'session') void loadList();
                setActiveTab(id);
              }}
            >
              <Icon size={13} aria-hidden="true" />
              <span>{label}</span>
              {id === 'session' && running && <span className="ma-executors__dot" aria-label="运行中" />}
            </button>
          ))}
        </div>

        <div className="ma-executors__toolbar">
          {activeTab === 'list' ? (
            <>
              <span className="ma-executors__summary">
                {`${readyTiers} / ${totalTiers} 已启用`}
              </span>
              <Button
                size="sm"
                variant="secondary"
                icon={<RefreshCw size={12} />}
                loading={loading}
                onClick={() => void loadList()}
              >
                刷新
              </Button>
            </>
          ) : activeTab === 'session' ? (
            <>
              {tier !== '' && <span className="ma-executors__summary">{`当前档位：${tier}`}</span>}
              {running && (
                <span className="ma-executors__running" role="status">
                  <Loader2 size={12} aria-hidden="true" />
                  <span>运行中</span>
                </span>
              )}
              <Button
                size="sm"
                variant="secondary"
                icon={<Plus size={12} />}
                loading={resetting}
                disabled={sessionBusy}
                onClick={() => setConfirmReset(true)}
              >
                新建会话
              </Button>
            </>
          ) : null}
        </div>
      </header>

      {activeTab !== 'session' && (
        <div className="ma-executors__scroll" key={activeTab}>
          {activeTab === 'list' && listError !== '' && (
            <p className="ma-executors__error" role="alert">{listError}</p>
          )}

          {activeTab === 'policy' && <SelectionPolicy />}

          {activeTab === 'ranking' && <ModelRanks />}

          {activeTab === 'replay' && <SelectionReplay workspacePath={workspacePath} />}

          {activeTab === 'list' && !loading && listError === '' && !allTemplates.length && (
            <div className="ma-executors__empty">
              <p className="ma-executors__notice">
                尚未接入下发器，可切换到“管理会话”接入新的执行器。
              </p>
            </div>
          )}

          {activeTab === 'list' && allTemplates.map((tpl) => {
            const open = expanded.includes(tpl.name);
            const isAddingHere = draft?.isNew && draft.templateName === tpl.name;
            return (
              <article key={tpl.name} className="ma-executors__card">
                <div className="ma-executors__card-head">
                  <button
                    type="button"
                    className="ma-executors__card-title"
                    aria-expanded={open}
                    onClick={() => setExpanded((names) => open ? names.filter((name) => name !== tpl.name) : [...names, tpl.name])}
                  >
                    <ChevronRight size={14} aria-hidden="true" />
                    <strong>{tpl.name}</strong>
                    {tpl.wsl && !/\bwsl\b/i.test(tpl.name) && <Tag variant="accent">WSL</Tag>}
                    <span className="ma-executors__card-count">{tpl.tiers.length ? `${tpl.enabledCount}/${tpl.tiers.length} 已启用` : '暂无模型'}</span>
                  </button>
                  {open && (
                    <button type="button" className="ma-executors__add-tier" disabled={editingBusy} onClick={() => openNewTier(tpl.name)}>
                      <Plus size={12} />
                      <span>添加模型</span>
                    </button>
                  )}
                </div>
                {open && (
                  <>
                    {isAddingHere && draft && renderDraftForm(
                      draft,
                      undefined,
                      tpl.tiers.find((tier) => tier.coord)?.coord || tpl.command,
                    )}

                    {tpl.tiers.length === 0 ? (
                      <p className="ma-executors__empty-inline">暂无模型档位</p>
                    ) : (
                      <div className="ma-executors__list">
                        <div className="ma-executors__list-head">
                          <span>模型</span>
                          <span className="ma-executors__num" title={PRICE_HINT}>单价</span>
                          <span className="ma-executors__num" title={QUOTA_HINT}>额度</span>
                          <span className="ma-executors__ops-head">操作</span>
                        </div>
                        {tpl.tiers.map((row) => {
                          const rowKey = `${tpl.name}::${row.tierName}`;
                          const enabled = row.readiness === EXECUTOR_READINESS_READY;
                          const isEditing =
                            draft !== null &&
                            !draft.isNew &&
                            draft.templateName === tpl.name &&
                            draft.tierName === row.tierName;
                          const busy = togglingKey === rowKey;
                          return (
                            <Fragment key={rowKey}>
                              <div
                                className={[
                                  'ma-executors__row',
                                  !enabled ? 'ma-executors__row--disabled' : '',
                                  isEditing ? 'ma-executors__row--editing' : '',
                                ]
                                  .filter(Boolean)
                                  .join(' ')}
                              >
                                <div className="ma-executors__model-name" title={row.coord || undefined}>
                                  <span>{row.tierName}</span>
                                  {row.readiness === EXECUTOR_READINESS_STOPPED && (
                                    <span className="ma-executors__stopped-pill">停用</span>
                                  )}
                                  {row.readiness === EXECUTOR_READINESS_DISABLED && (
                                    <span className="ma-executors__stopped-pill">禁用</span>
                                  )}
                                  {renderCostPill(row.relativeCost)}
                                  {row.overrides && row.overrides.length > 0 && (
                                    <span className="ma-executors__override-pill" title="已配置渠道或账号覆盖">
                                      {`${row.overrides.length} 项覆盖`}
                                    </span>
                                  )}
                                  {row.version && (
                                    <span className="ma-executors__stopped-pill" title="模型版本，与策略版本独立">
                                      {row.version}
                                    </span>
                                  )}
                                </div>
                                <span className="ma-executors__num">{row.price}</span>
                                <span className="ma-executors__num">{row.tokenQuota}</span>
                                <div className="ma-executors__ops">
                                  <button
                                    type="button"
                                    role="switch"
                                    aria-checked={enabled}
                                    aria-label={`${enabled ? '禁用' : '启用'} ${row.tierName}`}
                                    title={enabled ? '点击禁用' : '点击启用'}
                                    disabled={busy || editingBusy || isEditing}
                                    className={['ma-switch', enabled ? 'ma-switch--on' : ''].filter(Boolean).join(' ')}
                                    onClick={() => void handleToggleReadiness(tpl.name, row)}
                                  >
                                    <span className="ma-switch__thumb" />
                                  </button>
                                  <button
                                    type="button"
                                    className={['ma-executors__icon-btn', isEditing ? 'ma-executors__icon-btn--active' : ''].filter(Boolean).join(' ')}
                                    aria-label={`编辑 ${row.tierName}`}
                                    title="编辑模型参数"
                                    disabled={editingBusy || busy}
                                    onClick={() => (isEditing ? setDraft(null) : openEdit(tpl.name, row))}
                                  >
                                    <Design size={13} />
                                  </button>
                                </div>
                              </div>
                              {isEditing && draft && renderDraftForm(draft, row)}
                            </Fragment>
                          );
                        })}
                      </div>
                    )}

                    {CLI_ACCOUNT_SWITCHABLE_TOOLS.has(tpl.name) && (
                      <CLIAccountsPanel tool={tpl.name} />
                    )}
                  </>
                )}
              </article>
            );
          })}
        </div>
      )}

      {activeTab === 'session' && (
        <div className="ma-executors__session">
          <Dialog
            open={confirmReset}
            title="新建管理会话？"
            confirmLabel="清空并新建"
            confirmVariant="danger"
            confirmDisabled={sessionBusy}
            onCancel={() => setConfirmReset(false)}
            onConfirm={() => void resetSession()}
          >
            当前管理会话的全部消息和上下文将永久清空。已保存的下发器配置、模型评分和未发送的输入会保留。
          </Dialog>
          {sessionError !== '' && (
            <p className="ma-executors__error" role="alert">{sessionError}</p>
          )}
          <div className="ma-executors__flow" ref={flowRef}>
            {hasSessionMessages ? (
              <ChatFlow flow={flow} onQuickPrompt={(prompt) => void send(prompt)} />
            ) : (
              <div className="ma-executors__session-empty">
                <div className="ma-executors__session-icon" aria-hidden="true">
                  <Cpu size={20} />
                </div>
                <div className="ma-executors__prompts">
                  {QUICK_PROMPTS.map((prompt) => (
                    <button
                      key={prompt}
                      type="button"
                      className="ma-executors__prompt"
                      disabled={sessionBusy}
                      onClick={() => void send(prompt)}
                    >
                      {prompt}
                    </button>
                  ))}
                </div>
              </div>
            )}
          </div>
          <div className="ma-executors__composer">
            <textarea
              className="ma-executors__input"
              aria-label="管理指令输入框"
              placeholder="用自然语言描述接入或改分需求，Enter 发送，Shift+Enter 换行"
              rows={3}
              value={input}
              disabled={sending}
              onChange={(event) => setInput(event.target.value)}
              onKeyDown={(event) => {
                if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  void send(input);
                }
              }}
            />
            <div className="ma-executors__actions">
              <Button
                variant="primary"
                size="sm"
                loading={sending}
                disabled={input.trim() === '' || sessionBusy}
                onClick={() => void send(input)}
              >
                发送
              </Button>
              <Button
                size="sm"
                variant="secondary"
                icon={<Square size={12} />}
                disabled={!running}
                onClick={() => void cancel()}
              >
                停止本轮
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}

export default ExecutorsView;
