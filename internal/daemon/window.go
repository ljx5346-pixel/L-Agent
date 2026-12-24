package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// windowClaim 是一条连接当前登记的窗口标识与占用目录。
type windowClaim struct {
	windowID      string
	workspacePath string
	// normKey 是 workspacePath 的匹配键：规范化后再转小写，供 Windows 大小写不敏感比较。
	normKey string
}

// windowService 维护“规范化工作目录 ↔ 唯一在线桌面窗口”的单占登记，
// 并提供按目录边界最长前缀解析工作区的查询能力。
type windowService struct {
	statelessService
	d      *deps
	logger *slog.Logger

	mu sync.Mutex
	// byConn 是连接 → 登记窗口的正向映射。
	byConn map[*rpc.Conn]windowClaim
	// byWorkspace 是目录匹配键 → 占用连接的反向映射，保证同一目录只有一个占用者。
	byWorkspace map[string]*rpc.Conn
}

// newWindowService 创建窗口注册表服务。
func newWindowService(d *deps) *windowService {
	return &windowService{
		d:           d,
		logger:      d.logger.With("module", "window"),
		byConn:      make(map[*rpc.Conn]windowClaim),
		byWorkspace: make(map[string]*rpc.Conn),
	}
}

func (*windowService) Name() string { return "window" }

func (s *windowService) RegisterRPC(r *rpc.Router) {
	rpc.Register(r, api.WindowClaim, func(_ context.Context, c *rpc.Conn, p api.WindowClaimParams) (api.WindowClaimResult, error) {
		return s.claim(c, p)
	})
	rpc.Register(r, api.WindowResolveWorkspace, func(_ context.Context, _ *rpc.Conn, p api.WindowResolveWorkspaceParams) (api.WindowResolveWorkspaceResult, error) {
		return s.resolveWorkspace(p), nil
	})
}

// normalizeWorkspaceKey 按 store.NormalizePath 规范化目录并转小写，作为跨窗口比较键。
func normalizeWorkspaceKey(path string) (norm string, key string, err error) {
	norm, err = store.NormalizePath(strings.TrimSpace(path))
	if err != nil {
		return "", "", err
	}
	return norm, strings.ToLower(norm), nil
}

// claim 登记当前连接占用的工作目录：目录被其他连接占用时报冲突，
// workspacePath 为空时释放当前连接已有的登记。
func (s *windowService) claim(c *rpc.Conn, p api.WindowClaimParams) (api.WindowClaimResult, error) {
	windowID := strings.TrimSpace(p.WindowID)
	if windowID == "" {
		return api.WindowClaimResult{}, rpc.InvalidParams("windowId 不能为空")
	}

	if strings.TrimSpace(p.WorkspacePath) == "" {
		s.releaseConn(c)
		return api.WindowClaimResult{Claimed: true, OwnerWindowID: windowID}, nil
	}

	norm, key, err := normalizeWorkspaceKey(p.WorkspacePath)
	if err != nil {
		return api.WindowClaimResult{}, rpc.InvalidParams(err.Error())
	}

	s.mu.Lock()
	if owner, ok := s.byWorkspace[key]; ok && owner != c {
		// 目录已被另一个连接占用：不改变任何登记，只回报占用方并按需请求其聚焦。
		ownerWindowID := s.byConn[owner].windowID
		s.mu.Unlock()
		if p.FocusOnConflict {
			s.d.bus.Publish(api.TopicWindowFocus, api.WindowFocusEvent{
				WindowID:      ownerWindowID,
				WorkspacePath: norm,
			})
		}
		return api.WindowClaimResult{
			Claimed:       false,
			Conflict:      true,
			OwnerWindowID: ownerWindowID,
			WorkspacePath: norm,
		}, nil
	}

	// 未被占用或已归属当前连接：释放旧目录后写入新登记。
	if prev, ok := s.byConn[c]; ok && prev.normKey != key {
		if s.byWorkspace[prev.normKey] == c {
			delete(s.byWorkspace, prev.normKey)
		}
	}
	s.byConn[c] = windowClaim{windowID: windowID, workspacePath: norm, normKey: key}
	s.byWorkspace[key] = c
	s.mu.Unlock()

	return api.WindowClaimResult{
		Claimed:       true,
		Conflict:      false,
		OwnerWindowID: windowID,
		WorkspacePath: norm,
	}, nil
}

// resolveWorkspace 在所有在线登记的工作区中查找与 Path 精确相等或目录边界前缀匹配的最深目录。
func (s *windowService) resolveWorkspace(p api.WindowResolveWorkspaceParams) api.WindowResolveWorkspaceResult {
	norm, key, err := normalizeWorkspaceKey(p.Path)
	if err != nil {
		return api.WindowResolveWorkspaceResult{Matched: false, WorkspacePath: norm}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	bestPath, bestWindow := "", ""
	bestLen := -1
	for wsKey, conn := range s.byWorkspace {
		if !pathHasPrefixKey(key, wsKey) {
			continue
		}
		if len(wsKey) <= bestLen {
			continue
		}
		bestLen = len(wsKey)
		bestPath = s.byConn[conn].workspacePath
		bestWindow = s.byConn[conn].windowID
	}
	if bestLen < 0 {
		return api.WindowResolveWorkspaceResult{Matched: false, WorkspacePath: norm}
	}
	return api.WindowResolveWorkspaceResult{
		WorkspacePath: bestPath,
		Matched:       true,
		WindowID:      bestWindow,
	}
}

// pathHasPrefixKey 判断 path 是否等于 base 或位于 base 之下；前缀匹配必须落在目录边界上，
// 避免 "d:\proj" 误匹配 "d:\proj2"。两侧入参都是已转小写的规范化路径。
func pathHasPrefixKey(path, base string) bool {
	if path == base {
		return true
	}
	if !strings.HasPrefix(path, base) {
		return false
	}
	// 盘符根目录 "d:\" 自带分隔符，其余目录需补齐一个分隔符再比较。
	if strings.HasSuffix(base, string(filepath.Separator)) {
		return true
	}
	return path[len(base)] == filepath.Separator
}

// releaseConn 释放该连接占用的目录登记，返回被释放的规范化目录（未占用时为空）。
func (s *windowService) releaseConn(c *rpc.Conn) string {
	s.mu.Lock()
	claim, ok := s.byConn[c]
	if !ok {
		s.mu.Unlock()
		return ""
	}
	delete(s.byConn, c)
	if s.byWorkspace[claim.normKey] == c {
		delete(s.byWorkspace, claim.normKey)
	}
	s.mu.Unlock()
	return claim.workspacePath
}
