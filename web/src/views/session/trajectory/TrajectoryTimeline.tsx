import { memo, useMemo, useState } from 'react';
import { formatDurationLabel, type TrajectoryCell } from '../model';
import { formatCellDuration, getCellKindLabel, type DurationMode } from './trajectoryUtils';
import './TrajectoryTimeline.css';

export interface TrajectoryTimelineProps {
  /** 当前可见（或全部）轨迹步骤列表。 */
  cells: readonly TrajectoryCell[];
  /** 当前高亮或选中的步骤序号。 */
  selectedIndex?: number | null;
  /** 耗时模式，用于悬浮提示中一致展示耗时。 */
  durationMode?: DurationMode;
  /** 整条轨迹起始时间戳，用于计算累计墙钟耗时。 */
  trajectoryStartedAt?: number;
  /** 点击某个色块时通知外层滚动高亮并展开对应行。 */
  onSelectCell?: (cell: TrajectoryCell) => void;
}

function resolveColorKey(cell: TrajectoryCell): string {
  if (cell.status === 'failed') {
    return 'failed';
  }
  if (cell.kind === 'tool' && cell.status === 'running') {
    return 'tool-running';
  }
  return cell.kind;
}

function buildTooltipText(
  cell: TrajectoryCell,
  durationMode: DurationMode,
  trajectoryStartedAt: number,
): string {
  const kindLabel = getCellKindLabel(cell.kind);
  const namePart = cell.toolName ? ` · ${cell.toolName}` : '';
  const durationPart = formatCellDuration(cell, durationMode, trajectoryStartedAt);
  const statusPart = cell.status === 'failed' ? ' · 失败' : cell.status === 'running' ? ' · 运行中' : '';
  return `#${cell.index} ${kindLabel}${namePart} · 耗时 ${durationPart}${statusPart}`;
}

/**
 * 横向可视化时间线色块条：按步骤类型与状态着色、按耗时占比分配宽度，支持悬浮提示与点击跳转。
 */
export const TrajectoryTimeline = memo(function TrajectoryTimeline({
  cells,
  selectedIndex = null,
  durationMode = 'step',
  trajectoryStartedAt = 0,
  onSelectCell,
}: TrajectoryTimelineProps) {
  const [hoveredCell, setHoveredCell] = useState<TrajectoryCell | null>(null);

  const weights = useMemo(() => {
    const ratioSum = cells.reduce((sum, cell) => sum + Math.max(0, cell.timelineRatio), 0);
    if (ratioSum <= 0) {
      return cells.map(() => 1);
    }
    // 保留耗时占比，同时对 0ms 步骤给予小权重以维持清晰可见性
    const minWeight = Math.max(0.012, ratioSum * 0.015);
    return cells.map((cell) => Math.max(minWeight, cell.timelineRatio));
  }, [cells]);

  const hoveredTooltip = hoveredCell
    ? buildTooltipText(hoveredCell, durationMode, trajectoryStartedAt)
    : null;

  return (
    <section className="ma-traj-timeline" aria-label="轨迹时间线">
      <div className="ma-traj-timeline__head">
        <div className="ma-traj-timeline__legend" aria-hidden="true">
          <span className="ma-traj-timeline__legend-item">
            <i className="ma-traj-timeline__swatch ma-traj-timeline__swatch--user" />
            用户
          </span>
          <span className="ma-traj-timeline__legend-item">
            <i className="ma-traj-timeline__swatch ma-traj-timeline__swatch--reasoning" />
            思考
          </span>
          <span className="ma-traj-timeline__legend-item">
            <i className="ma-traj-timeline__swatch ma-traj-timeline__swatch--tool" />
            工具成功
          </span>
          <span className="ma-traj-timeline__legend-item">
            <i className="ma-traj-timeline__swatch ma-traj-timeline__swatch--failed" />
            工具失败
          </span>
          <span className="ma-traj-timeline__legend-item">
            <i className="ma-traj-timeline__swatch ma-traj-timeline__swatch--assistant" />
            助手回复
          </span>
        </div>

        <div className="ma-traj-timeline__readout" aria-live="polite">
          {hoveredTooltip ?? (cells.length > 0 ? '点击色块定位步骤' : '无时间线数据')}
        </div>
      </div>

      {cells.length > 0 ? (
        <div className="ma-traj-timeline__scroller">
          <div className="ma-traj-timeline__track" role="list" aria-label="步骤耗时分布条">
            {cells.map((cell, idx) => {
              const colorKey = resolveColorKey(cell);
              const tip = buildTooltipText(cell, durationMode, trajectoryStartedAt);
              const stepDur = cell.durationMs > 0 ? formatDurationLabel(cell.durationMs) : '0ms';
              const fullTitle = `${tip}（步耗时 ${stepDur}）${cell.summary ? `\n${cell.summary}` : ''}`;
              const isSelected = selectedIndex !== null && cell.index === selectedIndex;

              return (
                <button
                  key={`${cell.index}-${cell.seq}`}
                  type="button"
                  role="listitem"
                  className={`ma-traj-timeline__block${isSelected ? ' ma-traj-timeline__block--selected' : ''}`}
                  data-color={colorKey}
                  style={{ flexGrow: weights[idx] ?? 1 }}
                  title={fullTitle}
                  aria-label={tip}
                  aria-current={isSelected ? 'step' : undefined}
                  onMouseEnter={() => setHoveredCell(cell)}
                  onMouseLeave={() => setHoveredCell((cur) => (cur?.index === cell.index ? null : cur))}
                  onFocus={() => setHoveredCell(cell)}
                  onBlur={() => setHoveredCell((cur) => (cur?.index === cell.index ? null : cur))}
                  onClick={() => onSelectCell?.(cell)}
                />
              );
            })}
          </div>
        </div>
      ) : (
        <div className="ma-traj-timeline__empty">当前筛选条件下无可展示的时间线色块</div>
      )}
    </section>
  );
});
