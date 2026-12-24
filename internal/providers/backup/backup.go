// 渠道中心账号与配置的口令加密备份与恢复。
//
// 翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）的 backup.ts。
// 本包只依赖标准库、internal/providers/core 与 internal/store。
//
// ## 导出
//
// 收集选中（或全部）账号元数据、解密后的凭据、各供应商禁用模型黑名单、永久积分锁
// 与聚合手工合并配置，序列化为自包含 JSON。提供非空口令时用 PBKDF2-HMAC-SHA256 +
// AES-256-GCM（随机盐 + 随机 nonce）加密包装并标注 encrypted: true。
//
// ## 导入
//
// 支持加密与明文备份包；加密包口令错误返回明确中文提示。按 mode 决定语义：
//   - merge：按「供应商 + 账号」去重，只追加不覆盖已有账号，不碰黑名单与锁定表；
//   - replace：整体覆盖账号、凭据、黑名单、永久锁与聚合配置。
//
// 凭据经 CredentialStore（Windows DPAPI）重新加密落库，明文只存在于内存与备份文件。
package backup

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/providers/core"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// 备份包格式标识与版本；导入端对格式做严格校验，不合法的包一律拒绝且不产生写入。
const (
	Format  = "myagent-providers-backup"
	Version = 1
)

// 导入模式取值。
const (
	// ModeMerge 按「供应商 + 账号」去重合并：只追加新账号，绝不覆盖或删除已有账号。
	ModeMerge = "merge"
	// ModeReplace 整体覆盖账号、凭据、黑名单、永久锁与聚合配置。
	ModeReplace = "replace"
)

// 加密参数：PBKDF2-HMAC-SHA256 迭代次数、盐长度与 AES-256-GCM 密钥长度。
const (
	pbkdf2Iterations = 210_000
	saltLength       = 16
	keyLength        = 32
)

// ErrWrongPassphrase 表示加密备份包的口令不正确或内容已损坏；面向用户的提示是明确中文。
var ErrWrongPassphrase = errors.New("备份口令不正确或备份文件已损坏，请核对口令后重试")

// ErrFormat 表示备份包格式或版本不合法。
var ErrFormat = errors.New("备份文件格式不正确")

// Account 是一条账号元数据；凭据正文放在 Credentials 字典里按 CredentialRef 索引。
type Account struct {
	ID             string          `json:"id"`
	Provider       string          `json:"provider"`
	Nickname       string          `json:"nickname"`
	Enabled        bool            `json:"enabled"`
	CredentialRef  string          `json:"credentialRef"`
	Refreshable    bool            `json:"refreshable"`
	Status         string          `json:"status"`
	LastError      string          `json:"lastError"`
	CreatedAt      int64           `json:"createdAt"`
	ExpiresAt      int64           `json:"expiresAt"`
	LastRefreshAt  int64           `json:"lastRefreshAt"`
	OrderIndex     int             `json:"orderIndex"`
	ProxyURL       string          `json:"proxyUrl"`
	RateLimitsJSON json.RawMessage `json:"rateLimits"`
	QuotaJSON      json.RawMessage `json:"quota"`
	MetaJSON       json.RawMessage `json:"meta"`
}

// Payload 是备份包的自包含载荷。
type Payload struct {
	Format     string `json:"format"`
	Version    int    `json:"version"`
	ExportedAt string `json:"exportedAt"`
	// Accounts 是账号元数据；Credentials 是 CredentialRef → 解密后的凭据正文。
	Accounts    []Account         `json:"accounts"`
	Credentials map[string]string `json:"credentials"`
	// DisabledModels 是各供应商的禁用模型黑名单：provider → 模型 ID 列表。
	DisabledModels map[string][]string `json:"disabledModels"`
	// PermanentLocks 是各供应商的永久积分锁：provider → 是否锁定。
	PermanentLocks map[string]bool `json:"permanentLocks"`
	// Aggregate 是聚合手工合并配置；为空表示备份里没有这一段，导入时保持当前值。
	Aggregate *AggregateSettings `json:"aggregate,omitempty"`
}

// AggregateSettings 是聚合配置的备份形态。
type AggregateSettings struct {
	OrderMode  string          `json:"orderMode"`
	Merges     json.RawMessage `json:"merges"`
	Allowed    json.RawMessage `json:"allowed"`
	Rejections json.RawMessage `json:"rejections"`
	Order      json.RawMessage `json:"order"`
}

// Envelope 是备份文件的顶层结构：明文包直接内嵌 payload，加密包把密文放在 data 里。
type Envelope struct {
	Format     string   `json:"format"`
	Version    int      `json:"version"`
	Encrypted  bool     `json:"encrypted"`
	ExportedAt string   `json:"exportedAt"`
	Payload    *Payload `json:"payload,omitempty"`
	// KDF 与 Cipher 标注加密算法参数，导入端据此还原密钥。
	KDF    string `json:"kdf,omitempty"`
	Cipher string `json:"cipher,omitempty"`
	// Iterations、Salt 与 Nonce 是 base64 编码的随机盐与随机 nonce。
	Iterations int    `json:"iterations,omitempty"`
	Salt       string `json:"salt,omitempty"`
	Nonce      string `json:"nonce,omitempty"`
	// Data 是 base64 编码的 AES-256-GCM 密文（含认证标签）。
	Data string `json:"data,omitempty"`
}

// ExportRequest 是导出请求；AccountIDs 为空表示导出全部账号。
type ExportRequest struct {
	AccountIDs []string
	// Passphrase 非空时加密导出；为空时导出明文包。
	Passphrase string
}

// ExportResult 是导出结果：Content 是可直接落盘的 JSON 文本。
type ExportResult struct {
	Filename  string
	Content   string
	Encrypted bool
	// Warnings 逐条记录未能读取凭据的账号，不中断整体导出。
	Warnings []string
	Accounts int
}

// ImportRequest 是导入请求；Content 是备份文件的 JSON 文本。
type ImportRequest struct {
	Content    string
	Passphrase string
	// Mode 取 ModeMerge 或 ModeReplace，为空按 replace 处理。
	Mode string
}

// ImportResult 是导入结果的计数。
type ImportResult struct {
	Mode string
	// Imported 是新增的账号数；Updated 是被覆盖更新的账号数；Skipped 是合并时跳过的账号数。
	Imported int
	Updated  int
	Skipped  int
	// Credentials 是成功重新加密落库的凭据条数。
	Credentials int
	// Expired 是导入账号中凭据已过期的条数，供界面提示可能需要重新登录。
	Expired int
	// MissingCredentials 是导入后没有凭据的账号数。
	MissingCredentials int
	Warnings           []string
}

// Pool 是备份所需的账号池最小接口，由 core.Pool 结构上满足。
type Pool interface {
	Repo() store.ProviderRepo
	Credentials() store.CredentialStore
	ListAccounts(ctx context.Context, provider string) ([]store.ProviderAccount, error)
	UpsertAccount(ctx context.Context, acc store.ProviderAccount, cred core.Credential) (store.ProviderAccount, error)
	DeleteAccount(ctx context.Context, accountID string) error
	SetPermanentCreditsLocked(ctx context.Context, provider string, locked bool) error
}

// Service 提供备份的导出与导入。
type Service struct {
	pool Pool
	now  func() time.Time
}

// New 创建备份服务；pool 必填。
func New(pool Pool) (*Service, error) {
	if pool == nil {
		return nil, errors.New("备份服务需要账号池")
	}
	return &Service{pool: pool, now: time.Now}, nil
}

// Export 收集账号、凭据、黑名单、永久锁与聚合配置并序列化为备份文件内容。
func (s *Service) Export(ctx context.Context, req ExportRequest) (ExportResult, error) {
	repo := s.pool.Repo()
	all, err := s.pool.ListAccounts(ctx, "")
	if err != nil {
		return ExportResult{}, err
	}
	selected := make(map[string]struct{}, len(req.AccountIDs))
	for _, id := range req.AccountIDs {
		if id = strings.TrimSpace(id); id != "" {
			selected[id] = struct{}{}
		}
	}
	warnings := make([]string, 0, 4)
	accounts := make([]Account, 0, len(all))
	credentials := make(map[string]string, len(all))
	seen := make(map[string]struct{}, len(all))
	for _, acc := range all {
		if len(selected) > 0 {
			if _, ok := selected[acc.ID]; !ok {
				continue
			}
		}
		if _, dup := seen[acc.ID]; dup {
			continue
		}
		seen[acc.ID] = struct{}{}
		accounts = append(accounts, toBackupAccount(acc))
		raw, loadErr := s.pool.Credentials().Load(acc.CredentialRef)
		if loadErr != nil || len(raw) == 0 {
			// 单个账号凭据缺失不中断导出：宁可先导出能导出的，也不让一个坏账号挡住整份备份。
			warnings = append(warnings, fmt.Sprintf("%s：凭据未配置或读取失败", acc.ID))
			continue
		}
		credentials[acc.CredentialRef] = string(raw)
	}
	if len(selected) > 0 {
		for id := range selected {
			if _, ok := seen[id]; !ok {
				warnings = append(warnings, id+"：账号不存在（已跳过）")
			}
		}
		sort.Strings(warnings)
	}

	// 黑名单、永久锁与聚合配置按全量写出：这样导出的文件仍是一份自包含的完整快照。
	disabled := make(map[string][]string, len(core.SupportedProviders()))
	locks := make(map[string]bool, len(core.SupportedProviders()))
	for _, provider := range core.SupportedProviders() {
		settings, settingsErr := repo.ModelSettings(ctx, provider)
		if settingsErr != nil {
			warnings = append(warnings, fmt.Sprintf("%s：读取模型黑名单失败（%v）", provider, settingsErr))
			continue
		}
		if len(settings.DisabledModels) > 0 {
			disabled[provider] = append([]string{}, settings.DisabledModels...)
		}
		cfg, cfgErr := repo.GetConfig(ctx, provider)
		if cfgErr == nil && permanentLocked(cfg.SettingsJSON) {
			locks[provider] = true
		}
	}

	payload := &Payload{
		Format:         Format,
		Version:        Version,
		ExportedAt:     s.now().UTC().Format(time.RFC3339),
		Accounts:       accounts,
		Credentials:    credentials,
		DisabledModels: disabled,
		PermanentLocks: locks,
	}
	if agg, aggErr := repo.Aggregate(ctx); aggErr == nil {
		payload.Aggregate = &AggregateSettings{
			OrderMode:  agg.OrderMode,
			Merges:     agg.Merges,
			Allowed:    agg.Allowed,
			Rejections: agg.Rejections,
			Order:      agg.Order,
		}
	} else {
		warnings = append(warnings, fmt.Sprintf("读取聚合配置失败（%v）", aggErr))
	}

	envelope := Envelope{
		Format:     Format,
		Version:    Version,
		ExportedAt: payload.ExportedAt,
		Payload:    payload,
	}
	passphrase := strings.TrimSpace(req.Passphrase)
	if passphrase != "" {
		sealed, sealErr := seal(payload, passphrase)
		if sealErr != nil {
			return ExportResult{}, sealErr
		}
		envelope = sealed
	}
	content, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		return ExportResult{}, fmt.Errorf("序列化备份失败：%w", err)
	}
	return ExportResult{
		Filename:  "myagent-providers-backup-" + s.now().Format("20060102-150405") + ".json",
		Content:   string(content),
		Encrypted: passphrase != "",
		Warnings:  warnings,
		Accounts:  len(accounts),
	}, nil
}

// Import 解析备份包并按模式恢复账号、凭据、黑名单、永久锁与聚合配置。
func (s *Service) Import(ctx context.Context, req ImportRequest) (ImportResult, error) {
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != ModeMerge {
		mode = ModeReplace
	}
	payload, err := parseEnvelope(req.Content, strings.TrimSpace(req.Passphrase))
	if err != nil {
		return ImportResult{}, err
	}
	if err := assertPayload(payload); err != nil {
		return ImportResult{}, err
	}

	res := ImportResult{Mode: mode, Warnings: make([]string, 0, 4)}
	repo := s.pool.Repo()
	existing, err := s.pool.ListAccounts(ctx, "")
	if err != nil {
		return ImportResult{}, err
	}
	byKey := make(map[string]store.ProviderAccount, len(existing))
	byRef := make(map[string]store.ProviderAccount, len(existing))
	for _, acc := range existing {
		byKey[accountKey(acc.Provider, acc.ID)] = acc
		if acc.CredentialRef != "" {
			byRef[acc.CredentialRef] = acc
		}
	}

	nowMs := s.now().UnixMilli()
	keep := make(map[string]struct{}, len(existing))
	for _, item := range payload.Accounts {
		if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Provider) == "" {
			res.Warnings = append(res.Warnings, "跳过缺少 ID 或渠道标识的账号条目")
			continue
		}
		if !core.IsSupportedProvider(item.Provider) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s：渠道不在本轮支持范围内（已跳过）", item.ID))
			continue
		}
		key := accountKey(item.Provider, item.ID)
		acc := toStoreAccount(item)
		cred, hasCred := payload.Credentials[item.CredentialRef]

		if mode == ModeMerge {
			if _, dup := byKey[key]; dup {
				// 合并模式绝不覆盖已有账号：按「供应商 + 账号」去重后跳过。
				res.Skipped++
				continue
			}
			if owner, taken := byRef[item.CredentialRef]; taken && owner.ID != item.ID {
				// 凭据引用已被本机别的账号占用：写它会覆盖对方的凭据，连账号条目一起跳过。
				res.Skipped++
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s：凭据引用已被账号 %s 占用（已跳过）", item.ID, owner.ID))
				continue
			}
			saved, upErr := s.pool.UpsertAccount(ctx, acc, core.Credential(cred))
			if upErr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s：写入失败（%v）", item.ID, upErr))
				continue
			}
			byKey[key] = saved
			if saved.CredentialRef != "" {
				byRef[saved.CredentialRef] = saved
			}
			keep[saved.ID] = struct{}{}
			res.Imported++
			if hasCred && cred != "" {
				res.Credentials++
			} else {
				res.MissingCredentials++
			}
			if saved.ExpiresAt > 0 && saved.ExpiresAt <= nowMs {
				res.Expired++
			}
			continue
		}

		// replace 模式：同「供应商 + 账号」覆盖更新，其余直接新增。
		if _, existed := byKey[key]; existed {
			res.Updated++
		} else {
			res.Imported++
		}
		saved, upErr := s.pool.UpsertAccount(ctx, acc, core.Credential(cred))
		if upErr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s：写入失败（%v）", item.ID, upErr))
			continue
		}
		keep[saved.ID] = struct{}{}
		if hasCred && cred != "" {
			res.Credentials++
		} else {
			res.MissingCredentials++
		}
		if saved.ExpiresAt > 0 && saved.ExpiresAt <= nowMs {
			res.Expired++
		}
	}

	if mode == ModeReplace {
		// 整体替换：备份里没有的账号连同凭据一起删除。
		for _, acc := range existing {
			if _, ok := keep[acc.ID]; ok {
				continue
			}
			if delErr := s.pool.DeleteAccount(ctx, acc.ID); delErr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s：删除失败（%v）", acc.ID, delErr))
			}
		}
		// 黑名单、永久锁与聚合配置只在 replace 模式下整体恢复；merge 刻意不碰它们。
		s.restoreModelSettings(ctx, payload, &res)
		for provider, locked := range payload.PermanentLocks {
			if !core.IsSupportedProvider(provider) {
				continue
			}
			if lockErr := s.pool.SetPermanentCreditsLocked(ctx, provider, locked); lockErr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("%s：恢复永久积分锁失败（%v）", provider, lockErr))
			}
		}
		if payload.Aggregate != nil {
			if _, aggErr := repo.SaveAggregate(ctx, store.AggregateSettings{
				OrderMode:  payload.Aggregate.OrderMode,
				Merges:     payload.Aggregate.Merges,
				Allowed:    payload.Aggregate.Allowed,
				Rejections: payload.Aggregate.Rejections,
				Order:      payload.Aggregate.Order,
			}); aggErr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("恢复聚合配置失败（%v）", aggErr))
			}
		}
	}
	return res, nil
}

// restoreModelSettings 按备份整体恢复各供应商的禁用模型黑名单。
func (s *Service) restoreModelSettings(ctx context.Context, payload *Payload, res *ImportResult) {
	repo := s.pool.Repo()
	for _, provider := range core.SupportedProviders() {
		want := payload.DisabledModels[provider]
		order := providerOrder(provider)
		err := repo.UpdateModelSettings(ctx, provider, order, func(settings *store.ProviderModelSettings) {
			settings.DisabledModels = append([]string{}, want...)
			if settings.DisabledModels == nil {
				settings.DisabledModels = []string{}
			}
		})
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%s：恢复模型黑名单失败（%v）", provider, err))
		}
	}
}

// parseEnvelope 解析备份文件文本，加密包用口令解密出载荷。
func parseEnvelope(content, passphrase string) (*Payload, error) {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return nil, fmt.Errorf("%w：备份内容为空", ErrFormat)
	}
	var envelope Envelope
	if err := json.Unmarshal([]byte(trimmed), &envelope); err != nil {
		return nil, fmt.Errorf("%w：不是合法的备份 JSON（%v）", ErrFormat, err)
	}
	if envelope.Format != Format {
		return nil, fmt.Errorf("%w：format=%s", ErrFormat, envelope.Format)
	}
	if envelope.Version != Version {
		return nil, fmt.Errorf("%w：不支持的备份版本 %d（当前支持 v%d）", ErrFormat, envelope.Version, Version)
	}
	if !envelope.Encrypted {
		if envelope.Payload == nil {
			return nil, fmt.Errorf("%w：备份缺少 payload", ErrFormat)
		}
		return envelope.Payload, nil
	}
	if passphrase == "" {
		return nil, fmt.Errorf("%w：该备份已加密，请提供口令", ErrFormat)
	}
	return open(envelope, passphrase)
}

// assertPayload 校验载荷的必填字段；校验在前、写入在后，错误格式的备份不得覆盖任何数据。
func assertPayload(payload *Payload) error {
	if payload == nil {
		return fmt.Errorf("%w：备份缺少 payload", ErrFormat)
	}
	if payload.ExportedAt == "" {
		return fmt.Errorf("%w：备份缺少 exportedAt 字段", ErrFormat)
	}
	if payload.Credentials == nil {
		return fmt.Errorf("%w：credentials 字段无效", ErrFormat)
	}
	if payload.DisabledModels == nil {
		return fmt.Errorf("%w：disabledModels 字段无效", ErrFormat)
	}
	return nil
}

// seal 用 PBKDF2-HMAC-SHA256 派生密钥并以 AES-256-GCM 加密载荷。
func seal(payload *Payload, passphrase string) (Envelope, error) {
	plain, err := json.Marshal(payload)
	if err != nil {
		return Envelope{}, fmt.Errorf("序列化备份载荷失败：%w", err)
	}
	salt := make([]byte, saltLength)
	if _, err := rand.Read(salt); err != nil {
		return Envelope{}, fmt.Errorf("生成随机盐失败：%w", err)
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, pbkdf2Iterations, keyLength)
	if err != nil {
		return Envelope{}, fmt.Errorf("派生备份密钥失败：%w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return Envelope{}, fmt.Errorf("构造 AES 失败：%w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return Envelope{}, fmt.Errorf("构造 GCM 失败：%w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return Envelope{}, fmt.Errorf("生成随机 nonce 失败：%w", err)
	}
	sealed := aead.Seal(nil, nonce, plain, nil)
	return Envelope{
		Format:     Format,
		Version:    Version,
		Encrypted:  true,
		ExportedAt: payload.ExportedAt,
		KDF:        "pbkdf2-hmac-sha256",
		Cipher:     "aes-256-gcm",
		Iterations: pbkdf2Iterations,
		Salt:       base64.StdEncoding.EncodeToString(salt),
		Nonce:      base64.StdEncoding.EncodeToString(nonce),
		Data:       base64.StdEncoding.EncodeToString(sealed),
	}, nil
}

// open 用口令解密备份包；认证失败一律归为口令错误，给出明确中文提示。
func open(envelope Envelope, passphrase string) (*Payload, error) {
	if envelope.KDF != "pbkdf2-hmac-sha256" || envelope.Cipher != "aes-256-gcm" {
		return nil, fmt.Errorf("%w：不支持的加密算法 %s/%s", ErrFormat, envelope.KDF, envelope.Cipher)
	}
	iterations := envelope.Iterations
	if iterations <= 0 {
		return nil, fmt.Errorf("%w：迭代次数非法", ErrFormat)
	}
	salt, err := base64.StdEncoding.DecodeString(envelope.Salt)
	if err != nil || len(salt) == 0 {
		return nil, fmt.Errorf("%w：盐值无效", ErrFormat)
	}
	nonce, err := base64.StdEncoding.DecodeString(envelope.Nonce)
	if err != nil || len(nonce) == 0 {
		return nil, fmt.Errorf("%w：nonce 无效", ErrFormat)
	}
	data, err := base64.StdEncoding.DecodeString(envelope.Data)
	if err != nil || len(data) == 0 {
		return nil, fmt.Errorf("%w：密文无效", ErrFormat)
	}
	key, err := pbkdf2.Key(sha256.New, passphrase, salt, iterations, keyLength)
	if err != nil {
		return nil, fmt.Errorf("派生备份密钥失败：%w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("构造 AES 失败：%w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("构造 GCM 失败：%w", err)
	}
	if len(nonce) != aead.NonceSize() {
		return nil, ErrWrongPassphrase
	}
	plain, err := aead.Open(nil, nonce, data, nil)
	if err != nil {
		return nil, ErrWrongPassphrase
	}
	var payload Payload
	if err := json.Unmarshal(plain, &payload); err != nil {
		return nil, fmt.Errorf("%w：解密后的内容不是合法备份（%v）", ErrFormat, err)
	}
	return &payload, nil
}

func accountKey(provider, accountID string) string {
	return provider + "\x00" + accountID
}

func toBackupAccount(acc store.ProviderAccount) Account {
	return Account{
		ID:             acc.ID,
		Provider:       acc.Provider,
		Nickname:       acc.Nickname,
		Enabled:        acc.Enabled,
		CredentialRef:  acc.CredentialRef,
		Refreshable:    acc.Refreshable,
		Status:         acc.Status,
		LastError:      acc.LastError,
		CreatedAt:      acc.CreatedAt,
		ExpiresAt:      acc.ExpiresAt,
		LastRefreshAt:  acc.LastRefreshAt,
		OrderIndex:     acc.OrderIndex,
		ProxyURL:       acc.ProxyURL,
		RateLimitsJSON: acc.RateLimitsJSON,
		QuotaJSON:      acc.QuotaJSON,
		MetaJSON:       acc.MetaJSON,
	}
}

func toStoreAccount(item Account) store.ProviderAccount {
	return store.ProviderAccount{
		ID:             item.ID,
		Provider:       item.Provider,
		Nickname:       item.Nickname,
		Enabled:        item.Enabled,
		CredentialRef:  item.CredentialRef,
		Refreshable:    item.Refreshable,
		Status:         item.Status,
		LastError:      item.LastError,
		CreatedAt:      item.CreatedAt,
		ExpiresAt:      item.ExpiresAt,
		LastRefreshAt:  item.LastRefreshAt,
		OrderIndex:     item.OrderIndex,
		ProxyURL:       item.ProxyURL,
		RateLimitsJSON: item.RateLimitsJSON,
		QuotaJSON:      item.QuotaJSON,
		MetaJSON:       item.MetaJSON,
	}
}

// permanentLocked 读取渠道配置里的「锁定永久积分」开关。
func permanentLocked(settings json.RawMessage) bool {
	if len(settings) == 0 {
		return false
	}
	var parsed map[string]any
	if json.Unmarshal(settings, &parsed) != nil {
		return false
	}
	locked, _ := parsed["permanentCreditsLocked"].(bool)
	return locked
}

// providerOrder 返回渠道在缺省卡片顺序中的序号，供写入渠道配置行时补齐顺序。
func providerOrder(provider string) int {
	for idx, id := range core.SupportedProviders() {
		if id == provider {
			return idx
		}
	}
	return len(core.SupportedProviders())
}
