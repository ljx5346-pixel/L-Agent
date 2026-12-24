export interface SessionAttachmentView { id: string; name: string; mimeType: string; size: number; url: string }
/** 调用方在移除附件或销毁输入区时负责释放 previewUrl。 */
export interface PendingAttachment extends SessionAttachmentView { base64: string; previewUrl: string }

export async function readAttachment(file: File): Promise<PendingAttachment> {
  if (!file.size || file.size > 20 * 1024 * 1024) throw new Error('文件为空或超过 20 MiB');
  if (/\.(svg|html?|xhtml)$/i.test(file.name) || /^(image\/svg\+xml|text\/html|application\/xhtml\+xml)$/i.test(file.type)) throw new Error('不支持 SVG 或 HTML 文件');
  const dataUrl = await new Promise<string>((resolve, reject) => {
    const reader = new FileReader();
    reader.onerror = () => reject(reader.error ?? new Error('读取文件失败'));
    reader.onload = () => typeof reader.result === 'string' ? resolve(reader.result) : reject(new Error('读取文件失败'));
    reader.readAsDataURL(file);
  });
  const previewUrl = URL.createObjectURL(file);
  return { id: crypto.randomUUID(), name: file.name, mimeType: file.type, size: file.size, url: previewUrl, previewUrl, base64: dataUrl.slice(dataUrl.indexOf(',') + 1) };
}

export function filesFromClipboard(event: ClipboardEvent): File[] { return Array.from(event.clipboardData?.files ?? []); }
export function filesFromDrop(event: DragEvent): File[] { return Array.from(event.dataTransfer?.files ?? []); }
