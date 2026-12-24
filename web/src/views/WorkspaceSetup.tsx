import { useEffect, useRef, useState } from 'react';
import { rpc } from '../api/client';
import { Button, Settings, X } from '../components';
import './WorkspaceSetup.css';

interface Preferences {
  disabled: boolean;
  ignored: string[] | null;
  excluded: string[] | null;
}
interface Item {
  id: string;
  group: string;
  label: string;
  detail: string;
  state: 'ready' | 'pending' | 'blocked' | 'optional' | 'conflict';
}
interface Report {
  mode: 'init' | 'repair' | 'mount' | 'ready';
  outer: string[] | null;
  preferences: Preferences;
  items: Item[];
  log: string[] | null;
}
interface Request {
  path: string;
  action: 'auto' | 'inspect' | 'apply' | 'preferences';
  preferences?: Preferences;
  selected?: string[];
}
interface Props {
  path: string;
  open: boolean;
  onShow: () => void;
  onClose: () => void;
}

const titles = { init: '初始化项目', repair: '补全项目配置', mount: '恢复本地环境', ready: '项目已就绪' };
const status = { ready: '已就绪', pending: '待配置', blocked: '已跳过', optional: '可选', conflict: '需确认' };
const groups = ['项目基础', 'Git', '工具挂载', 'L MCP', '本机环境'];
const writesProject = (group: string) => group === '项目基础' || group === 'L MCP';
const same = (a: string, b: string) => a.toLowerCase() === b.toLowerCase();
const setup = (req: Request) => rpc<Request, Report>('workspace.setup', req);
const defaults = (r: Report) => r.items.filter(i => (i.state === 'pending' || i.id === 'commit') && !r.preferences.excluded?.includes(i.id)).map(i => i.id);

export function WorkspaceSetup({ path, open, onShow, onClose }: Props) {
  const [report, setReport] = useState<Report>();
  const [selected, setSelected] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [log, setLog] = useState<string[]>([]);
  const [settings, setSettings] = useState(false);
  const [local, setLocal] = useState(false);
  const dialog = useRef<HTMLDialogElement>(null);
  const show = useRef(onShow);
  const inspected = useRef(false);
  show.current = onShow;

  function load(r: Report) {
    setReport(r);
    setSelected(defaults(r));
    setLocal(r.mode === 'mount');
  }

  useEffect(() => {
    if (!open && inspected.current) return;
    if (open) inspected.current = true;
    let active = true;
    setup({ path, action: open ? 'inspect' : 'auto' }).then(async r => {
      if (!active || !r.items) return;
      inspected.current = true;
      load(r);
      const prefs = r.preferences;
      if (open || prefs.disabled || prefs.ignored?.some(dir => same(dir, path))) return;
      if (r.mode === 'init') {
        if (defaults(r).some(id => id !== 'commit') || r.items.some(i => i.state === 'conflict')) {
          show.current();
        }
        return;
      }
      const mcpIds = r.items
        .filter(i => i.group === 'L MCP' && (i.state === 'pending' || i.state === 'conflict') && !prefs.excluded?.includes(i.id))
        .map(i => i.id);
      const hasOtherChanges = r.items.some(i =>
        i.group !== 'L MCP' &&
        i.id !== 'commit' &&
        ((i.state === 'pending' && !prefs.excluded?.includes(i.id)) || i.state === 'conflict'),
      );
      if (mcpIds.length > 0) {
        try {
          await setup({ path, action: 'apply', selected: mcpIds });
          if (!active) return;
          const refreshed = await setup({ path, action: 'inspect' });
          if (!active || !refreshed.items) return;
          load(refreshed);
        } catch (e) {
          if (active) setError(String(e));
        }
      }
      if (active && hasOtherChanges) show.current();
    }).catch(e => { if (active) setError(String(e)); });
    return () => { active = false; };
  }, [path, open]);

  useEffect(() => {
    if (open) dialog.current?.showModal();
    else {
      dialog.current?.close();
      setSettings(false);
      setError('');
      setLog([]);
    }
  }, [open]);

  async function run(action: Request['action'], preferences?: Preferences) {
    setBusy(true);
    setError('');
    setLog([]);
    try {
      const result = await setup({ path, action, selected: choices, preferences });
      if (action === 'apply') setLog(result.log?.length ? result.log : ['没有需要写入的变更']);
      load(action === 'apply' ? await setup({ path, action: 'inspect' }) : result);
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }

  const prefs = report?.preferences;
  const ignored = prefs?.ignored ?? [];
  const isIgnored = ignored.some(dir => same(dir, path));
  const items = report?.items ?? [];
  const project = (i: Item) => writesProject(i.group) || i.group === 'Git' || i.id.startsWith('migrate-');
  const hasProject = items.some(i => writesProject(i.group) && selected.includes(i.id) && i.id !== 'ai');
  function enabled(i: Item) {
    if (local && project(i)) return false;
    if (i.id === 'ai') return selected.includes('guide');
    if (i.id === 'commit') return hasProject && (!items.some(j => j.id === 'git') || selected.includes('git'));
    if ((i.id.startsWith('link-') || i.id.startsWith('migrate-')) && items.some(j => j.id === 'hub' && j.state === 'pending')) return !local && selected.includes('hub');
    return true;
  }
  const choices = items.filter(i => enabled(i) && selected.includes(i.id)).map(i => i.id);
  function toggle(id: string) {
    setSelected(prev => prev.includes(id) ? prev.filter(v => v !== id) : [...prev, id]);
  }

  return <dialog ref={dialog} className="ma-overlay ma-setup" aria-label="项目初始化"
    onCancel={event => { event.preventDefault(); if (!busy) onClose(); }}>
    <header className="ma-overlay__header">
      <span className="ma-overlay__title-wrap"><Settings size={16} />
        <strong className="ma-overlay__title">{settings ? '开发环境设置' : report ? titles[report.mode] : '项目初始化'}</strong>
      </span>
      <button type="button" className="ma-overlay__close" aria-label="关闭" disabled={busy} onClick={onClose}><X size={16} /></button>
    </header>
    <div className="ma-setup-path">{path}</div>
    <div className="ma-setup-body">
      {error && <p role="alert">{error}</p>}
      {!!log.length && <details open><summary>执行报告</summary><pre>{log.join('\n')}</pre></details>}
      {!report && !error && '正在检测项目…'}
      {prefs && settings && <>
        <label><input type="checkbox" checked={!prefs.disabled} disabled={busy}
          onChange={() => run('preferences', { ...prefs, disabled: !prefs.disabled })} />打开目录时自动提示</label>
        <label><input type="checkbox" checked={isIgnored} disabled={busy}
          onChange={() => run('preferences', { ...prefs, ignored: isIgnored ? ignored.filter(dir => !same(dir, path)) : [...ignored, path] })} />此目录不再提示</label>
        <h3>已忽略的目录</h3>
        {!ignored.length && <p>暂无</p>}
        {ignored.map(dir => <div className="ma-setup-row" key={dir}>{dir}<Button size="sm" disabled={busy}
          onClick={() => run('preferences', { ...prefs, ignored: ignored.filter(v => v !== dir) })}>恢复提示</Button></div>)}
        <h3>新项目默认勾选</h3>
        {items.filter(i => (i.state !== 'optional' || i.id === 'commit') && !i.id.startsWith('check-') && !i.id.startsWith('link-.lhub/')).map(i =>
          <label key={i.id}><input type="checkbox" disabled={busy} checked={!prefs.excluded?.includes(i.id)}
            onChange={e => run('preferences', { ...prefs, excluded: e.target.checked ? prefs.excluded?.filter(v => v !== i.id) ?? [] : [...prefs.excluded ?? [], i.id] })} />
            {i.group} · {i.label}</label>)}
      </>}
      {report && !settings && <>
        {!!report.outer?.length && <p>外层底座模式 · 保留独立子仓库 {report.outer.join('、')}</p>}
        {report.mode !== 'init' && <label><input type="checkbox" checked={local} disabled={busy} onChange={() => setLocal(!local)} />仅恢复挂载，不写入项目配置或提交</label>}
        {groups.map(group => <details key={group} open={writesProject(group) || group === 'Git' || items.some(i => i.group === group && i.state === 'conflict')}>
          <summary>{group}</summary>
          {items.filter(i => i.group === group).map(i => {
            const editable = i.id === 'guide' || !['blocked', 'ready'].includes(i.state);
            const showInlineDetail = i.state === 'pending' || i.state === 'conflict';
            return <label key={i.id} title={i.detail}>
              <input type="checkbox" disabled={busy || !editable || !enabled(i)} checked={choices.includes(i.id) || (!editable && i.state === 'ready')} onChange={() => toggle(i.id)} />
              <span>{i.label}{showInlineDetail && i.detail !== '' && <small>{i.detail}</small>}</span>
              <em data-state={i.state}>{status[i.state]}</em>
            </label>;
          })}
        </details>)}
      </>}
    </div>
    <footer>
      <Button size="sm" disabled={busy || !report} onClick={() => setSettings(!settings)}>{settings ? '返回项目' : '开发环境设置'}</Button>
      <Button size="sm" disabled={busy} onClick={() => run('inspect')}>重新检测</Button>
      <Button size="sm" disabled={busy} onClick={onClose}>{log.length || settings ? '完成' : '暂时跳过'}</Button>
      {!settings && <Button size="sm" variant="primary" disabled={!choices.length} loading={busy}
        onClick={() => run('apply')}>{local ? '恢复挂载' : '应用所选'}（{choices.length}）</Button>}
    </footer>
  </dialog>;
}
