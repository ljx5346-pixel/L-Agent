import { useEffect, useMemo, useRef, useState } from 'react';
import { sessionAttachmentUrl } from '../../../api/client';
import { asRecord, readString } from '../../../api/parse';
import {
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  StatusGlyph,
  Tag,
  type TagVariant,
} from '../../../components';
import { FileCard, MessageImages, type SessionAttachmentView } from '../attachments';
import type { TrajectoryCell as TrajectoryCellModel } from '../model';
import {
  CodeCard,
  DiffBlock,
  ImagePreview,
  JsonTree,
  type LightboxImage,
} from '../primitives';
import {
  copyText,
  extractSpilledPath,
  formatCellDuration,
  formatExactCount,
  formatTokenCount,
  getCellKindLabel,
  parseJsonContainer,
  type DurationMode,
} from './trajectoryUtils';
import './TrajectoryCell.css';

export interface TrajectoryCellProps {
  /** 轨迹单步记录数据。 */
  cell: TrajectoryCellModel;
  /** 所属会话 ID，用于构造图片附件直读地址。 */
  sessionId?: string;
  /** 受控展开状态；省略时组件内部自管理展开状态。 */
  expanded?: boolean;
  /** 切换展开/收起回调。 */
  onToggle?: (cell: TrajectoryCellModel) => void;
  /** 是否处于定位高亮态（来自时间线点击或外部 focusSeq）。 */
  highlighted?: boolean;
  /** 耗时展示口径。 */
  durationMode?: DurationMode;
  /** 整条轨迹起始时间戳。 */
  trajectoryStartedAt?: number;
  /** JSON 与长文本是否自动换行。 */
  jsonWrap?: boolean;
  /** 可选外部图片预览回调（如接入全局 Lightbox）。 */
  onPreviewImages?: (images: LightboxImage[], initialIndex: number) => void;
  /** 供外层定位滚动的 DOM ref 回调。 */
  rowRef?: (el: HTMLDivElement | null) => void;
}

function CopySnippetButton({ text, label }: { text: string; label: string }) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
    };
  }, []);

  const handleCopy = () => {
    void copyText(text).then((ok) => {
      if (!ok) {
        return;
      }
      setCopied(true);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        setCopied(false);
      }, 1600);
    });
  };

  return (
    <button
      type="button"
      className={`ma-traj-cell__copy-btn${copied ? ' ma-traj-cell__copy-btn--copied' : ''}`}
      aria-label={copied ? '已复制' : label}
      title={copied ? '已复制到剪贴板' : label}
      onClick={handleCopy}
    >
      {copied ? <Check size={12} /> : <Copy size={12} />}
      <span>{copied ? '已复制' : '复制'}</span>
    </button>
  );
}

function kindTagVariant(cell: TrajectoryCellModel): TagVariant {
  if (cell.status === 'failed') {
    return 'err';
  }
  switch (cell.kind) {
    case 'user':
    case 'assistant':
      return 'accent';
    case 'tool':
      return cell.status === 'running' ? 'warn' : 'ok';
    case 'note':
      return 'warn';
    default:
      return 'neutral';
  }
}

function isUnifiedDiff(text: string): boolean {
  return text.includes('\n@@ ') || (text.startsWith('--- ') && text.includes('\n+++ '));
}

function extractEditDiff(parsedArgs: Record<string, unknown> | unknown[] | null): {
  oldText: string;
  newText: string;
} | null {
  if (!parsedArgs || Array.isArray(parsedArgs)) {
    return null;
  }
  const rec = asRecord(parsedArgs);
  const oldText =
    readString(rec?.old_string) ?? readString(rec?.oldString) ?? readString(rec?.oldText);
  const newText =
    readString(rec?.new_string) ?? readString(rec?.newString) ?? readString(rec?.newText);
  if (oldText !== undefined && newText !== undefined) {
    return { oldText, newText };
  }
  return null;
}

/**
 * 轨迹表格单步单元格行：展示序号、类型/工具徽章、状态图标、单行摘要、Token 简要列与耗时，
 * 点击可展开对应类型的结构化详情面板与原始事件 JSON 检视器。
 */
export function TrajectoryCell({
  cell,
  sessionId = '',
  expanded,
  onToggle,
  highlighted = false,
  durationMode = 'step',
  trajectoryStartedAt = 0,
  jsonWrap = true,
  onPreviewImages,
  rowRef,
}: TrajectoryCellProps) {
  const [innerExpanded, setInnerExpanded] = useState(false);
  const [rawOpen, setRawOpen] = useState(false);
  const isExpanded = expanded ?? innerExpanded;

  const handleToggle = () => {
    if (onToggle) {
      onToggle(cell);
    } else {
      setInnerExpanded((prev) => !prev);
    }
  };

  const parsedArgs = useMemo(() => parseJsonContainer(cell.argsRaw), [cell.argsRaw]);
  const parsedResult = useMemo(
    () => parseJsonContainer(cell.resultContent),
    [cell.resultContent],
  );
  const spilledPath = useMemo(() => extractSpilledPath(cell), [cell]);
  const editDiff = useMemo(() => extractEditDiff(parsedArgs), [parsedArgs]);

  const attachmentViews = useMemo<SessionAttachmentView[]>(
    () =>
      cell.attachments.map((att) => ({
        id: att.id,
        name: att.name,
        mimeType: att.mediaType,
        size: att.size,
        url: sessionId !== '' ? sessionAttachmentUrl(sessionId, att.id) : '',
      })),
    [cell.attachments, sessionId],
  );

  const badgeText =
    cell.kind === 'tool'
      ? cell.toolName || 'tool'
      : cell.kind === 'approval' && cell.toolName
        ? `审批 · ${cell.toolName}`
        : getCellKindLabel(cell.kind);

  const durationText = formatCellDuration(cell, durationMode, trajectoryStartedAt);
  const usage = cell.usage;
  const inText = usage ? formatTokenCount(usage.inputTokens) : '—';
  const outText = usage ? formatTokenCount(usage.outputTokens) : '—';
  const cacheText = usage ? formatTokenCount(usage.cacheReadTokens) : '—';
  const usageTitle = usage
    ? `输入 ${formatExactCount(usage.inputTokens)} · 输出 ${formatExactCount(usage.outputTokens)} · 缓存读 ${formatExactCount(usage.cacheReadTokens)} · 缓存写 ${formatExactCount(usage.cacheWriteTokens)}`
    : '无 Token 记录';

  const rowClasses = [
    'ma-traj-cell',
    isExpanded ? 'ma-traj-cell--expanded' : '',
    highlighted ? 'ma-traj-cell--highlighted' : '',
    cell.status === 'failed' ? 'ma-traj-cell--failed' : '',
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <div
      ref={rowRef}
      className={rowClasses}
      data-seq={cell.seq}
      data-index={cell.index}
      data-kind={cell.kind}
      data-json-wrap={jsonWrap ? 'true' : 'false'}
    >
      <button
        type="button"
        className="ma-traj-cell__row"
        aria-expanded={isExpanded}
        onClick={handleToggle}
      >
        <span className="ma-traj-cell__chevron" aria-hidden="true">
          {isExpanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        </span>
        <span className="ma-traj-cell__index">#{cell.index}</span>
        <span className="ma-traj-cell__tag-slot">
          <Tag variant={kindTagVariant(cell)} className="ma-traj-cell__tag">
            {badgeText}
          </Tag>
        </span>
        <span className="ma-traj-cell__status">
          <StatusGlyph status={cell.status} spinning={cell.status === 'running'} />
        </span>
        <span className="ma-traj-cell__summary" title={cell.summary || cell.title}>
          {cell.summary || cell.title || '—'}
        </span>
        <span className="ma-traj-cell__metrics" title={usageTitle}>
          <span className="ma-traj-cell__metric">{inText}</span>
          <span className="ma-traj-cell__metric">{outText}</span>
          <span className="ma-traj-cell__metric">{cacheText}</span>
        </span>
        <span className="ma-traj-cell__duration" title={`步骤耗时 ${cell.durationMs}ms`}>
          {durationText}
        </span>
      </button>

      {isExpanded && (
        <div className="ma-traj-cell__detail">
          {cell.kind === 'reasoning' && (
            <section className="ma-traj-cell__section">
              <header className="ma-traj-cell__section-head">
                <span>思维链推理</span>
                {cell.text !== '' && (
                  <CopySnippetButton text={cell.text} label="复制思维链文本" />
                )}
              </header>
              <pre className="ma-traj-cell__pre ma-traj-cell__pre--reasoning">
                {cell.text || '（空）'}
              </pre>
            </section>
          )}

          {cell.kind === 'tool' && (
            <div className="ma-traj-cell__tool-grid">
              <section className="ma-traj-cell__section">
                <header className="ma-traj-cell__section-head">
                  <span>调用入参（{cell.toolName || 'tool'}）</span>
                  {cell.argsRaw !== '' && (
                    <CopySnippetButton text={cell.argsRaw} label="复制调用入参" />
                  )}
                </header>
                {cell.argsRaw.trim() === '' ? (
                  <p className="ma-traj-cell__empty-text">无调用入参</p>
                ) : parsedArgs !== null ? (
                  <div className="ma-traj-cell__json-wrap">
                    <JsonTree value={parsedArgs} />
                  </div>
                ) : (
                  <CodeCard code={cell.argsRaw} language="text" lineNumbers={false} />
                )}
                {editDiff && (
                  <div className="ma-traj-cell__diff-wrap">
                    <div className="ma-traj-cell__sublabel">变更对比</div>
                    <DiffBlock oldText={editDiff.oldText} newText={editDiff.newText} />
                  </div>
                )}
              </section>

              <section
                className={`ma-traj-cell__section${cell.status === 'failed' ? ' ma-traj-cell__section--error' : ''}`}
              >
                <header className="ma-traj-cell__section-head">
                  <span>执行结果{cell.status === 'failed' ? '（失败）' : ''}</span>
                  {cell.resultContent !== '' && (
                    <CopySnippetButton text={cell.resultContent} label="复制执行结果" />
                  )}
                </header>
                {spilledPath !== '' && (
                  <div className="ma-traj-cell__spilled" title={spilledPath}>
                    <span>输出超长已落盘：</span>
                    <code>{spilledPath}</code>
                  </div>
                )}
                {cell.resultContent === '' ? (
                  <p className="ma-traj-cell__empty-text">
                    {cell.status === 'running' ? '工具仍在执行中，等待返回结果…' : '无输出内容'}
                  </p>
                ) : parsedResult !== null ? (
                  <div className="ma-traj-cell__json-wrap">
                    <JsonTree value={parsedResult} />
                  </div>
                ) : isUnifiedDiff(cell.resultContent) ? (
                  <DiffBlock unifiedDiff={cell.resultContent} />
                ) : (
                  <pre
                    className={`ma-traj-cell__pre${cell.status === 'failed' ? ' ma-traj-cell__pre--error' : ''}`}
                  >
                    {cell.resultContent}
                  </pre>
                )}
              </section>
            </div>
          )}

          {cell.kind === 'user' && (
            <section className="ma-traj-cell__section">
              <header className="ma-traj-cell__section-head">
                <span>用户输入全文</span>
                {cell.text !== '' && (
                  <CopySnippetButton text={cell.text} label="复制用户输入" />
                )}
              </header>
              <pre className="ma-traj-cell__pre">{cell.text || '（空消息）'}</pre>
              {attachmentViews.length > 0 && (
                <div className="ma-traj-cell__attachments">
                  {onPreviewImages ? (
                    <CustomAttachmentList
                      attachments={attachmentViews}
                      onPreviewImages={onPreviewImages}
                    />
                  ) : (
                    <MessageImages attachments={attachmentViews} />
                  )}
                </div>
              )}
            </section>
          )}

          {cell.kind === 'assistant' && (
            <section className="ma-traj-cell__section">
              <header className="ma-traj-cell__section-head">
                <span>助手回复全文</span>
                {cell.text !== '' && (
                  <CopySnippetButton text={cell.text} label="复制助手回复" />
                )}
              </header>
              <pre className="ma-traj-cell__pre">{cell.text || '（无文本正文）'}</pre>
              {usage && (
                <dl className="ma-traj-cell__usage-grid" aria-label="Token 用量明细">
                  <div className="ma-traj-cell__usage-item">
                    <dt>输入 Token</dt>
                    <dd>{formatExactCount(usage.inputTokens)}</dd>
                  </div>
                  <div className="ma-traj-cell__usage-item">
                    <dt>输出 Token</dt>
                    <dd>{formatExactCount(usage.outputTokens)}</dd>
                  </div>
                  <div className="ma-traj-cell__usage-item">
                    <dt>缓存读取</dt>
                    <dd>{formatExactCount(usage.cacheReadTokens)}</dd>
                  </div>
                  <div className="ma-traj-cell__usage-item">
                    <dt>缓存写入</dt>
                    <dd>{formatExactCount(usage.cacheWriteTokens)}</dd>
                  </div>
                </dl>
              )}
            </section>
          )}

          {(cell.kind === 'compaction' || cell.kind === 'approval' || cell.kind === 'note') && (
            <section
              className={`ma-traj-cell__section${cell.status === 'failed' ? ' ma-traj-cell__section--error' : ''}`}
            >
              <header className="ma-traj-cell__section-head">
                <span>{cell.title || getCellKindLabel(cell.kind)}</span>
                {cell.text !== '' && (
                  <CopySnippetButton text={cell.text} label="复制详情文本" />
                )}
              </header>
              <pre className="ma-traj-cell__pre">{cell.text || cell.summary || '（无详情）'}</pre>
            </section>
          )}

          <div className="ma-traj-cell__raw">
            <button
              type="button"
              className="ma-traj-cell__raw-toggle"
              aria-expanded={rawOpen}
              onClick={() => setRawOpen((prev) => !prev)}
            >
              {rawOpen ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              <span>原始事件 JSON（seq #{cell.seq} · {cell.rawEvent.type}）</span>
            </button>
            {rawOpen && (
              <div className="ma-traj-cell__raw-body">
                <JsonTree value={cell.rawEvent} />
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

function CustomAttachmentList({
  attachments,
  onPreviewImages,
}: {
  attachments: readonly SessionAttachmentView[];
  onPreviewImages: (images: LightboxImage[], initialIndex: number) => void;
}) {
  const images = attachments.filter((item) => item.mimeType.startsWith('image/'));
  const files = attachments.filter((item) => !item.mimeType.startsWith('image/'));
  const lightboxImages: LightboxImage[] = images.map((item) => ({
    src: item.url,
    name: item.name,
  }));

  return (
    <div className="session-message-attachments">
      {images.length > 0 && (
        <div className="session-message-images">
          {images.map((item, idx) => (
            <ImagePreview
              key={item.id}
              src={item.url}
              alt={item.name}
              onPreview={() => onPreviewImages(lightboxImages, idx)}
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
