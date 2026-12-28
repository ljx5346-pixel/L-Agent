import { TitleBar } from './layout/TitleBar';
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from 'react';
import { bootstrap, openNewWindow, openWorkspaceIn, type WorkspaceApp, rpc, setWindowTitle, subscribeEvents, switchWindowWorkspace } from './api/client';
import { selectionArchiveList, selectionDecisionGet } from './api/selection';
import {
  configurePopoutHostFromBootstrap,
  parseDisplayChangedEvent,
  parsePopoutEvent,
  popoutControl,
  popoutBootstrap,
  popoutDock,
  popoutOpen,
  popoutList,
  popoutReady,
  popoutSetTitle,
  postPopoutChannel,
  subscribePopoutChannel,
  TOPIC_POPOUT_BOUNDS,
  TOPIC_POPOUT_CLOSED,
  TOPIC_POPOUT_FAILED,
  TOPIC_POPOUT_OPENED,
  TOPIC_POPOUT_READY,
  TOPIC_WINDOW_DISPLAY_CHANGED,
  type PopoutChannelMessage,
  type PopoutAction,
  type PopoutHostInfo,
} from './api/popout';
import {
  clearClaimedPreviews,
  configureDesignHostFromBootstrap,
  designBindWorkspace,
  designPreviewClaim,
  isDesignWorkspaceConflict,
  isTrustedPreviewUrl,
  parseDesignPreviewOpenEvent,
  rememberClaimedPreview,
  sameWorkspacePath,
  TOPIC_DESIGN_PREVIEW_CLOSED,
  TOPIC_DESIGN_PREVIEW_OPEN,
  TOPIC_DESIGN_PREVIEW_STATUS,
  type DesignSummary,
} from './api/design';
import {
  createDesignReference,
  createConfirmedDesignReference,
  type DesignConfirmedReference,
  type DesignReference,
  type DesignSelectionSnapshot,
} from './views/design/designReference';
import {
  asRecord,
  readString,
  errorText,
  parseDispatchFinishedEvent,
  parseDispatchRecord,
  parseSessionMeta,
  parseSkin,
  parseStatusSnapshot,
  parseTaskUpdatedEvent,
  parseTerminalMeta,
  parseTerminalList,
  parseTerminalListChangedEvent,
  parseWorkspaceList,
} from './api/parse';
import {
  DISPATCH_STATUS_QUEUED,
  DISPATCH_STATUS_RUNNING,
  isExternalTaskExecutor,
  RPC_METHODS,
  SESSION_MODE_INTERACTIVE,
  SKIN_NIGHT,
  cycleSkin,
  TOPIC_BRIDGE_DISCONNECTED,
  TOPIC_BRIDGE_RECONNECTED,
  TOPIC_CONFIG_CHANGED,
  TOPIC_DISPATCH_FINISHED,
  TOPIC_DISPATCH_UPDATED,
  TOPIC_EVENTS_OVERFLOW,
  TOPIC_LOGWATCH_LINE,
  TOPIC_LOGWATCH_STATUS,
  TOPIC_LEDGER_COMM,
  TOPIC_LEDGER_UPDATED,
  TOPIC_PROVIDER_LOGIN,
  TOPIC_PROVIDERS_CHANGED,
  TOPIC_REFRESH_LOG,
  TOPIC_SESSION_APPROVAL,
  TOPIC_SESSION_CREATED,
  TOPIC_SESSION_EVENT,
  TOPIC_SESSION_QUESTION,
  TOPIC_SESSION_STREAM,
  TOPIC_SESSION_UPDATED,
  TOPIC_SLICES_CHANGED,
  TOPIC_STATUS_CHANGED,
  TOPIC_TASK_FINISHED,
  TOPIC_TASK_UPDATED,
  TOPIC_TERMINAL_LIST,
  TOPIC_TERMINAL_OUTPUT,
  TOPIC_TERMINAL_STATUS,
  TOPIC_WORKSPACE_CHANGED,
  type BootstrapInfo,
  type ApiEvent,
  type ExternalMainAgentPreset,
  type LogStreamMeta,
  type SelectionArchiveItem,
  type SelectionArchiveRun,
  type TerminalMeta,
  type ToolConversation,
  type ApprovalPolicy,
  type Skin,
  type StatusField,
  type WorkspaceItem,
} from './api/types';
import {
  MainAgentDialog,
  Maximize2,
  Minimize2,
  Minus,
  Plug,
  StatusGlyph,
  ToastStack,
  X,
  type MyAgentSelection,
  type StatusKind,
  type ToastItem,
  type ToastLevel,
} from './components';
import { AppShell, TerminalPicker, type NavId } from './layout/AppShell';
import { useRecentHistory } from './layout/useRecentHistory';
import { CommandPalette, type CommandId } from './layout/CommandPalette';
import { DockWorkspace, type DockWorkspaceHandle } from './layout/DockWorkspace';
import { DefaultApproval, SettingsPage, type SettingsCategory } from './layout/Settings';
import { HelpModal } from './layout/HelpModal';
import {
  closePane,
  beginPopoutTransfer,
  cancelPopoutTransfer,
  completePopoutTransfer,
  createDefaultLayout,
  cycleFocus,
  deserializeLayout,
  dockPaneToArea,
  dockPopoutPane,
  findFirstPaneByKind,
  findLogPane,
  findPaneLocation,
  findPopoutByDesign,
  findPopoutByPaneId,
  findPopoutByPopoutId,
  focusPane,
  getFocusedPane,
  getWorkspaceLayoutMode,
  hasFourWaySplit,
  getAllPanes,
  moveFloatingPane,
  moveFocusByDirection,
  openDesignPaneBeside,
  openOrFocusDesignPane,
  openOrFocusLogPane,
  openOrActivatePane,
  redockPane,
  resizeFocusedPane,
  serializeLayout,
  setPopoutRestore,
  setNavCollapsed,
  setWorkspaceLayoutMode,
  splitPane,
  toggleFloatPane,
  toggleMaximizePane,
  toggleWorkspaceLayoutMode,
  updatePopoutBounds,
  updatePopoutPane,
  updatePaneMeta,
  type PaneWindow,
  type PopoutBounds,
  type WorkspaceLayoutState,
} from './layout/layoutState';
import './layout/layout.css';
import { GalleryView } from './views/GalleryView';
import { DesignListDialog } from './views/design/DesignListDialog';
import { DesignView, type DesignSessionTarget, type DesignViewHandle } from './views/design/DesignView';
import { LogWatchView, type LogWatchViewHandle } from './views/LogWatchView';
import { ScheduleView, t as scheduleText, type CatalogDeleteOutcome } from './views/schedule';
import { WeixinView } from './views/weixin';
import {
  ProvidersView,
  type ProvidersFocusTarget,
  type ProvidersTabKey,
  type ProvidersTabTarget,
  type ProvidersViewHandle,
} from './views/ProvidersView';
import { SessionView, type SessionViewHandle } from './views/SessionView';
import { SlicesView, type SliceArchiveTarget, type SlicesViewHandle } from './views/SlicesView';
import { TaskArchive, type TaskArchiveHandle } from './views/TaskArchive';
import { SelectionReplay } from './views/executors/SelectionReplay';
import { TerminalView, type TerminalViewHandle } from './views/TerminalView';
import { WorkspacePicker } from './views/WorkspacePicker';
import { WorkspaceSetup } from './views/WorkspaceSetup';
import { formatCommand } from './utils/command';

type Overlay = 'settings' | 'palette' | 'help' | 'main-agent' | 'designs' | 'setup' | 'providers' | 'terminal' | null;
type Screen = 'boot' | 'gallery' | 'picker' | 'main';

function providersModalTitle(tab: ProvidersTabKey, focusSection: ProvidersFocusTarget): string {
  switch (tab) {
    case 'balances':
      return '渠道中心 · 余量';
    case 'official':
      return '渠道中心 · 官方 API';
    case 'usage':
      return '渠道中心 · 用量看板';
    case 'aggregate':
      return '渠道中心 · 聚合路由';
    case 'logs':
      return '渠道中心 · 续期与活动日志';
    case 'providers':
      return focusSection === 'accounts' ? '渠道中心 · 账号管理' : '渠道中心 · 供应商列表';
  }
}

const CTRL_W_TIMEOUT_MS = 2500;
const LAYOUT_SAVE_DEBOUNCE_MS = 350;
const FLOAT_KEYBOARD_STEP_PX = 28;

function dirNameOf(path: string): string {
  const trimmed = path.replace(/[\\/]+$/, '');
  const index = Math.max(trimmed.lastIndexOf('\\'), trimmed.lastIndexOf('/'));
  if (index < 0) {
    return trimmed === '' ? path : trimmed;
  }
  return trimmed.slice(index + 1);
}

function nextToastId(): string {
  return `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
}

/** 窗口属性统一为 string | number | boolean，视图入参需要字符串，此处只取字符串值。 */
function stringProp(value: string | number | boolean | undefined): string | undefined {
  return typeof value === 'string' && value !== '' ? value : undefined;
}

function isEditableTarget(target: EventTarget | null): boolean {  const el = target as HTMLElement | null;
  if (!el) {
    return false;
  }
  return (
    el.tagName === 'INPUT' ||
    el.tagName === 'TEXTAREA' ||
    el.tagName === 'SELECT' ||
    el.isContentEditable === true
  );
}

/** 窗口属性中的数值项统一取有限数值，缺省返回 0。 */
function numberPropOf(value: string | number | boolean | undefined): number {
  return typeof value === 'number' && Number.isFinite(value) ? Math.max(0, Math.floor(value)) : 0;
}

/** 探测宿主独立窗口能力：请求失败或宿主不支持时返回 false，调用方据此隐藏入口并提示。 */

/**
 * 宿主管理的独立窗口（副屏）视图：只承载目标内容，不复制主界面外壳、导航与停靠区。
 * 内容就绪后回报宿主；用户点“重新停靠”时由宿主关闭子窗，窗格由主窗口放回来源位置。
 */
interface PopoutTitleBarProps {
  popoutMaximized: boolean;
  onControl: (action: PopoutAction) => void;
  dragStartRef: RefObject<{ x: number; y: number } | null>;
}

/**
 * 独立窗口专属标题栏：WebView2 承载的无边框窗口没有系统标题栏，这里自绘一条可拖拽条，
 * 承担移动窗口的职责（跨显示器也适用），并提供最小化/最大化（含跨屏）/关闭。
 * 错误态与正常态共用同一条，保证任何独立窗口都能被拖走、最大化或关闭，不会卡死。
 */
function PopoutTitleBar({ popoutMaximized, onControl, dragStartRef }: PopoutTitleBarProps) {
  return (
    <div
      className="ma-popout-titlebar"
      onDoubleClick={() => onControl('toggle')}
      onPointerDown={(event) => {
        if (event.button !== 0 || (event.target as HTMLElement | null)?.closest('button')) {
          return;
        }
        event.currentTarget.setPointerCapture(event.pointerId);
        dragStartRef.current = { x: event.clientX, y: event.clientY };
      }}
      onLostPointerCapture={() => {
        dragStartRef.current = null;
      }}
      onPointerMove={(event) => {
        const from = dragStartRef.current;
        if (!from || !(event.buttons & 1) || Math.hypot(event.clientX - from.x, event.clientY - from.y) < 4) {
          return;
        }
        dragStartRef.current = null;
        event.currentTarget.releasePointerCapture(event.pointerId);
        onControl('drag');
      }}
    >
      <span className="ma-popout-titlebar__spacer" />
      <div className="ma-popout-titlebar__controls">
        <button type="button" aria-label="最小化" title="最小化" onClick={() => onControl('minimize')}>
          <Minus size={14} aria-hidden="true" />
        </button>
        <button
          type="button"
          aria-label={popoutMaximized ? '还原' : '最大化'}
          title={popoutMaximized ? '还原' : '最大化'}
          onClick={() => onControl('toggle')}
        >
          {popoutMaximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
        </button>
        <button type="button" aria-label="关闭" title="关闭" onClick={() => onControl('close')}>
          <X size={14} aria-hidden="true" />
        </button>
      </div>
    </div>
  );
}

/** 独立窗口里空操作联动占位：跨面板联动（打开其他会话、关联设计稿等）在独立窗口里不可用，安静忽略。 */
function noop(): void {
  /* 独立窗口没有主窗口那棵状态树，这类跨面板联动在这里无意义，安静忽略。 */
}

/**
 * 独立窗口里非设计稿窗格的内容分发：按 host.kind 渲染对应的主视图组件，
 * 复用与主窗口相同的 View 组件，只是去掉了需要主窗口状态树才能工作的跨面板联动
 * （例如会话面板在独立窗口里不支持设计稿引用、不支持跳转到其他会话/定时任务页）。
 * ready 为假时 View 仍然挂载（这些视图不依赖 popout.ready，各自向后端建立数据连接）。
 */
function renderNonDesignPopoutContent(host: PopoutHostInfo, _ready: boolean): ReactNode {
  const props = host.paneProps;
  switch (host.kind) {
    case 'session':
      return (
        <SessionView
          workspacePath={host.workspacePath}
          registerHandle={noop}
          overlayOpen={false}
          reloadToken={0}
          initialSessionId={props.sessionId || undefined}
          onOpenProviders={noop}
          onDraftChange={noop}
          onOpenSession={noop}
          onSessionChange={noop}
          onNotify={noop}
          onStatusChange={noop}
          designReferences={[]}
          onDesignReferencesChange={noop}
          associatedDesigns={[]}
          onReopenDesign={noop}
        />
      );
    case 'terminal':
      return (
        <TerminalView
          paneFocused
          activeId={props.termId ?? ''}
          onCreated={noop}
          workspacePath={host.workspacePath}
          registerHandle={noop}
          reloadToken={0}
          onNotify={noop}
        />
      );
    case 'logs':
      return (
        <LogWatchView
          workspacePath={host.workspacePath}
          registerHandle={noop}
          reloadToken={0}
          onNotify={noop}
          onBindStream={noop}
          {...(props.logRunId ? { initialRunId: props.logRunId } : {})}
        />
      );
    case 'slices':
      return <SlicesView workspacePath={host.workspacePath} registerHandle={noop} reloadToken={0} onNotify={noop} onOpenLog={noop} />;
    case 'archive':
      return (
        <TaskArchive
          workspacePath={host.workspacePath}
          initialTaskUid={props.archiveTaskUid || undefined}
          initialRunId={props.archiveRunId || undefined}
          reloadToken={0}
          onNotify={noop}
        />
      );
    case 'replay':
      return <SelectionReplay workspacePath={host.workspacePath} reloadToken={0} />;
    case 'automation':
      return <ScheduleView onNewTask={noop} onOpenSession={noop} onDeleteReported={noop} />;
    case 'weixin':
      return <WeixinView />;
    case 'gallery':
      return <GalleryView skin={SKIN_NIGHT} onToggleSkin={noop} />;
    default:
      return (
        <div className="ma-popout-error" role="alert">
          <span className="ma-popout-error__title">无法在独立窗口中打开</span>
          <span>当前窗口类型暂不支持独立窗口，请关闭后重试。</span>
        </div>
      );
  }
}

function PopoutHostView({ host }: { host: PopoutHostInfo }) {
  const [ready, setReady] = useState(false);
  const [error, setError] = useState('');
  const [sessionTargets, setSessionTargets] = useState<DesignSessionTarget[]>([]);
  const [revision, setRevision] = useState(host.designRevision);
  const [viewport, setViewport] = useState<{ viewport?: string; width?: number; zoom?: number }>({});
  const reportRef = useRef(false);
  const readyRef = useRef(false);
  const [popoutMaximized, setPopoutMaximized] = useState(false);
  const dragStartRef = useRef<{ x: number; y: number } | null>(null);

  // 子窗启动时向主窗口索要关联会话、上次视口与当前修订，用于恢复视图与选区回传目标。
  useEffect(() => {
    return subscribePopoutChannel(host.workspacePath, (message: PopoutChannelMessage) => {
      if (message.type !== 'popout-host' || message.popoutId !== host.popoutId) {
        return;
      }
      setSessionTargets(message.sessionTargets);
      setViewport(message.prefs);
      setRevision(message.revision);
      if (message.title !== '') {
        void popoutSetTitle({ popoutId: host.popoutId, title: message.title }).catch(() => {
          // 标题同步失败不影响继续编辑。
        });
      }
    });
  }, [host.paneId, host.popoutId, host.workspacePath]);

  // 通道就绪后广播一次索要；主窗口未应答时按宿主下发的稿件与修订直接打开。
  useEffect(() => {
    postPopoutChannel(host.workspacePath, {
      type: 'popout-hello',
      popoutId: host.popoutId,
      paneId: host.paneId,
    });
  }, [host.paneId, host.popoutId, host.workspacePath]);

  // 内容挂载后向宿主回报就绪；失败时回报失败让宿主关闭子窗并保留主窗口原窗格。
  useEffect(() => {
    if (reportRef.current) {
      return;
    }
    reportRef.current = true;
    void popoutReady({ workspacePath: host.workspacePath, popoutId: host.popoutId, ok: true })
      .then(() => {
        readyRef.current = true;
        setReady(true);
      })
      .catch((err: unknown) => {
        setError(errorText(err));
        void popoutReady({
          workspacePath: host.workspacePath,
          popoutId: host.popoutId,
          ok: false,
          error: errorText(err),
        }).catch(() => {
          // 回报失败时宿主会在超时后回收子窗，主窗口原窗格不受影响。
        });
      });
  }, [host.popoutId, host.workspacePath]);

  // 独立窗口没有系统标题栏，就绪后主动查一次当前最大化状态，供自绘控制按钮显示正确图标。
  useEffect(() => {
    if (!ready) {
      return;
    }
    void popoutControl({ popoutId: host.popoutId, action: 'state', workspacePath: host.workspacePath })
      .then((info) => setPopoutMaximized(info.bounds.maximized))
      .catch(() => {
        // 查询失败不影响窗口继续使用，控制按钮仍可点击重试。
      });
  }, [ready, host.popoutId, host.workspacePath]);

  const handlePopoutControl = useCallback(
    (action: PopoutAction) => {
      void popoutControl({ popoutId: host.popoutId, action, workspacePath: host.workspacePath })
        .then((info) => setPopoutMaximized(info.bounds.maximized))
        .catch((err: unknown) => {
          setError(errorText(err));
        });
    },
    [host.popoutId, host.workspacePath],
  );

  const handleRedock = useCallback(() => {
    void popoutDock({ workspacePath: host.workspacePath, popoutId: host.popoutId }).catch((err: unknown) => {
      setError(errorText(err));
    });
  }, [host.popoutId, host.workspacePath]);

  const handleStateSync = useCallback(
    (patch: { title?: string; props?: Record<string, string | number | boolean | undefined> }) => {
      if (patch.title !== undefined && patch.title !== '') {
        void popoutSetTitle({ popoutId: host.popoutId, title: patch.title }).catch(() => {
          // 标题更新失败不影响继续编辑。
        });
      }
      if (typeof patch.props?.designRevision === 'number') {
        setRevision(Math.max(0, Math.floor(patch.props.designRevision)));
      }
      postPopoutChannel(host.workspacePath, {
        type: 'popout-state',
        popoutId: host.popoutId,
        paneId: host.paneId,
        title: patch.title ?? '',
        props: patch.props ?? {},
      });
    },
    [host.paneId, host.popoutId, host.workspacePath],
  );

  const handleSelectionReturn = useCallback(
    (targetSessionId: string, selection: DesignSelectionSnapshot) => {
      postPopoutChannel(host.workspacePath, {
        type: 'popout-selection',
        popoutId: host.popoutId,
        paneId: host.paneId,
        sessionId: targetSessionId,
        selection,
      });
    },
    [host.paneId, host.popoutId, host.workspacePath],
  );

  const handlePreviewContextChange = useCallback(
    (context: { designId: string; revision: number; historical: boolean; generation: number } | null) => {
      postPopoutChannel(host.workspacePath, {
        type: 'popout-context',
        popoutId: host.popoutId,
        paneId: host.paneId,
        context,
      });
    },
    [host.paneId, host.popoutId, host.workspacePath],
  );

  const titleBar = (
    <PopoutTitleBar
      popoutMaximized={popoutMaximized}
      onControl={handlePopoutControl}
      dragStartRef={dragStartRef}
    />
  );

  if (host.kind !== 'design') {
    return (
      <div className="ma-popout-root" data-popout-id={host.popoutId} data-ready={ready ? 'true' : 'false'}>
        {titleBar}
        <div className="ma-popout-body">{renderNonDesignPopoutContent(host, ready)}</div>
        {error !== '' && (
          <div className="ma-popout-error" role="alert">
            <span className="ma-popout-error__title">独立窗口操作失败</span>
            <span>{error}</span>
          </div>
        )}
      </div>
    );
  }
  if (host.designId === '') {
    return (
      <div className="ma-popout-root">
        {titleBar}
        <div className="ma-popout-error" role="alert">
          <span className="ma-popout-error__title">无法在独立窗口中打开</span>
          <span>未携带稿件标识，请关闭后重试。</span>
        </div>
      </div>
    );
  }

  return (
    <div className="ma-popout-root" data-popout-id={host.popoutId} data-ready={ready ? 'true' : 'false'}>
      {titleBar}
      <div className="ma-popout-body">
        <DesignView
          workspacePath={host.workspacePath}
          designId={host.designId}
          revision={revision}
          sessionId=""
          {...(viewport.viewport ? { viewport: viewport.viewport } : {})}
          {...(typeof viewport.width === 'number' ? { layoutWidth: viewport.width } : {})}
          {...(typeof viewport.zoom === 'number' ? { zoom: viewport.zoom } : {})}
          onViewportChange={(next) => setViewport(next)}
          onNavigate={() => undefined}
          onOpenBeside={() => {
            // 独立窗口只承载一份活动稿，并排比较需回到主窗口工作区进行。
          }}
          registerHandle={() => undefined}
          reloadToken={0}
          historyToken={0}
          onHistoryChanged={() => undefined}
          onNotify={() => undefined}
          sessionTargets={sessionTargets}
          standalone
          onRedock={handleRedock}
          onStateSync={handleStateSync}
          onSelectionReturn={handleSelectionReturn}
          onPreviewContextChange={handlePreviewContextChange}
        />
      </div>
      {error !== '' && (
        <div className="ma-popout-error" role="alert">
          <span className="ma-popout-error__title">独立窗口操作失败</span>
          <span>{error}</span>
        </div>
      )}
    </div>
  );
}

function findSessionPane(layout: WorkspaceLayoutState, sessionId: string | undefined) {
  if (!sessionId) return undefined;
  return getAllPanes(layout).find((pane) => pane.kind === 'session' && pane.props?.sessionId === sessionId);
}

function sliceTitle(sliceId: string | undefined, title: string) {
  const id = sliceId?.trim();
  const text = title.trim();
  return id && !text.startsWith(id) ? [id, text].filter(Boolean).join(' ') : text;
}

interface SessionPaneBridgeProps {
  paneId: string;
  pane: PaneWindow;
  workspacePath: string;
  registerForPane: (paneId: string, handle: SessionViewHandle | null) => void;
  draftCache: Map<string, Record<string, string>>;
  onOpenSession: (sessionId: string) => void;
  onOpenProviders: (tab: 'providers' | 'official' | 'balances' | 'usage') => void;
  onSessionChange: (paneId: string, sessionId: string, title: string) => void;
  overlayOpen: boolean;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
  onStatusChange: (status: StatusKind | null, spinning: boolean) => void;
  designReferences: DesignReference[];
  onDesignReferencesChange: (sessionId: string, refs: DesignReference[]) => void;
  associatedDesigns: DesignAssociation[];
  onReopenDesign: (designId: string, revision: number) => void;
  /** 会话内点击任务卡片时打开定时任务页并聚焦。 */
  onOpenScheduleTask: (taskId: string) => void;
  /** 会话内任务页签的快捷入口：打开定时任务页。 */
  onOpenSchedule: () => void;
  /** 由定时任务页带入的一次性创建提示词；挂载时并入该会话草稿，不自动发送。 */
  promptSeed?: string;
  /** 提示词已并入草稿后回调，由上层清掉这条一次性预填。 */
  onPromptSeedConsumed?: () => void;
}

interface DesignAssociation {
  designId: string;
  title: string;
  revision: number;
}

function SessionPaneBridge({
  paneId,
  pane,
  workspacePath,
  registerForPane,
  overlayOpen,
  reloadToken,
  onNotify,
  onStatusChange,
  onOpenSession,
  onOpenProviders,
  onSessionChange,
  draftCache,
  designReferences,
  onDesignReferencesChange,
  associatedDesigns,
  onReopenDesign,
  onOpenScheduleTask,
  onOpenSchedule,
  promptSeed,
  onPromptSeedConsumed,
}: SessionPaneBridgeProps) {
  const rememberSession = useCallback((sessionId: string, title: string) => {
    const sameSession = pane.props?.sessionId === sessionId;
    const nextTitle = sameSession ? sliceTitle(pane.props?.sliceId, title) : title;
    if (!sameSession || pane.title !== nextTitle) {
      onSessionChange(paneId, sessionId, nextTitle);
    }
  }, [paneId, pane.props?.sessionId, pane.props?.sliceId, pane.title, onSessionChange]);

  const rememberDrafts = useCallback((drafts: Record<string, string>) => {
    draftCache.set(paneId, drafts);
  }, [draftCache, paneId]);

  // 定时任务页带入的创建提示词只在窗格挂载时并入一次初始草稿，随后通知上层清掉。
  const initialDrafts = useMemo(() => {
    const cached = draftCache.get(paneId);
    const sessionId = pane.props?.sessionId;
    if (promptSeed === undefined || promptSeed === '' || sessionId === undefined) {
      return cached;
    }
    const existing = cached?.[sessionId] ?? '';
    const merged = existing.trim() === '' ? promptSeed : `${existing}\n${promptSeed}`;
    return { ...(cached ?? {}), [sessionId]: merged };
  }, [draftCache, pane.props?.sessionId, paneId, promptSeed]);

  useEffect(() => {
    if (promptSeed !== undefined && promptSeed !== '') {
      onPromptSeedConsumed?.();
    }
  }, [promptSeed, onPromptSeedConsumed]);

  const registerHandle = useCallback(
    (handle: SessionViewHandle | null) => {
      registerForPane(paneId, handle);
    },
    [paneId, registerForPane],
  );

  return (
    <SessionView
      workspacePath={workspacePath}
      registerHandle={registerHandle}
      overlayOpen={overlayOpen}
      reloadToken={reloadToken}
      initialSessionId={pane.props?.sessionId}
      initialDrafts={initialDrafts}
      onDraftChange={rememberDrafts}
      onSessionChange={rememberSession}
      onOpenSession={onOpenSession}
      onOpenProviders={onOpenProviders}
      onNotify={onNotify}
      onStatusChange={onStatusChange}
      designReferences={designReferences}
      onDesignReferencesChange={onDesignReferencesChange}
      associatedDesigns={associatedDesigns}
      onReopenDesign={onReopenDesign}
      onOpenScheduleTask={onOpenScheduleTask}
      onOpenSchedule={onOpenSchedule}
    />
  );
}

interface SlicesPaneBridgeProps {
  pane: PaneWindow;
  workspacePath: string;
  registerSlicesForPane: (paneId: string, handle: SlicesViewHandle | null) => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
  onOpenLog: (run: RunLogTarget) => void;
  onOpenArchive: (target: SliceArchiveTarget) => void;
}

function SlicesPaneBridge({
  pane,
  workspacePath,
  registerSlicesForPane,
  reloadToken,
  onNotify,
  onOpenLog,
  onOpenArchive,
}: SlicesPaneBridgeProps) {
  const registerHandle = useCallback(
    (handle: SlicesViewHandle | null) => {
      registerSlicesForPane(pane.id, handle);
    },
    [pane.id, registerSlicesForPane],
  );

  return (
    <SlicesView
      workspacePath={workspacePath}
      registerHandle={registerHandle}
      reloadToken={reloadToken}
      onNotify={onNotify}
      onOpenLog={onOpenLog}
      onOpenArchive={onOpenArchive}
    />
  );
}

interface TaskArchivePaneBridgeProps {
  pane: PaneWindow;
  workspacePath: string;
  registerArchiveForPane: (paneId: string, handle: TaskArchiveHandle | null) => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
  onOpenRun: (run: SelectionArchiveRun, task: SelectionArchiveItem) => void;
}

function TaskArchivePaneBridge({
  pane,
  workspacePath,
  registerArchiveForPane,
  reloadToken,
  onNotify,
  onOpenRun,
}: TaskArchivePaneBridgeProps) {
  const registerHandle = useCallback(
    (handle: TaskArchiveHandle | null) => {
      registerArchiveForPane(pane.id, handle);
    },
    [pane.id, registerArchiveForPane],
  );

  return (
    <TaskArchive
      workspacePath={workspacePath}
      initialTaskUid={stringProp(pane.props?.archiveTaskUid)}
      initialRunId={stringProp(pane.props?.archiveRunId)}
      reloadToken={reloadToken}
      registerHandle={registerHandle}
      onNotify={onNotify}
      onOpenRun={onOpenRun}
    />
  );
}

/** 界面可定位的运行：外部任务记录或同一结构的内部下发记录。 */
interface RunLogTarget {
  runId: string;
  title: string;
  sliceId?: string;
  sessionId: string;
  logPath: string;
  status: string;
  executor?: string;
  workspacePath?: string;
}

interface LogWatchPaneBridgeProps {
  pane: PaneWindow;
  workspacePath: string;
  registerLogsForPane: (paneId: string, handle: LogWatchViewHandle | null) => void;
  bindLogStream: (paneId: string, meta: LogStreamMeta, kind: 'managed' | 'observer') => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
}

function LogWatchPaneBridge({
  pane,
  workspacePath,
  registerLogsForPane,
  bindLogStream,
  reloadToken,
  onNotify,
}: LogWatchPaneBridgeProps) {
  const registerHandle = useCallback(
    (handle: LogWatchViewHandle | null) => {
      registerLogsForPane(pane.id, handle);
    },
    [pane.id, registerLogsForPane],
  );
  const handleBindStream = useCallback(
    (meta: LogStreamMeta, kind: 'managed' | 'observer') => {
      bindLogStream(pane.id, meta, kind);
    },
    [bindLogStream, pane.id],
  );
  const runId = stringProp(pane.props?.logRunId) ?? '';
  const instanceKey = stringProp(pane.props?.logKey)
    ?? (runId !== '' ? `run:${runId}` : pane.id);

  return (
    <LogWatchView
      key={`${workspacePath}|${instanceKey}`}
      workspacePath={workspacePath}
      initialStreamId={stringProp(pane.props?.logStreamId)}
      initialLogPath={stringProp(pane.props?.logPath)}
      initialRunId={runId}
      initialExecutor={stringProp(pane.props?.logExecutor)}
      initialTitle={pane.title}
      initialKind={pane.props?.logKind === 'observer' ? 'observer' : 'managed'}
      onBindStream={handleBindStream}
      registerHandle={registerHandle}
      reloadToken={reloadToken}
      onNotify={onNotify}
    />
  );
}

interface DesignPaneBridgeProps {
  pane: PaneWindow;
  workspacePath: string;
  registerDesignForPane: (paneId: string, handle: DesignViewHandle | null) => void;
  updateDesignPane: (paneId: string, patch: { title?: string; props?: Record<string, string | number | boolean | undefined> }) => void;
  openBesideDesign: (sourcePaneId: string, next: { designId: string; revision: number; title: string }) => void;
  historyToken: number;
  onDesignHistoryChanged: () => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
  sessionTargets: readonly DesignSessionTarget[];
  onModifyInSession: (targetSessionId: string, selection: DesignSelectionSnapshot) => void;
  onConfirmedVersion: (confirmed: DesignConfirmedReference) => void;
  onPreviewContextChange: (
    designId: string,
    context: { designId: string; revision: number; historical: boolean; generation: number } | null,
  ) => void;
}

function DesignPaneBridge({
  pane,
  workspacePath,
  registerDesignForPane,
  updateDesignPane,
  openBesideDesign,
  historyToken,
  onDesignHistoryChanged,
  reloadToken,
  onNotify,
  sessionTargets,
  onModifyInSession,
  onConfirmedVersion,
  onPreviewContextChange,
}: DesignPaneBridgeProps) {
  const registerHandle = useCallback(
    (handle: DesignViewHandle | null) => {
      registerDesignForPane(pane.id, handle);
    },
    [pane.id, registerDesignForPane],
  );
  const handleViewportChange = useCallback(
    (next: { viewport: string; width: number; zoom: number }) => {
      updateDesignPane(pane.id, {
        props: {
          designViewport: next.viewport,
          designWidth: next.width,
          designZoom: next.zoom,
        },
      });
    },
    [pane.id, updateDesignPane],
  );
  const handleNavigate = useCallback(
    (next: { designId: string; revision: number; title: string }) => {
      updateDesignPane(pane.id, {
        title: next.title,
        props: {
          designId: next.designId,
          designRevision: next.revision,
          designOpenId: undefined,
        },
      });
    },
    [pane.id, updateDesignPane],
  );
  const handleOpenBeside = useCallback(
    (next: { designId: string; revision: number; title: string }) => {
      openBesideDesign(pane.id, next);
    },
    [openBesideDesign, pane.id],
  );
  const numberProp = (value: string | number | boolean | undefined, fallback: number): number =>
    typeof value === 'number' && Number.isFinite(value) ? value : fallback;

  const designId = stringProp(pane.props?.designId) ?? '';
  const handleModifyInSession = useCallback(
    (targetSessionId: string, selection: DesignSelectionSnapshot) => {
      onModifyInSession(targetSessionId, selection);
    },
    [onModifyInSession],
  );
  const handlePreviewContextChange = useCallback(
    (context: { designId: string; revision: number; historical: boolean; generation: number } | null) => {
      onPreviewContextChange(designId, context);
    },
    [designId, onPreviewContextChange],
  );

  return (
    <DesignView
      workspacePath={workspacePath}
      designId={designId}
      revision={numberProp(pane.props?.designRevision, 0)}
      sessionId={stringProp(pane.props?.designSessionId) ?? ''}
      openId={stringProp(pane.props?.designOpenId)}
      viewport={stringProp(pane.props?.designViewport)}
      layoutWidth={typeof pane.props?.designWidth === 'number' ? pane.props.designWidth : undefined}
      zoom={typeof pane.props?.designZoom === 'number' ? pane.props.designZoom : undefined}
      onViewportChange={handleViewportChange}
      onNavigate={handleNavigate}
      onOpenBeside={handleOpenBeside}
      registerHandle={registerHandle}
      reloadToken={reloadToken}
      historyToken={historyToken}
      onHistoryChanged={onDesignHistoryChanged}
      onNotify={onNotify}
      sessionTargets={sessionTargets}
      onModifyInSession={handleModifyInSession}
      onConfirmedVersion={onConfirmedVersion}
      onPreviewContextChange={handlePreviewContextChange}
    />
  );
}

function openTerminalPane(state: WorkspaceLayoutState, meta: TerminalMeta, reuseEmpty = true) {
  const panes = getAllPanes(state).filter((pane) => pane.kind === 'terminal');
  const existing = panes.find((pane) => pane.props?.termId === meta.termId);
  if (existing) return focusPane({ ...state, maximizedPaneId: null }, existing.id);

  const base = meta.title || meta.command || '终端';
  let title = base;
  let suffix = 2;
  while (panes.some((pane) => pane.title === title)) {
    title = `${base} (${suffix++})`;
  }
  const props = { termId: meta.termId, presetId: meta.presetId };
  // 首次启动时复用空窗口，兼容未保存终端标识的布局。
  const empty = panes.find((pane) => !pane.props?.termId);
  if (reuseEmpty && empty) {
    return focusPane(updatePaneMeta(state, empty.id, { title, props }), empty.id);
  }
  return openOrActivatePane(state, 'terminal', { forceNew: true, title, props });
}

function syncTerminalPanes(state: WorkspaceLayoutState, items: TerminalMeta[], mode: 'restore' | 'event' | 'all') {
  const panes = getAllPanes(state).filter((pane) => pane.kind === 'terminal');
  let next = state;
  for (const pane of panes) {
    if (!pane.props?.termId) continue;
    const item = items.find((term) => term.termId === pane.props?.termId);
    if (!item) {
      next = closePane(next, pane.id);
    } else if (item.presetId !== pane.props.presetId) {
      next = updatePaneMeta(next, pane.id, { props: { presetId: item.presetId } });
    }
  }
  // 列表事件可能先于创建响应到达，新增窗口只由创建响应定位，避免占用别处的空标签。
  if (mode === 'event' || (mode === 'restore' && !panes.some((pane) => !pane.props?.termId))) return next;
  for (const item of items) {
    if (!panes.some((pane) => pane.props?.termId === item.termId)) {
      next = openTerminalPane(next, item);
    }
  }
  // 旧布局可能只保存了一个无进程的终端入口，恢复完真实终端后移除剩余占位。
  for (const pane of getAllPanes(next)) {
    if (pane.kind === 'terminal' && !pane.props?.termId) next = closePane(next, pane.id);
  }
  if (mode === 'all' && items.length) {
    const terminal = getAllPanes(next).find(pane => pane.kind === 'terminal');
    if (terminal) return focusPane({ ...next, maximizedPaneId: null }, terminal.id);
  }
  return state.focusedPaneId && getAllPanes(next).some((pane) => pane.id === state.focusedPaneId)
    ? focusPane(next, state.focusedPaneId)
    : next;
}

interface TerminalPaneBridgeProps {
  focused: boolean;
  termId?: string;
  onCreated: (meta: TerminalMeta) => void;
  paneId: string;
  workspacePath: string;
  registerTerminalForPane: (paneId: string, handle: TerminalViewHandle | null) => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
}

function TerminalPaneBridge({
  focused,
  termId,
  onCreated,
  paneId,
  workspacePath,
  registerTerminalForPane,
  reloadToken,
  onNotify,
}: TerminalPaneBridgeProps) {
  const registerHandle = useCallback(
    (handle: TerminalViewHandle | null) => {
      registerTerminalForPane(paneId, handle);
    },
    [paneId, registerTerminalForPane],
  );

  return (
    <TerminalView
      paneFocused={focused}
      activeId={termId ?? ''}
      onCreated={onCreated}
      workspacePath={workspacePath}
      registerHandle={registerHandle}
      reloadToken={reloadToken}
      onNotify={onNotify}
    />
  );
}

export function App() {
  const [screen, setScreen] = useState<Screen>('boot');
  const [bootError, setBootError] = useState('');
  const [policy, setPolicy] = useState<ApprovalPolicy>('ask');
  const [skin, setSkin] = useState<Skin>(SKIN_NIGHT);
  const [statusFields, setStatusFields] = useState<StatusField[]>([]);
  const [wip, setWip] = useState(0);
  const [workspaces, setWorkspaces] = useState<WorkspaceItem[]>([]);
  const [connected, setConnected] = useState(true);
  const [path, setPath] = useState('');
  const [layout, setLayout] = useState<WorkspaceLayoutState>(() => createDefaultLayout(false));
  const [overlay, setOverlay] = useState<Overlay>(null);
  const [ctrlWActive, setCtrlWActive] = useState(false);
  const [toasts, setToasts] = useState<ToastItem[]>([]);
  const [reloadToken, setReloadToken] = useState(0);
  const [resuming, setResuming] = useState(false);
  const [sessionStatus, setSessionStatus] = useState<StatusKind | null>(null);
  const [sessionSpinning, setSessionSpinning] = useState(false);
  const [mainAgentSubmitting, setMainAgentSubmitting] = useState(false);
  const mountedRef = useRef(true);
  // 宿主管理的独立窗口身份；非空时本窗口只承载目标内容，不渲染主界面。
  const [popoutHost, setPopoutHost] = useState<PopoutHostInfo | null>(null);

  const sessionHandlesRef = useRef<Map<string, SessionViewHandle>>(new Map());
  // 停靠和分屏会重挂载视图，草稿只在当前工作目录的窗口存活期间留在内存中。
  const draftCache = useRef(new Map<string, Record<string, string>>());
  // 按会话保存未发送的设计稿引用（稿件、修订与最小元素定位），重挂载与切会话后仍保留。
  const [designReferencesBySession, setDesignReferencesBySession] = useState<Record<string, DesignReference[]>>({});
  const designReferencesRef = useRef(designReferencesBySession);
  designReferencesRef.current = designReferencesBySession;
  // 记录每个设计稿窗口上次上报的预览上下文，切稿或重新渲染后把旧元素引用标为失效。
  const designContextsRef = useRef<Map<string, { designId: string; revision: number; historical: boolean; generation: number }>>(new Map());
  // 每个稿件窗口上次的视口与缩放，主动关闭后由关联会话重开时恢复。
  const designPrefsRef = useRef<Map<string, { viewport?: string; width?: number; zoom?: number }>>(new Map());
  // 用户主动关闭过的稿件窗口键（designId#revision），同轮更新事件不反复弹出，手动重开时清除。
  const closedDesignRef = useRef<Set<string>>(new Set());
  // 最近一次用户确认的定稿版本，用于新建开发会话时写入草稿（仅引用，不自动发送）。
  const latestConfirmedRef = useRef<DesignReference | null>(null);
  const prevDesignPaneIdsRef = useRef<Map<string, PaneWindow>>(new Map());
  const closedRunLogsRef = useRef<Set<string>>(new Set());
  const prevLogPanesRef = useRef<Map<string, { workspace: string; runId: string }>>(new Map());
  // 每个运行只自动定位一次；用户主动关闭后保留关闭记录，直到从切片手动再次查看。
  const autoLocatedRunIdsRef = useRef<Set<string>>(new Set());
  useEffect(() => {
    const current = new Map<string, { workspace: string; runId: string }>();
    for (const pane of getAllPanes(layout)) {
      if (pane.kind !== 'logs') {
        continue;
      }
      const runId = stringProp(pane.props?.logRunId) ?? '';
      if (path !== '' && runId !== '') {
        current.set(pane.id, { workspace: path.toLowerCase(), runId });
      }
    }
    for (const [id, prev] of prevLogPanesRef.current) {
      if (!current.has(id)) {
        closedRunLogsRef.current.add(`${prev.workspace}|${prev.runId}`);
        autoLocatedRunIdsRef.current.delete(`${prev.workspace}|${prev.runId}`);
      }
    }
    prevLogPanesRef.current = current;
  }, [layout, path]);
  useEffect(() => {
    const ids = new Set(getAllPanes(layout).map((pane) => pane.id));
    for (const id of draftCache.current.keys()) {
      if (!ids.has(id)) draftCache.current.delete(id);
    }
  }, [layout]);
  const slicesHandlesRef = useRef<Map<string, SlicesViewHandle>>(new Map());
  const archiveHandlesRef = useRef<Map<string, TaskArchiveHandle>>(new Map());
  const archiveJumpSeqRef = useRef(0);
  const logsHandlesRef = useRef<Map<string, LogWatchViewHandle>>(new Map());
  const providersHandleRef = useRef<ProvidersViewHandle | null>(null);
  const designHandlesRef = useRef<Map<string, DesignViewHandle>>(new Map());
  const [designHistoryToken, setDesignHistoryToken] = useState(0);
  // 已认领但尚未被设计稿窗口消费的预览事件，按打开标识排队避免丢事件。
  const claimedPreviewQueueRef = useRef<Set<string>>(new Set());
  const [settingsCategory, setSettingsCategory] = useState<SettingsCategory>('general');
  const returnToSettingsRef = useRef(false);
  const [providersTarget, setProvidersTarget] = useState<{
    tab: ProvidersTabTarget;
    focus: ProvidersFocusTarget;
    nonce: number;
  }>({ tab: 'providers', focus: 'providers', nonce: 0 });
  const [providersHeaderState, setProvidersHeaderState] = useState<{
    tab: ProvidersTabKey;
    focusSection: ProvidersFocusTarget;
  }>({ tab: 'providers', focusSection: 'providers' });
  const terminalHandlesRef = useRef<Map<string, TerminalViewHandle>>(new Map());
  // 定时任务页“在会话中创建”产生的提示词：按会话标识暂存一次，等会话窗格挂载时并入其初始草稿。
  const schedulePromptSeedRef = useRef<Map<string, string>>(new Map());
  // 外部运行与日志流的绑定缓存仅用于避免重复请求；窗格是否存在以 layoutRef 为准。
  const runLogBindingsRef = useRef<Map<string, { streamId: string; path: string }>>(new Map());
  const workspaceRef = useRef<DockWorkspaceHandle | null>(null);
  const screenRef = useRef<Screen>(screen);
  screenRef.current = screen;
  const pathRef = useRef(path);
  pathRef.current = path;
  const layoutRef = useRef(layout);
  layoutRef.current = layout;
  const ctrlWActiveRef = useRef(ctrlWActive);
  ctrlWActiveRef.current = ctrlWActive;
  const ctrlWTimerRef = useRef<number | null>(null);
  const saveTimerRef = useRef<number | null>(null);
  const loadedPathRef = useRef('');
  const lastSavedJsonRef = useRef('');
  const prevOverlayRef = useRef<Overlay>(null);
  const lastWorkspaceFocusRef = useRef<HTMLElement | null>(null);
  const restoreFocusTargetRef = useRef<HTMLElement | null>(null);
  const recentPointerDownRef = useRef(false);
  const pointerDownTimerRef = useRef<number | null>(null);
  // 宿主独立窗口能力是否可用：不可用时提示明确，原画布仍可操作。
  const [popoutAvailable, setPopoutAvailable] = useState(false);
  // 正在创建的独立窗口请求（窗格 ID → 任务标识），用于丢弃过期响应。
  const popoutTasksRef = useRef<Map<string, number>>(new Map());
  const popoutTaskSeqRef = useRef(0);
  // 工作区就绪后触发独立窗口恢复；用 ref 规避 enterWorkspace 的依赖循环。
  const restorePopoutsRef = useRef<(workspace: string) => void>(() => undefined);

  const history = useRecentHistory(screen === 'main' && !popoutHost ? path : '', reloadToken);
  const historyActions = history.actions;

  // 切换项目或断线期间可能错过结束事件。旧布局无法区分手动与自动打开，只补编号。
  useEffect(() => {
    if (screen !== 'main' || !path || popoutHost) return;
    let cancelled = false;
    void rpc(RPC_METHODS.DispatchList, { workspacePath: path }).then(({ items }) => {
      if (cancelled || pathRef.current !== path) return;
      const runs = new Map(items.map((run) => [run.runId, run]));
      const sessions = new Map(items.filter((run) => run.sessionId).map((run) => [run.sessionId, run]));
      setLayout((prev) => {
        let next = prev;
        for (const pane of getAllPanes(prev)) {
          const props = pane.props;
          const run = props?.sessionId ? sessions.get(props.sessionId) : props?.logRunId ? runs.get(props.logRunId) : undefined;
          if (!run) continue;
          if (props?.autoRunId === run.runId && run.status !== DISPATCH_STATUS_RUNNING && run.status !== DISPATCH_STATUS_QUEUED) {
            next = closePane(next, pane.id);
          } else if (run.sliceId && !props?.sliceId) {
            next = updatePaneMeta(next, pane.id, {
              title: sliceTitle(run.sliceId, run.title || pane.title),
              props: { sliceId: run.sliceId },
            });
          }
        }
        return next;
      });
    }).catch(() => {
      // 历史记录不可用时保留布局，继续接收实时事件。
    });
    return () => { cancelled = true; };
  }, [path, screen, popoutHost, reloadToken]);


  useEffect(() => {
    document.documentElement.setAttribute('data-theme', skin);
  }, [skin]);

  useEffect(() => {
    const onPointerDown = () => {
      recentPointerDownRef.current = true;
      if (pointerDownTimerRef.current !== null) {
        window.clearTimeout(pointerDownTimerRef.current);
      }
      pointerDownTimerRef.current = window.setTimeout(() => {
        pointerDownTimerRef.current = null;
        recentPointerDownRef.current = false;
      }, 500);
    };
    const onKeyDownTrack = () => {
      recentPointerDownRef.current = false;
    };
    const onFocusIn = (event: FocusEvent) => {
      if (overlay !== null) {
        return;
      }
      const target = event.target;
      if (target instanceof HTMLElement && target.closest('.ma-shell__center')) {
        lastWorkspaceFocusRef.current = target;
      }
    };
    document.addEventListener('pointerdown', onPointerDown, true);
    document.addEventListener('keydown', onKeyDownTrack, true);
    document.addEventListener('focusin', onFocusIn, true);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown, true);
      document.removeEventListener('keydown', onKeyDownTrack, true);
      document.removeEventListener('focusin', onFocusIn, true);
      if (pointerDownTimerRef.current !== null) {
        window.clearTimeout(pointerDownTimerRef.current);
      }
    };
  }, [overlay]);

  useEffect(() => {
    const prev = prevOverlayRef.current;
    prevOverlayRef.current = overlay;
    if (prev === null && overlay !== null) {
      if (recentPointerDownRef.current && lastWorkspaceFocusRef.current?.isConnected) {
        restoreFocusTargetRef.current = lastWorkspaceFocusRef.current;
      } else {
        restoreFocusTargetRef.current =
          document.activeElement instanceof HTMLElement ? document.activeElement : null;
      }
      return;
    }
    if (prev !== null && overlay === null && screen === 'main') {
      const target = restoreFocusTargetRef.current;
      restoreFocusTargetRef.current = null;
      if (target && target.isConnected) {
        window.requestAnimationFrame(() => {
          target.focus({ preventScroll: true });
        });
      }
    }
  }, [overlay, screen]);

  const notify = useCallback((level: ToastLevel, title: string, body: string, id?: string) => {
    setToasts((prev) => {
      const item: ToastItem = { id: id ?? nextToastId(), level, title, body };
      const rest = id ? prev.filter((existing) => existing.id !== id) : prev;
      return [...rest, item];
    });
  }, []);

  const dismissToast = useCallback((id: string) => {
    setToasts((prev) => prev.filter((item) => item.id !== id));
  }, []);

  const applySkin = useCallback((next: Skin) => {
    setSkin(next);
  }, []);

  const cancelCtrlW = useCallback(() => {
    if (ctrlWTimerRef.current !== null) {
      window.clearTimeout(ctrlWTimerRef.current);
      ctrlWTimerRef.current = null;
    }
    ctrlWActiveRef.current = false;
    setCtrlWActive(false);
  }, []);

  const armCtrlW = useCallback(() => {
    if (ctrlWTimerRef.current !== null) {
      window.clearTimeout(ctrlWTimerRef.current);
    }
    ctrlWActiveRef.current = true;
    setCtrlWActive(true);
    ctrlWTimerRef.current = window.setTimeout(() => {
      ctrlWTimerRef.current = null;
      ctrlWActiveRef.current = false;
      setCtrlWActive(false);
    }, CTRL_W_TIMEOUT_MS);
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (ctrlWTimerRef.current !== null) {
        window.clearTimeout(ctrlWTimerRef.current);
      }
      if (saveTimerRef.current !== null) {
        window.clearTimeout(saveTimerRef.current);
      }
    };
  }, []);

  const persistLayoutNow = useCallback(
    (targetPath: string, targetLayout: WorkspaceLayoutState) => {
      if (targetPath === '') {
        return;
      }
      const data = serializeLayout(targetLayout);
      const encoded = JSON.stringify(data);
      if (encoded === lastSavedJsonRef.current) {
        return;
      }
      lastSavedJsonRef.current = encoded;
      void rpc(RPC_METHODS.LayoutSave, { path: targetPath, data }).catch((err: unknown) => {
        notify('err', '保存布局失败', errorText(err));
      });
    },
    [notify],
  );

  // 布局变更后防抖持久化到当前工作目录（layout.save）。
  useEffect(() => {
    if (screen !== 'main' || path === '' || loadedPathRef.current !== path) {
      return;
    }
    const data = serializeLayout(layout);
    const encoded = JSON.stringify(data);
    if (encoded === lastSavedJsonRef.current) {
      return;
    }
    if (saveTimerRef.current !== null) {
      window.clearTimeout(saveTimerRef.current);
    }
    saveTimerRef.current = window.setTimeout(() => {
      saveTimerRef.current = null;
      lastSavedJsonRef.current = encoded;
      void rpc(RPC_METHODS.LayoutSave, { path, data }).catch((err: unknown) => {
        notify('err', '保存布局失败', errorText(err));
      });
    }, LAYOUT_SAVE_DEBOUNCE_MS);
  }, [layout, path, screen, notify]);

  const refreshStatus = useCallback(async () => {
    const status = await rpc(RPC_METHODS.StatusSnapshot);
    const parsed = parseStatusSnapshot(status);
    if (parsed) {
      setStatusFields(parsed.fields);
      setWip(parsed.wip);
    }
  }, []);

  const fetchSnapshot = useCallback(async () => {
    const [cfg, status, list] = await Promise.all([
      rpc(RPC_METHODS.ConfigGet),
      rpc(RPC_METHODS.StatusSnapshot),
      rpc(RPC_METHODS.WorkspaceList),
    ]);
    setPolicy(cfg.approvalPolicy ?? 'ask');
    const nextSkin = parseSkin(cfg);
    if (nextSkin) {
      applySkin(nextSkin);
    }
    const parsedStatus = parseStatusSnapshot(status);
    if (parsedStatus) {
      setStatusFields(parsedStatus.fields);
      setWip(parsedStatus.wip);
    }
    const items = parseWorkspaceList(list);
    if (items) {
      setWorkspaces(items);
    }
  }, [applySkin]);

  const flushPendingLayout = useCallback(() => {
    if (saveTimerRef.current !== null) {
      window.clearTimeout(saveTimerRef.current);
      saveTimerRef.current = null;
      if (pathRef.current !== '' && loadedPathRef.current === pathRef.current) {
        persistLayoutNow(pathRef.current, layoutRef.current);
      }
    }
  }, [persistLayoutNow]);

  const switchWorkspaceViaHost = useCallback(
    async (targetPath: string): Promise<'switched' | 'focused' | 'same'> => {
      flushPendingLayout();
      const res = await switchWindowWorkspace(targetPath);
      if (res.switched) {
        // 宿主会拉起新窗口并在短暂延迟后关闭当前旧窗，这里不再在旧窗内加载新目录状态。
        return 'switched';
      }
      if (res.focusedExisting) {
        notify('info', '已在其他窗口打开', '该目录已在另一个 L 窗口打开，已为你切到对应窗口');
        return 'focused';
      }
      return 'same';
    },
    [flushPendingLayout, notify],
  );

  const enterWorkspace = useCallback(
    async (target: string): Promise<string> => {
      try {
        flushPendingLayout();
        const item = await rpc(RPC_METHODS.WorkspaceOpen, { path: target });
        // 进入前先向桌面宿主申领目录单占：目录已被另一 L 窗口占用时宿主会激活对方窗口并返回冲突，
        // 此时停留在选目录页，不加载布局也不切到 main，避免本窗重复打开同一目录。
        try {
          await designBindWorkspace(item.path);
        } catch (bindErr) {
          if (!isDesignWorkspaceConflict(bindErr)) {
            throw bindErr;
          }
          notify('info', '已在其他窗口打开', '该目录已在另一个 L 窗口打开，已为你切到对应窗口');
          setScreen('picker');
          return '';
        }
        const [layoutRes, statusRes, terminals] = await Promise.all([
          rpc(RPC_METHODS.LayoutGet, { path: item.path }),
          rpc(RPC_METHODS.StatusSnapshot).catch(() => null),
          rpc(RPC_METHODS.TerminalList, { workspacePath: item.path }).then(parseTerminalList).catch(() => null),
        ]);
        const restored = deserializeLayout(layoutRes.data);
        loadedPathRef.current = item.path;
        lastSavedJsonRef.current = JSON.stringify(serializeLayout(restored));
        // 运行与日志流的缓存属于当前工作目录，切换目录后清空；窗格里已绑定的 streamId 仍由各自视图续订。
        runLogBindingsRef.current.clear();
        closedRunLogsRef.current.clear();
        autoLocatedRunIdsRef.current.clear();
        const workspaceChanged = pathRef.current !== item.path;
        if (workspaceChanged) draftCache.current.clear();
        setPath(item.path);
        pathRef.current = item.path;
        // 把实际打开的工作目录同步给桌面宿主，设计稿接口据此限定边界；切换项目时清理旧认领缓存。
        if (workspaceChanged) {
          clearClaimedPreviews();
          claimedPreviewQueueRef.current.clear();
        }
        const next = terminals ? syncTerminalPanes(restored, terminals, 'restore') : restored;
        setLayout(next);
        // 工作区就绪后再按记录恢复独立窗口，避免窗口在布局与稿件上下文就绪前打开。
        restorePopoutsRef.current(item.path);
        if (statusRes) {
          const parsedStatus = parseStatusSnapshot(statusRes);
          if (parsedStatus) {
            setStatusFields(parsedStatus.fields);
            setWip(parsedStatus.wip);
          }
        }
        setScreen('main');
        setOverlay(null);
        cancelCtrlW();
        void setWindowTitle(`L · ${item.path}`).catch(() => {
          // 标题更新失败不影响进入目录，窗口标题保持原值。
        });
        return '';
      } catch (err) {
        return errorText(err);
      }
    },
    [cancelCtrlW, flushPendingLayout, notify],
  );

  const switchSkin = useCallback(
    async (next: Skin) => {
      try {
        await rpc(RPC_METHODS.ConfigSetSkin, { skin: next });
      } catch (err) {
        notify('err', '切换皮肤失败', errorText(err));
      }
    },
    [notify],
  );

  const toggleCollapse = useCallback(() => {
    setLayout((prev) => setNavCollapsed(prev, !prev.navCollapsed));
  }, []);

  const triggerNewDesktopWindow = useCallback(() => {
    const currentPath = pathRef.current;
    if (currentPath === '') {
      notify('warn', '打开新窗口失败', '当前尚未打开工作目录');
      return;
    }
    void openNewWindow(currentPath).catch((err: unknown) => {
      notify('err', '打开新窗口失败', errorText(err));
    });
  }, [notify]);

  const restoreTerminals = useCallback(() => {
    const workspacePath = pathRef.current;
    void rpc(RPC_METHODS.TerminalList, { workspacePath }).then((res) => {
      if (workspacePath !== pathRef.current) return;
      const items = parseTerminalList(res);
      if (!items) throw new Error('终端列表格式异常');
      setLayout((prev) => syncTerminalPanes(prev, items, 'all'));
    }).catch((err) => notify('err', '读取终端列表失败', errorText(err)));
  }, [notify]);

  const handleTerminalCreated = useCallback((meta: TerminalMeta) => {
    if (meta.workspacePath === pathRef.current) setLayout((prev) => openTerminalPane(prev, meta));
  }, []);

  const handleClosePane = useCallback((paneId: string) => {
    const pane = getAllPanes(layoutRef.current).find((item) => item.id === paneId);
    const termId = pane?.kind === 'terminal' && pane.props?.termId;
    if (!termId) {
      setLayout((prev) => closePane(prev, paneId));
      return;
    }
    // 关闭成功后由 terminal.list 同步所有窗口，失败时保留标签以便重试。
    void rpc(RPC_METHODS.TerminalClose, { termId }).catch((err) =>
      notify('err', '关闭终端失败', errorText(err)),
    );
  }, [notify]);

  const handleWindowAction = useCallback(
    (key: string): boolean => {
      const current = layoutRef.current;
      const focusedId = current.focusedPaneId;
      const size = workspaceRef.current?.getWorkspaceSize();

      switch (key) {
        case 'h':
          setLayout((prev) =>
            moveFocusByDirection(prev, 'left', workspaceRef.current?.getPaneRects() ?? new Map()),
          );
          return true;
        case 'j':
          setLayout((prev) =>
            moveFocusByDirection(prev, 'down', workspaceRef.current?.getPaneRects() ?? new Map()),
          );
          return true;
        case 'k':
          setLayout((prev) =>
            moveFocusByDirection(prev, 'up', workspaceRef.current?.getPaneRects() ?? new Map()),
          );
          return true;
        case 'l':
          setLayout((prev) =>
            moveFocusByDirection(prev, 'right', workspaceRef.current?.getPaneRects() ?? new Map()),
          );
          return true;
        case 'K':
          if (focusedId) {
            setLayout((prev) => dockPaneToArea(prev, focusedId, 'center'));
          }
          return true;
        case 'J':
          if (focusedId) {
            setLayout((prev) => dockPaneToArea(prev, focusedId, 'bottom'));
          }
          return true;
        case 'L':
          if (focusedId) {
            setLayout((prev) => dockPaneToArea(prev, focusedId, 'right'));
          }
          return true;
        case 'f':
          if (focusedId) {
            setLayout((prev) => toggleFloatPane(prev, focusedId, size));
          }
          return true;
        case 'ArrowLeft':
          if (focusedId) {
            setLayout((prev) => moveFloatingPane(prev, focusedId, -FLOAT_KEYBOARD_STEP_PX, 0, size));
          }
          return true;
        case 'ArrowRight':
          if (focusedId) {
            setLayout((prev) => moveFloatingPane(prev, focusedId, FLOAT_KEYBOARD_STEP_PX, 0, size));
          }
          return true;
        case 'ArrowUp':
          if (focusedId) {
            setLayout((prev) => moveFloatingPane(prev, focusedId, 0, -FLOAT_KEYBOARD_STEP_PX, size));
          }
          return true;
        case 'ArrowDown':
          if (focusedId) {
            setLayout((prev) => moveFloatingPane(prev, focusedId, 0, FLOAT_KEYBOARD_STEP_PX, size));
          }
          return true;
        case '+':
        case '=':
          if (focusedId) {
            setLayout((prev) => resizeFocusedPane(prev, focusedId, 'height', 1, size));
          }
          return true;
        case '-':
        case '_':
          if (focusedId) {
            setLayout((prev) => resizeFocusedPane(prev, focusedId, 'height', -1, size));
          }
          return true;
        case '>':
          if (focusedId) {
            setLayout((prev) => resizeFocusedPane(prev, focusedId, 'width', 1, size));
          }
          return true;
        case '<':
          if (focusedId) {
            setLayout((prev) => resizeFocusedPane(prev, focusedId, 'width', -1, size));
          }
          return true;
        case 'z':
          if (focusedId) {
            setLayout((prev) => toggleMaximizePane(prev, focusedId));
          }
          return true;
        case 's':
          if (focusedId) {
            setLayout((prev) => splitPane(prev, focusedId, 'vertical'));
          }
          return true;
        case '4':
          setLayout((prev) => toggleWorkspaceLayoutMode(prev, focusedId));
          return true;
        case 'v':
          if (focusedId) {
            setLayout((prev) => splitPane(prev, focusedId, 'horizontal'));
          }
          return true;
        case 'x':
          if (focusedId) {
            handleClosePane(focusedId);
          }
          return true;
        case 'n':
          triggerNewDesktopWindow();
          return true;
        default:
          return false;
      }
    },
    [handleClosePane, triggerNewDesktopWindow],
  );

  const openDesignDialog = useCallback(() => {
    cancelCtrlW();
    setOverlay('designs');
  }, [cancelCtrlW]);

  const handleOpenProviders = useCallback(
    (tab: ProvidersTabTarget, focus: ProvidersFocusTarget = 'providers') => {
      cancelCtrlW();
      setProvidersTarget((prev) => ({ tab, focus, nonce: prev.nonce + 1 }));
      setProvidersHeaderState({ tab, focusSection: focus });
      setOverlay('providers');
      providersHandleRef.current?.openTab(tab, focus);
    },
    [cancelCtrlW],
  );

  const openMainAgentPicker = useCallback(() => {
    if (pathRef.current === '') {
      notify('warn', '请先打开工作目录', '进入工作目录后才能选择主Agent 开工');
      return;
    }
    cancelCtrlW();
    setOverlay('main-agent');
  }, [cancelCtrlW, notify]);

  const executeCommand = useCallback(
    (id: CommandId) => {
      returnToSettingsRef.current = false;
      switch (id) {
        case 'pick-main-agent':
          openMainAgentPicker();
          return;
        case 'switch-workspace':
          cancelCtrlW();
          if (pathRef.current !== '') {
            void switchWorkspaceViaHost('').catch((err: unknown) => {
              notify('err', '切换工作目录失败', errorText(err));
            });
            return;
          }
          setOverlay(null);
          setScreen('picker');
          void setWindowTitle('L').catch(() => {
            // 未选目录时标题回退失败不影响功能。
          });
          return;
        case 'switch-skin':
          void switchSkin(cycleSkin(skin));
          return;
        case 'toggle-nav':
          toggleCollapse();
          return;
        case 'open-logs':
          setLayout((prev) => openOrFocusLogPane(prev, { title: '日志观察', pending: true, activate: true }));
          return;
        case 'new-logs':
          setLayout((prev) => openOrFocusLogPane(prev, { title: '日志观察', pending: true, activate: true }));
          return;
        case 'open-slices':
          setLayout((prev) => openOrActivatePane(prev, 'slices'));
          return;
        case 'open-archive':
          setLayout((prev) => openOrActivatePane(prev, 'archive'));
          return;
        case 'open-replay':
          setLayout((prev) => openOrActivatePane(prev, 'replay'));
          return;
        case 'open-designs':
          openDesignDialog();
          return;
        case 'open-providers':
          handleOpenProviders('providers', 'providers');
          return;
        case 'open-settings':
          cancelCtrlW();
          setOverlay('settings');
          return;
        case 'restore-terminals':
          restoreTerminals();
          return;
        case 'open-session':
          setLayout((prev) => openOrActivatePane(prev, 'session'));
          return;
        case 'win-focus-next':
          setLayout((prev) => cycleFocus(prev, false));
          return;
        case 'win-focus-left':
          handleWindowAction('h');
          return;
        case 'win-focus-down':
          handleWindowAction('j');
          return;
        case 'win-focus-up':
          handleWindowAction('k');
          return;
        case 'win-focus-right':
          handleWindowAction('l');
          return;
        case 'win-dock-center':
          handleWindowAction('K');
          return;
        case 'win-dock-bottom':
          handleWindowAction('J');
          return;
        case 'win-dock-right':
          handleWindowAction('L');
          return;
        case 'win-toggle-float':
          handleWindowAction('f');
          return;
        case 'win-toggle-maximize':
          handleWindowAction('z');
          return;
        case 'win-split-vertical':
          handleWindowAction('s');
          return;
        case 'win-split-four':
          handleWindowAction('4');
          return;
        case 'win-split-horizontal':
          handleWindowAction('v');
          return;
        case 'win-resize-taller':
          handleWindowAction('+');
          return;
        case 'win-resize-shorter':
          handleWindowAction('-');
          return;
        case 'win-resize-wider':
          handleWindowAction('>');
          return;
        case 'win-resize-narrower':
          handleWindowAction('<');
          return;
        case 'win-close':
          handleWindowAction('x');
          return;
        case 'win-new-desktop':
          handleWindowAction('n');
          return;
        case 'win-reset-layout':
          setLayout((prev) => createDefaultLayout(prev.navCollapsed));
          return;
        case 'gallery':
          setLayout((prev) => openOrActivatePane(prev, 'gallery'));
          return;
        case 'help':
          setOverlay('help');
          return;
        default:
          return;
      }
    },
    [
      cancelCtrlW,
      handleOpenProviders,
      handleWindowAction,
      notify,
      openDesignDialog,
      openMainAgentPicker,
      restoreTerminals,
      skin,
      switchSkin,
      switchWorkspaceViaHost,
      toggleCollapse,
    ],
  );

  const registerSessionForPane = useCallback((paneId: string, handle: SessionViewHandle | null) => {
    if (handle) {
      sessionHandlesRef.current.set(paneId, handle);
    } else {
      sessionHandlesRef.current.delete(paneId);
    }
  }, []);

  const registerSlicesForPane = useCallback((paneId: string, handle: SlicesViewHandle | null) => {
    if (handle) {
      slicesHandlesRef.current.set(paneId, handle);
    } else {
      slicesHandlesRef.current.delete(paneId);
    }
  }, []);

  const registerArchiveForPane = useCallback((paneId: string, handle: TaskArchiveHandle | null) => {
    if (handle) {
      archiveHandlesRef.current.set(paneId, handle);
    } else {
      archiveHandlesRef.current.delete(paneId);
    }
  }, []);

  /** 打开或聚焦任务档案窗格，并定位到指定任务与运行记录。 */
  const focusArchiveTask = useCallback((taskUid: string, runId?: string) => {
    const uid = taskUid.trim();
    if (uid === '') {
      return;
    }
    const normalizedRunId = runId?.trim() ?? '';
    const existing = findFirstPaneByKind(layoutRef.current, 'archive');
    setLayout((prev) => {
      const target = findFirstPaneByKind(prev, 'archive');
      if (target) {
        const updated = updatePaneMeta(prev, target.id, {
          props: {
            archiveTaskUid: uid,
            archiveRunId: normalizedRunId,
          },
        });
        return focusPane({ ...updated, maximizedPaneId: null }, target.id);
      }
      return openOrActivatePane(prev, 'archive', {
        props: {
          archiveTaskUid: uid,
          ...(normalizedRunId !== '' ? { archiveRunId: normalizedRunId } : {}),
        },
      });
    });
    if (existing) {
      archiveHandlesRef.current.get(existing.id)?.selectTask(uid, normalizedRunId || undefined);
    }
  }, []);

  /** 从任务清单跳转到对应任务档案：优先使用 taskUid，缺失时按 runId 决策详情或清单编号反查。 */
  const openArchiveFromSlice = useCallback(
    (target: SliceArchiveTarget) => {
      const seq = ++archiveJumpSeqRef.current;
      const workspace = pathRef.current;
      const runId = target.runId?.trim() ?? '';
      const directUid = target.taskUid?.trim() ?? '';
      if (directUid !== '') {
        focusArchiveTask(directUid, runId || undefined);
        return;
      }
      if (workspace === '') {
        notify('warn', '无法打开任务档案', '当前尚未打开工作目录');
        return;
      }
      void (async () => {
        let resolvedUid = '';
        if (runId !== '') {
          try {
            const detail = await selectionDecisionGet({ workspacePath: workspace, runId });
            resolvedUid = detail.taskUid?.trim() ?? '';
          } catch {
            // 决策详情暂不可用时回退按清单编号检索档案。
          }
        }
        if (archiveJumpSeqRef.current !== seq || !mountedRef.current || pathRef.current !== workspace) {
          return;
        }
        const listId = target.listId?.trim() ?? '';
        if (resolvedUid === '' && listId !== '') {
          try {
            const res = await selectionArchiveList({ workspacePath: workspace, listId, limit: 200 });
            const needle = target.taskId.trim().toLowerCase();
            const matched = res.items.find(
              (item) =>
                (item.taskId ?? '').trim().toLowerCase() === needle ||
                (item.taskNo ?? '').trim().toLowerCase() === needle,
            );
            resolvedUid = matched?.taskUid?.trim() ?? '';
          } catch (err) {
            if (archiveJumpSeqRef.current === seq && mountedRef.current && pathRef.current === workspace) {
              notify('err', '查询任务档案失败', errorText(err));
            }
            return;
          }
        }
        if (archiveJumpSeqRef.current !== seq || !mountedRef.current || pathRef.current !== workspace) {
          return;
        }
        if (resolvedUid !== '') {
          focusArchiveTask(resolvedUid, runId || undefined);
          return;
        }
        const label = [listId, target.taskId].filter(Boolean).join(' / ');
        notify('info', '未找到任务档案', `${label || '该任务'}尚未生成任务档案记录`);
      })();
    },
    [focusArchiveTask, notify],
  );

  const registerLogsForPane = useCallback((paneId: string, handle: LogWatchViewHandle | null) => {
    if (handle) {
      logsHandlesRef.current.set(paneId, handle);
    } else {
      logsHandlesRef.current.delete(paneId);
    }
  }, []);

  const registerProvidersHandle = useCallback((handle: ProvidersViewHandle | null) => {
    providersHandleRef.current = handle;
  }, []);

  const registerTerminalForPane = useCallback((paneId: string, handle: TerminalViewHandle | null) => {
    if (handle) {
      terminalHandlesRef.current.set(paneId, handle);
    } else {
      terminalHandlesRef.current.delete(paneId);
    }
  }, []);

  const handleSessionStatus = useCallback((status: StatusKind | null, spinning: boolean) => {
    setSessionStatus(status);
    setSessionSpinning(spinning);
  }, []);

  /**
   * 打开或定位单个日志窗格：外部运行按 runId 各自一窗，独立观察按 streamId 一窗；
   * 复用停靠、浮动与布局持久化，activate=false 的自动定位不抢焦点。目标已存在时是幂等的。
   */
  const openLogPane = useCallback((target: Parameters<typeof openOrFocusLogPane>[1]) => {
    setLayout((prev) => openOrFocusLogPane(prev, target));
  }, []);

  /** 视图绑定或重连得到真实流标识后回写窗格属性，保留用户当前的停靠或浮动位置。 */
  const bindLogStream = useCallback((paneId: string, meta: LogStreamMeta, kind: 'managed' | 'observer') => {
    if (meta.runId !== '') {
      runLogBindingsRef.current.set(meta.runId, { streamId: meta.streamId, path: meta.path });
    }
    setLayout((prev) => updatePaneMeta(prev, paneId, {
      props: {
        logStreamId: meta.streamId,
        ...(meta.path !== '' ? { logPath: meta.path } : {}),
        ...(kind === 'managed' ? { logKind: 'managed', ...(meta.runId !== '' ? { logRunId: meta.runId } : {}) } : { logKind: 'observer' }),
      },
    }));
  }, []);

  const rememberSession = useCallback((paneId: string, sessionId: string, title: string) => {
    setLayout((prev) => {
      const pane = getAllPanes(prev).find((item) => item.id === paneId);
      const props = pane?.props?.sessionId === sessionId ? { sessionId } : { sessionId, autoRunId: undefined, sliceId: undefined };
      return updatePaneMeta(prev, paneId, { title, props });
    });
  }, []);

  /** 新会话创建完成后把选定确认版本写入其草稿，仅未发送引用，不自动发消息。 */
  const handleSessionCreatedForDraft = useCallback((sessionId: string) => {
    const confirmed = latestConfirmedRef.current;
    const target = sessionId.trim();
    if (!confirmed || target === '') {
      return;
    }
    setDesignReferencesBySession((prev) => {
      const existing = prev[target] ?? [];
      if (existing.some((item) => item.id === confirmed.id)) {
        return prev;
      }
      return { ...prev, [target]: [...existing, confirmed] };
    });
  }, []);

  const showSessionPane = useCallback((sessionId: string, activate = true, run?: RunLogTarget) => {
    setLayout((prev) => {
      const existing = findSessionPane(prev, sessionId);
      if (existing) {
        return activate ? focusPane({ ...prev, maximizedPaneId: null }, existing.id) : prev;
      }
      return openOrActivatePane(prev, 'session', {
        forceNew: true,
        title: run && sliceTitle(run.sliceId, run.title || run.sliceId || run.runId),
        props: { sessionId, sliceId: run?.sliceId, autoRunId: activate ? undefined : run?.runId },
        activate,
      });
    });
  }, []);

  const openSessionPane = useCallback((sessionId: string, activate = true, run?: RunLogTarget) => {
    showSessionPane(sessionId, activate, run);
    // 新开发会话草稿带上最近确认的定稿版本引用（仅未发送引用，不自动发送）。
    handleSessionCreatedForDraft(sessionId);
  }, [handleSessionCreatedForDraft, showSessionPane]);

  /**
   * 新建会话并预填定时任务创建提示词：只打开新会话并填入提示词，不直接代建任务。
   * 提示词按会话标识暂存，由会话窗格挂载时注入其初始草稿并随即消费。
   */
  const openScheduleCreationSession = useCallback((sessionId: string, prompt: string) => {
    schedulePromptSeedRef.current.set(sessionId, prompt);
    setLayout((prev) => openOrActivatePane(prev, 'session', {
      forceNew: true,
      props: { sessionId },
      activate: true,
    }));
    handleSessionCreatedForDraft(sessionId);
  }, [handleSessionCreatedForDraft]);

  /** 会话窗格已把暂存的创建提示词并入草稿，随后清掉这条一次性预填。 */
  const clearSchedulePromptSeed = useCallback((sessionId: string) => {
    schedulePromptSeedRef.current.delete(sessionId);
  }, []);

  /** 定时任务页的“在会话中创建”：新建交互会话并填入原版创建提示词。 */
  const startScheduleTaskCreation = useCallback(async () => {
    const workspacePath = pathRef.current;
    if (workspacePath === '') {
      notify('warn', '新建定时任务失败', '请先打开工作目录');
      return;
    }
    try {
      const meta = parseSessionMeta(await rpc(RPC_METHODS.SessionCreate, {
        workspacePath, mode: SESSION_MODE_INTERACTIVE, tier: '', title: '',
      }));
      if (!meta) throw new Error('服务端未返回有效的会话信息');
      if (!mountedRef.current || pathRef.current !== workspacePath) return;
      openScheduleCreationSession(meta.id, scheduleText('host.createPrompt'));
    } catch (err) {
      if (mountedRef.current) notify('err', '新建定时任务失败', errorText(err));
    }
  }, [notify, openScheduleCreationSession]);

  /** 打开定时任务页并聚焦该窗口；任务级定位由任务页自身的列表选中完成。 */
  const openSchedulePane = useCallback(() => {
    setLayout((prev) => openOrActivatePane(prev, 'automation'));
  }, []);

  /**
   * 会话内点击定时任务卡片时的跳转入口：打开定时任务页并聚焦。
   * 任务页未暴露按任务标识定位的入参，本片不改动其内部逻辑，因此只落顶层跳转。
   */
  const handleOpenScheduleTask = useCallback((_taskId: string) => {
    openSchedulePane();
  }, [openSchedulePane]);

  /** 定时任务删除落定后的统一页面级提示。 */
  const handleScheduleDeleteReported = useCallback((outcome: CatalogDeleteOutcome) => {
    if (outcome === 'deleted') {
      notify('ok', '定时任务', scheduleText('toast.deleted'));
    } else if (outcome === 'failed') {
      notify('err', '定时任务', scheduleText('toast.deleteFailed'));
    }
  }, [notify]);

  /** 定时任务页“新建任务”入口：点击后不立即代建，先打开会话填入提示词。 */
  const handleScheduleNewTask = useCallback(() => {
    void startScheduleTaskCreation();
  }, [startScheduleTaskCreation]);

  const registerDesignForPane = useCallback((paneId: string, handle: DesignViewHandle | null) => {
    if (handle) {
      designHandlesRef.current.set(paneId, handle);
    } else {
      designHandlesRef.current.delete(paneId);
    }
  }, []);

  /**
   * 打开或聚焦右侧设计稿预览标签：重复打开同一稿件只聚焦原标签，不新建。
   * activate 为 false 时（事件驱动的后台打开）只更新布局，不抢占用户输入焦点。
   */
  const setDesignReferences = useCallback((sessionId: string, refs: DesignReference[]) => {
    const id = sessionId.trim();
    if (id === '') {
      return;
    }
    setDesignReferencesBySession((prev) => ({ ...prev, [id]: refs }));
  }, []);

  const appendDesignReference = useCallback((targetSessionId: string, selection: DesignSelectionSnapshot) => {
    const target = targetSessionId.trim();
    if (target === '') {
      return;
    }
    const nextRef = createDesignReference(selection);
    setDesignReferencesBySession((prev) => {
      const existing = prev[target] ?? [];
      if (existing.some((item) => item.id === nextRef.id && item.invalidReason === undefined)) {
        return prev;
      }
      const cleaned = existing.filter((item) => item.id !== nextRef.id);
      return { ...prev, [target]: [...cleaned, nextRef] };
    });
  }, []);

  /** 用户确认定稿版本后记录并带入已打开会话草稿；新建开发会话时也写入未发送引用。 */
  const handleConfirmedVersion = useCallback((confirmed: DesignConfirmedReference) => {
    const nextRef = createConfirmedDesignReference(confirmed);
    latestConfirmedRef.current = nextRef;
    setDesignReferencesBySession((prev) => {
      let changed = false;
      const next: Record<string, DesignReference[]> = {};
      for (const [sessionId, refs] of Object.entries(prev)) {
        const rest = refs.filter((item) => !(item.scope === 'confirmed' && item.designId === confirmed.designId));
        if (rest.length !== refs.length) {
          changed = true;
        }
        next[sessionId] = [...rest, nextRef];
      }
      return changed ? next : prev;
    });
  }, []);

  /**
   * 设计稿窗口上报预览上下文后，把引用同一稿件但修订、历史标记或渲染代次已变化的元素引用标为失效，
   * 防止旧选区在切稿或重载后静默复用。
   */
  const handleDesignPreviewContext = useCallback(
    (paneId: string, context: { designId: string; revision: number; historical: boolean; generation: number } | null) => {
      if (context === null) {
        designContextsRef.current.delete(paneId);
        return;
      }
      designContextsRef.current.set(paneId, context);
      setDesignReferencesBySession((prev) => {
        let changed = false;
        const next: Record<string, DesignReference[]> = {};
        for (const [sessionId, refs] of Object.entries(prev)) {
          const mapped = refs.map((ref) => {
            if (ref.scope !== 'element' || ref.designId !== context.designId || ref.invalidReason !== undefined) {
              return ref;
            }
            if (ref.revision !== context.revision || ref.historical !== context.historical) {
              changed = true;
              return { ...ref, invalidReason: '设计稿已切换方案或修订，请重新选取' };
            }
            if (ref.renderedGeneration !== 0 && ref.renderedGeneration !== context.generation) {
              changed = true;
              return { ...ref, invalidReason: '预览已重新渲染，请重新选取' };
            }
            return ref;
          });
          next[sessionId] = mapped;
        }
        return changed ? next : prev;
      });
    },
    [],
  );

  /**
   * 按关联稿件重开设计稿窗口：恢复上次视口、布局宽度与缩放，清掉主动关闭记录；
   * 已打开则聚焦复用，不新建窗格。
   */
  const reopenDesignPane = useCallback((designId: string, revision: number, sessionId = '') => {
    const id = designId.trim();
    if (id === '') {
      return;
    }
    const normalizedRevision = Number.isFinite(revision) && revision > 0 ? Math.floor(revision) : 0;
    closedDesignRef.current.delete(`${id}#${normalizedRevision}`);
    // 同稿同修订已有独立窗口记录即由副屏承载（含重启后尚未重新就绪的），主窗口不再开第二份。
    const popout = findPopoutByDesign(layoutRef.current, id, normalizedRevision);
    if (popout && pathRef.current !== '') {
      void popoutOpen({
        workspacePath: pathRef.current,
        paneId: popout.paneId,
        popoutId: popout.popoutId,
        kind: 'design',
        designId: id,
        revision: normalizedRevision,
        title: popout.title,
      }).catch((err: unknown) => {
        notify('err', '聚焦独立窗口失败', errorText(err));
      });
      return;
    }
    const prefs = designPrefsRef.current.get(`${id}#${normalizedRevision}`);
    const designName = getAllPanes(layoutRef.current).find(
      (pane) => pane.kind === 'design' && pane.props?.designId === id,
    )?.title;
    setLayout((prev) => openOrFocusDesignPane(prev, {
      designId: id,
      title: designName ?? id,
      revision: normalizedRevision,
      ...(sessionId.trim() !== '' ? { sessionId: sessionId.trim() } : {}),
      ...(prefs?.viewport ? { viewport: prefs.viewport } : {}),
      ...(typeof prefs?.width === 'number' ? { width: prefs.width } : {}),
      ...(typeof prefs?.zoom === 'number' ? { zoom: prefs.zoom } : {}),
    }));
  }, [notify]);

  /**
   * 记录设计稿窗口被用户主动关闭：记住其视口缩放便于按稿重开，
   * 并把该稿在已打开会话中的元素引用标为失效，同轮更新事件不再自动弹出。
   */
  useEffect(() => {
    const currentPanes = new Map<string, PaneWindow>();
    for (const pane of getAllPanes(layout)) {
      if (pane.kind === 'design') {
        currentPanes.set(pane.id, pane);
      }
    }
    const previous = prevDesignPaneIdsRef.current;
    for (const [paneId, prevPane] of previous.entries()) {
      if (currentPanes.has(paneId)) {
        continue;
      }
      const designId = stringProp(prevPane.props?.designId) ?? '';
      const revision = typeof prevPane.props?.designRevision === 'number' ? prevPane.props.designRevision : 0;
      if (designId === '') {
        continue;
      }
      closedDesignRef.current.add(`${designId}#${revision}`);
      designPrefsRef.current.set(`${designId}#${revision}`, {
        ...(stringProp(prevPane.props?.designViewport) ? { viewport: stringProp(prevPane.props?.designViewport) } : {}),
        ...(typeof prevPane.props?.designWidth === 'number' ? { width: prevPane.props.designWidth } : {}),
        ...(typeof prevPane.props?.designZoom === 'number' ? { zoom: prevPane.props.designZoom } : {}),
      });
      designContextsRef.current.delete(paneId);
      setDesignReferencesBySession((prev) => {
        let changed = false;
        const next: Record<string, DesignReference[]> = {};
        for (const [sessionId, refs] of Object.entries(prev)) {
          const mapped = refs.map((ref) => {
            if (ref.scope === 'element' && ref.designId === designId && ref.revision === revision && ref.invalidReason === undefined) {
              changed = true;
              return { ...ref, invalidReason: '设计稿窗口已关闭，请重新选取' };
            }
            return ref;
          });
          next[sessionId] = mapped;
        }
        return changed ? next : prev;
      });
    }
    const nextPrev = new Map<string, PaneWindow>();
    for (const [paneId, pane] of currentPanes.entries()) {
      nextPrev.set(paneId, pane);
    }
    prevDesignPaneIdsRef.current = nextPrev;
  }, [layout]);

  const openDesignPane = useCallback(
    (designId: string, title: string, sessionId = '', openId = '', activate = true, revision = 0) => {
      const id = designId.trim();
      if (id === '') {
        return;
      }
      // 手动从列表/重开打开时清除主动关闭记录，允许再次自动弹出。
      closedDesignRef.current.delete(`${id}#${revision}`);
      // 同稿同修订已有独立窗口记录即由副屏承载（含重启后尚未重新就绪的），主窗口不再开第二份。
      const popout = findPopoutByDesign(layoutRef.current, id, revision);
      if (popout && pathRef.current !== '') {
        void popoutOpen({
          workspacePath: pathRef.current,
          paneId: popout.paneId,
          popoutId: popout.popoutId,
          kind: 'design',
          designId: id,
          revision,
          title: popout.title,
        }).catch((err: unknown) => {
          notify('err', '聚焦独立窗口失败', errorText(err));
        });
        return;
      }
      setLayout((prev) => openOrFocusDesignPane(prev, {
        designId: id,
        title: title.trim() || id,
        revision,
        ...(sessionId.trim() !== '' ? { sessionId: sessionId.trim() } : {}),
        ...(openId.trim() !== '' ? { openId: openId.trim() } : {}),
        activate,
      }));
    },
    [notify],
  );

  const updateDesignPane = useCallback(
    (paneId: string, patch: { title?: string; props?: Record<string, string | number | boolean | undefined> }) => {
      setLayout((prev) => updatePaneMeta(prev, paneId, patch));
    },
    [],
  );

  const openBesideDesign = useCallback(
    (sourcePaneId: string, next: { designId: string; revision: number; title: string }) => {
      const id = next.designId.trim();
      if (id === '') {
        return;
      }
      setLayout((prev) => openDesignPaneBeside(prev, sourcePaneId, {
        designId: id,
        revision: next.revision,
        title: next.title.trim() || id,
      }));
    },
    [],
  );

  /**
   * 把窗格移至独立窗口（副屏）：先在布局里记下来源位置与活动稿标识，窗格本体留在原处，
   * 子窗内容就绪后才真正转移；宿主不可用或创建失败时撤销记录，保留原窗格可继续操作。
   */
  /** 按窗格类型取出独立窗口里渲染对应内容所需的标识符；design 不走这条路径，有自己的 designId/revision 字段。 */
  const buildPanePropsForPopout = useCallback((pane: PaneWindow): Record<string, string> => {
    switch (pane.kind) {
      case 'session': {
        const sessionId = stringProp(pane.props?.sessionId);
        return sessionId ? { sessionId } : {};
      }
      case 'terminal': {
        const termId = stringProp(pane.props?.termId);
        return termId ? { termId } : {};
      }
      case 'logs': {
        const logRunId = stringProp(pane.props?.logRunId);
        return logRunId ? { logRunId } : {};
      }
      case 'archive': {
        const archiveTaskUid = stringProp(pane.props?.archiveTaskUid);
        const archiveRunId = stringProp(pane.props?.archiveRunId);
        return {
          ...(archiveTaskUid ? { archiveTaskUid } : {}),
          ...(archiveRunId ? { archiveRunId } : {}),
        };
      }
      default:
        return {};
    }
  }, []);

  const moveToPopout = useCallback(
    (paneId: string) => {
      const workspace = pathRef.current;
      const loc = findPaneLocation(layoutRef.current, paneId);
      if (workspace === '' || !loc) {
        return;
      }
      const supportedKinds = ['design', 'session', 'terminal', 'logs', 'slices', 'automation', 'weixin', 'gallery'];
      if (!supportedKinds.includes(loc.pane.kind)) {
        notify('warn', '暂不支持独立窗口', '当前窗格类型暂不能移至独立窗口');
        return;
      }
      const designId = loc.pane.kind === 'design' ? stringProp(loc.pane.props?.designId) ?? '' : '';
      if (loc.pane.kind === 'design' && designId === '') {
        notify('warn', '无法移至独立窗口', '该窗格尚未绑定设计稿');
        return;
      }
      const paneProps = buildPanePropsForPopout(loc.pane);
      // 同稿同修订已有独立窗口时只聚焦副屏窗口，不增窗也不重复认领。
      const existing = loc.pane.kind === 'design'
        ? findPopoutByDesign(layoutRef.current, designId, numberPropOf(loc.pane.props?.designRevision))
        : findPopoutByPaneId(layoutRef.current, paneId);
      if (existing) {
        void popoutOpen({
          workspacePath: workspace,
          paneId: existing.paneId,
          popoutId: existing.popoutId,
          kind: loc.pane.kind,
          designId,
          revision: numberPropOf(existing.pane.props?.designRevision),
          title: existing.title,
          paneProps,
        }).catch((err: unknown) => {
          notify('err', '聚焦独立窗口失败', errorText(err));
        });
        return;
      }

      const task = ++popoutTaskSeqRef.current;
      popoutTasksRef.current.set(paneId, task);
      const revision = numberPropOf(loc.pane.props?.designRevision);
      setLayout((prev) => beginPopoutTransfer(prev, paneId, paneId));
      void popoutOpen({
        workspacePath: workspace,
        paneId,
        popoutId: paneId,
        kind: loc.pane.kind,
        designId,
        revision,
        title: loc.pane.title,
        paneProps,
      }).then((res) => {
        if (popoutTasksRef.current.get(paneId) !== task || pathRef.current !== workspace) {
          return;
        }
        popoutTasksRef.current.delete(paneId);
        // 子窗已创建并加载完成：窗格只保留在独立窗口记录中。
        setLayout((prev) => completePopoutTransfer(prev, paneId));
        const bounds: PopoutBounds = {
          x: res.window.bounds.normalRect.x,
          y: res.window.bounds.normalRect.y,
          width: res.window.bounds.normalRect.width,
          height: res.window.bounds.normalRect.height,
          maximized: res.window.bounds.maximized,
          monitorId: res.window.bounds.monitor.id,
        };
        setLayout((prev) => updatePopoutBounds(prev, paneId, bounds));
        if (res.migrated) {
          notify('warn', '独立窗口已迁回可见区域', '目标显示器不可用，窗口已回到可见屏幕');
        }
      }).catch((err: unknown) => {
        if (popoutTasksRef.current.get(paneId) !== task) {
          return;
        }
        popoutTasksRef.current.delete(paneId);
        // 创建失败：撤销记录，窗格仍在原位置继续可用。
        setLayout((prev) => cancelPopoutTransfer(prev, paneId));
        notify('err', '移至独立窗口失败', `${errorText(err)}（原窗格保持不变）`);
      });
    },
    [notify, buildPanePropsForPopout],
  );

  /**
   * 关闭子窗或手动重新停靠后把窗格放回工作区：原分组仍在就回原分组，
   * 原分组已消失就回该停靠区的有效位置；手动停靠后清除恢复意图，重启不再重弹。
   */
  const dockPopout = useCallback(
    (popoutId: string, manual: boolean) => {
      setLayout((prev) => {
        const record = findPopoutByPopoutId(prev, popoutId);
        if (!record) {
          return prev;
        }
        const docked = dockPopoutPane(prev, popoutId);
        return manual ? setPopoutRestore(docked, popoutId, false) : docked;
      });
    },
    [],
  );

  /** 主窗口主动重新停靠：通知宿主关闭子窗并把焦点交还主窗口。 */
  const requestRedock = useCallback(
    (popoutId: string) => {
      const workspace = pathRef.current;
      if (workspace === '') {
        return;
      }
      // 转移尚未完成时先撤销记录，窗格留在原位置；已转移时由宿主关闭子窗。
      const record = findPopoutByPopoutId(layoutRef.current, popoutId);
      if (record && !record.ready) {
        popoutTasksRef.current.delete(record.paneId);
        setLayout((prev) => cancelPopoutTransfer(prev, record.paneId));
        return;
      }
      dockPopout(popoutId, true);
      void popoutDock({ workspacePath: workspace, popoutId }).catch((err: unknown) => {
        notify('err', '重新停靠失败', errorText(err));
      });
    },
    [dockPopout, notify],
  );

  /** 窗格标题栏的“重新停靠”：有独立窗口记录时先收回子窗，否则把浮动窗格停靠回来源位置。 */
  const handleRedockPane = useCallback(
    (paneId: string) => {
      const record = findPopoutByPaneId(layoutRef.current, paneId);
      if (record) {
        requestRedock(record.popoutId);
        return;
      }
      setLayout((prev) => redockPane(prev, paneId));
    },
    [requestRedock],
  );

  /** 副屏窗口索要承载信息时回传关联会话、上次视口缩放与当前修订；不复制主界面状态。 */
  const answerPopoutHello = useCallback((popoutId: string, paneId: string) => {
    const record = findPopoutByPopoutId(layoutRef.current, popoutId);
    if (!record || record.paneId !== paneId) {
      return;
    }
    const sessionTargets = getAllPanes(layoutRef.current)
      .filter((pane) => pane.kind === 'session' && stringProp(pane.props?.sessionId) !== undefined)
      .map((pane) => ({
        sessionId: stringProp(pane.props?.sessionId) ?? '',
        title: pane.title,
      }))
      .filter((item) => item.sessionId !== '');
    const props = record.pane.props;
    postPopoutChannel(pathRef.current, {
      type: 'popout-host',
      popoutId,
      paneId,
      title: record.title,
      revision: numberPropOf(props?.designRevision),
      prefs: {
        ...(stringProp(props?.designViewport) ? { viewport: stringProp(props?.designViewport) } : {}),
        ...(typeof props?.designWidth === 'number' ? { width: props.designWidth } : {}),
        ...(typeof props?.designZoom === 'number' ? { zoom: props.designZoom } : {}),
      },
      sessionTargets,
    });
  }, []);

  /**
   * 工作区就绪后恢复上次留存的独立窗口：按记录的位置、尺寸与恢复意图重新打开；
   * 手动停靠过的记录不再重弹，宿主不可用时把窗格放回工作区并明确提示。
   */
  const restorePopouts = useCallback(
    (workspace: string) => {
      const records = layoutRef.current.popouts.filter((item) => item.restore && item.kind === 'design');
      for (const record of records) {
        const designId = stringProp(record.pane.props?.designId) ?? '';
        if (designId === '') {
          setLayout((prev) => dockPopoutPane(prev, record.popoutId));
          continue;
        }
        const task = ++popoutTaskSeqRef.current;
        popoutTasksRef.current.set(record.paneId, task);
        void popoutOpen({
          workspacePath: workspace,
          paneId: record.paneId,
          popoutId: record.popoutId,
          kind: 'design',
          designId,
          revision: numberPropOf(record.pane.props?.designRevision),
          title: record.title,
          ...(record.bounds
            ? {
                bounds: {
                  x: record.bounds.x,
                  y: record.bounds.y,
                  width: record.bounds.width,
                  height: record.bounds.height,
                  maximized: record.bounds.maximized,
                  monitorId: record.bounds.monitorId,
                },
              }
            : {}),
        }).then((res) => {
          if (popoutTasksRef.current.get(record.paneId) !== task || pathRef.current !== workspace) {
            return;
          }
          popoutTasksRef.current.delete(record.paneId);
          setLayout((prev) => completePopoutTransfer(prev, record.paneId));
          setLayout((prev) =>
            updatePopoutBounds(prev, record.popoutId, {
              x: res.window.bounds.normalRect.x,
              y: res.window.bounds.normalRect.y,
              width: res.window.bounds.normalRect.width,
              height: res.window.bounds.normalRect.height,
              maximized: res.window.bounds.maximized,
              monitorId: res.window.bounds.monitor.id,
            }),
          );
        }).catch((err: unknown) => {
          if (popoutTasksRef.current.get(record.paneId) !== task) {
            return;
          }
          popoutTasksRef.current.delete(record.paneId);
          // 恢复失败：窗格回到工作区可用位置，工作状态不丢。
          setLayout((prev) => dockPopoutPane(prev, record.popoutId));
          notify('warn', '独立窗口未能恢复', `${errorText(err)}（窗格已回到工作区）`);
        });
      }
    },
    [notify],
  );

  // 宿主独立窗口能力探测：宿主不可用时入口隐藏，原画布仍可操作。
  useEffect(() => {
    if (screen !== 'main' || path === '') {
      return;
    }
    let cancelled = false;
    void popoutList().then(() => true).catch(() => false).then((available) => {
      if (!cancelled) {
        setPopoutAvailable(available);
      }
    });
    return () => {
      cancelled = true;
    };
  }, [path, screen]);

  // 主窗口与副屏窗口共用工作区通道：状态同步、选区回传与索要承载信息都经它处理。
  useEffect(() => {
    if (screen !== 'main' || path === '') {
      return;
    }
    return subscribePopoutChannel(path, (message: PopoutChannelMessage) => {
      if (message.type === 'popout-hello') {
        answerPopoutHello(message.popoutId, message.paneId);
        return;
      }
      if (message.type === 'popout-state') {
        setLayout((prev) =>
          updatePopoutPane(prev, message.popoutId, {
            ...(message.title !== '' ? { title: message.title } : {}),
            props: message.props,
          }),
        );
        return;
      }
      if (message.type === 'popout-selection') {
        const selection = message.selection as DesignSelectionSnapshot | null;
        if (selection && message.sessionId !== '') {
          appendDesignReference(message.sessionId, selection);
        }
        return;
      }
      if (message.type === 'popout-context') {
        // 副屏窗口的预览上下文按窗格键登记，用于判断会话草稿里的元素引用是否仍然有效。
        const record = findPopoutByPopoutId(layoutRef.current, message.popoutId);
        if (!record) {
          return;
        }
        if (message.context === null) {
          designContextsRef.current.delete(record.paneId);
          return;
        }
        designContextsRef.current.set(record.paneId, message.context);
        setDesignReferencesBySession((prev) => {
          let changed = false;
          const next: Record<string, DesignReference[]> = {};
          for (const [sessionId, refs] of Object.entries(prev)) {
            const mapped = refs.map((ref) => {
              const context = message.context;
              if (!context || ref.scope !== 'element' || ref.designId !== context.designId || ref.invalidReason !== undefined) {
                return ref;
              }
              if (ref.revision !== context.revision || ref.historical !== context.historical) {
                changed = true;
                return { ...ref, invalidReason: '设计稿已切换方案或修订，请重新选取' };
              }
              if (ref.renderedGeneration !== 0 && ref.renderedGeneration !== context.generation) {
                changed = true;
                return { ...ref, invalidReason: '预览已重新渲染，请重新选取' };
              }
              return ref;
            });
            next[sessionId] = mapped;
          }
          return changed ? next : prev;
        });
      }
    });
  }, [answerPopoutHello, appendDesignReference, path, screen]);

  useEffect(() => {
    restorePopoutsRef.current = restorePopouts;
  }, [restorePopouts]);

  const handleDesignHistoryChanged = useCallback(() => {
    setDesignHistoryToken((prev) => prev + 1);
  }, []);

  /**
   * 认领 design.preview.open 事件：仅当前工作区的稿件且由本窗口认领，
   * 认领成功后把预览地址写入内存缓存并打开/聚焦对应右侧标签，不打断用户输入。
   * 忽略迟到、重复和其他工作区事件；认领失败保留重试入口，用户主动关闭过的稿件同轮更新不反复弹出。
   */
  const claimDesignOpen = useCallback(
    (
      openId: string,
      designId: string,
      name: string,
      revision: number,
      historical: boolean,
      origin: string,
      sessionId: string,
    ) => {
      const workspace = pathRef.current;
      if (workspace === '' || openId === '' || designId.trim() === '') {
        return;
      }
      if (claimedPreviewQueueRef.current.has(openId)) {
        return;
      }
      // 同一稿件窗口键在同一轮已被用户主动关闭：忽略迟到的同轮更新事件，不反复弹出。
      const windowKey = `${designId}#${historical ? revision : 0}`;
      if (closedDesignRef.current.has(windowKey)) {
        return;
      }
      // 同稿同修订已由独立窗口承载：事件只由副屏窗口消费，主窗口不再认领第二份租约。
      if (findPopoutByDesign(layoutRef.current, designId, historical ? revision : 0)) {
        return;
      }
      // 预览地址只接受本机回环来源，拒绝其他来源被嵌入桌面窗口。
      if (origin !== '' && !isTrustedPreviewUrl(origin)) {
        return;
      }
      claimedPreviewQueueRef.current.add(openId);
      const attemptClaim = async (retriesLeft: number): Promise<void> => {
        try {
          const res = await designPreviewClaim({
            workspacePath: workspace,
            openId,
            id: designId,
            revision,
          });
          if (!res.claimed || res.url === '' || res.leaseId === '') {
            claimedPreviewQueueRef.current.delete(openId);
            // 已被其他窗口认领、过期或版本不匹配的事件直接忽略，不重复弹出。
            return;
          }
          if (pathRef.current !== workspace) {
            // 认领期间已切换项目：不把旧项目预览带入新窗口。
            claimedPreviewQueueRef.current.delete(openId);
            return;
          }
          // 认领成功后若同稿件窗口已打开，复用该窗口，不新建也不重复申请租约。
          const existing = getAllPanes(layoutRef.current).find(
            (pane) =>
              pane.kind === 'design' &&
              pane.props?.designId === designId &&
              (pane.props?.designRevision ?? 0) === (historical ? revision : 0),
          );
          if (existing) {
            claimedPreviewQueueRef.current.delete(openId);
            return;
          }
          rememberClaimedPreview(openId, {
            url: res.url,
            leaseId: res.leaseId,
            origin,
            openId,
            revision,
            historical,
            name,
            page: '',
          });
          openDesignPane(
            designId,
            name || designId,
            sessionId,
            openId,
            false,
            historical ? revision : 0,
          );
        } catch (err) {
          if (retriesLeft > 0 && pathRef.current === workspace) {
            // 失败可重试：保留打开标识，短暂延迟后重新认领。
            window.setTimeout(() => {
              if (pathRef.current === workspace) {
                void attemptClaim(retriesLeft - 1);
              } else {
                claimedPreviewQueueRef.current.delete(openId);
              }
            }, 400);
            return;
          }
          claimedPreviewQueueRef.current.delete(openId);
          notify('warn', '认领设计稿预览失败', `${errorText(err)}（可重新打开预览重试）`);
        }
      };
      void attemptClaim(2);
    },
    [notify, openDesignPane],
  );

  const handleOpenDesignFromList = useCallback(
    (design: DesignSummary) => {
      returnToSettingsRef.current = false;
      setOverlay((prev) => (prev === 'designs' ? null : prev));
      // 优先关联当前聚焦会话，其次保留该稿既有会话或当前工作区已打开的会话。
      const existingDesign = getAllPanes(layoutRef.current).find(
        (pane) =>
          pane.kind === 'design' &&
          pane.props?.designId === design.id &&
          (pane.props?.designRevision ?? 0) === 0,
      );
      const existingSessionId = stringProp(existingDesign?.props?.designSessionId) ?? '';
      const focused = getFocusedPane(layoutRef.current);
      const focusedSessionId = focused?.kind === 'session' ? stringProp(focused.props?.sessionId) ?? '' : '';
      const fallbackSessionId = stringProp(findFirstPaneByKind(layoutRef.current, 'session')?.props?.sessionId) ?? '';
      const sessionId = focusedSessionId || existingSessionId || fallbackSessionId;
      openDesignPane(design.id, design.name || design.id, sessionId);
    },
    [openDesignPane],
  );

  const handleOpenWorkspaceIn = useCallback(
    (app: WorkspaceApp, targetPath: string) => {
      const failure = app === 'vscode' ? '打开 VS Code 失败' : '打开文件资源管理器失败';
      if (screenRef.current !== 'main' || targetPath === '' || targetPath !== pathRef.current) {
        notify('warn', failure, '当前尚未打开有效工作目录');
        return;
      }
      void openWorkspaceIn(app, targetPath).catch((err: unknown) => {
        if (mountedRef.current) {
          notify('err', failure, errorText(err));
        }
      });
    },
    [notify],
  );

  const handleSelectNav = useCallback(async (kind: NavId, conversation?: ToolConversation, presetId?: string) => {
    const workspacePath = pathRef.current;
    if (!workspacePath) return;
    if (kind === 'design') {
      openDesignDialog();
      return;
    }
    try {
      if (kind === 'session') {
        // 档位留空时，服务端按当前配置选择默认档位。
        const meta = parseSessionMeta(await rpc(RPC_METHODS.SessionCreate, {
          workspacePath, mode: SESSION_MODE_INTERACTIVE, tier: '', title: '',
        }));
        if (!meta) throw new Error('服务端未返回有效的会话信息');
        if (mountedRef.current && pathRef.current === workspacePath) openSessionPane(meta.id);
      } else if (kind === 'terminal') {
        if (conversation) setResuming(true);
        // 新窗口尚无可测量的网格，零值让宿主使用默认行列数，挂载后由终端上报实际尺寸。
        const meta = parseTerminalMeta(await rpc(RPC_METHODS.TerminalCreate, {
          workspacePath, presetId: presetId ?? conversation?.presetId ?? '',
          command: '', args: [], title: conversation?.title ?? '', cols: 0, rows: 0,
          resumeId: conversation?.id,
        }));
        if (!meta) throw new Error('服务端未返回有效的终端信息');
        if (mountedRef.current && pathRef.current === workspacePath) {
          setLayout((prev) => openTerminalPane(prev, meta, false));
        }
      } else {
        setLayout((prev) => openOrActivatePane(prev, kind));
      }
    } catch (err) {
      if (mountedRef.current && pathRef.current === workspacePath) {
        const title = conversation ? '恢复对话失败' : kind === 'session' ? '新建会话失败' : '新建终端失败';
        notify('err', title, errorText(err));
      }
    } finally {
      if (conversation && mountedRef.current) setResuming(false);
    }
  }, [notify, openDesignDialog, openSessionPane]);

  /** 选择 MyAgent 担任主Agent：按默认注入环境新建交互会话并聚焦会话窗口。 */
  const handleSelectMyAgent = useCallback(
    (selection: MyAgentSelection) => {
      const currentPath = pathRef.current;
      if (currentPath === '') {
        notify('warn', '启动主Agent 失败', '当前尚未打开工作目录');
        return;
      }
      setMainAgentSubmitting(true);
      void (async () => {
        try {
          const res = await rpc(RPC_METHODS.SessionCreate, {
            workspacePath: currentPath,
            mode: SESSION_MODE_INTERACTIVE,
            tier: selection.tier,
            title: `主Agent · ${selection.tier}`,
            mainAgent: true,
            injectSkills: selection.injectSkills,
            allowTools: selection.allowTools,
          });
          if (!mountedRef.current || pathRef.current !== currentPath) {
            return;
          }
          const meta = parseSessionMeta(res);
          if (!meta) {
            notify('err', '创建主Agent 会话失败', '服务端返回的会话元数据不符合契约');
            return;
          }
          if (selection.model) await rpc(RPC_METHODS.SessionSetModel, { id: meta.id, ...selection.model });
          setOverlay((prev) => (prev === 'main-agent' ? null : prev));
          openSessionPane(meta.id);
          notify('ok', '主Agent 会话已就绪', `${meta.title || meta.id}（档位 ${meta.tier}）`);
        } catch (err) {
          if (mountedRef.current) {
            notify('err', '创建主Agent 会话失败', errorText(err));
          }
        } finally {
          if (mountedRef.current) {
            setMainAgentSubmitting(false);
          }
        }
      })();
    },
    [notify, openSessionPane],
  );

  /**
   * 选择外部工具担任主Agent：在当前工作目录以默认 Shell 为载体新建终端标签，
   * 通过 initialCommand 注入工具命令行，工具退出后仍留在 Shell 终端中。
   */
  const handleSelectExternal = useCallback(
    (preset: ExternalMainAgentPreset) => {
      const currentPath = pathRef.current;
      if (currentPath === '') {
        notify('warn', '启动外部主Agent 失败', '当前尚未打开工作目录');
        return;
      }
      const title = preset.model !== '' ? `${preset.name} (${preset.model})` : preset.name;
      setMainAgentSubmitting(true);
      void (async () => {
        try {
          const res = await rpc(RPC_METHODS.TerminalCreate, {
            workspacePath: currentPath,
            presetId: '',
            title: preset.name,
            command: '',
            args: [],
            initialCommand: formatCommand(preset.command, preset.args),
            cols: 80,
            rows: 24,
          });
          if (!mountedRef.current || pathRef.current !== currentPath) {
            return;
          }
          const meta = parseTerminalMeta(res);
          if (!meta) {
            notify('err', '启动外部主Agent 失败', '服务端返回的终端元数据不符合契约');
            return;
          }
          setOverlay((prev) => (prev === 'main-agent' ? null : prev));
          handleTerminalCreated(meta);
          notify('ok', '已在内置终端启动', title);
        } catch (err) {
          if (mountedRef.current) {
            notify('err', '启动外部主Agent 失败', errorText(err));
          }
        } finally {
          if (mountedRef.current) {
            setMainAgentSubmitting(false);
          }
        }
      })();
    },
    [handleTerminalCreated, notify],
  );

  /**
   * 统一定位入口：切片点击与 dispatch/task 事件走同一套分流。
   * - 内部 self 等有 sessionId 的运行只聚焦已有会话或复用/新建会话窗格，不因 logPath 额外开窗；
   * - 外部任务按 runId 各占一个日志窗格，重复事件不抢焦点；
   * - 手动关闭的外部日志窗格不因普通状态更新重开，只有用户再次从切片查看才新建/复用。
   */
  const locateRun = useCallback(
    (run: RunLogTarget, source: 'manual' | 'event') => {
      const executor = (run.executor ?? '').trim();
      const workspaceKey = pathRef.current.toLowerCase();
      if (!isExternalTaskExecutor(executor)) {
        const sid = run.sessionId.trim();
        if (sid !== '') {
          if (source === 'event') {
            const key = `${workspaceKey}|internal|${sid}`;
            if (findSessionPane(layoutRef.current, sid) || autoLocatedRunIdsRef.current.has(key)) {
              return;
            }
            autoLocatedRunIdsRef.current.add(key);
            openSessionPane(sid, false, run);
            return;
          }
          openSessionPane(sid, true, run);
          return;
        }
        // 内部运行尚未写回会话标识（如排队中）时不能当成外部日志处理；维护记录到达后再定位。
        return;
      }
      const workspace = pathRef.current;
      const runWorkspace = run.workspacePath ?? '';
      if (workspace === '' || (runWorkspace !== '' && runWorkspace.toLowerCase() !== workspace.toLowerCase())) {
        return;
      }
      const title = sliceTitle(run.sliceId, run.title || run.sliceId || run.runId);
      const runId = run.runId;
      if (runId === '') {
        return;
      }
      const existing = findLogPane(layoutRef.current, { runId });
      if (source === 'event') {
        if (closedRunLogsRef.current.has(`${workspaceKey}|${runId}`)) {
          return;
        }
        if (existing) {
          // 普通状态更新只刷新已打开窗格的标题，绝不改活动标签、焦点或重新挂载日志视图。
          if (title !== '' && title !== existing.title) {
            setLayout((prev) => openOrFocusLogPane(prev, { runId, title, executor, activate: false }));
          }
          return;
        }
        if (autoLocatedRunIdsRef.current.has(`${workspaceKey}|${runId}`)) {
          return;
        }
        autoLocatedRunIdsRef.current.add(`${workspaceKey}|${runId}`);
        // 占位窗格即时建立且不抢焦点；连续更新抵达时二次查找已命中，只由窗格视图接入一次流。
        openLogPane({ runId, title, executor, pending: true, activate: false, ...(run.logPath !== '' ? { path: run.logPath } : {}) });
        return;
      }
      // 手动定位：只聚焦或复用该 runId 的窗格，不因上次打开失败而重开已关闭窗格。
      const key = `${workspaceKey}|${runId}`;
      if (findLogPane(layoutRef.current, { runId })) {
        closedRunLogsRef.current.delete(key);
        autoLocatedRunIdsRef.current.add(key);
      } else if (closedRunLogsRef.current.has(key)) {
        // 用户已主动关闭：从切片再次查看时允许恢复该运行这一个窗格，不影响其它运行的关闭状态。
        closedRunLogsRef.current.delete(key);
        autoLocatedRunIdsRef.current.add(key);
      }
      const known = runLogBindingsRef.current.get(runId);
      openLogPane({
        runId,
        title,
        executor,
        ...(known ? { streamId: known.streamId } : {}),
        ...(run.logPath !== '' ? { path: run.logPath } : {}),
        activate: true,
      });
    },
    [openLogPane, openSessionPane],
  );

  /** 切片点击与历史查看的手动定位入口；内部运行复用会话，外部运行走其独立日志窗格。 */
  const ensureRunLog = useCallback(
    (run: RunLogTarget) => locateRun(run, 'manual'),
    [locateRun],
  );

  useEffect(() => {
    let cancelled = false;
    let unsubscribe: (() => void) | null = null;

    const broadcastSessionEvent = (topic: string, data: unknown) => {
      for (const handle of sessionHandlesRef.current.values()) {
        handle.applyEvent(topic, data);
      }
    };

    const broadcastSlicesEvent = (topic: string, data: unknown) => {
      for (const handle of slicesHandlesRef.current.values()) {
        handle.applyEvent(topic, data);
      }
    };

    const onEvent = (event: ApiEvent) => {
      if (cancelled) {
        return;
      }
      switch (event.topic) {
        case TOPIC_CONFIG_CHANGED: {
          const policy = asRecord(event.data)?.approvalPolicy;
          if (policy === 'ask' || policy === 'allowlist' || policy === 'bypass') setPolicy(policy);
          const next = parseSkin(event.data);
          if (next) {
            applySkin(next);
          }
          return;
        }
        case TOPIC_WORKSPACE_CHANGED: {
          const items = parseWorkspaceList(event.data);
          if (items) {
            setWorkspaces(items);
          }
          return;
        }
        case TOPIC_STATUS_CHANGED: {
          const parsed = parseStatusSnapshot(event.data);
          if (parsed) {
            setStatusFields(parsed.fields);
            setWip(parsed.wip);
          }
          return;
        }
        case TOPIC_DISPATCH_UPDATED:
        case TOPIC_TASK_UPDATED: {
          void refreshStatus().catch(() => {
            // 状态刷新失败不影响事件流继续。
          });
          const parsedTask = event.topic === TOPIC_TASK_UPDATED ? parseTaskUpdatedEvent(event.data) : null;
          const record = parsedTask?.record ?? parseDispatchRecord(event.data);
          if (!record) {
            return;
          }
          // 内部执行会话事件与 task.updated 都可能是旧事件的附带通知，统一归一为运行记录再广播/分流。
          const normalized = { ...record, executor: record.executor ?? '' };
          broadcastSlicesEvent(TOPIC_DISPATCH_UPDATED, normalized);
          for (const handle of logsHandlesRef.current.values()) {
            handle.applyEvent(TOPIC_DISPATCH_UPDATED, normalized);
          }
          if (record.workspacePath !== '' && record.workspacePath.toLowerCase() !== pathRef.current.toLowerCase()) {
            return;
          }
          // 内部运行只定位会话；外部任务为每个 runId 自动打开一个独立日志窗格，不抢用户焦点。
          if (!isExternalTaskExecutor(record.executor)) {
            if (record.status === DISPATCH_STATUS_RUNNING) {
              locateRun(record, 'event');
            }
            return;
          }
          if (record.status === DISPATCH_STATUS_RUNNING || record.status === DISPATCH_STATUS_QUEUED) {
            locateRun(record, 'event');
          }
          return;
        }
        case TOPIC_DISPATCH_FINISHED:
        case TOPIC_TASK_FINISHED: {
          const runId = parseDispatchFinishedEvent(event.data)?.runId;
          if (runId) {
            setLayout((prev) => {
              const pane = getAllPanes(prev).find((item) => item.props?.autoRunId === runId);
              return pane ? closePane(prev, pane.id) : prev;
            });
          }
          void refreshStatus().catch(() => {
            // 状态刷新失败不影响事件流继续。
          });
          broadcastSlicesEvent(event.topic, event.data);
          for (const handle of logsHandlesRef.current.values()) {
            handle.applyEvent(event.topic, event.data);
          }
          return;
        }
        case TOPIC_SLICES_CHANGED: {
          broadcastSlicesEvent(event.topic, event.data);
          return;
        }
        case TOPIC_LOGWATCH_LINE:
        case TOPIC_LOGWATCH_STATUS: {
          for (const handle of logsHandlesRef.current.values()) {
            handle.applyEvent(event.topic, event.data);
          }
          return;
        }
        case TOPIC_PROVIDERS_CHANGED:
        case TOPIC_PROVIDER_LOGIN:
        case TOPIC_LEDGER_COMM:
        case TOPIC_LEDGER_UPDATED:
        case TOPIC_REFRESH_LOG: {
          providersHandleRef.current?.applyEvent(event.topic, event.data);
          return;
        }
        case TOPIC_TERMINAL_LIST: {
          const payload = parseTerminalListChangedEvent(event.data);
          if (payload && payload.workspacePath === pathRef.current) {
            setLayout((prev) => syncTerminalPanes(prev, payload.items, 'event'));
          }
          return;
        }
        case TOPIC_TERMINAL_OUTPUT:
        case TOPIC_TERMINAL_STATUS: {
          for (const handle of terminalHandlesRef.current.values()) {
            handle.applyEvent(event.topic, event.data);
          }
          return;
        }
        case TOPIC_DESIGN_PREVIEW_OPEN: {
          const openEvent = parseDesignPreviewOpenEvent(event.data);
          if (!openEvent) {
            return;
          }
          if (!sameWorkspacePath(openEvent.workspacePath, pathRef.current)) {
            return;
          }
          claimDesignOpen(
            openEvent.openId,
            openEvent.id,
            openEvent.name,
            openEvent.revision,
            openEvent.historical,
            openEvent.origin,
            openEvent.sessionId,
          );
          return;
        }
        case TOPIC_DESIGN_PREVIEW_STATUS:
        case TOPIC_DESIGN_PREVIEW_CLOSED: {
          for (const handle of designHandlesRef.current.values()) {
            handle.applyEvent(event.topic, event.data);
          }
          return;
        }
        case TOPIC_POPOUT_READY: {
          // 子窗内容就绪：完成转移，窗格只保留在独立窗口记录中。
          const popout = parsePopoutEvent(event.data);
          if (!popout) {
            return;
          }
          const record = findPopoutByPopoutId(layoutRef.current, popout.popoutId);
          if (record && popout.appReady) {
            popoutTasksRef.current.delete(record.paneId);
            setLayout((prev) => completePopoutTransfer(prev, record.paneId));
          }
          return;
        }
        case TOPIC_POPOUT_BOUNDS: {
          // 记录独立窗口位置、尺寸与所在显示器，重启后按原位置恢复。
          const popout = parsePopoutEvent(event.data);
          if (!popout || !popout.bounds) {
            return;
          }
          setLayout((prev) =>
            updatePopoutBounds(prev, popout.popoutId, {
              x: popout.bounds?.normalRect.x ?? 0,
              y: popout.bounds?.normalRect.y ?? 0,
              width: popout.bounds?.normalRect.width ?? 0,
              height: popout.bounds?.normalRect.height ?? 0,
              maximized: popout.bounds?.maximized ?? false,
              monitorId: popout.bounds?.monitor.id ?? '',
            }),
          );
          return;
        }
        case TOPIC_POPOUT_CLOSED: {
          // 子窗关闭：窗格回到来源位置，保留版本、视口与缩放。
          const popout = parsePopoutEvent(event.data);
          if (!popout) {
            return;
          }
          const record = findPopoutByPopoutId(layoutRef.current, popout.popoutId);
          if (record) {
            popoutTasksRef.current.delete(record.paneId);
          }
          const manual = popout.reason === 'dock';
          dockPopout(popout.popoutId, manual);
          return;
        }
        case TOPIC_POPOUT_FAILED: {
          // 子窗创建或运行失败：撤销记录，窗格留在原位置可继续操作。
          const popout = parsePopoutEvent(event.data);
          if (!popout) {
            return;
          }
          const record = findPopoutByPopoutId(layoutRef.current, popout.popoutId);
          if (!record) {
            return;
          }
          popoutTasksRef.current.delete(record.paneId);
          if (record.ready) {
            setLayout((prev) => dockPopoutPane(prev, popout.popoutId));
          } else {
            setLayout((prev) => cancelPopoutTransfer(prev, record.paneId));
          }
          notify('err', '独立窗口不可用', `${popout.message || '窗口已关闭'}（原窗格保持不变）`);
          return;
        }
        case TOPIC_POPOUT_OPENED: {
          const popout = parsePopoutEvent(event.data);
          if (popout && popout.bounds) {
            setLayout((prev) =>
              updatePopoutBounds(prev, popout.popoutId, {
                x: popout.bounds?.normalRect.x ?? 0,
                y: popout.bounds?.normalRect.y ?? 0,
                width: popout.bounds?.normalRect.width ?? 0,
                height: popout.bounds?.normalRect.height ?? 0,
                maximized: popout.bounds?.maximized ?? false,
                monitorId: popout.bounds?.monitor.id ?? '',
              }),
            );
          }
          return;
        }
        case TOPIC_WINDOW_DISPLAY_CHANGED: {
          // 显示器变化后宿主已把不可见窗口迁回可见区域，这里同步位置并提示。
          const display = parseDisplayChangedEvent(event.data);
          if (!display) {
            return;
          }
          for (const win of display.popouts) {
            setLayout((prev) =>
              updatePopoutBounds(prev, win.popoutId, {
                x: win.bounds.normalRect.x,
                y: win.bounds.normalRect.y,
                width: win.bounds.normalRect.width,
                height: win.bounds.normalRect.height,
                maximized: win.bounds.maximized,
                monitorId: win.bounds.monitor.id,
              }),
            );
          }
          if (display.reason === 'display_change' && display.popouts.length > 0) {
            notify('warn', '显示器已变化', '独立窗口已迁回可见区域，主屏可继续操作');
          }
          return;
        }
        case TOPIC_BRIDGE_DISCONNECTED:
          setConnected(false);
          notify('err', '服务已断开', '与后台服务的连接中断，正在自动重连', 'bridge-disconnected');
          return;
        case TOPIC_BRIDGE_RECONNECTED:
        case TOPIC_EVENTS_OVERFLOW:
          setConnected(true);
          dismissToast('bridge-disconnected');
          if (event.topic === TOPIC_BRIDGE_RECONNECTED) {
            notify('ok', '连接已恢复', '已重新连接后台服务并刷新全部状态');
          }
          void fetchSnapshot().catch((err: unknown) => {
            notify('err', '获取快照失败', errorText(err));
          });
          setReloadToken((prev) => prev + 1);
          return;
        case TOPIC_SESSION_APPROVAL: {
          // 审批请求打断当前浮层与前缀模式并把焦点切到会话窗口（架构设计 7.8 节）。
          cancelCtrlW();
          returnToSettingsRef.current = false;
          setOverlay(null);
          for (const handle of sessionHandlesRef.current.values()) {
            handle.closePanel();
          }
          const sessionId = readString(asRecord(event.data)?.sessionId);
          const target = findSessionPane(layoutRef.current, sessionId);
          if (pathRef.current !== '') {
            setScreen('main');
            setLayout((prev) => target
              ? focusPane({ ...prev, maximizedPaneId: null }, target.id)
              : openOrActivatePane(prev, 'session'));
          }
          broadcastSessionEvent(event.topic, event.data);
          if (target) sessionHandlesRef.current.get(target.id)?.focusInput();
          return;
        }
        case TOPIC_SESSION_EVENT: {
          broadcastSessionEvent(event.topic, event.data);
          const current = layoutRef.current;
          const sessionId = readString(asRecord(event.data)?.sessionId);
          const target = findSessionPane(current, sessionId);
          if (target && target.id !== current.focusedPaneId && !target.unread) {
            setLayout((prev) => updatePaneMeta(prev, target.id, { unread: true }));
          }
          return;
        }
        case TOPIC_SESSION_CREATED:
        case TOPIC_SESSION_UPDATED: {
          const meta = parseSessionMeta(asRecord(event.data)?.meta);
          if (meta && meta.workspacePath === pathRef.current) {
            historyActions.current?.update(meta);
            if (meta.taskId && event.topic === TOPIC_SESSION_UPDATED) broadcastSlicesEvent(event.topic, meta);
          }
          broadcastSessionEvent(event.topic, event.data);
          return;
        }
        case TOPIC_SESSION_STREAM:
        case TOPIC_SESSION_QUESTION:
          broadcastSessionEvent(event.topic, event.data);
          return;
        default:
          return;
      }
    };

    const start = async () => {
      try {
        // 独立子窗先按页面地址上的 popoutId 取回带窗口身份的启动参数，再走统一启动流程。
        const popoutInfo = await popoutBootstrap();
        const info = popoutInfo !== null ? (popoutInfo as BootstrapInfo) : await bootstrap();
        if (cancelled) {
          return;
        }
        // 记录宿主下发的窗口标识与自身来源，设计稿桥接请求据此校验归属。
        configureDesignHostFromBootstrap(info);
        // 宿主管理的独立子窗：只承载目标内容，不进入主界面。
        const host = configurePopoutHostFromBootstrap(info);
        if (host.isPopout) {
          // 独立窗口不走主窗口的 fetchSnapshot/subscribeEvents，这里单独补一次皮肤同步，
          // 否则子窗会一直停在硬编码的默认主题，不跟随主窗口当前选择的皮肤。
          try {
            const cfg = await rpc(RPC_METHODS.ConfigGet);
            if (cancelled) {
              return;
            }
            const initialSkin = parseSkin(cfg);
            if (initialSkin) {
              applySkin(initialSkin);
            }
          } catch {
            // 取不到皮肤配置时保留默认主题，不阻塞独立窗口显示。
          }
          setPopoutHost(host);
          // 主窗口切换皮肤后独立窗口也要跟着变；只关心配置变更事件，不复用主窗口的完整事件分发。
          unsubscribe = subscribeEvents((event) => {
            if (event.topic !== TOPIC_CONFIG_CHANGED) {
              return;
            }
            const nextSkin = parseSkin(event.data);
            if (nextSkin) {
              applySkin(nextSkin);
            }
          });
          return;
        }
        if (info.gallery) {
          setScreen('gallery');
        }
        await fetchSnapshot();
        if (cancelled) {
          return;
        }
        unsubscribe = subscribeEvents(onEvent);
        if (!info.connected) {
          setConnected(false);
          notify('err', '服务已断开', '与后台服务的连接中断，正在自动重连', 'bridge-disconnected');
        }
        if (info.gallery) {
          return;
        }
        if (info.initialPath !== '') {
          const err = await enterWorkspace(info.initialPath);
          if (err !== '' && !cancelled) {
            setScreen('picker');
            notify('err', '打开目录失败', err);
          }
          return;
        }
        if (!cancelled) {
          setScreen('picker');
        }
      } catch (err) {
        if (!cancelled) {
          setBootError(errorText(err));
        }
      }
    };

    void start();
    return () => {
      cancelled = true;
      unsubscribe?.();
    };
  }, [
    applySkin,
    cancelCtrlW,
    claimDesignOpen,
    dismissToast,
    dockPopout,
    ensureRunLog,
    enterWorkspace,
    fetchSnapshot,
    notify,
    refreshStatus,
  ]);

  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (overlay === 'setup') return;
      // 终端持有焦点时全局单键与冲突快捷键全部让位，按键只交给终端（Ctrl+] 由终端自行释放焦点）。
      const focusedPane = getFocusedPane(layoutRef.current);
      if (focusedPane?.kind === 'terminal') {
        const terminalHandle = terminalHandlesRef.current.get(focusedPane.id);
        if (terminalHandle?.isFocused()) {
          return;
        }
      }

      // Ctrl+W 前缀状态机处于激活态时优先消费第二个按键（忽略单独修饰键）。
      if (ctrlWActiveRef.current) {
        if (
          event.key === 'Shift' ||
          event.key === 'Control' ||
          event.key === 'Alt' ||
          event.key === 'Meta'
        ) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        cancelCtrlW();
        if (event.key !== 'Escape') {
          handleWindowAction(event.key);
        }
        return;
      }

      if (event.ctrlKey && !event.altKey && !event.metaKey) {
        const key = event.key.toLowerCase();
        if (key === 'p') {
          event.preventDefault();
          if (screenRef.current === 'boot' || screenRef.current === 'gallery') {
            return;
          }
          setOverlay((prev) => (prev === 'palette' ? null : 'palette'));
          return;
        }
        if (key === 'o') {
          event.preventDefault();
          if (screenRef.current === 'main') {
            executeCommand('switch-workspace');
          }
          return;
        }
        if (key === 'b') {
          event.preventDefault();
          if (screenRef.current === 'main' && overlay === null) {
            toggleCollapse();
          }
          return;
        }
        if (key === 'w' && overlay === null && screenRef.current === 'main') {
          event.preventDefault();
          event.stopPropagation();
          armCtrlW();
          return;
        }
      }

      if (event.key === 'Escape' && overlay !== null) {
        if ((overlay === 'providers' || overlay === 'terminal') && document.querySelectorAll('.ma-scrim').length > 1) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        if (returnToSettingsRef.current) {
          returnToSettingsRef.current = false;
          setOverlay('settings');
        } else {
          setOverlay(null);
        }
        return;
      }

      // 浮层打开时底层不响应任何窗口/全局按键（架构设计 7.8 节）。
      if (overlay !== null || screenRef.current !== 'main') {
        return;
      }

  if (event.key === 'Tab' && !event.ctrlKey && !event.altKey && !event.metaKey) {
        if (!isEditableTarget(event.target)) {
          event.preventDefault();
          setLayout((prev) => cycleFocus(prev, event.shiftKey));
          return;
        }
      }

      if (event.key === '?') {
        if (!isEditableTarget(event.target)) {
          event.preventDefault();
          setOverlay('help');
          return;
        }
      }

      const focused = getFocusedPane(layoutRef.current);
      if (focused?.kind === 'session') {
        const handle = sessionHandlesRef.current.get(focused.id);
        if (handle?.handleKey(event)) {
          event.stopPropagation();
        }
      }
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [armCtrlW, cancelCtrlW, executeCommand, handleWindowAction, overlay, toggleCollapse]);

  const notifyError = useCallback(
    (title: string, body: string) => {
      notify('err', title, body);
    },
    [notify],
  );

  const notifyArchive = useCallback(
    (title: string, body: string) => {
      notify(title.includes('停止') ? 'warn' : 'ok', title, body);
    },
    [notify],
  );

  /** 任务档案中点击「查看运行」：同工作区按 runId 定位日志或会话，跨项目时明确提示。 */
  const handleOpenArchiveRun = useCallback(
    (run: SelectionArchiveRun, task: SelectionArchiveItem) => {
      const currentWorkspace = pathRef.current;
      const taskWorkspace = (task.workspacePath ?? '').trim();
      if (
        taskWorkspace !== '' &&
        currentWorkspace !== '' &&
        !sameWorkspacePath(taskWorkspace, currentWorkspace)
      ) {
        notify('info', '跨项目运行记录', `该运行属于 ${taskWorkspace}，请切换或打开对应目录后查看日志或会话`);
        return;
      }
      void rpc(RPC_METHODS.DispatchGet, { runId: run.runId })
        .then((res) => {
          if (!mountedRef.current || pathRef.current !== currentWorkspace) {
            return;
          }
          const record = parseDispatchRecord(res);
          if (!record) {
            notify('warn', '无法打开运行', '未获取到该运行的会话或日志记录');
            return;
          }
          if (!isExternalTaskExecutor(record.executor) && record.sessionId.trim() === '') {
            notify('warn', '无法打开会话', '该运行未关联可打开的会话');
            return;
          }
          ensureRunLog(record);
        })
        .catch((err: unknown) => {
          if (mountedRef.current) {
            notify('err', '打开运行失败', errorText(err));
          }
        });
    },
    [ensureRunLog, notify],
  );

  const toggleSkin = useCallback(() => {
    void switchSkin(cycleSkin(skin));
  }, [skin, switchSkin]);

  const handleStatusClick = useCallback(
    (key: string) => {
      switch (key) {
        case 'wip':
          void handleSelectNav('slices');
          return;
        case 'quota':
          handleOpenProviders('balances');
          return;
        case 'accounts':
          handleOpenProviders('providers', 'accounts');
          return;
        case 'providers':
          handleOpenProviders('providers', 'providers');
          return;
        case 'today':
        case 'usage':
          handleOpenProviders('usage');
          return;
        case 'weixin':
          void handleSelectNav('weixin');
          return;
        case 'tasks':
          setLayout((prev) => openOrActivatePane(prev, 'session'));
          return;
        default:
          return;
      }
    },
    [handleOpenProviders, handleSelectNav],
  );

  const renderPane = useCallback(
    (pane: PaneWindow, focused: boolean): ReactNode => {
      if (pane.kind === 'session') {
        const paneSessionId = stringProp(pane.props?.sessionId) ?? '';
        const associated: DesignAssociation[] = getAllPanes(layout)
          .filter(
            (item) =>
              item.kind === 'design' &&
              (item.props?.designSessionId ?? '') === paneSessionId &&
              paneSessionId !== '',
          )
          .map((item) => ({
            designId: stringProp(item.props?.designId) ?? '',
            title: item.title,
            revision: typeof item.props?.designRevision === 'number' ? item.props.designRevision : 0,
          }))
          .filter((item) => item.designId !== '');
        return (
          <SessionPaneBridge
            key={JSON.stringify([path, pane.id])}
            paneId={pane.id}
            pane={pane}
            onOpenSession={openSessionPane}
            onOpenProviders={handleOpenProviders}
            onSessionChange={rememberSession}
            draftCache={draftCache.current}
            workspacePath={path}
            registerForPane={registerSessionForPane}
            overlayOpen={overlay !== null}
            reloadToken={reloadToken}
            onNotify={notifyError}
            onStatusChange={handleSessionStatus}
            designReferences={designReferencesBySession[paneSessionId] ?? []}
            onDesignReferencesChange={setDesignReferences}
            associatedDesigns={associated}
            onReopenDesign={(designId, revision) => reopenDesignPane(designId, revision, paneSessionId)}
            onOpenScheduleTask={handleOpenScheduleTask}
            onOpenSchedule={openSchedulePane}
            {...(schedulePromptSeedRef.current.has(paneSessionId)
              ? {
                promptSeed: schedulePromptSeedRef.current.get(paneSessionId),
                onPromptSeedConsumed: () => clearSchedulePromptSeed(paneSessionId),
              }
              : {})}
          />
        );
      }
      if (pane.kind === 'slices') {
        return (
          <SlicesPaneBridge
            key={pane.id}
            pane={pane}
            workspacePath={path}
            registerSlicesForPane={registerSlicesForPane}
            reloadToken={reloadToken}
            onNotify={notifyError}
            onOpenLog={ensureRunLog}
            onOpenArchive={openArchiveFromSlice}
          />
        );
      }
      if (pane.kind === 'archive') {
        return (
          <TaskArchivePaneBridge
            key={pane.id}
            pane={pane}
            workspacePath={path}
            registerArchiveForPane={registerArchiveForPane}
            reloadToken={reloadToken}
            onNotify={notifyArchive}
            onOpenRun={handleOpenArchiveRun}
          />
        );
      }
      if (pane.kind === 'replay') {
        return (
          <SelectionReplay
            key={pane.id}
            workspacePath={path}
            reloadToken={reloadToken}
          />
        );
      }
      if (pane.kind === 'logs') {
        return (
          <LogWatchPaneBridge
            key={pane.id}
            pane={pane}
            workspacePath={path}
            registerLogsForPane={registerLogsForPane}
            bindLogStream={bindLogStream}
            reloadToken={reloadToken}
            onNotify={notifyError}
          />
        );
      }
      if (pane.kind === 'gallery') {
        return <GalleryView key={pane.id} skin={skin} onToggleSkin={toggleSkin} />;
      }
      if (pane.kind === 'weixin') {
        return <WeixinView key={pane.id} />;
      }
      if (pane.kind === 'automation') {
        return (
          <ScheduleView
            key={pane.id}
            onNewTask={handleScheduleNewTask}
            onOpenSession={openSessionPane}
            onDeleteReported={handleScheduleDeleteReported}
          />
        );
      }
      if (pane.kind === 'design') {
        const sessionTargets: DesignSessionTarget[] = getAllPanes(layout)
          .filter((item) => item.kind === 'session' && stringProp(item.props?.sessionId) !== undefined)
          .map((item) => ({
            sessionId: stringProp(item.props?.sessionId) ?? '',
            title: item.title,
          }))
          .filter((item) => item.sessionId !== '');
        return (
          <DesignPaneBridge
            key={`${path}|${pane.id}`}
            pane={pane}
            workspacePath={path}
            registerDesignForPane={registerDesignForPane}
            updateDesignPane={updateDesignPane}
            openBesideDesign={openBesideDesign}
            historyToken={designHistoryToken}
            onDesignHistoryChanged={handleDesignHistoryChanged}
            reloadToken={reloadToken}
            onNotify={notifyError}
            sessionTargets={sessionTargets}
            onModifyInSession={(targetSessionId, selection) =>
              appendDesignReference(targetSessionId, selection)
            }
            onConfirmedVersion={handleConfirmedVersion}
            onPreviewContextChange={handleDesignPreviewContext}
          />
        );
      }
      if (pane.kind === 'terminal') {
        return (
          <TerminalPaneBridge
            key={pane.props?.termId || pane.id}
            focused={focused}
            termId={pane.props?.termId}
            onCreated={handleTerminalCreated}
            paneId={pane.id}
            workspacePath={path}
            registerTerminalForPane={registerTerminalForPane}
            reloadToken={reloadToken}
            onNotify={notifyError}
          />
        );
      }
      return null;
    },
    [
      bindLogStream,
      clearSchedulePromptSeed,
      ensureRunLog,
      handleOpenArchiveRun,
      handleScheduleDeleteReported,
      handleScheduleNewTask,
      handleSessionStatus,
      handleOpenScheduleTask,
      notifyArchive,
      notifyError,
      openArchiveFromSlice,
      openSchedulePane,
      openSessionPane,
      rememberSession,
      overlay,
      path,
      registerArchiveForPane,
      registerLogsForPane,
      registerDesignForPane,
      updateDesignPane,
      openBesideDesign,
      designHistoryToken,
      handleDesignHistoryChanged,
      handleOpenProviders,
      registerSessionForPane,
      registerSlicesForPane,
      registerTerminalForPane,
      handleTerminalCreated,
      reloadToken,
      skin,
      toggleSkin,
      layout,
      designReferencesBySession,
      setDesignReferences,
      appendDesignReference,
      handleConfirmedVersion,
      handleDesignPreviewContext,
      reopenDesignPane,
    ],
  );

  if (screen === 'boot') {
    if (popoutHost) {
      return <PopoutHostView host={popoutHost} />;
    }
    return (
      <>
        <TitleBar />
        <div className="ma-app__boot">
          <StatusGlyph status="loading" label="加载中" />
          <span>正在连接 L 服务…</span>
          {bootError !== '' && <span className="ma-app__boot-error">{bootError}</span>}
        </div>
      </>
    );
  }

  if (screen === 'gallery') {
    if (popoutHost) {
      return <PopoutHostView host={popoutHost} />;
    }
    return (
      <>
        <TitleBar />
        <GalleryView
          skin={skin}
          onToggleSkin={() => void switchSkin(cycleSkin(skin))}
        />
      </>
    );
  }

  const focusedPane = getFocusedPane(layout);

  // 宿主管理的独立子窗：只渲染目标内容，不进入主界面外壳与停靠区。
  if (popoutHost) {
    return <PopoutHostView host={popoutHost} />;
  }

  return (
    <>
      <TitleBar workspace={screen === 'main' ? {
        name: dirNameOf(path),
        path,
        collapsed: layout.navCollapsed,
        toggle: toggleCollapse,
        switchDir: () => executeCommand('switch-workspace'),
        openIn: handleOpenWorkspaceIn,
      } : undefined} />
      {screen === 'picker' && (
        <div className="ma-app__view">
          <WorkspacePicker
            items={workspaces}
            onOpen={async (target) => {
              // 已有工作区切目录走宿主重启/聚焦已有窗口；空白窗口首次选目录直接在当前窗口校验单占并进入，避免闪窗重启。
              if (pathRef.current !== '') {
                try {
                  const outcome = await switchWorkspaceViaHost(target);
                  if (outcome === 'switched' || outcome === 'focused') {
                    return '';
                  }
                } catch (err) {
                  const msg = errorText(err);
                  notify('err', '打开目录失败', msg);
                  return msg;
                }
              }
              const err = await enterWorkspace(target);
              if (err !== '') {
                notify('err', '打开目录失败', err);
              }
              return err;
            }}
            onError={(title, body) => notify('err', title, body)}
            overlayOpen={overlay !== null}
          />
        </div>
      )}

      {screen === 'main' && (
        <div className="ma-app__view">
          <AppShell
            selected={focusedPane?.kind ?? null}
            history={history}
            onResumeTool={(item) => void handleSelectNav('terminal', item)}
            resuming={resuming}
            activeSessionId={focusedPane?.kind === 'session' ? stringProp(focusedPane.props?.sessionId) : undefined}
            onOpenSession={showSessionPane}
            collapsed={layout.navCollapsed}
            statusFields={statusFields}
            wip={wip}
            connected={connected}
            ctrlWActive={ctrlWActive}
            sessionStatus={sessionStatus ?? undefined}
            sessionSpinning={sessionSpinning}
            layoutMode={getWorkspaceLayoutMode(layout)}
            onLayoutModeChange={(mode) => setLayout((prev) => setWorkspaceLayoutMode(prev, mode, prev.focusedPaneId))}
            onSettings={() => {
              returnToSettingsRef.current = false;
              setOverlay('settings');
            }}
            onStatusClick={handleStatusClick}
            onSelect={(id) => {
              if (id === 'terminal') setOverlay('terminal');
              else void handleSelectNav(id);
            }}
          >
            <DefaultApproval.Provider value={policy}>
              <DockWorkspace
                layout={layout}
                onChange={setLayout}
                renderPane={renderPane}
                onClosePane={handleClosePane}
                onTerminalMenu={(id, x, y) => terminalHandlesRef.current.get(id)?.showMenu(x, y)}
                onMoveToPopout={moveToPopout}
                onRedockPane={handleRedockPane}
                popoutAvailable={popoutAvailable}
                workspaceRef={workspaceRef}
              />
            </DefaultApproval.Provider>
          </AppShell>
        </div>
      )}

      {screen === 'main' && (
        <WorkspaceSetup
          key={path}
          path={path}
          open={overlay === 'setup'}
          onShow={() => {
            returnToSettingsRef.current = false;
            setOverlay(prev => prev ?? 'setup');
          }}
          onClose={() => {
            setOverlay(prev => {
              if (prev !== 'setup') return prev;
              if (returnToSettingsRef.current) {
                returnToSettingsRef.current = false;
                return 'settings';
              }
              return null;
            });
          }}
        />
      )}
      <CommandPalette
        open={overlay === 'palette'}
        canSplitFour={!!focusedPane && !hasFourWaySplit(layout)}
        onExecute={executeCommand}
        onClose={() => {
          setOverlay((prev) => {
            if (prev !== 'palette') return prev;
            if (returnToSettingsRef.current) {
              returnToSettingsRef.current = false;
              return 'settings';
            }
            return null;
          });
        }}
      />
      {overlay === 'terminal' && (
        <TerminalPicker
          onManage={() => {
            setSettingsCategory('terminals');
            setOverlay('settings');
          }}
          onClose={() => setOverlay(null)}
          onSelect={(choice) => {
            setOverlay(null);
            void handleSelectNav('terminal', undefined, choice);
          }}
        />
      )}
      {overlay === 'settings' && (
        <SettingsPage
          skin={skin}
          policy={policy}
          category={settingsCategory}
          workspacePath={screen === 'main' ? path : ''}
          navCollapsed={layout.navCollapsed}
          onCategoryChange={setSettingsCategory}
          onSkin={switchSkin}
          onToggleNav={toggleCollapse}
          onSwitchWorkspace={() => {
            returnToSettingsRef.current = false;
            executeCommand('switch-workspace');
          }}
          onResetLayout={() => {
            executeCommand('win-reset-layout');
            notify('ok', '布局已重置', '已恢复为默认工作区布局');
          }}
          onOpenSetup={() => {
            returnToSettingsRef.current = true;
            setOverlay('setup');
          }}
          onOpenPalette={() => {
            returnToSettingsRef.current = true;
            setOverlay('palette');
          }}
          onOpenHelp={() => {
            returnToSettingsRef.current = true;
            setOverlay('help');
          }}
          onOpenProviders={(tab) => {
            returnToSettingsRef.current = true;
            handleOpenProviders(tab, 'providers');
          }}
          onClose={() => {
            returnToSettingsRef.current = false;
            setOverlay(null);
          }}
          onPolicy={approvalPolicy => {
            void rpc(RPC_METHODS.ConfigSetApproval, { approvalPolicy })
              .catch(err => notify('err', '修改权限失败', errorText(err)));
          }}
        />
      )}
      <HelpModal
        open={overlay === 'help'}
        onClose={() => {
          setOverlay((prev) => {
            if (prev !== 'help') return prev;
            if (returnToSettingsRef.current) {
              returnToSettingsRef.current = false;
              return 'settings';
            }
            return null;
          });
        }}
      />
      <MainAgentDialog
        open={overlay === 'main-agent'}
        submitting={mainAgentSubmitting}
        onSelectMyAgent={handleSelectMyAgent}
        onSelectExternal={handleSelectExternal}
        onClose={() => setOverlay((prev) => (prev === 'main-agent' ? null : prev))}
      />
      <DesignListDialog
        open={overlay === 'designs'}
        workspacePath={screen === 'main' ? path : ''}
        onOpen={handleOpenDesignFromList}
        onClose={() => setOverlay((prev) => (prev === 'designs' ? null : prev))}
      />
      {overlay === 'providers' && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget) {
              if (returnToSettingsRef.current) {
                returnToSettingsRef.current = false;
                setOverlay('settings');
              } else {
                setOverlay(null);
              }
            }
          }}
        >
          <section className="ma-overlay ma-overlay--providers" role="dialog" aria-modal aria-label="渠道中心">
            <header className="ma-overlay__header">
              <span className="ma-overlay__title-wrap">
                <Plug size={16} />
                <h3 className="ma-overlay__title">
                  {providersModalTitle(providersHeaderState.tab, providersHeaderState.focusSection)}
                </h3>
              </span>
              <button
                type="button"
                className="ma-overlay__close"
                aria-label="关闭"
                onClick={() => {
                  if (returnToSettingsRef.current) {
                    returnToSettingsRef.current = false;
                    setOverlay('settings');
                  } else {
                    setOverlay(null);
                  }
                }}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-overlay__providers-body">
              <ProvidersView
                initialTab={providersTarget.tab}
                initialFocus={providersTarget.focus}
                targetNonce={providersTarget.nonce}
                onStateChange={setProvidersHeaderState}
                onUsageDone={() => {
                  setOverlay(returnToSettingsRef.current ? 'settings' : null);
                  returnToSettingsRef.current = false;
                }}
                registerHandle={registerProvidersHandle}
                reloadToken={reloadToken}
                onNotify={notifyError}
              />
            </div>
          </section>
        </div>
      )}

      <ToastStack items={toasts} onDismiss={dismissToast} />
    </>
  );
}

export default App;
