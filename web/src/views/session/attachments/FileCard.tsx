import './FileCard.css';

export function formatFileSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KiB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
}

export interface FileCardProps { name: string; bytes: number; onRemove?: () => void }

export function FileCard({ name, bytes, onRemove }: FileCardProps) {
  const extension = name.includes('.') ? name.split('.').pop()?.toUpperCase().slice(0, 8) : 'FILE';
  return <div className="session-file-card" title={name}>
    <span className="session-file-card__type">{extension}</span>
    <span className="session-file-card__body"><span>{name}</span><small>{formatFileSize(bytes)}</small></span>
    {onRemove && <button type="button" onClick={onRemove} aria-label={`移除 ${name}`}>×</button>}
  </div>;
}
