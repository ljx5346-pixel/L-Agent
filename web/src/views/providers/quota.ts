import { parseQuotaInfo } from '../../api/parse';
import type { JsonValue, QuotaInfo } from '../../api/types';

export function formatUnitSuffix(unit: string): string {
  const trimmed = unit.trim();
  if (trimmed === '') {
    return '';
  }
  if (trimmed === '%' || trimmed === 'percent') {
    return '%';
  }
  return trimmed === 'credits' ? ' 积分' : ` ${trimmed}`;
}

export function readAccountQuota(raw: JsonValue | null): QuotaInfo | null {
  const q = parseQuotaInfo(raw);
  if (!q) {
    return null;
  }
  if (
    !q.unknown &&
    q.remaining === 0 &&
    q.total === 0 &&
    q.unit === '' &&
    q.tier === '' &&
    q.dailyBalance === 0 &&
    q.expiringBalance === 0 &&
    q.longTermBalance === 0 &&
    q.permanentBalance === 0 &&
    q.updatedAt === 0 &&
    q.packages.length === 0
  ) {
    return null;
  }
  return q;
}
