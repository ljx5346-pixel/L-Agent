// Package mcp 实现 MCP 客户端：管理配置中的 MCP 服务器集合，并把远端工具适配为 core.Tool。
// 本包仅依赖 internal/core 与外部 SDK。
package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
)

// 服务器传输类型取值，与 config.yaml 的 mcp.servers.<name>.type 一致。
const (
	TypeStdio = "stdio"
	TypeHTTP  = "http"
)

// DefaultConnectTimeout 是单个服务器的连接、握手与工具列举超时上限；超时只降级该服务，不影响其余服务。
const DefaultConnectTimeout = 30 * time.Second

// ErrAlreadyStarted 表示 Manager 已启动，重复启动会泄漏子进程与连接。
var ErrAlreadyStarted = errors.New("mcp: 管理器已启动")

// ServerConfig 描述一个 MCP 服务器的连接方式；Type 取 TypeStdio 或 TypeHTTP。
type ServerConfig struct {
	Type string
	// URL 是 TypeHTTP 的 Streamable HTTP 端点。
	URL string
	// Command 与 Args 是 TypeStdio 的子进程命令；两者中的 %ENV% 占位在启动前按当前进程环境展开。
	Command string
	Args    []string
}

// Options 配置 Manager。
type Options struct {
	// Servers 是服务器名到配置的映射；内部按名复制，调用方后续修改不影响本实例。
	Servers map[string]ServerConfig
	// Logger 接收连接降级与工具注册告警；为空时丢弃日志。
	Logger *slog.Logger
	// ClientName 与 ClientVersion 是 initialize 握手中上报的客户端标识。
	ClientName    string
	ClientVersion string
	// ConnectTimeout 是单服务连接超时；非正数时取 DefaultConnectTimeout。
	ConnectTimeout time.Duration
	// HTTPClient 是 Streamable HTTP 传输使用的 HTTP 客户端；为空时用 http.DefaultClient。
	HTTPClient *http.Client
}

// server 是一个服务器的运行期状态；cmd 与 job 仅 stdio 传输持有。
type server struct {
	name    string
	cfg     ServerConfig
	session *sdkmcp.ClientSession
	cmd     *exec.Cmd
	job     *job
}

// Manager 管理配置中的全部 MCP 服务器：并发连接、失败降级、工具注册与统一关闭。
// 零值不可用，须经 NewManager 创建；Stop 之后不可复用。
type Manager struct {
	opts    Options
	logger  *slog.Logger
	timeout time.Duration

	mu      sync.Mutex
	servers map[string]*server
	started bool
}

// NewManager 创建管理器实例并复制服务器配置；不做任何连接动作。
func NewManager(opts Options) *Manager {
	servers := make(map[string]*server, len(opts.Servers))
	for name, cfg := range opts.Servers {
		servers[name] = &server{
			name: name,
			cfg: ServerConfig{
				Type:    strings.ToLower(strings.TrimSpace(cfg.Type)),
				URL:     strings.TrimSpace(cfg.URL),
				Command: strings.TrimSpace(cfg.Command),
				Args:    slices.Clone(cfg.Args),
			},
		}
	}

	timeout := opts.ConnectTimeout
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	if strings.TrimSpace(opts.ClientName) == "" {
		opts.ClientName = "myagent"
	}
	if strings.TrimSpace(opts.ClientVersion) == "" {
		opts.ClientVersion = "dev"
	}

	return &Manager{
		opts:    opts,
		logger:  opts.Logger,
		timeout: timeout,
		servers: servers,
	}
}

// Start 并发连接全部服务器。单个服务失败只记日志并降级，不阻塞其余服务，故除重复启动外恒返回 nil。
func (m *Manager) Start(ctx context.Context) error {
	if m == nil {
		return errors.New("mcp: 管理器为空")
	}
	m.mu.Lock()
	if m.started {
		m.mu.Unlock()
		return ErrAlreadyStarted
	}
	m.started = true
	targets := m.sortedServers()
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, s := range targets {
		wg.Add(1)
		go func(s *server) {
			defer wg.Done()
			if err := m.connect(ctx, s); err != nil {
				m.logf("MCP 服务器连接失败，已降级", "server", s.name, "error", err)
			}
		}(s)
	}
	wg.Wait()
	return nil
}

// Stop 关闭全部会话并清理 stdio 子进程树；已连接与未连接的服务都会走到，保证不留残余进程。
// 关闭耗时由 SDK 会话（stdio 传输含最长 5 秒的子进程退出等待）与作业对象各自兜底，不受调用方上下文限制。
func (m *Manager) Stop(ctx context.Context) error {
	if m == nil {
		return nil
	}

	m.mu.Lock()
	targets := m.sortedServers()
	m.mu.Unlock()

	var firstErr error
	for _, s := range targets {
		if err := m.closeServer(s); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// RegisterTools 把全部已连接服务器的远端工具注册到 reg，注册名为 mcp__<服务名>__<工具名>。
// Start 时连接失败的服务在此懒重试一次；单服务失败只记日志，不影响其余服务的工具注册。
// 注册阶段没有调用方上下文可用，故使用后台上下文并以单服务超时兜底。
func (m *Manager) RegisterTools(reg *core.Registry) error {
	if m == nil {
		return errors.New("mcp: 管理器为空")
	}
	if reg == nil {
		return errors.New("mcp: 工具注册表不能为空")
	}

	m.mu.Lock()
	targets := m.sortedServers()
	m.mu.Unlock()

	ctx := context.Background()
	for _, s := range targets {
		if m.sessionOf(s) == nil {
			if err := m.connect(ctx, s); err != nil {
				m.logf("MCP 服务器懒连接失败，跳过其工具", "server", s.name, "error", err)
				continue
			}
		}
		if err := m.registerServerTools(ctx, reg, s); err != nil {
			m.logf("MCP 服务器工具注册失败", "server", s.name, "error", err)
		}
	}
	return nil
}

// Connected 返回当前已建立会话的服务器名，按字典序排列。
func (m *Manager) Connected() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, len(m.servers))
	for name, s := range m.servers {
		if s.session != nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// sortedServers 返回按服务器名排序的运行期状态切片；调用方须持有 m.mu。
func (m *Manager) sortedServers() []*server {
	names := make([]string, 0, len(m.servers))
	for name := range m.servers {
		names = append(names, name)
	}
	slices.Sort(names)
	targets := make([]*server, 0, len(names))
	for _, name := range names {
		targets = append(targets, m.servers[name])
	}
	return targets
}

func (m *Manager) sessionOf(s *server) *sdkmcp.ClientSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return s.session
}

// connect 建立单个服务器的会话；失败时返回包装后的错误，调用方负责记日志降级。
func (m *Manager) connect(ctx context.Context, s *server) error {
	connectCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	client := sdkmcp.NewClient(&sdkmcp.Implementation{
		Name:    m.opts.ClientName,
		Version: m.opts.ClientVersion,
	}, nil)

	var transport sdkmcp.Transport
	switch s.cfg.Type {
	case TypeHTTP:
		if s.cfg.URL == "" {
			return fmt.Errorf("mcp: 服务器 %q 缺少 url", s.name)
		}
		transport = &sdkmcp.StreamableClientTransport{
			Endpoint:   s.cfg.URL,
			HTTPClient: m.opts.HTTPClient,
		}
	case TypeStdio:
		cmd := exec.Command(expandEnv(s.cfg.Command), expandEnvAll(s.cfg.Args)...)
		configureStdioCmd(cmd)
		// 子进程 stderr 不接入日志：多数 MCP 服务器把 stderr 当调试通道，噪声会淹没降级告警。
		transport = &sdkmcp.CommandTransport{Command: cmd}
		s.cmd = cmd
	default:
		return fmt.Errorf("mcp: 服务器 %q 的传输类型 %q 不受支持", s.name, s.cfg.Type)
	}

	session, err := client.Connect(connectCtx, transport, nil)
	if err != nil {
		m.killProcess(s)
		return fmt.Errorf("mcp: 连接服务器 %q 失败: %w", s.name, err)
	}

	if s.cmd != nil && s.cmd.Process != nil {
		// CommandTransport 自行启动进程，无法以挂起方式先行纳入作业对象；
		// 握手期间已派生的后代进程可能逃逸作业，Stop 时仍由会话关闭与作业终止双重兜底。
		if j, jobErr := newJob(); jobErr != nil {
			m.logf("创建 Job Object 失败，子进程树清理降级", "server", s.name, "error", jobErr)
		} else if assignErr := j.assign(uint32(s.cmd.Process.Pid)); assignErr != nil {
			m.logf("把 MCP 子进程纳入 Job Object 失败", "server", s.name, "error", assignErr)
			j.close()
		} else {
			s.job = j
		}
	}

	m.mu.Lock()
	s.session = session
	m.mu.Unlock()
	return nil
}

// registerServerTools 列出远端工具并逐个注册；分页游标取尽为止。
func (m *Manager) registerServerTools(ctx context.Context, reg *core.Registry, s *server) error {
	session := m.sessionOf(s)
	if session == nil {
		return fmt.Errorf("mcp: 服务器 %q 尚未建立会话", s.name)
	}

	listCtx, cancel := context.WithTimeout(ctx, m.timeout)
	defer cancel()

	var cursor string
	for {
		res, err := session.ListTools(listCtx, &sdkmcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			return fmt.Errorf("mcp: 列出服务器 %q 的工具失败: %w", s.name, err)
		}
		for _, remote := range res.Tools {
			if remote == nil || strings.TrimSpace(remote.Name) == "" {
				continue
			}
			t, buildErr := newTool(m, s, remote)
			if buildErr != nil {
				m.logf("MCP 远端工具适配失败，已跳过", "server", s.name, "tool", remote.Name, "error", buildErr)
				continue
			}
			if regErr := reg.Register(t); regErr != nil {
				m.logf("MCP 工具注册失败，已跳过", "server", s.name, "tool", t.Name(), "error", regErr)
			}
		}
		if res.NextCursor == "" {
			return nil
		}
		cursor = res.NextCursor
	}
}

// closeServer 关闭单个服务器：先关会话（stdio 传输据此回收子进程），再兜底终止进程树。
func (m *Manager) closeServer(s *server) error {
	m.mu.Lock()
	session := s.session
	s.session = nil
	m.mu.Unlock()

	var firstErr error
	if session != nil {
		if err := session.Close(); err != nil {
			firstErr = fmt.Errorf("mcp: 关闭服务器 %q 的会话失败: %w", s.name, err)
		}
	}
	m.cleanupProcess(s)
	return firstErr
}

// killProcess 终止仍存活的 stdio 子进程并丢弃句柄；已由 SDK 回收的进程不再重复操作。
func (m *Manager) killProcess(s *server) {
	if s.cmd != nil && s.cmd.Process != nil {
		// Process.Kill 在进程已退出时返回 os.ErrProcessDone，属正常情况。
		_ = s.cmd.Process.Kill()
		_ = s.cmd.Wait()
	}
	m.cleanupProcess(s)
}

// cleanupProcess 兜底终止 stdio 子进程树并释放作业句柄；幂等，未持有进程时不做任何事。
// 子进程本身由 SDK 会话关闭时回收，此处不再重复 Kill 与 Wait，避免与 SDK 的回收并发。
func (m *Manager) cleanupProcess(s *server) {
	if s.job != nil {
		s.job.terminate()
		s.job.close()
		s.job = nil
	}
	s.cmd = nil
}

func (m *Manager) logf(msg string, args ...any) {
	if m == nil || m.logger == nil {
		return
	}
	m.logger.Warn(msg, args...)
}

// envPattern 匹配 Windows 风格的 %NAME% 环境变量占位。
var envPattern = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

// expandEnv 把 s 中的 %NAME% 替换为当前进程环境变量值；未定义的变量保留原样，避免静默改成空串。
func expandEnv(s string) string {
	return envPattern.ReplaceAllStringFunc(s, func(match string) string {
		if v, ok := os.LookupEnv(match[1 : len(match)-1]); ok {
			return v
		}
		return match
	})
}

// expandEnvAll 返回逐项展开后的参数副本。
func expandEnvAll(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = expandEnv(a)
	}
	return out
}
