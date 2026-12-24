import { useEffect, useRef, useState } from 'react';
import { Folder } from 'lucide-react';
import { controlWindow, type WorkspaceApp } from '../api/client';
import {
  AgentMark,
  ChevronDown,
  Editor,
  FolderOpen,
  Maximize2,
  Minimize2,
  Minus,
  PanelLeftClose,
  PanelLeftOpen,
  ToTray,
} from '../components';
import './TitleBar.css';

interface TitleBarProps {
  workspace?: {
    name: string;
    path: string;
    collapsed: boolean;
    toggle: () => void;
    switchDir: () => void;
    openIn: (app: WorkspaceApp, workspacePath: string) => void;
  };
}

export function TitleBar({ workspace }: TitleBarProps) {
  const [maximized, setMaximized] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const start = useRef<{ x: number; y: number } | null>(null);
  const menuWrapRef = useRef<HTMLDivElement | null>(null);
  const toggleLabel = maximized ? '还原' : '最大化';
  const currentPath = workspace?.path ?? '';

  useEffect(() => {
    // 切换或退出工作目录时立即关闭并重置项目下拉，避免沿用上一目录状态。
    setMenuOpen(false);
  }, [currentPath]);

  useEffect(() => {
    if (!menuOpen) {
      return;
    }
    const handlePointerDown = (event: PointerEvent) => {
      if (!menuWrapRef.current?.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    };
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        setMenuOpen(false);
      }
    };
    document.addEventListener('pointerdown', handlePointerDown);
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      document.removeEventListener('pointerdown', handlePointerDown);
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [menuOpen]);

  useEffect(() => {
    // 系统贴靠、快捷键及任务栏均可改变窗口状态，不能只跟踪按钮点击。
    let timer: number;
    let disposed = false;
    const sync = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => {
        void controlWindow('state').then(state => {
          if (!disposed) setMaximized(state.maximized);
        }).catch(() => {});
      }, 80);
    };
    sync();
    window.addEventListener('resize', sync);
    window.addEventListener('focus', sync);
    return () => {
      disposed = true;
      clearTimeout(timer);
      window.removeEventListener('resize', sync);
      window.removeEventListener('focus', sync);
    };
  }, []);

  return (
    <header className="ma-titlebar" aria-label="窗口标题栏">
      <AgentMark size={20} />
      {workspace && (
        <>
          <button
            aria-label={workspace.collapsed ? '展开导航' : '收起导航'}
            title={workspace.collapsed ? '展开导航（Ctrl+B）' : '收起导航（Ctrl+B）'}
            onClick={workspace.toggle}
          >
            {workspace.collapsed ? <PanelLeftOpen size={15} /> : <PanelLeftClose size={15} />}
          </button>
          <div className="ma-titlebar__project" ref={menuWrapRef}>
            <button
              type="button"
              className="ma-titlebar__dir"
              aria-haspopup="menu"
              aria-expanded={menuOpen}
              title={workspace.path + ' · 项目操作'}
              onClick={() => setMenuOpen((prev) => !prev)}
            >
              <span>{workspace.name}</span>
              <ChevronDown size={12} />
            </button>
            {menuOpen && (
              <div className="ma-titlebar__menu" role="menu" aria-label="项目菜单">
                <div className="ma-titlebar__menu-path" title={workspace.path}>
                  {workspace.path}
                </div>
                <button
                  type="button"
                  role="menuitem"
                  className="ma-titlebar__menu-item"
                  onClick={() => {
                    setMenuOpen(false);
                    workspace.switchDir();
                  }}
                >
                  <FolderOpen size={14} aria-hidden="true" />
                  <span>切换工作目录…</span>
                  <span className="ma-titlebar__menu-shortcut">Ctrl+O</span>
                </button>
                {([
                  { app: 'vscode', label: '用 VS Code 打开', Icon: Editor },
                  { app: 'explorer', label: '用文件资源管理器打开', Icon: Folder },
                ] as const).map(({ app, label, Icon }) => (
                  <button
                    key={app}
                    type="button"
                    role="menuitem"
                    className="ma-titlebar__menu-item"
                    disabled={!workspace.path}
                    title={workspace.path ? `${label} ${workspace.path}` : '请先打开工作目录'}
                    onClick={() => {
                      setMenuOpen(false);
                      if (workspace.path) workspace.openIn(app, workspace.path);
                    }}
                  >
                    <Icon size={14} aria-hidden="true" />
                    <span>{label}</span>
                  </button>
                ))}
              </div>
            )}
          </div>
        </>
      )}
      <div
        className="ma-titlebar__drag"
        onDoubleClick={() => void controlWindow('toggle')}
        onPointerDown={event => {
          if (event.button !== 0) return;
          event.currentTarget.setPointerCapture(event.pointerId);
          start.current = { x: event.clientX, y: event.clientY };
        }}
        onLostPointerCapture={() => { start.current = null; }}
        onPointerMove={event => {
          const from = start.current;
          // 留出双击时的轻微位移，避免系统拖动吞掉第二次点击。
          if (!from || !(event.buttons & 1) || Math.hypot(event.clientX - from.x, event.clientY - from.y) < 4) return;
          start.current = null;
          event.currentTarget.releasePointerCapture(event.pointerId);
          void controlWindow('drag');
        }}
      />
      <div className="ma-titlebar__controls">
        <button aria-label="最小化" title="最小化" onClick={() => void controlWindow('minimize')}>
          <Minus size={14} aria-hidden="true" />
        </button>
        <button aria-label={toggleLabel} title={toggleLabel} onClick={() => void controlWindow('toggle')}>
          {maximized ? <Minimize2 size={14} aria-hidden="true" /> : <Maximize2 size={14} aria-hidden="true" />}
        </button>
        <button aria-label="最小化到托盘" title="最小化到托盘" onClick={() => void controlWindow('close')}>
          <ToTray size={14} aria-hidden="true" />
        </button>
      </div>
    </header>
  );
}
