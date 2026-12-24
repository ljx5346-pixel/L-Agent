/**
 * 微信连接诊断展示组件：脱敏错误正文、可展开诊断详情与诊断信息复制。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/connection-error.js。
 * 文案均为纯文本渲染，不插入任何 HTML。
 */
import { useEffect, useState } from 'react';
import { CONFIG_ISSUE_LABELS, normalizeConnectionError, type WeixinVisibleError } from '../../api/weixin';
import './WeixinDiagnostic.css';

const STAGE_LABELS: Readonly<Record<string, string>> = {
  'session.prepare': '准备会话',
  'prompt.prepare': '准备消息',
  'interaction.open': '建立交互通道',
  'prompt.submit': '提交消息',
  'reply.wait': '等待处理结果',
  'credential.verify': '验证凭据',
  'permission.check': '检查权限',
  'sdk.load': '加载渠道组件',
  operation: '执行渠道操作',
  'message.receive': '接收消息',
  'message.send': '发送消息',
  'connection.test': '发送测试消息',
  'startup.load': '加载渠道配置',
  'qr.begin': '申请二维码',
  'qr.encode': '生成二维码图片',
  'qr.poll': '查询扫码状态',
  'qr.verify': '提交配对码',
  'qr.cancel': '取消绑定',
  'credential.read': '读取登录凭据',
  'credential.save': '保存登录凭据',
  'credential.remove': '移除登录凭据',
  'account.save': '保存账号配置',
  'account.remove': '移除账号配置',
  'state.load': '读取账号状态',
  'state.write': '保存账号状态',
  'state.cleanup': '清理账号状态',
  'workspace.write': '保存工作区设置',
  'workspace.cleanup': '清理工作区设置',
  'runtime.prepare': '准备消息连接',
  activation: '激活账号',
  'harness.check': '检查 MyAgent 宿主',
  'connection.start': '启动连接',
  'connection.poll': '监测连接与消息',
  'connection.stop': '停止连接',
  'status.read': '读取连接状态',
  rollback: '恢复原账号状态',
  'management.request': '访问 MyAgent 管理接口',
};

const SUBMISSION_LABELS: Readonly<Record<string, string>> = {
  'not-submitted': '未提交',
  accepted: '已确认接收',
  unknown: '提交结果未知',
};

const STREAM_REASON_LABELS: Readonly<Record<string, string>> = {
  'stream-closed-before-open': '打开前关闭',
  'stream-failed-before-open': '打开前失败',
  'stream-failed': '通道连接失败',
  unknown: '暂未识别',
};

const TRANSPORT_LABELS: Readonly<Record<string, string>> = {
  'host-api': '宿主 API（进程内）',
  http: 'HTTP',
  websocket: 'WebSocket',
};

/** 按失败阶段给出扫码绑定的错误标题。 */
export function provisioningErrorTitle(error: WeixinVisibleError | undefined): string {
  const stage = error?.details?.stage;
  if (stage === 'qr.begin' || stage === 'qr.encode') {
    return '无法生成微信二维码';
  }
  if (stage === 'qr.poll') {
    return '查询微信扫码状态失败';
  }
  if (stage === 'management.request') {
    return '无法完成微信管理请求';
  }
  return '微信没有绑定完成';
}

function detailText(value: unknown): string | undefined {
  if (value === undefined || value === null || value === '') {
    return undefined;
  }
  return typeof value === 'object' ? JSON.stringify(value) : String(value);
}

/** 拼接可复制的诊断文本，字段顺序与原版一致。 */
export function formatConnectionDiagnostic(value: unknown): string {
  const error = normalizeConnectionError(value);
  const details = error.details ?? {};
  const lines: string[] = [error.message];
  if (typeof details.hint === 'string' && details.hint) {
    lines.push(details.hint);
  }
  lines.push(`错误码: ${error.code}`);
  const fields = [
    'channel', 'operation', 'stage', 'method', 'transport', 'submissionState', 'attempts',
    'lastFailureReason', 'reason', 'reasons', 'errorTypes', 'causeMessage', 'qrEncoder', 'qrRenderer',
    'host', 'durationMs', 'timeoutMs', 'nodeVersion', 'dshVersion', 'platform', 'dependencies',
    'proxyConfigured', 'truncated', 'httpStatus', 'providerCode', 'resource', 'file', 'field', 'issue',
    'referenceId', 'occurredAt', 'rollback', 'pluginVersion',
  ];
  for (const field of fields) {
    const rendered = detailText(details[field]);
    if (rendered !== undefined) {
      lines.push(`${field}: ${rendered}`);
    }
  }
  return lines.filter(Boolean).join('\n');
}

export interface WeixinDiagnosticProps {
  error: unknown;
  /** 为 true 时按状态提示（role=status）而非告警渲染。 */
  warning?: boolean;
  /** 为 false 时不渲染错误正文，仅保留诊断详情。 */
  showMessage?: boolean;
}

/** 微信脱敏错误与诊断详情展示。 */
export function WeixinDiagnostic({ error: value, warning = false, showMessage = true }: WeixinDiagnosticProps) {
  const error = normalizeConnectionError(value);
  const details = error.details ?? {};
  const isWarning = warning || error.code.endsWith('cleanup-failed');
  const [copyState, setCopyState] = useState<'copied' | 'manual' | null>(null);

  const referenceId = typeof details.referenceId === 'string' ? details.referenceId : '';
  useEffect(() => {
    setCopyState(null);
  }, [referenceId, error.code, error.message]);

  const copy = async () => {
    try {
      if (typeof navigator?.clipboard?.writeText !== 'function') {
        throw new Error('clipboard unavailable');
      }
      await navigator.clipboard.writeText(formatConnectionDiagnostic(error));
      setCopyState('copied');
    } catch {
      setCopyState('manual');
    }
  };

  const stage = typeof details.stage === 'string' ? STAGE_LABELS[details.stage] ?? details.stage : undefined;
  const transport = typeof details.transport === 'string' ? TRANSPORT_LABELS[details.transport] : undefined;
  const submission = typeof details.submissionState === 'string' ? SUBMISSION_LABELS[details.submissionState] : undefined;
  const lastFailure = typeof details.lastFailureReason === 'string'
    ? STREAM_REASON_LABELS[details.lastFailureReason] ?? details.lastFailureReason
    : undefined;
  const reason = details.reason === 'unknown' ? '暂未识别' : detailText(details.reason);
  const reasons = Array.isArray(details.reasons) ? details.reasons.join(', ') : undefined;
  const errorTypes = Array.isArray(details.errorTypes) ? details.errorTypes.join(', ') : undefined;
  const dependencies = details.dependencies && typeof details.dependencies === 'object'
    ? Object.entries(details.dependencies as Record<string, unknown>).map(([name, version]) => `${name}: ${String(version)}`).join(', ')
    : undefined;
  const issue = typeof details.issue === 'string' ? CONFIG_ISSUE_LABELS[details.issue] : undefined;

  const fields: [string, string | undefined][] = (
    [
      ['错误码', error.code],
    ['失败阶段', stage],
    ['RPC 方法', detailText(details.method)],
    ['调用方式', transport],
    ['消息提交状态', submission],
    ['连接尝试次数', detailText(details.attempts)],
    ['异常类型', errorTypes],
    ['二维码编码器', detailText(details.qrEncoder)],
    ['二维码图片格式', detailText(details.qrRenderer)],
    ['最近一次连接失败', lastFailure],
    ['底层原因', reason],
    ['多个原因', reasons],
    ['服务域名', detailText(details.host)],
    ['请求耗时（毫秒）', detailText(details.durationMs)],
    ['超时阈值（毫秒）', detailText(details.timeoutMs)],
    ['Node 版本', detailText(details.nodeVersion)],
    ['宿主版本', detailText(details.dshVersion)],
    ['依赖版本', dependencies],
    ['代理已配置', detailText(details.proxyConfigured)],
    ['原因链已截断', detailText(details.truncated)],
    ['运行平台', detailText(details.platform)],
    ['HTTP 状态', detailText(details.httpStatus)],
    ['服务返回码', detailText(details.providerCode)],
    ['配置文件', detailText(details.file)],
    ['配置字段', detailText(details.field)],
    ['校验原因', issue],
    ['参考号', referenceId || undefined],
    ['发生时间', detailText(details.occurredAt)],
    ['插件版本', detailText(details.pluginVersion)],
    ] as [string, string | undefined][]
  ).filter(([, rendered]) => rendered !== undefined && rendered !== '');

  const isWeixinDiagnostic = details.channel === 'weixin' || /^WX-CONN/.test(referenceId);

  return (
    <div
      className="ma-weixin-diag"
      data-connection-diagnostic="true"
      data-weixin-diagnostic={isWeixinDiagnostic || undefined}
      role={isWarning ? 'status' : undefined}
      data-warning={isWarning || undefined}
    >
      {showMessage && <p className="ma-weixin-diag__message">{error.message}</p>}
      {typeof details.hint === 'string' && details.hint !== '' && (
        <p className="ma-weixin-diag__message">{details.hint}</p>
      )}
      <details className="ma-weixin-diag__details">
        <summary>诊断详情</summary>
        <dl className="ma-weixin-diag__list">
          {fields.map(([label, rendered]) => (
            <div key={label} className="ma-weixin-diag__row">
              <dt>{label}</dt>
              <dd>{rendered}</dd>
            </div>
          ))}
        </dl>
        {referenceId === '' && <p className="ma-weixin-diag__note">未取得宿主诊断参考号。</p>}
        <div className="ma-weixin-diag__actions">
          <button type="button" className="ma-weixin-btn" onClick={() => void copy()}>
            {copyState === 'copied' ? '诊断信息已复制' : '复制诊断信息'}
          </button>
        </div>
        {copyState === 'manual' && (
          <div className="ma-weixin-diag__manual">
            <p className="ma-weixin-diag__note">无法访问剪贴板，请选择并复制以下诊断信息。</p>
            <textarea readOnly rows={7} aria-label="诊断信息" value={formatConnectionDiagnostic(error)} />
          </div>
        )}
      </details>
    </div>
  );
}
