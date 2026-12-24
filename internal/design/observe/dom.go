package observe

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/browser"
)

// 摘要只取可见的语义节点与控件，限制遍历和输出规模，给纯文本模型保留可直接复用的定位信息。
const inspectScript = `(() => {
  const text = document.body.innerText;
  const out = {
    title: document.title.slice(0, 256),
    text: text.slice(0, 8192),
    elements: [],
    overflow: [],
    truncated: text.length > 8192
  };
  function selector(el) {
    const parts = [];
    for (let n = el; n; n = n.parentElement) {
      if (n.id && document.getElementById(n.id) === n) {
        parts.unshift("#" + CSS.escape(n.id));
        break;
      }
      const index = n.parentElement ? Array.prototype.indexOf.call(n.parentElement.children, n) + 1 : 1;
      parts.unshift(n.localName + ":nth-child(" + index + ")");
      if (parts.length > 48) return "";
    }
    return parts.join(">");
  }
  const nodes = document.getElementsByTagName("*");
  if (nodes.length > 5000) out.truncated = true;
  for (let i = 0; i < Math.min(nodes.length, 5000); i++) {
    const el = nodes[i];
    const r = el.getBoundingClientRect();
    if (!r.width || !r.height || getComputedStyle(el).visibility !== "visible") continue;
    const excessX = el.clientWidth ? Math.max(0, el.scrollWidth - el.clientWidth) : 0;
    const excessY = el.clientHeight ? Math.max(0, el.scrollHeight - el.clientHeight) : 0;
    const semantic = el.matches("a,button,input,textarea,select,summary,dialog,h1,h2,h3,h4,h5,h6,[role],[tabindex],[contenteditable]");
    const overflow = excessX > 0 || excessY > 0;
    if (!semantic && !overflow) continue;
    const path = selector(el);
    if (!path || path.length > 1024) {
      out.truncated = true;
      continue;
    }
    const label = el.getAttribute("aria-label") || (el.type !== "password" && el.value) || el.placeholder || el.innerText || "";
    const node = {
      selector: path,
      tag: el.localName,
      role: (el.getAttribute("role") || "").slice(0, 64),
      text: String(label).trim().slice(0, 200),
      x: Math.round(r.x), y: Math.round(r.y),
      width: Math.round(r.width), height: Math.round(r.height)
    };
    if (semantic) {
      if (out.elements.length < 128) out.elements.push(node);
      else out.truncated = true;
    }
    if (overflow) {
      if (out.overflow.length < 32) out.overflow.push({...node, excessX, excessY});
      else out.truncated = true;
    }
  }
  return out;
})()`

func (m *Manager) Inspect(ctx context.Context, p api.DesignObserveParams) (res api.DesignInspectResult, err error) {
	res.DesignObservation, err = m.run(ctx, p, func(ctx context.Context, page *browser.DesignPage) error {
		if err := page.Evaluate(ctx, inspectScript, &res); err != nil {
			return err
		}
		res.Console = page.Console()
		return nil
	})
	return
}

// 仅将 JSON 数据传入固定函数。点击采用命中测试后的视口坐标，输入经 CDP 触发框架的原生事件链。
const locateScript = `({action, selector, deltaX, deltaY}) => {
  let el;
  try {
    el = selector ? document.querySelector(selector) : document.scrollingElement;
  } catch {
    return {error: "CSS 选择器无效"};
  }
  if (!el || !el.isConnected) return {error: "未找到目标，请重新检查 DOM 定位"};
  if (action === "scroll") {
    el.scrollBy({left: deltaX, top: deltaY, behavior: "instant"});
    return {};
  }
  if (el.matches(":disabled")) return {error: "目标已禁用"};
  el.scrollIntoView({block: "center", inline: "nearest", behavior: "instant"});
  const r = el.getBoundingClientRect();
  const x = (Math.max(0, r.left) + Math.min(innerWidth, r.right)) / 2;
  const y = (Math.max(0, r.top) + Math.min(innerHeight, r.bottom)) / 2;
  if (!r.width || !r.height || !el.contains(document.elementFromPoint(x, y))) {
    return {error: "目标不可见或被遮挡，请重新定位"};
  }
  if (action === "input") {
    const editable = el.matches("textarea") ||
      (el.matches("input") && ["text", "search", "tel", "url", "email", "password"].includes(el.type));
    if (!editable || el.readOnly) return {error: "目标必须是可编辑的文本输入框"};
    el.focus();
    if (document.activeElement !== el) return {error: "目标无法获取焦点"};
    el.select();
  }
  return {x, y};
}`

func (m *Manager) Interact(ctx context.Context, p api.DesignInteractParams) (api.DesignObservation, error) {
	p.Selector = strings.TrimSpace(p.Selector)
	switch p.Action {
	case "click", "input":
		if p.Selector == "" {
			return api.DesignObservation{}, fmt.Errorf("%w: 需要 selector", ErrInvalid)
		}
	case "scroll":
		if p.DeltaX == 0 && p.DeltaY == 0 {
			return api.DesignObservation{}, fmt.Errorf("%w: 需要非零滚动量", ErrInvalid)
		}
	default:
		return api.DesignObservation{}, fmt.Errorf("%w: action 只接受 click、input 或 scroll", ErrInvalid)
	}
	if len(p.Selector) > 4096 || len(p.Text) > 16384 {
		return api.DesignObservation{}, fmt.Errorf("%w: 选择器或输入内容过长", ErrInvalid)
	}
	args, err := json.Marshal(map[string]any{"action": p.Action, "selector": p.Selector, "deltaX": p.DeltaX, "deltaY": p.DeltaY})
	if err != nil {
		return api.DesignObservation{}, err
	}
	return m.run(ctx, p.DesignObserveParams, func(ctx context.Context, page *browser.DesignPage) error {
		var point struct {
			X, Y  float64
			Error string
		}
		if err := page.Evaluate(ctx, "("+locateScript+")("+string(args)+")", &point); err != nil {
			return err
		}
		if point.Error != "" {
			return fmt.Errorf("%w: %s", ErrInvalid, point.Error)
		}
		switch p.Action {
		case "click":
			if err := page.Click(ctx, point.X, point.Y); err != nil {
				return err
			}
		case "input":
			if err := page.Input(ctx, p.Text); err != nil {
				return err
			}
		}
		// 等待框架更新和下一帧绘制，避免紧随其后的截图仍是操作前的画面。
		return page.Evaluate(ctx, `new Promise(done=>requestAnimationFrame(()=>requestAnimationFrame(()=>done(true))))`, nil)
	})
}
