import type { ReactNode } from 'react';

export type TagVariant = 'neutral' | 'accent' | 'ok' | 'warn' | 'err';

export interface TagProps {
  variant?: TagVariant;
  icon?: ReactNode;
  children: ReactNode;
  className?: string;
}

export function Tag({ variant = 'neutral', icon, children, className }: TagProps) {
  const classes = ['ma-tag', `ma-tag--${variant}`, className]
    .filter(Boolean)
    .join(' ');

  return (
    <span className={classes}>
      {icon !== undefined && (
        <span className="ma-tag__icon" aria-hidden="true">
          {icon}
        </span>
      )}
      <span>{children}</span>
    </span>
  );
}
