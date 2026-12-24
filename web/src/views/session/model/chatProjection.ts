import {
  APPROVAL_ALWAYS,
  APPROVAL_DENY,
  SESSION_STREAM_REASONING,
  SESSION_STREAM_RESET,
  type SessionLastRoute,
  type SessionLogEvent,
  type SessionStreamKind,
  type TodoItem,
} from '../../../api/types';
import {
  asRecord,
  parseSessionEventAttachments,
  readArray,
  readBoolean,
  readNumber,
  readString,
} from '../../../api/parse';
import {
  classifyTool,
  type ChatFlowState,
  type ChatItem,
  type FlowForkPoint,
  type NoteTone,
  type ProcessGroup,
  type ProcessStep,
  type ReasoningStep,
  type SessionAttachment,
  type TokenUsage,
  type ToolCallStep,
} from './types';

/** 摘要与列表标签统一截断到一行，避免多行内容撑开列表行高。 */
export function oneLine(text: string, max: number): string {
  const flat = text.replace(/\r/g, ' ').replace(/\n/g, ' ').trim();
  return flat.length > max ? `${flat.slice(0, max)}…` : flat;
}

/** 耗时标签：不足 1 秒按毫秒取整，1 秒起保留一位小数。 */
export function formatDurationLabel(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '';
  }
  return ms >= 1000 ? `${(ms / 1000).toFixed(1)}s` : `${Math.max(1, Math.round(ms))}ms`;
}

export function emptyUsage(): TokenUsage {
  return { inputTokens: 0, outputTokens: 0, cacheReadTokens: 0, cacheWriteTokens: 0 };
}

export function addUsage(left: TokenUsage, right: TokenUsage): TokenUsage {
  return {
    inputTokens: left.inputTokens + right.inputTokens,
    outputTokens: left.outputTokens + right.outputTokens,
    cacheReadTokens: left.cacheReadTokens + right.cacheReadTokens,
    cacheWriteTokens: left.cacheWriteTokens + right.cacheWriteTokens,
  };
}

/** 事件负载里的用量键名是蛇形，RPC 结果里是驼峰，两种写法都要能读。 */
export function readUsage(value: unknown): TokenUsage {
  const rec = asRecord(value);
  return {
    inputTokens: readNumber(rec?.input_tokens) ?? readNumber(rec?.inputTokens) ?? 0,
    outputTokens: readNumber(rec?.output_tokens) ?? readNumber(rec?.outputTokens) ?? 0,
    cacheReadTokens: readNumber(rec?.cache_read_tokens) ?? readNumber(rec?.cacheReadTokens) ?? 0,
    cacheWriteTokens: readNumber(rec?.cache_write_tokens) ?? readNumber(rec?.cacheWriteTokens) ?? 0,
  };
}

/** message.user 事件里的附件记录转成前端统一形状。 */
export function toSessionAttachments(value: unknown): SessionAttachment[] {
  return parseSessionEventAttachments(value).map((attachment) => ({
    id: attachment.id,
    name: attachment.name,
    mediaType: attachment.media_type,
    size: attachment.size,
    isImage: attachment.is_image,
    relPath: attachment.rel_path,
  }));
}

/**
 * 读取本次回复命中的路由；事件由不同生产者写入，键名可能是蛇形也可能是驼峰。
 */
function readRoute(data: Record<string, unknown> | null): SessionLastRoute | null {
  const rec = asRecord(data?.last_route) ?? asRecord(data?.lastRoute) ?? asRecord(data?.route);
  if (!rec) {
    return null;
  }
  return {
    source: readString(rec.source) ?? '',
    displayName: readString(rec.displayName) ?? readString(rec.display_name) ?? '',
    model: readString(rec.model) ?? '',
    provider: readString(rec.provider) ?? '',
    providerName: readString(rec.providerName) ?? readString(rec.provider_name) ?? '',
    accountId: readString(rec.accountId) ?? readString(rec.account_id) ?? '',
    accountName: readString(rec.accountName) ?? readString(rec.account_name) ?? '',
  };
}

/** 入参解析失败不视为错误：模型给出的工具入参允许不是合法 JSON。 */
function parseArgs(raw: string): unknown {
  if (raw.trim() === '') {
    return null;
  }
  try {
    return JSON.parse(raw) as unknown;
  } catch {
    return null;
  }
}

export function createEmptyFlowState(): ChatFlowState {
  return {
    items: [],
    forkPoints: [],
    approvals: [],
    questions: [],
    todos: [],
    turnActive: false,
    lastStepTs: 0,
    totalUsage: emptyUsage(),
    nextId: 1,
  };
}

/** 组内最早开始到最晚结束的墙钟跨度；工具并发执行时不会把各自耗时重复累加。 */
function groupSpanMs(steps: readonly ProcessStep[]): number {
  const starts: number[] = [];
  const ends: number[] = [];
  for (const step of steps) {
    if (step.startedAt > 0) {
      starts.push(step.startedAt);
    }
    if (step.type === 'tool') {
      if (step.endedAt > 0) {
        ends.push(step.endedAt);
      }
    } else {
      ends.push(step.startedAt + step.durationMs);
    }
  }
  if (starts.length === 0) {
    return 0;
  }
  const minStart = Math.min(...starts);
  const maxEnd = ends.length > 0 ? Math.max(...ends) : minStart;
  return Math.max(0, maxEnd - minStart);
}

function summarizeGroup(steps: readonly ProcessStep[], totalDurationMs: number, failedCount: number): string {
  const parts: string[] = [];
  const duration = formatDurationLabel(totalDurationMs);
  if (duration !== '') {
    parts.push(duration);
  }
  const histogram = new Map<string, number>();
  for (const step of steps) {
    if (step.type === 'tool') {
      histogram.set(step.toolName, (histogram.get(step.toolName) ?? 0) + 1);
    }
  }
  for (const [name, count] of histogram) {
    parts.push(count > 1 ? `${name}×${count}` : name);
  }
  if (failedCount > 0) {
    parts.push(`失败 ${failedCount}`);
  }
  return parts.join(' · ');
}

/** 步骤增删改后重算过程组的聚合计数与摘要。 */
export function refreshGroup(group: ProcessGroup): ProcessGroup {
  let toolCount = 0;
  let failedCount = 0;
  let running = false;
  for (const step of group.steps) {
    if (step.type === 'tool') {
      toolCount += 1;
      if (step.status === 'failed') {
        failedCount += 1;
      }
      if (step.status === 'running') {
        running = true;
      }
    } else if (step.live) {
      running = true;
    }
  }
  const totalDurationMs = groupSpanMs(group.steps);
  return {
    ...group,
    totalDurationMs,
    toolCount,
    failedCount,
    running,
    summary: summarizeGroup(group.steps, totalDurationMs, failedCount),
  };
}

/** 把步骤并入相邻的过程组；上一项不是过程组时另起一组。 */
function appendSteps(
  items: readonly ChatItem[],
  steps: readonly ProcessStep[],
  seq: number,
  ts: number,
  takeId: () => number,
): ChatItem[] {
  if (steps.length === 0) {
    return [...items];
  }
  const last = items[items.length - 1];
  if (last && last.type === 'process') {
    const merged = refreshGroup({ ...last.group, steps: [...last.group.steps, ...steps] });
    return [...items.slice(0, -1), { ...last, group: merged }];
  }
  const group = refreshGroup({
    id: takeId(),
    steps: [...steps],
    totalDurationMs: 0,
    toolCount: 0,
    failedCount: 0,
    running: false,
    summary: '',
  });
  return [...items, { id: takeId(), type: 'process', group, seq, ts }];
}

function pushNote(
  items: readonly ChatItem[],
  text: string,
  tone: NoteTone,
  seq: number,
  ts: number,
  takeId: () => number,
): ChatItem[] {
  return [...items, { id: takeId(), type: 'note', text, tone, seq, ts }];
}

/**
 * 丢弃尚未被 message.assistant 取代的流式内容，
 * 并取回流式推理已采样的耗时，供落定后的推理步骤沿用。
 */
function dropLive(state: ChatFlowState): { next: ChatFlowState; liveReasoningMs: number } {
  let items = state.items;
  const lastItem = items[items.length - 1];
  if (lastItem && lastItem.type === 'assistant' && lastItem.live) {
    items = items.slice(0, -1);
  }
  let liveReasoningMs = 0;
  const tail = items[items.length - 1];
  if (tail && tail.type === 'process') {
    const steps = tail.group.steps;
    let end = steps.length;
    while (end > 0) {
      const step = steps[end - 1];
      if (!step || step.type !== 'reasoning' || !step.live) {
        break;
      }
      liveReasoningMs = Math.max(liveReasoningMs, step.durationMs);
      end -= 1;
    }
    if (end < steps.length) {
      const kept = steps.slice(0, end);
      items =
        kept.length === 0
          ? items.slice(0, -1)
          : [...items.slice(0, -1), { ...tail, group: refreshGroup({ ...tail.group, steps: kept }) }];
    }
  }
  return { next: items === state.items ? state : { ...state, items }, liveReasoningMs };
}

function applyUserMessage(
  state: ChatFlowState,
  ev: SessionLogEvent,
  data: Record<string, unknown> | null,
  ts: number,
): ChatFlowState {
  const content = readString(data?.content) ?? '';
  const attachments = toSessionAttachments(data?.attachments);
  let nextId = state.nextId;
  const takeId = (): number => {
    const id = nextId;
    nextId += 1;
    return id;
  };
  const items: ChatItem[] = [
    ...state.items,
    { id: takeId(), type: 'user', text: content, attachments, seq: ev.seq, ts },
  ];
  const forkPoints: FlowForkPoint[] = [
    ...state.forkPoints,
    { seq: ev.seq, label: `用户：${oneLine(content, 36)}` },
  ];
  return {
    ...state,
    items,
    forkPoints,
    nextId,
    lastStepTs: ts > 0 ? ts : state.lastStepTs,
  };
}

function applyAssistantMessage(
  state: ChatFlowState,
  ev: SessionLogEvent,
  data: Record<string, unknown> | null,
  ts: number,
): ChatFlowState {
  const { next, liveReasoningMs } = dropLive(state);
  let nextId = next.nextId;
  const takeId = (): number => {
    const id = nextId;
    nextId += 1;
    return id;
  };

  const stepDeltaMs =
    ts > 0 && next.lastStepTs > 0 && ts >= next.lastStepTs ? ts - next.lastStepTs : 0;
  const steps: ProcessStep[] = [];
  const reasoning = readString(data?.reasoning) ?? '';
  if (reasoning !== '') {
    const step: ReasoningStep = {
      type: 'reasoning',
      id: takeId(),
      text: reasoning,
      live: false,
      startedAt: next.lastStepTs,
      durationMs: liveReasoningMs > 0 ? liveReasoningMs : stepDeltaMs,
      seq: ev.seq,
    };
    steps.push(step);
  }

  for (const raw of readArray(data?.tool_calls) ?? readArray(data?.toolCalls) ?? []) {
    const call = asRecord(raw);
    const argsRaw = readString(call?.arguments) ?? '';
    const toolName = readString(call?.name) ?? 'tool';
    const step: ToolCallStep = {
      type: 'tool',
      id: takeId(),
      toolCallId: readString(call?.id) ?? '',
      toolName,
      kind: classifyTool(toolName),
      argsRaw,
      parsedArgs: parseArgs(argsRaw),
      resultContent: '',
      isError: false,
      spilledPath: '',
      status: 'running',
      startedAt: ts,
      endedAt: 0,
      durationMs: 0,
      seq: ev.seq,
    };
    steps.push(step);
  }

  let items = appendSteps(next.items, steps, ev.seq, ts, takeId);

  const content = readString(data?.content) ?? '';
  const rawUsage = data?.usage;
  const usage = asRecord(rawUsage) ? readUsage(rawUsage) : null;
  if (content !== '') {
    items = [
      ...items,
      {
        id: takeId(),
        type: 'assistant',
        text: content,
        route: readRoute(data),
        usage,
        live: false,
        seq: ev.seq,
        ts,
      },
    ];
  }

  const forkPoints: FlowForkPoint[] =
    content === ''
      ? next.forkPoints
      : [...next.forkPoints, { seq: ev.seq, label: `模型：${oneLine(content, 36)}` }];

  return {
    ...next,
    items,
    forkPoints,
    nextId,
    totalUsage: usage ? addUsage(next.totalUsage, usage) : next.totalUsage,
    lastStepTs: ts > 0 ? ts : next.lastStepTs,
  };
}

/** 按 tool_call_id 精确回填结果；入参与解析结果保持调用时的原值。 */
function applyToolResult(
  state: ChatFlowState,
  ev: SessionLogEvent,
  data: Record<string, unknown> | null,
  ts: number,
): ChatFlowState {
  const toolCallId = readString(data?.tool_call_id) ?? readString(data?.toolCallId) ?? '';
  const name = readString(data?.name) ?? 'tool';
  const content = readString(data?.content) ?? '';
  const isError = readBoolean(data?.is_error) ?? readBoolean(data?.isError) ?? false;
  const spilledPath = readString(data?.spilled_path) ?? readString(data?.spilledPath) ?? '';
  const status: ToolCallStep['status'] = isError ? 'failed' : 'done';
  const endedAt = ts > 0 ? ts : 0;

  if (toolCallId !== '') {
    for (let index = 0; index < state.items.length; index += 1) {
      const item = state.items[index];
      if (!item || item.type !== 'process') {
        continue;
      }
      const stepIndex = item.group.steps.findIndex(
        (step) => step.type === 'tool' && step.toolCallId === toolCallId,
      );
      const target = stepIndex >= 0 ? item.group.steps[stepIndex] : undefined;
      if (!target || target.type !== 'tool') {
        continue;
      }
      const updated: ToolCallStep = {
        ...target,
        resultContent: content,
        isError,
        spilledPath,
        status,
        endedAt,
        durationMs:
          endedAt > 0 && target.startedAt > 0 ? Math.max(0, endedAt - target.startedAt) : target.durationMs,
      };
      const steps = [
        ...item.group.steps.slice(0, stepIndex),
        updated,
        ...item.group.steps.slice(stepIndex + 1),
      ];
      const items = [
        ...state.items.slice(0, index),
        { ...item, group: refreshGroup({ ...item.group, steps }) },
        ...state.items.slice(index + 1),
      ];
      return { ...state, items, lastStepTs: endedAt > 0 ? endedAt : state.lastStepTs };
    }
  }

  let nextId = state.nextId;
  const takeId = (): number => {
    const id = nextId;
    nextId += 1;
    return id;
  };
  // 调用事件缺失时只能补一条只有结果的孤儿步骤，入参无从还原故为空串。
  const orphan: ToolCallStep = {
    type: 'tool',
    id: takeId(),
    toolCallId,
    toolName: name,
    kind: classifyTool(name),
    argsRaw: '',
    parsedArgs: null,
    resultContent: content,
    isError,
    spilledPath,
    status,
    startedAt: endedAt,
    endedAt,
    durationMs: 0,
    seq: ev.seq,
  };
  const items = appendSteps(state.items, [orphan], ev.seq, ts, takeId);
  return { ...state, items, nextId, lastStepTs: endedAt > 0 ? endedAt : state.lastStepTs };
}

function applyTurnEnd(
  state: ChatFlowState,
  ev: SessionLogEvent,
  data: Record<string, unknown> | null,
  ts: number,
): ChatFlowState {
  const error = readString(data?.error) ?? '';
  const reason = readString(data?.reason) ?? '';
  let nextId = state.nextId;
  const takeId = (): number => {
    const id = nextId;
    nextId += 1;
    return id;
  };
  let items = state.items;
  if (error !== '') {
    items = pushNote(items, `本轮失败：${error}`, 'error', ev.seq, ts, takeId);
  } else if (reason === 'cancelled') {
    items = pushNote(items, '本轮已取消', 'warn', ev.seq, ts, takeId);
  }
  return {
    ...state,
    items,
    nextId,
    turnActive: false,
    lastStepTs: ts > 0 ? ts : state.lastStepTs,
  };
}

function readTodos(value: unknown): TodoItem[] {
  const out: TodoItem[] = [];
  for (const raw of readArray(value) ?? []) {
    const rec = asRecord(raw);
    const content = readString(rec?.content);
    if (content === undefined) {
      continue;
    }
    out.push({ id: readString(rec?.id), content, status: readString(rec?.status) ?? '' });
  }
  return out;
}

/** 把一条会话日志事件投影进对话流状态；未识别的事件类型原样返回。 */
export function applyLogEventToFlow(state: ChatFlowState, ev: SessionLogEvent): ChatFlowState {
  const data = asRecord(ev.data);
  const ts = ev.ts > 0 ? ev.ts : 0;

  switch (ev.type) {
    case 'message.user':
      return applyUserMessage(state, ev, data, ts);
    case 'message.assistant':
      return applyAssistantMessage(state, ev, data, ts);
    case 'tool.result':
      return applyToolResult(state, ev, data, ts);
    case 'turn.start':
      return { ...state, turnActive: true, lastStepTs: ts > 0 ? ts : Date.now() };
    case 'turn.end':
      return applyTurnEnd(state, ev, data, ts);
    case 'context.summary': {
      const summary = readString(data?.summary) ?? '';
      let nextId = state.nextId;
      const takeId = (): number => {
        const id = nextId;
        nextId += 1;
        return id;
      };
      const items = pushNote(
        state.items,
        `上下文已压缩：${oneLine(summary, 52)}`,
        'dim',
        ev.seq,
        ts,
        takeId,
      );
      return { ...state, items, nextId };
    }
    case 'approval.decision': {
      const tool = readString(data?.tool) ?? '';
      const decision = readString(data?.decision) ?? '';
      const requestId = readString(data?.request_id) ?? readString(data?.requestId) ?? '';
      const label =
        decision === APPROVAL_ALWAYS ? '总是允许' : decision === APPROVAL_DENY ? '拒绝' : '允许';
      let nextId = state.nextId;
      const takeId = (): number => {
        const id = nextId;
        nextId += 1;
        return id;
      };
      // 审批日志只记录工具名，按本轮尚未裁决的同名调用顺序关联。无法匹配时保留独立记录。
      let items = state.items;
      for (let index = items.length - 1; index >= 0; index--) {
        const item = items[index];
        if (item?.type === 'user') break;
        if (item?.type !== 'process') continue;
        const steps = item.group.steps.slice();
        const pos = steps.findIndex(step => step.type === 'tool' && step.toolName === tool &&
          step.status === 'running' && !step.approvalLabel);
        const step = steps[pos];
        if (step?.type !== 'tool') continue;
        steps[pos] = { ...step, approvalLabel: label };
        items = items.map(entry => entry === item ? { ...item, group: { ...item.group, steps } } : entry);
        break;
      }
      if (items === state.items) {
        items = pushNote(items, '审批 ' + tool + '：' + label,
          decision === APPROVAL_DENY ? 'error' : 'dim', ev.seq, ts, takeId);
      }
      // 已裁决的请求不再属于待处理列表，界面据此收起审批卡片。
      const approvals =
        requestId === ''
          ? state.approvals
          : state.approvals.filter((approval) => approval.requestId !== requestId);
      return { ...state, items, approvals, nextId };
    }
    case 'todo.updated':
      return { ...state, todos: readTodos(data?.items) };
    default:
      return state;
  }
}

/** 把 session.stream 的增量拼进对话流；换源时撤回当前步骤的临时内容。 */
export function appendStreamDeltaToFlow(
  state: ChatFlowState,
  kind: SessionStreamKind,
  delta: string,
): ChatFlowState {
  if (kind === SESSION_STREAM_RESET) {
    return dropLive(state).next;
  }
  if (delta === '') {
    return state;
  }
  const now = Date.now();
  let nextId = state.nextId;
  const takeId = (): number => {
    const id = nextId;
    nextId += 1;
    return id;
  };

  if (kind === SESSION_STREAM_REASONING) {
    const last = state.items[state.items.length - 1];
    if (last && last.type === 'process') {
      const steps = last.group.steps;
      const tail = steps[steps.length - 1];
      if (tail && tail.type === 'reasoning' && tail.live) {
        const updated: ReasoningStep = {
          ...tail,
          text: tail.text + delta,
          durationMs: tail.startedAt > 0 ? Math.max(0, now - tail.startedAt) : tail.durationMs,
        };
        const nextSteps = [...steps.slice(0, -1), updated];
        const items = [
          ...state.items.slice(0, -1),
          { ...last, group: refreshGroup({ ...last.group, steps: nextSteps }) },
        ];
        return { ...state, items };
      }
    }
    const step: ReasoningStep = {
      type: 'reasoning',
      id: takeId(),
      text: delta,
      live: true,
      startedAt: now,
      durationMs: 0,
      seq: 0,
    };
    const items = appendSteps(state.items, [step], 0, now, takeId);
    return { ...state, items, nextId };
  }

  const last = state.items[state.items.length - 1];
  if (last && last.type === 'assistant' && last.live) {
    const items = [...state.items.slice(0, -1), { ...last, text: last.text + delta }];
    return { ...state, items };
  }
  const items: ChatItem[] = [
    ...state.items,
    { id: takeId(), type: 'assistant', text: delta, route: null, usage: null, live: true, seq: 0, ts: now },
  ];
  return { ...state, items, nextId };
}

/** 用全量日志事件重建对话流状态。 */
export function rebuildFlowFromEvents(events: readonly SessionLogEvent[]): ChatFlowState {
  let state = createEmptyFlowState();
  for (const ev of events) {
    state = applyLogEventToFlow(state, ev);
  }
  return state;
}
