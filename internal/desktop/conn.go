package desktop

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const (
	rpcTimeout     = 5 * time.Second
	dialTimeout    = 2 * time.Second
	daemonStartMax = 10 * time.Second
	reconnectEvery = 2 * time.Second

	// 宿主连接状态与多窗口生命周期事件主题，经 SSE 推送给前端。
	TopicBridgeConnected      = "bridge.connected"
	TopicBridgeDisconnected   = "bridge.disconnected"
	TopicBridgeReconnected    = "bridge.reconnected"
	TopicPopoutOpened         = "popout.opened"
	TopicPopoutReady          = "popout.ready"
	TopicPopoutFailed         = "popout.failed"
	TopicPopoutBounds         = "popout.bounds"
	TopicPopoutClosed         = "popout.closed"
	TopicWindowDisplayChanged = "window.display_changed"
)

// subscribeTopics 是桌面宿主订阅的全部 M0+M1+M3 事件主题，声明在 bridge.go。
// dialHello 连接命名管道并完成 system.hello 握手。
func dialHello(parent context.Context) (*rpc.Client, error) {
	ctx, cancel := context.WithTimeout(parent, dialTimeout)
	defer cancel()
	return rpc.Dial(ctx, "", api.ClientDesktop, os.Getpid())
}

// dialOrStart 先直接连接；失败时自动执行 `myagent daemon start` 拉起服务后重试一次。
// 服务端明确拒绝握手（如协议版本不一致）时不拉起服务。
func dialOrStart(parent context.Context, log *slog.Logger) (*rpc.Client, error) {
	c, err := dialHello(parent)
	if err == nil {
		return c, nil
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return nil, err
	}
	log.Info("连接服务失败，尝试自动拉起 daemon", "err", err.Error())

	exe, exeErr := os.Executable()
	if exeErr != nil {
		return nil, exeErr
	}
	ctx, cancel := context.WithTimeout(parent, daemonStartMax)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "daemon", "start")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	if out, runErr := cmd.CombinedOutput(); runErr != nil {
		log.Warn("daemon start 失败", "err", runErr.Error(), "output", string(out))
	}
	return dialHello(parent)
}

// subscribe 订阅桌面宿主启动时声明的全部事件主题。
func subscribe(parent context.Context, c *rpc.Client) error {
	ctx, cancel := context.WithTimeout(parent, rpcTimeout)
	defer cancel()
	_, err := rpc.Call(ctx, c, api.EventsSubscribe, api.SubscribeParams{Topics: subscribeTopics})
	return err
}

// connManager 管理桌面宿主到 daemon 的命名管道连接、事件转发与断线每 2 秒自动重连。
type connManager struct {
	log     *slog.Logger
	onEvent func(api.Event)
	// onReady 在首次连接成功与每次重连成功后被调用，供宿主重申领窗口目录登记。
	onReady func()

	mu     sync.RWMutex
	client *rpc.Client

	cancel    context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
}

func newConnManager(log *slog.Logger) *connManager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &connManager{log: log}
}

// Start 执行首次连接（必要时自动拉起 daemon）、握手与订阅，随后在后台维护事件泵与断线重连循环。
func (m *connManager) Start(parent context.Context) {
	ctx, cancel := context.WithCancel(parent)
	m.cancel = cancel

	if c, err := dialOrStart(ctx, m.log); err != nil {
		m.log.Warn("首次连接服务失败，将在后台持续重连", "err", err.Error())
	} else if err := subscribe(ctx, c); err != nil {
		_ = c.Close()
		m.log.Warn("首次订阅事件失败，将在后台持续重连", "err", err.Error())
	} else {
		m.setClient(c)
		m.log.Info("已连接服务并完成事件订阅", "daemon_pid", c.ServerInfo().Pid)
		m.notifyReady()
	}

	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		m.loop(ctx)
	}()
}

// Client 返回当前活跃的 RPC 客户端，未连接时返回 nil。
func (m *connManager) Client() *rpc.Client {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.client
}

// Connected 返回当前是否已连接 daemon。
func (m *connManager) Connected() bool {
	return m.Client() != nil
}

// Status 返回当前 daemon 连接状态与服务端进程号（未连接时 PID 为 0），供主窗与独立子窗共享查询。
func (m *connManager) Status() (connected bool, daemonPID int) {
	c := m.Client()
	if c == nil {
		return false, 0
	}
	return true, c.ServerInfo().Pid
}

// SetEventHandler 线程安全地注册事件广播回调。
func (m *connManager) SetEventHandler(fn func(api.Event)) {
	m.mu.Lock()
	m.onEvent = fn
	m.mu.Unlock()
}

// SetReadyHandler 线程安全地注册连接就绪/重连成功回调。
func (m *connManager) SetReadyHandler(fn func()) {
	m.mu.Lock()
	m.onReady = fn
	m.mu.Unlock()
}

// notifyReady 在连接就绪后调用已注册的回调，未注册时为空操作。
func (m *connManager) notifyReady() {
	m.mu.RLock()
	fn := m.onReady
	m.mu.RUnlock()
	if fn != nil {
		fn()
	}
}

// Close 停止后台重连并关闭当前管道连接；等待后台协程退出设上限，防止阻塞桌面进程退出。
func (m *connManager) Close() {
	m.closeOnce.Do(func() {
		if m.cancel != nil {
			m.cancel()
		}
		m.mu.Lock()
		c := m.client
		m.client = nil
		m.mu.Unlock()
		if c != nil {
			_ = c.Close()
		}
		done := make(chan struct{})
		go func() {
			m.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(1500 * time.Millisecond):
		}
	})
}

func (m *connManager) setClient(c *rpc.Client) {
	m.mu.Lock()
	m.client = c
	m.mu.Unlock()
}

func (m *connManager) clearClient(expected *rpc.Client) {
	m.mu.Lock()
	if m.client == expected {
		m.client = nil
	}
	m.mu.Unlock()
}

func (m *connManager) emit(ev api.Event) {
	m.mu.RLock()
	fn := m.onEvent
	m.mu.RUnlock()
	if fn != nil {
		fn(ev)
	}
}

func (m *connManager) loop(ctx context.Context) {
	for {
		c := m.Client()
		if c != nil {
			m.pumpEvents(ctx, c)
			if ctx.Err() != nil {
				return
			}
			m.clearClient(c)
			_ = c.Close()
			m.log.Warn("与服务连接已断开，每 2 秒尝试重连", "daemon_pid", c.ServerInfo().Pid, "err", c.DisconnectError())
			m.emit(api.Event{Topic: TopicBridgeDisconnected})
		}

		timer := time.NewTimer(reconnectEvery)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		next, err := dialHello(ctx)
		if err != nil {
			m.log.Debug("重连服务失败", "err", err.Error())
			continue
		}
		if err := subscribe(ctx, next); err != nil {
			_ = next.Close()
			m.log.Warn("重连后订阅事件失败", "err", err.Error())
			continue
		}
		m.setClient(next)
		m.log.Info("重连服务成功并已重新订阅事件", "daemon_pid", next.ServerInfo().Pid)
		m.emit(api.Event{Topic: TopicBridgeReconnected})
		m.notifyReady()
	}
}

func (m *connManager) pumpEvents(ctx context.Context, c *rpc.Client) {
	events := c.Events()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-events:
			if !ok {
				return
			}
			// 总线溢出会终止订阅但保留 RPC 连接。先恢复订阅再通知页面补读，避免补读期间再次漏行。
			if ev.Topic == api.TopicEventsOverflow {
				if err := subscribe(ctx, c); err != nil {
					m.log.Warn("事件溢出后重新订阅失败，转为重连", "err", err)
					return
				}
			}
			m.emit(ev)
		}
	}
}
