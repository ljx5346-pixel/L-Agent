import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { errorText } from '../../api/parse';
import {
  candidateKey,
  costAmount,
  costTrace,
  COST_SOURCE_LABELS,
  METRIC_LABELS,
  SCORE_SOURCE_LABELS,
  SELECTION_QUERY_TEXT_MAX,
  createSelectionQuery,
  executorsList,
  selectionPolicyList,
  selectionRanks,
  subscribeSelectionEvents,
} from '../../api/selection';
import {
  EXECUTOR_READINESS_DISABLED,
  EXECUTOR_READINESS_READY,
  EXECUTOR_READINESS_STOPPED,
  TOPIC_SELECTION_ARCHIVE_CHANGED,
  TOPIC_SELECTION_POLICY_CHANGED,
  type ModelCandidateKey,
  type ModelRankRow,
  type RankBoard,
  type ExecutorsListResult,
  type ExecutorTierSelectionFields,
  type SelectionPolicyVersionItem,
  type SelectionRanksResult,
} from '../../api/types';
import { AlertTriangle, Button, RefreshCw, Tag } from '../../components';
import './ExecutorsView.css';

const PAGE_SIZE = 20;

const BOARD_TABS = [
  {
    id: 'capability',
    label: '基础能力榜',
    hint: '按逐项评分加权后的基础分比较，保留评分来源与更新时间',
    sortNote: '基础分降序，缺分排最后',
  },
  {
    id: 'track_record',
    label: '实战榜',
    hint: '按历史验收的加权通过净比例比较，质量、耗时、可靠性与有效样本分列呈现',
    sortNote: '净通过比例降序，无样本排最后',
  },
  {
    id: 'value',
    label: '性价比榜',
    hint: '按有效分与相对成本之比比较，展示相对成本与返工代价',
    sortNote: '性价比降序，缺分或成本未知排最后',
  },
] as const satisfies readonly { id: RankBoard; label: string; hint: string; sortNote: string }[];

interface TierSource {
  scoreSource: string;
  scoreSourceNote: string;
  /** Unix 毫秒；0 表示档位未提供更新时间。 */
  updatedAt: number;
  metricSources: Record<string, string>;
  scope: string;
}

interface BoardColumn {
  key: string;
  label: string;
  hint: string;
  align: 'left' | 'right' | 'center';
  render: (row: ModelRankRow) => ReactNode;
}

function unknownSpan(label = '未知'): ReactNode {
  return <span className="ma-sel-unknown">{label}</span>;
}

function formatNumber(value: number | undefined, digits = 2): ReactNode {
  if (value == null || !Number.isFinite(value)) {
    return unknownSpan();
  }
  return value.toFixed(digits);
}

function formatPercent(value: number | undefined): ReactNode {
  if (value == null || !Number.isFinite(value)) {
    return unknownSpan();
  }
  return `${(value * 100).toFixed(1)}%`;
}

function formatSamples(value: number): string {
  if (!Number.isFinite(value)) {
    return '未知';
  }
  return Number.isInteger(value) ? String(value) : value.toFixed(2);
}

function formatSeconds(sec: number | undefined): ReactNode {
  if (sec == null || !Number.isFinite(sec)) {
    return unknownSpan();
  }
  const total = Math.max(0, Math.round(sec));
  const pad = (n: number) => String(n).padStart(2, '0');
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  return h > 0 ? `${h}:${pad(m)}:${pad(total % 60)}` : `${pad(m)}:${pad(total % 60)}`;
}

function formatTimestamp(ms: number | undefined): string {
  if (ms == null || !Number.isFinite(ms) || ms <= 0) {
    return '未知';
  }
  const date = new Date(ms);
  if (Number.isNaN(date.getTime())) {
    return '未知';
  }
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

function candidatePrimaryName(candidate: ModelCandidateKey): string {
  const model = (candidate.modelId ?? '').trim();
  const family = (candidate.modelFamily ?? '').trim();
  const tier = (candidate.tierName ?? '').trim();
  const executor = (candidate.executor ?? '').trim();
  if (model !== '') return model;
  if (family !== '') return family;
  if (tier !== '' && executor !== '') return `${executor} / ${tier}`;
  return tier || (candidate.coord ?? '').trim() || '未命名候选';
}

function candidateTierLine(candidate: ModelCandidateKey): string {
  const executor = (candidate.executor ?? '').trim();
  const tier = (candidate.tierName ?? '').trim();
  const head = [executor, tier].filter(Boolean).join(' / ');
  const parts = [
    head === candidatePrimaryName(candidate) ? '' : head,
    candidate.modelFamily && candidate.modelId && candidate.modelFamily !== candidate.modelId ? `家族 ${candidate.modelFamily}` : '',
    candidate.version ? `v${candidate.version}` : '',
    candidate.reasoning ? `推理 ${candidate.reasoning}` : '',
    candidate.provider ? `渠道 ${candidate.provider}` : '',
    candidate.accountId ? `账号 ${candidate.accountId}` : '',
  ].filter((part) => part !== '');
  return parts.join(' · ');
}

function metricTrace(profile: ExecutorTierSelectionFields): Record<string, string> {
  const values: Record<string, string> = {};
  for (const key of Object.keys(METRIC_LABELS)) {
    const metric = profile.metricScores?.[key];
    const source = metric?.source || profile.metricSources?.[key];
    if (source || metric?.sourceNote) {
      values[key] = [source && (SCORE_SOURCE_LABELS[source] ?? source), metric?.sourceNote].filter(Boolean).join(' · ');
    }
  }
  return values;
}

function sourceLookupKey(executor: string, tierName: string, provider = '', accountId = ''): string {
  return JSON.stringify([executor, tierName, provider, accountId]);
}

function readTierSources(list: ExecutorsListResult): Map<string, TierSource> {
  const out = new Map<string, TierSource>();
  for (const host of list.hosts) {
    for (const template of host.templates) {
      for (const tier of template.tiers) {
        const key = (provider?: string, accountId?: string) =>
          sourceLookupKey(template.name, tier.tierName, provider, accountId);
        const base: TierSource = {
          scoreSource: tier.scoreSource,
          scoreSourceNote: tier.scoreSourceNote ?? '',
          updatedAt: tier.updatedAt,
          metricSources: metricTrace(tier),
          scope: '档位默认',
        };
        out.set(key(), base);
        const overrides = tier.overrides ?? [];
        for (const ov of overrides) {
          const provider = ov.accountId && ov.provider
            ? overrides.find(row => row.provider === ov.provider && !row.accountId)
            : undefined;
          out.set(key(ov.provider, ov.accountId), {
            ...base,
            scope: ov.accountId ? '账号覆盖' : '渠道默认',
            metricSources: {
              ...base.metricSources,
              ...(provider && metricTrace(provider)),
              ...metricTrace(ov),
            },
          });
        }
      }
    }
  }
  return out;
}

function findTierSource(sources: Map<string, TierSource>, candidate: ModelCandidateKey): TierSource | undefined {
  const { executor = '', tierName = '', provider = '', accountId = '' } = candidate;
  return sources.get(sourceLookupKey(executor, tierName, provider, accountId))
    ?? (accountId ? sources.get(sourceLookupKey(executor, tierName, '', accountId)) : undefined)
    ?? sources.get(sourceLookupKey(executor, tierName, provider))
    ?? sources.get(sourceLookupKey(executor, tierName));
}

function readinessTag(readiness: string | undefined) {
  switch (readiness) {
    case EXECUTOR_READINESS_READY:
      return <Tag variant="ok">已启用</Tag>;
    case EXECUTOR_READINESS_DISABLED:
      return <Tag>已禁用</Tag>;
    case EXECUTOR_READINESS_STOPPED:
      return <Tag variant="warn">已停用</Tag>;
    default:
      return <Tag>状态未知</Tag>;
  }
}

function correctionTrace(row: ModelRankRow): string {
  const correction = row.correction;
  if (!correction) {
    return '';
  }
  const parts = [
    `基分 ${correction.baseScore?.toFixed(2) ?? '未知'}`,
    `修正 ${correction.delta >= 0 ? '+' : ''}${correction.delta.toFixed(2)}`,
    `修正后 ${correction.adjustedScore?.toFixed(2) ?? '未知'}`,
  ];
  if (correction.samples.bucketLabel) {
    parts.push(`样本档 ${correction.samples.bucketLabel}`);
  }
  if (correction.samples.maxCorrection != null) parts.push(`限幅 ±${correction.samples.maxCorrection}`);
  if (correction.clamped) {
    parts.push('已限幅');
  }
  if (correction.decayApplied) {
    parts.push('已按时间与版本衰减');
  }
  if (correction.reason) {
    parts.push(correction.reason);
  }
  return parts.join(' · ');
}

function buildColumns(board: RankBoard, sources: Map<string, TierSource>): BoardColumn[] {
  const sourceColumn: BoardColumn = {
    key: 'source',
    label: '评分来源',
    hint: '档位评分的来源类型与逐项来源；服务端未回填时显示未知',
    align: 'left',
    render: (row) => {
      const source = findTierSource(sources, row.candidate);
      const label = source && source.scoreSource !== ''
        ? SCORE_SOURCE_LABELS[source.scoreSource] ?? source.scoreSource
        : null;
      const metricParts = source
        ? Object.entries(source.metricSources).map(([name, value]) => `${METRIC_LABELS[name] ?? name} · ${value}`)
        : [];
      const trace = [source?.scoreSourceNote ?? '', metricParts.length > 0 ? `逐项：${metricParts.join('、')}` : '']
        .filter((part) => part !== '')
        .join(' · ');
      return (
        <span className="ma-model-ranks__source" title={trace || undefined}>
          {label ? <span>{label}</span> : unknownSpan()}
          {row.estimatedUsed && <Tag variant="warn">含估算</Tag>}
          {source && <small>{source.scope}</small>}
        </span>
      );
    },
  };
  const updatedColumn: BoardColumn = {
    key: 'updatedAt',
    label: '更新时间',
    hint: '档位评分最近一次写入时间；榜单取样截止时间见页脚口径',
    align: 'right',
    render: (row) => {
      const source = findTierSource(sources, row.candidate);
      const text = formatTimestamp(source?.updatedAt);
      return text === '未知'
        ? unknownSpan()
        : <span title={source?.scoreSourceNote || undefined}>{text}</span>;
    },
  };
  const samplesColumn: BoardColumn = {
    key: 'samples',
    label: '有效样本',
    hint: '有效样本数 / 评价条数；有效样本按反馈权重与衰减折算，允许小数',
    align: 'right',
    render: (row) => (
      <span title={correctionTrace(row) || undefined}>
        {row.sampleCount === 0 ? unknownSpan('无样本') : `${formatSamples(row.effectiveSamples)} / ${row.sampleCount}`}
      </span>
    ),
  };

  if (board === 'track_record') {
    return [
      {
        key: 'quality',
        label: '质量',
        hint: '加权通过净比例，取自有效样本；无样本时为未知',
        align: 'right',
        render: (row) => <span title={correctionTrace(row) || undefined}>{formatPercent(row.trackRecordScore)}</span>,
      },
      {
        key: 'efficiency',
        label: '平均耗时',
        hint: '服务端取平均运行耗时，越短越优',
        align: 'right',
        render: (row) => formatSeconds(row.efficiencyScore),
      },
      {
        key: 'reliability',
        label: '可靠性',
        hint: 'A/B 评价占有效样本的比例',
        align: 'right',
        render: (row) => formatPercent(row.reliabilityRate),
      },
      {
        key: 'coverage',
        label: '完成率',
        hint: '执行终态为完成的次数占尝试次数的比例',
        align: 'right',
        render: (row) => formatPercent(row.coverageRate),
      },
      {
        key: 'rework',
        label: '返工率',
        hint: '需要补救的样本占有效样本的比例',
        align: 'right',
        render: (row) => formatPercent(row.reworkRate),
      },
      samplesColumn,
    ];
  }

  if (board === 'value') {
    return [
      {
        key: 'value',
        label: '性价比',
        hint: '有效分与相对成本之比，越高越优',
        align: 'right',
        render: (row) => <span title={correctionTrace(row) || undefined}>{formatNumber(row.valueScore, 3)}</span>,
      },
      {
        key: 'cost',
        label: '相对成本',
        hint: '正小数相对成本；未知与零值不同，未配置时显示未知',
        align: 'right',
        render: (row) => {
          const amount = costAmount(row.cost);
          const scope = findTierSource(sources, row.candidate)?.scope;
          const source = row.cost.source;
          const trace = costTrace(row.cost);
          return (
            <span className="ma-model-ranks__cell" title={trace || undefined}>
              {amount !== null ? <span>{[amount, row.cost.unit].filter(Boolean).join(' ')}</span> : unknownSpan('成本未知')}
              <small>{[scope, source && (COST_SOURCE_LABELS[source] ?? source)].filter(Boolean).join(' · ')}</small>
            </span>
          );
        },
      },
      {
        key: 'reworkCost',
        label: '返工代价',
        hint: '平均补救耗时 / 返工率',
        align: 'right',
        render: (row) => (
          <span>
            {formatSeconds(row.reworkCost)}
            {' · '}
            {formatPercent(row.reworkRate)}
          </span>
        ),
      },
      samplesColumn,
    ];
  }

  return [
    {
      key: 'capability',
      label: '基础分',
      hint: '按类别指标权重归一化后的基础分；缺分项不按零分计入',
      align: 'right',
      render: (row) => <span title={correctionTrace(row) || undefined}>{formatNumber(row.capabilityScore)}</span>,
    },
    sourceColumn,
    updatedColumn,
    {
      key: 'missing',
      label: '缺分项',
      hint: '服务端列出的缺失指标；无缺分时显示无',
      align: 'left',
      render: (row) => (
        row.missingMetrics && row.missingMetrics.length > 0
          ? <span className="ma-sel-unknown">{row.missingMetrics.map(key => METRIC_LABELS[key] ?? key).join('、')}</span>
          : <span>无</span>
      ),
    },
  ];
}

export function ModelRanks() {
  const [board, setBoard] = useState<RankBoard>('capability');
  const [category, setCategory] = useState('');
  const [stack, setStack] = useState('');
  const [version, setVersion] = useState('');
  const [policyVersion, setPolicyVersion] = useState('');
  const [offset, setOffset] = useState(0);
  const [refreshKey, setRefreshKey] = useState(0);
  const [result, setResult] = useState<SelectionRanksResult | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [policyVersions, setPolicyVersions] = useState<SelectionPolicyVersionItem[]>([]);
  const [sources, setSources] = useState<Map<string, TierSource>>(() => new Map());
  const [policyError, setPolicyError] = useState('');
  const [sourceError, setSourceError] = useState('');
  const ranksQueryRef = useRef(createSelectionQuery());

  // 切换榜单、筛选或分页时复用同一查询实例，旧请求的响应不会覆盖当前结果。
  useEffect(() => {
    setResult(null);
    setLoading(true);
    setError('');
    const parsedVersion = policyVersion.trim() === '' ? undefined : Number(policyVersion);
    return ranksQueryRef.current.run(
      (signal) => selectionRanks({
        board,
        category: category.trim() || undefined,
        stack: stack.trim() || undefined,
        version: version.trim() || undefined,
        policyVersion: parsedVersion !== undefined && Number.isFinite(parsedVersion) ? parsedVersion : undefined,
        offset,
        limit: PAGE_SIZE,
      }, signal),
      (res) => {
        if (!res.board.rows.length && offset > 0 && offset >= res.total) {
          setOffset(0);
          return;
        }
        setResult(res);
        setLoading(false);
      },
      (err) => {
        setError(errorText(err));
        setLoading(false);
      },
    );
  }, [board, category, stack, version, policyVersion, offset, refreshKey]);

  // 档位来源（含渠道/账号覆盖）、更新时间与策略版本列表只在刷新时重取。
  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setPolicyError('');
    setSourceError('');
    void selectionPolicyList(signal).then(
      res => { if (!signal.aborted) setPolicyVersions(res.versions); },
      err => { if (!signal.aborted) setPolicyError(`策略版本加载失败：${errorText(err)}`); },
    );
    void executorsList({ signal }).then(
      res => { if (!signal.aborted) setSources(readTierSources(res)); },
      err => {
        if (signal.aborted) return;
        setSources(new Map());
        setSourceError(`评分来源加载失败：${errorText(err)}`);
      },
    );
    return () => controller.abort();
  }, [refreshKey]);

  useEffect(() => subscribeSelectionEvents((event) => {
    if (event.topic === TOPIC_SELECTION_POLICY_CHANGED || event.topic === TOPIC_SELECTION_ARCHIVE_CHANGED) {
      setRefreshKey((key) => key + 1);
    }
  }), []);

  const activeTab = BOARD_TABS.find((tab) => tab.id === board) ?? BOARD_TABS[0];
  const columns = useMemo(() => buildColumns(board, sources), [board, sources]);
  const rows = result?.board.board === board ? result.board.rows : [];
  const total = result?.total ?? 0;
  const from = total === 0 ? 0 : offset + 1;
  const to = Math.min(offset + PAGE_SIZE, total);

  const applyFilter = (setter: (value: string) => void, value: string) => {
    setOffset(0);
    setter(value);
  };

  return (
    <section className="ma-sel-view" aria-label="模型榜单">
      <div className="ma-sel-bar">
        <div className="ma-sel-bar__top">
          <div className="ma-sel-segmented" role="tablist" aria-label="榜单类别">
            {BOARD_TABS.map((tab) => (
              <button
                key={tab.id}
                type="button"
                role="tab"
                aria-selected={board === tab.id}
                title={tab.hint}
                className="ma-sel-segmented__btn"
                onClick={() => {
                  setOffset(0);
                  setBoard(tab.id);
                }}
              >
                {tab.label}
              </button>
            ))}
          </div>

          <div className="ma-sel-bar__actions">
            <span className="ma-executors__summary">
              {result && `共 ${total} 条 · 策略 v${result.board.policyVersion}`}
            </span>
            <Button
              size="sm"
              variant="secondary"
              icon={<RefreshCw size={12} />}
              loading={loading}
              onClick={() => setRefreshKey((key) => key + 1)}
            >
              刷新
            </Button>
          </div>
        </div>

        <div className="ma-sel-filters">
          <label className="ma-sel-field">
            <span title="按任务类别过滤，留空为全部">任务类别</span>
            <input
              type="text"
              maxLength={SELECTION_QUERY_TEXT_MAX}
              value={category}
              placeholder="全部类别"
              onChange={(event) => applyFilter(setCategory, event.target.value)}
            />
          </label>
          <label className="ma-sel-field">
            <span title="按技术栈过滤，留空为全部">技术栈</span>
            <input
              type="text"
              maxLength={SELECTION_QUERY_TEXT_MAX}
              value={stack}
              placeholder="全部技术栈"
              onChange={(event) => applyFilter(setStack, event.target.value)}
            />
          </label>
          <label className="ma-sel-field">
            <span title="按模型版本过滤，留空为全部">模型版本</span>
            <input
              type="text"
              maxLength={SELECTION_QUERY_TEXT_MAX}
              value={version}
              placeholder="全部版本"
              onChange={(event) => applyFilter(setVersion, event.target.value)}
            />
          </label>
          <label className="ma-sel-field ma-sel-field--narrow">
            <span title="按策略版本复算榜单；留空取最新已提交版本">策略版本</span>
            <select
              value={policyVersion}
              onChange={(event) => applyFilter(setPolicyVersion, event.target.value)}
            >
              <option value="">最新已提交</option>
              {policyVersions.map((item) => (
                <option key={item.version} value={String(item.version)}>
                  v{item.version}
                </option>
              ))}
            </select>
          </label>
        </div>
      </div>

      {(policyError || sourceError) && (
        <p className="ma-sel-notice ma-sel-notice--warn" role="status">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{[policyError, sourceError].filter(Boolean).join(' · ')}</span>
        </p>
      )}

      {error !== '' && (
        <p className="ma-sel-notice ma-sel-notice--err" role="alert">
          <AlertTriangle size={14} aria-hidden="true" />
          <span>{error}</span>
        </p>
      )}

      {!loading && error === '' && rows.length === 0 && (
        <p className="ma-sel-empty">当前筛选条件下没有候选模型。</p>
      )}

      {loading && rows.length === 0 && error === '' && (
        <p className="ma-sel-empty" role="status">正在加载{activeTab.label}…</p>
      )}

      {rows.length > 0 && (
        <div className="ma-sel-panel">
          <div className="ma-sel-panel__head">
            <div className="ma-sel-panel__title">
              <h4>{activeTab.label}</h4>
              <span className="ma-sel-unknown">{activeTab.sortNote}</span>
            </div>
          </div>
          <div className="ma-sel-table-wrap">
            <table className="ma-sel-table ma-model-ranks__table" aria-label={`${activeTab.label}（服务端排序）`}>
              <thead>
                <tr>
                  <th className="ma-sel-center">排名</th>
                  <th>模型 / 档位</th>
                  <th>状态</th>
                  {columns.map((column) => (
                    <th
                      key={column.key}
                      className={column.align === 'right' ? 'ma-sel-num' : column.align === 'center' ? 'ma-sel-center' : undefined}
                      title={column.hint}
                    >
                      {column.label}
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const key = candidateKey(row.candidate);
                  const tierLine = candidateTierLine(row.candidate);
                  const isMuted = row.readiness === EXECUTOR_READINESS_DISABLED || row.readiness === EXECUTOR_READINESS_STOPPED;
                  return (
                    <tr key={key} className={isMuted ? 'is-muted' : undefined}>
                      <td className="ma-sel-center">
                        <span className={row.rank <= 3 && !isMuted ? 'ma-model-ranks__rank is-top' : 'ma-model-ranks__rank'}>
                          {row.rank}
                        </span>
                      </td>
                      <th scope="row">
                        <div className="ma-model-ranks__model">
                          <span className="ma-model-ranks__name">{candidatePrimaryName(row.candidate)}</span>
                          {tierLine !== '' && <span className="ma-model-ranks__tier">{tierLine}</span>}
                        </div>
                      </th>
                      <td>
                        <span className="ma-sel-tags">
                          {readinessTag(row.readiness)}
                          {row.sampleCount === 0 && <Tag>无评价</Tag>}
                          {row.predictedOnly && <Tag>仅预测</Tag>}
                          {row.sampleCount > 0 && !row.sampleSufficient && <Tag variant="warn">低样本</Tag>}
                        </span>
                      </td>
                      {columns.map((column) => (
                        <td
                          key={column.key}
                          className={column.align === 'right' ? 'ma-sel-num' : column.align === 'center' ? 'ma-sel-center' : undefined}
                        >
                          {column.render(row)}
                        </td>
                      ))}
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>

          <div className="ma-sel-footer">
            <span className="ma-sel-trace">
              {`取样截止 ${formatTimestamp(result?.board.asOfMs)}`}
              {result?.board.category ? ` · 类别 ${result.board.category}` : ''}
            </span>
            <span className="ma-sel-pager">
              <span>{`第 ${from}–${to} 条 / 共 ${total} 条`}</span>
              <Button
                size="sm"
                variant="secondary"
                disabled={offset === 0 || loading}
                onClick={() => setOffset(Math.max(0, offset - PAGE_SIZE))}
              >
                上一页
              </Button>
              <Button
                size="sm"
                variant="secondary"
                disabled={offset + PAGE_SIZE >= total || loading}
                onClick={() => setOffset(offset + PAGE_SIZE)}
              >
                下一页
              </Button>
            </span>
          </div>
        </div>
      )}
    </section>
  );
}

export default ModelRanks;
