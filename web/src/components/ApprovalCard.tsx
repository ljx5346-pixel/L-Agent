import { useEffect } from 'react';
import {
  APPROVAL_ALLOW,
  APPROVAL_ALWAYS,
  APPROVAL_DENY,
  type ApprovalDecision,
} from '../api/types';
import { Button } from './Button';
import { AlertTriangle, Check, Key, X } from './Icons';
import { Tag } from './Tag';

export interface ApprovalCardProps {
  /** 请求审批的工具名称，显示于标题行。 */
  tool: string;
  /** 所属切片或模式标签，为空时仅显示工具名。 */
  slice?: string;
  /** 参数摘要；command 为空时作为命令块正文。 */
  summary?: string;
  /** shell 类工具的原始命令，展示在 inset 底命令块中。 */
  command?: string;
  /** 焦点态：切换为柔和强调焦点环。 */
  focused?: boolean;
  /** 禁用三按钮（例如已提交裁决后）。 */
  disabled?: boolean;
  /** 启用 Y / A / N 快捷键直接响应审批。 */
  enableHotkeys?: boolean;
  onDecision?: (decision: ApprovalDecision) => void;
  className?: string;
}

/**
 * 现代桌面审批卡片：
 * 柔和警示边框与 warn-soft 标题栏、圆角 inset 命令块、
 * 直观分层的「Y 允许」（主要）/「A 总是允许」（次要）/「N 拒绝」（危险描边）三按钮。
 */
export function ApprovalCard({
  tool,
  slice,
  summary,
  command,
  focused = false,
  disabled = false,
  enableHotkeys = false,
  onDecision,
  className,
}: ApprovalCardProps) {
  useEffect(() => {
    if (!enableHotkeys || disabled || !onDecision) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.ctrlKey || event.metaKey || event.altKey) {
        return;
      }
      const target = event.target as HTMLElement | null;
      const tag = target?.tagName;
      if (tag === 'INPUT' || tag === 'TEXTAREA' || target?.isContentEditable) {
        return;
      }
      const key = event.key.toLowerCase();
      if (key === 'y') {
        event.preventDefault();
        onDecision(APPROVAL_ALLOW);
      } else if (key === 'a') {
        event.preventDefault();
        onDecision(APPROVAL_ALWAYS);
      } else if (key === 'n') {
        event.preventDefault();
        onDecision(APPROVAL_DENY);
      }
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => {
      window.removeEventListener('keydown', handleKeyDown);
    };
  }, [enableHotkeys, disabled, onDecision]);

  const classes = [
    'ma-approval',
    focused ? 'ma-approval--focused' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  const displayCommand = command?.trim() || summary?.trim() || '（无参数）';
  const showSummary = Boolean(summary?.trim() && command?.trim());

  return (
    <section className={classes} aria-label={`工具审批：${tool}`}>
      <header className="ma-approval__header">
        <span className="ma-approval__title">
          <AlertTriangle size={15} className="ma-approval__icon" />
          <span>{tool}</span>
          {slice && <span className="ma-approval__slice">· {slice}</span>}
        </span>
        <Tag variant="warn">待审批</Tag>
      </header>
      <div className="ma-approval__body">
        {showSummary && <div className="ma-approval__summary">{summary}</div>}
        <pre className="ma-approval__command">{displayCommand}</pre>
      </div>
      <div className="ma-approval__actions">
        <Button
          variant="primary"
          icon={<Check size={14} />}
          disabled={disabled}
          onClick={() => onDecision?.(APPROVAL_ALLOW)}
        >
          Y 允许
        </Button>
        <Button
          variant="secondary"
          icon={<Key size={14} />}
          disabled={disabled}
          onClick={() => onDecision?.(APPROVAL_ALWAYS)}
        >
          A 总是允许
        </Button>
        <Button
          variant="danger-outline"
          icon={<X size={14} />}
          disabled={disabled}
          onClick={() => onDecision?.(APPROVAL_DENY)}
        >
          N 拒绝
        </Button>
      </div>
    </section>
  );
}
