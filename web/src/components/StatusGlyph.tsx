import { CheckCircle2, Clock, Loader2, PauseCircle, RefreshCw, XCircle } from './Icons';

export type StatusKind =
  | 'running'
  | 'done'
  | 'todo'
  | 'waiting'
  | 'failed'
  | 'paused'
  | 'retry'
  | 'loading';

/** 兼容导出：10 帧旋转角度序列（供样例页预览使用）。 */
export const SPINNER_FRAMES = [
  '0',
  '1',
  '2',
  '3',
  '4',
  '5',
  '6',
  '7',
  '8',
  '9',
] as const;

/** 兼容导出：状态语义标识映射（实际渲染已全面升级为 SVG 矢量图标与柔和光晕指示器）。 */
export const STATUS_GLYPHS: Record<Exclude<StatusKind, 'loading'>, string> = {
  running: 'running',
  done: 'done',
  todo: 'todo',
  waiting: 'waiting',
  failed: 'failed',
  paused: 'paused',
  retry: 'retry',
};

export interface StatusGlyphProps {
  status: StatusKind;
  /** 运行中默认旋转，显式传 false 可改用静态圆点。 */
  spinning?: boolean;
  /** 指定静态帧号（仅用于样例展示），设置后以对应角度静态展示。 */
  frame?: number;
  label?: string;
  className?: string;
}

export function StatusGlyph({
  status,
  spinning = status === 'running',
  frame,
  label,
  className,
}: StatusGlyphProps) {
  const isAnimated = status === 'loading' || spinning;

  const classes = [
    'ma-glyph',
    `ma-glyph--${isAnimated ? 'loading' : status}`,
    className,
  ]
    .filter(Boolean)
    .join(' ');

  const renderGraphic = () => {
    if (isAnimated) {
      if (typeof frame === 'number') {
        const angle = (((frame % SPINNER_FRAMES.length) + SPINNER_FRAMES.length) % SPINNER_FRAMES.length) * 36;
        return (
          <Loader2
            size={14}
            strokeWidth={1.75}
            className="ma-glyph__spinner-static"
            style={{ transform: `rotate(${angle}deg)` }}
          />
        );
      }
      return <Loader2 size={14} strokeWidth={1.75} />;
    }

    switch (status) {
      case 'running':
        return <span className="ma-glyph__dot ma-glyph__dot--running" aria-hidden="true" />;
      case 'done':
        return <CheckCircle2 size={14} strokeWidth={1.75} />;
      case 'todo':
        return <span className="ma-glyph__ring" aria-hidden="true" />;
      case 'waiting':
        return <Clock size={14} strokeWidth={1.75} />;
      case 'failed':
        return <XCircle size={14} strokeWidth={1.75} />;
      case 'paused':
        return <PauseCircle size={14} strokeWidth={1.75} />;
      case 'retry':
        return <RefreshCw size={14} strokeWidth={1.75} />;
      default:
        return <span className="ma-glyph__ring" aria-hidden="true" />;
    }
  };

  return (
    <span
      className={classes}
      role={label ? 'img' : undefined}
      aria-label={label}
      aria-hidden={label ? undefined : true}
    >
      {renderGraphic()}
    </span>
  );
}
