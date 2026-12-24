import { desktopTarget } from '../api/client';
import './desktopLink.css';

export async function openLink(target: string, action: 'open' | 'copy' | 'reveal' = 'open') {
  try {
    const path = await desktopTarget(target, action);
    if (action === 'copy') await navigator.clipboard.writeText(path);
  } catch (error) {
    const notice = document.createElement('div');
    notice.className = 'ma-link-error';
    notice.role = 'alert';
    notice.textContent = error instanceof Error ? error.message : '链接操作失败';
    document.body.append(notice);
    window.setTimeout(() => notice.remove(), 4000);
  }
}

export function linkMenu(event: MouseEvent, target: string) {
  event.preventDefault();
  event.stopPropagation();
  const menu = document.createElement('div');
  menu.popover = 'auto';
  menu.className = 'ma-link-actions';
  const web = /^(https?:|mailto:)/i.test(target);
  const add = (label: string, action: 'open' | 'copy' | 'reveal') => {
    const item = document.createElement('button');
    item.textContent = label;
    item.onclick = () => {
      menu.hidePopover();
      void openLink(target, action);
    };
    menu.append(item);
  };
  add('打开', 'open');
  if (!web) add('打开所在目录', 'reveal');
  add(web ? '复制链接' : '复制路径', 'copy');
  menu.ontoggle = () => {
    if (!menu.matches(':popover-open')) menu.remove();
  };
  document.body.append(menu);
  menu.showPopover();
  menu.style.left = Math.max(0, Math.min(event.clientX, innerWidth - menu.offsetWidth)) + 'px';
  menu.style.top = Math.max(0, Math.min(event.clientY, innerHeight - menu.offsetHeight)) + 'px';
}
