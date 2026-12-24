/**
 * 供应商模型管理弹窗：单供应商模型列表与跨供应商统一模型中心共用一套实现，
 * 区别只在 providers.models.list 是否限定渠道。支持关键词搜索、状态筛选、按计费分组、
 * 单条与批量开关，以及把被标记为 dead 的失效模型逐条或全部重新显示。
 * RPC 契约对齐 internal/daemon/providers.go。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  providersModelsClearDead,
  providersModelsList,
  providersModelsSetDisabled,
  providersModelsSetDisabledBatch,
} from '../../api/client';
import { errorText } from '../../api/parse';
import type { ProviderModelStatus } from '../../api/types';
import {
  AlertTriangle,
  Button,
  ChevronDown,
  ChevronRight,
  Loader2,
  RefreshCw,
  Search,
  Tag,
  X,
  type TagVariant,
} from '../../components';

type StatusFilter = 'all' | 'enabled' | 'disabled' | 'dead';

type BillingGroupKey = 'free' | 'regular' | 'dead';

interface Notice {
  tone: TagVariant;
  text: string;
}

interface ProviderGroup {
  provider: string;
  /** 单渠道拉取失败的原因；跨渠道模式下服务端按渠道逐个返回错误，不影响其余渠道。 */
  error: string;
  models: ProviderModelStatus[];
  collapsed: boolean;
}

interface ModelSection {
  key: BillingGroupKey;
  label: string;
  hint: string;
  models: ProviderModelStatus[];
}

const STATUS_ITEMS: readonly { key: StatusFilter; label: string }[] = [
  { key: 'all', label: '全部' },
  { key: 'enabled', label: '已启用' },
  { key: 'disabled', label: '已停用' },
  { key: 'dead', label: '已失效' },
];

export interface ModelManagerModalProps {
  open: boolean;
  /** 为空串表示跨供应商模型中心；非空表示只看这一家供应商的模型列表。 */
  provider: string;
  providerName: (provider: string) => string;
  onClose: () => void;
  /** 模型启停或失效恢复成功后触发，供父级刷新渠道卡片上的模型计数。 */
  onChanged: () => void;
}

/**
 * 失效模型在聚合与选路中一律被排除，把它单独归入「已失效」而不参与启停筛选，
 * 保证同一模型不会同时出现在多个状态分组里。
 */
function modelState(model: ProviderModelStatus): StatusFilter {
  if (model.dead) {
    return 'dead';
  }
  return model.disabled ? 'disabled' : 'enabled';
}

function matchesStatus(model: ProviderModelStatus, filter: StatusFilter): boolean {
  return filter === 'all' || modelState(model) === filter;
}

function enabledCount(models: readonly ProviderModelStatus[]): number {
  return models.filter((model) => modelState(model) === 'enabled').length;
}

/**
 * 展示名里的倍率标注：渠道适配器统一把倍率拼在展示名末尾，
 * 形如 ` · x0.1`、` · x1.0→x0.5`（促销取箭头右侧，那才是实际计费倍率）与 ` · 免费`。
 */
function priceFactorOf(name: string): number | null {
  if (name.includes('免费')) {
    return 0;
  }
  const match = /·\s*[×x]?\s*(\d+(?:\.\d+)?)(?:\s*[→>]\s*[×x]?\s*(\d+(?:\.\d+)?))?\s*$/i.exec(name.trim());
  if (match === null) {
    return null;
  }
  const raw = match[2] ?? match[1] ?? '';
  const value = Number.parseFloat(raw);
  return Number.isFinite(value) ? value : null;
}

/**
 * 免费判据：模型 ID 带 `:free` 后缀、展示名标「免费」，或展示名里的实际计费倍率为 0。
 * 目录不下发 isFree，故只能从这三处推断；都没命中时保守归入「常规 / 订阅」。
 */
function isFreeModel(model: ProviderModelStatus): boolean {
  if (model.id.toLowerCase().endsWith(':free')) {
    return true;
  }
  if (model.name.includes('免费')) {
    return true;
  }
  return priceFactorOf(model.name) === 0;
}

/** 按计费/来源把筛选后的模型切成展示分组；空组不返回，避免界面出现空标题。 */
function buildSections(models: readonly ProviderModelStatus[]): ModelSection[] {
  const free: ProviderModelStatus[] = [];
  const regular: ProviderModelStatus[] = [];
  const dead: ProviderModelStatus[] = [];
  for (const model of models) {
    if (model.dead) {
      dead.push(model);
    } else if (isFreeModel(model)) {
      free.push(model);
    } else {
      regular.push(model);
    }
  }
  const sections: ModelSection[] = [];
  if (free.length > 0) {
    sections.push({
      key: 'free',
      label: '免费额度',
      hint: '模型 ID 带 :free 后缀、展示名标「免费」或实际计费倍率为 0',
      models: free,
    });
  }
  if (regular.length > 0) {
    sections.push({
      key: 'regular',
      label: '常规 / 订阅',
      hint: '其余模型：走账户余额或订阅额度结算',
      models: regular,
    });
  }
  if (dead.length > 0) {
    sections.push({
      key: 'dead',
      label: '已失效',
      hint: '上游已下架的模型，不参与聚合与选路',
      models: dead,
    });
  }
  return sections;
}

function formatDeadAt(ms: number): string {
  if (ms <= 0) {
    return '';
  }
  const d = new Date(ms);
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export function ModelManagerModal({ open, provider, providerName, onClose, onChanged }: ModelManagerModalProps) {
  const [groups, setGroups] = useState<ProviderGroup[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState<Notice | null>(null);
  const [keyword, setKeyword] = useState('');
  const [status, setStatus] = useState<StatusFilter>('all');
  const [busyKey, setBusyKey] = useState('');

  const mountedRef = useRef(true);
  const seqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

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

  const load = useCallback(async () => {
    const seq = seqRef.current + 1;
    seqRef.current = seq;
    setLoading(true);
    try {
      const res = await providersModelsList({ provider });
      if (!mountedRef.current || seq !== seqRef.current) {
        return;
      }
      setGroups((prev) => {
        const collapsed = new Map(prev.map((group) => [group.provider, group.collapsed]));
        return (res.providers ?? []).map((item) => ({
          provider: item.provider,
          error: item.error ?? '',
          models: item.models ?? [],
          collapsed: collapsed.get(item.provider) ?? false,
        }));
      });
      setLoaded(true);
      setError('');
    } catch (err) {
      if (mountedRef.current && seq === seqRef.current) {
        setGroups([]);
        setLoaded(true);
        setError(errorText(err));
      }
    } finally {
      if (mountedRef.current && seq === seqRef.current) {
        setLoading(false);
      }
    }
  }, [provider]);

  useEffect(() => {
    if (!open) {
      seqRef.current += 1;
      setGroups([]);
      setLoaded(false);
      setLoading(false);
      setError('');
      setNotice(null);
      return;
    }
    setGroups([]);
    setLoaded(false);
    setError('');
    setNotice(null);
    setKeyword('');
    setStatus('all');
    void load();
  }, [open, provider, load]);

  const runAction = useCallback(
    async (key: string, run: () => Promise<void>) => {
      setBusyKey(key);
      try {
        await run();
      } finally {
        if (mountedRef.current) {
          setBusyKey('');
        }
      }
    },
    [],
  );

  const toggleModel = useCallback(
    (target: string, model: ProviderModelStatus, next: boolean) =>
      void runAction(`${target}:${model.id}`, async () => {
        try {
          await providersModelsSetDisabled({ provider: target, modelId: model.id, disabled: next });
          await load();
          onChanged();
        } catch (err) {
          if (mountedRef.current) {
            setNotice({ tone: 'err', text: `切换模型 ${model.id} 失败：${errorText(err)}` });
          }
        }
      }),
    [load, onChanged, runAction],
  );

  const batchToggle = useCallback(
    (target: string, modelIds: string[], disabled: boolean) =>
      void runAction(`${target}:batch`, async () => {
        try {
          await providersModelsSetDisabledBatch({ provider: target, modelIds, disabled });
          await load();
          onChanged();
          setNotice({
            tone: 'ok',
            text: `${providerName(target)}：已${disabled ? '停用' : '启用'} ${modelIds.length} 个模型。`,
          });
        } catch (err) {
          if (mountedRef.current) {
            setNotice({ tone: 'err', text: `批量${disabled ? '停用' : '启用'}失败：${errorText(err)}` });
          }
        }
      }),
    [load, onChanged, providerName, runAction],
  );

  const restoreModel = useCallback(
    (target: string, model: ProviderModelStatus) =>
      void runAction(`${target}:${model.id}:restore`, async () => {
        try {
          await providersModelsClearDead({ provider: target, modelId: model.id });
          await load();
          onChanged();
          setNotice({ tone: 'ok', text: `${model.id} 已重新显示，下次刷新目录后即可参与调度。` });
        } catch (err) {
          if (mountedRef.current) {
            setNotice({ tone: 'err', text: `恢复模型 ${model.id} 失败：${errorText(err)}` });
          }
        }
      }),
    [load, onChanged, runAction],
  );

  /**
   * 逐条调用 clear_dead 恢复已下架标记；clear_dead 只有单渠道单模型入参，
   * 故串行执行避免并发写同一渠道的模型设置，单条失败不中断其余条目。
   */
  const restoreAllDead = useCallback(
    (targets: readonly { provider: string; modelIds: string[] }[], busy: string) =>
      void runAction(busy, async () => {
        let restored = 0;
        let failed = 0;
        let firstError = '';
        for (const target of targets) {
          for (const modelId of target.modelIds) {
            try {
              await providersModelsClearDead({ provider: target.provider, modelId });
              restored += 1;
            } catch (err) {
              failed += 1;
              if (firstError === '') {
                firstError = errorText(err);
              }
            }
          }
        }
        await load();
        onChanged();
        if (mountedRef.current) {
          setNotice(
            failed === 0
              ? { tone: 'ok', text: `已重新显示 ${restored} 个失效模型，下次刷新目录后即可参与调度。` }
              : { tone: 'warn', text: `重新显示 ${restored} 个，失败 ${failed} 个（${firstError}）。` },
          );
        }
      }),
    [load, onChanged, runAction],
  );

  const toggleCollapsed = useCallback((target: string) => {
    setGroups((prev) =>
      prev.map((group) => (group.provider === target ? { ...group, collapsed: !group.collapsed } : group)),
    );
  }, []);

  const query = keyword.trim().toLowerCase();
  const visible = useMemo(
    () =>
      groups.map((group) => {
        const haystackPrefix = `${group.provider} ${providerName(group.provider)}`.toLowerCase();
        const models = group.models.filter((model) => {
          if (!matchesStatus(model, status)) {
            return false;
          }
          return query === '' || `${haystackPrefix} ${model.id} ${model.name}`.toLowerCase().includes(query);
        });
        return { group, models };
      }),
    [groups, providerName, query, status],
  );

  const totalModels = groups.reduce((sum, group) => sum + group.models.length, 0);
  const visibleModels = visible.reduce((sum, item) => sum + item.models.length, 0);
  const deadTargets = useMemo(
    () =>
      groups
        .map((group) => ({
          provider: group.provider,
          modelIds: group.models.filter((model) => model.dead).map((model) => model.id),
        }))
        .filter((target) => target.modelIds.length > 0),
    [groups],
  );
  const deadTotal = deadTargets.reduce((sum, target) => sum + target.modelIds.length, 0);

  if (!open) {
    return null;
  }

  const title = provider === '' ? '模型中心' : `${providerName(provider)} · 模型列表`;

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
      <div className="ma-dialog ma-providers__models" role="dialog" aria-modal aria-label={title}>
        <header className="ma-dialog__header">
          <h3 className="ma-dialog__title">{title}</h3>
          <button type="button" className="ma-dialog__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-dialog__body">
          <div className="ma-providers__models-bar">
            <label className="ma-providers__models-search">
              <Search size={13} />
              <input
                aria-label="搜索模型"
                placeholder={provider === '' ? '搜索供应商或模型名' : '搜索模型名'}
                value={keyword}
                onChange={(event) => setKeyword(event.target.value)}
              />
            </label>
            <div className="ma-providers__segmented" role="group" aria-label="模型状态筛选">
              {STATUS_ITEMS.map((item) => (
                <button
                  key={item.key}
                  type="button"
                  className={['ma-providers__segmented-btn', status === item.key ? 'ma-providers__segmented-btn--active' : '']
                    .filter(Boolean)
                    .join(' ')}
                  aria-pressed={status === item.key}
                  onClick={() => setStatus(item.key)}
                >
                  {item.label}
                </button>
              ))}
            </div>
            <span className="ma-providers__spacer" />
            <span className="ma-providers__logs-count">
              显示 {visibleModels} / 共 {totalModels}
            </span>
            {deadTotal > 0 && (
              <Button
                size="sm"
                variant="secondary"
                title="逐条恢复全部供应商的已下架标记"
                loading={busyKey === 'restore-all'}
                disabled={busyKey !== '' && busyKey !== 'restore-all'}
                onClick={() => void restoreAllDead(deadTargets, 'restore-all')}
              >
                全部重新显示（{deadTotal}）
              </Button>
            )}
            <Button size="sm" variant="secondary" icon={<RefreshCw size={13} />} loading={loading} onClick={() => void load()}>
              刷新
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
              <span>读取模型目录失败：{error}</span>
            </div>
          )}

          {groups.length === 0 ? (
            <div className="ma-providers__placeholder">
              {loading || !loaded ? (
                <>
                  <Loader2 size={13} />
                  <span>正在读取模型目录…</span>
                </>
              ) : (
                '暂无模型目录'
              )}
            </div>
          ) : (
            visible.map(({ group, models }) => {
              const actionable = models.filter((model) => !model.dead).map((model) => model.id);
              const batchBusy = busyKey === `${group.provider}:batch`;
              const deadIds = group.models.filter((model) => model.dead).map((model) => model.id);
              const restoreAllBusy = busyKey === `${group.provider}:restore-all`;
              const sections = buildSections(models);
              return (
                <section key={group.provider} className="ma-providers__models-group">
                  <header className="ma-providers__models-head">
                    {provider === '' && (
                      <button
                        type="button"
                        className="ma-providers__models-fold"
                        aria-expanded={!group.collapsed}
                        aria-label={`${group.collapsed ? '展开' : '折叠'} ${providerName(group.provider)}`}
                        onClick={() => toggleCollapsed(group.provider)}
                      >
                        {group.collapsed ? <ChevronRight size={14} /> : <ChevronDown size={14} />}
                      </button>
                    )}
                    <span className="ma-providers__models-name">{providerName(group.provider)}</span>
                    <Tag variant="neutral">
                      已启用 {enabledCount(group.models)} / {group.models.length}
                    </Tag>
                    <span className="ma-providers__spacer" />
                    {deadIds.length > 0 && (
                      <Button
                        size="sm"
                        variant="secondary"
                        title="逐条恢复该供应商的全部已下架标记"
                        loading={restoreAllBusy}
                        disabled={busyKey !== '' && !restoreAllBusy}
                        onClick={() => void restoreAllDead([{ provider: group.provider, modelIds: deadIds }], `${group.provider}:restore-all`)}
                      >
                        全部重新显示
                      </Button>
                    )}
                    <Button
                      size="sm"
                      variant="secondary"
                      title="对当前筛选结果中未失效的模型生效"
                      loading={batchBusy}
                      disabled={actionable.length === 0 || (busyKey !== '' && !batchBusy)}
                      onClick={() => void batchToggle(group.provider, actionable, false)}
                    >
                      全开
                    </Button>
                    <Button
                      size="sm"
                      variant="secondary"
                      title="对当前筛选结果中未失效的模型生效"
                      loading={batchBusy}
                      disabled={actionable.length === 0 || (busyKey !== '' && !batchBusy)}
                      onClick={() => void batchToggle(group.provider, actionable, true)}
                    >
                      全关
                    </Button>
                  </header>

                  {group.error !== '' && (
                    <div className="ma-providers__notice ma-providers__notice--warn">
                      <AlertTriangle size={14} />
                      <span>{group.error}</span>
                    </div>
                  )}

                  {!group.collapsed && (
                    <>
                      {sections.length === 0 && (
                        <div className="ma-providers__model-empty">当前筛选条件下暂无模型。</div>
                      )}
                      {sections.map((section) => (
                        <div key={section.key} className="ma-providers__models-section">
                          <div className="ma-providers__models-section-head" title={section.hint}>
                            <span className="ma-providers__models-section-name">{section.label}</span>
                            <span className="ma-providers__models-section-count">{section.models.length}</span>
                          </div>
                          <ul className="ma-providers__models-list">
                            {section.models.map((model) => {
                              const state = modelState(model);
                              const itemBusy = busyKey === `${group.provider}:${model.id}`;
                              const free = section.key === 'free';
                              return (
                                <li key={model.id} className="ma-providers__model-row">
                                  <span className="ma-providers__model-row-name">{model.name === '' ? model.id : model.name}</span>
                                  <code className="ma-providers__model-row-id">{model.id}</code>
                                  {free && <span className="ma-providers__model-free">免费</span>}
                                  {model.context_window > 0 && (
                                    <span className="ma-providers__model-row-meta">{model.context_window} 上下文</span>
                                  )}
                                  {model.reasoning && <Tag variant="accent">推理</Tag>}
                                  {state === 'enabled' && <Tag variant="ok">已启用</Tag>}
                                  {state === 'disabled' && <Tag variant="neutral">已停用</Tag>}
                                  {state === 'dead' && <Tag variant="err">已失效</Tag>}
                                  <span className="ma-providers__spacer" />
                                  {model.dead && (
                                    <span className="ma-providers__model-row-reason" title={model.dead_reason}>
                                      {formatDeadAt(model.dead_at) === '' ? '' : `${formatDeadAt(model.dead_at)} · `}
                                      {model.dead_reason === '' ? '上游已不再提供该模型' : model.dead_reason}
                                    </span>
                                  )}
                                  {model.dead && (
                                    <Button
                                      size="sm"
                                      variant="secondary"
                                      loading={busyKey === `${group.provider}:${model.id}:restore`}
                                      disabled={busyKey !== '' && !itemBusy}
                                      onClick={() => void restoreModel(group.provider, model)}
                                    >
                                      重新显示
                                    </Button>
                                  )}
                                  {/* 失效模型不参与调度，启停开关对它没有意义，故整行隐藏。 */}
                                  {!model.dead && (
                                    <button
                                      type="button"
                                      role="switch"
                                      aria-checked={!model.disabled}
                                      aria-label={`${model.disabled ? '启用' : '停用'}模型 ${model.id}`}
                                      className={['ma-providers__switch', model.disabled ? '' : 'ma-providers__switch--on']
                                        .filter(Boolean)
                                        .join(' ')}
                                      disabled={busyKey !== ''}
                                      onClick={() => void toggleModel(group.provider, model, !model.disabled)}
                                    >
                                      <span className="ma-providers__switch-thumb" aria-hidden="true" />
                                    </button>
                                  )}
                                </li>
                              );
                            })}
                          </ul>
                        </div>
                      ))}
                    </>
                  )}
                </section>
              );
            })
          )}
        </div>

        <footer className="ma-dialog__footer">
          <Button variant="primary" onClick={onClose}>
            完成
          </Button>
        </footer>
      </div>
    </div>
  );
}
