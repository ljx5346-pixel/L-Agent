/**
 * 定时任务界面的锚定下拉菜单。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/TaskMenu.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。保留原版的键盘约定：
 * Tab 确认当前行、Shift+Tab 与 Escape 关闭并把焦点还给触发器、方向键在行间移动，
 * 头部搜索框的 Home/End 仍归输入框所有。
 */
import { useCallback, useEffect, useId, useRef, useState } from 'react';
import type { CSSProperties, ReactNode, RefObject } from 'react';
import { createPortal } from 'react-dom';
import { Check, ChevronDown } from '../../components';

/** 可选择的菜单行。 */
export interface MenuItem {
  /** 激活时回传给 `onSelect` 的标识。 */
  id: string;
  label: ReactNode;
  /** 不可激活，也不进入方向键遍历。 */
  disabled?: boolean;
  /** 行首图标。 */
  icon?: ReactNode;
  /** 破坏性操作：错误色文本与图标。 */
  danger?: boolean;
}

/** 分组之间的分隔线，不可选择。 */
export interface MenuSeparator {
  type: 'separator';
  id: string;
}

/** 分组标题，不可交互。 */
export interface MenuLabel {
  type: 'label';
  id: string;
  text: string;
}

export type MenuEntry = MenuItem | MenuSeparator | MenuLabel;

export interface TaskMenuProps {
  /** 是否展开，由使用方控制。 */
  open: boolean;
  /** 触发元素，就地渲染。 */
  anchor: ReactNode;
  items?: readonly MenuEntry[];
  /** 标记为选中的行。 */
  selectedId?: string | undefined;
  onSelect: (id: string) => void;
  /** 点击外部、按 Escape 或焦点移入 iframe 时关闭。 */
  onClose: () => void;
  align?: 'start' | 'end';
  /** 把列表渲染到 document.body，并用 CSS 锚点定位。 */
  portal?: boolean;
  /** 固定在可滚动行上方的使用方内容，例如时区搜索框。 */
  header?: ReactNode;
  className?: string | undefined;
  listClassName?: string | undefined;
  /** 列表挂载后是否把焦点移到首行（打开创建方式菜单时使用）。 */
  autoFocus?: boolean;
}

function isSeparator(entry: MenuEntry): entry is MenuSeparator {
  return 'type' in entry && entry.type === 'separator';
}

function isLabel(entry: MenuEntry): entry is MenuLabel {
  return 'type' in entry && entry.type === 'label';
}

/** 指针按下时是否落在给定容器之外。 */
function useDismissOnOutsidePointer(
  rootRef: RefObject<HTMLElement | null>,
  open: boolean,
  onDismiss: () => void,
  listRef: RefObject<HTMLElement | null>,
): void {
  useEffect(() => {
    if (!open) {
      return undefined;
    }
    const onPointerDown = (event: PointerEvent): void => {
      const target = event.target as Node | null;
      if (target === null) {
        return;
      }
      if (rootRef.current?.contains(target) === true || listRef.current?.contains(target) === true) {
        return;
      }
      onDismiss();
    };
    document.addEventListener('pointerdown', onPointerDown, true);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true);
    };
  }, [open, onDismiss, rootRef, listRef]);
}

/**
 * 渲染一个锚定下拉菜单。
 * @param props - 开关、触发元素、行定义与关闭回调。
 * @returns 带条件列表的锚点容器。
 */
export function TaskMenu({
  open,
  anchor,
  items = [],
  selectedId,
  onSelect,
  onClose,
  align = 'start',
  portal = false,
  header,
  className,
  listClassName,
  autoFocus = false,
}: TaskMenuProps) {
  const id = useId();
  const anchorName = `--ma-schedule-menu-${id.replace(/:/g, '')}`;
  const rootRef = useRef<HTMLSpanElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const [portalPosition, setPortalPosition] = useState<{ top: number; left: number } | null>(null);
  /** 方向键遍历最后停留的行，焦点离开行时作为续点。 */
  const walkIndex = useRef<number | null>(null);
  /** 本次展开是否已把键盘交给列表。 */
  const handedOver = useRef(false);
  const openRef = useRef(open);
  openRef.current = open;
  const closeRef = useRef(onClose);
  closeRef.current = onClose;
  const dismiss = useCallback(() => { closeRef.current(); }, []);

  useDismissOnOutsidePointer(rootRef, open, dismiss, listRef);

  // 弹出列表用固定定位：锚点用 CSS 锚点定位会在浏览器不支持时落到视口角落，
  // 这里直接读取触发器矩形与面板尺寸换算位置，必要时向上翻转并夹在视口内。
  useEffect(() => {
    if (!open || !portal) {
      setPortalPosition(null);
      return undefined;
    }
    const place = (): void => {
      const anchor = rootRef.current?.querySelector<HTMLElement>('button');
      const list = listRef.current;
      if (anchor === null || anchor === undefined || list === null) {
        return;
      }
      const rect = anchor.getBoundingClientRect();
      const width = list.offsetWidth;
      const height = list.offsetHeight;
      const margin = 12;
      const gap = 4;
      const maxLeft = Math.max(margin, window.innerWidth - width - margin);
      const left = align === 'end'
        ? Math.min(Math.max(rect.right - width, margin), maxLeft)
        : Math.min(Math.max(rect.left, margin), maxLeft);
      const below = rect.bottom + gap;
      const above = rect.top - gap - height;
      const fitsBelow = below + height <= window.innerHeight - margin;
      const top = fitsBelow || above < margin
        ? Math.min(below, Math.max(margin, window.innerHeight - height - margin))
        : above;
      setPortalPosition({ top, left });
    };
    place();
    window.addEventListener('resize', place);
    window.addEventListener('scroll', place, true);
    return () => {
      window.removeEventListener('resize', place);
      window.removeEventListener('scroll', place, true);
    };
  }, [open, portal, align]);

  /** 把键盘还给锚点里第一个可用按钮，避免焦点落到页面 body。 */
  const refocusAnchor = useCallback((): void => {
    rootRef.current?.querySelector<HTMLButtonElement>('button:not(:disabled)')?.focus();
  }, []);

  /**
   * 选择后的焦点归位：仅当焦点仍留在关闭中的列表上、或已落到 body 时才处理；
   * 使用方自己移动了焦点的情况不受干扰。
   */
  const refocusAfterSelection = (): void => {
    queueMicrotask(() => {
      if (openRef.current) {
        return;
      }
      const active = document.activeElement;
      if (active === null || active === document.body || listRef.current?.contains(active) === true) {
        refocusAnchor();
      }
    });
  };

  useEffect(() => {
    if (!open) {
      handedOver.current = false;
      return undefined;
    }
    if (handedOver.current) {
      return undefined;
    }
    const list = listRef.current;
    if (list === null) {
      return undefined;
    }
    const field = list.querySelector<HTMLElement>('[data-menu-field]');
    if (field !== null) {
      handedOver.current = true;
      field.focus();
      return undefined;
    }
    if (autoFocus) {
      const row = list.querySelector<HTMLButtonElement>('button:not(:disabled)');
      if (row !== null) {
        handedOver.current = true;
        row.focus();
        walkIndex.current = 0;
      }
    }
    return undefined;
  }, [open, autoFocus]);

  useEffect(() => {
    if (!open) {
      walkIndex.current = null;
      return undefined;
    }
    const onKeyDown = (event: KeyboardEvent): void => {
      if (event.defaultPrevented) {
        return;
      }
      const focused = document.activeElement;
      const insideList = listRef.current?.contains(focused) === true;
      const anchored = rootRef.current?.contains(focused) === true || insideList;
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        dismiss();
        if (anchored) {
          refocusAnchor();
        }
        return;
      }
      if (event.key === 'Tab') {
        const list = listRef.current;
        if (list === null || !anchored) {
          return;
        }
        if (event.shiftKey) {
          event.preventDefault();
          dismiss();
          refocusAnchor();
          return;
        }
        if (insideList) {
          if (focused instanceof Element && focused.getAttribute('role') === 'menuitem') {
            event.preventDefault();
            (focused as HTMLElement).click();
          }
          return;
        }
        const row = list.querySelector<HTMLButtonElement>('button:not(:disabled)');
        if (row === null) {
          return;
        }
        event.preventDefault();
        row.focus();
        walkIndex.current = 0;
        return;
      }
      if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
        return;
      }
      // 头部搜索框拥有文本导航键；方向键仍可进入结果列表，Home/End 继续移动光标。
      if (event.target instanceof HTMLInputElement && (event.key === 'Home' || event.key === 'End')) {
        return;
      }
      const list = listRef.current;
      if (list === null || !anchored) {
        return;
      }
      const buttons = Array.from(list.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'));
      if (buttons.length === 0) {
        return;
      }
      const index = buttons.indexOf(focused as HTMLButtonElement);
      const from = index >= 0 ? index : walkIndex.current;
      const next = event.key === 'Home'
        ? 0
        : event.key === 'End'
          ? buttons.length - 1
          : from === null
            ? (event.key === 'ArrowDown' ? 0 : buttons.length - 1)
            : (from + (event.key === 'ArrowDown' ? 1 : -1) + buttons.length) % buttons.length;
      event.preventDefault();
      walkIndex.current = next;
      buttons[next]?.focus();
    };
    // 跨域 iframe 内的 pointerdown 不会到达本文档，只表现为窗口失焦；仅该情形关闭菜单。
    const onWindowBlur = (): void => {
      if (document.activeElement instanceof HTMLIFrameElement) {
        dismiss();
      }
    };
    document.addEventListener('keydown', onKeyDown, true);
    window.addEventListener('blur', onWindowBlur);
    return () => {
      document.removeEventListener('keydown', onKeyDown, true);
      window.removeEventListener('blur', onWindowBlur);
    };
  }, [open, dismiss, refocusAnchor]);

  const renderEntry = (entry: MenuEntry): ReactNode => {
    if (isSeparator(entry)) {
      return <div key={entry.id} className="ma-schedule-menu__separator" role="separator" />;
    }
    if (isLabel(entry)) {
      return <div key={entry.id} className="ma-schedule-menu__label" role="presentation">{entry.text}</div>;
    }
    const selected = entry.id === selectedId;
    return (
      <div key={entry.id} className="ma-schedule-menu__item-wrap">
        <button
          type="button"
          role="menuitem"
          className={[
            'ma-schedule-menu__item',
            selected ? 'ma-schedule-menu__item--selected' : '',
            entry.danger === true ? 'ma-schedule-menu__item--danger' : '',
          ].filter(Boolean).join(' ')}
          disabled={entry.disabled}
          onClick={() => { onSelect(entry.id); }}
        >
          {entry.icon !== undefined && <span className="ma-schedule-menu__item-icon">{entry.icon}</span>}
          <span className="ma-schedule-menu__item-label">{entry.label}</span>
          {selected && <Check size={14} className="ma-schedule-menu__check" />}
        </button>
      </div>
    );
  };

  const list = open
    ? (
      <div
        ref={listRef}
        className={[
          'ma-schedule-menu__list',
          listClassName ?? '',
          portal ? 'ma-schedule-menu__list--portal' : '',
          align === 'end' ? 'ma-schedule-menu__list--end' : '',
        ].filter(Boolean).join(' ')}
        style={portal
          ? {
            position: 'fixed',
            top: portalPosition?.top ?? 0,
            left: portalPosition?.left ?? 0,
            visibility: portalPosition === null ? 'hidden' : undefined,
          }
          : undefined}
        role="menu"
        // React 的合成事件会穿过 portal 冒泡，这里阻断，避免行点击再次触发上层锚点处理。
        onClick={(event) => {
          event.stopPropagation();
          const row = event.target instanceof Element ? event.target.closest('button[role="menuitem"]') : null;
          if (row !== null) {
            refocusAfterSelection();
          }
        }}
      >
        {header !== undefined && <div className="ma-schedule-menu__header" role="presentation">{header}</div>}
        <div className="ma-schedule-menu__viewport" role="presentation">
          {items.map(renderEntry)}
        </div>
      </div>
    )
    : null;

  return (
    <span ref={rootRef} style={{ anchorName } as CSSProperties} className={['ma-schedule-menu', className].filter(Boolean).join(' ')}>
      {anchor}
      {portal && list !== null ? createPortal(list, document.body) : list}
    </span>
  );
}

/**
 * 下拉选择触发器：以按钮形式展示当前值，点击展开菜单。
 * @param props - 标签、当前值、选项与变更回调。
 * @returns 规则行使用的一体化选择控件。
 */
export function SelectTrigger({
  label,
  value,
  current,
  disabled,
  expanded,
  onClick,
}: {
  readonly label: string;
  readonly value: string;
  readonly current: string;
  readonly disabled: boolean;
  readonly expanded: boolean;
  readonly onClick: () => void;
}) {
  return (
    <button
      type="button"
      className="ma-schedule-rule-value"
      disabled={disabled}
      data-value={value}
      aria-haspopup="menu"
      aria-expanded={expanded}
      onClick={onClick}
    >
      <span className="ma-schedule-rule-label">{label}</span>{' '}
      <span className="ma-schedule-rule-value-face">
        <span className="ma-schedule-rule-current">{current}</span>
        <ChevronDown size={14} />
      </span>
    </button>
  );
}
