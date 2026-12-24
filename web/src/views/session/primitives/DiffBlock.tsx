import { useState } from 'react';
import './DiffBlock.css';
export interface DiffBlockProps { oldText?: string; newText?: string; unifiedDiff?: string }
function lineDiff(oldText: string, newText: string): string[] {
  const a = oldText ? oldText.replace(/\n$/, '').split('\n') : []; const b = newText ? newText.replace(/\n$/, '').split('\n') : [];
  const table = Array.from({ length: a.length + 1 }, () => new Uint32Array(b.length + 1));
  for (let i = a.length - 1; i >= 0; i--) for (let j = b.length - 1; j >= 0; j--) table[i]![j] = a[i] === b[j] ? table[i + 1]![j + 1]! + 1 : Math.max(table[i + 1]![j]!, table[i]![j + 1]!);
  const result: string[] = []; let i = 0; let j = 0;
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i] === b[j]) { result.push(` ${a[i]}`); i++; j++; }
    else if (j < b.length && (i === a.length || table[i]![j + 1]! >= table[i + 1]![j]!)) result.push(`+${b[j++]}`);
    else result.push(`-${a[i++]}`);
  }
  return result;
}
export function DiffBlock({ oldText = '', newText = '', unifiedDiff }: DiffBlockProps) {
  const [expanded, setExpanded] = useState(false);
  const lines = unifiedDiff === undefined ? lineDiff(oldText, newText) : unifiedDiff.split('\n');
  const hidden = new Set<number>();
  for (let start = 0; start < lines.length;) {
    if (!lines[start]!.startsWith(' ')) { start++; continue; }
    let end = start + 1;
    while (end < lines.length && lines[end]!.startsWith(' ')) end++;
    if (end - start > 6) for (let i = start + 3; i < end - 3; i++) hidden.add(i);
    start = end;
  }
  let oldLine = 0; let newLine = 0;
  return <pre className="session-diff">{lines.map((line, index) => {
    if (line.startsWith('@@')) { const match = /^@@ -(\d+)(?:,\d+)? \+(\d+)/.exec(line); if (match) { oldLine = Number(match[1]) - 1; newLine = Number(match[2]) - 1; } }
    const header = line.startsWith('+++') || line.startsWith('---') || line.startsWith('@@');
    const add = !header && line.startsWith('+'); const remove = !header && line.startsWith('-');
    if (!header && !add) oldLine++; if (!header && !remove) newLine++;
    if (!expanded && hidden.has(index)) return !hidden.has(index - 1) ? <button key={index} type="button" onClick={() => setExpanded(true)}>展开上下文</button> : null;
    return <div key={index} className={add ? 'session-diff__add' : remove ? 'session-diff__remove' : undefined}><span>{!header && !add ? oldLine : ''}</span><span>{!header && !remove ? newLine : ''}</span>{line}</div>;
  })}{expanded && hidden.size > 0 && <button type="button" onClick={() => setExpanded(false)}>收起上下文</button>}</pre>;
}
