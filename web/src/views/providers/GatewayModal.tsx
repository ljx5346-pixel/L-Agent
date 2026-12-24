/**
 * 本地网关管理弹窗（对照 JetHub GatewayPanel）：
 * - 展示网关运行态、监听地址/端口与密钥文件路径，提供「启用网关」与「允许局域网访问」两个实时开关；
 * - API Key 支持显示明文 / 隐藏切换与一键复制；
 * - 内置「可用模型 (/v1/models)」与「思考档位 (/v1/reasoning-efforts)」两个查看器，
 *   支持按供应商卡片折叠、关键词搜索、图片多模态能力标与一键复制。
 * RPC 契约对齐 internal/api/api.go 与 internal/daemon/providers.go。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { getGatewayEfforts, getGatewayModels, updateGateway } from '../../api/client';
import { errorText, parseGatewayEffortsResult, parseGatewayModelsResult } from '../../api/parse';
import type {
  GatewayModelEntry,
  GatewayModelReasoningEfforts,
  GatewayProviderModels,
  GatewayReasoningEffort,
  GatewayStatus,
  ProvidersGatewayEffortsResult,
  ProvidersGatewayModelsResult,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Check,
  ChevronDown,
  ChevronRight,
  Copy,
  Globe,
  Key,
  Loader2,
  RefreshCw,
  Search,
  Tag,
  Terminal,
  X,
} from '../../components';

/** 网关模型清单的卡片默认展开上限：超过该条数的供应商卡片默认折叠，避免弹窗撑成长条。 */
const MODEL_CARD_AUTOCOLLAPSE_AT = 24;

type ViewerTab = 'models' | 'efforts';

interface ProviderGroup<T> {
  provider: string;
  label: string;
  error: string;
  entries: T[];
  toggled: boolean | undefined;
}

/** 把网关模型条目按 provider 归组；顺序保持后端返回的原序。 */
function groupGatewayModels(providers: readonly GatewayProviderModels[]): ProviderGroup<GatewayModelEntry>[] {
  return providers.map((group) => ({
    provider: group.provider,
    label: group.displayName !== '' ? group.displayName : group.provider,
    error: group.error ?? '',
    entries: group.models,
    toggled: undefined,
  }));
}

/** 把思考档位对照行按 provider 归组：模型 ID 形如 <provider>/<model>，无前缀时归入未标注卡片。 */
function groupEfforts(
  data: readonly GatewayModelReasoningEfforts[],
  providerLabel: (provider: string) => string,
): ProviderGroup<EffortRow>[] {
  const groups = new Map<string, ProviderGroup<EffortRow>>();
  for (const model of data) {
    const rows = effortRowsOf(model);
    if (rows.length === 0) {
      // 未声明任何档位的模型不占表行，与「不知道」和「一个都没有」是两件事的口径一致。
      continue;
    }
    for (const row of rows) {
      const provider = splitProvider(row.id);
      let group = groups.get(provider);
      if (!group) {
        group = {
          provider,
          label: provider === '' ? '（未标注供应商）' : providerLabel(provider),
          error: '',
          entries: [],
          toggled: undefined,
        };
        groups.set(provider, group);
      }
      group.entries.push(row);
    }
  }
  return [...groups.values()];
}

function splitProvider(id: string): string {
  const index = id.indexOf('/');
  return index > 0 ? id.slice(0, index) : '';
}

interface EffortRow {
  id: string;
  declared: string;
  fill: string;
  lossy: boolean;
  efforts: GatewayReasoningEffort[];
  defaultEffort: string;
}

function effortRowsOf(model: GatewayModelReasoningEfforts): EffortRow[] {
  if (model.efforts.length === 0) {
    return [];
  }
  return [
    {
      id: model.id,
      declared: model.efforts.map((effort) => `${effort.id}（${effort.name}）`).join(' · '),
      fill: model.openai_efforts.join(', '),
      // 真实档位 id 与应填的规范名不一致（或未登记规范名）时，客户端侧会显示不同名字，需标出来提醒。
      lossy: model.efforts.some((effort) => effort.canonical === undefined || effort.canonical !== effort.id),
      efforts: model.efforts,
      defaultEffort: model.default ?? '',
    },
  ];
}

function matchesModelQuery(entry: GatewayModelEntry, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q === '') {
    return true;
  }
  return `${entry.id} ${entry.name} ${entry.model} ${entry.provider}`.toLowerCase().includes(q);
}

function matchesEffortQuery(row: EffortRow, query: string): boolean {
  const q = query.trim().toLowerCase();
  if (q === '') {
    return true;
  }
  return `${row.id} ${row.declared} ${row.fill}`.toLowerCase().includes(q);
}

/** 卡片展开判定：用户显式点过优先；有搜索词时一律展开；否则超过阈值才默认折叠。 */
function cardExpanded(total: number, toggled: boolean | undefined, searching: boolean): boolean {
  if (toggled !== undefined) {
    return toggled;
  }
  if (searching) {
    return true;
  }
  return total <= MODEL_CARD_AUTOCOLLAPSE_AT;
}

function formatContextWindow(value: number): string {
  if (value <= 0) {
    return '';
  }
  if (value >= 1000) {
    return `${Math.round(value / 1000)}K 上下文`;
  }
  return `${value} 上下文`;
}

function formatEndpoint(status: GatewayStatus): string {
  if (status.baseUrl !== '') {
    return status.baseUrl;
  }
  if (status.host !== '' && status.port > 0) {
    return `http://${status.host}:${status.port}/v1`;
  }
  return '';
}

function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    return navigator.clipboard.writeText(text).then(
      () => true,
      // WebView2 局部权限受限时回退到选区复制
      () => fallbackCopy(text),
    );
  }
  return Promise.resolve(fallbackCopy(text));
}

function fallbackCopy(text: string): boolean {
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

export interface GatewayModalProps {
  open: boolean;
  /** 来自 providers.overview / providers.gateway.update 的网关运行状态。 */
  status: GatewayStatus;
  providerName: (provider: string) => string;
  onClose: () => void;
  /** 开关热切换成功后回传最新状态，供父级刷新底栏与总览。 */
  onStatusChange: (next: GatewayStatus) => void;
  onNotify?: (title: string, body: string) => void;
}

export function GatewayModal({ open, status, providerName, onClose, onStatusChange, onNotify }: GatewayModalProps) {
  const [enabledBusy, setEnabledBusy] = useState(false);
  const [allowLanBusy, setAllowLanBusy] = useState(false);
  const [showToken, setShowToken] = useState(false);
  const [copiedToken, setCopiedToken] = useState(false);
  const [copiedId, setCopiedId] = useState('');
  const [viewerTab, setViewerTab] = useState<ViewerTab>('models');

  const [models, setModels] = useState<ProvidersGatewayModelsResult | null>(null);
  const [modelsLoading, setModelsLoading] = useState(false);
  const [modelsError, setModelsError] = useState('');
  const [modelsQuery, setModelsQuery] = useState('');
  const [modelToggles, setModelToggles] = useState<Record<string, boolean>>({});

  const [efforts, setEfforts] = useState<ProvidersGatewayEffortsResult | null>(null);
  const [effortsLoading, setEffortsLoading] = useState(false);
  const [effortsError, setEffortsError] = useState('');
  const [effortsQuery, setEffortsQuery] = useState('');
  const [effortToggles, setEffortToggles] = useState<Record<string, boolean>>({});

  const mountedRef = useRef(true);
  const copyTimerRef = useRef<number | null>(null);
  const modelsSeqRef = useRef(0);
  const effortsSeqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const loadModels = useCallback(async () => {
    const seq = modelsSeqRef.current + 1;
    modelsSeqRef.current = seq;
    setModelsLoading(true);
    setModelsError('');
    try {
      const raw = await getGatewayModels();
      if (!mountedRef.current || seq !== modelsSeqRef.current) {
        return;
      }
      setModels(parseGatewayModelsResult(raw));
    } catch (err) {
      if (mountedRef.current && seq === modelsSeqRef.current) {
        setModelsError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === modelsSeqRef.current) {
        setModelsLoading(false);
      }
    }
  }, []);

  const loadEfforts = useCallback(async () => {
    const seq = effortsSeqRef.current + 1;
    effortsSeqRef.current = seq;
    setEffortsLoading(true);
    setEffortsError('');
    try {
      const raw = await getGatewayEfforts();
      if (!mountedRef.current || seq !== effortsSeqRef.current) {
        return;
      }
      setEfforts(parseGatewayEffortsResult(raw));
    } catch (err) {
      if (mountedRef.current && seq === effortsSeqRef.current) {
        setEffortsError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === effortsSeqRef.current) {
        setEffortsLoading(false);
      }
    }
  }, []);

  // 弹窗每次打开都重置敏感展示态，并拉取两个查看器的数据。
  useEffect(() => {
    if (!open) {
      modelsSeqRef.current += 1;
      effortsSeqRef.current += 1;
      setShowToken(false);
      setCopiedToken(false);
      setCopiedId('');
      setViewerTab('models');
      setModels(null);
      setModelsError('');
      setModelsQuery('');
      setModelToggles({});
      setEfforts(null);
      setEffortsError('');
      setEffortsQuery('');
      setEffortToggles({});
      return;
    }
    void loadModels();
    void loadEfforts();
  }, [open, loadModels, loadEfforts]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      onClose();
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [open, onClose]);

  const handleToggleEnabled = useCallback(
    async (next: boolean) => {
      setEnabledBusy(true);
      try {
        const res = await updateGateway({ enabled: next });
        if (!mountedRef.current) {
          return;
        }
        onStatusChange(res.status);
        onNotify?.('网关开关已更新', next ? '已启用本地网关，监听地址正在热切换。' : '已关闭本地网关。');
      } catch (err) {
        onNotify?.('切换网关开关失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setEnabledBusy(false);
        }
      }
    },
    [onStatusChange, onNotify],
  );

  const handleToggleAllowLan = useCallback(
    async (next: boolean) => {
      setAllowLanBusy(true);
      try {
        const res = await updateGateway({ allowLan: next });
        if (!mountedRef.current) {
          return;
        }
        onStatusChange(res.status);
        onNotify?.(
          '局域网访问已更新',
          next ? '已允许局域网访问（监听 0.0.0.0），隔离只靠 API Key。' : '已恢复只监听本机回环地址。',
        );
      } catch (err) {
        onNotify?.('切换局域网访问失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setAllowLanBusy(false);
        }
      }
    },
    [onStatusChange, onNotify],
  );

  const flashCopied = (key: string) => {
    setCopiedId(key);
    if (copyTimerRef.current !== null) {
      window.clearTimeout(copyTimerRef.current);
    }
    copyTimerRef.current = window.setTimeout(() => {
      copyTimerRef.current = null;
      if (mountedRef.current) {
        setCopiedId('');
      }
    }, 1800);
  };

  const handleCopy = useCallback((key: string, text: string) => {
    void copyTextToClipboard(text).then((ok) => {
      if (ok && mountedRef.current) {
        flashCopied(key);
      }
    });
  }, []);

  const handleCopyToken = useCallback(() => {
    void copyTextToClipboard(status.token).then((ok) => {
      if (!ok || !mountedRef.current) {
        return;
      }
      setCopiedToken(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        if (mountedRef.current) {
          setCopiedToken(false);
        }
      }, 1800);
    });
  }, [status.token]);

  const modelGroups = useMemo(
    () => (models === null ? [] : groupGatewayModels(models.providers)),
    [models],
  );
  const effortsGroups = useMemo(
    () => (efforts === null ? [] : groupEfforts(efforts.data, providerName)),
    [efforts, providerName],
  );

  const modelsSearching = modelsQuery.trim() !== '';
  const filteredModelGroups = useMemo(
    () =>
      modelGroups
        .map((group) => ({
          ...group,
          entries: group.entries.filter((entry) => matchesModelQuery(entry, modelsQuery)),
        }))
        .filter((group) => group.entries.length > 0 || group.error !== ''),
    [modelGroups, modelsQuery],
  );

  const effortsSearching = effortsQuery.trim() !== '';
  const filteredEffortGroups = useMemo(
    () =>
      effortsGroups
        .map((group) => ({
          ...group,
          entries: group.entries.filter((row) => matchesEffortQuery(row, effortsQuery)),
        }))
        .filter((group) => group.entries.length > 0),
    [effortsGroups, effortsQuery],
  );

  const allModelIds = useMemo(
    () => filteredModelGroups.flatMap((group) => group.entries.map((entry) => entry.id)),
    [filteredModelGroups],
  );

  const effortsText = useMemo(
    () =>
      filteredEffortGroups
        .flatMap((group) => group.entries)
        .map((row) => [row.id, `  真实档位：${row.declared}`, `  客户端该填：${row.fill}`].join('\n'))
        .join('\n\n'),
    [filteredEffortGroups],
  );

  if (!open) {
    return null;
  }

  const endpoint = formatEndpoint(status);
  const runningLabel = status.running ? '运行中' : status.enabled ? '启动失败' : '未启用';
  const runningTone = status.running ? 'ok' : status.enabled ? 'err' : 'neutral';
  const busy = enabledBusy || allowLanBusy;

  return (
    <div
      className="ma-scrim"
      role="presentation"
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          onClose();
        }
      }}
    >
      <div className="ma-dialog ma-providers__gateway-dialog" role="dialog" aria-modal aria-label="本地网关">
        <header className="ma-dialog__header">
          <h3 className="ma-dialog__title">本地网关</h3>
          <button type="button" className="ma-dialog__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-dialog__body ma-providers__gateway-body">
          <section className="ma-providers__gateway-summary">
            <div className="ma-providers__gateway-row">
              <Terminal size={15} />
              <span>运行态</span>
              <Tag variant={runningTone}>{runningLabel}</Tag>
              <span className="ma-providers__spacer" />
              <code className="ma-providers__gateway-endpoint">{endpoint === '' ? '未监听' : endpoint}</code>
              {endpoint !== '' && (
                <Button
                  size="sm"
                  variant="secondary"
                  icon={copiedId === 'baseUrl' ? <Check size={13} /> : <Copy size={13} />}
                  onClick={() => handleCopy('baseUrl', endpoint)}
                >
                  {copiedId === 'baseUrl' ? '已复制' : '复制地址'}
                </Button>
              )}
            </div>
            <div className="ma-providers__gateway-meta">
              <span>
                监听地址：<code>{status.host === '' ? '—' : status.host}</code>
              </span>
              <span>
                端口：<code>{status.port > 0 ? status.port : '—'}</code>
              </span>
              <span title={status.apiKeyFile}>
                密钥文件：<code>{status.apiKeyFile === '' ? '—' : status.apiKeyFile}</code>
              </span>
            </div>
            {status.error !== '' && (
              <div className="ma-providers__notice ma-providers__notice--err">
                <AlertTriangle size={14} />
                <span>网关启动失败：{status.error}</span>
              </div>
            )}
            <div className="ma-providers__gateway-switches">
              <label className="ma-providers__gateway-switch">
                <span className="ma-providers__switch-label">启用网关</span>
                <button
                  type="button"
                  role="switch"
                  aria-checked={status.enabled}
                  aria-label="启用网关"
                  className={['ma-providers__switch', status.enabled ? 'ma-providers__switch--on' : ''].filter(Boolean).join(' ')}
                  disabled={busy}
                  onClick={() => void handleToggleEnabled(!status.enabled)}
                >
                  <span className="ma-providers__switch-thumb" aria-hidden="true" />
                </button>
                <span className="ma-providers__gateway-switch-hint">
                  {status.enabled ? '已选择开启；启动失败时会在这里显示原因。' : '关闭后不会监听任何端口。'}
                </span>
              </label>
              <label className="ma-providers__gateway-switch">
                <span className="ma-providers__switch-label">
                  <Globe size={12} /> 允许局域网访问 (allow_lan)
                </span>
                <button
                  type="button"
                  role="switch"
                  aria-checked={status.allowLan}
                  aria-label="允许局域网访问"
                  className={['ma-providers__switch', status.allowLan ? 'ma-providers__switch--on' : ''].filter(Boolean).join(' ')}
                  disabled={busy}
                  onClick={() => void handleToggleAllowLan(!status.allowLan)}
                >
                  <span className="ma-providers__switch-thumb" aria-hidden="true" />
                </button>
                <span className="ma-providers__gateway-switch-hint">
                  {status.allowLan && status.running
                    ? '已监听全部网卡（0.0.0.0）：同一局域网内的设备都能连到网关，隔离只靠 API Key，不要配置进浏览器端工具或扩展。'
                    : status.allowLan
                      ? '已选择允许局域网访问（0.0.0.0），但网关当前没有在监听：打开网关总开关后才会真正绑定全部网卡。'
                      : '默认只绑定 127.0.0.1，仅本机能访问。打开后网关改绑 0.0.0.0，同一局域网内的设备可凭 API Key 连到网关。'}
                </span>
              </label>
            </div>
          </section>

          <section className="ma-providers__gateway-key">
            <div className="ma-providers__gateway-row">
              <Key size={15} />
              <span className="ma-providers__switch-label">API Key</span>
              <code className="ma-providers__gateway-token" title={showToken ? undefined : status.tokenMasked}>
                {showToken ? status.token || '—' : status.tokenMasked === '' ? '—' : `••••${status.tokenMasked.slice(-4)}`}
              </code>
              <span className="ma-providers__spacer" />
              <Button
                size="sm"
                variant="secondary"
                onClick={() => setShowToken((prev) => !prev)}
                disabled={status.token === ''}
              >
                {showToken ? '隐藏' : '显示明文'}
              </Button>
              <Button
                size="sm"
                variant="secondary"
                icon={copiedToken ? <Check size={13} /> : <Copy size={13} />}
                disabled={status.token === ''}
                onClick={handleCopyToken}
              >
                {copiedToken ? '已复制' : '复制'}
              </Button>
            </div>
            <p className="ma-providers__backup-hint">
              设置页会被截图或投屏，默认只显示脱敏令牌；仅在需要粘贴给客户端时点「显示明文」。
            </p>
          </section>

          <section className="ma-providers__gateway-viewer">
            <div className="ma-providers__segmented" role="tablist" aria-label="网关查看器">
              <button
                type="button"
                role="tab"
                aria-selected={viewerTab === 'models'}
                className={['ma-providers__segmented-btn', viewerTab === 'models' ? 'ma-providers__segmented-btn--active' : '']
                  .filter(Boolean)
                  .join(' ')}
                onClick={() => setViewerTab('models')}
              >
                可用模型 (/v1/models)
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={viewerTab === 'efforts'}
                className={['ma-providers__segmented-btn', viewerTab === 'efforts' ? 'ma-providers__segmented-btn--active' : '']
                  .filter(Boolean)
                  .join(' ')}
                onClick={() => setViewerTab('efforts')}
              >
                思考档位 (/v1/reasoning-efforts)
              </button>
            </div>

            {viewerTab === 'models' && (
              <div className="ma-providers__gateway-pane">
                <div className="ma-providers__models-bar">
                  <label className="ma-providers__models-search">
                    <Search size={13} />
                    <input
                      aria-label="搜索网关模型"
                      placeholder="搜索模型 ID 或展示名"
                      value={modelsQuery}
                      onChange={(event) => setModelsQuery(event.target.value)}
                    />
                  </label>
                  <span className="ma-providers__spacer" />
                  <span className="ma-providers__logs-count">共 {allModelIds.length} 个模型</span>
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={copiedId === 'allModels' ? <Check size={13} /> : <Copy size={13} />}
                    disabled={allModelIds.length === 0}
                    title="每行一个完整模型 ID"
                    onClick={() => handleCopy('allModels', allModelIds.join('\n'))}
                  >
                    {copiedId === 'allModels' ? '已复制全部' : '复制全部'}
                  </Button>
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={<RefreshCw size={13} />}
                    loading={modelsLoading}
                    onClick={() => void loadModels()}
                  >
                    刷新
                  </Button>
                </div>
                {modelsError !== '' && (
                  <div className="ma-providers__notice ma-providers__notice--err">
                    <AlertTriangle size={14} />
                    <span>读取网关模型清单失败：{modelsError}</span>
                  </div>
                )}
                {models === null && modelsLoading ? (
                  <div className="ma-providers__placeholder">
                    <Loader2 size={13} />
                    <span>正在读取网关模型清单…</span>
                  </div>
                ) : filteredModelGroups.length === 0 ? (
                  <div className="ma-providers__placeholder">
                    {modelsSearching ? `没有匹配「${modelsQuery.trim()}」的模型。` : '当前没有可用模型。'}
                  </div>
                ) : (
                  filteredModelGroups.map((group) => {
                    const expanded = cardExpanded(
                      group.entries.length,
                      modelToggles[group.provider],
                      modelsSearching,
                    );
                    const visionCount = group.entries.filter((entry) => entry.supports_vision).length;
                    return (
                      <section key={group.provider} className="ma-providers__models-group">
                        <header className="ma-providers__models-head">
                          <button
                            type="button"
                            className="ma-providers__models-fold"
                            aria-expanded={expanded}
                            aria-label={`${expanded ? '折叠' : '展开'} ${group.label}`}
                            onClick={() =>
                              setModelToggles((prev) => ({ ...prev, [group.provider]: !expanded }))
                            }
                          >
                            {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                          </button>
                          <span className="ma-providers__models-name">{group.label}</span>
                          <Tag variant="neutral">{group.entries.length}</Tag>
                          {visionCount > 0 && <Tag variant="accent">图片 {visionCount}</Tag>}
                          <span className="ma-providers__spacer" />
                          <Button
                            size="sm"
                            variant="secondary"
                            icon={copiedId === `provider:${group.provider}` ? <Check size={13} /> : <Copy size={13} />}
                            title="每行一个完整模型 ID"
                            onClick={() => handleCopy(`provider:${group.provider}`, group.entries.map((entry) => entry.id).join('\n'))}
                          >
                            {copiedId === `provider:${group.provider}` ? '已复制' : '复制本组 ID'}
                          </Button>
                        </header>
                        {group.error !== '' && (
                          <div className="ma-providers__notice ma-providers__notice--warn">
                            <AlertTriangle size={14} />
                            <span>{group.error}</span>
                          </div>
                        )}
                        {expanded && (
                          <ul className="ma-providers__models-list">
                            {group.entries.map((entry) => (
                              <li key={entry.id} className="ma-providers__model-row">
                                <span className="ma-providers__model-row-name">{entry.name === '' ? entry.id : entry.name}</span>
                                <code className="ma-providers__model-row-id">{entry.id}</code>
                                {entry.supports_vision && <Tag variant="accent">图片多模态</Tag>}
                                {entry.supports_tools && <Tag variant="ok">工具调用</Tag>}
                                {entry.context_window > 0 && (
                                  <span className="ma-providers__model-row-meta">{formatContextWindow(entry.context_window)}</span>
                                )}
                                <span className="ma-providers__spacer" />
                                <Button
                                  size="sm"
                                  variant="secondary"
                                  icon={copiedId === `model:${entry.id}` ? <Check size={13} /> : <Copy size={13} />}
                                  title="复制完整模型 ID"
                                  onClick={() => handleCopy(`model:${entry.id}`, entry.id)}
                                >
                                  {copiedId === `model:${entry.id}` ? '已复制' : '复制'}
                                </Button>
                              </li>
                            ))}
                          </ul>
                        )}
                      </section>
                    );
                  })
                )}
              </div>
            )}

            {viewerTab === 'efforts' && (
              <div className="ma-providers__gateway-pane">
                <div className="ma-providers__models-bar">
                  <label className="ma-providers__models-search">
                    <Search size={13} />
                    <input
                      aria-label="搜索思考档位"
                      placeholder="搜索模型 ID、展示名或档位名"
                      value={effortsQuery}
                      onChange={(event) => setEffortsQuery(event.target.value)}
                    />
                  </label>
                  <span className="ma-providers__spacer" />
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={copiedId === 'allEfforts' ? <Check size={13} /> : <Copy size={13} />}
                    disabled={effortsText === ''}
                    title="完整模型 ID + 真实档位 + 客户端该填"
                    onClick={() => handleCopy('allEfforts', effortsText)}
                  >
                    {copiedId === 'allEfforts' ? '已复制全部' : '复制对照表'}
                  </Button>
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={<RefreshCw size={13} />}
                    loading={effortsLoading}
                    onClick={() => void loadEfforts()}
                  >
                    刷新
                  </Button>
                </div>
                {effortsError !== '' && (
                  <div className="ma-providers__notice ma-providers__notice--err">
                    <AlertTriangle size={14} />
                    <span>读取思考档位对照表失败：{effortsError}</span>
                  </div>
                )}
                <p className="ma-providers__backup-hint">
                  这张表只含已开启的模型；「真实档位」是网关下发的 wire 值，「客户端该填」是 OpenAI 协议的规范档位名，未登记的档位名称会被拒绝。
                </p>
                {efforts === null && effortsLoading ? (
                  <div className="ma-providers__placeholder">
                    <Loader2 size={13} />
                    <span>正在读取思考档位对照表…</span>
                  </div>
                ) : filteredEffortGroups.length === 0 ? (
                  <div className="ma-providers__placeholder">
                    {effortsSearching
                      ? `没有匹配「${effortsQuery.trim()}」的模型。搜索会匹配模型 ID、展示名与档位名。`
                      : '当前已开启的模型都没声明思考档位。'}
                  </div>
                ) : (
                  filteredEffortGroups.map((group) => {
                    const expanded = cardExpanded(group.entries.length, effortToggles[group.provider], effortsSearching);
                    return (
                      <section key={group.provider} className="ma-providers__models-group">
                        <header className="ma-providers__models-head">
                          <button
                            type="button"
                            className="ma-providers__models-fold"
                            aria-expanded={expanded}
                            aria-label={`${expanded ? '折叠' : '展开'} ${group.label}`}
                            onClick={() =>
                              setEffortToggles((prev) => ({ ...prev, [group.provider]: !expanded }))
                            }
                          >
                            {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                          </button>
                          <span className="ma-providers__models-name">{group.label}</span>
                          <Tag variant="neutral">{group.entries.length}</Tag>
                          <span className="ma-providers__spacer" />
                          <Button
                            size="sm"
                            variant="secondary"
                            icon={copiedId === `efforts:${group.provider}` ? <Check size={13} /> : <Copy size={13} />}
                            onClick={() =>
                              handleCopy(
                                `efforts:${group.provider}`,
                                group.entries
                                  .map((row) => [row.id, `  真实档位：${row.declared}`, `  客户端该填：${row.fill}`].join('\n'))
                                  .join('\n\n'),
                              )
                            }
                          >
                            {copiedId === `efforts:${group.provider}` ? '已复制' : '复制本组'}
                          </Button>
                        </header>
                        {expanded && (
                          <ul className="ma-providers__models-list">
                            {group.entries.map((row) => (
                              <li key={row.id} className="ma-providers__model-row ma-providers__effort-row">
                                <code className="ma-providers__model-row-id">{row.id}</code>
                                {row.lossy && <Tag variant="warn">需对照</Tag>}
                                {row.defaultEffort !== '' && <Tag variant="neutral">默认 {row.defaultEffort}</Tag>}
                                <span className="ma-providers__effort-declared">真实档位：{row.declared}</span>
                                <span className="ma-providers__effort-fill">客户端该填：{row.fill === '' ? '—' : row.fill}</span>
                                <span className="ma-providers__spacer" />
                                <Button
                                  size="sm"
                                  variant="secondary"
                                  icon={copiedId === `effort:${row.id}` ? <Check size={13} /> : <Copy size={13} />}
                                  title="复制完整模型 ID"
                                  onClick={() => handleCopy(`effort:${row.id}`, row.id)}
                                >
                                  {copiedId === `effort:${row.id}` ? '已复制' : '复制 ID'}
                                </Button>
                              </li>
                            ))}
                          </ul>
                        )}
                      </section>
                    );
                  })
                )}
              </div>
            )}
          </section>
        </div>

        <footer className="ma-dialog__footer">
          <Button variant="secondary" onClick={onClose}>
            关闭
          </Button>
          <Button variant="primary" onClick={onClose}>
            完成
          </Button>
        </footer>
      </div>
    </div>
  );
}

/* 父级只从本模块引用网关查看器相关类型时可直接复用。 */
export type { GatewayStatus, ProvidersGatewayEffortsResult, ProvidersGatewayModelsResult };
