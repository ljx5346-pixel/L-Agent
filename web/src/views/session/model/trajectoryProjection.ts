import type { SessionLogEvent } from '../../../api/types';
import { asRecord, readArray, readBoolean, readString } from '../../../api/parse';
import { addUsage, emptyUsage, oneLine, readUsage, toSessionAttachments } from './chatProjection';
import {
  type SessionAttachment,
  type TokenUsage,
  type TrajectoryCell,
  type TrajectoryCellKind,
  type TrajectoryModel,
  type TrajectoryRequestGroup,
  type TrajectoryTurn,
} from './types';

/** 摘要统一截断长度，轨迹表格按单行渲染。 */
const SUMMARY_MAX = 80;

interface CellInit {
  seq: number;
  ts: number;
  durationMs: number;
  kind: TrajectoryCellKind;
  title: string;
  summary: string;
  status: TrajectoryCell['status'];
  toolName: string;
  argsRaw: string;
  resultContent: string;
  text: string;
  attachments: SessionAttachment[];
  usage: TokenUsage | null;
  rawEvent: SessionLogEvent;
}

function makeTurn(turnIndex: number): TrajectoryTurn {
  return {
    turnIndex,
    startedAt: 0,
    endedAt: 0,
    durationMs: 0,
    stepCount: 0,
    usage: emptyUsage(),
    errorCount: 0,
    cells: [],
    requests: [],
  };
}

function makeRequestGroup(requestIndex: number, ev: SessionLogEvent): TrajectoryRequestGroup {
  return {
    requestIndex,
    seq: ev.seq,
    ts: ev.ts,
    durationMs: 0,
    usage: emptyUsage(),
    cells: [],
  };
}

function isZeroUsage(usage: TokenUsage): boolean {
  return (
    usage.inputTokens === 0 &&
    usage.outputTokens === 0 &&
    usage.cacheReadTokens === 0 &&
    usage.cacheWriteTokens === 0
  );
}

function sumCellUsage(cells: readonly TrajectoryCell[]): TokenUsage {
  let total = emptyUsage();
  for (const cell of cells) {
    if (cell.usage) {
      total = addUsage(total, cell.usage);
    }
  }
  return total;
}

function spanOf(cells: readonly TrajectoryCell[]): { startedAt: number; endedAt: number; durationMs: number } {
  const stamps: number[] = [];
  for (const cell of cells) {
    if (cell.ts > 0) {
      stamps.push(cell.ts);
    }
  }
  if (stamps.length === 0) {
    return { startedAt: 0, endedAt: 0, durationMs: 0 };
  }
  const startedAt = Math.min(...stamps);
  const endedAt = Math.max(...stamps);
  return { startedAt, endedAt, durationMs: Math.max(0, endedAt - startedAt) };
}

/**
 * 把会话日志事件投影成轨迹模型。
 * 轮次按 turn.start 与 message.user 划分，请求组按每次 message.assistant 划分，
 * tool.result 只回填结果字段，入参与调用事件保持原值。
 */
export function buildTrajectoryModel(events: readonly SessionLogEvent[]): TrajectoryModel {
  const cells: TrajectoryCell[] = [];
  const turns: TrajectoryTurn[] = [];
  const requests: TrajectoryRequestGroup[] = [];
  const callRefs = new Map<string, { cell: TrajectoryCell; request: TrajectoryRequestGroup }>();
  const turnEndUsage = new Map<TrajectoryTurn, TokenUsage>();
  let currentTurn: TrajectoryTurn | null = null;
  let currentRequest: TrajectoryRequestGroup | null = null;
  let turnHasUser = false;
  let lastTs = 0;
  let requestCounter = 0;

  const startTurn = (): TrajectoryTurn => {
    const turn = makeTurn(turns.length + 1);
    turns.push(turn);
    currentTurn = turn;
    currentRequest = null;
    turnHasUser = false;
    return turn;
  };

  const ensureTurn = (): TrajectoryTurn => currentTurn ?? startTurn();

  const startRequest = (ev: SessionLogEvent, turn: TrajectoryTurn): TrajectoryRequestGroup => {
    requestCounter += 1;
    const group = makeRequestGroup(requestCounter, ev);
    requests.push(group);
    turn.requests.push(group);
    currentRequest = group;
    return group;
  };

  const pushCell = (
    turn: TrajectoryTurn,
    request: TrajectoryRequestGroup,
    init: CellInit,
  ): TrajectoryCell => {
    const cell: TrajectoryCell = { ...init, index: cells.length + 1, timelineRatio: 0 };
    cells.push(cell);
    turn.cells.push(cell);
    request.cells.push(cell);
    return cell;
  };

  const stepDuration = (ts: number): number =>
    ts > 0 && lastTs > 0 && ts >= lastTs ? ts - lastTs : 0;

  for (const ev of events) {
    const data = asRecord(ev.data);
    const ts = ev.ts > 0 ? ev.ts : 0;

    switch (ev.type) {
      case 'turn.start': {
        startTurn();
        lastTs = ts;
        break;
      }
      case 'message.user': {
        const turn = currentTurn !== null && !turnHasUser ? currentTurn : startTurn();
        turnHasUser = true;
        const request = currentRequest ?? startRequest(ev, turn);
        const text = readString(data?.content) ?? '';
        const attachments = toSessionAttachments(data?.attachments);
        pushCell(turn, request, {
          seq: ev.seq,
          ts,
          durationMs: 0,
          kind: 'user',
          title: '用户',
          summary: oneLine(text, SUMMARY_MAX),
          status: 'done',
          toolName: '',
          argsRaw: '',
          resultContent: '',
          text,
          attachments,
          usage: null,
          rawEvent: ev,
        });
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      case 'message.assistant': {
        const turn = ensureTurn();
        const request = startRequest(ev, turn);
        const reasoning = readString(data?.reasoning) ?? '';
        const content = readString(data?.content) ?? '';
        const rawUsage = data?.usage;
        const usage = asRecord(rawUsage) ? readUsage(rawUsage) : null;

        if (reasoning !== '') {
          pushCell(turn, request, {
            seq: ev.seq,
            ts,
            durationMs: stepDuration(ts),
            kind: 'reasoning',
            title: '推理',
            summary: oneLine(reasoning, SUMMARY_MAX),
            status: 'done',
            toolName: '',
            argsRaw: '',
            resultContent: '',
            text: reasoning,
            attachments: [],
            usage: null,
            rawEvent: ev,
          });
        }

        for (const raw of readArray(data?.tool_calls) ?? readArray(data?.toolCalls) ?? []) {
          const call = asRecord(raw);
          const argsRaw = readString(call?.arguments) ?? '';
          const toolName = readString(call?.name) ?? 'tool';
          const cell = pushCell(turn, request, {
            seq: ev.seq,
            ts,
            durationMs: 0,
            kind: 'tool',
            title: toolName,
            summary: oneLine(argsRaw, SUMMARY_MAX),
            status: 'running',
            toolName,
            argsRaw,
            resultContent: '',
            text: '',
            attachments: [],
            usage: null,
            rawEvent: ev,
          });
          const toolCallId = readString(call?.id) ?? '';
          if (toolCallId !== '') {
            callRefs.set(toolCallId, { cell, request });
          }
        }

        if (content !== '') {
          pushCell(turn, request, {
            seq: ev.seq,
            ts,
            durationMs: stepDuration(ts),
            kind: 'assistant',
            title: '模型',
            summary: oneLine(content, SUMMARY_MAX),
            status: 'done',
            toolName: '',
            argsRaw: '',
            resultContent: '',
            text: content,
            attachments: [],
            usage,
            rawEvent: ev,
          });
        } else if (usage) {
          // 无正文但带用量的请求仍要计入该轮与该请求组的 Token 汇总。
          const lastCell = request.cells[request.cells.length - 1];
          if (lastCell && lastCell.usage === null) {
            lastCell.usage = usage;
          }
        }
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      case 'tool.result': {
        const turn = ensureTurn();
        const request = currentRequest ?? startRequest(ev, turn);
        const toolCallId = readString(data?.tool_call_id) ?? readString(data?.toolCallId) ?? '';
        const name = readString(data?.name) ?? 'tool';
        const content = readString(data?.content) ?? '';
        const isError = readBoolean(data?.is_error) ?? readBoolean(data?.isError) ?? false;
        const ref = toolCallId === '' ? undefined : callRefs.get(toolCallId);

        if (ref) {
          // 只回填结果与耗时；argsRaw 保持调用事件写入的原值。
          ref.cell.resultContent = content;
          ref.cell.status = isError ? 'failed' : 'done';
          ref.cell.durationMs = ts > 0 && ref.cell.ts > 0 ? Math.max(0, ts - ref.cell.ts) : ref.cell.durationMs;
          ref.cell.summary = ref.cell.argsRaw !== '' ? ref.cell.summary : oneLine(content, SUMMARY_MAX);
          ref.cell.rawEvent = ev;
        } else {
          // 调用事件缺失时只能补一条只有结果的记录，入参无从还原故为空串。
          pushCell(turn, request, {
            seq: ev.seq,
            ts,
            durationMs: 0,
            kind: 'tool',
            title: name,
            summary: oneLine(content, SUMMARY_MAX),
            status: isError ? 'failed' : 'done',
            toolName: name,
            argsRaw: '',
            resultContent: content,
            text: '',
            attachments: [],
            usage: null,
            rawEvent: ev,
          });
        }
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      case 'turn.end': {
        const turn = ensureTurn();
        const request = currentRequest ?? startRequest(ev, turn);
        const error = readString(data?.error) ?? '';
        const reason = readString(data?.reason) ?? '';
        const rawUsage = data?.usage;
        if (asRecord(rawUsage)) {
          turnEndUsage.set(turn, readUsage(rawUsage));
        }
        if (error !== '' || reason === 'cancelled') {
          pushCell(turn, request, {
            seq: ev.seq,
            ts,
            durationMs: 0,
            kind: 'note',
            title: error !== '' ? '本轮失败' : '本轮已取消',
            summary: oneLine(error !== '' ? error : reason, SUMMARY_MAX),
            status: error !== '' ? 'failed' : 'done',
            toolName: '',
            argsRaw: '',
            resultContent: '',
            text: error !== '' ? `本轮失败：${error}` : '本轮已取消',
            attachments: [],
            usage: null,
            rawEvent: ev,
          });
        }
        currentTurn = null;
        currentRequest = null;
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      case 'context.summary': {
        const turn = ensureTurn();
        const request = currentRequest ?? startRequest(ev, turn);
        const summary = readString(data?.summary) ?? '';
        pushCell(turn, request, {
          seq: ev.seq,
          ts,
          durationMs: 0,
          kind: 'compaction',
          title: '上下文压缩',
          summary: oneLine(summary, SUMMARY_MAX),
          status: 'done',
          toolName: '',
          argsRaw: '',
          resultContent: '',
          text: summary,
          attachments: [],
          usage: null,
          rawEvent: ev,
        });
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      case 'approval.decision': {
        const turn = ensureTurn();
        const request = currentRequest ?? startRequest(ev, turn);
        const tool = readString(data?.tool) ?? '';
        const decision = readString(data?.decision) ?? '';
        pushCell(turn, request, {
          seq: ev.seq,
          ts,
          durationMs: 0,
          kind: 'approval',
          title: `审批 ${tool}`,
          summary: oneLine(decision, SUMMARY_MAX),
          status: decision === 'deny' ? 'failed' : 'done',
          toolName: tool,
          argsRaw: '',
          resultContent: '',
          text: `审批 ${tool}：${decision}`,
          attachments: [],
          usage: null,
          rawEvent: ev,
        });
        lastTs = ts > 0 ? ts : lastTs;
        break;
      }
      default:
        // session.meta 与 todo.updated 不对应轨迹记录，按原顺序跳过。
        break;
    }
  }

  return finalizeModel(cells, turns, requests, turnEndUsage);
}

function finalizeModel(
  cells: readonly TrajectoryCell[],
  turns: readonly TrajectoryTurn[],
  requests: readonly TrajectoryRequestGroup[],
  turnEndUsage: ReadonlyMap<TrajectoryTurn, TokenUsage>,
): TrajectoryModel {
  for (const request of requests) {
    const span = spanOf(request.cells);
    request.ts = span.startedAt > 0 ? span.startedAt : request.ts;
    request.durationMs = span.durationMs;
    request.usage = sumCellUsage(request.cells);
  }

  for (const turn of turns) {
    const span = spanOf(turn.cells);
    turn.startedAt = span.startedAt;
    turn.endedAt = span.endedAt;
    turn.durationMs = span.durationMs;
    turn.stepCount = turn.cells.length;
    turn.errorCount = turn.cells.filter((cell) => cell.status === 'failed').length;
    const summed = sumCellUsage(turn.cells);
    // 步骤用量缺失时退回 turn.end 携带的轮次累计值，两者并存会重复计数。
    const fallback = turnEndUsage.get(turn);
    turn.usage = isZeroUsage(summed) && fallback ? fallback : summed;
  }

  const span = spanOf(cells);
  const totalDurationMs = span.durationMs;
  for (const cell of cells) {
    cell.timelineRatio =
      totalDurationMs > 0 ? Math.min(1, Math.max(0, cell.durationMs / totalDurationMs)) : 0;
  }

  let totalUsage = emptyUsage();
  for (const turn of turns) {
    totalUsage = addUsage(totalUsage, turn.usage);
  }

  return {
    cells: [...cells],
    turns: [...turns],
    requests: [...requests],
    startedAt: span.startedAt,
    endedAt: span.endedAt,
    totalDurationMs,
    totalUsage,
    errorCount: cells.filter((cell) => cell.status === 'failed').length,
  };
}

/** 单条记录的可检索全文：标题、摘要、正文、工具名、入参与结果。 */
function searchableText(cell: TrajectoryCell): string {
  return [
    cell.title,
    cell.summary,
    cell.text,
    cell.toolName,
    cell.argsRaw,
    cell.resultContent,
  ]
    .join('\n')
    .toLocaleLowerCase();
}

/**
 * 按全文关键词与记录类别筛选轨迹模型。
 * 关键词以空格分隔，全部命中才算匹配；类别为 'all' 或空值表示不按类别过滤。
 * 筛选后记录序号保持原值，时间线跨度沿用原模型，避免筛选改变占比口径。
 */
export function filterTrajectoryModel(
  model: TrajectoryModel,
  query: string,
  kindFilter?: TrajectoryCellKind | 'all' | null,
): TrajectoryModel {
  const terms = query.trim().toLocaleLowerCase().split(/\s+/).filter(Boolean);
  const kind = kindFilter === undefined || kindFilter === null ? 'all' : kindFilter;
  if (terms.length === 0 && kind === 'all') {
    return model;
  }

  const matches = (cell: TrajectoryCell): boolean => {
    if (kind !== 'all' && cell.kind !== kind) {
      return false;
    }
    if (terms.length === 0) {
      return true;
    }
    const haystack = searchableText(cell);
    return terms.every((term) => haystack.includes(term));
  };

  const cells = model.cells.filter(matches);
  const requests = model.requests
    .map((request) => ({ ...request, cells: request.cells.filter(matches) }))
    .filter((request) => request.cells.length > 0);
  const turns = model.turns
    .map((turn) => ({
      ...turn,
      cells: turn.cells.filter(matches),
      requests: turn.requests
        .map((request) => ({ ...request, cells: request.cells.filter(matches) }))
        .filter((request) => request.cells.length > 0),
    }))
    .filter((turn) => turn.cells.length > 0)
    .map((turn) => ({
      ...turn,
      stepCount: turn.cells.length,
      usage: sumCellUsage(turn.cells),
      errorCount: turn.cells.filter((cell) => cell.status === 'failed').length,
    }));

  let totalUsage = emptyUsage();
  for (const turn of turns) {
    totalUsage = addUsage(totalUsage, turn.usage);
  }

  return {
    cells,
    turns,
    requests,
    startedAt: model.startedAt,
    endedAt: model.endedAt,
    totalDurationMs: model.totalDurationMs,
    totalUsage,
    errorCount: cells.filter((cell) => cell.status === 'failed').length,
  };
}
