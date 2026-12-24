/**
 * 微信渠道前端数据层：RPC 调用、响应归一化、诊断脱敏与可读错误。
 *
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
 * plugin-src/client/channels/weixin/api.js 与 connection-error.js，
 * 以及微信实际引用的 src/channels/shared/* 共享分支（model-setting、agent-preset、
 * context-enhancement、access-policy、bot-alias、message-mode、diagnostic-details）。
 * RPC 方法名、入参与返回结构对齐 internal/api/weixin.go；请求经 client.ts 既有 rpc() 发出。
 */
import { RpcClientError, rpc } from './client';
import { asRecord, readArray, readBoolean, readNumber, readString } from './parse';

export const WEIXIN_ENDPOINTS = {
  status: 'weixin.status',
  beginProvisioning: 'weixin.provision.begin',
  pollProvisioning: 'weixin.provision.poll',
  submitVerification: 'weixin.provision.verify',
  cancelProvisioning: 'weixin.provision.cancel',
  reconnectBot: 'weixin.bot.reconnect',
  testBot: 'weixin.bot.test',
  deleteBot: 'weixin.bot.delete',
  setWorkspace: 'weixin.bot.workspace.set',
  setModel: 'weixin.bot.model.set',
  setAgentPreset: 'weixin.bot.agentPreset.set',
  setContextEnhancement: 'weixin.bot.contextEnhancement.set',
  setBusyMessageMode: 'weixin.bot.messageMode.set',
  setAccessPolicy: 'weixin.bot.accessPolicy.set',
  setAlias: 'weixin.bot.alias.set',
  diagnostics: 'weixin.diagnostics',
} as const;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

function text(value: unknown, fallback = ''): string {
  return typeof value === 'string' && value.trim() ? value.trim() : fallback;
}

function timestamp(value: unknown): number | null {
  return typeof value === 'number' && Number.isFinite(value) ? value : null;
}

function isAbortError(cause: unknown): boolean {
  return isRecord(cause) && cause.name === 'AbortError';
}

const DIAGNOSTIC_OPERATIONS = new Set([
  'bot.bind-credentials', 'bot.bind-native', 'bot.bind-mailbox', 'bot.mailbox.update', 'bot.auth.start', 'bot.auth.poll',
  'permissions.status', 'bot.session-binding.get', 'bot.session-binding.set', 'bot.session.list', 'connection.test', 'message.receive', 'message.send',
  'connector.configure', 'connector.reconnect', 'connector.test', 'connector.remove', 'startup', 'connection.restore', 'connection.monitor', 'connection.close', 'connection.status',
  'provision.begin', 'provision.poll', 'provision.verify', 'provision.cancel', 'bot.reconnect', 'bot.delete',
  'bot.workspace.set', 'bot.model.set', 'bot.agent-preset.set', 'bot.context-enhancement.set', 'bot.access-policy.set', 'bot.alias.set',
]);

const DIAGNOSTIC_STAGES = new Set([
  'session.prepare', 'prompt.prepare', 'interaction.open', 'prompt.submit', 'reply.wait',
  'credential.verify', 'permission.check', 'sdk.load', 'operation', 'message.receive', 'message.send', 'connection.test', 'startup.load', 'qr.begin', 'qr.encode', 'qr.poll', 'qr.verify', 'qr.cancel', 'credential.read', 'credential.save', 'credential.remove',
  'account.save', 'account.remove', 'state.load', 'state.write', 'state.cleanup', 'workspace.write', 'workspace.cleanup',
  'runtime.prepare', 'activation', 'harness.check', 'connection.start', 'connection.poll', 'connection.stop', 'status.read', 'rollback', 'management.request',
]);

const DIAGNOSTIC_REASONS = new Set([
  'session-log-corrupt',
  'stream-closed-before-open', 'stream-failed-before-open', 'stream-failed',
  'ENOTFOUND', 'EAI_AGAIN', 'ECONNREFUSED', 'ECONNRESET', 'EHOSTUNREACH', 'ENETUNREACH', 'ETIMEDOUT', 'EPIPE',
  'UND_ERR_CONNECT_TIMEOUT', 'UND_ERR_HEADERS_TIMEOUT', 'UND_ERR_BODY_TIMEOUT', 'UND_ERR_SOCKET',
  'CERT_HAS_EXPIRED', 'CERT_NOT_YET_VALID', 'DEPTH_ZERO_SELF_SIGNED_CERT', 'SELF_SIGNED_CERT_IN_CHAIN',
  'UNABLE_TO_VERIFY_LEAF_SIGNATURE', 'UNABLE_TO_GET_ISSUER_CERT_LOCALLY', 'ERR_TLS_CERT_ALTNAME_INVALID', 'ERR_SSL_WRONG_VERSION_NUMBER',
  'ENOENT', 'EACCES', 'EPERM', 'ENOSPC', 'EROFS', 'ENOTDIR', 'EISDIR', 'EBUSY', 'EIO', 'EXDEV', 'EMFILE', 'ENFILE', 'EEXIST',
  'ERR_INVALID_ARG_TYPE', 'ERR_INVALID_ARG_VALUE', 'ERR_OUT_OF_RANGE', 'ERR_BUFFER_OUT_OF_BOUNDS',
  'ERR_ZLIB_INITIALIZATION_FAILED', 'ERR_STREAM_DESTROYED', 'ERR_STREAM_PREMATURE_CLOSE',
  'Z_STREAM_ERROR', 'Z_DATA_ERROR', 'Z_MEM_ERROR', 'Z_BUF_ERROR', 'Z_VERSION_ERROR',
  'MODULE_NOT_FOUND', 'ERR_MODULE_NOT_FOUND',
  'unknown', 'multiple-causes', 'timeout', 'http-error', 'provider-rejected', 'invalid-response', 'ERR_PROXY_CONNECTION_FAILED', 'ERR_TLS_HANDSHAKE_TIMEOUT', 'ERR_SSL_TLSV1_ALERT_INTERNAL_ERROR', 'ERR_NETWORK_ACCESS_DENIED', 'AUTHENTICATIONFAILED', 'EAUTH', 'invalid-json', 'invalid-config', 'read-only',
]);

const DIAGNOSTIC_RESOURCES = new Set(['credential-store', 'account-config', 'account-state', 'workspace-config', 'workspace-directory']);
const DIAGNOSTIC_METHODS = new Set([
  'host.describe', 'workspace.list', 'workspace.create', 'session.list', 'session.create', 'session.adopt',
  'session.history', 'session.prompt', 'session.rename', 'session.cancel', 'session.models',
  'session.permissions', 'session.selectModel', 'llm.models',
]);
const DIAGNOSTIC_TRANSPORTS = new Set(['host-api', 'http', 'websocket']);
const DIAGNOSTIC_SUBMISSION_STATES = new Set(['not-submitted', 'accepted', 'unknown']);
const DIAGNOSTIC_CONFIG_FILES = new Set(['config.json', 'workspaces.json']);
const DIAGNOSTIC_CHANNELS = ['weixin', 'feishu', 'dingtalk', 'wecom', 'qq', 'slack', 'telegram', 'discord', 'whatsapp', 'wecom-app', 'imessage', 'email', 'office'];
const DIAGNOSTIC_ERROR_TYPES = new Set([
  'Error', 'TypeError', 'RangeError', 'ReferenceError', 'SyntaxError', 'AggregateError',
  'DOMException', 'AxiosError', 'TimeoutError', 'AbortError',
]);
const DIAGNOSTIC_HOSTS = ['ilinkai.weixin.qq.com', 'oapi.dingtalk.com', 'api.dingtalk.com', 'api.telegram.org', 'discord.com', 'slack.com', 'open.feishu.cn', 'qyapi.weixin.qq.com'];
const DIAGNOSTIC_DEPENDENCIES = ['dingtalkStream', 'axios', 'httpsProxyAgent', 'agentBase', 'qrcode', 'pngjs', 'zlib'];
const DIAGNOSTIC_CONFIG_FIELD = /^(?:\$|version|accounts(?:\[\d{1,10}\](?:\.(?:accountId|ownerUserId|botId|tokenRef|baseUrl))?)?|(?:workspaces|agentPresets|models)(?:\[\d{1,10}\]\.(?:key|value))?|deliveryTargets(?:\[\d{1,10}\]\.(?:key|targets(?:\[\d{1,10}\])?))?)$/;

export const CONFIG_ISSUE_LABELS: Readonly<Record<string, string>> = Object.freeze({
  'expected-object': '应为 JSON 对象。',
  'expected-array': '应为 JSON 数组。',
  'unsupported-version': '配置版本缺失或不受当前插件支持。',
  'invalid-string': '字段缺失或不是非空字符串。',
  'invalid-identifier': '标识符格式不符合要求。',
  'identity-mismatch': '标识符与 accountId 派生结果不一致。',
  'duplicate-identity': '账号标识重复。',
  'invalid-api-url': '微信服务地址不是有效 URL。',
  'untrusted-api-url': '微信服务地址必须使用受信任的 HTTPS 域名和端口。',
  'invalid-workspace-path': '工作区路径必须是当前操作系统的绝对路径。',
  'invalid-agent-preset': 'Agent Preset 标识无效。',
  'invalid-model-selection': '模型设置须包含有效的 provider、model 和可选 reasoningEffort。',
  'invalid-delivery-target': '投递目标的标识、结构或路由不符合当前配置版本要求。',
  'unexpected-field': '当前配置版本不允许此字段。',
});

// 只放行已知本地库诊断形态的短消息，避免把服务地址、凭据或用户内容带进报告。
const DIAGNOSTIC_MESSAGE_SHAPES: readonly RegExp[] = [
  /^(?:[A-Za-z_$][\w$]*\.)*[A-Za-z_$][\w$]* is not a (?:function|constructor)$/u,
  /^String required as first argument$/u,
  /^Cannot read propert(?:y|ies) .{1,100}$/u,
  /^(?:invalid|incorrect|unexpected|unknown|bad)\s+[A-Za-z][A-Za-z0-9 _-]{2,80}$/iu,
  /^[A-Za-z][A-Za-z0-9 _-]{2,60}(?: not multiple of block size| failed)$/u,
];
const DIAGNOSTIC_MESSAGE_DENY = /(?:token|secret|password|passwd|authorization|bearer|cookie)/iu;
const DIAGNOSTIC_MESSAGE_URL = /\b(?:[a-z][a-z0-9+.-]*:\/\/)\S*/iu;
const DIAGNOSTIC_MESSAGE_EMAIL = /[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+/u;
const DIAGNOSTIC_MESSAGE_OPAQUE = /\b[A-Za-z0-9_\-+/=]{32,}\b/u;

function safeDiagnosticMessage(value: unknown): string | undefined {
  if (typeof value !== 'string') {
    return undefined;
  }
  const cleaned = value.replace(/[\u0000-\u001f\u007f]/gu, ' ').replace(/\s+/gu, ' ').trim();
  if (!/^[\x20-\x7e]+$/u.test(cleaned)) {
    return undefined;
  }
  if (!DIAGNOSTIC_MESSAGE_SHAPES.some((shape) => shape.test(cleaned))) {
    return undefined;
  }
  if (DIAGNOSTIC_MESSAGE_DENY.test(cleaned)) {
    return undefined;
  }
  if (DIAGNOSTIC_MESSAGE_URL.test(cleaned) || DIAGNOSTIC_MESSAGE_EMAIL.test(cleaned)) {
    return undefined;
  }
  if (DIAGNOSTIC_MESSAGE_OPAQUE.test(cleaned)) {
    return undefined;
  }
  return cleaned;
}

/** 按白名单裁剪诊断详情，只让明确允许的脱敏事实跨过界面边界。 */
export function normalizeDiagnosticDetails(value: unknown): Record<string, unknown> {
  const source = asRecord(value);
  if (!source) {
    return {};
  }
  const result: Record<string, unknown> = {};
  const sets: readonly [string, Set<string>][] = [
    ['operation', DIAGNOSTIC_OPERATIONS],
    ['stage', DIAGNOSTIC_STAGES],
    ['reason', DIAGNOSTIC_REASONS],
    ['resource', DIAGNOSTIC_RESOURCES],
    ['method', DIAGNOSTIC_METHODS],
    ['transport', DIAGNOSTIC_TRANSPORTS],
    ['submissionState', DIAGNOSTIC_SUBMISSION_STATES],
    ['lastFailureReason', DIAGNOSTIC_REASONS],
  ];
  for (const [field, allowed] of sets) {
    const candidate = readString(source[field]);
    if (candidate !== undefined && allowed.has(candidate)) {
      result[field] = candidate;
    }
  }
  const channel = readString(source.channel);
  if (channel !== undefined && DIAGNOSTIC_CHANNELS.includes(channel)) {
    result.channel = channel;
  }
  const errorTypes = readArray(source.errorTypes);
  if (errorTypes) {
    const admitted = [...new Set(errorTypes.filter((type): type is string => typeof type === 'string' && DIAGNOSTIC_ERROR_TYPES.has(type)))];
    if (admitted.length) {
      result.errorTypes = admitted;
    }
  }
  if (source.qrEncoder === 'qrcode') {
    result.qrEncoder = source.qrEncoder;
  }
  if (source.qrRenderer === 'png') {
    result.qrRenderer = source.qrRenderer;
  }
  const reasons = readArray(source.reasons);
  if (reasons) {
    const admitted = [...new Set(reasons.filter((item): item is string => typeof item === 'string' && DIAGNOSTIC_REASONS.has(item) && item !== 'unknown' && item !== 'multiple-causes'))].slice(0, 16);
    if (admitted.length) {
      result.reasons = admitted;
    }
  }
  for (const field of ['durationMs', 'timeoutMs'] as const) {
    const candidate = readNumber(source[field]);
    if (candidate !== undefined && candidate >= 0) {
      result[field] = Math.round(candidate);
    }
  }
  const attempts = readNumber(source.attempts);
  if (attempts !== undefined && Number.isSafeInteger(attempts) && attempts >= 0) {
    result.attempts = attempts;
  }
  for (const field of ['nodeVersion', 'dshVersion'] as const) {
    const candidate = readString(source[field]);
    if (candidate !== undefined && /^\d+\.\d+\.\d+(?:-[A-Za-z0-9.-]+)?$/.test(candidate) && candidate.length < 80) {
      result[field] = candidate;
    }
  }
  const platform = readString(source.platform);
  if (platform !== undefined && ['darwin', 'linux', 'win32', 'freebsd'].includes(platform)) {
    result.platform = platform;
  }
  const host = readString(source.host);
  if (host !== undefined && DIAGNOSTIC_HOSTS.includes(host)) {
    result.host = host;
  }
  const dependencies = asRecord(source.dependencies);
  if (dependencies) {
    const admitted: Record<string, string> = {};
    for (const name of DIAGNOSTIC_DEPENDENCIES) {
      const version = readString(dependencies[name]);
      if (version !== undefined && /^\d+\.\d+\.\d+(?:[-+][A-Za-z0-9.-]+)?$/.test(version) && version.length <= 80) {
        admitted[name] = version;
      }
    }
    if (Object.keys(admitted).length) {
      result.dependencies = admitted;
    }
  }
  const proxyConfigured = readBoolean(source.proxyConfigured);
  if (proxyConfigured !== undefined) {
    result.proxyConfigured = proxyConfigured;
  }
  if (source.truncated === true) {
    result.truncated = true;
  }
  const file = readString(source.file);
  if (file !== undefined && DIAGNOSTIC_CONFIG_FILES.has(file)) {
    result.file = file;
  }
  const field = readString(source.field);
  if (field !== undefined && DIAGNOSTIC_CONFIG_FIELD.test(field)) {
    result.field = field;
  }
  const issue = readString(source.issue);
  if (issue !== undefined && Object.prototype.hasOwnProperty.call(CONFIG_ISSUE_LABELS, issue)) {
    result.issue = issue;
  }
  const referenceId = readString(source.referenceId) ?? '';
  if (/^(?:(?:WX|DT|IM)-CONN|MF)-[A-F0-9]{8}$/.test(referenceId)) {
    result.referenceId = referenceId;
  }
  const occurredAt = readString(source.occurredAt);
  if (occurredAt !== undefined && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(occurredAt) && Number.isFinite(Date.parse(occurredAt))) {
    result.occurredAt = occurredAt;
  }
  const httpStatus = readNumber(source.httpStatus);
  if (httpStatus !== undefined && Number.isInteger(httpStatus) && httpStatus >= 100 && httpStatus <= 599) {
    result.httpStatus = httpStatus;
  }
  const provider = typeof source.providerCode === 'number' && Number.isSafeInteger(source.providerCode)
    ? String(source.providerCode)
    : readString(source.providerCode);
  if (provider !== undefined && /^-?\d{1,12}$/.test(provider)) {
    result.providerCode = provider;
  }
  const pluginVersion = readString(source.pluginVersion);
  if (pluginVersion !== undefined && /^\d+\.\d+\.\d+(?:-[A-Za-z0-9.-]+)?$/.test(pluginVersion) && pluginVersion.length <= 64) {
    result.pluginVersion = pluginVersion;
  }
  const rollback = readString(source.rollback);
  if (rollback !== undefined && ['succeeded', 'failed', 'not-attempted', 'unknown'].includes(rollback)) {
    result.rollback = rollback;
  }
  const causeMessage = safeDiagnosticMessage(source.causeMessage);
  if (causeMessage) {
    result.causeMessage = causeMessage;
  }
  const hint = readString(source.hint);
  if (hint !== undefined && hint.trim()) {
    result.hint = hint.trim().slice(0, 500);
  }
  return result;
}

/** 面向前端的脱敏错误对象；details 只含白名单诊断字段。 */
export interface WeixinVisibleError {
  code: string;
  message: string;
  details?: Record<string, unknown>;
}

/** 归一化后的可见错误，可直接抛出并被 presentError 还原。 */
export class WeixinRequestError extends Error implements WeixinVisibleError {
  readonly code: string;
  readonly details?: Record<string, unknown>;

  constructor(visible: WeixinVisibleError) {
    super(visible.message);
    this.name = 'WeixinRequestError';
    this.code = visible.code;
    if (visible.details) {
      this.details = visible.details;
    }
  }
}

export function normalizeConnectionError(
  value: unknown,
  fallbackCode = 'WEIXIN_ERROR',
  fallbackMessage = '微信操作失败，请稍后重试',
): WeixinVisibleError {
  const source = isRecord(value) ? value : {};
  const rawDetails = asRecord(source.details) ?? {};
  const details = normalizeDiagnosticDetails({
    ...rawDetails,
    referenceId: rawDetails.referenceId ?? source.referenceId,
    hint: rawDetails.hint ?? source.hint,
  });
  return {
    code: text(source.code, fallbackCode).slice(0, 100),
    message: text(source.message, fallbackMessage).slice(0, 500),
    ...(Object.keys(details).length ? { details } : {}),
  };
}

/** 把非取消类的传输失败统一收敛为管理接口不可达错误。 */
export function managementRequestError(cause: unknown, operation: string): WeixinRequestError {
  void cause;
  return new WeixinRequestError({
    code: 'weixin-management-unreachable',
    message: '无法完成微信管理请求，请检查 MyAgent 服务连接后重新读取状态。',
    details: normalizeDiagnosticDetails({
      operation,
      stage: 'management.request',
      occurredAt: new Date().toISOString(),
    }),
  });
}

function invalidResponse(): WeixinRequestError {
  return new WeixinRequestError({
    code: 'weixin-management-invalid-response',
    message: 'MyAgent 微信管理接口返回了无法识别的响应，请重新读取状态。',
    details: { stage: 'management.request', occurredAt: new Date().toISOString() },
  });
}

export function presentError(error: unknown): WeixinVisibleError {
  return normalizeConnectionError(error);
}

const MAX_PROVIDER_ID_LENGTH = 256;
const MAX_MODEL_ID_LENGTH = 1024;
const MAX_EFFORT_ID_LENGTH = 256;
const MAX_LABEL_LENGTH = 256;
const UNSAFE_DISPLAY_TEXT = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]+/gu;
const UNSAFE_ID_TEXT = /[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u;

function cleanId(value: unknown, maxLength: number): string {
  if (typeof value !== 'string') {
    return '';
  }
  const id = value.trim();
  if (!id || id.length > maxLength || UNSAFE_ID_TEXT.test(id)) {
    return '';
  }
  return id;
}

function cleanLabel(value: unknown, fallback: string): string {
  if (typeof value !== 'string') {
    return fallback;
  }
  const label = value.replace(UNSAFE_DISPLAY_TEXT, ' ').replace(/\s+/gu, ' ').trim();
  return label ? label.slice(0, MAX_LABEL_LENGTH) : fallback;
}

export interface WeixinModelSelection {
  provider: string;
  model: string;
  reasoningEffort?: string;
}

export function normalizeModelSelection(value: unknown): WeixinModelSelection | null {
  if (value === null || value === undefined) {
    return null;
  }
  if (!isRecord(value)) {
    return null;
  }
  const provider = cleanId(value.provider, MAX_PROVIDER_ID_LENGTH);
  const model = cleanId(value.model, MAX_MODEL_ID_LENGTH);
  const reasoningEffort = value.reasoningEffort === undefined
    ? undefined
    : cleanId(value.reasoningEffort, MAX_EFFORT_ID_LENGTH);
  if (!provider || !model || reasoningEffort === '') {
    return null;
  }
  return reasoningEffort === undefined
    ? { provider, model }
    : { provider, model, reasoningEffort };
}

export function sameModelSelection(left: WeixinModelSelection | null, right: WeixinModelSelection | null): boolean {
  return left?.provider === right?.provider && left?.model === right?.model
    && left?.reasoningEffort === right?.reasoningEffort;
}

export function modelSelectionId(value: WeixinModelSelection | null): string {
  const selection = normalizeModelSelection(value);
  return selection ? `${selection.provider}/${selection.model}` : '';
}

export interface WeixinModelChoice {
  id: string;
  name: string;
  description?: string;
}

export interface WeixinModelReasoning {
  efforts: WeixinModelChoice[];
  defaultEffort?: string;
}

export interface WeixinModelCatalogModel {
  id: string;
  name: string;
  description?: string;
  reasoning?: WeixinModelReasoning;
}

export interface WeixinModelCatalogGroup {
  id: string;
  name: string;
  models: WeixinModelCatalogModel[];
}

export interface WeixinModelCatalog {
  groups: WeixinModelCatalogGroup[];
  failures: { id: string; name: string }[];
}

export const EMPTY_MODEL_CATALOG: WeixinModelCatalog = Object.freeze({ groups: [], failures: [] });

function normalizeReasoning(value: unknown): WeixinModelReasoning | undefined {
  if (!isRecord(value)) {
    return undefined;
  }
  const efforts: WeixinModelChoice[] = [];
  const seen = new Set<string>();
  for (const raw of readArray(value.efforts) ?? []) {
    if (!isRecord(raw)) {
      continue;
    }
    const id = cleanId(raw.id, MAX_EFFORT_ID_LENGTH);
    if (!id || seen.has(id)) {
      continue;
    }
    seen.add(id);
    const description = cleanLabel(raw.description, '');
    efforts.push({ id, name: cleanLabel(raw.name, id), ...(description ? { description } : {}) });
  }
  if (!efforts.length) {
    return undefined;
  }
  const defaultEffort = cleanId(value.defaultEffort, MAX_EFFORT_ID_LENGTH);
  return { efforts, ...(seen.has(defaultEffort) ? { defaultEffort } : {}) };
}

/**
 * 归一化模型目录：宿主返回扁平条目数组（WeixinModelCatalogItem[]），
 * 这里按 provider 归组并还原 reasoning，同时兼容分组结构输入。
 */
export function normalizeModelCatalog(value: unknown): WeixinModelCatalog {
  if (Array.isArray(value)) {
    const groups: WeixinModelCatalogGroup[] = [];
    const byProvider = new Map<string, WeixinModelCatalogGroup>();
    const seen = new Set<string>();
    for (const raw of value) {
      if (!isRecord(raw)) {
        continue;
      }
      const provider = cleanId(raw.provider, MAX_PROVIDER_ID_LENGTH);
      const model = cleanId(raw.model, MAX_MODEL_ID_LENGTH);
      if (!provider || !model) {
        continue;
      }
      const key = `${provider}\u0000${model}`;
      if (seen.has(key)) {
        continue;
      }
      seen.add(key);
      let group = byProvider.get(provider);
      if (!group) {
        group = { id: provider, name: provider, models: [] };
        byProvider.set(provider, group);
        groups.push(group);
      }
      const description = cleanLabel(raw.description, '');
      const efforts: WeixinModelChoice[] = [];
      const seenEffort = new Set<string>();
      for (const effort of readArray(raw.efforts) ?? []) {
        if (!isRecord(effort)) {
          continue;
        }
        const effortId = cleanId(effort.id, MAX_EFFORT_ID_LENGTH);
        if (!effortId || seenEffort.has(effortId)) {
          continue;
        }
        seenEffort.add(effortId);
        const effortDescription = cleanLabel(effort.description, '');
        efforts.push({ id: effortId, name: cleanLabel(effort.name, effortId), ...(effortDescription ? { description: effortDescription } : {}) });
      }
      const defaultEffort = cleanId(raw.defaultEffort, MAX_EFFORT_ID_LENGTH);
      const reasoning: WeixinModelReasoning | undefined = efforts.length
        ? { efforts, ...(seenEffort.has(defaultEffort) ? { defaultEffort } : {}) }
        : undefined;
      group.models.push({
        id: model,
        name: cleanLabel(raw.name, model),
        ...(description ? { description } : {}),
        ...(reasoning ? { reasoning } : {}),
      });
    }
    return { groups: groups.filter((group) => group.models.length > 0), failures: [] };
  }
  if (!isRecord(value)) {
    return { groups: [], failures: [] };
  }
  const groups: WeixinModelCatalogGroup[] = [];
  const seen = new Set<string>();
  for (const candidate of readArray(value.groups) ?? []) {
    if (!isRecord(candidate)) {
      continue;
    }
    const provider = cleanId(candidate.id, MAX_PROVIDER_ID_LENGTH);
    if (!provider) {
      continue;
    }
    const models: WeixinModelCatalogModel[] = [];
    for (const entry of readArray(candidate.models) ?? []) {
      if (!isRecord(entry)) {
        continue;
      }
      const model = cleanId(entry.id, MAX_MODEL_ID_LENGTH);
      if (!model) {
        continue;
      }
      const key = `${provider}\u0000${model}`;
      if (seen.has(key)) {
        continue;
      }
      seen.add(key);
      const description = cleanLabel(entry.description, '');
      const reasoning = normalizeReasoning(entry.reasoning);
      models.push({
        id: model,
        name: cleanLabel(entry.name, model),
        ...(description ? { description } : {}),
        ...(reasoning ? { reasoning } : {}),
      });
    }
    if (models.length > 0) {
      groups.push({ id: provider, name: cleanLabel(candidate.name, provider), models });
    }
  }
  const failures: { id: string; name: string }[] = [];
  for (const candidate of readArray(value.failures) ?? []) {
    if (!isRecord(candidate)) {
      continue;
    }
    const id = cleanId(candidate.id, MAX_PROVIDER_ID_LENGTH);
    if (!id) {
      continue;
    }
    failures.push({ id, name: cleanLabel(candidate.name, id) });
  }
  return { groups, failures };
}

export function modelCatalogEntry(
  catalog: WeixinModelCatalog,
  selection: WeixinModelSelection | null,
): WeixinModelCatalogModel | undefined {
  const normalized = normalizeModelSelection(selection);
  if (!normalized) {
    return undefined;
  }
  return normalizeModelCatalog(catalog).groups
    .filter((group) => group.id === normalized.provider)
    .flatMap((group) => group.models)
    .find((model) => model.id === normalized.model);
}

const AGENT_PRESET_ID = /^[a-z0-9][a-z0-9-]*$/;

export interface WeixinAgentPresetItem {
  id: string;
  label: string;
}

export interface WeixinAgentPresetCatalog {
  defaultId: string;
  items: WeixinAgentPresetItem[];
}

export const EMPTY_AGENT_PRESET_CATALOG: WeixinAgentPresetCatalog = Object.freeze({ defaultId: '', items: [] });

export function normalizeAgentPresetId(value: unknown): string {
  if (typeof value !== 'string') {
    return '';
  }
  const id = value.trim();
  return AGENT_PRESET_ID.test(id) ? id : '';
}

/** 归一化预设目录：宿主返回 WeixinChoice[]，这里还原为 {defaultId, items}。 */
export function normalizeAgentPresetCatalog(value: unknown): WeixinAgentPresetCatalog {
  if (Array.isArray(value)) {
    const items: WeixinAgentPresetItem[] = [];
    const seen = new Set<string>();
    for (const entry of value) {
      const id = typeof entry === 'string'
        ? normalizeAgentPresetId(entry)
        : normalizeAgentPresetId(isRecord(entry) ? entry.id : undefined);
      if (!id || seen.has(id)) {
        continue;
      }
      seen.add(id);
      const label = isRecord(entry) ? cleanLabel(entry.name ?? entry.label, id) : id;
      items.push({ id, label: label || id });
    }
    return { defaultId: '', items };
  }
  if (!isRecord(value)) {
    return { defaultId: '', items: [] };
  }
  const items: WeixinAgentPresetItem[] = [];
  const seen = new Set<string>();
  for (const entry of readArray(value.items) ?? []) {
    const id = typeof entry === 'string'
      ? normalizeAgentPresetId(entry)
      : normalizeAgentPresetId(isRecord(entry) ? entry.id : undefined);
    if (!id || seen.has(id)) {
      continue;
    }
    seen.add(id);
    const label = isRecord(entry) ? cleanLabel(entry.label ?? entry.name, id) : id;
    items.push({ id, label: label || id });
  }
  return { defaultId: normalizeAgentPresetId(value.defaultId), items };
}

export const CONTEXT_ENHANCEMENT_FIELDS = Object.freeze([
  'channel', 'conversationType', 'senderId', 'senderName', 'conversationTitle',
  'chatId', 'threadId', 'botId', 'sentAt',
] as const);

export const CONTEXT_ENHANCEMENT_GUIDANCE_MAX_LENGTH = 8000;
export const CONTEXT_GROUP_GUIDANCE_EXAMPLE = `仅依据当前消息的 <dsh_im_source> 中实际提供的字段理解来源；没有提供的字段不要猜测或补全。
当前消息来自群聊，请使用严肃、克制、简洁的表达方式。`;
export const CONTEXT_DIRECT_GUIDANCE_EXAMPLE = `仅依据当前消息的 <dsh_im_source> 中实际提供的字段理解来源；没有提供的字段不要猜测或补全。
当前消息来自私聊，可以使用更轻松、幽默、详细的表达方式。`;

export interface WeixinContextEnhancementScope {
  enabled: boolean;
  fields: string[];
  guidance: string;
}

export interface WeixinContextEnhancementConfig {
  direct: WeixinContextEnhancementScope;
  group: WeixinContextEnhancementScope;
}

export const DEFAULT_CONTEXT_ENHANCEMENT_CONFIG: WeixinContextEnhancementConfig = Object.freeze({
  group: Object.freeze({ enabled: false, fields: ['senderId'], guidance: '' }),
  direct: Object.freeze({ enabled: false, fields: ['senderId'], guidance: '' }),
});

const CONTEXT_CONFIG_KEYS = ['group', 'direct'];
const CONTEXT_SCOPE_KEYS = ['enabled', 'fields', 'guidance'];
const CONTEXT_LEGACY_KEYS = ['groupEnabled', 'directEnabled', 'fields', 'guidance'];

function invalidContextConfig(message: string): TypeError {
  const error = new TypeError(message);
  (error as TypeError & { code?: string }).code = 'context-enhancement-invalid';
  return error;
}

function hasExactKeys(input: unknown, keys: readonly string[]): input is Record<string, unknown> {
  if (!isRecord(input)) {
    return false;
  }
  const own = Reflect.ownKeys(input);
  return own.length === keys.length && keys.every((key) => Object.prototype.hasOwnProperty.call(input, key));
}

function validateContextEnhancementScope(input: unknown): WeixinContextEnhancementScope {
  if (!hasExactKeys(input, CONTEXT_SCOPE_KEYS)) {
    throw invalidContextConfig('请提交完整的上下文增强设置。');
  }
  const { enabled, fields, guidance } = input;
  if (typeof enabled !== 'boolean') {
    throw invalidContextConfig('群聊和私聊开关必须是布尔值。');
  }
  if (!Array.isArray(fields) || !fields.every((field) => typeof field === 'string' && (CONTEXT_ENHANCEMENT_FIELDS as readonly string[]).includes(field))) {
    throw invalidContextConfig('来源字段只能选择已定义的字段。');
  }
  if (typeof guidance !== 'string' || guidance.length > CONTEXT_ENHANCEMENT_GUIDANCE_MAX_LENGTH) {
    throw invalidContextConfig(`增强提示词不得超过 ${CONTEXT_ENHANCEMENT_GUIDANCE_MAX_LENGTH} 个字符。`);
  }
  return {
    enabled,
    fields: CONTEXT_ENHANCEMENT_FIELDS.filter((field) => fields.includes(field)),
    guidance: guidance.trim() ? guidance : '',
  };
}

/** 校验完整的原子保存入参，保留显式空选与空文本。 */
export function validateContextEnhancementConfig(input: unknown): WeixinContextEnhancementConfig {
  if (!hasExactKeys(input, CONTEXT_CONFIG_KEYS)) {
    throw invalidContextConfig('请提交完整的上下文增强设置。');
  }
  return {
    group: validateContextEnhancementScope(input.group),
    direct: validateContextEnhancementScope(input.direct),
  };
}

function migrateLegacyContextEnhancementConfig(input: unknown): WeixinContextEnhancementConfig {
  if (!hasExactKeys(input, CONTEXT_LEGACY_KEYS)) {
    throw invalidContextConfig('请提交完整的上下文增强设置。');
  }
  return validateContextEnhancementConfig({
    group: { enabled: input.groupEnabled, fields: input.fields, guidance: input.guidance },
    direct: { enabled: input.directEnabled, fields: input.fields, guidance: input.guidance },
  });
}

/** 缺失或损坏的增强设置不得影响已有机器人。 */
export function normalizeContextEnhancementConfig(input: unknown): WeixinContextEnhancementConfig {
  try {
    return validateContextEnhancementConfig(input);
  } catch {
    try {
      return migrateLegacyContextEnhancementConfig(input);
    } catch {
      return {
        direct: { ...DEFAULT_CONTEXT_ENHANCEMENT_CONFIG.direct, fields: [...DEFAULT_CONTEXT_ENHANCEMENT_CONFIG.direct.fields] },
        group: { ...DEFAULT_CONTEXT_ENHANCEMENT_CONFIG.group, fields: [...DEFAULT_CONTEXT_ENHANCEMENT_CONFIG.group.fields] },
      };
    }
  }
}

export function contextEnhancementLabel(config: unknown): string {
  const { group, direct } = normalizeContextEnhancementConfig(config);
  if (group.enabled && direct.enabled) {
    return '群聊和私聊';
  }
  if (group.enabled) {
    return '仅群聊';
  }
  if (direct.enabled) {
    return '仅私聊';
  }
  return '未开启';
}

export const ACCESS_POLICY_MODES = Object.freeze(['open', 'allowlist'] as const);
export type WeixinAccessPolicyMode = (typeof ACCESS_POLICY_MODES)[number];
export const ACCESS_POLICY_USER_ID_MAX_LENGTH = 256;

export interface WeixinAccessPolicyUser {
  id: string;
  canExecuteCommands: boolean;
}

export interface WeixinAccessPolicyOpen {
  defaultCanExecuteCommands: boolean;
  commandPermissionOverrides: WeixinAccessPolicyUser[];
}

export interface WeixinAccessPolicyAllowlist {
  users: WeixinAccessPolicyUser[];
}

export interface WeixinAccessPolicyScope {
  mode: WeixinAccessPolicyMode;
  open: WeixinAccessPolicyOpen;
  allowlist: WeixinAccessPolicyAllowlist;
}

export interface WeixinAccessPolicy {
  direct: WeixinAccessPolicyScope;
  group: WeixinAccessPolicyScope;
}

const POLICY_KEYS = ['direct', 'group'];
const SCOPE_KEYS = ['mode', 'open', 'allowlist'];
const OPEN_KEYS = ['defaultCanExecuteCommands', 'commandPermissionOverrides'];
const ALLOWLIST_KEYS = ['users'];
const USER_KEYS = ['id', 'canExecuteCommands'];
const POLICY_CONTROL_CHARACTERS = /[\u0000-\u001f\u007f-\u009f\u202a-\u202e\u2066-\u2069]/;

function invalidAccessPolicy(message: string): TypeError {
  const error = new TypeError(message);
  (error as TypeError & { code?: string }).code = 'access-policy-invalid';
  return error;
}

export function normalizeAccessPolicyUserId(value: unknown): string {
  let candidate: unknown = value;
  if (typeof candidate === 'number') {
    if (!Number.isFinite(candidate)) {
      throw invalidAccessPolicy('用户标识无效。');
    }
    candidate = String(candidate);
  } else if (typeof candidate === 'bigint') {
    candidate = String(candidate);
  }
  if (typeof candidate !== 'string') {
    throw invalidAccessPolicy('用户标识必须是字符串。');
  }
  const id = candidate.trim();
  if (!id || id.length > ACCESS_POLICY_USER_ID_MAX_LENGTH || POLICY_CONTROL_CHARACTERS.test(id)) {
    throw invalidAccessPolicy(`用户标识不能为空、包含控制字符或超过 ${ACCESS_POLICY_USER_ID_MAX_LENGTH} 个字符。`);
  }
  return id;
}

function validateAccessPolicyUser(input: unknown): WeixinAccessPolicyUser {
  if (!hasExactKeys(input, USER_KEYS)) {
    throw invalidAccessPolicy('用户条目必须包含用户标识和命令权限。');
  }
  if (typeof input.canExecuteCommands !== 'boolean') {
    throw invalidAccessPolicy('命令权限必须是布尔值。');
  }
  return { id: normalizeAccessPolicyUserId(input.id), canExecuteCommands: input.canExecuteCommands };
}

function validateAccessPolicyUsers(input: unknown, listMessage: string, duplicateMessage: string): WeixinAccessPolicyUser[] {
  if (!Array.isArray(input)) {
    throw invalidAccessPolicy(listMessage);
  }
  const users = input.map(validateAccessPolicyUser);
  if (new Set(users.map((user) => user.id)).size !== users.length) {
    throw invalidAccessPolicy(duplicateMessage);
  }
  return users;
}

function validateOpenSettings(input: unknown): WeixinAccessPolicyOpen {
  if (!hasExactKeys(input, OPEN_KEYS)) {
    throw invalidAccessPolicy('开放模式设置必须完整。');
  }
  if (typeof input.defaultCanExecuteCommands !== 'boolean') {
    throw invalidAccessPolicy('开放模式默认命令权限必须是布尔值。');
  }
  return {
    defaultCanExecuteCommands: input.defaultCanExecuteCommands,
    commandPermissionOverrides: validateAccessPolicyUsers(
      input.commandPermissionOverrides,
      '开放模式命令权限覆盖用户必须是数组。',
      '开放模式命令权限覆盖用户不能包含重复的用户标识。',
    ),
  };
}

function validateAllowlistSettings(input: unknown): WeixinAccessPolicyAllowlist {
  if (!hasExactKeys(input, ALLOWLIST_KEYS)) {
    throw invalidAccessPolicy('白名单模式设置必须完整。');
  }
  return {
    users: validateAccessPolicyUsers(
      input.users,
      '白名单模式用户必须是数组。',
      '白名单模式用户不能包含重复的用户标识。',
    ),
  };
}

function validateAccessPolicyScope(input: unknown): WeixinAccessPolicyScope {
  if (!hasExactKeys(input, SCOPE_KEYS)) {
    throw invalidAccessPolicy('访问场景设置必须同时包含模式、开放模式设置和白名单模式设置。');
  }
  const mode = input.mode;
  if (mode !== 'open' && mode !== 'allowlist') {
    throw invalidAccessPolicy('访问模式只能是 open 或 allowlist。');
  }
  return {
    mode,
    open: validateOpenSettings(input.open),
    allowlist: validateAllowlistSettings(input.allowlist),
  };
}

/** 校验一次完整的私聊 + 群聊原子保存。 */
export function validateAccessPolicy(input: unknown): WeixinAccessPolicy {
  if (!hasExactKeys(input, POLICY_KEYS)) {
    throw invalidAccessPolicy('请同时提交完整的私聊和群聊访问设置。');
  }
  return {
    direct: validateAccessPolicyScope(input.direct),
    group: validateAccessPolicyScope(input.group),
  };
}

/** 归一化已持久化或运行时数据；损坏设置按失败关闭处理。 */
export function normalizeAccessPolicy(input: unknown): WeixinAccessPolicy | null {
  try {
    return validateAccessPolicy(input);
  } catch {
    return null;
  }
}

export function cloneAccessPolicyScope(scope: WeixinAccessPolicyScope): WeixinAccessPolicyScope {
  return {
    mode: scope.mode,
    open: {
      defaultCanExecuteCommands: scope.open.defaultCanExecuteCommands,
      commandPermissionOverrides: scope.open.commandPermissionOverrides.map((user) => ({ ...user })),
    },
    allowlist: { users: scope.allowlist.users.map((user) => ({ ...user })) },
  };
}

export function cloneAccessPolicy(policy: WeixinAccessPolicy): WeixinAccessPolicy {
  return {
    direct: cloneAccessPolicyScope(policy.direct),
    group: cloneAccessPolicyScope(policy.group),
  };
}

const DENY_SCOPE: WeixinAccessPolicyScope = {
  mode: 'allowlist',
  open: { defaultCanExecuteCommands: false, commandPermissionOverrides: [] },
  allowlist: { users: [] },
};

export function defaultAccessPolicy(): WeixinAccessPolicy {
  return {
    direct: cloneAccessPolicyScope(DENY_SCOPE),
    group: cloneAccessPolicyScope(DENY_SCOPE),
  };
}

export const MAX_BOT_ALIAS_LENGTH = 80;

export function validateBotAlias(value: unknown): string {
  if (typeof value !== 'string' || value.trim().length > MAX_BOT_ALIAS_LENGTH || /[\u0000-\u001f\u007f]/u.test(value)) {
    throw new TypeError('别名不能包含换行或控制字符，且最多 80 个字符。');
  }
  return value.trim();
}

export type WeixinBusyMessageMode = 'queue' | 'steer';

export function normalizeBusyMessageMode(value: unknown): WeixinBusyMessageMode {
  return value === 'steer' ? 'steer' : 'queue';
}

const PROVISION_STATES = new Set([
  'starting', 'pending', 'scanned', 'needs_verification', 'connecting',
  'connected', 'expired', 'failed', 'cancelled',
]);

export interface WeixinProvisioning {
  attemptId: string;
  status: string;
  expiresAt: number;
  pollIntervalMs: number;
  verificationRequired: boolean;
  verificationUrl?: string;
  qrCodeDataUrl?: string;
  botId?: string;
  alreadyConnected?: boolean;
  error?: WeixinVisibleError;
  /** 本地生成的倒计时总时长（毫秒），仅用于进度条比例。 */
  durationMs?: number;
}

/** 视图侧扫码状态：允许 starting 等尚无 attemptId 的过渡态。 */
export type WeixinProvisionState = Partial<WeixinProvisioning> & { status: string };

export function safeQrSource(value: unknown): string | undefined {
  return typeof value === 'string'
    && /^data:image\/(?:png|webp|svg\+xml)(?:;charset=[^;,]+)?;base64,/i.test(value)
    ? value
    : undefined;
}

export function safeVerificationUrl(value: unknown): string | undefined {
  if (typeof value !== 'string') {
    return undefined;
  }
  try {
    const url = new URL(value);
    const host = url.hostname.toLowerCase();
    return url.protocol === 'https:'
      && (host === 'weixin.qq.com' || host.endsWith('.weixin.qq.com')
        || host === 'wechat.com' || host.endsWith('.wechat.com'))
      ? url.toString()
      : undefined;
  } catch {
    return undefined;
  }
}

export function normalizeProvisioning(value: unknown): WeixinProvisioning {
  if (!isRecord(value) || !text(value.attemptId)) {
    throw invalidResponse();
  }
  const status = typeof value.status === 'string' && PROVISION_STATES.has(value.status) ? value.status : 'failed';
  const result: WeixinProvisioning = {
    attemptId: text(value.attemptId),
    status,
    expiresAt: timestamp(value.expiresAt) ?? Date.now(),
    pollIntervalMs: Math.min(5000, Math.max(500, Number(value.pollIntervalMs) || 1000)),
    verificationRequired: value.verificationRequired === true || status === 'needs_verification',
  };
  const verificationUrl = safeVerificationUrl(value.verificationUrl);
  const qrCodeDataUrl = safeQrSource(value.qrCodeDataUrl);
  if (verificationUrl) {
    result.verificationUrl = verificationUrl;
  }
  if (qrCodeDataUrl) {
    result.qrCodeDataUrl = qrCodeDataUrl;
  }
  if (text(value.botId)) {
    result.botId = text(value.botId);
  }
  if (value.alreadyConnected === true) {
    result.alreadyConnected = true;
  }
  if (isRecord(value.error)) {
    result.error = normalizeConnectionError(value.error, 'WEIXIN_PROVISION_FAILED', '微信绑定没有完成');
  }
  return result;
}

/** 合并状态轮询返回的扫码快照：仅接受同一 attemptId，保留本地倒计时总时长。 */
export function mergeWeixinProvisioningSnapshot(
  current: WeixinProvisionState | null,
  incoming: WeixinProvisionState | null | undefined,
  options: { restoreProvisioning?: boolean } = {},
): WeixinProvisionState | null {
  const restoreProvisioning = options.restoreProvisioning === true;
  if (!incoming || (!current && !restoreProvisioning)) {
    return current;
  }
  if (current && current.attemptId !== incoming.attemptId) {
    return current;
  }
  return {
    ...current,
    ...incoming,
    durationMs: current?.durationMs ?? 5 * 60_000,
  };
}

export function formatRemaining(milliseconds: number): string {
  const seconds = Math.max(0, Math.ceil(milliseconds / 1000));
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
}

export interface WeixinTestMessage {
  sent: boolean;
  code?: string;
  error?: WeixinVisibleError;
}

export interface WeixinMessageFailure {
  code: string;
  reason: string;
  message: string;
  referenceId: string;
  /** 失败发生时间，Unix 毫秒。 */
  at: number;
  details?: Record<string, unknown>;
}

export interface WeixinBotIdentity {
  /** 展示名：有别名时为别名，否则为原名称。 */
  name: string;
  originalName: string;
  alias?: string;
  accountIdMasked: string;
}

export interface WeixinBotSnapshot {
  botId: string;
  state: string;
  connected: boolean;
  configured: boolean;
  workspace: string;
  model: WeixinModelSelection | null;
  agentPreset: string;
  busyMessageMode: WeixinBusyMessageMode;
  contextEnhancement: WeixinContextEnhancementConfig;
  /** 宿主未下发访问策略时为 undefined；损坏策略归一化为 null。 */
  accessPolicy?: WeixinAccessPolicy | null;
  bot: WeixinBotIdentity;
  health: { status: string; summary: string; lastCheckedAt: number | null };
  stats: { messagesReceived: number; messagesReplied: number };
  lastMessageError: WeixinMessageFailure | null;
  error: WeixinVisibleError | null;
}

export interface WeixinSnapshot {
  schemaVersion: number;
  revision: number;
  state: string;
  bots: WeixinBotSnapshot[];
  totals: { configured: number; connected: number };
  provisioning: WeixinProvisioning | null;
  testMessage: WeixinTestMessage | null;
  warnings: WeixinVisibleError[];
  agentPresetCatalog: WeixinAgentPresetCatalog;
  modelCatalog: WeixinModelCatalog;
}

const ACCOUNT_STATES = new Set(['connected', 'connecting', 'offline', 'error']);

function normalizeTestMessage(value: unknown): WeixinTestMessage | null {
  if (!isRecord(value)) {
    return null;
  }
  if (value.sent === true) {
    return { sent: true };
  }
  if (value.sent !== false) {
    return null;
  }
  const code = value.code === 'test-target-unavailable' ? 'test-target-unavailable' : 'test-message-failed';
  return {
    sent: false,
    code,
    ...(value.error ? { error: normalizeConnectionError(value.error) } : {}),
  };
}

function normalizeLastMessageError(value: unknown): WeixinMessageFailure | null {
  if (!isRecord(value)) {
    return null;
  }
  const code = text(value.code).slice(0, 64);
  const reason = text(value.reason).slice(0, 64);
  const message = text(value.message).slice(0, 500);
  const referenceId = text(value.referenceId).slice(0, 40);
  const at = typeof value.at === 'number' && Number.isFinite(value.at) ? value.at : null;
  if (!code || !reason || !message || !referenceId || at === null) {
    return null;
  }
  const details = value.details ? normalizeDiagnosticDetails(value.details) : {};
  return {
    code,
    reason,
    message,
    referenceId,
    at,
    ...(Object.keys(details).length ? { details } : {}),
  };
}

function normalizeBotIdentity(value: unknown): WeixinBotIdentity {
  const source = isRecord(value) ? value : {};
  const originalName = text(source.name, '微信机器人');
  let alias: string | undefined;
  try {
    const normalized = validateBotAlias(source.alias);
    if (normalized) {
      alias = normalized;
    }
  } catch {
    alias = undefined;
  }
  return {
    name: alias ?? originalName,
    originalName,
    ...(alias ? { alias } : {}),
    accountIdMasked: text(source.accountIdMasked, '已安全保存'),
  };
}

function normalizeBot(value: unknown): WeixinBotSnapshot | null {
  if (!isRecord(value) || !text(value.botId) || !isRecord(value.bot)) {
    return null;
  }
  const connected = value.connected === true;
  const rawState = readString(value.state) ?? '';
  const state = connected ? 'connected' : ACCOUNT_STATES.has(rawState) ? rawState : 'error';
  const health = isRecord(value.health) ? value.health : {};
  const stats = isRecord(value.stats) ? value.stats : {};
  return {
    botId: text(value.botId),
    state,
    connected,
    configured: value.configured === true,
    workspace: text(value.workspace).slice(0, 4096),
    model: normalizeModelSelection(value.model),
    agentPreset: normalizeAgentPresetId(value.agentPreset),
    busyMessageMode: normalizeBusyMessageMode(value.busyMessageMode),
    contextEnhancement: normalizeContextEnhancementConfig(value.contextEnhancement),
    ...(Object.prototype.hasOwnProperty.call(value, 'accessPolicy')
      ? { accessPolicy: normalizeAccessPolicy(value.accessPolicy) }
      : {}),
    bot: normalizeBotIdentity(value.bot),
    health: {
      status: text(health.status, connected ? 'healthy' : 'offline'),
      summary: text(health.summary, connected ? '微信连接正常' : '微信连接未就绪'),
      lastCheckedAt: timestamp(health.lastCheckedAt),
    },
    stats: {
      messagesReceived: Math.max(0, Number(stats.messagesReceived) || 0),
      messagesReplied: Math.max(0, Number(stats.messagesReplied) || 0),
    },
    lastMessageError: normalizeLastMessageError(value.lastMessageError),
    error: isRecord(value.error)
      ? normalizeConnectionError(value.error, 'WEIXIN_ACCOUNT_ERROR', '微信连接未就绪')
      : null,
  };
}

export function normalizeSnapshot(value: unknown): WeixinSnapshot {
  if (!isRecord(value) || !Array.isArray(value.bots)) {
    throw invalidResponse();
  }
  const bots = value.bots.map(normalizeBot).filter((bot): bot is WeixinBotSnapshot => bot !== null);
  return {
    schemaVersion: Number(value.schemaVersion) || 1,
    revision: Number(value.revision) || 0,
    state: text(value.state, 'offline'),
    bots,
    totals: {
      configured: bots.length,
      connected: bots.filter((bot) => bot.connected).length,
    },
    provisioning: value.provisioning ? normalizeProvisioning(value.provisioning) : null,
    testMessage: normalizeTestMessage(value.testMessage),
    warnings: Array.isArray(value.warnings)
      ? value.warnings.filter(isRecord).slice(0, 8).map((error) => normalizeConnectionError(error))
      : [],
    agentPresetCatalog: normalizeAgentPresetCatalog(value.agentPresetCatalog),
    modelCatalog: normalizeModelCatalog(value.modelCatalog),
  };
}

async function invoke<P extends object, R>(endpoint: string, payload: P, signal?: AbortSignal): Promise<R> {
  try {
    return await rpc<P, R>(endpoint, payload, signal ? { signal } : undefined);
  } catch (cause) {
    if (signal?.aborted || isAbortError(cause)) {
      throw cause;
    }
    if (cause instanceof RpcClientError) {
      throw new WeixinRequestError(normalizeConnectionError(cause, 'WEIXIN_RPC_ERROR', '微信操作失败'));
    }
    throw managementRequestError(cause, endpoint);
  }
}

export async function weixinStatus(signal?: AbortSignal): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<Record<string, never>, unknown>(WEIXIN_ENDPOINTS.status, {}, signal));
}

export async function weixinProvisionBegin(): Promise<WeixinProvisioning> {
  return normalizeProvisioning(await invoke<Record<string, never>, unknown>(WEIXIN_ENDPOINTS.beginProvisioning, {}));
}

/** 查询扫码尝试最新状态；宿主没有该尝试时按无法识别的响应处理。 */
export async function weixinProvisionPoll(attemptId: string, signal?: AbortSignal): Promise<WeixinProvisioning> {
  const result = await invoke<{ attemptId: string }, unknown>(WEIXIN_ENDPOINTS.pollProvisioning, { attemptId }, signal);
  return normalizeProvisioning(asRecord(result)?.provisioning);
}

/** 提交手机微信显示的配对码；配对码只经内存传递，不落盘也不记日志。 */
export async function weixinProvisionVerify(attemptId: string, verifyCode: string): Promise<WeixinProvisioning> {
  return normalizeProvisioning(await invoke<{ attemptId: string; verifyCode: string }, unknown>(
    WEIXIN_ENDPOINTS.submitVerification,
    { attemptId, verifyCode },
  ));
}

export async function weixinProvisionCancel(attemptId: string): Promise<void> {
  await invoke<{ attemptId: string }, unknown>(WEIXIN_ENDPOINTS.cancelProvisioning, { attemptId });
}

export async function weixinBotReconnect(botId: string): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string }, unknown>(WEIXIN_ENDPOINTS.reconnectBot, { botId }));
}

export async function weixinBotTest(botId: string): Promise<WeixinTestMessage | null> {
  return normalizeTestMessage(await invoke<{ botId: string }, unknown>(WEIXIN_ENDPOINTS.testBot, { botId }));
}

export async function weixinBotDelete(botId: string): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string }, unknown>(WEIXIN_ENDPOINTS.deleteBot, { botId }));
}

export async function weixinBotSetWorkspace(botId: string, workspace: string): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; workspace: string }, unknown>(
    WEIXIN_ENDPOINTS.setWorkspace,
    { botId, workspace },
  ));
}

/** 保存默认模型与思考强度；model 为 null 时清除覆盖。 */
export async function weixinBotSetModel(botId: string, model: WeixinModelSelection | null): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; model: WeixinModelSelection | null }, unknown>(
    WEIXIN_ENDPOINTS.setModel,
    { botId, model },
  ));
}

/** 保存 Agent 预设；空串表示跟随默认。 */
export async function weixinBotSetAgentPreset(botId: string, agentPreset: string): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; agentPreset: string }, unknown>(
    WEIXIN_ENDPOINTS.setAgentPreset,
    { botId, agentPreset },
  ));
}

export async function weixinBotSetContextEnhancement(
  botId: string,
  contextEnhancement: WeixinContextEnhancementConfig,
): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; contextEnhancement: WeixinContextEnhancementConfig }, unknown>(
    WEIXIN_ENDPOINTS.setContextEnhancement,
    { botId, contextEnhancement },
  ));
}

/** 保存忙碌消息处理方式（queue 排队 / steer 插话）。 */
export async function weixinBotSetBusyMessageMode(
  botId: string,
  busyMessageMode: WeixinBusyMessageMode,
): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; busyMessageMode: WeixinBusyMessageMode }, unknown>(
    WEIXIN_ENDPOINTS.setBusyMessageMode,
    { botId, busyMessageMode },
  ));
}

/** 私聊与群聊访问策略原子提交。 */
export async function weixinBotSetAccessPolicy(botId: string, accessPolicy: WeixinAccessPolicy): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; accessPolicy: WeixinAccessPolicy }, unknown>(
    WEIXIN_ENDPOINTS.setAccessPolicy,
    { botId, accessPolicy },
  ));
}

/** 保存展示别名；空串清除别名。 */
export async function weixinBotSetAlias(botId: string, alias: string): Promise<WeixinSnapshot> {
  return normalizeSnapshot(await invoke<{ botId: string; alias: string }, unknown>(
    WEIXIN_ENDPOINTS.setAlias,
    { botId, alias },
  ));
}
