/**
 * 任务规则表单共用的行控件：选择行、时区搜索行、星期行与整数步进器。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/RuleSelectRow.tsx
 * 与 TaskRuleControls.tsx（MIT License, Copyright (c) 2026 DeepSeek）。
 */
import { useId, useMemo, useState } from 'react';
import type { CSSProperties, ReactNode } from 'react';
import { ChevronDown } from '../../components';
import { SelectTrigger, TaskMenu } from './TaskMenu';
import type { MenuEntry } from './TaskMenu';
import { zoneChoices, zoneName } from './format';
import { t } from './copy';

/** 最多记住的最近使用时区数。 */
const RECENT_LIMIT = 5;
const RECENT_STORAGE_KEY = 'myagent.schedule.recent-time-zones.v1';

function defaultRecentZones(system: string): readonly string[] {
  return [...new Set([system, 'UTC'])];
}

function loadRecentTimeZones(system: string): readonly string[] {
  if (typeof localStorage === 'undefined') {
    return defaultRecentZones(system);
  }
  try {
    const raw = localStorage.getItem(RECENT_STORAGE_KEY);
    if (raw === null) {
      return defaultRecentZones(system);
    }
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) {
      return defaultRecentZones(system);
    }
    const zones = [...new Set(parsed.filter((value): value is string => typeof value === 'string' && value !== ''))];
    return zones.length === 0 ? defaultRecentZones(system) : zones.slice(0, RECENT_LIMIT);
  } catch {
    return defaultRecentZones(system);
  }
}

function rememberTimeZone(recent: readonly string[], zone: string): readonly string[] {
  const next = [zone, ...recent.filter((value) => value !== zone)].slice(0, RECENT_LIMIT);
  if (typeof localStorage !== 'undefined') {
    try {
      localStorage.setItem(RECENT_STORAGE_KEY, JSON.stringify(next));
    } catch {
      // 隐私模式或存储写满时不应阻断规则编辑。
    }
  }
  return next;
}

export interface RuleSelectRowProps {
  readonly label: string;
  readonly value: string;
  readonly current: string;
  readonly items: readonly MenuEntry[];
  readonly disabled: boolean;
  readonly onChange: (value: string) => void;
  readonly onDismiss?: () => void;
  readonly header?: ReactNode;
  readonly listClassName?: string | undefined;
}

/**
 * 一条带标签的下拉选择行，沿用任务详情的触发器、portal 与键盘行为。
 * @param props - 标签、当前值、选项与变更回调。
 * @returns 规则行控件。
 */
export function RuleSelectRow({
  label, value, current, items, disabled, onChange, onDismiss, header, listClassName,
}: RuleSelectRowProps): ReactNode {
  const [open, setOpen] = useState(false);
  const close = (): void => {
    setOpen(false);
    onDismiss?.();
  };
  return (
    <TaskMenu
      className="ma-schedule-rule-row"
      open={open && !disabled}
      onClose={close}
      items={items}
      selectedId={value}
      align="end"
      portal
      header={header}
      listClassName={listClassName}
      onSelect={(id) => { close(); onChange(id); }}
      anchor={(
        <SelectTrigger
          label={label}
          value={value}
          current={current}
          disabled={disabled}
          expanded={open && !disabled}
          onClick={() => { if (open) { close(); } else { setOpen(true); } }}
        />
      )}
    />
  );
}

export interface RuleZoneRowProps {
  readonly value: string;
  readonly disabled: boolean;
  readonly onChange: (value: string) => void;
}

/**
 * 可搜索的时区选择行，带最近使用项。
 * @param props - 当前时区与变更回调。
 * @returns 时区规则行。
 */
export function RuleZoneRow({ value, disabled, onChange }: RuleZoneRowProps): ReactNode {
  const systemZone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const [query, setQuery] = useState('');
  const [recent, setRecent] = useState<readonly string[]>(() => loadRecentTimeZones(systemZone));
  const id = useId();
  const catalog = useMemo(() => {
    const byLabel = new Map<string, { id: string; label: string; zones: string[] }>();
    const at = Date.now();
    for (const zone of zoneChoices(value, systemZone, at)) {
      const label = zoneName(zone, systemZone, at);
      const existing = byLabel.get(label);
      if (existing === undefined) {
        byLabel.set(label, { id: zone, label, zones: [zone] });
      } else {
        existing.zones.push(zone);
        if (zone === value) {
          existing.id = zone;
        }
      }
    }
    return [...byLabel.values()];
  }, [value, systemZone]);
  const normalized = query.trim().toLocaleLowerCase(t('time.locale'));
  const matches = catalog
    .filter((item) => `${item.zones.join(' ')} ${item.label}`.toLocaleLowerCase(t('time.locale')).includes(normalized))
    .map((item) => ({
      ...item,
      id: item.zones.find((zone) => zone.toLocaleLowerCase(t('time.locale')) === normalized) ?? item.id,
    }));
  const recentItems = normalized === ''
    ? recent.flatMap((zone) => {
      const item = catalog.find((candidate) => candidate.zones.includes(zone));
      return item === undefined ? [] : [{ ...item, id: zone }];
    }).filter((item, index, items) => items.findIndex((candidate) => candidate.label === item.label) === index)
    : [];
  const available = matches.filter((item) => !recentItems.some((candidate) => candidate.label === item.label));
  const items: readonly MenuEntry[] = recentItems.length === 0
    ? available
    : available.length === 0
      ? recentItems
      : [...recentItems, { type: 'separator', id: `${id}-recent` }, ...available];
  return (
    <RuleSelectRow
      label={t('timing.zone')}
      value={value}
      current={zoneName(value, systemZone)}
      disabled={disabled}
      onDismiss={() => { setQuery(''); }}
      items={items.length === 0 ? [{ id: `${id}-empty`, label: t('timing.zoneNoResults'), disabled: true }] : items}
      listClassName="ma-schedule-zone-menu"
      header={(
        <input
          className="ma-schedule-zone-search"
          type="search"
          value={query}
          data-menu-field=""
          placeholder={t('timing.zoneSearch')}
          aria-label={t('timing.zoneSearch')}
          onChange={(event) => { setQuery(event.target.value); }}
        />
      )}
      onChange={(zone) => {
        setQuery('');
        setRecent((current) => rememberTimeZone(current, zone));
        onChange(zone);
      }}
    />
  );
}

const WEEKDAYS = [1, 2, 3, 4, 5, 6, 7] as const;
const WEEKDAY_LABELS = ['一', '二', '三', '四', '五', '六', '日'] as const;

export interface RuleWeekdayRowProps {
  /** 当前选中的 ISO 星期（周一为 1）。 */
  readonly weekdays: readonly number[];
  readonly disabled: boolean;
  readonly rowId: (name: string) => string;
  readonly onToggle: (weekday: 1 | 2 | 3 | 4 | 5 | 6 | 7) => void;
}

/**
 * 每周规则的星期选择行：每天一个可切换的按钮。
 * @param props - 已选星期与切换回调。
 * @returns 带标签的星期行。
 */
export function RuleWeekdayRow({ weekdays, disabled, rowId, onToggle }: RuleWeekdayRowProps): ReactNode {
  return (
    <div className="ma-schedule-rule-row">
      <span className="ma-schedule-rule-label" id={rowId('weekday')}>{t('rule.weekday')}</span>
      <div className="ma-schedule-weekdays" role="group" aria-labelledby={rowId('weekday')}>
        {WEEKDAYS.map((weekday, index) => {
          const selected = weekdays.includes(weekday);
          const label = WEEKDAY_LABELS[index] as string;
          return (
            <button
              key={weekday}
              type="button"
              className={['ma-schedule-weekday', selected ? 'ma-schedule-weekday--active' : ''].filter(Boolean).join(' ')}
              disabled={disabled}
              aria-pressed={selected}
              aria-label={t('rule.weekdayOption', { weekday: label })}
              onClick={() => { onToggle(weekday); }}
            >
              {label}
            </button>
          );
        })}
      </div>
    </div>
  );
}

export interface RuleStepperProps {
  /** 行标签指向的控件标识。 */
  readonly id: string;
  readonly min: number;
  readonly max: number;
  readonly value: number;
  readonly disabled: boolean;
  readonly increaseLabel: string;
  readonly decreaseLabel: string;
  readonly onChange: (value: number) => void;
}

/**
 * 规则表单的整数步进器（重复间隔、每月日期）。取值夹在边界内，
 * 空输入或小数不落值，使已填写的规则在每次编辑后仍然合法。
 * @param props - 边界、当前值、禁用状态、箭头标签与回调。
 * @returns 步进器控件。
 */
export function RuleStepper({
  id, min, max, value, disabled, increaseLabel, decreaseLabel, onChange,
}: RuleStepperProps): ReactNode {
  const clamp = (next: number): number => Math.min(max, Math.max(min, next));
  return (
    <span className="ma-schedule-stepper" style={{ '--ma-stepper-digits': String(value).length } as CSSProperties}>
      <input
        id={id}
        className="ma-schedule-rule-input ma-schedule-stepper__input"
        type="number"
        min={min}
        max={max}
        step={1}
        disabled={disabled}
        value={value}
        onChange={(event) => {
          const next = Number(event.target.value);
          if (event.target.value === '' || !Number.isSafeInteger(next)) {
            return;
          }
          onChange(clamp(next));
        }}
      />
      <span className="ma-schedule-stepper__arrows">
        <button
          type="button"
          className="ma-schedule-stepper__arrow"
          aria-label={increaseLabel}
          disabled={disabled || value >= max}
          onClick={() => { onChange(clamp(value + 1)); }}
        >
          <ChevronDown size={9} style={{ transform: 'rotate(180deg)' }} />
        </button>
        <button
          type="button"
          className="ma-schedule-stepper__arrow"
          aria-label={decreaseLabel}
          disabled={disabled || value <= min}
          onClick={() => { onChange(clamp(value - 1)); }}
        >
          <ChevronDown size={9} />
        </button>
      </span>
    </span>
  );
}
