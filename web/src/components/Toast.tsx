import { useEffect, type ReactNode } from 'react';
import { AlertTriangle, CheckCircle2, Info, X, XCircle } from './Icons';

export type ToastLevel = 'ok' | 'warn' | 'err' | 'info';

export interface ToastItem {
  id: string;
  level: ToastLevel;
  title: string;
  body?: string;
  /** 成功通知默认 3000ms 自动消失；警告与错误通知默认常驻（不自动关闭）。 */
  durationMs?: number;
}

function renderToastIcon(level: ToastLevel): ReactNode {
  switch (level) {
    case 'ok':
      return <CheckCircle2 size={16} />;
    case 'warn':
      return <AlertTriangle size={16} />;
    case 'err':
      return <XCircle size={16} />;
    case 'info':
      return <Info size={16} />;
  }
}

export interface ToastProps {
  item: ToastItem;
  onDismiss?: (id: string) => void;
  className?: string;
}

export function Toast({ item, onDismiss, className }: ToastProps) {
  const classes = ['ma-toast', `ma-toast--${item.level}`, className]
    .filter(Boolean)
    .join(' ');

  return (
    <div
      className={classes}
      role={item.level === 'err' ? 'alert' : 'status'}
      aria-live={item.level === 'err' ? 'assertive' : 'polite'}
    >
      <div className="ma-toast__badge" aria-hidden="true">
        {renderToastIcon(item.level)}
      </div>
      <div className="ma-toast__content">
        <div className="ma-toast__title">{item.title}</div>
        {item.body && <div className="ma-toast__body">{item.body}</div>}
      </div>
      {onDismiss && (
        <button
          type="button"
          className="ma-toast__close"
          aria-label="关闭通知"
          onClick={() => onDismiss(item.id)}
        >
          <X size={14} />
        </button>
      )}
    </div>
  );
}

export interface ToastStackProps {
  items: readonly ToastItem[];
  onDismiss?: (id: string) => void;
  /** 为 true 时内联展示且不绑定自动定时与全局 Esc（供组件样例页使用）。 */
  inline?: boolean;
  className?: string;
}

/**
 * 右上角通知堆叠：
 * - 成功（ok）通知默认 3 秒后自动消失
 * - 警告（warn）与错误（err）通知常驻
 * - 按 Esc 关闭当前最新一条通知
 */
export function ToastStack({
  items,
  onDismiss,
  inline = false,
  className,
}: ToastStackProps) {
  useEffect(() => {
    if (inline || !onDismiss || items.length === 0) {
      return;
    }
    const timers: number[] = [];
    for (const item of items) {
      const duration =
        item.durationMs !== undefined
          ? item.durationMs
          : item.level === 'ok'
            ? 3000
            : 0;
      if (duration > 0) {
        const timer = window.setTimeout(() => {
          onDismiss(item.id);
        }, duration);
        timers.push(timer);
      }
    }
    return () => {
      for (const timer of timers) {
        window.clearTimeout(timer);
      }
    };
  }, [items, inline, onDismiss]);

  useEffect(() => {
    if (inline || !onDismiss || items.length === 0) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      const last = items[items.length - 1];
      if (last) {
        onDismiss(last.id);
      }
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => {
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [items, inline, onDismiss]);

  if (items.length === 0) {
    return null;
  }

  const classes = [
    'ma-toast-stack',
    inline ? 'ma-toast-stack--inline' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <div className={classes}>
      {items.map((item) => (
        <Toast key={item.id} item={item} onDismiss={onDismiss} />
      ))}
    </div>
  );
}
