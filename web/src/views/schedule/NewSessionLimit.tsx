/**
 * 新建会话目标的运行间隔限制提示。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/NewSessionLimit.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。读取失败时保持可见并可重试。
 */
import { useEffect, useState, type ReactNode } from 'react';
import { RefreshCw } from '../../components';
import { t } from './copy';

/** 把秒数格式化为本地化的长单位文本，例如「5 分钟」。 */
function formatInterval(seconds: number): string {
  const unit = seconds % 3_600 === 0 ? 'hour' : seconds % 60 === 0 ? 'minute' : 'second';
  const value = seconds / (unit === 'hour' ? 3_600 : unit === 'minute' ? 60 : 1);
  return new Intl.NumberFormat(t('time.locale'), { style: 'unit', unit, unitDisplay: 'long' }).format(value);
}

export interface NewSessionLimitProps {
  /** 读取当前生效的最小投递间隔；undefined 表示读取失败。 */
  readonly load: () => Promise<number | undefined>;
}

/**
 * 展示宿主当前生效的新建会话最小投递间隔。
 * @param props - 读取动作。
 * @returns 间隔文本、加载指示，或可重试的失败提示。
 */
export function NewSessionLimit({ load }: NewSessionLimitProps): ReactNode {
  const [attempt, setAttempt] = useState(0);
  const [interval, setInterval] = useState<number | 'loading' | 'error'>('loading');

  useEffect(() => {
    let active = true;
    setInterval('loading');
    void load().then((seconds) => {
      if (active) {
        setInterval(seconds ?? 'error');
      }
    });
    return () => {
      active = false;
    };
  }, [load, attempt]);

  if (interval === 'loading') {
    return (
      <div className="ma-schedule-notice-line" role="status" aria-label={t('host.limitsLoading')}>
        <span className="ma-schedule-dot" aria-hidden="true" />
      </div>
    );
  }
  if (interval === 'error') {
    return (
      <div className="ma-schedule-notice">
        <p role="alert">{t('host.limitsError')}</p>
        <button type="button" className="ma-schedule-button" onClick={() => { setAttempt((value) => value + 1); }}>
          <RefreshCw size={14} />
          {t('list.retry')}
        </button>
      </div>
    );
  }
  return <p className="ma-schedule-notice-line">{t('host.newSessionInterval', { interval: formatInterval(interval) })}</p>;
}
