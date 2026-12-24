import {
  ChevronDown,
  ChevronRight,
  Clock,
  CodeBrackets,
  Search,
  Tag,
  X,
} from '../../../components';
import { formatDurationLabel, type TrajectoryModel } from '../model';
import {
  formatExactCount,
  type DurationMode,
  type TrajectoryKindFilter,
} from './trajectoryUtils';
import './TrajectoryToolbar.css';

export interface TrajectoryToolbarProps {
  /** 当前搜索关键词。 */
  searchQuery: string;
  /** 更新搜索关键词。 */
  onSearchQueryChange: (query: string) => void;
  /** 当前类型筛选。 */
  kindFilter: TrajectoryKindFilter;
  /** 更新类型筛选。 */
  onKindFilterChange: (kind: TrajectoryKindFilter) => void;
  /** 是否存在可展开项已被展开（用于区分操作按钮高亮或提示）。 */
  allExpanded: boolean;
  /** 展开全部轮次与步骤详情。 */
  onExpandAll: () => void;
  /** 收起全部步骤详情与轮次。 */
  onCollapseAll: () => void;
  /** 耗时列展示模式：步耗时 vs 实际墙钟累计时间。 */
  durationMode: DurationMode;
  /** 切换耗时展示模式。 */
  onDurationModeChange: (mode: DurationMode) => void;
  /** JSON 字符串是否自动换行。 */
  jsonWrap: boolean;
  /** 切换 JSON 字符串换行开关。 */
  onJsonWrapChange: (wrap: boolean) => void;
  /** 过滤前完整轨迹模型，用于汇总徽章与总步数显示。 */
  model: TrajectoryModel;
  /** 当前筛选后的命中步骤数。 */
  matchedCount: number;
}

const KIND_OPTIONS: ReadonlyArray<{ value: TrajectoryKindFilter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'reasoning', label: '思考' },
  { value: 'tool', label: '工具' },
  { value: 'assistant', label: '回复' },
  { value: 'error', label: '错误' },
];

/**
 * 轨迹视图顶部粘性工具栏：关键词搜索、类型筛选、全部展开/收起、耗时口径与 JSON 换行开关、汇总徽章。
 */
export function TrajectoryToolbar({
  searchQuery,
  onSearchQueryChange,
  kindFilter,
  onKindFilterChange,
  allExpanded,
  onExpandAll,
  onCollapseAll,
  durationMode,
  onDurationModeChange,
  jsonWrap,
  onJsonWrapChange,
  model,
  matchedCount,
}: TrajectoryToolbarProps) {
  const totalSteps = model.cells.length;
  const isFiltered = searchQuery.trim() !== '' || kindFilter !== 'all';
  const durationLabel =
    model.totalDurationMs > 0 ? formatDurationLabel(model.totalDurationMs) : '0ms';

  return (
    <div className="ma-traj-toolbar" role="toolbar" aria-label="轨迹工具栏">
      <div className="ma-traj-toolbar__row">
        <div className="ma-traj-toolbar__search">
          <Search size={13} className="ma-traj-toolbar__search-icon" />
          <input
            type="search"
            className="ma-traj-toolbar__search-input"
            aria-label="搜索轨迹步骤、文本、工具名、参数与结果"
            placeholder="搜索步骤 / 工具 / 参数 / 结果…"
            value={searchQuery}
            onChange={(event) => onSearchQueryChange(event.currentTarget.value)}
          />
          {searchQuery !== '' && (
            <button
              type="button"
              className="ma-traj-toolbar__search-clear"
              aria-label="清空搜索"
              onClick={() => onSearchQueryChange('')}
            >
              <X size={12} />
            </button>
          )}
          <span
            className="ma-traj-toolbar__match-count"
            title={isFiltered ? `命中 ${matchedCount} / 共 ${totalSteps} 步` : `共 ${totalSteps} 步`}
          >
            {isFiltered ? `命中 ${matchedCount}/${totalSteps}` : `${totalSteps} 步`}
          </span>
        </div>

        <div className="ma-traj-toolbar__kinds" role="group" aria-label="按类型筛选">
          {KIND_OPTIONS.map((option) => {
            const active = kindFilter === option.value;
            const isErrorOption = option.value === 'error';
            return (
              <button
                key={option.value}
                type="button"
                className={`ma-traj-toolbar__kind-btn${isErrorOption ? ' ma-traj-toolbar__kind-btn--err' : ''}`}
                aria-pressed={active}
                onClick={() => onKindFilterChange(option.value)}
              >
                <span>{option.label}</span>
                {isErrorOption && model.errorCount > 0 && (
                  <span className="ma-traj-toolbar__kind-badge">{model.errorCount}</span>
                )}
              </button>
            );
          })}
        </div>

        <div className="ma-traj-toolbar__controls">
          <button
            type="button"
            className="ma-traj-toolbar__ctrl-btn"
            aria-pressed={allExpanded}
            title="展开全部轮次与步骤详情"
            onClick={onExpandAll}
          >
            <ChevronDown size={13} />
            <span>展开全部</span>
          </button>
          <button
            type="button"
            className="ma-traj-toolbar__ctrl-btn"
            title="收起全部步骤详情与轮次"
            onClick={onCollapseAll}
          >
            <ChevronRight size={13} />
            <span>收起全部</span>
          </button>

          <button
            type="button"
            className="ma-traj-toolbar__ctrl-btn"
            aria-pressed={durationMode === 'wall'}
            title={
              durationMode === 'wall'
                ? '当前：实际墙钟累计时间（点击切换为步耗时）'
                : '当前：单步耗时（点击切换为墙钟累计时间）'
            }
            onClick={() => onDurationModeChange(durationMode === 'step' ? 'wall' : 'step')}
          >
            <Clock size={13} />
            <span>{durationMode === 'wall' ? '累计墙钟' : '步耗时'}</span>
          </button>

          <button
            type="button"
            className="ma-traj-toolbar__ctrl-btn"
            aria-pressed={jsonWrap}
            title={jsonWrap ? 'JSON 字符串已开启自动换行' : 'JSON 字符串当前不换行'}
            onClick={() => onJsonWrapChange(!jsonWrap)}
          >
            <CodeBrackets size={13} />
            <span>JSON换行</span>
          </button>
        </div>
      </div>

      <div className="ma-traj-toolbar__summary" aria-label="轨迹统计汇总">
        <Tag variant="neutral">{model.turns.length} 轮次</Tag>
        <Tag variant="neutral">{totalSteps} 步骤</Tag>
        <Tag variant="accent">总耗时 {durationLabel}</Tag>
        {model.errorCount > 0 && <Tag variant="err">{model.errorCount} 错误</Tag>}
        <span className="ma-traj-toolbar__tokens" title="输入 / 缓存读 / 输出 Token 总计">
          <span className="ma-traj-toolbar__token-item">
            输入 <strong>{formatExactCount(model.totalUsage.inputTokens)}</strong>
          </span>
          <span className="ma-traj-toolbar__token-sep">·</span>
          <span className="ma-traj-toolbar__token-item">
            缓存读 <strong>{formatExactCount(model.totalUsage.cacheReadTokens)}</strong>
          </span>
          <span className="ma-traj-toolbar__token-sep">·</span>
          <span className="ma-traj-toolbar__token-item">
            输出 <strong>{formatExactCount(model.totalUsage.outputTokens)}</strong>
          </span>
        </span>
      </div>
    </div>
  );
}
