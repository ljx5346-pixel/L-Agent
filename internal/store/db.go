package store

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// DB 封装 state.db 连接，只应由服务进程打开。
type DB struct {
	sql *sql.DB
}

// Sessions 返回会话索引仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Sessions() SessionRepo { return NewSessionRepo(d) }

// Dispatches 返回下发运行记录仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Dispatches() DispatchRepo { return NewDispatchRepo(d) }

// Archive 返回用户级任务档案仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Archive() ArchiveRepo { return NewArchiveRepo(d) }

// TaskReviews 返回运行验收评价仓库；仓库不持有额外状态，可重复调用。
func (d *DB) TaskReviews() TaskReviewRepo { return NewTaskReviewRepo(d) }

// SelectionHistory 返回有效样本与历史证据查询仓库；仓库不持有额外状态，可重复调用。
func (d *DB) SelectionHistory() SelectionHistoryRepo { return NewSelectionHistoryRepo(d) }

// Providers 返回渠道配置、账号、聚合路由、续期日志与导入数据仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Providers() ProviderRepo { return NewProviderRepo(d) }

// Ledger 返回 Token 用量账本仓库；仓库不持有额外状态，可重复调用。
func (d *DB) Ledger() LedgerRepo { return NewLedgerRepo(d) }

// OfficialEndpoints 返回官方 API 端点配置仓库；仓库不持有额外状态，可重复调用。
func (d *DB) OfficialEndpoints() OfficialEndpointRepo { return NewOfficialEndpointRepo(d) }

// archiveBackfillTimeout 是打开数据库后补齐历史档案回填的时限，避免异常数据拖住启动。
const archiveBackfillTimeout = 60 * time.Second

// Open 打开 state.db，执行未应用的迁移，并在升级后补齐历史档案回填。
// 回填按 run_id 幂等，已关联的运行与已补齐的委派、快照不重写，重复打开新增关联为零。
func Open(path string) (*DB, error) {
	dsn := path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("打开 state.db: %w", err)
	}
	// 单连接串行化写入，避免进程内多连接争用 WAL 写锁。
	sdb.SetMaxOpenConns(1)
	db := &DB{sql: sdb}
	if err := db.migrate(); err != nil {
		sdb.Close()
		return nil, err
	}
	if err := db.backfillArchiveOnOpen(); err != nil {
		slog.Warn("历史档案待下次补录", "err", err)
	}
	return db, nil
}

// backfillArchiveOnOpen 在迁移完成后接通历史回填，覆盖已执行过 0014 的用户与异常重启后的补缺。
// 工作区传空串表示回填全部工作区，已有关联与已有修订保持原样。
func (d *DB) backfillArchiveOnOpen() error {
	ctx, cancel := context.WithTimeout(context.Background(), archiveBackfillTimeout)
	defer cancel()
	if _, err := d.Archive().BackfillFromDispatches(ctx, ""); err != nil {
		return fmt.Errorf("回填历史档案: %w", err)
	}
	return nil
}

// Close 关闭数据库连接。
func (d *DB) Close() error {
	return d.sql.Close()
}

type migration struct {
	version int
	name    string
	script  string
}

// loadMigrations 读取嵌入脚本，文件名须为 NNNN_<名称>.sql，版本号取 NNNN。
func loadMigrations() ([]migration, error) {
	entries, err := migrationFS.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("读取迁移脚本: %w", err)
	}
	var list []migration
	for _, e := range entries {
		name := e.Name()
		prefix, _, ok := strings.Cut(name, "_")
		if !ok {
			return nil, fmt.Errorf("迁移脚本命名不合法: %s", name)
		}
		ver, err := strconv.Atoi(prefix)
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("迁移脚本版本号不合法: %s", name)
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("读取迁移脚本 %s: %w", name, err)
		}
		list = append(list, migration{version: ver, name: name, script: string(body)})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].version < list[j].version })
	return list, nil
}

func (d *DB) migrate() error {
	list, err := loadMigrations()
	if err != nil {
		return err
	}
	var current int
	if err := d.sql.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return fmt.Errorf("读取 user_version: %w", err)
	}
	for _, m := range list {
		if m.version <= current {
			continue
		}
		if err := d.apply(m); err != nil {
			return err
		}
	}
	return nil
}

// apply 在单个事务内执行脚本并更新 user_version；PRAGMA user_version 随事务回滚。
func (d *DB) apply(m migration) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return fmt.Errorf("迁移 %s 开启事务: %w", m.name, err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(m.script); err != nil {
		return fmt.Errorf("迁移 %s 执行失败: %w", m.name, err)
	}
	// PRAGMA 不支持参数绑定，版本号来自 Atoi 解析结果，拼接安全。
	if _, err := tx.Exec("PRAGMA user_version = " + strconv.Itoa(m.version)); err != nil {
		return fmt.Errorf("迁移 %s 更新版本号: %w", m.name, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("迁移 %s 提交失败: %w", m.name, err)
	}
	return nil
}
