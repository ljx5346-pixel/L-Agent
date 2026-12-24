/**
 * 三列时钟选择器：时、分，可选秒。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/ClockPicker.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。面板只负责面板本身：
 * 行渲染显示当前值的只读触发器，行的 Escape 处理负责关闭并把焦点交还。
 */
import { useEffect, useRef, useState } from 'react';
import type { KeyboardEvent, ReactNode, RefObject } from 'react';
import { PickerPopover } from './PickerPopover';
import { t } from './copy';

function padded(count: number): readonly string[] {
  return Array.from({ length: count }, (_value, index) => String(index).padStart(2, '0'));
}

const COLUMNS = [
  { label: '时', options: padded(24) },
  { label: '分', options: padded(60) },
  { label: '秒', options: padded(60) },
] as const;

const CLOCK = /^(\d{2}):(\d{2})(?::(\d{2}))?/;

/**
 * 把任意时钟文本规整为一次选择所基于的 `HH:MM:SS`。
 * @param value - 草稿里的时钟文本。
 * @returns 整秒时钟；无法识别时从零点开始。
 */
function clockBase(value: string): string {
  const match = CLOCK.exec(value);
  return match === null ? '00:00:00' : `${match[1]}:${match[2]}:${match[3] ?? '00'}`;
}

type ClockColumnIndex = 0 | 1 | 2;
const COLUMN_INDICES: readonly ClockColumnIndex[] = [0, 1, 2];

function columnIndex(clock: string, column: ClockColumnIndex): number {
  const options = COLUMNS[column].options;
  const start = column === 0 ? 0 : column * 3;
  return Math.max(0, options.indexOf(clock.slice(start, start + 2)));
}

interface ClockCursor {
  readonly column: number;
  readonly index: number;
}

export interface ClockPickerProps {
  readonly open: boolean;
  readonly anchorRef: RefObject<HTMLButtonElement | null>;
  /** 草稿里的时钟文本。 */
  readonly value: string;
  /** 选定一个 `HH:MM:SS` 时钟。 */
  readonly onPick: (time: string) => void;
  readonly onClose: () => void;
  /** 是否提供秒列；每日规则只有时与分，选择后保留草稿原有秒。 */
  readonly seconds?: boolean;
}

/**
 * 渲染时钟面板：时、分、可选秒各为一列可滚动列表。
 * @param props - 开关、触发器、草稿时钟、选择与关闭回调、秒列开关。
 * @returns 展开时的锚定面板，关闭时为 null。
 */
export function ClockPicker({ open, anchorRef, value, onPick, onClose, seconds = true }: ClockPickerProps): ReactNode {
  const columns = seconds ? COLUMNS : COLUMNS.slice(0, 2);
  const refs = useRef(new Map<string, HTMLDivElement>());
  const valueRef = useRef(value);
  valueRef.current = value;
  const base = clockBase(value);
  const picked = [base.slice(0, 2), base.slice(3, 5), base.slice(6, 8)];
  // 每列只保留一个可聚焦项（当前值所在行），方向键再从它开始移动。
  const columnIndices = COLUMN_INDICES.map((column) => columnIndex(base, column));
  const [cursor, setCursor] = useState<ClockCursor>({ column: 0, index: columnIndex(base, 0) });

  useEffect(() => {
    if (!open) {
      return;
    }
    setCursor({ column: 0, index: columnIndex(clockBase(valueRef.current), 0) });
    for (const column of COLUMN_INDICES) {
      refs.current.get(`${column}:${columnIndex(clockBase(valueRef.current), column)}`)
        ?.scrollIntoView({ block: 'nearest' });
    }
  }, [open]);

  useEffect(() => {
    if (!open) {
      return;
    }
    refs.current.get(`${cursor.column}:${cursor.index}`)?.focus();
  }, [open, cursor]);

  const pick = (column: number, option: string, index: number): void => {
    setCursor({ column, index });
    const next = [...picked];
    next[column] = option;
    onPick(next.join(':'));
  };

  const onOptionKeyDown = (
    event: KeyboardEvent<HTMLDivElement>, column: number, index: number, option: string, count: number,
  ): void => {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      pick(column, option, index);
      return;
    }
    if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      event.preventDefault();
      const next = columns[column + (event.key === 'ArrowRight' ? 1 : -1)];
      if (next === undefined) {
        return;
      }
      // 各列选项数不同，跨列时把行号收进目标列的范围内。
      const target = columns.indexOf(next);
      setCursor({ column: target, index: Math.min(index, next.options.length - 1) });
      return;
    }
    if (event.key === 'Home' || event.key === 'End') {
      event.preventDefault();
      setCursor({ column, index: event.key === 'Home' ? 0 : count - 1 });
      return;
    }
    if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') {
      return;
    }
    event.preventDefault();
    const step = event.key === 'ArrowDown' ? 1 : -1;
    setCursor({ column, index: Math.min(Math.max(index + step, 0), count - 1) });
  };

  return (
    <PickerPopover open={open} anchorRef={anchorRef} label={t('timing.time')} className="ma-schedule-clock" onClose={onClose}>
      {columns.map((column, at) => (
        <div key={column.label} role="listbox" aria-label={column.label} className="ma-schedule-clock__column">
          {column.options.map((option, index) => (
            <div
              key={option}
              ref={(element) => {
                const key = `${at}:${index}`;
                if (element === null) {
                  refs.current.delete(key);
                } else {
                  refs.current.set(key, element);
                }
              }}
              role="option"
              aria-selected={option === picked[at]}
              tabIndex={(cursor.column === at ? cursor.index : columnIndices[at]) === index ? 0 : -1}
              className={[
                'ma-schedule-clock__option',
                option === picked[at] ? 'ma-schedule-clock__option--selected' : '',
              ].filter(Boolean).join(' ')}
              onClick={() => { pick(at, option, index); }}
              onKeyDown={(event) => { onOptionKeyDown(event, at, index, option, column.options.length); }}
            >
              <span className="ma-schedule-clock__option-label">{option}</span>
            </div>
          ))}
        </div>
      ))}
    </PickerPopover>
  );
}
