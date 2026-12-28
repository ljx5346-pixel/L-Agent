import { useEffect, useState, type ReactNode } from 'react';
import { cliAccountsList, cliAccountsSwitch } from '../api/client';
import { errorText } from '../api/parse';
import type { CLIAccountItem, CLIAccountsListResult } from '../api/types';
import { TerminalIcon, useTerminalEntries } from './TerminalEntries';
import type { useRecentHistory } from './useRecentHistory';
import {
  Activity,
  AgentMark,
  Archive,
  ChevronDown,
  ChevronRight,
  Dialog,
  Design,
  Dock,
  Grid2x2,
  FileText,
  Layers,
  MessageCircle,
  MessageSquare,
  Play,
  Plug,
  RefreshCw,
  Settings,
  StatusGlyph,
  Tag,
  Terminal,
  X,
  XCircle,
  Clock3,
  type StatusKind,
} from '../components';
import type { StatusField, ToolConversation } from '../api/types';
import type { PaneKind, WorkspaceLayoutMode } from './layoutState';
import './layout.css';

export type NavId = PaneKind;

export interface NavItem {
  id: NavId;
  name: string;
  group: 'workspace' | 'views' | 'general';
}

export const NAV_ITEMS: readonly NavItem[] = [
  { id: 'session', name: '会话', group: 'workspace' },
  { id: 'terminal', name: '终端', group: 'workspace' },
  { id: 'slices', name: '任务清单', group: 'views' },
  { id: 'archive', name: '任务档案', group: 'views' },
  { id: 'logs', name: '执行日志', group: 'views' },
  { id: 'design', name: '设计稿', group: 'views' },
  { id: 'automation', name: '定时任务', group: 'general' },
  { id: 'weixin', name: '微信', group: 'general' },
];

const WORKSPACE_ITEMS = NAV_ITEMS.filter((item) => item.group === 'workspace');
const VIEW_ITEMS = NAV_ITEMS.filter((item) => item.group === 'views');
const GENERAL_ITEMS = NAV_ITEMS.filter((item) => item.group === 'general');

function renderNavIcon(id: NavId): ReactNode {
  switch (id) {
    case 'session':
      return <MessageSquare size={16} />;
    case 'slices':
      return <Layers size={16} />;
    case 'archive':
      return <Archive size={16} />;
    case 'replay':
      return <Play size={16} />;
    case 'design':
      return <Design size={16} />;
    case 'terminal':
      return <Terminal size={16} />;
    case 'automation':
      return <Clock3 size={16} />;
    case 'weixin':
      return <MessageCircle size={16} />;
    case 'logs':
      return <FileText size={16} />;
    case 'gallery':
      return <Settings size={16} />;
  }
}

export function TerminalPicker({ onSelect, onClose, onManage }: {
  onSelect: (id: string) => void;
  onClose: () => void;
  onManage: () => void;
}) {
  const { items, loading, error } = useTerminalEntries();
  const choices = items.filter((item) => item.visible);
  const [accounts, setAccounts] = useState<CLIAccountsListResult>();
  const [target, setTarget] = useState<CLIAccountItem>();
  const [switching, setSwitching] = useState(false);
  const [accountError, setAccountError] = useState('');
  const [loadError, setLoadError] = useState('');

  useEffect(() => {
    if (switching) return;
    let closed = false;
    const refresh = async () => {
      try {
        const result = await cliAccountsList({ tool: '' });
        if (!closed) {
          setAccounts(result);
          setLoadError('');
        }
      } catch (err) {
        if (!closed) {
          setAccounts(undefined);
          setLoadError(errorText(err));
        }
      }
    };
    void refresh();
    // 从外部关闭工具后返回窗口时重新检查占用。
    window.addEventListener('focus', refresh);
    return () => {
      closed = true;
      window.removeEventListener('focus', refresh);
    };
  }, [switching]);

  async function confirmSwitch() {
    if (!target || switching || accounts?.busyByTool?.[target.tool] !== false) return;
    setSwitching(true);
    try {
      await cliAccountsSwitch({ tool: target.tool, targetId: target.id });
    } catch (err) {
      setAccountError(errorText(err));
    } finally {
      setAccounts(undefined);
      setTarget(undefined);
      setSwitching(false);
    }
  }

  function accountPicker(command: string) {
    // 名称和图标可自定义，只按实际启动的程序关联本机凭证。
    const tool = command.trim().toLowerCase().split(/[\\/]/).pop()?.replace(/\.(exe|cmd|bat|ps1)$/, '');
    if (tool !== 'codex' && tool !== 'claude') return null;
    const list = accounts?.items.filter(item => item.tool === tool) ?? [];
    if (list.length < 2) return null;
    const current = list.find(item => item.isActive);
    const busy = accounts?.busyByTool?.[tool];
    const hint = busy ? '运行中，请先关闭相关程序和任务' : busy === false ? '切换账号' : '无法确认运行状态';
    return (
      <label className="ma-terminal-picker__account" title={`${current?.label ?? '未选择账号'} · ${hint}`}>
        <span>{current?.label ?? '切换账号'}</span>
        {busy === false ? <ChevronDown size={13} /> : <small>{busy ? '运行中' : '状态未知'}</small>}
        <select aria-label={`切换 ${tool} 账号`} disabled={busy !== false} value={current?.id ?? ''}
          onChange={event => {
            setAccountError('');
            setTarget(list.find(item => item.id === event.target.value));
          }}>
          {!current && <option value="" disabled>选择账号</option>}
          {list.map(item => (
            <option key={item.id} value={item.id} disabled={item.isActive}>
              {item.label}{item.plan ? ` · ${item.plan}` : ''}{item.isActive ? '（当前）' : ''}
            </option>
          ))}
        </select>
      </label>
    );
  }
  return (
    <div className="ma-scrim" onClick={(event) => {
      if (!target && event.target === event.currentTarget) onClose();
    }}>
      <section className="ma-overlay ma-terminal-picker" inert={!!target} role="dialog" aria-modal aria-label="打开终端">
        <header className="ma-overlay__header">
          <h3 className="ma-overlay__title">打开终端</h3>
          <button type="button" className="ma-overlay__close ma-terminal-picker__manage" aria-label="管理终端入口" title="管理终端入口" onClick={onManage}>
            <Settings size={15} />
          </button>
          <button type="button" className="ma-overlay__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>
        <div className="ma-overlay__body">
          {choices.map((choice, index) => (
            <div key={choice.id} className="ma-terminal-picker__row">
              <button type="button" className="ma-terminal-picker__item" autoFocus={index === 0}
                onClick={() => onSelect(choice.id)}>
                <TerminalIcon icon={choice.icon} />
                <span>{choice.name}</span>
              </button>
              {choice.kind === 'tool' && accountPicker(choice.command)}
              <ChevronRight size={14} aria-hidden />
            </div>
          ))}
          {!loading && !error && !choices.length && <button type="button" className="ma-terminal-picker__item" onClick={onManage}>添加终端入口</button>}
          {error && <span role="alert">{error}</span>}
          {(loadError || accountError) && <span role="alert">{loadError || accountError}</span>}
        </div>
      </section>
      <Dialog open={!!target} title="切换账号" confirmLabel={switching ? '切换中…' : '确认切换'}
        confirmDisabled={switching || !target || accounts?.busyByTool?.[target.tool] !== false}
        onCancel={() => { if (!switching) setTarget(undefined); }} onConfirm={confirmSwitch}>
        <p>确定将 {target?.tool === 'codex' ? 'Codex' : 'Claude'} 的本机登录账号切换为「{target?.label}」吗？</p>
        {target && accounts?.busyByTool?.[target.tool] !== false && <p>无法确认程序已退出，请关闭相关程序后重试。</p>}
      </Dialog>
    </div>
  );
}

function renderStatusIcon(key: string): ReactNode {
  switch (key) {
    case 'wip':
      return <Layers size={12} />;
    case 'quota':
    case 'accounts':
    case 'providers':
    case 'today':
    case 'usage':
      return <Plug size={12} />;
    case 'tasks':
      return <Activity size={12} />;
    case 'weixin':
      return <MessageCircle size={12} />;
    default:
      return <Activity size={12} />;
  }
}

function statusFieldHint(key: string): string | undefined {
  switch (key) {
    case 'wip':
      return '点击跳转到任务清单窗口';
    case 'quota':
      return '点击查看余量';
    case 'accounts':
      return '点击定位到账号管理';
    case 'providers':
      return '点击定位到供应商列表';
    case 'today':
    case 'usage':
      return '点击查看用量看板';
    case 'tasks':
      return '点击跳转到会话窗口';
    case 'weixin':
      return '点击跳转到微信窗口';
    default:
      return undefined;
  }
}

export interface AppShellProps {
  history: ReturnType<typeof useRecentHistory>;
  resuming: boolean;
  onResumeTool: (item: ToolConversation) => void;
  activeSessionId?: string;
  onOpenSession: (id: string) => void;
  selected: NavId | null;
  collapsed: boolean;
  statusFields: readonly StatusField[];
  /** 当前工作目录下正在运行的下发任务数，替换状态栏 WIP 占位符。 */
  wip: number;
  connected: boolean;
  /** Ctrl+W 窗口操作前缀处于等待按键状态时在状态栏微提示。 */
  ctrlWActive?: boolean;
  /** 当前会话的运行状态符号，用于在「会话」导航项右侧展示实时状态。 */
  sessionStatus?: StatusKind;
  sessionSpinning?: boolean;
  layoutMode?: WorkspaceLayoutMode;
  onLayoutModeChange?: (mode: WorkspaceLayoutMode) => void;
  onSettings?: () => void;
  onStatusClick?: (key: string) => void;
  onSelect: (id: NavId) => void;
  children: ReactNode;
}

function recentTime(updatedAt: number): string {
  const date = new Date(updatedAt);
  return date.toDateString() === new Date().toDateString()
    ? date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false })
    : date.toLocaleDateString('zh-CN', { month: 'numeric', day: 'numeric' });
}

function levelClass(level: string): string {
  switch (level) {
    case 'ok':
    case 'warn':
    case 'err':
    case 'accent':
    case 'dim':
      return ` ma-shell__status-value--${level}`;
    default:
      return '';
  }
}

export function AppShell({
  history,
  resuming,
  onResumeTool,
  activeSessionId,
  onOpenSession,
  selected,
  collapsed,
  statusFields,
  wip,
  connected,
  ctrlWActive = false,
  sessionStatus,
  sessionSpinning = false,
  layoutMode,
  onLayoutModeChange,
  onSettings,
  onStatusClick,
  onSelect,
  children,
}: AppShellProps) {
  const { source, setSource, items: conversations } = history;
  const resolvedFields: StatusField[] = (() => {
    const wipLevel = wip > 0 ? 'accent' : 'dim';
    let hasWip = false;
    const mapped = statusFields.map((field) => {
      if (field.key === 'wip') {
        hasWip = true;
        return {
          ...field,
          label: field.label || 'WIP',
          value: String(wip),
          level: field.level !== '' && wip > 0 ? field.level : wipLevel,
        };
      }
      return field;
    });
    if (!hasWip) {
      return [{ key: 'wip', label: 'WIP', value: String(wip), level: wipLevel }, ...mapped];
    }
    return mapped;
  })();

  const renderItem = (item: NavItem) => {
    const isSelected = selected === item.id;
    const showSessionIndicator = item.id === 'session' && sessionStatus !== undefined;
    const showWipBadge = item.id === 'slices' && wip > 0;
    const title =
      item.group === 'workspace'
        ? `新建${item.name}窗口`
        : item.id === 'design'
          ? '本地设计稿'
          : collapsed
            ? item.name
            : undefined;

    return (
      <button
        key={item.id}
        type="button"
        className={[
          'ma-shell__nav-item',
          isSelected ? 'ma-shell__nav-item--selected' : '',
          item.id === 'automation' ? 'ma-shell__nav-item--schedule' : '',
        ]
          .filter(Boolean)
          .join(' ')}
        aria-label={item.name}
        aria-haspopup={item.id === 'terminal' ? 'dialog' : undefined}
        title={title}
        aria-current={isSelected ? 'page' : undefined}
        onClick={() => onSelect(item.id)}
      >
        <span className="ma-shell__nav-icon" aria-hidden="true">
          {renderNavIcon(item.id)}
        </span>
        {!collapsed && <span className="ma-shell__nav-label">{item.name}</span>}
        {!collapsed && item.id === 'terminal' && <ChevronRight size={14} aria-hidden="true" />}
        {!collapsed && showSessionIndicator && sessionStatus && (
          <span className="ma-shell__nav-end">
            <StatusGlyph status={sessionStatus} spinning={sessionSpinning} />
          </span>
        )}
        {!collapsed && showWipBadge && (
          <span className="ma-shell__nav-badge" aria-label={`运行中 ${wip}`}>
            {wip}
          </span>
        )}
      </button>
    );
  };

  return (
    <div className="ma-shell">
      <div className="ma-shell__body">
        <nav
          className={['ma-shell__nav', collapsed ? 'ma-shell__nav--collapsed' : '']
            .filter(Boolean)
            .join(' ')}
          aria-label="主导航"
        >
          <div className="ma-shell__nav-scroll">
            <div className="ma-shell__nav-group">{WORKSPACE_ITEMS.map(renderItem)}</div>

            <div className="ma-shell__nav-divider" role="separator" />
            <div className="ma-shell__nav-group">{VIEW_ITEMS.map(renderItem)}</div>

            <div className="ma-shell__nav-divider" role="separator" />
            <div className="ma-shell__nav-group">{GENERAL_ITEMS.map(renderItem)}</div>
            {!collapsed && (
              <section className="ma-shell__recent" aria-label="最近对话">
                <div className="ma-shell__nav-divider" />
                <div className="ma-shell__group-label ma-shell__recent-head">
                  <strong>最近对话</strong>
                  <select aria-label="对话来源" value={source} onChange={(event) => setSource(event.target.value)}>
                    <option value="">全部</option>
                    {history.sources.map((entry) => <option key={entry.id} value={entry.id}>{entry.name}</option>)}
                  </select>
                  <button type="button" title="刷新最近对话" aria-label="刷新最近对话" disabled={history.busy} onClick={history.refresh}>
                    <RefreshCw size={13} />
                  </button>
                </div>
                <div key={history.key} className="ma-shell__recent-list"
                  onScroll={({ currentTarget }) => {
                    // 距底部约两行时预取，给下一页留出加载时间。
                    if (history.hasMore && !history.busy && currentTarget.scrollHeight - currentTarget.clientHeight - currentTarget.scrollTop < 110) {
                      history.more();
                    }
                  }}>
                  {history.error && <span className="ma-shell__recent-note" title={history.error}>部分历史读取失败</span>}
                  {!history.error && !history.busy && conversations.length === 0 && (
                    <span className="ma-shell__recent-note">暂无对话</span>
                  )}
                  {conversations.map((item) => {
                    const tool = item.presetId === 'session' ? null : item.presetId;
                    const entry = history.sources.find((option) => option.id === item.presetId);
                    const label = entry?.name ?? item.presetId;
                    const active = !tool && item.id === activeSessionId;
                    const title = item.title.trim() && item.title !== item.id
                      ? item.title : `会话 · ${new Date(item.updatedAt).toLocaleString()}`;
                    return (
                      <button type="button" key={`${item.presetId}:${item.id}`}
                        disabled={!!tool && resuming}
                        className={`ma-shell__nav-item${active ? ' ma-shell__nav-item--selected' : ''}`}
                        aria-current={active ? 'page' : undefined}
                        title={`${title}\n${label} · ${new Date(item.updatedAt).toLocaleString()}`}
                        onClick={() => item.presetId === 'session' ? onOpenSession(item.id) : onResumeTool(item)}>
                        <span className="ma-shell__nav-label">{title}</span>
                        <span className="ma-shell__recent-meta">
                          <span className="ma-shell__recent-source">
                            {item.presetId === 'session' ? <AgentMark size={16} /> : <TerminalIcon icon={entry?.icon ?? 'terminal'} />}
                            {label}
                          </span>
                          <span>{recentTime(item.updatedAt)}</span>
                        </span>
                      </button>
                    );
                  })}
                  {history.busy ? (
                    <span className="ma-shell__recent-note" role="status">加载中…</span>
                  ) : history.hasMore && (
                    <button type="button" className="ma-shell__recent-more" onClick={history.more}>加载更多</button>
                  )}
                </div>
              </section>
            )}
          </div>

          <div className="ma-shell__nav-footer">
            <button
              type="button"
              className="ma-shell__quick-btn"
              aria-label="设置"
              title="设置"
              onClick={onSettings}
            >
              <span className="ma-shell__quick-icon" aria-hidden="true">
                <Settings size={15} />
              </span>
              {!collapsed && <span className="ma-shell__quick-label">设置</span>}
            </button>
          </div>
        </nav>

        <main className="ma-shell__center">{children}</main>
      </div>

      <footer className="ma-shell__status" role="status">
        {!connected && (
          <Tag variant="err" icon={<XCircle size={12} />}>
            服务已断开
          </Tag>
        )}
        <div className="ma-shell__status-items">
          {resolvedFields.map((field) => {
            const hint = statusFieldHint(field.key);
            const parts = field.parts;
            if (parts && parts.length > 0 && onStatusClick) {
              return (
                <span key={field.key} className="ma-shell__status-field ma-shell__status-field--composite">
                  <button
                    type="button"
                    className="ma-shell__status-trigger"
                    title={hint}
                    onClick={() => onStatusClick(field.key)}
                  >
                    <span className="ma-shell__status-icon" aria-hidden="true">
                      {renderStatusIcon(field.key)}
                    </span>
                    <span className="ma-shell__status-label">{field.label}</span>
                  </button>
                  <span className="ma-shell__status-parts">
                    {parts.map((part, idx) => (
                      <span key={part.key} className="ma-shell__status-part-wrap">
                        {idx > 0 && (
                          <span className="ma-shell__status-sep" aria-hidden="true">
                            /
                          </span>
                        )}
                        <button
                          type="button"
                          className="ma-shell__status-part"
                          title={statusFieldHint(part.key) ?? part.label}
                          onClick={() => onStatusClick(part.key)}
                        >
                          <span className={`ma-shell__status-value${levelClass(field.level)}`}>
                            {part.value === '' ? '—' : part.value}
                          </span>
                        </button>
                      </span>
                    ))}
                  </span>
                </span>
              );
            }

            const clickable = Boolean(onStatusClick && hint);
            const content = (
              <>
                <span className="ma-shell__status-icon" aria-hidden="true">
                  {renderStatusIcon(field.key)}
                </span>
                <span className="ma-shell__status-label">{field.label}</span>
                <span className={`ma-shell__status-value${levelClass(field.level)}`}>
                  {field.value === '' ? '—' : field.value}
                </span>
              </>
            );
            if (clickable) {
              return (
                <button
                  key={field.key}
                  type="button"
                  className="ma-shell__status-field ma-shell__status-field--clickable"
                  title={hint}
                  onClick={() => onStatusClick?.(field.key)}
                >
                  {content}
                </button>
              );
            }
            return (
              <span key={field.key} className="ma-shell__status-field">
                {content}
              </span>
            );
          })}
        </div>
        <div className="ma-shell__status-right">
          {ctrlWActive && (
            <span className="ma-shell__status-prefix" aria-live="polite">
              Ctrl+W …
            </span>
          )}
          {layoutMode && onLayoutModeChange && (
            <div className="ma-shell__mode-switch" role="group" aria-label="工作区布局模式">
              <button
                type="button"
                className={layoutMode === 'dock' ? 'ma-shell__mode-btn is-active' : 'ma-shell__mode-btn'}
                aria-pressed={layoutMode === 'dock'}
                title="Dock 模式（单格标签与自由停靠）"
                onClick={() => onLayoutModeChange('dock')}
              >
                <Dock size={12} aria-hidden="true" />
                <span>Dock</span>
              </button>
              <button
                type="button"
                className={layoutMode === 'quad' ? 'ma-shell__mode-btn is-active' : 'ma-shell__mode-btn'}
                aria-pressed={layoutMode === 'quad'}
                title="4 格模式（固定 2×2 四分屏，Ctrl+W 4）"
                onClick={() => onLayoutModeChange('quad')}
              >
                <Grid2x2 size={12} aria-hidden="true" />
                <span>4格</span>
              </button>
            </div>
          )}
        </div>
      </footer>
    </div>
  );
}
