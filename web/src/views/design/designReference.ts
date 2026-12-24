/**
 * 设计稿与会话输入草稿之间的引用桥接：把稿件、修订与最小元素定位封装成可移除引用，
 * 组成明确限定修改范围的提交文本，并把选定版本带到新开发会话草稿。
 * 引用只在当前工作区与同项目会话间传递，不携带整页 HTML、表单值、凭据或整段历史。
 */
import { asRecord, readString } from '../../api/parse';

/** 单个设计稿选区，由 DesignView 的“在会话中修改”写入目标会话草稿。 */
export interface DesignSelectionSnapshot {
  designId: string;
  designName: string;
  /** 0 表示当前稿；大于 0 表示历史只读修订。 */
  revision: number;
  historical: boolean;
  selector: string;
  tag: string;
  role: string;
  text: string;
  /** 当前渲染代次，切稿或重载后失效。 */
  renderedGeneration: number;
}

/** 会话输入框中展示的设计稿引用：稿件、修订与最小元素定位，可单独移除。 */
export interface DesignReference extends DesignSelectionSnapshot {
  id: string;
  /** element 为元素选区引用；confirmed 为确认定稿版本引用（无元素定位，仅方案与修订）。 */
  scope: 'element' | 'confirmed';
  /** 确认定稿版本引用的摘要与确认时间。 */
  digest?: string;
  confirmedAt?: number;
  /** 失效原因非空时表示该引用已不可用于提交，需要重新选取。 */
  invalidReason?: string;
}

/** 关联会话按稿重开设计稿窗口所需的最小信息（含上次视口与缩放）。 */
export interface ReopenDesignTarget {
  designId: string;
  designName: string;
  revision: number;
  viewport?: string;
  width?: number;
  zoom?: number;
}

/** 开发会话草稿携带的已确认定稿引用：只指向方案与版本，不注入整段历史。 */
export interface DesignConfirmedReference {
  designId: string;
  designName: string;
  revision: number;
  digest: string;
  confirmedAt: number;
}

/** 确认版本后带到新开发会话草稿的固定版本快照，按方案分桶避免跟随最新稿。 */
export interface DevelopmentDraft {
  confirmed: DesignConfirmedReference[];
}

const DEVELOP_DRAFT_KEY = '__development__';

function sanitizeText(raw: string, max: number): string {
  const normalized = raw.replace(/\s+/g, ' ').trim();
  return normalized.length > max ? normalized.slice(0, max) : normalized;
}

/** 组装引用键：同稿同修订同选择器的引用视为同一个，不重复添加。 */
export function designReferenceKey(ref: Pick<DesignReference, 'designId' | 'revision' | 'selector'>): string {
  return `${ref.designId}#${ref.revision}#${ref.selector}`;
}

/** 把 DesignView 的选区快照转为可编辑的会话引用。 */
export function createDesignReference(selection: DesignSelectionSnapshot): DesignReference {
  const designId = selection.designId.trim();
  const selector = selection.selector.trim();
  return {
    id: designReferenceKey({ designId, revision: selection.revision, selector }),
    designId,
    designName: selection.designName.trim() || designId,
    revision: Math.max(0, Math.floor(selection.revision)),
    historical: selection.historical,
    selector,
    tag: selection.tag.trim(),
    role: selection.role.trim(),
    text: sanitizeText(selection.text, 240),
    renderedGeneration: Math.max(0, Math.floor(selection.renderedGeneration)),
    scope: 'element',
  };
}

/** 把已确认定稿版本转为可移除引用（仅方案与修订，不注入整段历史）。 */
export function createConfirmedDesignReference(confirmed: DesignConfirmedReference): DesignReference {
  const designId = confirmed.designId.trim();
  const designName = confirmed.designName.trim() || designId;
  return {
    id: `confirmed:${designId}#${confirmed.revision}`,
    designId,
    designName,
    revision: Math.max(0, Math.floor(confirmed.revision)),
    historical: true,
    selector: '',
    tag: '',
    role: '',
    text: '',
    renderedGeneration: 0,
    scope: 'confirmed',
    digest: confirmed.digest,
    confirmedAt: confirmed.confirmedAt,
  };
}

/** 判断引用是否仍指向当前稿窗口的同一稿件与修订（失效引用不得静默复用）。 */
export function isDesignReferenceValid(
  ref: DesignReference,
  current: { designId: string; revision: number; historical: boolean },
): boolean {
  if (ref.invalidReason !== undefined) {
    return false;
  }
  if (ref.scope === 'confirmed') {
    return ref.designId !== '' && ref.revision > 0;
  }
  if (ref.designId === '' || ref.selector === '') {
    return false;
  }
  return ref.designId === current.designId
    && ref.revision === current.revision
    && ref.historical === current.historical;
}

/** 标记失引用；失效引用保留在输入区等待用户重新选取，防止误发给错误目标。 */
export function invalidateDesignReference(ref: DesignReference, reason: string): DesignReference {
  return { ...ref, invalidReason: reason };
}

/** 引用卡片的一行摘要：方案名、版本与元素标签。 */
export function describeDesignReference(ref: DesignReference): string {
  if (ref.scope === 'confirmed') {
    return `${ref.designName} v${ref.revision}（已确认定稿）`;
  }
  const version = ref.historical && ref.revision > 0 ? `v${ref.revision}（历史只读）` : `v${ref.revision}`;
  const element = ref.text !== '' ? `${ref.tag}「${ref.text.slice(0, 32)}」` : ref.tag || '元素';
  return `${ref.designName} ${version} · ${element}`;
}

/**
 * 构建最终发送文本：只描述稿件、修订与最小元素定位，并明确仅修改所选目标及用户明确要求的关联范围。
 * 确认定稿引用仅说明按已确认修订按需读取，不注入整段历史或整页 DOM。
 */
export function buildDesignReferencePrompt(
  refs: readonly DesignReference[],
  userText: string,
): string {
  const trimmed = userText.trim();
  const lines: string[] = [];
  const confirmedLines: string[] = [];
  const valid = refs.filter((ref) => ref.invalidReason === undefined);
  for (const ref of valid) {
    if (ref.scope === 'confirmed') {
      confirmedLines.push(
        `- 已确认定稿方案「${ref.designName}」(${ref.designId}) 修订 v${ref.revision}，摘要 ${ref.digest ?? ''}`,
      );
      continue;
    }
    const version = ref.historical && ref.revision > 0
      ? `修订 v${ref.revision}（历史只读）`
      : `修订 v${ref.revision}（当前稿）`;
    const element = ref.text !== '' ? `${ref.tag}「${ref.text}」` : ref.tag;
    lines.push(
      `- 设计稿「${ref.designName}」(${ref.designId})，${version}，元素 ${element}，选择器 ${ref.selector}`,
    );
  }
  const parts: string[] = [];
  if (lines.length > 0) {
    parts.push(`请仅修改以下设计稿所选目标及我明确要求的关联范围，其余部分保持不动：\n${lines.join('\n')}`);
  }
  if (confirmedLines.length > 0) {
    parts.push(`正式开发请只按以下已确认定稿修订按需读取快照源码，勿读取当前稿或未确认改动：\n${confirmedLines.join('\n')}`);
  }
  if (trimmed !== '') {
    parts.push(trimmed);
  }
  return parts.join('\n\n');
}

/** 校验引用在发送前是否仍有效；返回第一条失效说明供界面阻断提交。 */
export function findInvalidDesignReference(
  refs: readonly DesignReference[],
  current: { designId: string; revision: number; historical: boolean } | null,
): DesignReference | null {
  for (const ref of refs) {
    if (ref.invalidReason !== undefined) {
      return ref;
    }
    if (ref.scope === 'confirmed') {
      if (ref.designId === '' || ref.revision < 1) {
        return ref;
      }
      continue;
    }
    if (ref.designId === '' || ref.selector === '') {
      return ref;
    }
    if (current !== null && !isDesignReferenceValid(ref, current)) {
      return ref;
    }
  }
  return null;
}

/** 把已确认的版本写入开发会话草稿，按方案去重并替换为该方案的新确认版本。 */
export function upsertConfirmedDraft(
  draft: DevelopmentDraft,
  confirmed: DesignConfirmedReference,
): DevelopmentDraft {
  const rest = draft.confirmed.filter((item) => item.designId !== confirmed.designId);
  return { confirmed: [...rest, confirmed] };
}

/** 把确认引用格式化为开发草稿的只读上下文（仅方案与版本，不注入整段历史）。 */
export function buildDevelopmentDraftPrompt(draft: DevelopmentDraft): string {
  if (draft.confirmed.length === 0) {
    return '';
  }
  const lines = draft.confirmed.map(
    (item) => `- 已确认定稿：「${item.designName}」(${item.designId}) 修订 v${item.revision}，摘要 ${item.digest}`,
  );
  return `正式开发请只按以下已确认修订读取源码，勿读取在手未确认改动：\n${lines.join('\n')}`;
}

/** 把引用集合序列化进会话草稿缓存，保证布局重挂载后未发送引用不丢。 */
export function encodeDesignReferences(refs: readonly DesignReference[]): string {
  return JSON.stringify(refs);
}

/** 从会话草稿缓存恢复引用集合；非法数据安全丢弃。 */
export function decodeDesignReferences(raw: string | undefined): DesignReference[] {
  if (!raw) {
    return [];
  }
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) {
      return [];
    }
    const out: DesignReference[] = [];
    for (const item of parsed) {
      const rec = asRecord(item);
      if (!rec) {
        continue;
      }
      const id = readString(rec.id);
      const designId = readString(rec.designId);
      const selector = readString(rec.selector) ?? '';
      const scope = rec.scope === 'confirmed' ? 'confirmed' as const : 'element' as const;
      if (!id || !designId || (scope === 'element' && !selector)) {
        continue;
      }
      const revision = typeof rec.revision === 'number' && Number.isFinite(rec.revision) ? Math.max(0, Math.floor(rec.revision)) : 0;
      const digest = readString(rec.digest);
      const confirmedAt = typeof rec.confirmedAt === 'number' && Number.isFinite(rec.confirmedAt) ? Math.floor(rec.confirmedAt) : undefined;
      out.push({
        id,
        designId,
        designName: readString(rec.designName) ?? designId,
        revision,
        historical: rec.historical === true,
        selector,
        tag: scope === 'confirmed' ? '' : readString(rec.tag) ?? '',
        role: readString(rec.role) ?? '',
        text: readString(rec.text) ?? '',
        renderedGeneration: typeof rec.renderedGeneration === 'number' && Number.isFinite(rec.renderedGeneration)
          ? Math.max(0, Math.floor(rec.renderedGeneration))
          : 0,
        scope,
        ...(digest !== undefined ? { digest } : {}),
        ...(confirmedAt !== undefined ? { confirmedAt } : {}),
        ...(readString(rec.invalidReason) !== undefined ? { invalidReason: readString(rec.invalidReason) } : {}),
      });
    }
    return out;
  } catch {
    return [];
  }
}

export const DEVELOPMENT_DRAFT_KEY = DEVELOP_DRAFT_KEY;
