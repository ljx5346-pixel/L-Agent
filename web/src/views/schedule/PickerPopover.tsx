/**
 * 时间选择器共用的浮层外壳：锚定在触发器下方，点击外部即关闭。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/PickerPopover.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。原版用 CSS 锚点定位与 position-try 回退；
 * 本项目改为按触发器矩形计算固定定位，避免依赖较新的 CSS 锚点特性。
 */
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import type { ReactNode, RefObject } from 'react';
import { createPortal } from 'react-dom';

export interface PickerPopoverProps {
  /** 是否挂载面板。 */
  readonly open: boolean;
  /** 触发按钮；点击它不算外部点击。 */
  readonly anchorRef: RefObject<HTMLElement | null>;
  /** 面板的无障碍名称，由行标签给出。 */
  readonly label: string;
  /** 面板布局类名。 */
  readonly className: string;
  readonly onClose: () => void;
  readonly children: ReactNode;
}

/** 面板与视口边缘保留的最小间距。 */
const VIEWPORT_MARGIN = 12;

/** 面板与触发器之间的间距。 */
const ANCHOR_GAP = 4;

/**
 * 把面板渲染到 document.body，固定定位在触发器下方，必要时翻转到上方或向内收。
 * @param props - 开关、触发器、面板名称与布局类、关闭回调与内容。
 * @returns 展开时的面板，关闭时为 null。
 */
export function PickerPopover({ open, anchorRef, label, className, onClose, children }: PickerPopoverProps): ReactNode {
  const panelRef = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState<{ top: number; left: number } | null>(null);

  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const onPointerDown = (event: PointerEvent): void => {
      const target = event.target as Node | null;
      if (target === null) {
        return;
      }
      if (panelRef.current?.contains(target) === true || anchorRef.current?.contains(target) === true) {
        return;
      }
      onClose();
    };
    document.addEventListener('pointerdown', onPointerDown, true);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true);
    };
  }, [open, onClose, anchorRef]);

  useLayoutEffect(() => {
    if (!open) {
      setPosition(null);
      return undefined;
    }
    const place = (): void => {
      const anchor = anchorRef.current;
      const panel = panelRef.current;
      if (anchor === null || panel === null) {
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const width = panel.offsetWidth;
      const height = panel.offsetHeight;
      const maxLeft = Math.max(VIEWPORT_MARGIN, window.innerWidth - width - VIEWPORT_MARGIN);
      const left = Math.min(Math.max(rect.left, VIEWPORT_MARGIN), maxLeft);
      const below = rect.bottom + ANCHOR_GAP;
      const above = rect.top - ANCHOR_GAP - height;
      const fitsBelow = below + height <= window.innerHeight - VIEWPORT_MARGIN;
      const top = fitsBelow || above < VIEWPORT_MARGIN
        ? Math.min(below, Math.max(VIEWPORT_MARGIN, window.innerHeight - height - VIEWPORT_MARGIN))
        : above;
      setPosition({ top, left });
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, anchorRef]);

  if (!open) {
    return null;
  }

  return createPortal(
    <div
      ref={panelRef}
      className={['ma-schedule-picker', className].filter(Boolean).join(' ')}
      style={{
        position: 'fixed',
        top: position?.top ?? 0,
        left: position?.left ?? 0,
        visibility: position === null ? 'hidden' : undefined,
      }}
      // 打开选择器的行已声明 aria-haspopup="dialog"，面板就是它宣告的对话框。
      role="dialog"
      aria-label={label}
      // 面板内的点击属于选择器本身：React 的 portal 事件会穿过 React 树冒泡。
      onClick={(event) => { event.stopPropagation(); }}
    >
      {children}
    </div>,
    document.body,
  );
}
