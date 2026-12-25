/**
 * 下发器管理设置页：上半部按宿主类别列出全部下发器模板、档位评分与就绪状态，
 * 下半部嵌入下发器管理会话面板，用自然语言驱动接入新下发器与更新评分。
 * 列表数据来自 executors.list，会话面板接 executors.session.* 与对应事件主题。
 */
import { useCallback, useEffect, useMemo, useRef, useState, type CSSProperties } from 'react';
import {
  executorsList,
  executorsSessionCancel,
  executorsSessionGet,
  executorsSessionSend,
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
  EXECUTOR_HOST_EXTERNAL_CLI,
  EXECUTOR_HOST_SELF,
  EXECUTOR_READINESS_READY,
  EXECUTOR_SCORE_SOURCE_FOLDED,
  EXECUTOR_SCORE_SOURCE_MEASURED,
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
  Cpu,
  Layers,
  Loader2,
  Panel,
  RefreshCw,
  Square,
  Table,
  Tag,
  type TableColumn,
  type TagVariant,
} from '../../components';
import { ChatFlow } from '../session/chat';
import {
  appendStreamDeltaToFlow,
  applyLogEventToFlow,
  createEmptyFlowState,
  rebuildFlowFromEvents,
  type ChatFlowState,
} from '../session/model';

/** 管理会话默认 ID 与 internal/api 的 DefaultExecutorAdminSessionID 一致，留空时由服务端回退。 */
const DEFAULT_ADMIN_SESSION_ID = 'executor-admin';

const HOST_KIND_LABELS: Readonly<Record<string, string>> = {
  [EXECUTOR_HOST_EXTERNAL_CLI]: '外部 CLI 执行器',
  [EXECUTOR_HOST_SELF]: 'self 内部档位',
};

const SCORE_SOURCE_LABELS: Readonly<Record<string, string>> = {
  [EXECUTOR_SCORE_SOURCE_MEASURED]: '榜单实测',
  user_given: '用户给定',
  [EXECUTOR_SCORE_SOURCE_FOLDED]: '折算推导',
};

const READINESS_LABELS: Readonly<Record<string, string>> = {
  ready: '可用',
  disabled: '禁用',
  stopped: '停用',
};

const QUICK_PROMPTS = [
  '列出当前已接入的下发器，指出缺少评分的档位',
  '帮我接入一个新的外部 CLI 下发器',
  '更新某个档位的评分',
] as const;

/** 本页复用通用组件与语义色变量，仅用少量内联样式补布局。 */
const styles = {
  root: { display: 'flex', flexDirection: 'column', gap: 'var(--space-4)', minHeight: 0, height: '100%' },
  stack: { display: 'flex', flexDirection: 'column', gap: 'var(--space-3)', minHeight: 0 },
  row: { display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: 'var(--space-2)' },
  meta: { marginLeft: 'auto', color: 'var(--dim)', fontSize: 'var(--font-size-caption)' },
  groupTitle: {
    margin: 0,
    color: 'var(--dim)',
    fontSize: 'var(--font-size-caption)',
    fontWeight: 500,
  },
  card: {
    display: 'flex',
    flexDirection: 'column',
    gap: 'var(--space-2)',
    padding: 'var(--space-3)',
    border: 'var(--border-width) solid var(--border)',
    borderRadius: 'var(--radius-sm)',
    background: 'var(--raised)',
  },
  kv: {
    display: 'grid',
    gridTemplateColumns: 'repeat(auto-fit, minmax(180px, 1fr))',
    gap: 'var(--space-1) var(--space-3)',
    margin: 0,
    fontSize: 'var(--font-size-caption)',
    color: 'var(--dim)',
  },
  code: {
    padding: '0 var(--space-1)',
    borderRadius: 'var(--radius-xs)',
    background: 'var(--inset)',
    color: 'var(--dim)',
    fontFamily: 'var(--font-mono)',
    fontSize: 'var(--font-size-caption)',
    overflowWrap: 'anywhere',
  },
  error: {
    margin: 0,
    padding: 'var(--space-2) var(--space-3)',
    borderRadius: 'var(--radius-sm)',
    background: 'var(--err-soft)',
    color: 'var(--err)',
    fontSize: 'var(--font-size-caption)',
    overflowWrap: 'anywhere',
  },
  notice: { margin: 0, color: 'var(--dim)', fontSize: 'var(--font-size-caption)' },
  running: { display: 'inline-flex', alignItems: 'center', gap: 'var(--space-1)', color: 'var(--accent)' },
  flow: {
    flex: '1 1 auto',
    minHeight: 0,
    overflow: 'auto',
    padding: '0 var(--space-2)',
    borderRadius: 'var(--radius-sm)',
    background: 'var(--inset)',
  },
  composer: { display: 'flex', flexDirection: 'column', gap: 'var(--space-2)', flex: 'none' },
  prompt: {
    padding: 'var(--space-1) var(--space-2)',
    border: 'var(--border-width) solid var(--border)',
    borderRadius: 'var(--radius-pill)',
    background: 'transparent',
    color: 'var(--dim)',
    font: 'inherit',
    fontSize: 'var(--font-size-caption)',
    cursor: 'pointer',
  },
  input: {
    width: '100%',
    padding: 'var(--space-2) var(--space-3)',
    border: 'var(--border-width) solid var(--border-strong)',
    borderRadius: 'var(--radius-sm)',
    background: 'var(--inset)',
    color: 'var(--text)',
    font: 'inherit',
    lineHeight: 'var(--line-height)',
    resize: 'vertical',
  },
  actions: { display: 'flex', justifyContent: 'flex-end', gap: 'var(--space-2)' },
} satisfies Record<string, CSSProperties>;

function hostKindLabel(hostKind: string): string {
  return hostKind === '' ? '模板行缺失' : (HOST_KIND_LABELS[hostKind] ?? hostKind);
}

function readinessVariant(readiness: string): TagVariant {
  if (readiness === EXECUTOR_READINESS_READY) {
    return 'ok';
  }
  return readiness === '' ? 'neutral' : 'warn';
}

function scoreSourceVariant(source: string): TagVariant {
  if (source === EXECUTOR_SCORE_SOURCE_MEASURED) {
    return 'ok';
  }
  return source === EXECUTOR_SCORE_SOURCE_FOLDED ? 'warn' : 'neutral';
}

/** 缺分记为 —，实测 0 分正常显示 0。 */
function formatScore(value: number | null): string {
  if (value === null || !Number.isFinite(value)) {
    return '—';
  }
  return Number.isInteger(value) ? String(value) : value.toFixed(1);
}

function formatUpdatedAt(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '—';
  }
  try {
    return new Date(ms).toLocaleString('zh-CN', { hour12: false });
  } catch {
    return '—';
  }
}

/** 按 internal/api/executors_list.go 的字段名解析列表结果，缺失字段取零值。 */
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

/** hosts 是三层聚合视图：宿主类别 → 模板 → 档位。 */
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

export interface ExecutorsViewProps {
  /** 列表或会话出错时上报给宿主提示；不传时只在页内展示。 */
  onNotify?: (title: string, body: string) => void;
}

export function ExecutorsView({ onNotify }: ExecutorsViewProps) {
  const [hosts, setHosts] = useState<ExecutorHostGroup[]>([]);
  const [loading, setLoading] = useState(false);
  const [listError, setListError] = useState('');
  const [flow, setFlow] = useState<ChatFlowState>(() => createEmptyFlowState());
  const [sessionId, setSessionId] = useState(DEFAULT_ADMIN_SESSION_ID);
  const [tier, setTier] = useState('');
  const [running, setRunning] = useState(false);
  const [sending, setSending] = useState(false);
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

  /** 拉取管理会话快照并重建对话流；空会话保持空状态等待首条消息。 */
  const loadSession = useCallback(async () => {
    setSessionError('');
    try {
      const res = await executorsSessionGet({ sessionId: sessionIdRef.current, afterSeq: 0 });
      if (!mountedRef.current) {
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
      if (!mountedRef.current) {
        return;
      }
      // 会话尚未创建时快照可能失败，此时保留空对话流，不阻塞发送首条消息。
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
      // 快照与实时广播可能重叠，按事件序号去重。
      if (!ev || ev.seq <= lastSeqRef.current) {
        return;
      }
      lastSeqRef.current = ev.seq;
      setFlow((prev) => applyLogEventToFlow(prev, ev));
      if (ev.type === 'turn.start') {
        setRunning(true);
      } else if (ev.type === 'turn.end') {
        setRunning(false);
      }
    });
    return () => {
      offStream();
      offEvent();
    };
  }, []);

  // 对话流新增内容后滚到底部，保证流式输出始终可见。
  useEffect(() => {
    const el = flowRef.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [flow.items]);

  const send = useCallback(
    async (content: string) => {
      const text = content.trim();
      if (text === '' || sending) {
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
    [onNotify, sending, tier],
  );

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

  const tierColumns = useMemo<TableColumn<ExecutorTierItem>[]>(
    () => [
      { key: 'tier', title: '档位', render: (row) => <strong>{row.tierName}</strong> },
      {
        key: 'coord',
        title: '执行坐标',
        render: (row) => <code style={styles.code}>{row.coord || '—'}</code>,
      },
      { key: 'price', title: '单价', align: 'right', render: (row) => row.price },
      { key: 'quota', title: '额度', align: 'right', render: (row) => row.tokenQuota },
      { key: 'index', title: '智能指数', align: 'right', render: (row) => formatScore(row.intelligenceIndex) },
      { key: 'swe', title: 'SWE-Atlas QnA', align: 'right', render: (row) => formatScore(row.sweAtlasQna) },
      { key: 'tb', title: 'Terminal-Bench', align: 'right', render: (row) => formatScore(row.terminalBench) },
      { key: 'fc', title: 'FrontierCode', align: 'right', render: (row) => formatScore(row.frontierCode) },
      {
        key: 'source',
        title: '评分来源',
        render: (row) => (
          <Tag variant={scoreSourceVariant(row.scoreSource)}>
            {SCORE_SOURCE_LABELS[row.scoreSource] ?? (row.scoreSource || '未知')}
          </Tag>
        ),
      },
      {
        key: 'readiness',
        title: '就绪状态',
        render: (row) => (
          <Tag variant={readinessVariant(row.readiness)}>
            {READINESS_LABELS[row.readiness] ?? (row.readiness || '未知')}
          </Tag>
        ),
      },
      { key: 'updated', title: '更新时间', render: (row) => formatUpdatedAt(row.updatedAt) },
    ],
    [],
  );

  const templateCount = hosts.reduce((sum, group) => sum + group.templates.length, 0);
  const tierCount = hosts.reduce(
    (sum, group) => sum + group.templates.reduce((inner, tpl) => inner + tpl.tiers.length, 0),
    0,
  );

  return (
    <div style={styles.root}>
      <Panel
        title="已接入下发器"
        icon={<Layers size={14} aria-hidden="true" />}
        count={
          <span style={styles.row}>
            <span>{`${templateCount} 个模板 · ${tierCount} 个档位`}</span>
            <Button
              size="sm"
              icon={<RefreshCw size={12} />}
              loading={loading}
              onClick={() => void loadList()}
            >
              刷新
            </Button>
          </span>
        }
      >
        <div style={styles.stack}>
          {listError !== '' && (
            <p style={styles.error} role="alert">{listError}</p>
          )}
          {!loading && listError === '' && templateCount === 0 && (
            <p style={styles.notice}>尚未接入任何下发器，可在下方对话中接入新的执行器或档位。</p>
          )}
          {hosts.map((group) => (
            <div key={group.hostKind || 'unknown'} style={styles.stack}>
              <h4 style={styles.groupTitle}>{hostKindLabel(group.hostKind)}</h4>
              {group.templates.map((tpl) => (
                <article key={tpl.name} style={styles.card}>
                  <div style={styles.row}>
                    <strong>{tpl.name}</strong>
                    {tpl.templateMissing && <Tag variant="warn">缺少模板行</Tag>}
                    {tpl.command !== '' && <code style={styles.code}>{tpl.command}</code>}
                    {tpl.wsl && <Tag variant="accent">WSL</Tag>}
                    {tpl.requireSchema && <Tag variant="neutral">需 Schema</Tag>}
                  </div>
                  <dl style={styles.kv}>
                    <dt>提示词模式</dt>
                    <dd>{tpl.promptMode || '—'}</dd>
                    <dt>日志格式</dt>
                    <dd>{tpl.logFormat || '—'}</dd>
                    <dt>结果模式</dt>
                    <dd>{tpl.resultMode || '—'}</dd>
                    <dt>空闲超时</dt>
                    <dd>{tpl.idleTimeoutSec > 0 ? `${tpl.idleTimeoutSec} 秒` : '—'}</dd>
                    <dt>更新时间</dt>
                    <dd>{formatUpdatedAt(tpl.updatedAt)}</dd>
                  </dl>
                  <Table
                    columns={tierColumns}
                    rows={tpl.tiers}
                    rowKey={(row) => `${tpl.name}-${row.tierName}`}
                    emptyText="该模板尚无档位评分"
                  />
                </article>
              ))}
            </div>
          ))}
        </div>
      </Panel>

      <Panel
        title="下发器管理会话"
        icon={<Cpu size={14} aria-hidden="true" />}
        count={
          <span style={styles.row}>
            {tier !== '' && <span>{`档位：${tier}`}</span>}
            {running && (
              <span style={styles.running} role="status">
                <Loader2 size={12} aria-hidden="true" />
                <span>运行中</span>
              </span>
            )}
          </span>
        }
      >
        <div style={styles.stack}>
          {sessionError !== '' && (
            <p style={styles.error} role="alert">{sessionError}</p>
          )}
          <div style={styles.flow} ref={flowRef}>
            <ChatFlow flow={flow} onQuickPrompt={(prompt) => void send(prompt)} />
          </div>
          <div style={styles.composer}>
            <div style={styles.row}>
              {QUICK_PROMPTS.map((prompt) => (
                <button
                  key={prompt}
                  type="button"
                  style={styles.prompt}
                  disabled={sending || running}
                  onClick={() => void send(prompt)}
                >
                  {prompt}
                </button>
              ))}
            </div>
            <textarea
              style={styles.input}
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
            <div style={styles.actions}>
              <Button
                variant="primary"
                size="sm"
                loading={sending}
                disabled={input.trim() === '' || running}
                onClick={() => void send(input)}
              >
                发送
              </Button>
              <Button
                size="sm"
                icon={<Square size={12} />}
                disabled={!running}
                onClick={() => void cancel()}
              >
                停止本轮
              </Button>
            </div>
          </div>
        </div>
      </Panel>
    </div>
  );
}

export default ExecutorsView;
