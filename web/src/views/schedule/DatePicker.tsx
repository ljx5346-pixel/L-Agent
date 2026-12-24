/**
 * 单次任务日期的月历选择器。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/DatePicker.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。触发器以 `YYYY/MM/DD` 显示日期，
 * 草稿保留面板写回的 ISO 文本。
 */
import { useEffect, useRef, useState } from 'react';
import type { KeyboardEvent, ReactNode, RefObject } from 'react';
import { ChevronDown, ChevronRight } from '../../components';
import { PickerPopover } from './PickerPopover';
import { t } from './copy';

const ISO_DATE = /^(\d{4})-(\d{2})-(\d{2})$/;

const WEEKDAY_LABELS = ['一', '二', '三', '四', '五', '六', '日'] as const;

/** 方向键对应的天数位移。 */
const STEP_BY_KEY: Readonly<Record<string, number>> = {
  ArrowLeft: -1, ArrowRight: 1, ArrowUp: -7, ArrowDown: 7,
};

interface MonthView {
  readonly year: number;
  readonly month: number;
  readonly day: number;
}

function viewOf(date: string): MonthView {
  const match = ISO_DATE.exec(date);
  if (match === null) {
    const today = new Date();
    return { year: today.getFullYear(), month: today.getMonth(), day: today.getDate() };
  }
  return { year: Number(match[1]), month: Number(match[2]) - 1, day: Number(match[3]) };
}

function pad(value: number): string {
  return String(value).padStart(2, '0');
}

function daysIn(view: Pick<MonthView, 'year' | 'month'>): number {
  return new Date(Date.UTC(view.year, view.month + 1, 0)).getUTCDate();
}

function shiftMonth(view: MonthView, step: number): MonthView {
  const months = view.year * 12 + view.month + step;
  const moved = { year: Math.floor(months / 12), month: months % 12 };
  return { ...moved, day: Math.min(view.day, daysIn(moved)) };
}

function isoOf(view: Pick<MonthView, 'year' | 'month'>, day: number): string {
  return `${view.year}-${pad(view.month + 1)}-${pad(day)}`;
}

export interface DatePickerProps {
  readonly open: boolean;
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  /** 草稿里的 ISO 日期。 */
  readonly value: string;
  readonly onPick: (date: string) => void;
  readonly onClose: () => void;
}

/**
 * 渲染月历面板：一行本地化标题加按周排列的日期格。
 * @param props - 开关、触发器、草稿日期、选择与关闭回调。
 * @returns 展开时的锚定面板，关闭时为 null。
 */
export function DatePicker({ open, anchorRef, value, onPick, onClose }: DatePickerProps): ReactNode {
  const refs = useRef(new Map<string, HTMLDivElement>());
  const valueRef = useRef(value);
  valueRef.current = value;
  const [view, setView] = useState<MonthView>(() => viewOf(value));
  const today = new Date();
  const todayIso = isoOf({ year: today.getFullYear(), month: today.getMonth() }, today.getDate());

  useEffect(() => {
    if (!open) {
      return;
    }
    setView(viewOf(valueRef.current));
  }, [open]);

  useEffect(() => {
    if (!open) {
      return;
    }
    refs.current.get(String(view.day))?.focus();
  }, [open, view]);

  const pick = (day: number): void => {
    setView((current) => ({ ...current, day }));
    onPick(isoOf(view, day));
  };

  const onCellKeyDown = (event: KeyboardEvent<HTMLDivElement>, day: number): void => {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      pick(day);
      return;
    }
    const step = STEP_BY_KEY[event.key] ?? 0;
    if (step === 0) {
      return;
    }
    event.preventDefault();
    const last = daysIn(view);
    setView((current) => ({ ...current, day: Math.min(Math.max(day + step, 1), last) }));
  };

  const first = new Date(Date.UTC(view.year, view.month, 1)).getUTCDay();
  const offset = (first + 6) % 7;
  const total = daysIn(view);
  const cellCount = Math.ceil((offset + total) / 7) * 7;
  const weeks = Array.from({ length: cellCount / 7 }, (_value, week) => week);
  const monthTitle = new Intl.DateTimeFormat(t('time.locale'), {
    month: 'long', year: 'numeric', timeZone: 'UTC',
  }).format(Date.UTC(view.year, view.month, 1));

  return (
    <PickerPopover open={open} anchorRef={anchorRef} label={t('timing.date')} className="ma-schedule-calendar" onClose={onClose}>
      <div className="ma-schedule-calendar__head">
        <button
          type="button"
          className="ma-schedule-calendar__nav"
          aria-label={t('timing.prevMonth')}
          onClick={() => { setView((current) => shiftMonth(current, -1)); }}
        >
          <ChevronRight size={14} style={{ transform: 'rotate(180deg)' }} />
        </button>
        <span className="ma-schedule-calendar__title" aria-live="polite">{monthTitle}</span>
        <button
          type="button"
          className="ma-schedule-calendar__nav"
          aria-label={t('timing.nextMonth')}
          onClick={() => { setView((current) => shiftMonth(current, 1)); }}
        >
          <ChevronDown size={14} style={{ transform: 'rotate(-90deg)' }} />
        </button>
      </div>
      <div className="ma-schedule-calendar__grid" role="grid" aria-label={monthTitle}>
        <div role="row" className="ma-schedule-calendar__week">
          {WEEKDAY_LABELS.map((label) => (
            <div key={label} role="columnheader" className="ma-schedule-calendar__weekday">{label}</div>
          ))}
        </div>
        {weeks.map((week) => (
          <div key={week} role="row" className="ma-schedule-calendar__week">
            {Array.from({ length: 7 }, (_value, column) => week * 7 + column - offset + 1).map((day) => (
              day < 1 || day > total
                ? <div key={day} role="gridcell" aria-hidden="true" className="ma-schedule-calendar__blank" />
                : (
                  <div
                    key={day}
                    ref={(element) => {
                      if (element === null) {
                        refs.current.delete(String(day));
                      } else {
                        refs.current.set(String(day), element);
                      }
                    }}
                    role="gridcell"
                    aria-selected={isoOf(view, day) === value}
                    aria-current={isoOf(view, day) === todayIso ? 'date' : undefined}
                    tabIndex={day === view.day ? 0 : -1}
                    className={[
                      'ma-schedule-calendar__cell',
                      isoOf(view, day) === value ? 'ma-schedule-calendar__cell--selected' : '',
                    ].filter(Boolean).join(' ')}
                    onClick={() => { pick(day); }}
                    onKeyDown={(event) => { onCellKeyDown(event, day); }}
                  >
                    {day}
                  </div>
                )
            ))}
          </div>
        ))}
      </div>
    </PickerPopover>
  );
}
