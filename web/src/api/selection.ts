import { rpc, RpcClientError, subscribeEvents, type SubscribeEventsOptions } from './client';
import {
  asRecord,
  parseSelectionArchiveDetail,
  parseSelectionArchiveList,
  parseSelectionDecisionDetail,
  parseSelectionEvent,
  parseSelectionPolicy,
  parseSelectionPolicyList,
  parseSelectionRanks,
  parseSelectionReplay,
  parseTaskRecord,
  parseTaskReselect,
  parseTaskReviewRecord,
  readArray,
  readBoolean,
  readNumber,
  readString,
} from './parse';
import {
  ERR_INTERNAL,
  REPLAY_MODE_CURRENT_POLICY,
  REPLAY_MODE_HISTORICAL,
  REPLAY_RESTORE_EXACT,
  REPLAY_RESTORE_PARTIAL,
  REPLAY_RESTORE_UNRESTORABLE,
  RPC_METHODS,
  type ModelCandidateKey,
  type RelativeCost,
  type ReplayMode,
  type ReplayRestoreStatus,
  type RpcMethodMap,
  type SelectionArchiveGetParams,
  type SelectionArchiveListParams,
  type SelectionDecisionGetParams,
  type SelectionDecisionSnapshot,
  type SelectionEvent,
  type SelectionMode,
  type SelectionPolicyGetParams,
  type SelectionPolicySaveParams,
  type SelectionRanksParams,
  type SelectionReplayRPCItem,
  type SelectionReplayRPCParams,
  type SelectionReplayRPCResult,
  type SelectionReviewSubmitParams,
  type TaskReselectParams,
  type TaskReviewRecord,
  type TaskSubmitManualParams,
} from './types';

/** selection.ranks 与 selection.replay 的过滤词上限，对应 SelectionMaxQueryTextLen。 */
export const SELECTION_QUERY_TEXT_MAX = 120;

export const COST_SOURCE_LABELS: Record<string, string> = {
  user_given: '用户填写',
  legacy_price: '旧价折算',
  inherit: '继承上级',
  unknown: '未知',
};

export const METRIC_LABELS: Record<string, string> = {
  intelligence_index: '智能指数',
  swe_atlas_qna: 'SWE-Atlas QnA',
  terminal_bench: 'Terminal-Bench',
  frontier_code: 'FrontierCode',
};

export const SCORE_SOURCE_LABELS: Record<string, string> = {
  measured: '榜单实测',
  user_given: '用户给定',
  folded: '折算推导',
  estimated: '估算',
  unknown: '来源未知',
  missing: '缺分',
};

/** 成本没有固定小数位，过早舍入会将很小的正数显示为零。 */
export function costAmount(cost?: RelativeCost | null): string | null {
  return cost?.known && cost.amount != null && Number.isFinite(cost.amount) && cost.amount > 0
    ? String(cost.amount) : null;
}

export function costTrace(cost: RelativeCost): string {
  return [
    cost.source ? COST_SOURCE_LABELS[cost.source] ?? cost.source : '来源未知',
    cost.legacyPrice != null ? `旧价格原值 ${cost.legacyPrice}` : '',
    cost.sourceNote,
  ].filter(Boolean).join(' · ');
}

/** 同一模型和档位可由多个账号提供，按完整坐标区分候选。 */
export function candidateKey(candidate?: ModelCandidateKey | null): string {
  if (!candidate) return '';
  return JSON.stringify([
    candidate.executor, candidate.tierName, candidate.provider, candidate.accountId,
    candidate.modelFamily, candidate.modelId, candidate.version, candidate.reasoning, candidate.coord,
  ].map(value => value ?? ''));
}

export { executorsList, executorsTierCostClear, executorsTierSave, executorsTierSetReadiness } from './client';

async function request<M extends keyof RpcMethodMap>(
  method: M,
  params: RpcMethodMap[M]['params'],
  parse: (raw: unknown) => RpcMethodMap[M]['result'] | null,
  signal?: AbortSignal,
): Promise<RpcMethodMap[M]['result']> {
  const raw = await rpc(method, params, { signal });
  signal?.throwIfAborted();
  const result = parse(raw);
  if (result === null) {
    throw new RpcClientError(ERR_INTERNAL, `选型响应格式不符合契约（${method}）`);
  }
  return result;
}

export function selectionPolicyList(signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionPolicyList, {}, parseSelectionPolicyList, signal);
}

export function selectionPolicyGet(params: SelectionPolicyGetParams = {}, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionPolicyGet, params, parseSelectionPolicy, signal);
}

export function selectionPolicySave(params: SelectionPolicySaveParams, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionPolicySave, params, parseSelectionPolicy, signal);
}

export function selectionArchiveList(params: SelectionArchiveListParams = {}, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionArchiveList, params, parseSelectionArchiveList, signal);
}

export function selectionArchiveGet(params: SelectionArchiveGetParams, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionArchiveGet, params, parseSelectionArchiveDetail, signal);
}

export function selectionDecisionGet(params: SelectionDecisionGetParams, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionDecisionGet, params, parseSelectionDecisionDetail, signal);
}

export function selectionRanks(params: SelectionRanksParams = {}, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionRanks, params, raw => {
    const result = parseSelectionRanks(raw);
    if (params.board && result?.board.board !== params.board) return null;
    return result;
  }, signal);
}

function validCost(value: unknown): boolean {
  const cost = asRecord(value);
  return typeof cost?.known === 'boolean' && (cost.amount == null || readNumber(cost.amount) !== undefined);
}

function validOptionalSnapshot(value: unknown): value is SelectionDecisionSnapshot | null | undefined {
  if (value == null) return true;
  const rec = asRecord(value);
  if (!rec || (rec.selected != null && !asRecord(rec.selected))) return false;
  if (rec.selectedCost != null && !validCost(rec.selectedCost)) return false;
  if (rec.candidates == null) return true;
  return readArray(rec.candidates)?.every(raw => {
    const row = asRecord(raw);
    return !!row && !!asRecord(row.candidate) && typeof row.eligible === 'boolean'
      && validCost(row.cost) && [row.excludedReasons, row.exclusionDetails, row.missingMetrics]
        .every(list => list == null || readArray(list)?.every(item => typeof item === 'string'));
  }) === true;
}

function readStringArray(value: unknown): string[] | undefined {
  const arr = readArray(value);
  if (!arr) return undefined;
  return arr.map(readString).filter((item): item is string => item !== undefined);
}

function readNumberArray(value: unknown): number[] | undefined {
  const arr = readArray(value);
  if (!arr) return undefined;
  return arr.map(readNumber).filter((item): item is number => item !== undefined);
}

function readReplayMode(value: unknown): ReplayMode | undefined {
  const raw = readString(value);
  if (raw === REPLAY_MODE_HISTORICAL || raw === REPLAY_MODE_CURRENT_POLICY) return raw;
  return undefined;
}

function readRestoreStatus(value: unknown): ReplayRestoreStatus | undefined {
  const raw = readString(value);
  if (raw === REPLAY_RESTORE_EXACT || raw === REPLAY_RESTORE_PARTIAL || raw === REPLAY_RESTORE_UNRESTORABLE) {
    return raw;
  }
  return undefined;
}

function readSelectionMode(value: unknown): SelectionMode | undefined {
  const raw = readString(value);
  if (raw === 'auto' || raw === 'manual' || raw === 'legacy') return raw;
  return undefined;
}

function parseReplayItemRPC(item: SelectionReplayRPCItem): SelectionReplayRPCItem | null {
  const rec = asRecord(item);
  if (!rec || !validOptionalSnapshot(rec.baseline) || !validOptionalSnapshot(rec.proposed)
    || typeof rec.restorable !== 'boolean'
    || !validOptionalSnapshot(rec.autoRecommended) || !validOptionalSnapshot(rec.noLearning)
    || (rec.actualCost != null && !validCost(rec.actualCost))
    || (rec.actualCandidate != null && !asRecord(rec.actualCandidate))) return null;
  const restoreStatus = readRestoreStatus(rec.restoreStatus);
  if (rec.restoreStatus != null && !restoreStatus) return null;
  return {
    ...item,
    restorable: rec.restorable,
    restoreStatus,
    restoreReason: readString(rec.restoreReason),
    missingItems: readStringArray(rec.missingItems),
    actualSelectionMode: readSelectionMode(rec.actualSelectionMode),
    actualManualOverride: readBoolean(rec.actualManualOverride),
    actualPolicyVersion: readNumber(rec.actualPolicyVersion),
    actualDecidedAt: readNumber(rec.actualDecidedAt),
    actualAsOfMs: readNumber(rec.actualAsOfMs),
    autoRecommended: rec.autoRecommended ?? undefined,
    noLearning: rec.noLearning ?? undefined,
    actualVsProposedCostDelta: readNumber(rec.actualVsProposedCostDelta),
    actualVsBaselineCostDelta: readNumber(rec.actualVsBaselineCostDelta),
    baselineNoCandidate: readBoolean(rec.baselineNoCandidate),
    proposedNoCandidate: readBoolean(rec.proposedNoCandidate),
    evidenceCovered: readBoolean(rec.evidenceCovered),
    evidenceMissingItems: readStringArray(rec.evidenceMissingItems),
  };
}

// 通用解析器已校验只读标记、基线和对比快照，并保留每条运行的扩展字段。
function parseSelectionReplayRPC(value: unknown, expectedMode: ReplayMode): SelectionReplayRPCResult | null {
  const base = parseSelectionReplay(value);
  const rec = asRecord(value);
  if (!base || !rec) return null;
  const mode = readReplayMode(rec.mode);
  if (mode !== expectedMode) return null;
  const items: SelectionReplayRPCItem[] = [];
  for (const item of base.items) {
    const parsed = parseReplayItemRPC(item);
    if (!parsed) return null;
    items.push(parsed);
  }
  return {
    ...base,
    mode,
    effectiveAsOfMs: readNumber(rec.effectiveAsOfMs),
    policyVersions: readNumberArray(rec.policyVersions),
    offset: readNumber(rec.offset),
    limit: readNumber(rec.limit),
    restorableCount: readNumber(rec.restorableCount),
    partialCount: readNumber(rec.partialCount),
    unrestorableCount: readNumber(rec.unrestorableCount),
    manualOverrideCount: readNumber(rec.manualOverrideCount),
    baselineNoCandidateCount: readNumber(rec.baselineNoCandidateCount),
    proposedNoCandidateCount: readNumber(rec.proposedNoCandidateCount),
    evidenceCoverageRate: readNumber(rec.evidenceCoverageRate),
    evidenceCoveredCount: readNumber(rec.evidenceCoveredCount),
    missingEvidenceCount: readNumber(rec.missingEvidenceCount),
    actualCostTotal: readNumber(rec.actualCostTotal),
    actualCostKnownCount: readNumber(rec.actualCostKnownCount),
    theoreticalVsActualCostDelta: readNumber(rec.theoreticalVsActualCostDelta),
    baselineVsActualCostDelta: readNumber(rec.baselineVsActualCostDelta),
    items,
  };
}

export function selectionReplay(params: SelectionReplayRPCParams, signal?: AbortSignal) {
  const mode = params.mode ?? REPLAY_MODE_CURRENT_POLICY;
  return request(RPC_METHODS.SelectionReplay, params, raw => parseSelectionReplayRPC(raw, mode), signal);
}

export function taskReviewSubmit(params: SelectionReviewSubmitParams, signal?: AbortSignal) {
  return request(RPC_METHODS.TaskReviewSubmit, params, parseTaskReviewRecord, signal);
}

export function taskReselect(params: TaskReselectParams, signal?: AbortSignal) {
  return request(RPC_METHODS.TaskReselect, params, parseTaskReselect, signal);
}

export function taskSubmitManual(params: TaskSubmitManualParams, signal?: AbortSignal) {
  return request(RPC_METHODS.TaskSubmitManual, params, parseTaskRecord, signal);
}

/** 旧记录缺快照时无法判断候选是否耗尽，只有服务端明确给出原因才判为无候选。 */
export function selectionOutcome(snapshot?: SelectionDecisionSnapshot | null) {
  if (snapshot?.selected) return 'selected';
  return snapshot?.noCandidateReason ? 'no_candidate' : 'unknown';
}

export function isTaskReviewEvaluated(review?: TaskReviewRecord | null): boolean {
  return !!review && !review.voided && (review.reviewStatus === 'reviewed' || review.reviewStatus === 'corrected');
}

export function subscribeSelectionEvents(
  onEvent: (event: SelectionEvent) => void,
  options?: SubscribeEventsOptions,
): () => void {
  return subscribeEvents(raw => {
    const event = parseSelectionEvent(raw);
    if (event) onEvent(event);
  }, options);
}

/**
 * 每个独立的列表或详情持有一个实例，切换工作区、筛选或刷新时复用。
 * run 返回本次请求的清理函数，可直接交给 useEffect，旧清理不会取消新请求。
 */
export function createSelectionQuery() {
  let active: AbortController | undefined;

  function cancel() {
    active?.abort();
    active = undefined;
  }

  function run<T>(
    load: (signal: AbortSignal) => Promise<T>,
    onResult: (result: T) => void,
    onError: (error: unknown) => void,
  ): () => void {
    cancel();
    const controller = new AbortController();
    active = controller;

    // 响应可能已完成并排入微任务队列，取消网络请求后仍须核对归属。
    function finish(commit: () => void) {
      if (active !== controller) return;
      active = undefined;
      commit();
    }

    void load(controller.signal).then(
      result => finish(() => onResult(result)),
      error => finish(() => onError(error)),
    );
    return () => {
      if (active === controller) cancel();
    };
  }

  return { run, cancel };
}
