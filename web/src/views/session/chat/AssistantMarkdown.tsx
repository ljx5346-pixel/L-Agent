import { useMemo, type CSSProperties, type ReactNode } from 'react';
import { CodeCard, ImagePreview } from '../primitives';
import { linkMenu, openLink } from '../../../utils/desktopLink';
import './AssistantMarkdown.css';

export interface AssistantMarkdownProps {
  text: string;
  /** 点击内嵌图片时回调，参数为图片地址与替代文本。 */
  onPreviewImage?: (src: string, alt: string) => void;
  /** 紧凑排版，用于思维链正文等次级读数场景。 */
  compact?: boolean;
  className?: string;
}

type TableAlign = 'left' | 'center' | 'right' | undefined;

interface ListItemBlock {
  text: string;
  children: MarkdownBlock[];
}

type MarkdownBlock =
  | { kind: 'paragraph'; text: string }
  | { kind: 'heading'; level: number; text: string }
  | { kind: 'code'; language: string; code: string }
  | { kind: 'quote'; blocks: MarkdownBlock[] }
  | { kind: 'list'; ordered: boolean; start: number; items: ListItemBlock[] }
  | { kind: 'table'; headers: string[]; aligns: TableAlign[]; rows: string[][] }
  | { kind: 'rule' };

const FENCE_RE = /^\s*(`{3,}|~{3,})(.*)$/;
const HEADING_RE = /^(#{1,6})\s+(.*?)\s*#*\s*$/;
const RULE_RE = /^\s*([-*_])(?:\s*\1){2,}\s*$/;
const UL_RE = /^(\s*)[-*+]\s+(.*)$/;
const OL_RE = /^(\s*)(\d+)[.)]\s+(.*)$/;
const TABLE_SEP_RE = /^\s*\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)+\|?\s*$/;
const QUOTE_RE = /^\s*>\s?/;
const WORD_CHAR_RE = /[A-Za-z0-9]/;
const SAFE_SCHEME_RE = /^(?:https?:|mailto:|file:|[a-z]:[\\/])/i;
const SCHEME_RE = /^[a-z][a-z0-9+.-]*:/i;

interface ListMatch {
  indent: number;
  ordered: boolean;
  start: number;
  text: string;
}

function matchListItem(line: string): ListMatch | null {
  const unordered = UL_RE.exec(line);
  if (unordered) {
    return {
      indent: (unordered[1] ?? '').length,
      ordered: false,
      start: 1,
      text: unordered[2] ?? '',
    };
  }
  const ordered = OL_RE.exec(line);
  if (ordered) {
    return {
      indent: (ordered[1] ?? '').length,
      ordered: true,
      start: Number(ordered[2] ?? '1') || 1,
      text: ordered[3] ?? '',
    };
  }
  return null;
}

function leadingSpaces(line: string): number {
  let count = 0;
  while (count < line.length && line.charAt(count) === ' ') {
    count += 1;
  }
  return count;
}

function stripIndent(line: string, width: number): string {
  let cut = 0;
  while (cut < width && cut < line.length && line.charAt(cut) === ' ') {
    cut += 1;
  }
  return line.slice(cut);
}

function findNextNonBlankIndex(lines: readonly string[], from: number): number {
  for (let index = from; index < lines.length; index += 1) {
    if ((lines[index] ?? '').trim() !== '') {
      return index;
    }
  }
  return -1;
}

function splitTableRow(line: string): string[] {
  let row = line.trim();
  if (row.startsWith('|')) {
    row = row.slice(1);
  }
  if (row.endsWith('|')) {
    row = row.slice(0, -1);
  }
  return row.split('|').map((cell) => cell.trim());
}

function parseAligns(line: string): TableAlign[] {
  return splitTableRow(line).map((cell) => {
    const left = cell.startsWith(':');
    const right = cell.endsWith(':');
    if (left && right) {
      return 'center';
    }
    if (left) {
      return 'left';
    }
    if (right) {
      return 'right';
    }
    return undefined;
  });
}

function isBlockStart(lines: readonly string[], index: number): boolean {
  const line = lines[index] ?? '';
  if (
    FENCE_RE.test(line) ||
    HEADING_RE.test(line) ||
    RULE_RE.test(line) ||
    QUOTE_RE.test(line) ||
    matchListItem(line) !== null
  ) {
    return true;
  }
  const next = lines[index + 1];
  return line.includes('|') && next !== undefined && TABLE_SEP_RE.test(next);
}

function parseBlocks(lines: readonly string[]): MarkdownBlock[] {
  const blocks: MarkdownBlock[] = [];
  let index = 0;
  while (index < lines.length) {
    const line = lines[index] ?? '';
    if (line.trim() === '') {
      index += 1;
      continue;
    }

    const fence = FENCE_RE.exec(line);
    if (fence) {
      const marker = fence[1] ?? '```';
      const markerChar = marker.charAt(0);
      const markerLength = marker.length;
      const language = (fence[2] ?? '').trim().split(/\s+/)[0] ?? '';
      const codeLines: string[] = [];
      index += 1;
      while (index < lines.length) {
        const current = lines[index] ?? '';
        const closing = /^\s*(`{3,}|~{3,})\s*$/.exec(current);
        if (closing) {
          const closingMark = closing[1] ?? '';
          if (closingMark.charAt(0) === markerChar && closingMark.length >= markerLength) {
            index += 1;
            break;
          }
        }
        codeLines.push(current);
        index += 1;
      }
      blocks.push({ kind: 'code', language, code: codeLines.join('\n') });
      continue;
    }

    const heading = HEADING_RE.exec(line);
    if (heading) {
      blocks.push({
        kind: 'heading',
        level: (heading[1] ?? '#').length,
        text: heading[2] ?? '',
      });
      index += 1;
      continue;
    }

    if (RULE_RE.test(line) && matchListItem(line) === null) {
      blocks.push({ kind: 'rule' });
      index += 1;
      continue;
    }

    if (QUOTE_RE.test(line)) {
      const quoteLines: string[] = [];
      while (index < lines.length) {
        const current = lines[index] ?? '';
        if (QUOTE_RE.test(current)) {
          quoteLines.push(current.replace(QUOTE_RE, ''));
          index += 1;
          continue;
        }
        if (current.trim() === '') {
          const next = lines[index + 1];
          if (next !== undefined && QUOTE_RE.test(next)) {
            quoteLines.push('');
            index += 1;
            continue;
          }
        }
        break;
      }
      blocks.push({ kind: 'quote', blocks: parseBlocks(quoteLines) });
      continue;
    }

    const nextLine = lines[index + 1];
    if (line.includes('|') && nextLine !== undefined && TABLE_SEP_RE.test(nextLine)) {
      const headers = splitTableRow(line);
      const aligns = parseAligns(nextLine);
      index += 2;
      const rows: string[][] = [];
      while (index < lines.length) {
        const current = lines[index] ?? '';
        if (current.trim() === '' || !current.includes('|')) {
          break;
        }
        rows.push(splitTableRow(current));
        index += 1;
      }
      blocks.push({ kind: 'table', headers, aligns, rows });
      continue;
    }

    const listMatch = matchListItem(line);
    if (listMatch) {
      const baseIndent = listMatch.indent;
      const ordered = listMatch.ordered;
      const start = listMatch.start;
      const items: ListItemBlock[] = [];
      while (index < lines.length) {
        const current = lines[index] ?? '';
        if (current.trim() === '') {
          const nextIndex = findNextNonBlankIndex(lines, index + 1);
          if (nextIndex === -1) {
            index = lines.length;
            break;
          }
          const candidate = lines[nextIndex] ?? '';
          const candidateIndent = leadingSpaces(candidate);
          const candidateItem = matchListItem(candidate);
          const continues =
            candidateIndent > baseIndent ||
            (candidateItem !== null &&
              candidateItem.indent === baseIndent &&
              candidateItem.ordered === ordered);
          if (continues) {
            index = nextIndex;
            continue;
          }
          break;
        }

        const itemMatch = matchListItem(current);
        if (itemMatch !== null && itemMatch.indent === baseIndent) {
          if (itemMatch.ordered !== ordered) {
            break;
          }
          const childLines: string[] = [];
          index += 1;
          while (index < lines.length) {
            const continuation = lines[index] ?? '';
            if (continuation.trim() === '') {
              const nextIndex = findNextNonBlankIndex(lines, index + 1);
              if (nextIndex === -1) {
                index = lines.length;
                break;
              }
              const nextLineText = lines[nextIndex] ?? '';
              if (leadingSpaces(nextLineText) > baseIndent) {
                childLines.push('');
                index += 1;
                continue;
              }
              index = nextIndex;
              break;
            }
            const continuationItem = matchListItem(continuation);
            const continuationIndent = leadingSpaces(continuation);
            if (continuationItem !== null && continuationIndent <= baseIndent) {
              break;
            }
            if (continuationIndent <= baseIndent) {
              break;
            }
            childLines.push(stripIndent(continuation, baseIndent + 2));
            index += 1;
          }
          items.push({ text: itemMatch.text, children: parseBlocks(childLines) });
          continue;
        }
        break;
      }
      blocks.push({ kind: 'list', ordered, start, items });
      continue;
    }

    const paragraphLines: string[] = [];
    while (index < lines.length) {
      const current = lines[index] ?? '';
      if (current.trim() === '') {
        break;
      }
      if (paragraphLines.length > 0 && isBlockStart(lines, index)) {
        break;
      }
      paragraphLines.push(current.trim());
      index += 1;
    }
    blocks.push({ kind: 'paragraph', text: paragraphLines.join('\n') });
  }
  return blocks;
}

interface ParsedLink {
  label: string;
  url: string;
  end: number;
}

function parseLinkAt(text: string, bracketIndex: number): ParsedLink | null {
  let depth = 0;
  let cursor = bracketIndex;
  for (; cursor < text.length; cursor += 1) {
    const ch = text.charAt(cursor);
    if (ch === '[') {
      depth += 1;
    } else if (ch === ']') {
      depth -= 1;
      if (depth === 0) {
        break;
      }
    }
  }
  if (depth !== 0 || text.charAt(cursor) !== ']') {
    return null;
  }
  const label = text.slice(bracketIndex + 1, cursor);
  if (text.charAt(cursor + 1) !== '(') {
    return null;
  }
  let parenDepth = 1;
  let endCursor = cursor + 2;
  for (; endCursor < text.length; endCursor += 1) {
    const ch = text.charAt(endCursor);
    if (ch === '(') {
      parenDepth += 1;
    } else if (ch === ')') {
      parenDepth -= 1;
      if (parenDepth === 0) {
        break;
      }
    }
  }
  if (parenDepth !== 0 || text.charAt(endCursor) !== ')') {
    return null;
  }
  const raw = text.slice(cursor + 2, endCursor).trim();
  // 文件名允许空格，仅去掉 Markdown 的可选标题和尖括号。
  const url = raw.replace(/\s+(?:"[^"]*"|'[^']*')$/, '').replace(/^<(.+)>$/, '$1');
  return { label, url, end: endCursor + 1 };
}

function isSafeHref(href: string): boolean {
  const value = href.trim();
  if (value === '') {
    return false;
  }
  if (SCHEME_RE.test(value)) {
    return SAFE_SCHEME_RE.test(value);
  }
  return true;
}

function isSafeImageSrc(src: string): boolean {
  const value = src.trim();
  if (value === '') {
    return false;
  }
  if (SCHEME_RE.test(value)) {
    return /^https?:/i.test(value);
  }
  return true;
}

function isWordChar(ch: string): boolean {
  return ch !== '' && WORD_CHAR_RE.test(ch);
}

function renderInline(
  text: string,
  onPreviewImage?: (src: string, alt: string) => void,
): ReactNode[] {
  const nodes: ReactNode[] = [];
  let key = 0;
  let index = 0;
  const length = text.length;

  while (index < length) {
    const ch = text.charAt(index);

    if (ch === '`') {
      let run = 1;
      while (text.charAt(index + run) === '`') {
        run += 1;
      }
      const delimiter = '`'.repeat(run);
      const closing = text.indexOf(delimiter, index + run);
      if (closing !== -1) {
        const code = text.slice(index + run, closing);
        nodes.push(
          <code key={key++} className="ma-md__inline-code">
            {code}
          </code>,
        );
        index = closing + run;
        continue;
      }
    }

    if (ch === '!' && text.charAt(index + 1) === '[') {
      const link = parseLinkAt(text, index + 1);
      if (link !== null) {
        if (isSafeImageSrc(link.url)) {
          nodes.push(
            <span key={key++} className="ma-md__image">
              <ImagePreview
                src={link.url}
                alt={link.label}
                onPreview={onPreviewImage ? () => onPreviewImage(link.url, link.label) : undefined}
              />
            </span>,
          );
        } else {
          nodes.push(
            <span key={key++} className="ma-md__image-fallback">
              {link.label}
            </span>,
          );
        }
        index = link.end;
        continue;
      }
    }

    if (ch === '[') {
      const link = parseLinkAt(text, index);
      if (link !== null) {
        const labelNodes = renderInline(link.label, onPreviewImage);
        if (isSafeHref(link.url)) {
          nodes.push(
            <a
              key={key++}
              className="ma-md__link"
              href="#"
              title={link.url}
              onClick={event => {
                event.preventDefault();
                void openLink(link.url);
              }}
              onContextMenu={event => linkMenu(event.nativeEvent, link.url)}
            >
              {labelNodes}
            </a>,
          );
        } else {
          nodes.push(<span key={key++}>{labelNodes}</span>);
        }
        index = link.end;
        continue;
      }
    }

    if (ch === '~' && text.charAt(index + 1) === '~') {
      const closing = text.indexOf('~~', index + 2);
      if (closing > index + 2) {
        nodes.push(
          <del key={key++}>{renderInline(text.slice(index + 2, closing), onPreviewImage)}</del>,
        );
        index = closing + 2;
        continue;
      }
    }

    if ((ch === '*' || ch === '_') && text.charAt(index + 1) === ch) {
      const delimiter = ch + ch;
      const closing = text.indexOf(delimiter, index + 2);
      if (closing > index + 2) {
        nodes.push(
          <strong key={key++}>
            {renderInline(text.slice(index + 2, closing), onPreviewImage)}
          </strong>,
        );
        index = closing + 2;
        continue;
      }
    }

    if (ch === '*' || (ch === '_' && !isWordChar(text.charAt(index - 1)) && !isWordChar(text.charAt(index + 1)))) {
      const next = text.charAt(index + 1);
      if (next !== '' && !/\s/.test(next)) {
        const closing = text.indexOf(ch, index + 1);
        if (closing > index + 1 && !/\s/.test(text.charAt(closing - 1))) {
          nodes.push(
            <em key={key++}>
              {renderInline(text.slice(index + 1, closing), onPreviewImage)}
            </em>,
          );
          index = closing + 1;
          continue;
        }
      }
    }

    if (ch === '\n') {
      nodes.push(<br key={key++} />);
      index += 1;
      continue;
    }

    const start = index;
    index += 1;
    while (index < length) {
      const nextChar = text.charAt(index);
      if (
        nextChar === '`' ||
        nextChar === '!' ||
        nextChar === '[' ||
        nextChar === '~' ||
        nextChar === '*' ||
        nextChar === '_' ||
        nextChar === '\n'
      ) {
        break;
      }
      index += 1;
    }
    nodes.push(text.slice(start, index));
  }
  return nodes;
}

function alignStyle(align: TableAlign): CSSProperties | undefined {
  return align === undefined ? undefined : { textAlign: align };
}

function renderHeading(
  level: number,
  text: string,
  key: number,
  onPreviewImage?: (src: string, alt: string) => void,
): ReactNode {
  const children = renderInline(text, onPreviewImage);
  switch (level) {
    case 1:
      return <h1 key={key} className="ma-md__h ma-md__h1">{children}</h1>;
    case 2:
      return <h2 key={key} className="ma-md__h ma-md__h2">{children}</h2>;
    case 3:
      return <h3 key={key} className="ma-md__h ma-md__h3">{children}</h3>;
    case 4:
      return <h4 key={key} className="ma-md__h ma-md__h4">{children}</h4>;
    case 5:
      return <h5 key={key} className="ma-md__h ma-md__h5">{children}</h5>;
    default:
      return <h6 key={key} className="ma-md__h ma-md__h6">{children}</h6>;
  }
}

function renderBlocks(
  blocks: readonly MarkdownBlock[],
  onPreviewImage?: (src: string, alt: string) => void,
): ReactNode[] {
  return blocks.map((block, blockIndex) => {
    switch (block.kind) {
      case 'paragraph':
        return (
          <p key={blockIndex} className="ma-md__p">
            {renderInline(block.text, onPreviewImage)}
          </p>
        );
      case 'heading':
        return renderHeading(block.level, block.text, blockIndex, onPreviewImage);
      case 'code':
        return (
          <div key={blockIndex} className="ma-md__code">
            <CodeCard
              code={block.code.replace(/\n$/, '')}
              language={block.language === '' ? 'text' : block.language}
            />
          </div>
        );
      case 'quote':
        return (
          <blockquote key={blockIndex} className="ma-md__quote">
            {renderBlocks(block.blocks, onPreviewImage)}
          </blockquote>
        );
      case 'list': {
        const items = block.items.map((item, itemIndex) => (
          <li key={itemIndex} className="ma-md__li">
            {renderInline(item.text, onPreviewImage)}
            {item.children.length > 0 && (
              <div className="ma-md__li-children">{renderBlocks(item.children, onPreviewImage)}</div>
            )}
          </li>
        ));
        return block.ordered ? (
          <ol
            key={blockIndex}
            className="ma-md__list ma-md__list--ordered"
            start={block.start > 1 ? block.start : undefined}
          >
            {items}
          </ol>
        ) : (
          <ul key={blockIndex} className="ma-md__list">
            {items}
          </ul>
        );
      }
      case 'table':
        return (
          <div key={blockIndex} className="ma-md__table-wrap">
            <table className="ma-md__table">
              <thead>
                <tr>
                  {block.headers.map((cell, cellIndex) => (
                    <th key={cellIndex} style={alignStyle(block.aligns[cellIndex])}>
                      {renderInline(cell, onPreviewImage)}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {block.rows.map((row, rowIndex) => (
                  <tr key={rowIndex}>
                    {block.headers.map((_, cellIndex) => (
                      <td key={cellIndex} style={alignStyle(block.aligns[cellIndex])}>
                        {renderInline(row[cellIndex] ?? '', onPreviewImage)}
                      </td>
                    ))}
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        );
      case 'rule':
        return <hr key={blockIndex} className="ma-md__rule" />;
      default:
        return null;
    }
  });
}

/**
 * 助手消息与思维链共用的 Markdown 渲染器，纯 React 节点输出，不使用任何 HTML 注入。
 */
export function AssistantMarkdown({
  text,
  onPreviewImage,
  compact = false,
  className,
}: AssistantMarkdownProps) {
  const blocks = useMemo<MarkdownBlock[]>(() => parseBlocks(text.split(/\r?\n/)), [text]);
  const classes = ['ma-md', compact ? 'ma-md--compact' : '', className]
    .filter(Boolean)
    .join(' ');
  return <div className={classes}>{renderBlocks(blocks, onPreviewImage)}</div>;
}
