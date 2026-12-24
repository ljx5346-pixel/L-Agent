package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// 账号状态取值，对应 provider_accounts.status。ok 表示凭据可用，expired 表示仅能靠续期恢复，
// invalid 表示登录态已失效需要重新登录，disabled 表示用户停用，refreshing 表示正在续期中。
const (
	AccountStatusOK         = "ok"
	AccountStatusExpired    = "expired"
	AccountStatusInvalid    = "invalid"
	AccountStatusDisabled   = "disabled"
	AccountStatusRefreshing = "refreshing"
)

// 聚合路由排序模式取值，对应 aggregate_settings.order_mode。
const (
	// AggregateOrderExpiry 按候选凭据的临期时间升序轮换（默认，与 JetHub 升级前行为一致）。
	AggregateOrderExpiry = "expiry"
	// AggregateOrderManual 按用户手工排序表轮换。
	AggregateOrderManual = "manual"
)

// credentialRefPrefixAccount 是账号凭据文件引用名的前缀；引用名同时充当文件名。
const credentialRefPrefixAccount = "account-"

// ProviderConfig 是 provider_configs 的一行：某个渠道的启用状态与扩展配置。
type ProviderConfig struct {
	// Provider 是渠道标识，如 workbuddy、buddy、qwenwork、trae、codearts、raccoon。
	Provider string
	Enabled  bool
	// OrderIndex 是渠道卡片在界面上的排列序号，数值小的排在前。
	OrderIndex int
	// SettingsJSON 是该渠道的扩展配置 JSON，缺省为 "{}"。
	SettingsJSON json.RawMessage
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

type DeadModel struct {
	Reason string `json:"reason"`
	At     int64  `json:"at"`
}

type ProviderModelSettings struct {
	DisabledModels []string             `json:"disabled_models"`
	DeadModels     map[string]DeadModel `json:"dead_models"`
}

// ProviderAccount 是 provider_accounts 的一行：账号的非敏感元数据。
// 凭据正文不入库，由 CredentialRef 指向 credentials/<ref>.dpapi。
type ProviderAccount struct {
	ID       string
	Provider string
	Nickname string
	Enabled  bool
	// CredentialRef 是凭据文件引用名。
	CredentialRef string
	// Refreshable 表示该账号是否支持静默续期。
	Refreshable bool
	// Status 取 AccountStatus* 之一。
	Status    string
	LastError string
	// CreatedAt 是 Unix 毫秒。
	CreatedAt int64
	// ExpiresAt 是凭据到期时间，Unix 毫秒；0 表示永久或未知。
	ExpiresAt int64
	// LastRefreshAt 是最近一次成功续期时间，Unix 毫秒；0 表示从未续期。
	LastRefreshAt int64
	// OrderIndex 是账号在该渠道内的展示与选号优先级顺序，数值小的在前。
	OrderIndex int
	// ProxyURL 是该账号的出口代理 URL；空串表示未单独配置。
	ProxyURL       string
	RateLimitsJSON json.RawMessage
	QuotaJSON      json.RawMessage
	MetaJSON       json.RawMessage
}

// AccountPatch 是账号可更新字段的部分集合；nil 表示该字段不变。
type AccountPatch struct {
	Nickname      *string
	Enabled       *bool
	Refreshable   *bool
	Status        *string
	LastError     *string
	ExpiresAt     *int64
	LastRefreshAt *int64
	OrderIndex    *int
	ProxyURL      *string
	RateLimits    json.RawMessage
	Quota         json.RawMessage
	Meta          json.RawMessage
}

// AggregateSettings 是 aggregate_settings 的单行配置：聚合通道的排序与候选归属。
type AggregateSettings struct {
	// OrderMode 取 AggregateOrder* 之一。
	OrderMode string
	// Merges 是用户手工合并映射：provider → realId → 目标虚拟模型 key。
	Merges json.RawMessage
	// Allowed 是显式允许参与轮换的候选：虚拟模型 → provider → realId → true。
	Allowed json.RawMessage
	// Rejections 是拒绝参与轮换的候选，形状与 Allowed 相同。
	Rejections json.RawMessage
	// Order 是手工排序表：虚拟模型 → 有序候选键数组。
	Order     json.RawMessage
	UpdatedAt int64
}

// AggregateFlagTable 是聚合拒绝表与白名单共用的形态：虚拟模型 → 渠道 → 真实模型 → true。
// 两张表口径逐格同构（只认显式 true、空层不保留），故共用一份类型与清洗函数。
type AggregateFlagTable map[string]map[string]map[string]bool

// AggregateOrderTable 是手工顺序表的形态：虚拟模型 → 有序候选键数组。
// 元素形态为 <渠道>\x00<真实模型>（分隔符是 NUL，不是 "/"，真实模型 ID 本身可能含斜杠）。
type AggregateOrderTable map[string][]string

// AggregateOrderKey 拼出一个候选在手工顺序表里的键文本：<渠道>\x00<真实模型>。
//
// 键格式由 S01 定下（对照 JetHub aggregate-adapter.ts:1043、1160），真实模型 ID 本身可能含
// 斜杠，用 "/" 拼键有歧义，故一律用 NUL 分隔。字符串只在 aggregate 包的 candidateKey 与
// 这里各出现一次（跨包无法共用未导出函数），改格式时两处必须同改。
func AggregateOrderKey(provider, realID string) string {
	return provider + "\x00" + realID
}

// AggregateMergeTable 是手工合并表的形态：渠道 → 真实模型 → 目标虚拟模型键。
type AggregateMergeTable map[string]map[string]string

// ClearRejectionLayer 从拒绝表里移除「该渠道在该虚拟模型下」的**整层**记录。
//
// 这是 D4「拒绝键全失配 ⇒ 渠道级拒绝」降级语义的恢复路径，语义与理由只留这一份实现。
// 为什么是整渠道层而不是只删这一个 realId：D4 规定 (虚拟模型, 渠道) 下有 true 记录、
// 但那些 realId 都不在当前候选中（id 漂移）时降级为渠道级拒绝；漂移的旧键会一直留在表里，
// 若只删当前键，旧键仍满足降级判据 ⇒ 界面按「realId 在不在表里」显示「参与轮换」，
// 宿主实际仍拒绝，显示与行为分叉，告警指引的那条恢复路径走不通。
// 用户「重新打开」某条候选的意图是「让这个渠道在这个模型下重新参与」，而 D4 本就是渠道级
// 语义 ⇒ 唯一自洽的结果就是整渠道恢复。
//
// 不变式：删掉的那一层不得再被调用方挂回去（先删后写、顺序反了会让删除被自己覆盖，
// 降级不解除）。
func ClearRejectionLayer(table AggregateFlagTable, canonicalID, provider string) AggregateFlagTable {
	next := AggregateFlagTable{}
	for key, byProvider := range table {
		if key != canonicalID {
			next[key] = byProvider
			continue
		}
		kept := map[string]map[string]bool{}
		for p, byRealID := range byProvider {
			if p != provider {
				kept[p] = byRealID
			}
		}
		if len(kept) > 0 {
			next[key] = kept
		}
	}
	return next
}

// RefreshLog 是 refresh_logs 的一行：后台续期、探测与换号活动的记录。
type RefreshLog struct {
	ID uint64
	// Ts 是 Unix 毫秒。
	Ts        int64
	Provider  string
	AccountID string
	// Action 是动作类别，如 refresh、probe、switch、login、migrate。
	Action string
	// Status 是动作结果，如 ok、failed、skipped。
	Status  string
	Summary string
	Detail  string
}

// RefreshLogFilter 是续期日志的分页查询条件，空字段表示不筛选。
type RefreshLogFilter struct {
	Provider  string
	Status    string
	AccountID string
	// BeforeTs 只返回时间早于它的记录，用于翻页；0 表示不限。
	BeforeTs int64
	// Limit 是返回条数上限，非正数时取 defaultRefreshLogLimit。
	Limit int
}

// defaultRefreshLogLimit 是续期日志缺省分页大小。
const defaultRefreshLogLimit = 100

// ImportedRecord 是 imported_automations / imported_contacts 的一行：
// myagent migrate 只读导入的草稿数据，供 M5/M6 直接读取。
type ImportedRecord struct {
	ID      string
	Name    string
	Enabled bool
	// PayloadJSON 是该条目的原始载荷，字段含义由导入方与消费方约定。
	PayloadJSON json.RawMessage
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

// ProviderRepo 管理 provider_configs、provider_accounts、aggregate_settings、refresh_logs
// 与 migrate 导入的两张草稿表。记录不存在时统一返回 ErrNotFound。
type ProviderRepo interface {
	// ListConfigs 按 order_index、provider 升序返回全部渠道配置；未落库的渠道由调用方补默认值。
	ListConfigs(ctx context.Context) ([]ProviderConfig, error)
	GetConfig(ctx context.Context, provider string) (ProviderConfig, error)
	// SetEnabled 写入渠道启停；渠道尚无配置行时先按默认值建行。
	SetEnabled(ctx context.Context, provider string, enabled bool) error
	// SetConfig 覆盖写入渠道配置，入参 Provider 定位记录。
	SetConfig(ctx context.Context, cfg ProviderConfig) error
	ModelSettings(ctx context.Context, provider string) (ProviderModelSettings, error)
	UpdateModelSettings(ctx context.Context, provider string, orderIndex int, update func(*ProviderModelSettings)) error
	SetPermanentCreditsLocked(ctx context.Context, provider string, orderIndex int, locked bool) error
	// SaveProviderOrder 按传入顺序持久化渠道展示顺序。
	SaveProviderOrder(ctx context.Context, providers []string) error

	// ListAccounts 按 order_index、created_at 升序返回全部账号；provider 非空时只返回该渠道的账号。
	ListAccounts(ctx context.Context, provider string) ([]ProviderAccount, error)
	GetAccount(ctx context.Context, id string) (ProviderAccount, error)
	// UpsertAccount 按 ID 写入或覆盖账号；更新时间戳与缺省取值由本方法补齐。
	UpsertAccount(ctx context.Context, a ProviderAccount) (ProviderAccount, error)
	// UpdateAccount 只更新 patch 中非 nil 的字段。
	UpdateAccount(ctx context.Context, id string, patch AccountPatch) (ProviderAccount, error)
	// DeleteAccount 删除账号元数据；凭据文件由调用方一并清理。
	DeleteAccount(ctx context.Context, id string) error
	// ReorderAccounts 按传入的账号 ID 顺序重写该渠道下账号的 order_index。
	ReorderAccounts(ctx context.Context, provider string, accountIDs []string) error
	// UpdateAccountProxy 设置或清空单个账号的出口代理 URL。
	UpdateAccountProxy(ctx context.Context, accountID, proxyURL string) error

	// Aggregate 读取聚合配置，尚无配置行时返回内置默认值。
	Aggregate(ctx context.Context) (AggregateSettings, error)
	// SaveAggregate 覆盖写入聚合配置；非法 order_mode 回落到 expiry。
	SaveAggregate(ctx context.Context, s AggregateSettings) (AggregateSettings, error)

	// AppendRefreshLog 追加一条活动日志并返回落库后的记录。
	AppendRefreshLog(ctx context.Context, l RefreshLog) (RefreshLog, error)
	// ListRefreshLogs 按条件倒序分页查询活动日志。
	ListRefreshLogs(ctx context.Context, f RefreshLogFilter) ([]RefreshLog, error)

	// UpsertImportedAutomations 幂等写入迁移导入的自动化任务草稿。
	UpsertImportedAutomations(ctx context.Context, items []ImportedRecord) error
	// UpsertImportedContacts 幂等写入迁移导入的微信通讯录。
	UpsertImportedContacts(ctx context.Context, items []ImportedRecord) error
	// ListImportedAutomations 按 ID 升序返回全部导入的任务草稿。
	ListImportedAutomations(ctx context.Context) ([]ImportedRecord, error)
	// ListImportedContacts 按 ID 升序返回全部导入的通讯录。
	ListImportedContacts(ctx context.Context) ([]ImportedRecord, error)
}

// NewProviderRepo 基于已迁移的 DB 创建仓库。
func NewProviderRepo(db *DB) ProviderRepo {
	return &providerRepo{db: db.sql}
}

type providerRepo struct {
	db      *sql.DB
	modelMu sync.Mutex
}

func (r *providerRepo) SetPermanentCreditsLocked(ctx context.Context, provider string, orderIndex int, locked bool) error {
	if provider == "" {
		return fmt.Errorf("%w: 渠道标识不能为空", ErrInvalidConfig)
	}
	value := "false"
	if locked {
		value = "true"
	}
	_, err := r.db.ExecContext(ctx, `INSERT INTO provider_configs (provider, enabled, order_index, settings_json, updated_at)
		VALUES (?, 1, ?, json_object('permanentCreditsLocked', json(?)), ?)
		ON CONFLICT(provider) DO UPDATE SET settings_json = json_set(provider_configs.settings_json,
		'$.permanentCreditsLocked', json(?)), updated_at = excluded.updated_at`, provider, orderIndex, value, time.Now().UnixMilli(), value)
	return err
}

func (r *providerRepo) ModelSettings(ctx context.Context, provider string) (ProviderModelSettings, error) {
	settings := ProviderModelSettings{DisabledModels: []string{}, DeadModels: map[string]DeadModel{}}
	cfg, err := r.GetConfig(ctx, provider)
	if errors.Is(err, ErrNotFound) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal(cfg.SettingsJSON, &settings); err != nil {
		return settings, err
	}
	if settings.DeadModels == nil {
		settings.DeadModels = map[string]DeadModel{}
	}
	if settings.DisabledModels == nil {
		settings.DisabledModels = []string{}
	}
	return settings, nil
}

// SaveProviderOrder 按 providers 数组顺序写入各渠道的 order_index；未列出的渠道保持原值。
func (r *providerRepo) SaveProviderOrder(ctx context.Context, providers []string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("写入渠道顺序开启事务: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().UnixMilli()
	for idx, provider := range providers {
		provider = strings.TrimSpace(provider)
		if provider == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO provider_configs (provider, enabled, order_index, settings_json, updated_at)
			 VALUES (?, 1, ?, '{}', ?)
			 ON CONFLICT(provider) DO UPDATE SET order_index = excluded.order_index, updated_at = excluded.updated_at`,
			provider, idx, now); err != nil {
			return fmt.Errorf("更新渠道顺序 %s: %w", provider, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("更新渠道顺序提交失败: %w", err)
	}
	return nil
}

func (r *providerRepo) UpdateModelSettings(ctx context.Context, provider string, orderIndex int, update func(*ProviderModelSettings)) error {
	if provider == "" {
		return fmt.Errorf("%w: 渠道标识不能为空", ErrInvalidConfig)
	}
	// 串行化读改写，防止同一进程中的并发模型操作相互覆盖。
	r.modelMu.Lock()
	defer r.modelMu.Unlock()
	settings, err := r.ModelSettings(ctx, provider)
	if err != nil {
		return err
	}
	update(&settings)
	disabled, err := json.Marshal(settings.DisabledModels)
	if err != nil {
		return err
	}
	dead, err := json.Marshal(settings.DeadModels)
	if err != nil {
		return err
	}
	_, err = r.db.ExecContext(ctx, `INSERT INTO provider_configs (provider, enabled, order_index, settings_json, updated_at)
		VALUES (?, 1, ?, json_object('disabled_models', json(?), 'dead_models', json(?)), ?)
		ON CONFLICT(provider) DO UPDATE SET settings_json = json_set(provider_configs.settings_json,
		'$.disabled_models', json(?), '$.dead_models', json(?)), updated_at = excluded.updated_at`,
		provider, orderIndex, string(disabled), string(dead), time.Now().UnixMilli(), string(disabled), string(dead))
	return err
}

const providerConfigColumns = `provider, enabled, order_index, settings_json, updated_at`

// ListConfigs 按 order_index、provider 升序返回；order_index 相同的渠道按标识字典序稳定排列。
func (r *providerRepo) ListConfigs(ctx context.Context) ([]ProviderConfig, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+providerConfigColumns+` FROM provider_configs ORDER BY order_index, provider`)
	if err != nil {
		return nil, fmt.Errorf("查询 provider_configs: %w", err)
	}
	defer rows.Close()
	var list []ProviderConfig
	for rows.Next() {
		c, err := scanProviderConfig(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, c)
	}
	return list, rows.Err()
}

func (r *providerRepo) GetConfig(ctx context.Context, provider string) (ProviderConfig, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+providerConfigColumns+` FROM provider_configs WHERE provider = ?`, provider)
	c, err := scanProviderConfig(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderConfig{}, fmt.Errorf("%w: 渠道配置 %s", ErrNotFound, provider)
	}
	return c, err
}

func (r *providerRepo) SetEnabled(ctx context.Context, provider string, enabled bool) error {
	if provider == "" {
		return fmt.Errorf("%w: 渠道标识不能为空", ErrInvalidConfig)
	}
	_, err := r.db.ExecContext(ctx,
		`INSERT INTO provider_configs (provider, enabled, order_index, settings_json, updated_at)
		 VALUES (?, ?, 0, '{}', ?)
		 ON CONFLICT(provider) DO UPDATE SET enabled = excluded.enabled, updated_at = excluded.updated_at`,
		provider, boolInt(enabled), time.Now().UnixMilli())
	if err != nil {
		return fmt.Errorf("更新渠道启停 %s: %w", provider, err)
	}
	return nil
}

func (r *providerRepo) SetConfig(ctx context.Context, cfg ProviderConfig) error {
	if cfg.Provider == "" {
		return fmt.Errorf("%w: 渠道标识不能为空", ErrInvalidConfig)
	}
	settings, err := jsonOrEmptyObject(cfg.SettingsJSON)
	if err != nil {
		return fmt.Errorf("%w: settingsJson %v", ErrInvalidConfig, err)
	}
	now := time.Now().UnixMilli()
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO provider_configs (provider, enabled, order_index, settings_json, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(provider) DO UPDATE SET enabled = excluded.enabled, order_index = excluded.order_index,
			settings_json = excluded.settings_json, updated_at = excluded.updated_at`,
		cfg.Provider, boolInt(cfg.Enabled), cfg.OrderIndex, string(settings), now)
	if err != nil {
		return fmt.Errorf("写入渠道配置 %s: %w", cfg.Provider, err)
	}
	return nil
}

const providerAccountColumns = `id, provider, nickname, enabled, credential_ref, refreshable, status,
	last_error, created_at, expires_at, last_refresh_at, order_index, proxy_url,
	rate_limits_json, quota_json, meta_json`

func (r *providerRepo) ListAccounts(ctx context.Context, provider string) ([]ProviderAccount, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if provider == "" {
		rows, err = r.db.QueryContext(ctx,
			`SELECT `+providerAccountColumns+` FROM provider_accounts ORDER BY order_index ASC, created_at ASC, id ASC`)
	} else {
		rows, err = r.db.QueryContext(ctx,
			`SELECT `+providerAccountColumns+` FROM provider_accounts WHERE provider = ? ORDER BY order_index ASC, created_at ASC, id ASC`,
			provider)
	}
	if err != nil {
		return nil, fmt.Errorf("查询 provider_accounts: %w", err)
	}
	defer rows.Close()
	var list []ProviderAccount
	for rows.Next() {
		a, err := scanProviderAccount(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

func (r *providerRepo) GetAccount(ctx context.Context, id string) (ProviderAccount, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+providerAccountColumns+` FROM provider_accounts WHERE id = ?`, id)
	a, err := scanProviderAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderAccount{}, fmt.Errorf("%w: 账号 %s", ErrNotFound, id)
	}
	return a, err
}

// UpsertAccount 写入或覆盖账号。Status 为空时取 ok，CreatedAt 为零时取当前时间，
// CredentialRef 为空时按 ID 生成默认引用名。
func (r *providerRepo) UpsertAccount(ctx context.Context, a ProviderAccount) (ProviderAccount, error) {
	if a.ID == "" || a.Provider == "" {
		return ProviderAccount{}, fmt.Errorf("%w: 账号 ID 与渠道标识不能为空", ErrInvalidConfig)
	}
	if a.Status == "" {
		a.Status = AccountStatusOK
	}
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().UnixMilli()
	}
	if a.CredentialRef == "" {
		a.CredentialRef = DefaultAccountCredentialRef(a.ID)
	}
	rateLimits, err := jsonOrEmptyObject(a.RateLimitsJSON)
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("%w: rateLimitsJson %v", ErrInvalidConfig, err)
	}
	quota, err := jsonOrEmptyObject(a.QuotaJSON)
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("%w: quotaJson %v", ErrInvalidConfig, err)
	}
	meta, err := jsonOrEmptyObject(a.MetaJSON)
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("%w: metaJson %v", ErrInvalidConfig, err)
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO provider_accounts (`+providerAccountColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET provider = excluded.provider, nickname = excluded.nickname,
			enabled = excluded.enabled, credential_ref = excluded.credential_ref,
			refreshable = excluded.refreshable, status = excluded.status, last_error = excluded.last_error,
			expires_at = excluded.expires_at, last_refresh_at = excluded.last_refresh_at,
			order_index = excluded.order_index, proxy_url = excluded.proxy_url,
			rate_limits_json = excluded.rate_limits_json, quota_json = excluded.quota_json,
			meta_json = excluded.meta_json`,
		a.ID, a.Provider, a.Nickname, boolInt(a.Enabled), a.CredentialRef, boolInt(a.Refreshable),
		a.Status, a.LastError, a.CreatedAt, a.ExpiresAt, a.LastRefreshAt, a.OrderIndex, a.ProxyURL,
		string(rateLimits), string(quota), string(meta))
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("写入账号 %s: %w", a.ID, err)
	}
	return r.GetAccount(ctx, a.ID)
}

func (r *providerRepo) UpdateAccount(ctx context.Context, id string, patch AccountPatch) (ProviderAccount, error) {
	set := make([]string, 0, 10)
	args := make([]any, 0, 10)
	add := func(expr string, val any) {
		set = append(set, expr)
		args = append(args, val)
	}
	if patch.Nickname != nil {
		add("nickname = ?", *patch.Nickname)
	}
	if patch.Enabled != nil {
		add("enabled = ?", boolInt(*patch.Enabled))
	}
	if patch.Refreshable != nil {
		add("refreshable = ?", boolInt(*patch.Refreshable))
	}
	if patch.Status != nil {
		add("status = ?", *patch.Status)
	}
	if patch.LastError != nil {
		add("last_error = ?", *patch.LastError)
	}
	if patch.ExpiresAt != nil {
		add("expires_at = ?", *patch.ExpiresAt)
	}
	if patch.LastRefreshAt != nil {
		add("last_refresh_at = ?", *patch.LastRefreshAt)
	}
	if patch.OrderIndex != nil {
		add("order_index = ?", *patch.OrderIndex)
	}
	if patch.ProxyURL != nil {
		add("proxy_url = ?", strings.TrimSpace(*patch.ProxyURL))
	}
	for _, f := range []struct {
		column string
		data   json.RawMessage
	}{
		{"rate_limits_json", patch.RateLimits},
		{"quota_json", patch.Quota},
		{"meta_json", patch.Meta},
	} {
		if f.data == nil {
			continue
		}
		v, err := jsonOrEmptyObject(f.data)
		if err != nil {
			return ProviderAccount{}, fmt.Errorf("%w: %s %v", ErrInvalidConfig, f.column, err)
		}
		add(f.column+" = ?", string(v))
	}
	if len(set) == 0 {
		return r.GetAccount(ctx, id)
	}
	res, err := r.db.ExecContext(ctx,
		`UPDATE provider_accounts SET `+strings.Join(set, ", ")+` WHERE id = ?`, append(args, id)...)
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("更新账号 %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return ProviderAccount{}, fmt.Errorf("更新账号 %s: %w", id, err)
	}
	if n == 0 {
		return ProviderAccount{}, fmt.Errorf("%w: 账号 %s", ErrNotFound, id)
	}
	return r.GetAccount(ctx, id)
}

func (r *providerRepo) DeleteAccount(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM provider_accounts WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除账号 %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除账号 %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 账号 %s", ErrNotFound, id)
	}
	return nil
}

// ReorderAccounts 校验 accountIDs 与渠道下现有账号集合一致后，按数组顺序重写 order_index。
func (r *providerRepo) ReorderAccounts(ctx context.Context, provider string, accountIDs []string) error {
	accounts, err := r.ListAccounts(ctx, provider)
	if err != nil {
		return err
	}
	if len(accountIDs) != len(accounts) {
		return fmt.Errorf("%w: 账号顺序列表与渠道 %s 的现有账号数量不一致", ErrInvalidConfig, provider)
	}
	existing := make(map[string]struct{}, len(accounts))
	for _, acc := range accounts {
		existing[acc.ID] = struct{}{}
	}
	seen := make(map[string]struct{}, len(accountIDs))
	for _, id := range accountIDs {
		if _, ok := existing[id]; !ok {
			return fmt.Errorf("%w: 账号 %s 不属于渠道 %s", ErrInvalidConfig, id, provider)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("%w: 账号 %s 在顺序列表中重复", ErrInvalidConfig, id)
		}
		seen[id] = struct{}{}
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("更新账号顺序开启事务: %w", err)
	}
	defer tx.Rollback()
	for idx, id := range accountIDs {
		if _, err := tx.ExecContext(ctx,
			`UPDATE provider_accounts SET order_index = ? WHERE id = ? AND provider = ?`,
			idx, id, provider); err != nil {
			return fmt.Errorf("更新账号顺序 %s: %w", id, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("更新账号顺序提交失败: %w", err)
	}
	return nil
}

// UpdateAccountProxy 设置或清空账号出口代理 URL。
func (r *providerRepo) UpdateAccountProxy(ctx context.Context, accountID, proxyURL string) error {
	res, err := r.db.ExecContext(ctx,
		`UPDATE provider_accounts SET proxy_url = ? WHERE id = ?`, strings.TrimSpace(proxyURL), accountID)
	if err != nil {
		return fmt.Errorf("更新账号代理 %s: %w", accountID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("更新账号代理 %s: %w", accountID, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 账号 %s", ErrNotFound, accountID)
	}
	return nil
}

// Aggregate 读取聚合配置；尚无配置行时返回内置默认值，不回写库。
// 读取路径上顺带做一次幂等的顺序表旧键迁移（斜杠键 → NUL 键），
// 让升级后首次读配置就把用户的手工顺序救回来，且不改变其排序意图。
func (r *providerRepo) Aggregate(ctx context.Context) (AggregateSettings, error) {
	s, err := r.readAggregate(ctx)
	if err != nil {
		return AggregateSettings{}, err
	}
	return r.migrateAggregateOrderKeys(ctx, s)
}

// readAggregate 只读一行配置，不做任何迁移与回写（供写路径与迁移路径复用，避免写入后再触发迁移）。
func (r *providerRepo) readAggregate(ctx context.Context) (AggregateSettings, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT order_mode, merges_json, allowed_json, rejections_json, order_json, updated_at
		 FROM aggregate_settings WHERE id = 1`)
	var (
		s                                AggregateSettings
		merges, allowed, rejections, ord string
	)
	err := row.Scan(&s.OrderMode, &merges, &allowed, &rejections, &ord, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return defaultAggregateSettings(), nil
	}
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("读取 aggregate_settings: %w", err)
	}
	s.Merges = json.RawMessage(merges)
	s.Allowed = json.RawMessage(allowed)
	s.Rejections = json.RawMessage(rejections)
	s.Order = json.RawMessage(ord)
	s.OrderMode = normalizeOrderMode(s.OrderMode)
	return s, nil
}

// migrateAggregateOrderKeys 把库里现存的斜杠旧键一次性迁成 NUL 键，返回换表后的配置。
//
// 为什么必须在存储层做、且必须在读路径上做：本轮把手工顺序表的候选键统一成
// <渠道>\x00<真实模型>（真实模型 ID 本身可能含斜杠，用 "/" 拼键有歧义），而引擎的
// parseSettings 已按 JetHub 口径丢弃不含 NUL 的旧键 —— 不做这一步，用户升级后手工
// 顺序会全部静默失效。
//
// 幂等：只有真的迁了键才回写库，第二次读取逐条相同则跳过写入；迁移只在「元素含 NUL 时
// 原样保留、不含且能切出渠道时替换首个 "/" 为 NUL」这一条规则上生效，已迁移的键不会被
// 再改，因此不改变用户的排序意图。
func (r *providerRepo) migrateAggregateOrderKeys(ctx context.Context, s AggregateSettings) (AggregateSettings, error) {
	order, changed := migrateLegacyOrderKeys(s.Order)
	if !changed {
		return s, nil
	}
	s.Order = order
	saved, err := r.SaveAggregate(ctx, s)
	if err != nil {
		// 回写失败不该让读配置整体失败：内存里已迁好的表照常返回（本轮的手工顺序仍生效），
		// 落库留到下一轮读取再试 —— 迁移本身幂等，重试不改变语义。
		return s, nil
	}
	return saved, nil
}

// migrateLegacyOrderKeys 把顺序表里的斜杠旧键迁成 NUL 键；第二个返回值为 false 表示无需迁移。
// 只认「首个 "/" 之前是非空渠道标识」的形态（旧实现的拼法就是 provider + "/" + realId），
// 切不出渠道的脏键不猜、原样留在表里，后续由引擎清洗丢弃。
func migrateLegacyOrderKeys(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var table map[string][]string
	if err := json.Unmarshal(raw, &table); err != nil || len(table) == 0 {
		return raw, false
	}
	changed := false
	for key, list := range table {
		migrated := make([]string, 0, len(list))
		for _, entry := range list {
			if next, ok := migrateLegacyOrderKey(entry); ok {
				changed = true
				migrated = append(migrated, next)
				continue
			}
			migrated = append(migrated, entry)
		}
		table[key] = migrated
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(table)
	if err != nil {
		return raw, false
	}
	return out, true
}

// migrateLegacyOrderKey 把单个斜杠旧键迁成 NUL 键；第二个返回值为 false 表示无需或无法迁移。
// 已含 NUL 的键原样返回（幂等判据）；真实模型 ID 里的斜杠不会被当作分隔符处理，
// 因为这里只切首个 "/"，与旧实现的拼法逐字对应。
func migrateLegacyOrderKey(entry string) (string, bool) {
	if strings.Contains(entry, "\x00") {
		return entry, false
	}
	provider, realID, ok := strings.Cut(entry, "/")
	if !ok || strings.TrimSpace(provider) == "" || realID == "" {
		return entry, false
	}
	return provider + "\x00" + realID, true
}

func (r *providerRepo) SaveAggregate(ctx context.Context, s AggregateSettings) (AggregateSettings, error) {
	s.OrderMode = normalizeOrderMode(s.OrderMode)
	merges, err := sanitizeMergesJSON(s.Merges)
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("%w: merges %v", ErrInvalidConfig, err)
	}
	allowed, err := sanitizeFlagJSON(s.Allowed)
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("%w: allowed %v", ErrInvalidConfig, err)
	}
	rejections, err := sanitizeFlagJSON(s.Rejections)
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("%w: rejections %v", ErrInvalidConfig, err)
	}
	order, err := sanitizeOrderJSON(s.Order)
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("%w: order %v", ErrInvalidConfig, err)
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO aggregate_settings (id, order_mode, merges_json, allowed_json, rejections_json,
			order_json, updated_at) VALUES (1, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET order_mode = excluded.order_mode, merges_json = excluded.merges_json,
			allowed_json = excluded.allowed_json, rejections_json = excluded.rejections_json,
			order_json = excluded.order_json, updated_at = excluded.updated_at`,
		s.OrderMode, string(merges), string(allowed), string(rejections), string(order),
		time.Now().UnixMilli())
	if err != nil {
		return AggregateSettings{}, fmt.Errorf("写入 aggregate_settings: %w", err)
	}
	return r.readAggregate(ctx)
}

// 为什么写入处就要按形态清洗，而不只校验 json.Valid（对照 JetHub jet-hub-store.ts:723-829）：
// 原先只验 JSON 合法性 ⇒ 字符串或数组同样能落库，下次 parseSettings 会把它静默清空，
// 用户看到的是「存了又没了」；migrate 与 backup 两条直写路径又绕过 engine.UpdateSettings 的清洗。
// 于是把 JetHub 的 sanitize* 口径落到存储层唯一入口：非对象退化 {}、逐级丢空层、只认显式 true。
//
// 与引擎的 parseSettings 是纵深防御的两道：此处管「落库形态」，引擎管「进入选路判据前的再过滤」。
const emptyJSONObject = `{}`

// sanitizeFlagJSON 清洗拒绝表 / 白名单：形状为 虚拟模型 → 渠道 → 真实模型 → true。
// 只认显式 true（false / "true" / 1 一律视为未记录），空层逐级丢弃，非对象或畸形退化 {}。
func sanitizeFlagJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(emptyJSONObject), nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, errors.New("不是合法 JSON")
	}
	table, ok := decoded.(map[string]any)
	if !ok {
		// 非对象（字符串、数组、数字、null）按 JetHub 口径退化空表，不报错也不落脏数据。
		return json.RawMessage(emptyJSONObject), nil
	}
	out := map[string]map[string]map[string]bool{}
	for canonicalID, byProvider := range table {
		if canonicalID == "" {
			continue
		}
		providers, ok := byProvider.(map[string]any)
		if !ok {
			continue
		}
		perProvider := map[string]map[string]bool{}
		for provider, byRealID := range providers {
			if provider == "" {
				continue
			}
			reals, ok := byRealID.(map[string]any)
			if !ok {
				continue
			}
			perRealID := map[string]bool{}
			for realID, flag := range reals {
				if realID == "" {
					continue
				}
				if value, ok := flag.(bool); ok && value {
					perRealID[realID] = true
				}
			}
			if len(perRealID) > 0 {
				perProvider[provider] = perRealID
			}
		}
		if len(perProvider) > 0 {
			out[canonicalID] = perProvider
		}
	}
	return marshalSanitized(out)
}

// sanitizeOrderJSON 清洗手工顺序表：形状为 虚拟模型 → 有序候选键数组。
// 判据（对照 jet-hub-store.ts:789）：元素须含 NUL 分隔符，否则在适配器里解析不出
// (provider, realId) 会静默失效；去重保留首次出现；空数组丢键（= 未自定义）。
//
// 斜杠旧键（旧实现拼 provider + "/" + realId）在这里就地迁成 NUL 键而不是丢弃：
// migrate 与 backup 两条直写路径带进来的正是这种旧形态，丢了等于把用户的手工顺序清零。
// 迁移规则只在 migrateLegacyOrderKey 一处，读路径的回写迁移与这里共用同一判据。
func sanitizeOrderJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(emptyJSONObject), nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, errors.New("不是合法 JSON")
	}
	table, ok := decoded.(map[string]any)
	if !ok {
		return json.RawMessage(emptyJSONObject), nil
	}
	out := map[string][]string{}
	for canonicalID, entries := range table {
		if canonicalID == "" {
			continue
		}
		list, ok := entries.([]any)
		if !ok {
			continue
		}
		kept := make([]string, 0, len(list))
		seen := make(map[string]struct{}, len(list))
		for _, entry := range list {
			text, ok := entry.(string)
			if !ok {
				continue
			}
			if migrated, ok := migrateLegacyOrderKey(text); ok {
				text = migrated
			}
			if !strings.Contains(text, "\x00") {
				continue
			}
			if _, dup := seen[text]; dup {
				continue
			}
			seen[text] = struct{}{}
			kept = append(kept, text)
		}
		if len(kept) > 0 {
			out[canonicalID] = kept
		}
	}
	return marshalSanitized(out)
}

// sanitizeMergesJSON 清洗手工合并表：形状为 渠道 → 真实模型 → 目标虚拟模型键。
// 丢弃非对象层与空白目标；空层丢键。
func sanitizeMergesJSON(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(emptyJSONObject), nil
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, errors.New("不是合法 JSON")
	}
	table, ok := decoded.(map[string]any)
	if !ok {
		return json.RawMessage(emptyJSONObject), nil
	}
	out := map[string]map[string]string{}
	for provider, byRealID := range table {
		if provider == "" {
			continue
		}
		reals, ok := byRealID.(map[string]any)
		if !ok {
			continue
		}
		perProvider := map[string]string{}
		for realID, target := range reals {
			text, ok := target.(string)
			if realID == "" || !ok || strings.TrimSpace(text) == "" {
				continue
			}
			perProvider[realID] = text
		}
		if len(perProvider) > 0 {
			out[provider] = perProvider
		}
	}
	return marshalSanitized(out)
}

// marshalSanitized 把清洗后的表编码为 JSON；纯数据结构编码不会失败，失败时退化空对象。
func marshalSanitized(v any) (json.RawMessage, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(emptyJSONObject), nil
	}
	return raw, nil
}

// defaultAggregateSettings 返回内置默认值：按临期排序，四张表均为空对象。
func defaultAggregateSettings() AggregateSettings {
	return AggregateSettings{
		OrderMode:  AggregateOrderExpiry,
		Merges:     json.RawMessage(`{}`),
		Allowed:    json.RawMessage(`{}`),
		Rejections: json.RawMessage(`{}`),
		Order:      json.RawMessage(`{}`),
	}
}

// normalizeOrderMode 把非法排序模式回落到 expiry，与 JetHub 缺键语义一致。
func normalizeOrderMode(mode string) string {
	if mode == AggregateOrderManual {
		return AggregateOrderManual
	}
	return AggregateOrderExpiry
}

const refreshLogColumns = `id, ts, provider, account_id, action, status, summary, detail`

func (r *providerRepo) AppendRefreshLog(ctx context.Context, l RefreshLog) (RefreshLog, error) {
	if l.Provider == "" || l.Action == "" || l.Status == "" {
		return RefreshLog{}, fmt.Errorf("%w: 日志的 provider、action 与 status 不能为空", ErrInvalidConfig)
	}
	if l.Ts == 0 {
		l.Ts = time.Now().UnixMilli()
	}
	res, err := r.db.ExecContext(ctx,
		`INSERT INTO refresh_logs (ts, provider, account_id, action, status, summary, detail)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		l.Ts, l.Provider, l.AccountID, l.Action, l.Status, l.Summary, l.Detail)
	if err != nil {
		return RefreshLog{}, fmt.Errorf("写入 refresh_logs: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return RefreshLog{}, fmt.Errorf("写入 refresh_logs: %w", err)
	}
	l.ID = uint64(id)
	return l, nil
}

func (r *providerRepo) ListRefreshLogs(ctx context.Context, f RefreshLogFilter) ([]RefreshLog, error) {
	where := make([]string, 0, 4)
	args := make([]any, 0, 5)
	if f.Provider != "" {
		where = append(where, "provider = ?")
		args = append(args, f.Provider)
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, f.Status)
	}
	if f.AccountID != "" {
		where = append(where, "account_id = ?")
		args = append(args, f.AccountID)
	}
	if f.BeforeTs > 0 {
		where = append(where, "ts < ?")
		args = append(args, f.BeforeTs)
	}
	query := `SELECT ` + refreshLogColumns + ` FROM refresh_logs`
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = defaultRefreshLogLimit
	}
	// id 兜底排序：同一毫秒内的多条记录也保持稳定倒序。
	query += " ORDER BY ts DESC, id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := r.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 refresh_logs: %w", err)
	}
	defer rows.Close()
	var list []RefreshLog
	for rows.Next() {
		l, err := scanRefreshLog(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, l)
	}
	return list, rows.Err()
}

func (r *providerRepo) UpsertImportedAutomations(ctx context.Context, items []ImportedRecord) error {
	return upsertImported(ctx, r.db, "imported_automations", items)
}

func (r *providerRepo) UpsertImportedContacts(ctx context.Context, items []ImportedRecord) error {
	return upsertImported(ctx, r.db, "imported_contacts", items)
}

func (r *providerRepo) ListImportedAutomations(ctx context.Context) ([]ImportedRecord, error) {
	return listImported(ctx, r.db, "imported_automations")
}

func (r *providerRepo) ListImportedContacts(ctx context.Context) ([]ImportedRecord, error) {
	return listImported(ctx, r.db, "imported_contacts")
}

// upsertImported 在单个事务内幂等写入导入草稿：同 ID 覆盖名称、启用态、载荷与来源，
// 保留原更新时间之外的字段语义。table 只接受内置表名常量，不接受外部输入。
func upsertImported(ctx context.Context, db *sql.DB, table string, items []ImportedRecord) error {
	if !slices.Contains([]string{"imported_automations", "imported_contacts"}, table) {
		return fmt.Errorf("%w: 未知导入表 %s", ErrInvalidConfig, table)
	}
	if len(items) == 0 {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("写入 %s 开启事务: %w", table, err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO `+table+` (id, name, enabled, payload_json, updated_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET name = excluded.name, enabled = excluded.enabled,
			payload_json = excluded.payload_json, updated_at = excluded.updated_at`)
	if err != nil {
		return fmt.Errorf("写入 %s: %w", table, err)
	}
	defer stmt.Close()
	now := time.Now().UnixMilli()
	for _, it := range items {
		if it.ID == "" {
			return fmt.Errorf("%w: %s 的条目 ID 不能为空", ErrInvalidConfig, table)
		}
		payload, err := jsonOrEmptyObject(it.PayloadJSON)
		if err != nil {
			return fmt.Errorf("%w: %s 条目 %s 的载荷 %v", ErrInvalidConfig, table, it.ID, err)
		}
		updated := it.UpdatedAt
		if updated == 0 {
			updated = now
		}
		if _, err := stmt.ExecContext(ctx, it.ID, it.Name, boolInt(it.Enabled), string(payload),
			updated); err != nil {
			return fmt.Errorf("写入 %s 条目 %s: %w", table, it.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("写入 %s 提交失败: %w", table, err)
	}
	return nil
}

// listImported 按 ID 升序读取导入草稿。
func listImported(ctx context.Context, db *sql.DB, table string) ([]ImportedRecord, error) {
	rows, err := db.QueryContext(ctx,
		`SELECT id, name, enabled, payload_json, updated_at FROM `+table+` ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("查询 %s: %w", table, err)
	}
	defer rows.Close()
	var list []ImportedRecord
	for rows.Next() {
		var (
			it      ImportedRecord
			enabled int
			payload string
		)
		if err := rows.Scan(&it.ID, &it.Name, &enabled, &payload, &it.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取 %s 行: %w", table, err)
		}
		it.Enabled = enabled != 0
		it.PayloadJSON = json.RawMessage(payload)
		list = append(list, it)
	}
	return list, rows.Err()
}

// DefaultAccountCredentialRef 返回账号凭据的默认引用名；引用名只含安全字符，可直接作文件名。
func DefaultAccountCredentialRef(accountID string) string {
	return credentialRefPrefixAccount + sanitizeRefSuffix(accountID)
}

// sanitizeRefSuffix 去掉引用名中的非法字符，散列兜底保证结果仍唯一。
func sanitizeRefSuffix(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-.")
	if out == "" {
		out = "x"
	}
	return out
}

// boolInt 把布尔值转为 SQLite 的 0/1 存储表示。
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// jsonOrEmptyObject 校验 JSON 合法性；空值时回落到空对象，与表默认值保持一致。
func jsonOrEmptyObject(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	if !json.Valid(raw) {
		return nil, errors.New("不是合法 JSON")
	}
	return raw, nil
}

func scanProviderConfig(s rowScanner) (ProviderConfig, error) {
	var (
		out      ProviderConfig
		enabled  int
		settings string
	)
	if err := s.Scan(&out.Provider, &enabled, &out.OrderIndex, &settings, &out.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ProviderConfig{}, err
		}
		return ProviderConfig{}, fmt.Errorf("读取 provider_configs 行: %w", err)
	}
	out.Enabled = enabled != 0
	out.SettingsJSON = json.RawMessage(settings)
	return out, nil
}

func scanProviderAccount(s rowScanner) (ProviderAccount, error) {
	var (
		out                        ProviderAccount
		enabled, refreshable       int
		rateLimits, quota, metaTxt string
	)
	err := s.Scan(&out.ID, &out.Provider, &out.Nickname, &enabled, &out.CredentialRef, &refreshable,
		&out.Status, &out.LastError, &out.CreatedAt, &out.ExpiresAt, &out.LastRefreshAt,
		&out.OrderIndex, &out.ProxyURL,
		&rateLimits, &quota, &metaTxt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ProviderAccount{}, err
		}
		return ProviderAccount{}, fmt.Errorf("读取 provider_accounts 行: %w", err)
	}
	out.Enabled = enabled != 0
	out.Refreshable = refreshable != 0
	out.RateLimitsJSON = json.RawMessage(rateLimits)
	out.QuotaJSON = json.RawMessage(quota)
	out.MetaJSON = json.RawMessage(metaTxt)
	return out, nil
}

func scanRefreshLog(s rowScanner) (RefreshLog, error) {
	var out RefreshLog
	var id int64
	if err := s.Scan(&id, &out.Ts, &out.Provider, &out.AccountID, &out.Action, &out.Status,
		&out.Summary, &out.Detail); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return RefreshLog{}, err
		}
		return RefreshLog{}, fmt.Errorf("读取 refresh_logs 行: %w", err)
	}
	if id > 0 {
		out.ID = uint64(id)
	}
	return out, nil
}
