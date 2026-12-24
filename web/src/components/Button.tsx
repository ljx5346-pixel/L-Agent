import type { ButtonHTMLAttributes, ReactNode } from 'react';
import { Loader2 } from './Icons';

export type ButtonVariant = 'primary' | 'secondary' | 'danger' | 'danger-outline';
export type ButtonSize = 'md' | 'sm';

export interface ButtonProps extends ButtonHTMLAttributes<HTMLButtonElement> {
  variant?: ButtonVariant;
  size?: ButtonSize;
  /** 按钮前置图标。 */
  icon?: ReactNode;
  /** 加载状态：自动禁用并展示旋转加载指示器。 */
  loading?: boolean;
  /** 强制展示焦点视觉态（用于键盘导航同步或组件样例页）。 */
  focused?: boolean;
  /** 强制展示按下视觉态（用于组件样例页）。 */
  pressed?: boolean;
  children: ReactNode;
}

export function Button({
  variant = 'secondary',
  size = 'md',
  icon,
  loading = false,
  focused = false,
  pressed = false,
  disabled = false,
  type = 'button',
  className,
  children,
  ...rest
}: ButtonProps) {
  const isDisabled = disabled || loading;

  const classes = [
    'ma-btn',
    `ma-btn--${variant}`,
    size === 'sm' ? 'ma-btn--sm' : '',
    focused ? 'ma-btn--focused' : '',
    pressed ? 'ma-btn--pressed' : '',
    loading ? 'ma-btn--loading' : '',
    isDisabled ? 'ma-btn--disabled' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <button
      type={type}
      disabled={isDisabled}
      aria-busy={loading || undefined}
      className={classes}
      {...rest}
    >
      {loading ? (
        <span className="ma-btn__icon" aria-hidden="true">
          <Loader2 size={size === 'sm' ? 12 : 14} />
        </span>
      ) : (
        icon !== undefined && (
          <span className="ma-btn__icon" aria-hidden="true">
            {icon}
          </span>
        )
      )}
      <span>{children}</span>
    </button>
  );
}
