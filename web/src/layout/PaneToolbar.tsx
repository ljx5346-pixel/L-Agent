import { createContext, useContext, useState, type ReactNode } from 'react';
import { createPortal } from 'react-dom';
import { Dock, ExternalLink } from '../components';

const ToolbarHost = createContext<HTMLDivElement | null>(null);
const RegisterHost = createContext<((node: HTMLDivElement | null) => void) | null>(null);

/** 每组独立挂载操作栏，避免分屏间串用按钮。 */
export function ToolbarScope({ children }: { children: ReactNode }) {
  const [host, setHost] = useState<HTMLDivElement | null>(null);
  return (
    <RegisterHost.Provider value={setHost}>
      <ToolbarHost.Provider value={host}>{children}</ToolbarHost.Provider>
    </RegisterHost.Provider>
  );
}

export function ToolbarSlot() {
  return <div className="ma-dock-tools" ref={useContext(RegisterHost)} />;
}

export function PaneToolbar({ children }: { children: ReactNode }) {
  const host = useContext(ToolbarHost);
  return host ? createPortal(children, host) : children;
}

// 后台终端仍需接收输出，但不能将按钮投到当前标签栏。
export function PaneTools({ active, children }: { active: boolean; children: ReactNode }) {
  const host = useContext(ToolbarHost);
  return <ToolbarHost.Provider value={active ? host : null}>{children}</ToolbarHost.Provider>;
}

export interface PanePopoutButtonsProps {
  /** 宿主支持独立窗口且当前窗格类型已开放独立窗口；不支持时不渲染入口。 */
  popoutAvailable: boolean;
  /** 当前窗格已移至独立窗口，等待子窗就绪或已转移；转移期间禁止重复发起。 */
  popoutPending: boolean;
  /** 把当前窗格移至独立窗口（副屏）；未提供时只显示停靠入口。 */
  onMoveToPopout?: () => void;
  /** 把窗格重新停靠回来源位置；未提供时该按钮不可用。 */
  onRedock?: () => void;
  /** 是否存在可回停的来源位置。 */
  canRedock?: boolean;
  /** 是否渲染“重新停靠”按钮；浮动窗口已有同名入口时由调用方关掉避免重复。 */
  showRedock?: boolean;
}

/**
 * 窗格标题栏上的跨屏动作：明确提供“移至独立窗口”与“重新停靠”两个入口，
 * 停靠标签与浮动窗口标题栏共用同一组按钮，行为一致。
 */
export function PanePopoutButtons({
  popoutAvailable,
  popoutPending,
  onMoveToPopout,
  onRedock,
  canRedock = false,
  showRedock = true,
}: PanePopoutButtonsProps) {
  if (!popoutAvailable && !(showRedock && canRedock)) {
    return null;
  }
  return (
    <>
      {popoutAvailable && onMoveToPopout && (
        <button
          type="button"
          className="ma-dock-icon-btn"
          aria-label="移至独立窗口"
          title="移至独立窗口（副屏）"
          disabled={popoutPending}
          onClick={(event) => {
            event.stopPropagation();
            onMoveToPopout();
          }}
        >
          <ExternalLink size={14} aria-hidden="true" />
        </button>
      )}
      {showRedock && (
        <button
          type="button"
          className="ma-dock-icon-btn"
          aria-label="重新停靠"
          title={canRedock ? '重新停靠回原位置' : '当前已在原停靠位置'}
          disabled={!canRedock || !onRedock}
          onClick={(event) => {
            event.stopPropagation();
            onRedock?.();
          }}
        >
          <Dock size={14} aria-hidden="true" />
        </button>
      )}
    </>
  );
}
