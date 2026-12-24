/**
 * 设计稿预览元素选取协议适配：解析预览 iframe 回传的选取消息，校验发送窗体、可信预览来源、
 * 稿件修订与渲染代次，拒绝重载或切稿后遗留的陈旧消息，并向预览 iframe 下发 start / stop 控制。
 * 协议字段与 internal/design/preview/selection.go 逐项对齐。
 */
import { asRecord, readBoolean, readNumber, readString } from '../../api/parse';
import { isTrustedPreviewUrl } from '../../api/design';

/** 预览选取消息类型与动作，对应 selection.go 的 selectionMessageType 等常量。 */
export const SELECTION_MESSAGE_TYPE = 'myagent:selection' as const;
export const SELECTION_ACTION_START = 'start' as const;
export const SELECTION_ACTION_STOP = 'stop' as const;

export interface SelectionRect {
  x: number;
  y: number;
  width: number;
  height: number;
}

/** 用户在预览中选中的实际元素的最小定位信息，不携带整页 DOM 或表单值。 */
export interface SelectedElement {
  selector: string;
  tag: string;
  role: string;
  text: string;
  rect: SelectionRect;
  href: string;
  timestamp: number;
}

export type SelectionEventName = 'ready' | 'active' | 'selected';

export interface SelectionProtocolMessage {
  type: typeof SELECTION_MESSAGE_TYPE;
  pageToken: string;
  revision: number;
  historical: boolean;
  renderedGeneration: number;
  event: SelectionEventName;
  active?: boolean;
  reason?: string;
  selected?: SelectedElement;
}

const MAX_SELECTOR_LENGTH = 1024;
const MAX_TEXT_LENGTH = 240;
const MAX_TOKEN_LENGTH = 160;

function clip(value: string, max: number): string {
  return value.length > max ? value.slice(0, max) : value;
}

function parseRect(raw: unknown): SelectionRect | null {
  const rec = asRecord(raw);
  if (!rec) {
    return null;
  }
  const x = readNumber(rec.x);
  const y = readNumber(rec.y);
  const width = readNumber(rec.width);
  const height = readNumber(rec.height);
  if (x === undefined || y === undefined || width === undefined || height === undefined) {
    return null;
  }
  if (![x, y, width, height].every((value) => Number.isFinite(value))) {
    return null;
  }
  return { x, y, width, height };
}

/** 解析预览页发来的选取协议消息；字段不全或类型不符时返回 null。 */
export function parseSelectionMessage(value: unknown): SelectionProtocolMessage | null {
  const rec = asRecord(value);
  if (!rec || readString(rec.type) !== SELECTION_MESSAGE_TYPE) {
    return null;
  }
  const pageToken = readString(rec.pageToken);
  const event = readString(rec.event);
  if (pageToken === undefined || pageToken === '') {
    return null;
  }
  if (event !== 'ready' && event !== 'active' && event !== 'selected') {
    return null;
  }
  const revision = readNumber(rec.revision);
  const renderedGeneration = readNumber(rec.renderedGeneration);
  const historical = readBoolean(rec.historical);
  if (revision === undefined || renderedGeneration === undefined || historical === undefined) {
    return null;
  }
  const base: SelectionProtocolMessage = {
    type: SELECTION_MESSAGE_TYPE,
    pageToken: clip(pageToken, MAX_TOKEN_LENGTH),
    revision: Math.max(0, Math.floor(revision)),
    historical,
    renderedGeneration: Math.max(0, Math.floor(renderedGeneration)),
    event,
  };
  if (event === 'ready') {
    return base;
  }
  if (event === 'active') {
    const active = readBoolean(rec.active);
    if (active === undefined) {
      return null;
    }
    const reason = readString(rec.reason);
    return { ...base, active, ...(reason !== undefined && reason !== '' ? { reason: clip(reason, 64) } : {}) };
  }
  const selector = readString(rec.selector);
  const tag = readString(rec.tag);
  if (selector === undefined || selector.trim() === '' || tag === undefined || tag === '') {
    return null;
  }
  if (selector.length > MAX_SELECTOR_LENGTH) {
    return null;
  }
  const rect = parseRect(rec.rect);
  const timestamp = readNumber(rec.timestamp);
  return {
    ...base,
    selected: {
      selector,
      tag: clip(tag, 32),
      role: clip(readString(rec.role) ?? '', 64),
      text: clip((readString(rec.text) ?? '').replace(/\s+/g, ' ').trim(), MAX_TEXT_LENGTH),
      rect: rect ?? { x: 0, y: 0, width: 0, height: 0 },
      href: clip(readString(rec.href) ?? '', 2048),
      timestamp: timestamp !== undefined && Number.isFinite(timestamp) ? Math.max(0, Math.floor(timestamp)) : 0,
    },
  };
}

export interface SelectionValidationContext {
  /** 当前设计稿窗口内 iframe 的 window；必须与 message.source 完全一致。 */
  expectedSource: Window | null;
  messageSource: MessageEventSource | null;
  /** 预期预览 iframe 来源（本机回环），即 event.origin。 */
  previewOrigin: string;
  /** 当前窗口预期的稿件修订与历史只读标记。 */
  revision: number;
  historical: boolean;
  /** 当前窗口预期的渲染代次：实时稿取 sourceGeneration，历史稿取 artifactGeneration。 */
  renderedGeneration: number;
  /** 当前已建立的页面令牌；空串表示尚未收到 ready，可采纳首个 selected 令牌。 */
  pageToken: string;
  /** 当前是否允许选取：仅实时当前稿窗口开启，历史只读窗口禁止编辑引用。 */
  allowSelect?: boolean;
}

export type SelectionValidation =
  | { ok: true; message: SelectionProtocolMessage; adoptToken: boolean }
  | { ok: false; reason: string };

/**
 * 校验来自预览 iframe 的选取消息：来源窗体、预览来源、稿件修订、渲染代次与页面令牌全部匹配才接受。
 * 任何一项不匹配都视为陈旧、跨稿或伪造消息并拒绝。
 */
export function validateSelectionMessage(
  raw: unknown,
  context: SelectionValidationContext,
): SelectionValidation {
  if (!context.expectedSource || context.messageSource !== context.expectedSource) {
    return { ok: false, reason: '发送窗体不是当前预览 iframe' };
  }
  const message = parseSelectionMessage(raw);
  if (!message) {
    return { ok: false, reason: '消息格式不符合选取协议' };
  }
  if (context.previewOrigin === '' || !isTrustedPreviewUrl(`${context.previewOrigin}/`)) {
    return { ok: false, reason: '预览来源不是可信本机回环' };
  }
  if (message.historical !== context.historical) {
    return { ok: false, reason: '稿件历史标记不匹配' };
  }
  if (context.allowSelect === false && message.event === 'selected') {
    return { ok: false, reason: '历史只读窗口不接受元素选取' };
  }
  if (message.revision !== context.revision) {
    return { ok: false, reason: '稿件修订不匹配' };
  }
  if (message.renderedGeneration !== context.renderedGeneration) {
    return { ok: false, reason: '渲染代次已过期' };
  }
  if (message.event === 'ready') {
    // 页面重载或切换后会生成新的页面令牌，新页面就绪时采纳其令牌并替换旧令牌。
    return { ok: true, message, adoptToken: true };
  }
  if (context.pageToken === '') {
    // 尚未收到当前页面 ready 的令牌：拒绝旧页面遗留的 active / selected，避免沿用失效选区。
    return { ok: false, reason: '尚未收到当前页面的就绪消息' };
  }
  if (message.pageToken !== context.pageToken) {
    return { ok: false, reason: '页面令牌已过期' };
  }
  return { ok: true, message, adoptToken: false };
}

/** 仅当消息来源窗体、来源 origin 与协议校验全部通过时返回校验结果。 */
export function validateSelectionEvent(
  event: MessageEvent,
  context: Omit<SelectionValidationContext, 'messageSource'>,
): SelectionValidation {
  if (event.origin !== context.previewOrigin) {
    return { ok: false, reason: '消息来源与预览来源不一致' };
  }
  return validateSelectionMessage(event.data, { ...context, messageSource: event.source });
}

/** 向预览 iframe 下发进入或退出元素选取模式；预览页只接受来自受信父页面的控制消息。 */
export function postSelectionControl(
  target: Window | null,
  previewOrigin: string,
  action: typeof SELECTION_ACTION_START | typeof SELECTION_ACTION_STOP,
): boolean {
  if (!target || previewOrigin === '' || !isTrustedPreviewUrl(`${previewOrigin}/`)) {
    return false;
  }
  try {
    target.postMessage({ type: SELECTION_MESSAGE_TYPE, action }, previewOrigin);
    return true;
  } catch {
    return false;
  }
}

/** 生成选中元素的一行可读摘要，用于选取状态栏与引用卡片。 */
export function describeSelection(selected: SelectedElement): string {
  const role = selected.role !== '' ? `[role=${selected.role}]` : '';
  const text = selected.text !== '' ? `「${selected.text.slice(0, 40)}」` : '';
  return `${selected.tag}${role}${text}`;
}

/** 生成只含最小定位信息的引用定位文本，不含整页 HTML、表单值或凭据。 */
export function formatSelectionLocator(selected: SelectedElement): string {
  const parts = [`${selected.tag}${selected.role !== '' ? `[role=${selected.role}]` : ''}`];
  if (selected.text !== '') {
    parts.push(`文本「${selected.text.slice(0, 80)}」`);
  }
  parts.push(`选择器 ${selected.selector}`);
  return parts.join(' · ');
}
