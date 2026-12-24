import { useEffect, useRef, useState } from 'react';
import { ChevronDown, ChevronRight, Tag } from '../../../components';
import {
  formatDurationLabel,
  type TrajectoryCell as TrajectoryCellModel,
  type TrajectoryTurn,
} from '../model';
import type { LightboxImage } from '../primitives';
import { TrajectoryCell } from './TrajectoryCell';
import {
  extractRequestMeta,
  formatTokenCount,
  getTurnUserSummary,
  type DurationMode,
} from './trajectoryUtils';
import './TrajectoryTable.css';

export interface TrajectoryFocusTarget {
  seq?: number;
  index?: number;
  nonce: number;
}

export interface TrajectoryTableProps {
  /** 按轮次分组后的轨迹轮次列表。 */
  turns: readonly TrajectoryTurn[];
  /** 当前会话 ID。 */
  sessionId?: string;
  /** 整条轨迹起始时间戳，用于累计墙钟耗时计算。 */
  trajectoryStartedAt?: number;
  /** 耗时展示模式。 */
  durationMode?: DurationMode;
  /** JSON 与长文本换行开关。 */
  jsonWrap?: boolean;
  /** 受控折叠的轮次编号集合。 */
  collapsedTurns?: ReadonlySet<number>;
  /** 切换单轮折叠状态。 */
  onToggleTurn?: (turnIndex: number) => void;
  /** 受控展开的步骤序号集合（cell.index）。 */
  expandedCells?: ReadonlySet<number>;
  /** 切换单步详情展开状态。 */
  onToggleCell?: (cell: TrajectoryCellModel) => void;
  /** 当前高亮定位的步骤序号（cell.index）。 */
  highlightedIndex?: number | null;
  /** 外部或时间线触发的定位目标（变化时自动平滑滚动到目标行）。 */
  focusTarget?: TrajectoryFocusTarget | null;
  /** 可选外部图片预览回调。 */
  onPreviewImages?: (images: LightboxImage[], initialIndex: number) => void;
}

/**
 * 轨迹表格视图：按 TrajectoryTurn（可折叠轮次头）与 TrajectoryRequestGroup 分组渲染步骤，
 * 支持时间线点击或外部 focusSeq 平滑滚动高亮并自动展开目标单元格。
 */
export function TrajectoryTable({
  turns,
  sessionId = '',
  trajectoryStartedAt = 0,
  durationMode = 'step',
  jsonWrap = true,
  collapsedTurns,
  onToggleTurn,
  expandedCells,
  onToggleCell,
  highlightedIndex = null,
  focusTarget = null,
  onPreviewImages,
}: TrajectoryTableProps) {
  const [innerCollapsedTurns, setInnerCollapsedTurns] = useState<ReadonlySet<number>>(
    () => new Set(),
  );
  const [innerExpandedCells, setInnerExpandedCells] = useState<ReadonlySet<number>>(
    () => new Set(),
  );
  const rowRefs = useRef<Map<number, HTMLDivElement>>(new Map());

  const activeCollapsedTurns = collapsedTurns ?? innerCollapsedTurns;
  const activeExpandedCells = expandedCells ?? innerExpandedCells;

  const handleToggleTurn = (turnIndex: number) => {
    if (onToggleTurn) {
      onToggleTurn(turnIndex);
      return;
    }
    setInnerCollapsedTurns((prev) => {
      const next = new Set(prev);
      if (next.has(turnIndex)) {
        next.delete(turnIndex);
      } else {
        next.add(turnIndex);
      }
      return next;
    });
  };

  const handleToggleCell = (cell: TrajectoryCellModel) => {
    if (onToggleCell) {
      onToggleCell(cell);
      return;
    }
    setInnerExpandedCells((prev) => {
      const next = new Set(prev);
      if (next.has(cell.index)) {
        next.delete(cell.index);
      } else {
        next.add(cell.index);
      }
      return next;
    });
  };

  useEffect(() => {
    if (!focusTarget) {
      return;
    }
    let matchedIndex = focusTarget.index;
    if (matchedIndex === undefined && focusTarget.seq !== undefined) {
      for (const turn of turns) {
        const hit = turn.cells.find((cell) => cell.seq === focusTarget.seq);
        if (hit) {
          matchedIndex = hit.index;
          break;
        }
      }
    }
    if (matchedIndex === undefined) {
      return;
    }
    const targetEl = rowRefs.current.get(matchedIndex);
    if (targetEl && typeof targetEl.scrollIntoView === 'function') {
      targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' });
    }
  }, [focusTarget, turns]);

  return (
    <div className="ma-traj-table">
      <div className="ma-traj-table__cols" aria-hidden="true">
        <span className="ma-traj-table__col-step">步骤</span>
        <span className="ma-traj-table__col-summary">摘要 / 工具参数</span>
        <span className="ma-traj-table__col-metrics">
          <span>输入</span>
          <span>输出</span>
          <span>缓存</span>
        </span>
        <span className="ma-traj-table__col-dur">
          {durationMode === 'wall' ? '累计耗时' : '步耗时'}
        </span>
      </div>

      <div className="ma-traj-table__body">
        {turns.map((turn) => {
          const isCollapsed = activeCollapsedTurns.has(turn.turnIndex);
          const userSummary = getTurnUserSummary(turn);
          const turnDuration =
            turn.durationMs > 0 ? formatDurationLabel(turn.durationMs) : '—';

          return (
            <section
              key={turn.turnIndex}
              className="ma-traj-turn"
              data-turn={turn.turnIndex}
            >
              <button
                type="button"
                className="ma-traj-turn__header"
                aria-expanded={!isCollapsed}
                onClick={() => handleToggleTurn(turn.turnIndex)}
              >
                <span className="ma-traj-turn__chevron" aria-hidden="true">
                  {isCollapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                </span>
                <span className="ma-traj-turn__title">Turn #{turn.turnIndex}</span>
                {userSummary !== '' && (
                  <span className="ma-traj-turn__summary" title={userSummary}>
                    {userSummary}
                  </span>
                )}
                <span className="ma-traj-turn__meta">
                  <Tag variant="neutral">{turn.stepCount} 步</Tag>
                  <Tag variant="neutral">{turnDuration}</Tag>
                  {turn.errorCount > 0 && (
                    <Tag variant="err">{turn.errorCount} 错误</Tag>
                  )}
                  <span
                    className="ma-traj-turn__tokens"
                    title="该轮 Token 汇总：输入 / 缓存读 / 输出"
                  >
                    {formatTokenCount(turn.usage.inputTokens)} /{' '}
                    {formatTokenCount(turn.usage.cacheReadTokens)} /{' '}
                    {formatTokenCount(turn.usage.outputTokens)}
                  </span>
                </span>
              </button>

              {!isCollapsed && (
                <div className="ma-traj-turn__groups">
                  {turn.requests.map((group) => {
                    const meta = extractRequestMeta(group);
                    const reqDuration =
                      group.durationMs > 0 ? formatDurationLabel(group.durationMs) : '—';
                    const hasUsage =
                      group.usage.inputTokens > 0 ||
                      group.usage.outputTokens > 0 ||
                      group.usage.cacheReadTokens > 0;

                    return (
                      <div key={group.requestIndex} className="ma-traj-group">
                        <div className="ma-traj-group__header">
                          <span className="ma-traj-group__title">
                            Req #{group.requestIndex}
                          </span>
                          {meta.label !== '' && (
                            <span className="ma-traj-group__route">{meta.label}</span>
                          )}
                          <span className="ma-traj-group__meta">
                            <span>耗时 {reqDuration}</span>
                            {hasUsage && (
                              <span>
                                Token {formatTokenCount(group.usage.inputTokens)} /{' '}
                                {formatTokenCount(group.usage.cacheReadTokens)} /{' '}
                                {formatTokenCount(group.usage.outputTokens)}
                              </span>
                            )}
                          </span>
                        </div>

                        <div className="ma-traj-group__cells">
                          {group.cells.map((cell) => (
                            <TrajectoryCell
                              key={`${cell.index}-${cell.seq}`}
                              cell={cell}
                              sessionId={sessionId}
                              expanded={activeExpandedCells.has(cell.index)}
                              onToggle={handleToggleCell}
                              highlighted={highlightedIndex === cell.index}
                              durationMode={durationMode}
                              trajectoryStartedAt={trajectoryStartedAt}
                              jsonWrap={jsonWrap}
                              onPreviewImages={onPreviewImages}
                              rowRef={(el) => {
                                if (el) {
                                  rowRefs.current.set(cell.index, el);
                                } else {
                                  rowRefs.current.delete(cell.index);
                                }
                              }}
                            />
                          ))}
                        </div>
                      </div>
                    );
                  })}
                </div>
              )}
            </section>
          );
        })}
      </div>
    </div>
  );
}
