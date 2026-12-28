import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import type { IDisposable, ITheme } from '@xterm/xterm';
import '@xterm/xterm/css/xterm.css';
import { rpc } from '../api/client';
import {
  errorText,
  parseTerminalMeta,
  parseTerminalOutputEvent,
  parseTerminalPresets,
  parseTerminalSnapshot,
  parseTerminalStatusEvent,
} from '../api/parse';
import {
  RPC_METHODS,
  TERMINAL_PRESET_KIND_SHELL,
  TERMINAL_STATUS_CLOSED,
  TERMINAL_STATUS_EXITED,
  TERMINAL_STATUS_FAILED,
  TERMINAL_STATUS_RUNNING,
  TOPIC_TERMINAL_OUTPUT,
  TOPIC_TERMINAL_STATUS,
  type TerminalMeta,
  type TerminalPreset,
} from '../api/types';
import {
  AlertTriangle,
  Button,
  ChevronDown,
  RefreshCw,
  StatusGlyph,
  X,
  type StatusKind,
} from '../components';
import { TerminalIcon } from '../layout/TerminalEntries';
import { formatCommand } from '../utils/command';
import { bindTerminalLinks, pasteData } from './terminalInput';
import './TerminalView.css';

/* ==================== xterm.js 会话 ==================== */

/** 每个终端保留的最大滚回行数（xterm 侧缓冲，与服务端滚回字节数无关）。 */
const MAX_SCROLLBACK_LINES = 5000;
/** 尺寸同步的防抖时长。 */
const RESIZE_DEBOUNCE_MS = 150;
/** 新终端在尚未测量到真实尺寸前使用的行列数。 */
const DEFAULT_COLS = 80;
const DEFAULT_ROWS = 24;

interface TermSession {
  term: Terminal;
  fit: FitAddon;
  host: HTMLDivElement;
  /** 已写入终端的最大输出序号，用于丢弃重复到达的增量。 */
  lastSeq: number;
  /** 追赶输出时只记录最高序号，数据由服务端按序补齐。 */
  latestSeq: number;
  snapshotReady: boolean;
  /** 其他窗口可以调整同一个 ConPTY，失焦后本地记录不再可信。 */
  syncedGrid?: { cols: number; rows: number };
  resizing: boolean;
  disposables: IDisposable[];
}

// 取自 Windows Terminal 1.25 的 Campbell 方案，ANSI 普通色与高亮色分别映射。
const CAMPBELL: ITheme = {
  background: '#0C0C0C',
  foreground: '#CCCCCC',
  cursor: '#FFFFFF',
  cursorAccent: '#0C0C0C',
  selectionBackground: '#FFFFFF4D',
  black: '#0C0C0C',
  red: '#C50F1F',
  green: '#13A10E',
  yellow: '#C19C00',
  blue: '#0037DA',
  magenta: '#881798',
  cyan: '#3A96DD',
  white: '#CCCCCC',
  brightBlack: '#767676',
  brightRed: '#E74856',
  brightGreen: '#16C60C',
  brightYellow: '#F9F1A5',
  brightBlue: '#3B78FF',
  brightMagenta: '#B4009E',
  brightCyan: '#61D6D6',
  brightWhite: '#F2F2F2',
};

function statusKind(status: string): StatusKind {
  switch (status) {
    case TERMINAL_STATUS_RUNNING:
      return 'running';
    case TERMINAL_STATUS_EXITED:
      return 'done';
    case TERMINAL_STATUS_FAILED:
      return 'failed';
    case TERMINAL_STATUS_CLOSED:
      return 'paused';
    default:
      return 'todo';
  }
}

function isRunning(status: string): boolean {
  return status === TERMINAL_STATUS_RUNNING;
}

function isExited(status: string): boolean {
  return status === TERMINAL_STATUS_EXITED || status === TERMINAL_STATUS_FAILED;
}

/* ==================== 视图 ==================== */

export interface TerminalViewHandle {
  showMenu(x: number, y: number): void;
  applyEvent(topic: string, data: unknown): void;
  /** 重新拉取终端列表与预设。 */
  reload(): void;
  /** 在当前工作目录按预设启动一个新终端窗口；extraArgs 追加在预设参数之后。 */
  openPreset(presetId: string, extraArgs?: string[]): void;
  /** 终端当前是否持有键盘焦点（App 据此抑制全局快捷键）。 */
  isFocused(): boolean;
}

export interface TerminalViewProps {
  paneFocused: boolean;
  activeId: string;
  onCreated: (meta: TerminalMeta) => void;
  workspacePath: string;
  registerHandle: (handle: TerminalViewHandle | null) => void;
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
}

export function TerminalView({
  paneFocused,
  activeId,
  onCreated,
  workspacePath,
  registerHandle,
  reloadToken,
  onNotify,
}: TerminalViewProps) {
  const [activeMeta, setActiveMeta] = useState<TerminalMeta | null>(null);
  const [presets, setPresets] = useState<TerminalPreset[]>([]);
  const [autoScroll, setAutoScroll] = useState(true);
  const [note, setNote] = useState('');
  const [creating, setCreating] = useState(false);
  const [catchUp, setCatchUp] = useState(0);
  const [snapToken, setSnapToken] = useState(0);

  const sessionRef = useRef<TermSession | null>(null);
  const hostRef = useRef<HTMLDivElement | null>(null);
  const metaRef = useRef(activeMeta);
  metaRef.current = activeMeta;
  const activeIdRef = useRef(activeId);
  const focusedRef = useRef(false);
  const mountedRef = useRef(true);
  const bodyRef = useRef<HTMLDivElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const resizeTimerRef = useRef<number | null>(null);
  const gridRef = useRef({ cols: DEFAULT_COLS, rows: DEFAULT_ROWS });

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  /** 载体（Shell）与工具（终端内运行的 CLI）按类别分层，界面不再平级混排。 */
  const shellPresets = useMemo(
    () => presets.filter((item) => item.visible && item.kind === TERMINAL_PRESET_KIND_SHELL),
    [presets],
  );
  const toolPresets = useMemo(
    () => presets.filter((item) => item.visible && item.kind !== TERMINAL_PRESET_KIND_SHELL),
    [presets],
  );

  // 按终端串行发送，异步保存图片期间的回车也必须排在路径之后。
  const inputQueues = useRef(new Map<string, { tail: Promise<void>; pending: number }>());
  const sendInput = useCallback((termId: string, input: string | Promise<string>) => {
    if (!termId || !input) return;
    const queues = inputQueues.current;
    const queue = queues.get(termId) ?? { tail: Promise.resolve(), pending: 0 };
    const queuedAt = performance.now();
    queue.pending++;
    const next = Promise.allSettled([queue.tail, input] as const).then(async ([previous, item]) => {
      if (previous.status === 'rejected') throw previous.reason;
      if (item.status === 'rejected') throw item.reason;
      const data = item.value;
      const wait = Math.round(performance.now() - queuedAt);
      if (data) await rpc(RPC_METHODS.TerminalWrite, { termId, data, queueWaitMs: wait, pending: queue.pending });
    });
    queue.tail = next;
    queues.set(termId, queue);
    // 写入失败时丢弃同批后续按键，避免只执行残缺的命令。
    void next.catch((err: unknown) => {
      if (mountedRef.current && queue.tail === next) {
        setNote(`终端输入失败：${errorText(err)}`);
      }
    }).finally(() => {
      queue.pending--;
      if (queue.tail === next) queues.delete(termId);
    });
  }, []);

  /** 释放终端焦点，交还桌面宿主的全局键位。 */
  const releaseFocus = useCallback(() => {
    focusedRef.current = false;
    const session = sessionRef.current;
    session?.term.blur();
  }, []);

  const ensureSession = useCallback(
    (termId: string): TermSession | null => {
      const existing = sessionRef.current;
      if (existing) {
        return existing;
      }
      const host = hostRef.current;
      if (!host) {
        return null;
      }
      const term = new Terminal({
        // xterm 6 将 Unicode 字宽提供程序的注册和切换列为实验接口。
        allowProposedApi: true,
        fontFamily: '"Cascadia Mono", Consolas, "Microsoft YaHei UI", monospace',
        // Windows Terminal 的 12 磅按每英寸 96 个 CSS 像素换算，系统缩放由 WebView2 处理。
        fontSize: 12 * 96 / 72,
        lineHeight: 1,
        cursorStyle: 'bar',
        cursorBlink: true,
        scrollback: MAX_SCROLLBACK_LINES,
        theme: CAMPBELL,
        // 声明 ConPTY 后端，让 xterm 按 Windows 伪终端的重排语义处理换行。
        windowsPty: { backend: 'conpty' },
      });
      // 默认 Unicode 6 将 ✅、❌ 算作单列，ConPTY 按双列换行，后续局部重绘会写错行。
      term.loadAddon(new Unicode11Addon());
      term.unicode.activeVersion = '11';
      const fit = new FitAddon();
      term.loadAddon(fit);
      term.open(host);

      const session: TermSession = {
        term,
        fit,
        host,
        lastSeq: 0,
        latestSeq: 0,
        snapshotReady: false,
        resizing: false,
        disposables: [],
      };

      session.disposables.push(
        term.onData((data) => {
          if (isRunning(metaRef.current?.status ?? TERMINAL_STATUS_RUNNING)) sendInput(termId, data);
        }),
      );
      session.disposables.push(
        term.onScroll(() => {
          const buffer = term.buffer.active;
          const atBottom = buffer.viewportY >= buffer.baseY;
          setAutoScroll((prev) => (prev === atBottom ? prev : atBottom));
        }),
      );

      const onPaste = (event: ClipboardEvent) => {
        if (!event.clipboardData) return;
        event.preventDefault();
        event.stopPropagation();
        sendInput(termId, pasteData(term, event.clipboardData));
      };
      host.addEventListener('paste', onPaste, true);
      session.disposables.push(bindTerminalLinks(term, host), {
        dispose: () => host.removeEventListener('paste', onPaste, true),
      });

      term.attachCustomKeyEventHandler((event: KeyboardEvent) => {
        if (event.type !== 'keydown') {
          return true;
        }
        // Ctrl+] 主动把焦点交还桌面宿主，避免全局键位被终端吞掉。
        if (event.ctrlKey && !event.altKey && !event.metaKey && event.key === ']') {
          event.preventDefault();
          releaseFocus();
          return false;
        }
        // Ctrl+C：有选区时复制选区并拦截，无选区时放行让 xterm 发送 \x03。
        if (event.ctrlKey && !event.altKey && !event.shiftKey && event.key === 'c') {
          if (!term.hasSelection()) {
            return true;
          }
          void navigator.clipboard?.writeText(term.getSelection()).catch(() => undefined);
          term.clearSelection();
          event.preventDefault();
          return false;
        }
        // 放行浏览器的原生粘贴，但不能让 xterm 同时发送 Ctrl+V 控制字节。
        if (event.ctrlKey && !event.altKey && event.key.toLowerCase() === 'v') {
          // 显式透传给有原生剪贴板能力的 CLI，避免把控制字节和文件路径同时写入。
          if (event.shiftKey) {
            event.preventDefault();
            term.input('\x16', true);
          }
          return false;
        }
        // 直接按布局提交标点，避免依赖后续 keypress。组合键和输入法的 229 事件仍由 xterm 处理。
        if (!event.isComposing && event.keyCode !== 229 && !event.ctrlKey && !event.altKey &&
            !event.metaKey && ["'", '"', '\x60', '\\'].includes(event.key)) {
          event.preventDefault();
          term.input(event.key, true);
          return false;
        }
        return true;
      });

      const onFocusIn = () => {
        if (termId !== activeIdRef.current) {
          return;
        }
        focusedRef.current = true;
      };
      const onFocusOut = () => {
        focusedRef.current = false;
      };
      host.addEventListener('focusin', onFocusIn);
      host.addEventListener('focusout', onFocusOut);
      session.disposables.push({
        dispose: () => {
          host.removeEventListener('focusin', onFocusIn);
          host.removeEventListener('focusout', onFocusOut);
        },
      });

      sessionRef.current = session;
      return session;
    },
    [releaseFocus, sendInput],
  );

  /** 销毁指定终端的 xterm 实例与容器内 DOM。 */
  const disposeSession = useCallback(() => {
    const session = sessionRef.current;
    if (!session) {
      return;
    }
    for (const item of session.disposables) {
      item.dispose();
    }
    session.term.dispose();
    session.host.innerHTML = '';
    sessionRef.current = null;
  }, []);

  /** 按容器当前尺寸重新适配活跃终端。 */
  const fitActive = useCallback(() => {
    const session = sessionRef.current;
    if (!session || !session.snapshotReady || session.host.clientWidth <= 0 || session.host.clientHeight <= 0) {
      return;
    }
    session.fit.fit();
    // xterm 仅在本地网格变化时触发 onResize，切回宽窗口时后端可能仍是窄窗口的尺寸。
    const { cols, rows } = session.term;
    gridRef.current = { cols, rows };
    const meta = metaRef.current;
    if (!meta || !isRunning(meta.status) || !document.hasFocus() || session.resizing) return;
    if (session.syncedGrid?.cols === cols && session.syncedGrid.rows === rows) return;

    // 同一会话只允许一个尺寸请求在途，拖动期间只追送最新网格。
    session.resizing = true;
    session.syncedGrid = { cols, rows };
    void rpc(RPC_METHODS.TerminalResize, { termId: meta.termId, cols, rows }).catch((err: unknown) => {
      session.syncedGrid = undefined;
      if (sessionRef.current === session) setNote(`同步终端尺寸失败：${errorText(err)}`);
    }).finally(() => {
      session.resizing = false;
      if (sessionRef.current === session && (session.term.cols !== cols || session.term.rows !== rows)) {
        fitActive();
      }
    });
  }, []);

  const reload = useCallback(async () => {
    try {
      const res = await rpc(RPC_METHODS.TerminalPresets);
      if (mountedRef.current) setPresets(parseTerminalPresets(res).presets);
    } catch (err) {
      if (mountedRef.current) setNote(`读取终端预设失败：${errorText(err)}`);
    }
  }, []);

  useEffect(() => {
    void reload();
    if (activeId) ensureSession(activeId);
  }, [activeId, ensureSession, reload, reloadToken, snapToken]);

  useEffect(() => {
    window.addEventListener('terminal-presets-changed', reload);
    return () => window.removeEventListener('terminal-presets-changed', reload);
  }, [reload]);

  useEffect(() => disposeSession, [disposeSession]);

  useEffect(() => {
    const session = sessionRef.current;
    if (!session || !activeId) return;
    let cancelled = false;
    session.snapshotReady = false;
    void (async () => {
      try {
        // 断线或跳号时只补缺失的字节，保留 xterm 的光标和转义序列状态。
        const afterSeq = session.lastSeq;
        const res = await rpc(RPC_METHODS.TerminalSnapshot, { termId: activeId, afterSeq });
        if (cancelled || sessionRef.current !== session) return;
        const snapshot = parseTerminalSnapshot(res);
        if (!snapshot || snapshot.meta.seq < afterSeq) throw new Error('终端快照序号异常');
        const { meta, data } = snapshot;
        const { term } = session;
        session.syncedGrid = document.hasFocus() ? { cols: meta.cols, rows: meta.rows } : undefined;
        if (!afterSeq && meta.cols > 0 && meta.rows > 0) {
          term.resize(meta.cols, meta.rows);
        }
        metaRef.current = meta;
        setActiveMeta(meta);
        session.lastSeq = meta.seq;
        session.snapshotReady = true;
        term.write(data, () => {
          if (sessionRef.current === session) fitActive();
        });
        if (session.latestSeq > meta.seq) {
          session.snapshotReady = false;
          setCatchUp((value) => value + 1);
        }
      } catch (err) {
        if (!cancelled && sessionRef.current === session) {
          session.snapshotReady = true;
          setNote(`读取终端输出失败：${errorText(err)}`);
        }
      }
    })();
    return () => { cancelled = true; };
  }, [activeId, snapToken, reloadToken, catchUp, fitActive]);

  useEffect(() => {
    if (activeId === '') {
      return;
    }
    const handle = window.requestAnimationFrame(() => {
      const session = sessionRef.current;
      if (!session) {
        return;
      }
      // 标签隐藏期间同一终端可能已在其他窗口重排。
      if (paneFocused && session.snapshotReady) session.syncedGrid = undefined;
      fitActive();
      if (paneFocused && session.host.clientWidth > 0) session.term.focus();
    });
    return () => {
      window.cancelAnimationFrame(handle);
    };
  }, [activeId, snapToken, fitActive, paneFocused]);

  const applyEvent = useCallback(
    (topic: string, data: unknown) => {
      switch (topic) {
        case TOPIC_TERMINAL_OUTPUT: {
          const payload = parseTerminalOutputEvent(data);
          if (!payload || payload.termId !== activeIdRef.current) {
            return;
          }
          const session = sessionRef.current;
          if (!session) {
            // 尚未建立 xterm 实例的终端由后续快照补齐，无需在事件里缓存。
            return;
          }
          session.latestSeq = Math.max(session.latestSeq, payload.seq);
          if (!session.snapshotReady || payload.seq <= session.lastSeq) return;
          // SSE 订阅缓冲满时可能丢事件，跳过控制字符会让后续相对定位全部错位。
          if (payload.seq !== session.lastSeq + 1) {
            session.snapshotReady = false;
            setCatchUp((value) => value + 1);
            return;
          }
          session.term.write(payload.data);
          session.lastSeq = Math.max(session.lastSeq, payload.seq);
          return;
        }
        case TOPIC_TERMINAL_STATUS: {
          const payload = parseTerminalStatusEvent(data);
          if (!payload || payload.termId !== activeIdRef.current) {
            return;
          }
          setActiveMeta((prev) => prev && { ...prev, status: payload.status, exitCode: payload.exitCode });
          if (payload.error !== '') {
            setNote(`终端异常退出：${payload.error}`);
          }
          return;
        }
        default:
          return;
      }
    },
    [],
  );

  const createTerminal = useCallback(
    async (params: {
      presetId: string;
      title: string;
      command: string;
      args: string[];
      initialCommand?: string;
    }) => {
      setCreating(true);
      try {
        const res = await rpc(RPC_METHODS.TerminalCreate, {
          workspacePath,
          presetId: params.presetId,
          title: params.title,
          command: params.command,
          args: params.args,
          initialCommand: params.initialCommand,
          cols: gridRef.current.cols,
          rows: gridRef.current.rows,
        });
        const meta = parseTerminalMeta(res);
        if (!meta) {
          setNote('新建终端失败：服务端返回的终端元数据不符合契约');
          return;
        }
        onCreated(meta);
        if (mountedRef.current) setNote('');
      } catch (err) {
        if (mountedRef.current) {
          setNote(`新建终端失败：${errorText(err)}`);
        }
      } finally {
        if (mountedRef.current) {
          setCreating(false);
        }
      }
    },
    [onCreated, workspacePath],
  );

  /**
   * 按预设启动终端。
   * shell 预设直接作为载体顶层进程启动；tool 预设交给后端以默认 Shell 为载体、
   * 通过 initialCommand 注入工具命令行，工具退出后仍留在 Shell 中。
   */
  const openPreset = useCallback(
    (presetId: string, extraArgs?: string[]) => {
      const preset = presets.find((item) => item.id === presetId);
      if (!preset) {
        setNote(`未找到终端预设：${presetId}`);
        return;
      }
      const extra = extraArgs ?? [];
      if (preset.kind === TERMINAL_PRESET_KIND_SHELL) {
        if (extra.length === 0) {
          void createTerminal({ presetId: preset.id, title: preset.name, command: '', args: [] });
          return;
        }
        // 追加参数时改用显式命令行，presetId 与 command 在契约里二选一。
        void createTerminal({
          presetId: '',
          title: preset.name,
          command: preset.command,
          args: [...preset.args, ...extra],
        });
        return;
      }
      void createTerminal({
        presetId: preset.id,
        title: preset.name,
        command: '',
        args: [],
        initialCommand: extra.length === 0 ? undefined : formatCommand(preset.command, [
          ...preset.args,
          ...extra,
        ]),
      });
    },
    [createTerminal, presets],
  );

  /** 在当前活跃终端中直接运行工具命令，体现「终端是载体，工具在终端中运行」。 */
  const runInActive = useCallback(
    (preset: TerminalPreset) => {
      const termId = activeIdRef.current;
      const meta = metaRef.current;
      if (termId === '' || !meta || !isRunning(meta.status)) {
        setNote('当前没有运行中的终端，无法在已有终端中运行工具');
        return;
      }
      // 与新建终端一致，防止 PowerShell 在 WSL 收到脚本前展开 Bash 变量。
      const line = /(?:^|[\\/])(pwsh|powershell)(?:\.exe)?$/i.test(meta.command)
        ? '& ' + [preset.command, ...preset.args].map((arg) => "'" + arg.replaceAll("'", "''") + "'").join(' ')
        : formatCommand(preset.command, preset.args);
      sendInput(termId, `${line}\r`);
      sessionRef.current?.term.focus();
      setNote('');
    },
    [sendInput],
  );

  const closeTerminal = useCallback(
    async (termId: string) => {
      try {
        await rpc(RPC_METHODS.TerminalClose, { termId });
      } catch (err) {
        onNotify('关闭终端失败', errorText(err));
      }
    },
    [onNotify],
  );

  const restartActive = useCallback(async () => {
    const termId = activeIdRef.current;
    if (termId === '') {
      return;
    }
    try {
      const res = await rpc(RPC_METHODS.TerminalRestart, { termId });
      const meta = parseTerminalMeta(res);
      if (!meta) {
        setNote('重新启动失败：服务端返回的终端元数据不符合契约');
        return;
      }
      if (!mountedRef.current) {
        return;
      }
      // 重启后旧会话的滚回内容已失效，销毁实例让下一次激活重新挂载并拉取快照。
      disposeSession();
      setActiveMeta(meta);
      setSnapToken((prev) => prev + 1);
      setNote('');
    } catch (err) {
      if (mountedRef.current) {
        setNote(`重新启动失败：${errorText(err)}`);
      }
    }
  }, [disposeSession]);

  /** 窗口重新激活时，即使容器尺寸未变也要恢复当前窗口的行列数。 */
  useEffect(() => {
    const invalidate = () => {
      if (sessionRef.current) sessionRef.current.syncedGrid = undefined;
    };
    window.addEventListener('blur', invalidate);
    window.addEventListener('focus', fitActive);
    return () => {
      window.removeEventListener('blur', invalidate);
      window.removeEventListener('focus', fitActive);
    };
  }, [fitActive]);

  useEffect(() => {
    const body = bodyRef.current;
    if (!body || typeof ResizeObserver === 'undefined') {
      return;
    }
    const observer = new ResizeObserver(() => {
      if (resizeTimerRef.current !== null) {
        window.clearTimeout(resizeTimerRef.current);
      }
      resizeTimerRef.current = window.setTimeout(() => {
        resizeTimerRef.current = null;
        fitActive();
      }, RESIZE_DEBOUNCE_MS);
    });
    observer.observe(body);
    return () => {
      observer.disconnect();
      if (resizeTimerRef.current !== null) {
        window.clearTimeout(resizeTimerRef.current);
        resizeTimerRef.current = null;
      }
    };
  }, [fitActive]);

  useEffect(() => {
    registerHandle({
      showMenu(x, y) {
        const menu = menuRef.current;
        if (!menu) return;
        menu.showPopover();
        menu.style.left = Math.max(0, Math.min(x, window.innerWidth - menu.offsetWidth)) + 'px';
        menu.style.top = Math.max(0, Math.min(y, window.innerHeight - menu.offsetHeight)) + 'px';
      },
      applyEvent,
      reload: () => {
        void reload();
      },
      openPreset,
      isFocused: () => focusedRef.current,
    });
    return () => {
      registerHandle(null);
    };
  }, [applyEvent, openPreset, registerHandle, reload]);

  return (
    <div className="ma-term">
      <div
        ref={menuRef}
        popover="auto"
        className="ma-term__menu-pop"
        aria-label="终端操作"
        onClick={event => {
          if ((event.target as Element).closest('button')) menuRef.current?.hidePopover();
        }}
      >
        {shellPresets.map(preset => (
          <button key={preset.id} className="ma-term__menu-item" disabled={creating} onClick={() => openPreset(preset.id)}>
            <span className="ma-settings__actions"><TerminalIcon icon={preset.icon} />{preset.name}</span>
            <span className="ma-term__menu-cmd">新窗口</span>
          </button>
        ))}
        {toolPresets.map(preset => (
          <div key={preset.id} className="ma-term__menu-row">
            <button className="ma-term__menu-item" disabled={creating} onClick={() => openPreset(preset.id)}>
              <span className="ma-settings__actions"><TerminalIcon icon={preset.icon} />{preset.name}</span>
              <span className="ma-term__menu-cmd">新窗口</span>
            </button>
            {activeMeta && isRunning(activeMeta.status) && (
              <button className="ma-term__menu-inline" onClick={() => runInActive(preset)}>当前终端</button>
            )}
          </div>
        ))}
        {activeMeta && isRunning(activeMeta.status) && (
          <button className="ma-term__menu-item" onClick={() => void closeTerminal(activeId)}>结束终端</button>
        )}
      </div>

      {note !== '' && (
        <div className="ma-term__note" role="alert">
          <AlertTriangle size={14} />
          <span>{note}</span>
        </div>
      )}

      <div
        className="ma-term__body"
        ref={bodyRef}
        style={activeId ? { backgroundColor: CAMPBELL.background } : undefined}
      >
        {activeId && (
          <div
            className="ma-term__pane"
            role="application"
            aria-label={`终端 ${activeMeta?.title || activeMeta?.command || ''}`}
            ref={hostRef}
          />
        )}

        {!autoScroll && activeId !== '' && (
          <button
            type="button"
            className="ma-term__back-bottom"
            onClick={() => {
              sessionRef.current?.term.scrollToBottom();
              setAutoScroll(true);
            }}
          >
            <ChevronDown size={13} />
            <span>回到底部</span>
          </button>
        )}
      </div>

      {/* 退出态：保留输出，底部给出退出码条与重启/关闭入口 */}
      {activeMeta && isExited(activeMeta.status) && (
        <div className="ma-term__exit">
          <StatusGlyph status={statusKind(activeMeta.status)} />
          <span className="ma-term__exit-text">
            进程已退出，退出码 {activeMeta.exitCode}
          </span>
          <div className="ma-term__exit-actions">
            <Button
              variant="primary"
              size="sm"
              icon={<RefreshCw size={13} />}
              onClick={() => void restartActive()}
            >
              重新启动
            </Button>
            <Button
              variant="danger-outline"
              size="sm"
              icon={<X size={13} />}
              onClick={() => void closeTerminal(activeMeta.termId)}
            >
              关闭终端
            </Button>
          </div>
        </div>
      )}
    </div>
  );
}
