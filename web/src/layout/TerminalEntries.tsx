import { useEffect, useState } from 'react';
import { rpc } from '../api/client';
import { errorText, parseTerminalPreset, parseTerminalPresets } from '../api/parse';
import { RPC_METHODS, type TerminalPreset } from '../api/types';
import { Button, CodeBrackets, Cpu, Design, Plus, Terminal, Zap } from '../components';
import agy from '../assets/tools/agy.png';
import claude from '../assets/tools/claude.svg';
import codex from '../assets/tools/chatgpt.svg';
import grok from '../assets/tools/grok.svg';
import kimi from '../assets/tools/kimi-color.svg';
import './TerminalEntries.css';

const logos: Record<string, string> = { claude, agy, codex, grok, kimi };
const icons = { terminal: '终端', claude: 'Claude', agy: 'Antigravity', codex: 'Codex', grok: 'Grok', kimi: 'Kimi', code: '代码', bot: '处理器' };

// 只把解码后的像素写入配置，离线也能显示，并避免直接嵌入外部 SVG 内容。
async function localIcon(source: string) {
  const image = new Image();
  image.src = source;
  await image.decode();
  const canvas = document.createElement('canvas');
  // 菜单图标为 20px，保留三倍像素供高分屏使用。
  const size = 60;
  canvas.width = canvas.height = size;
  const ctx = canvas.getContext('2d');
  if (!ctx || !image.naturalWidth || !image.naturalHeight) throw new Error('图片不可用');
  const scale = size / Math.max(image.naturalWidth, image.naturalHeight);
  const width = image.naturalWidth * scale;
  const height = image.naturalHeight * scale;
  ctx.drawImage(image, (size - width) / 2, (size - height) / 2, width, height);
  return canvas.toDataURL('image/png');
}

export function TerminalIcon({ icon }: { icon: string }) {
  const src = Object.hasOwn(logos, icon) ? logos[icon] : /^data:image\/(png|jpeg|webp);base64,/.test(icon) ? icon : '';
  if (src) return <img className="ma-launch-icon" data-brand={src === icon ? 'custom' : icon} src={src} width={20} height={20} alt="" />;
  const Symbol = icon === 'code' ? CodeBrackets : icon === 'bot' ? Cpu : Terminal;
  return <Symbol size={20} />;
}

export function useTerminalEntries() {
  const [items, setItems] = useState<TerminalPreset[]>([]);
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    let closed = false;
    void rpc(RPC_METHODS.TerminalPresets).then((data) => {
      if (!closed) setItems(parseTerminalPresets(data).presets);
    }).catch((e) => {
      if (!closed) setError(errorText(e));
    }).finally(() => {
      if (!closed) setLoading(false);
    });
    return () => { closed = true; };
  }, []);
  return { items, setItems, loading, error, setError };
}

function blankEntry(): TerminalPreset {
  return { id: crypto.randomUUID(), name: '', command: '', args: [], icon: 'terminal', visible: true, kind: 'tool', env: {} };
}

export function TerminalEntries() {
  const { items, setItems, loading, error, setError } = useTerminalEntries();
  const [draft, setDraft] = useState<TerminalPreset>();
  const [instruction, setInstruction] = useState('');
  const [pending, setPending] = useState<'ai' | 'icon' | 'save'>();
  const busy = Boolean(pending);

  function edit(item?: TerminalPreset) {
    setDraft(item);
    setInstruction('');
    setError('');
  }

  async function save(item: TerminalPreset) {
    setPending('save');
    setError('');
    try {
      const args = [...item.args];
      while (args.at(-1) === '') args.pop();
      const saved = { ...item, args, name: item.name.trim(), command: item.command.trim(), env: {} };
      await rpc(RPC_METHODS.TerminalPresetSave, saved);
      setItems((prev) => prev.some((p) => p.id === saved.id) ? prev.map((p) => p.id === saved.id ? saved : p) : [...prev, saved]);
      window.dispatchEvent(new Event('terminal-presets-changed'));
      edit();
    } catch (e) {
      setError(errorText(e));
    } finally {
      setPending(undefined);
    }
  }

  async function suggest(iconOnly = false) {
    if (!draft) return;
    setPending(iconOnly ? 'icon' : 'ai');
    setError('');
    try {
      const raw = await rpc(RPC_METHODS.TerminalPresetSuggest, {
        instruction: iconOnly ? '仅补充该工具的品牌图标，优先使用内置品牌，否则提供官网地址。' : instruction,
        draft: {
          ...draft, env: {}, args: iconOnly ? [] : draft.args,
          icon: draft.icon.startsWith('data:') ? 'custom' : draft.icon,
        },
      });
      const result = parseTerminalPreset(raw);
      if (!result) throw new Error('未能生成启动配置');
      let icon = Object.hasOwn(icons, result.icon) ? result.icon : '';
      if (result.icon === 'custom' && draft.icon.startsWith('data:')) icon = draft.icon;
      if (result.icon.startsWith('data:image/')) icon = await localIcon(result.icon).catch(() => '');
      if (!icon || (iconOnly && icon === 'terminal')) {
        icon = draft.icon;
        setError('未找到可用图标，可以在启动需求中提供官网或图片链接');
      }
      setDraft({ ...(iconOnly ? draft : result), id: draft.id, icon });
    } catch (e) {
      setError(errorText(e));
    } finally {
      setPending(undefined);
    }
  }

  function upload(file?: File) {
    if (!file || !draft) return;
    // 图片内嵌在配置中，限制体积以免每次读取入口列表都传输大图。
    if (file.size > 64 * 1024 || !['image/png', 'image/jpeg', 'image/webp'].includes(file.type)) {
      setError('请选择 64 KB 以内的 PNG、JPEG 或 WebP 图片');
      return;
    }
    setError('');
    const reader = new FileReader();
    reader.onload = () => setDraft((prev) => prev?.id === draft.id ? { ...prev, icon: String(reader.result) } : prev);
    reader.onerror = () => setError('图片读取失败');
    reader.readAsDataURL(file);
  }

  return <div className="ma-settings__section ma-launch">
    {error && <span className="ma-settings__error" role="alert">{error}</span>}
    {loading ? <span className="ma-settings__note">正在读取…</span> : draft ? (
      <fieldset disabled={busy} className="ma-settings__card">
        <div className="ma-launch__line">
          <input aria-label="启动需求" placeholder="例如，在 WSL 中启动 Antigravity" value={instruction}
            onChange={(event) => setInstruction(event.target.value)} />
          <Button size="sm" icon={<Zap size={14} />} disabled={!instruction.trim()} loading={pending === 'ai'} onClick={() => suggest()}>AI 填写</Button>
        </div>
        <div className="ma-launch__line">
          <label>名称<input value={draft.name} placeholder="入口名称" onChange={(e) => setDraft({ ...draft, name: e.target.value })} /></label>
          <label>启动方式<select value={draft.kind} onChange={(e) => setDraft({ ...draft, kind: e.target.value === 'shell' ? 'shell' : 'tool' })}>
            <option value="tool">在默认终端中运行</option>
            <option value="shell">直接启动程序</option>
          </select></label>
        </div>
        <label>最近对话<select value={draft.history ?? ''} onChange={(event) => setDraft({ ...draft, history: event.target.value })}>
          <option value="">自动识别</option>
          <option value="none">不显示</option>
          <option value="claude">Claude Code</option>
          <option value="codex">Codex</option>
          <option value="agy">Antigravity</option>
          <option value="agy-wsl">Antigravity (WSL)</option>
          <option value="grok">Grok Build</option>
          <option value="kimi">Kimi</option>
        </select></label>
        <label>启动程序<input spellCheck={false} placeholder="程序名或完整路径" value={draft.command} onChange={(e) => setDraft({ ...draft, command: e.target.value })} /></label>
        <label>启动参数（每行一个）<textarea rows={Math.min(6, Math.max(2, draft.args.length))} spellCheck={false}
          value={draft.args.join('\n')} onChange={(e) => setDraft({ ...draft, args: e.target.value ? e.target.value.split('\n') : [] })} /></label>
        <div className="ma-launch__line ma-launch__icons" role="group" aria-label="图标">
          <span>图标</span>
          {Object.entries(icons).map(([key, label]) => (
            <button type="button" key={key} aria-pressed={draft.icon === key} title={label} aria-label={label}
              onClick={() => setDraft({ ...draft, icon: key })}><TerminalIcon icon={key} /></button>
          ))}
          {draft.icon.startsWith('data:') && <span className="ma-launch__custom" title="当前图标"><TerminalIcon icon={draft.icon} /></span>}
          <button type="button" className="ma-launch__find" disabled={!draft.name.trim() && !draft.command.trim()}
            onClick={() => suggest(true)}>{pending === 'icon' ? '查找中…' : 'AI 找图标'}</button>
          <label className="ma-launch__upload">上传图片<input type="file" accept="image/png,image/jpeg,image/webp" onChange={(e) => upload(e.target.files?.[0])} /></label>
        </div>
        <div className="ma-launch__line">
          <label className="ma-launch__visible"><input type="checkbox" checked={draft.visible} onChange={(e) => setDraft({ ...draft, visible: e.target.checked })} />在启动菜单显示</label>
          <Button size="sm" onClick={() => edit()}>取消</Button>
          <Button size="sm" variant="primary" disabled={!draft.name.trim() || !draft.command.trim()} loading={pending === 'save'}
            onClick={() => save(draft)}>保存</Button>
        </div>
      </fieldset>
    ) : (
      <>
        <div className="ma-settings__group">
          {items.map((item) => (
            <div className="ma-settings__item" key={item.id}>
              <TerminalIcon icon={item.icon} />
              <button type="button" className="ma-launch__name" disabled={busy} onClick={() => edit(item)}>{item.name}</button>
              <button type="button" role="switch" aria-checked={item.visible} aria-label={`显示 ${item.name}`} disabled={busy}
                className={`ma-switch ${item.visible ? 'ma-switch--on' : ''}`} onClick={() => save({ ...item, visible: !item.visible })}>
                <span className="ma-switch__thumb" />
              </button>
              <button type="button" className="ma-executors__icon-btn" aria-label={`编辑 ${item.name}`} disabled={busy} onClick={() => edit(item)}><Design size={14} /></button>
            </div>
          ))}
        </div>
        <div><Button size="sm" icon={<Plus size={14} />} disabled={busy} onClick={() => edit(blankEntry())}>添加入口</Button></div>
      </>
    )}
  </div>;
}
