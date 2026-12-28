import { RpcClientError } from './client';
import {
  DISPATCH_RESULT_BLOCKED,
  DISPATCH_RESULT_DONE,
  DISPATCH_RESULT_PARTIAL,
  DISPATCH_STATUS_CANCELLED,
  DISPATCH_STATUS_DONE,
  DISPATCH_STATUS_FAILED,
  DISPATCH_STATUS_QUEUED,
  DISPATCH_STATUS_RUNNING,
  DISPATCH_STATUS_TIMEOUT,
  LOG_KIND_ERROR,
  LOG_KIND_RAW,
  LOG_KIND_STATUS,
  LOG_KIND_TEXT,
  LOG_KIND_THINKING,
  LOG_KIND_TOOL,
  LOG_LEVEL_DEBUG,
  LOG_LEVEL_DIM,
  LOG_LEVEL_ERROR,
  LOG_LEVEL_INFO,
  LOG_LEVEL_WARN,
  LOGWATCH_STATUS_CLOSED,
  LOGWATCH_STATUS_ERROR,
  LOGWATCH_STATUS_FOLLOWING,
  LOGWATCH_STATUS_WAITING,
  SESSION_MODE_EXECUTOR,
  SESSION_MODE_INTERACTIVE,
  SESSION_MODE_SUBAGENT,
  SESSION_STATUS_CANCELLED,
  SESSION_STATUS_DONE,
  SESSION_STATUS_FAILED,
  SESSION_STATUS_IDLE,
  SESSION_STATUS_RUNNING,
  SESSION_STATUS_WAITING_APPROVAL,
  SESSION_STATUS_WAITING_INPUT,
  SKIN_NIGHT,
  SKIN_PAPER,
  SKIN_CELADON,
  TERMINAL_PRESET_KIND_SHELL,
  TERMINAL_PRESET_KIND_TOOL,
  TERMINAL_STATUS_CLOSED,
  TERMINAL_STATUS_EXITED,
  TERMINAL_STATUS_FAILED,
  TERMINAL_STATUS_RUNNING,
  TOPIC_SELECTION_ARCHIVE_CHANGED,
  TOPIC_SELECTION_DECISION_CHANGED,
  TOPIC_SELECTION_POLICY_CHANGED,
  TOPIC_TASK_REVIEW_CHANGED,
  type ApiEvent,
  type ModelRankRow,
  type SelectionArchiveDetail,
  type SelectionArchiveItem,
  type SelectionArchiveListResult,
  type SelectionArchiveRun,
  type SelectionDecisionDetail,
  type SelectionDecisionSnapshot,
  type SelectionEvent,
  type SelectionPolicyListResult,
  type SelectionPolicyVersionItem,
  type SelectionRanksResult,
  type SelectionReplayItem,
  type SelectionReplayRPCResult,
  type TaskReselectResult,
  type TaskReviewRecord,
  type AccountInfo,
  type AccountResetResult,
  type AccountRetestItem,
  type AccountRetestResult,
  type AccountTestResult,
  type AggregateResult,
  type AggregateCatalogCandidate,
  type AggregateCatalogItem,
  type AggregateExpiryCandidate,
  type AggregateProbeExpiryResult,
  type AggregateRejectNonExpiringResult,
  type AggregateRejectionsResult,
  type AggregateTablesResult,
  type ApprovalRequest,
  type BackupExportResult,
  type BackupImportResult,
  type CommEntryInfo,
  type DispatchFinishedEvent,
  type DispatchRecord,
  type DispatchResultStatus,
  type DispatchStatus,
  type GatewayStatus,
  type GatewayModelEntry,
  type GatewayModelReasoningEfforts,
  type GatewayProviderModels,
  type GatewayReasoningEffort,
  type GatewayReasoningEffortResolution,
  type JsonValue,
  type LedgerDailyDeleteResult,
  type LedgerDailyDetailResult,
  type LedgerDailyExportResult,
  type LedgerDailyHeatmapDay,
  type LedgerDailyHeatmapResult,
  type LedgerDailyTreeNode,
  type LedgerPerfStats,
  type LedgerCommEvent,
  type LedgerDailyPoint,
  type LedgerModelRow,
  type LedgerProviderRow,
  type LedgerSummaryResult,
  type LedgerTaskRow,
  type LedgerUpdatedEvent,
  type LedgerUsageSummary,
  type ExternalMainAgentPreset,
  type LogKind,
  type LogLevel,
  type LogLine,
  type LogLineDetail,
  type LogStreamMeta,
  type LogTokenUsage,
  type LogwatchLineEvent,
  type LogwatchStatusEvent,
  type LogwatchStreamStatus,
  type LoginStepEvent,
  type MainAgentOptionsResult,
  type MigratePreviewResult,
  type MigrateRunResult,
  type MigrateSourcePreview,
  type ProviderCard,
  type ProviderPermanentLockResult,
  type ProviderQuotaSummary,
  type ProvidersGatewayEffortsResult,
  type ProvidersGatewayModelsResult,
  type ProvidersGatewayStatusResult,
  type ProvidersOnboardingClaimResult,
  type ProvidersSettingsResult,
  type QuotaInfo,
  type QuotaPackage,
  type ProvidersChangedEvent,
  type ProvidersOverviewResult,
  type QuestionRequest,
  type RefreshLogEvent,
  type RefreshLogItem,
  type SessionLogEvent,
  type SessionMeta,
  type SessionMode,
  type SessionStatus,
  type SessionAttachmentGetResult,
  type SessionAttachmentMeta,
  type SessionEventAttachment,
  type Skin,
  type SliceEntry,
  type SliceList,
  type SlicesChangedEvent,
  type StatusField,
  type StatusFieldPart,
  type StatusSnapshotResult,
  type TerminalListChangedEvent,
  type TerminalMeta,
  type TerminalOutputEvent,
  type TerminalPreset,
  type TerminalPresetKind,
  type TerminalPresetsResult,
  type TerminalSnapshotResult,
  type TerminalStatus,
  type TaskFinishedEvent,
  type TaskMessageResult,
  type TaskRecord,
  type TaskUpdatedEvent,
  type TerminalStatusEvent,
  type TierInfo,
  type WorkspaceItem,
} from './types';

/**
 * SSE 事件负载与 RPC 结果经 JSON 传输后为 unknown，
 * 这里的收窄函数把负载还原为契约类型；返回 null 表示负载与契约不符，由调用方回退到全量重拉。
 */

export function asRecord(value: unknown): Record<string, unknown> | null {
  if (typeof value !== 'object' || value === null || Array.isArray(value)) {
    return null;
  }
  return value as Record<string, unknown>;
}

export function readString(value: unknown): string | undefined {
  return typeof value === 'string' ? value : undefined;
}

export function readNumber(value: unknown): number | undefined {
  return typeof value === 'number' && Number.isFinite(value) ? value : undefined;
}

export function readBoolean(value: unknown): boolean | undefined {
  return typeof value === 'boolean' ? value : undefined;
}

export function readArray(value: unknown): unknown[] | undefined {
  return Array.isArray(value) ? value : undefined;
}

export function errorText(err: unknown): string {
  if (err instanceof RpcClientError) {
    return err.message;
  }
  if (err instanceof Error) {
    return err.message;
  }
  return String(err);
}

export function parseSkin(value: unknown): Skin | null {
  const skin = readString(asRecord(value)?.skin);
  if (skin === SKIN_NIGHT || skin === SKIN_PAPER || skin === SKIN_CELADON) {
    return skin;
  }
  return null;
}

export function parseWorkspaceList(value: unknown): WorkspaceItem[] | null {
  const items = readArray(asRecord(value)?.items);
  if (!items) {
    return null;
  }
  const out: WorkspaceItem[] = [];
  for (const raw of items) {
    const item = asRecord(raw);
    const path = readString(item?.path);
    if (path === undefined) {
      return null;
    }
    out.push({
      path,
      favorite: readBoolean(item?.favorite) ?? false,
      lastOpenedAt: readNumber(item?.lastOpenedAt) ?? 0,
      exists: readBoolean(item?.exists) ?? false,
    });
  }
  return out;
}

export function parseStatusFields(value: unknown): StatusField[] | null {
  const fields = readArray(asRecord(value)?.fields);
  if (!fields) {
    return null;
  }
  const out: StatusField[] = [];
  for (const raw of fields) {
    const field = asRecord(raw);
    const key = readString(field?.key);
    if (key === undefined) {
      return null;
    }
    const rawParts = readArray(field?.parts);
    const parts: StatusFieldPart[] = [];
    if (rawParts) {
      for (const rawPart of rawParts) {
        const part = asRecord(rawPart);
        const partKey = readString(part?.key);
        if (partKey === undefined) {
          continue;
        }
        const count = readNumber(part?.count);
        parts.push({
          key: partKey,
          label: readString(part?.label) ?? partKey,
          value: readString(part?.value) ?? '',
          ...(count !== undefined ? { count } : {}),
        });
      }
    }
    out.push({
      key,
      label: readString(field?.label) ?? key,
      value: readString(field?.value) ?? '',
      level: readString(field?.level) ?? '',
      ...(parts.length > 0 ? { parts } : {}),
    });
  }
  return out;
}

export function parseStatusSnapshot(value: unknown): StatusSnapshotResult | null {
  const record = asRecord(value);
  const fields = parseStatusFields(record);
  if (!fields) {
    return null;
  }
  const rawWip = readNumber(record?.wip);
  const wip = rawWip !== undefined && rawWip >= 0 ? Math.trunc(rawWip) : 0;
  return { fields, wip };
}

function readSessionMode(value: unknown): SessionMode {
  const mode = readString(value);
  if (mode === SESSION_MODE_EXECUTOR || mode === SESSION_MODE_SUBAGENT) {
    return mode;
  }
  return SESSION_MODE_INTERACTIVE;
}

function readSessionStatus(value: unknown): SessionStatus {
  const status = readString(value);
  if (
    status === SESSION_STATUS_RUNNING ||
    status === SESSION_STATUS_WAITING_APPROVAL ||
    status === SESSION_STATUS_WAITING_INPUT ||
    status === SESSION_STATUS_DONE ||
    status === SESSION_STATUS_FAILED ||
    status === SESSION_STATUS_CANCELLED
  ) {
    return status;
  }
  return SESSION_STATUS_IDLE;
}

export function parseSessionMeta(value: unknown): SessionMeta | null {
  const meta = asRecord(value);
  const id = readString(meta?.id);
  const workspacePath = readString(meta?.workspacePath);
  if (id === undefined || workspacePath === undefined) {
    return null;
  }
  return {
    id,
    workspacePath,
    title: readString(meta?.title) ?? '',
    mode: readSessionMode(meta?.mode),
    tier: readString(meta?.tier) ?? '',
    modelSource: readString(meta?.modelSource) ?? '',
    modelId: readString(meta?.modelId) ?? '',
    reasoning: readString(meta?.reasoning) ?? '',
    contextWindow: readNumber(meta?.contextWindow),
    lastRoute: parseSessionLastRoute(meta?.lastRoute),
    status: readSessionStatus(meta?.status),
    parentId: readString(meta?.parentId) ?? '',
    forkSeq: readNumber(meta?.forkSeq) ?? 0,
    taskId: readString(meta?.taskId) ?? '',
    eventCount: readNumber(meta?.eventCount) ?? 0,
    inputTokens: readNumber(meta?.inputTokens) ?? 0,
    outputTokens: readNumber(meta?.outputTokens) ?? 0,
    createdAt: readNumber(meta?.createdAt) ?? 0,
    updatedAt: readNumber(meta?.updatedAt) ?? 0,
  };
}

export function parseApprovalRequest(value: unknown): ApprovalRequest | null {
  const req = asRecord(value);
  const requestId = readString(req?.requestId);
  const tool = readString(req?.tool);
  if (requestId === undefined || tool === undefined) {
    return null;
  }
  return {
    requestId,
    tool,
    slice: readString(req?.slice) ?? '',
    summary: readString(req?.summary) ?? '',
    command: readString(req?.command) ?? '',
  };
}

export function parseQuestionRequest(value: unknown): QuestionRequest | null {
  const req = asRecord(value);
  const requestId = readString(req?.requestId);
  const question = readString(req?.question);
  if (requestId === undefined || question === undefined) {
    return null;
  }
  const options: string[] = [];
  for (const raw of readArray(req?.options) ?? []) {
    const option = readString(raw);
    if (option !== undefined) {
      options.push(option);
    }
  }
  return { requestId, question, options };
}

export function parseTaskMessageResult(value: unknown): TaskMessageResult | null {
  const rec = asRecord(value);
  const runId = readString(rec?.runId);
  const sessionId = readString(rec?.sessionId);
  const inputId = readString(rec?.inputId);
  const queued = readBoolean(rec?.queued);
  if (!runId || !sessionId || !inputId || queued === undefined) return null;
  return { runId, sessionId, inputId, queued };
}

export function parseSessionLogEvent(value: unknown): SessionLogEvent | null {
  const ev = asRecord(value);
  const type = readString(ev?.type);
  if (type === undefined) {
    return null;
  }
  return {
    seq: readNumber(ev?.seq) ?? 0,
    ts: readNumber(ev?.ts) ?? 0,
    type,
    data: ev?.data,
  };
}

/**
 * 附件字段在 RPC 结果里是驼峰、在会话事件负载里是蛇形，
 * 两条来源都要能解析，故按两种键名各读一次。
 */
function readAliasedString(
  rec: Record<string, unknown> | null,
  camel: string,
  snake: string,
): string {
  return readString(rec?.[camel]) ?? readString(rec?.[snake]) ?? '';
}

function readAliasedBoolean(
  rec: Record<string, unknown> | null,
  camel: string,
  snake: string,
): boolean {
  return readBoolean(rec?.[camel]) ?? readBoolean(rec?.[snake]) ?? false;
}

/** 会话附件元信息摘要；缺少 id 即视为契约不符。 */
export function parseSessionAttachmentMeta(value: unknown): SessionAttachmentMeta | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined) {
    return null;
  }
  return {
    id,
    name: readString(rec?.name) ?? '',
    mediaType: readAliasedString(rec, 'mediaType', 'media_type'),
    size: readNumber(rec?.size) ?? 0,
    isImage: readAliasedBoolean(rec, 'isImage', 'is_image'),
  };
}

/** message.user 事件里的单条附件记录；缺少 id 即视为契约不符。 */
export function parseSessionEventAttachment(value: unknown): SessionEventAttachment | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined) {
    return null;
  }
  return {
    id,
    name: readString(rec?.name) ?? '',
    media_type: readAliasedString(rec, 'mediaType', 'media_type'),
    size: readNumber(rec?.size) ?? 0,
    is_image: readAliasedBoolean(rec, 'isImage', 'is_image'),
    rel_path: readAliasedString(rec, 'relPath', 'rel_path'),
  };
}

/** message.user 的附件列表；不是数组时返回空列表，界面按「无附件」渲染。 */
export function parseSessionEventAttachments(value: unknown): SessionEventAttachment[] {
  const out: SessionEventAttachment[] = [];
  for (const raw of readArray(value) ?? []) {
    const attachment = parseSessionEventAttachment(raw);
    if (attachment) {
      out.push(attachment);
    }
  }
  return out;
}

/** session.attachment.get 的结果；缺少正文即视为契约不符。 */
export function parseSessionAttachmentGetResult(value: unknown): SessionAttachmentGetResult | null {
  const rec = asRecord(value);
  const dataBase64 = readString(rec?.dataBase64) ?? readString(rec?.data_base64);
  if (dataBase64 === undefined) {
    return null;
  }
  return {
    mediaType: readAliasedString(rec, 'mediaType', 'media_type'),
    name: readString(rec?.name) ?? '',
    dataBase64,
  };
}

/** 布局数据缺失或结构不符时按导航展开处理。 */
export function parseNavCollapsed(value: unknown): boolean {
  return readBoolean(asRecord(value)?.navCollapsed) ?? false;
}

function readDispatchStatus(value: unknown): DispatchStatus {
  const s = readString(value);
  if (
    s === DISPATCH_STATUS_QUEUED ||
    s === DISPATCH_STATUS_RUNNING ||
    s === DISPATCH_STATUS_DONE ||
    s === DISPATCH_STATUS_FAILED ||
    s === DISPATCH_STATUS_TIMEOUT ||
    s === DISPATCH_STATUS_CANCELLED
  ) {
    return s;
  }
  return DISPATCH_STATUS_RUNNING;
}

function readDispatchResultStatus(value: unknown): DispatchResultStatus | '' {
  const s = readString(value);
  if (
    s === DISPATCH_RESULT_DONE ||
    s === DISPATCH_RESULT_PARTIAL ||
    s === DISPATCH_RESULT_BLOCKED
  ) {
    return s;
  }
  return '';
}

function readLogwatchStatus(value: unknown): LogwatchStreamStatus {
  const s = readString(value);
  if (
    s === LOGWATCH_STATUS_WAITING ||
    s === LOGWATCH_STATUS_FOLLOWING ||
    s === LOGWATCH_STATUS_CLOSED ||
    s === LOGWATCH_STATUS_ERROR
  ) {
    return s;
  }
  return LOGWATCH_STATUS_WAITING;
}

function readLogLevel(value: unknown): LogLevel {
  const s = readString(value);
  if (
    s === LOG_LEVEL_INFO ||
    s === LOG_LEVEL_WARN ||
    s === LOG_LEVEL_ERROR ||
    s === LOG_LEVEL_DEBUG ||
    s === LOG_LEVEL_DIM
  ) {
    return s;
  }
  return LOG_LEVEL_INFO;
}

function readLogKind(value: unknown): LogKind {
  const s = readString(value);
  if (
    s === LOG_KIND_TEXT ||
    s === LOG_KIND_TOOL ||
    s === LOG_KIND_THINKING ||
    s === LOG_KIND_STATUS ||
    s === LOG_KIND_ERROR ||
    s === LOG_KIND_RAW
  ) {
    return s;
  }
  return LOG_KIND_RAW;
}

export function parseDispatchRecord(value: unknown): DispatchRecord | null {
  const rec = asRecord(value);
  const runId = readString(rec?.runId);
  if (runId === undefined) {
    return null;
  }
  return {
    ...parseTaskSelectionFields(rec),
    runId,
    taskKey: readString(rec?.taskKey) ?? '',
    workspacePath: readString(rec?.workspacePath) ?? '',
    listId: readString(rec?.listId) ?? '',
    sliceId: readString(rec?.sliceId) ?? '',
    title: readString(rec?.title) ?? '',
    tier: readString(rec?.tier) ?? '',
    sessionId: readString(rec?.sessionId) ?? '',
    logPath: readString(rec?.logPath) ?? '',
    resultPath: readString(rec?.resultPath) ?? '',
    status: readDispatchStatus(rec?.status),
    exitCode: readNumber(rec?.exitCode) ?? -1,
    filesChanged: readNumber(rec?.filesChanged) ?? 0,
    resultStatus: readDispatchResultStatus(rec?.resultStatus),
    errorMessage: readString(rec?.errorMessage) ?? '',
    startedAt: readNumber(rec?.startedAt) ?? 0,
    finishedAt: readNumber(rec?.finishedAt) ?? 0,
    elapsedSec: readNumber(rec?.elapsedSec) ?? 0,
    resultJson: rec?.resultJson as JsonValue | undefined,
    origin: readString(rec?.origin) ?? '',
    executor: readString(rec?.executor) ?? '',
    seq: readNumber(rec?.seq) ?? 0,
  };
}

/** task.get 等入口返回的通用任务记录；缺 runId 即视为契约不符。 */
export function parseTaskRecord(value: unknown): TaskRecord | null {
  const rec = asRecord(value);
  const runId = readString(rec?.runId);
  if (!runId) {
    return null;
  }
  return {
    ...parseTaskSelectionFields(rec),
    modelFamily: readString(rec?.modelFamily),
    modelVersion: readString(rec?.modelVersion),
    facts: asRecord(rec?.facts) ?? undefined,
    delegation: asRecord(rec?.delegation) ?? undefined,
    requestFingerprint: readString(rec?.requestFingerprint),
    metadata: rec?.metadata as JsonValue | undefined,
    health: rec?.health as JsonValue | undefined,
    runId,
    taskKey: readString(rec?.taskKey) ?? '',
    workspacePath: readString(rec?.workspacePath) ?? '',
    listId: readString(rec?.listId) ?? '',
    sliceId: readString(rec?.sliceId) ?? '',
    title: readString(rec?.title) ?? '',
    tier: readString(rec?.tier) ?? '',
    sessionId: readString(rec?.sessionId) ?? '',
    logPath: readString(rec?.logPath) ?? '',
    resultPath: readString(rec?.resultPath) ?? '',
    status: readDispatchStatus(rec?.status),
    exitCode: readNumber(rec?.exitCode) ?? -1,
    filesChanged: readNumber(rec?.filesChanged) ?? 0,
    resultStatus: readDispatchResultStatus(rec?.resultStatus),
    errorMessage: readString(rec?.errorMessage) ?? '',
    startedAt: readNumber(rec?.startedAt) ?? 0,
    finishedAt: readNumber(rec?.finishedAt) ?? 0,
    elapsedSec: readNumber(rec?.elapsedSec) ?? 0,
    resultJson: rec?.resultJson as JsonValue | undefined,
    requestId: readString(rec?.requestId) ?? '',
    origin: readString(rec?.origin) ?? '',
    executor: readString(rec?.executor) ?? '',
    seq: readNumber(rec?.seq) ?? 0,
    reused: readBoolean(rec?.reused) ?? false,
  };
}

function readChoice<const T extends string>(value: unknown, ...choices: T[]): T | undefined {
  return choices.find(choice => choice === value);
}

function parseTaskSelectionFields(rec: Record<string, unknown> | null) {
  return {
    taskUid: readString(rec?.taskUid),
    taskKind: readChoice(rec?.taskKind, 'list', 'standalone'),
    taskId: readString(rec?.taskId) || readString(rec?.sliceId),
    parentRunId: readString(rec?.parentRunId),
    attempt: readNumber(rec?.attempt),
    selectionMode: readChoice(rec?.selectionMode, 'auto', 'manual', 'legacy'),
    decision: rec && isDecisionSnapshot(rec.decision) ? rec.decision : undefined,
    deliveryStatus: readChoice(rec?.deliveryStatus, '', 'done', 'partial', 'blocked', 'failed'),
    reviewStatus: readChoice(rec?.reviewStatus, 'unreviewed', 'reviewed', 'corrected', 'voided'),
    reviewGrade: readChoice(rec?.reviewGrade, 'A', 'B', 'C', 'D', 'E', 'N'),
    latestReview: parseTaskReviewRecord(rec?.latestReview) ?? undefined,
  };
}

// Go 的 nil 切片编码为 null。缺字段或坏行则整页报错，避免把请求异常显示为无数据。
function selectionRows<T>(value: unknown, valid: (item: unknown) => item is T): T[] | null {
  if (value === null) return [];
  const rows = readArray(value);
  return rows?.every(valid) ? rows : null;
}

function selectionPage(rec: Record<string, unknown>) {
  const total = readNumber(rec.total);
  const offset = readNumber(rec.offset);
  const limit = readNumber(rec.limit);
  return total !== undefined && offset !== undefined && limit !== undefined ? { total, offset, limit } : null;
}

function isPolicyVersion(value: unknown): value is SelectionPolicyVersionItem {
  const rec = asRecord(value);
  const policy = asRecord(rec?.policy);
  return readNumber(rec?.version) !== undefined && readNumber(policy?.version) !== undefined
    && readNumber(policy?.baselineTotal) !== undefined && readBoolean(policy?.enabled) !== undefined
    && !!asRecord(policy?.weights) && !!asRecord(policy?.defaultCategory) && !!asRecord(policy?.feedback)
    && !!asRecord(policy?.retry) && !!asRecord(policy?.legacyPriceMap);
}

export function parseSelectionPolicy(value: unknown): SelectionPolicyVersionItem | null {
  return isPolicyVersion(value) ? value : null;
}

export function parseSelectionPolicyList(value: unknown): SelectionPolicyListResult | null {
  const versions = selectionRows(asRecord(value)?.versions, isPolicyVersion);
  return versions && { versions };
}

function validCost(value: unknown): boolean {
  const cost = asRecord(value);
  return typeof cost?.known === 'boolean' && (cost.amount == null || readNumber(cost.amount) !== undefined);
}

function validCorrection(value: unknown): boolean {
  if (value == null) return true;
  const correction = asRecord(value);
  const samples = asRecord(correction?.samples);
  return readNumber(correction?.delta) !== undefined && readNumber(samples?.effectiveSamples) !== undefined;
}

function validScores(...scores: unknown[]): boolean {
  return scores.every(score => score == null || readNumber(score) !== undefined);
}

function isDecisionSnapshot(value: unknown): value is SelectionDecisionSnapshot {
  const rec = asRecord(value);
  if (!rec || (rec.selected != null && !asRecord(rec.selected))) return false;
  if (!validScores(rec.selectedBaseScore, rec.selectedDelta, rec.selectedFinalScore)) return false;
  if (rec.selectedCost != null && !validCost(rec.selectedCost)) return false;
  return rec.candidates == null || readArray(rec.candidates)?.every(value => {
    const item = asRecord(value);
    return !!asRecord(item?.candidate) && typeof item?.eligible === 'boolean'
      && validScores(item.baseScore, item.finalScore, item.valueRatio)
      && validCost(item.cost) && validCorrection(item.correction);
  }) === true;
}

function isReview(value: unknown): value is TaskReviewRecord {
  const rec = asRecord(value);
  if (!rec || !readString(rec.runId)) return false;
  if (rec.evidence != null && !asRecord(rec.evidence)) return false;
  return rec.criteria == null || readArray(rec.criteria)?.every(value => {
    const criterion = asRecord(value);
    return typeof criterion?.criterion === 'string'
      && (criterion.passed == null || typeof criterion.passed === 'boolean');
  }) === true;
}

export function parseTaskReviewRecord(value: unknown): TaskReviewRecord | null {
  return isReview(value) ? value : null;
}

function isArchiveItem(value: unknown): value is SelectionArchiveItem {
  return !!readString(asRecord(value)?.taskUid);
}

export function parseSelectionArchiveList(value: unknown): SelectionArchiveListResult | null {
  const rec = asRecord(value);
  const page = rec && selectionPage(rec);
  const items = selectionRows(rec?.items, isArchiveItem);
  return page && items && { ...page, items };
}

function isArchiveRun(value: unknown): value is SelectionArchiveRun {
  const rec = asRecord(value);
  if (!rec || !readString(rec.runId) || (rec.review != null && !isReview(rec.review))) return false;
  if (rec.invocations != null && !readArray(rec.invocations)?.every(asRecord)) return false;
  return rec.decisions == null || readArray(rec.decisions)?.every(value => {
    const decision = asRecord(value);
    return readNumber(decision?.revision) !== undefined
      && (decision?.snapshot == null || isDecisionSnapshot(decision.snapshot));
  }) === true;
}

export function parseSelectionArchiveDetail(value: unknown): SelectionArchiveDetail | null {
  const rec = asRecord(value);
  const total = readNumber(rec?.total);
  const runs = selectionRows(rec?.runs, isArchiveRun);
  return rec && isArchiveItem(rec.task) && total !== undefined && runs ? { task: rec.task, runs, total } : null;
}

export function parseSelectionDecisionDetail(value: unknown): SelectionDecisionDetail | null {
  const rec = asRecord(value);
  const runId = readString(rec?.runId);
  const frozen = readBoolean(rec?.frozen);
  if (!rec || !runId || frozen === undefined) return null;
  const decision = isDecisionSnapshot(rec.decision) ? rec.decision : undefined;
  if ((frozen || rec.decision != null) && !decision) return null;
  const review = parseTaskReviewRecord(rec.review);
  const reviewHistory = selectionRows(rec.reviewHistory ?? null, isReview);
  if ((rec.review != null && !review) || !reviewHistory) return null;
  return {
    runId, frozen, decision, review: review ?? undefined, reviewHistory,
    taskUid: readString(rec.taskUid),
    taskKind: readChoice(rec.taskKind, 'list', 'standalone'),
    taskId: readString(rec.taskId) || readString(rec.sliceId),
    workspacePath: readString(rec.workspacePath),
    status: readString(rec.status),
    resultStatus: readString(rec.resultStatus),
    selectionMode: readChoice(rec.selectionMode, 'auto', 'manual', 'legacy'),
    delegation: asRecord(rec.delegation) ?? undefined,
  };
}

function isRankRow(value: unknown): value is ModelRankRow {
  const row = asRecord(value);
  return !!row && !!asRecord(row.candidate) && validCost(row.cost) && validCorrection(row.correction)
    && validScores(row.capabilityScore, row.trackRecordScore, row.valueScore, row.efficiencyScore,
      row.reliabilityRate, row.coverageRate, row.reworkRate, row.reworkCost)
    && readNumber(row.rank) !== undefined && readNumber(row.sampleCount) !== undefined
    && readNumber(row.effectiveSamples) !== undefined && typeof row.sampleSufficient === 'boolean';
}

export function parseSelectionRanks(value: unknown): SelectionRanksResult | null {
  const rec = asRecord(value);
  const page = rec && selectionPage(rec);
  const data = asRecord(rec?.board);
  const board = readChoice(data?.board, 'capability', 'track_record', 'value');
  const policyVersion = readNumber(data?.policyVersion);
  const rows = selectionRows(data?.rows, isRankRow);
  if (!page || !board || policyVersion === undefined || !rows) return null;
  return {
    ...page,
    board: { board, policyVersion, rows, category: readString(data?.category), asOfMs: readNumber(data?.asOfMs) },
  };
}

function isReplayItem(value: unknown): value is SelectionReplayItem {
  const rec = asRecord(value);
  return !!rec && !!readString(rec.runId) && typeof rec.changed === 'boolean'
    && validScores(rec.scoreDelta, rec.costDelta)
    && (rec.baseline == null || isDecisionSnapshot(rec.baseline))
    && (rec.proposed == null || isDecisionSnapshot(rec.proposed));
}

export function parseSelectionReplay(value: unknown): SelectionReplayRPCResult | null {
  const rec = asRecord(value);
  const items = selectionRows(rec?.items, isReplayItem);
  if (!rec || rec.readOnly !== true || !items) return null;
  const { baselineVersion, proposedVersion, total, changedCount, coverageRate, baselineCoverageRate,
    theoreticalCost, baselineTheoreticalCost, noLearningChangedCount } = rec;
  if (typeof baselineVersion !== 'number' || typeof proposedVersion !== 'number'
    || typeof total !== 'number' || typeof changedCount !== 'number'
    || typeof coverageRate !== 'number' || typeof baselineCoverageRate !== 'number'
    || typeof theoreticalCost !== 'number' || typeof baselineTheoreticalCost !== 'number'
    || typeof noLearningChangedCount !== 'number') return null;
  return {
    baselineVersion, proposedVersion, total, changedCount, coverageRate, baselineCoverageRate,
    theoreticalCost, baselineTheoreticalCost, noLearningChangedCount, readOnly: true,
    asOfMs: readNumber(rec.asOfMs),
    items: items.map(item => ({ ...item, taskId: item.taskId || item.sliceId })),
  };
}

export function parseTaskReselect(value: unknown): TaskReselectResult | null {
  const rec = asRecord(value);
  const counts = asRecord(rec?.counts);
  const parentRunId = readString(rec?.parentRunId);
  if (!rec || !counts || !parentRunId || typeof rec.action !== 'string'
    || typeof rec.retried !== 'boolean' || typeof rec.stopped !== 'boolean'
    || typeof rec.countsTowardSample !== 'boolean') return null;
  const { totalAttempts, reworkSameTier, channelSwitches, escalations } = counts;
  if (typeof totalAttempts !== 'number' || typeof reworkSameTier !== 'number'
    || typeof channelSwitches !== 'number' || typeof escalations !== 'number') return null;
  const record = parseTaskRecord(rec.record);
  if (rec.record != null && !record) return null;
  if (rec.decision != null && !isDecisionSnapshot(rec.decision)) return null;
  return {
    parentRunId,
    taskUid: readString(rec.taskUid),
    action: rec.action,
    reason: readString(rec.reason),
    retried: rec.retried,
    reused: readBoolean(rec.reused),
    stopped: rec.stopped,
    stopReason: readString(rec.stopReason),
    attempt: readNumber(rec.attempt),
    countsTowardSample: rec.countsTowardSample,
    escalationLevel: readNumber(rec.escalationLevel),
    excludedKeys: readStringList(rec.excludedKeys),
    excludedPools: readStringList(rec.excludedPools),
    counts: { totalAttempts, reworkSameTier, channelSwitches, escalations },
    record: record ?? undefined,
    decision: rec.decision ?? undefined,
  };
}

export function parseSelectionEvent(event: ApiEvent): SelectionEvent | null {
  const data = asRecord(event.data);
  if (!data) return null;
  const { seq } = event;
  const runId = readString(data.runId);
  const taskUid = readString(data.taskUid);
  const workspacePath = readString(data.workspacePath);
  switch (event.topic) {
    case TOPIC_SELECTION_POLICY_CHANGED: {
      const version = readNumber(data.version);
      if (version === undefined) return null;
      return { topic: TOPIC_SELECTION_POLICY_CHANGED, seq, data: {
        version, policyHash: readString(data.policyHash), updatedAt: readNumber(data.updatedAt),
        updatedBy: readString(data.updatedBy), changeNote: readString(data.changeNote),
      } };
    }
    case TOPIC_SELECTION_ARCHIVE_CHANGED:
      return { topic: TOPIC_SELECTION_ARCHIVE_CHANGED, seq, data: {
        runId, taskUid, workspacePath, kind: readString(data.kind), recordedAt: readNumber(data.recordedAt),
      } };
    case TOPIC_SELECTION_DECISION_CHANGED:
      if (!runId) return null;
      return { topic: TOPIC_SELECTION_DECISION_CHANGED, seq, data: {
        runId, taskUid, workspacePath, selectionMode: readChoice(data.selectionMode, 'auto', 'manual', 'legacy'),
        policyVersion: readNumber(data.policyVersion), action: readString(data.action), reason: readString(data.reason),
        manualOverride: readBoolean(data.manualOverride), decidedAt: readNumber(data.decidedAt),
      } };
    case TOPIC_TASK_REVIEW_CHANGED:
      if (!runId) return null;
      return { topic: TOPIC_TASK_REVIEW_CHANGED, seq, data: {
        runId, taskUid, workspacePath, reviewId: readString(data.reviewId), revision: readNumber(data.revision),
        reviewStatus: readChoice(data.reviewStatus, 'unreviewed', 'reviewed', 'corrected', 'voided'),
        grade: readChoice(data.grade, 'A', 'B', 'C', 'D', 'E', 'N'),
        reviewerKind: readString(data.reviewerKind), updatedAt: readNumber(data.updatedAt),
      } };
    default:
      return null;
  }
}

export function parseTaskUpdatedEvent(value: unknown): TaskUpdatedEvent | null {
  const record = parseTaskRecord(asRecord(value)?.record);
  return record ? { record } : null;
}

export function parseTaskFinishedEvent(value: unknown): TaskFinishedEvent | null {
  const base = parseDispatchFinishedEvent(value);
  if (!base) {
    return null;
  }
  const rec = asRecord(value);
  const finalStatus = readString(rec?.finalStatus);
  return {
    ...base,
    requestId: readString(rec?.requestId) ?? '',
    finalStatus: finalStatus === DISPATCH_STATUS_QUEUED || finalStatus === DISPATCH_STATUS_RUNNING
      || finalStatus === DISPATCH_STATUS_DONE || finalStatus === DISPATCH_STATUS_FAILED
      || finalStatus === DISPATCH_STATUS_TIMEOUT || finalStatus === DISPATCH_STATUS_CANCELLED
      ? finalStatus
      : DISPATCH_STATUS_DONE,
  };
}

export function parseDispatchFinishedEvent(value: unknown): DispatchFinishedEvent | null {
  const rec = asRecord(value);
  const runId = readString(rec?.runId);
  if (runId === undefined) {
    return null;
  }
  return {
    runId,
    exitCode: readNumber(rec?.exitCode) ?? -1,
    status: readDispatchResultStatus(rec?.status),
    filesChanged: readNumber(rec?.filesChanged) ?? 0,
    logPath: readString(rec?.logPath) ?? '',
    resultPath: readString(rec?.resultPath) ?? '',
    elapsedSec: readNumber(rec?.elapsedSec) ?? 0,
    error: readString(rec?.error) ?? '',
    stderrDetail: readString(rec?.stderrDetail) ?? '',
  };
}

export function parseSliceEntry(value: unknown): SliceEntry | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined) {
    return null;
  }
  const latestRun = rec?.latestRun ? (parseDispatchRecord(rec.latestRun) ?? undefined) : undefined;
  return {
    id,
    order: readNumber(rec?.order) ?? 0,
    description: readString(rec?.description) ?? '',
    dirStack: readString(rec?.dirStack) ?? '',
    fileScope: readString(rec?.fileScope) ?? '',
    agent: readString(rec?.agent) ?? '',
    granularity: readNumber(rec?.granularity) ?? 0,
    category: readString(rec?.category) ?? '',
    model: readString(rec?.model) ?? '',
    coord: readString(rec?.coord) ?? '',
    status: readString(rec?.status) ?? '',
    remark: readString(rec?.remark) ?? '',
    detailPath: readString(rec?.detailPath) ?? '',
    latestRun,
  };
}

export function parseSliceList(value: unknown): SliceList | null {
  const rec = asRecord(value);
  const listId = readString(rec?.listId);
  if (listId === undefined) {
    return null;
  }
  const slices: SliceEntry[] = [];
  for (const raw of readArray(rec?.slices) ?? []) {
    const entry = parseSliceEntry(raw);
    if (entry) {
      slices.push(entry);
    }
  }
  return {
    listId,
    fileName: readString(rec?.fileName) ?? '',
    filePath: readString(rec?.filePath) ?? '',
    archived: rec?.archived === true,
    archiveName: readString(rec?.archiveName) ?? '',
    slices,
  };
}

export function parseSlicesChangedEvent(value: unknown): SlicesChangedEvent | null {
  const workspacePath = readString(asRecord(value)?.workspacePath);
  if (workspacePath === undefined) {
    return null;
  }
  return { workspacePath };
}

export function parseLogStreamMeta(value: unknown): LogStreamMeta | null {
  const rec = asRecord(value);
  const streamId = readString(rec?.streamId);
  if (streamId === undefined) {
    return null;
  }
  return {
    streamId,
    path: readString(rec?.path) ?? '',
    format: readString(rec?.format) ?? '',
    title: readString(rec?.title) ?? '',
    workspacePath: readString(rec?.workspacePath) ?? '',
    runId: readString(rec?.runId) ?? '',
    status: readLogwatchStatus(rec?.status),
    nextSeq: readNumber(rec?.nextSeq) ?? 0,
  };
}

function readOptionalString(value: unknown): string | undefined {
  const text = readString(value);
  return text !== undefined && text !== '' ? text : undefined;
}

function readOptionalCount(value: unknown): number | undefined {
  const n = readNumber(value);
  return n !== undefined && n > 0 ? n : undefined;
}

function parseLogTokenUsage(value: unknown): LogTokenUsage | undefined {
  const rec = asRecord(value);
  if (!rec) {
    return undefined;
  }
  const out: LogTokenUsage = {};
  for (const key of ['inputTokens', 'outputTokens', 'cacheReadTokens', 'cacheWriteTokens', 'reasoningTokens', 'totalTokens'] as const) {
    const n = readOptionalCount(rec[key]);
    if (n !== undefined) {
      out[key] = n;
    }
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

/** 结构化详情只保留确有来源的字段；缺失的耗时、补丁、文件不会用零值或空串补齐。 */
export function parseLogLineDetail(value: unknown): LogLineDetail | undefined {
  const rec = asRecord(value);
  if (!rec) {
    return undefined;
  }
  const out: LogLineDetail = {};
  const command = readOptionalString(rec.command);
  if (command !== undefined) out.command = command;
  const output = readOptionalString(rec.output);
  if (output !== undefined) out.output = output;
  const exitCode = readNumber(rec.exitCode);
  if (exitCode !== undefined) out.exitCode = exitCode;
  const files = (readArray(rec.files) ?? []).filter((item): item is string => typeof item === 'string' && item.trim() !== '');
  if (files.length > 0) out.files = files;
  const patch = readOptionalString(rec.patch);
  if (patch !== undefined) out.patch = patch;
  const durationMs = readOptionalCount(rec.durationMs);
  if (durationMs !== undefined) out.durationMs = durationMs;
  const usage = parseLogTokenUsage(rec.usage);
  if (usage !== undefined) out.usage = usage;
  return Object.keys(out).length > 0 ? out : undefined;
}

export function parseLogLine(value: unknown): LogLine | null {
  const rec = asRecord(value);
  const seq = readNumber(rec?.seq);
  if (seq === undefined) {
    return null;
  }
  const receivedAt = readNumber(rec?.receivedAt);
  const detail = parseLogLineDetail(rec?.detail);
  return {
    seq,
    timestamp: readNumber(rec?.timestamp) ?? 0,
    ...(receivedAt !== undefined ? { receivedAt } : {}),
    level: readLogLevel(rec?.level),
    kind: readLogKind(rec?.kind),
    summary: readString(rec?.summary) ?? '',
    raw: readString(rec?.raw) ?? '',
    isError: readBoolean(rec?.isError) ?? false,
    ...(detail !== undefined ? { detail } : {}),
  };
}

export function parseLogwatchLineEvent(value: unknown): LogwatchLineEvent | null {
  const rec = asRecord(value);
  const streamId = readString(rec?.streamId);
  const line = parseLogLine(rec?.line);
  if (streamId === undefined || !line) {
    return null;
  }
  return { streamId, line };
}

export function parseLogwatchStatusEvent(value: unknown): LogwatchStatusEvent | null {
  const rec = asRecord(value);
  const streamId = readString(rec?.streamId);
  if (streamId === undefined) {
    return null;
  }
  return {
    streamId,
    status: readLogwatchStatus(rec?.status),
    message: readString(rec?.message) ?? '',
  };
}

/* ==================== M3 渠道中心（internal/api/api.go） ==================== */

/**
 * JSON 原样字段：服务端 RawMessage 为空时下发 null，
 * 界面据此区分「尚未采集」与「采集到空对象」。
 */
function readJsonValue(value: unknown): JsonValue | null {
  return value === undefined || value === null ? null : (value as JsonValue);
}

function parseProviderQuota(value: unknown): ProviderQuotaSummary {
  const rec = asRecord(value);
  return {
    remaining: readNumber(rec?.remaining) ?? 0,
    total: readNumber(rec?.total) ?? 0,
    unit: readString(rec?.unit) ?? '',
    unknown: readBoolean(rec?.unknown) ?? true,
  };
}

export function parseProviderCard(value: unknown): ProviderCard | null {
  const rec = asRecord(value);
  const provider = readString(rec?.provider);
  if (provider === undefined) {
    return null;
  }
  return {
    provider,
    supportsCheckin: readBoolean(rec?.supportsCheckin) ?? false,
    supports_onboarding: readBoolean(rec?.supports_onboarding) ?? false,
    supports_permanent_lock: readBoolean(rec?.supports_permanent_lock) ?? false,
    permanent_locked: readBoolean(rec?.permanent_locked) ?? false,
    enabledModelCount: readNumber(rec?.enabledModelCount) ?? 0,
    totalModelCount: readNumber(rec?.totalModelCount) ?? 0,
    displayName: readString(rec?.displayName) ?? provider,
    enabled: readBoolean(rec?.enabled) ?? false,
    orderIndex: readNumber(rec?.orderIndex) ?? 0,
    accountCount: readNumber(rec?.accountCount) ?? 0,
    healthyCount: readNumber(rec?.healthyCount) ?? 0,
    enabledCount: readNumber(rec?.enabledCount) ?? 0,
    quota: parseProviderQuota(rec?.quota),
    lastRefreshAt: readNumber(rec?.lastRefreshAt) ?? 0,
    lastError: readString(rec?.lastError) ?? '',
  };
}

function parseProviderCards(value: unknown): ProviderCard[] | null {
  const items = readArray(value);
  if (!items) {
    return null;
  }
  const out: ProviderCard[] = [];
  for (const raw of items) {
    const card = parseProviderCard(raw);
    if (card) {
      out.push(card);
    }
  }
  return out;
}

export function parseAccountInfo(value: unknown): AccountInfo | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  const provider = readString(rec?.provider);
  if (id === undefined || provider === undefined) {
    return null;
  }
  return {
    id,
    provider,
    nickname: readString(rec?.nickname) ?? '',
    enabled: readBoolean(rec?.enabled) ?? false,
    status: readString(rec?.status) ?? '',
    refreshable: readBoolean(rec?.refreshable) ?? false,
    lastError: readString(rec?.lastError) ?? '',
    createdAt: readNumber(rec?.createdAt) ?? 0,
    expiresAt: readNumber(rec?.expiresAt) ?? 0,
    lastRefreshAt: readNumber(rec?.lastRefreshAt) ?? 0,
    order_index: readNumber(rec?.order_index) ?? 0,
    proxy_url: readString(rec?.proxy_url) ?? '',
    rateLimits: readJsonValue(rec?.rateLimits),
    quota: readJsonValue(rec?.quota),
    meta: readJsonValue(rec?.meta),
  };
}

function parseGatewayStatus(value: unknown): GatewayStatus {
  const rec = asRecord(value);
  return {
    enabled: readBoolean(rec?.enabled) ?? false,
    running: readBoolean(rec?.running) ?? false,
    host: readString(rec?.host) ?? '',
    port: readNumber(rec?.port) ?? 0,
    allowLan: readBoolean(rec?.allowLan) ?? false,
    baseUrl: readString(rec?.baseUrl) ?? '',
    tokenMasked: readString(rec?.tokenMasked) ?? '',
    token: readString(rec?.token) ?? '',
    apiKeyFile: readString(rec?.apiKeyFile) ?? '',
    error: readString(rec?.error) ?? '',
  };
}

export function parseLedgerUsage(value: unknown): LedgerUsageSummary {
  const rec = asRecord(value);
  return {
    requests: readNumber(rec?.requests) ?? 0,
    inputTokens: readNumber(rec?.inputTokens) ?? 0,
    outputTokens: readNumber(rec?.outputTokens) ?? 0,
    cacheReadTokens: readNumber(rec?.cacheReadTokens) ?? 0,
    cacheWriteTokens: readNumber(rec?.cacheWriteTokens) ?? 0,
  };
}

/**
 * 总览缺字段时仍按契约默认值补齐：渠道中心未就绪时服务端返回零值结构，
 * 界面必须能渲染出「暂无数据」而不是把整页判成契约不符。
 */
export function parseProvidersOverview(value: unknown): ProvidersOverviewResult {
  const rec = asRecord(value);
  const providers = parseProviderCards(rec?.providers) ?? [];
  const accounts: AccountInfo[] = [];
  for (const raw of readArray(rec?.accounts) ?? []) {
    const account = parseAccountInfo(raw);
    if (account) {
      accounts.push(account);
    }
  }
  return {
    gateway: parseGatewayStatus(rec?.gateway),
    providers,
    accounts,
    todayUsage: parseLedgerUsage(rec?.todayUsage),
  };
}

export function parseProvidersChangedEvent(value: unknown): ProvidersChangedEvent | null {
  const providers = parseProviderCards(asRecord(value)?.providers);
  if (!providers) {
    return null;
  }
  return { providers };
}

export function parseLoginStepEvent(value: unknown): LoginStepEvent | null {
  const rec = asRecord(value);
  const loginId = readString(rec?.loginId);
  if (loginId === undefined) {
    return null;
  }
  return {
    loginId,
    provider: readString(rec?.provider) ?? '',
    step: readNumber(rec?.step) ?? 0,
    message: readString(rec?.message) ?? '',
    verifyUrl: readString(rec?.verifyUrl) ?? '',
    userCode: readString(rec?.userCode) ?? '',
    qrData: readString(rec?.qrData) ?? '',
    done: readBoolean(rec?.done) ?? false,
    error: readString(rec?.error) ?? '',
    friendlyHint: readString(rec?.friendlyHint) ?? '',
  };
}

export function parseAggregateResult(value: unknown): AggregateResult {
  const rec = asRecord(value);
  const models: AggregateCatalogItem[] = [];
  for (const raw of readArray(rec?.models) ?? []) {
    const item = asRecord(raw);
    const id = readString(item?.id);
    if (id === undefined) {
      continue;
    }
    const candidates: AggregateCatalogCandidate[] = [];
    for (const rawCandidate of readArray(item?.candidates) ?? []) {
      const candidate = asRecord(rawCandidate);
      const provider = readString(candidate?.provider);
      const realId = readString(candidate?.realId);
      if (provider === undefined || realId === undefined) {
        continue;
      }
      candidates.push({
        provider,
        realId,
        realName: readString(candidate?.realName) ?? '',
        price: readNumber(candidate?.price) ?? 0,
        priceKnown: readBoolean(candidate?.priceKnown) ?? false,
        free: readBoolean(candidate?.free) ?? false,
        state: readString(candidate?.state) ?? '',
        expiryWired: readBoolean(candidate?.expiryWired) ?? false,
        available: readBoolean(candidate?.available) ?? false,
        via: readString(candidate?.via) ?? '',
        viaPatch: readBoolean(candidate?.viaPatch) ?? false,
        fallback: readBoolean(candidate?.fallback) ?? false,
      });
    }
    models.push({
      id,
      name: readString(item?.name) ?? id,
      blocker: readString(item?.blocker) ?? '',
      candidates,
    });
  }
  return {
    orderMode: readString(rec?.orderMode) ?? '',
    merges: readJsonValue(rec?.merges),
    allowed: readJsonValue(rec?.allowed),
    rejections: readJsonValue(rec?.rejections),
    order: readJsonValue(rec?.order),
    updatedAt: readNumber(rec?.updatedAt) ?? 0,
    models,
  };
}

/** 解析拒绝表与白名单双表返回。 */
export function parseAggregateRejectionsResult(value: unknown): AggregateRejectionsResult {
  const rec = asRecord(value);
  return {
    rejections: readJsonValue(rec?.rejections),
    allowed: readJsonValue(rec?.allowed),
  };
}

/** 解析合并/拒绝/白名单/顺序四表返回。 */
export function parseAggregateTablesResult(value: unknown): AggregateTablesResult {
  const rec = asRecord(value);
  return {
    merges: readJsonValue(rec?.merges),
    rejections: readJsonValue(rec?.rejections),
    allowed: readJsonValue(rec?.allowed),
    order: readJsonValue(rec?.order),
  };
}

/** 解析一键「拒绝非临期」返回。 */
export function parseAggregateRejectNonExpiringResult(value: unknown): AggregateRejectNonExpiringResult {
  const rec = asRecord(value);
  return {
    cleared: readNumber(rec?.cleared) ?? 0,
    allowed: readJsonValue(rec?.allowed),
  };
}

export function parseLedgerSummary(value: unknown): LedgerSummaryResult {
  const rec = asRecord(value);
  const daily: LedgerDailyPoint[] = [];
  for (const raw of readArray(rec?.daily) ?? []) {
    const item = asRecord(raw);
    const day = readString(item?.day);
    if (day !== undefined) {
      daily.push({ day, ...parseLedgerUsage(item) });
    }
  }
  const byProvider: LedgerProviderRow[] = [];
  for (const raw of readArray(rec?.byProvider) ?? []) {
    const item = asRecord(raw);
    const provider = readString(item?.provider);
    if (provider !== undefined) {
      byProvider.push({ provider, ...parseLedgerUsage(item) });
    }
  }
  const byModel: LedgerModelRow[] = [];
  for (const raw of readArray(rec?.byModel) ?? []) {
    const item = asRecord(raw);
    const provider = readString(item?.provider);
    const model = readString(item?.model);
    if (provider !== undefined && model !== undefined) {
      byModel.push({ provider, model, ...parseLedgerUsage(item) });
    }
  }
  const byTask: LedgerTaskRow[] = [];
  for (const raw of readArray(rec?.byTask) ?? []) {
    const item = asRecord(raw);
    const taskId = readString(item?.taskId);
    if (taskId !== undefined) {
      byTask.push({
        taskId,
        title: readString(item?.title) ?? '',
        provider: readString(item?.provider) ?? '',
        model: readString(item?.model) ?? '',
        ...parseLedgerUsage(item),
        firstTs: readNumber(item?.firstTs) ?? 0,
        lastTs: readNumber(item?.lastTs) ?? 0,
      });
    }
  }
  return {
    range: readString(rec?.range) ?? '',
    from: readString(rec?.from) ?? '',
    to: readString(rec?.to) ?? '',
    total: parseLedgerUsage(rec?.total),
    daily,
    byProvider,
    byModel,
    byTask,
  };
}

export function parseRefreshLogItem(value: unknown): RefreshLogItem | null {
  const rec = asRecord(value);
  const id = readNumber(rec?.id);
  if (id === undefined) {
    return null;
  }
  return {
    id,
    ts: readNumber(rec?.ts) ?? 0,
    provider: readString(rec?.provider) ?? '',
    accountId: readString(rec?.accountId) ?? '',
    action: readString(rec?.action) ?? '',
    status: readString(rec?.status) ?? '',
    summary: readString(rec?.summary) ?? '',
    detail: readString(rec?.detail) ?? '',
  };
}

export function parseRefreshLogEvent(value: unknown): RefreshLogEvent | null {
  const item = parseRefreshLogItem(asRecord(value)?.item);
  return item ? { item } : null;
}

export function parseRefreshLogs(value: unknown): RefreshLogItem[] {
  const out: RefreshLogItem[] = [];
  for (const raw of readArray(asRecord(value)?.items) ?? []) {
    const item = parseRefreshLogItem(raw);
    if (item) {
      out.push(item);
    }
  }
  return out;
}

function parseMigrateSource(value: unknown): MigrateSourcePreview | null {
  const rec = asRecord(value);
  const name = readString(rec?.name);
  if (name === undefined) {
    return null;
  }
  return {
    name,
    path: readString(rec?.path) ?? '',
    exists: readBoolean(rec?.exists) ?? false,
    items: readNumber(rec?.items) ?? 0,
    note: readString(rec?.note) ?? '',
  };
}

export function parseMigratePreview(value: unknown): MigratePreviewResult {
  const rec = asRecord(value);
  const sources: MigrateSourcePreview[] = [];
  for (const raw of readArray(rec?.sources) ?? []) {
    const source = parseMigrateSource(raw);
    if (source) {
      sources.push(source);
    }
  }
  return {
    sources,
    providers: readNumber(rec?.providers) ?? 0,
    accounts: readNumber(rec?.accounts) ?? 0,
    ledgerDays: readNumber(rec?.ledgerDays) ?? 0,
    automations: readNumber(rec?.automations) ?? 0,
    contacts: readNumber(rec?.contacts) ?? 0,
  };
}

export function parseMigrateRun(value: unknown): MigrateRunResult {
  const rec = asRecord(value);
  const warnings: string[] = [];
  for (const raw of readArray(rec?.warnings) ?? []) {
    const warning = readString(raw);
    if (warning !== undefined) {
      warnings.push(warning);
    }
  }
  return {
    status: readString(rec?.status) ?? '',
    providers: readNumber(rec?.providers) ?? 0,
    accounts: readNumber(rec?.accounts) ?? 0,
    ledgerDays: readNumber(rec?.ledgerDays) ?? 0,
    automations: readNumber(rec?.automations) ?? 0,
    contacts: readNumber(rec?.contacts) ?? 0,
    warnings,
  };
}

export function parseLedgerUpdatedEvent(value: unknown): LedgerUpdatedEvent | null {
  const rec = asRecord(value);
  const day = readString(rec?.day);
  if (day === undefined) {
    return null;
  }
  return { day, usage: parseLedgerUsage(rec?.usage) };
}

/* ==================== M4 内置终端与主Agent 选择（internal/api/api.go） ==================== */

function readStringList(value: unknown): string[] {
  const out: string[] = [];
  for (const raw of readArray(value) ?? []) {
    const text = readString(raw);
    if (text !== undefined) {
      out.push(text);
    }
  }
  return out;
}

function readTerminalStatus(value: unknown): TerminalStatus {
  const status = readString(value);
  if (
    status === TERMINAL_STATUS_RUNNING ||
    status === TERMINAL_STATUS_EXITED ||
    status === TERMINAL_STATUS_FAILED ||
    status === TERMINAL_STATUS_CLOSED
  ) {
    return status;
  }
  return TERMINAL_STATUS_RUNNING;
}

/** 终端元数据；termId 缺失即视为契约不符。 */
export function parseTerminalMeta(value: unknown): TerminalMeta | null {
  const rec = asRecord(value);
  const termId = readString(rec?.termId);
  if (termId === undefined || termId === '') {
    return null;
  }
  return {
    termId,
    workspacePath: readString(rec?.workspacePath) ?? '',
    title: readString(rec?.title) ?? '',
    presetId: readString(rec?.presetId) ?? '',
    command: readString(rec?.command) ?? '',
    args: readStringList(rec?.args),
    cols: readNumber(rec?.cols) ?? 0,
    rows: readNumber(rec?.rows) ?? 0,
    status: readTerminalStatus(rec?.status),
    exitCode: readNumber(rec?.exitCode) ?? -1,
    seq: readNumber(rec?.seq) ?? 0,
    startedAt: readNumber(rec?.startedAt) ?? 0,
  };
}

/** 终端列表；items 不是数组即视为契约不符。 */
export function parseTerminalList(value: unknown): TerminalMeta[] | null {
  const items = readArray(asRecord(value)?.items);
  if (!items) {
    return null;
  }
  const out: TerminalMeta[] = [];
  for (const raw of items) {
    const meta = parseTerminalMeta(raw);
    if (meta) {
      out.push(meta);
    }
  }
  return out;
}

/** 常见 shell 命令名；与 internal/store 推导预设类别时的判定口径保持一致。 */
const SHELL_PRESET_COMMANDS = ['pwsh', 'powershell', 'cmd', 'bash', 'wsl'];

/**
 * 把命令名归一化为可比较的 shell 名：忽略大小写、目录前缀与 .exe 后缀。
 * 服务端已为缺省 kind 的旧配置补齐类别，此处仅作为字段缺失时的兜底推导。
 */
function presetCommandName(command: string): string {
  const trimmed = command.trim().toLowerCase();
  if (trimmed === '') {
    return '';
  }
  const base = trimmed.split(/[\\/]/).pop() ?? trimmed;
  return base.endsWith('.exe') ? base.slice(0, -4) : base;
}

/** 按命令名推导预设类别：命中常见 shell 归为载体，其余一律按载体内运行的工具处理。 */
function inferTerminalPresetKind(command: string): TerminalPresetKind {
  return SHELL_PRESET_COMMANDS.includes(presetCommandName(command))
    ? TERMINAL_PRESET_KIND_SHELL
    : TERMINAL_PRESET_KIND_TOOL;
}

/** 读取预设类别；字段缺失或取值非契约内枚举时按命令名推导。 */
function readTerminalPresetKind(value: unknown, command: string): TerminalPresetKind {
  const kind = readString(value);
  if (kind === TERMINAL_PRESET_KIND_SHELL || kind === TERMINAL_PRESET_KIND_TOOL) {
    return kind;
  }
  return inferTerminalPresetKind(command);
}

export function parseTerminalPreset(value: unknown): TerminalPreset | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined || id === '') {
    return null;
  }
  const env: Record<string, string> = {};
  const rawEnv = asRecord(rec?.env);
  if (rawEnv) {
    for (const [key, raw] of Object.entries(rawEnv)) {
      const text = readString(raw);
      if (text !== undefined) {
        env[key] = text;
      }
    }
  }
  const command = readString(rec?.command) ?? '';
  return {
    id,
    name: readString(rec?.name) ?? id,
    command,
    args: readStringList(rec?.args),
    env,
    kind: readTerminalPresetKind(rec?.kind, command),
    visible: readBoolean(rec?.visible) ?? rec?.kind === 'tool',
    icon: readString(rec?.icon) || id,
    history: readString(rec?.history) ?? '',
  };
}

/** 预设列表与缺省 shell；缺字段按零值补齐，界面仍可渲染「暂无预设」。 */
export function parseTerminalPresets(value: unknown): TerminalPresetsResult {
  const rec = asRecord(value);
  const presets: TerminalPreset[] = [];
  for (const raw of readArray(rec?.presets) ?? []) {
    const preset = parseTerminalPreset(raw);
    if (preset) {
      presets.push(preset);
    }
  }
  return {
    presets,
    defaultShell: readString(rec?.defaultShell) ?? '',
    defaultArgs: readStringList(rec?.defaultArgs),
    scrollbackBytes: readNumber(rec?.scrollbackBytes) ?? 0,
  };
}

export function parseTerminalSnapshot(value: unknown): TerminalSnapshotResult | null {
  const rec = asRecord(value);
  const meta = parseTerminalMeta(rec?.meta);
  if (!meta) {
    return null;
  }
  return { meta, data: readString(rec?.data) ?? '' };
}

export function parseTerminalOutputEvent(value: unknown): TerminalOutputEvent | null {
  const rec = asRecord(value);
  const termId = readString(rec?.termId);
  const data = readString(rec?.data);
  if (termId === undefined || data === undefined) {
    return null;
  }
  return {
    termId,
    workspacePath: readString(rec?.workspacePath) ?? '',
    data,
    seq: readNumber(rec?.seq) ?? 0,
  };
}

export function parseTerminalStatusEvent(value: unknown): TerminalStatusEvent | null {
  const rec = asRecord(value);
  const termId = readString(rec?.termId);
  if (termId === undefined) {
    return null;
  }
  return {
    termId,
    workspacePath: readString(rec?.workspacePath) ?? '',
    status: readTerminalStatus(rec?.status),
    exitCode: readNumber(rec?.exitCode) ?? -1,
    error: readString(rec?.error) ?? '',
  };
}

export function parseTerminalListChangedEvent(value: unknown): TerminalListChangedEvent | null {
  const rec = asRecord(value);
  const items = parseTerminalList(rec);
  if (!items) {
    return null;
  }
  return { workspacePath: readString(rec?.workspacePath) ?? '', items };
}

function parseTierInfo(value: unknown): TierInfo | null {
  const rec = asRecord(value);
  const name = readString(rec?.name);
  if (name === undefined) {
    return null;
  }
  return {
    name,
    endpoint: readString(rec?.endpoint) ?? '',
    channel: readString(rec?.channel) ?? '',
    model: readString(rec?.model) ?? '',
    reasoning: readString(rec?.reasoning) ?? '',
    contextWindow: readNumber(rec?.contextWindow) ?? 0,
  };
}

export function parseExternalMainAgentPreset(value: unknown): ExternalMainAgentPreset | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined || id === '') {
    return null;
  }
  return {
    id,
    name: readString(rec?.name) ?? id,
    tool: readString(rec?.tool) ?? '',
    model: readString(rec?.model) ?? '',
    command: readString(rec?.command) ?? '',
    args: readStringList(rec?.args),
  };
}

/** 主Agent 选项；缺字段按零值补齐，界面仍可渲染「暂无可选项」。 */
export function parseMainAgentOptions(value: unknown): MainAgentOptionsResult {
  const rec = asRecord(value);
  const tiers: TierInfo[] = [];
  for (const raw of readArray(rec?.tiers) ?? []) {
    const tier = parseTierInfo(raw);
    if (tier) {
      tiers.push(tier);
    }
  }
  const externalPresets: ExternalMainAgentPreset[] = [];
  for (const raw of readArray(rec?.externalPresets) ?? []) {
    const preset = parseExternalMainAgentPreset(raw);
    if (preset) {
      externalPresets.push(preset);
    }
  }
  return {
    tiers,
    defaultTier: readString(rec?.defaultTier) ?? '',
    defaultSkills: readStringList(rec?.defaultSkills),
    defaultTools: readStringList(rec?.defaultTools),
    externalPresets,
  };
}

export function parseSessionLastRoute(value: unknown): import('./types').SessionLastRoute | null {
  const rec = asRecord(value);
  if (!rec) return null;
  return { source: readString(rec.source) ?? '', displayName: readString(rec.displayName) ?? '', model: readString(rec.model) ?? '', provider: readString(rec.provider) ?? '', providerName: readString(rec.providerName) ?? '', accountId: readString(rec.accountId) ?? '', accountName: readString(rec.accountName) ?? '' };
}

export function parseSessionModels(value: unknown): import('./types').SessionModelsResult | null {
  const rec = asRecord(value);
  if (!rec) return null;
  const parseOptions = (raw: unknown): import('./types').SessionModelOption[] => (readArray(raw) ?? []).flatMap((entry) => {
    const item = asRecord(entry);
    const id = readString(item?.id);
    return id === undefined ? [] : [{ id, name: readString(item?.name) ?? '', contextWindow: readNumber(item?.contextWindow) ?? 0, reasoning: readString(item?.reasoning) ?? '' }];
  });
  return {
    aggregate: parseOptions(rec.aggregate),
    providers: (readArray(rec.providers) ?? []).flatMap((entry) => {
      const item = asRecord(entry);
      const provider = readString(item?.provider);
      return provider === undefined ? [] : [{ provider, displayName: readString(item?.displayName) ?? provider, healthyAccounts: readNumber(item?.healthyAccounts) ?? 0, models: parseOptions(item?.models) }];
    }),
    official: (readArray(rec.official) ?? []).flatMap((entry) => {
      const item = asRecord(entry);
      const endpointId = readString(item?.endpointId);
      return endpointId === undefined ? [] : [{ endpointId, name: readString(item?.name) ?? '', protocol: readString(item?.protocol) ?? '', baseUrl: readString(item?.baseUrl) ?? '', models: parseOptions(item?.models) }];
    }),
    legacy_jethub_warning: readBoolean(rec.legacy_jethub_warning) ?? false,
  };
}

export function parseCommEntryInfo(value: unknown): CommEntryInfo | null {
  const rec = asRecord(value);
  const id = readNumber(rec?.id);
  if (id === undefined) {
    return null;
  }
  return {
    id,
    ts: readNumber(rec?.ts) ?? 0,
    source: readString(rec?.source) ?? '',
    provider: readString(rec?.provider) ?? '',
    account_id: readString(rec?.account_id) ?? '',
    account_nickname: readString(rec?.account_nickname) ?? '',
    model: readString(rec?.model) ?? '',
    task_id: readString(rec?.task_id) ?? '',
    task_title: readString(rec?.task_title) ?? '',
    status: readString(rec?.status) ?? '',
    error_msg: readString(rec?.error_msg) ?? '',
    ttft_ms: readNumber(rec?.ttft_ms) ?? 0,
    duration_ms: readNumber(rec?.duration_ms) ?? 0,
    input_tokens: readNumber(rec?.input_tokens) ?? 0,
    output_tokens: readNumber(rec?.output_tokens) ?? 0,
    cache_read_tokens: readNumber(rec?.cache_read_tokens) ?? 0,
    cache_write_tokens: readNumber(rec?.cache_write_tokens) ?? 0,
    reasoning_tokens: readNumber(rec?.reasoning_tokens) ?? 0,
    tok_per_sec: readNumber(rec?.tok_per_sec) ?? 0,
  };
}

export function parseLedgerCommEvent(value: unknown): LedgerCommEvent | null {
  const item = parseCommEntryInfo(asRecord(value)?.item);
  return item ? { item } : null;
}

/* ==================== T009 渠道调度、聚合、网关、日账本与备份（internal/api/api.go） ==================== */

/**
 * 额度快照里的资源包明细；服务端按 omitempty 下发，
 * 缺失的数值按 0 补齐，界面据此区分「没采到」与「采到零」。
 */
function parseQuotaPackage(value: unknown): QuotaPackage | null {
  const rec = asRecord(value);
  const name = readString(rec?.name);
  if (name === undefined) {
    return null;
  }
  return {
    name,
    remaining: readNumber(rec?.remaining) ?? 0,
    total: readNumber(rec?.total) ?? 0,
    used: readNumber(rec?.used) ?? 0,
    active: readBoolean(rec?.active) ?? false,
    expiresAt: readNumber(rec?.expiresAt) ?? 0,
  };
}

/** 账号额度快照；quota 不是对象（尚未采集）时返回 null，界面显示「暂无额度快照」。 */
export function parseQuotaInfo(value: unknown): QuotaInfo | null {
  const rec = asRecord(value);
  if (!rec) {
    return null;
  }
  const packages: QuotaPackage[] = [];
  for (const raw of readArray(rec.packages) ?? []) {
    const pkg = parseQuotaPackage(raw);
    if (pkg) {
      packages.push(pkg);
    }
  }
  return {
    remaining: readNumber(rec.remaining) ?? 0,
    total: readNumber(rec.total) ?? 0,
    percent: readNumber(rec.percent) ?? 0,
    unit: readString(rec.unit) ?? '',
    unknown: readBoolean(rec.unknown) ?? false,
    resetAt: readNumber(rec.resetAt) ?? 0,
    tier: readString(rec.tier) ?? '',
    expiringBalance: readNumber(rec.expiringBalance) ?? 0,
    expiringAt: readNumber(rec.expiringAt) ?? 0,
    longTermBalance: readNumber(rec.longTermBalance) ?? 0,
    permanentBalance: readNumber(rec.permanentBalance) ?? 0,
    dailyBalance: readNumber(rec.dailyBalance) ?? 0,
    updatedAt: readNumber(rec.updatedAt) ?? 0,
    packages,
    extra: readJsonValue(rec.extra),
  };
}

/** 永久积分锁开关的最新状态。 */
export function parsePermanentLockResult(value: unknown): ProviderPermanentLockResult | null {
  const rec = asRecord(value);
  const provider = readString(rec?.provider);
  if (provider === undefined) {
    return null;
  }
  return {
    provider,
    locked: readBoolean(rec?.locked) ?? false,
    window_days: readNumber(rec?.window_days) ?? 0,
  };
}

/** 一次性新手/登录奖励的领取结果。 */
export function parseOnboardingClaimResult(value: unknown): ProvidersOnboardingClaimResult | null {
  const rec = asRecord(value);
  const accountId = readString(rec?.accountId);
  if (accountId === undefined) {
    return null;
  }
  return {
    provider: readString(rec?.provider) ?? '',
    accountId,
    claimed: readBoolean(rec?.claimed) ?? false,
    alreadyClaimed: readBoolean(rec?.alreadyClaimed) ?? false,
    amount: readNumber(rec?.amount) ?? 0,
    unit: readString(rec?.unit) ?? '',
    message: readString(rec?.message) ?? '',
    error: readString(rec?.error),
  };
}

/** 推理连通性实测结果；服务端把凭据与上游错误都折叠成 ok=false 加 error，故不判契约不符。 */
export function parseAccountTestResult(value: unknown): AccountTestResult {
  const rec = asRecord(value);
  return {
    ok: readBoolean(rec?.ok) ?? false,
    latency_ms: readNumber(rec?.latency_ms) ?? 0,
    reply: readString(rec?.reply) ?? '',
    error: readString(rec?.error) ?? '',
  };
}

/** 限流账号重测结果汇总。 */
export function parseAccountRetestResult(value: unknown): AccountRetestResult {
  const rec = asRecord(value);
  const items: AccountRetestItem[] = [];
  for (const raw of readArray(rec?.items) ?? []) {
    const item = asRecord(raw);
    const accountId = readString(item?.accountId);
    const modelId = readString(item?.modelId);
    if (accountId === undefined || modelId === undefined) {
      continue;
    }
    items.push({
      accountId,
      modelId,
      ok: readBoolean(item?.ok) ?? false,
      cleared: readBoolean(item?.cleared) ?? false,
      latency_ms: readNumber(item?.latency_ms) ?? 0,
      error: readString(item?.error),
    });
  }
  return { items, clearedCount: readNumber(rec?.clearedCount) ?? 0 };
}

/** 限流冷却清除结果。 */
export function parseAccountResetResult(value: unknown): AccountResetResult {
  return { clearedCount: readNumber(asRecord(value)?.clearedCount) ?? 0 };
}

/** 单条候选的实时临期探测结果。 */
function parseExpiryCandidate(value: unknown): AggregateExpiryCandidate | null {
  const rec = asRecord(value);
  const provider = readString(rec?.provider);
  const realId = readString(rec?.realId);
  if (provider === undefined || realId === undefined) {
    return null;
  }
  return {
    provider,
    realId,
    price: readNumber(rec?.price) ?? 0,
    priceKnown: readBoolean(rec?.priceKnown) ?? false,
    free: readBoolean(rec?.free) ?? false,
    state: readString(rec?.state) ?? '',
    expiryAt: readNumber(rec?.expiryAt) ?? 0,
    status: readString(rec?.status) ?? '',
    error: readString(rec?.error),
  };
}

/** 按逻辑模型汇总的实时临期探测结果；model 缺失即视为契约不符。 */
export function parseProbeExpiryResult(value: unknown): AggregateProbeExpiryResult | null {
  const rec = asRecord(value);
  const model = readString(rec?.model);
  if (model === undefined) {
    return null;
  }
  const candidates: AggregateExpiryCandidate[] = [];
  for (const raw of readArray(rec?.candidates) ?? []) {
    const candidate = parseExpiryCandidate(raw);
    if (candidate) {
      candidates.push(candidate);
    }
  }
  return { model, candidates };
}

/** 渠道中心全局开关；缺字段按零值补齐，界面仍可渲染关闭态。 */
export function parseProvidersSettings(value: unknown): ProvidersSettingsResult {
  const rec = asRecord(value);
  return {
    sessionBalance: readBoolean(rec?.sessionBalance) ?? false,
    autoCheckin: readBoolean(rec?.autoCheckin) ?? false,
    nativeSearch: readBoolean(rec?.nativeSearch) ?? false,
    autoCheckinExcluded: readStringList(rec?.autoCheckinExcluded),
  };
}

/** 网关运行状态；status 缺失即视为契约不符。 */
export function parseGatewayStatusResult(value: unknown): ProvidersGatewayStatusResult | null {
  const rec = asRecord(value);
  if (!rec || !asRecord(rec.status)) {
    return null;
  }
  return { status: parseGatewayStatus(rec.status) };
}

/** 网关暴露的一个模型条目。 */
function parseGatewayModelEntry(value: unknown): GatewayModelEntry | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined || id === '') {
    return null;
  }
  return {
    id,
    provider: readString(rec?.provider) ?? '',
    model: readString(rec?.model) ?? '',
    name: readString(rec?.name) ?? id,
    supports_vision: readBoolean(rec?.supports_vision) ?? false,
    supports_tools: readBoolean(rec?.supports_tools) ?? false,
    context_window: readNumber(rec?.context_window) ?? 0,
  };
}

/** 网关按供应商分组的模型清单。 */
export function parseGatewayModelsResult(value: unknown): ProvidersGatewayModelsResult {
  const rec = asRecord(value);
  const providers: GatewayProviderModels[] = [];
  for (const raw of readArray(rec?.providers) ?? []) {
    const item = asRecord(raw);
    const provider = readString(item?.provider);
    if (provider === undefined) {
      continue;
    }
    const models: GatewayModelEntry[] = [];
    for (const rawModel of readArray(item?.models) ?? []) {
      const entry = parseGatewayModelEntry(rawModel);
      if (entry) {
        models.push(entry);
      }
    }
    providers.push({
      provider,
      displayName: readString(item?.displayName) ?? provider,
      models,
      error: readString(item?.error),
    });
  }
  return { providers };
}

/** 一个模型的思考档位映射对照。 */
function parseModelReasoningEfforts(value: unknown): GatewayModelReasoningEfforts | null {
  const rec = asRecord(value);
  const id = readString(rec?.id);
  if (id === undefined || id === '') {
    return null;
  }
  const efforts: GatewayReasoningEffort[] = [];
  for (const raw of readArray(rec?.efforts) ?? []) {
    const item = asRecord(raw);
    const effortId = readString(item?.id);
    if (effortId === undefined) {
      continue;
    }
    efforts.push({
      id: effortId,
      name: readString(item?.name) ?? effortId,
      canonical: readString(item?.canonical),
    });
  }
  const resolutions: GatewayReasoningEffortResolution[] = [];
  for (const raw of readArray(rec?.resolutions) ?? []) {
    const item = asRecord(raw);
    const requested = readString(item?.requested);
    if (requested === undefined) {
      continue;
    }
    resolutions.push({
      requested,
      outcome: readString(item?.outcome) ?? '',
      applied: readString(item?.applied),
    });
  }
  return {
    id,
    efforts,
    default: readString(rec?.default),
    openai_efforts: readStringList(rec?.openai_efforts),
    resolutions,
  };
}

/** 网关思考档位对照表。 */
export function parseGatewayEffortsResult(value: unknown): ProvidersGatewayEffortsResult {
  const rec = asRecord(value);
  const data: GatewayModelReasoningEfforts[] = [];
  for (const raw of readArray(rec?.data) ?? []) {
    const entry = parseModelReasoningEfforts(raw);
    if (entry) {
      data.push(entry);
    }
  }
  return {
    object: readString(rec?.object) ?? 'list',
    canonical: readStringList(rec?.canonical),
    data,
  };
}

/** 性能分布的均值与分位数；无样本的字段服务端下发 null，界面显示「—」而不是 0。 */
function parsePerfStats(value: unknown): LedgerPerfStats {
  const rec = asRecord(value);
  return {
    avg_ttft_ms: readNumber(rec?.avg_ttft_ms) ?? null,
    p50_ttft_ms: readNumber(rec?.p50_ttft_ms) ?? null,
    p90_ttft_ms: readNumber(rec?.p90_ttft_ms) ?? null,
    avg_tps: readNumber(rec?.avg_tps) ?? null,
    p50_tps: readNumber(rec?.p50_tps) ?? null,
    p90_tps: readNumber(rec?.p90_tps) ?? null,
  };
}

/** 热力图里的一天。 */
function parseHeatmapDay(value: unknown): LedgerDailyHeatmapDay | null {
  const rec = asRecord(value);
  const day = readString(rec?.day);
  if (day === undefined) {
    return null;
  }
  return {
    day,
    requests: readNumber(rec?.requests) ?? 0,
    errors: readNumber(rec?.errors) ?? 0,
    usage: parseLedgerUsage(rec?.usage),
    reasoning_tokens: readNumber(rec?.reasoning_tokens) ?? 0,
    perf: parsePerfStats(rec?.perf),
  };
}

/** 最近 90 天每日汇总；days 不是数组即视为契约不符。 */
export function parseDailyHeatmap(value: unknown): LedgerDailyHeatmapResult | null {
  const rec = asRecord(value);
  const rawDays = readArray(rec?.days);
  if (!rec || !rawDays) {
    return null;
  }
  const days: LedgerDailyHeatmapDay[] = [];
  for (const raw of rawDays) {
    const item = parseHeatmapDay(raw);
    if (item) {
      days.push(item);
    }
  }
  return {
    from: readString(rec.from) ?? '',
    to: readString(rec.to) ?? '',
    days,
    total: parseHeatmapDay(rec.total) ?? {
      day: '',
      requests: 0,
      errors: 0,
      usage: parseLedgerUsage(undefined),
      reasoning_tokens: 0,
      perf: parsePerfStats(undefined),
    },
  };
}

/** 「来源 → 供应商 → 账号 → 模型」层级树的一个节点；children 递归解析。 */
function parseDailyTreeNode(value: unknown): LedgerDailyTreeNode | null {
  const rec = asRecord(value);
  const key = readString(rec?.key);
  if (key === undefined) {
    return null;
  }
  const children: LedgerDailyTreeNode[] = [];
  for (const raw of readArray(rec?.children) ?? []) {
    const child = parseDailyTreeNode(raw);
    if (child) {
      children.push(child);
    }
  }
  return {
    key,
    label: readString(rec?.label) ?? key,
    requests: readNumber(rec?.requests) ?? 0,
    errors: readNumber(rec?.errors) ?? 0,
    usage: parseLedgerUsage(rec?.usage),
    reasoning_tokens: readNumber(rec?.reasoning_tokens) ?? 0,
    perf: parsePerfStats(rec?.perf),
    children,
  };
}

/** 某一天的层级聚合树与性能分布；day 缺失即视为契约不符。 */
export function parseDailyDetail(value: unknown): LedgerDailyDetailResult | null {
  const rec = asRecord(value);
  const day = readString(rec?.day);
  if (day === undefined) {
    return null;
  }
  const sources: LedgerDailyTreeNode[] = [];
  for (const raw of readArray(rec?.sources) ?? []) {
    const node = parseDailyTreeNode(raw);
    if (node) {
      sources.push(node);
    }
  }
  const totals = parseDailyTreeNode(rec?.totals);
  if (!totals) {
    return null;
  }
  return { day, sources, totals, has_data: readBoolean(rec?.has_data) ?? false };
}

/** 按日删除的结果。 */
export function parseDailyDelete(value: unknown): LedgerDailyDeleteResult | null {
  const rec = asRecord(value);
  const day = readString(rec?.day);
  if (day === undefined) {
    return null;
  }
  return { day, deleted: readNumber(rec?.deleted) ?? 0 };
}

/** 90 天每日汇总的 CSV 导出结果。 */
export function parseDailyExport(value: unknown): LedgerDailyExportResult | null {
  const rec = asRecord(value);
  const filename = readString(rec?.filename);
  const csv = readString(rec?.csv);
  if (filename === undefined || csv === undefined) {
    return null;
  }
  return { filename, csv };
}

/** 备份导出结果；content 缺失即视为契约不符。 */
export function parseBackupExport(value: unknown): BackupExportResult | null {
  const rec = asRecord(value);
  const filename = readString(rec?.filename);
  const content = readString(rec?.content);
  if (filename === undefined || content === undefined) {
    return null;
  }
  return {
    filename,
    content,
    encrypted: readBoolean(rec?.encrypted) ?? false,
    accounts: readNumber(rec?.accounts) ?? 0,
    warnings: readStringList(rec?.warnings),
  };
}

/** 备份导入结果的计数。 */
export function parseBackupImport(value: unknown): BackupImportResult | null {
  const rec = asRecord(value);
  const mode = readString(rec?.mode);
  if (mode === undefined) {
    return null;
  }
  return {
    mode,
    imported: readNumber(rec?.imported) ?? 0,
    updated: readNumber(rec?.updated) ?? 0,
    skipped: readNumber(rec?.skipped) ?? 0,
    credentials: readNumber(rec?.credentials) ?? 0,
    expired: readNumber(rec?.expired) ?? 0,
    missingCredentials: readNumber(rec?.missingCredentials) ?? 0,
    warnings: readStringList(rec?.warnings),
  };
}
