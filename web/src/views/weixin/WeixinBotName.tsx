/**
 * 账号别名编辑：展示名（超长时悬停/聚焦显示完整名称）与别名修改弹窗。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/bot-alias.js。
 */
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { MAX_BOT_ALIAS_LENGTH, validateBotAlias, type WeixinBotIdentity } from '../../api/weixin';
import './WeixinAlias.css';

interface AliasDialogProps {
  bot: WeixinBotIdentity;
  onSave: (alias: string) => Promise<void>;
  onClose: () => void;
}

function AliasDialog({ bot, onSave, onClose }: AliasDialogProps) {
  const id = useId();
  const dialogRef = useRef<HTMLDialogElement | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);
  const savingRef = useRef(false);
  const [draft, setDraft] = useState(bot.alias ?? '');
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const previous = document.activeElement as HTMLElement | null;
    dialogRef.current?.showModal?.();
    inputRef.current?.focus?.();
    inputRef.current?.select?.();
    return () => {
      if (previous?.isConnected) {
        previous.focus?.();
      }
    };
  }, []);

  const close = () => {
    if (!savingRef.current) {
      onClose();
    }
  };

  const save = async (value: string) => {
    if (savingRef.current) {
      return;
    }
    setError(null);
    try {
      const alias = validateBotAlias(value);
      if (alias === (bot.alias ?? '')) {
        onClose();
        return;
      }
      savingRef.current = true;
      setSaving(true);
      await onSave(alias);
      onClose();
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : '别名保存失败，请重试。');
    } finally {
      savingRef.current = false;
      setSaving(false);
    }
  };

  const content = (
    <dialog
      ref={dialogRef}
      className="ma-weixin-alias__dialog"
      aria-labelledby={`${id}-title`}
      aria-busy={saving}
      onCancel={(event) => {
        event.preventDefault();
        close();
      }}
      onClick={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
    >
      <div className="ma-weixin-alias__header">
        <h3 id={`${id}-title`}>修改别名</h3>
        <button type="button" className="ma-weixin-alias__close" disabled={saving} aria-label="关闭修改别名" onClick={close}>
          ×
        </button>
      </div>
      <div className="ma-weixin-alias__original">
        <span>原名称</span>
        <span>{bot.originalName}</span>
      </div>
      <label className="ma-weixin-field" htmlFor={`${id}-input`}>
        <span>别名</span>
        <input
          id={`${id}-input`}
          ref={inputRef}
          value={draft}
          disabled={saving}
          maxLength={MAX_BOT_ALIAS_LENGTH}
          placeholder="例如：客服助手"
          aria-describedby={`${id}-help`}
          onChange={(event) => setDraft(event.target.value)}
          onKeyDown={(event) => {
            if (event.key === 'Enter' && !event.nativeEvent.isComposing) {
              event.preventDefault();
              void save(draft);
            }
          }}
        />
      </label>
      <p id={`${id}-help`} className="ma-weixin-alias__help">
        仅更改显示名称，留空则显示原名称。
      </p>
      {error && (
        <p className="ma-weixin-alias__error" role="alert">
          {error}
        </p>
      )}
      <div className="ma-weixin-alias__footer">
        <button
          type="button"
          className="ma-weixin-alias__restore"
          disabled={saving || !bot.alias}
          onClick={() => void save('')}
        >
          恢复原名称
        </button>
        <div className="ma-weixin-alias__actions">
          <button type="button" disabled={saving} onClick={close}>
            取消
          </button>
          <button type="button" className="ma-weixin-btn ma-weixin-btn--primary" disabled={saving} onClick={() => void save(draft)}>
            {saving ? '保存中…' : '保存'}
          </button>
        </div>
      </div>
    </dialog>
  );

  return document.body ? createPortal(content, document.body) : content;
}

interface TooltipProps {
  anchorRef: React.RefObject<HTMLElement | null>;
  id: string;
  name: string;
  onDismiss: () => void;
}

function BotNameTooltip({ anchorRef, id, name, onDismiss }: TooltipProps) {
  const tooltipRef = useRef<HTMLSpanElement | null>(null);
  const [position, setPosition] = useState<{ left: number; top: number } | null>(null);

  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    const tooltip = tooltipRef.current;
    if (!anchor || !tooltip) {
      return undefined;
    }
    const ownerDocument = anchor.ownerDocument;
    const view = ownerDocument.defaultView;
    const place = () => {
      const rect = anchor.getBoundingClientRect();
      const { width, height } = tooltip.getBoundingClientRect();
      const viewport = ownerDocument.documentElement;
      const margin = 8;
      const below = rect.bottom + 6;
      setPosition({
        left: Math.max(margin, Math.min(rect.left, viewport.clientWidth - width - margin)),
        top: Math.max(
          margin,
          Math.min(
            below + height <= viewport.clientHeight - margin ? below : rect.top - height - 6,
            viewport.clientHeight - height - margin,
          ),
        ),
      });
    };
    const dismiss = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.stopPropagation();
        onDismiss();
      }
    };
    place();
    view?.addEventListener('resize', place);
    // 捕获嵌套滚动容器，而不只是页面滚动。
    ownerDocument.addEventListener('scroll', onDismiss, true);
    ownerDocument.addEventListener('keydown', dismiss, true);
    return () => {
      view?.removeEventListener('resize', place);
      ownerDocument.removeEventListener('scroll', onDismiss, true);
      ownerDocument.removeEventListener('keydown', dismiss, true);
    };
  }, [anchorRef, name, onDismiss]);

  const body = anchorRef.current?.ownerDocument.body;
  return body
    ? createPortal(
        <span
          ref={tooltipRef}
          id={id}
          role="tooltip"
          className="ma-weixin-alias__tooltip"
          style={position ?? { visibility: 'hidden' }}
        >
          {name}
        </span>,
        body,
      )
    : null;
}

export interface WeixinBotNameProps {
  bot: WeixinBotIdentity;
  id?: string;
  disabled?: boolean;
  onSave: (alias: string) => Promise<void>;
}

/** 账号展示名与别名编辑入口；点击内部控件不会触发展开卡片。 */
export function WeixinBotName({ bot, id, disabled = false, onSave }: WeixinBotNameProps) {
  const [open, setOpen] = useState(false);
  const nameRef = useRef<HTMLHeadingElement | null>(null);
  const tooltipId = useId();
  const [truncated, setTruncated] = useState(false);
  const [hovered, setHovered] = useState(false);
  const [focused, setFocused] = useState(false);
  const [dismissed, setDismissed] = useState(false);
  const dismissTooltip = useCallback(() => setDismissed(true), []);

  const measure = useCallback(() => {
    const node = nameRef.current;
    setTruncated(Boolean(node && node.scrollWidth > node.clientWidth));
  }, []);

  useEffect(() => {
    const node = nameRef.current;
    if (!node) {
      return undefined;
    }
    measure();
    const view = node.ownerDocument.defaultView;
    const observer = view?.ResizeObserver ? new view.ResizeObserver(measure) : null;
    observer?.observe(node);
    view?.addEventListener('resize', measure);
    return () => {
      observer?.disconnect();
      view?.removeEventListener('resize', measure);
    };
  }, [bot.name, measure]);

  const showTooltip = truncated && !dismissed && !open && (hovered || focused);

  return (
    <div className="ma-weixin-alias__name">
      <h3
        id={id}
        ref={nameRef}
        tabIndex={truncated ? 0 : undefined}
        aria-describedby={showTooltip ? tooltipId : undefined}
        onMouseEnter={() => {
          measure();
          setHovered(true);
          setDismissed(false);
        }}
        onMouseLeave={() => setHovered(false)}
        onFocus={() => {
          measure();
          setFocused(true);
          setDismissed(false);
        }}
        onBlur={() => setFocused(false)}
        onClick={dismissTooltip}
      >
        {bot.name}
      </h3>
      {showTooltip && (
        <BotNameTooltip anchorRef={nameRef} id={tooltipId} name={bot.name} onDismiss={dismissTooltip} />
      )}
      <span
        className="ma-weixin-alias__entry"
        onClick={(event) => event.stopPropagation()}
        onKeyDown={(event) => event.stopPropagation()}
      >
        <button
          type="button"
          className="ma-weixin-alias__edit"
          aria-label="修改别名"
          title="修改别名"
          aria-haspopup="dialog"
          disabled={disabled}
          onClick={() => setOpen(true)}
        >
          <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="m16 3 5 5M3 21l5-1L21 7a2.1 2.1 0 0 0-5-5L3 15Z" />
          </svg>
        </button>
      </span>
      {open && <AliasDialog bot={bot} onSave={onSave} onClose={() => setOpen(false)} />}
    </div>
  );
}
