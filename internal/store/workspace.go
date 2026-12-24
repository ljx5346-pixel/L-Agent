package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Workspace 是一条工作目录记录，Path 为 NormalizePath 归一化后的路径。
type Workspace struct {
	Path     string
	Favorite bool
	// LastOpenedAt 是最近打开时间，Unix 毫秒。
	LastOpenedAt int64
	OpenCount    int
}

// WorkspaceRepo 管理 state.db.workspaces；所有 path 入参内部都会归一化。
type WorkspaceRepo interface {
	// List 按 LastOpenedAt 倒序返回。
	List(ctx context.Context) ([]Workspace, error)
	// Touch 刷新最近打开时间，不存在则新建；路径不存在或不是目录时返回 ErrPathNotDir。
	Touch(ctx context.Context, path string) (Workspace, error)
	SetFavorite(ctx context.Context, path string, on bool) error
	Remove(ctx context.Context, path string) error
}

// NewWorkspaceRepo 基于已迁移的 DB 创建仓库。
func NewWorkspaceRepo(db *DB) WorkspaceRepo {
	return &workspaceRepo{db: db.sql}
}

type workspaceRepo struct {
	db *sql.DB
}

// NormalizePath 做 Abs、Clean、盘符大写、去末尾分隔符（盘符根目录除外）。
func NormalizePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("解析路径 %q: %w", path, err)
	}
	p := filepath.Clean(abs)
	if len(p) >= 2 && p[1] == ':' {
		p = strings.ToUpper(p[:1]) + p[1:]
	}
	// 盘符根目录 "C:\" 需保留分隔符，否则变成 "C:" 即该盘当前目录。
	if len(p) > 3 {
		p = strings.TrimRight(p, `\/`)
	}
	return p, nil
}

func (r *workspaceRepo) List(ctx context.Context) ([]Workspace, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT path, favorite, last_opened_at, open_count FROM workspaces ORDER BY last_opened_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("查询 workspaces: %w", err)
	}
	defer rows.Close()
	var list []Workspace
	for rows.Next() {
		w, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, w)
	}
	return list, rows.Err()
}

func (r *workspaceRepo) Touch(ctx context.Context, path string) (Workspace, error) {
	p, err := NormalizePath(path)
	if err != nil {
		return Workspace{}, err
	}
	info, err := os.Stat(p)
	if err != nil || !info.IsDir() {
		return Workspace{}, fmt.Errorf("%w: %s", ErrPathNotDir, p)
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO workspaces (path, favorite, last_opened_at, open_count) VALUES (?, 0, ?, 1)
		 ON CONFLICT(path) DO UPDATE SET last_opened_at = excluded.last_opened_at, open_count = open_count + 1`,
		p, time.Now().UnixMilli())
	if err != nil {
		return Workspace{}, fmt.Errorf("写入 workspaces: %w", err)
	}
	row := r.db.QueryRowContext(ctx,
		`SELECT path, favorite, last_opened_at, open_count FROM workspaces WHERE path = ?`, p)
	return scanWorkspace(row)
}

func (r *workspaceRepo) SetFavorite(ctx context.Context, path string, on bool) error {
	p, err := NormalizePath(path)
	if err != nil {
		return err
	}
	fav := 0
	if on {
		fav = 1
	}
	if _, err := r.db.ExecContext(ctx, `UPDATE workspaces SET favorite = ? WHERE path = ?`, fav, p); err != nil {
		return fmt.Errorf("更新收藏: %w", err)
	}
	return nil
}

func (r *workspaceRepo) Remove(ctx context.Context, path string) error {
	p, err := NormalizePath(path)
	if err != nil {
		return err
	}
	if _, err := r.db.ExecContext(ctx, `DELETE FROM workspaces WHERE path = ?`, p); err != nil {
		return fmt.Errorf("删除 workspace: %w", err)
	}
	return nil
}

type rowScanner interface{ Scan(dest ...any) error }

func scanWorkspace(s rowScanner) (Workspace, error) {
	var w Workspace
	var fav int
	if err := s.Scan(&w.Path, &fav, &w.LastOpenedAt, &w.OpenCount); err != nil {
		return Workspace{}, fmt.Errorf("读取 workspace 行: %w", err)
	}
	w.Favorite = fav != 0
	return w, nil
}
