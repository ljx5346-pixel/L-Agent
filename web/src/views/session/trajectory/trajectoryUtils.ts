import { asRecord, readString } from '../../../api/parse';
import {
  formatDurationLabel,
  type TokenUsage,
  type TrajectoryCell,
  type TrajectoryCellKind,
  type TrajectoryModel,
  type TrajectoryRequestGroup,
  type TrajectoryTurn,
} from '../model';
import { addUsage, emptyUsage } from '../model/chatProjection';

/** 轨迹工具栏的类型筛选取值。 */
export type TrajectoryKindFilter = 'all' | 'reasoning' | 'tool' | 'assistant' | 'error';

/** 轨迹耗时列的展示模式：步耗时 vs 实际墙钟累计时间。 */
export type DurationMode = 'step' | 'wall';

/** 请求组头部的模型与渠道展示信息。 */
export interface RequestGroupMeta {
  provider: string;
  model: string;
  label: string;
}

/** 步骤类别对应的中文短标签。 */
export function getCellKindLabel(kind: TrajectoryCellKind): string {
  switch (kind) {
    case 'user':
      return '用户';
    case 'reasoning':
      return '思考';
    case 'tool':
      return '工具';
    case 'assistant':
      return '回复';
    case 'compaction':
      return '压缩';
    case 'approval':
      return '审批';
    case 'note':
      return '提示';
  }
}

/** 格式化 Token 数量；0 值显示占位符。 */
export function formatTokenCount(count: number): string {
  if (!Number.isFinite(count) || count <= 0) {
    return '—';
  }
  if (count >= 1000) {
    return `${(count / 1000).toFixed(count >= 10000 ? 0 : 1)}k`;
  }
  return String(Math.round(count));
}

/** 格式化工具栏汇总中的 Token 整数值。 */
export function formatExactCount(count: number): string {
  if (!Number.isFinite(count) || count <= 0) {
    return '0';
  }
  return Math.round(count).toLocaleString('zh-CN');
}

/** 根据耗时模式计算并格式化单个步骤的耗时文案。 */
export function formatCellDuration(
  cell: TrajectoryCell,
  mode: DurationMode,
  trajectoryStartedAt: number,
): string {
  if (mode === 'wall') {
    if (trajectoryStartedAt <= 0 || cell.ts <= 0) {
      return cell.durationMs > 0 ? formatDurationLabel(cell.durationMs) : '—';
    }
    const elapsed = Math.max(0, cell.ts - trajectoryStartedAt);
    return elapsed === 0 ? '0ms' : formatDurationLabel(elapsed);
  }
  return cell.durationMs > 0 ? formatDurationLabel(cell.durationMs) : '—';
}

/** 尝试将字符串解析为 JSON 对象或数组；非容器 JSON 或解析失败返回 null。 */
export function parseJsonContainer(raw: string): Record<string, unknown> | unknown[] | null {
  const trimmed = raw.trim();
  if (trimmed === '' || (!trimmed.startsWith('{') && !trimmed.startsWith('['))) {
    return null;
  }
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (typeof parsed === 'object' && parsed !== null) {
      return parsed as Record<string, unknown> | unknown[];
    }
    return null;
  } catch {
    return null;
  }
}

/** 从工具调用原始事件中提取超长输出落盘路径。 */
export function extractSpilledPath(cell: TrajectoryCell): string {
  const data = asRecord(cell.rawEvent?.data);
  return readString(data?.spilled_path) ?? readString(data?.spilledPath) ?? '';
}

/** 从请求组下属事件中提取模型与渠道元信息。 */
export function extractRequestMeta(group: TrajectoryRequestGroup): RequestGroupMeta {
  for (const cell of group.cells) {
    const data = asRecord(cell.rawEvent?.data);
    const route = asRecord(data?.last_route) ?? asRecord(data?.lastRoute) ?? asRecord(data?.route);
    if (!route) {
      continue;
    }
    const provider =
      readString(route.providerName) ??
      readString(route.provider_name) ??
      readString(route.displayName) ??
      readString(route.display_name) ??
      readString(route.provider) ??
      '';
    const model = readString(route.model) ?? '';
    const label = [provider, model].filter(Boolean).join(' · ');
    if (label !== '') {
      return { provider, model, label };
    }
  }
  return { provider: '', model: '', label: '' };
}

/** 从轮次中提取首条用户输入作为轮次摘要。 */
export function getTurnUserSummary(turn: TrajectoryTurn): string {
  const userCell = turn.cells.find((cell) => cell.kind === 'user');
  if (!userCell) {
    return '';
  }
  return userCell.summary || userCell.text.trim();
}

/** 当筛选为 'error' 时，在已搜索过的模型基础上进一步按失败状态过滤。 */
export function filterErrorsOnly(model: TrajectoryModel): TrajectoryModel {
  const isErrorCell = (cell: TrajectoryCell): boolean => cell.status === 'failed';
  const cells = model.cells.filter(isErrorCell);
  const requests = model.requests
    .map((request) => ({ ...request, cells: request.cells.filter(isErrorCell) }))
    .filter((request) => request.cells.length > 0);
  const turns = model.turns
    .map((turn) => {
      const nextCells = turn.cells.filter(isErrorCell);
      const nextRequests = turn.requests
        .map((request) => ({ ...request, cells: request.cells.filter(isErrorCell) }))
        .filter((request) => request.cells.length > 0);
      let usage: TokenUsage = emptyUsage();
      for (const cell of nextCells) {
        if (cell.usage) {
          usage = addUsage(usage, cell.usage);
        }
      }
      return {
        ...turn,
        cells: nextCells,
        requests: nextRequests,
        stepCount: nextCells.length,
        usage,
        errorCount: nextCells.length,
      };
    })
    .filter((turn) => turn.cells.length > 0);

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
    errorCount: cells.length,
  };
}

/** 安全复制文本到剪贴板，兼容 WebView2 局部权限限制。 */
export async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 回退到传统选区复制
    }
  }
  if (typeof document === 'undefined') {
    return false;
  }
  const textarea = document.createElement('textarea');
  textarea.value = text;
  textarea.setAttribute('readonly', 'true');
  textarea.style.position = 'fixed';
  textarea.style.opacity = '0';
  textarea.style.pointerEvents = 'none';
  document.body.appendChild(textarea);
  textarea.select();
  let copied = false;
  try {
    copied = document.execCommand('copy');
  } finally {
    document.body.removeChild(textarea);
  }
  return copied;
}
