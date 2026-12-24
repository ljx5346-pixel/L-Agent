import { useState } from 'react';
import './JsonTree.css';

function Node({ value, name }: { value: unknown; name?: string }) {
  const [open, setOpen] = useState(true);
  const complex = value !== null && typeof value === 'object';
  const entries = complex ? Object.entries(value) : [];
  const kind = value === null ? 'null' : typeof value;
  return <div className="session-json__node">{complex && <button type="button" onClick={() => setOpen(!open)} aria-expanded={open}>{open ? '▾' : '▸'}</button>}{name !== undefined && <><span className="session-json__key">{JSON.stringify(name)}</span>: </>}{complex ? <>{Array.isArray(value) ? '[' : '{'}{!open && '…'}{open && entries.map(([key, child]) => <Node key={key} name={key} value={child} />)}{Array.isArray(value) ? ']' : '}'}</> : <span className={`session-json__${kind}`}>{JSON.stringify(value) ?? String(value)}</span>}</div>;
}
export function JsonTree({ value }: { value: unknown }) {
  const [wrap, setWrap] = useState(true);
  let parsed = value;
  if (typeof value === 'string') { try { parsed = JSON.parse(value) as unknown; } catch { parsed = value; } }
  return <div className="session-json"><header><button onClick={() => void navigator.clipboard.writeText(typeof value === 'string' ? value : JSON.stringify(value, null, 2))}>复制</button><button onClick={() => setWrap(!wrap)}>{wrap ? '不换行' : '换行'}</button></header><div style={{ whiteSpace: wrap ? 'pre-wrap' : 'pre', overflowX: 'auto' }}><Node value={parsed} /></div></div>;
}
