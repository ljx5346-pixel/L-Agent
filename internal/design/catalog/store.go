package catalog

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

// Store 管理本地稿件目录。所有方法并发安全，索引在每次查询时从磁盘清单重建，
// 因此外部工具直接检查目录即可恢复，不依赖进程内状态或会话记录。
type Store struct {
	mu sync.Mutex
	// home 返回 L 用户数据目录，默认取 paths.Home，测试或上层装配可替换。
	home func() string
}

// New 创建稿件目录管理器，独立稿落在 L 用户数据目录下。
func New() *Store {
	return &Store{home: paths.Home}
}

// NewWithHome 创建使用指定数据目录的管理器。
func NewWithHome(home func() string) *Store {
	return &Store{home: home}
}

// Create 在工作区内创建一份稿件；workspacePath 为空时在 L 数据目录创建独立稿。
// 同名稿件通过稳定 ID 区分子目录，不覆盖已有稿件。
func (s *Store) Create(ctx context.Context, workspacePath string, in CreateInput) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	workspace, root, _, err := designsRoot(workspacePath, s.home())
	if err != nil {
		return Record{}, err
	}
	base := workspace
	if base == "" {
		base = filepath.Dir(root)
	}

	framework, language, adaptMode := normalizeSelection(in)
	entry := strings.TrimSpace(in.Entry)
	if entry == "" {
		entry = defaultEntry(framework, language)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = framework + " 稿件"
	}

	now := time.Now().UnixMilli()
	m := Manifest{
		SchemaVersion:      SchemaVersion,
		Name:               name,
		CreatedAt:          now,
		UpdatedAt:          now,
		Revision:           1,
		ArtifactGeneration: 0,
		Framework:          framework,
		Language:           language,
		AdaptMode:          adaptMode,
		TargetPackage:      strings.TrimSpace(in.TargetPackage),
		PackageManager:     strings.TrimSpace(in.PackageManager),
		Styling:            strings.TrimSpace(in.Styling),
		Entry:              entry,
		Pages:              append([]string(nil), in.Pages...),
		Source:             Source{Kind: "new"},
		Options:            cloneRawMap(in.Options),
	}
	if adaptMode == AdaptModeStandalone {
		m.TargetPackage = ""
	}

	id, err := newID()
	if err != nil {
		return Record{}, err
	}
	m.ID = id
	if validateErr := validateManifest(&m, true); validateErr != nil {
		return Record{}, validateErr
	}
	if !validID(m.ID) {
		return Record{}, ErrInvalid
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ensureRoot(root, base, true); err != nil {
		return Record{}, err
	}

	dir := filepath.Join(root, slugifyName(m.Name)+"-"+m.ID)
	if !within(root, dir) {
		return Record{}, ErrUnsafePath
	}
	if _, statErr := os.Lstat(dir); statErr == nil {
		return Record{}, ErrConflict
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return Record{}, statErr
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return Record{}, err
	}
	created := true
	defer func() {
		if created {
			_ = os.RemoveAll(dir)
		}
	}()
	for _, sub := range []string{"src", "assets", ".history", "dist"} {
		if err := os.Mkdir(filepath.Join(dir, sub), 0o700); err != nil {
			return Record{}, err
		}
	}
	manifestPath := filepath.Join(dir, ManifestFileName)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return Record{}, err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(manifestPath, raw); err != nil {
		return Record{}, err
	}
	created = false
	return Record{
		Manifest:      m,
		Dir:           dir,
		ManifestPath:  manifestPath,
		WorkspacePath: workspace,
	}, nil
}

// List 扫描工作区内的稿件清单并重建索引；根目录不存在时返回空列表。
func (s *Store) List(ctx context.Context, workspacePath string) ([]Record, error) {
	return s.scan(ctx, workspacePath)
}

// Rebuild 强制从磁盘清单重建工作区索引，语义与 List 一致。
func (s *Store) Rebuild(ctx context.Context, workspacePath string) ([]Record, error) {
	return s.scan(ctx, workspacePath)
}

func (s *Store) scan(ctx context.Context, workspacePath string) ([]Record, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	workspace, root, _, err := designsRoot(workspacePath, s.home())
	if err != nil {
		return nil, err
	}
	base := workspace
	if base == "" {
		base = filepath.Dir(root)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ensureRoot(root, base, false); err != nil {
		return nil, err
	}
	entries, readErr := os.ReadDir(root)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return []Record{}, nil
		}
		return nil, readErr
	}

	seen := make(map[string]struct{}, len(entries))
	records := make([]Record, 0, len(entries))
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if entry.IsDir() == false && entry.Type()&os.ModeSymlink == 0 {
			continue
		}
		// 拒绝链接目录与逃出稿件根的目录。
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		resolved, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil || !within(root, resolved) {
			continue
		}
		info, statErr := os.Stat(dir)
		if statErr != nil || !info.IsDir() {
			continue
		}
		rec, recErr := readRecord(dir, workspace)
		if recErr != nil {
			continue
		}
		if _, dup := seen[rec.Manifest.ID]; dup {
			continue
		}
		seen[rec.Manifest.ID] = struct{}{}
		records = append(records, rec)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Manifest.UpdatedAt != records[j].Manifest.UpdatedAt {
			return records[i].Manifest.UpdatedAt > records[j].Manifest.UpdatedAt
		}
		return records[i].Manifest.ID < records[j].Manifest.ID
	})
	return records, nil
}

// Info 在指定工作区内按稳定 ID 查询稿件，不跨工作区匹配。
func (s *Store) Info(ctx context.Context, workspacePath, id string) (Record, error) {
	if !validID(id) {
		return Record{}, ErrNotFound
	}
	records, err := s.scan(ctx, workspacePath)
	if err != nil {
		return Record{}, err
	}
	for _, rec := range records {
		if rec.Manifest.ID == id {
			return rec, nil
		}
	}
	return Record{}, ErrNotFound
}

// Update 读取指定稿件的清单，经 mutate 修改后校验并原子写回，同时递增修订号与更新时间。
// 未在 mutate 中触碰的扩展选项与未知顶层字段原样保留。
func (s *Store) Update(ctx context.Context, workspacePath, id string, mutate func(*Manifest) error) (Record, error) {
	if err := ctx.Err(); err != nil {
		return Record{}, err
	}
	if !validID(id) || mutate == nil {
		return Record{}, ErrInvalid
	}
	workspace, root, _, err := designsRoot(workspacePath, s.home())
	if err != nil {
		return Record{}, err
	}
	base := workspace
	if base == "" {
		base = filepath.Dir(root)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ensureRoot(root, base, false); err != nil {
		return Record{}, err
	}
	dir, rec, err := findRecord(root, workspace, id)
	if err != nil {
		return Record{}, err
	}
	next := rec.Manifest
	next.Options = cloneRawMap(rec.Manifest.Options)
	next.Extra = cloneRawMap(rec.Manifest.Extra)
	if err := mutate(&next); err != nil {
		return Record{}, err
	}
	if next.ID != id {
		return Record{}, ErrInvalid
	}
	now := time.Now().UnixMilli()
	next.Revision = rec.Manifest.Revision + 1
	next.UpdatedAt = now
	if next.SchemaVersion == 0 {
		next.SchemaVersion = SchemaVersion
	}
	if validateErr := validateManifest(&next, false); validateErr != nil {
		return Record{}, validateErr
	}
	manifestPath := filepath.Join(dir, ManifestFileName)
	if err := checkManifestLink(manifestPath); err != nil {
		return Record{}, err
	}
	raw, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return Record{}, err
	}
	raw = append(raw, '\n')
	if err := writeFileAtomic(manifestPath, raw); err != nil {
		return Record{}, err
	}
	return Record{Manifest: next, Dir: dir, ManifestPath: manifestPath, WorkspacePath: workspace}, nil
}

// findRecord 在稿件根内按 ID 定位目录并读取清单，调用方须持有互斥锁。
func findRecord(root, workspace, id string) (string, Record, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", Record{}, ErrNotFound
		}
		return "", Record{}, err
	}
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		resolved, evalErr := filepath.EvalSymlinks(dir)
		if evalErr != nil || !within(root, resolved) {
			continue
		}
		rec, readErr := readRecord(dir, workspace)
		if readErr != nil {
			continue
		}
		if rec.Manifest.ID == id {
			return dir, rec, nil
		}
	}
	return "", Record{}, ErrNotFound
}

// readRecord 读取并宽松校验一份 design.json；损坏或链接逃逸返回错误由调用方跳过。
func readRecord(dir, workspace string) (Record, error) {
	manifestPath := filepath.Join(dir, ManifestFileName)
	if err := checkManifestLink(manifestPath); err != nil {
		return Record{}, err
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return Record{}, err
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Record{}, err
	}
	if err := validateManifest(&m, false); err != nil {
		return Record{}, err
	}
	return Record{
		Manifest:      m,
		Dir:           dir,
		ManifestPath:  manifestPath,
		WorkspacePath: workspace,
	}, nil
}

// newID 生成稳定稿件 ID：d- 前缀加 8 字节随机数的十六进制。
func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成稿件 ID 失败: %w", err)
	}
	return idPrefix + hex.EncodeToString(b[:]), nil
}

func cloneRawMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out
}
