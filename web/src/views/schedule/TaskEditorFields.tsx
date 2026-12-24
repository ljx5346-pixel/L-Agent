/**
 * 手动创建与就地编辑共用的任务表单字段。
 *
 * 移植自 DeepSeek Harness（DSH）packages/client/ui-schedule/src/client/TaskEditorFields.tsx
 * （MIT License, Copyright (c) 2026 DeepSeek）。布局按定稿设计：任务名称、任务内容、
 * 重复规则与运行时间并排、星期行、间隔/每月日期、日期与时钟选择器、时区、关联工作区、
 * 执行位置。规则联动与限制逐项沿用原版。
 */
import { useId, useRef, useState } from 'react';
import type { ReactNode } from 'react';
import type { ScheduleCatalogEntry } from '../../api/schedule';
import { Clock, FolderOpen } from '../../components';
import { ClockPicker } from './ClockPicker';
import { DatePicker } from './DatePicker';
import { t } from './copy';
import { frequencyChoices, initialCustomRule, isWeekdaysChoice } from './draft';
import type { FrequencyChoice, ProjectChoices, TaskEditorDraft } from './draft';
import type { FrequencyPreset } from './editorTiming';
import { rruleFromDraft } from './editorTiming';
import { formatScheduleFrequency, systemFrequencyZone } from './format';
import { RuleSelectRow, RuleStepper, RuleWeekdayRow, RuleZoneRow } from './RuleControls';
import type { MenuEntry } from './TaskMenu';

export interface TaskEditorFieldsProps {
  readonly draft: TaskEditorDraft;
  readonly onChange: (draft: TaskEditorDraft) => void;
  readonly projects: ProjectChoices;
  readonly disabled: boolean;
  /** 存储任务；新任务时省略。 */
  readonly original?: ScheduleCatalogEntry | undefined;
}

/** 执行位置文案：关联会话沿用存储目标的会话名，其余为新建会话的两种方式。 */
function targetLabel(target: TaskEditorDraft['target']): string {
  return t(target === 'session' ? 'host.currentConversation' : target === 'new_once' ? 'host.targetNewOnce' : 'host.targetNew');
}

/**
 * 渲染手动创建与就地编辑的字段区。
 * @param props - 当前草稿、变更回调、可选工作区、禁用状态与存储任务。
 * @returns 规则表单字段。
 */
export function TaskEditorFields({ draft, onChange, projects, disabled, original }: TaskEditorFieldsProps): ReactNode {
  const [dateOpen, setDateOpen] = useState(false);
  const [clockOpen, setClockOpen] = useState(false);
  const dateAnchor = useRef<HTMLButtonElement>(null);
  const clockAnchor = useRef<HTMLButtonElement>(null);
  const id = useId();
  const rowId = (name: string): string => `${id}-${name}`;
  const change = (patch: Partial<TaskEditorDraft>): void => { onChange({ ...draft, ...patch }); };
  const clock = draft.frequency === 'daily' ? `${draft.dailyTime}:00` : draft.start.slice(11);
  const currentSessionId = original?.target.kind === 'session' ? original.target.sessionId ?? '' : '';
  const frequencyZone = systemFrequencyZone();
  const weekdaysChoice = isWeekdaysChoice(draft);
  const choices = frequencyChoices();
  const frequencyValue: FrequencyChoice = weekdaysChoice ? 'weekdays' : draft.frequency;
  const frequencyLabel = t(choices.find((choice) => choice.id === frequencyValue)?.labelKey ?? 'rule.once');
  const frequencyItems: readonly MenuEntry[] = choices.map((choice) => ({ id: choice.id, label: t(choice.labelKey) }));
  const workspaceItems: readonly MenuEntry[] = projects.items.length === 0
    ? [{ id: '', label: t('host.ungrouped'), disabled: true }]
    : projects.items.map((choice) => ({
      id: choice.value,
      label: (
        <span className="ma-schedule-workspace-item">
          <span>{choice.label}</span>
          <span className="ma-schedule-workspace-path">{choice.value}</span>
        </span>
      ),
    }));
  const targetItems: readonly MenuEntry[] = [
    ...(currentSessionId === '' ? [] : [{ id: 'session', label: targetLabel('session') }]),
    ...(['new_once', 'new'] as const).map((value) => ({
      id: value,
      label: (
        <span className="ma-schedule-target-item">
          <span>{targetLabel(value)}</span>
          <span className="ma-schedule-target-description">
            {t(value === 'new_once' ? 'host.targetNewOnceHelp' : 'host.targetNewHelp')}
          </span>
        </span>
      ),
    })),
  ];

  return (
    <fieldset
      disabled={disabled}
      className="ma-schedule-editor"
      onKeyDownCapture={(event) => {
        if (event.key !== 'Escape' || event.defaultPrevented || (!dateOpen && !clockOpen)) {
          return;
        }
        event.preventDefault();
        event.stopPropagation();
        if (dateOpen) {
          setDateOpen(false);
          dateAnchor.current?.focus();
        } else {
          setClockOpen(false);
          clockAnchor.current?.focus();
        }
      }}
    >
      <label className="ma-schedule-field">
        {t('detail.name')}
        <input
          value={draft.title}
          maxLength={120}
          aria-required
          placeholder={t('detail.namePlaceholder')}
          onChange={(event) => { change({ title: event.target.value }); }}
        />
      </label>
      <label className="ma-schedule-field">
        {t('detail.instruction')}
        <textarea
          className="ma-schedule-instruction"
          aria-required
          placeholder={t('detail.instructionPlaceholder')}
          value={draft.prompt}
          onChange={(event) => { change({ prompt: event.target.value }); }}
        />
      </label>

      <div className="ma-schedule-rule-rows">
        <RuleSelectRow
          label={t('host.target')}
          value={draft.target}
          current={targetLabel(draft.target)}
          disabled={disabled}
          listClassName="ma-schedule-target-menu"
          items={targetItems}
          onChange={(value) => {
            change({
              target: value as TaskEditorDraft['target'],
              sessionId: value === 'session' ? currentSessionId : draft.sessionId,
              cwd: value === 'session' ? '' : draft.target === 'session' ? projects.defaultCwd : draft.cwd,
            });
          }}
        />
        {draft.target !== 'session' && (
          <RuleSelectRow
            label={t('host.project')}
            value={draft.cwd}
            disabled={disabled}
            current={projects.items.find((choice) => choice.value === draft.cwd)?.label ?? (draft.cwd || t('host.ungrouped'))}
            listClassName="ma-schedule-workspace-menu"
            items={workspaceItems}
            onChange={(cwd) => { change({ cwd }); }}
          />
        )}
      </div>

      <section className="ma-schedule-field" aria-label={t('rule.title')}>
        <h3>{t('rule.title')}</h3>
        <div className="ma-schedule-rule-rows">
          <RuleSelectRow
            label={t('rule.repeat')}
            value={frequencyValue}
            disabled={disabled}
            items={frequencyItems}
            current={frequencyLabel}
            onChange={(value) => {
              const frequency: FrequencyPreset = value === 'weekdays' ? 'weekly' : value as FrequencyPreset;
              change({
                frequency,
                ...(value === 'weekdays' ? { weekdays: [1, 2, 3, 4, 5] } : {}),
                ...(frequency === 'advanced' ? { rrule: initialCustomRule(draft, original === undefined) } : {}),
              });
            }}
          />
          {draft.frequency !== 'once' && draft.frequency !== 'advanced' && (
            <div className="ma-schedule-rule-row">
              <label className="ma-schedule-rule-label" htmlFor={rowId('interval')}>{t('host.interval')}</label>
              <RuleStepper
                id={rowId('interval')}
                min={1}
                max={Number.MAX_SAFE_INTEGER}
                value={Number(draft.interval)}
                disabled={disabled}
                increaseLabel={t('timing.intervalIncrease')}
                decreaseLabel={t('timing.intervalDecrease')}
                onChange={(value) => { change({ interval: String(value) }); }}
              />
            </div>
          )}
          {draft.frequency === 'weekly' && (
            <RuleWeekdayRow
              weekdays={draft.weekdays}
              disabled={disabled}
              rowId={rowId}
              onToggle={(day) => {
                change({
                  weekdays: draft.weekdays.includes(day)
                    ? draft.weekdays.filter((value) => value !== day)
                    : [...draft.weekdays, day].sort((left, right) => left - right),
                });
              }}
            />
          )}
          {draft.frequency === 'monthly' && (
            <div className="ma-schedule-rule-row">
              <label className="ma-schedule-rule-label" htmlFor={rowId('monthDay')}>{t('host.monthDay')}</label>
              <RuleStepper
                id={rowId('monthDay')}
                min={1}
                max={31}
                value={draft.monthDay}
                disabled={disabled}
                increaseLabel={t('timing.intervalIncrease')}
                decreaseLabel={t('timing.intervalDecrease')}
                onChange={(value) => { change({ monthDay: value }); }}
              />
            </div>
          )}
          {draft.frequency === 'once' && (
            <div className="ma-schedule-rule-row">
              <label className="ma-schedule-rule-label" htmlFor={rowId('date')}>{t('timing.date')}</label>
              <button
                ref={dateAnchor}
                id={rowId('date')}
                type="button"
                disabled={disabled}
                className="ma-schedule-rule-input ma-schedule-picker-trigger"
                aria-label={t('timing.date')}
                aria-haspopup="dialog"
                aria-expanded={dateOpen}
                onClick={() => { setDateOpen(true); }}
              >
                <span>{draft.start.slice(0, 10).replace(/-/g, '/')}</span>
                <FolderOpen size={14} className="ma-schedule-picker-icon" />
              </button>
              <DatePicker
                open={dateOpen && !disabled}
                anchorRef={dateAnchor}
                value={draft.start.slice(0, 10)}
                onPick={(date) => {
                  change({ start: `${date}T${clock}` });
                  setDateOpen(false);
                }}
                onClose={() => { setDateOpen(false); }}
              />
            </div>
          )}
          {draft.frequency !== 'advanced' && draft.frequency !== 'minutely' && draft.frequency !== 'hourly' && (
            <div className="ma-schedule-rule-row">
              <label className="ma-schedule-rule-label" htmlFor={rowId('time')}>{t('timing.time')}</label>
              <button
                ref={clockAnchor}
                id={rowId('time')}
                type="button"
                disabled={disabled}
                className="ma-schedule-rule-input ma-schedule-picker-trigger"
                aria-label={t('timing.time')}
                aria-haspopup="dialog"
                aria-expanded={clockOpen}
                onClick={() => { setClockOpen(true); }}
              >
                <span>{clock}</span>
                <Clock size={14} className="ma-schedule-picker-icon" />
              </button>
              <ClockPicker
                open={clockOpen && !disabled}
                anchorRef={clockAnchor}
                value={clock}
                seconds={draft.frequency !== 'daily'}
                onPick={(time) => {
                  change(draft.frequency === 'daily'
                    ? { dailyTime: time.slice(0, 5) }
                    : { start: `${draft.start.slice(0, 10)}T${time}` });
                }}
                onClose={() => { setClockOpen(false); }}
              />
            </div>
          )}
          {(draft.frequency !== 'advanced'
            || (draft.rrule.trim() !== '' && !draft.rrule.trimStart().startsWith('DTSTART'))) && (
            <RuleZoneRow
              value={draft.timeZone}
              disabled={disabled}
              onChange={(timeZone) => { change({ timeZone }); }}
            />
          )}
        </div>
      </section>

      {draft.frequency === 'advanced' && (
        <div className="ma-schedule-field">
          {original !== undefined && original.kind !== 'rrule' && original.kind !== 'cron' && draft.rrule === ''
            && <p>{formatScheduleFrequency(original, frequencyZone)}</p>}
          <label className="ma-schedule-field">
            {t('host.customRule')}
            <textarea
              className="ma-schedule-instruction"
              value={draft.rrule}
              onChange={(event) => { change({ rrule: event.target.value }); }}
            />
          </label>
        </div>
      )}
    </fieldset>
  );
}

/** 供详情在切到自定义模式时生成默认规则文本，避免详情层重复引入编辑器模块。 */
export function defaultCustomRule(draft: TaskEditorDraft): string {
  return rruleFromDraft(draft);
}
