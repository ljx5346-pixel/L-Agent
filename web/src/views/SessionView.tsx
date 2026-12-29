import {
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ClipboardEvent as ReactClipboardEvent,
  type DragEvent as ReactDragEvent,
  type ReactNode,
} from 'react';
import { readUsage } from './session/model/chatProjection';
import { hasSessionContent, parseSessionList, statusKindOf, upsertSession } from './sessionList';
import {
  clipboardFiles,
  rpc,
} from '../api/client';
import {
  asRecord,
  errorText,
  parseApprovalRequest,
  parseQuestionRequest,
  parseSessionLogEvent,
  parseSessionMeta,
  parseSessionModels,
  parseTaskMessageResult,
  readArray,
  readString,
} from '../api/parse';
import {
  type ApprovalPolicy,
  RPC_METHODS,
  SESSION_MODE_EXECUTOR,
  SESSION_MODE_INTERACTIVE,
  SESSION_MODE_SUBAGENT,
  SESSION_STATUS_CANCELLED,
  SESSION_STATUS_DONE,
  SESSION_STATUS_FAILED,
  SESSION_STATUS_RUNNING,
  SESSION_STATUS_WAITING_APPROVAL,
  SESSION_STATUS_WAITING_INPUT,
  SESSION_STREAM_REASONING,
  SESSION_STREAM_RESET,
  TOPIC_SESSION_APPROVAL,
  TOPIC_SESSION_CREATED,
  TOPIC_SESSION_EVENT,
  TOPIC_SESSION_QUESTION,
  TOPIC_SESSION_STREAM,
  TOPIC_SESSION_UPDATED,
  type ApprovalDecision,
  type SessionLogEvent,
  type SessionMeta,
  type SessionMode,
  type TierInfo,
  type SessionModelsResult,
  type SessionSetModelParams,
} from '../api/types';
import {
  Button,
  Check,
  ChevronDown,
  Cpu,
  ExternalLink,
  Globe,
  Keycap,
  Layers,
  ListRow,
  Logs,
  Plus,
  Search,
  X,
  Zap,
  type StatusKind,
} from '../components';
import { designConfirmed, designErrorText } from '../api/design';
import { PaneToolbar } from '../layout/PaneToolbar';
import {
  appendStreamDeltaToFlow,
  applyLogEventToFlow,
  buildTrajectoryModel,
  createEmptyFlowState,
  oneLine,
  rebuildFlowFromEvents,
  type ChatFlowState,
  type UserChatItem,
} from './session/model';
import { ImageLightbox, type LightboxImage } from './session/primitives';
import {
  DropOverlay,
  filesFromClipboard,
  filesFromDrop,
  readAttachment,
  type PendingAttachment,
} from './session/attachments';
import { ChatFlow } from './session/chat';
import { TrajectoryView } from './session/trajectory';
import {
  SessionScheduleCreateCards,
  SessionScheduleHeaderEntry,
  SessionScheduleTab,
  SessionScheduleTurns,
  collectScheduleCreateCards,
  rewriteScheduleReminders,
} from './SessionSchedule';
import { AccessSelect, DefaultApproval } from '../layout/Settings';
import { InputBar } from './session/composer';
import {
  buildDesignReferencePrompt,
  type DesignReference,
} from './design/designReference';
import { InfoTip } from '../components/InfoTip';
import './SessionView.css';

/** 会话窗口向 App 暴露的入口：全局键位、实时事件与全量重拉都经此转发。 */
export interface SessionViewHandle {
  /** 返回 true 表示该按键已由会话窗口消费，App 不再按全局键位处理。 */
  handleKey(event: KeyboardEvent): boolean;
  applyEvent(topic: string, data: unknown): void;
  reload(): void;
  focusInput(): void;
  closePanel(): void;
}

export interface SessionViewProps {
  workspacePath: string;
  /** 注册或注销会话窗口入口；App 在卸载或切换目录时传入 null。 */
  registerHandle: (handle: SessionViewHandle | null) => void;
  /** App 级浮层打开时为 true，会话内弹窗随之关闭，保证同一时刻最多一个浮层。 */
  overlayOpen: boolean;
  /** 重连与事件溢出后由 App 递增，触发全量重拉。 */
  reloadToken: number;
  initialSessionId?: string;
  initialDrafts?: Record<string, string>;
  onOpenProviders: (tab: 'providers' | 'official' | 'balances' | 'usage') => void;
  onDraftChange: (drafts: Record<string, string>) => void;
  onOpenSession: (sessionId: string) => void;
  onSessionChange: (sessionId: string, title: string) => void;
  onNotify: (title: string, body: string) => void;
  /** 上报当前会话状态符号，供导航「会话」项显示。 */
  onStatusChange: (status: StatusKind | null, spinning: boolean) => void;
  /** 当前会话草稿携带的设计稿引用（稿件、修订与最小元素定位），可逐条移除。 */
  designReferences: DesignReference[];
  /** 引用增删或发送后回写 App 按会话保存的引用集合。 */
  onDesignReferencesChange: (sessionId: string, refs: DesignReference[]) => void;
  /** 与本会话关联的设计稿窗口，供按稿重开。 */
  associatedDesigns: readonly { designId: string; title: string; revision: number }[];
  /** 按关联稿件重开或聚焦右侧设计稿窗口。 */
  onReopenDesign: (designId: string, revision: number) => void;
  /**
   * 打开指定定时任务的详情（S12 在顶层接线，跳转到定时任务页并定位该任务）。
   * 未提供时点击仍在会话内页签定位该任务。
   */
  onOpenScheduleTask?: (taskId: string) => void;
  /** 打开定时任务管理页；未提供时会话内页签的快捷入口不显示。 */
  onOpenSchedule?: () => void;
}

interface ForkPoint {
  seq: number;
  label: string;
}

type PanelKind = 'new-mode' | 'new-tier' | 'switch' | 'tier' | 'fork' | 'design-reopen';

type SessionViewMode = 'chat' | 'trajectory' | 'schedule';

type DetailMode = 'compact' | 'detailed';

interface PanelState {
  kind: PanelKind;
  mode: SessionMode;
  sel: number;
}

const PANEL_TITLES: Record<PanelKind, string> = {
  'new-mode': '新建会话 · 选择模式',
  'new-tier': '新建会话 · 选择模型',
  switch: '切换会话',
  tier: '切换模型',
  fork: '按事件序号分叉',
  'design-reopen': '重开关联设计稿',
};

function renderPanelIcon(kind: PanelKind): ReactNode {
  switch (kind) {
    case 'new-mode':
    case 'new-tier':
      return <Plus size={15} className="ma-overlay__title-icon" />;
    case 'switch':
      return <Layers size={15} className="ma-overlay__title-icon" />;
    case 'tier':
      return <Zap size={15} className="ma-overlay__title-icon" />;
    case 'fork':
    case 'design-reopen':
      return <ExternalLink size={15} className="ma-overlay__title-icon" />;
  }
}

function modeLabel(mode: SessionMode): string {
  if (mode === SESSION_MODE_EXECUTOR) {
    return '执行器';
  }
  if (mode === SESSION_MODE_SUBAGENT) {
    return '子会话';
  }
  return '交互';
}

function sessionLabel(meta: SessionMeta): string {
  if (meta.title !== '') {
    return meta.title;
  }
  if (meta.id !== '') {
    return meta.id;
  }
  return '未命名会话';
}

/** 单个会话视图在内存中保留的原始日志事件上限，避免超长会话双份状态无界增长。 */
const MAX_SESSION_EVENTS = 2000;

/** 撤销待发附件持有的 ObjectURL，发送成功、移除或切换会话时调用。 */
function releaseAttachments(list: readonly PendingAttachment[]): void {
  for (const item of list) {
    URL.revokeObjectURL(item.previewUrl);
  }
}

// 同一段历史会在每次模型请求中重复上报，最近一次输入已经包含此前的对话和缓存。
function contextUsage(events: readonly SessionLogEvent[]) {
  let input = 0;
  let output = 0;
  let cutoff = 0;
  const estimate = (value: unknown) => {
    const text = typeof value === 'string' ? value : '';
    // 与服务端压缩估算一致，ASCII 约四字符一个 Token，中文按码点计。
    let ascii = 0;
    let other = 0;
    for (const char of text) {
      if (char.charCodeAt(0) < 128) ascii++;
      else other++;
    }
    return Math.ceil(ascii / 4) + other;
  };
  for (let i = events.length - 1; i >= 0; i--) {
    const event = events[i]!;
    if (event.seq <= cutoff) break;
    const data = asRecord(event.data);
    if (event.type === 'context.summary') {
      if (!cutoff) {
        cutoff = Number(data?.upto_seq ?? 0);
        input += estimate(data?.summary) + 4;
      }
    } else if (event.type === 'message.assistant') {
      const usage = readUsage(data?.usage);
      output += usage.outputTokens || estimate(data?.content) + estimate(data?.reasoning) + estimate(JSON.stringify(data?.tool_calls)) + 4;
      // 摘要之后仅保留未压缩的尾部，不能复用压缩前请求的整段输入量。
      if (!cutoff && usage.inputTokens > 0) {
        input += usage.inputTokens;
        break;
      }
    } else if (event.type === 'message.user') {
      input += estimate(data?.content) + 4;
    } else if (event.type === 'tool.result') {
      input += estimate(data?.content) + estimate(data?.name) + 8;
    }
  }
  return { input, output };
}

/** 去掉来源前缀后的模型标识，用于比较配置模型与实际路由。 */
function bareModelId(source: string | undefined, id: string): string {
  if (source === 'official') {
    const slash = id.indexOf('/', 'official:'.length);
    return slash >= 0 ? id.slice(slash + 1) : id;
  }
  const slash = id.indexOf('/');
  return slash >= 0 ? id.slice(slash + 1) : id;
}

/** 不同渠道对同一模型的命名会混用短横与点号，比较前统一去掉分隔符和大小写。 */
function sameModelId(left: string, right: string): boolean {
  const normalize = (value: string): string => value.trim().toLowerCase().replace(/[.\-_]/g, '');
  return normalize(left) === normalize(right);
}

async function requestSession(workspacePath: string, mode: SessionMode, tier: string) {
  const meta = parseSessionMeta(await rpc(RPC_METHODS.SessionCreate, {
    workspacePath, mode, tier, title: '',
  }));
  if (!meta) throw new Error('服务端返回的会话元数据不符合契约');
  return meta;
}

export function SessionView({
  workspacePath,
  registerHandle,
  overlayOpen,
  reloadToken,
  initialSessionId,
  initialDrafts,
  onDraftChange,
  onOpenSession,
  onSessionChange,
  onNotify,
  onStatusChange,
  onOpenProviders,
  designReferences,
  onDesignReferencesChange,
  associatedDesigns,
  onReopenDesign,
  onOpenScheduleTask,
  onOpenSchedule,
}: SessionViewProps) {
  const [tiers, setTiers] = useState<TierInfo[]>([]);
  const [defaultTier, setDefaultTier] = useState('');
  const [models, setModels] = useState<SessionModelsResult | null>(null);
  const [modelQuery, setModelQuery] = useState('');
  const [reasoning, setReasoning] = useState('medium');
  const refreshModels = useCallback(async () => {
    try {
      const result = parseSessionModels(await rpc(RPC_METHODS.SessionModels));
      if (!result) throw new Error('模型清单不符合契约');
      if (mountedRef.current) setModels(result);
    } catch (err) {
      if (mountedRef.current) setNote(`读取模型失败：${errorText(err)}`);
    }
  }, []);

  const [sessions, setSessions] = useState<SessionMeta[]>([]);
  const [current, setCurrent] = useState<SessionMeta | null>(null);
  const defaultApproval = useContext(DefaultApproval);
  const [policies, setPolicies] = useState<Record<string, ApprovalPolicy | ''>>({});
  const [flow, setFlow] = useState<ChatFlowState>(() => createEmptyFlowState());
  const [events, setEvents] = useState<SessionLogEvent[]>([]);
  const [viewMode, setViewMode] = useState<SessionViewMode>('chat');
  const [detailMode, setDetailMode] = useState<DetailMode>('compact');
  const [focusSeq, setFocusSeq] = useState<number | null>(null);
  const [attachments, setAttachments] = useState<PendingAttachment[]>([]);
  const [dragActive, setDragActive] = useState(false);
  const [lightbox, setLightbox] = useState<{ images: LightboxImage[]; index: number } | null>(null);
  const [panel, setPanel] = useState<PanelState | null>(null);
  const [note, setNote] = useState('');
  const [drafts, setDrafts] = useState<Record<string, string>>(initialDrafts ?? {});
  useEffect(() => onDraftChange(drafts), [drafts, onDraftChange]);
  const draftKey = current?.id ?? '';
  const input = drafts[draftKey] ?? '';
  const [follow, setFollow] = useState(true);
  const [sending, setSending] = useState(false);
  const [queuedInputs, setQueuedInputs] = useState<{ sessionId: string; inputId: string; content: string }[]>([]);
  // 会话内定时任务页签里待定位的任务；打开任务详情后由页签消费并清空。
  const [scheduleFocusId, setScheduleFocusId] = useState<string | null>(null);

  const flowRef = useRef<HTMLDivElement | null>(null);
  const inputRef = useRef<HTMLTextAreaElement | null>(null);
  const currentIdRef = useRef('');
  const liveLogRef = useRef<{ id: string; seq: number; duringLoad?: SessionLogEvent[] }>({ id: '', seq: 0 });
  const mountedRef = useRef(true);
  // 初始绑定只在挂载时读取，手动切换后的列表刷新要以窗口当前会话为准。
  const initialId = useRef(initialSessionId);
  const attachmentsRef = useRef<PendingAttachment[]>([]);
  const attachmentsOwnerRef = useRef('');
  const dragDepthRef = useRef(0);

  const replaceAttachments = useCallback((next: PendingAttachment[]) => {
    attachmentsRef.current = next;
    setAttachments(next);
  }, []);

  const clearAttachments = useCallback(() => {
    releaseAttachments(attachmentsRef.current);
    replaceAttachments([]);
  }, [replaceAttachments]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      releaseAttachments(attachmentsRef.current);
      attachmentsRef.current = [];
    };
  }, []);

  useEffect(() => {
    currentIdRef.current = current?.id ?? '';
  }, [current?.id]);

  useEffect(() => { void refreshModels(); }, [refreshModels, reloadToken]);

  const nonEmptySessions = useMemo(
    () => sessions.filter((item) => item.id === current?.id || hasSessionContent(item)),
    [sessions, current?.id],
  );

  const running = flow.turnActive || current?.status === SESSION_STATUS_RUNNING
    || current?.status === SESSION_STATUS_WAITING_APPROVAL || current?.status === SESSION_STATUS_WAITING_INPUT;
  const inputState = useMemo(() => {
    let runId = '';
    const consumed = new Set<string>();
    const undelivered = new Set<string>();
    for (const ev of events) {
      const data = asRecord(ev.data);
      if (ev.type === 'turn.start') {
        runId = readString(data?.run_id) ?? '';
      } else if (ev.type === 'turn.end') {
        runId = '';
        for (const id of readArray(data?.undelivered) ?? []) {
          if (typeof id === 'string') undelivered.add(id);
        }
      } else if (ev.type === 'message.user') {
        const id = readString(data?.input_id);
        if (id) consumed.add(id);
      }
    }
    return { runId, consumed, undelivered };
  }, [events]);
  const supplementRunId = current?.mode === SESSION_MODE_EXECUTOR && current.status === SESSION_STATUS_RUNNING
    && flow.turnActive && flow.approvals.length === 0 && flow.questions.length === 0 ? inputState.runId : '';
  const queuedCount = queuedInputs.filter((item) => item.sessionId === draftKey).length;

  // 事件可能先于排队回执到达；重拉快照后也按同一个 inputId 对账，不生成临时聊天气泡。
  useEffect(() => {
    const settled = queuedInputs.filter((item) => item.sessionId === draftKey
      && (inputState.consumed.has(item.inputId) || inputState.undelivered.has(item.inputId)));
    if (settled.length === 0) return;
    setQueuedInputs((prev) => prev.filter((item) => !settled.includes(item)));
    const failed = settled.filter((item) => inputState.undelivered.has(item.inputId));
    if (failed.length > 0) {
      setDrafts((prev) => ({
        ...prev,
        [draftKey]: [...failed.map((item) => item.content), prev[draftKey]].filter(Boolean).join('\n'),
      }));
      setNote(`${failed.length} 条补充指令未投递，已放回草稿`);
    }
  }, [draftKey, inputState, queuedInputs]);

  const loadSnapshot = useCallback(
    async (id: string) => {
      currentIdRef.current = id;
      const sameSession = liveLogRef.current.id === id;
      if (!sameSession) setNote('');
      const duringLoad: SessionLogEvent[] = [];
      liveLogRef.current = { id, seq: sameSession ? liveLogRef.current.seq : 0, duringLoad };
      if (attachmentsOwnerRef.current !== id) {
        clearAttachments();
        attachmentsOwnerRef.current = id;
      }
      try {
        const res = await rpc(RPC_METHODS.SessionGet, { id, afterSeq: 0 });
        // 快照返回前用户可能已切到另一会话，过期响应不覆盖当前界面。
        if (!mountedRef.current || currentIdRef.current !== id || liveLogRef.current.duringLoad !== duringLoad) {
          return;
        }
        const meta = parseSessionMeta(res.meta);
        if (meta) {
          setCurrent(meta);
          setSessions((prev) => upsertSession(prev, meta));
        }
        const loaded: SessionLogEvent[] = [];
        for (const raw of readArray(res.events) ?? []) {
          const ev = parseSessionLogEvent(raw);
          if (ev) {
            loaded.push(ev);
          }
        }
        // 快照生成后、响应到达前可能已经收到消费事件，重建对话时保留这段增量。
        const snapshotSeq = loaded.at(-1)?.seq ?? 0;
        loaded.push(...duringLoad.filter((ev) => ev.seq > snapshotSeq));
        let next = rebuildFlowFromEvents(loaded);
        for (const raw of readArray(res.approvals) ?? []) {
          const item = parseApprovalRequest(raw);
          if (item) {
            next = { ...next, approvals: [...next.approvals, item] };
          }
        }
        for (const raw of readArray(res.questions) ?? []) {
          const item = parseQuestionRequest(raw);
          if (item) {
            next = { ...next, questions: [...next.questions, item] };
          }
        }
        liveLogRef.current = { id, seq: loaded.at(-1)?.seq ?? 0 };
        setEvents(loaded.length > MAX_SESSION_EVENTS ? loaded.slice(loaded.length - MAX_SESSION_EVENTS) : loaded);
        setFlow(next);
        setFollow(true);
      } catch (err) {
        if (mountedRef.current && liveLogRef.current.duringLoad === duringLoad) {
          liveLogRef.current.duringLoad = undefined;
          setNote(`取会话快照失败：${errorText(err)}`);
        }
      }
    },
    [clearAttachments],
  );

  const initializing = useRef(false);
  const reload = useCallback(() => {
    // StrictMode 和重连刷新可能同时触发首次加载，查空到创建完成期间只允许一次初始化。
    const firstLoad = !currentIdRef.current && !initialId.current;
    if (firstLoad && initializing.current) return;
    if (firstLoad) initializing.current = true;
    void (async () => {
      let failure = '取会话列表失败';
      try {
        const [tierRes, listRes] = await Promise.all([
          rpc(RPC_METHODS.TiersList),
          rpc(RPC_METHODS.SessionList, {
            workspacePath, initialOnly: true, preferredId: currentIdRef.current || initialId.current,
          }),
        ]);
        if (!mountedRef.current) {
          return;
        }
        setTiers(tierRes.items ?? []);
        setDefaultTier(tierRes.default ?? '');
        const items = parseSessionList(listRes.items);
        if (firstLoad && currentIdRef.current) return;
        if (firstLoad && listRes.items?.length === 0) {
          failure = '新建会话失败';
          const meta = await requestSession(workspacePath, SESSION_MODE_INTERACTIVE, '');
          if (!mountedRef.current || currentIdRef.current) return;
          items.push(meta);
        }
        setSessions(items);

        const keepId = currentIdRef.current || initialId.current;
        const target = items.find((item) => item.id === keepId) ?? items[0];
        if (target) {
          await loadSnapshot(target.id);
        } else {
          setCurrent(null);
          setFlow(createEmptyFlowState());
          setEvents([]);
        }
      } catch (err) {
        if (mountedRef.current) {
          setNote(`${failure}：${errorText(err)}`);
        }
      } finally {
        if (firstLoad) initializing.current = false;
      }
    })();
  }, [workspacePath, loadSnapshot]);

  useEffect(() => {
    currentIdRef.current = '';
    setCurrent(null);
    setFlow(createEmptyFlowState());
    setEvents([]);
    setPanel(null);
    setNote('');
    clearAttachments();
    attachmentsOwnerRef.current = '';
    reload();
  }, [reload, clearAttachments]);

  useEffect(() => {
    if (reloadToken > 0) {
      reload();
    }
  }, [reloadToken, reload]);

  useEffect(() => {
    if (overlayOpen) {
      setPanel(null);
    }
  }, [overlayOpen]);

  useEffect(() => {
    onStatusChange(current ? statusKindOf(current.status) : null, running);
  }, [current, running, onStatusChange]);

  const lastScrollTop = useRef(0);
  useLayoutEffect(() => {
    const el = flowRef.current;
    if (!el || !follow || viewMode !== 'chat') return;
    // 详情卡异步展开只改变正文高度。同步记录贴底位置，避免延迟到达的滚动事件被误判为用户上滚。
    const pin = () => {
      el.scrollTop = el.scrollHeight;
      lastScrollTop.current = el.scrollTop;
    };
    pin();
    const observer = new ResizeObserver(pin);
    observer.observe(el);
    if (el.firstElementChild) observer.observe(el.firstElementChild);
    return () => observer.disconnect();
  }, [follow, viewMode, current?.id]);

  const applyEvent = useCallback(
    (topic: string, data: unknown) => {
      const payload = asRecord(data);
      switch (topic) {
        case TOPIC_SESSION_CREATED:
        case TOPIC_SESSION_UPDATED: {
          const meta = parseSessionMeta(payload?.meta);
          if (!meta || meta.workspacePath !== workspacePath) {
            return;
          }
          setSessions((prev) => upsertSession(prev, meta));
          setCurrent(prev => {
            if (!prev || prev.id !== meta.id) return prev;
            // 列表状态通知可能省略窗口，只有模型坐标没变时才能保留上次详情的值。
            const same = prev.modelSource === meta.modelSource && prev.modelId === meta.modelId && prev.tier === meta.tier;
            return same && !meta.contextWindow ? { ...meta, contextWindow: prev.contextWindow } : meta;
          });
          return;
        }
        case TOPIC_SESSION_STREAM: {
          if (readString(payload?.sessionId) !== currentIdRef.current) {
            return;
          }
          const delta = readString(payload?.delta) ?? '';
          const rawKind = readString(payload?.kind);
          const kind = rawKind === SESSION_STREAM_REASONING || rawKind === SESSION_STREAM_RESET ? rawKind : 'text';
          setFlow((prev) => appendStreamDeltaToFlow(prev, kind, delta));
          return;
        }
        case TOPIC_SESSION_EVENT: {
          if (readString(payload?.sessionId) !== currentIdRef.current) {
            return;
          }
          const ev = parseSessionLogEvent(payload?.event);
          if (ev) {
            // 快照与实时广播可能重叠，对话投影和轨迹必须一起去重。
            const liveLog = liveLogRef.current;
            if (liveLog.id !== currentIdRef.current || ev.seq <= liveLog.seq) return;
            liveLog.seq = ev.seq;
            liveLog.duringLoad?.push(ev);
            setFlow((prev) => applyLogEventToFlow(prev, ev));
            setEvents((prev) => {
              const next = [...prev, ev];
              return next.length > MAX_SESSION_EVENTS ? next.slice(next.length - MAX_SESSION_EVENTS) : next;
            });
          }
          return;
        }
        case TOPIC_SESSION_APPROVAL: {
          if (readString(payload?.sessionId) !== currentIdRef.current) {
            return;
          }
          const req = parseApprovalRequest(payload);
          if (!req) {
            return;
          }
          setFlow((prev) =>
            prev.approvals.some((item) => item.requestId === req.requestId)
              ? prev
              : { ...prev, approvals: [...prev.approvals, req] },
          );
          setFollow(true);
          return;
        }
        case TOPIC_SESSION_QUESTION: {
          if (readString(payload?.sessionId) !== currentIdRef.current) {
            return;
          }
          const req = parseQuestionRequest(payload);
          if (!req) {
            return;
          }
          setFlow((prev) =>
            prev.questions.some((item) => item.requestId === req.requestId)
              ? prev
              : { ...prev, questions: [...prev.questions, req] },
          );
          setFollow(true);
          return;
        }
        default:
          return;
      }
    },
    [workspacePath],
  );

  const openPanel = useCallback((kind: PanelKind, mode: SessionMode = SESSION_MODE_INTERACTIVE) => {
    if (kind === 'tier' || kind === 'new-tier') {
      setReasoning(kind === 'tier' ? current?.reasoning || 'medium' : 'medium');
      setModelQuery('');
      setModelGroupFilter('all');
    }
    setPanel({ kind, mode, sel: 0 });
  }, [current?.reasoning]);

  const closePanel = useCallback(() => {
    setPanel(null);
  }, []);

  useEffect(() => {
    // Ctrl+L 的完整候选列表只在打开切换面板时读取，避免每个窗格挂载时重复加载。
    if (panel?.kind !== 'switch') return;
    const controller = new AbortController();
    void rpc(RPC_METHODS.SessionList, { workspacePath }, { signal: controller.signal }).then((result) => {
      if (!controller.signal.aborted) setSessions(parseSessionList(result.items));
    }).catch((err: unknown) => {
      if (!controller.signal.aborted) setNote(errorText(err));
    });
    return () => controller.abort();
  }, [panel?.kind, workspacePath]);

  const focusInput = useCallback(() => {
    inputRef.current?.focus();
  }, []);

  const decide = useCallback(
    async (requestId: string, decision: ApprovalDecision) => {
      const id = currentIdRef.current;
      if (id === '') {
        return;
      }
      setFlow((prev) => ({
        ...prev,
        approvals: prev.approvals.filter((item) => item.requestId !== requestId),
      }));
      try {
        await rpc(RPC_METHODS.SessionApprove, { id, requestId, decision });
      } catch (err) {
        onNotify('审批应答失败', errorText(err));
        void loadSnapshot(id);
      }
    },
    [loadSnapshot, onNotify],
  );

  const answer = useCallback(
    async (requestId: string, text: string) => {
      const id = currentIdRef.current;
      if (id === '') {
        return;
      }
      setFlow((prev) => ({
        ...prev,
        questions: prev.questions.filter((item) => item.requestId !== requestId),
      }));
      try {
        await rpc(RPC_METHODS.SessionAnswer, { id, requestId, answer: text });
      } catch (err) {
        onNotify('回答提问失败', errorText(err));
        void loadSnapshot(id);
      }
    },
    [loadSnapshot, onNotify],
  );

  const removeAttachment = useCallback(
    (attachmentId: string) => {
      const list = attachmentsRef.current;
      const target = list.find((item) => item.id === attachmentId);
      if (target) {
        URL.revokeObjectURL(target.previewUrl);
      }
      replaceAttachments(list.filter((item) => item.id !== attachmentId));
    },
    [replaceAttachments],
  );

  const addFiles = useCallback(
    async (files: readonly File[]) => {
      if (files.length === 0) {
        return;
      }
      if (currentIdRef.current === '') {
        setNote('请先按 Ctrl+N 新建会话');
        return;
      }
      const added: PendingAttachment[] = [];
      const errors: string[] = [];
      for (const file of files) {
        try {
          added.push(await readAttachment(file));
        } catch (err) {
          errors.push(`${file.name}：${errorText(err)}`);
        }
      }
      if (!mountedRef.current) {
        releaseAttachments(added);
        return;
      }
      if (added.length > 0) {
        replaceAttachments([...attachmentsRef.current, ...added]);
      }
      if (errors.length > 0) {
        setNote(`附件读取失败：${errors.join('；')}`);
      }
    },
    [replaceAttachments],
  );

  const send = useCallback(
    async (content: string) => {
      const id = currentIdRef.current;
      if (id === '') {
        setNote('请先按 Ctrl+N 新建会话');
        return;
      }
      if (id !== draftKey || (running && !supplementRunId) || sending) {
        return;
      }
      const pending = attachmentsRef.current;
      const refs = designReferences;
      if (supplementRunId) {
        if (pending.length || refs.length) {
          setNote('补充指令仅支持文本，请移除附件和设计稿引用后再发送');
          return;
        }
        if (!content.trim()) return;
        setSending(true);
        try {
          const receipt = parseTaskMessageResult(await rpc(RPC_METHODS.TaskMessage, {
            workspacePath, runId: supplementRunId, sessionId: id, content,
          }));
          if (!receipt?.queued || receipt.runId !== supplementRunId || receipt.sessionId !== id) {
            throw new Error('未收到对应执行会话的排队回执');
          }
          if (!mountedRef.current) return;
          setQueuedInputs((prev) => [...prev, { sessionId: id, inputId: receipt.inputId, content }]);
          setDrafts((prev) => prev[id] === content ? { ...prev, [id]: '' } : prev);
          if (currentIdRef.current === id) {
            setNote('');
            setFollow(true);
          }
        } catch (err) {
          if (mountedRef.current && currentIdRef.current === id) setNote(`补充指令失败：${errorText(err)}`);
        } finally {
          if (mountedRef.current) setSending(false);
        }
        return;
      }
      const invalidRef = refs.find((ref) => ref.invalidReason !== undefined);
      if (invalidRef) {
        setNote(`设计稿引用已失效（${invalidRef.invalidReason ?? '目标已变化'}），请重新选取或移除后再发送`);
        return;
      }
      // 确认定稿引用发送前向服务端核对方案与修订仍有效；缺失修订时明确阻断，不回退到最新稿。
      const confirmedRefs = refs.filter((ref) => ref.scope === 'confirmed');
      if (confirmedRefs.length > 0) {
        setSending(true);
        try {
          for (const ref of confirmedRefs) {
            const confirmed = await designConfirmed({ workspacePath, id: ref.designId });
            if (confirmed.revision !== ref.revision || (ref.digest !== undefined && ref.digest !== '' && confirmed.digest !== ref.digest)) {
              setNote(`设计稿「${ref.designName}」的已确认修订 v${ref.revision} 已失效，请重新确认或移除该引用后再发送`);
              return;
            }
          }
        } catch (err) {
          setNote(`核对已确认定稿失败：${designErrorText(err)}。请重新确认或移除该引用后再发送`);
          return;
        } finally {
          if (mountedRef.current) {
            setSending(false);
          }
        }
      }
      if (content.trim() === '' && pending.length === 0 && refs.length === 0) {
        return;
      }
      setSending(true);
      setFollow(true);
      const sentIds = new Set(pending.map((item) => item.id));
      const sentRefIds = new Set(refs.map((ref) => ref.id));
      const payloadContent = buildDesignReferencePrompt(refs, content);
      try {
        const attachmentInputs = pending.map((item) => ({
          name: item.name,
          mediaType: item.mimeType,
          dataBase64: item.base64,
        }));
        await rpc(RPC_METHODS.SessionSend, {
          id,
          content: payloadContent,
          approvalPolicy: policies[id] || undefined,
          ...(attachmentInputs.length > 0 ? { attachments: attachmentInputs } : {}),
        });
        // 等待发送响应期间可能已切换会话或开始编辑下一条消息；发送失败时草稿与引用原样保留。
        setDrafts((prev) => (prev[id]?.trim() === content.trim() ? { ...prev, [id]: '' } : prev));
        if (attachmentsOwnerRef.current === id) {
          const remaining = attachmentsRef.current;
          const sent = remaining.filter((item) => sentIds.has(item.id));
          releaseAttachments(sent);
          replaceAttachments(remaining.filter((item) => !sentIds.has(item.id)));
        }
        if (refs.length > 0) {
          const remainingRefs = designReferences.filter((ref) => !sentRefIds.has(ref.id));
          onDesignReferencesChange(id, remainingRefs);
        }
        setNote('');
      } catch (err) {
        setNote(`发送消息失败：${errorText(err)}`);
      } finally {
        if (mountedRef.current) {
          setSending(false);
        }
      }
    },
    [draftKey, running, supplementRunId, sending, replaceAttachments, policies, designReferences, onDesignReferencesChange, workspacePath],
  );

  const cancel = useCallback(async () => {
    const id = currentIdRef.current;
    if (id === '') {
      return;
    }
    try {
      await rpc(RPC_METHODS.SessionCancel, { id });
    } catch (err) {
      setNote(`中断失败：${errorText(err)}`);
    }
  }, []);

  const createSession = useCallback(
    async (mode: SessionMode, tier: string, selected?: Omit<SessionSetModelParams, 'id'>) => {
      try {
        const meta = await requestSession(workspacePath, mode, tier);
        if (selected) await rpc(RPC_METHODS.SessionSetModel, { id: meta.id, ...selected });
        if (!mountedRef.current) return;
        if (currentIdRef.current) {
          onOpenSession(meta.id);
          return;
        }
        setSessions((prev) => upsertSession(prev, meta));
        await loadSnapshot(meta.id);
      } catch (err) {
        setNote(`新建会话失败：${errorText(err)}`);
      }
    },
    [workspacePath, loadSnapshot, onOpenSession],
  );

  const forkSession = useCallback(
    async (seq: number) => {
      const id = currentIdRef.current;
      if (id === '') {
        return;
      }
      try {
        const res = await rpc(RPC_METHODS.SessionFork, { id, seq, title: '' });
        const meta = parseSessionMeta(res);
        if (!meta) {
          setNote('分叉失败：服务端返回的会话元数据不符合契约');
          return;
        }
        if (mountedRef.current) onOpenSession(meta.id);
      } catch (err) {
        setNote(`分叉失败：${errorText(err)}`);
      }
    },
    [onOpenSession],
  );

  const modelChoices = useMemo(() => {
    const seen = new Set<string>();
    const list = [
      ...(models?.aggregate ?? []).map((item) => ({
        ...item,
        source: 'aggregate' as const,
        groupKey: 'aggregate',
        group: '聚合渠道',
        groupKind: 'aggregate' as const,
      })),
      ...(models?.providers ?? []).flatMap((provider) =>
        (provider.models ?? []).map((item) => ({
          ...item,
          source: 'provider' as const,
          groupKey: `provider:${provider.provider || provider.displayName}`,
          group: provider.displayName,
          groupKind: 'provider' as const,
        })),
      ),
      ...(models?.official ?? []).flatMap((endpoint) =>
        (endpoint.models ?? []).map((item) => ({
          ...item,
          source: 'official' as const,
          groupKey: `official:${endpoint.name}`,
          group: `官方 API · ${endpoint.name}`,
          groupKind: 'official' as const,
        })),
      ),
    ];
    return list.filter((item) => {
      const key = `${item.source}:${item.id}`;
      if (seen.has(key)) {
        return false;
      }
      seen.add(key);
      return true;
    });
  }, [models]);
  const [modelGroupFilter, setModelGroupFilter] = useState<string>('all');
  const modelFilterTabs = useMemo(() => {
    const map = new Map<string, { key: string; label: string; count: number; kind: 'aggregate' | 'provider' | 'official' }>();
    for (const item of modelChoices) {
      const existing = map.get(item.groupKey);
      if (existing) {
        existing.count += 1;
      } else {
        map.set(item.groupKey, { key: item.groupKey, label: item.group, count: 1, kind: item.groupKind });
      }
    }
    return [...map.values()];
  }, [modelChoices]);
  const filteredModels = useMemo(() => {
    const q = modelQuery.trim().toLowerCase();
    return modelChoices.filter((item) => {
      if (modelGroupFilter !== 'all' && item.groupKey !== modelGroupFilter) {
        return false;
      }
      if (q === '') {
        return true;
      }
      return `${item.group} ${item.id} ${item.name}`.toLowerCase().includes(q);
    });
  }, [modelChoices, modelQuery, modelGroupFilter]);
  // 输入区显示当前配置模型；实际命中的渠道路由另由下方差异条展示，避免切换后仍显示上次路由。
  const selectedTier = tiers.find(item => item.name === (current?.tier || defaultTier));
  const usesPreset = !current?.modelId || current.modelSource === 'tier';
  const configuredChoice = usesPreset
    ? modelChoices.find(item => selectedTier && (item.id === selectedTier.channel + '/' + selectedTier.model || item.id === selectedTier.model))
    : modelChoices.find(item => item.source === current?.modelSource && item.id === current?.modelId);
  const configuredModel = configuredChoice?.name || (usesPreset ? selectedTier?.model : current?.modelId)
    || current?.lastRoute?.model || '未选择模型';
  const sourceName = configuredChoice?.group || (usesPreset ? selectedTier?.channel : current?.modelSource);
  // 思考强度单独成片展示，模型胶囊本身只拼渠道与模型名，避免三段文本挤在一起被截断。
  const modelLabel = [sourceName, configuredModel].filter(Boolean).join(' · ');
  const reasoningLabel = current?.reasoning || (usesPreset && selectedTier?.reasoning) || '默认推理';
  /** 配置模型与实际路由在模型或渠道上不一致时才展示实际路由，便于发现回落与切换。 */
  const routeDiff = (() => {
    const route = current?.lastRoute;
    if (!current || !route) {
      return '';
    }
    const configuredModel = current.modelId !== ''
      ? bareModelId(current.modelSource, current.modelId)
      : tiers.find((tier) => tier.name === current.tier)?.model ?? '';
    const modelDiffers = configuredModel !== '' && route.model !== '' && !sameModelId(route.model, configuredModel);
    const providerDiffers = current.modelSource === 'provider' && (() => {
      const prefix = current.modelId.split('/')[0] ?? '';
      return route.provider !== '' && prefix !== '' && route.provider !== prefix && route.providerName !== prefix;
    })();
    if (!modelDiffers && !providerDiffers) {
      return '';
    }
    return [route.providerName || route.provider, route.accountName, route.model].filter((part) => part !== '').join(' · ');
  })();
  // 聚合渠道按候选池动态路由，配置本身看不出命中了哪个供应商/账号，故常驻显示，不依赖 routeDiff 的“与配置不同才显示”逻辑。
  const aggregateRoute = (() => {
    const route = current?.lastRoute;
    if (!current || current.modelSource !== 'aggregate' || !route) {
      return '';
    }
    return [route.providerName || route.provider, route.accountName].filter((part) => part !== '').join(' · ');
  })();

  const handleReopenDesign = useCallback(() => {
    if (!current) {
      setNote('请先新建或选择会话');
      return;
    }
    if (associatedDesigns.length === 0) {
      setNote('当前会话还没有关联的设计稿，请先从设计稿入口打开预览');
      return;
    }
    if (associatedDesigns.length === 1) {
      const only = associatedDesigns[0];
      if (only) {
        onReopenDesign(only.designId, only.revision);
      }
      return;
    }
    openPanel('design-reopen');
  }, [associatedDesigns, current, onReopenDesign, openPanel]);

  const panelRows = useMemo(() => {
    if (!panel) {
      return [];
    }
    switch (panel.kind) {
      case 'new-mode':
        return [
          { key: SESSION_MODE_INTERACTIVE, label: '交互（interactive）' },
          { key: SESSION_MODE_EXECUTOR, label: '执行器（executor）' },
        ];
      case 'new-tier':
        return [
          ...filteredModels.map((item) => ({
            key: `model:${item.source}:${item.id}`,
            label: `${item.group} · ${item.name} · ${item.id}`,
            groupKey: item.groupKey,
            groupLabel: item.group,
            groupKind: item.groupKind,
            title: item.name,
            subtitle: item.id,
            active: false,
          })),
        ];
      case 'switch':
        return nonEmptySessions.map((meta) => ({
          key: meta.id,
          label: `${sessionLabel(meta)} · ${modeLabel(meta.mode)} · ${meta.modelId || tiers.find(item => item.name === meta.tier)?.model || '未选择模型'} · ${meta.status}`,
        }));
      case 'tier':
        return [
          ...filteredModels.map((item) => ({
            key: `model:${item.source}:${item.id}`,
            label: `${item.group} · ${item.name} · ${item.id}`,
            groupKey: item.groupKey,
            groupLabel: item.group,
            groupKind: item.groupKind,
            title: item.name,
            subtitle: item.id,
            active: configuredChoice === item,
          })),
        ];
      case 'fork':
        return flow.forkPoints.map((point: ForkPoint) => ({
          key: String(point.seq),
          label: `#${point.seq} ${point.label}`,
        }));
      case 'design-reopen':
        return associatedDesigns.map((item) => ({
          key: `${item.designId}#${item.revision}`,
          label: `${item.title || item.designId}${item.revision > 0 ? ` · v${item.revision}` : ' · 当前稿'}`,
        }));
      default:
        return [];
    }
  }, [panel, nonEmptySessions, flow.forkPoints, filteredModels, configuredChoice, tiers, associatedDesigns]);

  const groupedModelRows = useMemo(() => {
    if (!panel || (panel.kind !== 'tier' && panel.kind !== 'new-tier')) {
      return [];
    }
    type GroupedRow = {
      idx: number;
      key: string;
      title: string;
      subtitle: string;
      isFree: boolean;
      active: boolean;
    };
    const groups: {
      groupKey: string;
      groupLabel: string;
      groupKind: 'aggregate' | 'provider' | 'official';
      rows: GroupedRow[];
    }[] = [];
    const byKey = new Map<string, (typeof groups)[number]>();
    panelRows.forEach((raw, idx) => {
      const row = raw as {
        key: string;
        label: string;
        groupKey?: string;
        groupLabel?: string;
        groupKind?: 'aggregate' | 'provider' | 'official';
        title?: string;
        subtitle?: string;
        active?: boolean;
      };
      const gk = row.groupKey ?? 'other';
      const gl = row.groupLabel ?? '其他';
      const kind = row.groupKind ?? 'provider';
      let group = byKey.get(gk);
      if (!group) {
        group = { groupKey: gk, groupLabel: gl, groupKind: kind, rows: [] };
        byKey.set(gk, group);
        groups.push(group);
      }
      const rawTitle = row.title ?? row.label;
      const isFree = /免费|-free\b/i.test(rawTitle) || /-free\b/i.test(row.subtitle ?? '');
      const cleanTitle = rawTitle.replace(/\s*·\s*免费\s*$/, '').trim();
      group.rows.push({
        idx,
        key: row.key,
        title: cleanTitle || rawTitle,
        subtitle: row.subtitle ?? '',
        isFree,
        active: Boolean(row.active),
      });
    });
    return groups;
  }, [panel, panelRows]);

  const modelSearch = useRef<HTMLInputElement>(null);
  const modelList = useRef<HTMLDivElement>(null);
  const navigating = useRef(false);
  useEffect(() => {
    if (!navigating.current) return;
    navigating.current = false;
    modelList.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
  }, [panel]);

  useEffect(() => {
    if (modelList.current) modelList.current.scrollTop = 0;
  }, [modelGroupFilter, modelQuery]);

  const confirmPanel = useCallback(
    (index?: number) => {
      if (!panel) {
        return;
      }
      const row = panelRows[index ?? panel.sel];
      switch (panel.kind) {
        case 'new-mode':
          setPanel({
            kind: 'new-tier',
            mode: row?.key === SESSION_MODE_EXECUTOR ? SESSION_MODE_EXECUTOR : SESSION_MODE_INTERACTIVE,
            sel: 0,
          });
          return;
        case 'new-tier': {
          if (!row) return;
          const choice = filteredModels.find((item) => row.key === `model:${item.source}:${item.id}`);
          setPanel(null);
          if (choice) void createSession(panel.mode, '', { modelSource: choice.source, modelId: choice.id, reasoning });
          return;
        }
        case 'switch': {
          const id = row?.key;
          setPanel(null);
          if (id) {
            const meta = sessions.find((item) => item.id === id) ?? null;
            currentIdRef.current = id;
            setCurrent(meta);
            setFlow(createEmptyFlowState());
            setEvents([]);
            setFollow(true);
            void loadSnapshot(id);
          }
          return;
        }
        case 'tier': {
          if (!row) return;
          const choice = filteredModels.find((item) => row.key === `model:${item.source}:${item.id}`);
          setPanel(null);
          if (choice) {
            const id = currentIdRef.current;
            void rpc(RPC_METHODS.SessionSetModel, { id, modelSource: choice.source, modelId: choice.id, reasoning }).then(() => loadSnapshot(id)).catch((err: unknown) => setNote(`切换模型失败：${errorText(err)}`));
          }
          return;
        }
        case 'fork': {
          const seq = Number(row?.key);
          setPanel(null);
          if (Number.isFinite(seq) && seq > 0) {
            void forkSession(seq);
          }
          return;
        }
        case 'design-reopen': {
          const key = row?.key;
          setPanel(null);
          const target = associatedDesigns.find((item) => `${item.designId}#${item.revision}` === key);
          if (target) {
            onReopenDesign(target.designId, target.revision);
          }
          return;
        }
        default:
          return;
      }
    },
    [panel, panelRows, sessions, createSession, loadSnapshot, forkSession, filteredModels, reasoning, associatedDesigns, onReopenDesign],
  );

  const handleKey = useCallback(
    (event: KeyboardEvent): boolean => {
      if (panel) {
        if (event.isComposing) return true;
        if (event.key === 'Enter' && event.target instanceof HTMLButtonElement) return true;
        if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
          modelSearch.current?.focus({ preventScroll: true });
          navigating.current = true;
        }
        switch (event.key) {
          case 'ArrowUp':
            event.preventDefault();
            setPanel((prev) => (prev ? { ...prev, sel: Math.max(0, prev.sel - 1) } : prev));
            return true;
          case 'ArrowDown':
            event.preventDefault();
            setPanel((prev) =>
              prev ? { ...prev, sel: Math.min(prev.sel + 1, Math.max(0, panelRows.length - 1)) } : prev,
            );
            return true;
          case 'Enter':
            event.preventDefault();
            confirmPanel();
            return true;
          case 'Escape':
            event.preventDefault();
            setPanel((prev) =>
              prev && prev.kind === 'new-tier'
                ? { kind: 'new-mode', mode: SESSION_MODE_INTERACTIVE, sel: 0 }
                : null,
            );
            return true;
          default:
            return true;
        }
      }

      if (event.ctrlKey && !event.altKey && !event.metaKey) {
        switch (event.key.toLowerCase()) {
          case 'n':
            event.preventDefault();
            openPanel('new-mode');
            return true;
          case 'l':
            event.preventDefault();
            if (sessions.length === 0) {
              setNote('当前目录尚无会话，按 Ctrl+N 新建');
              return true;
            }
            openPanel('switch');
            return true;
          case 't':
            event.preventDefault();
            if (!current) {
              setNote('请先按 Ctrl+N 新建会话');
              return true;
            }
            if (modelChoices.length === 0) {
              setNote('尚无可用模型');
              return true;
            }
            openPanel('tier');
            return true;
          case 'f':
            event.preventDefault();
            if (!current) {
              setNote('请先按 Ctrl+N 新建会话');
              return true;
            }
            if (flow.forkPoints.length === 0) {
              setNote('当前会话尚无可分叉的事件');
              return true;
            }
            openPanel('fork');
            return true;
          case 'd':
            event.preventDefault();
            handleReopenDesign();
            return true;
          default:
            return false;
        }
      }

      if (event.key === 'Escape') {
        // 窗口在捕获阶段分派快捷键，候选菜单应先于中断运行处理 Esc。
        if (event.target instanceof HTMLTextAreaElement && event.target.getAttribute('aria-expanded') === 'true') {
          return false;
        }
        if (running && current) {
          event.preventDefault();
          void cancel();
          return true;
        }
        return false;
      }

      return false;
    },
    [
      panel,
      panelRows.length,
      confirmPanel,
      openPanel,
      sessions.length,
      current,
      modelChoices.length,
      flow.forkPoints.length,
      running,
      cancel,
      handleReopenDesign,
    ],
  );

  useEffect(() => {
    registerHandle({ handleKey, applyEvent, reload, focusInput, closePanel });
    return () => {
      registerHandle(null);
    };
  }, [registerHandle, handleKey, applyEvent, reload, focusInput, closePanel]);

  const inputPrompts = useMemo<UserChatItem[]>(
    () => flow.items.filter((item): item is UserChatItem => item.type === 'user'),
    [flow.items],
  );
  const pendingCount = flow.approvals.length + flow.questions.length;
  const displayTitle = current && (!current.title || current.title === current.id) && inputPrompts[0]
    ? oneLine(inputPrompts[0].text, 80)
    : current ? sessionLabel(current) : '未选择会话';
  const sessionId = current?.id;
  const tabTitle = current && displayTitle === sessionId
    ? '新会话 · ' + new Date(current.createdAt).toLocaleTimeString('zh-CN', { hour12: false })
    : displayTitle;
  useEffect(() => {
    if (sessionId) onSessionChange(sessionId, tabTitle);
  }, [sessionId, tabTitle, onSessionChange]);

  const waiting = pendingCount > 0 || current?.status === SESSION_STATUS_WAITING_APPROVAL ||
    current?.status === SESSION_STATUS_WAITING_INPUT;
  const stateLabel = waiting ? '等待处理' : running ? '运行中'
    : current?.status === SESSION_STATUS_FAILED ? '失败'
    : current?.status === SESSION_STATUS_CANCELLED ? '已中断'
    : current?.status === SESSION_STATUS_DONE ? '已完成' : '就绪';

  const trajectoryModel = useMemo(
    () => (viewMode === 'trajectory' ? buildTrajectoryModel(events) : null),
    [viewMode, events],
  );
  // 定时任务注入的用户消息改写为可读标签，并把原始解析结果交给触发回合卡片。
  const scheduleFlow = useMemo(() => rewriteScheduleReminders(flow), [flow]);
  const scheduleCreateCards = useMemo(() => collectScheduleCreateCards(flow.items), [flow.items]);

  /** 打开指定定时任务：优先交给上层跳转到任务管理页，未接线时在会话内页签定位。 */
  const openScheduleTask = useCallback((taskId: string) => {
    if (onOpenScheduleTask !== undefined) {
      onOpenScheduleTask(taskId);
      return;
    }
    setScheduleFocusId(taskId);
    setViewMode('schedule');
  }, [onOpenScheduleTask]);
  const consumeScheduleFocus = useCallback(() => { setScheduleFocusId(null); }, []);

  useEffect(() => {
    // 切换会话或关闭目录时收起任务页签，避免上一个会话的任务定位残留。
    setScheduleFocusId(null);
  }, [current?.id, workspacePath]);
  const route = current?.lastRoute;
  // 旧服务没有窗口字段。仅在此时按实际落点兼容旧快照，不能把之前模型的路由套在新模型上。
  const logicalId = usesPreset ? selectedTier?.model : current?.modelId;
  const routedWindow = route && logicalId && (usesPreset || current?.modelSource === 'aggregate')
    && sameModelId(bareModelId('aggregate', logicalId), route.model)
    && modelChoices.find(item => item.source === 'provider' && item.id === route.provider + '/' + route.model)?.contextWindow;
  const contextWindow = current?.contextWindow || routedWindow || configuredChoice?.contextWindow || selectedTier?.contextWindow || 0;
  const { input: meterInput, output: meterOutput } = useMemo(() => contextUsage(events), [events]);

  const openLightbox = useCallback((images: LightboxImage[], initialIndex: number) => {
    if (images.length === 0) {
      return;
    }
    setLightbox({ images, index: initialIndex });
  }, []);

  const previewAttachment = useCallback(
    (index: number) => {
      const images = attachmentsRef.current
        .filter((item) => item.mimeType.startsWith('image/'))
        .map((item) => ({ src: item.previewUrl, name: item.name }));
      openLightbox(images, index);
    },
    [openLightbox],
  );

  const inspectSeq = useCallback((seq: number) => {
    setViewMode('trajectory');
    setFocusSeq(seq);
  }, []);

  const quickPrompt = useCallback(
    (prompt: string) => {
      setDrafts((prev) => {
        const key = currentIdRef.current;
        if (key === '') {
          return prev;
        }
        const existing = prev[key] ?? '';
        return { ...prev, [key]: existing.trim() === '' ? prompt : `${existing}\n${prompt}` };
      });
      inputRef.current?.focus();
    },
    [],
  );

  const handlePaste = async (event: ReactClipboardEvent<HTMLDivElement>) => {
    const target = event.target;
    if (!current || panel || (target !== inputRef.current && target instanceof HTMLInputElement)) return;
    const files = filesFromClipboard(event.nativeEvent);
    if (!files.length && !event.clipboardData.types.includes('Files')) return;
    event.preventDefault();
    const el = inputRef.current;
    const start = target === el && el ? el.selectionStart : input.length;
    const end = target === el && el ? el.selectionEnd : input.length;
    try {
      // WebView2 的 File 不暴露绝对路径，只有资源管理器复制的文件能从宿主取得引用。
      const paths = await clipboardFiles();
      if (currentIdRef.current !== draftKey) return;
      if (paths.length) {
        const refs = paths.map(path => /\s/.test(path) ? '@"' + path + '"' : '@' + path).join(' ') + ' ';
        const insert = (start && !/\s/.test(input[start - 1] ?? '') ? ' ' : '') + refs;
        setDrafts(prev => {
          if ((prev[draftKey] ?? '') !== input) return prev;
          return { ...prev, [draftKey]: input.slice(0, start) + insert + input.slice(end) };
        });
        requestAnimationFrame(() => {
          if (el && el.value === input.slice(0, start) + insert + input.slice(end)) {
            el.focus();
            el.setSelectionRange(start + insert.length, start + insert.length);
          }
        });
        return;
      }
    } catch {
      if (currentIdRef.current !== draftKey) return;
    }
    if (files.length && files.every(file => file.type.startsWith('image/'))) {
      void addFiles(files);
    } else {
      setNote('无法获取文件路径，请从资源管理器重新复制文件。');
    }
  };

  const handleDragEnter = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!current) {
      return;
    }
    if (!Array.from(event.dataTransfer.types ?? []).includes('Files')) {
      return;
    }
    event.preventDefault();
    dragDepthRef.current += 1;
    setDragActive(true);
  };

  const handleDragOver = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!current) {
      return;
    }
    event.preventDefault();
    event.dataTransfer.dropEffect = 'copy';
  };

  const handleDragLeave = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!current) {
      return;
    }
    event.preventDefault();
    dragDepthRef.current = Math.max(0, dragDepthRef.current - 1);
    if (dragDepthRef.current === 0) {
      setDragActive(false);
    }
  };

  const handleDrop = (event: ReactDragEvent<HTMLDivElement>) => {
    if (!current) {
      return;
    }
    event.preventDefault();
    dragDepthRef.current = 0;
    setDragActive(false);
    const files = filesFromDrop(event.nativeEvent);
    if (files.length > 0) {
      void addFiles(files);
    }
  };

  return (
    <div
      className="ma-session"
      onPaste={handlePaste}
      onDragEnter={handleDragEnter}
      onDragOver={handleDragOver}
      onDragLeave={handleDragLeave}
      onDrop={handleDrop}
    >
      <PaneToolbar>
        <div className="ma-session__actions" role="toolbar" aria-label="会话操作">
          <div className="ma-session__view-tabs" role="tablist" aria-label="会话视图">
            <button
              type="button"
              role="tab"
              aria-selected={viewMode === 'chat'}
              className={`ma-session__view-tab${viewMode === 'chat' ? ' ma-session__view-tab--active' : ''}`}
              onClick={() => setViewMode('chat')}
            >
              对话
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={viewMode === 'trajectory'}
              className={`ma-session__view-tab${viewMode === 'trajectory' ? ' ma-session__view-tab--active' : ''}`}
              onClick={() => setViewMode('trajectory')}
            >
              轨迹
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={viewMode === 'schedule'}
              className={`ma-session__view-tab${viewMode === 'schedule' ? ' ma-session__view-tab--active' : ''}`}
              onClick={() => setViewMode('schedule')}
            >
              定时任务
            </button>
          </div>
          {current && (
            <SessionScheduleHeaderEntry
              sessionId={current.id}
              onOpenTask={openScheduleTask}
            />
          )}
          {current && stateLabel !== '就绪' && stateLabel !== '已完成' && (
            <span className="ma-session__state">{stateLabel}</span>
          )}
          {current && viewMode === 'chat' && (
            <button
              type="button"
              className="ma-dock-icon-btn ma-session__detail-toggle"
              title={detailMode === 'compact' ? '当前：精简步骤（点击切换详细步骤）' : '当前：详细步骤（点击切换精简步骤）'}
              aria-label={detailMode === 'compact' ? '切换为详细步骤' : '切换为精简步骤'}
              aria-pressed={detailMode === 'detailed'}
              onClick={() => setDetailMode((prev) => (prev === 'compact' ? 'detailed' : 'compact'))}
            >
              <Logs size={14} aria-hidden="true" />
            </button>
          )}
        </div>
      </PaneToolbar>

      {models?.legacy_jethub_warning && <div className="ma-session__notice" role="alert">当前配置文件仍残留外部 DSH 8326 档位。 <button type="button" onClick={() => void rpc(RPC_METHODS.ConfigMigrateLocal).then(() => { reload(); return refreshModels(); }).catch((err: unknown) => setNote(`迁移失败：${errorText(err)}`))}>一键切回本机内置渠道</button></div>}
      {current && routeDiff !== '' && (
        <div className="ma-session__model-info" title="配置模型与实际命中渠道不同">实际路由：{routeDiff}</div>
      )}
      {current && routeDiff === '' && aggregateRoute !== '' && (
        <div className="ma-session__model-info ma-session__model-info--muted" title="聚合渠道当前命中的供应商与账号">当前命中：{aggregateRoute}</div>
      )}
      {models && modelChoices.length === 0 && <div className="ma-session__notice">未配置可用渠道或官方 API。 <button type="button" onClick={() => onOpenProviders('providers')}>渠道中心</button> <button type="button" onClick={() => onOpenProviders('official')}>官方 API 配置</button></div>}
      <div className="ma-session__workspace">
        <div className="ma-session__chat">
          {viewMode === 'chat' ? (
            <div
              className="ma-session__flow"
              ref={flowRef}
              onScroll={(event) => {
                const el = event.currentTarget;
                const nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
                if (nearBottom) setFollow(true);
                else if (el.scrollTop < lastScrollTop.current) setFollow(false);
                lastScrollTop.current = el.scrollTop;
              }}
            >
              <div className="ma-session__flow-inner">
                <ChatFlow
                  flow={scheduleFlow.flow}
                  sessionId={sessionId}
                  detailMode={detailMode}
                  onFork={(seq) => void forkSession(seq)}
                  onInspect={inspectSeq}
                  onPreviewImages={openLightbox}
                  onApprovalDecision={(requestId, decision) => void decide(requestId, decision)}
                  onAnswerQuestion={(requestId, text) => void answer(requestId, text)}
                  onQuickPrompt={quickPrompt}
                />
                <SessionScheduleTurns turns={scheduleFlow.turns} onOpenTask={openScheduleTask} />
                <SessionScheduleCreateCards cards={scheduleCreateCards} onOpenTask={openScheduleTask} />
              </div>
            </div>
          ) : viewMode === 'trajectory' ? (
            <div className="ma-session__trajectory">
              <TrajectoryView
                events={events}
                model={trajectoryModel ?? undefined}
                sessionId={sessionId}
                focusSeq={focusSeq}
                onPreviewImages={openLightbox}
              />
            </div>
          ) : (
            <div className="ma-session__schedule">
              {sessionId !== undefined && (
                <SessionScheduleTab
                  sessionId={sessionId}
                  focusTaskId={scheduleFocusId}
                  onFocusConsumed={consumeScheduleFocus}
                  onOpenSchedule={onOpenSchedule}
                  onOpenSession={onOpenSession}
                />
              )}
            </div>
          )}

          {viewMode !== 'schedule' && (
          <div className="ma-session__composer-wrap">
            {!follow && viewMode === 'chat' && (
              <Button
                className="ma-session__jump"
                size="sm"
                icon={<ChevronDown size={14} />}
                onClick={() => setFollow(true)}
              >
                {pendingCount ? `处理 ${pendingCount} 项待办` : '回到最新消息'}
              </Button>
            )}
            {note && <div className="ma-session__notice" role="alert">{note}</div>}
            {queuedCount > 0 && <div className="ma-session__notice" role="status">{queuedCount} 条补充指令已排队，等待下一次模型调用</div>}
            <InputBar
              sessionId={sessionId}
              value={input}
              onChange={(value) => {
                setDrafts((prev) => ({ ...prev, [draftKey]: value }));
              }}
              onSend={() => void send(supplementRunId ? input : input.trim())}
              onCancel={() => void cancel()}
              running={running}
              canSupplement={Boolean(supplementRunId)}
              sending={sending}
              disabled={!current}
              placeholder={supplementRunId ? '补充文本指令，当前步骤结束后接收' : current ? '输入消息，/ 调用技能和指令，@ 引用文件' : '按 Ctrl+N 新建会话'}
              attachments={attachments}
              onAddFiles={(files) => void addFiles(files)}
              onRemoveAttachment={removeAttachment}
              onPreviewAttachment={previewAttachment}
              accessSlot={current && current.mode !== SESSION_MODE_SUBAGENT && (
                <AccessSelect inherited={defaultApproval}
                  disabled={current.mode === SESSION_MODE_EXECUTOR || sending}
                  value={current.mode === SESSION_MODE_EXECUTOR ? 'bypass' : policies[current.id] ?? ''}
                  onChange={value => setPolicies(prev => ({ ...prev, [current.id]: value }))} />
              )}
              modeLabel={current?.mode === SESSION_MODE_SUBAGENT ? modeLabel(current.mode) : undefined}
              onNewSession={() => openPanel('new-mode')}
              tierLabel={modelLabel}
              tierDisabled={!current || (modelChoices.length === 0)}
              onOpenTier={() => openPanel('tier')}
              reasoningLabel={current ? reasoningLabel : undefined}
              onOpenBalances={() => onOpenProviders('balances')}
              onOpenUsage={() => onOpenProviders('usage')}
              inputTokens={meterInput}
              outputTokens={meterOutput}
              contextWindow={contextWindow}
              textareaRef={inputRef}
              references={designReferences}
              onRemoveReference={(referenceId) => {
                if (sessionId) {
                  onDesignReferencesChange(sessionId, designReferences.filter((item) => item.id !== referenceId));
                }
              }}
            />
          </div>
          )}
        </div>
      </div>

      {dragActive && current && <DropOverlay title="拖放文件到此处" description="松开鼠标即可加入待发送附件" />}
      {lightbox !== null && (
        <ImageLightbox
          images={lightbox.images}
          initialIndex={lightbox.index}
          onClose={() => setLightbox(null)}
        />
      )}

      {panel && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget) {
              setPanel(null);
            }
          }}
        >
          <div
            className={`ma-overlay${panel.kind === 'tier' || panel.kind === 'new-tier' ? ' ma-session__model-dialog' : ''}`}
            role="dialog"
            aria-modal
            aria-label={PANEL_TITLES[panel.kind]}
          >
            <header className="ma-overlay__header">
              <span className="ma-overlay__title-wrap">
                {renderPanelIcon(panel.kind)}
                <h3 className="ma-overlay__title">{PANEL_TITLES[panel.kind]}</h3>
              </span>
              <button
                type="button"
                className="ma-overlay__close"
                aria-label="关闭"
                onClick={() => setPanel(null)}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-overlay__body">
              {(panel.kind === 'tier' || panel.kind === 'new-tier') && (
                <div className="ma-session__model-toolbar">
                  <div className="ma-session__model-filter">
                    <div className="ma-session__model-search">
                      <Search size={14} className="ma-session__model-search-icon" />
                      <input
                        ref={modelSearch}
                        autoFocus
                        aria-label="搜索模型"
                        placeholder="搜索模型名称、ID 或渠道…"
                        value={modelQuery}
                        onChange={(event) => {
                          setModelQuery(event.target.value);
                          setPanel((prev) => (prev ? { ...prev, sel: 0 } : prev));
                        }}
                      />
                      {modelQuery !== '' && (
                        <button
                          type="button"
                          className="ma-session__model-search-clear"
                          aria-label="清空搜索"
                          onClick={() => {
                            setModelQuery('');
                            setPanel((prev) => (prev ? { ...prev, sel: 0 } : prev));
                          }}
                        >
                          <X size={12} />
                        </button>
                      )}
                    </div>
                    <div className="ma-session__reasoning-group" role="radiogroup" aria-label="推理强度">
                      <span className="ma-session__reasoning-label">推理强度 <InfoTip text="选模型时应用所选推理强度。" /></span>
                      <div className="ma-session__reasoning-seg">
                        {(['low', 'medium', 'high', 'max'] as const).map((value) => (
                          <button
                            key={value}
                            type="button"
                            role="radio"
                            aria-checked={reasoning === value}
                            className={`ma-session__reasoning-btn${reasoning === value ? ' is-active' : ''}`}
                            onClick={() => setReasoning(value)}
                          >
                            {{ low: '低', medium: '中', high: '高', max: '最高' }[value]}
                          </button>
                        ))}
                      </div>
                    </div>
                  </div>
                  {modelFilterTabs.length > 1 && (
                    <div className="ma-session__model-tabs" role="tablist" aria-label="渠道分组">
                      <button
                        type="button"
                        role="tab"
                        aria-selected={modelGroupFilter === 'all'}
                        className={`ma-session__model-tab${modelGroupFilter === 'all' ? ' is-active' : ''}`}
                        onClick={() => {
                          setModelGroupFilter('all');
                          setPanel((prev) => (prev ? { ...prev, sel: 0 } : prev));
                        }}
                      >
                        <span>全部</span>
                        <span className="ma-session__model-tab-count">{modelChoices.length}</span>
                      </button>
                      {modelFilterTabs.map((tab) => (
                        <button
                          key={tab.key}
                          type="button"
                          role="tab"
                          aria-selected={modelGroupFilter === tab.key}
                          className={`ma-session__model-tab${modelGroupFilter === tab.key ? ' is-active' : ''}`}
                          onClick={() => {
                            setModelGroupFilter(tab.key);
                            setPanel((prev) => (prev ? { ...prev, sel: 0 } : prev));
                          }}
                        >
                          <span>{tab.label}</span>
                          <span className="ma-session__model-tab-count">{tab.count}</span>
                        </button>
                      ))}
                    </div>
                  )}
                </div>
              )}
              <div
                ref={modelList}
                className={`ma-overlay__list${panel.kind === 'tier' || panel.kind === 'new-tier' ? ' ma-session__model-list' : ''}`}
                role="listbox"
                aria-label={PANEL_TITLES[panel.kind]}
              >
                {panelRows.length === 0 ? (
                  <div className="ma-overlay__empty">未找到匹配的模型</div>
                ) : panel.kind === 'tier' || panel.kind === 'new-tier' ? (
                  groupedModelRows.map((group) => (
                    <section key={group.groupKey} className="ma-session__model-group" aria-label={group.groupLabel}>
                      <header className="ma-session__model-group-head">
                        <span className="ma-session__model-group-icon" aria-hidden="true">
                          {group.groupKind === 'aggregate' ? (
                            <Layers size={12} />
                          ) : group.groupKind === 'official' ? (
                            <Globe size={12} />
                          ) : (
                            <Cpu size={12} />
                          )}
                        </span>
                        <span className="ma-session__model-group-title">{group.groupLabel}</span>
                        <span className="ma-session__model-group-count">{group.rows.length}</span>
                      </header>
                      <div className="ma-session__model-group-items">
                        {group.rows.map((item) => {
                          const selected = item.idx === panel.sel;
                          return (
                            <button
                              key={item.key}
                              type="button"
                              role="option"
                              aria-selected={selected}
                              className={[
                                'ma-session__model-item',
                                selected ? 'is-selected' : '',
                                item.active ? 'is-current' : '',
                              ]
                                .filter(Boolean)
                                .join(' ')}
                              onMouseMove={() =>
                                setPanel((prev) => (prev && prev.sel !== item.idx ? { ...prev, sel: item.idx } : prev))
                              }
                              onClick={() => confirmPanel(item.idx)}
                            >
                              <div className="ma-session__model-item-main">
                                <span className="ma-session__model-item-name">{item.title}</span>
                                {item.isFree && <span className="ma-session__model-badge ma-session__model-badge--free">免费</span>}
                                {item.active && (
                                  <span className="ma-session__model-badge ma-session__model-badge--current">
                                    <Check size={11} />
                                    <span>当前</span>
                                  </span>
                                )}
                              </div>
                              {item.subtitle && (
                                <span className="ma-session__model-item-id" title={item.subtitle}>
                                  {item.subtitle}
                                </span>
                              )}
                            </button>
                          );
                        })}
                      </div>
                    </section>
                  ))
                ) : (
                  panelRows.map((row, idx) => (
                    <ListRow
                      key={row.key}
                      index={String(idx + 1)}
                      name={row.label}
                      selected={idx === panel.sel}
                      onClick={() => confirmPanel(idx)}
                    />
                  ))
                )}
              </div>
            </div>
            <footer className="ma-overlay__hint">
              <span className="ma-overlay__hint-item">
                <Keycap>↑↓</Keycap> 选择
              </span>
              <span className="ma-overlay__hint-item">
                单击或 <Keycap>Enter</Keycap> 确认
              </span>
              <span className="ma-overlay__hint-item">
                <Keycap>Esc</Keycap> {panel.kind === 'new-tier' ? '返回上一步' : '取消'}
              </span>
            </footer>
          </div>
        </div>
      )}
    </div>
  );
}
