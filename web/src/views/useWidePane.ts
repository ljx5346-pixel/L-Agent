import { useEffect, useRef, useState } from 'react';

/** 停靠和浮动窗口独立缩放，按面板实际宽度决定详情是否可以常驻。 */
export function useWidePane() {
  const paneRef = useRef<HTMLDivElement>(null);
  const [wide, setWide] = useState(false);

  useEffect(() => {
    const pane = paneRef.current;
    if (!pane) return;
    const observer = new ResizeObserver(([entry]) => {
      // 主列表保留约 850 像素，详情及间距至少需要 430 像素。
      if (entry) setWide(entry.contentRect.width >= 1280);
    });
    observer.observe(pane);
    return () => observer.disconnect();
  }, []);

  return { paneRef, wide };
}
