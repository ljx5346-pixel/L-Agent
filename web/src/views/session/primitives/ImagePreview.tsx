import { useState } from 'react';
import './ImagePreview.css';

export interface ImagePreviewProps {
  src: string;
  alt: string;
  onPreview?: () => void;
}

export function ImagePreview({ src, alt, onPreview }: ImagePreviewProps) {
  return <Preview key={src} src={src} alt={alt} onPreview={onPreview} />;
}

function Preview({ src, alt, onPreview }: ImagePreviewProps) {
  const [state, setState] = useState<'loading' | 'ready' | 'error'>('loading');
  return <button type="button" className="session-image-preview" onClick={onPreview} aria-label={`预览 ${alt}`}>
    {state !== 'error' && <img src={src} alt={alt} loading="lazy" onLoad={() => setState('ready')} onError={() => setState('error')} />}
    {state !== 'ready' && <span role="status">{state === 'loading' ? '加载中…' : '图片加载失败'}</span>}
    {state === 'ready' && <span className="session-image-preview__zoom" aria-hidden="true">⌕</span>}
  </button>;
}
