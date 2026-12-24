/**
 * 账号设置编辑器：工作区、模型与思考强度、Agent 预设、上下文增强。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
 * plugin-src/client/workspace-editor.js、model-setting.js、agent-preset.js、context-enhancement.js，
 * 并复用 web/src/api/client.ts 的系统目录选择框（chooseFolder）。
 */
import { useCallback, useEffect, useId, useRef, useState, type ReactNode } from 'react';import { createPortal } from 'react-dom';
import { chooseFolder } from '../../api/client';
import {
  CONTEXT_DIRECT_GUIDANCE_EXAMPLE,
  CONTEXT_ENHANCEMENT_FIELDS,
  CONTEXT_ENHANCEMENT_GUIDANCE_MAX_LENGTH,
  CONTEXT_GROUP_GUIDANCE_EXAMPLE,
  EMPTY_AGENT_PRESET_CATALOG,
  EMPTY_MODEL_CATALOG,
  contextEnhancementLabel,
  modelCatalogEntry,
  modelSelectionId,
  normalizeAgentPresetId,
  normalizeContextEnhancementConfig,
  normalizeModelCatalog,
  normalizeModelSelection,
  sameModelSelection,
  validateContextEnhancementConfig,
  type WeixinAgentPresetCatalog,
  type WeixinContextEnhancementConfig,
  type WeixinContextEnhancementScope,
  type WeixinModelCatalog,
  type WeixinModelSelection,
} from '../../api/weixin';
import { WeixinDiagnostic } from './WeixinDiagnostic';
import './WeixinEditor.css';

export interface WeixinWorkspaceEditorProps {
  workspace: string;
  disabled?: boolean;
  onSave: (workspace: string) => Promise<void>;
}

/**
 * 工作区编辑：沿用宿主系统目录选择框；用户取消时返回空串按未改动处理。
 */
export function WeixinWorkspaceEditor({ workspace, disabled = false, onSave }: WeixinWorkspaceEditorProps) {
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const savingRef = useRef(false);

  const pick = useCallback(async () => {
    if (savingRef.current || disabled) {
      return;
    }
    setError(null);
    let value = '';
    try {
      value = await chooseFolder();
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : '无法打开系统选择框，请重试。');
      return;
    }
    if (!value || value === workspace) {
      return;
    }
    savingRef.current = true;
    setSaving(true);
    try {
      await onSave(value);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : '工作区修改失败，请重试。');
    } finally {
      savingRef.current = false;
      setSaving(false);
    }
  }, [disabled, onSave, workspace]);

  return (
    <div className="ma-weixin-workspace">
      <div className="ma-weixin-workspace__header">
        <span>当前工作区</span>
        <button type="button" className="ma-weixin-btn" disabled={disabled || saving} onClick={() => void pick()}>
          {saving ? '保存中…' : '选择目录'}
        </button>
      </div>
      <code className="ma-weixin-workspace__path" title={workspace || undefined}>
        {workspace || '未设置'}
      </code>
      {error && (
        <p className="ma-weixin-editor__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

function ChevronIcon({ open }: { open: boolean }) {
  return (
    <svg
      width="14"
      height="14"
      viewBox="0 0 16 16"
      aria-hidden="true"
      className="ma-weixin-model__chevron"
      style={open ? { transform: 'rotate(90deg)' } : undefined}
    >
      <path d="m6 4 4 4-4 4" fill="none" stroke="currentColor" strokeWidth="1.5" />
    </svg>
  );
}

export interface WeixinModelEditorProps {
  model: WeixinModelSelection | null;
  catalog: WeixinModelCatalog;
  disabled?: boolean;
  onSave: (model: WeixinModelSelection | null) => Promise<void>;
}

/**
 * 模型与思考强度选择：菜单为受控展开面板，含默认项、模型分组与思考强度档位，
 * 保存失败时在面板内保留错误并回到原值。
 */
export function WeixinModelEditor({ model = null, catalog, disabled = false, onSave }: WeixinModelEditorProps) {
  const normalizedCatalog = normalizeModelCatalog(catalog);
  const id = useId();
  const rootRef = useRef<HTMLDivElement | null>(null);
  const menuRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const restoreFocusRef = useRef(false);
  const savingRef = useRef(false);
  const [pane, setPane] = useState<'model' | 'effort' | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const current = normalizeModelSelection(model);
  const entry = modelCatalogEntry(normalizedCatalog, current);
  const currentAvailable = !current || Boolean(entry);
  const reasoning = entry?.reasoning;
  const effort = current?.reasoningEffort;
  const effectiveEffort = effort ?? reasoning?.defaultEffort;
  const effortEntry = reasoning?.efforts.find((level) => level.id === effectiveEffort);
  const effortUnavailable = effort !== undefined && !reasoning?.efforts.some((level) => level.id === effort);
  const defaultName = reasoning?.efforts.find((level) => level.id === reasoning.defaultEffort)?.name;
  const defaultLabel = `跟随模型默认${defaultName ? ` · ${defaultName}` : ''}`;
  const effortLabel = !current
    ? '跟随默认模型'
    : effort === undefined
      ? defaultLabel
      : effortEntry?.name ?? effort;
  const effortHint = !current
    ? '先选择模型，再设置思考强度。'
    : !currentAvailable
      ? null
      : effortUnavailable
        ? '已保存的思考强度已不可用，请选择其他强度或恢复默认。'
        : !reasoning
          ? '该模型未提供可调节的思考强度。'
          : null;
  const effortDisabled = !current || !currentAvailable || (!reasoning && effort === undefined);

  const close = useCallback((restoreFocus = false) => {
    restoreFocusRef.current = restoreFocus;
    setPane(null);
  }, []);

  useEffect(() => {
    // 保存成功后会解除父级禁用，等该次提交完成再聚焦触发器，禁用状态下无法聚焦。
    if (!pane && !saving && !disabled && restoreFocusRef.current) {
      restoreFocusRef.current = false;
      triggerRef.current?.focus();
    }
  }, [pane, saving, disabled]);

  useEffect(() => {
    if (!pane) {
      return undefined;
    }
    const options = menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitemradio"]');
    const selected = menuRef.current?.querySelector<HTMLElement>('[aria-checked="true"]');
    (selected ?? options?.[0])?.focus();
    const outside = (event: MouseEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) {
        setPane(null);
      }
    };
    document.addEventListener('mousedown', outside);
    return () => document.removeEventListener('mousedown', outside);
  }, [pane]);

  const save = async (next: WeixinModelSelection | null) => {
    if (savingRef.current || disabled) {
      return;
    }
    if (sameModelSelection(current, next)) {
      close(true);
      return;
    }
    savingRef.current = true;
    setSaving(true);
    setError(null);
    try {
      await onSave(next);
      close(true);
    } catch (cause) {
      setError(cause);
      close(true);
    } finally {
      savingRef.current = false;
      setSaving(false);
    }
  };

  const option = (
    key: string,
    label: string,
    description: string | null,
    selected: boolean,
    next: WeixinModelSelection | null,
  ) => (
    <button
      key={key}
      type="button"
      role="menuitemradio"
      aria-checked={selected}
      className="ma-weixin-model__option"
      disabled={disabled || saving}
      onClick={() => void save(next)}
    >
      <span className="ma-weixin-model__option-copy">
        <span className="ma-weixin-model__option-name">{label}</span>
        {description && <span className="ma-weixin-model__option-desc">{description}</span>}
      </span>
      <span className="ma-weixin-model__check" aria-hidden="true">
        {selected ? '✓' : ''}
      </span>
    </button>
  );

  const row = (key: 'model' | 'effort', label: string, value: string, blocked = false) => (
    <button
      type="button"
      className="ma-weixin-model__row"
      disabled={disabled || saving || blocked}
      aria-label={label}
      aria-haspopup="menu"
      aria-expanded={pane === key}
      aria-controls={pane === key ? `${id}-menu` : undefined}
      aria-describedby={key === 'effort' && effortHint ? `${id}-hint` : undefined}
      onClick={(event) => {
        triggerRef.current = event.currentTarget;
        setPane(pane === key ? null : key);
      }}
    >
      <span className="ma-weixin-model__row-label">{label}</span>
      <span className="ma-weixin-model__value" title={value}>
        {value}
      </span>
      <ChevronIcon open={pane === key} />
    </button>
  );

  return (
    <div
      ref={rootRef}
      className="ma-weixin-editor ma-weixin-model"
      onBlur={(event) => {
        if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget as Node)) {
          close();
        }
      }}
      onKeyDown={(event) => {
        if (!pane) {
          return;
        }
        if (event.key === 'Escape') {
          event.preventDefault();
          event.stopPropagation();
          close(true);
        }
        if (!['ArrowDown', 'ArrowUp', 'Home', 'End'].includes(event.key)) {
          return;
        }
        const items = [...(menuRef.current?.querySelectorAll<HTMLElement>('[role="menuitemradio"]:not(:disabled)') ?? [])];
        if (!items.length) {
          return;
        }
        event.preventDefault();
        const at = items.indexOf(document.activeElement as HTMLElement);
        const next = event.key === 'Home'
          ? 0
          : event.key === 'End'
            ? items.length - 1
            : (at + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length;
        items[next]?.focus();
      }}
    >
      <div className="ma-weixin-editor__header">
        <span className="ma-weixin-editor__title">
          模型与思考强度
          <span className="ma-weixin-editor__help">
            <button
              type="button"
              className="ma-weixin-editor__help-button"
              aria-label="查看模型设置说明"
              aria-describedby={`${id}-help`}
            >
              <span aria-hidden="true">?</span>
            </button>
            <span id={`${id}-help`} className="ma-weixin-editor__tooltip" role="tooltip">
              {effortHint && !effortUnavailable && (
                <span id={`${id}-hint`}>
                  {effortHint}
                  {' '}
                </span>
              )}
              只影响新建会话；若当前聊天已有会话，先发送 /new，再发送普通消息生效。
            </span>
          </span>
        </span>
        {saving && (
          <span className="ma-weixin-editor__status" role="status">
            保存中…
          </span>
        )}
      </div>
      {row('model', '模型', entry?.name ?? (current ? modelSelectionId(current) : '跟随默认模型'))}
      {error !== null && (
        <div role="alert">
          <WeixinDiagnostic error={error} />
        </div>
      )}
      {row('effort', '思考强度', effortLabel, effortDisabled)}
      {pane && (
        <div
          ref={menuRef}
          id={`${id}-menu`}
          role="menu"
          aria-label={pane === 'model' ? '模型' : '思考强度'}
          aria-busy={saving}
          className="ma-weixin-model__menu"
        >
          {pane === 'model'
            ? [
                option('default', '跟随默认模型', null, !current, null),
                ...normalizedCatalog.groups.map((group) => (
                  <section key={group.id} role="group" aria-label={group.name}>
                    <div className="ma-weixin-model__group-title">{group.name}</div>
                    {group.models.map((choice) => {
                      const selected = current?.provider === group.id && current?.model === choice.id;
                      return option(
                        choice.id,
                        choice.name,
                        choice.description ?? `${group.id}/${choice.id}`,
                        selected,
                        selected ? current : { provider: group.id, model: choice.id },
                      );
                    })}
                  </section>
                )),
              ]
            : [
                option(
                  'provider-default',
                  defaultLabel,
                  '使用模型或服务提供方的默认思考强度。',
                  effort === undefined,
                  current ? { provider: current.provider, model: current.model } : null,
                ),
                ...(reasoning?.efforts ?? []).map((level) => option(
                  `effort:${level.id}`,
                  level.name,
                  level.description ?? null,
                  effort === level.id,
                  { ...(current as WeixinModelSelection), reasoningEffort: level.id },
                )),
              ]}
        </div>
      )}
      {effortHint && effortUnavailable && (
        <p id={`${id}-hint`} className="ma-weixin-editor__hint" role="status">
          {effortHint}
        </p>
      )}
      {error === null && !currentAvailable && (
        <p className="ma-weixin-editor__error" role="status">
          当前模型已不可用，请选择其他模型或跟随默认模型。
        </p>
      )}
    </div>
  );
}

export interface WeixinAgentPresetEditorProps {
  agentPreset: string;
  catalog: WeixinAgentPresetCatalog;
  disabled?: boolean;
  onSave: (agentPreset: string) => Promise<void>;
}

/** Agent 预设选择：只影响新建会话；当前预设不在目录内时保留并标注不可用。 */
export function WeixinAgentPresetEditor({
  agentPreset = '',
  catalog,
  disabled = false,
  onSave,
}: WeixinAgentPresetEditorProps) {
  const resolvedCatalog = catalog ?? EMPTY_AGENT_PRESET_CATALOG;
  const helpId = useId();
  const current = normalizeAgentPresetId(agentPreset);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const items: { id: string; label: string; unavailable?: boolean }[] = [];
  const seen = new Set<string>();
  for (const item of resolvedCatalog.items) {
    if (!item.id || seen.has(item.id)) {
      continue;
    }
    seen.add(item.id);
    items.push(item);
  }
  const currentUnavailable = Boolean(current && !seen.has(current));
  if (currentUnavailable) {
    items.push({ id: current, label: current, unavailable: true });
  }

  const change = async (next: string) => {
    if (next === current || saving || disabled) {
      return;
    }
    setSaving(true);
    setError(null);
    try {
      await onSave(next);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Agent 预设修改失败，请重试。');
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className="ma-weixin-editor ma-weixin-preset">
      <div className="ma-weixin-editor__header">
        <span className="ma-weixin-editor__title">
          Agent 预设
          <span className="ma-weixin-editor__help">
            <button
              type="button"
              className="ma-weixin-editor__help-button"
              aria-label="查看 Agent 预设说明"
              aria-describedby={helpId}
            >
              <span aria-hidden="true">?</span>
            </button>
            <span id={helpId} className="ma-weixin-editor__tooltip" role="tooltip">
              只影响新建会话；若当前聊天已有会话，先发送 /new，再发送普通消息生效。
            </span>
          </span>
        </span>
        {saving && (
          <span className="ma-weixin-editor__status" role="status">
            保存中…
          </span>
        )}
      </div>
      <select
        className="ma-weixin-preset__select"
        value={current}
        disabled={disabled || saving}
        aria-label="Agent 预设"
        onChange={(event) => void change(event.target.value)}
      >
        <option value="">跟随宿主默认</option>
        {items.map((item) => (
          <option key={item.id} value={item.id}>
            {item.unavailable ? `${item.id}（已不可用）` : item.label && item.label !== item.id ? `${item.label}（${item.id}）` : item.id}
          </option>
        ))}
      </select>
      {(error || currentUnavailable) && (
        <p className="ma-weixin-editor__error" role={error ? 'alert' : 'status'}>
          {error ?? '当前 Agent 预设已不可用，请选择其他预设或跟随宿主默认。'}
        </p>
      )}
    </div>
  );
}

const FIELD_LABELS: Readonly<Record<string, string>> = {
  channel: '渠道',
  conversationType: '会话类型',
  senderId: '发送者标识',
  senderName: '发送者昵称',
  conversationTitle: '会话标题',
  chatId: '会话标识',
  threadId: '话题标识',
  botId: '机器人标识',
  sentAt: '发送时间',
};

const FIELD_HELP: Readonly<Record<string, { labelKey: string; text: string }>> = {
  senderName: {
    labelKey: 'senderNameHelpLabel',
    text: '该字段不是每个渠道都能提供。当前消息没有发送者昵称时，即使已选择该字段，<dsh_im_source> 中也会省略 senderName。',
  },
  conversationTitle: {
    labelKey: 'conversationTitleHelpLabel',
    text: '该字段不是每个渠道都能提供。钉钉群聊会带上群名。当前消息没有会话标题时，即使已选择该字段，<dsh_im_source> 中也会省略 conversationTitle。',
  },
  chatId: {
    labelKey: 'chatIdHelpLabel',
    text: '该字段不是每个渠道都能提供。会话标识用于区分不同的群组或私聊，飞书群聊会带上群 ID。当前消息没有会话标识时，即使已选择该字段，<dsh_im_source> 中也会省略 chatId。',
  },
  threadId: {
    labelKey: 'threadIdHelpLabel',
    text: '该字段不是每个渠道都能提供。飞书话题群的消息会带上话题 ID，用于区分同一群组内的不同话题；当前消息不在话题中时，即使已选择该字段，<dsh_im_source> 中也会省略 threadId。',
  },
  sentAt: {
    labelKey: 'sentAtHelpLabel',
    text: '当前消息的发送时间，格式为 YYYY-MM-DD HH:mm:ss（本机时区）。优先使用平台给出的发送时间；平台未提供时，从微信消息 ID 中解析出发送时间；两者都不可用时，即使已选择该字段，<dsh_im_source> 中也会省略 sentAt。目前仅微信渠道提供；把本机时区写进增强提示词，模型判断先后顺序时更准确。',
  },
};

const SCOPE_COPY: Readonly<Record<'direct' | 'group', Record<string, string>>> = {
  group: {
    title: '群聊',
    enable: '启用',
    fieldsHelpLabel: '查看群聊来源字段说明',
    senderNameHelpLabel: '查看群聊发送者昵称字段说明',
    conversationTitleHelpLabel: '查看群聊会话标题字段说明',
    chatIdHelpLabel: '查看群聊会话标识字段说明',
    threadIdHelpLabel: '查看群聊话题标识字段说明',
    sentAtHelpLabel: '查看群聊发送时间字段说明',
    guidanceLabel: '增强提示词',
    guidanceHelpLabel: '查看群聊增强提示词使用说明',
    guidanceUsage: '用于告诉模型如何使用当前群聊消息的 <dsh_im_source> 来源字段。只填写正文，插件会自动添加 <dsh_im_source_guidance> 成对标签。',
    guidanceBehavior: '仅在群聊开关开启时使用。清空并保存后不再附加群聊增强提示词；所选来源字段仍按当前场景设置发送。',
  },
  direct: {
    title: '私聊',
    enable: '启用',
    fieldsHelpLabel: '查看私聊来源字段说明',
    senderNameHelpLabel: '查看私聊发送者昵称字段说明',
    conversationTitleHelpLabel: '查看私聊会话标题字段说明',
    chatIdHelpLabel: '查看私聊会话标识字段说明',
    threadIdHelpLabel: '查看私聊话题标识字段说明',
    sentAtHelpLabel: '查看私聊发送时间字段说明',
    guidanceLabel: '增强提示词',
    guidanceHelpLabel: '查看私聊增强提示词使用说明',
    guidanceUsage: '用于告诉模型如何使用当前私聊消息的 <dsh_im_source> 来源字段。只填写正文，插件会自动添加 <dsh_im_source_guidance> 成对标签。',
    guidanceBehavior: '仅在私聊开关开启时使用。清空并保存后不再附加私聊增强提示词；所选来源字段仍按当前场景设置发送。',
  },
};

function ContextIcon({ kind = 'sliders' }: { kind?: 'sliders' | 'close' | 'chevron' }) {
  const path = kind === 'close'
    ? 'M6 6l12 12M6 18 18 6'
    : kind === 'chevron'
      ? 'm9 5 7 7-7 7'
      : 'M21 4h-7M10 4H3M21 12h-9M8 12H3M21 20h-3M14 20H3M14 2v4M8 10v4M18 18v4';
  return (
    <svg
      width="16"
      height="16"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="1.8"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      <path d={path} />
    </svg>
  );
}

interface ScopeEditorProps {
  kind: 'direct' | 'group';
  scope: WeixinContextEnhancementScope;
  example: string;
  supported: boolean;
  busy: boolean;
  idPrefix: string;
  onChange: (key: 'enabled' | 'fields' | 'guidance', value: boolean | string[] | string) => void;
}

function ContextEnhancementScopeEditor({
  kind,
  scope,
  example,
  supported,
  busy,
  idPrefix,
  onChange,
}: ScopeEditorProps) {
  const copy = SCOPE_COPY[kind];
  const unavailableId = `${idPrefix}-${kind}-unavailable`;
  const fieldsHelpId = `${idPrefix}-${kind}-fields-help`;
  const guidanceId = `${idPrefix}-${kind}-guidance`;
  const guidanceHelpId = `${idPrefix}-${kind}-guidance-help`;
  const disabled = busy || !supported;

  return (
    <fieldset className="ma-weixin-context__scope" data-context-kind={kind} aria-label={copy.title} disabled={disabled}>
      <label className="ma-weixin-context__switch-row">
        <span className="ma-weixin-context__switch-label">
          <span>{copy.enable}</span>
          {!supported && (
            <span id={unavailableId} className="ma-weixin-context__unavailable">
              （当前渠道不支持群聊）
            </span>
          )}
        </span>
        <input
          type="checkbox"
          role="switch"
          className="ma-weixin-context__switch"
          checked={supported && scope.enabled}
          disabled={disabled}
          aria-describedby={!supported ? unavailableId : undefined}
          onChange={(event) => {
            if (supported) {
              onChange('enabled', event.target.checked);
            }
          }}
        />
      </label>
      <div className="ma-weixin-context__block">
        <div className="ma-weixin-context__legend">
          <span>来源字段</span>
          <span className="ma-weixin-context__help ma-weixin-context__legend-help">
            <button
              type="button"
              className="ma-weixin-context__help-button"
              disabled={disabled}
              aria-label={copy.fieldsHelpLabel}
              aria-describedby={fieldsHelpId}
            >
              <span aria-hidden="true">?</span>
            </button>
            <span id={fieldsHelpId} className="ma-weixin-context__tooltip" role="tooltip">
              增强提示词中请使用字段名（如 senderId、conversationType）引用这些信息。只发送当前会话中勾选且可用的字段，不会额外查询或补全。
            </span>
          </span>
        </div>
        <div className="ma-weixin-context__fields">
          {CONTEXT_ENHANCEMENT_FIELDS.map((field) => {
            const fieldId = `${idPrefix}-${kind}-field-${field}`;
            const help = FIELD_HELP[field];
            return (
              <div key={field} className="ma-weixin-context__field">
                <input
                  id={fieldId}
                  type="checkbox"
                  name={`${kind}-${field}`}
                  checked={scope.fields.includes(field)}
                  disabled={disabled}
                  onChange={(event) => onChange(
                    'fields',
                    event.target.checked
                      ? [...scope.fields, field]
                      : scope.fields.filter((value) => value !== field),
                  )}
                />
                <span className="ma-weixin-context__field-text">
                  <label className="ma-weixin-context__field-name" htmlFor={fieldId}>
                    {FIELD_LABELS[field] ?? field}
                  </label>
                  {help && (
                    <span className="ma-weixin-context__help">
                      <button
                        type="button"
                        className="ma-weixin-context__help-button"
                        disabled={disabled}
                        aria-label={copy[help.labelKey]}
                        aria-describedby={`${idPrefix}-${kind}-${field}-help`}
                      >
                        <span aria-hidden="true">?</span>
                      </button>
                      <span
                        id={`${idPrefix}-${kind}-${field}-help`}
                        className="ma-weixin-context__tooltip"
                        role="tooltip"
                      >
                        {help.text}
                      </span>
                    </span>
                  )}
                  <label className="ma-weixin-context__field-key" htmlFor={fieldId}>
                    {field}
                  </label>
                </span>
              </div>
            );
          })}
        </div>
      </div>
      <div className="ma-weixin-context__block">
        <div className="ma-weixin-context__editor-header">
          <span className="ma-weixin-context__editor-title">
            <label htmlFor={guidanceId}>{copy.guidanceLabel}</label>
            <span className="ma-weixin-context__help">
              <button
                type="button"
                className="ma-weixin-context__help-button"
                disabled={disabled}
                aria-label={copy.guidanceHelpLabel}
                aria-describedby={guidanceHelpId}
              >
                <span aria-hidden="true">?</span>
              </button>
              <span id={guidanceHelpId} className="ma-weixin-context__tooltip" role="tooltip">
                <strong>使用说明</strong>
                <span>{copy.guidanceUsage}</span>
                <strong>生效规则</strong>
                <span>{copy.guidanceBehavior}</span>
                <strong>隐私提示</strong>
                <span>发送者标识可能包含平台用户 ID 或电话号码形式的标识。关闭开关不会删除已经写入会话历史的信息。</span>
                <strong>使用示例</strong>
                <span>{example}</span>
              </span>
            </span>
          </span>
          <div className="ma-weixin-context__text-actions">
            <button type="button" disabled={disabled} onClick={() => onChange('guidance', example)}>
              填入示例
            </button>
            <button type="button" disabled={disabled} onClick={() => onChange('guidance', '')}>
              清空
            </button>
          </div>
        </div>
        <textarea
          id={guidanceId}
          value={scope.guidance}
          placeholder={example}
          rows={4}
          disabled={disabled}
          data-context-kind={kind}
          maxLength={CONTEXT_ENHANCEMENT_GUIDANCE_MAX_LENGTH}
          aria-describedby={guidanceHelpId}
          onChange={(event) => onChange('guidance', event.target.value)}
        />
      </div>
    </fieldset>
  );
}

interface ContextDialogProps {
  id: string;
  config: WeixinContextEnhancementConfig;
  groupSupported: boolean;
  disabled: boolean;
  onSave: (config: WeixinContextEnhancementConfig) => Promise<void>;
  onClose: () => void;
  returnFocusRef: React.RefObject<HTMLButtonElement | null>;
}

function ContextEnhancementDialog({
  id,
  config,
  groupSupported,
  disabled,
  onSave,
  onClose,
  returnFocusRef,
}: ContextDialogProps) {
  // 已挂载的弹窗独占草稿，状态刷新不得覆盖未保存的编辑。
  const [draft, setDraft] = useState<WeixinContextEnhancementConfig>(() => {
    const normalized = normalizeContextEnhancementConfig(config);
    return {
      ...normalized,
      ...(!groupSupported ? { group: { ...normalized.group, enabled: false } } : {}),
    };
  });
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [activeScope, setActiveScope] = useState<'direct' | 'group'>('direct');
  const savingRef = useRef(false);
  const dialogRef = useRef<HTMLElement | null>(null);
  const mountedRef = useRef(true);
  const groupTabRef = useRef<HTMLButtonElement | null>(null);
  const directTabRef = useRef<HTMLButtonElement | null>(null);
  const titleId = useId();
  const descriptionId = useId();
  const scopeIdPrefix = useId();
  const busy = disabled || saving;
  const scopeKinds: readonly ('direct' | 'group')[] = ['direct', 'group'];

  useEffect(() => {
    mountedRef.current = true;
    dialogRef.current?.focus?.();
    const keepFocus = (event: FocusEvent) => {
      if (dialogRef.current && !dialogRef.current.contains(event.target as Node)) {
        dialogRef.current.focus();
      }
    };
    document.addEventListener('focusin', keepFocus);
    return () => {
      mountedRef.current = false;
      document.removeEventListener('focusin', keepFocus);
      queueMicrotask(() => returnFocusRef.current?.focus?.());
    };
  }, [returnFocusRef]);

  const changeScope = (kind: 'direct' | 'group', key: 'enabled' | 'fields' | 'guidance', value: boolean | string[] | string) => {
    if (busy || savingRef.current) {
      return;
    }
    setDraft((current) => ({
      ...current,
      [kind]: { ...current[kind], [key]: value } as WeixinContextEnhancementScope,
    }));
    setError(null);
  };

  const cancel = () => {
    if (!savingRef.current) {
      onClose();
    }
  };

  const activateScope = (kind: 'direct' | 'group', focus = false) => {
    if (busy || !scopeKinds.includes(kind)) {
      return;
    }
    setActiveScope(kind);
    if (focus) {
      (kind === 'group' ? groupTabRef : directTabRef).current?.focus?.();
    }
  };

  const handleTabKeyDown = (event: React.KeyboardEvent<HTMLButtonElement>, kind: 'direct' | 'group') => {
    let next: 'direct' | 'group' | undefined;
    if (event.key === 'Home') {
      next = scopeKinds[0];
    } else if (event.key === 'End') {
      next = scopeKinds[scopeKinds.length - 1];
    } else if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      const offset = event.key === 'ArrowRight' ? 1 : -1;
      next = scopeKinds[(scopeKinds.indexOf(kind) + offset + scopeKinds.length) % scopeKinds.length];
    }
    if (!next) {
      return;
    }
    event.preventDefault();
    activateScope(next, true);
  };

  const save = async () => {
    if (busy || savingRef.current) {
      return;
    }
    savingRef.current = true;
    setSaving(true);
    setError(null);
    dialogRef.current?.focus?.();
    try {
      const next = validateContextEnhancementConfig(draft);
      await onSave(next);
      if (mountedRef.current) {
        onClose();
      }
    } catch (cause) {
      if (mountedRef.current) {
        setError(cause instanceof Error ? cause.message : '上下文增强保存失败，请重试。');
      }
    } finally {
      savingRef.current = false;
      if (mountedRef.current) {
        setSaving(false);
      }
    }
  };

  const content = (
    <div
      className="ma-weixin-context__backdrop"
      onMouseDown={(event) => {
        if (event.target === event.currentTarget) {
          cancel();
        }
      }}
    >
      <section
        id={id}
        ref={dialogRef}
        className="ma-weixin-context__dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        aria-describedby={descriptionId}
        aria-busy={saving}
        tabIndex={-1}
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault();
            event.stopPropagation();
            cancel();
          }
          if (event.key !== 'Tab') {
            return;
          }
          const controls = dialogRef.current?.querySelectorAll<HTMLElement>(
            'button:not(:disabled), input:not(:disabled), textarea:not(:disabled)',
          );
          if (!controls?.length) {
            event.preventDefault();
            dialogRef.current?.focus?.();
            return;
          }
          const first = controls[0];
          const last = controls[controls.length - 1];
          const active = document.activeElement;
          if (event.shiftKey && (active === first || active === dialogRef.current)) {
            event.preventDefault();
            last?.focus();
          } else if (!event.shiftKey && (active === last || active === dialogRef.current)) {
            event.preventDefault();
            first?.focus();
          }
        }}
      >
        <header className="ma-weixin-context__header">
          <div className="ma-weixin-context__header-title">
            <h3 id={titleId}>上下文增强</h3>
            <span className="ma-weixin-context__help">
              <button
                type="button"
                className="ma-weixin-context__help-button"
                disabled={busy}
                aria-label="查看上下文增强说明"
                aria-describedby={descriptionId}
              >
                <span aria-hidden="true">?</span>
              </button>
              <span id={descriptionId} className="ma-weixin-context__tooltip" role="tooltip">
                选择在哪些会话中启用、提供哪些来源字段，以及如何使用这些信息。仅使用已有消息元数据，不查询平台 API。
              </span>
            </span>
          </div>
          <button
            type="button"
            className="ma-weixin-context__close"
            aria-label="关闭弹窗"
            disabled={saving}
            onClick={cancel}
          >
            <ContextIcon kind="close" />
          </button>
        </header>
        <div className="ma-weixin-context__tabs" role="tablist" aria-label="上下文增强范围">
          {scopeKinds.map((kind) => {
            const selected = activeScope === kind;
            return (
              <button
                key={kind}
                id={`${scopeIdPrefix}-${kind}-tab`}
                ref={kind === 'group' ? groupTabRef : directTabRef}
                type="button"
                role="tab"
                className="ma-weixin-context__tab"
                data-context-kind={kind}
                aria-selected={selected}
                aria-controls={`${scopeIdPrefix}-${kind}-panel`}
                tabIndex={selected ? 0 : -1}
                disabled={busy}
                onClick={() => activateScope(kind)}
                onKeyDown={(event) => handleTabKeyDown(event, kind)}
              >
                {SCOPE_COPY[kind].title}
              </button>
            );
          })}
        </div>
        {scopeKinds.map((kind) => (
          <div
            key={kind}
            id={`${scopeIdPrefix}-${kind}-panel`}
            className="ma-weixin-context__tab-panel"
            role="tabpanel"
            data-context-kind={kind}
            aria-labelledby={`${scopeIdPrefix}-${kind}-tab`}
            hidden={activeScope !== kind}
          >
            <ContextEnhancementScopeEditor
              kind={kind}
              scope={draft[kind]}
              example={kind === 'group' ? CONTEXT_GROUP_GUIDANCE_EXAMPLE : CONTEXT_DIRECT_GUIDANCE_EXAMPLE}
              supported={kind === 'group' ? groupSupported : true}
              busy={busy}
              idPrefix={scopeIdPrefix}
              onChange={(key, value) => changeScope(kind, key, value)}
            />
          </div>
        ))}
        {error && (
          <p className="ma-weixin-context__error" role="alert">
            {error}
          </p>
        )}
        <footer className="ma-weixin-context__footer">
          <button type="button" disabled={saving} onClick={cancel}>
            取消
          </button>
          <button
            type="button"
            className="ma-weixin-btn ma-weixin-btn--primary"
            disabled={busy}
            onClick={() => void save()}
          >
            {saving ? '保存中…' : '保存'}
          </button>
        </footer>
      </section>
    </div>
  );

  return document.body ? createPortal(content, document.body) : content;
}

export interface WeixinContextEnhancementEditorProps {
  config: WeixinContextEnhancementConfig;
  groupSupported?: boolean;
  disabled?: boolean;
  onSave: (config: WeixinContextEnhancementConfig) => Promise<void>;
}
/** 上下文增强入口按钮与弹窗；标签按已保存配置计算。 */
export function WeixinContextEnhancementEditor({
  config,
  groupSupported = true,
  disabled = false,
  onSave,
}: WeixinContextEnhancementEditorProps) {
  const [open, setOpen] = useState(false);
  const entryRef = useRef<HTMLButtonElement | null>(null);
  const dialogId = useId();
  const statusId = useId();
  const saved = normalizeContextEnhancementConfig(config);
  const label = contextEnhancementLabel(groupSupported ? saved : { ...saved, group: { ...saved.group, enabled: false } });

  return (
    <>
      <button
        type="button"
        ref={entryRef}
        className="ma-weixin-context__entry"
        disabled={disabled}
        aria-label="上下文增强"
        aria-describedby={statusId}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? dialogId : undefined}
        onClick={() => setOpen(true)}
      >
        <ContextIcon />
        <span className="ma-weixin-context__entry-label">上下文增强</span>
        <span id={statusId} className="ma-weixin-context__status" data-active={label !== '未开启'} aria-live="polite">
          {label}
        </span>
        <ContextIcon kind="chevron" />
      </button>
      {open && (
        <ContextEnhancementDialog
          id={dialogId}
          config={config}
          groupSupported={groupSupported}
          disabled={disabled}
          onSave={onSave}
          onClose={() => setOpen(false)}
          returnFocusRef={entryRef}
        />
      )}
    </>
  );
}

export interface WeixinAccountSettingsProps {
  children: ReactNode;
}

/** 账号设置区的通用排版容器。 */
export function WeixinAccountSettings({ children }: WeixinAccountSettingsProps) {
  return <div className="ma-weixin-settings">{children}</div>;
}

export { EMPTY_MODEL_CATALOG };
