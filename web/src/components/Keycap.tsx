import type { ReactNode } from 'react';

export interface KeycapProps {
  children: ReactNode;
  className?: string;
}

export function Keycap({ children, className }: KeycapProps) {
  const classes = ['ma-keycap', className].filter(Boolean).join(' ');
  return <kbd className={classes}>{children}</kbd>;
}
