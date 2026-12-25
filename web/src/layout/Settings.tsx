import { createContext, useCallback, useEffect, useState } from 'react';
import { rpc } from '../api/client';
import { asRecord, errorText, parseMainAgentOptions, readNumber, readString } from '../api/parse';
import {
  RPC_METHODS,
  SKIN_NIGHT,
  SKIN_PAPER,
  SKIN_CELADON,
  type ApprovalPolicy,
  type MainAgentOptionsResult,
  type Skin,
  type StatusResult,
} from '../api/types';
import {
  Button,
  Command,
  FolderOpen,
  Info,
  Key,
  MessageSquare,
  Plug,
  RefreshCw,
  Settings,
  Sun,
  Tag,
  X,
} from '../components';
import { InfoTip } from '../components/InfoTip';
import { ExecutorsView } from '../views/executors/ExecutorsView';

export const DefaultApproval = createContext<ApprovalPolicy>('ask');

export type SettingsCategory =
  | 'general'
  | 'appearance'
  | 'session'
  | 'executors'
  | 'setup'
  | 'shortcuts'
  | 'about';

const SETTINGS_CATEGORIES: readonly { id: SettingsCategory; label: string; desc: string }[] = [
  { id: 'general', label: '常规', desc: '管理当前工作目录、渠道中心与工作区窗口布局' },
  { id: 'appearance', label: '外观', desc: '切换界面主题配色与工作区导航显示' },
  { id: 'session', label: '会话与 Agent', desc: '配置默认会话权限、Agent 档位与模型来源' },
  { id: 'executors', label: '下发器管理', desc: '查看已接入的执行器模板、档位评分并通过会话维护' },
  { id: 'setup', label: '项目初始化', desc: '检测工作目录的规范文档、Git、工具挂载与本机运行环境' },
  { id: 'shortcuts', label: '命令与快捷键', desc: '打开命令面板或查看全部工作区与窗口快捷键' },
  { id: 'about', label: '关于', desc: '查看本机 L (MyAgent) 守护进程版本与运行状态' },
];

const SKIN_OPTIONS: readonly {
  id: Skin;
  label: string;
  desc: string;
  previewBg: string;
  previewSidebar: string;
  previewAccent: string;
  previewBorder: string;
}[] = [
  {
    id: SKIN_PAPER,
    label: '纸白',
    desc: '经典浅色，高对比度清晰耐看',
    previewBg: '#ffffff',
    previewSidebar: '#f5f6fa',
    previewAccent: '#635bff',
    previewBorder: '#e2e5ef',
  },
  {
    id: SKIN_CELADON,
    label: '青瓷',
    desc: '柔和青灰浅色，长时间阅读护眼',
    previewBg: '#f6faf8',
    previewSidebar: '#eaf3ef',
    previewAccent: '#2c8a72',
    previewBorder: '#d3e3dc',
  },
  {
    id: SKIN_NIGHT,
    label: '夜航',
    desc: '低眩光深色，适合夜间专注开发',
    previewBg: '#161922',
    previewSidebar: '#10131a',
    previewAccent: '#818cf8',
    previewBorder: '#2a3040',
  },
];

function categoryIcon(id: SettingsCategory) {
  switch (id) {
    case 'general':
      return <Settings size={15} />;
    case 'appearance':
      return <Sun size={15} />;
    case 'session':
      return <MessageSquare size={15} />;
    case 'executors':
      return <Plug size={15} />;
    case 'setup':
      return <FolderOpen size={15} />;
    case 'shortcuts':
      return <Key size={15} />;
    case 'about':
      return <Info size={15} />;
  }
}

const labels = { ask: '按需审批', allowlist: '仅白名单', bypass: 'Full Access' };

function parseStatusResult(raw: unknown): StatusResult | null {
  const rec = asRecord(raw);
  const version = readString(rec?.version);
  const pid = readNumber(rec?.pid);
  const startedAt = readNumber(rec?.startedAt);
  const home = readString(rec?.home);
  if (version === undefined && pid === undefined && home === undefined) {
    return null;
  }
  return {
    version: version ?? '',
    pid: pid ?? 0,
    startedAt: startedAt ?? 0,
    home: home ?? '',
  };
}

const RPC_SYSTEM_FEATURES_GET = 'system_features.get';
const RPC_SYSTEM_FEATURES_SET = 'system_features.set';

interface SystemFeaturesResult {
  executorAdminTier: string;
  tiers: string[];
}

function parseSystemFeatures(raw: unknown): SystemFeaturesResult {
  const rec = asRecord(raw);
  const rawTiers = Array.isArray(rec?.tiers) ? rec.tiers : [];
  return {
    executorAdminTier: readString(rec?.executorAdminTier) ?? '',
    tiers: rawTiers.map((item) => (typeof item === 'string' ? item : '')).filter(Boolean),
  };
}

function formatStartedAt(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '—';
  }
  try {
    return new Date(ms).toLocaleString('zh-CN', { hour12: false });
  } catch {
    return '—';
  }
}

export function AccessSelect({ value, onChange, inherited, disabled }: {
  value: ApprovalPolicy | '';
  onChange: (value: ApprovalPolicy | '') => void;
  inherited?: ApprovalPolicy;
  disabled?: boolean;
}) {
  return (
    <select className="ma-composer__pill ma-composer__pill--btn"
      aria-label={inherited ? '当前会话权限' : '默认会话权限'}
      title="从下一轮对话生效。Full Access 自动允许工具调用，仍执行强制禁令"
      disabled={disabled} value={value}
      onChange={event => onChange(event.target.value as ApprovalPolicy | '')}>
      {inherited && <option value="">默认 · {labels[inherited]}</option>}
      {Object.entries(labels).map(([key, label]) => <option key={key} value={key}>{label}</option>)}
    </select>
  );
}

export interface SettingsPageProps {
  skin: Skin;
  policy: ApprovalPolicy;
  category: SettingsCategory;
  workspacePath: string;
  navCollapsed: boolean;
  onCategoryChange: (category: SettingsCategory) => void;
  onSkin: (skin: Skin) => void;
  onPolicy: (value: ApprovalPolicy) => void;
  onToggleNav: () => void;
  onSwitchWorkspace: () => void;
  onResetLayout: () => void;
  onOpenSetup: () => void;
  onOpenPalette: () => void;
  onOpenHelp: () => void;
  onOpenProviders: (tab: 'providers' | 'official' | 'balances' | 'usage') => void;
  onClose: () => void;
}

export function SettingsPage({
  skin,
  policy,
  category,
  workspacePath,
  navCollapsed,
  onCategoryChange,
  onSkin,
  onPolicy,
  onToggleNav,
  onSwitchWorkspace,
  onResetLayout,
  onOpenSetup,
  onOpenPalette,
  onOpenHelp,
  onOpenProviders,
  onClose,
}: SettingsPageProps) {
  const [agentOptions, setAgentOptions] = useState<MainAgentOptionsResult | null>(null);
  const [agentError, setAgentError] = useState('');
  const [systemFeatures, setSystemFeatures] = useState<SystemFeaturesResult | null>(null);
  const [featureTierError, setFeatureTierError] = useState('');
  const [featureTierSaving, setFeatureTierSaving] = useState(false);
  const [systemStatus, setSystemStatus] = useState<StatusResult | null>(null);
  const [aboutLoading, setAboutLoading] = useState(false);
  const [aboutError, setAboutError] = useState('');

  const loadAgentOptions = useCallback(async () => {
    setAgentError('');
    try {
      const res = await rpc(RPC_METHODS.MainAgentOptions);
      setAgentOptions(parseMainAgentOptions(res));
    } catch (err) {
      setAgentError(errorText(err));
    }
  }, []);

  const loadSystemFeatures = useCallback(async () => {
    setFeatureTierError('');
    try {
      const res = await rpc<Record<string, never>, SystemFeaturesResult>(RPC_SYSTEM_FEATURES_GET);
      setSystemFeatures(parseSystemFeatures(res));
    } catch (err) {
      setFeatureTierError(errorText(err));
    }
  }, []);

  const handleExecutorAdminTierChange = useCallback(async (nextTier: string) => {
    if (nextTier === '' || nextTier === systemFeatures?.executorAdminTier) {
      return;
    }
    setFeatureTierSaving(true);
    setFeatureTierError('');
    try {
      await rpc<{ executorAdminTier: string }, Record<string, never>>(
        RPC_SYSTEM_FEATURES_SET,
        { executorAdminTier: nextTier },
      );
      const refreshed = await rpc<Record<string, never>, SystemFeaturesResult>(RPC_SYSTEM_FEATURES_GET);
      setSystemFeatures(parseSystemFeatures(refreshed));
    } catch (err) {
      setFeatureTierError(errorText(err));
    } finally {
      setFeatureTierSaving(false);
    }
  }, [systemFeatures?.executorAdminTier]);

  const loadAbout = useCallback(async () => {
    setAboutLoading(true);
    setAboutError('');
    try {
      const res = await rpc(RPC_METHODS.SystemStatus);
      const parsed = parseStatusResult(res);
      if (!parsed) {
        setAboutError('服务端未返回有效的运行状态');
      } else {
        setSystemStatus(parsed);
      }
    } catch (err) {
      setAboutError(errorText(err));
    } finally {
      setAboutLoading(false);
    }
  }, []);

  useEffect(() => {
    if (category === 'session' && agentOptions === null && agentError === '') {
      void loadAgentOptions();
    }
    if (category === 'session' && systemFeatures === null && featureTierError === '') {
      void loadSystemFeatures();
    }
    if (category === 'about' && systemStatus === null && !aboutLoading && aboutError === '') {
      void loadAbout();
    }
  }, [
    category,
    agentOptions,
    agentError,
    systemFeatures,
    featureTierError,
    systemStatus,
    aboutLoading,
    aboutError,
    loadAgentOptions,
    loadSystemFeatures,
    loadAbout,
  ]);

  const tierNames = agentOptions?.tiers.map((tier) => tier.name).filter(Boolean) ?? [];
  const executorAdminTier = systemFeatures?.executorAdminTier ?? '';
  const currentCategory = SETTINGS_CATEGORIES.find((c) => c.id === category);

  return (
    <div className="ma-scrim" onClick={event => { if (event.target === event.currentTarget) onClose(); }}>
      <section className="ma-overlay ma-overlay--settings" role="dialog" aria-modal aria-label="设置">
        <header className="ma-overlay__header">
          <span className="ma-overlay__title-wrap"><Settings size={16} /><h3 className="ma-overlay__title">设置</h3></span>
          <button type="button" className="ma-overlay__close" aria-label="关闭" onClick={onClose}><X size={15} /></button>
        </header>

        <div className="ma-settings-shell">
          <nav className="ma-settings__nav" role="tablist" aria-orientation="vertical" aria-label="设置分类">
            {SETTINGS_CATEGORIES.map((item) => {
              const active = category === item.id;
              return (
                <button
                  key={item.id}
                  type="button"
                  role="tab"
                  aria-selected={active}
                  className={['ma-settings__nav-item', active ? 'ma-settings__nav-item--active' : ''].filter(Boolean).join(' ')}
                  onClick={() => onCategoryChange(item.id)}
                >
                  <span className="ma-settings__nav-icon" aria-hidden="true">{categoryIcon(item.id)}</span>
                  <span>{item.label}</span>
                </button>
              );
            })}
          </nav>

          <div
            className={['ma-settings__content', category === 'executors' ? 'ma-settings__content--fill' : ''].filter(Boolean).join(' ')}
            role="tabpanel"
            aria-label={currentCategory?.label}
          >
            {category !== 'executors' && currentCategory && (
              <header className="ma-settings__page-head">
                <h4 className="ma-settings__page-title">{currentCategory.label}</h4>
                <p className="ma-settings__page-desc">{currentCategory.desc}</p>
              </header>
            )}

            {category === 'general' && (
              <div className="ma-settings__section">
                <div className="ma-settings__group">
                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>当前工作目录</strong>
                      <span className="ma-settings__mono">{workspacePath || '尚未打开工作目录'}</span>
                    </div>
                    <Button size="sm" variant="secondary" icon={<FolderOpen size={13} />} onClick={onSwitchWorkspace}>
                      切换目录…
                    </Button>
                  </div>

                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>渠道与模型中心</strong>
                      <span>管理供应商账号、余额、官方 API 与本机网关</span>
                    </div>
                    <Button size="sm" variant="secondary" icon={<Plug size={13} />} onClick={() => onOpenProviders('providers')}>
                      打开渠道弹窗
                    </Button>
                  </div>

                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>工作区窗口布局</strong>
                      <span>将分屏与停靠窗口恢复为默认单会话布局</span>
                    </div>
                    <Button size="sm" variant="secondary" disabled={workspacePath === ''} onClick={onResetLayout}>
                      恢复默认布局
                    </Button>
                  </div>
                </div>
              </div>
            )}

            {category === 'appearance' && (
              <div className="ma-settings__section">
                <div className="ma-settings__card">
                  <div className="ma-settings__card-head">
                    <strong>界面主题</strong>
                    <span className="ma-settings__note">切换后立即生效</span>
                  </div>
                  <div className="ma-settings__skin-grid" role="radiogroup" aria-label="界面主题">
                    {SKIN_OPTIONS.map((opt) => {
                      const selected = skin === opt.id;
                      return (
                        <button
                          key={opt.id}
                          type="button"
                          role="radio"
                          aria-checked={selected}
                          className={['ma-settings__skin-card', selected ? 'ma-settings__skin-card--active' : ''].filter(Boolean).join(' ')}
                          onClick={() => onSkin(opt.id)}
                        >
                          <span
                            className="ma-settings__skin-preview"
                            style={{ backgroundColor: opt.previewBg, borderColor: opt.previewBorder }}
                            aria-hidden="true"
                          >
                            <span
                              className="ma-settings__skin-sidebar"
                              style={{ backgroundColor: opt.previewSidebar, borderRightColor: opt.previewBorder }}
                            />
                            <span className="ma-settings__skin-body">
                              <span className="ma-settings__skin-bar" style={{ backgroundColor: opt.previewAccent }} />
                              <span className="ma-settings__skin-line" style={{ backgroundColor: opt.previewBorder }} />
                              <span className="ma-settings__skin-line ma-settings__skin-line--short" style={{ backgroundColor: opt.previewBorder }} />
                            </span>
                          </span>
                          <span className="ma-settings__skin-meta">
                            <strong>{opt.label}</strong>
                            <span>{opt.desc}</span>
                          </span>
                        </button>
                      );
                    })}
                  </div>
                </div>

                <div className="ma-settings__group">
                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>左侧导航栏</strong>
                      <span>展开或收起工作区左侧导航栏（快捷键 Ctrl+B）</span>
                    </div>
                    <Button size="sm" variant="secondary" disabled={workspacePath === ''} onClick={onToggleNav} title="Ctrl+B">
                      {navCollapsed ? '展开导航' : '收起导航'}
                    </Button>
                  </div>
                </div>
              </div>
            )}

            {category === 'session' && (
              <div className="ma-settings__section">
                <div className="ma-settings__group">
                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>默认会话权限 <InfoTip text="按需审批会在执行写入等操作前询问；仅白名单会拒绝名单外的操作；Full Access 自动允许工具调用，仍执行强制禁令。单独指定权限的会话和执行器不受影响。" /></strong>
                      <span>更改自动保存，从下一轮对话生效</span>
                    </div>
                    <AccessSelect value={policy} onChange={value => { if (value) onPolicy(value); }} />
                  </div>

                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>模型来源配置</strong>
                      <span>配置聚合渠道、官方 API 密钥与可用模型</span>
                    </div>
                    <div className="ma-settings__actions">
                      <Button size="sm" variant="secondary" onClick={() => onOpenProviders('providers')}>
                        渠道中心
                      </Button>
                      <Button size="sm" variant="secondary" onClick={() => onOpenProviders('official')}>
                        官方 API
                      </Button>
                    </div>
                  </div>
                </div>

                <div className="ma-settings__card">
                  <div className="ma-settings__card-head">
                    <strong>已有 Agent 与档位配置</strong>
                    {(agentError !== '' || featureTierError !== '') && (
                      <Button
                        size="sm"
                        variant="secondary"
                        icon={<RefreshCw size={12} />}
                        onClick={() => {
                          if (agentError !== '') void loadAgentOptions();
                          if (featureTierError !== '') void loadSystemFeatures();
                        }}
                      >
                        重试
                      </Button>
                    )}
                  </div>
                  {agentError !== '' ? (
                    <p className="ma-settings__error">{agentError}</p>
                  ) : agentOptions === null ? (
                    <p className="ma-settings__note">正在读取配置…</p>
                  ) : (
                    <dl className="ma-settings__kv">
                      <dt>默认档位</dt>
                      <dd className="ma-settings__mono">{agentOptions.defaultTier || '未指定'}</dd>
                      <dt>下发器管理档位</dt>
                      <dd className="ma-settings__kv-inline">
                        <select
                          aria-label="下发器管理档位"
                          className="ma-settings__select"
                          disabled={featureTierSaving || tierNames.length === 0 || systemFeatures === null}
                          value={executorAdminTier}
                          onChange={(event) => void handleExecutorAdminTierChange(event.target.value)}
                        >
                          {executorAdminTier === '' && <option value="">未指定</option>}
                          {executorAdminTier !== '' && !tierNames.includes(executorAdminTier) && (
                            <option value={executorAdminTier}>{executorAdminTier}</option>
                          )}
                          {tierNames.map((name) => (
                            <option key={name} value={name}>{name}</option>
                          ))}
                        </select>
                        {featureTierSaving && <span className="ma-settings__note">保存中…</span>}
                        {featureTierError !== '' && <span className="ma-settings__error">{featureTierError}</span>}
                      </dd>
                      <dt>已配置档位数</dt>
                      <dd className="ma-settings__mono">{agentOptions.tiers.length}</dd>
                      <dt>默认注入技能</dt>
                      <dd>
                        {agentOptions.defaultSkills.length === 0 ? (
                          '无'
                        ) : (
                          <span className="ma-settings__tags">
                            {agentOptions.defaultSkills.map((s) => (
                              <Tag key={s} variant="neutral">{s}</Tag>
                            ))}
                          </span>
                        )}
                      </dd>
                      <dt>默认工具策略</dt>
                      <dd>{agentOptions.defaultTools.length === 0 ? '全部内置工具' : `${agentOptions.defaultTools.length} 项指定工具`}</dd>
                    </dl>
                  )}
                </div>
              </div>
            )}

            {category === 'executors' && (
              <div className="ma-settings__section ma-settings__section--wide ma-settings__section--fill">
                <ExecutorsView />
              </div>
            )}

            {category === 'setup' && (
              <div className="ma-settings__section">
                <div className="ma-settings__group">
                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>项目初始化与开发环境</strong>
                      <span>检查当前目录的规范文档、Git、工具挂载与本机运行环境（仅在点击后执行检测）</span>
                    </div>
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<FolderOpen size={13} />}
                      disabled={workspacePath === ''}
                      onClick={onOpenSetup}
                    >
                      打开项目初始化…
                    </Button>
                  </div>
                </div>
                <div className="ma-settings__card">
                  <div className="ma-settings__card-head">
                    <strong>检测范围</strong>
                  </div>
                  <dl className="ma-settings__kv">
                    <dt>目标工作目录</dt>
                    <dd className="ma-settings__mono">{workspacePath || '尚未打开工作目录，请先选择项目目录'}</dd>
                  </dl>
                </div>
              </div>
            )}

            {category === 'shortcuts' && (
              <div className="ma-settings__section">
                <div className="ma-settings__group">
                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>命令面板</strong>
                      <span>快速检索并执行工作区、视图与窗口操作（快捷键 Ctrl+P）</span>
                    </div>
                    <Button size="sm" variant="secondary" icon={<Command size={13} />} onClick={onOpenPalette}>
                      打开命令面板…
                    </Button>
                  </div>

                  <div className="ma-settings__item">
                    <div className="ma-settings__item-info">
                      <strong>快捷键帮助</strong>
                      <span>查看全部全局、窗口分屏与会话快捷键（快捷键 ?）</span>
                    </div>
                    <Button size="sm" variant="secondary" icon={<Key size={13} />} onClick={onOpenHelp}>
                      查看快捷键…
                    </Button>
                  </div>
                </div>
              </div>
            )}

            {category === 'about' && (
              <div className="ma-settings__section">
                <div className="ma-settings__card">
                  <div className="ma-settings__card-head">
                    <span className="ma-settings__about-brand">
                      <strong>L (MyAgent)</strong>
                      {systemStatus?.version && <Tag variant="accent">{systemStatus.version}</Tag>}
                    </span>
                    <Button size="sm" variant="secondary" icon={<RefreshCw size={12} />} loading={aboutLoading} onClick={() => void loadAbout()}>
                      刷新状态
                    </Button>
                  </div>
                  {aboutError !== '' && <p className="ma-settings__error">{aboutError}</p>}
                  {systemStatus && (
                    <dl className="ma-settings__kv">
                      <dt>服务端版本</dt>
                      <dd className="ma-settings__mono">{systemStatus.version || '未知'}</dd>
                      <dt>守护进程 PID</dt>
                      <dd className="ma-settings__mono">{systemStatus.pid > 0 ? String(systemStatus.pid) : '—'}</dd>
                      <dt>启动时间</dt>
                      <dd className="ma-settings__mono">{formatStartedAt(systemStatus.startedAt)}</dd>
                      <dt>数据目录</dt>
                      <dd className="ma-settings__mono">{systemStatus.home || '—'}</dd>
                    </dl>
                  )}
                </div>
              </div>
            )}
          </div>
        </div>
      </section>
    </div>
  );
}
