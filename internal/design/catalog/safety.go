package catalog

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

const (
	// ManifestFileName 是稿件目录内的清单文件名。
	ManifestFileName = "design.json"
	// WorkspaceDesignsRel 是项目工作区内存放稿件的相对目录。
	WorkspaceDesignsRel = ".lhub/designs"
)

// designsRoot 解析工作区或独立稿的稿件根目录。
// 工作区非空时返回其真实根（解析链接后）下的 .lhub/designs；
// 工作区为空时返回 L 数据目录下的 designs，独立稿不归属任何项目。
func designsRoot(workspacePath, home string) (workspace, root string, standalone bool, err error) {
	trimmed := strings.TrimSpace(workspacePath)
	if trimmed == "" {
		abs, absErr := filepath.Abs(filepath.Clean(home))
		if absErr != nil {
			return "", "", true, errors.Join(ErrWorkspace, absErr)
		}
		realHome := abs
		if resolved, evalErr := filepath.EvalSymlinks(abs); evalErr == nil {
			realHome = resolved
		}
		if normalized, normErr := store.NormalizePath(realHome); normErr == nil {
			realHome = normalized
		}
		return "", filepath.Join(realHome, "designs"), true, nil
	}

	abs, absErr := filepath.Abs(filepath.Clean(trimmed))
	if absErr != nil {
		return "", "", false, errors.Join(ErrWorkspace, absErr)
	}
	info, statErr := os.Stat(abs)
	if statErr != nil || !info.IsDir() {
		return "", "", false, ErrWorkspace
	}
	real, evalErr := filepath.EvalSymlinks(abs)
	if evalErr != nil {
		return "", "", false, errors.Join(ErrWorkspace, evalErr)
	}
	realInfo, realErr := os.Stat(real)
	if realErr != nil || !realInfo.IsDir() {
		return "", "", false, ErrWorkspace
	}
	if normalized, normErr := store.NormalizePath(real); normErr == nil {
		real = normalized
	}
	return real, filepath.Join(real, filepath.FromSlash(WorkspaceDesignsRel)), false, nil
}

// ensureRoot 确保稿件根目录存在且未通过链接逃逸到其所属基础目录之外。
func ensureRoot(root, base string, create bool) error {
	info, err := os.Lstat(root)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return ErrUnsafePath
		}
		if !info.IsDir() {
			return ErrUnsafePath
		}
		resolved, evalErr := filepath.EvalSymlinks(root)
		if evalErr != nil || !within(base, resolved) {
			return ErrUnsafePath
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !create {
		return nil
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	resolved, evalErr := filepath.EvalSymlinks(root)
	if evalErr != nil || !within(base, resolved) {
		return ErrUnsafePath
	}
	return nil
}

// within 判断 target 是否位于 base 目录内（含 base 本身）。
func within(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return !filepath.IsAbs(rel)
}

// SafeJoin 把相对路径安全地拼到 base 目录下：拒绝绝对路径、穿越片段与指向 base 之外的链接。
// 路径尚不存在时只做词法校验，已存在的祖先目录会解析链接后核对是否仍位于 base 内。
func SafeJoin(base, rel string) (string, error) {
	clean, err := cleanRelative(rel, false)
	if err != nil {
		return "", errors.Join(ErrUnsafePath, err)
	}
	root, err := filepath.Abs(base)
	if err != nil {
		return "", errors.Join(ErrUnsafePath, err)
	}
	realRoot := root
	if resolved, evalErr := filepath.EvalSymlinks(root); evalErr == nil {
		realRoot = resolved
	}
	target := filepath.Join(root, filepath.FromSlash(clean))
	if !within(root, target) {
		return "", ErrUnsafePath
	}

	// 逐级检查已存在的路径段，阻止中途经过指向 base 之外的链接。
	probe := root
	for _, seg := range strings.Split(clean, "/") {
		probe = filepath.Join(probe, seg)
		info, statErr := os.Lstat(probe)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				break
			}
			return "", statErr
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, evalErr := filepath.EvalSymlinks(probe)
			if evalErr != nil || !within(realRoot, resolved) {
				return "", ErrUnsafePath
			}
		}
	}
	return target, nil
}

// checkManifestLink 拒绝 design.json 本身是链接，避免写到或读到链接目标。
func checkManifestLink(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return ErrUnsafePath
	}
	return nil
}

// writeFileAtomic 先写同目录临时文件再改名覆盖，避免中断留下半截清单。
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
