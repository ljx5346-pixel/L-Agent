package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// LayoutRepo 管理 state.db.layouts；path 入参内部会归一化。
type LayoutRepo interface {
	// Get 在该目录尚无布局时返回 nil, nil。
	Get(ctx context.Context, path string) (json.RawMessage, error)
	// Save 为 upsert。
	Save(ctx context.Context, path string, data json.RawMessage) error
}

// NewLayoutRepo 基于已迁移的 DB 创建仓库。
func NewLayoutRepo(db *DB) LayoutRepo {
	return &layoutRepo{db: db.sql}
}

type layoutRepo struct {
	db *sql.DB
}

func (r *layoutRepo) Get(ctx context.Context, path string) (json.RawMessage, error) {
	p, err := NormalizePath(path)
	if err != nil {
		return nil, err
	}
	var data string
	err = r.db.QueryRowContext(ctx, `SELECT data FROM layouts WHERE workspace_path = ?`, p).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取布局: %w", err)
	}
	return json.RawMessage(data), nil
}

func (r *layoutRepo) Save(ctx context.Context, path string, data json.RawMessage) error {
	p, err := NormalizePath(path)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO layouts (workspace_path, data, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(workspace_path) DO UPDATE SET data = excluded.data, updated_at = excluded.updated_at`,
		p, string(data), time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("保存布局: %w", err)
	}
	return nil
}
