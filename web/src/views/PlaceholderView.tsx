import './PlaceholderView.css';

export interface PlaceholderViewProps {
  /** 功能名称，如「任务清单」。 */
  name: string;
  /** 提供该功能的里程碑编号，如「M2」。 */
  milestone: string;
}

export function PlaceholderView({ name, milestone }: PlaceholderViewProps) {
  return (
    <div className="ma-placeholder">
      <span className="ma-placeholder__text">
        {name}将在 {milestone} 提供
      </span>
    </div>
  );
}
