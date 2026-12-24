import { useState } from 'react';
import { ImageLightbox } from '../primitives/ImageLightbox';
import { ImagePreview } from '../primitives/ImagePreview';
import { FileCard } from './FileCard';
import type { SessionAttachmentView } from './types';
import './MessageImages.css';

export function MessageImages({ attachments }: { attachments: SessionAttachmentView[] }) {
  const [index, setIndex] = useState<number | null>(null);
  const images = attachments.filter(item => item.mimeType.startsWith('image/'));
  return <div className="session-message-attachments">
    <div className="session-message-images">{images.map((item, i) => <ImagePreview key={item.id} src={item.url} alt={item.name} onPreview={() => setIndex(i)} />)}</div>
    {attachments.filter(item => !item.mimeType.startsWith('image/')).map(item => <FileCard key={item.id} name={item.name} bytes={item.size} />)}
    {index !== null && <ImageLightbox images={images.map(item => ({ src: item.url, name: item.name }))} initialIndex={index} onClose={() => setIndex(null)} />}
  </div>;
}
