package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/Microsoft/go-winio"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// clientEventBuffer 是客户端事件接收通道容量，与服务端单订阅者缓冲对齐。
const clientEventBuffer = 256

type rpcClientRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      uint64 `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcIncoming struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

type callResult struct {
	result json.RawMessage
	err    error
}

// Client 是命名管道 JSON-RPC 2.0 客户端，并发安全。
// 连接断开或调用 Close 后，全部挂起调用立即返回错误，Events 返回的通道随之关闭。
type Client struct {
	conn       net.Conn
	reader     *frameReader
	writeMu    sync.Mutex
	serverInfo api.HelloResult

	nextID atomic.Uint64

	mu       sync.Mutex
	pending  map[uint64]chan callResult
	closed   bool
	closeErr error

	events    chan api.Event
	closing   chan struct{}
	done      chan struct{}
	closeOnce sync.Once
}

// Dial 连接命名管道并自动完成 system.hello 握手。
// pipe 为空时使用 paths.PipeName()；pid 小于等于 0 时使用当前进程 PID。
func Dial(ctx context.Context, pipe, clientType string, pid int) (*Client, error) {
	if pipe == "" {
		pipe = paths.PipeName()
	}
	if pid <= 0 {
		pid = os.Getpid()
	}

	raw, err := winio.DialPipeContext(ctx, pipe)
	if err != nil {
		return nil, err
	}

	c := &Client{
		conn:    raw,
		reader:  newFrameReader(raw),
		pending: make(map[uint64]chan callResult),
		events:  make(chan api.Event, clientEventBuffer),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
	}
	go c.readLoop()

	info, err := Call(ctx, c, api.SystemHello, api.HelloParams{
		Protocol: api.ProtocolVersion,
		Client:   clientType,
		Pid:      pid,
	})
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	c.serverInfo = info
	return c, nil
}

// ServerInfo 返回握手时服务端下发的协议版本、版本号与进程号。
func (c *Client) ServerInfo() api.HelloResult { return c.serverInfo }

// Events 返回服务端事件通知通道；连接断开或关闭时通道被关闭。
func (c *Client) Events() <-chan api.Event { return c.events }

// Done 在读协程退出时关闭，供不消费事件的调用方监听断连。
func (c *Client) Done() <-chan struct{} { return c.done }

// DisconnectError 返回读循环退出时保存的原因，连接仍然正常时返回 nil。
func (c *Client) DisconnectError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeErr
}

// Close 主动关闭连接并等待读协程退出，重复调用安全。
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closing)
		err = c.conn.Close()
	})
	<-c.done
	return err
}

// Call 发起强类型 JSON-RPC 调用并等待响应；ctx 取消时仅放弃等待本次调用。
func Call[P, R any](ctx context.Context, c *Client, m api.Method[P, R], p P) (R, error) {
	var zero R
	if err := ctx.Err(); err != nil {
		return zero, err
	}

	id := c.nextID.Add(1)
	ch := make(chan callResult, 1)

	c.mu.Lock()
	if c.closed {
		err := c.closeErr
		c.mu.Unlock()
		return zero, err
	}
	c.pending[id] = ch
	c.mu.Unlock()

	req := rpcClientRequest{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Method:  m.Name,
		Params:  p,
	}

	c.writeMu.Lock()
	writeErr := writeFrame(c.conn, req)
	c.writeMu.Unlock()
	if writeErr != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return zero, writeErr
	}

	select {
	case res := <-ch:
		if res.err != nil {
			return zero, res.err
		}
		var out R
		trimmed := bytes.TrimSpace(res.result)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			if err := json.Unmarshal(trimmed, &out); err != nil {
				return zero, fmt.Errorf("rpc: decode result for %s: %w", m.Name, err)
			}
		}
		return out, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return zero, ctx.Err()
	}
}

func (c *Client) readLoop() {
	var loopErr error
	defer func() {
		if loopErr == nil {
			loopErr = ErrClosed
		}
		_ = c.conn.Close()
		c.failAll(loopErr)
		close(c.events)
		close(c.done)
	}()

	for {
		line, err := c.reader.ReadFrame()
		if err != nil {
			select {
			case <-c.closing:
				loopErr = ErrClosed
			default:
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
					loopErr = ErrClosed
				} else {
					loopErr = err
				}
			}
			return
		}

		var msg rpcIncoming
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}

		if msg.Method != "" {
			if msg.Method == api.NotifyEvent {
				var ev api.Event
				if err := json.Unmarshal(msg.Params, &ev); err != nil {
					continue
				}
				// 用 closing 分支避免调用方停止消费 Events 后 Close 发生死锁。
				select {
				case c.events <- ev:
				case <-c.closing:
					return
				}
			}
			continue
		}

		if len(msg.ID) == 0 {
			continue
		}
		var id uint64
		if err := json.Unmarshal(msg.ID, &id); err != nil {
			continue
		}

		c.mu.Lock()
		ch, ok := c.pending[id]
		if ok {
			delete(c.pending, id)
		}
		c.mu.Unlock()
		if !ok {
			continue
		}

		if msg.Error != nil {
			ch <- callResult{err: msg.Error}
		} else {
			ch <- callResult{result: msg.Result}
		}
	}
}

func (c *Client) failAll(err error) {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.closeErr = err
	}
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()

	for _, ch := range pending {
		ch <- callResult{err: err}
	}
}
