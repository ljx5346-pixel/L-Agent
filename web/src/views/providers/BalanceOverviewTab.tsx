/**
 * 跨渠道余量总览页签：展示全部供应商账号及已启用官方 API 端点的余量分档、
 * 限额恢复状态、凭据有效期与自动续期标识，严格隔离不同单位不做跨单位汇总。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { providersBalances } from '../../api/client';
import { asRecord, errorText } from '../../api/parse';
import {
  PROVIDER_IDS,
  type OfficialBalanceRow,
  type ProviderBalanceAccount,
  type ProviderBalanceRow,
  type ProvidersBalancesResult,
  type QuotaInfo,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Check,
  Input,
  RefreshCw,
  Search,
  Table,
  Tag,
  type TableColumn,
} from '../../components';
import { CreditBalanceChips } from './CreditBalanceChips';
import { formatUnitSuffix, readAccountQuota } from './quota';

export interface BalanceOverviewTabProps {
  reloadToken?: number;
  onNotify?: (title: string, body: string) => void;
  /** 对指定供应商发起签到并展示结果；来自会话余量浮层迁移到渠道余量页的能力。 */
  onCheckin?: (provider: string) => Promise<void>;
  /** 一键签到全部支持签到的渠道。 */
  onCheckinAll?: () => Promise<void>;
  /** 是否正在一键签到。 */
  checkingAll?: boolean;
  /** 当前支持签到的供应商集合，决定行内是否出现签到入口。 */
  checkinProviders?: ReadonlySet<string>;
  /** 正在签到的供应商，用于行内按钮的加载态。 */
  checkingProvider?: string;
}

interface RateLimitItem {
  model: string;
  resetAt: number;
}

interface AccountBalanceRow {
  kind: 'account';
  key: string;
  provider: string;
  providerName: string;
  providerEnabled: boolean;
  providerOrder: number;
  firstInGroup: boolean;
  enabledModels: readonly string[];
  account: ProviderBalanceAccount;
  quota: QuotaInfo | null;
  activeLimits: RateLimitItem[];
}

interface OfficialTableRow {
  kind: 'official';
  key: string;
  official: OfficialBalanceRow;
}

type BalanceTableRow = AccountBalanceRow | OfficialTableRow;

function modelsTooltip(models: readonly string[]): string {
  if (!models.length) return '当前没有打开的模型';
  // JetHub 的原生提示最多逐行展示 30 个模型，剩余只报数量。
  const limit = 30;
  const lines = [`当前打开的模型（${models.length} 个）`, ...models.slice(0, limit)];
  if (models.length > limit) lines.push(`…另 ${models.length - limit} 个`);
  return lines.join('\n');
}

const PROVIDER_ORDER_MAP = new Map<string, number>(PROVIDER_IDS.map((id, idx) => [id, idx]));

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

function formatDateTime(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatTimeHm(ms: number): string {
  if (ms <= 0) {
    return '';
  }
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

function formatDuration(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  if (days > 0) {
    return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`;
  }
  if (hours > 0) {
    return minutes > 0 ? `${hours} 小时 ${minutes} 分` : `${hours} 小时`;
  }
  if (minutes > 0) {
    return `${minutes} 分钟`;
  }
  return '不到 1 分钟';
}

function formatAmount(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 });
}

function maskAccountId(id: string): string {
  return id.length <= 8 ? id : `…${id.slice(-8)}`;
}

function parseRateLimits(raw: Record<string, number> | null | undefined, now: number): RateLimitItem[] {
  if (!raw || typeof raw !== 'object') {
    return [];
  }
  const nested = asRecord((raw as Record<string, unknown>).modelRateLimits);
  const source: Record<string, unknown> = nested ?? raw;
  const out: RateLimitItem[] = [];
  for (const [model, ts] of Object.entries(source)) {
    if (model.trim() !== '' && typeof ts === 'number' && Number.isFinite(ts) && ts > now) {
      out.push({ model, resetAt: ts });
    }
  }
  out.sort((a, b) => a.resetAt - b.resetAt);
  return out;
}

function isRowNormal(row: AccountBalanceRow): boolean {
  return (!row.account.status || row.account.status === 'ok') && (row.account.error ?? '') === '' && row.activeLimits.length === 0;
}

function sortAccountRows(a: AccountBalanceRow, b: AccountBalanceRow): number {
  const provOrderA = PROVIDER_ORDER_MAP.get(a.provider) ?? PROVIDER_IDS.length;
  const provOrderB = PROVIDER_ORDER_MAP.get(b.provider) ?? PROVIDER_IDS.length;
  if (provOrderA !== provOrderB) {
    return provOrderA - provOrderB;
  }
  if (a.providerOrder !== b.providerOrder) {
    return a.providerOrder - b.providerOrder;
  }

  const enabledA = a.providerEnabled && a.account.enabled ? 0 : 1;
  const enabledB = b.providerEnabled && b.account.enabled ? 0 : 1;
  if (enabledA !== enabledB) {
    return enabledA - enabledB;
  }

  const normalA = isRowNormal(a) ? 0 : 1;
  const normalB = isRowNormal(b) ? 0 : 1;
  if (normalA !== normalB) {
    return normalA - normalB;
  }

  const remA = a.quota && !a.quota.unknown ? a.quota.remaining : -Infinity;
  const remB = b.quota && !b.quota.unknown ? b.quota.remaining : -Infinity;
  if (remA !== remB) {
    return remB - remA;
  }

  return a.account.nickname.localeCompare(b.account.nickname);
}

export function BalanceOverviewTab({
  reloadToken = 0,
  onNotify,
  onCheckin,
  onCheckinAll,
  checkingAll = false,
  checkinProviders,
  checkingProvider = '',
}: BalanceOverviewTabProps) {
  const [data, setData] = useState<ProvidersBalancesResult>({ providers: [], official: [] });
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [query, setQuery] = useState('');
  const [hideDisabled, setHideDisabled] = useState(true);
  const [now, setNow] = useState(() => Date.now());

  const mountedRef = useRef(true);
  const seqRef = useRef(0);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    const timer = window.setInterval(() => {
      setNow(Date.now());
    }, 30_000);
    return () => {
      window.clearInterval(timer);
    };
  }, []);

  const load = useCallback(
    async (force: boolean) => {
      const seq = seqRef.current + 1;
      seqRef.current = seq;
      setLoading(true);
      try {
        const res = await providersBalances({ force });
        if (!mountedRef.current || seq !== seqRef.current) {
          return;
        }
        setData({
          expiringWindowDays: res.expiringWindowDays,
          providers: Array.isArray(res.providers) ? res.providers : [],
          official: Array.isArray(res.official) ? res.official : [],
        });
        setLoaded(true);
        setError('');
      } catch (err) {
        if (!mountedRef.current || seq !== seqRef.current) {
          return;
        }
        const msg = errorText(err);
        setLoaded(true);
        setError(msg);
        if (force) {
          onNotify?.('强制刷新余量失败', msg);
        }
      } finally {
        if (mountedRef.current && seq === seqRef.current) {
          setLoading(false);
        }
      }
    },
    [onNotify],
  );

  useEffect(() => {
    void load(false);
  }, [load, reloadToken]);

  const { rows, hiddenDisabledCount, providerErrors } = useMemo(() => {
    const keyword = query.trim().toLowerCase();
    const accountRows: AccountBalanceRow[] = [];
    const errors: { provider: string; error: string }[] = [];
    let hiddenCount = 0;

    data.providers.forEach((prov: ProviderBalanceRow, index: number) => {
      if (prov.error !== undefined && prov.error !== '') {
        errors.push({ provider: prov.name || prov.provider, error: prov.error });
      }
      const models = Array.isArray(prov.enabledModels) ? prov.enabledModels : [];
      for (const acc of prov.accounts ?? []) {
        const matchesQuery =
          keyword === '' ||
          `${prov.provider} ${prov.name} ${acc.nickname} ${acc.id}`.toLowerCase().includes(keyword);
        if (!matchesQuery) {
          continue;
        }
        if (hideDisabled && (!prov.enabled || !acc.enabled || acc.status === 'disabled')) {
          hiddenCount += 1;
          continue;
        }
        accountRows.push({
          kind: 'account',
          key: `acc:${prov.provider}:${acc.id}`,
          provider: prov.provider,
          providerName: prov.name || prov.provider,
          providerEnabled: prov.enabled,
          providerOrder: index,
          firstInGroup: false,
          enabledModels: models,
          account: acc,
          quota: readAccountQuota(acc.quota),
          activeLimits: parseRateLimits(acc.rateLimits, now),
        });
      }
    });

    accountRows.sort(sortAccountRows);
    accountRows.forEach((row, index) => {
      row.firstInGroup = accountRows[index - 1]?.provider !== row.provider;
    });

    const officialRows: OfficialTableRow[] = [];
    for (const off of data.official) {
      const matchesQuery =
        keyword === '' || `官方 ${off.id} ${off.name}`.toLowerCase().includes(keyword);
      if (!matchesQuery) {
        continue;
      }
      officialRows.push({
        kind: 'official',
        key: `official:${off.id}`,
        official: off,
      });
    }

    return {
      rows: [...accountRows, ...officialRows] as BalanceTableRow[],
      hiddenDisabledCount: hiddenCount,
      providerErrors: errors,
    };
  }, [data, hideDisabled, now, query]);

  const columns = useMemo<readonly TableColumn<BalanceTableRow>[]>(
    () => {
      const base: TableColumn<BalanceTableRow>[] = [
      {
        key: 'provider',
        title: '供应商',
        width: '140px',
        render: (row) => {
          if (row.kind === 'official') {
            return (
              <div className="ma-providers__balance-provider">
                <span className="ma-providers__balance-provider-name">{row.official.name || row.official.id}</span>
                <span className="ma-providers__balance-sub">官方</span>
              </div>
            );
          }
          if (!row.firstInGroup) return null;
          return (
            <div
              className="ma-providers__balance-provider ma-providers__balance-provider--hoverable"
              title={modelsTooltip(row.enabledModels)}
            >
              <span className="ma-providers__balance-provider-name">{row.providerName}</span>
              {!row.providerEnabled && <span className="ma-providers__balance-sub">已停用</span>}
            </div>
          );
        },
      },
      {
        key: 'account',
        title: '账号',
        width: '177px',
        render: (row) => {
          const account = row.kind === 'account' ? row.account : row.official;
          const name = row.kind === 'account' ? row.account.nickname.trim() || maskAccountId(account.id) : account.id;
          return (
            <div className="ma-providers__balance-account-name" title={account.id}>
              {name}
            </div>
          );
        },
      },
      {
        key: 'quota',
        title: '积分 / 余量',
        render: (row) => {
          if (row.kind === 'official') {
            if (row.official.unqueried) return <span className="ma-providers__balance-dim">待刷新</span>;
            const res = row.official.result;
            if (res.error !== undefined && res.error !== '') {
              return (
                <div className="ma-providers__balance-quota">
                  <Tag variant="err">查询失败</Tag>
                  <span className="ma-providers__balance-err" title={res.error}>
                    {res.error}
                  </span>
                </div>
              );
            }
            if (!res.balances?.length) {
              return (
                <span className="ma-providers__balance-dim">
                  {res.is_available ? '可用（暂无余额明细）' : '账户不可用'}
                </span>
              );
            }
            return (
              <div className="ma-providers__balance-quota">
                {res.balances.map((bal, idx) => (
                  <div key={`${bal.currency}-${idx}`} className="ma-providers__balance-currency-row">
                    <strong className="ma-providers__balance-main">
                      {bal.total_balance} {bal.currency}
                    </strong>
                    {(bal.granted_balance !== '' || bal.topped_up_balance !== '') && (
                      <span className="ma-providers__balance-tiers">
                        {bal.granted_balance !== '' && `赠送 ${bal.granted_balance} ${bal.currency}`}
                        {bal.granted_balance !== '' && bal.topped_up_balance !== '' && ' · '}
                        {bal.topped_up_balance !== '' && `充值 ${bal.topped_up_balance} ${bal.currency}`}
                      </span>
                    )}
                  </div>
                ))}
              </div>
            );
          }

          const q = row.quota;
          const accErr = row.account.error ?? '';
          const unitSuffix = q ? formatUnitSuffix(q.unit) : '';
          const isPercentUnit = q !== null && (q.unit.trim() === '%' || q.unit.trim() === 'percent');

          const renderQuotaBody = () => {
            if (q === null || q.unknown) {
              return <span className="ma-providers__balance-dim">待刷新</span>;
            }
            return (
              <CreditBalanceChips quota={q} now={now} windowDays={data.expiringWindowDays}>
                <div className="ma-providers__balance-headline">
                  <strong className="ma-providers__balance-main">
                    {isPercentUnit
                      ? `${formatAmount(q.remaining > 0 ? q.remaining : q.percent)}%`
                      : `${formatAmount(q.remaining)}${unitSuffix}`}
                  </strong>
                  {q.tier === 'free' &&
                    q.dailyBalance <= 0 &&
                    q.expiringBalance <= 0 &&
                    q.longTermBalance <= 0 &&
                    q.permanentBalance <= 0 && (
                      <Tag variant="ok">免费</Tag>
                    )}
                  {(q.tier === 'exhausted' || (q.total > 0 && q.remaining <= 0)) && (
                    <Tag variant="err">已耗尽</Tag>
                  )}
                </div>
              </CreditBalanceChips>
            );
          };

          return (
            <div className="ma-providers__balance-quota">
              {accErr !== '' && (
                <div className="ma-providers__balance-err-line">
                  <Tag variant="err">查询失败</Tag>
                  <span className="ma-providers__balance-err" title={accErr}>
                    {accErr}
                  </span>
                </div>
              )}
              {!accErr && renderQuotaBody()}
            </div>
          );
        },
      },
      {
        key: 'rateLimit',
        title: '限额状态',
        width: '185px',
        render: (row) => {
          if (row.kind === 'official') {
            if (row.official.unqueried) return '—';
            if (row.official.result.error !== undefined && row.official.result.error !== '') {
              return <Tag variant="err">异常</Tag>;
            }
            return row.official.result.is_available ? (
              <span className="ma-providers__balance-ok">正常</span>
            ) : (
              <Tag variant="warn">不可用</Tag>
            );
          }
          if (!row.account.enabled || !row.providerEnabled || row.account.status === 'disabled') return <Tag variant="warn">已停用</Tag>;
          if (row.account.error) return <Tag variant="err">异常</Tag>;
          switch (row.account.status) {
            case 'invalid':
            case 'reauth_required': return <Tag variant="err">需登录</Tag>;
            case 'expired': return <Tag variant="warn">已过期</Tag>;
            case 'locked': return <Tag variant="err">已锁定</Tag>;
            case 'refreshing': return <Tag variant="neutral">续期中</Tag>;
          }
          if (row.activeLimits.length === 0) {
            return <span className="ma-providers__balance-ok">正常</span>;
          }
          return (
            <div className="ma-providers__balance-limits">
              {row.activeLimits.map(({ model, resetAt }) => (
                <span key={model} className="ma-providers__balance-limit-item"
                  title={`模型 ${model} 被限额，预计 ${formatDateTime(resetAt)} 恢复`}>
                  <span>{model}</span> · {formatTimeHm(resetAt)}
                </span>
              ))}
            </div>
          );
        },
      },
      {
        key: 'expiry',
        title: '有效期',
        width: '142px',
        render: (row) => {
          if (row.kind === 'official') {
            return <span className="ma-providers__balance-dim">长期有效</span>;
          }
          const exp = row.account.expiresAt;
          const expired = exp > 0 && exp <= now;
          const renewal = row.account.refreshable ? '自动续期' : '手动续期';
          return (
            <div className="ma-providers__balance-expiry" title={exp > now ? formatDuration(exp - now) + '后到期' : undefined}>
              <span className={expired ? 'ma-providers__balance-expiry-err' : 'ma-providers__balance-expiry-main'}>
                {exp > 0 ? formatDateTime(exp) : '未知'}
              </span>
              {exp > 0 && <span className="ma-providers__balance-sub">{expired ? '已过期' : renewal}</span>}
            </div>
          );
        },
      },
      ];
      if (onCheckin !== undefined) {
        base.push({
          key: 'actions',
          title: '操作',
          width: '76px',
          render: (row) => {
            if (row.kind === 'account' && !row.firstInGroup) return null;
            if (row.kind !== 'account' || checkinProviders?.has(row.provider) !== true) {
              return <span className="ma-providers__balance-dim">—</span>;
            }
            return (
              <Button
                size="sm"
                variant="secondary"
                loading={checkingProvider === row.provider}
                disabled={checkingProvider !== '' && checkingProvider !== row.provider}
                title={`为 ${row.providerName} 的账号签到`}
                onClick={() => {
                  void onCheckin(row.provider).then(() => load(false));
                }}
              >
                签到
              </Button>
            );
          },
        });
      }
      return base;
    },
    [checkinProviders, checkingProvider, data.expiringWindowDays, load, now, onCheckin],
  );

  const latest = rows.reduce((time, row) =>
    row.kind === 'account' ? Math.max(time, row.quota?.updatedAt ?? 0) : time, 0);
  const failures = rows.filter(row => row.kind === 'account' ? row.account.error : row.official.result.error).length;
  const emptyText = loading && !loaded
    ? '正在读取各渠道余量…'
    : hiddenDisabledCount > 0
      ? `暂无符合条件的启用账号（已隐藏 ${hiddenDisabledCount} 个停用账号，取消勾选「隐藏停用账号」可查看）`
      : '暂无账号或官方端点余量数据';

  return (
    <div className="ma-providers__balances">
      <div className="ma-providers__filters">
        <div className="ma-providers__search-box">
          <Input
            icon={<Search size={14} />}
            aria-label="按渠道或账号搜索"
            placeholder="搜索渠道或账号昵称 / ID"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        <label className="ma-providers__check">
          <input
            type="checkbox"
            checked={hideDisabled}
            onChange={(e) => setHideDisabled(e.target.checked)}
          />
          <span>隐藏停用账号</span>
        </label>
        <span className="ma-providers__spacer" />
        <span className="ma-providers__balance-sub">本地快照{latest > 0 && ` · 最近更新 ${formatDateTime(latest)}`}{failures > 0 && ` · ${failures} 个查询失败`}</span>
        {onCheckinAll && (
          <Button
            size="sm"
            variant="secondary"
            icon={<Check size={13} />}
            loading={checkingAll}
            onClick={() => {
              void onCheckinAll().then(() => load(false));
            }}
          >
            一键签到
          </Button>
        )}
        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          loading={loading}
          title="联网刷新各供应商账号和官方 API 的余量"
          onClick={() => void load(true)}
        >
          刷新
        </Button>
      </div>

      {error !== '' && (
        <div className="ma-providers__notice ma-providers__notice--err">
          <AlertTriangle size={14} />
          <span>读取余量失败：{error}</span>
        </div>
      )}

      {providerErrors.map((item) => (
        <div key={item.provider} className="ma-providers__notice ma-providers__notice--warn">
          <AlertTriangle size={14} />
          <span>
            {item.provider} 模型目录读取失败：{item.error}
          </span>
        </div>
      ))}

      <Table
        columns={columns}
        rows={rows}
        rowKey={(row) => row.key}
        emptyText={emptyText}
      />
    </div>
  );
}
