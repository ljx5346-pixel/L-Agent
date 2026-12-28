import { asRecord, readArray, readBoolean, readNumber, readString } from '../api/parse';
import type { JsonValue } from '../api/types';

/** 桌面窗口类型，对应架构设计 7.3 节及组件样例（渠道中心已收敛为全局弹窗，不再作为 Dock 窗格）。 */
export type PaneKind =
  | 'session'
  | 'slices'
  | 'archive'
  | 'replay'
  | 'logs'
  | 'terminal'
  | 'automation'
  | 'weixin'
  | 'gallery'
  | 'design';

export type DockArea = 'center' | 'right' | 'bottom';

/** 'horizontal' 为左右分割（row，Ctrl+W v）；'vertical' 为上下分割（column，Ctrl+W s）。 */
export type SplitDirection = 'horizontal' | 'vertical';

export type DropPlacement = 'tab' | 'left' | 'right' | 'top' | 'bottom';

export type FocusDirection = 'left' | 'down' | 'up' | 'right';

export interface PaneProps {
  /** 仅事件自动创建的窗格随该次运行结束关闭，手动打开的历史记录不绑定。 */
  autoRunId?: string;
  sliceId?: string;
  /** 任务档案窗口当前定位的任务档案标识。 */
  archiveTaskUid?: string;
  /** 任务档案窗口当前定位的运行标识。 */
  archiveRunId?: string;
  /** 当前窗格绑定的唯一日志流；空表示尚未选择文件或待重新接入的旧布局。 */
  logStreamId?: string;
  /** 托管外部运行的标识；它优先于 streamId 作为窗格去重键，普通内部任务不创建日志窗格。 */
  logRunId?: string;
  /** 仅作为展示与重连的辅助信息，实际关联以服务端流元数据为准。 */
  logExecutor?: string;
  /** managed 可请求停止任务；observer 只允许停止跟随，不提供进程操作。 */
  logKind?: 'managed' | 'observer';
  /** 窗格实例身份，用于视图挂载键；回写 streamId 时保持不变，避免重挂载重拉。 */
  logKey?: string;
  sessionId?: string;
  termId?: string;
  presetId?: string;
  /** 设计稿窗口绑定的稿件稳定 ID（持久化，重开重新获取预览地址）。 */
  designId?: string;
  /** 设计稿窗口绑定的只读版本修订；0 表示当前可编辑稿，大于 0 表示历史只读版本。 */
  designRevision?: number;
  /** 设计稿窗口来源会话 ID，仅用于按会话绑定与去重，不跨项目复用。 */
  designSessionId?: string;
  /** 认领事件携带的打开标识，仅驻留内存不参与持久化。 */
  designOpenId?: string;
  /** 设计稿视口预设：desktop、tablet、mobile 或 custom，与视觉缩放分开保存。 */
  designViewport?: string;
  /** 设计稿 iframe 布局宽度（像素），与视觉缩放分开保存。 */
  designWidth?: number;
  /** 设计稿视觉缩放倍率，不改变 iframe 布局宽度。 */
  designZoom?: number;
  [key: string]: string | number | boolean | undefined;
}

export interface PaneWindow {
  id: string;
  kind: PaneKind;
  title: string;
  closable: boolean;
  unread?: boolean;
  failed?: boolean;
  props?: PaneProps;
}

export interface TabGroupNode {
  type: 'tabs';
  id: string;
  tabs: PaneWindow[];
  activeTabId: string;
  /** 四格布局移走最后一个标签后仍保留落点，普通分屏则自动合并。 */
  keepEmpty?: boolean;
}

export interface SplitNode {
  type: 'split';
  id: string;
  direction: SplitDirection;
  /** 仅十字分屏的上下两行共享列宽，手动拼出的两行仍可独立调节。 */
  linkedColumns?: boolean;
  ratios: number[];
  children: LayoutNode[];
}

export type LayoutNode = TabGroupNode | SplitNode;

export interface FloatingWindow {
  window: PaneWindow;
  x: number;
  y: number;
  width: number;
  height: number;
  maximized: boolean;
  zIndex: number;
  prevDock?: DockArea;
}

/** 窗格来源位置：记录窗格被浮动或移至独立窗口前的停靠落点，供“重新停靠”回原处。 */
export interface PaneSource {
  area: DockArea;
  groupId?: string;
}

/** 独立窗口的正常矩形与所在显示器；坐标允许为负（主屏左侧或上方的副屏）。 */
export interface PopoutBounds {
  x: number;
  y: number;
  width: number;
  height: number;
  maximized: boolean;
  monitorId: string;
}

/**
 * 独立窗口记录：窗格身份、活动稿标识与来源位置只保存这一份，
 * 子窗就绪前原窗格仍留在主窗口，就绪后才从停靠区/浮动层移除。
 */
export interface PopoutRecord {
  paneId: string;
  popoutId: string;
  kind: PaneKind;
  title: string;
  /** 窗格快照（含稿件 ID、修订、关联会话、视口与缩放），回停时原样恢复。 */
  pane: PaneWindow;
  /** 子窗关闭后回停的来源位置；原分组消失时回有效停靠区。 */
  source: PaneSource | null;
  /** 子窗已就绪并完成转移。 */
  ready: boolean;
  /** 重启后是否自动恢复该独立窗口；手动停靠后不再重弹。 */
  restore: boolean;
  /** 独立窗口位置、尺寸与最大化状态，随工作区持久化。 */
  bounds?: PopoutBounds;
}

export interface DockRatios {
  right: number;
  bottom: number;
}

export interface WorkspaceLayoutState {
  version: number;
  navCollapsed: boolean;
  docks: Record<DockArea, LayoutNode | null>;
  dockRatios: DockRatios;
  floating: FloatingWindow[];
  popouts: PopoutRecord[];
  paneSources: Record<string, PaneSource>;
  focusedPaneId: string | null;
  lastDockedArea: DockArea;
  lastFocusedGroupId: string | null;
  maximizedPaneId: string | null;
}

export type PaneLocation =
  | {
      mode: 'docked';
      area: DockArea;
      groupId: string;
      tabIndex: number;
      pane: PaneWindow;
    }
  | {
      mode: 'floating';
      index: number;
      item: FloatingWindow;
      pane: PaneWindow;
    };

export const LAYOUT_SCHEMA_VERSION = 1 as const;
export const DEFAULT_RIGHT_RATIO = 0.32;
export const DEFAULT_BOTTOM_RATIO = 0.3;
export const MIN_DOCK_RATIO = 0.15;
export const MAX_DOCK_RATIO = 0.7;
export const MIN_SPLIT_RATIO = 0.12;
export const MIN_FLOAT_WIDTH = 280;
export const MIN_FLOAT_HEIGHT = 180;
export const DEFAULT_FLOAT_WIDTH = 560;
export const DEFAULT_FLOAT_HEIGHT = 400;

/** 日志窗格定位参数：外部运行按 runId，独立文件观察按打开后返回的 streamId。 */
export interface LogPaneTarget {
  runId?: string;
  streamId?: string;
  path?: string;
  title?: string;
  executor?: string;
  /** 尚未取得 streamId 时先占位，随后由视图回写新绑定的流标识。 */
  pending?: boolean;
  /** 事件驱动打开或重复定位可关闭抢焦点；手动查看保持默认聚焦。 */
  activate?: boolean;
}

function normalizedLogStreamId(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

function normalizedLogRunId(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

/**
 * 查找绑定同一日志对象的窗格：托管运行按 runId 唯一，独立观察按 streamId 唯一。
 * 旧布局只保存了 streamId 时仍能复用，不会为同一流再开第二扇窗。
 */
export function findLogPane(state: WorkspaceLayoutState, target: { runId?: string; streamId?: string }): PaneWindow | null {
  const runId = normalizedLogRunId(target.runId);
  const streamId = normalizedLogStreamId(target.streamId);
  if (runId === '' && streamId === '') {
    return null;
  }
  return getAllPanes(state).find((pane) => {
    if (pane.kind !== 'logs') {
      return false;
    }
    const paneRunId = normalizedLogRunId(pane.props?.logRunId);
    const paneStreamId = normalizedLogStreamId(pane.props?.logStreamId);
    if (runId !== '') {
      return paneRunId === runId || (paneRunId === '' && pane.props?.logKind !== 'observer' && paneStreamId !== '' && paneStreamId === streamId);
    }
    return paneRunId === '' && paneStreamId === streamId;
  }) ?? null;
}

/**
 * 打开或定位日志窗格，复用既有停靠/浮动布局和持久化：
 * - 每个托管 runId 只对应一个窗格，同一 run 的重复事件只补不存在的元数据；
 * - 独立观察以 streamId 为准，每次打开文件是一条新的观察，不占用托管运行的身份；
 * - activate=false 时保持当前焦点与活动标签，事件抵达不会把用户从正在操作的位置拉走。
 */
export function openOrFocusLogPane(state: WorkspaceLayoutState, target: LogPaneTarget): WorkspaceLayoutState {
  const runId = normalizedLogRunId(target.runId);
  const streamId = normalizedLogStreamId(target.streamId);
  const title = target.title?.trim() ?? '';
  const executor = target.executor?.trim() ?? '';
  const pending = target.pending === true && runId === '' && streamId === '';
  const kind: 'managed' | 'observer' = runId !== '' ? 'managed' : 'observer';
  const props: PaneProps = {
    logKind: kind,
    ...(runId && target.activate === false ? { autoRunId: runId } : {}),
    ...(runId !== '' ? { logKey: `run:${runId}` } : {}),
    ...(runId !== '' ? { logRunId: runId } : {}),
    ...(streamId !== '' ? { logStreamId: streamId } : {}),
    ...(executor !== '' ? { logExecutor: executor.toLowerCase() } : {}),
    ...(pending && target.path ? { logPath: target.path } : {}),
  };
  const existing = findLogPane(state, { runId, streamId });
  if (existing) {
    const currentRun = normalizedLogRunId(existing.props?.logRunId);
    const currentStream = normalizedLogStreamId(existing.props?.logStreamId);
    const patch: Partial<PaneWindow> = {};
    if (title !== '' && title !== existing.title) {
      patch.title = title;
    }
    // 事件只补空缺的流标识，不覆盖用户已经绑定的流，也不触发日志视图重挂载重拉历史。
    const patchProps: PaneProps = {};
    if (runId !== '' && currentRun === '') {
      patchProps.logRunId = runId;
      patchProps.logKind = 'managed';
    }
    if (streamId !== '' && currentStream === '' && (runId === '' || runId === currentRun)) {
      patchProps.logStreamId = streamId;
    }
    if (executor !== '' && !existing.props?.logExecutor) {
      patchProps.logExecutor = executor.toLowerCase();
    }
    if (Object.keys(patchProps).length > 0) {
      patch.props = patchProps;
    }
    let next = Object.keys(patch).length > 0 || patch.props !== undefined ? updatePaneMeta(state, existing.id, patch) : state;
    if (target.activate !== false) {
      next = focusPane({ ...next, maximizedPaneId: null }, existing.id);
    }
    return next;
  }
  if (runId === '' && streamId === '' && !pending) {
    return state;
  }

  const pane = createPaneWindow('logs', {
    title: title !== '' ? title : '执行日志',
    props: { ...props, logKey: runId !== '' ? `run:${runId}` : streamId !== '' ? `stream:${streamId}` : nextId('log') },
  });
  const area: DockArea = state.lastDockedArea ?? 'center';
  const preferredGroupId = state.lastFocusedGroupId ?? null;
  const activate = target.activate !== false;
  const inserted = insertPaneIntoDock(state.docks[area], pane, preferredGroupId, 'tab', activate);
  const base: WorkspaceLayoutState = {
    ...state,
    docks: { ...state.docks, [area]: inserted.node },
  };
  if (!activate) {
    return base;
  }
  return {
    ...base,
    focusedPaneId: pane.id,
    lastDockedArea: area,
    lastFocusedGroupId: inserted.groupId,
    maximizedPaneId: null,
  };
}

const VALID_PANE_KINDS: ReadonlySet<string> = new Set<PaneKind>([
  'session',
  'slices',
  'archive',
  'replay',
  'logs',
  'terminal',
  'automation',
  'weixin',
  'gallery',
  'design',
]);

const VALID_DOCK_AREAS: ReadonlySet<string> = new Set<DockArea>(['center', 'right', 'bottom']);

const DOCK_ORDER: readonly DockArea[] = ['center', 'right', 'bottom'];

const DEFAULT_TITLES: Record<PaneKind, string> = {
  session: '会话',
  slices: '任务清单',
  archive: '任务档案',
  replay: '选型模拟',
  logs: '执行日志',
  terminal: '终端',
  automation: '定时任务',
  weixin: '微信',
  gallery: '组件样例',
  design: '设计稿',
};

let idCounter = 1;

function nextId(prefix: string): string {
  idCounter += 1;
  return `${prefix}-${Date.now().toString(36)}-${idCounter.toString(36)}`;
}

export function isPaneKind(value: unknown): value is PaneKind {
  return typeof value === 'string' && VALID_PANE_KINDS.has(value);
}

export function isDockArea(value: unknown): value is DockArea {
  return typeof value === 'string' && VALID_DOCK_AREAS.has(value);
}

export function defaultTitleForKind(kind: PaneKind): string {
  return DEFAULT_TITLES[kind];
}

export function createPaneWindow(
  kind: PaneKind,
  options?: {
    id?: string;
    title?: string;
    closable?: boolean;
    unread?: boolean;
    failed?: boolean;
    props?: PaneProps;
  },
): PaneWindow {
  return {
    id: options?.id ?? nextId(`pane-${kind}`),
    kind,
    title: options?.title ?? defaultTitleForKind(kind),
    closable: options?.closable ?? true,
    ...(options?.unread ? { unread: true } : {}),
    ...(options?.failed ? { failed: true } : {}),
    ...(options?.props ? { props: { ...options.props } } : {}),
  };
}

/** 首次进入目录的默认布局：仅中央停靠区打开一个会话窗口，右/下停靠区为空。 */
export function createDefaultLayout(navCollapsed = false): WorkspaceLayoutState {
  const sessionPane: PaneWindow = {
    id: 'pane-session-default',
    kind: 'session',
    title: defaultTitleForKind('session'),
    closable: true,
  };
  const centerGroup: TabGroupNode = {
    type: 'tabs',
    id: 'group-center-default',
    tabs: [sessionPane],
    activeTabId: sessionPane.id,
  };
  return {
    version: LAYOUT_SCHEMA_VERSION,
    navCollapsed,
    docks: {
      center: centerGroup,
      right: null,
      bottom: null,
    },
    dockRatios: {
      right: DEFAULT_RIGHT_RATIO,
      bottom: DEFAULT_BOTTOM_RATIO,
    },
    floating: [],
    popouts: [],
    paneSources: {},
    focusedPaneId: sessionPane.id,
    lastDockedArea: 'center',
    lastFocusedGroupId: centerGroup.id,
    maximizedPaneId: null,
  };
}

function clamp(value: number, min: number, max: number): number {
  if (!Number.isFinite(value)) {
    return min;
  }
  return Math.min(max, Math.max(min, value));
}

export function normalizeRatios(rawRatios: readonly number[], count: number): number[] {
  if (count <= 0) {
    return [];
  }
  if (count === 1) {
    return [1];
  }
  const values: number[] = [];
  let sum = 0;
  for (let i = 0; i < count; i += 1) {
    const candidate = rawRatios[i];
    const safe = candidate !== undefined && Number.isFinite(candidate) && candidate > 0 ? candidate : 1;
    values.push(safe);
    sum += safe;
  }
  if (sum <= 0) {
    return Array.from({ length: count }, () => 1 / count);
  }
  return values.map((v) => v / sum);
}

function normalizeLayoutNode(node: LayoutNode | null): LayoutNode | null {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    if (!node.keepEmpty && node.tabs.length === 0) {
      return null;
    }
    const hasActive = node.tabs.some((tab) => tab.id === node.activeTabId);
    const activeTabId = hasActive ? node.activeTabId : (node.tabs[0]?.id ?? '');
    return {
      type: 'tabs',
      id: node.id,
      ...(node.keepEmpty ? { keepEmpty: true } : {}),
      tabs: node.tabs,
      activeTabId,
    };
  }

  const nextChildren: LayoutNode[] = [];
  const nextRatios: number[] = [];
  for (let i = 0; i < node.children.length; i += 1) {
    const normalizedChild = normalizeLayoutNode(node.children[i] ?? null);
    if (normalizedChild) {
      nextChildren.push(normalizedChild);
      nextRatios.push(node.ratios[i] ?? 1);
    }
  }
  if (nextChildren.length === 0) {
    return null;
  }
  if (nextChildren.length === 1) {
    return nextChildren[0] ?? null;
  }
  return {
    type: 'split',
    id: node.id,
    direction: node.direction,
    ...(node.linkedColumns && node.direction === 'vertical' && nextChildren.length === 2 &&
      nextChildren.every((row) => row.type === 'split' && row.direction === 'horizontal' && row.children.length === 2)
      ? { linkedColumns: true } : {}),
    ratios: normalizeRatios(nextRatios, nextChildren.length),
    children: nextChildren,
  };
}

function collectPanesInNode(node: LayoutNode | null, out: PaneWindow[]): void {
  if (!node) {
    return;
  }
  if (node.type === 'tabs') {
    for (const tab of node.tabs) {
      out.push(tab);
    }
    return;
  }
  for (const child of node.children) {
    collectPanesInNode(child, out);
  }
}

function collectGroupsInNode(node: LayoutNode | null, out: TabGroupNode[]): void {
  if (!node) {
    return;
  }
  if (node.type === 'tabs') {
    out.push(node);
    return;
  }
  for (const child of node.children) {
    collectGroupsInNode(child, out);
  }
}

export function getAllPanes(state: WorkspaceLayoutState): PaneWindow[] {
  const out: PaneWindow[] = [];
  for (const area of DOCK_ORDER) {
    collectPanesInNode(state.docks[area], out);
  }
  const sortedFloating = [...state.floating].sort((a, b) => a.zIndex - b.zIndex);
  for (const item of sortedFloating) {
    out.push(item.window);
  }
  return out;
}

function findPaneInNode(
  node: LayoutNode | null,
  area: DockArea,
  paneId: string,
): Extract<PaneLocation, { mode: 'docked' }> | null {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    const idx = node.tabs.findIndex((t) => t.id === paneId);
    if (idx >= 0) {
      const pane = node.tabs[idx];
      if (pane) {
        return { mode: 'docked', area, groupId: node.id, tabIndex: idx, pane };
      }
    }
    return null;
  }
  for (const child of node.children) {
    const hit = findPaneInNode(child, area, paneId);
    if (hit) {
      return hit;
    }
  }
  return null;
}

export function findPaneLocation(state: WorkspaceLayoutState, paneId: string | null): PaneLocation | null {
  if (!paneId) {
    return null;
  }
  for (const area of DOCK_ORDER) {
    const hit = findPaneInNode(state.docks[area], area, paneId);
    if (hit) {
      return hit;
    }
  }
  const idx = state.floating.findIndex((f) => f.window.id === paneId);
  if (idx >= 0) {
    const item = state.floating[idx];
    if (item) {
      return { mode: 'floating', index: idx, item, pane: item.window };
    }
  }
  return null;
}

export function getFocusedPane(state: WorkspaceLayoutState): PaneWindow | null {
  return findPaneLocation(state, state.focusedPaneId)?.pane ?? null;
}

export function findFirstPaneByKind(
  state: WorkspaceLayoutState,
  kind: PaneKind,
  area?: DockArea,
): PaneWindow | null {
  if (area) {
    const panes: PaneWindow[] = [];
    collectPanesInNode(state.docks[area], panes);
    return panes.find((p) => p.kind === kind) ?? null;
  }
  return getAllPanes(state).find((p) => p.kind === kind) ?? null;
}

function mapLayoutNode(
  node: LayoutNode | null,
  fn: (group: TabGroupNode) => LayoutNode | null,
): LayoutNode | null {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    return normalizeLayoutNode(fn(node));
  }
  const children = node.children.map((child) => mapLayoutNode(child, fn));
  return normalizeLayoutNode({
    ...node,
    children: children.filter((c): c is LayoutNode => c !== null),
    ratios: node.ratios.filter((_, idx) => children[idx] !== null),
  });
}

function updatePaneInNode(
  node: LayoutNode | null,
  paneId: string,
  updater: (pane: PaneWindow) => PaneWindow,
): LayoutNode | null {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    if (!node.tabs.some((t) => t.id === paneId)) {
      return node;
    }
    return {
      ...node,
      tabs: node.tabs.map((t) => (t.id === paneId ? updater(t) : t)),
    };
  }
  let changed = false;
  const nextChildren = node.children.map((child) => {
    const next = updatePaneInNode(child, paneId, updater);
    if (next !== child) {
      changed = true;
    }
    return next ?? child;
  });
  return changed ? { ...node, children: nextChildren } : node;
}

function removePaneFromNode(node: LayoutNode | null, paneId: string): { node: LayoutNode | null; removed: PaneWindow | null } {
  if (!node) {
    return { node: null, removed: null };
  }
  if (node.type === 'tabs') {
    const idx = node.tabs.findIndex((t) => t.id === paneId);
    if (idx < 0) {
      return { node, removed: null };
    }
    const removed = node.tabs[idx] ?? null;
    const nextTabs = node.tabs.filter((t) => t.id !== paneId);
    if (!node.keepEmpty && nextTabs.length === 0) {
      return { node: null, removed };
    }
    const nextActive =
      node.activeTabId === paneId
        ? (nextTabs[Math.min(idx, nextTabs.length - 1)]?.id ?? nextTabs[0]?.id ?? '')
        : node.activeTabId;
    return {
      node: {
        ...node,
        tabs: nextTabs,
        activeTabId: nextActive,
      },
      removed,
    };
  }

  let removed: PaneWindow | null = null;
  const nextChildren: LayoutNode[] = [];
  const nextRatios: number[] = [];
  for (let i = 0; i < node.children.length; i += 1) {
    const child = node.children[i] ?? null;
    const res: { node: LayoutNode | null; removed: PaneWindow | null } = removed
      ? { node: child, removed: null }
      : removePaneFromNode(child, paneId);
    if (res.removed) {
      removed = res.removed;
    }
    if (res.node) {
      nextChildren.push(res.node);
      nextRatios.push(node.ratios[i] ?? 1);
    }
  }
  if (!removed) {
    return { node, removed: null };
  }
  return {
    node: normalizeLayoutNode({
      ...node,
      children: nextChildren,
      ratios: nextRatios,
    }),
    removed,
  };
}

function maxFloatingZIndex(floating: readonly FloatingWindow[]): number {
  let maxZ = 0;
  for (const item of floating) {
    if (item.zIndex > maxZ) {
      maxZ = item.zIndex;
    }
  }
  return maxZ;
}

function firstGroupInArea(state: WorkspaceLayoutState, area: DockArea): TabGroupNode | null {
  const groups: TabGroupNode[] = [];
  collectGroupsInNode(state.docks[area], groups);
  return groups[0] ?? null;
}

function firstActivePaneInState(state: WorkspaceLayoutState): PaneWindow | null {
  for (const area of DOCK_ORDER) {
    const groups: TabGroupNode[] = [];
    collectGroupsInNode(state.docks[area], groups);
    const firstGroup = groups.find((group) => group.tabs.length > 0);
    if (firstGroup) {
      return firstGroup.tabs.find((t) => t.id === firstGroup.activeTabId) ?? firstGroup.tabs[0] ?? null;
    }
  }
  if (state.floating.length > 0) {
    const top = [...state.floating].sort((a, b) => b.zIndex - a.zIndex)[0];
    return top?.window ?? null;
  }
  return null;
}

export function setNavCollapsed(state: WorkspaceLayoutState, navCollapsed: boolean): WorkspaceLayoutState {
  if (state.navCollapsed === navCollapsed) {
    return state;
  }
  return { ...state, navCollapsed };
}

export function focusPane(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }
  if (loc.mode === 'docked') {
    const nextDock = mapLayoutNode(state.docks[loc.area], (group) => {
      if (group.id !== loc.groupId) {
        return group;
      }
      return {
        ...group,
        activeTabId: paneId,
        tabs: group.tabs.map((tab) => (tab.id === paneId && tab.unread ? { ...tab, unread: false } : tab)),
      };
    });
    return {
      ...state,
      docks: {
        ...state.docks,
        [loc.area]: nextDock,
      },
      focusedPaneId: paneId,
      lastDockedArea: loc.area,
      lastFocusedGroupId: loc.groupId,
    };
  }

  const topZ = maxFloatingZIndex(state.floating);
  const nextZ = loc.item.zIndex === topZ && topZ > 0 ? loc.item.zIndex : topZ + 1;
  return {
    ...state,
    floating: state.floating.map((item) =>
      item.window.id === paneId
        ? {
            ...item,
            zIndex: nextZ,
            window: item.window.unread ? { ...item.window, unread: false } : item.window,
          }
        : item,
    ),
    focusedPaneId: paneId,
  };
}

export function activateTabInGroup(
  state: WorkspaceLayoutState,
  area: DockArea,
  groupId: string,
  paneId: string,
): WorkspaceLayoutState {
  const nextDock = mapLayoutNode(state.docks[area], (group) => {
    if (group.id !== groupId) {
      return group;
    }
    if (!group.tabs.some((t) => t.id === paneId)) {
      return group;
    }
    return {
      ...group,
      activeTabId: paneId,
      tabs: group.tabs.map((t) => (t.id === paneId && t.unread ? { ...t, unread: false } : t)),
    };
  });
  return {
    ...state,
    docks: {
      ...state.docks,
      [area]: nextDock,
    },
    focusedPaneId: paneId,
    lastDockedArea: area,
    lastFocusedGroupId: groupId,
  };
}

function insertPaneIntoDock(
  dock: LayoutNode | null,
  pane: PaneWindow,
  targetGroupId?: string | null,
  placement: DropPlacement = 'tab',
  activateTab = true,
): { node: LayoutNode; groupId: string } {
  if (!dock) {
    const groupId = nextId('group');
    return {
      node: {
        type: 'tabs',
        id: groupId,
        tabs: [pane],
        activeTabId: pane.id,
      },
      groupId,
    };
  }

  const groups: TabGroupNode[] = [];
  collectGroupsInNode(dock, groups);
  const resolvedGroupId =
    (targetGroupId && groups.some((g) => g.id === targetGroupId) ? targetGroupId : groups[0]?.id) ?? '';
  if (!activateTab) {
    // 后台追加标签时保留原活动标签与焦点；只往现有组里追加，不改变用户的停靠区或分割方式。
    const nextNode = mapLayoutNode(dock, (group) => {
      if (group.id !== resolvedGroupId) {
        return group;
      }
      return { ...group, tabs: [...group.tabs, pane], activeTabId: group.activeTabId || pane.id };
    });
    return { node: nextNode ?? dock, groupId: resolvedGroupId };
  }

  if (placement === 'tab') {
    const nextNode = mapLayoutNode(dock, (group) => {
      if (group.id !== resolvedGroupId) {
        return group;
      }
      return {
        ...group,
        tabs: [...group.tabs, pane],
        activeTabId: pane.id,
      };
    });
    return {
      node: nextNode ?? { type: 'tabs', id: nextId('group'), tabs: [pane], activeTabId: pane.id },
      groupId: resolvedGroupId,
    };
  }

  const newGroupId = nextId('group');
  const newGroup: TabGroupNode = {
    type: 'tabs',
    id: newGroupId,
    tabs: [pane],
    activeTabId: pane.id,
  };
  const direction: SplitDirection = placement === 'left' || placement === 'right' ? 'horizontal' : 'vertical';
  const before = placement === 'left' || placement === 'top';

  const nextNode = mapLayoutNode(dock, (group) => {
    if (group.id !== resolvedGroupId) {
      return group;
    }
    return {
      type: 'split',
      id: nextId('split'),
      direction,
      ratios: [0.5, 0.5],
      children: before ? [newGroup, group] : [group, newGroup],
    };
  });

  return {
    node: nextNode ?? newGroup,
    groupId: newGroupId,
  };
}

/**
 * 在当前聚焦停靠区激活或新建指定类型窗口：
 * - 选中空格时优先填入该位置，其余情况下非 forceNew 操作优先激活已有同类型窗口；
 * - 否则在当前聚焦停靠区（或指定 targetArea）新建标签并聚焦。
 */
export function openOrActivatePane(
  state: WorkspaceLayoutState,
  kind: PaneKind,
  options?: {
    forceNew?: boolean;
    targetArea?: DockArea;
    title?: string;
    props?: PaneProps;
    /** 事件驱动的后台打开传 false，只追加新窗格，不改变当前标签或焦点。 */
    activate?: boolean;
  },
): WorkspaceLayoutState {
  const groups: TabGroupNode[] = [];
  collectGroupsInNode(state.docks[state.lastDockedArea], groups);
  const emptyTarget = !state.focusedPaneId && groups.some((g) => g.id === state.lastFocusedGroupId && !g.tabs.length);
  if (!options?.forceNew && !emptyTarget) {
    const inCurrentArea = findFirstPaneByKind(state, kind, state.lastDockedArea);
    if (inCurrentArea) {
      return focusPane({ ...state, maximizedPaneId: null }, inCurrentArea.id);
    }
    const existing = findFirstPaneByKind(state, kind);
    if (existing) {
      return focusPane({ ...state, maximizedPaneId: null }, existing.id);
    }
  }

  const pane = createPaneWindow(kind, {
    title: options?.title,
    props: options?.props,
  });
  const area = options?.targetArea ?? state.lastDockedArea ?? 'center';
  const preferredGroupId = area === state.lastDockedArea ? state.lastFocusedGroupId : null;
  const activate = options?.activate !== false;
  const inserted = insertPaneIntoDock(state.docks[area], pane, preferredGroupId, 'tab', activate);

  if (!activate) {
    return {
      ...state,
      docks: {
        ...state.docks,
        [area]: inserted.node,
      },
    };
  }

  return {
    ...state,
    docks: {
      ...state.docks,
      [area]: inserted.node,
    },
    focusedPaneId: pane.id,
    lastDockedArea: area,
    lastFocusedGroupId: inserted.groupId,
    maximizedPaneId: null,
  };
}

/**
 * 打开或聚焦设计稿预览窗口：
 * - 已有绑定同一稿件 ID 的窗口时聚焦它并更新标题与会话来源，不重复新建标签；
 * - 否则在右侧停靠区新建标签（首次打开即形成会话在左、预览在右的分屏），并聚焦。
 */
export function openOrFocusDesignPane(
  state: WorkspaceLayoutState,
  options: {
    designId: string;
    title: string;
    sessionId?: string;
    openId?: string;
    /** 0 为当前可编辑稿，大于 0 为历史只读版本；与稿件 ID 共同组成窗口去重键。 */
    revision?: number;
    /** 是否把焦点切到设计稿标签；事件驱动的后台打开可传 false 以免打断用户输入。 */
    activate?: boolean;
    /** 按关联会话重开时恢复上次窗口的视口、布局宽度与缩放。 */
    viewport?: string;
    width?: number;
    zoom?: number;
  },
): WorkspaceLayoutState {
  const designId = options.designId.trim();
  if (designId === '') {
    return state;
  }
  const rawRevision = options.revision ?? 0;
  const revision = Number.isFinite(rawRevision) && rawRevision > 0 ? Math.floor(rawRevision) : 0;
  const activate = options.activate !== false;
  const existing = getAllPanes(state).find(
    (pane) =>
      pane.kind === 'design' &&
      pane.props?.designId === designId &&
      (pane.props?.designRevision ?? 0) === revision,
  );
  if (existing) {
    const base = activate ? focusPane({ ...state, maximizedPaneId: null }, existing.id) : state;
    return updatePaneMeta(base, existing.id, {
      title: options.title,
      props: {
        designId,
        designRevision: revision,
        ...(options.sessionId ? { designSessionId: options.sessionId } : {}),
        ...(options.openId ? { designOpenId: options.openId } : {}),
      },
    });
  }

  const pane = createPaneWindow('design', {
    title: options.title,
    props: {
      designId,
      designRevision: revision,
      ...(options.sessionId ? { designSessionId: options.sessionId } : {}),
      ...(options.openId ? { designOpenId: options.openId } : {}),
      ...(options.viewport ? { designViewport: options.viewport } : {}),
      ...(typeof options.width === 'number' && Number.isFinite(options.width) ? { designWidth: options.width } : {}),
      ...(typeof options.zoom === 'number' && Number.isFinite(options.zoom) ? { designZoom: options.zoom } : {}),
    },
  });
  // 右侧停靠区尚未存在时直接作为右侧根标签；已有右侧内容时追加到右侧首个标签组。
  const targetArea: DockArea = 'right';
  const existingGroups: TabGroupNode[] = [];
  collectGroupsInNode(state.docks[targetArea], existingGroups);
  const targetGroupId = existingGroups[0]?.id ?? null;
  const inserted = insertPaneIntoDock(state.docks[targetArea], pane, targetGroupId, 'tab');

  return {
    ...state,
    docks: {
      ...state.docks,
      [targetArea]: inserted.node,
    },
    ...(activate
      ? {
          focusedPaneId: pane.id,
          lastDockedArea: targetArea,
          lastFocusedGroupId: inserted.groupId,
          maximizedPaneId: null,
        }
      : {}),
  };
}

/**
 * 把同稿的另一方案或修订在来源窗口右侧并排打开，用于当前稿与旧版双窗比较：
 * - 同一稿件 ID 与修订已打开时聚焦原窗口，不重复新建；
 * - 来源窗口停靠时在其所在标签组右侧分割；来源为浮动或缺失时落到右侧停靠区。
 */
export function openDesignPaneBeside(
  state: WorkspaceLayoutState,
  sourcePaneId: string,
  options: {
    designId: string;
    title: string;
    revision?: number;
    sessionId?: string;
  },
): WorkspaceLayoutState {
  const designId = options.designId.trim();
  if (designId === '') {
    return state;
  }
  const rawRevision = options.revision ?? 0;
  const revision = Number.isFinite(rawRevision) && rawRevision > 0 ? Math.floor(rawRevision) : 0;
  const existing = getAllPanes(state).find(
    (pane) =>
      pane.kind === 'design' &&
      pane.props?.designId === designId &&
      (pane.props?.designRevision ?? 0) === revision,
  );
  if (existing) {
    return focusPane({ ...state, maximizedPaneId: null }, existing.id);
  }

  const pane = createPaneWindow('design', {
    title: options.title,
    props: {
      designId,
      designRevision: revision,
      ...(options.sessionId ? { designSessionId: options.sessionId } : {}),
    },
  });

  const loc = findPaneLocation(state, sourcePaneId);
  if (loc && loc.mode === 'docked') {
    const inserted = insertPaneIntoDock(state.docks[loc.area], pane, loc.groupId, 'right');
    return {
      ...state,
      docks: {
        ...state.docks,
        [loc.area]: inserted.node,
      },
      focusedPaneId: pane.id,
      lastDockedArea: loc.area,
      lastFocusedGroupId: inserted.groupId,
      maximizedPaneId: null,
    };
  }

  const targetArea: DockArea = 'right';
  const existingGroups: TabGroupNode[] = [];
  collectGroupsInNode(state.docks[targetArea], existingGroups);
  const inserted = insertPaneIntoDock(
    state.docks[targetArea],
    pane,
    existingGroups[0]?.id ?? null,
    'tab',
  );
  return {
    ...state,
    docks: {
      ...state.docks,
      [targetArea]: inserted.node,
    },
    focusedPaneId: pane.id,
    lastDockedArea: targetArea,
    lastFocusedGroupId: inserted.groupId,
    maximizedPaneId: null,
  };
}

export function removeEmptyGroup(state: WorkspaceLayoutState, area: DockArea, groupId: string): WorkspaceLayoutState {
  const dock = mapLayoutNode(state.docks[area], (group) =>
    group.id === groupId && !group.tabs.length ? null : group,
  );
  const next = { ...state, docks: { ...state.docks, [area]: dock } };
  if (state.lastFocusedGroupId !== groupId) return next;
  const fallback = firstActivePaneInState(next);
  return fallback ? focusPane(next, fallback.id) : { ...next, lastFocusedGroupId: null };
}

export function closePane(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc || !loc.pane.closable) {
    return state;
  }

  let nextState: WorkspaceLayoutState;
  if (loc.mode === 'docked') {
    const res = removePaneFromNode(state.docks[loc.area], paneId);
    nextState = {
      ...state,
      docks: {
        ...state.docks,
        [loc.area]: res.node,
      },
      maximizedPaneId: state.maximizedPaneId === paneId ? null : state.maximizedPaneId,
    };
  } else {
    nextState = {
      ...state,
      floating: state.floating.filter((f) => f.window.id !== paneId),
      maximizedPaneId: state.maximizedPaneId === paneId ? null : state.maximizedPaneId,
    };
  }

  if (state.focusedPaneId === paneId) {
    const fallback = firstActivePaneInState(nextState);
    if (fallback) {
      return focusPane(nextState, fallback.id);
    }
    return {
      ...nextState,
      focusedPaneId: null,
      lastFocusedGroupId: firstGroupInArea(nextState, nextState.lastDockedArea)?.id ?? null,
    };
  }
  return nextState;
}

export function dockPaneToArea(
  state: WorkspaceLayoutState,
  paneId: string,
  targetArea: DockArea,
  target?: {
    groupId?: string;
    placement?: DropPlacement;
  },
): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }
  const placement = target?.placement ?? 'tab';

  // 如果已经在同一组且只是以标签页方式落回同一组，直接聚焦即可。
  if (
    loc.mode === 'docked' &&
    loc.area === targetArea &&
    placement === 'tab' &&
    (!target?.groupId || target.groupId === loc.groupId)
  ) {
    return focusPane({ ...state, maximizedPaneId: null }, paneId);
  }

  // 如果目标组只有当前窗口本身，不能自我分割。
  if (loc.mode === 'docked' && loc.area === targetArea && target?.groupId === loc.groupId && placement !== 'tab') {
    const groups: TabGroupNode[] = [];
    collectGroupsInNode(state.docks[loc.area], groups);
    const currentGroup = groups.find((g) => g.id === loc.groupId);
    if (currentGroup && currentGroup.tabs.length <= 1) {
      return focusPane({ ...state, maximizedPaneId: null }, paneId);
    }
  }

  let nextDocks = { ...state.docks };
  let nextFloating = state.floating;
  let movedPane: PaneWindow;

  if (loc.mode === 'docked') {
    const removed = removePaneFromNode(nextDocks[loc.area], paneId);
    if (!removed.removed) {
      return state;
    }
    movedPane = removed.removed;
    nextDocks = {
      ...nextDocks,
      [loc.area]: removed.node,
    };
  } else {
    movedPane = loc.pane;
    nextFloating = state.floating.filter((f) => f.window.id !== paneId);
  }

  const inserted = insertPaneIntoDock(nextDocks[targetArea], movedPane, target?.groupId, placement);
  nextDocks = {
    ...nextDocks,
    [targetArea]: inserted.node,
  };

  return {
    ...state,
    docks: nextDocks,
    floating: nextFloating,
    focusedPaneId: movedPane.id,
    lastDockedArea: targetArea,
    lastFocusedGroupId: inserted.groupId,
    maximizedPaneId: null,
  };
}

export function toggleFloatPane(
  state: WorkspaceLayoutState,
  paneId: string,
  workspaceSize?: { width: number; height: number },
): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }

  if (loc.mode === 'floating') {
    return dockPaneToArea(state, paneId, loc.item.prevDock ?? 'center');
  }

  const removed = removePaneFromNode(state.docks[loc.area], paneId);
  if (!removed.removed) {
    return state;
  }

  const wsW = Math.max(workspaceSize?.width ?? 960, MIN_FLOAT_WIDTH + 32);
  const wsH = Math.max(workspaceSize?.height ?? 600, MIN_FLOAT_HEIGHT + 32);
  const width = clamp(DEFAULT_FLOAT_WIDTH, MIN_FLOAT_WIDTH, Math.max(MIN_FLOAT_WIDTH, wsW - 48));
  const height = clamp(DEFAULT_FLOAT_HEIGHT, MIN_FLOAT_HEIGHT, Math.max(MIN_FLOAT_HEIGHT, wsH - 48));
  const cascade = (state.floating.length % 5) * 24;
  const x = clamp(Math.round((wsW - width) / 2) + cascade, 16, Math.max(16, wsW - width - 16));
  const y = clamp(Math.round((wsH - height) / 2) + cascade, 16, Math.max(16, wsH - height - 16));

  const floatWin: FloatingWindow = {
    window: removed.removed,
    x,
    y,
    width,
    height,
    maximized: false,
    zIndex: maxFloatingZIndex(state.floating) + 1,
    prevDock: loc.area,
  };

  return {
    ...state,
    docks: {
      ...state.docks,
      [loc.area]: removed.node,
    },
    floating: [...state.floating, floatWin],
    // 浮动前记下原停靠落点，浮动窗口标题栏的“重新停靠”据此回原处。
    paneSources: {
      ...state.paneSources,
      [paneId]: { area: loc.area, groupId: loc.groupId },
    },
    focusedPaneId: removed.removed.id,
    maximizedPaneId: state.maximizedPaneId === paneId ? null : state.maximizedPaneId,
  };
}

/* ==================== 独立窗口记录（跨屏停靠与恢复） ==================== */

function omitPaneSource(sources: Record<string, PaneSource>, paneId: string): Record<string, PaneSource> {
  if (!(paneId in sources)) {
    return sources;
  }
  const next = { ...sources };
  delete next[paneId];
  return next;
}

function sourceOfLocation(loc: PaneLocation | null): PaneSource | null {
  if (!loc) {
    return null;
  }
  if (loc.mode === 'docked') {
    return { area: loc.area, groupId: loc.groupId };
  }
  return { area: loc.item.prevDock ?? 'center' };
}

export function findPopoutByPaneId(state: WorkspaceLayoutState, paneId: string | null): PopoutRecord | null {
  if (!paneId) {
    return null;
  }
  return state.popouts.find((item) => item.paneId === paneId) ?? null;
}

export function findPopoutByPopoutId(state: WorkspaceLayoutState, popoutId: string | null): PopoutRecord | null {
  if (!popoutId) {
    return null;
  }
  return state.popouts.find((item) => item.popoutId === popoutId) ?? null;
}

/** 已移至独立窗口的同稿同修订记录；自动打开同稿时据此复用副屏窗口而不是再开一扇。 */
export function findPopoutByDesign(
  state: WorkspaceLayoutState,
  designId: string,
  revision: number,
): PopoutRecord | null {
  const id = designId.trim();
  if (id === '') {
    return null;
  }
  const normalized = Number.isFinite(revision) && revision > 0 ? Math.floor(revision) : 0;
  return (
    state.popouts.find(
      (item) =>
        item.kind === 'design' &&
        item.pane.props?.designId === id &&
        (typeof item.pane.props?.designRevision === 'number' ? item.pane.props.designRevision : 0) === normalized,
    ) ?? null
  );
}

/**
 * 登记一次移至独立窗口：来源位置与活动稿标识先落记录，窗格本体留在原处，
 * 子窗就绪（completePopoutTransfer）才真正转移；失败时 cancelPopoutTransfer 保留原窗格。
 */
export function beginPopoutTransfer(
  state: WorkspaceLayoutState,
  paneId: string,
  popoutId: string,
): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  const token = popoutId.trim();
  if (!loc || token === '') {
    return state;
  }
  const source = sourceOfLocation(loc);
  const record: PopoutRecord = {
    paneId,
    popoutId: token,
    kind: loc.pane.kind,
    title: loc.pane.title,
    pane: loc.pane,
    source,
    ready: false,
    restore: false,
  };
  return {
    ...state,
    popouts: [...state.popouts.filter((item) => item.paneId !== paneId), record],
    ...(source ? { paneSources: { ...state.paneSources, [paneId]: source } } : {}),
  };
}

/** 子窗就绪后完成转移：窗格只保留在独立窗口记录中，主窗口不再保留第二份活动稿。 */
export function completePopoutTransfer(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  const record = findPopoutByPaneId(state, paneId);
  if (!record || record.ready) {
    return state;
  }
  const loc = findPaneLocation(state, paneId);
  const pane = loc?.pane ?? record.pane;
  let next: WorkspaceLayoutState = {
    ...state,
    popouts: state.popouts.map((item) =>
      item.paneId === paneId ? { ...item, pane, title: pane.title, ready: true, restore: true } : item,
    ),
  };
  if (loc) {
    next = closePane(next, paneId);
  }
  return {
    ...next,
    paneSources: omitPaneSource(next.paneSources, paneId),
  };
}

/** 转移失败或子窗创建失败：撤销记录，窗格仍留在原位置可继续操作。 */
export function cancelPopoutTransfer(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  if (!findPopoutByPaneId(state, paneId)) {
    return state;
  }
  return {
    ...state,
    popouts: state.popouts.filter((item) => item.paneId !== paneId),
    paneSources: omitPaneSource(state.paneSources, paneId),
  };
}

/** 同步独立窗口内的稿件、修订、视口与缩放，保证回停后版本与视图一致。 */
export function updatePopoutPane(
  state: WorkspaceLayoutState,
  popoutId: string,
  patch: Partial<Pick<PaneWindow, 'title' | 'props'>>,
): WorkspaceLayoutState {
  const record = findPopoutByPopoutId(state, popoutId);
  if (!record) {
    return state;
  }
  return {
    ...state,
    popouts: state.popouts.map((item) =>
      item.popoutId === popoutId
        ? {
            ...item,
            ...(patch.title !== undefined ? { title: patch.title } : {}),
            pane: {
              ...item.pane,
              ...(patch.title !== undefined ? { title: patch.title } : {}),
              ...(patch.props !== undefined ? { props: { ...item.pane.props, ...patch.props } } : {}),
            },
          }
        : item,
    ),
  };
}

/** 记录独立窗口位置、尺寸与所在显示器，供重启后按原位置恢复。 */
export function updatePopoutBounds(
  state: WorkspaceLayoutState,
  popoutId: string,
  bounds: PopoutBounds,
): WorkspaceLayoutState {
  if (!findPopoutByPopoutId(state, popoutId)) {
    return state;
  }
  return {
    ...state,
    popouts: state.popouts.map((item) => (item.popoutId === popoutId ? { ...item, bounds } : item)),
  };
}

/** 重启后是否恢复该独立窗口；手动停靠或关闭后置 false，不再重弹。 */
export function setPopoutRestore(state: WorkspaceLayoutState, popoutId: string, restore: boolean): WorkspaceLayoutState {
  if (!findPopoutByPopoutId(state, popoutId)) {
    return state;
  }
  return {
    ...state,
    popouts: state.popouts.map((item) => (item.popoutId === popoutId ? { ...item, restore } : item)),
  };
}

function resolveDockArea(state: WorkspaceLayoutState, source: PaneSource | null): DockArea {
  if (source && state.docks[source.area] !== null) {
    return source.area;
  }
  for (const area of DOCK_ORDER) {
    if (state.docks[area] !== null) {
      return area;
    }
  }
  return 'center';
}

/**
 * 子窗关闭、恢复失败或手动重新停靠时把窗格放回工作区：
 * 原分组仍在就回原分组，原分组已消失就回该停靠区的有效位置，仍不可用时落到任一有效停靠区。
 */
export function dockPopoutPane(state: WorkspaceLayoutState, popoutId: string): WorkspaceLayoutState {
  const record = findPopoutByPopoutId(state, popoutId);
  if (!record) {
    return state;
  }
  const nextPopouts = state.popouts.filter((item) => item.popoutId !== popoutId);
  const base: WorkspaceLayoutState = { ...state, popouts: nextPopouts };
  // 同一窗格已在停靠区或浮动层时不再插入第二份。
  if (findPaneLocation(base, record.paneId)) {
    return { ...base, paneSources: omitPaneSource(base.paneSources, record.paneId) };
  }
  const area = resolveDockArea(base, record.source);
  const groups: TabGroupNode[] = [];
  collectGroupsInNode(base.docks[area], groups);
  const targetGroupId =
    record.source?.groupId && groups.some((group) => group.id === record.source?.groupId)
      ? record.source.groupId
      : (groups[0]?.id ?? null);
  const inserted = insertPaneIntoDock(base.docks[area], record.pane, targetGroupId, 'tab');
  return {
    ...base,
    docks: { ...base.docks, [area]: inserted.node },
    paneSources: omitPaneSource(base.paneSources, record.paneId),
    focusedPaneId: record.pane.id,
    lastDockedArea: area,
    lastFocusedGroupId: inserted.groupId,
    maximizedPaneId: null,
  };
}

/** 把窗格重新停靠回记录的来源位置；无来源或已在原处时只聚焦。 */
export function redockPane(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  const source = state.paneSources[paneId];
  const loc = findPaneLocation(state, paneId);
  if (!loc || !source) {
    return state;
  }
  if (loc.mode === 'docked' && loc.area === source.area && (!source.groupId || source.groupId === loc.groupId)) {
    return focusPane({ ...state, maximizedPaneId: null }, paneId);
  }
  return dockPaneToArea(
    state,
    paneId,
    source.area,
    source.groupId ? { groupId: source.groupId, placement: 'tab' } : undefined,
  );
}

/** 窗格是否仍可“重新停靠”回来源位置（来源存在且与当前位置不同）。 */
export function canRedockPane(state: WorkspaceLayoutState, paneId: string): boolean {
  const source = state.paneSources[paneId];
  const loc = findPaneLocation(state, paneId);
  if (!source || !loc) {
    return false;
  }
  if (loc.mode === 'docked') {
    return loc.area !== source.area || (source.groupId !== undefined && source.groupId !== loc.groupId);
  }
  return true;
}

/**
 * 上下分割（vertical，Ctrl+W s）或左右分割（horizontal，Ctrl+W v）：
 * - 若当前标签组有多个标签，则将当前标签拆入新分屏；
 * - 若当前标签组仅有一个标签，则新建同类型窗口放入新分屏，确保单窗口时分割立即可见。
 */
export function splitPane(
  state: WorkspaceLayoutState,
  paneId: string,
  direction: SplitDirection,
): WorkspaceLayoutState {
  // 4 格模式下禁止再次等分，避免无限嵌套细分。
  if (hasFourWaySplit(state)) {
    return state;
  }
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }

  if (loc.mode === 'floating') {
    const docked = dockPaneToArea(state, paneId, loc.item.prevDock ?? 'center');
    return splitPane(docked, paneId, direction);
  }

  let newFocusedId = paneId;
  let newGroupId = loc.groupId;

  const nextDock = mapLayoutNode(state.docks[loc.area], (group) => {
    if (group.id !== loc.groupId) {
      return group;
    }

    if (group.tabs.length > 1) {
      const targetTab = group.tabs.find((t) => t.id === paneId) ?? group.tabs[0];
      if (!targetTab) {
        return group;
      }
      const remaining = group.tabs.filter((t) => t.id !== targetTab.id);
      const splitGroupId = nextId('group');
      newGroupId = splitGroupId;
      newFocusedId = targetTab.id;
      const leftGroup: TabGroupNode = {
        ...group,
        tabs: remaining,
        activeTabId: remaining[0]?.id ?? '',
      };
      const rightGroup: TabGroupNode = {
        type: 'tabs',
        id: splitGroupId,
        tabs: [targetTab],
        activeTabId: targetTab.id,
      };
      return {
        type: 'split',
        id: nextId('split'),
        direction,
        ratios: [0.5, 0.5],
        children: [leftGroup, rightGroup],
      };
    }

    const basePane = group.tabs[0];
    if (!basePane) {
      return group;
    }
    const companion = createPaneWindow(basePane.kind);
    const splitGroupId = nextId('group');
    newGroupId = splitGroupId;
    newFocusedId = companion.id;
    const siblingGroup: TabGroupNode = {
      type: 'tabs',
      id: splitGroupId,
      tabs: [companion],
      activeTabId: companion.id,
    };
    return {
      type: 'split',
      id: nextId('split'),
      direction,
      ratios: [0.5, 0.5],
      children: [group, siblingGroup],
    };
  });

  return {
    ...state,
    docks: {
      ...state.docks,
      [loc.area]: nextDock,
    },
    focusedPaneId: newFocusedId,
    lastDockedArea: loc.area,
    lastFocusedGroupId: newGroupId,
    maximizedPaneId: null,
  };
}

export type WorkspaceLayoutMode = 'dock' | 'quad';

export function hasFourWaySplit(state: WorkspaceLayoutState): boolean {
  const containsGrid = (node: LayoutNode | null): boolean =>
    node?.type === 'split' && (node.linkedColumns === true || node.children.some(containsGrid));
  return DOCK_ORDER.some((area) => containsGrid(state.docks[area]));
}

export function getWorkspaceLayoutMode(state: WorkspaceLayoutState): WorkspaceLayoutMode {
  return hasFourWaySplit(state) ? 'quad' : 'dock';
}

function collectDockedPanes(state: WorkspaceLayoutState): PaneWindow[] {
  const panes: PaneWindow[] = [];
  const walk = (node: LayoutNode | null): void => {
    if (!node) return;
    if (node.type === 'tabs') {
      panes.push(...node.tabs);
      return;
    }
    for (const child of node.children) {
      walk(child);
    }
  };
  for (const area of DOCK_ORDER) {
    walk(state.docks[area]);
  }
  return panes;
}

/**
 * 在 Dock 模式与 4 格模式之间一键切换，保留所有已打开的停靠标签不丢失。
 */
export function setWorkspaceLayoutMode(
  state: WorkspaceLayoutState,
  mode: WorkspaceLayoutMode,
  preferredPaneId?: string | null,
): WorkspaceLayoutState {
  const current = getWorkspaceLayoutMode(state);
  if (current === mode) {
    return state;
  }

  const allDocked = collectDockedPanes(state);
  const targetId = preferredPaneId ?? state.focusedPaneId;

  if (mode === 'dock') {
    const activeTab = allDocked.find((p) => p.id === targetId) ?? allDocked[0] ?? createPaneWindow('session');
    const tabs = allDocked.length > 0 ? allDocked : [activeTab];
    const centerGroupId = nextId('group');
    return {
      ...state,
      docks: {
        center: {
          type: 'tabs',
          id: centerGroupId,
          tabs,
          activeTabId: activeTab.id,
        },
        right: null,
        bottom: null,
      },
      focusedPaneId: activeTab.id,
      lastDockedArea: 'center',
      lastFocusedGroupId: centerGroupId,
      maximizedPaneId: null,
    };
  }

  // 进入 4 格模式：将所有已停靠标签合理分配到 2×2 固定格子，清空侧边/底部 Dock 避免混叠。
  const primary = allDocked.find((p) => p.id === targetId) ?? allDocked[0] ?? createPaneWindow('session');
  const rest = allDocked.filter((p) => p.id !== primary.id);
  const slot0: PaneWindow[] = [primary];
  const slot1: PaneWindow[] = [];
  const slot2: PaneWindow[] = [];
  const slot3: PaneWindow[] = [];
  const slotTabs: [PaneWindow[], PaneWindow[], PaneWindow[], PaneWindow[]] = [slot0, slot1, slot2, slot3];
  for (let i = 0; i < rest.length; i++) {
    const item = rest[i];
    if (!item) continue;
    if (i === 0) slot1.push(item);
    else if (i === 1) slot2.push(item);
    else if (i === 2) slot3.push(item);
    else slot0.push(item);
  }
  const cells: TabGroupNode[] = slotTabs.map((tabs) => ({
    type: 'tabs',
    id: nextId('group'),
    keepEmpty: true,
    tabs,
    activeTabId: tabs[0]?.id ?? '',
  }));
  const rows = [0, 2].map((offset): SplitNode => ({
    type: 'split',
    id: nextId('split'),
    direction: 'horizontal',
    ratios: [0.5, 0.5],
    children: cells.slice(offset, offset + 2),
  }));
  return {
    ...state,
    docks: {
      center: {
        type: 'split',
        id: nextId('split'),
        direction: 'vertical',
        linkedColumns: true,
        ratios: [0.5, 0.5],
        children: rows,
      },
      right: null,
      bottom: null,
    },
    focusedPaneId: primary.id,
    lastDockedArea: 'center',
    lastFocusedGroupId: cells[0]?.id ?? null,
    maximizedPaneId: null,
  };
}

export function splitPaneIntoFour(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  if (hasFourWaySplit(state)) return state;
  const initial = findPaneLocation(state, paneId);
  if (initial?.mode === 'floating') {
    state = dockPaneToArea(state, paneId, initial.item.prevDock ?? 'center');
  }
  return setWorkspaceLayoutMode(state, 'quad', paneId);
}

export function toggleWorkspaceLayoutMode(
  state: WorkspaceLayoutState,
  preferredPaneId?: string | null,
): WorkspaceLayoutState {
  const nextMode: WorkspaceLayoutMode = hasFourWaySplit(state) ? 'dock' : 'quad';
  return setWorkspaceLayoutMode(state, nextMode, preferredPaneId);
}

export function toggleMaximizePane(state: WorkspaceLayoutState, paneId: string): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }
  if (loc.mode === 'floating') {
    const topZ = maxFloatingZIndex(state.floating);
    return {
      ...state,
      floating: state.floating.map((item) =>
        item.window.id === paneId
          ? {
              ...item,
              maximized: !item.maximized,
              zIndex: item.zIndex === topZ ? item.zIndex : topZ + 1,
            }
          : item,
      ),
      focusedPaneId: paneId,
    };
  }

  return {
    ...state,
    maximizedPaneId: state.maximizedPaneId === paneId ? null : paneId,
    focusedPaneId: paneId,
  };
}

export function setFloatingRect(
  state: WorkspaceLayoutState,
  paneId: string,
  rect: { x: number; y: number; width: number; height: number },
  bounds?: { width: number; height: number },
): WorkspaceLayoutState {
  const width = Math.max(MIN_FLOAT_WIDTH, Math.round(rect.width));
  const height = Math.max(MIN_FLOAT_HEIGHT, Math.round(rect.height));
  let x = Math.round(rect.x);
  let y = Math.round(rect.y);

  if (bounds && bounds.width > 0 && bounds.height > 0) {
    const minVisible = 80;
    x = clamp(x, -width + minVisible, Math.max(0, bounds.width - minVisible));
    y = clamp(y, 0, Math.max(0, bounds.height - 32));
  }

  return {
    ...state,
    floating: state.floating.map((item) =>
      item.window.id === paneId
        ? {
            ...item,
            x,
            y,
            width,
            height,
            maximized: false,
          }
        : item,
    ),
  };
}

export function moveFloatingPane(
  state: WorkspaceLayoutState,
  paneId: string,
  dx: number,
  dy: number,
  bounds?: { width: number; height: number },
): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc || loc.mode !== 'floating') {
    return state;
  }
  return setFloatingRect(
    state,
    paneId,
    {
      x: loc.item.x + dx,
      y: loc.item.y + dy,
      width: loc.item.width,
      height: loc.item.height,
    },
    bounds,
  );
}

function withResizedChildren(node: SplitNode, children: LayoutNode[]): SplitNode {
  if (!node.linkedColumns) return { ...node, children };
  const resized = children.find((child, index) => {
    const before = node.children[index];
    return child.type === 'split' && before?.type === 'split' && child.ratios !== before.ratios;
  });
  if (resized?.type !== 'split') return { ...node, children };
  return {
    ...node,
    children: children.map((row) =>
      row.type === 'split' ? { ...row, ratios: resized.ratios } : row,
    ),
  };
}

function adjustSplitAxisForPane(
  node: LayoutNode | null,
  paneId: string,
  direction: SplitDirection,
  delta: number,
): { node: LayoutNode | null; adjusted: boolean } {
  if (!node) {
    return { node: null, adjusted: false };
  }
  if (node.type === 'tabs') {
    return { node, adjusted: false };
  }

  let childIndex = -1;
  for (let i = 0; i < node.children.length; i += 1) {
    const child = node.children[i] ?? null;
    if (findPaneInNode(child, 'center', paneId)) {
      childIndex = i;
      break;
    }
  }
  if (childIndex < 0) {
    return { node, adjusted: false };
  }

  // 先尝试调整更内层的同向分割。
  const targetChild = node.children[childIndex] ?? null;
  const inner = adjustSplitAxisForPane(targetChild, paneId, direction, delta);
  if (inner.adjusted && inner.node) {
    const nextChildren = [...node.children];
    nextChildren[childIndex] = inner.node;
    return {
      node: withResizedChildren(node, nextChildren),
      adjusted: true,
    };
  }

  if (node.direction !== direction || node.children.length < 2) {
    return { node, adjusted: false };
  }

  const neighborIndex = childIndex < node.children.length - 1 ? childIndex + 1 : childIndex - 1;
  const nextRatios = normalizeRatios(node.ratios, node.children.length);
  const current = nextRatios[childIndex] ?? 0.5;
  const neighbor = nextRatios[neighborIndex] ?? 0.5;
  const pairSum = current + neighbor;
  const nextCurrent = clamp(current + delta, MIN_SPLIT_RATIO, Math.max(MIN_SPLIT_RATIO, pairSum - MIN_SPLIT_RATIO));
  nextRatios[childIndex] = nextCurrent;
  nextRatios[neighborIndex] = Math.max(MIN_SPLIT_RATIO, pairSum - nextCurrent);

  return {
    node: {
      ...node,
      ratios: normalizeRatios(nextRatios, node.children.length),
    },
    adjusted: true,
  };
}

/** 键盘 Ctrl+W + / - / < / > 调整高度或宽度（同时支持浮动窗口与停靠区/分屏比例）。 */
export function resizeFocusedPane(
  state: WorkspaceLayoutState,
  paneId: string,
  axis: 'width' | 'height',
  deltaSign: 1 | -1,
  bounds?: { width: number; height: number },
): WorkspaceLayoutState {
  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }

  if (loc.mode === 'floating') {
    const step = 40 * deltaSign;
    return setFloatingRect(
      state,
      paneId,
      {
        x: loc.item.x,
        y: loc.item.y,
        width: loc.item.width + (axis === 'width' ? step : 0),
        height: loc.item.height + (axis === 'height' ? step : 0),
      },
      bounds,
    );
  }

  const ratioDelta = 0.05 * deltaSign;
  const splitDir: SplitDirection = axis === 'width' ? 'horizontal' : 'vertical';
  const splitAdjusted = adjustSplitAxisForPane(state.docks[loc.area], paneId, splitDir, ratioDelta);
  if (splitAdjusted.adjusted && splitAdjusted.node) {
    return {
      ...state,
      docks: {
        ...state.docks,
        [loc.area]: splitAdjusted.node,
      },
    };
  }

  if (axis === 'width' && state.docks.right !== null) {
    // 若焦点在 center，增加宽度等于缩小 rightRatio；若焦点在 right，增加宽度等于增大 rightRatio。
    const signed = loc.area === 'right' ? ratioDelta : -ratioDelta;
    return updateDockRatio(state, 'right', state.dockRatios.right + signed);
  }
  if (axis === 'height' && state.docks.bottom !== null) {
    const signed = loc.area === 'bottom' ? ratioDelta : -ratioDelta;
    return updateDockRatio(state, 'bottom', state.dockRatios.bottom + signed);
  }
  return state;
}

export function updateDockRatio(
  state: WorkspaceLayoutState,
  which: 'right' | 'bottom',
  ratio: number,
): WorkspaceLayoutState {
  const next = clamp(ratio, MIN_DOCK_RATIO, MAX_DOCK_RATIO);
  if (Math.abs(state.dockRatios[which] - next) < 0.0005) {
    return state;
  }
  return {
    ...state,
    dockRatios: {
      ...state.dockRatios,
      [which]: next,
    },
  };
}

function updateSplitRatiosInNode(
  node: LayoutNode | null,
  splitId: string,
  nextRatios: readonly number[],
): LayoutNode | null {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    return node;
  }
  if (node.id === splitId) {
    return {
      ...node,
      ratios: normalizeRatios(nextRatios, node.children.length),
    };
  }
  let changed = false;
  const nextChildren = node.children.map((child) => {
    const updated = updateSplitRatiosInNode(child, splitId, nextRatios);
    if (updated !== child) {
      changed = true;
    }
    return updated ?? child;
  });
  return changed ? withResizedChildren(node, nextChildren) : node;
}

export function updateSplitRatios(
  state: WorkspaceLayoutState,
  area: DockArea,
  splitId: string,
  nextRatios: readonly number[],
): WorkspaceLayoutState {
  const updated = updateSplitRatiosInNode(state.docks[area], splitId, nextRatios);
  if (updated === state.docks[area]) {
    return state;
  }
  return {
    ...state,
    docks: {
      ...state.docks,
      [area]: updated,
    },
  };
}

/** Tab / Shift+Tab 在全部已打开窗口间循环切换焦点。 */
export function cycleFocus(state: WorkspaceLayoutState, reverse = false): WorkspaceLayoutState {
  const panes = getAllPanes(state);
  if (panes.length === 0) {
    return state;
  }
  const currentIdx = panes.findIndex((p) => p.id === state.focusedPaneId);
  const nextIdx =
    currentIdx < 0
      ? 0
      : (currentIdx + (reverse ? -1 : 1) + panes.length) % panes.length;
  const target = panes[nextIdx];
  return target ? focusPane(state, target.id) : state;
}

/**
 * Ctrl+W h/j/k/l 方向切焦点：
 * 优先按实际渲染的窗口几何中心做方向最近邻匹配；若当前方向没有其他可见窗口，则在同组标签内回退切换。
 */
export function moveFocusByDirection(
  state: WorkspaceLayoutState,
  direction: FocusDirection,
  paneRects: ReadonlyMap<string, DOMRect>,
): WorkspaceLayoutState {
  const currentId = state.focusedPaneId;
  if (!currentId) {
    return cycleFocus(state, false);
  }
  const currentRect = paneRects.get(currentId);
  if (currentRect) {
    const cx = currentRect.left + currentRect.width / 2;
    const cy = currentRect.top + currentRect.height / 2;
    let bestId: string | null = null;
    let bestScore = Number.POSITIVE_INFINITY;

    for (const [candidateId, rect] of paneRects.entries()) {
      if (candidateId === currentId || rect.width <= 0 || rect.height <= 0) {
        continue;
      }
      const tx = rect.left + rect.width / 2;
      const ty = rect.top + rect.height / 2;
      const dx = tx - cx;
      const dy = ty - cy;

      let primary = 0;
      let orthogonal = 0;
      if (direction === 'left') {
        if (dx >= -8) continue;
        primary = -dx;
        orthogonal = Math.abs(dy);
      } else if (direction === 'right') {
        if (dx <= 8) continue;
        primary = dx;
        orthogonal = Math.abs(dy);
      } else if (direction === 'up') {
        if (dy >= -8) continue;
        primary = -dy;
        orthogonal = Math.abs(dx);
      } else {
        if (dy <= 8) continue;
        primary = dy;
        orthogonal = Math.abs(dx);
      }

      const score = primary + orthogonal * 2.2;
      if (score < bestScore) {
        bestScore = score;
        bestId = candidateId;
      }
    }

    if (bestId) {
      return focusPane(state, bestId);
    }
  }

  // 几何未命中时：左右方向允许在同一标签组内切换前后标签。
  const loc = findPaneLocation(state, currentId);
  if (loc && loc.mode === 'docked' && (direction === 'left' || direction === 'right')) {
    const groups: TabGroupNode[] = [];
    collectGroupsInNode(state.docks[loc.area], groups);
    const group = groups.find((g) => g.id === loc.groupId);
    if (group && group.tabs.length > 1) {
      const step = direction === 'right' ? 1 : -1;
      const nextTab = group.tabs[(loc.tabIndex + step + group.tabs.length) % group.tabs.length];
      if (nextTab) {
        return focusPane(state, nextTab.id);
      }
    }
  }

  return state;
}

export function updatePaneMeta(
  state: WorkspaceLayoutState,
  paneId: string,
  patch: Partial<Pick<PaneWindow, 'title' | 'unread' | 'failed' | 'props'>>,
): WorkspaceLayoutState {
  const applyPatch = (pane: PaneWindow): PaneWindow => ({
    ...pane,
    ...(patch.title !== undefined ? { title: patch.title } : {}),
    ...(patch.unread !== undefined ? { unread: patch.unread } : {}),
    ...(patch.failed !== undefined ? { failed: patch.failed } : {}),
    ...(patch.props !== undefined ? { props: { ...pane.props, ...patch.props } } : {}),
  });

  const loc = findPaneLocation(state, paneId);
  if (!loc) {
    return state;
  }
  if (loc.mode === 'docked') {
    return {
      ...state,
      docks: {
        ...state.docks,
        [loc.area]: updatePaneInNode(state.docks[loc.area], paneId, applyPatch),
      },
    };
  }
  return {
    ...state,
    floating: state.floating.map((item) =>
      item.window.id === paneId ? { ...item, window: applyPatch(item.window) } : item,
    ),
  };
}

/* ==================== 序列化与反序列化（兼容旧格式 { navCollapsed }） ==================== */

function serializePaneProps(props: PaneProps | undefined): { [key: string]: JsonValue } | undefined {
  if (!props) {
    return undefined;
  }
  const out: { [key: string]: JsonValue } = {};
  let hasEntry = false;
  for (const [key, value] of Object.entries(props)) {
    // 预览认领标识属于一次打开过程的运行时状态，重开稿件时重新获取，不写入持久化布局。
    if (key === 'designOpenId') {
      continue;
    }
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
      out[key] = value;
      hasEntry = true;
    }
  }
  return hasEntry ? out : undefined;
}

function serializePaneWindow(pane: PaneWindow): { [key: string]: JsonValue } {
  const out: { [key: string]: JsonValue } = {
    id: pane.id,
    kind: pane.kind,
    title: pane.title,
    closable: pane.closable,
  };
  if (pane.unread) {
    out.unread = true;
  }
  if (pane.failed) {
    out.failed = true;
  }
  const props = serializePaneProps(pane.props);
  if (props) {
    out.props = props;
  }
  return out;
}

function serializeLayoutNode(node: LayoutNode | null): JsonValue {
  if (!node) {
    return null;
  }
  if (node.type === 'tabs') {
    return {
      type: 'tabs',
      id: node.id,
      activeTabId: node.activeTabId,
      ...(node.keepEmpty ? { keepEmpty: true } : {}),
      tabs: node.tabs.map(serializePaneWindow),
    };
  }
  return {
    type: 'split',
    id: node.id,
    direction: node.direction,
    ...(node.linkedColumns ? { linkedColumns: true } : {}),
    ratios: node.ratios.map((r) => Number(r.toFixed(4))),
    children: node.children.map(serializeLayoutNode),
  };
}

export function serializeLayout(state: WorkspaceLayoutState): JsonValue {
  return {
    version: LAYOUT_SCHEMA_VERSION,
    navCollapsed: state.navCollapsed,
    docks: {
      center: serializeLayoutNode(state.docks.center),
      right: serializeLayoutNode(state.docks.right),
      bottom: serializeLayoutNode(state.docks.bottom),
    },
    dockRatios: {
      right: Number(clamp(state.dockRatios.right, MIN_DOCK_RATIO, MAX_DOCK_RATIO).toFixed(4)),
      bottom: Number(clamp(state.dockRatios.bottom, MIN_DOCK_RATIO, MAX_DOCK_RATIO).toFixed(4)),
    },
    floating: state.floating.map((item) => {
      const obj: { [key: string]: JsonValue } = {
        window: serializePaneWindow(item.window),
        x: Math.round(item.x),
        y: Math.round(item.y),
        width: Math.max(MIN_FLOAT_WIDTH, Math.round(item.width)),
        height: Math.max(MIN_FLOAT_HEIGHT, Math.round(item.height)),
        maximized: item.maximized,
        zIndex: item.zIndex,
      };
      if (item.prevDock) {
        obj.prevDock = item.prevDock;
      }
      return obj;
    }),
    popouts: state.popouts.map((item) => {
      const obj: { [key: string]: JsonValue } = {
        paneId: item.paneId,
        popoutId: item.popoutId,
        kind: item.kind,
        title: item.title,
        pane: serializePaneWindow(item.pane),
        ready: item.ready,
        restore: item.restore,
      };
      if (item.source) {
        obj.source = {
          area: item.source.area,
          ...(item.source.groupId ? { groupId: item.source.groupId } : {}),
        };
      }
      if (item.bounds) {
        obj.bounds = {
          x: Math.round(item.bounds.x),
          y: Math.round(item.bounds.y),
          width: Math.round(item.bounds.width),
          height: Math.round(item.bounds.height),
          maximized: item.bounds.maximized,
          monitorId: item.bounds.monitorId,
        };
      }
      return obj;
    }),
    paneSources: (() => {
      const out: { [key: string]: JsonValue } = {};
      for (const [paneId, source] of Object.entries(state.paneSources)) {
        out[paneId] = {
          area: source.area,
          ...(source.groupId ? { groupId: source.groupId } : {}),
        };
      }
      return out;
    })(),
    focusedPaneId: state.focusedPaneId,
    lastDockedArea: state.lastDockedArea,
    lastFocusedGroupId: state.lastFocusedGroupId,
  };
}

function deserializePaneProps(raw: unknown): PaneProps | undefined {
  const rec = asRecord(raw);
  if (!rec) {
    return undefined;
  }
  const out: PaneProps = {};
  let hasEntry = false;
  for (const [key, value] of Object.entries(rec)) {
    // 认领标识不落盘，旧布局即使携带也丢弃，避免复用过期的打开认领。
    if (key === 'designOpenId') {
      continue;
    }
    if (typeof value === 'string' || typeof value === 'number' || typeof value === 'boolean') {
      out[key] = value;
      hasEntry = true;
    }
  }
  return hasEntry ? out : undefined;
}

/** 旧布局里定时任务与任务清单窗口的标题仍是改名前的中文名，恢复时统一换成当前名称，避免标签页残留旧称。 */
function normalizePaneTitle(kind: PaneKind, savedTitle: string): string {
  const trimmed = savedTitle.trim();
  if (
    trimmed === '' ||
    (kind === 'automation' && trimmed === '自动化') ||
    (kind === 'slices' && (trimmed === '切片' || trimmed === '切片清单'))
  ) {
    return defaultTitleForKind(kind);
  }
  return trimmed;
}

function deserializePaneWindow(raw: unknown, seenIds: Set<string>): PaneWindow | null {
  const rec = asRecord(raw);
  // 旧布局中的渠道窗格（kind === 'providers'）已收敛为全局弹窗，恢复时跳过并在上层折叠空分支。
  if (!rec || !isPaneKind(rec.kind)) {
    return null;
  }
  const kind = rec.kind;
  let id = readString(rec.id)?.trim() || nextId(`pane-${kind}`);
  if (seenIds.has(id)) {
    id = nextId(`pane-${kind}`);
  }
  seenIds.add(id);

  const title = normalizePaneTitle(kind, readString(rec.title) ?? '');
  const closable = readBoolean(rec.closable) ?? true;
  const unread = readBoolean(rec.unread);
  const failed = readBoolean(rec.failed);
  const props = deserializePaneProps(rec.props);

  return {
    id,
    kind,
    title,
    closable,
    ...(unread ? { unread: true } : {}),
    ...(failed ? { failed: true } : {}),
    ...(props ? { props } : {}),
  };
}

function deserializeLayoutNode(
  raw: unknown,
  seenPaneIds: Set<string>,
  seenNodeIds: Set<string>,
): LayoutNode | null {
  const rec = asRecord(raw);
  if (!rec) {
    return null;
  }
  const nodeType = readString(rec.type);
  if (nodeType === 'tabs') {
    const rawTabs = readArray(rec.tabs);
    if (!rawTabs) {
      return null;
    }
    const tabs: PaneWindow[] = [];
    for (const item of rawTabs) {
      const pane = deserializePaneWindow(item, seenPaneIds);
      if (pane) {
        tabs.push(pane);
      }
    }
    if (rec.keepEmpty !== true && tabs.length === 0) {
      return null;
    }
    let id = readString(rec.id)?.trim() || nextId('group');
    if (seenNodeIds.has(id)) {
      id = nextId('group');
    }
    seenNodeIds.add(id);

    const activeRaw = readString(rec.activeTabId) ?? '';
    const activeTabId = tabs.some((t) => t.id === activeRaw) ? activeRaw : (tabs[0]?.id ?? '');
    return {
      type: 'tabs',
      id,
      ...(rec.keepEmpty === true ? { keepEmpty: true } : {}),
      tabs,
      activeTabId,
    };
  }

  if (nodeType === 'split') {
    const dir = readString(rec.direction);
    const direction: SplitDirection = dir === 'vertical' ? 'vertical' : 'horizontal';
    const rawChildren = readArray(rec.children);
    if (!rawChildren) {
      return null;
    }
    const rawRatios = readArray(rec.ratios) ?? [];
    const children: LayoutNode[] = [];
    const ratios: number[] = [];
    for (let i = 0; i < rawChildren.length; i += 1) {
      const child = deserializeLayoutNode(rawChildren[i], seenPaneIds, seenNodeIds);
      if (child) {
        children.push(child);
        ratios.push(readNumber(rawRatios[i]) ?? 1);
      }
    }
    if (children.length === 0) {
      return null;
    }
    if (children.length === 1) {
      return children[0] ?? null;
    }
    let id = readString(rec.id)?.trim() || nextId('split');
    if (seenNodeIds.has(id)) {
      id = nextId('split');
    }
    seenNodeIds.add(id);
    return {
      type: 'split',
      id,
      direction,
      ...(rec.linkedColumns === true ? { linkedColumns: true } : {}),
      ratios: normalizeRatios(ratios, children.length),
      children,
    };
  }

  return null;
}

export function deserializeLayout(raw: unknown): WorkspaceLayoutState {
  const rec = asRecord(raw);
  if (!rec) {
    return createDefaultLayout(false);
  }
  const navCollapsed = readBoolean(rec.navCollapsed) ?? false;

  // 兼容旧格式 { navCollapsed: boolean }：直接生成默认布局并保留导航收起状态。
  const docksRec = asRecord(rec.docks);
  if (!docksRec) {
    return createDefaultLayout(navCollapsed);
  }

  const seenPaneIds = new Set<string>();
  const seenNodeIds = new Set<string>();

  const docks: Record<DockArea, LayoutNode | null> = {
    center: normalizeLayoutNode(deserializeLayoutNode(docksRec.center, seenPaneIds, seenNodeIds)),
    right: normalizeLayoutNode(deserializeLayoutNode(docksRec.right, seenPaneIds, seenNodeIds)),
    bottom: normalizeLayoutNode(deserializeLayoutNode(docksRec.bottom, seenPaneIds, seenNodeIds)),
  };

  const ratiosRec = asRecord(rec.dockRatios);
  const dockRatios: DockRatios = {
    right: clamp(readNumber(ratiosRec?.right) ?? DEFAULT_RIGHT_RATIO, MIN_DOCK_RATIO, MAX_DOCK_RATIO),
    bottom: clamp(readNumber(ratiosRec?.bottom) ?? DEFAULT_BOTTOM_RATIO, MIN_DOCK_RATIO, MAX_DOCK_RATIO),
  };

  const floating: FloatingWindow[] = [];
  let nextZ = 1;
  for (const item of readArray(rec.floating) ?? []) {
    const fRec = asRecord(item);
    if (!fRec) {
      continue;
    }
    const win = deserializePaneWindow(fRec.window, seenPaneIds);
    if (!win) {
      continue;
    }
    const zIndex = Math.max(1, Math.round(readNumber(fRec.zIndex) ?? nextZ));
    nextZ = Math.max(nextZ + 1, zIndex + 1);
    const prevDockRaw = fRec.prevDock;
    floating.push({
      window: win,
      x: Math.round(readNumber(fRec.x) ?? 80),
      y: Math.round(readNumber(fRec.y) ?? 60),
      width: Math.max(MIN_FLOAT_WIDTH, Math.round(readNumber(fRec.width) ?? DEFAULT_FLOAT_WIDTH)),
      height: Math.max(MIN_FLOAT_HEIGHT, Math.round(readNumber(fRec.height) ?? DEFAULT_FLOAT_HEIGHT)),
      maximized: readBoolean(fRec.maximized) ?? false,
      zIndex,
      ...(isDockArea(prevDockRaw) ? { prevDock: prevDockRaw } : {}),
    });
  }

  if (docks.center === null && docks.right === null && docks.bottom === null && floating.length === 0) {
    return createDefaultLayout(navCollapsed);
  }

  // 独立窗口记录：旧布局或失效数据一律丢弃，不留下无法回到工作区的空壳。
  const seenPopoutPanes = new Set<string>();
  const popouts: PopoutRecord[] = [];
  for (const item of readArray(rec.popouts) ?? []) {
    const pRec = asRecord(item);
    if (!pRec) {
      continue;
    }
    const paneId = readString(pRec.paneId)?.trim() ?? '';
    const popoutId = readString(pRec.popoutId)?.trim() ?? '';
    // 窗格仍在主窗口（转移未完成）或记录重号时丢弃该记录，只保留一份活动稿。
    if (paneId === '' || popoutId === '' || seenPopoutPanes.has(paneId) || seenPaneIds.has(paneId)) {
      continue;
    }
    const pane = deserializePaneWindow({ ...(asRecord(pRec.pane) ?? {}), id: paneId }, seenPaneIds);
    if (!pane) {
      continue;
    }
    seenPopoutPanes.add(paneId);
    const sourceRec = asRecord(pRec.source);
    const sourceArea = sourceRec?.area;
    const sourceGroupId = readString(sourceRec?.groupId);
    const boundsRec = asRecord(pRec.bounds);
    const bounds =
      boundsRec &&
      readNumber(boundsRec.x) !== undefined &&
      readNumber(boundsRec.y) !== undefined &&
      readNumber(boundsRec.width) !== undefined &&
      readNumber(boundsRec.height) !== undefined
        ? {
            x: Math.round(readNumber(boundsRec.x) ?? 0),
            y: Math.round(readNumber(boundsRec.y) ?? 0),
            width: Math.max(1, Math.round(readNumber(boundsRec.width) ?? 0)),
            height: Math.max(1, Math.round(readNumber(boundsRec.height) ?? 0)),
            maximized: readBoolean(boundsRec.maximized) ?? false,
            monitorId: readString(boundsRec.monitorId) ?? '',
          }
        : undefined;
    popouts.push({
      paneId,
      popoutId,
      kind: pane.kind,
      title: normalizePaneTitle(pane.kind, readString(pRec.title) ?? pane.title),
      pane,
      source: isDockArea(sourceArea)
        ? { area: sourceArea, ...(sourceGroupId ? { groupId: sourceGroupId } : {}) }
        : null,
      // 子窗每次启动都需重新就绪确认；记录只承载恢复意图与位置。
      ready: false,
      restore: readBoolean(pRec.restore) ?? false,
      ...(bounds ? { bounds } : {}),
    });
  }

  const paneSources: Record<string, PaneSource> = {};
  const sourcesRec = asRecord(rec.paneSources);
  for (const [paneId, raw] of Object.entries(sourcesRec ?? {})) {
    const sRec = asRecord(raw);
    if (!sRec || !isDockArea(sRec.area)) {
      continue;
    }
    const groupId = readString(sRec.groupId);
    paneSources[paneId] = { area: sRec.area, ...(groupId ? { groupId } : {}) };
  }

  const lastDockedArea: DockArea = isDockArea(rec.lastDockedArea) ? rec.lastDockedArea : 'center';
  const rawFocusedId = readString(rec.focusedPaneId) ?? null;
  const rawLastGroupId = readString(rec.lastFocusedGroupId) ?? null;

  const baseState: WorkspaceLayoutState = {
    version: LAYOUT_SCHEMA_VERSION,
    navCollapsed,
    docks,
    dockRatios,
    floating,
    popouts,
    paneSources,
    focusedPaneId: rawFocusedId,
    lastDockedArea,
    lastFocusedGroupId: rawLastGroupId,
    maximizedPaneId: null,
  };

  const groups: TabGroupNode[] = [];
  collectGroupsInNode(docks[lastDockedArea], groups);
  if (!rawFocusedId && groups.some((group) => group.id === rawLastGroupId && !group.tabs.length)) {
    return baseState;
  }
  const validFocused = findPaneLocation(baseState, rawFocusedId);
  if (validFocused) {
    return {
      ...baseState,
      lastDockedArea: validFocused.mode === 'docked' ? validFocused.area : lastDockedArea,
      lastFocusedGroupId:
        validFocused.mode === 'docked'
          ? validFocused.groupId
          : (firstGroupInArea(baseState, lastDockedArea)?.id ?? null),
    };
  }

  const fallbackPane = firstActivePaneInState(baseState);
  const fallbackLoc = fallbackPane ? findPaneLocation(baseState, fallbackPane.id) : null;
  const resolvedArea: DockArea =
    fallbackLoc?.mode === 'docked'
      ? fallbackLoc.area
      : docks[lastDockedArea]
        ? lastDockedArea
        : docks.center
          ? 'center'
          : docks.right
            ? 'right'
            : docks.bottom
              ? 'bottom'
              : 'center';
  return {
    ...baseState,
    focusedPaneId: fallbackPane?.id ?? null,
    lastDockedArea: resolvedArea,
    lastFocusedGroupId:
      fallbackLoc?.mode === 'docked'
        ? fallbackLoc.groupId
        : (firstGroupInArea(baseState, resolvedArea)?.id ?? null),
  };
}
