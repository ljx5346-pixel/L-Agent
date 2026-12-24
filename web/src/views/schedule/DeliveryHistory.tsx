/**
 * 所选任务的运行记录页：分页读取、失败重试、游标失效与保留说明。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/DeliveryHistory.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。读取记录不会打开或激活原会话。
 */
import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { AlertTriangle, ChevronDown, Clock, Info } from '../../components';
import {
  SCHEDULE_CODE_CURSOR_NOT_FOUND,
  SCHEDULE_CODE_NOT_FOUND,
  ScheduleRequestError,
  scheduleHistory,
  type ScheduleDeliveryHistoryPage,
  type ScheduleDeliveryRecord,
} from '../../api/schedule';
import { t } from './copy';
import { formatScheduleNextRun } from './format';

export interface DeliveryHistoryProps {
  readonly id: string;
  /** 最近一次投递的消息标识；变化时重新读取首页。 */
  readonly latestMessageId: string | undefined;
  /** 任务自身墙上时钟规则的时区；一次性与固定间隔任务省略。 */
  readonly timeZone: string | undefined;
  /** 打开接受该次投递的会话。 */
  readonly onOpenSession: (id: string) => void;
  /** 已知会话的显示标题，按标识索引。 */
  readonly sessionTitles: Readonly<Record<string, string>>;
  /** 可打开的会话标识集合。 */
  readonly availableSessionIds: readonly string[];
}

/** 每页条数，与宿主接口的 limit 取值范围一致。 */
const PAGE_SIZE = 20;

type FailureKey = 'delivery.error' | 'delivery.notFound' | 'delivery.cursorError';

interface Failure {
  readonly key: FailureKey;
  readonly before: string | undefined;
}

/**
 * 渲染一条已保存的任务内容，默认折叠为两行；只有折叠隐藏了文本时才出现展开按钮。
 * @param props - 内容文本。
 * @returns 内容段落与按需出现的展开/收起按钮。
 */
function SavedPrompt({ prompt }: { readonly prompt: string }) {
  const ref = useRef<HTMLParagraphElement>(null);
  const id = useId();
  const [expanded, setExpanded] = useState(false);
  const [clamped, setClamped] = useState(false);

  useLayoutEffect(() => {
    if (expanded) {
      return undefined;
    }
    const paragraph = ref.current;
    if (paragraph === null) {
      return undefined;
    }
    const measure = (): void => { setClamped(paragraph.scrollHeight > paragraph.clientHeight); };
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(paragraph);
    return () => { observer.disconnect(); };
  }, [expanded, prompt]);

  return (
    <>
      <p ref={ref} id={id} className="ma-schedule-saved-prompt" data-expanded={expanded || undefined}>{prompt}</p>
      {clamped && (
        <button
          type="button"
          className="ma-schedule-saved-prompt-toggle"
          aria-expanded={expanded}
          aria-controls={id}
          onClick={() => { setExpanded((open) => !open); }}
        >
          {t(expanded ? 'delivery.collapse' : 'delivery.expand')}
          <ChevronDown size={14} style={expanded ? { transform: 'rotate(180deg)' } : undefined} />
        </button>
      )}
    </>
  );
}

/**
 * 渲染任务已保存的投递记录；父组件按任务 key 重新挂载本视图。
 * 刷新会作废在途的更早页请求，卸载后两次迟到的结果都会被忽略。
 * @param props - 任务、最近回执、会话链接、任务时区。
 * @returns 记录列表与显式的加载、失败与分页动作。
 */
export function DeliveryHistory({
  id, latestMessageId, timeZone, onOpenSession, sessionTitles, availableSessionIds,
}: DeliveryHistoryProps) {
  const [page, setPage] = useState<ScheduleDeliveryHistoryPage | undefined>(undefined);
  const [loading, setLoading] = useState(true);
  const [failure, setFailure] = useState<Failure | undefined>(undefined);
  const [retentionOpen, setRetentionOpen] = useState(false);
  const retentionId = useId();
  const request = useRef({ epoch: 0, pending: false });

  const load = useCallback(async (before?: string): Promise<void> => {
    if (request.current.pending) {
      return;
    }
    request.current.pending = true;
    const epoch = ++request.current.epoch;
    setLoading(true);
    setFailure(undefined);
    let outcome;
    try {
      outcome = await scheduleHistory({
        id,
        limit: PAGE_SIZE,
        ...(before === undefined ? {} : { before }),
      });
    } catch (error) {
      // 传输异常与宿主失败共用同一处可见重试。
      if (epoch !== request.current.epoch) {
        return;
      }
      request.current.pending = false;
      setLoading(false);
      const notFound = error instanceof ScheduleRequestError && /not.?found|不可用/i.test(error.message);
      setFailure({ key: notFound ? 'delivery.notFound' : 'delivery.error', before });
      return;
    }
    if (epoch !== request.current.epoch) {
      return;
    }
    request.current.pending = false;
    setLoading(false);
    if (outcome.kind === 'miss') {
      setFailure({
        key: outcome.code === SCHEDULE_CODE_NOT_FOUND ? 'delivery.notFound' : 'delivery.cursorError',
        before: undefined,
      });
      return;
    }
    const next = outcome.page;
    setPage((previous) => {
      if (before === undefined || previous === undefined) {
        return next;
      }
      const seen = new Set(previous.records.map((record) => record.messageId));
      const records: ScheduleDeliveryRecord[] = [...previous.records];
      for (const record of next.records) {
        if (!seen.has(record.messageId)) {
          seen.add(record.messageId);
          records.push(record);
        }
      }
      return { ...next, records };
    });
  }, [id]);

  useEffect(() => {
    void load();
    return () => {
      request.current.epoch += 1;
      request.current.pending = false;
    };
  }, [load, latestMessageId]);

  const formatOccurrence = (value: string): string => formatScheduleNextRun(value, timeZone);
  const hasRecords = page !== undefined && page.records.length > 0;
  const failureKey: FailureKey = failure?.key ?? 'delivery.error';

  return (
    <div className="ma-schedule-history" aria-busy={loading}>
      <div className="ma-schedule-detail-scroll">
        {loading && !hasRecords && (
          <div className="ma-schedule-empty" role="status" aria-label={t('delivery.loading')}>
            <span className="ma-schedule-dot" aria-hidden="true" />
          </div>
        )}
        {failure !== undefined && (hasRecords
          ? (
            <div className="ma-schedule-notice">
              <p role="alert">{t(failureKey)}</p>
              <button type="button" className="ma-schedule-button" onClick={() => { void load(failure.before); }}>
                {t(failureKey === 'delivery.cursorError' ? 'delivery.refresh' : 'delivery.retry')}
              </button>
            </div>
          )
          : (
            <div className="ma-schedule-empty">
              <AlertTriangle size={24} className="ma-schedule-empty-glyph" />
              <p role="alert" className="ma-schedule-empty-title">{t(failureKey)}</p>
              <button type="button" className="ma-schedule-button ma-schedule-empty-action" onClick={() => { void load(failure.before); }}>
                {t(failureKey === 'delivery.cursorError' ? 'delivery.refresh' : 'delivery.retry')}
              </button>
            </div>
          ))}
        {!loading && failure === undefined && page?.records.length === 0 && (
          <div className="ma-schedule-empty" role="status">
            <Clock size={24} className="ma-schedule-empty-glyph" />
            <h3>{t('delivery.empty')}</h3>
          </div>
        )}
        {page?.records.map((record) => (
          <section key={record.messageId} className="ma-schedule-delivery" aria-label={t('delivery.label')}>
            <Clock size={16} className="ma-schedule-delivery-glyph" />
            <div className="ma-schedule-delivery-body">
              <div className="ma-schedule-delivery-head">
                <time className="ma-schedule-delivery-time" dateTime={record.scheduledAt}>
                  {formatOccurrence(record.scheduledAt)}
                </time>
                <button
                  type="button"
                  className="ma-schedule-button ma-schedule-button--small"
                  disabled={!availableSessionIds.includes(record.targetSessionId)}
                  onClick={() => { onOpenSession(record.targetSessionId); }}
                >
                  {sessionTitles[record.targetSessionId] ?? t('host.openDeliverySession')}
                </button>
              </div>
              {record.prompt !== undefined && <SavedPrompt prompt={record.prompt} />}
            </div>
          </section>
        ))}
        {page?.nextBefore !== undefined && failure === undefined && (
          <button
            type="button"
            className="ma-schedule-button ma-schedule-load-more"
            disabled={loading}
            onClick={() => { void load(page.nextBefore); }}
          >
            {t('delivery.loadMore')}
          </button>
        )}
      </div>
      {hasRecords && page.earlierRecordsPruned && page.nextBefore === undefined && !loading && failure === undefined && (
        <footer className="ma-schedule-retention-end">
          <div className="ma-schedule-retention-line">
            <span>{t('delivery.pruned')}</span>
            <button
              type="button"
              className="ma-schedule-retention-info"
              aria-label={t('delivery.retention')}
              aria-expanded={retentionOpen}
              aria-controls={retentionId}
              title={t('delivery.retention')}
              onClick={() => { setRetentionOpen((open) => !open); }}
            >
              <Info size={14} />
            </button>
          </div>
          {retentionOpen && (
            <div id={retentionId} className="ma-schedule-retention-rule">
              <p>{t('delivery.retentionBounds', { days: page.retention.days, records: page.retention.records })}</p>
              <p>{t('delivery.retentionExplanation')}</p>
            </div>
          )}
        </footer>
      )}
    </div>
  );
}

/** 游标失效码的导出，供上层在必要时区分提示。 */
export const SCHEDULE_CURSOR_INVALID = SCHEDULE_CODE_CURSOR_NOT_FOUND;
