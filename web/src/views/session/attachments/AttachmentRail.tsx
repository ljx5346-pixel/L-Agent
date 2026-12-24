import { ImagePreview } from '../primitives/ImagePreview';
import { FileCard } from './FileCard';
import type { PendingAttachment } from './types';
import './AttachmentRail.css';

export interface AttachmentRailProps { attachments: PendingAttachment[]; onRemove: (id: string) => void; onPreview: (index: number) => void }
export function AttachmentRail({ attachments, onRemove, onPreview }: AttachmentRailProps) {
  const images = attachments.filter(item => item.mimeType.startsWith('image/'));
  return <div className="session-attachment-rail">{attachments.map(item => item.mimeType.startsWith('image/')
    ? <div key={item.id} className="session-attachment-rail__image"><ImagePreview src={item.previewUrl} alt={item.name} onPreview={() => onPreview(images.indexOf(item))} /><button type="button" aria-label={`移除 ${item.name}`} onClick={() => onRemove(item.id)}>×</button></div>
    : <FileCard key={item.id} name={item.name} bytes={item.size} onRemove={() => onRemove(item.id)} />)}</div>;
}
