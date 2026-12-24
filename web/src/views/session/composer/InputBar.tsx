import {
  useCallback,
  useEffect,
  useRef,
  type ChangeEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  type RefObject,
} from 'react';
import { ChevronDown, Loader2, MessageSquare, Play, Plus, Square, Upload, Zap } from '../../../components';
import { describeDesignReference, type DesignReference } from '../../design/designReference';
import { AttachmentRail, type PendingAttachment } from '../attachments';
import { ContextMeter } from './ContextMeter';
import { useSuggestions } from './useSuggestions';
import './InputBar.css';

/** DSH 风格纵向输入卡片入参：草稿、附件、底部工具条与用量读数均由会话视图持有。 */
export interface InputBarProps {
  sessionId?: string;
  value: string;
  onChange: (value: string) => void;
  onSend: () => void;
  onCancel: () => void;
  running: boolean;
  canSupplement?: boolean;
  sending: boolean;
  disabled?: boolean;
  placeholder?: string;
  attachments: PendingAttachment[];
  onAddFiles: (files: File[]) => void;
  onRemoveAttachment: (id: string) => void;
  onPreviewAttachment: (index: number) => void;
  accessSlot?: ReactNode;
  modeLabel?: string;
  onNewSession?: () => void;
  tierLabel: string;
  tierDisabled?: boolean;
  onOpenTier?: () => void;
  /** 当前会话的思考强度标签；单独展示，不与模型胶囊拼在一起，未提供时不渲染。 */
  reasoningLabel?: string;
  /** 供 / 命令建议识别余量入口；未提供时该命令不再出现。 */
  onOpenBalances?: () => void;
  /** 供 / 命令建议识别用量入口；未提供时该命令不再出现。 */
  onOpenUsage?: () => void;
  inputTokens: number;
  outputTokens: number;
  contextWindow?: number;
  textareaRef?: RefObject<HTMLTextAreaElement | null>;
  /** 随草稿发送的设计稿引用（稿件、修订与最小元素定位），可逐条移除；失效引用会阻断发送。 */
  references?: DesignReference[];
  onRemoveReference?: (id: string) => void;
}

/**
 * DSH 风格输入区：始终纵向堆叠的卡片，依次为待发附件条、全宽多行自适应输入框与底部左右分栏工具条。
 */
export function InputBar(props: InputBarProps) {
  const {
    value,
    onChange,
    onSend,
    onCancel,
    running,
    canSupplement = false,
    sending,
    disabled = false,
    placeholder,
    attachments,
    onAddFiles,
    onRemoveAttachment,
    onPreviewAttachment,
    modeLabel,
    onNewSession,
    tierLabel,
    tierDisabled = false,
    onOpenTier,
    reasoningLabel,
    inputTokens,
    outputTokens,
    contextWindow = 0,
    textareaRef,
    references = [],
    onRemoveReference,
  } = props;
  const innerRef = useRef<HTMLTextAreaElement | null>(null);
  const suggestions = useSuggestions(innerRef, props);
  const inputFileRef = useRef<HTMLInputElement | null>(null);
  const hasInvalidReference = references.some((ref) => ref.invalidReason !== undefined);
  const canSend = !disabled && (!running || canSupplement) && !sending && !hasInvalidReference
    && (value.trim() !== '' || attachments.length > 0 || references.length > 0);

  const assignRef = useCallback(
    (node: HTMLTextAreaElement | null) => {
      innerRef.current = node;
      if (textareaRef !== undefined) {
        textareaRef.current = node;
      }
    },
    [textareaRef],
  );

  // 先复位再按 scrollHeight 撑开，并把高度限制在 56–240px 之间。
  useEffect(() => {
    const el = innerRef.current;
    if (el === null) {
      return;
    }
    el.style.height = 'auto';
    el.style.height = `${Math.min(240, Math.max(56, el.scrollHeight))}px`;
  }, [value]);

  const handlePick = (event: ChangeEvent<HTMLInputElement>) => {
    const picked = event.target.files === null ? [] : Array.from(event.target.files);
    // 清空选择值，使同一文件可以再次被选中并触发 change。
    event.target.value = '';
    if (picked.length > 0) {
      onAddFiles(picked);
    }
  };

  const handleKeyDown = (event: ReactKeyboardEvent<HTMLTextAreaElement>) => {
    if (suggestions.handleKey(event)) {
      event.preventDefault();
      return;
    }
    if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing) {
      event.preventDefault();
      if (canSend) {
        onSend();
      }
    }
  };

  return (
    <div className="ma-composer">
      <div className="ma-composer__card">
        {suggestions.menu}
        {attachments.length > 0 && (
          <div className="ma-composer__rail">
            <AttachmentRail attachments={attachments} onRemove={onRemoveAttachment} onPreview={onPreviewAttachment} />
          </div>
        )}
        {references.length > 0 && (
          <div className="ma-composer__refs" role="list" aria-label="设计稿引用">
            {references.map((ref) => (
              <div
                key={ref.id}
                role="listitem"
                className={`ma-composer__ref${ref.invalidReason !== undefined ? ' ma-composer__ref--invalid' : ''}`}
                data-design-ref={ref.designId}
                data-design-revision={ref.revision}
                title={ref.invalidReason ?? describeDesignReference(ref)}
              >
                <span className="ma-composer__ref-main">
                  <span className="ma-composer__ref-name">{describeDesignReference(ref)}</span>
                  {ref.invalidReason !== undefined && (
                    <span className="ma-composer__ref-warn">已失效，请重新选取：{ref.invalidReason}</span>
                  )}
                </span>
                {onRemoveReference && (
                  <button
                    type="button"
                    className="ma-composer__ref-remove"
                    aria-label={`移除设计稿引用 ${ref.designName}`}
                    title="移除引用"
                    onClick={() => onRemoveReference(ref.id)}
                  >
                    ×
                  </button>
                )}
              </div>
            ))}
          </div>
        )}
        <textarea
          ref={assignRef}
          className="ma-composer__input"
          rows={1}
          value={value}
          disabled={disabled}
          aria-label="消息输入框"
          placeholder={placeholder ?? '输入消息或指令…'}
          {...suggestions.attrs}
          onChange={(event) => {
            suggestions.update(event.currentTarget);
            onChange(event.target.value);
          }}
          onSelect={(event) => suggestions.update(event.currentTarget)}
          onKeyDown={handleKeyDown}
        />
        <div className="ma-composer__row">
          <div className="ma-composer__tools">
            <button
              type="button"
              className="ma-composer__add"
              title="上传图片或文件"
              aria-label="上传图片或文件"
              disabled={disabled || canSupplement}
              onClick={() => inputFileRef.current?.click()}
            >
              <Upload size={14} />
            </button>
            <input ref={inputFileRef} type="file" multiple hidden onChange={handlePick} />
            {props.accessSlot}
            {modeLabel !== undefined && (
              <span className="ma-composer__pill" title="当前会话模式">
                <MessageSquare size={12} />
                <span>{modeLabel}</span>
              </span>
            )}
            {!props.sessionId && (
              <button
                type="button"
                className="ma-composer__pill ma-composer__pill--btn"
                title="新建会话（Ctrl+N）"
                onClick={onNewSession}
              >
                <Plus size={12} />
                <span>新建会话</span>
              </button>
            )}
            <button
              type="button"
              className="ma-composer__pill ma-composer__pill--btn"
              disabled={tierDisabled}
              title="快捷切换模型（Ctrl+T）"
              onClick={onOpenTier}
            >
              <Zap size={12} />
              <span>{tierLabel}</span>
              <ChevronDown size={11} />
            </button>
            {reasoningLabel !== undefined && (
              <button
                type="button"
                className="ma-composer__pill ma-composer__pill--muted ma-composer__pill--btn"
                disabled={tierDisabled}
                title="当前思考强度，点击可在模型切换面板调整"
                onClick={onOpenTier}
              >
                <span>{reasoningLabel}</span>
              </button>
            )}
          </div>
          <div className="ma-composer__trailing">
            <ContextMeter inputTokens={inputTokens} outputTokens={outputTokens} contextWindow={contextWindow} />
            {running && (
              <button
                type="button"
                className="ma-composer__send ma-composer__send--stop"
                title="中断当前运行（Esc）"
                aria-label="中断"
                onClick={onCancel}
              >
                <Square size={13} />
              </button>
            )}
            {(!running || canSupplement) && (
              <button
                type="button"
                className="ma-composer__send"
                title={canSupplement ? 'Enter 补充指令 · 当前步骤结束后接收' : 'Enter 发送 · Shift+Enter 换行'}
                aria-label={canSupplement ? '补充指令' : '发送'}
                aria-busy={sending}
                disabled={!canSend}
                onClick={onSend}
              >
                {sending ? (
                  <Loader2 size={14} />
                ) : (
                  <Play size={14} />
                )}
              </button>
            )}
          </div>
        </div>
      </div>
    </div>
  );
}
