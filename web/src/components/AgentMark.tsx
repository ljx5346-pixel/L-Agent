/**
 * L 品牌标识（D 方案 · 精密坐标标尺与原点星芒）。
 * 颜色严格绑定设计令牌，随深/浅皮肤自动切换。
 */
export function AgentMark({ size = 24 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 32 32"
      fill="none"
      aria-hidden="true"
      style={{ flexShrink: 0, display: 'block' }}
    >
      {/* 圆角底板 */}
      <rect
        x="1"
        y="1"
        width="30"
        height="30"
        rx="8"
        fill="var(--panel)"
        stroke="var(--border-strong)"
        strokeWidth="1.2"
      />
      {/* 内侧次级折角 */}
      <path
        d="M13.2 12.2 V18.8 H19.8"
        stroke="var(--accent)"
        strokeOpacity="0.65"
        strokeWidth="1.4"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      {/* 主坐标 L 轴 */}
      <path
        d="M9.5 7.5 V22.5 H24.5"
        stroke="var(--text)"
        strokeWidth="2"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      {/* 端帽 */}
      <line
        x1="7.5"
        y1="7.5"
        x2="11.5"
        y2="7.5"
        stroke="var(--text)"
        strokeWidth="1.7"
        strokeLinecap="round"
      />
      <line
        x1="24.5"
        y1="20.5"
        x2="24.5"
        y2="24.5"
        stroke="var(--text)"
        strokeWidth="1.7"
        strokeLinecap="round"
      />
      {/* 中段刻度 */}
      <line
        x1="8"
        y1="14.5"
        x2="11"
        y2="14.5"
        stroke="var(--accent)"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
      <line
        x1="17.5"
        y1="21"
        x2="17.5"
        y2="24"
        stroke="var(--accent)"
        strokeWidth="1.5"
        strokeLinecap="round"
      />
      {/* 原点四角星芒 */}
      <path
        d="M9.5 18.8 C9.9 21.1 10.9 22.1 13.2 22.5 C10.9 22.9 9.9 23.9 9.5 26.2 C9.1 23.9 8.1 22.9 5.8 22.5 C8.1 22.1 9.1 21.1 9.5 18.8 Z"
        fill="var(--accent)"
      />
      <circle cx="9.5" cy="22.5" r="1.15" fill="var(--text)" />
    </svg>
  );
}
