/**
 * 下发器管理设置页：
 * - 「模型与档位」页签：按执行器简洁列出模型档位，支持一键启用/禁用、行内编辑参数与新增/删除档位。
 * - 「模型排行榜」页签：跨下发器比较评分，禁用和停用的模型仍参与排名。
 * - 「管理会话」页签：通过自然语言批量接入下发器或维护榜单评分。
 */
import { Fragment, useCallback, useEffect, useRef, useState } from 'react';
import {
  executorsList,
  executorsSessionCancel,
  executorsSessionGet,
  executorsSessionReset,
  executorsSessionSend,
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
  readBoolean,
  readNumber,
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
  type ExecutorTemplateItem,
  type ExecutorTierItem,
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
  Plus,
  RefreshCw,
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
import { CLIAccountsPanel } from './CLIAccountsPanel';

/** 目前只有 claude、codex 支持账号快照切换。 */
const CLI_ACCOUNT_SWITCHABLE_TOOLS = new Set(['claude', 'codex']);

const DEFAULT_ADMIN_SESSION_ID = 'executor-admin';

const PRICE_HINT = '相对单价，数值越低，成本越低';
const QUOTA_HINT = '单个模型的相对额度上限，数值越高，可用量越大';
const SCORE_COLUMNS = [
  { key: 'intelligenceIndex', label: '智能', hint: '智能指数，综合能力评分' },
  { key: 'sweAtlasQna', label: 'SWE', hint: 'SWE-Atlas QnA，软件工程问答评分' },
  { key: 'terminalBench', label: 'TB', hint: 'Terminal-Bench，终端任务评分' },
  { key: 'frontierCode', label: 'FC', hint: 'FrontierCode，编程能力评分' },
] as const;

function revealEditor(editor: HTMLDivElement | null) {
  editor?.scrollIntoView({ block: 'nearest' });
}

const QUICK_PROMPTS = [
  '列出当前已接入的下发器，指出缺少评分的档位',
  '帮我接入一个新的外部 CLI 下发器',
  '更新某个档位的评分',
] as const;

interface TierDraft {
  templateName: string;
  tierName: string;
  isNew: boolean;
  coord: string;
  price: string;
  tokenQuota: string;
  intelligenceIndex: string;
  sweAtlasQna: string;
  terminalBench: string;
  frontierCode: string;
  scoreSource: string;
  readiness: string;
}

function formatScore(value: number | null): string {
  if (value === null || !Number.isFinite(value)) {
    return '—';
  }
  return Number.isInteger(value) ? String(value) : value.toFixed(1);
}

type ScoreKey = typeof SCORE_COLUMNS[number]['key'];
type RankedModel = Pick<ExecutorTierItem, 'tierName' | 'readiness' | ScoreKey>;

const EXECUTOR_TABS = [
  { id: 'list', label: '模型与档位', Icon: Layers },
  { id: 'ranking', label: '模型排行榜', Icon: Star },
  { id: 'session', label: '管理会话', Icon: Cpu },
] as const;

function ModelStatus({ readiness }: { readiness: string }) {
  switch (readiness) {
    case EXECUTOR_READINESS_READY: return <Tag variant="ok">已启用</Tag>;
    case EXECUTOR_READINESS_DISABLED: return <Tag>已禁用</Tag>;
    case EXECUTOR_READINESS_STOPPED: return <Tag variant="warn">已停用</Tag>;
    default: return <Tag>未知</Tag>;
  }
}

export function ModelRanking({ models }: { models: RankedModel[] }) {
  const [metric, setMetric] = useState<ScoreKey>('intelligenceIndex');
  const rows = [...models].sort((a, b) =>
    (b[metric] ?? -Infinity) - (a[metric] ?? -Infinity) || a.tierName.localeCompare(b.tierName),
  );
  let rank = 0;
  return (
    <table className="ma-executors__ranking" aria-label="现有模型排行榜">
      <thead>
        <tr>
          <th>排名</th>
          <th>模型</th>
          <th>状态</th>
          {SCORE_COLUMNS.map(({ key, label, hint }) => (
            <th key={key} aria-sort={metric === key ? 'descending' : undefined}>
              <button type="button" title={hint} onClick={() => setMetric(key)}>
                {key === 'intelligenceIndex' ? '智能指数' : label}
                <span aria-hidden="true"> ↓</span>
              </button>
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {rows.map((row, index) => {
          const score = row[metric];
          if (score !== rows[index - 1]?.[metric]) rank = index + 1;
          return (
            <tr key={index}>
              <td>{score === null ? '—' : rank}</td>
              <th scope="row">{row.tierName}</th>
              <td><ModelStatus readiness={row.readiness} /></td>
              {SCORE_COLUMNS.map(({ key }) => (
                <td key={key} className={metric === key ? 'is-ranked' : undefined}>
                  {formatScore(row[key])}
                </td>
              ))}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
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

function parseTierItem(raw: unknown): ExecutorTierItem | null {
  const rec = asRecord(raw);
  const tierName = readString(rec?.tierName);
  if (tierName === undefined) {
    return null;
  }
  const readScore = (key: string): number | null => readNumber(rec?.[key]) ?? null;
  return {
    tierName,
    coord: readString(rec?.coord) ?? '',
    price: readNumber(rec?.price) ?? 0,
    tokenQuota: readNumber(rec?.tokenQuota) ?? 0,
    intelligenceIndex: readNumber(rec?.intelligenceIndex) ?? 0,
    sweAtlasQna: readScore('sweAtlasQna'),
    terminalBench: readScore('terminalBench'),
    frontierCode: readScore('frontierCode'),
    scoreSource: readString(rec?.scoreSource) ?? '',
    scoreSourceNote: readString(rec?.scoreSourceNote) ?? '',
    readiness: readString(rec?.readiness) ?? '',
    updatedAt: readNumber(rec?.updatedAt) ?? 0,
  };
}

function parseTemplateItem(raw: unknown): ExecutorTemplateItem | null {
  const rec = asRecord(raw);
  const name = readString(rec?.name);
  if (name === undefined) {
    return null;
  }
  const tiers: ExecutorTierItem[] = [];
  for (const rawTier of readArray(rec?.tiers) ?? []) {
    const tier = parseTierItem(rawTier);
    if (tier) {
      tiers.push(tier);
    }
  }
  return {
    name,
    hostKind: readString(rec?.hostKind) ?? '',
    templateMissing: readBoolean(rec?.templateMissing) ?? false,
    command: readString(rec?.command) ?? '',
    promptMode: readString(rec?.promptMode) ?? '',
    logFormat: readString(rec?.logFormat) ?? '',
    resultMode: readString(rec?.resultMode) ?? '',
    requireSchema: readBoolean(rec?.requireSchema) ?? false,
    wsl: readBoolean(rec?.wsl) ?? false,
    idleTimeoutSec: readNumber(rec?.idleTimeoutSec) ?? 0,
    updatedAt: readNumber(rec?.updatedAt) ?? 0,
    tiers,
  };
}

function parseHostGroups(raw: unknown): ExecutorHostGroup[] {
  const rec = asRecord(raw);
  const groups: ExecutorHostGroup[] = [];
  for (const rawGroup of readArray(rec?.hosts) ?? []) {
    const groupRec = asRecord(rawGroup);
    if (!groupRec) {
      continue;
    }
    const templates: ExecutorTemplateItem[] = [];
    for (const rawTpl of readArray(groupRec.templates) ?? []) {
      const tpl = parseTemplateItem(rawTpl);
      if (tpl) {
        templates.push(tpl);
      }
    }
    groups.push({ hostKind: readString(groupRec.hostKind) ?? '', templates });
  }
  return groups;
}

function readinessOrder(tier: ExecutorTierItem) {
  if (tier.readiness === EXECUTOR_READINESS_READY) return 0;
  return tier.readiness === EXECUTOR_READINESS_STOPPED ? 2 : 1;
}

export interface ExecutorsViewProps {
  onNotify?: (title: string, body: string) => void;
}

export function ExecutorsView({ onNotify }: ExecutorsViewProps) {
  const [activeTab, setActiveTab] = useState<typeof EXECUTOR_TABS[number]['id']>('list');
  const [hosts, setHosts] = useState<ExecutorHostGroup[]>([]);
  const [loading, setLoading] = useState(false);
  const [listError, setListError] = useState('');
  const [togglingKey, setTogglingKey] = useState('');
  const [expanded, setExpanded] = useState<string[]>([]);
  const showRanking = activeTab === 'ranking';
  const [draft, setDraft] = useState<TierDraft | null>(null);
  const [savingDraft, setSavingDraft] = useState(false);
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

  const loadList = useCallback(async () => {
    setLoading(true);
    setListError('');
    try {
      const res = await executorsList();
      if (!mountedRef.current) {
        return;
      }
      setHosts(parseHostGroups(res));
    } catch (err) {
      if (!mountedRef.current) {
        return;
      }
      const message = errorText(err);
      setListError(message);
      onNotify?.('读取下发器列表失败', message);
    } finally {
      if (mountedRef.current) {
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
    setDraft({
      templateName,
      tierName: row.tierName,
      isNew: false,
      coord: row.coord,
      price: String(row.price),
      tokenQuota: String(row.tokenQuota),
      intelligenceIndex: row.intelligenceIndex > 0 ? String(row.intelligenceIndex) : '',
      sweAtlasQna: toInputStr(row.sweAtlasQna),
      terminalBench: toInputStr(row.terminalBench),
      frontierCode: toInputStr(row.frontierCode),
      scoreSource: row.scoreSource || 'user_given',
      readiness: row.readiness || EXECUTOR_READINESS_READY,
    });
  }, []);

  const openNewTier = useCallback((templateName: string) => {
    setListError('');
    setDraft({
      templateName,
      tierName: '',
      isNew: true,
      coord: `${templateName} `,
      price: '1',
      tokenQuota: '60',
      intelligenceIndex: '',
      sweAtlasQna: '',
      terminalBench: '',
      frontierCode: '',
      scoreSource: 'user_given',
      readiness: EXECUTOR_READINESS_READY,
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
        readiness: draft.readiness || EXECUTOR_READINESS_READY,
      });
      if (!mountedRef.current) {
        return;
      }
      setDraft(null);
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
  }, [draft, loadList, onNotify, savingDraft]);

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

  const renderDraftForm = (activeDraft: TierDraft, example?: string) => (
    <div ref={revealEditor} className="ma-executors__editor">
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
          <Button size="sm" variant="secondary" disabled={savingDraft} onClick={() => setDraft(null)}>
            取消
          </Button>
          <Button size="sm" variant="primary" loading={savingDraft} onClick={() => void handleSaveDraft()}>
            保存
          </Button>
        </div>
      </div>
    </div>
  );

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
          {activeTab !== 'session' ? (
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
          ) : (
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
          )}
        </div>
      </header>

      {activeTab !== 'session' && (
        <div className="ma-executors__scroll" key={activeTab}>
          {listError !== '' && (
            <p className="ma-executors__error" role="alert">{listError}</p>
          )}
          {!loading && listError === '' && (showRanking ? !totalTiers : !allTemplates.length) && (
            <div className="ma-executors__empty">
              <p className="ma-executors__notice">
                {showRanking ? '暂无模型，请先在“模型与档位”中添加模型。' : '尚未接入下发器，可切换到“管理会话”接入新的执行器。'}
              </p>
            </div>
          )}

          {showRanking ? (
            totalTiers > 0 && <ModelRanking models={allTemplates.flatMap((tpl) => tpl.tiers)} />
          ) : allTemplates.map((tpl) => {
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
                    <button type="button" className="ma-executors__add-tier" onClick={() => openNewTier(tpl.name)}>
                      <Plus size={12} />
                      <span>添加模型</span>
                    </button>
                  )}
                </div>
                {open && (
                  <>
                    {isAddingHere && draft && renderDraftForm(
                      draft,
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
                                    disabled={busy}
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
                                    onClick={() => (isEditing ? setDraft(null) : openEdit(tpl.name, row))}
                                  >
                                    <Design size={13} />
                                  </button>
                                </div>
                              </div>
                              {isEditing && draft && renderDraftForm(draft)}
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
