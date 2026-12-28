import { Fragment, useEffect, useMemo, useRef, useState } from 'react';
import { Command, Input, Keycap, ListRow, Search, X } from '../components';
import './layout.css';

export type CommandId =
  | 'pick-main-agent'
  | 'switch-workspace'
  | 'switch-skin'
  | 'toggle-nav'
  | 'open-logs'
  | 'new-logs'
  | 'open-slices'
  | 'open-archive'
  | 'open-replay'
  | 'open-designs'
  | 'open-providers'
  | 'open-settings'
  | 'restore-terminals'
  | 'open-session'
  | 'win-focus-left'
  | 'win-focus-down'
  | 'win-focus-up'
  | 'win-focus-right'
  | 'win-focus-next'
  | 'win-dock-center'
  | 'win-dock-bottom'
  | 'win-dock-right'
  | 'win-toggle-float'
  | 'win-toggle-maximize'
  | 'win-split-vertical'
  | 'win-split-horizontal'
  | 'win-split-four'
  | 'win-resize-taller'
  | 'win-resize-shorter'
  | 'win-resize-wider'
  | 'win-resize-narrower'
  | 'win-close'
  | 'win-new-desktop'
  | 'win-reset-layout'
  | 'gallery'
  | 'help';

export interface PaletteCommand {
  id: CommandId;
  name: string;
  /** 无对应快捷键时为空串，列表右侧不显示键帽。 */
  shortcut: string;
  /** 命令分组标签（用于清晰分组浏览）。 */
  group?: string;
}

export const PALETTE_COMMANDS: readonly PaletteCommand[] = [
  { id: 'pick-main-agent', name: '选择主Agent 开工', shortcut: '', group: '工作区与外观' },
  { id: 'switch-workspace', name: '切换工作目录', shortcut: 'Ctrl+O', group: '工作区与外观' },
  { id: 'switch-skin', name: '切换皮肤（夜航 / 纸白 / 青瓷）', shortcut: '', group: '工作区与外观' },
  { id: 'toggle-nav', name: '收起或展开导航', shortcut: 'Ctrl+B', group: '工作区与外观' },
  { id: 'restore-terminals', name: '恢复已有终端窗口', shortcut: '', group: '视图导航' },
  { id: 'open-session', name: '切换到会话窗口', shortcut: '', group: '视图导航' },
  { id: 'open-slices', name: '切换到任务清单窗口', shortcut: '', group: '视图导航' },
  { id: 'open-archive', name: '切换到任务档案窗口', shortcut: '', group: '视图导航' },
  { id: 'open-replay', name: '打开选型模拟窗口', shortcut: '', group: '视图导航' },
  { id: 'open-designs', name: '打开本地设计稿', shortcut: '', group: '视图导航' },
  { id: 'open-providers', name: '打开渠道中心', shortcut: '', group: '视图导航' },
  { id: 'open-logs', name: '切换日志窗口', shortcut: '', group: '视图导航' },
  { id: 'new-logs', name: '新建日志窗口', shortcut: '', group: '视图导航' },
  { id: 'win-focus-next', name: '窗口：循环切换焦点', shortcut: 'Tab', group: '窗口布局' },
  { id: 'win-focus-left', name: '窗口：焦点移到左侧窗口', shortcut: 'Ctrl+W h', group: '窗口布局' },
  { id: 'win-focus-down', name: '窗口：焦点移到下方窗口', shortcut: 'Ctrl+W j', group: '窗口布局' },
  { id: 'win-focus-up', name: '窗口：焦点移到上方窗口', shortcut: 'Ctrl+W k', group: '窗口布局' },
  { id: 'win-focus-right', name: '窗口：焦点移到右侧窗口', shortcut: 'Ctrl+W l', group: '窗口布局' },
  { id: 'win-dock-center', name: '窗口：停靠到中央停靠区', shortcut: 'Ctrl+W K', group: '窗口布局' },
  { id: 'win-dock-bottom', name: '窗口：停靠到下停靠区', shortcut: 'Ctrl+W J', group: '窗口布局' },
  { id: 'win-dock-right', name: '窗口：停靠到右停靠区', shortcut: 'Ctrl+W L', group: '窗口布局' },
  { id: 'win-toggle-float', name: '窗口：浮动与停靠互相切换', shortcut: 'Ctrl+W f', group: '窗口布局' },
  { id: 'win-toggle-maximize', name: '窗口：最大化或还原', shortcut: 'Ctrl+W z', group: '窗口布局' },
  { id: 'win-split-vertical', name: '窗口：上下分割', shortcut: 'Ctrl+W s', group: '窗口布局' },
  { id: 'win-split-four', name: '窗口：切换 Dock / 4 格模式', shortcut: 'Ctrl+W 4', group: '窗口布局' },
  { id: 'win-split-horizontal', name: '窗口：左右分割', shortcut: 'Ctrl+W v', group: '窗口布局' },
  { id: 'win-resize-taller', name: '窗口：增加高度', shortcut: 'Ctrl+W +', group: '窗口布局' },
  { id: 'win-resize-shorter', name: '窗口：减小高度', shortcut: 'Ctrl+W -', group: '窗口布局' },
  { id: 'win-resize-wider', name: '窗口：增加宽度', shortcut: 'Ctrl+W >', group: '窗口布局' },
  { id: 'win-resize-narrower', name: '窗口：减小宽度', shortcut: 'Ctrl+W <', group: '窗口布局' },
  { id: 'win-close', name: '窗口：关闭当前窗口', shortcut: 'Ctrl+W x', group: '窗口布局' },
  { id: 'win-new-desktop', name: '窗口：在新桌面窗口中打开当前工作目录', shortcut: 'Ctrl+W n', group: '窗口布局' },
  { id: 'win-reset-layout', name: '窗口：重置当前目录默认布局', shortcut: '', group: '窗口布局' },
  { id: 'open-settings', name: '设置', shortcut: '', group: '系统' },
  { id: 'gallery', name: '组件样例', shortcut: '', group: '系统' },
  { id: 'help', name: '帮助', shortcut: '?', group: '系统' },
];

export interface CommandPaletteProps {
  canSplitFour: boolean;
  open: boolean;
  onExecute: (id: CommandId) => void;
  onClose: () => void;
}

interface ScoredCommand {
  command: PaletteCommand;
  score: number;
  order: number;
}

function normalize(text: string): string[] {
  return [...text.toLowerCase()].filter((ch) => ch.trim() !== '');
}

function isSubsequence(haystack: string[], needle: string[]): boolean {
  let i = 0;
  for (const ch of haystack) {
    if (ch === needle[i]) {
      i += 1;
      if (i === needle.length) {
        return true;
      }
    }
  }
  return false;
}

/** 命中优先于子序列匹配，命中时名称越短越靠前。 */
function matchCommand(query: string[], command: PaletteCommand, order: number): ScoredCommand | null {
  if (query.length === 0) {
    return { command, score: 0, order };
  }
  const name = normalize(command.name);
  const joined = normalize(`${command.name} ${command.shortcut}`);
  if (name.join('').includes(query.join(''))) {
    return { command, score: 300 - name.length, order };
  }
  if (isSubsequence(name, query)) {
    return { command, score: 200 - name.length, order };
  }
  if (isSubsequence(joined, query)) {
    return { command, score: 100 - joined.length, order };
  }
  return null;
}

export function CommandPalette({ open, canSplitFour, onExecute, onClose }: CommandPaletteProps) {
  const [query, setQuery] = useState('');
  const [selected, setSelected] = useState(0);
  const rootRef = useRef<HTMLDivElement | null>(null);

  const filtered = useMemo(() => {
    const q = normalize(query);
    const hits: ScoredCommand[] = [];
    PALETTE_COMMANDS.forEach((command, order) => {
      if ((command.id === 'win-split-vertical' || command.id === 'win-split-horizontal') && !canSplitFour) return;
      const scored = matchCommand(q, command, order);
      if (scored) {
        hits.push(scored);
      }
    });
    hits.sort((a, b) => (b.score !== a.score ? b.score - a.score : a.order - b.order));
    return hits.map((hit) => hit.command);
  }, [query, canSplitFour]);

  useEffect(() => {
    if (open) {
      setQuery('');
      setSelected(0);
      rootRef.current?.querySelector('input')?.focus();
    }
  }, [open]);

  useEffect(() => {
    setSelected((prev) => (filtered.length === 0 ? 0 : Math.min(prev, filtered.length - 1)));
  }, [filtered.length]);

  if (!open) {
    return null;
  }

  const execute = (id: CommandId) => {
    onExecute(id);
    onClose();
  };

  const showGroups = query.trim() === '';

  return (
    <div
      className="ma-scrim"
      role="presentation"
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          onClose();
        }
      }}
    >
      <div className="ma-overlay" role="dialog" aria-modal aria-label="命令面板" ref={rootRef}>
        <header className="ma-overlay__header">
          <span className="ma-overlay__title-wrap">
            <Command size={15} className="ma-overlay__title-icon" />
            <h3 className="ma-overlay__title">命令面板</h3>
          </span>
          <button type="button" className="ma-overlay__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-overlay__body">
          <Input
            icon={<Search size={15} />}
            value={query}
            placeholder="搜索操作或快捷键…"
            aria-label="搜索命令"
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'ArrowDown') {
                event.preventDefault();
                setSelected((prev) => Math.min(prev + 1, Math.max(0, filtered.length - 1)));
              } else if (event.key === 'ArrowUp') {
                event.preventDefault();
                setSelected((prev) => Math.max(prev - 1, 0));
              } else if (event.key === 'Enter') {
                event.preventDefault();
                const command = filtered[selected];
                if (command) {
                  execute(command.id);
                }
              } else if (event.key === 'Escape') {
                event.preventDefault();
                onClose();
              }
            }}
          />

          <div className="ma-overlay__list" role="listbox" aria-label="命令列表">
            {filtered.length === 0 ? (
              <div className="ma-overlay__empty">（无匹配操作）</div>
            ) : (
              filtered.map((command, idx) => {
                const prevGroup = idx > 0 ? filtered[idx - 1]?.group : undefined;
                const renderGroupHeader = showGroups && command.group && command.group !== prevGroup;
                return (
                  <Fragment key={command.id}>
                    {renderGroupHeader && (
                      <div className="ma-overlay__group">{command.group}</div>
                    )}
                    <ListRow
                      name={command.name}
                      extra={command.shortcut ? <Keycap>{command.shortcut}</Keycap> : undefined}
                      selected={idx === selected}
                      onClick={() => execute(command.id)}
                    />
                  </Fragment>
                );
              })
            )}
          </div>
        </div>

        <footer className="ma-overlay__hint">
          <span className="ma-overlay__hint-item">
            <Keycap>↑↓</Keycap> 选择
          </span>
          <span className="ma-overlay__hint-item">
            <Keycap>Enter</Keycap> 执行
          </span>
          <span className="ma-overlay__hint-item">
            <Keycap>Esc</Keycap> 关闭
          </span>
        </footer>
      </div>
    </div>
  );
}
