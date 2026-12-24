import type { LedgerUsageSummary } from '../../api/types';

/** 总处理量：输入、输出与缓存命中之和；缓存写入不重复计入，与账本 TotalTokens 口径一致。 */
export function totalTokens(usage: LedgerUsageSummary): number {
  return usage.inputTokens + usage.outputTokens + usage.cacheReadTokens;
}
