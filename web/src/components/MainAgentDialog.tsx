import { useCallback, useEffect, useMemo, useState } from 'react';
import { rpc } from '../api/client';
import { errorText, parseMainAgentOptions, parseSessionModels } from '../api/parse';
import {
  RPC_METHODS,
  type ExternalMainAgentPreset,
  type MainAgentOptionsResult,
} from '../api/types';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { AlertTriangle, Check, Cpu, RefreshCw, Terminal, Zap } from './Icons';
import { StatusGlyph } from './StatusGlyph';
import { Tag } from './Tag';
import { formatCommand } from '../utils/command';

export interface MyAgentSelection {
  tier: string;
  model?: { modelSource: string; modelId: string; reasoning: string };
  injectSkills: string[];
  allowTools: string[];
}

export interface MainAgentDialogProps {
  open: boolean;
  /** 正在创建会话或启动终端时禁用确认按钮，防止重复触发。 */
  submitting?: boolean;
  onSelectMyAgent: (selection: MyAgentSelection) => void;
  onSelectExternal: (preset: ExternalMainAgentPreset) => void;
  onClose: () => void;
}

type MainAgentKind = 'myagent' | 'external';

export function MainAgentDialog({
  open,
  submitting = false,
  onSelectMyAgent,
  onSelectExternal,
  onClose,
}: MainAgentDialogProps) {
  const [options, setOptions] = useState<MainAgentOptionsResult | null>(null);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState('');
  const [reloadNonce, setReloadNonce] = useState(0);

  const [kind, setKind] = useState<MainAgentKind>('myagent');
  const [selectedTier, setSelectedTier] = useState('');
  const [models, setModels] = useState<import('../api/types').SessionModelsResult | null>(null);
  const [selectedModel, setSelectedModel] = useState('');
  const [selectedSkills, setSelectedSkills] = useState<string[]>([]);
  const [selectedTools, setSelectedTools] = useState<string[]>([]);
  const [selectedPresetId, setSelectedPresetId] = useState('');

  useEffect(() => {
    if (!open) {
      return;
    }
    let cancelled = false;
    setLoading(true);
    setLoadError('');

    void (async () => {
      try {
        const [res, modelRaw] = await Promise.all([rpc(RPC_METHODS.MainAgentOptions), rpc(RPC_METHODS.SessionModels)]);
        const modelResult = parseSessionModels(modelRaw);
        if (!modelResult) throw new Error('模型清单不符合契约');
        if (cancelled) {
          return;
        }
        const parsed = parseMainAgentOptions(res);
        setOptions(parsed);
        setModels(modelResult);
        setSelectedModel('');

        const defaultTierValid = parsed.tiers.some((item) => item.name === parsed.defaultTier);
        const initialTier = defaultTierValid
          ? parsed.defaultTier
          : (parsed.tiers[0]?.name ?? '');
        setSelectedTier(initialTier);
        setSelectedSkills(parsed.defaultSkills);
        setSelectedTools(parsed.defaultTools);
        setSelectedPresetId(parsed.externalPresets[0]?.id ?? '');

        if (parsed.tiers.length === 0 && !(modelResult.aggregate?.length || modelResult.providers?.some((item) => item.models?.length) || modelResult.official?.some((item) => item.models?.length)) && parsed.externalPresets.length > 0) {
          setKind('external');
        } else {
          setKind('myagent');
        }
      } catch (err) {
        if (!cancelled) {
          setLoadError(errorText(err));
        }
      } finally {
        if (!cancelled) {
          setLoading(false);
        }
      }
    })();

    return () => {
      cancelled = true;
    };
  }, [open, reloadNonce]);

  const modelChoices = [
    ...(models?.aggregate ?? []).map((item) => ({ ...item, source: 'aggregate', group: '内置聚合' })),
    ...(models?.providers ?? []).flatMap((provider) => (provider.models ?? []).map((item) => ({ ...item, source: 'provider', group: provider.displayName }))),
    ...(models?.official ?? []).flatMap((endpoint) => (endpoint.models ?? []).map((item) => ({ ...item, source: 'official', group: `官方 API · ${endpoint.name}` }))),
  ];
  const tiers = options?.tiers ?? [];
  const defaultTier = options?.defaultTier ?? '';
  const defaultSkills = options?.defaultSkills ?? [];
  const defaultTools = options?.defaultTools ?? [];
  const externalPresets = options?.externalPresets ?? [];

  const selectedPreset = useMemo(
    () => externalPresets.find((item) => item.id === selectedPresetId) ?? null,
    [externalPresets, selectedPresetId],
  );

  const toggleSkill = useCallback((skill: string) => {
    setSelectedSkills((prev) =>
      prev.includes(skill) ? prev.filter((item) => item !== skill) : [...prev, skill],
    );
  }, []);

  const toggleTool = useCallback((tool: string) => {
    setSelectedTools((prev) =>
      prev.includes(tool) ? prev.filter((item) => item !== tool) : [...prev, tool],
    );
  }, []);

  const canConfirm = useMemo(() => {
    if (loading || submitting || loadError !== '' || !options) {
      return false;
    }
    if (kind === 'myagent') {
      return selectedTier !== '' || selectedModel !== '';
    }
    return selectedPreset !== null;
  }, [loading, submitting, loadError, options, kind, selectedTier, selectedPreset, selectedModel]);

  const handleConfirm = useCallback(() => {
    if (!canConfirm) {
      return;
    }
    if (kind === 'myagent') {
      onSelectMyAgent({
        tier: selectedModel ? '' : selectedTier,
        model: modelChoices.find((item) => `${item.source}:${item.id}` === selectedModel) ? (() => { const item = modelChoices.find((choice) => `${choice.source}:${choice.id}` === selectedModel)!; return { modelSource: item.source, modelId: item.id, reasoning: item.reasoning }; })() : undefined,
        injectSkills: selectedSkills,
        allowTools: selectedTools,
      });
      return;
    }
    if (selectedPreset) {
      onSelectExternal(selectedPreset);
    }
  }, [
    canConfirm,
    kind,
    onSelectExternal,
    onSelectMyAgent,
    selectedPreset,
    selectedSkills,
    selectedTier,
    selectedTools,
    selectedModel,
    modelChoices,
  ]);

  const confirmLabel = submitting
    ? '启动中…'
    : kind === 'myagent'
      ? '以 L 开工'
      : '在终端启动';

  return (
    <Dialog
      open={open}
      title={
        <span className="ma-main-agent__title">
          <Cpu size={16} className="ma-main-agent__title-icon" />
          <span>选择主Agent</span>
        </span>
      }
      confirmLabel={confirmLabel}
      cancelLabel="取消"
      confirmDisabled={!canConfirm}
      onConfirm={handleConfirm}
      onCancel={onClose}
      className="ma-main-agent-dialog"
    >
      <div className="ma-main-agent">
        <div className="ma-main-agent__tabs" role="tablist" aria-label="主Agent 类型">
          <button
            type="button"
            role="tab"
            aria-selected={kind === 'myagent'}
            className={[
              'ma-main-agent__tab',
              kind === 'myagent' ? 'ma-main-agent__tab--active' : '',
            ]
              .filter(Boolean)
              .join(' ')}
            onClick={() => setKind('myagent')}
          >
            <Cpu size={14} />
            <span>L（指定档位）</span>
          </button>
          <button
            type="button"
            role="tab"
            aria-selected={kind === 'external'}
            className={[
              'ma-main-agent__tab',
              kind === 'external' ? 'ma-main-agent__tab--active' : '',
            ]
              .filter(Boolean)
              .join(' ')}
            onClick={() => setKind('external')}
          >
            <Terminal size={14} />
            <span>外部工具</span>
          </button>
        </div>

        {loading && (
          <div className="ma-main-agent__state">
            <StatusGlyph status="loading" />
            <span>正在拉取可选主Agent 配置…</span>
          </div>
        )}

        {!loading && loadError !== '' && (
          <div className="ma-main-agent__error" role="alert">
            <AlertTriangle size={15} className="ma-main-agent__error-icon" />
            <span className="ma-main-agent__error-text">读取主Agent 选项失败：{loadError}</span>
            <Button
              variant="secondary"
              size="sm"
              icon={<RefreshCw size={12} />}
              onClick={() => setReloadNonce((prev) => prev + 1)}
            >
              重试
            </Button>
          </div>
        )}

        {!loading && loadError === '' && options && kind === 'myagent' && (
          <div className="ma-main-agent__panel" role="tabpanel" aria-label="L 选项">
            <section className="ma-main-agent__section">
              <div className="ma-main-agent__section-head">
                <span className="ma-main-agent__section-title">选择模型或档位</span>
                <span className="ma-main-agent__section-meta">{tiers.length} 个可用</span>
              </div>

              {modelChoices.length > 0 && <div className="ma-main-agent__list" role="radiogroup" aria-label="可用模型">{modelChoices.map((item) => { const key = `${item.source}:${item.id}`; return <button key={key} type="button" role="radio" aria-checked={selectedModel === key} className={`ma-main-agent__option ${selectedModel === key ? 'ma-main-agent__option--selected' : ''}`} onClick={() => { setSelectedModel(key); setSelectedTier(''); }}><span>{item.group} · {item.name} · {item.id} · {item.reasoning || '默认推理'}</span></button>; })}</div>}
              {tiers.length === 0 ? (
                <div className="ma-main-agent__empty">配置中暂无可用档位</div>
              ) : (
                <div className="ma-main-agent__list" role="radiogroup" aria-label="L 档位">
                  {tiers.map((tier) => {
                    const active = tier.name === selectedTier;
                    return (
                      <button
                        key={tier.name}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        className={[
                          'ma-main-agent__option',
                          active ? 'ma-main-agent__option--selected' : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        onClick={() => { setSelectedModel(''); setSelectedTier(tier.name); }}
                      >
                        <div className="ma-main-agent__option-top">
                          <span className="ma-main-agent__option-name">
                            <Zap size={13} className="ma-main-agent__option-icon" />
                            <span>{tier.name}</span>
                          </span>
                          <span className="ma-main-agent__option-tags">
                            {tier.name === defaultTier && <Tag variant="accent">默认</Tag>}
                            {tier.reasoning !== '' && (
                              <Tag variant="neutral">{tier.reasoning}</Tag>
                            )}
                          </span>
                        </div>
                        <div className="ma-main-agent__option-sub">
                          <span className="ma-main-agent__mono">{tier.model || '未指定模型'}</span>
                          {(tier.channel || tier.endpoint) && (
                            <span className="ma-main-agent__option-channel">
                              {tier.channel ? `供应商 · ${tier.channel}` : tier.model.startsWith('aggregate/') ? '内置聚合' : tier.model.startsWith('official:') ? '官方 API' : `端点 · ${tier.endpoint}`}
                            </span>
                          )}
                        </div>
                      </button>
                    );
                  })}
                </div>
              )}
            </section>

            <section className="ma-main-agent__section">
              <div className="ma-main-agent__section-head">
                <span className="ma-main-agent__section-title">默认注入环境</span>
                <span className="ma-main-agent__section-meta">可勾选调整或保留默认</span>
              </div>

              <div className="ma-main-agent__inject-box">
                <div className="ma-main-agent__inject-row">
                  <div className="ma-main-agent__inject-label">
                    <span>SKILL 列表</span>
                    {defaultSkills.length > 0 && (
                      <span className="ma-main-agent__inject-count">
                        {selectedSkills.length}/{defaultSkills.length}
                      </span>
                    )}
                  </div>
                  {defaultSkills.length === 0 ? (
                    <span className="ma-main-agent__inject-empty">未配置默认注入技能</span>
                  ) : (
                    <div className="ma-main-agent__chips" role="group" aria-label="默认注入技能">
                      {defaultSkills.map((skill) => {
                        const checked = selectedSkills.includes(skill);
                        return (
                          <label
                            key={skill}
                            className={[
                              'ma-main-agent__chip',
                              checked ? 'ma-main-agent__chip--checked' : '',
                            ]
                              .filter(Boolean)
                              .join(' ')}
                          >
                            <input
                              type="checkbox"
                              className="ma-main-agent__checkbox"
                              checked={checked}
                              onChange={() => toggleSkill(skill)}
                            />
                            <span className="ma-main-agent__chip-box" aria-hidden="true">
                              {checked && <Check size={11} />}
                            </span>
                            <span className="ma-main-agent__mono">{skill}</span>
                          </label>
                        );
                      })}
                    </div>
                  )}
                </div>

                <div className="ma-main-agent__inject-row">
                  <div className="ma-main-agent__inject-label">
                    <span>TOOL 列表</span>
                    {defaultTools.length > 0 && (
                      <span className="ma-main-agent__inject-count">
                        {selectedTools.length}/{defaultTools.length}
                      </span>
                    )}
                  </div>
                  {defaultTools.length === 0 ? (
                    <div className="ma-main-agent__inject-summary">
                      <Tag variant="ok">全部内置工具（含 dispatch）</Tag>
                    </div>
                  ) : (
                    <div className="ma-main-agent__chips" role="group" aria-label="默认放行工具">
                      {defaultTools.map((tool) => {
                        const checked = selectedTools.includes(tool);
                        return (
                          <label
                            key={tool}
                            className={[
                              'ma-main-agent__chip',
                              checked ? 'ma-main-agent__chip--checked' : '',
                            ]
                              .filter(Boolean)
                              .join(' ')}
                          >
                            <input
                              type="checkbox"
                              className="ma-main-agent__checkbox"
                              checked={checked}
                              onChange={() => toggleTool(tool)}
                            />
                            <span className="ma-main-agent__chip-box" aria-hidden="true">
                              {checked && <Check size={11} />}
                            </span>
                            <span className="ma-main-agent__mono">{tool}</span>
                          </label>
                        );
                      })}
                    </div>
                  )}
                </div>
              </div>
            </section>
          </div>
        )}

        {!loading && loadError === '' && options && kind === 'external' && (
          <div className="ma-main-agent__panel" role="tabpanel" aria-label="外部工具选项">
            <section className="ma-main-agent__section">
              <div className="ma-main-agent__section-head">
                <span className="ma-main-agent__section-title">外部主Agent 预设</span>
                <span className="ma-main-agent__section-meta">
                  将在当前工作目录内置终端新建标签启动
                </span>
              </div>

              {externalPresets.length === 0 ? (
                <div className="ma-main-agent__empty">配置中暂无外部主Agent 预设</div>
              ) : (
                <div
                  className="ma-main-agent__list"
                  role="radiogroup"
                  aria-label="外部主Agent 预设"
                >
                  {externalPresets.map((preset) => {
                    const active = preset.id === selectedPresetId;
                    const cmdLine = formatCommand(preset.command, preset.args);
                    return (
                      <button
                        key={preset.id}
                        type="button"
                        role="radio"
                        aria-checked={active}
                        className={[
                          'ma-main-agent__option',
                          active ? 'ma-main-agent__option--selected' : '',
                        ]
                          .filter(Boolean)
                          .join(' ')}
                        onClick={() => setSelectedPresetId(preset.id)}
                      >
                        <div className="ma-main-agent__option-top">
                          <span className="ma-main-agent__option-name">
                            <Terminal size={13} className="ma-main-agent__option-icon" />
                            <span>{preset.name}</span>
                          </span>
                          <span className="ma-main-agent__option-tags">
                            {preset.tool !== '' && <Tag variant="accent">{preset.tool}</Tag>}
                            {preset.model !== '' && (
                              <Tag variant="neutral" icon={<Cpu size={11} />}>
                                {preset.model}
                              </Tag>
                            )}
                          </span>
                        </div>
                        <div className="ma-main-agent__cmd" title={cmdLine}>
                          <span className="ma-main-agent__cmd-prompt" aria-hidden="true">
                            $
                          </span>
                          <span className="ma-main-agent__mono">{cmdLine || preset.command}</span>
                        </div>
                      </button>
                    );
                  })}
                </div>
              )}
            </section>
          </div>
        )}
      </div>
    </Dialog>
  );
}
