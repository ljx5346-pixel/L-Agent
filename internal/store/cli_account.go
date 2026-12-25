package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// CLI 工具标识，对应 cli_accounts.tool；取值须与 internal/cliaccount 包的常量一致。
// agy 走系统密钥环而非普通凭证文件，不在本表管理范围内，故只接入这两个。
const (
	CLIAccountToolClaude = "claude"
	CLIAccountToolCodex  = "codex"
)

// credentialRefPrefixCLIAccount 是 CLI 账号快照凭证文件引用名的前缀，引用名同时充当文件名。
const credentialRefPrefixCLIAccount = "cli-account-"

// DefaultCLIAccountCredentialRef 按账号 ID 拼出凭证引用名。
func DefaultCLIAccountCredentialRef(id string) string {
	return credentialRefPrefixCLIAccount + id
}

// CLIAccount 是 cli_accounts 的一行：某个 CLI 工具下的一份命名登录账号快照。
// 凭证正文不入库，由 CredentialRef 指向 credentials/<ref>.dpapi 的 DPAPI 密文。
type CLIAccount struct {
	ID       string
	Tool     string
	Label    string
	CredentialRef string
	IsActive bool
	// CreatedAt 与 LastSwitchedAt 为 Unix 毫秒；LastSwitchedAt 为 0 表示从未切换到过这份快照。
	CreatedAt      int64
	LastSwitchedAt int64
}

// CLIAccountSwitchLog 是 cli_account_switch_logs 的一行：一次账号切换动作的留痕。
type CLIAccountSwitchLog struct {
	ID        uint64
	Tool      string
	FromLabel string
	ToLabel   string
	Ts        int64
	Note      string
}

// CLIAccountRepo 管理 cli_accounts 与 cli_account_switch_logs 两张表。
// 账号按 ID 定位，同一工具下 Label 唯一；记录不存在时统一返回 ErrNotFound。
type CLIAccountRepo interface {
	// ListAccounts 按 created_at 升序返回账号；tool 非空时只返回该工具下的账号。
	ListAccounts(ctx context.Context, tool string) ([]CLIAccount, error)
	GetAccount(ctx context.Context, id string) (CLIAccount, error)
	// SaveAccount 按 ID 写入新账号快照；IsActive 不经本方法修改，统一由 SetActive 维护。
	SaveAccount(ctx context.Context, a CLIAccount) (CLIAccount, error)
	// DeleteAccount 删除账号元信息；凭证文件由调用方一并清理。
	DeleteAccount(ctx context.Context, id string) error
	// SetActive 把该工具下的生效账号切到 id：先清空该工具下其他账号的 is_active，
	// 再置位目标账号并刷新 last_switched_at，整体在一个事务内完成。
	SetActive(ctx context.Context, tool, id string) error

	// AppendSwitchLog 追加一条切换日志并返回落库后的记录。
	AppendSwitchLog(ctx context.Context, l CLIAccountSwitchLog) (CLIAccountSwitchLog, error)
	// ListSwitchLogs 按时间倒序返回某工具的切换日志；limit 非正数时取默认值 50。
	ListSwitchLogs(ctx context.Context, tool string, limit int) ([]CLIAccountSwitchLog, error)
}

// NewCLIAccountRepo 基于已迁移的 DB 创建 CLI 账号仓库。
func NewCLIAccountRepo(db *DB) CLIAccountRepo {
	return &cliAccountRepo{db: db.sql}
}

type cliAccountRepo struct {
	db *sql.DB
}

const cliAccountColumns = `id, tool, label, credential_ref, is_active, created_at, last_switched_at`

const defaultSwitchLogLimit = 50

func (r *cliAccountRepo) ListAccounts(ctx context.Context, tool string) ([]CLIAccount, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if tool == "" {
		rows, err = r.db.QueryContext(ctx,
			`SELECT `+cliAccountColumns+` FROM cli_accounts ORDER BY created_at ASC, id ASC`)
	} else {
		rows, err = r.db.QueryContext(ctx,
			`SELECT `+cliAccountColumns+` FROM cli_accounts WHERE tool = ? ORDER BY created_at ASC, id ASC`, tool)
	}
	if err != nil {
		return nil, fmt.Errorf("查询 cli_accounts: %w", err)
	}
	defer rows.Close()
	var list []CLIAccount
	for rows.Next() {
		a, err := scanCLIAccount(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func (r *cliAccountRepo) GetAccount(ctx context.Context, id string) (CLIAccount, error) {
	row := r.db.QueryRowContext(ctx, `SELECT `+cliAccountColumns+` FROM cli_accounts WHERE id = ?`, id)
	a, err := scanCLIAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return CLIAccount{}, fmt.Errorf("%w: CLI 账号 %s", ErrNotFound, id)
	}
	return a, err
}

// SaveAccount 写入新账号；同一工具下 Label 重复会触发唯一索引冲突，原样把错误抛给调用方。
func (r *cliAccountRepo) SaveAccount(ctx context.Context, a CLIAccount) (CLIAccount, error) {
	if a.ID == "" || a.Tool == "" || a.Label == "" || a.CredentialRef == "" {
		return CLIAccount{}, fmt.Errorf("%w: CLI 账号的 ID、工具、标签与凭证引用均不能为空", ErrInvalidConfig)
	}
	switch a.Tool {
	case CLIAccountToolClaude, CLIAccountToolCodex:
	default:
		return CLIAccount{}, fmt.Errorf("%w: CLI 账号 %s 的 tool 只接受 claude 或 codex，实际为 %q",
			ErrInvalidConfig, a.ID, a.Tool)
	}
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().UnixMilli()
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO cli_accounts (`+cliAccountColumns+`) VALUES (?, ?, ?, ?, 0, ?, ?)`,
		a.ID, a.Tool, a.Label, a.CredentialRef, a.CreatedAt, a.LastSwitchedAt)
	if err != nil {
		return CLIAccount{}, fmt.Errorf("写入 cli_accounts %s: %w", a.ID, err)
	}
	return r.GetAccount(ctx, a.ID)
}

func (r *cliAccountRepo) DeleteAccount(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM cli_accounts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除 CLI 账号 %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除 CLI 账号 %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: CLI 账号 %s", ErrNotFound, id)
	}
	return nil
}

func (r *cliAccountRepo) SetActive(ctx context.Context, tool, id string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("切换 CLI 账号开启事务: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	if _, err := tx.ExecContext(ctx,
		`UPDATE cli_accounts SET is_active = 0 WHERE tool = ?`, tool); err != nil {
		return fmt.Errorf("清空 %s 的生效账号: %w", tool, err)
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE cli_accounts SET is_active = 1, last_switched_at = ? WHERE id = ? AND tool = ?`,
		now, id, tool)
	if err != nil {
		return fmt.Errorf("置位生效账号 %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("置位生效账号 %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: CLI 账号 %s", ErrNotFound, id)
	}
	return tx.Commit()
}

func (r *cliAccountRepo) AppendSwitchLog(ctx context.Context, l CLIAccountSwitchLog) (CLIAccountSwitchLog, error) {
	if l.Tool == "" || l.ToLabel == "" {
		return CLIAccountSwitchLog{}, fmt.Errorf("%w: 切换日志的工具与目标标签不能为空", ErrInvalidConfig)
	}
	if l.Ts == 0 {
		l.Ts = time.Now().UnixMilli()
	}
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO cli_account_switch_logs (tool, from_label, to_label, ts, note) VALUES (?, ?, ?, ?, ?)`,
		l.Tool, l.FromLabel, l.ToLabel, l.Ts, l.Note)
	if err != nil {
		return CLIAccountSwitchLog{}, fmt.Errorf("写入切换日志: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return CLIAccountSwitchLog{}, fmt.Errorf("写入切换日志: %w", err)
	}
	l.ID = uint64(id)
	return l, nil
}

func (r *cliAccountRepo) ListSwitchLogs(ctx context.Context, tool string, limit int) ([]CLIAccountSwitchLog, error) {
	if limit <= 0 {
		limit = defaultSwitchLogLimit
	}
	var (
		rows *sql.Rows
		err  error
	)
	if tool == "" {
		rows, err = r.db.QueryContext(ctx,
			`SELECT id, tool, from_label, to_label, ts, note FROM cli_account_switch_logs ORDER BY ts DESC LIMIT ?`, limit)
	} else {
		rows, err = r.db.QueryContext(ctx,
			`SELECT id, tool, from_label, to_label, ts, note FROM cli_account_switch_logs WHERE tool = ? ORDER BY ts DESC LIMIT ?`,
			tool, limit)
	}
	if err != nil {
		return nil, fmt.Errorf("查询 cli_account_switch_logs: %w", err)
	}
	defer rows.Close()
	var list []CLIAccountSwitchLog
	for rows.Next() {
		var l CLIAccountSwitchLog
		if err := rows.Scan(&l.ID, &l.Tool, &l.FromLabel, &l.ToLabel, &l.Ts, &l.Note); err != nil {
			return nil, fmt.Errorf("读取 cli_account_switch_logs 行: %w", err)
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

func scanCLIAccount(s rowScanner) (CLIAccount, error) {
	var (
		out      CLIAccount
		isActive int
	)
	if err := s.Scan(&out.ID, &out.Tool, &out.Label, &out.CredentialRef, &isActive,
		&out.CreatedAt, &out.LastSwitchedAt); err != nil {
		return CLIAccount{}, fmt.Errorf("读取 cli_accounts 行: %w", err)
	}
	out.IsActive = isActive != 0
	return out, nil
}
