import {
  useCallback,
  useEffect,
  useImperativeHandle,
  useRef,
  useState,
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
  type Ref,
} from 'react';
import {
  Dock,
  Grid2x2,
  Maximize2,
  Minimize2,
  PictureInPicture2,
  X,
  XCircle,
} from '../components';
import {
  DEFAULT_BOTTOM_RATIO,
  DEFAULT_RIGHT_RATIO,
  MIN_FLOAT_HEIGHT,
  MIN_FLOAT_WIDTH,
  MIN_SPLIT_RATIO,
  activateTabInGroup,
  canRedockPane,
  dockPaneToArea,
  findPaneLocation,
  findPopoutByPaneId,
  focusPane,
  redockPane,
  removeEmptyGroup,
  normalizeRatios,
  setFloatingRect,
  toggleFloatPane,
  toggleMaximizePane,
  updateDockRatio,
  updateSplitRatios,
  type DockArea,
  type DropPlacement,
  type FloatingWindow,
  type LayoutNode,
  type PaneWindow,
  type SplitNode,
  type TabGroupNode,
  type WorkspaceLayoutState,
} from './layoutState';
import { PanePopoutButtons, PaneTools, ToolbarScope, ToolbarSlot } from './PaneToolbar';
import './dock.css';

export interface DockWorkspaceHandle {
  getPaneRects(): Map<string, DOMRect>;
  getWorkspaceSize(): { width: number; height: number };
}

export interface DockWorkspaceProps {
  layout: WorkspaceLayoutState;
  onChange: (updater: (prev: WorkspaceLayoutState) => WorkspaceLayoutState) => void;
  onTerminalMenu: (paneId: string, x: number, y: number) => void;
  onClosePane: (paneId: string) => void;
  renderPane: (pane: PaneWindow, isFocused: boolean) => ReactNode;
  /** 把指定窗格移至宿主管理的独立窗口（副屏）；未提供时不显示该入口。 */
  onMoveToPopout?: (paneId: string) => void;
  /** 把窗格重新停靠回来源位置；已移至独立窗口的先收回子窗。未提供时不显示该入口。 */
  onRedockPane?: (paneId: string) => void;
  /** 独立窗口宿主是否可用；不可用时不显示入口，窗格留在原处可继续操作。 */
  popoutAvailable?: boolean;
  workspaceRef?: Ref<DockWorkspaceHandle>;
}

interface DropPreview {
  area: DockArea;
  groupId?: string;
  placement: DropPlacement;
  left: number;
  top: number;
  width: number;
  height: number;
  label: string;
}

type ResizeEdge = 'n' | 's' | 'e' | 'w' | 'ne' | 'nw' | 'se' | 'sw';

const RESIZE_EDGES: readonly ResizeEdge[] = ['n', 's', 'e', 'w', 'ne', 'nw', 'se', 'sw'];

/** 支持移至独立窗口（副屏）的窗格类型；与后端 popout_windows.go 的 kind 校验、App.tsx 的 moveToPopout 保持一致。 */
const POPOUT_SUPPORTED_KINDS_LIST: readonly PaneWindow['kind'][] = ['design', 'session', 'terminal', 'logs', 'slices', 'automation', 'weixin', 'gallery'];
const POPOUT_SUPPORTED_KINDS: ReadonlySet<PaneWindow['kind']> = new Set(POPOUT_SUPPORTED_KINDS_LIST);

const AREA_LABELS: Record<DockArea, string> = {
  center: '中央停靠区',
  right: '右停靠区',
  bottom: '下停靠区',
};

const PLACEMENT_LABELS: Record<DropPlacement, string> = {
  tab: '合并标签页',
  left: '左侧分割',
  right: '右侧分割',
  top: '上方分割',
  bottom: '下方分割',
};

function clampNumber(value: number, min: number, max: number): number {
  return Math.min(max, Math.max(min, value));
}

function computeDropPreview(
  wsEl: HTMLDivElement,
  clientX: number,
  clientY: number,
  sourceMode: 'docked' | 'floating',
  layout: WorkspaceLayoutState,
): DropPreview | null {
  const wsRect = wsEl.getBoundingClientRect();
  if (
    clientX < wsRect.left ||
    clientX > wsRect.right ||
    clientY < wsRect.top ||
    clientY > wsRect.bottom
  ) {
    return null;
  }

  const rx = clientX - wsRect.left;
  const ry = clientY - wsRect.top;
  const wsW = wsRect.width;
  const wsH = wsRect.height;

  // 空格整块接收标签，避免靠边松手时又分出一层停靠区。
  for (const cell of wsEl.querySelectorAll<HTMLElement>('[data-empty-group]')) {
    const rect = cell.getBoundingClientRect();
    if (clientX < rect.left || clientX > rect.right || clientY < rect.top || clientY > rect.bottom) continue;
    return {
      area: cell.dataset.dockArea as DockArea,
      groupId: cell.dataset.groupId,
      placement: 'tab',
      left: rect.left - wsRect.left,
      top: rect.top - wsRect.top,
      width: rect.width,
      height: rect.height,
      label: '移入空格',
    };
  }

  // 1. 贴近右停靠区边缘
  if (rx >= wsW * 0.84) {
    const rightEl = wsEl.querySelector<HTMLElement>('[data-dock-area="right"]');
    if (rightEl) {
      const r = rightEl.getBoundingClientRect();
      return {
        area: 'right',
        placement: 'tab',
        left: r.left - wsRect.left,
        top: r.top - wsRect.top,
        width: r.width,
        height: r.height,
        label: `停靠到${AREA_LABELS.right}`,
      };
    }
    const previewW = Math.round(wsW * (layout.dockRatios.right || DEFAULT_RIGHT_RATIO));
    const bottomEl = wsEl.querySelector<HTMLElement>('[data-dock-area="bottom"]');
    const previewH = bottomEl ? Math.max(80, bottomEl.getBoundingClientRect().top - wsRect.top - 6) : wsH - 8;
    return {
      area: 'right',
      placement: 'tab',
      left: wsW - previewW - 4,
      top: 4,
      width: previewW,
      height: previewH,
      label: `停靠到${AREA_LABELS.right}`,
    };
  }

  // 2. 贴近下停靠区边缘
  if (ry >= wsH * 0.84) {
    const bottomEl = wsEl.querySelector<HTMLElement>('[data-dock-area="bottom"]');
    if (bottomEl) {
      const r = bottomEl.getBoundingClientRect();
      return {
        area: 'bottom',
        placement: 'tab',
        left: r.left - wsRect.left,
        top: r.top - wsRect.top,
        width: r.width,
        height: r.height,
        label: `停靠到${AREA_LABELS.bottom}`,
      };
    }
    const previewH = Math.round(wsH * (layout.dockRatios.bottom || DEFAULT_BOTTOM_RATIO));
    return {
      area: 'bottom',
      placement: 'tab',
      left: 4,
      top: wsH - previewH - 4,
      width: wsW - 8,
      height: previewH,
      label: `停靠到${AREA_LABELS.bottom}`,
    };
  }

  // 3. 贴近顶部或左侧边缘 -> 停靠到中央停靠区
  if (ry <= Math.min(44, wsH * 0.12) || rx <= Math.min(48, wsW * 0.1)) {
    const centerEl = wsEl.querySelector<HTMLElement>('[data-dock-area="center"]');
    if (centerEl) {
      const r = centerEl.getBoundingClientRect();
      return {
        area: 'center',
        placement: 'tab',
        left: r.left - wsRect.left,
        top: r.top - wsRect.top,
        width: r.width,
        height: r.height,
        label: `停靠到${AREA_LABELS.center}`,
      };
    }
    return {
      area: 'center',
      placement: 'tab',
      left: 4,
      top: 4,
      width: wsW - 8,
      height: wsH - 8,
      label: `停靠到${AREA_LABELS.center}`,
    };
  }

  // 4. 拖动停靠标签时，允许在任意已存在的停靠标签组上合并或四向分割
  if (sourceMode === 'docked') {
    const groupEls = wsEl.querySelectorAll<HTMLElement>('[data-group-id]');
    for (const el of groupEls) {
      const r = el.getBoundingClientRect();
      if (clientX < r.left || clientX > r.right || clientY < r.top || clientY > r.bottom) {
        continue;
      }
      const area = el.dataset.dockArea as DockArea | undefined;
      const groupId = el.dataset.groupId;
      if (!area || !groupId) {
        continue;
      }
      const relX = (clientX - r.left) / Math.max(1, r.width);
      const relY = (clientY - r.top) / Math.max(1, r.height);
      const baseLeft = r.left - wsRect.left;
      const baseTop = r.top - wsRect.top;

      if (relX < 0.24) {
        return {
          area,
          groupId,
          placement: 'left',
          left: baseLeft,
          top: baseTop,
          width: r.width * 0.5,
          height: r.height,
          label: `${AREA_LABELS[area]} · ${PLACEMENT_LABELS.left}`,
        };
      }
      if (relX > 0.76) {
        return {
          area,
          groupId,
          placement: 'right',
          left: baseLeft + r.width * 0.5,
          top: baseTop,
          width: r.width * 0.5,
          height: r.height,
          label: `${AREA_LABELS[area]} · ${PLACEMENT_LABELS.right}`,
        };
      }
      if (relY < 0.24) {
        return {
          area,
          groupId,
          placement: 'top',
          left: baseLeft,
          top: baseTop,
          width: r.width,
          height: r.height * 0.5,
          label: `${AREA_LABELS[area]} · ${PLACEMENT_LABELS.top}`,
        };
      }
      if (relY > 0.76) {
        return {
          area,
          groupId,
          placement: 'bottom',
          left: baseLeft,
          top: baseTop + r.height * 0.5,
          width: r.width,
          height: r.height * 0.5,
          label: `${AREA_LABELS[area]} · ${PLACEMENT_LABELS.bottom}`,
        };
      }
      return {
        area,
        groupId,
        placement: 'tab',
        left: baseLeft,
        top: baseTop,
        width: r.width,
        height: r.height,
        label: `${AREA_LABELS[area]} · ${PLACEMENT_LABELS.tab}`,
      };
    }
  }

  return null;
}

export function DockWorkspace({
  layout,
  onChange,
  renderPane,
  onTerminalMenu,
  onClosePane,
  onMoveToPopout,
  onRedockPane,
  popoutAvailable = false,
  workspaceRef,
}: DockWorkspaceProps) {
  const wsElRef = useRef<HTMLDivElement | null>(null);
  const layoutRef = useRef(layout);
  layoutRef.current = layout;
  const activeDragCleanupRef = useRef<(() => void) | null>(null);

  const [dropPreview, setDropPreview] = useState<DropPreview | null>(null);
  const [dragging, setDragging] = useState(false);
  const [activeSplitter, setActiveSplitter] = useState<string | null>(null);

  useEffect(() => {
    return () => {
      activeDragCleanupRef.current?.();
      activeDragCleanupRef.current = null;
    };
  }, []);

  const bindWindowDrag = useCallback((onMove: (e: PointerEvent) => void, onEnd: () => void) => {
    activeDragCleanupRef.current?.();
    const cleanup = () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', finish);
      window.removeEventListener('pointercancel', finish);
      if (activeDragCleanupRef.current === cleanup) {
        activeDragCleanupRef.current = null;
      }
    };
    const finish = () => {
      cleanup();
      onEnd();
    };
    activeDragCleanupRef.current = cleanup;
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', finish);
    window.addEventListener('pointercancel', finish);
  }, []);

  useImperativeHandle(
    workspaceRef,
    () => ({
      getPaneRects() {
        const map = new Map<string, DOMRect>();
        const ws = wsElRef.current;
        if (!ws) {
          return map;
        }
        const nodes = ws.querySelectorAll<HTMLElement>('[data-pane-id]');
        for (const el of nodes) {
          const id = el.dataset.paneId;
          if (id) {
            map.set(id, el.getBoundingClientRect());
          }
        }
        return map;
      },
      getWorkspaceSize() {
        const ws = wsElRef.current;
        if (!ws) {
          return { width: 960, height: 600 };
        }
        const rect = ws.getBoundingClientRect();
        return { width: rect.width, height: rect.height };
      },
    }),
    [],
  );

  const getWorkspaceSize = useCallback(() => {
    const rect = wsElRef.current?.getBoundingClientRect();
    return rect ? { width: rect.width, height: rect.height } : { width: 960, height: 600 };
  }, []);

  /** 停靠区之间（center/right 与 upper/bottom）的可拖拽分隔条。 */
  const startDockSplitterDrag = useCallback(
    (which: 'right' | 'bottom', event: ReactPointerEvent<HTMLDivElement>) => {
      const ws = wsElRef.current;
      if (!ws) {
        return;
      }
      event.preventDefault();
      event.currentTarget.setPointerCapture(event.pointerId);
      const wsRect = ws.getBoundingClientRect();
      const splitterId = `dock-${which}`;
      setActiveSplitter(splitterId);
      setDragging(true);

      const onMove = (moveEvent: PointerEvent) => {
        if (which === 'right') {
          const ratio = (wsRect.right - moveEvent.clientX) / Math.max(1, wsRect.width);
          onChange((prev) => updateDockRatio(prev, 'right', ratio));
        } else {
          const ratio = (wsRect.bottom - moveEvent.clientY) / Math.max(1, wsRect.height);
          onChange((prev) => updateDockRatio(prev, 'bottom', ratio));
        }
      };

      bindWindowDrag(onMove, () => {
        setActiveSplitter(null);
        setDragging(false);
      });
    },
    [bindWindowDrag, onChange],
  );

  /** 递归分割节点内部的可拖拽分隔条。 */
  const startNodeSplitterDrag = useCallback(
    (area: DockArea, node: SplitNode, index: number, event: ReactPointerEvent<HTMLDivElement>) => {
      // 标签组外层使用 display: contents，没有可测量的布局框。
      const splitEl = event.currentTarget.closest('.ma-dock-split');
      if (!splitEl) {
        return;
      }
      event.preventDefault();
      event.currentTarget.setPointerCapture(event.pointerId);
      const splitRect = splitEl.getBoundingClientRect();
      const startRatios = normalizeRatios(node.ratios, node.children.length);
      const startPos = node.direction === 'horizontal' ? event.clientX : event.clientY;
      const bar = event.currentTarget.getBoundingClientRect();
      const horizontal = node.direction === 'horizontal';
      const totalSize = Math.max(1, (horizontal ? splitRect.width : splitRect.height) -
        (node.children.length - 1) * (horizontal ? bar.width : bar.height));
      const splitterId = `${node.id}-${index}`;
      setActiveSplitter(splitterId);
      setDragging(true);

      const onMove = (moveEvent: PointerEvent) => {
        const curPos = node.direction === 'horizontal' ? moveEvent.clientX : moveEvent.clientY;
        const deltaRatio = (curPos - startPos) / totalSize;
        const next = [...startRatios];
        const a = next[index] ?? 0.5;
        const b = next[index + 1] ?? 0.5;
        const sum = a + b;
        const nextA = clampNumber(a + deltaRatio, MIN_SPLIT_RATIO, Math.max(MIN_SPLIT_RATIO, sum - MIN_SPLIT_RATIO));
        next[index] = nextA;
        next[index + 1] = Math.max(MIN_SPLIT_RATIO, sum - nextA);
        onChange((prev) => updateSplitRatios(prev, area, node.id, next));
      };

      bindWindowDrag(onMove, () => {
        setActiveSplitter(null);
        setDragging(false);
      });
    },
    [bindWindowDrag, onChange],
  );

  /** 拖动停靠标签页：超过阈值后进入停靠落点预览并在松手时移动/分屏。 */
  const startTabDrag = useCallback(
    (paneId: string, event: ReactPointerEvent<HTMLDivElement>) => {
      if (event.button !== 0) {
        return;
      }
      const target = event.target as HTMLElement | null;
      if (target?.closest('button')) {
        return;
      }

      const startX = event.clientX;
      const startY = event.clientY;
      let started = false;
      let latestPreview: DropPreview | null = null;

      const onMove = (moveEvent: PointerEvent) => {
        const dist = Math.hypot(moveEvent.clientX - startX, moveEvent.clientY - startY);
        if (!started) {
          if (dist < 6) {
            return;
          }
          started = true;
          setDragging(true);
        }
        const ws = wsElRef.current;
        if (!ws) {
          return;
        }
        latestPreview = computeDropPreview(ws, moveEvent.clientX, moveEvent.clientY, 'docked', layoutRef.current);
        setDropPreview(latestPreview);
      };

      bindWindowDrag(onMove, () => {
        if (started) {
          setDragging(false);
          setDropPreview(null);
          if (latestPreview) {
            const preview = latestPreview;
            onChange((prev) =>
              dockPaneToArea(prev, paneId, preview.area, {
                groupId: preview.groupId,
                placement: preview.placement,
              }),
            );
          }
        }
      });
    },
    [bindWindowDrag, onChange],
  );

  /** 拖动浮动窗口标题栏移动，靠近停靠区边缘时显示落点预览并在松手后自动停靠。 */
  const startFloatMove = useCallback(
    (item: FloatingWindow, event: ReactPointerEvent<HTMLElement>) => {
      if (event.button !== 0) {
        return;
      }
      const target = event.target as HTMLElement | null;
      if (target?.closest('button')) {
        return;
      }
      event.preventDefault();
      const paneId = item.window.id;
      onChange((prev) => focusPane(prev, paneId));

      const startX = event.clientX;
      const startY = event.clientY;
      const baseX = item.maximized ? 24 : item.x;
      const baseY = item.maximized ? 24 : item.y;
      const baseW = item.width;
      const baseH = item.height;
      let moved = false;
      let latestPreview: DropPreview | null = null;

      const onMove = (moveEvent: PointerEvent) => {
        const dx = moveEvent.clientX - startX;
        const dy = moveEvent.clientY - startY;
        if (!moved && Math.hypot(dx, dy) < 4) {
          return;
        }
        if (!moved) {
          moved = true;
          setDragging(true);
        }
        const bounds = getWorkspaceSize();
        onChange((prev) =>
          setFloatingRect(
            prev,
            paneId,
            { x: baseX + dx, y: baseY + dy, width: baseW, height: baseH },
            bounds,
          ),
        );
        const ws = wsElRef.current;
        if (ws) {
          latestPreview = computeDropPreview(ws, moveEvent.clientX, moveEvent.clientY, 'floating', layoutRef.current);
          setDropPreview(latestPreview);
        }
      };

      bindWindowDrag(onMove, () => {
        if (moved) {
          setDragging(false);
          setDropPreview(null);
          if (latestPreview) {
            const preview = latestPreview;
            onChange((prev) => dockPaneToArea(prev, paneId, preview.area, { groupId: preview.groupId, placement: 'tab' }));
          }
        }
      });
    },
    [bindWindowDrag, getWorkspaceSize, onChange],
  );

  /** 拖动浮动窗口边框或角落缩放。 */
  const startFloatResize = useCallback(
    (item: FloatingWindow, edge: ResizeEdge, event: ReactPointerEvent<HTMLDivElement>) => {
      if (event.button !== 0 || item.maximized) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      event.currentTarget.setPointerCapture(event.pointerId);
      const paneId = item.window.id;
      onChange((prev) => focusPane(prev, paneId));

      const startX = event.clientX;
      const startY = event.clientY;
      const startRect = { x: item.x, y: item.y, width: item.width, height: item.height };
      setDragging(true);

      const onMove = (moveEvent: PointerEvent) => {
        const dx = moveEvent.clientX - startX;
        const dy = moveEvent.clientY - startY;
        let { x, y, width, height } = startRect;

        if (edge.includes('e')) {
          width = Math.max(MIN_FLOAT_WIDTH, startRect.width + dx);
        }
        if (edge.includes('s')) {
          height = Math.max(MIN_FLOAT_HEIGHT, startRect.height + dy);
        }
        if (edge.includes('w')) {
          const maxShift = startRect.width - MIN_FLOAT_WIDTH;
          const shift = Math.min(dx, maxShift);
          x = startRect.x + shift;
          width = startRect.width - shift;
        }
        if (edge.includes('n')) {
          const maxShift = startRect.height - MIN_FLOAT_HEIGHT;
          const shift = Math.min(dy, maxShift);
          y = Math.max(0, startRect.y + shift);
          height = startRect.height - (y - startRect.y);
        }

        onChange((prev) => setFloatingRect(prev, paneId, { x, y, width, height }, getWorkspaceSize()));
      };

      bindWindowDrag(onMove, () => {
        setDragging(false);
      });
    },
    [bindWindowDrag, getWorkspaceSize, onChange],
  );

  const countLayoutGroups = (node: LayoutNode | null): number => {
    if (!node) return 0;
    if (node.type === 'tabs') return 1;
    return node.children.reduce((sum, child) => sum + countLayoutGroups(child), 0);
  };
  const dockedGroupCount =
    countLayoutGroups(layout.docks.center) +
    countLayoutGroups(layout.docks.right) +
    countLayoutGroups(layout.docks.bottom);

  /** 当前窗格是否已有独立窗口在创建或已转移；转移期间不再重复发起。 */
  const isPopoutPending = (paneId: string): boolean => findPopoutByPaneId(layout, paneId) !== null;

  /**
   * 浮动窗口标题栏已有“停靠窗口”按钮，这里只补“移至独立窗口”，避免出现两个停靠入口。
   * 窗口协议通用但首批只开放设计稿，其余窗格类型不显示独立窗口入口。
   * hideMoveToPopout 为真时只保留“重新停靠”，不重复渲染“移至独立窗口”——
   * 该职责已交由调用方自己的“浮动/独立窗口”切换按钮承担，避免同一功能出现两个入口。
   */
  const renderPopoutButtons = (pane: PaneWindow, showRedock: boolean, hideMoveToPopout = false) => {
    const paneId = pane.id;
    const popoutSupported = POPOUT_SUPPORTED_KINDS.has(pane.kind) && !hideMoveToPopout;
    return (
    <PanePopoutButtons
      popoutAvailable={popoutSupported && popoutAvailable && onMoveToPopout !== undefined && !isPopoutPending(paneId)}
      popoutPending={isPopoutPending(paneId)}
      canRedock={canRedockPane(layout, paneId)}
      showRedock={showRedock}
      onRedock={() => {
        if (onRedockPane) {
          onRedockPane(paneId);
          return;
        }
        onChange((prev) => redockPane(prev, paneId));
      }}
      {...(onMoveToPopout ? { onMoveToPopout: () => onMoveToPopout(paneId) } : {})}
    />
    );
  };

  const renderTabGroup = (area: DockArea, group: TabGroupNode) => {
    const activeTab = group.tabs.find((t) => t.id === group.activeTabId) ?? group.tabs[0];
    if (!activeTab) {
      const selected = !layout.focusedPaneId && layout.lastFocusedGroupId === group.id;
      return (
        <section
          key={group.id}
          className="ma-dock-group ma-dock-slot"
          data-empty-group=""
          data-group-id={group.id}
          data-dock-area={area}
        >
          <button
            type="button"
            className="ma-dock-slot__target"
            aria-pressed={selected}
            onClick={() => onChange((prev) => ({
              ...prev,
              focusedPaneId: null,
              lastFocusedGroupId: group.id,
              lastDockedArea: area,
            }))}
          >
            <Grid2x2 size={22} aria-hidden="true" />
            {selected ? '从左侧导航打开窗口' : '拖入标签，或点击选中此处'}
          </button>
          <button
            type="button"
            className="ma-dock-icon-btn"
            aria-label="关闭空格"
            title="关闭空格"
            onClick={() => onChange((prev) => removeEmptyGroup(prev, area, group.id))}
          >
            <X size={14} aria-hidden="true" />
          </button>
        </section>
      );
    }
    const groupFocused = layout.focusedPaneId === activeTab.id;
    const isMaximized = layout.maximizedPaneId === activeTab.id;

    return (
      <ToolbarScope key={group.id}>
        <section
          className={['ma-dock-group', groupFocused ? 'ma-dock-group--focused' : ''].filter(Boolean).join(' ')}
          data-group-id={group.id}
          data-dock-area={area}
          data-pane-id={activeTab.id}
          onPointerDownCapture={() => {
            if (layoutRef.current.focusedPaneId !== activeTab.id) {
              onChange((prev) => activateTabInGroup(prev, area, group.id, activeTab.id));
            }
          }}
        >
          <div
            className="ma-dock-tabbar"
            onDoubleClick={(event) => {
              if ((event.target as HTMLElement | null)?.closest('button')) {
                return;
              }
              onChange((prev) => toggleMaximizePane(prev, activeTab.id));
            }}
          >
            <div className="ma-dock-tabs" role="tablist" aria-label={`${AREA_LABELS[area]}标签栏`}>
              {group.tabs.map((tab) => {
                const active = tab.id === activeTab.id;
                const tabClasses = [
                  'ma-dock-tab',
                  active ? 'ma-dock-tab--active' : '',
                  tab.failed ? 'ma-dock-tab--failed' : '',
                ]
                  .filter(Boolean)
                  .join(' ');
                return (
                  <div
                    key={tab.id}
                    role="tab"
                    tabIndex={active ? 0 : -1}
                    aria-selected={active}
                    className={tabClasses}
                    title={tab.kind === 'terminal' ? tab.title + ' · 右键打开终端操作' : tab.title}
                    onContextMenu={event => {
                      if (tab.kind !== 'terminal') return;
                      event.preventDefault();
                      onChange(prev => activateTabInGroup(prev, area, group.id, tab.id));
                      onTerminalMenu(tab.id, event.clientX, event.clientY);
                    }}
                    onClick={() => onChange((prev) => activateTabInGroup(prev, area, group.id, tab.id))}
                    onDoubleClick={(event) => {
                      event.stopPropagation();
                      onChange((prev) => toggleMaximizePane(prev, tab.id));
                    }}
                    onPointerDown={(event) => startTabDrag(tab.id, event)}
                  >
                    {tab.failed && (
                      <span className="ma-dock-tab__failed" aria-label="失败">
                        <XCircle size={13} aria-hidden="true" />
                      </span>
                    )}
                    {!tab.failed && tab.unread && (
                    <span className="ma-dock-tab__unread" role="img" aria-label="未读输出" />
                    )}
                    <span className="ma-dock-tab__title">{tab.title}</span>
                    {tab.closable && (
                      <button
                        type="button"
                        className="ma-dock-tab__close"
                        aria-label={`关闭 ${tab.title}`}
                        title="关闭窗口（Ctrl+W x）"
                        onClick={(event) => {
                          event.stopPropagation();
                          onClosePane(tab.id);
                        }}
                      >
                        <X size={12} aria-hidden="true" />
                      </button>
                    )}
                  </div>
                );
              })}
            </div>

            {activeTab.kind === 'session' && <ToolbarSlot />}
            <div className="ma-dock-tabbar__actions">
              {/* “移至独立窗口”职责交由下方的浮动/独立窗口切换按钮承担，这里只保留“重新停靠”。 */}
              {renderPopoutButtons(activeTab, true, true)}
              {(() => {
                const useNativePopout =
                  POPOUT_SUPPORTED_KINDS.has(activeTab.kind) && popoutAvailable && onMoveToPopout !== undefined && !isPopoutPending(activeTab.id);
                return (
                <button
                  type="button"
                  className="ma-dock-icon-btn"
                  aria-label={useNativePopout ? '移至独立窗口' : '切换浮动窗口'}
                  title={useNativePopout ? '移至独立窗口（副屏，可自由拖动）' : '浮动窗口（Ctrl+W f）'}
                  onClick={(event) => {
                    event.stopPropagation();
                    // 设计稿支持独立窗口时“浮动”直接升级为独立窗口：浮动面板本身出不了主窗口范围，
                    // 不如直接给一个真正能跨屏自由拖动的原生窗口，不再提供纯浮动态。
                    if (useNativePopout) {
                      onMoveToPopout?.(activeTab.id);
                      return;
                    }
                    onChange((prev) => toggleFloatPane(prev, activeTab.id, getWorkspaceSize()));
                  }}
                >
                    <PictureInPicture2 size={14} aria-hidden="true" />
                </button>
                );
              })()}
              {(isMaximized || dockedGroupCount > 1) && (
                <button
                  type="button"
                  className="ma-dock-icon-btn"
                  aria-label={isMaximized ? '还原窗口' : '最大化窗口'}
                  title={isMaximized ? '还原（Ctrl+W z）' : '最大化（Ctrl+W z）'}
                  onClick={(event) => {
                    event.stopPropagation();
                    onChange((prev) => toggleMaximizePane(prev, activeTab.id));
                  }}
                >
                  {isMaximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
                </button>
              )}
            </div>
          </div>

          {/* 切换标签保留终端缓冲区、日志订阅和任务清单的选择与筛选状态。 */}
          {group.tabs.map((tab) => {
            const active = tab.id === activeTab.id;
            if (!active && tab.kind !== 'terminal' && tab.kind !== 'logs' && tab.kind !== 'slices') return null;
            return (
              <div key={tab.id} className="ma-dock-pane-content" style={active ? undefined : { display: 'none' }}>
                <PaneTools active={active}>{renderPane(tab, active && groupFocused)}</PaneTools>
              </div>
            );
          })}
        </section>
      </ToolbarScope>
    );
  };

  const renderLayoutNode = (area: DockArea, node: LayoutNode): ReactNode => {
    if (node.type === 'tabs') {
      return renderTabGroup(area, node);
    }
    const ratios = normalizeRatios(node.ratios, node.children.length);
    return (
      <div
        key={node.id}
        className={`ma-dock-split ma-dock-split--${node.direction}${node.linkedColumns ? ' ma-dock-split--linked' : ''}`}
      >
        {node.children.map((child, idx) => {
          const splitterId = `${node.id}-${idx}`;
          const weight = ratios[idx] ?? 1 / node.children.length;
          return (
            <div key={child.id} style={{ display: 'contents' }}>
              <div className="ma-dock-split__pane" style={{ flex: `${weight} 1 0%` }}>
                {renderLayoutNode(area, child)}
              </div>
              {idx < node.children.length - 1 && (
                <div
                  role="separator"
                  aria-orientation={node.direction === 'horizontal' ? 'vertical' : 'horizontal'}
                  className={[
                    'ma-dock-splitter',
                    `ma-dock-splitter--${node.direction}`,
                    activeSplitter === splitterId ? 'ma-dock-splitter--active' : '',
                  ]
                    .filter(Boolean)
                    .join(' ')}
                  onPointerDown={(event) => startNodeSplitterDrag(area, node, idx, event)}
                />
              )}
            </div>
          );
        })}
      </div>
    );
  };

  const maximizedLoc = layout.maximizedPaneId ? findPaneLocation(layout, layout.maximizedPaneId) : null;
  const maximizedDockedGroup: { area: DockArea; group: TabGroupNode } | null = (() => {
    if (!maximizedLoc || maximizedLoc.mode !== 'docked') {
      return null;
    }
    const findGroup = (node: LayoutNode | null): TabGroupNode | null => {
      if (!node) return null;
      if (node.type === 'tabs') {
        return node.id === maximizedLoc.groupId ? node : null;
      }
      for (const child of node.children) {
        const hit = findGroup(child);
        if (hit) return hit;
      }
      return null;
    };
    const grp = findGroup(layout.docks[maximizedLoc.area]);
    return grp ? { area: maximizedLoc.area, group: grp } : null;
  })();

  const hasRight = layout.docks.right !== null;
  const hasBottom = layout.docks.bottom !== null;

  return (
    <div
      ref={wsElRef}
      className={['ma-dock-workspace', dragging ? 'ma-dock-workspace--dragging' : ''].filter(Boolean).join(' ')}
    >
      <div className="ma-dock-workspace__main">
        {maximizedDockedGroup ? (
          <div className="ma-dock-area ma-dock-area--center" data-dock-area={maximizedDockedGroup.area}>
            {renderTabGroup(maximizedDockedGroup.area, maximizedDockedGroup.group)}
          </div>
        ) : (
          <>
            <div
              className="ma-dock-workspace__upper"
              style={hasBottom ? { flex: `${1 - layout.dockRatios.bottom} 1 0%` } : undefined}
            >
              <div
                className="ma-dock-area ma-dock-area--center"
                data-dock-area="center"
                style={hasRight ? { flex: `${1 - layout.dockRatios.right} 1 0%` } : undefined}
              >
                {layout.docks.center ? (
                  renderLayoutNode('center', layout.docks.center)
                ) : (
                  <div className="ma-dock-empty">点击左侧导航或按 Ctrl+P 打开窗口</div>
                )}
              </div>

              {hasRight && layout.docks.right && (
                <>
                  <div
                    role="separator"
                    aria-orientation="vertical"
                    className={[
                      'ma-dock-splitter',
                      'ma-dock-splitter--horizontal',
                      activeSplitter === 'dock-right' ? 'ma-dock-splitter--active' : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onPointerDown={(event) => startDockSplitterDrag('right', event)}
                  />
                  <div
                    className="ma-dock-area ma-dock-area--right"
                    data-dock-area="right"
                    style={{ flex: `${layout.dockRatios.right} 1 0%` }}
                  >
                    {renderLayoutNode('right', layout.docks.right)}
                  </div>
                </>
              )}
            </div>

            {hasBottom && layout.docks.bottom && (
              <>
                <div
                  role="separator"
                  aria-orientation="horizontal"
                  className={[
                    'ma-dock-splitter',
                    'ma-dock-splitter--vertical',
                    activeSplitter === 'dock-bottom' ? 'ma-dock-splitter--active' : '',
                  ]
                    .filter(Boolean)
                    .join(' ')}
                  onPointerDown={(event) => startDockSplitterDrag('bottom', event)}
                />
                <div
                  className="ma-dock-area ma-dock-area--bottom"
                  data-dock-area="bottom"
                  style={{ flex: `${layout.dockRatios.bottom} 1 0%` }}
                >
                  {renderLayoutNode('bottom', layout.docks.bottom)}
                </div>
              </>
            )}
          </>
        )}
      </div>

      {/* 浮动窗口层：位于停靠区之上、浮层之下 */}
      <div className="ma-float-layer">
        {layout.floating.map((item) => {
          const pane = item.window;
          const isFocused = layout.focusedPaneId === pane.id;
          // 浮动窗口最大化只能铺满主窗口，去不了其他显示器；支持弹出时改为直接移至独立窗口，
          // 由用户在独立窗口里自由拖拽并原生最大化，从根本上绕开母窗体边界限制。
          const canPopoutMaximize = POPOUT_SUPPORTED_KINDS.has(pane.kind) && popoutAvailable && onMoveToPopout !== undefined && !isPopoutPending(pane.id);
          return (
            <ToolbarScope key={pane.id}>
              <section
                data-pane-id={pane.id}
                className={[
                  'ma-float-win',
                  isFocused ? 'ma-float-win--focused' : '',
                  item.maximized ? 'ma-float-win--maximized' : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
                style={{
                  left: item.x,
                  top: item.y,
                  width: item.width,
                  height: item.height,
                  zIndex: item.zIndex,
                }}
                onPointerDownCapture={() => {
                  if (layoutRef.current.focusedPaneId !== pane.id) {
                    onChange((prev) => focusPane(prev, pane.id));
                  }
                }}
              >
                <header
                  className="ma-float-win__header"
                  onContextMenu={event => {
                    if (pane.kind !== 'terminal') return;
                    event.preventDefault();
                    onTerminalMenu(pane.id, event.clientX, event.clientY);
                  }}
                  onPointerDown={(event) => startFloatMove(item, event)}
                  onDoubleClick={(event) => {
                    if ((event.target as HTMLElement | null)?.closest('button')) {
                      return;
                    }
                    if (!item.maximized && canPopoutMaximize) {
                      onMoveToPopout?.(pane.id);
                      return;
                    }
                    onChange((prev) => toggleMaximizePane(prev, pane.id));
                  }}
                >
                  <span className="ma-float-win__title-wrap">
                    {pane.failed && (
                      <span className="ma-dock-tab__failed" aria-label="失败">
                        <XCircle size={13} aria-hidden="true" />
                      </span>
                    )}
                    {!pane.failed && pane.unread && (
                    <span className="ma-dock-tab__unread" role="img" aria-label="未读输出" />
                    )}
                    <span className="ma-float-win__title" title={pane.title}>
                      {pane.title}
                    </span>
                  </span>

                  {pane.kind === 'session' && <ToolbarSlot />}
                  <span className="ma-float-win__actions">
                    {renderPopoutButtons(pane, false)}
                    <button
                      type="button"
                      className="ma-dock-icon-btn"
                      aria-label="停靠窗口"
                      title="停靠回工作区（Ctrl+W f）"
                      onClick={(event) => {
                        event.stopPropagation();
                        onChange((prev) => toggleFloatPane(prev, pane.id, getWorkspaceSize()));
                      }}
                    >
                      <Dock size={14} aria-hidden="true" />
                    </button>
                    <button
                      type="button"
                      className="ma-dock-icon-btn"
                      aria-label={
                        item.maximized ? '还原窗口' : canPopoutMaximize ? '最大化（移至独立窗口）' : '最大化窗口'
                      }
                      title={
                        item.maximized
                          ? '还原（Ctrl+W z）'
                          : canPopoutMaximize
                            ? '当前为工作区内浮动，最大化范围受限于主窗口；点击改为移至独立窗口后再最大化，可跨显示器'
                            : '最大化（Ctrl+W z）'
                      }
                      onClick={(event) => {
                        event.stopPropagation();
                        if (!item.maximized && canPopoutMaximize) {
                          onMoveToPopout?.(pane.id);
                          return;
                        }
                        onChange((prev) => toggleMaximizePane(prev, pane.id));
                      }}
                    >
                      {item.maximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
                    </button>
                    {pane.closable && (
                      <button
                        type="button"
                        className="ma-dock-icon-btn"
                        aria-label={`关闭 ${pane.title}`}
                        title="关闭窗口（Ctrl+W x）"
                        onClick={(event) => {
                          event.stopPropagation();
                          onClosePane(pane.id);
                        }}
                      >
                        <X size={14} aria-hidden="true" />
                      </button>
                    )}
                  </span>
                </header>

                <div className="ma-float-win__body">{renderPane(pane, isFocused)}</div>

                {!item.maximized &&
                  RESIZE_EDGES.map((edge) => (
                    <div
                      key={edge}
                      className={`ma-float-resize ma-float-resize--${edge}`}
                      onPointerDown={(event) => startFloatResize(item, edge, event)}
                    />
                  ))}
              </section>
            </ToolbarScope>
          );
        })}
      </div>

      {/* 拖动窗口靠近停靠区边缘时显示柔和半透明强调色落点预览框 */}
      {dropPreview && (
        <div
          className="ma-dock-drop-preview"
          style={{
            left: dropPreview.left,
            top: dropPreview.top,
            width: dropPreview.width,
            height: dropPreview.height,
          }}
        >
          <span className="ma-dock-drop-preview__label">{dropPreview.label}</span>
        </div>
      )}
    </div>
  );
}
