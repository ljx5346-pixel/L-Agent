// Package preview 管理本地设计工作台的独立回环预览源：
// 每个选定稿件或只读历史修订绑定独立的 127.0.0.1 回环端口，提供静态回显、
// Vite HMR 代理与错误恢复状态通道，严格隔离管理 RPC 与其他稿件来源，并将静态构建关联到 S06 历史快照。
package preview

import (
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
)

// 服务模式取值，与 api.DesignPreviewMode* 保持一致。
const (
	ModeLive       = "live"
	ModeStatic     = "static"
	ModeStatus     = "status"
	ModeHistorical = "historical"
)

const (
	defaultDisconnectGrace   = 12 * time.Second
	defaultInitialConnectTTL = 60 * time.Second
	defaultBrowserDedupTTL   = 10 * time.Second
)

var (
	ErrClosed       = errors.New("design/preview: 预览管理器已关闭")
	ErrNotFound     = errors.New("design/preview: 预览目标不存在")
	ErrInvalidParam = errors.New("design/preview: 参数非法")
)

// ManagerConfig 是预览管理器的构造配置。
type ManagerConfig struct {
	Home               func() string
	Logger             *slog.Logger
	Catalog            *catalog.Store
	History            *history.Store
	Runtime            *designrt.Manager
	DisconnectGrace    time.Duration
	InitialConnectTTL  time.Duration
	BrowserDedupWindow time.Duration
	OnStatus           func(Status)
	OnClosed           func(ClosedEvent)
}

// OpenOptions 控制打开独立预览源的行为。
type OpenOptions struct {
	Revision       int
	LeaseOwner     string
	AllowedOrigins []string
	Offline        bool
	Async          bool
}

// BuildOptions 控制静态离线构建行为。
type BuildOptions struct {
	Offline   bool
	Sourcemap bool
}

// OpenResult 是打开或复用独立预览源的结果。
type OpenResult struct {
	Target  *Target
	LeaseID string
	Status  Status
}

// Status 描述单个预览目标（当前稿或历史修订）的运行与连接快照。
type Status struct {
	ID                 string
	Name               string
	WorkspacePath      string
	Dir                string
	Revision           int
	Historical         bool
	PreviewKey         string
	URL                string
	DevURL             string
	Origin             string
	ServingMode        string
	Status             string
	ActiveClients      int
	BrowserClients     int
	EmbedClients       int
	HasArtifact        bool
	ArtifactDir        string
	ArtifactEntry      string
	SourceGeneration   int64
	ArtifactGeneration int64
	ArtifactStale      bool
	EnvIssue           *designrt.EnvIssue
	Diagnostics        []designrt.Diagnostic
	UpdatedAt          int64
}

// BuildResult 扩展 runtime 构建结果，附加修订关联与 S06 快照绑定状态。
type BuildResult struct {
	designrt.BuildResult
	Revision         int
	Historical       bool
	ArtifactEntry    string
	SnapshotAttached bool
	SnapshotDigest   string
}

// DiagnosticsSnapshot 扩展 runtime 诊断快照，显式关联目标修订与预览源状态。
type DiagnosticsSnapshot struct {
	designrt.DiagnosticsSnapshot
	Revision    int
	Historical  bool
	URL         string
	ServingMode string
}

// ClosedEvent 描述预览目标断开或关闭事件。
type ClosedEvent struct {
	ID            string
	WorkspacePath string
	Revision      int
	Historical    bool
	PreviewKey    string
	Reason        string
	Timestamp     int64
}

// canonicalPreviewKey 按稿件目录和修订区分当前实时源与只读历史预览源，确保互不替换。
func canonicalPreviewKey(rec catalog.Record, revision int) string {
	base := strings.ToLower(filepath.Clean(rec.Dir))
	if revision > 0 {
		return fmt.Sprintf("%s#rev-%d", base, revision)
	}
	return base + "#live"
}

func artifactEntryPath(hasArtifact bool, artifactDir string) string {
	if !hasArtifact || strings.TrimSpace(artifactDir) == "" {
		return ""
	}
	return filepath.Join(artifactDir, "index.html")
}
