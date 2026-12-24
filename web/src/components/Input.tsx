import { useId, type InputHTMLAttributes, type ReactNode } from 'react';

export interface InputProps extends InputHTMLAttributes<HTMLInputElement> {
  /** 左侧标签文案。 */
  label?: string;
  /** 输入框前置图标（如搜索图标）。 */
  icon?: ReactNode;
  /** 错误说明；非空时切换为 err 线框、errBg 底并在下方展示错误行。 */
  error?: string;
  /** 强制展示焦点态（用于组件样例页）。 */
  focused?: boolean;
  labelWidth?: number | string;
}

export function Input({
  label,
  icon,
  error,
  focused = false,
  labelWidth,
  id,
  className,
  ...rest
}: InputProps) {
  const generatedId = useId();
  const inputId = id ?? generatedId;
  const errorId = `${inputId}-error`;
  const hasError = Boolean(error);

  const boxClasses = [
    'ma-input-box',
    icon !== undefined ? 'ma-input-box--with-icon' : '',
    focused ? 'ma-input-box--focused' : '',
    hasError ? 'ma-input-box--error' : '',
    rest.disabled ? 'ma-input-box--disabled' : '',
  ]
    .filter(Boolean)
    .join(' ');

  const inputClasses = [
    'ma-input-control',
    focused ? 'ma-input-control--focused' : '',
    hasError ? 'ma-input-control--error' : '',
  ]
    .filter(Boolean)
    .join(' ');

  const fieldClasses = ['ma-input-field', className].filter(Boolean).join(' ');

  return (
    <div className={fieldClasses}>
      <div className="ma-input-row">
        {label !== undefined && (
          <label
            htmlFor={inputId}
            className="ma-input-label"
            style={labelWidth !== undefined ? { width: labelWidth } : undefined}
          >
            {label}
          </label>
        )}
        <div className={boxClasses}>
          {icon !== undefined && (
            <span className="ma-input-icon" aria-hidden="true">
              {icon}
            </span>
          )}
          <input
            id={inputId}
            className={inputClasses}
            aria-invalid={hasError || undefined}
            aria-describedby={hasError ? errorId : undefined}
            {...rest}
          />
        </div>
      </div>
      {hasError && (
        <div
          id={errorId}
          role="alert"
          className="ma-input-error"
          style={
            labelWidth !== undefined
              ? {
                  marginLeft:
                    typeof labelWidth === 'number'
                      ? `calc(${labelWidth}px + var(--space-2))`
                      : `calc(${labelWidth} + var(--space-2))`,
                }
              : undefined
          }
        >
          {error}
        </div>
      )}
    </div>
  );
}
