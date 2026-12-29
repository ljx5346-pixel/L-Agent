/**
 * 设计稿窗口：在停靠区中展示单个设计稿（当前稿或只读历史版本）的独立 iframe 预览与操作栏。
 * - 稿件 ID 与只读版本修订共同组成窗口键，重开时重新向 daemon 申请独立预览地址，不缓存端口；
 * - 视口布局宽度与视觉缩放分开保存：iframe 按布局宽度排版，仅用 CSS 变换缩放，保证交互坐标正确；
 * - 打开/状态/释放与历史/恢复/分叉全部经桌面宿主 /api/design/* 桥接，严格限定当前工作区；
 * - 预览地址只接受宿主下发的本机回环 http(s) 来源，并展示加载与失败状态；
 * - 只接受来自预期来源和本窗口的预览事件，不抢占用户输入焦点。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  designConfirm,
  designUnconfirm,
  designErrorText,
  designFork,
  designHistory,
  designList,
  designPreviewCloseLease,
  designPreviewOpen,
  designPreviewStatus,
  designRestore,
  designHostOrigin,
  isTrustedPreviewUrl,
  parseDesignPreviewClosedEvent,
  parseDesignPreviewStatus,
  previewOriginOf,
  sameWorkspacePath,
  takeClaimedPreview,
  TOPIC_DESIGN_PREVIEW_CLOSED,
  TOPIC_DESIGN_PREVIEW_STATUS,
  type DesignDiagnostic,
  type DesignEnvIssue,
  type DesignHistoryDetail,
  type DesignPreviewOpenResult,
  type DesignPreviewStatus,
  type DesignServingMode,
  type DesignSummary,
  type DesignVersion,
} from '../../api/design';
import { Button, Input, Loader2, Maximize2, Minimize2, Tag, X, XCircle } from '../../components';
import {
  describeSelection,
  validateSelectionEvent,
  postSelectionControl,
  SELECTION_ACTION_START,
  SELECTION_ACTION_STOP,
  type SelectedElement,
} from './elementSelection';
import type { DesignSelectionSnapshot } from './designReference';
import './DesignView.css';

export interface DesignViewHandle {
  /** 接收 App 转发的设计稿事件，仅处理本窗口稿件相关的预览状态与关闭通知。 */
  applyEvent(topic: string, data: unknown): void;
  /** 重新获取当前稿件的预览地址（不依赖旧端口）。 */
  reload(): void;
}

/** 同项目已打开会话窗口的最小目标信息，用于“在会话中修改”的目标选择。 */
export interface DesignSessionTarget {
  sessionId: string;
  title: string;
}

export interface DesignViewProps {
  /** 当前工作区真实根路径；空串时窗口不请求任何稿件，避免跨项目串稿。 */
  workspacePath: string;
  /** 稿件稳定 ID；来自窗口持久化属性，重开时按它重新打开。 */
  designId: string;
  /** 窗口绑定的只读版本修订；0 表示当前可编辑稿，大于 0 表示历史只读版本。 */
  revision: number;
  /** 来源会话 ID，仅用于打开请求绑定。 */
  sessionId: string;
  /** 认领事件携带的打开标识，仅驻留内存；变化时消费对应认领结果。 */
  openId?: string;
  /** 窗口持久化的视口预设；缺省按桌面宽度展示。 */
  viewport?: string;
  /** 窗口持久化的 iframe 布局宽度（像素），与视觉缩放分开保存。 */
  layoutWidth?: number;
  /** 窗口持久化的视觉缩放倍率，不改变 iframe 布局宽度。 */
  zoom?: number;
  /** 视口或缩放变化时回写布局属性，由 App 持久化。 */
  onViewportChange: (next: { viewport: string; width: number; zoom: number }) => void;
  /** 在当前窗口切换方案或版本（更新本窗口键）。 */
  onNavigate: (next: { designId: string; revision: number; title: string }) => void;
  /** 在来源窗口旁并排打开另一方案或修订用于双窗比较。 */
  onOpenBeside: (next: { designId: string; revision: number; title: string }) => void;
  /** 窗口注册句柄，App 卸载窗口时传 null。 */
  registerHandle: (handle: DesignViewHandle | null) => void;
  /** 重连与事件溢出后由 App 递增，触发重新打开。 */
  reloadToken: number;
  /** 任意窗口恢复或分叉版本后由 App 递增，触发各窗口刷新历史列表。 */
  historyToken: number;
  /** 本窗口完成恢复或分叉后通知 App 递增 historyToken，让并排窗口同步历史。 */
  onHistoryChanged: () => void;
  onNotify: (title: string, body: string) => void;
  /** 同项目已打开的会话窗口；无明确绑定时由用户选择目标，不默认发给最后活动会话。 */
  sessionTargets?: readonly DesignSessionTarget[];
  /** 把当前稿选区写入指定同项目会话草稿。 */
  onModifyInSession?: (targetSessionId: string, selection: DesignSelectionSnapshot) => void;
  /** 用户确认定稿后把方案与版本带到新开发会话草稿。 */
  onConfirmedVersion?: (confirmed: {
    designId: string;
    designName: string;
    revision: number;
    digest: string;
    confirmedAt: number;
  }) => void;
  /** 本窗口预览上下文变化时上报 App，供会话草稿校验元素引用是否失效。 */
  onPreviewContextChange?: (context: {
    designId: string;
    revision: number;
    historical: boolean;
    generation: number;
  } | null) => void;
  /** 本窗口运行在宿主管理的独立窗口（副屏）中：不渲染主界面外壳，只承载当前稿件。 */
  standalone?: boolean;
  /** 独立窗口内点击“重新停靠”：由宿主关闭子窗并把窗格放回来源位置。 */
  onRedock?: () => void;
  /** 独立窗口内修改视口、缩放或切换稿件版本后同步给主窗口，保证回停后视图一致。 */
  onStateSync?: (patch: { title?: string; props?: Record<string, string | number | boolean | undefined> }) => void;
  /** 独立窗口内把元素选区交回主窗口，由主窗口写入关联会话草稿。 */
  onSelectionReturn?: (targetSessionId: string, selection: DesignSelectionSnapshot) => void;
}

type LoadState = 'idle' | 'loading' | 'ready' | 'error';

/** 预览运行时信息：端口/地址只来自本次打开，不落盘。 */
interface PreviewInfo {
  url: string;
  leaseId: string;
  origin: string;
  revision: number;
  historical: boolean;
  name: string;
  servingMode: DesignServingMode | string;
  status: string;
  /** 实时源码代次（当前稿）与静态产物代次（历史稿），用于校验选取消息的渲染代次。 */
  sourceGeneration: number;
  artifactGeneration: number;
}

interface ViewportPreset {
  id: string;
  label: string;
  width: number;
  height: number;
}

const VIEWPORT_PRESETS: readonly ViewportPreset[] = [
  { id: 'desktop', label: '桌面', width: 1280, height: 800 },
  { id: 'tablet', label: '平板', width: 768, height: 1024 },
  { id: 'mobile', label: '手机', width: 390, height: 844 },
];

const CUSTOM_VIEWPORT_ID = 'custom';
const CUSTOM_VIEWPORT_HEIGHT = 800;
const MIN_LAYOUT_WIDTH = 320;
const MAX_LAYOUT_WIDTH = 3840;
const MIN_ZOOM = 0.25;
const MAX_ZOOM = 2;
const ZOOM_STEP = 0.1;

function clampZoom(value: number): number {
  if (!Number.isFinite(value)) {
    return 1;
  }
  const clamped = Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, value));
  return Math.round(clamped * 100) / 100;
}

function clampWidth(value: number): number {
  if (!Number.isFinite(value)) {
    return 1280;
  }
  return Math.min(MAX_LAYOUT_WIDTH, Math.max(MIN_LAYOUT_WIDTH, Math.round(value)));
}

function presetById(id: string): ViewportPreset | null {
  return VIEWPORT_PRESETS.find((item) => item.id === id) ?? null;
}

function viewportHeight(id: string): number {
  return presetById(id)?.height ?? CUSTOM_VIEWPORT_HEIGHT;
}

/**
 * 判断预览事件是否属于本窗口：工作区、稿件 ID 与只读版本维度必须同时匹配。
 * 当前稿窗口（requestedRevision=0）只消费非历史事件；历史窗口按事件 revision 精确匹配。
 */
function matchesWindow(
  workspacePath: string,
  designId: string,
  requestedRevision: number,
  eventWorkspace: string,
  eventId: string,
  eventRevision: number,
  eventHistorical: boolean,
): boolean {
  if (designId === '' || eventId !== designId) {
    return false;
  }
  if (!sameWorkspacePath(workspacePath, eventWorkspace)) {
    return false;
  }
  if (requestedRevision > 0) {
    return eventHistorical && eventRevision === requestedRevision;
  }
  return !eventHistorical;
}

function formatTime(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '';
  }
  try {
    return new Date(ms).toLocaleString('zh-CN', { hour12: false });
  } catch {
    return '';
  }
}

function sourceKindLabel(source: DesignVersion['source']): string {
  switch (source.kind) {
    case 'fork':
      return '分叉';
    case 'restore':
      return '恢复';
    case 'new':
      return '新建';
    default:
      return source.kind;
  }
}

interface PreviewIssue {
  message: string;
  envIssue: DesignEnvIssue | null;
  diagnostics: DesignDiagnostic[];
}

function previewFromOpenResult(res: DesignPreviewOpenResult): PreviewInfo {
  return {
    url: res.url,
    leaseId: res.leaseId,
    origin: res.origin,
    revision: res.revision,
    historical: res.historical,
    name: res.name,
    servingMode: res.servingMode,
    status: res.status,
    sourceGeneration: res.sourceGeneration,
    artifactGeneration: res.artifactGeneration,
  };
}

function issueFromOpenResult(res: DesignPreviewOpenResult): PreviewIssue | null {
  if (res.diagnostics.length === 0 && !res.envIssue) {
    return null;
  }
  return {
    message: res.envIssue?.message ?? '预览编译或运行异常',
    envIssue: res.envIssue,
    diagnostics: res.diagnostics,
  };
}

export function DesignView({
  workspacePath,
  designId,
  revision,
  sessionId,
  openId,
  viewport,
  layoutWidth,
  zoom,
  onViewportChange,
  onNavigate,
  onOpenBeside,
  registerHandle,
  reloadToken,
  historyToken,
  onHistoryChanged,
  onNotify,
  sessionTargets = [],
  onModifyInSession,
  onConfirmedVersion,
  onPreviewContextChange,
  standalone = false,
  onRedock,
  onStateSync,
  onSelectionReturn,
}: DesignViewProps) {
  const requestedRevision = Number.isFinite(revision) && revision > 0 ? Math.floor(revision) : 0;
  const effectiveViewport = viewport && (presetById(viewport) || viewport === CUSTOM_VIEWPORT_ID)
    ? viewport
    : 'desktop';
  const effectiveWidth = clampWidth(layoutWidth ?? presetById(effectiveViewport)?.width ?? 1280);
  const effectiveZoom = clampZoom(zoom ?? 1);
  const effectiveHeight = viewportHeight(effectiveViewport);

  const [designs, setDesigns] = useState<DesignSummary[]>([]);
  const [listError, setListError] = useState('');
  const [loadState, setLoadState] = useState<LoadState>('idle');
  const [preview, setPreview] = useState<PreviewInfo | null>(null);
  const [issue, setIssue] = useState<PreviewIssue | null>(null);
  const [opening, setOpening] = useState(false);

  const [detail, setDetail] = useState<DesignHistoryDetail | null>(null);
  const [historyError, setHistoryError] = useState('');
  const [historyLoading, setHistoryLoading] = useState(false);
  const [historyOpen, setHistoryOpen] = useState(false);
  const [actionBusy, setActionBusy] = useState('');
  const [forkTarget, setForkTarget] = useState<number | null>(null);
  const [forkName, setForkName] = useState('');
  const [fullscreen, setFullscreen] = useState(false);
  const [customWidthText, setCustomWidthText] = useState(String(effectiveWidth));
  const [moreOpen, setMoreOpen] = useState(false);
  const [selecting, setSelecting] = useState(false);
  const [selection, setSelection] = useState<{ element: SelectedElement; renderedGeneration: number } | null>(null);
  const [selectionNotice, setSelectionNotice] = useState('');
  const [selectionTarget, setSelectionTarget] = useState<string>('');
  const [targetPickerOpen, setTargetPickerOpen] = useState(false);
  const [confirmOpen, setConfirmOpen] = useState(false);
  const [confirmRevision, setConfirmRevision] = useState(0);
  const [confirming, setConfirming] = useState(false);
  const [confirmError, setConfirmError] = useState('');
  const [confirmedMenuOpen, setConfirmedMenuOpen] = useState(false);
  const [unconfirming, setUnconfirming] = useState(false);
  const [unconfirmError, setUnconfirmError] = useState('');
  const [restoreTarget, setRestoreTarget] = useState<DesignVersion | null>(null);
  const [restoring, setRestoring] = useState(false);

  const [currentPage, setCurrentPage] = useState('');

  const mountedRef = useRef(true);
  const openSeqRef = useRef(0);
  const leaseRef = useRef('');
  const designIdRef = useRef(designId);
  const revisionRef = useRef(requestedRevision);
  const workspaceRef = useRef(workspacePath);
  const openIdRef = useRef(openId);
  const designsRef = useRef(designs);
  const rootRef = useRef<HTMLDivElement>(null);
  const stageRef = useRef<HTMLDivElement>(null);
  const frameRef = useRef<HTMLIFrameElement>(null);
  const pageTokenRef = useRef('');
  const previewRef = useRef<PreviewInfo | null>(null);
  const selectingRef = useRef(false);
  const moreRef = useRef<HTMLDivElement>(null);
  const confirmedMenuRef = useRef<HTMLDivElement>(null);
  const currentPageRef = useRef('');
  designIdRef.current = designId;
  revisionRef.current = requestedRevision;
  workspaceRef.current = workspacePath;
  openIdRef.current = openId;
  designsRef.current = designs;
  previewRef.current = preview;
  selectingRef.current = selecting;
  currentPageRef.current = currentPage;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    setCustomWidthText(String(effectiveWidth));
  }, [effectiveWidth]);

  useEffect(() => {
    const onFullscreenChange = () => {
      setFullscreen(document.fullscreenElement === rootRef.current);
    };
    document.addEventListener('fullscreenchange', onFullscreenChange);
    return () => document.removeEventListener('fullscreenchange', onFullscreenChange);
  }, []);

  // 释放本窗口当前持有的预览租约；只在切换稿件或卸载时调用，避免遗留端口。
  const releaseLease = useCallback(async (workspace: string, leaseId: string) => {
    const target = leaseId.trim();
    if (target === '' || workspace === '') {
      return;
    }
    try {
      await designPreviewCloseLease({ workspacePath: workspace, leaseId: target });
    } catch {
      // 释放失败时 daemon 会在连接断开后按宽限回收，不阻塞窗口切换。
    }
  }, []);

  useEffect(() => {
    const workspace = workspacePath;
    return () => {
      const activeLease = leaseRef.current;
      leaseRef.current = '';
      if (activeLease !== '' && workspace !== '') {
        void releaseLease(workspace, activeLease);
      }
    };
  }, [workspacePath, releaseLease]);

  const refreshList = useCallback(async () => {
    const workspace = workspaceRef.current;
    if (workspace === '') {
      setDesigns([]);
      return;
    }
    try {
      const items = await designList({ workspacePath: workspace });
      if (!mountedRef.current || workspaceRef.current !== workspace) {
        return;
      }
      setDesigns(items);
      setListError('');
    } catch (err) {
      if (!mountedRef.current || workspaceRef.current !== workspace) {
        return;
      }
      setListError(designErrorText(err));
    }
  }, []);

  // 进入窗口或切换工作区时加载当前工作区的稿件列表。
  useEffect(() => {
    void refreshList();
  }, [refreshList, workspacePath]);

  const refreshHistory = useCallback(async (workspace: string, id: string) => {
    if (workspace === '' || id.trim() === '') {
      setDetail(null);
      setHistoryError('');
      return;
    }
    setHistoryLoading(true);
    try {
      const result = await designHistory({ workspacePath: workspace, id: id.trim() });
      if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
        return;
      }
      setDetail(result);
      setHistoryError('');
    } catch (err) {
      if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
        return;
      }
      setHistoryError(designErrorText(err));
    } finally {
      if (mountedRef.current) {
        setHistoryLoading(false);
      }
    }
  }, []);

  // 进入窗口、切换稿件/版本或重新加载时清空旧稿详情并刷新历史与方案列表。
  useEffect(() => {
    setDetail(null);
    void refreshHistory(workspacePath, designId);
  }, [refreshHistory, workspacePath, designId, requestedRevision, reloadToken]);

  // 任一窗口恢复或分叉版本后同步刷新本窗口历史列表，不清空已有内容避免闪烁。
  useEffect(() => {
    if (historyToken === 0) {
      return;
    }
    void refreshHistory(workspaceRef.current, designIdRef.current);
  }, [historyToken, refreshHistory]);

  const applyStatusSnapshot = useCallback((status: DesignPreviewStatus) => {
    setPreview((prev) => (prev ? {
      ...prev,
      revision: status.revision,
      historical: status.historical,
      servingMode: status.servingMode,
      status: status.status,
      sourceGeneration: status.sourceGeneration,
      artifactGeneration: status.artifactGeneration,
      ...(status.url !== '' ? { url: status.url } : {}),
      ...(status.origin !== '' ? { origin: status.origin } : {}),
    } : prev));
    if (status.diagnostics.length > 0 || status.envIssue) {
      setIssue({
        message: status.envIssue?.message ?? '预览编译或运行异常',
        envIssue: status.envIssue,
        diagnostics: status.diagnostics,
      });
      return;
    }
    setIssue(null);
  }, []);

  const refreshStatus = useCallback(async (workspace: string, id: string, targetRevision: number) => {
    try {
      const status = await designPreviewStatus({
        workspacePath: workspace,
        id,
        ...(targetRevision > 0 ? { revision: targetRevision } : {}),
      });
      if (
        !mountedRef.current ||
        workspaceRef.current !== workspace ||
        designIdRef.current !== id ||
        revisionRef.current !== targetRevision
      ) {
        return;
      }
      applyStatusSnapshot(status);
    } catch {
      // 状态刷新失败不影响已加载的预览页面。
    }
  }, [applyStatusSnapshot]);

  const openPreview = useCallback(async () => {
    const workspace = workspaceRef.current;
    const id = designIdRef.current.trim();
    const targetRevision = revisionRef.current;
    if (workspace === '' || id === '') {
      setLoadState('idle');
      setPreview(null);
      setIssue(null);
      return;
    }
    const seq = ++openSeqRef.current;
    setOpening(true);
    setLoadState('loading');
    setIssue(null);
    try {
      // 优先消费 App 已认领的预览事件结果，避免重复申请租约；没有认领结果时再主动打开。
      const claimed = takeClaimedPreview(openIdRef.current);
      if (claimed && claimed.leaseId !== '' && isTrustedPreviewUrl(claimed.url)) {
        const claimedRevision = claimed.historical ? claimed.revision : 0;
        if (claimedRevision === targetRevision && claimed.page === currentPageRef.current) {
          const previousLease = leaseRef.current;
          if (previousLease !== '' && previousLease !== claimed.leaseId) {
            void releaseLease(workspace, previousLease);
          }
          leaseRef.current = claimed.leaseId;
          setPreview({
            url: claimed.url,
            leaseId: claimed.leaseId,
            origin: claimed.origin,
            revision: claimed.revision,
            historical: claimed.historical,
            name: claimed.name || designsRef.current.find((item) => item.id === id)?.name || id,
            servingMode: claimed.historical ? 'historical' : 'status',
            status: '',
            sourceGeneration: 0,
            artifactGeneration: 0,
          });
          setLoadState('ready');
          void refreshStatus(workspace, id, targetRevision);
          return;
        }
        // 认领结果对应的是另一个版本或页面（例如认领后窗口已切换版本/页面），释放其租约避免端口泄漏。
        void releaseLease(workspace, claimed.leaseId);
      }

      const res = await designPreviewOpen({
        workspacePath: workspace,
        id,
        ...(targetRevision > 0 ? { revision: targetRevision } : {}),
        sessionId,
        page: currentPageRef.current,
        target: 'none',
      });
      if (
        !mountedRef.current ||
        seq !== openSeqRef.current ||
        workspaceRef.current !== workspace ||
        revisionRef.current !== targetRevision
      ) {
        // 过期响应：释放刚申请的租约，避免切换项目或版本后残留旧预览。
        if (res.leaseId !== '') {
          void releaseLease(workspace, res.leaseId);
        }
        return;
      }
      const previousLease = leaseRef.current;
      if (previousLease !== '' && previousLease !== res.leaseId) {
        void releaseLease(workspace, previousLease);
      }
      leaseRef.current = res.leaseId;
      setPreview(previewFromOpenResult(res));
      if (!isTrustedPreviewUrl(res.url)) {
        setLoadState('error');
        setIssue({
          message: '预览地址不在允许的本机回环来源内，已拒绝嵌入',
          envIssue: res.envIssue,
          diagnostics: res.diagnostics,
        });
        return;
      }
      setIssue(issueFromOpenResult(res));
      setLoadState('ready');
    } catch (err) {
      if (
        !mountedRef.current ||
        seq !== openSeqRef.current ||
        workspaceRef.current !== workspace ||
        revisionRef.current !== targetRevision
      ) {
        return;
      }
      setLoadState('error');
      setIssue({ message: designErrorText(err), envIssue: null, diagnostics: [] });
    } finally {
      if (mountedRef.current && seq === openSeqRef.current) {
        setOpening(false);
      }
    }
  }, [refreshStatus, releaseLease, sessionId, currentPage]);

  // 首次打开、稿件/版本变更、认领标识变化或工作区变更时重新获取预览地址（不沿用旧端口）。
  useEffect(() => {
    const previousLease = leaseRef.current;
    const previousWorkspace = workspaceRef.current;
    leaseRef.current = '';
    if (previousLease !== '' && previousWorkspace !== '') {
      void releaseLease(previousWorkspace, previousLease);
    }
    setPreview(null);
    setIssue(null);
    void openPreview();
  }, [designId, requestedRevision, workspacePath, openId, reloadToken, openPreview, releaseLease, currentPage]);

  const handleEvent = useCallback(
    (topic: string, data: unknown) => {
      if (topic === TOPIC_DESIGN_PREVIEW_STATUS) {
        const status = parseDesignPreviewStatus(data);
        if (
          status &&
          matchesWindow(
            workspaceRef.current,
            designIdRef.current,
            revisionRef.current,
            status.workspacePath,
            status.id,
            status.revision,
            status.historical,
          )
        ) {
          applyStatusSnapshot(status);
        }
        return;
      }
      if (topic === TOPIC_DESIGN_PREVIEW_CLOSED) {
        const closed = parseDesignPreviewClosedEvent(data);
        if (
          closed &&
          matchesWindow(
            workspaceRef.current,
            designIdRef.current,
            revisionRef.current,
            closed.workspacePath,
            closed.id,
            closed.revision,
            closed.historical,
          )
        ) {
          setLoadState('error');
          setIssue({ message: `预览已关闭（${closed.reason || 'closed'}）`, envIssue: null, diagnostics: [] });
        }
      }
    },
    [applyStatusSnapshot],
  );

  useEffect(() => {
    registerHandle({ applyEvent: handleEvent, reload: () => void openPreview() });
    return () => {
      registerHandle(null);
    };
  }, [registerHandle, handleEvent, openPreview]);

  const handleOpenExternal = useCallback(async () => {
    const workspace = workspaceRef.current;
    const id = designIdRef.current.trim();
    const targetRevision = revisionRef.current;
    if (workspace === '' || id === '') {
      return;
    }
    try {
      const res = await designPreviewOpen({
        workspacePath: workspace,
        id,
        ...(targetRevision > 0 ? { revision: targetRevision } : {}),
        sessionId,
        page: currentPageRef.current,
        target: 'browser',
      });
      if (!mountedRef.current) {
        return;
      }
      if (res.openedIn === 'none' && res.url === '') {
        onNotify('打开浏览器失败', '未能获取可打开的预览地址');
      }
    } catch (err) {
      if (mountedRef.current) {
        onNotify('打开浏览器失败', designErrorText(err));
      }
    }
  }, [onNotify, sessionId]);

  const handleRelease = useCallback(async () => {
    const workspace = workspaceRef.current;
    const leaseId = leaseRef.current;
    if (leaseId === '') {
      return;
    }
    leaseRef.current = '';
    await releaseLease(workspace, leaseId);
    if (mountedRef.current) {
      setPreview(null);
      setLoadState('idle');
      setIssue(null);
    }
  }, [releaseLease]);

  const updateViewport = useCallback(
    (next: { viewport: string; width: number; zoom: number }) => {
      const applied = {
        viewport: next.viewport,
        width: clampWidth(next.width),
        zoom: clampZoom(next.zoom),
      };
      onViewportChange(applied);
      // 独立窗口没有主窗口布局可写，改稿后把视口与缩放同步回主窗口，回停时原样恢复。
      onStateSync?.({
        props: {
          designViewport: applied.viewport,
          designWidth: applied.width,
          designZoom: applied.zoom,
        },
      });
    },
    [onStateSync, onViewportChange],
  );

  const handleSelectViewport = useCallback(
    (nextViewport: string) => {
      const preset = presetById(nextViewport);
      updateViewport({
        viewport: nextViewport,
        width: preset ? preset.width : effectiveWidth,
        zoom: effectiveZoom,
      });
    },
    [effectiveWidth, effectiveZoom, updateViewport],
  );

  const handleCustomWidthCommit = useCallback(() => {
    const parsed = Number.parseInt(customWidthText.trim(), 10);
    if (!Number.isFinite(parsed)) {
      setCustomWidthText(String(effectiveWidth));
      return;
    }
    const width = clampWidth(parsed);
    setCustomWidthText(String(width));
    updateViewport({ viewport: CUSTOM_VIEWPORT_ID, width, zoom: effectiveZoom });
  }, [customWidthText, effectiveWidth, effectiveZoom, updateViewport]);

  const handleZoomBy = useCallback(
    (delta: number) => {
      updateViewport({
        viewport: effectiveViewport,
        width: effectiveWidth,
        zoom: clampZoom(effectiveZoom + delta),
      });
    },
    [effectiveViewport, effectiveWidth, effectiveZoom, updateViewport],
  );

  const handleZoomReset = useCallback(() => {
    updateViewport({ viewport: effectiveViewport, width: effectiveWidth, zoom: 1 });
  }, [effectiveViewport, effectiveWidth, updateViewport]);

  const handleFit = useCallback(() => {
    const stage = stageRef.current;
    if (!stage) {
      return;
    }
    const style = window.getComputedStyle(stage);
    const padX = parseFloat(style.paddingLeft) + parseFloat(style.paddingRight);
    const padY = parseFloat(style.paddingTop) + parseFloat(style.paddingBottom);
    const availW = stage.clientWidth - (Number.isFinite(padX) ? padX : 0);
    const availH = stage.clientHeight - (Number.isFinite(padY) ? padY : 0);
    if (availW <= 0 || availH <= 0) {
      return;
    }
    const fitZoom = Math.min(availW / effectiveWidth, availH / effectiveHeight, 1);
    updateViewport({
      viewport: effectiveViewport,
      width: effectiveWidth,
      zoom: clampZoom(fitZoom),
    });
  }, [effectiveHeight, effectiveViewport, effectiveWidth, updateViewport]);

  const handleToggleFullscreen = useCallback(() => {
    const root = rootRef.current;
    if (!root) {
      return;
    }
    if (document.fullscreenElement === root) {
      void document.exitFullscreen().catch(() => undefined);
      return;
    }
    if (typeof root.requestFullscreen === 'function') {
      void root.requestFullscreen().catch(() => {
        setFullscreen((prev) => !prev);
      });
      return;
    }
    setFullscreen((prev) => !prev);
  }, []);

  const currentDesign = useMemo(
    () => designs.find((item) => item.id === designId) ?? null,
    [designs, designId],
  );
  const currentDesignName = detail?.name ?? currentDesign?.name ?? designId;
  const title = preview?.name ?? currentDesignName ?? (designId !== '' ? designId : '设计稿');
  const trustedUrl = preview !== null && isTrustedPreviewUrl(preview.url) ? preview.url : '';
  const previewOrigin = previewOriginOf(trustedUrl);
  const isHistoricalWindow = requestedRevision > 0;
  // 当前窗口的渲染代次：实时稿取源码代次，历史稿取产物代次；变化时旧选区失效。
  const renderedGeneration = preview !== null
    ? (preview.historical ? preview.artifactGeneration : preview.sourceGeneration)
    : 0;

  // 切换稿件、修订、工作区或重载时清空选区与选取模式，避免把旧选区带到新稿。
  useEffect(() => {
    setSelection(null);
    setSelecting(false);
    setSelectionNotice('');
    setTargetPickerOpen(false);
    setCurrentPage('');
    pageTokenRef.current = '';
  }, [designId, requestedRevision, workspacePath, openId, reloadToken]);

  useEffect(() => {
    setConfirmedMenuOpen(false);
    setUnconfirmError('');
  }, [designId, requestedRevision, workspacePath]);

  // 同一稿件原地重新发布后页面清单可能变化（例如页面被移除）；当前选中页若已不在新清单中则回退默认页。
  useEffect(() => {
    if (currentPage !== '' && detail && !detail.pages.includes(currentPage)) {
      setCurrentPage('');
    }
  }, [detail, currentPage]);

  // 渲染代次变化（改稿重编译或历史稿重载）时原选区不再指向实际元素，需重新选取。
  useEffect(() => {
    if (selection === null) {
      return;
    }
    if (preview !== null && renderedGeneration !== selection.renderedGeneration) {
      setSelection(null);
      setSelecting(false);
      setSelectionNotice('预览已重新渲染，原选区已失效，请重新选取');
    }
  }, [renderedGeneration, preview, selection]);

  // 退出选取模式时通知预览页清理监听与高亮；选取中按 Esc 退出。
  useEffect(() => {
    if (!selecting) {
      const frame = frameRef.current;
      const origin = previewOriginOf(previewRef.current?.url ?? '');
      if (frame?.contentWindow) {
        postSelectionControl(frame.contentWindow, origin, SELECTION_ACTION_STOP);
      }
      return;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      // 模态框打开时 Esc 先由对话框处理。
      if (historyOpen || forkTarget !== null || confirmOpen || restoreTarget !== null || targetPickerOpen) {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      setSelecting(false);
      setSelectionNotice('已退出元素选取');
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [selecting, preview, historyOpen, forkTarget, confirmOpen, restoreTarget, targetPickerOpen]);

  // 进入选取模式后向预览 iframe 下发 start；iframe 未就绪时保留模式，等页面加载完成后再下发。
  useEffect(() => {
    if (!selecting) {
      return;
    }
    const frame = frameRef.current;
    if (frame?.contentWindow && previewOrigin !== '') {
      postSelectionControl(frame.contentWindow, previewOrigin, SELECTION_ACTION_START);
    }
  }, [selecting, preview, previewOrigin, loadState, trustedUrl, renderedGeneration]);

  // 校验并接收预览 iframe 发回的选取消息：来源窗体、来源 origin、稿件修订、渲染代次与页面令牌全部匹配才接受。
  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      const frame = frameRef.current;
      const currentPreview = previewRef.current;
      const trusted = currentPreview !== null && isTrustedPreviewUrl(currentPreview.url) ? currentPreview.url : '';
      const origin = previewOriginOf(trusted);
      const gen = currentPreview === null
        ? 0
        : (currentPreview.historical ? currentPreview.artifactGeneration : currentPreview.sourceGeneration);
      const result = validateSelectionEvent(event, {
        expectedSource: frame?.contentWindow ?? null,
        previewOrigin: origin,
        revision: revisionRef.current,
        historical: revisionRef.current > 0,
        renderedGeneration: gen,
        pageToken: pageTokenRef.current,
        allowSelect: revisionRef.current === 0,
      });
      if (!result.ok) {
        // 陈旧、跨稿或伪造消息静默拒绝，不打断用户当前操作。
        return;
      }
      if (result.adoptToken) {
        pageTokenRef.current = result.message.pageToken;
      }
      if (!selectingRef.current) {
        return;
      }
      if (result.message.event === 'selected' && result.message.selected) {
        setSelection({ element: result.message.selected, renderedGeneration: gen });
        setSelectionNotice('');
        setSelecting(false);
      } else if (result.message.event === 'active' && result.message.active === false) {
        setSelecting(false);
        if (result.message.reason === 'escape') {
          setSelectionNotice('已退出元素选取');
        } else if (result.message.reason === 'navigation' || result.message.reason === 'reload' || result.message.reason === 'removed') {
          setSelection(null);
          setSelectionNotice('页面已变化，原选区已失效，请重新选取');
        }
      }
    };
    window.addEventListener('message', onMessage);
    return () => window.removeEventListener('message', onMessage);
  }, []);

  // 预览地址变化（刷新或切稿）后旧页面令牌作废，等待新页面重新发送 ready 令牌。
  useEffect(() => {
    pageTokenRef.current = '';
  }, [trustedUrl, designId, requestedRevision]);

  const handleToggleSelecting = useCallback(() => {
    if (requestedRevision > 0) {
      setSelectionNotice('历史只读版本不能选取元素，请切换到当前稿');
      return;
    }
    setSelecting((prev) => {
      const next = !prev;
      if (next) {
        setSelection(null);
        setSelectionNotice('');
        setTargetPickerOpen(false);
      } else {
        setSelectionNotice('已取消元素选取');
      }
      return next;
    });
  }, [requestedRevision]);

  const handleCancelSelection = useCallback(() => {
    setSelecting(false);
    setSelection(null);
    setSelectionNotice('已取消元素选取');
  }, []);

  const buildSelectionSnapshot = useCallback((): DesignSelectionSnapshot | null => {
    if (selection === null || preview === null || requestedRevision > 0) {
      return null;
    }
    return {
      designId,
      designName: currentDesignName,
      revision: requestedRevision,
      historical: false,
      selector: selection.element.selector,
      tag: selection.element.tag,
      role: selection.element.role,
      text: selection.element.text,
      renderedGeneration: selection.renderedGeneration,
    };
  }, [currentDesignName, designId, preview, requestedRevision, selection]);

  const sendSelectionTo = useCallback(
    (targetSessionId: string, targetTitle: string) => {
      const snapshot = buildSelectionSnapshot();
      if (!snapshot || targetSessionId === '') {
        return;
      }
      if (onSelectionReturn) {
        // 独立窗口只把选区交回主窗口，由主窗口写入目标会话草稿，不在本窗口复制会话状态。
        onSelectionReturn(targetSessionId, snapshot);
      } else {
        onModifyInSession?.(targetSessionId, snapshot);
      }
      setTargetPickerOpen(false);
      setSelectionNotice(`已发送到会话「${targetTitle}」的草稿`);
    },
    [buildSelectionSnapshot, onModifyInSession, onSelectionReturn],
  );

  const handleModifyInSession = useCallback(() => {
    if (selection === null || preview === null || requestedRevision > 0) {
      return;
    }
    const boundSession = sessionId.trim();
    // 有明确关联会话时预选，但仍由用户确认目标；无明确目标时默认不选，不发给最后活动会话。
    const preselected = boundSession !== '' && sessionTargets.some((item) => item.sessionId === boundSession)
      ? boundSession
      : '';
    setSelectionTarget(preselected);
    setTargetPickerOpen(true);
  }, [preview, requestedRevision, selection, sessionId, sessionTargets]);

  const handleConfirmSelectionTarget = useCallback(() => {
    const target = sessionTargets.find((item) => item.sessionId === selectionTarget);
    if (!target) {
      return;
    }
    sendSelectionTo(target.sessionId, target.title);
  }, [selectionTarget, sendSelectionTo, sessionTargets]);

  const handleSelectVersion = useCallback(
    (value: string) => {
      const nextRevision = Number.parseInt(value, 10);
      if (!Number.isFinite(nextRevision) || nextRevision < 0) {
        return;
      }
      const normalized = nextRevision > 0 ? nextRevision : 0;
      if (normalized === requestedRevision) {
        return;
      }
      const name = detail?.name ?? currentDesignName;
      const nextTitle = normalized > 0 ? `${name} v${normalized}` : name;
      onNavigate({
        designId,
        revision: normalized,
        title: nextTitle,
      });
      // 独立窗口切换版本后同步主窗口记录，保证回停后仍是同一修订。
      onStateSync?.({
        title: nextTitle,
        props: { designId, designRevision: normalized, designOpenId: undefined },
      });
    },
    [currentDesignName, designId, detail, onNavigate, onStateSync, requestedRevision],
  );

  const handleSelectScheme = useCallback(
    (nextId: string) => {
      if (nextId === '' || nextId === designId) {
        return;
      }
      const scheme = detail?.schemes.find((item) => item.id === nextId);
      const nextTitle = scheme?.name ?? nextId;
      onNavigate({
        designId: nextId,
        revision: 0,
        title: nextTitle,
      });
      onStateSync?.({
        title: nextTitle,
        props: { designId: nextId, designRevision: 0, designOpenId: undefined },
      });
    },
    [designId, detail, onNavigate, onStateSync],
  );

  const handleRestore = useCallback(
    async (target: DesignVersion) => {
      const workspace = workspaceRef.current;
      const id = designIdRef.current.trim();
      if (workspace === '' || id === '' || !detail || actionBusy !== '') {
        return;
      }
      setActionBusy(`restore-${target.revision}`);
      try {
        const res = await designRestore({
          workspacePath: workspace,
          id,
          expectedRevision: detail.revision,
          revision: target.revision,
        });
        if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
          return;
        }
        onNotify('已恢复历史版本', `v${target.revision} 已恢复为当前稿 v${res.revision}，原版本仍可查看`);
        await refreshHistory(workspace, id);
        onHistoryChanged();
        if (revisionRef.current === 0) {
          void openPreview();
        }
      } catch (err) {
        if (mountedRef.current) {
          onNotify('恢复版本失败', designErrorText(err));
        }
      } finally {
        if (mountedRef.current) {
          setActionBusy('');
        }
      }
    },
    [actionBusy, detail, onHistoryChanged, onNotify, openPreview, refreshHistory],
  );

  const openForkDialog = useCallback(
    (targetRevision: number) => {
      const baseName = detail?.name ?? currentDesignName;
      setForkTarget(targetRevision);
      setForkName(`${baseName} 分叉 v${targetRevision}`);
    },
    [detail],
  );

  const handleConfirmFork = useCallback(async () => {
    const workspace = workspaceRef.current;
    const id = designIdRef.current.trim();
    if (workspace === '' || id === '' || !detail || forkTarget === null || actionBusy !== '') {
      return;
    }
    setActionBusy(`fork-${forkTarget}`);
    try {
      const res = await designFork({
        workspacePath: workspace,
        id,
        expectedRevision: detail.revision,
        revision: forkTarget,
        name: forkName.trim(),
      });
      if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
        return;
      }
      setForkTarget(null);
      onNotify('已分叉方案', `已从 v${forkTarget} 创建方案「${res.name}」`);
      await refreshHistory(workspace, id);
      onHistoryChanged();
      onOpenBeside({ designId: res.id, revision: 0, title: res.name || res.id });
    } catch (err) {
      if (mountedRef.current) {
        onNotify('分叉方案失败', designErrorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setActionBusy('');
      }
    }
  }, [actionBusy, detail, forkName, forkTarget, onHistoryChanged, onNotify, onOpenBeside, refreshHistory]);

  useEffect(() => {
    if (historyOpen) {
      void refreshHistory(workspaceRef.current, designIdRef.current);
    }
  }, [historyOpen, refreshHistory]);

  useEffect(() => {
    if (!historyOpen && forkTarget === null) {
      return;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      if (forkTarget !== null) {
        setForkTarget(null);
      } else {
        setHistoryOpen(false);
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [historyOpen, forkTarget]);

  const versions = useMemo(() => detail?.versions ?? [], [detail]);
  const schemes = useMemo(() => detail?.schemes ?? [], [detail]);
  const currentVersionNumber = detail?.revision ?? currentDesign?.revision ?? 0;
  const historicalVersions = useMemo(
    () => versions.filter((item) => item.revision !== currentVersionNumber),
    [versions, currentVersionNumber],
  );

  // 窗口展示的历史版本若已不在列表中（例如列表刷新滞后），仍保留在下拉里避免选中值丢失。
  const versionOptions = useMemo(() => {
    const list = historicalVersions.map((item) => ({
      revision: item.revision,
      label: `v${item.revision}（历史）`,
    }));
    if (
      requestedRevision > 0 &&
      requestedRevision !== currentVersionNumber &&
      !list.some((item) => item.revision === requestedRevision)
    ) {
      list.unshift({ revision: requestedRevision, label: `v${requestedRevision}（历史）` });
    }
    return list;
  }, [historicalVersions, requestedRevision, currentVersionNumber]);

  const handleRequestRestore = useCallback((target: DesignVersion) => {
    setRestoreTarget(target);
  }, []);

  const handleConfirmRestore = useCallback(async () => {
    const target = restoreTarget;
    if (target === null || restoring) {
      return;
    }
    setRestoring(true);
    try {
      await handleRestore(target);
    } finally {
      if (mountedRef.current) {
        setRestoring(false);
        setRestoreTarget(null);
      }
    }
  }, [handleRestore, restoreTarget, restoring]);

  const handleRequestConfirm = useCallback(() => {
    if (!detail) {
      return;
    }
    setConfirmError('');
    setConfirmRevision(requestedRevision > 0 ? requestedRevision : 0);
    setConfirmOpen(true);
  }, [detail, requestedRevision]);

  const handleSubmitConfirm = useCallback(async () => {
    const workspace = workspaceRef.current;
    const id = designIdRef.current.trim();
    if (workspace === '' || id === '' || !detail || confirming) {
      return;
    }
    setConfirming(true);
    setConfirmError('');
    try {
      const res = await designConfirm({
        workspacePath: workspace,
        id,
        expectedRevision: detail.revision,
        revision: confirmRevision,
      });
      if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
        return;
      }
      setConfirmOpen(false);
      onNotify('已确认定稿版本', `「${res.name || detail.name}」已确认 v${res.revision}，后续开发只读取此修订`);
      onConfirmedVersion?.({
        designId: res.schemeId || id,
        designName: res.name || detail.name || id,
        revision: res.revision,
        digest: res.digest,
        confirmedAt: res.confirmedAt,
      });
      await refreshHistory(workspace, id);
      onHistoryChanged();
    } catch (err) {
      if (mountedRef.current) {
        setConfirmError(designErrorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setConfirming(false);
      }
    }
  }, [confirmRevision, confirming, detail, onConfirmedVersion, onHistoryChanged, onNotify, refreshHistory]);

  // 取消当前方案的定稿确认；不影响已保存的历史快照，可随时重新确认新修订。
  const handleUnconfirm = useCallback(async () => {
    const workspace = workspaceRef.current;
    const id = designIdRef.current.trim();
    if (workspace === '' || id === '' || unconfirming) {
      return;
    }
    setUnconfirming(true);
    setUnconfirmError('');
    try {
      await designUnconfirm({ workspacePath: workspace, id });
      if (!mountedRef.current || workspaceRef.current !== workspace || designIdRef.current !== id) {
        return;
      }
      setConfirmedMenuOpen(false);
      onNotify('已取消定稿', `「${currentDesignName}」的定稿确认已取消，历史快照仍保留`);
      await refreshHistory(workspace, id);
      onHistoryChanged();
    } catch (err) {
      if (mountedRef.current) {
        setUnconfirmError(designErrorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setUnconfirming(false);
      }
    }
  }, [currentDesignName, onHistoryChanged, onNotify, refreshHistory, unconfirming]);

  // 把本窗口当前稿件、修订与渲染代次告知 App，供会话草稿判断元素引用是否仍然有效。
  useEffect(() => {
    onPreviewContextChange?.({
      designId,
      revision: requestedRevision,
      historical: requestedRevision > 0,
      generation: renderedGeneration,
    });
    return () => {
      onPreviewContextChange?.(null);
    };
  }, [designId, requestedRevision, renderedGeneration, onPreviewContextChange]);

  const scaledWidth = Math.round(effectiveWidth * effectiveZoom);
  const scaledHeight = Math.round(effectiveHeight * effectiveZoom);

  return (
    <div
      ref={rootRef}
      className={`ma-design${fullscreen ? ' ma-design--fullscreen' : ''}${standalone ? ' ma-design--standalone' : ''}`}
      data-design-id={designId}
      data-design-revision={requestedRevision}
      data-preview-origin={previewOrigin}
      data-host-origin={designHostOrigin()}
    >
      <div className="ma-design__toolbar">
        <span className="ma-design__title" title={title}>
          {title}
          <span className="ma-design__title-version">
            {isHistoricalWindow ? ` · 历史 v${requestedRevision}` : ` · v${currentVersionNumber || 1}`}
          </span>
        </span>
        <span className="ma-design__meta">
          {isHistoricalWindow ? (
            <Tag variant="warn">只读</Tag>
          ) : null}
          {detail?.confirmed && (
            <Tag variant="ok">已确认 v{detail.confirmed.revision}</Tag>
          )}
        </span>
        <span className="ma-design__spacer" />

        <label className="ma-design__field">
          <span className="ma-design__field-label">方案</span>
          <select
            className="ma-design__select"
            aria-label="切换方案"
            value={designId}
            disabled={schemes.length === 0}
            onChange={(event) => handleSelectScheme(event.target.value)}
          >
            {schemes.length === 0 && <option value={designId}>{currentDesignName || designId}</option>}
            {schemes.map((scheme) => (
              <option key={scheme.id} value={scheme.id}>
                {scheme.name || scheme.id}
                {scheme.id === designId ? '（当前）' : ''}
              </option>
            ))}
          </select>
        </label>

        <label className="ma-design__field ma-design__field--version">
          <span className="ma-design__field-label">版本</span>
          <select
            className="ma-design__select"
            aria-label="切换版本"
            value={String(requestedRevision)}
            onChange={(event) => handleSelectVersion(event.target.value)}
          >
            <option value="0">当前稿 v{currentVersionNumber || 1}</option>
            {versionOptions.map((item) => (
              <option key={item.revision} value={String(item.revision)}>
                {item.label}
              </option>
            ))}
          </select>
        </label>

        {(detail?.pages.length ?? 0) > 0 && (
          <label className="ma-design__field">
            <span className="ma-design__field-label">页面</span>
            <select
              className="ma-design__select"
              aria-label="切换页面"
              value={currentPage}
              onChange={(event) => setCurrentPage(event.target.value)}
            >
              <option value="">默认页（{detail?.entry}）</option>
              {detail?.pages.map((page) => (
                <option key={page} value={page}>
                  {page}
                </option>
              ))}
            </select>
          </label>
        )}

        <Button
          size="sm"
          variant="secondary"
          disabled={designId.trim() === ''}
          onClick={() => setHistoryOpen(true)}
        >
          历史
        </Button>

        <label className="ma-design__field">
          <span className="ma-design__field-label">视口</span>
          <select
            className="ma-design__select"
            aria-label="视口宽度"
            value={effectiveViewport}
            onChange={(event) => handleSelectViewport(event.target.value)}
          >
            {VIEWPORT_PRESETS.map((preset) => (
              <option key={preset.id} value={preset.id}>
                {preset.label} {preset.width}
              </option>
            ))}
            <option value={CUSTOM_VIEWPORT_ID}>自定义</option>
          </select>
        </label>

        {effectiveViewport === CUSTOM_VIEWPORT_ID && (
          <Input
            className="ma-design__width-input"
            aria-label="自定义宽度"
            type="number"
            min={MIN_LAYOUT_WIDTH}
            max={MAX_LAYOUT_WIDTH}
            value={customWidthText}
            onChange={(event) => setCustomWidthText(event.target.value)}
            onBlur={handleCustomWidthCommit}
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                event.preventDefault();
                handleCustomWidthCommit();
              }
            }}
          />
        )}

        <span className="ma-design__zoom">
          <button
            type="button"
            className="ma-dock-icon-btn"
            title="缩小"
            aria-label="缩小"
            onClick={() => handleZoomBy(-ZOOM_STEP)}
          >
            −
          </button>
          <button
            type="button"
            className="ma-design__zoom-value"
            title="恢复 100%"
            aria-label={`当前缩放 ${Math.round(effectiveZoom * 100)}%，点击恢复 100%`}
            onClick={handleZoomReset}
          >
            {Math.round(effectiveZoom * 100)}%
          </button>
          <button
            type="button"
            className="ma-dock-icon-btn"
            title="放大"
            aria-label="放大"
            onClick={() => handleZoomBy(ZOOM_STEP)}
          >
            +
          </button>
          <Button size="sm" variant="secondary" onClick={handleFit}>
            适应
          </Button>
        </span>

        <button
          type="button"
          className="ma-dock-icon-btn ma-design__fullscreen"
          title={fullscreen ? '退出全屏' : '全屏'}
          aria-label={fullscreen ? '退出全屏' : '全屏'}
          onClick={handleToggleFullscreen}
        >
          {fullscreen ? <Minimize2 size={14} /> : <Maximize2 size={14} />}
        </button>

        {onRedock && (
          <Button size="sm" variant="secondary" onClick={onRedock}>
            重新停靠
          </Button>
        )}

        <div className="ma-design__more-wrap" ref={moreRef}>
          <Button
            size="sm"
            variant="secondary"
            aria-haspopup="true"
            aria-expanded={moreOpen}
            aria-label="更多设计稿操作"
            disabled={designId.trim() === ''}
            onClick={() => setMoreOpen((prev) => !prev)}
          >
            更多
          </Button>
          {moreOpen && (
            <div className="ma-design__more" role="group" aria-label="更多设计稿操作">
              <button
                type="button"
                className="ma-design__more-item"
                disabled={opening}
                onClick={() => {
                  setMoreOpen(false);
                  void openPreview();
                }}
              >
                刷新预览
              </button>
              <button
                type="button"
                className="ma-design__more-item"
                disabled={opening || designId.trim() === ''}
                onClick={() => {
                  setMoreOpen(false);
                  void handleOpenExternal();
                }}
              >
                在外部浏览器打开
              </button>
              <button
                type="button"
                className="ma-design__more-item"
                onClick={() => {
                  setMoreOpen(false);
                  handleFit();
                }}
              >
                适应画布
              </button>
              <button
                type="button"
                className="ma-design__more-item"
                onClick={() => {
                  setMoreOpen(false);
                  handleToggleFullscreen();
                }}
              >
                {fullscreen ? '退出全屏' : '全屏'}
              </button>
              <button
                type="button"
                className="ma-design__more-item"
                disabled={opening || preview === null}
                onClick={() => {
                  setMoreOpen(false);
                  void handleRelease();
                }}
              >
                释放预览
              </button>
            </div>
          )}
        </div>
      </div>

      {listError !== '' && (
        <div className="ma-design__notice" role="alert">
          读取本地设计稿失败：{listError}
        </div>
      )}

      <div className="ma-design__body">
        {loadState === 'ready' && trustedUrl !== '' && (
          <div className="ma-design__actionbar">
            {isHistoricalWindow ? (
              <span className="ma-design__readonly" role="status">
                历史只读版本 v{requestedRevision}：仅供查看与对照，不参与编辑或选取
              </span>
            ) : (
              <>
                <Button
                  size="sm"
                  variant={selecting ? 'primary' : 'secondary'}
                  aria-pressed={selecting}
                  onClick={handleToggleSelecting}
                >
                  {selecting ? '取消选取' : '选取元素'}
                </Button>
                {selection && (
                  <span className="ma-design__selection-summary" title={selection.element.selector}>
                    已选：{describeSelection(selection.element)}
                  </span>
                )}
                {selecting && (
                  <Button size="sm" variant="secondary" onClick={handleCancelSelection}>
                    取消
                  </Button>
                )}
                {selectionNotice !== '' && (
                  <span className="ma-design__selection-notice" role="status">
                    {selectionNotice}
                  </span>
                )}
                <span className="ma-design__spacer" />
                <Button
                  size="sm"
                  variant="primary"
                  disabled={selection === null || onModifyInSession === undefined}
                  onClick={handleModifyInSession}
                >
                  在会话中修改
                </Button>
                {detail?.confirmed ? (
                  <div className="ma-design__confirmed-wrap" ref={confirmedMenuRef}>
                    <Button
                      size="sm"
                      variant="secondary"
                      aria-haspopup="true"
                      aria-expanded={confirmedMenuOpen}
                      onClick={() => setConfirmedMenuOpen((prev) => !prev)}
                    >
                      已确认 v{detail.confirmed.revision}
                    </Button>
                    {confirmedMenuOpen && (
                      <div className="ma-design__more" role="group" aria-label="定稿操作">
                        <button
                          type="button"
                          className="ma-design__more-item"
                          onClick={() => {
                            setConfirmedMenuOpen(false);
                            handleRequestConfirm();
                          }}
                        >
                          重新确认当前版本
                        </button>
                        <button
                          type="button"
                          className="ma-design__more-item"
                          disabled={unconfirming}
                          onClick={() => void handleUnconfirm()}
                        >
                          {unconfirming ? '正在取消…' : '取消定稿'}
                        </button>
                        {unconfirmError !== '' && (
                          <div className="ma-design__notice ma-design__notice--row" role="alert">
                            {unconfirmError}
                          </div>
                        )}
                      </div>
                    )}
                  </div>
                ) : (
                  <Button
                    size="sm"
                    variant="secondary"
                    disabled={detail === null}
                    onClick={handleRequestConfirm}
                  >
                    确认版本
                  </Button>
                )}
              </>
            )}
          </div>
        )}
        {loadState === 'loading' && (
          <div className="ma-design__state" role="status">
            <Loader2 size={18} />
            <span>正在准备设计稿预览…</span>
          </div>
        )}

        {loadState === 'error' && (
          <div className="ma-design__state" role="alert">
            <XCircle size={20} />
            <span className="ma-design__state-title">预览加载失败</span>
            <span className="ma-design__state-message">{issue?.message ?? '无法打开预览'}</span>
            {issue && issue.diagnostics.length > 0 && (
              <pre className="ma-design__diagnostics">
                {issue.diagnostics
                  .map((d) => {
                    const loc = d.line > 0 ? `${d.file}:${d.line}:${d.column}` : d.file;
                    return `${loc !== '' ? `${loc}\n` : ''}${d.message}${d.frame ? `\n${d.frame}` : ''}`;
                  })
                  .join('\n\n')}
              </pre>
            )}
            <Button size="sm" variant="secondary" loading={opening} onClick={() => void openPreview()}>
              重试
            </Button>
          </div>
        )}

        {loadState === 'ready' && trustedUrl !== '' && (
          <>
            <div className="ma-design__stage" ref={stageRef}>
              <div
                className="ma-design__canvas"
                data-layout-width={effectiveWidth}
                data-layout-height={effectiveHeight}
                data-zoom={effectiveZoom}
                style={{ width: `${scaledWidth}px`, height: `${scaledHeight}px` }}
              >
                <iframe
                  ref={frameRef}
                  className="ma-design__frame"
                  title={title}
                  src={trustedUrl}
                  referrerPolicy="no-referrer"
                  sandbox="allow-scripts allow-same-origin allow-forms allow-popups allow-modals"
                  onLoad={() => {
                    // 新页面加载完成后其脚本已发送 ready 并携带新的页面令牌；此处只补发选取控制。
                    if (selectingRef.current) {
                      const frame = frameRef.current;
                      const origin = previewOriginOf(previewRef.current?.url ?? '');
                      if (frame?.contentWindow && origin !== '') {
                        postSelectionControl(frame.contentWindow, origin, SELECTION_ACTION_START);
                      }
                    }
                  }}
                  style={{
                    width: `${effectiveWidth}px`,
                    height: `${effectiveHeight}px`,
                    transform: `scale(${effectiveZoom})`,
                    transformOrigin: 'top left',
                  }}
                />
              </div>
            </div>
            {issue && (
              <div className="ma-design__notice" role="alert">
                {issue.message}
                {issue.envIssue?.retry ? '（可点击刷新重试）' : ''}
              </div>
            )}
          </>
        )}

        {loadState === 'ready' && trustedUrl === '' && (
          <div className="ma-design__state" role="alert">
            <XCircle size={20} />
            <span className="ma-design__state-title">预览加载失败</span>
            <span className="ma-design__state-message">预览地址不在允许的本机回环来源内，已拒绝嵌入</span>
          </div>
        )}

        {loadState === 'idle' && (
          <div className="ma-design__state">
            <span className="ma-design__state-title">未打开设计稿</span>
            <span className="ma-design__state-message">
              {designId === '' ? '请从会话或本地稿件列表选择一份稿件' : '当前窗口尚未请求预览'}
            </span>
            <Button size="sm" variant="secondary" loading={opening} disabled={designId.trim() === ''} onClick={() => void openPreview()}>
              打开预览
            </Button>
          </div>
        )}
      </div>

      {historyOpen && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget) {
              setHistoryOpen(false);
            }
          }}
        >
          <div className="ma-dialog ma-design__history-dialog" role="dialog" aria-modal aria-label="历史版本与方案">
            <header className="ma-dialog__header">
              <h3 className="ma-dialog__title">历史版本与方案 · {currentDesignName}</h3>
              <button type="button" className="ma-dialog__close" aria-label="关闭" onClick={() => setHistoryOpen(false)}>
                <X size={15} />
              </button>
            </header>
            <div className="ma-dialog__body ma-design__history-body">
              {historyError !== '' && (
                <div className="ma-design__notice ma-design__notice--row" role="alert">
                  <span>读取历史失败：{historyError}</span>
                  <Button
                    size="sm"
                    variant="secondary"
                    onClick={() => void refreshHistory(workspaceRef.current, designIdRef.current)}
                  >
                    重试
                  </Button>
                </div>
              )}
              {historyLoading && versions.length === 0 && (
                <div className="ma-design__history-empty" role="status">
                  <Loader2 size={16} />
                  <span>正在读取历史版本…</span>
                </div>
              )}

              <section className="ma-design__history-section" aria-label="历史版本">
                <h4 className="ma-design__history-heading">版本</h4>
                {versions.length === 0 && !historyLoading && (
                  <div className="ma-design__history-empty">暂无历史版本</div>
                )}
                {versions.map((version) => {
                  const isCurrent = version.revision === currentVersionNumber;
                  const busyRestore = actionBusy === `restore-${version.revision}`;
                  const busyFork = actionBusy === `fork-${version.revision}`;
                  return (
                    <div
                      key={version.revision}
                      className="ma-design__history-row"
                      data-version-revision={version.revision}
                    >
                      <div className="ma-design__history-main">
                        <span className="ma-design__history-name">v{version.revision}</span>
                        {isCurrent ? (
                          <Tag variant="accent">当前稿</Tag>
                        ) : (
                          <Tag variant="warn">历史只读</Tag>
                        )}
                        {version.source.kind !== '' && (
                          <Tag variant="neutral">{sourceKindLabel(version.source)}</Tag>
                        )}
                        {detail?.confirmed?.revision === version.revision && (
                          <Tag variant="ok">已确认</Tag>
                        )}
                        {version.hasArtifact && <Tag variant="neutral">含静态产物</Tag>}
                        {version.savedAt > 0 && (
                          <span className="ma-design__history-time">{formatTime(version.savedAt)}</span>
                        )}
                      </div>
                      <div className="ma-design__history-actions">
                        {!isCurrent && (
                          <>
                            <Button
                              size="sm"
                              variant="secondary"
                              onClick={() =>
                                onNavigate({
                                  designId,
                                  revision: version.revision,
                                  title: `${currentDesignName} v${version.revision}`,
                                })
                              }
                            >
                              查看
                            </Button>
                            <Button
                              size="sm"
                              variant="secondary"
                              onClick={() =>
                                onOpenBeside({
                                  designId,
                                  revision: version.revision,
                                  title: `${currentDesignName} v${version.revision}`,
                                })
                              }
                            >
                              并排比较
                            </Button>
                            <Button
                              size="sm"
                              variant="secondary"
                              loading={busyRestore}
                              disabled={actionBusy !== ''}
                              onClick={() => handleRequestRestore(version)}
                            >
                              恢复
                            </Button>
                          </>
                        )}
                        <Button
                          size="sm"
                          variant="secondary"
                          disabled={actionBusy !== ''}
                          loading={busyFork}
                          onClick={() => openForkDialog(version.revision)}
                        >
                          分叉
                        </Button>
                      </div>
                    </div>
                  );
                })}
              </section>

              <section className="ma-design__history-section" aria-label="方案列表">
                <h4 className="ma-design__history-heading">方案</h4>
                {schemes.length === 0 && <div className="ma-design__history-empty">暂无关联方案</div>}
                {schemes.map((scheme) => {
                  const isCurrent = scheme.id === designId;
                  return (
                    <div key={scheme.id} className="ma-design__history-row" data-scheme-id={scheme.id}>
                      <div className="ma-design__history-main">
                        <span className="ma-design__history-name">{scheme.name || scheme.id}</span>
                        {isCurrent && <Tag variant="accent">当前方案</Tag>}
                        <Tag variant="neutral">v{scheme.revision}</Tag>
                        {scheme.confirmed && (
                          <Tag variant="ok">已确认 v{scheme.confirmed.revision}</Tag>
                        )}
                        {scheme.origin?.kind === 'fork' && (
                          <span className="ma-design__history-time">
                            分叉自 {scheme.origin.designId} v{scheme.origin.revision ?? 0}
                          </span>
                        )}
                      </div>
                      <div className="ma-design__history-actions">
                        {!isCurrent && (
                          <Button
                            size="sm"
                            variant="secondary"
                            onClick={() =>
                              onNavigate({
                                designId: scheme.id,
                                revision: 0,
                                title: scheme.name || scheme.id,
                              })
                            }
                          >
                            切换查看
                          </Button>
                        )}
                        {!isCurrent && (
                          <Button
                            size="sm"
                            variant="secondary"
                            onClick={() =>
                              onOpenBeside({
                                designId: scheme.id,
                                revision: 0,
                                title: scheme.name || scheme.id,
                              })
                            }
                          >
                            并排比较
                          </Button>
                        )}
                      </div>
                    </div>
                  );
                })}
              </section>
            </div>
          </div>
        </div>
      )}

      {targetPickerOpen && selection !== null && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget) {
              setTargetPickerOpen(false);
            }
          }}
        >
          <div className="ma-dialog ma-design__target-dialog" role="dialog" aria-modal aria-label="选择要修改的会话">
            <header className="ma-dialog__header">
              <h3 className="ma-dialog__title">在会话中修改 · {currentDesignName}</h3>
              <button
                type="button"
                className="ma-dialog__close"
                aria-label="关闭"
                onClick={() => setTargetPickerOpen(false)}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-dialog__body">
              <p className="ma-design__dialog-hint">
                当前设计稿没有明确关联的同项目会话，请选择要写入引用草稿的目标会话。不会自动发给最近活动的会话。
              </p>
              {sessionTargets.length === 0 ? (
                <div className="ma-design__history-empty" role="status">
                  当前项目还没有已打开的会话，请先新建或打开会话再重试。
                </div>
              ) : (
                <div className="ma-design__target-list" role="listbox" aria-label="目标会话列表">
                  {sessionTargets.map((target) => (
                    <button
                      key={target.sessionId}
                      type="button"
                      role="option"
                      aria-selected={selectionTarget === target.sessionId}
                      className={`ma-design__target-option${selectionTarget === target.sessionId ? ' ma-design__target-option--selected' : ''}`}
                      onClick={() => setSelectionTarget(target.sessionId)}
                    >
                      <span className="ma-design__target-title">{target.title || target.sessionId}</span>
                      <span className="ma-design__target-id">{target.sessionId}</span>
                    </button>
                  ))}
                </div>
              )}
            </div>
            <footer className="ma-dialog__footer">
              <Button variant="secondary" onClick={() => setTargetPickerOpen(false)}>
                <span>取消</span>
              </Button>
              <Button
                variant="primary"
                disabled={selectionTarget === '' || !sessionTargets.some((item) => item.sessionId === selectionTarget)}
                onClick={handleConfirmSelectionTarget}
              >
                <span>写入所选会话草稿</span>
              </Button>
            </footer>
          </div>
        </div>
      )}

      {confirmOpen && detail && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget && !confirming) {
              setConfirmOpen(false);
            }
          }}
        >
          <div className="ma-dialog ma-design__confirm-dialog" role="dialog" aria-modal aria-label="确认定稿版本">
            <header className="ma-dialog__header">
              <h3 className="ma-dialog__title">确认定稿版本 · {currentDesignName}</h3>
              <button
                type="button"
                className="ma-dialog__close"
                aria-label="关闭"
                disabled={confirming}
                onClick={() => setConfirmOpen(false)}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-dialog__body ma-design__confirm-body">
              <p className="ma-design__dialog-hint">
                确认会把所选修订记录为不可变定稿，正式开发只按此修订读取快照源码。保存、预览与轮末快照都不等于确认。
              </p>
              <fieldset className="ma-design__confirm-options">
                <legend className="ma-design__confirm-legend">选择要确认的修订</legend>
                <label className="ma-design__confirm-option">
                  <input
                    type="radio"
                    name="design-confirm-revision"
                    value="0"
                    checked={confirmRevision === 0}
                    disabled={confirming}
                    onChange={() => setConfirmRevision(0)}
                  />
                  <span>
                    当前稿 v{detail.revision}（确认前先封存在手改动）
                  </span>
                </label>
                {versions
                  .filter((version) => version.revision !== detail.revision)
                  .map((version) => (
                    <label key={version.revision} className="ma-design__confirm-option">
                      <input
                        type="radio"
                        name="design-confirm-revision"
                        value={String(version.revision)}
                        checked={confirmRevision === version.revision}
                        disabled={confirming}
                        onChange={() => setConfirmRevision(version.revision)}
                      />
                      <span>
                        历史只读 v{version.revision}
                        {version.source.kind !== '' ? `（${sourceKindLabel(version.source)}）` : ''}
                      </span>
                    </label>
                  ))}
              </fieldset>
              {detail.confirmed && (
                <p className="ma-design__dialog-hint">
                  当前已确认：v{detail.confirmed.revision}（{formatTime(detail.confirmed.confirmedAt)}）。
                  改选需你在此重新确认，不会自动跟随最新稿。
                </p>
              )}
              {confirmError !== '' && (
                <div className="ma-design__notice" role="alert">
                  确认失败：{confirmError}
                </div>
              )}
            </div>
            <footer className="ma-dialog__footer">
              <Button variant="secondary" disabled={confirming} onClick={() => setConfirmOpen(false)}>
                <span>取消</span>
              </Button>
              <Button
                variant="primary"
                loading={confirming}
                onClick={() => void handleSubmitConfirm()}
              >
                <span>确认所选版本</span>
              </Button>
            </footer>
          </div>
        </div>
      )}

      {restoreTarget !== null && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget && !restoring) {
              setRestoreTarget(null);
            }
          }}
        >
          <div className="ma-dialog ma-design__confirm-dialog" role="dialog" aria-modal aria-label="确认恢复历史版本">
            <header className="ma-dialog__header">
              <h3 className="ma-dialog__title">恢复历史版本 · {currentDesignName}</h3>
              <button
                type="button"
                className="ma-dialog__close"
                aria-label="关闭"
                disabled={restoring}
                onClick={() => setRestoreTarget(null)}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-dialog__body">
              <p className="ma-design__dialog-hint">
                将把当前稿恢复到 v{restoreTarget.revision}。恢复前会先封存在手改动并生成新修订，
                当前稿内容变为 v{restoreTarget.revision} 的副本；原历史版本仍保留可查看，但当前稿的未封存改动会被替换。
              </p>
            </div>
            <footer className="ma-dialog__footer">
              <Button variant="secondary" disabled={restoring} onClick={() => setRestoreTarget(null)}>
                <span>取消</span>
              </Button>
              <Button
                variant="primary"
                loading={restoring}
                onClick={() => void handleConfirmRestore()}
              >
                <span>确认恢复 v{restoreTarget.revision}</span>
              </Button>
            </footer>
          </div>
        </div>
      )}

      {forkTarget !== null && (
        <div
          className="ma-scrim"
          role="presentation"
          onClick={(event) => {
            if (event.target === event.currentTarget && actionBusy === '') {
              setForkTarget(null);
            }
          }}
        >
          <div className="ma-dialog ma-design__fork-dialog" role="dialog" aria-modal aria-label="从历史版本分叉方案">
            <header className="ma-dialog__header">
              <h3 className="ma-dialog__title">从 v{forkTarget} 分叉方案</h3>
              <button
                type="button"
                className="ma-dialog__close"
                aria-label="关闭"
                disabled={actionBusy !== ''}
                onClick={() => setForkTarget(null)}
              >
                <X size={15} />
              </button>
            </header>
            <div className="ma-dialog__body">
              <label className="ma-design__fork-field">
                <span>新方案名称</span>
                <Input
                  aria-label="新方案名称"
                  value={forkName}
                  onChange={(event) => setForkName(event.target.value)}
                  onKeyDown={(event) => {
                    if (event.key === 'Enter') {
                      event.preventDefault();
                      void handleConfirmFork();
                    }
                  }}
                />
              </label>
            </div>
            <footer className="ma-dialog__footer">
              <Button variant="secondary" disabled={actionBusy !== ''} onClick={() => setForkTarget(null)}>
                <span>取消</span>
              </Button>
              <Button
                variant="primary"
                loading={actionBusy === `fork-${forkTarget}`}
                disabled={forkName.trim() === '' || actionBusy !== ''}
                onClick={() => void handleConfirmFork()}
              >
                <span>创建分叉</span>
              </Button>
            </footer>
          </div>
        </div>
      )}
    </div>
  );
}

export default DesignView;
