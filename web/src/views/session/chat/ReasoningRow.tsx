import { useEffect, useState } from 'react';
import { ChevronDown, ChevronRight, Cpu, Loader2 } from '../../../components';
import { formatDurationLabel } from '../model';
import { AssistantMarkdown } from './AssistantMarkdown';
import './ReasoningRow.css';

export interface ReasoningRowProps {
  text: string;
  /** 流式推理仍在进行时为 true，头部显示运行动画并实时刷新耗时。 */
  running?: boolean;
  durationMs?: number;
  /** 推理开始时间戳（毫秒），运行中用于计算实时耗时。 */
  startedAt?: number;
  /** 非受控模式下的初始展开状态。 */
  defaultOpen?: boolean;
  /** 受控展开状态；传入后由父组件决定展开与收起。 */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  onPreviewImage?: (src: string, alt: string) => void;
  className?: string;
}

/**
 * 思维链折叠行：流式状态动画、实时耗时与字数徽章，展开后以 Markdown 渲染思考内容。
 */
export function ReasoningRow({
  text,
  running = false,
  durationMs = 0,
  startedAt = 0,
  defaultOpen = false,
  open,
  onOpenChange,
  onPreviewImage,
  className,
}: ReasoningRowProps) {
  const [internalOpen, setInternalOpen] = useState(defaultOpen);
  const [now, setNow] = useState(() => Date.now());
  const expanded = open !== undefined ? open : internalOpen;

  useEffect(() => {
    if (!running) {
      return;
    }
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(timer);
  }, [running]);

  const trimmed = text.trim();
  if (trimmed === '') {
    return null;
  }

  const elapsedMs =
    running && startedAt > 0 ? Math.max(durationMs, now - startedAt) : durationMs;
  const durationLabel = elapsedMs >= 1000 ? formatDurationLabel(elapsedMs) : '';
  const toggle = () => {
    const next = !expanded;
    if (open === undefined) {
      setInternalOpen(next);
    }
    onOpenChange?.(next);
  };

  const classes = ['ma-reasoning', expanded ? 'ma-reasoning--open' : '', className]
    .filter(Boolean)
    .join(' ');

  return (
    <section className={classes} data-running={running || undefined}>
      <button
        type="button"
        className="ma-reasoning__header"
        aria-expanded={expanded}
        onClick={toggle}
      >
        <span className="ma-reasoning__icon" aria-hidden="true">
          {running ? <Loader2 size={13} /> : <Cpu size={13} />}
        </span>
        <span className={`ma-reasoning__title${running ? ' ma-reasoning__title--running' : ''}`}>
          {running ? '正在思考…' : '思考'}
        </span>
        {durationLabel && <span className="ma-reasoning__meta">{durationLabel}</span>}
        {!expanded && <span className="ma-reasoning__preview">{trimmed}</span>}
        {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
      </button>
      {expanded && (
        <div className="ma-reasoning__body">
          <AssistantMarkdown text={text} compact onPreviewImage={onPreviewImage} />
        </div>
      )}
    </section>
  );
}
