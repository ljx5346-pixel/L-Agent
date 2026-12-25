import { useCallback, useEffect, useId, useState } from 'react';
import { createPortal } from 'react-dom';
import { Info } from 'lucide-react';

const TIP_WIDTH = 280;
const MARGIN = 8;

interface Position {
  left: number;
  top?: number;
  bottom?: number;
}

/**
 * 说明图标：把解释性文字收进悬停 / 聚焦提示。
 * 气泡挂到 body 并用固定定位，避免被弹窗与滚动容器裁切。
 */
export function InfoTip({ text, label = '说明' }: { text: string; label?: string }) {
  const id = useId();
  const [position, setPosition] = useState<Position | null>(null);

  const show = useCallback((anchor: HTMLElement) => {
    const rect = anchor.getBoundingClientRect();
    const left = Math.max(
      MARGIN,
      Math.min(rect.left + rect.width / 2 - TIP_WIDTH / 2, window.innerWidth - TIP_WIDTH - MARGIN),
    );
    setPosition(
      rect.bottom > window.innerHeight * 0.65
        ? { left, bottom: window.innerHeight - rect.top + 6 }
        : { left, top: rect.bottom + 6 },
    );
  }, []);
  const hide = useCallback(() => setPosition(null), []);

  useEffect(() => {
    if (position === null) return;
    window.addEventListener('scroll', hide, true);
    window.addEventListener('resize', hide);
    return () => {
      window.removeEventListener('scroll', hide, true);
      window.removeEventListener('resize', hide);
    };
  }, [position, hide]);

  return (
    <>
      <button
        type="button"
        className="ma-infotip"
        aria-label={label}
        aria-describedby={id}
        onMouseEnter={(event) => show(event.currentTarget)}
        onMouseLeave={hide}
        onFocus={(event) => show(event.currentTarget)}
        onBlur={hide}
        onClick={(event) => show(event.currentTarget)}
      >
        <Info size={13} aria-hidden="true" />
      </button>
      <span id={id} hidden>{text}</span>
      {position !== null && createPortal(
        <div role="tooltip" className="ma-infotip__bubble" style={{ ...position, width: TIP_WIDTH }}>
          {text}
        </div>,
        document.body,
      )}
    </>
  );
}
