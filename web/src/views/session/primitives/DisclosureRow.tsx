import type { ReactNode } from 'react';
import './DisclosureRow.css';

export interface DisclosureRowProps {
  title: string;
  icon?: ReactNode;
  summary?: ReactNode;
  metadata?: ReactNode;
  open: boolean;
  onToggle: () => void;
  children?: ReactNode;
}

export function DisclosureRow({ title, icon, summary, metadata, open, onToggle, children }: DisclosureRowProps) {
  return <section className="session-disclosure">
    <button type="button" className="session-disclosure__header" aria-expanded={open} onClick={onToggle}>
      <span aria-hidden="true">{open ? '▾' : '▸'}</span>{icon}<span>{title}</span><span className="session-disclosure__summary">{summary}</span><span>{metadata}</span>
    </button>
    <div className="session-disclosure__content" data-open={open}><div>{children}</div></div>
  </section>;
}
