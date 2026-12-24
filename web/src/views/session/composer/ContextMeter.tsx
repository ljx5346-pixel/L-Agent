import { useEffect, useId, useRef, useState } from 'react';
import './ContextMeter.css';

/** 上下文占用计量器入参：当前上下文估算 Token 与当前模型上下文窗口上限。 */
export interface ContextMeterProps {
  inputTokens: number;
  outputTokens: number;
  /** 当前模型上下文窗口上限；不大于 0 时退化为简洁 Token 计数胶囊。 */
  contextWindow?: number;
}

const RADIUS = 5.5;
const CIRCUMFERENCE = 2 * Math.PI * RADIUS;

function formatTokens(value: number): string {
  if (!Number.isFinite(value) || value <= 0) {
    return '0';
  }
  if (value < 1_000) {
    return String(Math.round(value));
  }
  const scaled = (candidate: number): string =>
    candidate >= 100 ? String(Math.round(candidate)) : String(Math.round(candidate * 10) / 10);
  if (value < 1_000_000) {
    return `${scaled(value / 1_000)}K`;
  }
  return `${scaled(value / 1_000_000)}M`;
}

/**
 * DSH 风格上下文占用计量：有窗口上限时显示环形进度与占比，点击弹出输入/输出 Token 明细；
 * 无窗口上限（或模型未上报）时显示简洁的 Token 计数胶囊。
 */
export function ContextMeter({ inputTokens, outputTokens, contextWindow = 0 }: ContextMeterProps) {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const panelId = useId();
  const used = Math.max(0, inputTokens) + Math.max(0, outputTokens);
  const hasWindow = contextWindow > 0;
  const percent = hasWindow ? Math.min(100, Math.round((used / contextWindow) * 1000) / 10) : 0;
  const inputLabel = Math.max(0, inputTokens).toLocaleString('zh-CN');
  const outputLabel = Math.max(0, outputTokens).toLocaleString('zh-CN');

  useEffect(() => {
    if (!open) {
      return;
    }
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target as Node | null;
      if (target === null || rootRef.current?.contains(target) === true) {
        return;
      }
      setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setOpen(false);
      }
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open]);

  const ariaLabel = hasWindow
    ? `上下文约占 ${percent}%，输入 ${inputLabel}，输出 ${outputLabel}`
    : `Token 用量：输入 ${inputLabel}，输出 ${outputLabel}`;

  return (
    <div className="ma-context" ref={rootRef}>
      {hasWindow ? (
        <button
          type="button"
          className="ma-context__trigger"
          aria-label={ariaLabel}
          title={`${ariaLabel} · 点击查看明细`}
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((prev) => !prev)}
        >
          <svg className="ma-context__ring" viewBox="0 0 14 14" width="14" height="14" aria-hidden="true">
            <circle className="ma-context__track" cx="7" cy="7" r={RADIUS} />
            <circle
              className="ma-context__fill"
              cx="7"
              cy="7"
              r={RADIUS}
              strokeDasharray={`${(CIRCUMFERENCE * percent) / 100} ${CIRCUMFERENCE}`}
              transform="rotate(-90 7 7)"
            />
          </svg>
          <span>{percent}%</span>
        </button>
      ) : (
        <button
          type="button"
          className="ma-context__pill"
          aria-label={ariaLabel}
          title={ariaLabel}
          aria-haspopup="dialog"
          aria-expanded={open}
          aria-controls={panelId}
          onClick={() => setOpen((prev) => !prev)}
        >
          <span>输入 {formatTokens(Math.max(0, inputTokens))}</span>
          <span>输出 {formatTokens(Math.max(0, outputTokens))}</span>
        </button>
      )}
      {open && (
        <div id={panelId} className="ma-context__panel" role="dialog" aria-label="Token 用量">
          <div className="ma-context__head">
            <span className="ma-context__headline">{hasWindow ? '上下文约占' : '当前上下文估算'}</span>
            {hasWindow && <span className="ma-context__percent">{percent}%</span>}
            {hasWindow && (
              <span className="ma-context__figures">
                {formatTokens(used)} / {formatTokens(contextWindow)}
              </span>
            )}
          </div>
          {hasWindow && (
            <div
              className="ma-context__bar"
              role="progressbar"
              aria-label="上下文占用进度"
              aria-valuemin={0}
              aria-valuemax={100}
              aria-valuenow={percent}
            >
              <div className="ma-context__bar-fill" style={{ width: `${percent}%` }} />
            </div>
          )}
          <dl className="ma-context__rows">
            <div className="ma-context__row">
              <dt>输入</dt>
              <dd>{inputLabel}</dd>
            </div>
            <div className="ma-context__row">
              <dt>输出</dt>
              <dd>{outputLabel}</dd>
            </div>
          </dl>
        </div>
      )}
    </div>
  );
}
