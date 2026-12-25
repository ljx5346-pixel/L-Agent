import { useState } from 'react';
import { chooseFolder, rpc } from '../api/client';
import { errorText } from '../api/parse';
import { RPC_METHODS, type WorkspaceItem } from '../api/types';
import { AgentMark, Button, ChevronRight, Clock, FolderOpen, Input, X } from '../components';
import './WorkspacePicker.css';

/** 最近目录列表的显示上限，与桌面目录选择契约保持一致。 */
const MAX_RECENT = 20;

export interface WorkspacePickerProps {
  items: readonly WorkspaceItem[];
  /** 打开失败由上层通知，并返回错误说明。 */
  onOpen: (path: string) => Promise<string>;
  onError: (title: string, body: string) => void;
  overlayOpen: boolean;
}

function formatOpened(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

function dirDisplayName(rawPath: string): string {
  const trimmed = rawPath.replace(/[\\/]+$/, '');
  if (trimmed === '') {
    return rawPath;
  }
  const idx = Math.max(trimmed.lastIndexOf('\\'), trimmed.lastIndexOf('/'));
  if (idx < 0 || idx === trimmed.length - 1) {
    return trimmed;
  }
  return trimmed.slice(idx + 1);
}

export function WorkspacePicker({ items, onOpen, onError, overlayOpen }: WorkspacePickerProps) {
  const [path, setPath] = useState('');
  const [pending, setPending] = useState<string | null>(null);
  const busy = pending !== null;
  const recent = [...items].sort((a, b) => b.lastOpenedAt - a.lastOpenedAt).slice(0, MAX_RECENT);
  // Windows 资源管理器的“复制文件地址”可能带有一对双引号。
  const typedPath = path.trim().replace(/^"(.*)"$/, '$1').trim();

  async function open(target = '') {
    if (busy || overlayOpen) return;
    setPending(target);
    try {
      const folder = target || await chooseFolder();
      if (folder) {
        setPending(folder);
        await onOpen(folder);
      }
    } catch (err) {
      onError('打开目录失败', errorText(err));
    } finally {
      setPending(null);
    }
  }

  async function remove(path: string) {
    try {
      await rpc(RPC_METHODS.WorkspaceRemove, { path });
    } catch (err) {
      onError('移除最近记录失败', errorText(err));
    }
  }

  return (
    <main className="ma-picker" inert={overlayOpen}>
      <section className="ma-picker__card" aria-label="打开工作目录">
        <header className="ma-picker__header">
          <span className="ma-picker__brand"><AgentMark size={22} /> L</span>
          <div className="ma-picker__heading">
            <h1>打开工作目录</h1>
            <Button variant="primary" icon={<FolderOpen size={17} />} loading={pending === ''}
              disabled={busy} onClick={() => void open()}>
              选择文件夹…
            </Button>
          </div>
          <details className="ma-picker__more">
            <summary>粘贴目录路径打开</summary>
            <form onSubmit={(event) => {
              event.preventDefault();
              void open(typedPath);
            }}>
              <Input value={path} aria-label="工作目录路径" placeholder="粘贴或输入目录路径"
                disabled={busy} onChange={(event) => setPath(event.target.value)} />
              <Button type="submit" disabled={busy || !typedPath}>
                打开路径
              </Button>
            </form>
          </details>
        </header>
        <section className="ma-picker__recent" aria-label="最近打开">
          <h2><Clock size={15} aria-hidden="true" /> 最近打开</h2>
          {recent.length === 0 && <p>打开过的目录会显示在这里</p>}
          {recent.map((item) => (
            <div key={item.path} className="ma-picker__row">
              <button className="ma-picker__folder" disabled={!item.exists || busy}
                title={item.path} onClick={() => void open(item.path)}>
                <FolderOpen size={19} aria-hidden="true" />
                <span className="ma-picker__name">
                  <strong>{dirDisplayName(item.path)}</strong>
                  <span>{item.path}</span>
                </span>
                {item.exists ? (
                  <>
                    <time>{formatOpened(item.lastOpenedAt)}</time>
                    {pending === item.path ? <span>正在打开…</span> : (
                      <span className="ma-picker__action"><ChevronRight size={15} aria-hidden="true" /></span>
                    )}
                  </>
                ) : <span>目录不存在</span>}
              </button>
              <button className="ma-picker__remove" disabled={busy}
                aria-label={`从最近记录移除 ${item.path}`} title="从最近记录移除，保留本地文件"
                onClick={() => void remove(item.path)}>
                <X size={15} aria-hidden="true" />
              </button>
            </div>
          ))}
        </section>
      </section>
    </main>
  );
}
