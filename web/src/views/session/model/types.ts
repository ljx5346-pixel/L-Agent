import type {
  ApprovalRequest,
  QuestionRequest,
  SessionLastRoute,
  SessionLogEvent,
  TodoItem,
} from '../../../api/types';

/** 会话附件在前端投影中的统一形状，来源只有 message.user 事件负载。 */
export interface SessionAttachment {
  id: string;
  name: string;
  mediaType: string;
  size: number;
  isImage: boolean;
  /** 附件相对会话目录的落盘路径，仅用于排查与定位，不参与渲染。 */
  relPath: string;
}

/** 一次模型请求或一轮对话累计的 Token 用量。 */
export interface TokenUsage {
  inputTokens: number;
  outputTokens: number;
  cacheReadTokens: number;
  cacheWriteTokens: number;
}

/** 工具调用的展示分类，决定过程组里该步骤的图标与摘要写法。 */
export type ToolKind =
  | 'shell'
  | 'read'
  | 'edit'
  | 'write'
  | 'search'
  | 'todo'
  | 'read-image'
  | 'ask'
  | 'generic';

const TOOL_KIND_BY_NAME: ReadonlyMap<string, ToolKind> = new Map<string, ToolKind>([
  ['shell', 'shell'],
  ['bash', 'shell'],
  ['pwsh', 'shell'],
  ['powershell', 'shell'],
  ['cmd', 'shell'],
  ['exec', 'shell'],
  ['read', 'read'],
  ['read_file', 'read'],
  ['view', 'read'],
  ['edit', 'edit'],
  ['apply_patch', 'edit'],
  ['patch', 'edit'],
  ['str_replace', 'edit'],
  ['write', 'write'],
  ['write_file', 'write'],
  ['create_file', 'write'],
  ['glob', 'search'],
  ['grep', 'search'],
  ['search', 'search'],
  ['ls', 'search'],
  ['list', 'search'],
  ['todo', 'todo'],
  ['todo_write', 'todo'],
  ['read_image', 'read-image'],
  ['view_image', 'read-image'],
  ['ask_user', 'ask'],
  ['ask', 'ask'],
]);

/**
 * 把工具名归类为展示类别。
 * MCP 工具名形如 `<server>__<tool>`，取最后一段再匹配，未知工具一律归为 generic。
 */
export function classifyTool(name: string): ToolKind {
  const normalized = name.trim().toLowerCase().replace(/-/g, '_');
  if (normalized === '') {
    return 'generic';
  }
  const segments = normalized.split('__');
  const base = segments[segments.length - 1] ?? normalized;
  return TOOL_KIND_BY_NAME.get(base) ?? 'generic';
}

/** 一次工具调用的完整投影；入参与结果分字段保存，回填结果时绝不覆盖入参。 */
export interface ToolCallStep {
  type: 'tool';
  id: number;
  /** 模型侧工具调用 ID，tool.result 按它精确回填。 */
  toolCallId: string;
  approvalLabel?: string;
  toolName: string;
  kind: ToolKind;
  /** 调用入参原始字符串。 */
  argsRaw: string;
  /** argsRaw 的安全 JSON 解析结果，解析失败或入参为空时为 null。 */
  parsedArgs: unknown;
  /** 工具输出结果，tool.result 到达前为空串。 */
  resultContent: string;
  isError: boolean;
  /** 超长输出落盘后的文件路径，为空串表示未落盘。 */
  spilledPath: string;
  status: 'running' | 'done' | 'failed';
  startedAt: number;
  /** 结果到达时间；仍在运行时为 0。 */
  endedAt: number;
  durationMs: number;
  seq: number;
}

/** 一段模型推理的投影。 */
export interface ReasoningStep {
  type: 'reasoning';
  id: number;
  text: string;
  /** 由 session.stream 增量拼出、尚未被 message.assistant 取代。 */
  live: boolean;
  startedAt: number;
  durationMs: number;
  seq: number;
}

/** 过程组里的单个步骤。 */
export type ProcessStep = ReasoningStep | ToolCallStep;

/** 按相邻推理与工具调用聚合出的过程组。 */
export interface ProcessGroup {
  id: number;
  steps: ProcessStep[];
  /** 组内最早开始到最晚结束的墙钟跨度；组内无时间戳时为 0。 */
  totalDurationMs: number;
  toolCount: number;
  failedCount: number;
  /** 组内仍有运行中的工具调用或未落定的流式推理。 */
  running: boolean;
  /** 可直接展示的一行摘要，形如「1.5s · shell×2 · 失败 1」。 */
  summary: string;
}

export type NoteTone = 'dim' | 'warn' | 'error';

export interface UserChatItem {
  id: number;
  type: 'user';
  text: string;
  attachments: SessionAttachment[];
  seq: number;
  ts: number;
}

export interface ProcessChatItem {
  id: number;
  type: 'process';
  group: ProcessGroup;
  seq: number;
  ts: number;
}

export interface AssistantChatItem {
  id: number;
  type: 'assistant';
  text: string;
  /** 本次回复实际命中的渠道路由，事件未携带时为 null。 */
  route: SessionLastRoute | null;
  /** 本次请求的 Token 用量，事件未携带时为 null。 */
  usage: TokenUsage | null;
  /** 由 session.stream 增量拼出、尚未被 message.assistant 取代。 */
  live: boolean;
  seq: number;
  ts: number;
}

export interface NoteChatItem {
  id: number;
  type: 'note';
  text: string;
  tone: NoteTone;
  seq: number;
  ts: number;
}

export type ChatItem = UserChatItem | ProcessChatItem | AssistantChatItem | NoteChatItem;

/** 可分叉的事件序号及其列表标签。 */
export interface FlowForkPoint {
  seq: number;
  label: string;
}

/** 对话流的完整前端状态。 */
export interface ChatFlowState {
  items: ChatItem[];
  forkPoints: FlowForkPoint[];
  /** 尚待用户裁决的审批请求。 */
  approvals: ApprovalRequest[];
  /** 尚待用户回答的提问。 */
  questions: QuestionRequest[];
  /** todo.updated 维护的当前待办清单快照。 */
  todos: TodoItem[];
  /** turn.start 与 turn.end 维护的轮次进行中标记。 */
  turnActive: boolean;
  /** 最近一步事件时间戳，用于推导下一步耗时。 */
  lastStepTs: number;
  totalUsage: TokenUsage;
  nextId: number;
}

/** 轨迹视图里单步记录的类别。 */
export type TrajectoryCellKind =
  | 'user'
  | 'reasoning'
  | 'tool'
  | 'assistant'
  | 'note'
  | 'compaction'
  | 'approval';

/** 轨迹视图里的一步记录。 */
export interface TrajectoryCell {
  /** 1 起始的稳定序号，筛选后保持不变。 */
  index: number;
  seq: number;
  ts: number;
  /** 本步自身耗时；仍在运行或无法推导时为 0。 */
  durationMs: number;
  /** 本步耗时占整条轨迹墙钟跨度的比例，总跨度为 0 时为 0。 */
  timelineRatio: number;
  kind: TrajectoryCellKind;
  title: string;
  summary: string;
  status: 'running' | 'done' | 'failed';
  toolName: string;
  /** 调用入参原始字符串；回填结果时绝不覆盖。 */
  argsRaw: string;
  resultContent: string;
  text: string;
  attachments: SessionAttachment[];
  usage: TokenUsage | null;
  rawEvent: SessionLogEvent;
}

/** 按单次 message.assistant 请求聚合的一组记录。 */
export interface TrajectoryRequestGroup {
  /** 第几次模型请求，从 1 开始。 */
  requestIndex: number;
  seq: number;
  ts: number;
  durationMs: number;
  usage: TokenUsage;
  cells: TrajectoryCell[];
}

/** 按 turn.start 与 message.user 划分的一轮对话。 */
export interface TrajectoryTurn {
  /** 第几轮，从 1 开始。 */
  turnIndex: number;
  startedAt: number;
  endedAt: number;
  durationMs: number;
  stepCount: number;
  usage: TokenUsage;
  errorCount: number;
  cells: TrajectoryCell[];
  requests: TrajectoryRequestGroup[];
}

/** 轨迹视图的完整投影模型。 */
export interface TrajectoryModel {
  cells: TrajectoryCell[];
  turns: TrajectoryTurn[];
  requests: TrajectoryRequestGroup[];
  startedAt: number;
  endedAt: number;
  /** 整条轨迹的墙钟跨度，作为时间线占比的分母。 */
  totalDurationMs: number;
  totalUsage: TokenUsage;
  errorCount: number;
}
