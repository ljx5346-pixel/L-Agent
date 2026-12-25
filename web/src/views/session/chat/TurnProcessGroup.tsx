import { useState } from 'react';
import { ChevronDown, Loader2 } from '../../../components';
import { formatDurationLabel, type ProcessGroup, type ProcessStep } from '../model';
import { ReasoningRow } from './ReasoningRow';
import { ToolCallCard, summarizeStep } from './ToolCallCard';
import './TurnProcessGroup.css';

export type TurnDetailMode = 'compact' | 'detailed';

export interface TurnProcessGroupProps {
  group: ProcessGroup;
  active?: boolean;
  /** 精简模式默认折叠过程组，详细模式默认展开每条步骤。 */
  detailMode: TurnDetailMode;
  onPreviewImage?: (src: string, alt: string) => void;
  className?: string;
}

function stepKey(step: ProcessStep): string {
  return `${step.type}-${step.id}`;
}

export function TurnProcessGroup({
  group,
  active = false,
  detailMode,
  onPreviewImage,
  className,
}: TurnProcessGroupProps) {
  const hasFailure = group.failedCount > 0;
  // null 表示尚未手动切换，此时精简模式折叠、详细模式或存在失败时展开；手动切换后流式更新不再覆盖。
  const [open, setOpen] = useState<boolean | null>(null);
  const [openMap, setOpenMap] = useState<Readonly<Record<string, boolean>>>({});
  const steps = group.steps;
  if (!steps.length) return null;
  const expanded = open ?? (detailMode === 'detailed' || hasFailure);
  const seconds = Math.round(group.totalDurationMs / 1000);
  const duration = seconds >= 60
    ? Math.floor(seconds / 60) + ' 分 ' + seconds % 60 + ' 秒'
    : formatDurationLabel(group.totalDurationMs);
  const toolSteps = steps.filter((step) => step.type === 'tool');
  const approvalLabels = toolSteps
    .map((step) => step.approvalLabel ?? '')
    .filter((label) => label !== '');
  const approvalSummary = [...new Set(approvalLabels)];
  // 头部一行说明当前动作（运行中）或做过哪些动作（结束后）。
  const current = [...steps].reverse().find((step) =>
    step.type === 'tool' ? step.status === 'running' : step.live);
  const activeText = current === undefined ? '正在处理' : current.type === 'tool' ? '正在执行' : '正在思考';
  const histogram = new Map<string, number>();
  for (const step of toolSteps) {
    histogram.set(step.toolName, (histogram.get(step.toolName) ?? 0) + 1);
  }
  const actions = [...histogram].map(([name, count]) => (count > 1 ? `${name} ×${count}` : name)).join('  ');
  const isStepOpen = (step: ProcessStep): boolean => {
    const override = openMap[stepKey(step)];
    if (override !== undefined) {
      return override;
    }
    // 失败步骤默认展开，错误信息无需再逐层查找。
    return detailMode === 'detailed' || (step.type === 'tool' && step.status === 'failed');
  };

  const setStepOpen = (step: ProcessStep, open: boolean) => {
    setOpenMap((prev) => ({ ...prev, [stepKey(step)]: open }));
  };

  return (
    <section className={['ma-process', className].filter(Boolean).join(' ')}>
      <button
        type="button"
        className={`ma-process__summary${hasFailure ? ' ma-process__summary--failed' : ''}`}
        aria-expanded={expanded}
        onClick={() => {
          setOpen(!expanded);
        }}
      >
        <span className="ma-process__summary-main">
          {active ? <Loader2 size={13} /> : null}
          <span className="ma-process__summary-text">
            {active ? activeText : toolSteps.length > 0 ? '工作过程' : '思考'}
          </span>
          {active && current?.type === 'tool' && (
            <span className="ma-process__current">
              <b>{current.toolName}</b> {summarizeStep(current)}
            </span>
          )}
          {!active && actions !== '' && <span className="ma-process__actions">{actions}</span>}
          {!active && group.totalDurationMs >= 1000 && <span className="ma-process__duration">{duration}</span>}
          {active && toolSteps.length > 0 && <span className="ma-process__count">第 {toolSteps.length} 步</span>}
        </span>
        {hasFailure && <span className="ma-process__failed">{group.failedCount} 项失败</span>}
        {approvalSummary.length > 0 && <span className="ma-process__approval">审批 · {approvalSummary.join(' / ')}</span>}
        <ChevronDown size={14} />
      </button>
      {hasFailure && !expanded && (
        <div className="ma-process__failures">
          {toolSteps.map((step) => {
            if (step.status !== 'failed') {
              return null;
            }
            const firstLine = step.resultContent.replace(/\r/g, '').split('\n').find((line) => line.trim() !== '') ?? '';
            return (
              <div key={stepKey(step)} className="ma-process__failure">
                <span className="ma-process__failure-name">{step.toolName}</span>
                <span className="ma-process__failure-text">{firstLine.trim() || '执行失败'}</span>
              </div>
            );
          })}
        </div>
      )}
      {expanded && <div className="ma-process__steps">
        {steps.map((step) => {
          if (step.type === 'reasoning') {
            return (
              <ReasoningRow
                key={stepKey(step)}
                text={step.text}
                running={step.live}
                durationMs={step.durationMs}
                startedAt={step.startedAt}
                open={isStepOpen(step)}
                onOpenChange={(open) => setStepOpen(step, open)}
                onPreviewImage={onPreviewImage}
              />
            );
          }
          return (
            <ToolCallCard
              key={stepKey(step)}
              step={step}
              open={isStepOpen(step)}
              onOpenChange={(open) => setStepOpen(step, open)}
            />
          );
        })}
      </div>}
    </section>
  );
}
