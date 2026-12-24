import type { ILink, ILinkHandler, Terminal } from '@xterm/xterm';
import { clipboardFiles, savePasteImage } from '../api/client';
import { openLink, linkMenu } from '../utils/desktopLink';

function quotePath(path: string) {
  return /[\s()&'#$;|]/.test(path) ? '"' + path + '"' : path;
}

async function clipboardContent(text: string, files: File[]) {
  if (!files.length && text) return text;
  // 浏览器只暴露文件名，先用 Windows 的文件列表区分已存在的文件和截图。
  const paths = await clipboardFiles().catch(() => [] as string[]);
  if (paths?.length) return paths.map(quotePath).join(' ');
  const image = files.find(file => file.type.startsWith('image/'));
  if (!image) {
    if (text) return text;
    throw new Error('剪贴板中没有可粘贴的文本或图片');
  }
  if (image.type === 'image/png') return quotePath(await savePasteImage(image));
  const bitmap = await createImageBitmap(image);
  const canvas = new OffscreenCanvas(bitmap.width, bitmap.height);
  try {
    canvas.getContext('2d')!.drawImage(bitmap, 0, 0);
    return quotePath(await savePasteImage(await canvas.convertToBlob({ type: 'image/png' })));
  } finally {
    bitmap.close();
  }
}

export function pasteData(term: Terminal, data: DataTransfer) {
  // 离开 paste 回调后浏览器会清空 DataTransfer，必须同步取出内容。
  const content = clipboardContent(data.getData('text/plain'), Array.from(data.files));
  const bracketed = term.modes.bracketedPasteMode;
  return content.then(value => {
    const text = value.replace(/\r?\n/g, '\r');
    return bracketed ? '\x1b[200~' + text + '\x1b[201~' : text;
  });
}

// xterm 的链接坐标按显示单元从 1 起算，中文全角字符占两格，跨行链接需要回溯软换行。
function lineLinks(term: Terminal, row: number, handler: ILinkHandler): ILink[] {
  const buffer = term.buffer.active;
  let start = row - 1;
  // 只扫描鼠标附近约一个 Windows 长路径的长度，避免超长单行在每次悬停时遍历整个滚回区。
  const rows = Math.ceil(32768 / term.cols);
  while (start > 0 && row - start < rows && buffer.getLine(start)?.isWrapped) start--;
  const cells: Array<{ x: number; y: number }> = [];
  let text = '';
  for (let y = start; y < Math.min(row + rows, buffer.length); y++) {
    const line = buffer.getLine(y);
    if (!line || (y > start && !line.isWrapped)) break;
    for (let x = 0; x < line.length; x++) {
      const cell = line.getCell(x);
      if (!cell?.getWidth()) continue;
      const chars = cell.getChars() || ' ';
      for (let i = 0; i < chars.length; i++) cells.push({ x: x + 1, y: y + 1 });
      text += chars;
    }
  }
  const links: ILink[] = [];
  const pattern = /(?:https?|file):\/\/[^\s<>"']+|"[^"\r\n]*[\\/][^"\r\n]*"|'[^'\r\n]*[\\/][^'\r\n]*'|(?:[a-z]:[\\/]|\.{1,2}[\\/]|(?<![\w.\-\u3400-\u9fff])[\w.\-\u3400-\u9fff]+[\\/])[^\s<>"'|]+|(?<![\w\-\u3400-\u9fff])[\w\-\u3400-\u9fff]+\.[a-z0-9]+:\d+(?::\d+)?/gi;
  for (const match of text.matchAll(pattern)) {
    const quoted = /^["']/.test(match[0]);
    let value = quoted ? match[0].slice(1, -1) : match[0].replace(/[.,;:，。；：、]+$/, '');
    if (!quoted && value.endsWith(')') && !value.includes('(')) value = value.slice(0, -1);
    if (!value) continue;
    const offset = match.index! + Number(quoted);
    const start = cells[offset];
    const end = cells[offset + value.length - 1];
    if (!start || !end) continue;
    const range = { start, end };
    if (range.start.y > row || range.end.y < row) continue;
    links.push({
      text: value, range,
      activate: e => handler.activate(e, value, range),
      hover: e => handler.hover?.(e, value, range),
      leave: e => handler.leave?.(e, value, range),
    });
  }
  return links;
}

export function bindTerminalLinks(term: Terminal, host: HTMLElement) {
  let hovered = '';
  const handler: ILinkHandler = {
    // 非网页协议交由桌面宿主统一校验，允许 OSC 8 中的本地文件。
    allowNonHttpProtocols: true,
    activate: (event, target) => {
      event.preventDefault();
      void openLink(target);
    },
    hover: (_, target) => { hovered = target; },
    leave: () => { hovered = ''; },
  };
  term.options.linkHandler = handler;
  const provider = term.registerLinkProvider({
    provideLinks: (row, callback) => callback(lineLinks(term, row, handler)),
  });
  const context = (event: MouseEvent) => {
    if (hovered) linkMenu(event, hovered);
  };
  host.addEventListener('contextmenu', context, true);
  return { dispose: () => {
    provider.dispose();
    host.removeEventListener('contextmenu', context, true);
  } };
}
