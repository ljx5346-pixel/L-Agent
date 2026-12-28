import { rpc, RpcClientError, subscribeEvents, type SubscribeEventsOptions } from './client';
import {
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
} from './parse';
import {
  ERR_INTERNAL,
  RPC_METHODS,
  type RpcMethodMap,
  type SelectionArchiveGetParams,
  type SelectionArchiveListParams,
  type SelectionDecisionGetParams,
  type SelectionDecisionSnapshot,
  type SelectionEvent,
  type SelectionPolicyGetParams,
  type SelectionPolicySaveParams,
  type SelectionRanksParams,
  type SelectionReplayParams,
  type SelectionReviewSubmitParams,
  type TaskReselectParams,
  type TaskReviewRecord,
  type TaskSubmitManualParams,
} from './types';

export { executorsList, executorsTierSave, executorsTierSetReadiness } from './client';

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
  return request(RPC_METHODS.SelectionRanks, params, parseSelectionRanks, signal);
}

export function selectionReplay(params: SelectionReplayParams, signal?: AbortSignal) {
  return request(RPC_METHODS.SelectionReplay, params, parseSelectionReplay, signal);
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
