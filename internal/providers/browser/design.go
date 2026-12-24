package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DesignPage 只持有本次启动的隔离实例。调用方须串行执行页面操作和 Close。
type DesignPage struct {
	session             *Session
	cdp                 *CDPClient
	sid, origin, loader string
	live                bool
	cancel              context.CancelFunc
	paused              chan json.RawMessage
	mu                  sync.Mutex
	console             []string
}

var ErrDesignReload = errors.New("观察页已重载或离开预览源，请省略 observationId 重新定位")

func OpenDesignPage(ctx context.Context, origin, target string, width, height int, live bool) (*DesignPage, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.Port() == "" || origin != "http://"+u.Host || !strings.HasPrefix(target, origin+"/") {
		return nil, errors.New("观察目标必须来自独立回环预览源")
	}
	s, err := StartSession(ctx, SessionOptions{
		HideWindow:    true,
		InitialURL:    "about:blank",
		ProfilePrefix: "myagent-design-",
		ExtraArgs:     []string{"--headless=new", "--disable-extensions", "--disable-background-timer-throttling"},
	})
	if err != nil {
		return nil, err
	}
	_, sid, err := s.NewPage(ctx, "")
	if err != nil {
		s.Close()
		return nil, err
	}
	// 请求拦截要跨越多次 RPC，随页面关闭，不能随首次调用返回而取消。
	lifetime, cancel := context.WithCancel(context.Background())
	p := &DesignPage{session: s, cdp: s.CDP, sid: sid, origin: origin, live: live, cancel: cancel, paused: make(chan json.RawMessage, 128)}
	s.CDP.Subscribe(p.event)
	go p.requests(lifetime)
	if err := p.open(ctx, target, width, height); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *DesignPage) Close() {
	p.cancel()
	_ = p.session.Close()
}

func (p *DesignPage) open(ctx context.Context, target string, width, height int) error {
	for _, cmd := range []struct {
		method string
		params any
	}{
		{"Browser.setDownloadBehavior", map[string]any{"behavior": "deny"}},
		{"Runtime.enable", nil},
		{"Log.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false}},
		{"Fetch.enable", map[string]any{"patterns": []map[string]string{
			{"urlPattern": "*", "requestStage": "Request"},
			{"urlPattern": "*", "resourceType": "Document", "requestStage": "Response"},
		}}},
	} {
		if _, err := p.cdp.Send(ctx, cmd.method, cmd.params, p.sid); err != nil {
			return err
		}
	}
	raw, err := p.cdp.Send(ctx, "Page.navigate", map[string]string{"url": target}, p.sid)
	if err != nil {
		return err
	}
	var nav struct{ LoaderID, ErrorText string }
	if err = json.Unmarshal(raw, &nav); err != nil {
		return err
	}
	if nav.LoaderID == "" || nav.ErrorText != "" {
		return fmt.Errorf("观察页导航失败: %s", nav.ErrorText)
	}
	p.loader = nav.LoaderID
	// navigate 返回时上一份 about:blank 仍可能可读，须等新文档提交并加载完模块脚本。
	_, err = p.session.WaitForURL(ctx, p.sid, func(href string) bool { return strings.HasPrefix(href, p.origin+"/") }, 50*time.Millisecond)
	if err != nil {
		return err
	}
	prepared, err := p.session.EvalJS(ctx, p.sid, `(async () => {
  if (document.readyState !== "complete") {
    await new Promise(resolve => window.addEventListener("load", resolve, {once: true}));
  }
  await document.fonts.ready;
  return document.contentType === "text/html";
})()`)
	if err != nil {
		return err
	}
	if string(prepared) != "true" {
		return errors.New("观察目标不是 HTML 页面")
	}
	return nil
}

func (p *DesignPage) event(e CDPEvent) {
	if e.SessionID != p.sid {
		return
	}
	var msg string
	switch e.Method {
	case "Fetch.requestPaused":
		// CDP 在读响应的同一协程同步派发事件。队列耗尽时断开，不能阻塞读循环或放行未审查请求。
		select {
		case p.paused <- e.Params:
		default:
			_ = p.cdp.Close()
		}
		return
	case "Runtime.exceptionThrown":
		var v struct {
			ExceptionDetails struct {
				Text      string
				Exception struct{ Description string }
			}
		}
		if json.Unmarshal(e.Params, &v) == nil {
			msg = v.ExceptionDetails.Text + " " + v.ExceptionDetails.Exception.Description
		}
	case "Runtime.consoleAPICalled":
		var v struct {
			Type string
			Args []struct {
				Value       json.RawMessage
				Description string
			}
		}
		if json.Unmarshal(e.Params, &v) != nil || (v.Type != "error" && v.Type != "warning" && v.Type != "assert") {
			return
		}
		parts := []string{v.Type}
		for _, a := range v.Args {
			parts = append(parts, string(a.Value)+a.Description)
		}
		msg = strings.Join(parts, " ")
	case "Log.entryAdded":
		var v struct {
			Entry struct{ Level, Text, URL string }
		}
		if json.Unmarshal(e.Params, &v) == nil && (v.Entry.Level == "error" || v.Entry.Level == "warning") {
			msg = strings.TrimSpace(v.Entry.Text + " " + v.Entry.URL)
		}
	}
	if msg != "" {
		// 重复报错的原型只保留最近 32 条，每条至多 1 KiB，避免长期占用原始事件缓冲区。
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.console) == 32 {
			p.console = p.console[1:]
		}
		p.console = append(p.console, strings.Clone(msg[:min(len(msg), 1024)]))
	}
}

func (p *DesignPage) Console() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string{}, p.console...)
}

func (p *DesignPage) requests(ctx context.Context) {
	// 调试通道意外断开后 Chromium 会撤销请求拦截，立即终止独占实例，配置目录仍由 Close 回收。
	defer func() {
		if ctx.Err() == nil {
			_ = p.session.cmd.Process.Kill()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.cdp.done:
			return
		case raw := <-p.paused:
			timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
			err := p.resume(timeout, raw)
			cancel()
			if err != nil {
				_ = p.cdp.Close()
				return
			}
		}
	}
}

func (p *DesignPage) resume(ctx context.Context, raw json.RawMessage) error {
	var req struct {
		RequestID          string
		Request            struct{ URL, Method string }
		ResponseStatusCode int
		ResponseHeaders    []map[string]string
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return err
	}
	method := "Fetch.continueRequest"
	args := map[string]any{"requestId": req.RequestID}
	// Chromium 在派发事件前已规范化 URL，端口后的斜线避免前缀碰撞。重定向的每一跳均重新检查。
	switch {
	case !strings.HasPrefix(req.Request.URL, p.origin+"/") || (req.Request.Method != "GET" && req.Request.Method != "HEAD"):
		method = "Fetch.failRequest"
		args["errorReason"] = "BlockedByClient"
	case req.Request.URL == p.origin+"/__myagent_preview/client.js":
		// 已有独立租约。跳过桌面预览的 SSE 客户端，避免被去重逻辑当成用户打开的标签。
		method = "Fetch.fulfillRequest"
		args["responseCode"] = 200
		args["responseHeaders"] = []map[string]string{{"name": "Content-Type", "value": "application/javascript"}}
		args["body"] = ""
	case req.ResponseStatusCode != 0:
		// S09 只有实时页的 CSP 包含 HMR WebSocket。代理失败退回静态页时不能沿用实时修订。
		var policy string
		for _, h := range req.ResponseHeaders {
			if strings.EqualFold(h["name"], "Content-Security-Policy") {
				policy = h["value"]
			}
		}
		if req.ResponseStatusCode != 200 || policy == "" || strings.Contains(policy, "ws://"+strings.TrimPrefix(p.origin, "http://")) != p.live {
			method = "Fetch.failRequest"
			args["errorReason"] = "BlockedByClient"
		} else {
			// 额外约束只施加于观察页，禁止新窗口、下载、外部表单与未经本会话检查的子文档。
			method = "Fetch.continueResponse"
			args["responseCode"] = req.ResponseStatusCode
			args["responseHeaders"] = append(req.ResponseHeaders, map[string]string{"name": "Content-Security-Policy", "value": "sandbox allow-scripts allow-same-origin allow-forms; form-action 'self'; frame-src 'none'; worker-src 'none'"})
		}
	}
	_, err := p.cdp.Send(ctx, method, args, p.sid)
	return err
}

// URL 用浏览器记录的主文档加载标识区分整页重载与保留交互状态的前端路由切换。
func (p *DesignPage) URL(ctx context.Context) (string, error) {
	raw, err := p.cdp.Send(ctx, "Page.getFrameTree", nil, p.sid)
	if err != nil {
		return "", err
	}
	var tree struct {
		FrameTree struct {
			Frame struct{ LoaderID, URL, URLFragment string }
		}
	}
	if err = json.Unmarshal(raw, &tree); err != nil {
		return "", err
	}
	f := tree.FrameTree.Frame
	if f.LoaderID != p.loader || !strings.HasPrefix(f.URL, p.origin+"/") {
		return "", ErrDesignReload
	}
	return f.URL + f.URLFragment, nil
}

// Evaluate 仅供观察引擎执行内置的 DOM 查询，不能直接传入 RPC 脚本。
func (p *DesignPage) Evaluate(ctx context.Context, script string, out any) error {
	raw, err := p.session.EvalJS(ctx, p.sid, script)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

func (p *DesignPage) Click(ctx context.Context, x, y float64) error {
	for _, event := range []string{"mousePressed", "mouseReleased"} {
		_, err := p.cdp.Send(ctx, "Input.dispatchMouseEvent", map[string]any{"type": event, "button": "left", "clickCount": 1, "x": x, "y": y}, p.sid)
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *DesignPage) Input(ctx context.Context, text string) error {
	if text == "" {
		for _, event := range []string{"rawKeyDown", "keyUp"} {
			if _, err := p.cdp.Send(ctx, "Input.dispatchKeyEvent", map[string]any{"type": event, "key": "Backspace", "windowsVirtualKeyCode": 8}, p.sid); err != nil {
				return err
			}
		}
		return nil
	}
	_, err := p.cdp.Send(ctx, "Input.insertText", map[string]string{"text": text}, p.sid)
	return err
}

func (p *DesignPage) Screenshot(ctx context.Context) (string, error) {
	raw, err := p.cdp.Send(ctx, "Page.captureScreenshot", map[string]any{"format": "png", "fromSurface": true, "captureBeyondViewport": false}, p.sid)
	if err != nil {
		return "", err
	}
	var res struct{ Data string }
	if err = json.Unmarshal(raw, &res); err != nil {
		return "", err
	}
	// RPC 单帧上限 16 MiB，给 JSON 元数据预留空间。
	if res.Data == "" || len(res.Data) > 15<<20 {
		return "", errors.New("截图为空或过大，请缩小视口")
	}
	return res.Data, nil
}
