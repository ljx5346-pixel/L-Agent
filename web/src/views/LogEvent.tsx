import { memo, type KeyboardEvent } from 'react';
import {
  LOG_KIND_ERROR,
  LOG_KIND_RAW,
  LOG_KIND_STATUS,
  LOG_KIND_TEXT,
  LOG_KIND_THINKING,
  LOG_KIND_TOOL,
  LOG_LEVEL_WARN,
  type LogKind,
  type LogLevel,
  type LogLine,
  type LogLineDetail,
} from '../api/types';
import { ChevronDown, ChevronRight } from '../components';

export interface LogEventProps {
  line: LogLine;
  expanded: boolean;
  onToggle: (seq: number) => void;
}

const KIND_LABELS: Record<LogKind, string> = {
  [LOG_KIND_TEXT]: '正文',
  [LOG_KIND_TOOL]: '工具',
  [LOG_KIND_THINKING]: '思考',
  [LOG_KIND_STATUS]: '状态',
  [LOG_KIND_ERROR]: '错误',
  [LOG_KIND_RAW]: '原文',
};

/** 接收时间可能是历史回放时间，不能代替日志来源时间。 */
function formatClock(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '';
  }
  const date = new Date(ms);
  const pad = (value: number) => String(value).padStart(2, '0');
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}`;
}

/** 耗时只在来源给出正毫秒时展示，不把缺失值补成 0。 */
function formatDuration(ms: number): string {
  if (ms >= 1000) {
    return `${(ms / 1000).toFixed(ms % 1000 === 0 ? 0 : 2)} s`;
  }
  return `${ms} ms`;
}

function prettyRaw(raw: string): string {
  const trimmed = raw.trimStart();
  if (!trimmed.startsWith('{') && !trimmed.startsWith('[')) {
    return raw;
  }
  try {
    return JSON.stringify(JSON.parse(raw), null, 2);
  } catch {
    // 部分执行器写入的普通文本也会以方括号开头，解析失败时保留原文。
    return raw;
  }
}

function outputLines(detail: LogLineDetail | undefined): string[] {
  if (!detail?.output) {
    return [];
  }
  return detail.output.replace(/\r\n?/g, '\n').split('\n');
}

/** 同一工具的整段输出会被展开成多行，摘要已是输出子行时不再重复整段输出块。 */
function kindLabel(kind: LogKind, level: LogLevel, isError: boolean): string {
  if (isError || kind === LOG_KIND_ERROR) {
    return '错误';
  }
  if (level === LOG_LEVEL_WARN) {
    return '告警';
  }
  return KIND_LABELS[kind] ?? kind;
}

function usageParts(detail: LogLineDetail): string[] {
  const usage = detail.usage;
  if (!usage) {
    return [];
  }
  const parts: string[] = [];
  if (usage.inputTokens) parts.push(`输入 ${usage.inputTokens}`);
  if (usage.outputTokens) parts.push(`输出 ${usage.outputTokens}`);
  if (usage.cacheReadTokens) parts.push(`缓存读 ${usage.cacheReadTokens}`);
  if (usage.cacheWriteTokens) parts.push(`缓存写 ${usage.cacheWriteTokens}`);
  if (usage.reasoningTokens) parts.push(`推理 ${usage.reasoningTokens}`);
  if (usage.totalTokens) parts.push(`合计 ${usage.totalTokens}`);
  return parts;
}

function activationKey(event: KeyboardEvent<HTMLDivElement>): boolean {
  return event.key === 'Enter' || event.key === ' ';
}

/**
 * 单条日志事件：正文直接显示来源真实给出的命令、输出、告警与改动；
 * 原始报文按需展开，全部按文本节点渲染，不拼接 HTML、不注入 DOM。
 */
export const LogEvent = memo(function LogEvent({ line, expanded, onToggle }: LogEventProps) {
  const detail = line.detail;
  const clock = formatClock(line.timestamp);
  const outputIsSummary = outputLines(detail).includes(line.summary);
  const command = detail?.command ?? '';
  const output = detail?.output && !outputIsSummary ? detail.output : '';
  const patch = detail?.patch ?? '';
  const files = detail?.files ?? [];
  const durationMs = typeof detail?.durationMs === 'number' && detail.durationMs > 0 ? detail.durationMs : undefined;
  const exitCode = typeof detail?.exitCode === 'number' ? detail.exitCode : undefined;
  const tokens = detail ? usageParts(detail) : [];
  const hasMetrics = durationMs !== undefined || exitCode !== undefined || tokens.length > 0;
  // 解析器会把同一工具的完整详情附到每条输出行上；摘要本身已是输出子行时只展示该行，避免整段输出反复出现。
  const hasStructured = !outputIsSummary && (command !== '' || output !== '' || patch !== '' || files.length > 0 || hasMetrics);
  const isError = line.isError || line.level === 'error';
  const isWarn = !isError && line.level === LOG_LEVEL_WARN;
  const label = kindLabel(line.kind, line.level, line.isError);
  const toggle = () => onToggle(line.seq);

  return (
    <article
      className={[
        'ma-logevent',
        clock ? '' : 'ma-logevent--untimed',
        isError ? 'ma-logevent--error' : '',
        isWarn ? 'ma-logevent--warn' : '',
        expanded ? 'ma-logevent--expanded' : '',
      ].filter(Boolean).join(' ')}
      data-kind={line.kind}
      data-level={line.level}
    >
      <div
        className="ma-logevent__row"
        role="button"
        tabIndex={0}
        aria-expanded={expanded}
        title="查看原始日志"
        onClick={toggle}
        onKeyDown={(event) => {
          if (activationKey(event)) {
            event.preventDefault();
            toggle();
          }
        }}
      >
        <span className="ma-logevent__seq" aria-hidden="true">{line.seq}</span>
        {clock && <time className="ma-logevent__time">{clock}</time>}
        <span className="ma-logevent__kind">{label}</span>
        <span className="ma-logevent__summary">{line.summary}</span>
        <span className="ma-logevent__chevron" aria-hidden="true">
          {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
        </span>
      </div>
      {hasStructured && (
        <div className="ma-logevent__detail">
          {command !== '' && (
            <div className="ma-logevent__block ma-logevent__command">
              <span className="ma-logevent__label">命令</span>
              <pre>{command}</pre>
            </div>
          )}
          {exitCode !== undefined && (
            <div className="ma-logevent__metrics">
              <span>退出码 {exitCode}</span>
            </div>
          )}
          {output !== '' && (
            <div className="ma-logevent__block ma-logevent__output">
              <span className="ma-logevent__label">输出</span>
              <pre>{output}</pre>
            </div>
          )}
          {files.length > 0 && (
            <div className="ma-logevent__files" aria-label="文件">
              {files.map((path, index) => (
                <code key={`${index}-${path}`}>{path}</code>
              ))}
            </div>
          )}
          {patch !== '' && (
            <div className="ma-logevent__patch" aria-label="补丁">
              {patch.replace(/\r\n?/g, '\n').split('\n').map((row, index) => {
                const tone = row.startsWith('+') && !row.startsWith('+++')
                  ? 'plus'
                  : row.startsWith('-') && !row.startsWith('---')
                    ? 'minus'
                    : '';
                return (
                  <div key={index} className={tone === '' ? undefined : `ma-logevent__patch-${tone}`}>{row || ' '}</div>
                );
              })}
            </div>
          )}
          {hasMetrics && (
            <div className="ma-logevent__metrics">
              {durationMs !== undefined && <span>耗时 {formatDuration(durationMs)}</span>}
              {tokens.length > 0 && <span>Token {tokens.join(' · ')}</span>}
            </div>
          )}
        </div>
      )}
      {expanded && (
        <pre className="ma-logevent__raw" aria-label={`原始日志 #${line.seq}`}>{line.raw ? prettyRaw(line.raw) : '（该行无原始报文）'}</pre>
      )}
    </article>
  );
});
