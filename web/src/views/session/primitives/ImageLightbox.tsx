import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import './ImageLightbox.css';

export interface LightboxImage { src: string; name: string }
export interface ImageLightboxProps { images: LightboxImage[]; initialIndex?: number; onClose: () => void }
export function ImageLightbox({ images, initialIndex = 0, onClose }: ImageLightboxProps) {
  const [index, setIndex] = useState(Math.max(0, Math.min(initialIndex, images.length - 1)));
  const [zoom, setZoom] = useState(1);
  const [offset, setOffset] = useState({ x: 0, y: 0 });
  const [drag, setDrag] = useState<{ x: number; y: number } | null>(null);
  const imageRef = useRef<HTMLImageElement>(null);
  const image = images[index];
  const change = (delta: number) => { setIndex(current => (current + delta + images.length) % images.length); setZoom(1); setOffset({ x: 0, y: 0 }); };
  useEffect(() => {
    const handler = (event: KeyboardEvent) => {
      if (event.key === 'Escape') onClose();
      if (images.length > 1 && event.key === 'ArrowLeft') { setIndex(i => (i - 1 + images.length) % images.length); setZoom(1); setOffset({ x: 0, y: 0 }); }
      if (images.length > 1 && event.key === 'ArrowRight') { setIndex(i => (i + 1) % images.length); setZoom(1); setOffset({ x: 0, y: 0 }); }
    };
    window.addEventListener('keydown', handler);
    return () => window.removeEventListener('keydown', handler);
  }, [images.length, onClose]);
  if (!image) return null;
  const scale = (factor: number) => setZoom(value => Math.max(.25, Math.min(4, value * factor)));
  return createPortal(<div className="session-lightbox" role="dialog" aria-modal="true" aria-label="图片预览" onClick={onClose}>
    <div className="session-lightbox__toolbar" onClick={event => event.stopPropagation()}>
      <button onClick={() => scale(1 / 1.25)}>−</button><button onClick={() => scale(1.25)}>＋</button><button onClick={() => { setZoom(1); setOffset({ x: 0, y: 0 }); }}>适应</button><button onClick={() => { const element = imageRef.current; if (element && element.clientWidth) setZoom(Math.max(.25, Math.min(4, element.naturalWidth / element.clientWidth))); setOffset({ x: 0, y: 0 }); }}>1:1</button>
      <button onClick={async () => { const blob = await (await fetch(image.src)).blob(); await navigator.clipboard.write([new ClipboardItem({ [blob.type]: blob })]); }}>复制</button><a href={image.src} download={image.name}>下载</a><button onClick={onClose}>关闭</button>
    </div>
    {images.length > 1 && <button className="session-lightbox__prev" onClick={event => { event.stopPropagation(); change(-1); }}>‹</button>}
    <img ref={imageRef} src={image.src} alt={image.name} draggable={false} style={{ transform: `translate(${offset.x}px, ${offset.y}px) scale(${zoom})` }} onClick={event => event.stopPropagation()} onWheel={event => { event.stopPropagation(); scale(event.deltaY < 0 ? 1.1 : 1 / 1.1); }} onPointerDown={event => { event.currentTarget.setPointerCapture(event.pointerId); setDrag({ x: event.clientX - offset.x, y: event.clientY - offset.y }); }} onPointerMove={event => { if (drag) setOffset({ x: event.clientX - drag.x, y: event.clientY - drag.y }); }} onPointerUp={() => setDrag(null)} onPointerCancel={() => setDrag(null)} />
    {images.length > 1 && <button className="session-lightbox__next" onClick={event => { event.stopPropagation(); change(1); }}>›</button>}
    <div className="session-lightbox__status">{image.name} · {Math.round(zoom * 100)}%</div>
  </div>, document.body);
}
