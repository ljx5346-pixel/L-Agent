// 进程内直连适配器：实现 llm.Client，经聚合引擎或渠道注册中心直接调用并记账，
// 供 MyAgent 进程内零网络开销地取得模型；同一枚令牌与网关共用同一套账本。
package gateway

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/aggregate"
	"github.com/ljx5346-pixel/L-Agent/internal/providers/ledger"
)

// DirectClientOptions 配置进程内直连客户端。
type DirectClientOptions struct {
	// Engine 是聚合通道引擎，必填。
	Engine *aggregate.Engine
	// Ledger 是 Token 用量账本；为空时不记账。
	Ledger *ledger.Service
	// TaskID 与 TaskTitle 是本客户端所有请求的默认任务身份；
	// 单次调用可用 RequestMeta 覆盖。
	TaskID    string
	TaskTitle string
}

// RequestMeta 是一次调用的任务身份，零值表示沿用客户端默认值。
type RequestMeta struct {
	TaskID    string
	TaskTitle string
}

type directMetaKey struct{}

// routeObserverKey 是路由观察者在 ctx 中的键。
type routeObserverKey struct{}

// WithRequestMeta 把任务身份挂到 ctx 上，供本次调用记账使用。
func WithRequestMeta(ctx context.Context, meta RequestMeta) context.Context {
	return context.WithValue(ctx, directMetaKey{}, meta)
}

// WithRouteObserver 把一次调用的路由观察者挂到 ctx 上；路由成功后以实际落点回调，
// 供上层记录最近一轮命中的渠道与账号。为 nil 时不登记。
func WithRouteObserver(ctx context.Context, fn func(*aggregate.Route)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, routeObserverKey{}, fn)
}

// routeObserverFrom 取出 ctx 上的路由观察者；未登记时返回 nil。
func routeObserverFrom(ctx context.Context) func(*aggregate.Route) {
	fn, _ := ctx.Value(routeObserverKey{}).(func(*aggregate.Route))
	return fn
}

func requestMetaFrom(ctx context.Context) (RequestMeta, bool) {
	meta, ok := ctx.Value(directMetaKey{}).(RequestMeta)
	return meta, ok
}

// DirectClient 是实现 llm.Client 的进程内直连适配器。
type DirectClient struct {
	engine *aggregate.Engine
	ledger *ledger.Service
	meta   RequestMeta
}

// NewDirectClient 创建进程内直连客户端；Engine 必填。
func NewDirectClient(opts DirectClientOptions) (*DirectClient, error) {
	if opts.Engine == nil {
		return nil, errors.New("直连客户端需要聚合通道引擎")
	}
	return &DirectClient{
		engine: opts.Engine,
		ledger: opts.Ledger,
		meta:   RequestMeta{TaskID: opts.TaskID, TaskTitle: opts.TaskTitle},
	}, nil
}

// Stream 发起一次流式对话。model 支持 aggregate/<id>、<provider>/<id> 与裸逻辑模型名，
// 解析规则与网关的 model 字段一致。
func (c *DirectClient) Stream(ctx context.Context, req llm.ChatRequest) (llm.Stream, error) {
	route, err := parseModelRoute(req.Model)
	if err != nil {
		return nil, err
	}

	started := time.Now()
	var stream llm.Stream
	var routed *aggregate.Route
	if route.Aggregate {
		stream, routed, err = c.engine.Stream(ctx, route.Model, req)
	} else {
		stream, routed, err = c.engine.StreamDirect(ctx, route.Provider, route.Model, req)
	}
	if err != nil {
		c.recordFailed(ctx, route, req.Model, err, time.Since(started))
		return nil, err
	}
	if observe := routeObserverFrom(ctx); observe != nil && routed != nil {
		observe(routed)
	}

	meta := c.meta
	if override, ok := requestMetaFrom(ctx); ok {
		if strings.TrimSpace(override.TaskID) != "" {
			meta = override
		}
	}
	modelID := req.Model
	if routed != nil {
		modelID = routed.Model
	}
	return &meteredStream{
		inner:   stream,
		ledger:  c.ledger,
		routed:  routed,
		model:   modelID,
		meta:    meta,
		started: started,
	}, nil
}

// recordFailed 记录请求在建立流之前就失败的通信；routed 未知时用请求里的路由信息兜底。
func (c *DirectClient) recordFailed(ctx context.Context, route modelRoute, model string, cause error, elapsed time.Duration) {
	if c.ledger == nil {
		return
	}
	provider := strings.TrimSpace(route.Provider)
	if provider == "" {
		provider = aggregate.RoutePrefix
	}
	meta, _ := requestMetaFrom(ctx)
	_ = c.ledger.RecordComm(context.Background(), ledger.CommRecord{
		Source:     ledger.CommSourceDirect,
		Provider:   provider,
		Model:      strings.TrimSpace(model),
		TaskID:     meta.TaskID,
		TaskTitle:  meta.TaskTitle,
		TaskSource: ledger.TaskSourceSession,
		ErrorMsg:   errText(cause),
		DurationMs: elapsed.Milliseconds(),
	})
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	text := strings.TrimSpace(err.Error())
	if len([]rune(text)) > 200 {
		text = string([]rune(text)[:200])
	}
	return text
}

// meteredStream 在流结束后把用量写入账本；流被提前关闭时按已收到的用量记账。
type meteredStream struct {
	inner     llm.Stream
	ledger    *ledger.Service
	routed    *aggregate.Route
	model     string
	meta      RequestMeta
	started   time.Time
	usage     *llm.Usage
	firstSeen bool
	ttftMs    int64
	streamErr error
	recorded  bool
}

func (s *meteredStream) Next() (llm.StreamEvent, error) {
	ev, err := s.inner.Next()
	if err == nil {
		if ev.Type == llm.EventUsage && ev.Usage != nil {
			s.usage = ev.Usage
		}
		if !s.firstSeen && isContentEvent(ev.Type) {
			s.firstSeen = true
			s.ttftMs = time.Since(s.started).Milliseconds()
		}
		return ev, nil
	}
	if !errors.Is(err, io.EOF) {
		s.streamErr = err
	}
	s.record()
	return ev, err
}

// RetryContext 仅在上游读流失败后开放，避免把本地钩子错误当作渠道故障。
func (s *meteredStream) RetryContext(ctx context.Context) (context.Context, bool) {
	if s.streamErr == nil {
		return ctx, false
	}
	return s.routed.RetryContext(ctx, s.streamErr)
}

func (s *meteredStream) Close() error {
	s.record()
	return s.inner.Close()
}

func (s *meteredStream) record() {
	if s.recorded || s.ledger == nil || s.routed == nil {
		return
	}
	s.recorded = true
	usage := llm.Usage{}
	if s.usage != nil {
		usage = *s.usage
	}
	// 记账用独立 ctx：调用方的 ctx 在流结束时可能已经取消。
	_ = s.ledger.RecordComm(context.Background(), ledger.CommRecord{
		Source:     ledger.CommSourceDirect,
		Provider:   s.routed.Provider,
		Model:      s.model,
		AccountID:  s.routed.AccountID,
		TaskID:     s.meta.TaskID,
		TaskTitle:  s.meta.TaskTitle,
		TaskSource: ledger.TaskSourceSession,
		ErrorMsg:   errText(s.streamErr),
		TTFTMs:     s.ttftMs,
		DurationMs: time.Since(s.started).Milliseconds(),
		Usage:      usage,
	})
}

// isContentEvent 判断该事件是否代表模型开始产出内容，用于首字延迟计时。
func isContentEvent(eventType string) bool {
	switch eventType {
	case llm.EventTextDelta, llm.EventReasoningDelta, llm.EventToolCallStart, llm.EventToolCallDelta:
		return true
	default:
		return false
	}
}

// 编译期确认 DirectClient 满足统一模型客户端接口。
var _ llm.Client = (*DirectClient)(nil)
