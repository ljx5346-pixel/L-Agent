package preview

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/history"
	designrt "github.com/ljx5346-pixel/L-Agent/internal/design/runtime"
)

// tryAttachCurrentSnapshotArtifact 在当前工作区源码与 S06 最新修订快照完全一致且尚未绑定产物时，
// 将静态产物目录关联到该 S06 修订（非快照版本或脏工作区不强行覆盖）。
func (m *Manager) tryAttachCurrentSnapshotArtifact(ctx context.Context, rec catalog.Record, artifactDir string) (bool, string) {
	if m.history == nil || strings.TrimSpace(artifactDir) == "" {
		return false, ""
	}
	indexPath := filepath.Join(artifactDir, "index.html")
	if info, err := os.Stat(indexPath); err != nil || info.IsDir() {
		return false, ""
	}
	v, err := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, rec.Manifest.Revision)
	if err != nil {
		return false, ""
	}
	if v.ArtifactDir != "" {
		return true, v.Digest
	}
	digest, err := computeDraftHistoryDigest(ctx, rec.Dir, rec.Manifest)
	if err != nil || digest != v.Digest {
		return false, ""
	}
	if _, attachErr := m.history.AttachArtifact(ctx, rec.WorkspacePath, rec.Manifest.ID, rec.Manifest.Revision, digest, artifactDir); attachErr != nil {
		if errors.Is(attachErr, catalog.ErrConflict) {
			if refreshed, refErr := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, rec.Manifest.Revision); refErr == nil && refreshed.ArtifactDir != "" {
				return true, refreshed.Digest
			}
		}
		return false, ""
	}
	return true, digest
}

// resolveOrBuildHistoricalArtifact 解析指定 S06 历史修订的构建产物：
// 1. 优先返回该修订已关联的不可变产物目录；
// 2. 若当前在手稿修订与摘要仍一致且已有可用 dist，直接关联复用；
// 3. 否则在隔离暂存目录恢复该修订源码执行一次构建并绑定到历史快照，不触碰当前稿件目录。
func (m *Manager) resolveOrBuildHistoricalArtifact(
	ctx context.Context,
	rec catalog.Record,
	revision int,
	opts BuildOptions,
	allowBuild bool,
) (ver history.Version, buildRes *designrt.BuildResult, attached bool, err error) {
	if m.history == nil {
		return history.Version{}, nil, false, fmt.Errorf("%w: 历史版本库未就绪", ErrInvalidParam)
	}
	v, err := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, revision)
	if err != nil {
		return history.Version{}, nil, false, err
	}
	if v.ArtifactDir != "" {
		if info, statErr := os.Stat(filepath.Join(v.ArtifactDir, "index.html")); statErr == nil && !info.IsDir() {
			return v, nil, true, nil
		}
	}

	// 若在手工作区与历史快照摘要仍完全匹配，直接关联当前 dist 避免重复编译。
	currentDist := filepath.Join(rec.Dir, "dist")
	if info, statErr := os.Stat(filepath.Join(currentDist, "index.html")); statErr == nil && !info.IsDir() {
		if digest, digErr := computeDraftHistoryDigest(ctx, rec.Dir, rec.Manifest); digErr == nil && digest == v.Digest {
			if attachedDir, attachErr := m.history.AttachArtifact(ctx, rec.WorkspacePath, rec.Manifest.ID, revision, v.Digest, currentDist); attachErr == nil {
				v.ArtifactDir = attachedDir
				return v, nil, true, nil
			}
		}
	}

	if !allowBuild {
		return v, nil, false, nil
	}
	if m.runtime == nil {
		return v, nil, false, fmt.Errorf("%w: 运行时服务未就绪", ErrInvalidParam)
	}

	stageBase := filepath.Join(m.home(), "design", "preview", "hist-stage")
	if mkErr := os.MkdirAll(stageBase, 0o700); mkErr != nil {
		return v, nil, false, mkErr
	}
	stageDir, mkErr := os.MkdirTemp(stageBase, fmt.Sprintf("v%d-", revision))
	if mkErr != nil {
		return v, nil, false, mkErr
	}
	defer os.RemoveAll(stageDir)

	if copyErr := copyTree(v.Dir, stageDir); copyErr != nil {
		return v, nil, false, copyErr
	}

	// 使用隔离临时 ID 防止污染主稿件在 userData/design/runtime/<id> 下的 artifact.json。
	stagedManifest := v.Manifest
	stagedManifest.ID = fmt.Sprintf("%s-hist-%d-%s", rec.Manifest.ID, revision, randomHex(4))
	manifestBytes, marshalErr := json.MarshalIndent(stagedManifest, "", "  ")
	if marshalErr != nil {
		return v, nil, false, marshalErr
	}
	manifestPath := filepath.Join(stageDir, catalog.ManifestFileName)
	if writeErr := os.WriteFile(manifestPath, append(manifestBytes, '\n'), 0o600); writeErr != nil {
		return v, nil, false, writeErr
	}

	stagedRec := catalog.Record{
		Manifest:      stagedManifest,
		Dir:           stageDir,
		ManifestPath:  manifestPath,
		WorkspacePath: rec.WorkspacePath,
	}
	defer func() {
		_, _ = m.runtime.CloseDraft(stagedRec)
		_ = os.RemoveAll(filepath.Join(m.home(), "design", "runtime", stagedManifest.ID))
	}()

	res, buildErr := m.runtime.Build(ctx, stagedRec, designrt.BuildOptions{
		Offline:   opts.Offline,
		Sourcemap: opts.Sourcemap,
	})
	if buildErr != nil || !res.Success {
		return v, &res, false, buildErr
	}

	attachedDir, attachErr := m.history.AttachArtifact(ctx, rec.WorkspacePath, rec.Manifest.ID, revision, v.Digest, res.ArtifactDir)
	if attachErr != nil {
		if errors.Is(attachErr, catalog.ErrConflict) {
			if refreshed, refErr := m.history.Resolve(ctx, rec.WorkspacePath, rec.Manifest.ID, revision); refErr == nil && refreshed.ArtifactDir != "" {
				v = refreshed
				res.ArtifactDir = refreshed.ArtifactDir
				return v, &res, true, nil
			}
		}
		return v, &res, false, attachErr
	}
	v.ArtifactDir = attachedDir
	res.ArtifactDir = attachedDir
	return v, &res, true, nil
}

// computeDraftHistoryDigest 采用与 S06 history/files.go 完全一致的排除集与摘要结构计算当前目录指纹。
func computeDraftHistoryDigest(ctx context.Context, dir string, m catalog.Manifest) (string, error) {
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if historyExcluded(rel) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: %s", catalog.ErrUnsafePath, rel)
		}
		sum, err := hashFileSHA256(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		return "", err
	}

	m.ID, m.Name, m.Source = "", "", catalog.Source{}
	m.Revision, m.ArtifactGeneration, m.CreatedAt, m.UpdatedAt = 0, 0, 0, 0
	m.Extra = nil
	data, err := json.Marshal(struct {
		Manifest catalog.Manifest
		Files    map[string]string
	}{m, files})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func historyExcluded(rel string) bool {
	name := strings.ToLower(filepath.Base(rel))
	switch name {
	case ".history", "node_modules", "dist", ".git", ".vite", ".vite-temp", ".cache", ".npm", ".pnpm-store", ".turbo", ".parcel-cache", ".next", ".nuxt", ".output", ".runtime", ".logs":
		return true
	}
	return strings.EqualFold(rel, catalog.ManifestFileName) ||
		(strings.HasPrefix(name, "design.json.") && strings.HasSuffix(name, ".tmp")) ||
		strings.HasSuffix(name, ".tsbuildinfo")
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: %s", catalog.ErrUnsafePath, rel)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
