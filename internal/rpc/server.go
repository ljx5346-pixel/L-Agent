package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/bus"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

const jsonrpcVersion = "2.0"

// pipeBufferSize 是命名管道读写内核缓冲区大小（64 KiB）。
const pipeBufferSize = 64 * 1024

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// PipeSDDL 生成只允许当前用户访问并显式拒绝网络用户的命名管道 SDDL（按 M0 技术方案表 5-1）。
func PipeSDDL() (string, error) {
	tu, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", fmt.Errorf("rpc: get current user SID: %w", err)
	}
	return fmt.Sprintf("D:P(A;;GA;;;%s)(D;;GA;;;NU)", tu.User.Sid.String()), nil
}

// ListenPipe 在指定路径上创建带当前用户 ACL 的 Windows 命名管道监听器。
// pipePath 为空时使用 paths.PipeName()。
func ListenPipe(pipePath string) (net.Listener, error) {
	if pipePath == "" {
		pipePath = paths.PipeName()
	}
	sddl, err := PipeSDDL()
	if err != nil {
		return nil, err
	}
	return winio.ListenPipe(pipePath, &winio.PipeConfig{
		SecurityDescriptor: sddl,
		InputBufferSize:    pipeBufferSize,
		OutputBufferSize:   pipeBufferSize,
	})
}

// Handler 处理原始 JSON 参数的 RPC 请求，返回结果由框架编码为 JSON。
type Handler func(ctx context.Context, c *Conn, params json.RawMessage) (any, error)

// Router 维护方法名到处理函数的路由表，并发安全。
type Router struct {
	mu       sync.RWMutex
	handlers map[string]Handler
}

func NewRouter() *Router {
	return &Router{handlers: make(map[string]Handler)}
}

// Handle 注册原始方法处理函数。
func (r *Router) Handle(method string, h Handler) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handlers[method] = h
}

func (r *Router) lookup(method string) (Handler, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	h, ok := r.handlers[method]
	return h, ok
}

// Register 以强类型方式把方法处理函数注册到 Router；参数反序列化失败时回写 -32602。
func Register[P, R any](r *Router, m api.Method[P, R], fn func(context.Context, *Conn, P) (R, error)) {
	r.Handle(m.Name, func(ctx context.Context, c *Conn, raw json.RawMessage) (any, error) {
		var p P
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			if err := json.Unmarshal(trimmed, &p); err != nil {
				return nil, InvalidParams(err.Error())
			}
		}
		return fn(ctx, c, p)
	})
}

// ClientInfo 记录已完成握手连接的客户端身份信息。
type ClientInfo struct {
	Protocol int
	Client   string
	Pid      int
}

// Conn 表示一条已接入服务端的命名管道连接，写操作并发安全。
type Conn struct {
	id      uint64
	raw     net.Conn
	reader  *frameReader
	writeMu sync.Mutex

	infoMu sync.RWMutex
	info   ClientInfo

	// subOpMu 串行化单连接上的 events.subscribe 切换，防止并发重订阅交错。
	subOpMu   sync.Mutex
	subMu     sync.Mutex
	subClosed bool
	sub       *bus.Subscription
	subCancel context.CancelFunc
	subDone   chan struct{}

	closeOnce sync.Once
}

func (c *Conn) ID() uint64 { return c.id }

func (c *Conn) ClientInfo() ClientInfo {
	c.infoMu.RLock()
	defer c.infoMu.RUnlock()
	return c.info
}

func (c *Conn) setClientInfo(info ClientInfo) {
	c.infoMu.Lock()
	c.info = info
	c.infoMu.Unlock()
}

// Notify 向客户端发送一条无 id 的 JSON-RPC 2.0 通知。
func (c *Conn) Notify(method string, params any) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeFrame(c.raw, rpcNotification{
		JSONRPC: jsonrpcVersion,
		Method:  method,
		Params:  params,
	})
}

func (c *Conn) writeResult(id json.RawMessage, result any) error {
	var raw json.RawMessage
	if result == nil {
		raw = json.RawMessage("null")
	} else {
		encoded, err := json.Marshal(result)
		if err != nil {
			return c.writeError(id, InternalError(err.Error()))
		}
		raw = encoded
	}
	if len(id) == 0 {
		id = json.RawMessage("null")
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeFrame(c.raw, rpcResponse{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Result:  raw,
	})
}

func (c *Conn) writeError(id json.RawMessage, rpcErr *Error) error {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeFrame(c.raw, rpcResponse{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Error:   rpcErr,
	})
}

func (c *Conn) closeRaw() error {
	var err error
	c.closeOnce.Do(func() {
		err = c.raw.Close()
	})
	return err
}

func (c *Conn) stopSubscription(markClosed bool) {
	c.subMu.Lock()
	if markClosed {
		c.subClosed = true
	}
	sub, cancel, done := c.sub, c.subCancel, c.subDone
	c.sub, c.subCancel, c.subDone = nil, nil, nil
	c.subMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sub != nil {
		sub.Cancel()
	}
	if done != nil {
		<-done
	}
}

func (c *Conn) pumpEvents(ctx context.Context, sub *bus.Subscription, done chan struct{}) {
	defer close(done)
	defer sub.Cancel()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.Events():
			if !ok {
				if sub.Overflowed() && ctx.Err() == nil {
					_ = c.Notify(api.NotifyEvent, api.Event{
						Topic: api.TopicEventsOverflow,
					})
				}
				return
			}
			// 订阅缓冲已溢出时跳过积压旧事件，立刻通知客户端重拉快照。
			if sub.Overflowed() {
				if ctx.Err() == nil {
					_ = c.Notify(api.NotifyEvent, api.Event{
						Topic: api.TopicEventsOverflow,
					})
				}
				return
			}
			if err := c.Notify(api.NotifyEvent, ev); err != nil {
				return
			}
		}
	}
}

// Server 在命名管道监听器上提供 JSON-RPC 2.0 服务，并内置握手与事件订阅转发。
type Server struct {
	router *Router
	bus    bus.Bus
	logger *slog.Logger

	nextConnID atomic.Uint64
	wg         sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[uint64]*Conn

	// OnIdle 在连接数归零时调用，须在 Serve 前设置。
	OnIdle func()
	// OnLastDisconnect 在同类客户端全部断开时持锁调用，不得回调 Server。
	OnLastDisconnect func(ClientInfo)
	// OnDisconnect 在任一连接移除时持锁调用，不得回调 Server，也不得在回调内阻塞等待；
	// 与 OnLastDisconnect、OnIdle 在同一把锁内按「OnDisconnect → OnLastDisconnect → OnIdle」顺序触发。
	OnDisconnect func(*Conn)
}

// NewServer 创建 RPC 服务端；router 为空时新建空路由，logger 为空时丢弃内部日志。
func NewServer(router *Router, b bus.Bus, logger *slog.Logger) *Server {
	if router == nil {
		router = NewRouter()
	}
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Server{
		router: router,
		bus:    b,
		logger: logger,
		conns:  make(map[uint64]*Conn),
	}
}

// Serve 在 ln 上接受连接并分发请求，直到 ctx 取消或监听器出错。
// ctx 取消时关闭监听器与全部活跃连接，等待所有处理协程退出后返回 nil。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.mu.Lock()
	s.closed = false
	s.mu.Unlock()

	stopDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ln.Close()
			s.closeAllConns()
		case <-stopDone:
		}
	}()
	defer close(stopDone)

	var acceptErr error
	for {
		raw, err := ln.Accept()
		if err != nil {
			if ctx.Err() == nil {
				acceptErr = err
			}
			break
		}
		conn := &Conn{
			id:     s.nextConnID.Add(1),
			raw:    raw,
			reader: newFrameReader(raw),
		}
		if !s.addConn(conn) {
			_ = conn.closeRaw()
			break
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.removeConn(conn.id)
			s.serveConn(ctx, conn)
		}()
	}

	s.wg.Wait()
	return acceptErr
}

func (s *Server) addConn(c *Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.conns[c.id] = c
	return true
}

// HasOtherClient 与断连回调使用相同的客户端分类，尚未选择工作区的桌面也算在线。
func (s *Server) HasOtherClient(c *Conn) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hasOtherClientLocked(c, c.ClientInfo().Client)
}

func (s *Server) hasOtherClientLocked(c *Conn, client string) bool {
	for _, other := range s.conns {
		if other != c && other.ClientInfo().Client == client {
			return true
		}
	}
	return false
}

func (s *Server) removeConn(id uint64) {
	s.mu.Lock()
	c := s.conns[id]
	delete(s.conns, id)
	// 单连接状态释放先于同类客户端全断与空闲回调，供窗口注册表按连接回收登记。
	if c != nil && s.OnDisconnect != nil {
		s.OnDisconnect(c)
	}
	if !s.closed {
		if info := c.ClientInfo(); s.OnLastDisconnect != nil && info.Client != "" {
			if !s.hasOtherClientLocked(c, info.Client) {
				s.OnLastDisconnect(info)
			}
		}
		if len(s.conns) == 0 && s.OnIdle != nil {
			s.OnIdle()
		}
	}
	s.mu.Unlock()
}

func (s *Server) closeAllConns() {
	s.mu.Lock()
	s.closed = true
	conns := make([]*Conn, 0, len(s.conns))
	for _, c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()

	for _, c := range conns {
		_ = c.closeRaw()
	}
}

func (s *Server) serveConn(parentCtx context.Context, c *Conn) {
	connCtx, connCancel := context.WithCancel(parentCtx)
	var reqWG sync.WaitGroup
	defer func() {
		connCancel()
		_ = c.closeRaw()
		reqWG.Wait()
		c.stopSubscription(true)
	}()

	handshaken := false
	for {
		line, err := c.reader.ReadFrame()
		if err != nil {
			if errors.Is(err, ErrFrameTooLarge) {
				s.logger.Warn("rpc frame too large, closing connection", "conn_id", c.id)
			} else if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && connCtx.Err() == nil {
				s.logger.Debug("rpc read failed", "conn_id", c.id, "err", err)
			}
			return
		}

		// 握手在读协程内同步完成，防止后续请求在握手通过前并发执行。
		if !handshaken {
			if !s.handleHandshake(connCtx, c, line) {
				return
			}
			handshaken = true
			continue
		}

		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = c.writeError(nil, ParseError(err.Error()))
			continue
		}
		if req.JSONRPC != jsonrpcVersion || req.Method == "" {
			if len(req.ID) > 0 {
				_ = c.writeError(req.ID, InvalidRequest("invalid JSON-RPC 2.0 request"))
			}
			continue
		}

		reqWG.Add(1)
		go func(r rpcRequest) {
			defer reqWG.Done()
			s.handleRequest(connCtx, c, r)
		}(req)
	}
}

func (s *Server) handleHandshake(ctx context.Context, c *Conn, line []byte) bool {
	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		_ = c.writeError(nil, ParseError(err.Error()))
		return false
	}
	if req.JSONRPC != jsonrpcVersion || req.Method == "" {
		_ = c.writeError(req.ID, InvalidRequest("invalid JSON-RPC 2.0 request"))
		return false
	}
	if req.Method != api.SystemHello.Name {
		_ = c.writeError(req.ID, NotHandshaken())
		return false
	}

	res, rpcErr := s.processHello(ctx, c, req.Params)
	if rpcErr != nil {
		_ = c.writeError(req.ID, rpcErr)
		return false
	}
	return c.writeResult(req.ID, res) == nil
}

func (s *Server) processHello(ctx context.Context, c *Conn, rawParams json.RawMessage) (any, *Error) {
	trimmed := bytes.TrimSpace(rawParams)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, InvalidParams("missing system.hello params")
	}
	var params api.HelloParams
	if err := json.Unmarshal(trimmed, &params); err != nil {
		return nil, InvalidParams(err.Error())
	}
	if params.Protocol != api.ProtocolVersion {
		return nil, ProtocolVersionMismatch(api.ProtocolVersion, params.Protocol)
	}

	c.setClientInfo(ClientInfo{
		Protocol: params.Protocol,
		Client:   params.Client,
		Pid:      params.Pid,
	})

	if h, ok := s.router.lookup(api.SystemHello.Name); ok {
		res, err := s.invokeHandler(ctx, c, h, rawParams)
		if err != nil {
			return nil, toWireError(err)
		}
		return res, nil
	}
	return api.HelloResult{
		Protocol: api.ProtocolVersion,
		Pid:      os.Getpid(),
	}, nil
}

func (s *Server) handleRequest(ctx context.Context, c *Conn, req rpcRequest) {
	isNotification := len(bytes.TrimSpace(req.ID)) == 0

	switch req.Method {
	case api.SystemHello.Name:
		res, rpcErr := s.processHello(ctx, c, req.Params)
		if isNotification {
			return
		}
		if rpcErr != nil {
			_ = c.writeError(req.ID, rpcErr)
			return
		}
		_ = c.writeResult(req.ID, res)
		return

	case api.EventsSubscribe.Name:
		s.handleSubscribe(ctx, c, req, isNotification)
		return
	}

	h, ok := s.router.lookup(req.Method)
	if !ok {
		if !isNotification {
			_ = c.writeError(req.ID, MethodNotFound(req.Method))
		}
		return
	}

	res, err := s.invokeHandler(ctx, c, h, req.Params)
	if isNotification {
		return
	}
	if err != nil {
		_ = c.writeError(req.ID, toWireError(err))
		return
	}
	_ = c.writeResult(req.ID, res)
}

func (s *Server) handleSubscribe(ctx context.Context, c *Conn, req rpcRequest, isNotification bool) {
	var params api.SubscribeParams
	trimmed := bytes.TrimSpace(req.Params)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		if err := json.Unmarshal(trimmed, &params); err != nil {
			if !isNotification {
				_ = c.writeError(req.ID, InvalidParams(err.Error()))
			}
			return
		}
	}

	if s.bus == nil {
		if !isNotification {
			_ = c.writeError(req.ID, InternalError("event bus not configured"))
		}
		return
	}

	c.subOpMu.Lock()
	defer c.subOpMu.Unlock()

	c.stopSubscription(false)
	if ctx.Err() != nil {
		return
	}

	// 先在总线上建立订阅再写回响应，保证客户端收到成功响应后的首次 Publish 不会被遗漏；
	// 响应写出后再启动推送协程，确保响应帧先于事件通知发出。
	sub := s.bus.Subscribe(params.Topics)
	if !isNotification {
		if err := c.writeResult(req.ID, api.Empty{}); err != nil {
			sub.Cancel()
			return
		}
	}

	subCtx, subCancel := context.WithCancel(ctx)
	done := make(chan struct{})

	c.subMu.Lock()
	if c.subClosed || ctx.Err() != nil {
		c.subMu.Unlock()
		subCancel()
		sub.Cancel()
		return
	}
	c.sub = sub
	c.subCancel = subCancel
	c.subDone = done
	c.subMu.Unlock()

	go c.pumpEvents(subCtx, sub, done)
}

func (s *Server) invokeHandler(ctx context.Context, c *Conn, h Handler, params json.RawMessage) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.logger.Error("rpc handler panic", "conn_id", c.id, "panic", r)
			err = InternalError(fmt.Sprintf("internal panic: %v", r))
		}
	}()
	return h(ctx, c, params)
}
