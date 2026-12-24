/**
 * 官方 API 与自定义端点配置页：按服务端下发的预置模板一键添加 DeepSeek 官方端点、
 * 新建 OpenAI / Anthropic 兼容的自定义端点，并对已配置端点做连通性测试、上游模型同步、
 * 余额查询与增删改。RPC 契约对齐 internal/daemon/endpoints.go；
 * API Key 只写入本机加密凭据库，界面仅回显服务端下发的脱敏摘要。
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import {
  endpointsBalance,
  endpointsDelete,
  endpointsList,
  endpointsModels,
  endpointsSave,
  endpointsTest,
} from '../../api/client';
import { errorText } from '../../api/parse';
import type {
  EndpointsBalanceResult,
  EndpointsSaveParams,
  OfficialEndpointInfo,
  OfficialEndpointModel,
  OfficialEndpointTemplate,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Dialog,
  Input,
  Plus,
  RefreshCw,
  Tag,
  Trash2,
  X,
  type TagVariant,
} from '../../components';

const PROTOCOL_OPENAI = 'openai';
const PROTOCOL_ANTHROPIC = 'anthropic';

/** 推理强度取值与 internal/store/config.go 的档位校验一致；空串表示沿用端点默认。 */
const REASONING_ITEMS: readonly string[] = ['', 'low', 'medium', 'high', 'max'];

/** 与服务端 endpointIDPattern 同口径：ID 同时是凭据引用名，只接受字母数字与 _ . -。 */
const ENDPOINT_ID_PATTERN = /^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/;

const MODEL_PREVIEW_LIMIT = 8;
const FIELD_LABEL_WIDTH = 96;

interface Notice {
  tone: TagVariant;
  text: string;
}

interface BalanceState {
  loading: boolean;
  result: EndpointsBalanceResult | null;
}

interface EndpointDraft {
  /** 为 true 表示新建；编辑已有端点时 ID 不可改。 */
  creating: boolean;
  id: string;
  name: string;
  preset: string;
  protocol: string;
  baseUrl: string;
  apiKey: string;
  defaultReasoning: string;
  supportsBalance: boolean;
  models: OfficialEndpointModel[];
}

export interface OfficialEndpointsTabProps {
  onNotify: (title: string, body: string) => void;
}

function protocolLabel(protocol: string): string {
  return protocol === PROTOCOL_ANTHROPIC ? 'Anthropic 兼容' : 'OpenAI 兼容';
}

function balanceText(result: EndpointsBalanceResult | null): string {
  if (result === null) {
    return '尚未查询';
  }
  if (result.error !== undefined && result.error !== '') {
    return `查询失败：${result.error}`;
  }
  if (result.balances.length === 0) {
    return result.is_available ? '账户可用，暂无余额条目' : '账户不可用';
  }
  return result.balances.map((item) => `${item.total_balance} ${item.currency}`).join(' · ');
}

/** 上游模型只有 ID，合并时保留已配置条目的名称、上下文窗口与推理强度。 */
function mergeModels(existing: readonly OfficialEndpointModel[], incoming: readonly string[]): OfficialEndpointModel[] {
  const next = existing.map((model) => ({ ...model }));
  const known = new Set(next.map((model) => model.id));
  for (const raw of incoming) {
    const id = raw.trim();
    if (id === '' || known.has(id)) {
      continue;
    }
    known.add(id);
    next.push({ id, name: id, contextWindow: 0, reasoning: '' });
  }
  return next;
}

function findDeepSeekTemplate(templates: readonly OfficialEndpointTemplate[]): OfficialEndpointTemplate | null {
  const byPreset = templates.find((item) => item.preset === 'deepseek');
  if (byPreset) {
    return byPreset;
  }
  return templates.find((item) => `${item.id} ${item.name}`.toLowerCase().includes('deepseek')) ?? null;
}

/**
 * 端点保存接口要求 baseUrl 与 protocol 必填且不回退到已存值，
 * 因此卡片级局部改动也必须带上当前配置，避免把未改字段覆盖成空。
 */
function baseParams(ep: OfficialEndpointInfo): EndpointsSaveParams {
  return {
    id: ep.id,
    name: ep.name,
    preset: ep.preset,
    protocol: ep.protocol,
    baseUrl: ep.baseUrl,
    models: ep.models,
    defaultReasoning: ep.defaultReasoning,
    supportsBalance: ep.supportsBalance,
  };
}

export function OfficialEndpointsTab({ onNotify }: OfficialEndpointsTabProps) {
  const [endpoints, setEndpoints] = useState<OfficialEndpointInfo[]>([]);
  const [templates, setTemplates] = useState<OfficialEndpointTemplate[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState<Notice | null>(null);
  const [busyKey, setBusyKey] = useState('');
  const [balances, setBalances] = useState<Record<string, BalanceState>>({});
  const [draft, setDraft] = useState<EndpointDraft | null>(null);
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [pulling, setPulling] = useState(false);
  const [formError, setFormError] = useState('');
  const [testNote, setTestNote] = useState<Notice | null>(null);
  const [deleteTarget, setDeleteTarget] = useState<OfficialEndpointInfo | null>(null);
  const [deleting, setDeleting] = useState(false);

  const mountedRef = useRef(true);
  const seqRef = useRef(0);
  /** 余额属上游实时数据，挂载期间每个端点只自动查一次，其余由「查余额」手动触发。 */
  const autoBalanceRef = useRef<Set<string>>(new Set());

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const queryBalance = useCallback(async (ep: OfficialEndpointInfo) => {
    setBalances((prev) => ({ ...prev, [ep.id]: { loading: true, result: prev[ep.id]?.result ?? null } }));
    try {
      const res = await endpointsBalance({ id: ep.id });
      if (!mountedRef.current) {
        return;
      }
      setBalances((prev) => ({ ...prev, [ep.id]: { loading: false, result: res } }));
    } catch (err) {
      if (!mountedRef.current) {
        return;
      }
      setBalances((prev) => ({
        ...prev,
        [ep.id]: { loading: false, result: { is_available: false, balances: [], error: errorText(err) } },
      }));
    }
  }, []);

  const load = useCallback(async () => {
    const seq = seqRef.current + 1;
    seqRef.current = seq;
    setLoading(true);
    try {
      const res = await endpointsList({});
      if (!mountedRef.current || seq !== seqRef.current) {
        return;
      }
      const list = res.endpoints ?? [];
      setEndpoints(list);
      setTemplates(res.templates ?? []);
      setLoaded(true);
      setError('');
      setLoading(false);
      for (const ep of list) {
        if (!ep.supportsBalance || !ep.has_key || autoBalanceRef.current.has(ep.id)) {
          continue;
        }
        autoBalanceRef.current.add(ep.id);
        // 余额属上游实时数据，不阻塞列表本身的渲染与后续保存流程。
        void queryBalance(ep);
      }
    } catch (err) {
      if (mountedRef.current && seq === seqRef.current) {
        setLoaded(true);
        setError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === seqRef.current) {
        setLoading(false);
      }
    }
  }, [queryBalance]);

  useEffect(() => {
    void load();
  }, [load]);

  const runAction = useCallback(async (key: string, run: () => Promise<void>) => {
    setBusyKey(key);
    try {
      await run();
    } finally {
      if (mountedRef.current) {
        setBusyKey('');
      }
    }
  }, []);

  const testEndpoint = useCallback(
    (ep: OfficialEndpointInfo) =>
      void runAction(`${ep.id}:test`, async () => {
        try {
          const res = await endpointsTest({ id: ep.id, protocol: ep.protocol, baseUrl: ep.baseUrl });
          setNotice(
            res.ok
              ? { tone: 'ok', text: `${ep.name}：连通正常（延迟 ${res.latency_ms} ms），上游返回 ${res.models.length} 个模型。` }
              : { tone: 'err', text: `${ep.name}：连通失败：${res.error === '' ? '上游未返回错误详情' : res.error}` },
          );
        } catch (err) {
          onNotify('连通性测试失败', errorText(err));
        }
      }),
    [onNotify, runAction],
  );

  const syncModels = useCallback(
    (ep: OfficialEndpointInfo) =>
      void runAction(`${ep.id}:sync`, async () => {
        try {
          const res = await endpointsModels({ id: ep.id });
          if (res.error !== undefined && res.error !== '') {
            setNotice({ tone: 'err', text: `${ep.name}：同步上游模型失败：${res.error}` });
            return;
          }
          const merged = mergeModels(ep.models, res.models);
          const added = merged.length - ep.models.length;
          if (added <= 0) {
            setNotice({ tone: 'neutral', text: `${ep.name}：上游模型清单已是最新（共 ${merged.length} 个）。` });
            return;
          }
          await endpointsSave({ ...baseParams(ep), models: merged });
          await load();
          setNotice({ tone: 'ok', text: `${ep.name}：已同步上游模型，新增 ${added} 个。` });
        } catch (err) {
          onNotify('同步上游模型失败', errorText(err));
        }
      }),
    [load, onNotify, runAction],
  );

  const toggleEnabled = useCallback(
    (ep: OfficialEndpointInfo, next: boolean) =>
      void runAction(`${ep.id}:toggle`, async () => {
        try {
          await endpointsSave({ ...baseParams(ep), enabled: next });
          await load();
        } catch (err) {
          onNotify('切换端点启用失败', errorText(err));
        }
      }),
    [load, onNotify, runAction],
  );

  const confirmDelete = useCallback(async () => {
    const target = deleteTarget;
    if (target === null) {
      return;
    }
    setDeleting(true);
    try {
      await endpointsDelete({ id: target.id });
      if (!mountedRef.current) {
        return;
      }
      setDeleteTarget(null);
      autoBalanceRef.current.delete(target.id);
      setBalances((prev) => {
        const next = { ...prev };
        delete next[target.id];
        return next;
      });
      await load();
      setNotice({ tone: 'ok', text: `已删除端点 ${target.name}。` });
    } catch (err) {
      onNotify('删除端点失败', errorText(err));
    } finally {
      if (mountedRef.current) {
        setDeleting(false);
      }
    }
  }, [deleteTarget, load, onNotify]);

  const openCreate = useCallback((template: OfficialEndpointTemplate | null) => {
    setFormError('');
    setTestNote(null);
    setDraft({
      creating: true,
      id: template?.id ?? '',
      name: template?.name ?? '',
      preset: template?.preset ?? '',
      protocol: template?.protocol ?? PROTOCOL_OPENAI,
      baseUrl: template?.baseUrl ?? '',
      apiKey: '',
      defaultReasoning: template?.defaultReasoning ?? '',
      supportsBalance: template?.supportsBalance ?? false,
      models: template === null ? [] : template.models.map((model) => ({ ...model })),
    });
  }, []);

  const openEdit = useCallback((ep: OfficialEndpointInfo) => {
    setFormError('');
    setTestNote(null);
    setDraft({
      creating: false,
      id: ep.id,
      name: ep.name,
      preset: ep.preset,
      protocol: ep.protocol,
      baseUrl: ep.baseUrl,
      apiKey: '',
      defaultReasoning: ep.defaultReasoning,
      supportsBalance: ep.supportsBalance,
      models: ep.models.map((model) => ({ ...model })),
    });
  }, []);

  const addDeepSeek = useCallback(() => {
    const template = findDeepSeekTemplate(templates);
    if (template === null) {
      setNotice({ tone: 'warn', text: '服务端未下发 DeepSeek 官方预置模板，请改用「新建自定义端点」。' });
      return;
    }
    const existing = endpoints.find((ep) => ep.id === template.id);
    if (existing) {
      setNotice({ tone: 'neutral', text: `已存在端点 ${existing.name}，已打开其编辑表单。` });
      openEdit(existing);
      return;
    }
    openCreate(template);
  }, [endpoints, openCreate, openEdit, templates]);

  const updateDraft = useCallback((patch: Partial<EndpointDraft>) => {
    setDraft((prev) => (prev === null ? null : { ...prev, ...patch }));
  }, []);

  const updateModel = useCallback((index: number, patch: Partial<OfficialEndpointModel>) => {
    setDraft((prev) =>
      prev === null
        ? null
        : { ...prev, models: prev.models.map((model, i) => (i === index ? { ...model, ...patch } : model)) },
    );
  }, []);

  const testDraft = useCallback(async () => {
    const current = draft;
    if (current === null) {
      return;
    }
    setTesting(true);
    try {
      const key = current.apiKey.trim();
      // 新建端点尚未落库，endpoints.test 传空 ID 按表单参数探测；编辑时传 ID 以便留空 Key 时回落到已存凭据。
      const res = await endpointsTest({
        id: current.creating ? '' : current.id.trim(),
        protocol: current.protocol,
        baseUrl: current.baseUrl.trim(),
        ...(key === '' ? {} : { apiKey: key }),
      });
      if (!mountedRef.current) {
        return;
      }
      setTestNote(
        res.ok
          ? { tone: 'ok', text: `连通正常（延迟 ${res.latency_ms} ms），上游返回 ${res.models.length} 个模型。` }
          : { tone: 'err', text: `连通失败：${res.error === '' ? '上游未返回错误详情' : res.error}` },
      );
    } catch (err) {
      if (mountedRef.current) {
        setTestNote({ tone: 'err', text: `连通失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setTesting(false);
      }
    }
  }, [draft]);

  const pullModels = useCallback(async () => {
    const current = draft;
    if (current === null) {
      return;
    }
    setPulling(true);
    try {
      // 表单里可能存在未保存的修改，统一按当前表单参数探测上游目录，不走只读已存配置的 endpoints.models。
      const key = current.apiKey.trim();
      const res = await endpointsTest({
        id: current.creating ? '' : current.id.trim(),
        protocol: current.protocol,
        baseUrl: current.baseUrl.trim(),
        ...(key === '' ? {} : { apiKey: key }),
      });
      if (!mountedRef.current) {
        return;
      }
      if (!res.ok) {
        setTestNote({ tone: 'err', text: `拉取模型失败：${res.error === '' ? '上游未返回错误详情' : res.error}` });
        return;
      }
      const before = current.models.length;
      const merged = mergeModels(current.models, res.models);
      setDraft((prev) => (prev === null ? null : { ...prev, models: merged }));
      setTestNote({
        tone: 'ok',
        text: `上游返回 ${res.models.length} 个模型，新增 ${merged.length - before} 个。`,
      });
    } catch (err) {
      if (mountedRef.current) {
        setTestNote({ tone: 'err', text: `拉取模型失败：${errorText(err)}` });
      }
    } finally {
      if (mountedRef.current) {
        setPulling(false);
      }
    }
  }, [draft]);

  const saveDraft = useCallback(async () => {
    const current = draft;
    if (current === null) {
      return;
    }
    const id = current.id.trim();
    if (!ENDPOINT_ID_PATTERN.test(id)) {
      setFormError('端点 ID 需以字母或数字开头，只含字母、数字、下划线、点与短横线，最长 64 位。');
      return;
    }
    const baseUrl = current.baseUrl.trim();
    if (!/^https?:\/\/\S+$/i.test(baseUrl)) {
      setFormError('接口地址必须是 http(s) 绝对地址。');
      return;
    }
    const models = current.models
      .map((model) => ({
        id: model.id.trim(),
        name: model.name.trim(),
        contextWindow: Number.isFinite(model.contextWindow) ? model.contextWindow : 0,
        reasoning: model.reasoning,
      }))
      .filter((model) => model.id !== '');
    setSaving(true);
    try {
      const params: EndpointsSaveParams = {
        id,
        name: current.name.trim(),
        preset: current.preset,
        protocol: current.protocol,
        baseUrl,
        models,
        defaultReasoning: current.defaultReasoning,
        supportsBalance: current.supportsBalance,
      };
      const key = current.apiKey.trim();
      if (key !== '') {
        params.apiKey = key;
      }
      await endpointsSave(params);
      if (!mountedRef.current) {
        return;
      }
      setDraft(null);
      await load();
      setNotice({ tone: 'ok', text: `${current.creating ? '已新增' : '已保存'}端点 ${current.name.trim() === '' ? id : current.name.trim()}。` });
    } catch (err) {
      if (mountedRef.current) {
        setFormError(errorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setSaving(false);
      }
    }
  }, [draft, load]);

  return (
    <div className="ma-providers__endpoints">
      <div className="ma-providers__aggregate-bar">
        <Button size="sm" variant="primary" icon={<Plus size={13} />} onClick={addDeepSeek}>
          一键添加 DeepSeek 官方
        </Button>
        <Button size="sm" variant="secondary" icon={<Plus size={13} />} onClick={() => openCreate(null)}>
          新建自定义端点
        </Button>
        <span className="ma-providers__aggregate-hint">
          官方 API 与自定义端点的 Key 加密保存在本机；会话选择「官方 API」来源时直接调用，不经过聚合通道。
        </span>
        <span className="ma-providers__spacer" />
        <Button size="sm" variant="secondary" icon={<RefreshCw size={13} />} loading={loading} onClick={() => void load()}>
          刷新列表
        </Button>
      </div>

      {notice !== null && (
        <div className={`ma-providers__notice ma-providers__notice--${notice.tone}`}>
          <span>{notice.text}</span>
          <button type="button" className="ma-providers__notice-close" aria-label="关闭提示" onClick={() => setNotice(null)}>
            <X size={13} />
          </button>
        </div>
      )}

      {error !== '' && (
        <div className="ma-providers__notice ma-providers__notice--err">
          <AlertTriangle size={14} />
          <span>读取官方端点失败：{error}</span>
        </div>
      )}

      {endpoints.length === 0 ? (
        <div className="ma-providers__placeholder">
          {loading || !loaded ? '正在读取官方端点…' : '尚未配置任何端点，可用上方按钮添加 DeepSeek 官方或自定义端点。'}
        </div>
      ) : (
        endpoints.map((ep) => {
          const balance = balances[ep.id];
          const busy = (action: string) => busyKey === `${ep.id}:${action}`;
          return (
            <article key={ep.id} className="ma-providers__endpoint">
              <header className="ma-providers__endpoint-head">
                <span className="ma-providers__endpoint-name">{ep.name}</span>
                <code className="ma-providers__endpoint-id">{ep.id}</code>
                <Tag variant="accent">{protocolLabel(ep.protocol)}</Tag>
                {ep.enabled ? <Tag variant="ok">已启用</Tag> : <Tag variant="neutral">已停用</Tag>}
                <span className="ma-providers__spacer" />
                <button
                  type="button"
                  role="switch"
                  aria-checked={ep.enabled}
                  aria-label={`${ep.enabled ? '停用' : '启用'}端点 ${ep.name}`}
                  className={['ma-providers__switch', ep.enabled ? 'ma-providers__switch--on' : ''].filter(Boolean).join(' ')}
                  disabled={busyKey !== ''}
                  onClick={() => void toggleEnabled(ep, !ep.enabled)}
                >
                  <span className="ma-providers__switch-thumb" aria-hidden="true" />
                </button>
              </header>

              <div className="ma-providers__endpoint-meta">
                <span>
                  地址：<code>{ep.baseUrl}</code>
                </span>
                <span>
                  Key：{ep.has_key ? `已配置（${ep.masked_key === '' ? '****' : ep.masked_key}）` : '未配置'}
                </span>
                <span>已配置模型 {ep.models.length} 个</span>
                {ep.supportsBalance && (
                  <span className="ma-providers__endpoint-balance">
                    余额：{balance?.loading === true ? '查询中…' : balanceText(balance?.result ?? null)}
                  </span>
                )}
              </div>

              {ep.models.length > 0 && (
                <div className="ma-providers__endpoint-models">
                  {ep.models.slice(0, MODEL_PREVIEW_LIMIT).map((model) => (
                    <Tag key={model.id} variant="neutral">
                      {model.id}
                    </Tag>
                  ))}
                  {ep.models.length > MODEL_PREVIEW_LIMIT && (
                    <span className="ma-providers__endpoint-more">等 {ep.models.length} 个模型</span>
                  )}
                </div>
              )}

              <div className="ma-providers__endpoint-actions">
                <Button
                  size="sm"
                  variant="secondary"
                  loading={busy('test')}
                  disabled={busyKey !== '' && !busy('test')}
                  onClick={() => void testEndpoint(ep)}
                >
                  连通性测试
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  loading={busy('sync')}
                  disabled={busyKey !== '' && !busy('sync')}
                  onClick={() => void syncModels(ep)}
                >
                  同步上游模型
                </Button>
                {ep.supportsBalance && (
                  <Button
                    size="sm"
                    variant="secondary"
                    loading={balance?.loading === true}
                    onClick={() => void queryBalance(ep)}
                  >
                    查余额
                  </Button>
                )}
                <Button size="sm" variant="secondary" disabled={busyKey !== ''} onClick={() => openEdit(ep)}>
                  编辑
                </Button>
                <Button
                  size="sm"
                  variant="danger-outline"
                  icon={<Trash2 size={13} />}
                  disabled={busyKey !== ''}
                  onClick={() => setDeleteTarget(ep)}
                >
                  删除
                </Button>
              </div>
            </article>
          );
        })
      )}

      <Dialog
        open={draft !== null}
        title={draft?.creating === true ? '新增端点' : '编辑端点'}
        confirmLabel={saving ? '正在保存…' : '保存'}
        confirmDisabled={saving}
        onConfirm={() => void saveDraft()}
        onCancel={() => setDraft(null)}
        className="ma-providers__endpoint-dialog"
      >
        {draft !== null && (
          <div className="ma-providers__endpoint-form">
            <Input
              label="端点 ID"
              labelWidth={FIELD_LABEL_WIDTH}
              value={draft.id}
              disabled={!draft.creating}
              placeholder="deepseek-official"
              onChange={(event) => updateDraft({ id: event.target.value })}
            />
            <Input
              label="名称"
              labelWidth={FIELD_LABEL_WIDTH}
              value={draft.name}
              placeholder="DeepSeek 官方 API"
              onChange={(event) => updateDraft({ name: event.target.value })}
            />
            <label className="ma-providers__field">
              <span className="ma-providers__field-label">协议</span>
              <select
                className="ma-providers__select"
                value={draft.protocol}
                onChange={(event) => updateDraft({ protocol: event.target.value })}
              >
                <option value={PROTOCOL_OPENAI}>OpenAI 兼容</option>
                <option value={PROTOCOL_ANTHROPIC}>Anthropic 兼容</option>
              </select>
            </label>
            <Input
              label="接口地址"
              labelWidth={FIELD_LABEL_WIDTH}
              value={draft.baseUrl}
              placeholder="https://api.deepseek.com/v1"
              onChange={(event) => updateDraft({ baseUrl: event.target.value })}
            />
            <Input
              label="API Key"
              type="password"
              labelWidth={FIELD_LABEL_WIDTH}
              value={draft.apiKey}
              autoComplete="off"
              placeholder={draft.creating ? '保存后加密写入本机凭据库' : '留空表示保留原加密 Key'}
              onChange={(event) => updateDraft({ apiKey: event.target.value })}
            />
            <label className="ma-providers__field">
              <span className="ma-providers__field-label">默认推理强度</span>
              <select
                className="ma-providers__select"
                value={draft.defaultReasoning}
                onChange={(event) => updateDraft({ defaultReasoning: event.target.value })}
              >
                {REASONING_ITEMS.map((value) => (
                  <option key={value} value={value}>
                    {value === '' ? '不指定' : value}
                  </option>
                ))}
              </select>
            </label>
            <label className="ma-providers__check">
              <input
                type="checkbox"
                checked={draft.supportsBalance}
                onChange={(event) => updateDraft({ supportsBalance: event.target.checked })}
              />
              <span>支持余额查询</span>
            </label>

            <div className="ma-providers__endpoint-model-editor">
              <div className="ma-providers__endpoint-model-head">
                <span>模型清单（{draft.models.length}）</span>
                <span className="ma-providers__spacer" />
                <Button size="sm" variant="secondary" loading={pulling} onClick={() => void pullModels()}>
                  从上游拉取模型
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  icon={<Plus size={13} />}
                  onClick={() => updateDraft({ models: [...draft.models, { id: '', name: '', contextWindow: 0, reasoning: '' }] })}
                >
                  添加模型
                </Button>
              </div>
              {draft.models.length === 0 && (
                <div className="ma-providers__model-empty">尚未配置模型，可从上游拉取或手动添加。</div>
              )}
              {draft.models.map((model, index) => (
                <div key={index} className="ma-providers__endpoint-model-row">
                  <input
                    className="ma-providers__input"
                    aria-label="模型 ID"
                    placeholder="模型 ID"
                    value={model.id}
                    onChange={(event) => updateModel(index, { id: event.target.value })}
                  />
                  <input
                    className="ma-providers__input"
                    aria-label="模型名称"
                    placeholder="展示名"
                    value={model.name}
                    onChange={(event) => updateModel(index, { name: event.target.value })}
                  />
                  <input
                    className="ma-providers__input"
                    aria-label="上下文窗口"
                    type="number"
                    min={0}
                    placeholder="上下文窗口"
                    value={model.contextWindow === 0 ? '' : model.contextWindow}
                    onChange={(event) => updateModel(index, { contextWindow: Number.parseInt(event.target.value, 10) || 0 })}
                  />
                  <select
                    className="ma-providers__select"
                    aria-label="模型推理强度"
                    value={model.reasoning}
                    onChange={(event) => updateModel(index, { reasoning: event.target.value })}
                  >
                    {REASONING_ITEMS.map((value) => (
                      <option key={value} value={value}>
                        {value === '' ? '沿用默认' : value}
                      </option>
                    ))}
                  </select>
                  <button
                    type="button"
                    className="ma-providers__model-remove"
                    aria-label={`删除模型 ${model.id === '' ? index + 1 : model.id}`}
                    onClick={() => updateDraft({ models: draft.models.filter((_, i) => i !== index) })}
                  >
                    <X size={13} />
                  </button>
                </div>
              ))}
            </div>

            <div className="ma-providers__endpoint-test">
              <Button size="sm" variant="secondary" loading={testing} onClick={() => void testDraft()}>
                测试连接
              </Button>
              <span className="ma-providers__endpoint-test-hint">保存前可先验证地址与 Key 是否可用。</span>
            </div>

            {testNote !== null && (
              <div className={`ma-providers__notice ma-providers__notice--${testNote.tone}`}>
                <span>{testNote.text}</span>
              </div>
            )}
            {formError !== '' && (
              <div className="ma-providers__notice ma-providers__notice--err">
                <AlertTriangle size={14} />
                <span>{formError}</span>
              </div>
            )}
          </div>
        )}
      </Dialog>

      <Dialog
        open={deleteTarget !== null}
        title="删除端点"
        confirmLabel={deleting ? '正在删除…' : '确认删除'}
        confirmVariant="danger"
        confirmDisabled={deleting}
        onConfirm={() => void confirmDelete()}
        onCancel={() => setDeleteTarget(null)}
      >
        <div className="ma-providers__confirm">
          <p>
            即将删除端点 <strong>{deleteTarget?.name ?? ''}</strong>（{deleteTarget?.id ?? ''}）。
          </p>
          <p>端点配置与本机加密保存的 API Key 会一并删除且不可撤销。</p>
        </div>
      </Dialog>
    </div>
  );
}
