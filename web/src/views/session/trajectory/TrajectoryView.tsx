import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { SessionLogEvent } from '../../../api/types';
import { Activity, Button, Search } from '../../../components';
import {
  buildTrajectoryModel,
  filterTrajectoryModel,
  type TrajectoryCell as TrajectoryCellModel,
  type TrajectoryModel,
} from '../model';
import type { LightboxImage } from '../primitives';
import { TrajectoryTable, type TrajectoryFocusTarget } from './TrajectoryTable';
import { TrajectoryTimeline } from './TrajectoryTimeline';
import { TrajectoryToolbar } from './TrajectoryToolbar';
import {
  filterErrorsOnly,
  type DurationMode,
  type TrajectoryKindFilter,
} from './trajectoryUtils';
import './TrajectoryView.css';

export interface TrajectoryViewProps {
  /** 会话原始事件流；未传入 model 时由此构建轨迹模型。 */
  events?: readonly SessionLogEvent[];
  /** 已投影好的轨迹模型；传入后优先直接使用。 */
  model?: TrajectoryModel;
  /** 当前会话 ID，用于构造用户消息附件图片的预览地址。 */
  sessionId?: string;
  /** 外部请求聚焦定位的事件序号。 */
  focusSeq?: number | null;
  /** 可选外部图片预览回调（如接入全局 Lightbox）。 */
  onPreviewImages?: (images: LightboxImage[], initialIndex: number) => void;
  className?: string;
}

function findTurnIndexForCell(
  model: TrajectoryModel,
  cellIndex: number,
): number | null {
  for (const turn of model.turns) {
    if (turn.cells.some((cell) => cell.index === cellIndex)) {
      return turn.turnIndex;
    }
  }
  return null;
}

/**
 * DSH 轨迹视图：组合粘性工具栏、可视化时间线与分组步骤明细表，
 * 支持实时搜索、类型筛选、时间线跳转定位、Token/耗时检视与原始事件 JSON 展开。
 */
export function TrajectoryView({
  events,
  model,
  sessionId = '',
  focusSeq = null,
  onPreviewImages,
  className,
}: TrajectoryViewProps) {
  const [searchQuery, setSearchQuery] = useState('');
  const [kindFilter, setKindFilter] = useState<TrajectoryKindFilter>('all');
  const [durationMode, setDurationMode] = useState<DurationMode>('step');
  const [jsonWrap, setJsonWrap] = useState(true);
  const [collapsedTurns, setCollapsedTurns] = useState<ReadonlySet<number>>(
    () => new Set(),
  );
  const [expandedCells, setExpandedCells] = useState<ReadonlySet<number>>(
    () => new Set(),
  );
  const [highlightedIndex, setHighlightedIndex] = useState<number | null>(null);
  const [focusTarget, setFocusTarget] = useState<TrajectoryFocusTarget | null>(null);
  const focusNonceRef = useRef(0);
  const appliedFocusSeqRef = useRef<number | null>(null);

  const baseModel = useMemo<TrajectoryModel>(
    () => model ?? buildTrajectoryModel(events ?? []),
    [events, model],
  );

  const filteredModel = useMemo<TrajectoryModel>(() => {
    const queryFiltered = filterTrajectoryModel(
      baseModel,
      searchQuery,
      kindFilter === 'error' ? 'all' : kindFilter,
    );
    return kindFilter === 'error' ? filterErrorsOnly(queryFiltered) : queryFiltered;
  }, [baseModel, kindFilter, searchQuery]);

  const focusCell = useCallback(
    (cell: TrajectoryCellModel, targetModel: TrajectoryModel) => {
      const turnIndex = findTurnIndexForCell(targetModel, cell.index);
      if (turnIndex !== null) {
        setCollapsedTurns((prev) => {
          if (!prev.has(turnIndex)) {
            return prev;
          }
          const next = new Set(prev);
          next.delete(turnIndex);
          return next;
        });
      }
      setExpandedCells((prev) => {
        if (prev.has(cell.index)) {
          return prev;
        }
        const next = new Set(prev);
        next.add(cell.index);
        return next;
      });
      setHighlightedIndex(cell.index);
      focusNonceRef.current += 1;
      setFocusTarget({
        index: cell.index,
        seq: cell.seq,
        nonce: focusNonceRef.current,
      });
    },
    [],
  );

  useEffect(() => {
    if (focusSeq === null || focusSeq === undefined) {
      appliedFocusSeqRef.current = null;
      return;
    }
    if (appliedFocusSeqRef.current === focusSeq) {
      return;
    }
    const targetCell = baseModel.cells.find((cell) => cell.seq === focusSeq);
    if (!targetCell) {
      return;
    }
    appliedFocusSeqRef.current = focusSeq;
    // 外部跳转定位时复位筛选条件，确保目标步骤不会被当前搜索或类型过滤隐藏。
    setSearchQuery('');
    setKindFilter('all');
    focusCell(targetCell, baseModel);
  }, [baseModel, focusCell, focusSeq]);

  const handleToggleTurn = useCallback((turnIndex: number) => {
    setCollapsedTurns((prev) => {
      const next = new Set(prev);
      if (next.has(turnIndex)) {
        next.delete(turnIndex);
      } else {
        next.add(turnIndex);
      }
      return next;
    });
  }, []);

  const handleToggleCell = useCallback((cell: TrajectoryCellModel) => {
    setExpandedCells((prev) => {
      const next = new Set(prev);
      if (next.has(cell.index)) {
        next.delete(cell.index);
      } else {
        next.add(cell.index);
      }
      return next;
    });
  }, []);

  const handleExpandAll = useCallback(() => {
    setCollapsedTurns(new Set());
    setExpandedCells(new Set(filteredModel.cells.map((cell) => cell.index)));
  }, [filteredModel.cells]);

  const handleCollapseAll = useCallback(() => {
    setExpandedCells(new Set());
    setCollapsedTurns(new Set(filteredModel.turns.map((turn) => turn.turnIndex)));
  }, [filteredModel.turns]);

  const handleResetFilters = useCallback(() => {
    setSearchQuery('');
    setKindFilter('all');
  }, []);

  const handleTimelineSelect = useCallback(
    (cell: TrajectoryCellModel) => {
      focusCell(cell, filteredModel);
    },
    [filteredModel, focusCell],
  );

  const allExpanded =
    filteredModel.cells.length > 0 &&
    collapsedTurns.size === 0 &&
    filteredModel.cells.every((cell) => expandedCells.has(cell.index));

  const rootClasses = ['ma-traj-view', className].filter(Boolean).join(' ');

  return (
    <div className={rootClasses}>
      <TrajectoryToolbar
        searchQuery={searchQuery}
        onSearchQueryChange={setSearchQuery}
        kindFilter={kindFilter}
        onKindFilterChange={setKindFilter}
        allExpanded={allExpanded}
        onExpandAll={handleExpandAll}
        onCollapseAll={handleCollapseAll}
        durationMode={durationMode}
        onDurationModeChange={setDurationMode}
        jsonWrap={jsonWrap}
        onJsonWrapChange={setJsonWrap}
        model={baseModel}
        matchedCount={filteredModel.cells.length}
      />

      {baseModel.cells.length === 0 ? (
        <div className="ma-traj-view__empty" role="status">
          <Activity size={24} className="ma-traj-view__empty-icon" />
          <div className="ma-traj-view__empty-title">暂无轨迹记录</div>
          <p className="ma-traj-view__empty-desc">
            当前会话尚未产生可分析的轮次、模型响应或工具调用事件。
          </p>
        </div>
      ) : (
        <>
          <TrajectoryTimeline
            cells={filteredModel.cells}
            selectedIndex={highlightedIndex}
            durationMode={durationMode}
            trajectoryStartedAt={baseModel.startedAt}
            onSelectCell={handleTimelineSelect}
          />

          {filteredModel.cells.length === 0 ? (
            <div className="ma-traj-view__empty" role="status">
              <Search size={24} className="ma-traj-view__empty-icon" />
              <div className="ma-traj-view__empty-title">没有匹配的轨迹步骤</div>
              <p className="ma-traj-view__empty-desc">
                请调整搜索关键词或切换类型筛选条件。
              </p>
              <Button variant="secondary" size="sm" onClick={handleResetFilters}>
                重置筛选
              </Button>
            </div>
          ) : (
            <TrajectoryTable
              turns={filteredModel.turns}
              sessionId={sessionId}
              trajectoryStartedAt={baseModel.startedAt}
              durationMode={durationMode}
              jsonWrap={jsonWrap}
              collapsedTurns={collapsedTurns}
              onToggleTurn={handleToggleTurn}
              expandedCells={expandedCells}
              onToggleCell={handleToggleCell}
              highlightedIndex={highlightedIndex}
              focusTarget={focusTarget}
              onPreviewImages={onPreviewImages}
            />
          )}
        </>
      )}
    </div>
  );
}
