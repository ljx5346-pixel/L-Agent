import { createPortal } from 'react-dom';
import './DropOverlay.css';

export interface DropOverlayProps { disabled?: boolean; title?: string; description?: string }
export function DropOverlay({ disabled = false, title = '拖放文件到此处', description }: DropOverlayProps) {
  return createPortal(<div className="session-drop-overlay" role="status"><div><strong>{title}</strong>{!disabled && description && <p>{description}</p>}</div></div>, document.body);
}
