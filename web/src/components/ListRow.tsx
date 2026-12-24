import type { KeyboardEvent, ReactNode } from 'react';
import { StatusGlyph, type StatusKind } from './StatusGlyph';

export interface ListRowProps {
  status?: StatusKind;
  spinning?: boolean;
  /** 编号，如 S01、#12。 */
  index?: string;
  /** 主名称，选中时加粗，禁用时删除线。 */
  name: ReactNode;
  /** 右侧附加信息。 */
  extra?: ReactNode;
  selected?: boolean;
  disabled?: boolean;
  onClick?: () => void;
  onDoubleClick?: () => void;
  className?: string;
}

export function ListRow({
  status,
  spinning,
  index,
  name,
  extra,
  selected = false,
  disabled = false,
  onClick,
  onDoubleClick,
  className,
}: ListRowProps) {
  const interactive = !disabled && (Boolean(onClick) || Boolean(onDoubleClick));

  const classes = [
    'ma-list-row',
    interactive ? 'ma-list-row--interactive' : '',
    selected ? 'ma-list-row--selected' : '',
    disabled ? 'ma-list-row--disabled' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  const handleKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (!interactive) {
      return;
    }
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      onClick?.();
    }
  };

  return (
    <div
      className={classes}
      role={interactive ? 'option' : undefined}
      aria-selected={interactive ? selected : undefined}
      aria-disabled={disabled || undefined}
      tabIndex={interactive ? 0 : undefined}
      onClick={disabled ? undefined : onClick}
      onDoubleClick={disabled ? undefined : onDoubleClick}
      onKeyDown={handleKeyDown}
    >
      {status !== undefined && <StatusGlyph status={status} spinning={spinning} />}
      {index !== undefined && <span className="ma-list-row__index">{index}</span>}
      <span className="ma-list-row__name">{name}</span>
      {extra !== undefined && extra !== null && (
        <span className="ma-list-row__extra">{extra}</span>
      )}
    </div>
  );
}
