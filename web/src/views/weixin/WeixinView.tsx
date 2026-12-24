/**
 * 微信渠道接入与账号管理视图。
 *
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/channels/weixin/index.js
 * 的 WeixinSettingsTab，覆盖状态读取与静默刷新、扫码绑定各阶段轮询、配对码提交、账号设置保存、
 * 连接检查、移除确认与操作提示。布局按设计稿 d-cf7fbad4a4de729c 定稿，业务以原版为准。
 */
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  EMPTY_AGENT_PRESET_CATALOG,
  EMPTY_MODEL_CATALOG,
  mergeWeixinProvisioningSnapshot,
  presentError,
  weixinBotDelete,
  weixinBotReconnect,
  weixinBotSetAccessPolicy,
  weixinBotSetAgentPreset,
  weixinBotSetAlias,
  weixinBotSetContextEnhancement,
  weixinBotSetBusyMessageMode,
  weixinBotSetModel,
  weixinBotSetWorkspace,
  weixinProvisionBegin,
  weixinProvisionCancel,
  weixinProvisionPoll,
  weixinProvisionVerify,
  weixinStatus,
  type WeixinAccessPolicy,
  type WeixinAgentPresetCatalog,
  type WeixinBotSnapshot,
  type WeixinBusyMessageMode,
  type WeixinContextEnhancementConfig,
  type WeixinModelCatalog,
  type WeixinModelSelection,
  type WeixinProvisionState,
  type WeixinVisibleError,
} from '../../api/weixin';
import { WeixinAccountCard } from './WeixinAccountCard';
import { WeixinDiagnostic } from './WeixinDiagnostic';
import {
  WeixinEmptyView,
  WeixinLoadingView,
  WeixinProgressPanel,
  WeixinProvisionError,
  WeixinQrPanel,
  WeixinVerificationPanel,
} from './WeixinProvisionPanels';
import { createPollScheduler, useAnimationFrameScheduler } from './schedulers';
import { useWorkspaceSnapshotFence } from './workspaceFence';
import './WeixinView.css';

type AccountBusy =
  | 'reconnect' | 'workspace' | 'alias' | 'model' | 'preset'
  | 'context-enhancement' | 'access-policy' | 'message-mode' | 'delete';

interface StatusModel {
  phase: 'loading' | 'ready' | 'error';
  bots: WeixinBotSnapshot[];
  totals: { configured: number; connected: number };
  revision: number;
  error: WeixinVisibleError | null;
  agentPresetCatalog: WeixinAgentPresetCatalog;
  modelCatalog: WeixinModelCatalog;
}

const INITIAL_MODEL: StatusModel = {
  phase: 'loading',
  bots: [],
  totals: { configured: 0, connected: 0 },
  revision: 0,
  error: null,
  agentPresetCatalog: EMPTY_AGENT_PRESET_CATALOG,
  modelCatalog: EMPTY_MODEL_CATALOG,
};

/** 静默刷新间隔：状态就绪后每 15 秒拉一次全量快照。 */
const STATUS_POLL_INTERVAL_MS = 15_000;

function isAbort(cause: unknown): boolean {
  return cause instanceof Error && cause.name === 'AbortError';
}

export function WeixinView() {
  const [model, setModel] = useState<StatusModel>(INITIAL_MODEL);
  const [provision, setProvision] = useState<WeixinProvisionState | null>(null);
  const [busy, setBusy] = useState(false);
  const [busyByBot, setBusyByBot] = useState<Record<string, AccountBusy>>({});
  const [feedbackByBot, setFeedbackByBot] = useState<Record<string, string | WeixinVisibleError>>({});
  const [removeTarget, setRemoveTarget] = useState<string | null>(null);
  const [notice, setNotice] = useState('');
  const [operationWarnings, setOperationWarnings] = useState<WeixinVisibleError[]>([]);
  const [now, setNow] = useState(() => Date.now());

  const addButtonRef = useRef<HTMLButtonElement | null>(null);
  const mountedRef = useRef(true);
  const workspaceFence = useWorkspaceSnapshotFence();
  const scheduleAnimationFrame = useAnimationFrameScheduler();

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const announce = useCallback((value: string) => {
    setNotice('');
    scheduleAnimationFrame(() => {
      if (value) {
        setNotice(value);
      }
    }, 'announcement');
  }, [scheduleAnimationFrame]);

  const loadStatus = useCallback(async (options: {
    signal?: AbortSignal;
    silent?: boolean;
    restoreProvisioning?: boolean;
  } = {}) => {
    const { signal, silent = false, restoreProvisioning = false } = options;
    const workspaceVersion = workspaceFence.beginStatus();
    if (workspaceVersion === null || !mountedRef.current) {
      return undefined;
    }
    if (!silent) {
      setModel((current) => ({ ...current, phase: 'loading', error: null }));
    }
    try {
      const snapshot = await weixinStatus(signal);
      if (signal?.aborted || !mountedRef.current || !workspaceFence.canCommitStatus(workspaceVersion)) {
        return undefined;
      }
      setModel({
        phase: 'ready',
        bots: snapshot.bots,
        totals: snapshot.totals,
        revision: snapshot.revision,
        error: null,
        agentPresetCatalog: snapshot.agentPresetCatalog,
        modelCatalog: snapshot.modelCatalog,
      });
      if (snapshot.provisioning) {
        setProvision((current) => mergeWeixinProvisioningSnapshot(
          current,
          snapshot.provisioning,
          { restoreProvisioning },
        ));
      }
      return snapshot;
    } catch (cause) {
      if (signal?.aborted || isAbort(cause) || !mountedRef.current
        || !workspaceFence.canCommitStatus(workspaceVersion)) {
        return undefined;
      }
      setModel((current) => ({
        ...current,
        phase: silent && current.phase === 'ready' ? 'ready' : 'error',
        error: presentError(cause),
      }));
      return undefined;
    }
  }, [workspaceFence]);

  useEffect(() => {
    const controller = new AbortController();
    void loadStatus({ signal: controller.signal, restoreProvisioning: true });
    return () => controller.abort();
  }, [loadStatus]);

  useEffect(() => {
    if (model.phase !== 'ready') {
      return undefined;
    }
    const controller = new AbortController();
    let running = false;
    const timer = window.setInterval(() => {
      if (running) {
        return;
      }
      running = true;
      void loadStatus({ signal: controller.signal, silent: true, restoreProvisioning: false })
        .finally(() => {
          running = false;
        });
    }, STATUS_POLL_INTERVAL_MS);
    return () => {
      controller.abort();
      window.clearInterval(timer);
    };
  }, [loadStatus, model.phase]);

  const provisionStatus = provision?.status;
  const provisionAttemptId = provision?.attemptId;

  useEffect(() => {
    if (!provisionStatus || !['pending', 'scanned'].includes(provisionStatus)) {
      return undefined;
    }
    const timer = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(timer);
  }, [provisionAttemptId, provisionStatus]);

  const startProvisioning = useCallback(async (options: { replace?: boolean } = {}) => {
    const { replace = false } = options;
    setBusy(true);
    try {
      if (replace && provision?.attemptId) {
        await weixinProvisionCancel(provision.attemptId);
      }
      setProvision({ status: 'starting' });
      const started = await weixinProvisionBegin();
      setNow(Date.now());
      setProvision({ ...started, durationMs: Math.max(1, started.expiresAt - Date.now()) });
      announce('微信二维码已生成，请使用手机微信扫描。');
    } catch (cause) {
      setProvision({
        status: 'failed',
        error: presentError(cause),
        ...(provision?.attemptId ? { attemptId: provision.attemptId } : {}),
      });
    } finally {
      setBusy(false);
    }
  }, [announce, provision?.attemptId]);

  const cancelProvisioning = useCallback(async () => {
    setBusy(true);
    try {
      if (provision?.attemptId && !['failed', 'expired', 'cancelled'].includes(provision.status)) {
        await weixinProvisionCancel(provision.attemptId);
      }
      setProvision(null);
      announce('已取消微信绑定。');
      scheduleAnimationFrame(() => addButtonRef.current?.focus(), 'focus');
    } catch (cause) {
      setProvision((current) => (current ? { ...current, status: 'failed', error: presentError(cause) } : current));
    } finally {
      setBusy(false);
    }
  }, [announce, provision?.attemptId, provision?.status, scheduleAnimationFrame]);

  const submitVerification = useCallback(async (verifyCode: string) => {
    if (!provision?.attemptId) {
      return;
    }
    setBusy(true);
    try {
      const next = await weixinProvisionVerify(provision.attemptId, verifyCode);
      setProvision((current) => ({ ...current, ...next }));
      announce('配对码已提交，正在等待微信确认。');
    } catch (cause) {
      setProvision((current) => (current ? { ...current, status: 'failed', error: presentError(cause) } : current));
    } finally {
      setBusy(false);
    }
  }, [announce, provision?.attemptId]);

  const provisionPollInterval = provision?.pollIntervalMs;

  useEffect(() => {
    const attemptId = provision?.attemptId;
    if (!attemptId || !provisionStatus || !['pending', 'scanned', 'connecting'].includes(provisionStatus)) {
      return undefined;
    }
    const controller = new AbortController();
    const scheduler = createPollScheduler({
      setTimeoutFn: (callback, delayMs) => window.setTimeout(callback, delayMs),
      clearTimeoutFn: (timer) => window.clearTimeout(timer),
    });
    const poll = async () => {
      try {
        const result = await weixinProvisionPoll(attemptId, controller.signal);
        if (scheduler.disposed) {
          return;
        }
        if (result.status === 'connected') {
          const snapshot = await loadStatus({ signal: controller.signal, silent: true, restoreProvisioning: false });
          if (scheduler.disposed) {
            return;
          }
          const account = snapshot?.bots.find((bot) => bot.botId === result.botId);
          if (!account?.connected) {
            setProvision((current) => (current?.attemptId === attemptId
              ? { ...current, ...result, status: 'connecting' }
              : current));
            scheduler.schedule(poll, result.pollIntervalMs);
            return;
          }
          setProvision(null);
          announce(result.alreadyConnected
            ? '这个微信账号已经绑定并保持在线。'
            : '微信已绑定，可以开始向已绑定的机器人发消息。');
          return;
        }
        setProvision((current) => (current?.attemptId === attemptId
          ? { ...current, ...result, durationMs: current.durationMs }
          : current));
        if (['pending', 'scanned', 'connecting'].includes(result.status)) {
          scheduler.schedule(poll, result.pollIntervalMs);
        }
      } catch (cause) {
        if (scheduler.disposed || isAbort(cause)) {
          return;
        }
        setProvision((current) => (current?.attemptId === attemptId
          ? { ...current, status: 'failed', error: presentError(cause) }
          : current));
      }
    };
    scheduler.schedule(poll, provisionPollInterval ?? 1000);
    return () => {
      scheduler.dispose();
      controller.abort();
    };
  }, [announce, loadStatus, provision?.attemptId, provisionPollInterval, provisionStatus]);

  const setBotBusy = useCallback((botId: string, value: AccountBusy | null) => {
    setBusyByBot((current) => {
      const next = { ...current };
      if (value) {
        next[botId] = value;
      } else {
        delete next[botId];
      }
      return next;
    });
  }, []);

  const setBotFeedback = useCallback((botId: string, value: string | WeixinVisibleError | null) => {
    setFeedbackByBot((current) => {
      const next = { ...current };
      if (value === null) {
        delete next[botId];
      } else {
        next[botId] = value;
      }
      return next;
    });
  }, []);

  const reconnect = useCallback(async (account: WeixinBotSnapshot) => {
    const snapshotVersion = workspaceFence.beginMutation();
    setBotBusy(account.botId, 'reconnect');
    setBotFeedback(account.botId, null);
    try {
      const snapshot = await weixinBotReconnect(account.botId);
      if (mountedRef.current && workspaceFence.canCommitMutation(snapshotVersion)) {
        setModel((current) => ({
          ...current,
          bots: snapshot.bots,
          totals: snapshot.totals,
          revision: snapshot.revision,
          agentPresetCatalog: snapshot.agentPresetCatalog,
          modelCatalog: snapshot.modelCatalog,
        }));
      }
      const refreshed = snapshot.bots.find((bot) => bot.botId === account.botId);
      let feedback: string;
      if (!refreshed?.connected) {
        feedback = '微信仍未连接，插件会继续自动重试。';
      } else if (snapshot.testMessage?.sent) {
        feedback = '微信连接检查完成，测试消息已发送。';
      } else if (snapshot.testMessage?.code === 'test-target-unavailable') {
        feedback = '连接检查完成。机器人尚未收到可用于测试的私聊消息。';
      } else if (snapshot.testMessage) {
        feedback = '微信连接检查完成，但测试消息发送失败。';
      } else {
        feedback = '微信连接检查完成。';
      }
      if (mountedRef.current) {
        setBotFeedback(account.botId, feedback);
      }
      announce(feedback);
    } catch (cause) {
      const feedback = presentError(cause);
      if (mountedRef.current) {
        setBotFeedback(account.botId, feedback);
      }
      announce(feedback.message);
    } finally {
      const shouldRefresh = workspaceFence.endMutation();
      if (shouldRefresh && mountedRef.current) {
        void loadStatus({ silent: true });
      }
      setBotBusy(account.botId, null);
    }
  }, [announce, loadStatus, setBotBusy, setBotFeedback, workspaceFence]);

  const saveBotSetting = useCallback(async (
    account: WeixinBotSnapshot,
    operation: AccountBusy,
    save: () => Promise<Awaited<ReturnType<typeof weixinBotSetWorkspace>>>,
  ) => {
    const snapshotVersion = workspaceFence.beginMutation();
    setBotBusy(account.botId, operation);
    setBotFeedback(account.botId, null);
    try {
      const snapshot = await save();
      if (mountedRef.current && workspaceFence.canCommitMutation(snapshotVersion)) {
        setModel({
          phase: 'ready',
          bots: snapshot.bots,
          totals: snapshot.totals,
          revision: snapshot.revision,
          error: null,
          agentPresetCatalog: snapshot.agentPresetCatalog,
          modelCatalog: snapshot.modelCatalog,
        });
      }
    } catch (cause) {
      if (mountedRef.current) {
        setBotFeedback(account.botId, presentError(cause));
      }
      throw cause;
    } finally {
      const shouldRefresh = workspaceFence.endMutation();
      if (shouldRefresh && mountedRef.current) {
        void loadStatus({ silent: true });
      }
      if (mountedRef.current) {
        setBotBusy(account.botId, null);
      }
    }
  }, [loadStatus, setBotBusy, setBotFeedback, workspaceFence]);

  const remove = useCallback(async (account: WeixinBotSnapshot) => {
    const snapshotVersion = workspaceFence.beginMutation();
    setBotBusy(account.botId, 'delete');
    setOperationWarnings([]);
    setBotFeedback(account.botId, null);
    try {
      const snapshot = await weixinBotDelete(account.botId);
      if (mountedRef.current && workspaceFence.canCommitMutation(snapshotVersion)) {
        setModel((current) => ({
          ...current,
          bots: snapshot.bots,
          totals: snapshot.totals,
          revision: snapshot.revision,
          agentPresetCatalog: snapshot.agentPresetCatalog,
          modelCatalog: snapshot.modelCatalog,
        }));
      }
      setOperationWarnings(snapshot.warnings);
      setRemoveTarget(null);
      announce('微信账号及本机凭据已移除。');
    } catch (cause) {
      const failure = presentError(cause);
      if (mountedRef.current) {
        setBotFeedback(account.botId, failure);
      }
      announce(failure.message);
    } finally {
      const shouldRefresh = workspaceFence.endMutation();
      if (shouldRefresh && mountedRef.current) {
        void loadStatus({ silent: true });
      }
      setBotBusy(account.botId, null);
    }
  }, [announce, loadStatus, setBotBusy, setBotFeedback, workspaceFence]);

  const provisionView = useMemo(() => {
    if (!provision) {
      return null;
    }
    if (provision.status === 'starting') {
      return <WeixinProgressPanel busy={busy} scanned={false} />;
    }
    if (['pending', 'scanned'].includes(provision.status)) {
      return (
        <WeixinQrPanel
          provision={provision}
          now={now}
          busy={busy}
          onRefresh={() => void startProvisioning({ replace: true })}
          onCancel={() => void cancelProvisioning()}
        />
      );
    }
    if (provision.status === 'needs_verification' && provision.attemptId) {
      return (
        <WeixinVerificationPanel
          attemptId={provision.attemptId}
          busy={busy}
          onSubmit={(code) => void submitVerification(code)}
          onCancel={() => void cancelProvisioning()}
        />
      );
    }
    if (provision.status === 'connecting') {
      return <WeixinProgressPanel scanned busy={busy} onCancel={() => void cancelProvisioning()} />;
    }
    if (['failed', 'expired', 'cancelled'].includes(provision.status)) {
      return (
        <WeixinProvisionError
          provision={provision}
          busy={busy}
          onRetry={() => void startProvisioning({ replace: Boolean(provision.attemptId) })}
          onClose={() => void cancelProvisioning()}
        />
      );
    }
    return null;
  }, [busy, cancelProvisioning, now, provision, startProvisioning, submitVerification]);

  const totals = model.totals;

  return (
    <section className="ma-weixin" aria-label="微信设置">
      <header className="ma-weixin__heading">
        <div className="ma-weixin__tools">
          <button
            type="button"
            className="ma-weixin-btn ma-weixin-btn--primary"
            onClick={() => void startProvisioning()}
            disabled={busy || Boolean(provision)}
            ref={addButtonRef}
            aria-label="扫码接入微信机器人"
          >
            <svg width="15" height="15" viewBox="0 0 20 20" fill="none" aria-hidden="true" focusable="false">
              <path d="M2.5 2.5h5v5h-5v-5Zm10 0h5v5h-5v-5Zm-10 10h5v5h-5v-5Z" stroke="currentColor" strokeWidth="1.6" strokeLinejoin="round" />
              <path d="M11.5 11.5h2v2h-2v-2Zm4 0h2v3h-2v-3Zm-4 4h3v2h-3v-2Zm5 1h1v1h-1v-1Z" fill="currentColor" />
            </svg>
            {provision ? '正在接入' : '扫码接入机器人'}
          </button>
          {totals.configured > 0 && (
            <div className="ma-weixin__badge">
              {totals.connected} / {totals.configured} 在线
            </div>
          )}
        </div>
      </header>

      <div className="ma-weixin__visually-hidden" role="status" aria-live="polite">
        {notice}
      </div>

      {operationWarnings.map((error, index) => (
        <WeixinDiagnostic key={error.details?.referenceId as string ?? index} error={error} warning />
      ))}

      {model.error && model.phase === 'ready' && (
        <div className="ma-weixin__status-notice">
          <p>状态读取失败，以下是上次读取的状态。</p>
          <WeixinDiagnostic error={model.error} />
        </div>
      )}

      <div className="ma-weixin__body">
        {model.phase === 'loading' ? (
          <WeixinLoadingView />
        ) : model.phase === 'error' ? (
          <div className="ma-weixin-card">
            <div className="ma-weixin-inline-error">
              <h3>无法读取微信状态</h3>
              <WeixinDiagnostic error={model.error} />
              <button type="button" className="ma-weixin-btn" onClick={() => void loadStatus()}>
                重新读取
              </button>
            </div>
          </div>
        ) : (
          <>
            {provisionView}
            {model.bots.length === 0 && !provision && (
              <WeixinEmptyView onStart={() => void startProvisioning()} busy={busy} />
            )}
            {model.bots.length > 0 && (
              <section className="ma-weixin__list-section">
                <div className="ma-weixin__list-heading">
                  <h3>已接入的微信账号</h3>
                  <span className="ma-weixin__help">
                    <button
                      type="button"
                      className="ma-weixin__help-button"
                      aria-label="查看消息通道说明"
                      aria-describedby="ma-weixin-channel-help"
                    >
                      <span aria-hidden="true">?</span>
                    </button>
                    <span id="ma-weixin-channel-help" className="ma-weixin__tooltip" role="tooltip">
                      <span>消息通道</span>
                      <strong>iLink 长轮询</strong>
                    </span>
                  </span>
                </div>
                <ul className="ma-weixin__list">
                  {model.bots.map((account) => (
                    <li key={account.botId}>
                      <WeixinAccountCard
                        account={account}
                        busy={busyByBot[account.botId]}
                        feedback={feedbackByBot[account.botId]}
                        removing={removeTarget === account.botId}
                        agentPresetCatalog={model.agentPresetCatalog}
                        modelCatalog={model.modelCatalog}
                        onReconnect={() => void reconnect(account)}
                        onWorkspaceSave={(workspace) => saveBotSetting(
                          account, 'workspace', () => weixinBotSetWorkspace(account.botId, workspace),
                        )}
                        onAliasSave={(alias) => saveBotSetting(
                          account, 'alias', () => weixinBotSetAlias(account.botId, alias),
                        )}
                        onModelSave={(selected: WeixinModelSelection | null) => saveBotSetting(
                          account, 'model', () => weixinBotSetModel(account.botId, selected),
                        )}
                        onAgentPresetSave={(agentPreset) => saveBotSetting(
                          account, 'preset', () => weixinBotSetAgentPreset(account.botId, agentPreset),
                        )}
                        onContextEnhancementSave={(config: WeixinContextEnhancementConfig) => saveBotSetting(
                          account, 'context-enhancement',
                          () => weixinBotSetContextEnhancement(account.botId, config),
                        )}
                        onAccessPolicySave={(policy: WeixinAccessPolicy) => saveBotSetting(
                          account, 'access-policy', () => weixinBotSetAccessPolicy(account.botId, policy),
                        )}
                        onBusyMessageModeSave={(mode: WeixinBusyMessageMode) => saveBotSetting(
                          account, 'message-mode', () => weixinBotSetBusyMessageMode(account.botId, mode),
                        ).catch(() => undefined)}
                        onRequestRemove={() => setRemoveTarget(account.botId)}
                        onConfirmRemove={() => void remove(account)}
                        onCancelRemove={() => setRemoveTarget(null)}
                      />
                    </li>
                  ))}
                </ul>
              </section>
            )}
          </>
        )}
      </div>
    </section>
  );
}

export default WeixinView;
