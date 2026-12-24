/**
 * 微信账号卡片：折叠设置区、状态与连接反馈、移除确认。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
 * plugin-src/client/channels/weixin/index.js AccountCard、channels/shared/collapsible-account.js
 * 与 channel-card-meta.js、bot-settings-tabs.js、bot-general-settings.js 的微信分支。
 */
import { createContext, useContext, useId, useState, type ReactNode } from 'react';
import type {
  WeixinAccessPolicy,
  WeixinAgentPresetCatalog,
  WeixinBotSnapshot,
  WeixinBusyMessageMode,
  WeixinContextEnhancementConfig,
  WeixinModelCatalog,
  WeixinModelSelection,
  WeixinVisibleError,
} from '../../api/weixin';
import { WeixinAccessPolicyEditor } from './WeixinAccessPolicy';
import { WeixinBotName } from './WeixinBotName';
import { WeixinDiagnostic } from './WeixinDiagnostic';
import {
  WeixinAgentPresetEditor,
  WeixinContextEnhancementEditor,
  WeixinModelEditor,
  WeixinWorkspaceEditor,
} from './WeixinEditors';
import { WeixinLogo } from './WeixinLogo';

type AccountBusy = 'reconnect' | 'workspace' | 'alias' | 'model' | 'preset' | 'context-enhancement' | 'access-policy' | 'message-mode' | 'delete';

interface SectionContextValue {
  open: boolean;
  toggle: () => void;
  contentId: string;
}

const AccountSectionContext = createContext<SectionContextValue | null>(null);

function SettingsGlyph() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.7 1.7 0 0 0 .34 1.88l.06.06-2.83 2.83-.06-.06a1.7 1.7 0 0 0-1.88-.34 1.7 1.7 0 0 0-1.03 1.55V21h-4v-.08A1.7 1.7 0 0 0 8.97 19.4a1.7 1.7 0 0 0-1.88.34l-.06.06-2.83-2.83.06-.06A1.7 1.7 0 0 0 4.6 15a1.7 1.7 0 0 0-1.52-1.03H3v-4h.08A1.7 1.7 0 0 0 4.6 8.97a1.7 1.7 0 0 0-.34-1.88l-.06-.06L7.03 4.2l.06.06a1.7 1.7 0 0 0 1.88.34A1.7 1.7 0 0 0 10 3.08V3h4v.08a1.7 1.7 0 0 0 1.03 1.52 1.7 1.7 0 0 0 1.88-.34l.06-.06 2.83 2.83-.06.06a1.7 1.7 0 0 0-.34 1.88A1.7 1.7 0 0 0 20.92 10H21v4h-.08A1.7 1.7 0 0 0 19.4 15Z" />
    </svg>
  );
}

function AccountSettingsToggle() {
  const section = useContext(AccountSectionContext);
  if (!section) {
    return null;
  }
  const { open, toggle, contentId } = section;
  return (
    <button
      type="button"
      className="ma-weixin-account__settings-toggle"
      aria-label={open ? '收起该账号的设置' : '展开该账号的设置'}
      aria-expanded={open}
      aria-controls={contentId}
      onClick={(event) => {
        event.stopPropagation();
        toggle();
      }}
    >
      <SettingsGlyph />
      <span>账号设置</span>
      <svg className="ma-weixin-account__chevron" viewBox="0 0 12 16" width="12" height="16" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <path d="M2 6 6 10 10 6" />
      </svg>
    </button>
  );
}

interface CollapsibleSectionProps {
  id: string;
  header: ReactNode;
  children: ReactNode;
}

function CollapsibleAccountSection({ id, header, children }: CollapsibleSectionProps) {
  const [open, setOpen] = useState(false);
  const contentId = `${id}-content`;
  const toggle = () => setOpen((value) => !value);
  return (
    <AccountSectionContext.Provider value={{ open, toggle, contentId }}>
      <div className="ma-weixin-account__collapsible" data-open={open}>
        <div
          className="ma-weixin-account__head"
          role="button"
          tabIndex={0}
          aria-expanded={open}
          aria-controls={contentId}
          onClick={toggle}
          onKeyDown={(event) => {
            if (event.key === 'Enter' || event.key === ' ') {
              event.preventDefault();
              toggle();
            }
          }}
        >
          {header}
        </div>
        <div id={contentId} className="ma-weixin-account__body" role="region" hidden={!open}>
          {open && <div className="ma-weixin-account__body-inner">{children}</div>}
        </div>
      </div>
    </AccountSectionContext.Provider>
  );
}

const INTL_LOCALES: Readonly<Record<string, string>> = { zh: 'zh-CN', en: 'en-US', ru: 'ru-RU' };

function messageErrorTime(value: number): string | null {
  try {
    return new Intl.DateTimeFormat(INTL_LOCALES.zh ?? 'en-US', {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
    }).format(new Date(value));
  } catch {
    return null;
  }
}

function checkedTime(timestamp: number | null): string {
  if (!timestamp) {
    return '尚未检查';
  }
  try {
    return new Intl.DateTimeFormat('zh-CN', {
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
    }).format(new Date(timestamp));
  } catch {
    return '刚刚';
  }
}

function LastMessageErrorSummary({ error }: { error: NonNullable<WeixinBotSnapshot['lastMessageError']> }) {
  const occurredAt = messageErrorTime(error.at);
  return (
    <div className="ma-weixin-account__summary" role="status">
      <strong>最近一条消息处理失败</strong>
      {'：'}
      <span>{error.message}</span>
      {error.details && <WeixinDiagnostic error={error} showMessage={false} />}
      {'（'}
      <span>错误码</span>
      {` ${error.code} · `}
      <span>参考号</span>
      {` ${error.referenceId}`}
      {occurredAt && (
        <>
          {' · '}
          <time dateTime={new Date(error.at).toISOString()}>{occurredAt}</time>
        </>
      )}
      {'）'}
    </div>
  );
}

function BotGeneralSettings({
  mode,
  disabled,
  onChange,
}: {
  mode: WeixinBusyMessageMode;
  disabled: boolean;
  onChange: (mode: WeixinBusyMessageMode) => void;
}) {
  const modeId = useId();
  return (
    <section className="ma-weixin-general" aria-label="机器人通用设置">
      <div className="ma-weixin-general__row">
        <div className="ma-weixin-general__text">
          <label className="ma-weixin-general__title" htmlFor={modeId}>
            消息处理方式
          </label>
          <p className="ma-weixin-general__help" id={`${modeId}-description`}>
            {mode === 'queue' ? '当前任务结束后处理新消息' : '将新消息补充到当前任务'}
          </p>
        </div>
        <div className="ma-weixin-general__control">
          <select
            id={modeId}
            value={mode}
            disabled={disabled}
            aria-label="消息处理方式"
            aria-describedby={`${modeId}-description`}
            onChange={(event) => onChange(event.target.value === 'steer' ? 'steer' : 'queue')}
          >
            <option value="queue">排队</option>
            <option value="steer">插话</option>
          </select>
        </div>
      </div>
    </section>
  );
}

export interface WeixinAccountCardProps {
  account: WeixinBotSnapshot;
  busy: AccountBusy | undefined;
  feedback: string | WeixinVisibleError | undefined;
  removing: boolean;
  agentPresetCatalog: WeixinAgentPresetCatalog;
  modelCatalog: WeixinModelCatalog;
  onReconnect: () => void;
  onWorkspaceSave: (workspace: string) => Promise<void>;
  onAliasSave: (alias: string) => Promise<void>;
  onModelSave: (model: WeixinModelSelection | null) => Promise<void>;
  onAgentPresetSave: (agentPreset: string) => Promise<void>;
  onContextEnhancementSave: (config: WeixinContextEnhancementConfig) => Promise<void>;
  onAccessPolicySave: (policy: WeixinAccessPolicy) => Promise<void>;
  onBusyMessageModeSave: (mode: WeixinBusyMessageMode) => Promise<void>;
  onRequestRemove: () => void;
  onConfirmRemove: () => void;
  onCancelRemove: () => void;
}

/**
 * 单个微信账号卡片。状态栏与折叠头共用同一行：头部点击折叠设置区，
 * 头部内的控件各自阻断冒泡，避免编辑别名时误折叠。
 */
export function WeixinAccountCard({
  account,
  busy,
  feedback,
  removing,
  agentPresetCatalog,
  modelCatalog,
  onReconnect,
  onWorkspaceSave,
  onAliasSave,
  onModelSave,
  onAgentPresetSave,
  onContextEnhancementSave,
  onAccessPolicySave,
  onBusyMessageModeSave,
  onRequestRemove,
  onConfirmRemove,
  onCancelRemove,
}: WeixinAccountCardProps) {
  const state = busy === 'reconnect' ? 'connecting' : account.state;
  const tone = account.connected ? 'ok' : state === 'error' ? 'err' : 'warn';
  const stateLabel = account.connected ? '运行正常' : state === 'connecting' ? '正在连接' : '连接未就绪';
  const summary = account.error?.message ?? (account.connected ? null : account.health.summary);
  const settingsDisabled = Boolean(busy);
  const sectionId = `ma-weixin-settings-${account.botId.replace(/[^a-zA-Z0-9_-]/g, '-')}`;

  return (
    <article className="ma-weixin-account" data-bot-id={account.botId}>
      <CollapsibleAccountSection
        id={sectionId}
        header={(
          <div className="ma-weixin-account__top">
            <div className="ma-weixin-account__identity">
              <div className="ma-weixin-account__avatar" aria-hidden="true">
                <WeixinLogo size={27} />
              </div>
              <div className="ma-weixin-account__name">
                <WeixinBotName bot={account.bot} disabled={settingsDisabled} onSave={onAliasSave} />
                <p>{account.bot.accountIdMasked}</p>
              </div>
            </div>
            <div
              className="ma-weixin-account__tools"
              onClick={(event) => event.stopPropagation()}
              onKeyDown={(event) => {
                if (event.key === 'Enter' || event.key === ' ') {
                  event.stopPropagation();
                }
              }}
            >
              <div className="ma-weixin-account__health">
                <span className="ma-weixin-account__dot" data-tone={tone} aria-hidden="true" />
                <span>{stateLabel}</span>
              </div>
              <div className="ma-weixin-account__checked">
                <span>最近检查</span>
                <span>{checkedTime(account.health.lastCheckedAt)}</span>
              </div>
              <AccountSettingsToggle />
            </div>
          </div>
        )}
      >
        <div className="ma-weixin-account__panel">
          <WeixinWorkspaceEditor workspace={account.workspace} disabled={settingsDisabled} onSave={onWorkspaceSave} />
          <WeixinModelEditor
            model={account.model}
            catalog={modelCatalog}
            disabled={settingsDisabled}
            onSave={onModelSave}
          />
          <WeixinAgentPresetEditor
            agentPreset={account.agentPreset}
            catalog={agentPresetCatalog}
            disabled={settingsDisabled}
            onSave={onAgentPresetSave}
          />
          <WeixinContextEnhancementEditor
            config={account.contextEnhancement}
            groupSupported={false}
            disabled={settingsDisabled}
            onSave={onContextEnhancementSave}
          />
          <BotGeneralSettings
            mode={account.busyMessageMode}
            disabled={settingsDisabled}
            onChange={(mode) => void onBusyMessageModeSave(mode)}
          />
          <WeixinAccessPolicyEditor
            accessPolicy={account.accessPolicy}
            botId={account.botId}
            disabled={settingsDisabled}
            onSave={onAccessPolicySave}
          />
        </div>
        <div className="ma-weixin-account__footer">
          <div className="ma-weixin-account__actions">
            <button type="button" className="ma-weixin-btn" onClick={onReconnect} disabled={Boolean(busy)}>
              {busy === 'reconnect' ? '检查中…' : account.connected ? '检查连接' : '重试连接'}
            </button>
            <button
              type="button"
              className="ma-weixin-btn ma-weixin-btn--danger"
              onClick={onRequestRemove}
              disabled={Boolean(busy)}
            >
              移除接入
            </button>
          </div>
          {account.error ? (
            <WeixinDiagnostic error={account.error} />
          ) : summary ? (
            <div className="ma-weixin-account__summary">{summary}</div>
          ) : null}
          {account.lastMessageError && <LastMessageErrorSummary error={account.lastMessageError} />}
          {feedback ? (
            <div className="ma-weixin-account__summary" role="status" aria-live="polite">
              {typeof feedback === 'string' ? feedback : <WeixinDiagnostic error={feedback} />}
            </div>
          ) : null}
        </div>
      </CollapsibleAccountSection>
      {removing && (
        <div className="ma-weixin-account__confirm" role="alertdialog" aria-label="移除微信账号确认">
          <strong>从此 MyAgent 移除这个微信账号？</strong>
          <p>这会停止消息连接，并删除本机保存的登录凭据、账号配置和会话映射。其他微信账号不受影响。</p>
          <div className="ma-weixin-account__confirm-actions">
            <button type="button" className="ma-weixin-btn" onClick={onCancelRemove} disabled={busy === 'delete'}>
              保留账号
            </button>
            <button
              type="button"
              className="ma-weixin-btn ma-weixin-btn--danger"
              onClick={onConfirmRemove}
              disabled={busy === 'delete'}
            >
              {busy === 'delete' ? '正在移除…' : '确认移除'}
            </button>
          </div>
        </div>
      )}
    </article>
  );
}
