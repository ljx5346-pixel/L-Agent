/**
 * 三类模型榜单（基础能力 / 实战 / 性价比）。
 * 排序、筛选与分页全部交给服务端 selection.ranks：前端不重排、不补零、不合成质量。
 * 未知值与零值分开呈现；禁用与停用档位保留并明确标识；无评价与仅预测的行同样可查看。
 */
import { useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import { asRecord, errorText, readArray, readNumber, readString } from '../../api/parse';
import {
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
  type RelativeCost,
  type SelectionPolicyVersionItem,
  type SelectionRanksResult,
} from '../../api/types';
import { Button, RefreshCw, Tag } from '../../components';

const PAGE_SIZE = 20;
/** 服务端过滤词长度上限，超过即拒绝而非截断。 */
const QUERY_TEXT_MAX = 120;

const BOARD_TABS = [
  {
    id: 'capability',
    label: '基础能力榜',
    hint: '按逐项评分加权后的基础分比较，保留评分来源与更新时间',
    sortNote: '基础分降序，缺分排最后，同分按候选键稳定排序',
  },
  {
    id: 'track_record',
    label: '实战榜',
    hint: '按历史验收的加权通过净比例比较，质量、耗时、可靠性与有效样本分列呈现',
    sortNote: '净通过比例降序，无样本排最后，同分按候选键稳定排序',
  },
  {
    id: 'value',
    label: '性价比榜',
    hint: '按有效分与相对成本之比比较，展示相对成本与返工代价',
    sortNote: '性价比降序，缺分或成本未知排最后，同分按候选键稳定排序',
  },
] as const satisfies readonly { id: RankBoard; label: string; hint: string; sortNote: string }[];

/** 评分来源展示名；未列出的取值原样显示，空值显示为未知。 */
const SCORE_SOURCE_LABELS: Record<string, string> = {
  measured: '榜单实测',
  user_given: '用户给定',
  folded: '折算推导',
  estimated: '估算',
  unknown: '来源未知',
  missing: '缺分',
};

interface TierSource {
  scoreSource: string;
  scoreSourceNote: string;
  /** Unix 毫秒；0 表示档位未提供更新时间。 */
  updatedAt: number;
  metricSources: Record<string, string>;
}

interface BoardColumn {
  key: string;
  label: string;
  hint: string;
  render: (row: ModelRankRow) => ReactNode;
}

function formatNumber(value: number | undefined, digits = 2): string {
  if (value == null || !Number.isFinite(value)) {
    return '未知';
  }
  return value.toFixed(digits);
}

function formatPercent(value: number | undefined): string {
  if (value == null || !Number.isFinite(value)) {
    return '未知';
  }
  return `${(value * 100).toFixed(1)}%`;
}

function formatSamples(value: number): string {
  if (!Number.isFinite(value)) {
    return '未知';
  }
  return Number.isInteger(value) ? String(value) : value.toFixed(2);
}

function formatSeconds(sec: number | undefined): string {
  if (sec == null || !Number.isFinite(sec)) {
    return '未知';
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

function formatCost(cost: RelativeCost): string {
  if (!cost.known || cost.amount == null || !Number.isFinite(cost.amount)) {
    return '未知';
  }
  const amount = cost.amount >= 10
    ? cost.amount.toFixed(2)
    : cost.amount.toFixed(4).replace(/0+$/, '').replace(/\.$/, '');
  return cost.unit ? `${amount} ${cost.unit}` : amount;
}

function costTrace(cost: RelativeCost): string {
  const parts: string[] = [];
  if (cost.source) {
    parts.push(`来源 ${SCORE_SOURCE_LABELS[cost.source] ?? cost.source}`);
  }
  if (cost.legacyPrice != null) {
    parts.push(`旧价格原值 ${cost.legacyPrice}`);
  }
  if (cost.sourceNote) {
    parts.push(cost.sourceNote);
  }
  return parts.join(' · ');
}

function candidateKey(candidate: ModelCandidateKey): string {
  return [
    candidate.executor, candidate.provider, candidate.accountId, candidate.modelFamily,
    candidate.modelId, candidate.tierName, candidate.reasoning, candidate.version, candidate.coord,
  ].map((part) => (part ?? '').trim()).join('|');
}

function candidateName(candidate: ModelCandidateKey): string {
  const executor = (candidate.executor ?? '').trim();
  const tier = (candidate.tierName ?? '').trim();
  const model = (candidate.modelId ?? '').trim();
  if (executor !== '' && tier !== '') {
    return `${executor} / ${tier}`;
  }
  if (executor !== '' && model !== '') {
    return `${executor} / ${model}`;
  }
  return tier || model || (candidate.coord ?? '').trim() || '未命名候选';
}

function candidateMeta(candidate: ModelCandidateKey): string {
  const parts = [
    candidate.modelId ? `模型 ${candidate.modelId}` : '',
    candidate.modelFamily ? `家族 ${candidate.modelFamily}` : '',
    candidate.version ? `版本 ${candidate.version}` : '',
    candidate.reasoning ? `推理档 ${candidate.reasoning}` : '',
    candidate.provider ? `渠道 ${candidate.provider}` : '',
    candidate.accountId ? `账号 ${candidate.accountId}` : '',
  ].filter((part) => part !== '');
  return parts.join(' · ');
}

function sourceKey(candidate: ModelCandidateKey): string {
  return `${(candidate.executor ?? '').trim()}\u0000${(candidate.tierName ?? '').trim()}`;
}

function readTierSources(raw: unknown): Map<string, TierSource> {
  const out = new Map<string, TierSource>();
  for (const host of readArray(asRecord(raw)?.hosts) ?? []) {
    for (const template of readArray(asRecord(host)?.templates) ?? []) {
      const templateRec = asRecord(template);
      const templateName = readString(templateRec?.name) ?? '';
      for (const rawTier of readArray(templateRec?.tiers) ?? []) {
        const rec = asRecord(rawTier);
        const tierName = readString(rec?.tierName);
        if (!rec || tierName === undefined) {
          continue;
        }
        const metricSources: Record<string, string> = {};
        const rawSources = asRecord(rec.metricSources);
        if (rawSources) {
          for (const [name, value] of Object.entries(rawSources)) {
            const source = readString(value);
            if (source !== undefined) {
              metricSources[name] = source;
            }
          }
        }
        out.set(`${templateName}\u0000${tierName}`, {
          scoreSource: readString(rec.scoreSource) ?? '',
          scoreSourceNote: readString(rec.scoreSourceNote) ?? '',
          updatedAt: readNumber(rec.updatedAt) ?? 0,
          metricSources,
        });
      }
    }
  }
  return out;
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
  const parts = [`基分 ${correction.baseScore.toFixed(2)}`, `修正 ${correction.delta >= 0 ? '+' : ''}${correction.delta.toFixed(2)}`,
    `修正后 ${correction.adjustedScore.toFixed(2)}`];
  if (correction.samples.bucketLabel) {
    parts.push(`样本档 ${correction.samples.bucketLabel}`);
  }
  parts.push(`限幅 ±${correction.samples.maxCorrection}`);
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
    render: (row) => {
      const source = sources.get(sourceKey(row.candidate));
      const label = source && source.scoreSource !== ''
        ? SCORE_SOURCE_LABELS[source.scoreSource] ?? source.scoreSource
        : '未知';
      const metricParts = source
        ? Object.entries(source.metricSources).map(([name, value]) => `${name}=${SCORE_SOURCE_LABELS[value] ?? value}`)
        : [];
      const trace = [source?.scoreSourceNote ?? '', metricParts.length > 0 ? `逐项来源：${metricParts.join('、')}` : '']
        .filter((part) => part !== '')
        .join(' · ');
      return (
        <span className="ma-model-ranks__cell" title={trace || undefined}>
          <span>{label}</span>
          {row.estimatedUsed && <Tag variant="warn">含估算</Tag>}
        </span>
      );
    },
  };
  const updatedColumn: BoardColumn = {
    key: 'updatedAt',
    label: '更新时间',
    hint: '档位评分最近一次写入时间；榜单取样截止时间见页脚口径',
    render: (row) => {
      const source = sources.get(sourceKey(row.candidate));
      return <span title={source?.scoreSourceNote || undefined}>{formatTimestamp(source?.updatedAt)}</span>;
    },
  };
  const samplesColumn: BoardColumn = {
    key: 'samples',
    label: '有效样本',
    hint: '有效样本数 / 评价条数；有效样本按反馈权重与衰减折算，允许小数',
    render: (row) => (
      <span title={correctionTrace(row) || undefined}>
        {formatSamples(row.effectiveSamples)} / {row.sampleCount}
      </span>
    ),
  };

  if (board === 'track_record') {
    return [
      {
        key: 'quality',
        label: '质量',
        hint: '加权通过净比例，取自有效样本；无样本时为未知',
        render: (row) => <span title={correctionTrace(row) || undefined}>{formatPercent(row.trackRecordScore)}</span>,
      },
      {
        key: 'efficiency',
        label: '平均耗时',
        hint: '服务端取平均运行耗时，越短越优',
        render: (row) => formatSeconds(row.efficiencyScore),
      },
      {
        key: 'reliability',
        label: '可靠性',
        hint: 'A/B 评价占有效样本的比例',
        render: (row) => formatPercent(row.reliabilityRate),
      },
      {
        key: 'coverage',
        label: '完成率',
        hint: '执行终态为完成的次数占尝试次数的比例',
        render: (row) => formatPercent(row.coverageRate),
      },
      {
        key: 'rework',
        label: '返工率',
        hint: '需要补救的样本占有效样本的比例',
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
        render: (row) => <span title={correctionTrace(row) || undefined}>{formatNumber(row.valueScore, 3)}</span>,
      },
      {
        key: 'cost',
        label: '相对成本',
        hint: '正小数相对成本；未知与零值不同，未配置时显示未知',
        render: (row) => <span title={costTrace(row.cost) || undefined}>{formatCost(row.cost)}</span>,
      },
      {
        key: 'reworkCost',
        label: '返工代价',
        hint: '平均补救耗时与返工率',
        render: (row) => (
          <span>
            {formatSeconds(row.reworkCost)} · {formatPercent(row.reworkRate)}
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
      render: (row) => <span title={correctionTrace(row) || undefined}>{formatNumber(row.capabilityScore)}</span>,
    },
    sourceColumn,
    updatedColumn,
    {
      key: 'missing',
      label: '缺分项',
      hint: '服务端列出的缺失指标；无缺分时显示无',
      render: (row) => (row.missingMetrics && row.missingMetrics.length > 0 ? row.missingMetrics.join('、') : '无'),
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
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [policyVersions, setPolicyVersions] = useState<SelectionPolicyVersionItem[]>([]);
  const [sources, setSources] = useState<Map<string, TierSource>>(() => new Map());
  const ranksQueryRef = useRef(createSelectionQuery());

  // 切换榜单、筛选或分页时复用同一查询实例，旧请求的响应不会覆盖当前结果。
  useEffect(() => {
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
        setResult(res);
        setLoading(false);
      },
      (err) => {
        setError(errorText(err));
        setLoading(false);
      },
    );
  }, [board, category, stack, version, policyVersion, offset, refreshKey]);

  // 档位来源与更新时间、策略版本列表只在刷新时重取，不随筛选变化重复请求。
  useEffect(() => {
    let active = true;
    void selectionPolicyList().then(
      (res) => {
        if (active) {
          setPolicyVersions(res.versions);
        }
      },
      () => {
        if (active) {
          setPolicyVersions([]);
        }
      },
    );
    void executorsList().then(
      (res) => {
        if (active) {
          setSources(readTierSources(res));
        }
      },
      () => {
        if (active) {
          setSources(new Map());
        }
      },
    );
    return () => {
      active = false;
    };
  }, [refreshKey]);

  useEffect(() => subscribeSelectionEvents((event) => {
    if (event.topic === TOPIC_SELECTION_POLICY_CHANGED || event.topic === TOPIC_SELECTION_ARCHIVE_CHANGED) {
      setRefreshKey((key) => key + 1);
    }
  }), []);

  const activeTab = BOARD_TABS.find((tab) => tab.id === board) ?? BOARD_TABS[0];
  const columns = useMemo(() => buildColumns(board, sources), [board, sources]);
  const rows = result?.board.rows ?? [];
  const total = result?.total ?? 0;
  const from = total === 0 ? 0 : offset + 1;
  const to = Math.min(offset + PAGE_SIZE, total);

  const applyFilter = (setter: (value: string) => void, value: string) => {
    setOffset(0);
    setter(value);
  };

  return (
    <section className="ma-model-ranks" aria-label="模型榜单">
      <div className="ma-executors__tabs" role="tablist" aria-label="榜单类别">
        {BOARD_TABS.map((tab) => (
          <button
            key={tab.id}
            type="button"
            role="tab"
            aria-selected={board === tab.id}
            title={tab.hint}
            className={board === tab.id ? 'ma-executors__tab ma-executors__tab--active' : 'ma-executors__tab'}
            onClick={() => {
              setOffset(0);
              setBoard(tab.id);
            }}
          >
            <span>{tab.label}</span>
          </button>
        ))}
      </div>

      <div className="ma-model-ranks__filters">
        <label className="ma-model-ranks__field">
          <span title="按任务类别过滤，留空为全部">任务类别</span>
          <input
            type="text"
            maxLength={QUERY_TEXT_MAX}
            value={category}
            placeholder="全部类别"
            onChange={(event) => applyFilter(setCategory, event.target.value)}
          />
        </label>
        <label className="ma-model-ranks__field">
          <span title="按技术栈过滤，留空为全部">技术栈</span>
          <input
            type="text"
            maxLength={QUERY_TEXT_MAX}
            value={stack}
            placeholder="全部技术栈"
            onChange={(event) => applyFilter(setStack, event.target.value)}
          />
        </label>
        <label className="ma-model-ranks__field">
          <span title="按模型版本过滤，留空为全部">版本</span>
          <input
            type="text"
            maxLength={QUERY_TEXT_MAX}
            value={version}
            placeholder="全部版本"
            onChange={(event) => applyFilter(setVersion, event.target.value)}
          />
        </label>
        <label className="ma-model-ranks__field">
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

      {error !== '' && (
        <p className="ma-executors__error" role="alert">{error}</p>
      )}

      {!loading && error === '' && rows.length === 0 && (
        <p className="ma-executors__notice">当前筛选条件下没有候选模型。</p>
      )}

      {rows.length > 0 && (
        <div className="ma-model-ranks__table-wrap">
          <table className="ma-executors__ranking ma-model-ranks__table" aria-label={`${activeTab.label}（服务端排序）`}>
            <thead>
              <tr>
                <th>排名</th>
                <th>模型</th>
                <th>状态</th>
                {columns.map((column) => (
                  <th key={column.key} title={column.hint}>{column.label}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {rows.map((row) => {
                const key = candidateKey(row.candidate);
                const meta = candidateMeta(row.candidate);
                return (
                  <tr key={key === '' ? `rank-${row.rank}` : key}>
                    <td>{row.rank}</td>
                    <th scope="row">
                      <span className="ma-model-ranks__name">{candidateName(row.candidate)}</span>
                      {meta !== '' && <span className="ma-model-ranks__meta">{meta}</span>}
                    </th>
                    <td>
                      <span className="ma-model-ranks__tags">
                        {readinessTag(row.readiness)}
                        {row.sampleCount === 0 && <Tag>无评价</Tag>}
                        {row.predictedOnly && <Tag>仅预测</Tag>}
                        {row.sampleCount > 0 && !row.sampleSufficient && <Tag variant="warn">样本不足</Tag>}
                      </span>
                    </td>
                    {columns.map((column) => (
                      <td key={column.key}>{column.render(row)}</td>
                    ))}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      <div className="ma-model-ranks__footer">
        <span className="ma-model-ranks__trace">
          {`口径：服务端 selection.ranks · ${activeTab.label} · ${activeTab.sortNote} · 策略版本 v${result?.board.policyVersion ?? '—'}`
          + ` · 取样截止 ${formatTimestamp(result?.board.asOfMs)}（未指定时按当前时点）`}
          {result?.board.category ? ` · 类别 ${result.board.category}` : ''}
        </span>
        <span className="ma-model-ranks__pager">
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
    </section>
  );
}

export default ModelRanks;
