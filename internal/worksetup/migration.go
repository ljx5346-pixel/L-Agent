package worksetup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// 迁移只在明确勾选后执行。先逐项排除同名冲突，任何失败都按相反顺序归还已移动内容。
func (p *plan) migrate(name, target string) (err error) {
	if err = p.checkPath(name); err != nil {
		return err
	}
	if err = p.checkPath(filepath.Join(".lhub", filepath.Base(name))); err != nil {
		return err
	}
	if !isDir(target) {
		return fmt.Errorf("请先创建共享目录")
	}
	if p.repo {
		if err = p.excludeLocal(name); err != nil {
			return err
		}
	}
	full := filepath.Join(p.root, name)
	entries, err := os.ReadDir(full)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if exists(filepath.Join(target, entry.Name())) {
			return fmt.Errorf("共享目录已有 %s，已保留原目录", entry.Name())
		}
	}
	var moved []string
	defer func() {
		if err == nil {
			return
		}
		if e := os.MkdirAll(full, 0755); e != nil {
			err = errors.Join(err, e)
			return
		}
		for i := len(moved) - 1; i >= 0; i-- {
			err = errors.Join(err, os.Rename(filepath.Join(target, moved[i]), filepath.Join(full, moved[i])))
		}
	}()
	for _, entry := range entries {
		if err = os.Rename(filepath.Join(full, entry.Name()), filepath.Join(target, entry.Name())); err != nil {
			return err
		}
		moved = append(moved, entry.Name())
	}
	if err = os.Remove(full); err != nil {
		return err
	}
	return p.junction(full, target)
}
