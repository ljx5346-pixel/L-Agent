import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { sessionAttachmentUrl } from '../../../api/client';
import {
  type ApprovalDecision,
  type QuestionRequest,
} from '../../../api/types';
import {
  AgentMark,
  ApprovalCard,
  Button,
  Check,
  ChevronDown,
  Copy,
  Cpu,
  ExternalLink,
  HelpCircle,
  Info,
  Input,
  Loader2,
  MessageSquare,
  Tag,
  XCircle,
  AlertTriangle,
} from '../../../components';
import {
  type AssistantChatItem,
  type ChatFlowState,
  type ChatItem,
  type NoteChatItem,
  type SessionAttachment,
} from '../model';
import type { LightboxImage } from '../primitives';
import { ImagePreview, ImageLightbox } from '../primitives';
import { FileCard, MessageImages, type SessionAttachmentView } from '../attachments';
import { AssistantMarkdown } from './AssistantMarkdown';
import { TurnProcessGroup, type TurnDetailMode } from './TurnProcessGroup';
import './ChatFlow.css';

export interface ChatFlowProps {
  /** 对话流投影；负责展示消息、过程组、审批与提问。 */
  flow: ChatFlowState;
  /** 当前会话 ID，用于拼装附件图片预览地址。 */
  sessionId?: string;
  /** 过程组展示模式：精简摘要卡或详细步骤。 */
  detailMode?: TurnDetailMode;
  /** 一键复制助手消息内容；不传时使用内置剪贴板实现。 */
  onCopyAssistant?: (text: string) => void;
  /** 按事件序号分叉会话。 */
  onFork?: (seq: number) => void;
  /** 按事件序号跳转轨迹视图定位。 */
  onInspect?: (seq: number) => void;
  /** 打开图片预览灯箱；不传时由 ChatFlow 内置 Lightbox 承接。 */
  onPreviewImages?: (images: LightboxImage[], initialIndex: number) => void;
  /** 审批裁决回调。 */
  onApprovalDecision?: (requestId: string, decision: ApprovalDecision) => void;
  /** 回答内嵌提问。 */
  onAnswerQuestion?: (requestId: string, answer: string) => void;
  /** 空会话时点击欢迎提示中的快捷动作。 */
  onQuickPrompt?: (prompt: string) => void;
  className?: string;
}

async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // WebView2 局部权限受限时回退到选区复制
    }
  }
  if (typeof document === 'undefined') {
    return false;
  }
  const el = document.createElement('textarea');
  el.value = text;
  el.setAttribute('readonly', 'true');
  el.style.position = 'fixed';
  el.style.opacity = '0';
  el.style.pointerEvents = 'none';
  document.body.appendChild(el);
  el.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } finally {
    document.body.removeChild(el);
  }
  return ok;
}

function toView(attachment: SessionAttachment, sessionId: string): SessionAttachmentView {
  return {
    id: attachment.id,
    name: attachment.name,
    mimeType: attachment.mediaType,
    size: attachment.size,
    url: sessionId !== '' ? sessionAttachmentUrl(sessionId, attachment.id) : '',
  };
}

interface AttachmentListProps {
  attachments: readonly SessionAttachment[];
  sessionId: string;
  /** 外部图片预览回调；不传时复用 MessageImages 内置的 Lightbox。 */
  onPreviewImages?: (images: LightboxImage[], initialIndex: number) => void;
}

function AttachmentList({ attachments, sessionId, onPreviewImages }: AttachmentListProps) {
  const views = useMemo<SessionAttachmentView[]>(
    () => attachments.map((attachment) => toView(attachment, sessionId)),
    [attachments, sessionId],
  );
  if (views.length === 0) {
    return null;
  }
  if (onPreviewImages === undefined) {
    return <MessageImages attachments={views} />;
  }
  const images = views.filter((item) => item.mimeType.startsWith('image/'));
  const files = views.filter((item) => !item.mimeType.startsWith('image/'));
  const lightboxImages = images.map((item) => ({ src: item.url, name: item.name }));
  return (
    <div className="session-message-attachments">
      {images.length > 0 && (
        <div className="session-message-images">
          {images.map((item, index) => (
            <ImagePreview
              key={item.id}
              src={item.url}
              alt={item.name}
              onPreview={() => onPreviewImages(lightboxImages, index)}
            />
          ))}
        </div>
      )}
      {files.map((item) => (
        <FileCard key={item.id} name={item.name} bytes={item.size} />
      ))}
    </div>
  );
}

interface EmptyHeroProps {
  onQuickPrompt?: (prompt: string) => void;
}

const QUICK_PROMPTS = [
  '总结一下当前项目的结构与关键入口',
  '帮我定位并修复一个最近出现的问题',
  '查看最近的改动并给出后续建议',
] as const;

function EmptyHero({ onQuickPrompt }: EmptyHeroProps) {
  return (
    <div className="ma-chat__hero" role="status">
      <div className="ma-chat__hero-mark">
        <AgentMark size={40} />
      </div>
      <h2 className="ma-chat__hero-title">开始新的对话</h2>
      <div className="ma-chat__hero-prompts">
        {QUICK_PROMPTS.map((prompt) => (
          <button
            key={prompt}
            type="button"
            className="ma-chat__hero-prompt"
            onClick={() => onQuickPrompt?.(prompt)}
          >
            {prompt}
          </button>
        ))}
      </div>
    </div>
  );
}

interface MessageIconActionsProps {
  text: string;
  /** 分叉事件序号；为空时隐藏分叉按钮。 */
  forkSeq?: number;
  /** 轨迹定位事件序号；为空时隐藏定位按钮。 */
  inspectSeq?: number;
  onCopy?: (text: string) => void;
  onFork?: (seq: number) => void;
  onInspect?: (seq: number) => void;
  className?: string;
  /** 操作条末尾的附加内容。 */
  extra?: ReactNode;
}

/** 消息操作：桌面端悬停或键盘焦点进入时显示，无悬停设备始终显示。 */
function MessageIconActions({
  text,
  forkSeq,
  inspectSeq,
  onCopy,
  onFork,
  onInspect,
  className,
  extra,
}: MessageIconActionsProps) {
  const [copied, setCopied] = useState(false);
  const [menuOpen, setMenuOpen] = useState(false);
  const menuRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    if (!copied) {
      return;
    }
    const timer = window.setTimeout(() => setCopied(false), 1600);
    return () => window.clearTimeout(timer);
  }, [copied]);

  useEffect(() => {
    if (!menuOpen) {
      return;
    }
    const onPointerDown = (event: PointerEvent) => {
      if (menuRef.current !== null && !menuRef.current.contains(event.target as Node)) {
        setMenuOpen(false);
      }
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        setMenuOpen(false);
      }
    };
    document.addEventListener('pointerdown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('pointerdown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [menuOpen]);

  const handleCopy = () => {
    if (onCopy) {
      onCopy(text);
      setCopied(true);
      return;
    }
    void copyTextToClipboard(text).then((ok) => {
      if (ok) {
        setCopied(true);
      }
    });
  };

  const copyButton = (
      <button
        type="button"
        className="ma-chat__action"
        title={copied ? '已复制' : '复制'}
        aria-label={copied ? '已复制' : '复制'}
        onClick={handleCopy}
      >
        {copied ? <Check size={14} /> : <Copy size={14} />}
        <span>{copied ? '已复制' : '复制'}</span>
      </button>
  );
  const forkButton = forkSeq !== undefined && forkSeq > 0 ? (
        <button
          type="button"
          className="ma-chat__action"
          title="按此消息序号分叉"
          aria-label="按此消息序号分叉"
          onClick={() => onFork?.(forkSeq)}
        >
          <ExternalLink size={14} />
          <span>分叉</span>
        </button>
  ) : null;
  const inspectButton = inspectSeq !== undefined && inspectSeq > 0 ? (
        <button
          type="button"
          className="ma-chat__action"
          title="跳转轨迹定位"
          aria-label="跳转轨迹定位"
          onClick={() => onInspect?.(inspectSeq)}
        >
          <Cpu size={14} />
          <span>轨迹</span>
        </button>
  ) : null;
  const hasMenu = forkButton !== null || inspectButton !== null;

  return (
    <div className={['ma-chat__actions', className].filter(Boolean).join(' ')}>
      {/* 桌面端靠悬停或焦点进入揭示；无悬停设备改走下面的常显菜单。 */}
      <div className="ma-chat__action-group">
        {copyButton}
        {forkButton}
        {inspectButton}
        {extra}
      </div>
      {extra && <div className="ma-chat__extra-touch">{extra}</div>}
      {hasMenu && (
        <div className="ma-chat__menu" ref={menuRef}>
          <button
            type="button"
            className="ma-chat__action ma-chat__action--menu"
            title="更多消息操作"
            aria-label="更多消息操作"
            aria-haspopup="menu"
            aria-expanded={menuOpen}
            onClick={() => setMenuOpen((prev) => !prev)}
          >
            <ChevronDown size={14} />
          </button>
          {menuOpen && (
            <div className="ma-chat__menu-list" role="menu" aria-label="更多消息操作">
              <button
                type="button"
                role="menuitem"
                className="ma-chat__menu-item"
                onClick={() => { setMenuOpen(false); handleCopy(); }}
              >
                {copied ? '已复制' : '复制'}
              </button>
              {forkButton !== null && (
                <button
                  type="button"
                  role="menuitem"
                  className="ma-chat__menu-item"
                  onClick={() => { setMenuOpen(false); if (forkSeq !== undefined) onFork?.(forkSeq); }}
                >
                  分叉
                </button>
              )}
              {inspectButton !== null && (
                <button
                  type="button"
                  role="menuitem"
                  className="ma-chat__menu-item"
                  onClick={() => { setMenuOpen(false); if (inspectSeq !== undefined) onInspect?.(inspectSeq); }}
                >
                  轨迹
                </button>
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

/** 运行中状态条只保留轻量处理中提示，不再常驻秒表。 */
function RunningStatus() {
  return (
    <div className="ma-chat__running" role="status">
      <Loader2 size={13} />
      <span className="ma-chat__running-text ma-chat__running-text--active">正在处理…</span>
    </div>
  );
}

interface QuestionCardProps {
  question: QuestionRequest;
  disabled?: boolean;
  onAnswer: (answer: string) => void;
}

function QuestionCard({ question, disabled = false, onAnswer }: QuestionCardProps) {
  const [text, setText] = useState('');
  const submit = () => {
    const answer = text.trim();
    if (answer !== '' && !disabled) {
      onAnswer(answer);
      setText('');
    }
  };
  return (
    <section className="ma-chat__question" aria-label={`提问：${question.question}`}>
      <header className="ma-chat__question-head">
        <span className="ma-chat__question-icon" aria-hidden="true">
          <HelpCircle size={15} />
        </span>
        <span className="ma-chat__question-title">需要你的回答</span>
        <Tag variant="accent">待回答</Tag>
      </header>
      <div className="ma-chat__question-text">{question.question}</div>
      {question.options.length > 0 && (
        <div className="ma-chat__question-options">
          {question.options.map((option, index) => (
            <Button
              key={option}
              variant="secondary"
              size="sm"
              disabled={disabled}
              onClick={() => onAnswer(option)}
            >
              {index + 1}. {option}
            </Button>
          ))}
        </div>
      )}
      <div className="ma-chat__question-input">
        <Input
          icon={<MessageSquare size={14} />}
          value={text}
          disabled={disabled}
          aria-label="输入回答"
          placeholder="填写回答后按 Enter 提交…"
          onChange={(event) => setText(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter') {
              event.preventDefault();
              event.stopPropagation();
              submit();
            }
          }}
        />
        <Button
          variant="primary"
          size="sm"
          icon={<Check size={14} />}
          disabled={disabled || text.trim() === ''}
          onClick={submit}
        >
          提交
        </Button>
      </div>
    </section>
  );
}

function RouteAnnotation({ item }: { item: AssistantChatItem }) {
  if (item.route === null) {
    return null;
  }
  const provider = item.route.providerName || item.route.displayName || item.route.provider;
  const label = [provider, item.route.model].filter((part) => part !== '').join(' · ');
  if (label === '') {
    return null;
  }
  return (
    <span className="ma-chat__route" title="模型 / 渠道来源" aria-label={`模型渠道来源：${label}`}>
      {label}
    </span>
  );
}

/** 单条回复的 Token 明细：默认折叠成摘要文字，点击后展开四项用量。 */
function UsageDetails({ usage }: { usage: NonNullable<AssistantChatItem['usage']> }) {
  return (
    <details className="ma-chat__usage">
      <summary title="查看本次回复的 Token 明细" aria-label="Token 明细"><Info size={13} aria-hidden="true" /></summary>
      <div className="ma-chat__usage-panel" role="status">
        <span>输入 {usage.inputTokens}</span>
        <span>输出 {usage.outputTokens}</span>
        <span>缓存读 {usage.cacheReadTokens}</span>
        <span>缓存写 {usage.cacheWriteTokens}</span>
      </div>
    </details>
  );
}

function renderNote(item: NoteChatItem) {
  return (
    <div key={item.id} className={`ma-chat__note ma-chat__note--${item.tone}`}>
      <span className="ma-chat__note-icon" aria-hidden="true">
        {item.tone === 'error' ? (
          <XCircle size={13} />
        ) : item.tone === 'warn' ? (
          <AlertTriangle size={13} />
        ) : (
          <Info size={13} />
        )}
      </span>
      <span>{item.text}</span>
    </div>
  );
}

/**
 * DSH 风格对话流：空会话欢迎引导、用户消息、过程组、助手消息、事件微提示、审批与提问卡片，
 * 末尾在轮次运行中渲染实时运行状态条。
 */
export function ChatFlow({
  flow,
  sessionId = '',
  detailMode = 'compact',
  onCopyAssistant,
  onFork,
  onInspect,
  onPreviewImages,
  onApprovalDecision,
  onAnswerQuestion,
  onQuickPrompt,
  className,
}: ChatFlowProps) {
  const [lightbox, setLightbox] = useState<{ images: LightboxImage[]; index: number } | null>(null);
  const hasExternalPreview = onPreviewImages !== undefined;

  const handlePreviewImages = (images: LightboxImage[], initialIndex: number) => {
    if (onPreviewImages) {
      onPreviewImages(images, initialIndex);
      return;
    }
    setLightbox({ images, index: initialIndex });
  };

  const hasContent = flow.items.length > 0 || flow.approvals.length > 0 || flow.questions.length > 0;
  const classes = ['ma-chat', className].filter(Boolean).join(' ');

  if (!hasContent) {
    return (
      <div className={classes}>
        <EmptyHero onQuickPrompt={onQuickPrompt} />
        {flow.turnActive && <RunningStatus />}
      </div>
    );
  }

  const tail = flow.items.at(-1);
  // 过程组头部已经在显示当前动作时，不再叠加一行“正在处理”。
  const processShowsProgress = flow.turnActive && tail?.type === 'process';
  // 同一轮回复只在首段署名；路由变化时重新署名。
  const headed = new Set<ChatItem>();
  let lastRoute: string | null = null;
  for (const item of flow.items) {
    if (item.type === 'user') {
      lastRoute = null;
    } else if (item.type === 'assistant') {
      const route: string = item.route === null ? lastRoute ?? '' : JSON.stringify(item.route);
      if (route !== lastRoute) headed.add(item);
      lastRoute = route;
    }
  }

  return (
    <div className={classes}>
      {flow.items.map((item: ChatItem) => {
        switch (item.type) {
          case 'user':
            return (
              <div
                key={item.id}
                data-prompt={item.id}
                tabIndex={-1}
                className="ma-chat__row ma-chat__row--user"
              >
                <div className="ma-chat__user-bubble">
                  {item.text !== '' && <div className="ma-chat__user-text">{item.text}</div>}
                  <AttachmentList
                    attachments={item.attachments}
                    sessionId={sessionId}
                    onPreviewImages={hasExternalPreview ? handlePreviewImages : undefined}
                  />
                </div>
                <MessageIconActions
                  text={item.text}
                  inspectSeq={item.seq}
                  onCopy={onCopyAssistant}
                  onInspect={onInspect}
                  className="ma-chat__actions--user"
                />
              </div>
            );
          case 'process':
            return (
              <div key={item.id} className="ma-chat__row ma-chat__row--process">
                <TurnProcessGroup
                  group={item.group}
                  active={flow.turnActive && flow.items.at(-1) === item}
                  detailMode={detailMode}
                  onPreviewImage={(src, alt) => handlePreviewImages([{ src, name: alt }], 0)}
                />
              </div>
            );
          case 'assistant':
            return (
              <div key={item.id} className="ma-chat__row ma-chat__row--assistant">
                {headed.has(item) && (
                  <div className="ma-chat__author">
                    <span className="ma-chat__author-mark" aria-hidden="true">
                      <AgentMark size={14} />
                    </span>
                    <span className="ma-chat__author-name">Assistant</span>
                    <RouteAnnotation item={item} />
                  </div>
                )}
                <div className="ma-chat__assistant-body">
                  <AssistantMarkdown
                    text={item.text}
                    onPreviewImage={(src, alt) => handlePreviewImages([{ src, name: alt }], 0)}
                  />
                </div>
                <MessageIconActions
                  text={item.text}
                  forkSeq={item.seq > 0 ? item.seq : undefined}
                  inspectSeq={item.seq}
                  onCopy={onCopyAssistant}
                  onFork={onFork}
                  onInspect={onInspect}
                  className="ma-chat__actions--assistant"
                  extra={item.usage !== null ? <UsageDetails usage={item.usage} /> : null}
                />
              </div>
            );
          case 'note':
            return renderNote(item);
          default:
            return null;
        }
      })}

      {flow.approvals.map((approval, index) => (
        <ApprovalCard
          key={approval.requestId}
          tool={approval.tool}
          slice={approval.slice}
          summary={approval.summary}
          command={approval.command}
          focused={index === 0}
          enableHotkeys={index === 0}
          onDecision={(decision) => onApprovalDecision?.(approval.requestId, decision)}
        />
      ))}

      {flow.questions.map((question) => (
        <QuestionCard
          key={question.requestId}
          question={question}
          onAnswer={(answer) => onAnswerQuestion?.(question.requestId, answer)}
        />
      ))}

      {flow.turnActive && !processShowsProgress && <RunningStatus />}

      {lightbox !== null && (
        <ImageLightbox
          images={lightbox.images}
          initialIndex={lightbox.index}
          onClose={() => setLightbox(null)}
        />
      )}
    </div>
  );
}
