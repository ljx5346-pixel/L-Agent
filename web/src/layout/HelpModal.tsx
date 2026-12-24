import { useEffect, useRef } from 'react';
import { Key, Keycap, X } from '../components';
import './layout.css';

interface HelpBinding {
  keys: string[];
  desc: string;
}

const GLOBAL_BINDINGS: readonly HelpBinding[] = [
  { keys: ['Ctrl+P'], desc: '命令面板' },
  { keys: ['Ctrl+O'], desc: '切换工作目录' },
  { keys: ['Ctrl+B'], desc: '收起或展开导航' },
  { keys: ['Tab'], desc: '在窗口间循环焦点' },
  { keys: ['Ctrl+]'], desc: '终端窗口交还焦点' },
  { keys: ['Esc'], desc: '关闭最上层浮层、取消前缀或中断会话' },
  { keys: ['?'], desc: '帮助' },
];

const WINDOW_BINDINGS: readonly HelpBinding[] = [
  { keys: ['Ctrl+W', 'h/j/k/l'], desc: '焦点移到左、下、上、右侧窗口' },
  { keys: ['Ctrl+W', 'K/J/L'], desc: '当前窗口停靠到中、下、右停靠区' },
  { keys: ['Ctrl+W', 'f'], desc: '浮动与停靠互相切换' },
  { keys: ['Ctrl+W', '↑↓←→'], desc: '移动浮动窗口' },
  { keys: ['Ctrl+W', '+-<>'], desc: '调整窗口高度、宽度' },
  { keys: ['Ctrl+W', 'z'], desc: '最大化或还原当前窗口' },
  { keys: ['Ctrl+W', '4'], desc: '十字四等分' },
  { keys: ['Ctrl+W', 's/v'], desc: '上下分割、左右分割' },
  { keys: ['Ctrl+W', 'x'], desc: '关闭当前窗口' },
  { keys: ['Ctrl+W', 'n'], desc: '在新桌面窗口中打开当前工作目录' },
];

const SESSION_BINDINGS: readonly HelpBinding[] = [
  { keys: ['Ctrl+N'], desc: '新建会话（选择模式与档位）' },
  { keys: ['Ctrl+L'], desc: '切换会话' },
  { keys: ['Ctrl+T'], desc: '切换档位' },
  { keys: ['Ctrl+F'], desc: '按事件序号分叉' },
  { keys: ['Enter'], desc: '发送消息' },
  { keys: ['Shift+Enter'], desc: '输入区换行' },
  { keys: ['r'], desc: '展开或收起推理块' },
  { keys: ['Y', 'A', 'N'], desc: '允许 / 总是允许 / 拒绝挂起审批' },
];

export interface HelpModalProps {
  open: boolean;
  onClose: () => void;
}

function renderRows(bindings: readonly HelpBinding[]) {
  return bindings.map((binding) => (
    <div key={binding.desc} className="ma-help__row">
      <span className="ma-help__keys">
        {binding.keys.map((key) => (
          <Keycap key={key}>{key}</Keycap>
        ))}
      </span>
      <span className="ma-help__desc">{binding.desc}</span>
    </div>
  ));
}

export function HelpModal({ open, onClose }: HelpModalProps) {
  const closeRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (open) {
      closeRef.current?.focus();
    }
  }, [open]);

  if (!open) {
    return null;
  }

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
      <div className="ma-overlay ma-overlay--help" role="dialog" aria-modal aria-label="快捷键帮助">
        <header className="ma-overlay__header">
          <span className="ma-overlay__title-wrap">
            <Key size={15} className="ma-overlay__title-icon" />
            <h3 className="ma-overlay__title">帮助 · 快捷键</h3>
          </span>
          <button type="button" ref={closeRef} className="ma-overlay__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-overlay__body">
          <section className="ma-help__section">
            <div className="ma-help__section-title">全局</div>
            {renderRows(GLOBAL_BINDINGS)}
          </section>
          <section className="ma-help__section">
            <div className="ma-help__section-title">窗口操作（前缀 Ctrl+W）</div>
            {renderRows(WINDOW_BINDINGS)}
          </section>
          <section className="ma-help__section">
            <div className="ma-help__section-title">会话窗口</div>
            {renderRows(SESSION_BINDINGS)}
          </section>
        </div>

        <footer className="ma-overlay__hint">
          <span className="ma-overlay__hint-item">
            <Keycap>Esc</Keycap> 关闭
          </span>
        </footer>
      </div>
    </div>
  );
}
