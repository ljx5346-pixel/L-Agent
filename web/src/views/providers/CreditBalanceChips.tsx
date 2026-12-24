/**
 * 可复用三档余量与资源包明细组件（对照 JetHub CreditBalanceRow）：
 * 独立展示 永久（绿色）/ 长期（黄色）/ 临期（红色 + 最早到期倒计时）及周期余额，
 * 严格按账号自身单位隔离展示、不做跨单位混加；悬停展示整行明细与资源包概况（失效包保留最近三个）。
 */
import { formatUnitSuffix } from './quota';
import { type ReactNode, useMemo } from 'react';
import type { QuotaInfo, QuotaPackage } from '../../api/types';

export interface CreditBalanceChipsProps {
  quota: QuotaInfo | null;
  children?: ReactNode;
  windowDays?: number;
  now: number;
}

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

function sortPackages(packages: readonly QuotaPackage[], now: number): QuotaPackage[] {
  return [...packages].sort((a, b) => {
    const availA = a.active && a.remaining > 0 && (a.expiresAt <= 0 || a.expiresAt > now) ? 0 : 1;
    const availB = b.active && b.remaining > 0 && (b.expiresAt <= 0 || b.expiresAt > now) ? 0 : 1;
    if (availA !== availB) {
      return availA - availB;
    }
    const expA = a.expiresAt > 0 ? a.expiresAt : Number.MAX_SAFE_INTEGER;
    const expB = b.expiresAt > 0 ? b.expiresAt : Number.MAX_SAFE_INTEGER;
    if (expA !== expB) {
      return expA - expB;
    }
    return a.name.localeCompare(b.name);
  });
}

export function CreditBalanceChips({ quota, now, children, windowDays }: CreditBalanceChipsProps) {
  const packages = useMemo(
    () => (quota && Array.isArray(quota.packages) ? sortPackages(quota.packages, now) : []),
    [quota, now],
  );

  const availablePackages = useMemo(
    () =>
      packages.filter(
        (pkg) => pkg.active && pkg.remaining > 0 && (pkg.expiresAt <= 0 || pkg.expiresAt > now),
      ),
    [packages, now],
  );

  if (quota === null || quota.unknown) {
    return null;
  }

  const hasAnyTier =
    quota.dailyBalance > 0 ||
    quota.expiringBalance > 0 ||
    quota.longTermBalance > 0 ||
    quota.permanentBalance > 0;

  if (!children && !hasAnyTier && packages.length === 0) {
    return null;
  }

  const unitSuffix = formatUnitSuffix(quota.unit);

  // 若后端已给出 expiringAt 则直接使用；否则在存在临期额度时回退到可用包的最早未来到期时间。
  let earliestExpiringAt = quota.expiringAt;
  if (earliestExpiringAt <= 0 && quota.expiringBalance > 0) {
    for (const pkg of availablePackages) {
      if (pkg.expiresAt > now && (earliestExpiringAt <= 0 || pkg.expiresAt < earliestExpiringAt)) {
        earliestExpiringAt = pkg.expiresAt;
      }
    }
  }

  const expiringCountdown =
    earliestExpiringAt > 0
      ? earliestExpiringAt > now
        ? `（${formatDuration(earliestExpiringAt - now)}后到期）`
        : '（已过期）'
      : '';

  const tiers = [
    { key: 'cycle', label: '周期', amount: quota.dailyBalance,
      suffix: quota.resetAt > now ? `（${formatDuration(quota.resetAt - now)}后重置）` : '' },
    { key: 'perm', label: '永久', amount: quota.permanentBalance },
    { key: 'long', label: '长期', amount: quota.longTermBalance },
    { key: 'expiring', label: '临期', amount: quota.expiringBalance, suffix: expiringCountdown },
  ].filter((tier) => tier.amount > 0).map((tier) => ({
    key: tier.key,
    text: `${tier.label} ${formatAmount(tier.amount)}${unitSuffix}${tier.suffix ?? ''}`,
  }));

  const summary = [
    `剩余 ${formatAmount(unitSuffix === '%' && !quota.remaining ? quota.percent : quota.remaining)}${unitSuffix}`,
    ...tiers.map((tier) => tier.text),
    quota.total > 0 && unitSuffix !== '%' ? `总额 ${formatAmount(quota.total)}${unitSuffix}` : '',
  ].filter(Boolean).join(' · ');
  const glossary = quota.permanentBalance || quota.longTermBalance || quota.expiringBalance
    ? [
        '永久 = 服务端未给到期时间，不会作废',
        windowDays === undefined ? '长期 = 有到期时间，尚未进入临期窗口' : `长期 = 有到期时间，距扣费截止还有 ${windowDays} 天以上`,
        windowDays === undefined ? '临期 = 已进入临期窗口，优先消耗' : `临期 = 距扣费截止不足 ${windowDays} 天，优先消耗`,
      ].join('\n')
    : '';
  // 悬停仅保留最近三个失效包，避免过期记录过长。
  const inactive = packages.filter((pkg) => !pkg.active || (pkg.expiresAt > 0 && pkg.expiresAt <= now))
    .sort((a, b) => b.expiresAt - a.expiresAt);
  const active = packages.filter((pkg) => pkg.active && (pkg.expiresAt <= 0 || pkg.expiresAt > now));
  const detail = [
    packages.length ? `共 ${packages.length} 个资源包，${active.length} 个有效，${availablePackages.length} 个有余额` : '',
    ...[...active, ...inactive.slice(0, 3)].map((pkg) => {
      const flag = !pkg.active || (pkg.expiresAt > 0 && pkg.expiresAt <= now) ? '[已失效] ' : '';
      const total = pkg.total > 0 ? ` / ${formatAmount(pkg.total)}` : '';
      const days = Math.ceil((pkg.expiresAt - now) / 86_400_000);
      const expiry = days > 0 ? ` · 距到期 ${days} 天` : pkg.expiresAt > 0 ? ` · 到期 ${formatDateTime(pkg.expiresAt)}` : '';
      return `${flag}${pkg.name || '未命名'}：${formatAmount(pkg.remaining)}${total}${unitSuffix}${expiry}`;
    }),
  ].filter(Boolean).join('\n');
  const title = [summary, glossary, detail, quota.updatedAt ? `更新于 ${formatDateTime(quota.updatedAt)}` : '']
    .filter(Boolean).join('\n\n');

  // 浏览器优先显示子元素的 title，分档和金额共用外层全文。
  return (
    <div className="ma-providers__balance-tiers" title={title}>
      {children ? <div className="ma-providers__balance-total">{children}</div> : null}
      {tiers.map(({ key, text }) => (
        <span key={key} className={`ma-providers__balance-tier-chip ma-providers__balance-tier-chip--${key}`}>{text}</span>
      ))}
    </div>
  );
}
