import type { ReactNode } from 'react';

export interface PanelProps {
  title: ReactNode;
  /** 标题行右侧计数或附加信息。 */
  count?: ReactNode;
  /** 标题左侧可选图标。 */
  icon?: ReactNode;
  /** 面板焦点态：柔和强调边框与细腻顶部/左侧指示条，保留清晰文本可读性。 */
  focused?: boolean;
  /** 为 true 时移除正文区内边距（便于内嵌列表等通栏内容）。 */
  flush?: boolean;
  children: ReactNode;
  className?: string;
}

export function Panel({
  title,
  count,
  icon,
  focused = false,
  flush = false,
  children,
  className,
}: PanelProps) {
  const classes = ['ma-panel', focused ? 'ma-panel--focused' : '', className]
    .filter(Boolean)
    .join(' ');

  const bodyClasses = ['ma-panel__body', flush ? 'ma-panel__body--flush' : '']
    .filter(Boolean)
    .join(' ');

  return (
    <section className={classes}>
      <header className="ma-panel__header">
        <span className="ma-panel__title-wrap">
          {icon !== undefined && (
            <span className="ma-panel__icon" aria-hidden="true">
              {icon}
            </span>
          )}
          <span className="ma-panel__title">{title}</span>
        </span>
        {count !== undefined && count !== null && (
          <span className="ma-panel__meta">{count}</span>
        )}
      </header>
      <div className={bodyClasses}>{children}</div>
    </section>
  );
}
