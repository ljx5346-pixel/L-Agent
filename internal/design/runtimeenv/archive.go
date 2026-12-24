package runtimeenv

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// unzipTo 解压 zip 归档到目标目录，包含 zip-slip 路径逃逸与链接项防护。
func unzipTo(archivePath, destDir string) error {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer r.Close()
	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	for _, f := range r.File {
		if f.FileInfo().Mode()&os.ModeSymlink != 0 {
			// Windows 上 Node 发行包以 zip 分发，且不含符号链接；出现链接项即拒绝。
			return fmt.Errorf("安装包包含不支持的符号链接: %s", f.Name)
		}
		target, err := safeJoin(destAbs, f.Name)
		if err != nil {
			return err
		}
		if strings.HasSuffix(f.Name, "/") {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		mode := f.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		err = writeFileFrom(target, rc, mode)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// extractTarGz 解压 tar.gz 归档到目标目录，带路径穿越防护。
func extractTarGz(ctx context.Context, archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	destAbs, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		target, err := safeJoin(destAbs, hdr.Name)
		if err != nil {
			return err
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode).Perm()
			if mode == 0 {
				mode = 0o644
			}
			if err := writeFileFrom(target, tr, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// Node 官方归档的 bin/ 下含指向包内的符号链接，仅允许链接目标仍落在解压目录内。
			linkTarget, err := safeJoin(destAbs, hdr.Name)
			if err != nil {
				return err
			}
			linkDir := filepath.Dir(linkTarget)
			resolved := filepath.Clean(filepath.Join(linkDir, filepath.FromSlash(hdr.Linkname)))
			if !withinBase(destAbs, resolved) {
				return fmt.Errorf("安装包包含越界符号链接: %s -> %s", hdr.Name, hdr.Linkname)
			}
			if err := os.MkdirAll(linkDir, 0o755); err != nil {
				return err
			}
			_ = os.Remove(linkTarget)
			if err := os.Symlink(filepath.FromSlash(hdr.Linkname), linkTarget); err != nil {
				return err
			}
		case tar.TypeLink:
			// 硬链接同样只允许指向解压目录内的已有文件。
			linkTarget, err := safeJoin(destAbs, hdr.Name)
			if err != nil {
				return err
			}
			source, err := safeJoin(destAbs, hdr.Linkname)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(linkTarget), 0o755); err != nil {
				return err
			}
			_ = os.Remove(linkTarget)
			if err := os.Link(source, linkTarget); err != nil {
				return err
			}
		}
	}
}

// safeJoin 把归档内相对路径解析到目标目录，拒绝绝对路径与 .. 逃逸。
func safeJoin(base, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("安装包包含越界路径: %s", name)
	}
	target := filepath.Join(base, clean)
	if !withinBase(base, target) {
		return "", fmt.Errorf("安装包包含越界路径: %s", name)
	}
	return target, nil
}

// withinBase 判断 target 是否位于 base 目录内（含 base 本身）。
func withinBase(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// writeFileFrom 从读取器写出文件并关闭句柄。
func writeFileFrom(target string, r io.Reader, mode os.FileMode) error {
	f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		_ = os.Remove(target)
		return err
	}
	return f.Close()
}
