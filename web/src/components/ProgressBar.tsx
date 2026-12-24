export interface ProgressBarProps {
  /** 当前进度值（默认范围 0~100，可通过 max 调整）。 */
  value: number;
  max?: number;
  label?: string;
  showPercent?: boolean;
  className?: string;
}

/** 架构设计表 7-3：不足 70% accent，70% 起 warn，90% 起 err。 */
function resolveProgressTone(percent: number): 'accent' | 'warn' | 'err' {
  if (percent >= 90) {
    return 'err';
  }
  if (percent >= 70) {
    return 'warn';
  }
  return 'accent';
}

export function ProgressBar({
  value,
  max = 100,
  label,
  showPercent = true,
  className,
}: ProgressBarProps) {
  const safeMax = max > 0 ? max : 100;
  const rawPercent = (value / safeMax) * 100;
  const clamped = Math.max(0, Math.min(100, Number.isFinite(rawPercent) ? rawPercent : 0));
  const rounded = Math.round(clamped);
  const tone = resolveProgressTone(clamped);

  const classes = ['ma-progress', `ma-progress--${tone}`, className]
    .filter(Boolean)
    .join(' ');

  return (
    <div
      className={classes}
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={rounded}
    >
      {label !== undefined && <span className="ma-progress__label">{label}</span>}
      <div className="ma-progress__track">
        <div className="ma-progress__fill" style={{ width: `${clamped}%` }} />
      </div>
      {showPercent && <span className="ma-progress__percent">{rounded}%</span>}
    </div>
  );
}
