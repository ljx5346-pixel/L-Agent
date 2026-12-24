/**
 * 账号访问策略编辑：私聊与群聊两个场景的模式、默认命令权限与用户条目。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/access-policy-settings.js
 * 中微信渠道分支（不含群聊）。
 */
import { useEffect, useId, useState } from 'react';
import {
  cloneAccessPolicy,
  cloneAccessPolicyScope,
  defaultAccessPolicy,
  normalizeAccessPolicy,
  validateAccessPolicy,
  type WeixinAccessPolicy,
  type WeixinAccessPolicyScope,
  type WeixinAccessPolicyUser,
} from '../../api/weixin';
import { WeixinDiagnostic } from './WeixinDiagnostic';
import './WeixinAccessPolicy.css';

const WEIXIN_ACCESS_DEFINITION = {
  directUserLabel: '微信用户 ID',
  directPlaceholder: '填写微信用户 ID',
  groupSupported: false,
} as const;

const OWNER_HELP = '已由接入流程确认的所有者可以访问并执行命令，不受本页限制。未识别到所有者身份时，按本页访问设置执行。';

interface ScenePolicyEditorProps {
  scene: 'direct' | 'group';
  title: string;
  policy: WeixinAccessPolicyScope;
  userLabel: string;
  placeholder: string;
  disabled?: boolean;
  unsupported?: boolean;
  onChange: (next: WeixinAccessPolicyScope) => void;
}

function ScenePolicyEditor({
  scene,
  title,
  policy,
  userLabel,
  placeholder,
  disabled = false,
  unsupported = false,
  onChange,
}: ScenePolicyEditorProps) {
  const ownerHelpId = useId();
  const emptyAllowlistHelpId = useId();
  const allowlist = policy.mode === 'allowlist';
  const users: WeixinAccessPolicyUser[] = allowlist
    ? policy.allowlist.users
    : policy.open.commandPermissionOverrides;
  const emptyAllowlist = allowlist && users.length === 0;

  const updateUsers = (nextUsers: WeixinAccessPolicyUser[]) => {
    onChange(
      allowlist
        ? { ...policy, allowlist: { ...policy.allowlist, users: nextUsers } }
        : { ...policy, open: { ...policy.open, commandPermissionOverrides: nextUsers } },
    );
  };
  const updateUser = (index: number, patch: Partial<WeixinAccessPolicyUser>) => {
    updateUsers(users.map((user, userIndex) => (userIndex === index ? { ...user, ...patch } : user)));
  };

  return (
    <fieldset className="ma-weixin-access__scene" disabled={disabled} data-scene={scene} aria-label={title}>
      <legend>
        <span className="ma-weixin-access__legend">
          <span>{title}</span>
          <span className="ma-weixin-access__help">
            <button
              type="button"
              className="ma-weixin-access__help-button"
              aria-label={`${title} 查看访问权限说明`}
              aria-describedby={ownerHelpId}
            >
              <span aria-hidden="true">?</span>
            </button>
            <span id={ownerHelpId} className="ma-weixin-access__tooltip" role="tooltip">
              {OWNER_HELP}
            </span>
          </span>
        </span>
      </legend>
      {unsupported ? (
        <div className="ma-weixin-access__unsupported" role="note">
          <strong>当前渠道不支持群聊</strong>
          <p>此区域无需配置，保存私聊设置时会保留现有群聊策略。</p>
        </div>
      ) : (
        <>
          <div className="ma-weixin-access__controls" data-mode={policy.mode}>
            <label className="ma-weixin-field">
              <span>访问模式</span>
              <select
                value={policy.mode}
                aria-label={`${title} 访问模式`}
                onChange={(event) => onChange({ ...policy, mode: event.target.value === 'open' ? 'open' : 'allowlist' })}
              >
                <option value="open">允许所有用户</option>
                <option value="allowlist">仅白名单用户</option>
              </select>
            </label>
            {!allowlist && (
              <label className="ma-weixin-field">
                <span>默认命令权限</span>
                <select
                  value={policy.open.defaultCanExecuteCommands ? 'allow' : 'deny'}
                  aria-label={`${title} 默认命令权限`}
                  onChange={(event) => onChange({
                    ...policy,
                    open: { ...policy.open, defaultCanExecuteCommands: event.target.value === 'allow' },
                  })}
                >
                  <option value="allow">可以执行命令</option>
                  <option value="deny">不可以执行命令</option>
                </select>
              </label>
            )}
          </div>
          <div className="ma-weixin-access__users">
            <div className="ma-weixin-access__users-heading">
              <div className="ma-weixin-access__users-title">
                <strong>{allowlist ? '白名单用户' : '命令权限例外'}</strong>
                {emptyAllowlist && (
                  <span className="ma-weixin-access__help">
                    <button
                      type="button"
                      className="ma-weixin-access__help-button"
                      aria-label={`${title} 查看白名单说明`}
                      aria-describedby={emptyAllowlistHelpId}
                    >
                      <span aria-hidden="true">?</span>
                    </button>
                    <span id={emptyAllowlistHelpId} className="ma-weixin-access__tooltip" role="tooltip">
                      当前没有白名单用户，保存后普通用户将无法使用机器人。
                    </span>
                  </span>
                )}
              </div>
              <button
                type="button"
                className="ma-weixin-btn ma-weixin-access__add"
                aria-label={`${title} 新增用户`}
                title="新增用户"
                onClick={() => updateUsers([
                  ...users,
                  {
                    id: '',
                    canExecuteCommands: allowlist ? false : !policy.open.defaultCanExecuteCommands,
                  },
                ])}
              >
                <span aria-hidden="true">+</span>
              </button>
            </div>
            {users.length === 0 ? (
              <div className="ma-weixin-access__empty">尚未添加用户</div>
            ) : (
              <ul className="ma-weixin-access__user-list">
                {users.map((user, index) => (
                  <li key={`${scene}-${policy.mode}-${index}`} className="ma-weixin-access__user-row">
                    <label className="ma-weixin-field ma-weixin-access__user-id">
                      <span>{userLabel}</span>
                      <input
                        value={user.id}
                        maxLength={256}
                        required
                        autoCapitalize="none"
                        autoCorrect="off"
                        spellCheck={false}
                        placeholder={placeholder}
                        aria-label={`${title} ${userLabel} ${index + 1}`}
                        onChange={(event) => updateUser(index, { id: event.target.value })}
                      />
                    </label>
                    <label className="ma-weixin-field ma-weixin-access__user-command">
                      <span>命令权限</span>
                      <select
                        value={user.canExecuteCommands ? 'allow' : 'deny'}
                        aria-label={`${title} 用户 ${index + 1} 命令权限`}
                        onChange={(event) => updateUser(index, { canExecuteCommands: event.target.value === 'allow' })}
                      >
                        <option value="allow">可以执行命令</option>
                        <option value="deny">不可以执行命令</option>
                      </select>
                    </label>
                    <button
                      type="button"
                      className="ma-weixin-btn ma-weixin-btn--danger ma-weixin-access__delete"
                      aria-label={`${title} 删除 用户 ${index + 1}`}
                      onClick={() => updateUsers(users.filter((_, userIndex) => userIndex !== index))}
                    >
                      删除
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </div>
        </>
      )}
    </fieldset>
  );
}

export interface WeixinAccessPolicyEditorProps {
  /** 宿主下发的访问策略；null 表示策略损坏不可用，undefined 表示尚未下发。 */
  accessPolicy: WeixinAccessPolicy | null | undefined;
  botId: string;
  disabled?: boolean;
  onSave: (policy: WeixinAccessPolicy) => Promise<void>;
}

/**
 * 访问策略保存区：策略未就绪时禁止保存并提示刷新；
 * 保存失败按服务端返回的错误正文呈现，不使用前端校验替代服务端判定。
 */
export function WeixinAccessPolicyEditor({
  accessPolicy,
  botId,
  disabled = false,
  onSave,
}: WeixinAccessPolicyEditorProps) {
  const initialPolicy = normalizeAccessPolicy(accessPolicy);
  const initialKey = JSON.stringify(initialPolicy);
  const [draft, setDraft] = useState<WeixinAccessPolicy>(() => cloneAccessPolicy(initialPolicy ?? defaultAccessPolicy()));
  const [saving, setSaving] = useState(false);
  const [feedback, setFeedback] = useState<{ tone: 'success' | 'error'; message: string } | null>(null);
  const [failure, setFailure] = useState<unknown>(null);

  useEffect(() => {
    const next = normalizeAccessPolicy(accessPolicy);
    setDraft(cloneAccessPolicy(next ?? defaultAccessPolicy()));
  }, [botId, accessPolicy, initialKey]);

  useEffect(() => {
    setFeedback(null);
    setFailure(null);
  }, [botId]);

  const save = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (saving || disabled || !initialPolicy) {
      return;
    }
    setFeedback(null);
    setFailure(null);
    setSaving(true);
    try {
      const policy = validateAccessPolicy(draft);
      await onSave(policy);
      setDraft(cloneAccessPolicy(policy));
      setFeedback({ tone: 'success', message: '访问设置已保存。' });
    } catch (cause) {
      setFailure(cause);
      setFeedback({
        tone: 'error',
        message: cause instanceof Error && cause.message ? cause.message : '访问设置保存失败，请稍后重试。',
      });
    } finally {
      setSaving(false);
    }
  };

  return (
    <form className="ma-weixin-access" onSubmit={(event) => void save(event)}>
      {!initialPolicy && (
        <div className="ma-weixin-access__state" role="alert">
          访问策略尚未就绪，请返回机器人列表刷新后重试。
        </div>
      )}
      <ScenePolicyEditor
        scene="direct"
        title="私聊"
        policy={draft.direct}
        userLabel={WEIXIN_ACCESS_DEFINITION.directUserLabel}
        placeholder={WEIXIN_ACCESS_DEFINITION.directPlaceholder}
        disabled={saving || disabled}
        onChange={(direct) => {
          setDraft((current) => ({ ...current, direct: cloneAccessPolicyScope(direct) }));
          setFeedback(null);
          setFailure(null);
        }}
      />
      <ScenePolicyEditor
        scene="group"
        title="群聊"
        policy={draft.group}
        userLabel={WEIXIN_ACCESS_DEFINITION.directUserLabel}
        placeholder={WEIXIN_ACCESS_DEFINITION.directPlaceholder}
        disabled={saving || disabled || !WEIXIN_ACCESS_DEFINITION.groupSupported}
        unsupported={!WEIXIN_ACCESS_DEFINITION.groupSupported}
        onChange={(group) => {
          setDraft((current) => ({ ...current, group: cloneAccessPolicyScope(group) }));
          setFeedback(null);
          setFailure(null);
        }}
      />
      {feedback && (
        <p
          className="ma-weixin-access__feedback"
          data-tone={feedback.tone}
          role={feedback.tone === 'error' ? 'alert' : 'status'}
          aria-live="polite"
        >
          {feedback.message}
        </p>
      )}
      {failure !== null && <WeixinDiagnostic error={failure} showMessage={false} />}
      <div className="ma-weixin-access__actions">
        <button
          type="submit"
          className="ma-weixin-btn ma-weixin-btn--primary"
          disabled={saving || disabled || !initialPolicy}
        >
          {saving ? '正在保存…' : '保存访问设置'}
        </button>
      </div>
    </form>
  );
}
