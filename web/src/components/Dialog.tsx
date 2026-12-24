import { useEffect, type ReactNode } from 'react';
import { Button, type ButtonVariant } from './Button';
import { X } from './Icons';

export interface DialogProps {
  open: boolean;
  title: ReactNode;
  children: ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  confirmVariant?: Extract<ButtonVariant, 'primary' | 'danger'>;
  confirmDisabled?: boolean;
  /** 为 true 时以内联方式渲染（含 scrim 遮罩底），供组件样例页静态预览。 */
  inline?: boolean;
  onConfirm?: () => void;
  onCancel?: () => void;
  className?: string;
}

export function Dialog({
  open,
  title,
  children,
  confirmLabel = '确认',
  cancelLabel = '取消',
  confirmVariant = 'primary',
  confirmDisabled = false,
  inline = false,
  onConfirm,
  onCancel,
  className,
}: DialogProps) {
  useEffect(() => {
    if (!open || inline) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onCancel?.();
      } else if (event.key === 'Enter' && !confirmDisabled && onConfirm) {
        const target = event.target as HTMLElement | null;
        const tag = target?.tagName;
        if (tag === 'TEXTAREA' || tag === 'BUTTON') {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        onConfirm();
      }
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [open, inline, confirmDisabled, onCancel, onConfirm]);

  if (!open) {
    return null;
  }

  const scrimClasses = ['ma-scrim', inline ? 'ma-scrim--inline' : '', className]
    .filter(Boolean)
    .join(' ');

  return (
    <div
      className={scrimClasses}
      role={inline ? undefined : 'presentation'}
      onClick={
        !inline
          ? (event) => {
              if (event.target === event.currentTarget) {
                onCancel?.();
              }
            }
          : undefined
      }
    >
      <div
        className="ma-dialog"
        role="dialog"
        aria-modal={inline ? undefined : true}
      >
        <header className="ma-dialog__header">
          <h3 className="ma-dialog__title">{title}</h3>
          <button
            type="button"
            className="ma-dialog__close"
            aria-label="关闭"
            onClick={onCancel}
          >
            <X size={15} />
          </button>
        </header>
        <div className="ma-dialog__body">{children}</div>
        <footer className="ma-dialog__footer">
          <Button variant="secondary" onClick={onCancel}>
            <span>{cancelLabel}</span>
          </Button>
          <Button
            variant={confirmVariant}
            disabled={confirmDisabled}
            onClick={onConfirm}
          >
            <span>{confirmLabel}</span>
          </Button>
        </footer>
      </div>
    </div>
  );
}
