package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
)

// Restore 先校验目标并保存未封存的修改，再用同一份历史对象生成新修订。
func (s *Store) Restore(ctx context.Context, workspace, id string, expectedRevision, revision int) (rec catalog.Record, err error) {
	d, unlock, err := s.open(ctx, workspace, id)
	if err != nil {
		return rec, err
	}
	defer unlock()
	if err := d.expect(expectedRevision); err != nil {
		return rec, err
	}
	v, err := d.version(revision)
	if err != nil {
		return rec, err
	}
	stage, err := os.MkdirTemp(d.root, ".restore-")
	if err != nil {
		return rec, err
	}
	defer os.RemoveAll(stage)
	target, err := v.copyTo(ctx, stage)
	if err != nil {
		return rec, err
	}
	current, before, err := s.snapshot(ctx, d)
	if err != nil {
		return rec, err
	}
	d.Record = current

	// 目录句柄限制重命名和链接的范围，避免外部编辑器并发替换父目录后越出本稿。
	root, err := os.OpenRoot(d.Dir)
	if err != nil {
		return rec, err
	}
	defer root.Close()
	backup, err := os.MkdirTemp(d.root, ".backup-")
	if err != nil {
		return rec, err
	}
	change := replacement{root: root, backup: filepath.Join(".history", filepath.Base(backup)), installed: make(fileSet)}
	defer func() {
		if err != nil {
			if rollbackErr := change.rollback(); rollbackErr != nil {
				err = errors.Join(err, fmt.Errorf("回滚冲突，原文件保留在 %s: %w", backup, rollbackErr))
				return
			}
		}
		os.RemoveAll(backup)
	}()
	if err := s.unchanged(ctx, d); err != nil {
		return rec, err
	}
	if err := change.apply(ctx, filepath.Join(".history", filepath.Base(stage)), before, target); err != nil {
		return rec, err
	}

	m := v.Manifest
	m.ID, m.Name, m.CreatedAt = id, d.Manifest.Name, d.Manifest.CreatedAt
	m.Revision = d.Manifest.Revision + 1
	m.ArtifactGeneration = d.Manifest.ArtifactGeneration
	m.Source = catalog.Source{Kind: "restore", DesignID: id, Revision: revision}
	// 恢复记录会替代直接来源，另存分叉关系以便重启后仍能从任一方案列出同组稿件。
	m.Extra = maps.Clone(d.Manifest.Extra)
	if d.Manifest.Source.Kind == "fork" {
		if m.Extra == nil {
			m.Extra = make(map[string]json.RawMessage)
		}
		m.Extra[forkKey], err = json.Marshal(d.Manifest.Source)
		if err != nil {
			return rec, err
		}
	}
	return s.publish(ctx, d, m, v.Digest)
}

type replacement struct {
	root      *os.Root
	backup    string
	moved     []string
	installed fileSet
}

func (r *replacement) apply(ctx context.Context, stage string, before, target fileSet) error {
	// 移到同卷暂存区再验摘要，缩小外部编辑与替换之间的窗口，不移动缓存和未跟踪的新文件。
	for rel, digest := range before {
		if target[rel] == digest {
			continue
		}
		dst := filepath.Join(r.backup, rel)
		if err := r.root.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		if err := r.root.Rename(rel, dst); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return catalog.ErrConflict
			}
			return err
		}
		r.moved = append(r.moved, rel)
	}
	saved, err := scan(ctx, filepath.Join(r.root.Name(), r.backup), "", true)
	if err != nil {
		return err
	}
	for _, rel := range r.moved {
		if saved[rel] != before[rel] {
			return catalog.ErrConflict
		}
	}
	for rel, digest := range target {
		if before[rel] == digest {
			continue
		}
		if err := r.root.MkdirAll(filepath.Dir(rel), 0700); err != nil {
			return err
		}
		// 暂存件是独立副本。排他创建避免覆盖在检查后才出现的同名文件。
		if err := r.root.Link(filepath.Join(stage, rel), rel); err != nil {
			if errors.Is(err, os.ErrExist) {
				return catalog.ErrConflict
			}
			return err
		}
		r.installed[rel] = digest
	}
	fresh, err := scan(ctx, r.root.Name(), "", true)
	if err != nil {
		return err
	}
	if !maps.Equal(target, fresh) {
		return catalog.ErrConflict
	}
	return nil
}

func (r *replacement) rollback() error {
	// 请求取消后仍须回滚，后来被编辑的文件保留现场供用户处理。
	fresh, err := scan(context.Background(), r.root.Name(), "", true)
	if err != nil {
		return err
	}
	for rel, digest := range r.installed {
		if fresh[rel] != digest {
			err = errors.Join(err, catalog.ErrConflict)
			continue
		}
		err = errors.Join(err, r.root.Remove(rel))
	}
	for _, rel := range r.moved {
		err = errors.Join(err, r.root.Link(filepath.Join(r.backup, rel), rel))
	}
	return err
}
