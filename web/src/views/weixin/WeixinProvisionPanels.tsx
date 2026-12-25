/**
 * 扫码绑定各阶段视图：加载中、未绑定、二维码、配对码、启动连接与失败。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/channels/weixin/index.js
 * 的 LoadingView、EmptyView、QrPanel、VerificationPanel、ProgressPanel 与 ProvisionError。
 */
import { useEffect, useState } from 'react';
import {
  formatRemaining,
  safeQrSource,
  safeVerificationUrl,
  type WeixinProvisionState,
} from '../../api/weixin';
import { WeixinDiagnostic, provisioningErrorTitle } from './WeixinDiagnostic';
import { WeixinLogo } from './WeixinLogo';
import { InfoTip } from '../../components/InfoTip';

export function WeixinLoadingView() {
  return (
    <div className="ma-weixin-card ma-weixin-loading" aria-busy="true">
      <div className="ma-weixin-spinner" aria-hidden="true" />
      <span>正在读取微信连接状态…</span>
    </div>
  );
}

export interface WeixinEmptyViewProps {
  onStart: () => void;
  busy: boolean;
}

export function WeixinEmptyView({ onStart, busy }: WeixinEmptyViewProps) {
  return (
    <div className="ma-weixin-card">
      <div className="ma-weixin-card__body ma-weixin-empty">
        <div className="ma-weixin-empty__copy">
          <div className="ma-weixin-state-label">
            <span className="ma-weixin-state-dot" aria-hidden="true" />
            <span>尚未绑定微信</span>
          </div>
          <h3>扫一次码，就能在微信里使用 MyAgent</h3>
          <p>
            用手机微信扫描并确认即可。{' '}
            <InfoTip text="二维码由腾讯微信 iLink 服务签发。确认后账号凭据直接写入 MyAgent 宿主，界面不会接触登录令牌。" />
          </p>
          <div className="ma-weixin-actions">
            <button
              type="button"
              className="ma-weixin-btn ma-weixin-btn--primary"
              onClick={onStart}
              disabled={busy}
            >
              {busy ? '正在生成二维码…' : '生成微信二维码'}
            </button>
          </div>
        </div>
        <div className="ma-weixin-empty__logo" aria-hidden="true">
          <WeixinLogo size={64} />
        </div>
      </div>
    </div>
  );
}

export interface WeixinQrPanelProps {
  provision: WeixinProvisionState;
  now: number;
  busy: boolean;
  onRefresh: () => void;
  onCancel: () => void;
}

/** 二维码面板：倒计时归零或状态为 expired 时按过期呈现，并只提供重新生成入口。 */
export function WeixinQrPanel({ provision, now, busy, onRefresh, onCancel }: WeixinQrPanelProps) {
  const [imageFailed, setImageFailed] = useState(false);
  const source = safeQrSource(provision.qrCodeDataUrl);
  const href = safeVerificationUrl(provision.verificationUrl);
  const remaining = Math.max(0, (provision.expiresAt ?? now) - now);
  const expired = remaining === 0 || provision.status === 'expired';
  const duration = Math.max(1, provision.durationMs ?? 5 * 60_000);
  const progress = Math.round(Math.min(1, remaining / duration) * 100);

  useEffect(() => {
    setImageFailed(false);
  }, [source]);

  return (
    <div className="ma-weixin-card">
      <div className="ma-weixin-card__body ma-weixin-qr-layout">
        <div className="ma-weixin-qr-column">
          <div className="ma-weixin-qr-frame">
            {source && !imageFailed ? (
              <img
                src={source}
                alt="用于把微信机器人绑定到 MyAgent 的一次性二维码"
                onError={() => setImageFailed(true)}
              />
            ) : (
              <div className="ma-weixin-qr-fallback">二维码图片未就绪，请使用备用链接。</div>
            )}
            {expired && (
              <div className="ma-weixin-qr-expired">
                二维码已过期
                <br />
                请重新生成
              </div>
            )}
          </div>
          <div className="ma-weixin-countdown">
            <div className="ma-weixin-countdown__top">
              <span>二维码有效时间</span>
              <strong>{formatRemaining(remaining)}</strong>
            </div>
            <div className="ma-weixin-progress" aria-hidden="true">
              <span style={{ width: `${progress}%` }} />
            </div>
          </div>
        </div>
        <div className="ma-weixin-qr-copy">
          <div className="ma-weixin-state-label">
            <span
              className="ma-weixin-state-dot"
              data-tone={provision.status === 'scanned' ? 'ok' : 'warn'}
              aria-hidden="true"
            />
            <span>{provision.status === 'scanned' ? '已扫码，请在手机上确认' : '等待微信扫码'}</span>
          </div>
          <h3>{expired ? '二维码已失效' : '使用手机微信扫描二维码'}</h3>
          <p>请在手机上核对并确认授权。部分账号会额外显示一个配对数字，页面会在需要时提示输入。</p>
          <ol className="ma-weixin-steps">
            <li>打开手机微信并扫描左侧二维码</li>
            <li>在微信中确认连接该机器人</li>
            <li>保持本页打开，等待消息长轮询变为在线</li>
          </ol>
          <div className="ma-weixin-actions">
            {expired && (
              <button
                type="button"
                className="ma-weixin-btn ma-weixin-btn--primary"
                onClick={onRefresh}
                disabled={busy}
              >
                重新生成二维码
              </button>
            )}
            {href && (
              <a className="ma-weixin-btn" href={href} target="_blank" rel="noopener noreferrer">
                打开备用链接
              </a>
            )}
            {!expired && (
              <button type="button" className="ma-weixin-btn" onClick={onRefresh} disabled={busy}>
                换一个二维码
              </button>
            )}
            <button type="button" className="ma-weixin-btn" onClick={onCancel} disabled={busy}>
              取消
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

export interface WeixinVerificationPanelProps {
  attemptId: string;
  busy: boolean;
  onSubmit: (code: string) => void;
  onCancel: () => void;
}

/** 配对码面板：只接受 4 至 8 位数字；attemptId 变化时清空已输入内容。 */
export function WeixinVerificationPanel({ attemptId, busy, onSubmit, onCancel }: WeixinVerificationPanelProps) {
  const [code, setCode] = useState('');
  const valid = /^\d{4,8}$/.test(code);

  useEffect(() => {
    setCode('');
  }, [attemptId]);

  return (
    <div className="ma-weixin-card">
      <form
        className="ma-weixin-verify"
        onSubmit={(event) => {
          event.preventDefault();
          if (valid && !busy) {
            onSubmit(code);
          }
        }}
      >
        <div className="ma-weixin-state-label">
          <span className="ma-weixin-state-dot" data-tone="warn" aria-hidden="true" />
          <span>需要配对码</span>
        </div>
        <h3>输入手机微信显示的数字</h3>
        <p>这是微信附加的安全确认步骤。配对码只用于本次扫码轮询，不会写入配置或日志。</p>
        <div className="ma-weixin-code-row">
          <input
            className="ma-weixin-input"
            value={code}
            inputMode="numeric"
            autoComplete="one-time-code"
            maxLength={8}
            aria-label="微信配对码"
            disabled={busy}
            onChange={(event) => setCode(event.target.value.replace(/\D/g, '').slice(0, 8))}
            autoFocus
          />
          <button
            type="submit"
            className="ma-weixin-btn ma-weixin-btn--primary"
            disabled={!valid || busy}
          >
            {busy ? '正在验证…' : '继续连接'}
          </button>
        </div>
        <button type="button" className="ma-weixin-btn" onClick={onCancel} disabled={busy}>
          取消绑定
        </button>
      </form>
    </div>
  );
}

export interface WeixinProgressPanelProps {
  scanned: boolean;
  busy: boolean;
  onCancel?: () => void;
}

export function WeixinProgressPanel({ scanned, busy, onCancel }: WeixinProgressPanelProps) {
  return (
    <div className="ma-weixin-card ma-weixin-loading" aria-busy="true">
      <div className="ma-weixin-spinner" aria-hidden="true" />
      <h3>{scanned ? '微信已确认，正在启动消息连接' : '正在准备微信二维码'}</h3>
      <p>{scanned ? '正在保存凭据并验证 MyAgent 与微信长轮询。' : '正在联系腾讯微信 iLink 服务。'}</p>
      {onCancel && (
        <div className="ma-weixin-actions ma-weixin-actions--center">
          <button type="button" className="ma-weixin-btn" onClick={onCancel} disabled={busy}>
            取消
          </button>
        </div>
      )}
    </div>
  );
}

export interface WeixinProvisionErrorProps {
  provision: WeixinProvisionState;
  busy: boolean;
  onRetry: () => void;
  onClose: () => void;
}

export function WeixinProvisionError({ provision, busy, onRetry, onClose }: WeixinProvisionErrorProps) {
  const error = provision.error ?? { code: 'WEIXIN_PROVISION_FAILED', message: '微信绑定没有完成' };
  return (
    <div className="ma-weixin-card">
      <div className="ma-weixin-inline-error" role="alert">
        <h3>{provision.status === 'expired' ? '二维码已过期' : provisioningErrorTitle(error)}</h3>
        <WeixinDiagnostic error={error} />
        <div className="ma-weixin-actions">
          <button
            type="button"
            className="ma-weixin-btn ma-weixin-btn--primary"
            onClick={onRetry}
            disabled={busy}
          >
            重新生成二维码
          </button>
          <button type="button" className="ma-weixin-btn" onClick={onClose} disabled={busy}>
            关闭
          </button>
        </div>
      </div>
    </div>
  );
}
