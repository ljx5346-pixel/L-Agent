package history

import (
	"context"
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

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
)

// 源码包保留自定义入口、包描述、锁文件及静态资源。运行器和包管理器可在子包内生成缓存。
func excluded(rel string) bool {
	name := strings.ToLower(filepath.Base(rel))
	switch name {
	case ".history", "node_modules", "dist", ".git", ".vite", ".vite-temp", ".cache", ".npm", ".pnpm-store", ".turbo", ".parcel-cache", ".next", ".nuxt", ".output", ".runtime", ".logs":
		return true
	}
	return strings.EqualFold(rel, catalog.ManifestFileName) ||
		strings.HasPrefix(name, "design.json.") && strings.HasSuffix(name, ".tmp") ||
		strings.HasSuffix(name, ".tsbuildinfo")
}

// 防止手工替换的历史目录、联接点或清单把读写重定向到其他稿件。
func checkPath(path string, dir bool) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.IsDir() != dir || !dir && !info.Mode().IsRegular() {
		return catalog.ErrUnsafePath
	}
	return nil
}

func copyFile(src, dst string, h io.Writer) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if dst == "" {
		_, err = io.Copy(h, in)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = io.Copy(io.MultiWriter(out, h), in)
	return errors.Join(err, out.Close())
}

type fileSet map[string]string

// scan 按相对路径记录文件摘要，复制时直接散列写入的字节。空目录不参与版本判定。
func scan(ctx context.Context, dir, dst string, source bool) (fileSet, error) {
	if err := checkPath(dir, true); err != nil {
		return nil, err
	}
	files := make(fileSet)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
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
		if source && excluded(rel) {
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
		target := ""
		if dst != "" {
			target = filepath.Join(dst, rel)
		}
		h := sha256.New()
		if err := copyFile(path, target, h); err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = hex.EncodeToString(h.Sum(nil))
		return nil
	})
	return files, err
}

// 仅入口、页面、依赖选型等可影响重放的元数据参与摘要，恢复记录和构建代次不会触发重复快照。
func (files fileSet) digest(m catalog.Manifest) (string, error) {
	m.ID, m.Name, m.Source = "", "", catalog.Source{}
	m.Revision, m.ArtifactGeneration, m.CreatedAt, m.UpdatedAt = 0, 0, 0, 0
	m.Extra = nil
	data, err := json.Marshal(struct {
		Manifest catalog.Manifest
		Files    fileSet
	}{m, files})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// publishDir 的目标只允许首次发布，调用方持有稿件锁。
func publishDir(stage, dst string) error {
	if _, err := os.Lstat(dst); err == nil {
		return catalog.ErrConflict
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Rename(stage, dst)
}
