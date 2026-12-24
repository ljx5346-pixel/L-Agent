package preview

import (
	"encoding/json"
	"strings"
)

// 预览选取协议消息类型与动作，供预览客户端与 S11 桌面窗格共同遵守。
// 消息来源只认 frame 的 event.source 等于 window.parent 且 event.origin 在目标 allowedOrigins 内；
// 选区仅在 start 与 stop/导航/重载/Esc/目标节点移除前有效，桌面端还必须比对 pageToken、revision 与 renderedGeneration。
const (
	selectionMessageType   = "myagent:selection"
	selectionActionStart   = "start"
	selectionActionStop    = "stop"
	selectionEventReady    = "ready"
	selectionEventActive   = "active"
	selectionEventSelected = "selected"
	selectionMetaMarker    = "__MYAGENT_SELECTION_META__"
)

// selectionMeta 是预览客户端向可信宿主上报的选区上下文，供桌面端校验稿件与渲染代次。
type selectionMeta struct {
	Origins            []string `json:"origins"`
	Revision           int      `json:"revision"`
	Historical         bool     `json:"historical"`
	RenderedGeneration int64    `json:"renderedGeneration"`
}

// buildPreviewClientScript 组合预览状态客户端与按需启用的元素选取客户端。
// trustedOrigins 只包含目标显式放行的桌面宿主来源；为空时返回不含选取监听的脚本。
func buildPreviewClientScript(meta selectionMeta) string {
	meta.Origins = sanitizeAllowedOrigins(meta.Origins)
	if len(meta.Origins) == 0 {
		return clientScriptBody
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return clientScriptBody
	}
	selection := strings.ReplaceAll(selectionClientScript, selectionMetaMarker, string(raw))
	return clientScriptBody + "\n" + selection
}

// selectionClientScript 只在可信宿主显式发送 start 后描边并拦截点击，退出、导航和重载时清理监听与高亮。
const selectionClientScript = `(() => {
  const TYPE = 'myagent:selection';
  const META = __MYAGENT_SELECTION_META__;
  const trusted = META && Array.isArray(META.origins) ? META.origins : [];
  if (!Array.isArray(trusted) || trusted.length === 0) return;
  if (window.parent === window) return;

  // pageToken 每次页面加载重新生成；宿主据此拒绝重载前遗留的选区消息。
  const pageToken = (window.crypto && crypto.randomUUID) ? crypto.randomUUID() : String(Date.now()) + '-' + Math.random().toString(16).slice(2);
  const revision = Number(META.revision) || 0;
  const historical = Boolean(META.historical);
  const renderedGeneration = Number(META.renderedGeneration) || 0;
  let active = false;
  let target = null;
  let selected = null;
  let overlay = null;
  let observer = null;
  let raf = 0;
  let navHref = '';
  const listeners = [];

  const post = (payload) => {
    const message = Object.assign({
      type: TYPE,
      pageToken,
      revision,
      historical,
      renderedGeneration
    }, payload);
    for (const origin of trusted) {
      try { window.parent.postMessage(message, origin); } catch {}
    }
  };

  const selectorOf = (el) => {
    const parts = [];
    let node = el;
    for (; node; node = node.parentElement) {
      if (node.id && document.getElementById(node.id) === node) {
        parts.unshift('#' + (window.CSS && CSS.escape ? CSS.escape(node.id) : node.id));
        break;
      }
      const parent = node.parentElement;
      const index = parent ? Array.prototype.indexOf.call(parent.children, node) + 1 : 1;
      parts.unshift(node.localName + ':nth-child(' + index + ')');
      if (parts.length > 48) return '';
    }
    const path = parts.join('>');
    return path.length > 1024 ? '' : path;
  };

  const pickTarget = (raw) => {
    if (!(raw instanceof Element)) return null;
    if (raw === document.documentElement || raw === document.body) return null;
    const interactive = raw.closest('a,button,input,textarea,select,summary,dialog,[role],[tabindex],[contenteditable],label');
    return interactive || raw;
  };

  const ensureOverlay = () => {
    if (overlay && overlay.isConnected) return overlay;
    overlay = document.createElement('div');
    overlay.setAttribute('data-myagent-selection-overlay', 'true');
    overlay.style.cssText = 'position:fixed!important;pointer-events:none!important;z-index:2147483647!important;margin:0!important;padding:0!important;border:2px solid #2563eb!important;background:rgba(37,99,235,0.12)!important;border-radius:4px!important;box-sizing:border-box!important;display:none!important;';
    (document.documentElement || document.body).appendChild(overlay);
    return overlay;
  };

  const position = () => {
    if (!active || !target) return;
    if (!target.isConnected) {
      stop('removed');
      return;
    }
    const rect = target.getBoundingClientRect();
    const box = ensureOverlay();
    box.style.setProperty('display', 'block', 'important');
    box.style.setProperty('left', Math.round(rect.left) + 'px', 'important');
    box.style.setProperty('top', Math.round(rect.top) + 'px', 'important');
    box.style.setProperty('width', Math.round(rect.width) + 'px', 'important');
    box.style.setProperty('height', Math.round(rect.height) + 'px', 'important');
  };

  const tick = () => {
    if (!active) return;
    if (window.location.href !== navHref) {
      stop('navigation');
      return;
    }
    position();
    raf = window.requestAnimationFrame(tick);
  };

  const briefText = (el) => {
    const raw = el.getAttribute('aria-label') || el.innerText || el.textContent || '';
    return String(raw).replace(/\s+/g, ' ').trim().slice(0, 120);
  };

  const emitSelected = (el) => {
    const selector = selectorOf(el);
    if (!selector) return;
    const rect = el.getBoundingClientRect();
    post({
      event: 'selected',
      selector,
      tag: el.localName,
      role: (el.getAttribute('role') || '').slice(0, 64),
      text: briefText(el),
      rect: { x: Math.round(rect.x), y: Math.round(rect.y), width: Math.round(rect.width), height: Math.round(rect.height) },
      href: window.location.href,
      timestamp: Date.now()
    });
  };

  const block = (event) => {
    if (!active) return;
    event.preventDefault();
    event.stopImmediatePropagation();
  };

  const onClick = (event) => {
    if (!active) return;
    event.preventDefault();
    event.stopImmediatePropagation();
    const el = pickTarget(event.target);
    if (!el) return;
    target = el;
    selected = el;
    position();
    emitSelected(el);
  };

  const onMove = (event) => {
    if (!active || selected) return;
    const el = pickTarget(event.target);
    if (el) target = el;
    position();
  };

  const onKeyDown = (event) => {
    if (active && event.key === 'Escape') {
      event.preventDefault();
      event.stopImmediatePropagation();
      stop('escape');
    }
  };

  const onNavigation = () => { if (active) stop('navigation'); };
  const onPageHide = () => { if (active) stop('reload'); };

  const onMessage = (event) => {
    if (!event || event.source !== window.parent) return;
    if (trusted.indexOf(event.origin) === -1) return;
    const data = event.data;
    if (!data || typeof data !== 'object' || data.type !== TYPE) return;
    if (data.action === 'start') {
      start();
    } else if (data.action === 'stop') {
      stop('stop');
    }
  };

  const listen = (targetObj, name, fn) => {
    targetObj.addEventListener(name, fn, true);
    listeners.push(() => targetObj.removeEventListener(name, fn, true));
  };

  const start = () => {
    if (active) return;
    active = true;
    navHref = window.location.href;
    target = null;
    selected = null;
    listen(window, 'pointermove', onMove);
    listen(window, 'pointerdown', block);
    listen(window, 'mousedown', block);
    listen(window, 'mouseup', block);
    listen(window, 'click', onClick);
    listen(window, 'dblclick', block);
    listen(window, 'contextmenu', block);
    listen(window, 'keydown', onKeyDown);
    listen(window, 'popstate', onNavigation);
    listen(window, 'hashchange', onNavigation);
    listen(window, 'pagehide', onPageHide);
    listen(window, 'beforeunload', onPageHide);
    observer = new MutationObserver(() => {
      if (active && target && !target.isConnected) stop('removed');
    });
    observer.observe(document.documentElement, { childList: true, subtree: true });
    post({ event: 'active', active: true });
    tick();
  };

  const stop = (reason) => {
    if (!active) return;
    active = false;
    if (raf) {
      window.cancelAnimationFrame(raf);
      raf = 0;
    }
    while (listeners.length > 0) {
      const remove = listeners.pop();
      try { remove(); } catch {}
    }
    if (observer) {
      observer.disconnect();
      observer = null;
    }
    if (overlay && overlay.parentNode) overlay.parentNode.removeChild(overlay);
    overlay = null;
    target = null;
    selected = null;
    const payload = { event: 'active', active: false, reason };
    if (reason === 'reload' || reason === 'navigation') {
      try {
        const message = Object.assign({ type: TYPE, pageToken, revision, historical, renderedGeneration }, payload);
        for (const origin of trusted) {
          try { window.parent.postMessage(message, origin); } catch {}
        }
      } catch {}
      return;
    }
    post(payload);
  };

  window.addEventListener('message', onMessage);
  post({ event: 'ready', active: false });
})();
`
