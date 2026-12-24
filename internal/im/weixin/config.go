// 微信账号配置（config.json）与单机器人工作区/策略设置（workspaces.json）持久化。
//
// 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）的
// src/channels/weixin/config-store.mjs、src/channels/shared/bot-workspace-store.mjs、
// src/channels/shared/access-policy.mjs、src/channels/shared/context-enhancement.mjs、
// src/channels/shared/bot-alias.mjs、src/channels/shared/message-mode.mjs、
// src/channels/shared/model-setting.mjs 与 src/channels/shared/agent-preset.mjs。
package weixin

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ljx5346-pixel/L-Agent/internal/im/weixin/api"
)

const (
	MaxBotAliasLength                   = 80
	AccessPolicyUserIDMaxLength         = 256
	ContextEnhancementGuidanceMaxLength = 8000

	BusyMessageModeQueue = "queue"
	BusyMessageModeSteer = "steer"

	AccessPolicyModeOpen      = "open"
	AccessPolicyModeAllowlist = "allowlist"
)

var (
	botIDPattern         = regexp.MustCompile(`^wx_[a-f0-9]{24}$`)
	tokenRefPattern      = regexp.MustCompile(`^DSH_WEIXIN_BOT_TOKEN_[A-F0-9]{24}$`)
	genericBotIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	agentPresetIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	targetIDPattern      = regexp.MustCompile(`^[A-Za-z0-9._:@-]{1,128}$`)
	targetKindPattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

	// ContextEnhancementFields 定义上下文增强允许勾选的有序字段集合。
	ContextEnhancementFields = []string{
		"channel", "conversationType", "senderId", "senderName", "conversationTitle",
		"chatId", "threadId", "botId", "sentAt",
	}
)

// BotIdentity 表示从微信 accountId 确定性派生的本地机器人标识与凭据引用名。
type BotIdentity struct {
	BotID    string
	TokenRef string
}

// DeriveWeixinBotIdentity 从微信 iLink 账号 ID 确定性派生 botId 与 tokenRef。
func DeriveWeixinBotIdentity(accountID string) (BotIdentity, error) {
	raw := strings.TrimSpace(accountID)
	if raw == "" {
		return BotIdentity{}, errors.New("accountId is required")
	}
	sum := sha256.Sum256([]byte(raw))
	digest := hex.EncodeToString(sum[:])[:24]
	return BotIdentity{
		BotID:    "wx_" + digest,
		TokenRef: "DSH_WEIXIN_BOT_TOKEN_" + strings.ToUpper(digest),
	}, nil
}

// MaskWeixinAccountID 按原版规则脱敏展示微信账号标识。
func MaskWeixinAccountID(accountID string) string {
	value := strings.TrimSpace(accountID)
	runes := []rune(value)
	if len(runes) <= 10 {
		if len(runes) == 0 {
			return "微信机器人"
		}
		end := 3
		if len(runes) < end {
			end = len(runes)
		}
		return string(runes[:end]) + "•••"
	}
	return string(runes[:6]) + "••••" + string(runes[len(runes)-4:])
}

func safeBotID(value string) string {
	id := strings.TrimSpace(value)
	if botIDPattern.MatchString(id) {
		return id
	}
	return ""
}

func safeTokenRef(value string) string {
	ref := strings.TrimSpace(value)
	if tokenRefPattern.MatchString(ref) {
		return ref
	}
	return ""
}

// AccountConfig 表示落盘在 config.json 中的单个微信账号配置（不含明文 token）。
type AccountConfig struct {
	BotID           string  `json:"botId"`
	AccountID       string  `json:"accountId"`
	TokenRef        string  `json:"tokenRef"`
	OwnerUserID     string  `json:"ownerUserId"`
	BaseURL         string  `json:"baseUrl"`
	CreatedAt       string  `json:"createdAt"`
	ConnectedAt     *string `json:"connectedAt"`
	DailyNewSession *bool   `json:"dailyNewSession,omitempty"`
}

// DailyNewSessionEnabled 返回是否开启每日新建对话（默认开启，仅显式 false 时关闭）。
func (c AccountConfig) DailyNewSessionEnabled() bool {
	return c.DailyNewSession == nil || *c.DailyNewSession
}

func (c AccountConfig) clone() AccountConfig {
	out := c
	if c.ConnectedAt != nil {
		v := *c.ConnectedAt
		out.ConnectedAt = &v
	}
	if c.DailyNewSession != nil {
		v := *c.DailyNewSession
		out.DailyNewSession = &v
	}
	return out
}

type configDocument struct {
	Version  int             `json:"version"`
	Accounts []AccountConfig `json:"accounts"`
}

func normalizeAccountValue(raw AccountConfig, onInvalid func(field, issue string) error) (*AccountConfig, error) {
	accountID := strings.TrimSpace(raw.AccountID)
	ownerUserID := strings.TrimSpace(raw.OwnerUserID)
	botID := safeBotID(raw.BotID)
	tokenRef := safeTokenRef(raw.TokenRef)
	if accountID == "" {
		return nil, onInvalid(".accountId", "invalid-string")
	}
	if ownerUserID == "" {
		return nil, onInvalid(".ownerUserId", "invalid-string")
	}
	if botID == "" {
		return nil, onInvalid(".botId", "invalid-identifier")
	}
	if tokenRef == "" {
		return nil, onInvalid(".tokenRef", "invalid-identifier")
	}
	derived, err := DeriveWeixinBotIdentity(accountID)
	if err != nil || derived.BotID != botID {
		return nil, onInvalid(".botId", "identity-mismatch")
	}
	if derived.TokenRef != tokenRef {
		return nil, onInvalid(".tokenRef", "identity-mismatch")
	}
	baseURL, err := api.NormalizeWeixinApiBaseURL(raw.BaseURL)
	if err != nil {
		issue := "invalid-api-url"
		if api.ErrorCode(err) == "untrusted-base-url" {
			issue = "untrusted-api-url"
		}
		return nil, onInvalid(".baseUrl", issue)
	}
	createdAt := strings.TrimSpace(raw.CreatedAt)
	if createdAt == "" {
		createdAt = nowISOString()
	}
	var connectedAt *string
	if raw.ConnectedAt != nil {
		if ca := strings.TrimSpace(*raw.ConnectedAt); ca != "" {
			connectedAt = &ca
		}
	}
	var dailyNewSession *bool
	if raw.DailyNewSession != nil && !*raw.DailyNewSession {
		f := false
		dailyNewSession = &f
	}
	return &AccountConfig{
		BotID:           botID,
		AccountID:       accountID,
		TokenRef:        tokenRef,
		OwnerUserID:     ownerUserID,
		BaseURL:         baseURL,
		CreatedAt:       createdAt,
		ConnectedAt:     connectedAt,
		DailyNewSession: dailyNewSession,
	}, nil
}

func parseAndNormalizeConfigDocument(data []byte) ([]AccountConfig, error) {
	invalid := func(field, issue string) error {
		return ConfigValidationError("dsh-weixin config contains invalid account data", field, issue)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		var probe any
		if err := json.Unmarshal(data, &probe); err != nil {
			return nil, err
		}
		return nil, invalid("$", "expected-object")
	}

	var top map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &top); err != nil {
		return nil, err
	}
	rawVersion, ok := top["version"]
	if !ok {
		return nil, invalid("version", "unsupported-version")
	}
	var version float64
	if err := json.Unmarshal(rawVersion, &version); err != nil || version != 1 {
		return nil, invalid("version", "unsupported-version")
	}

	rawAccounts, ok := top["accounts"]
	if !ok {
		return nil, invalid("accounts", "expected-array")
	}
	accountsTrimmed := bytes.TrimSpace(rawAccounts)
	if len(accountsTrimmed) == 0 || accountsTrimmed[0] != '[' {
		return nil, invalid("accounts", "expected-array")
	}

	var entries []json.RawMessage
	if err := json.Unmarshal(accountsTrimmed, &entries); err != nil {
		return nil, err
	}

	accounts := make([]AccountConfig, 0, len(entries))
	ids := make(map[string]struct{}, len(entries))
	accountIDs := make(map[string]struct{}, len(entries))
	refs := make(map[string]struct{}, len(entries))

	for idx, entryRaw := range entries {
		entryTrimmed := bytes.TrimSpace(entryRaw)
		prefix := fmt.Sprintf("accounts[%d]", idx)
		if len(entryTrimmed) == 0 || entryTrimmed[0] != '{' {
			return nil, invalid(prefix, "expected-object")
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(entryTrimmed, &obj); err != nil {
			return nil, err
		}
		stringField := func(name string) (string, bool) {
			rawField, exists := obj[name]
			if !exists {
				return "", false
			}
			var s string
			if err := json.Unmarshal(rawField, &s); err != nil {
				return "", false
			}
			return s, true
		}

		accountID, _ := stringField("accountId")
		ownerUserID, _ := stringField("ownerUserId")
		botID, _ := stringField("botId")
		tokenRef, _ := stringField("tokenRef")
		baseURL, _ := stringField("baseUrl")
		createdAt, _ := stringField("createdAt")

		var connectedAt *string
		if ca, ok := stringField("connectedAt"); ok && strings.TrimSpace(ca) != "" {
			v := strings.TrimSpace(ca)
			connectedAt = &v
		}
		var dailyNewSession *bool
		// 仅 JSON false 关闭每日新建会话，null 与字段缺省都沿用默认开启。
		if bytes.Equal(obj["dailyNewSession"], []byte("false")) {
			f := false
			dailyNewSession = &f
		}

		norm, err := normalizeAccountValue(AccountConfig{
			BotID:           botID,
			AccountID:       accountID,
			TokenRef:        tokenRef,
			OwnerUserID:     ownerUserID,
			BaseURL:         baseURL,
			CreatedAt:       createdAt,
			ConnectedAt:     connectedAt,
			DailyNewSession: dailyNewSession,
		}, func(field, issue string) error {
			return invalid(prefix+field, issue)
		})
		if err != nil {
			return nil, err
		}

		if _, dup := ids[norm.BotID]; dup {
			return nil, invalid(prefix+".botId", "duplicate-identity")
		}
		if _, dup := accountIDs[norm.AccountID]; dup {
			return nil, invalid(prefix+".accountId", "duplicate-identity")
		}
		if _, dup := refs[norm.TokenRef]; dup {
			return nil, invalid(prefix+".tokenRef", "duplicate-identity")
		}
		ids[norm.BotID] = struct{}{}
		accountIDs[norm.AccountID] = struct{}{}
		refs[norm.TokenRef] = struct{}{}
		accounts = append(accounts, *norm)
	}
	return accounts, nil
}

// ConfigStore 负责微信多账号配置文件（config.json）的校验、原子落盘与顺序更新。
type ConfigStore struct {
	path     string
	mu       sync.Mutex
	accounts []AccountConfig
	onRemove func(botID string) error
}

// NewConfigStore 创建指定路径的微信账号配置存储。
func NewConfigStore(path string) *ConfigStore {
	return &ConfigStore{
		path:     path,
		accounts: []AccountConfig{},
	}
}

// SetRemoveObserver 注册账号配置持久化移除后的观察回调（对齐 observeBotWorkspaceRemovals）。
func (s *ConfigStore) SetRemoveObserver(fn func(botID string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onRemove = fn
}

// Load 从磁盘读取并严格校验微信账号配置；文件不存在时初始化为空列表。
func (s *ConfigStore) Load() (*ConfigStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.accounts = []AccountConfig{}
			return s, nil
		}
		return nil, WithConfigResource(err, "account-config")
	}
	accounts, err := parseAndNormalizeConfigDocument(data)
	if err != nil {
		return nil, WithConfigResource(err, "account-config")
	}
	s.accounts = accounts
	return s, nil
}

// List 返回所有已配置微信账号的拷贝切片。
func (s *ConfigStore) List() []AccountConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]AccountConfig, len(s.accounts))
	for i, acc := range s.accounts {
		out[i] = acc.clone()
	}
	return out
}

// Get 按 botId 查找账号配置拷贝。
func (s *ConfigStore) Get(botID string) *AccountConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, acc := range s.accounts {
		if acc.BotID == botID {
			cp := acc.clone()
			return &cp
		}
	}
	return nil
}

// GetByAccountID 按微信原始 accountId 查找账号配置拷贝。
func (s *ConfigStore) GetByAccountID(accountID string) *AccountConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, acc := range s.accounts {
		if acc.AccountID == accountID {
			cp := acc.clone()
			return &cp
		}
	}
	return nil
}

// Save 校验并原子保存单个微信账号配置。
func (s *ConfigStore) Save(value AccountConfig) (AccountConfig, error) {
	norm, err := normalizeAccountValue(value, func(_, _ string) error {
		return errors.New("Refusing to persist incomplete dsh-weixin account data")
	})
	if err != nil || norm == nil {
		return AccountConfig{}, errors.New("Refusing to persist incomplete dsh-weixin account data")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	next := make([]AccountConfig, len(s.accounts))
	copy(next, s.accounts)
	replaced := false
	for i, acc := range next {
		if acc.AccountID == norm.AccountID && acc.BotID != norm.BotID {
			return AccountConfig{}, errors.New("Duplicate Weixin account identity")
		}
		if acc.TokenRef == norm.TokenRef && acc.BotID != norm.BotID {
			return AccountConfig{}, errors.New("Duplicate Weixin account identity")
		}
		if acc.BotID == norm.BotID {
			next[i] = *norm
			replaced = true
		}
	}
	if !replaced {
		next = append(next, *norm)
	}
	if err := writeAtomicJSON(s.path, configDocument{Version: 1, Accounts: next}); err != nil {
		return AccountConfig{}, err
	}
	s.accounts = next
	return norm.clone(), nil
}

// Remove 按 botId 移除单个微信账号配置，并在落盘成功后触发移除观察器。
func (s *ConfigStore) Remove(botID string) (*AccountConfig, error) {
	if safeBotID(botID) == "" {
		return nil, errors.New("Invalid Weixin bot id")
	}

	s.mu.Lock()
	idx := -1
	for i, acc := range s.accounts {
		if acc.BotID == botID {
			idx = i
			break
		}
	}
	if idx < 0 {
		if err := writeAtomicJSON(s.path, configDocument{Version: 1, Accounts: s.accounts}); err != nil {
			s.mu.Unlock()
			return nil, err
		}
		s.mu.Unlock()
		return nil, nil
	}
	removed := s.accounts[idx].clone()
	next := make([]AccountConfig, 0, len(s.accounts)-1)
	next = append(next, s.accounts[:idx]...)
	next = append(next, s.accounts[idx+1:]...)
	if err := writeAtomicJSON(s.path, configDocument{Version: 1, Accounts: next}); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	s.accounts = next
	observer := s.onRemove
	s.mu.Unlock()

	if observer != nil {
		if err := observer(botID); err != nil {
			return &removed, err
		}
	}
	return &removed, nil
}

// Clear 删除配置文件并清空内存中的账号列表。
func (s *ConfigStore) Clear() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.accounts = []AccountConfig{}
	return nil
}

// ==================== 账号级附加设置与工作区存储（workspaces.json） ====================

// ModelSelection 表示机器人默认模型与推理强度设置。
type ModelSelection struct {
	Provider        string `json:"provider"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort,omitempty"`
}

func (m *ModelSelection) Clone() *ModelSelection {
	if m == nil {
		return nil
	}
	cp := *m
	return &cp
}

func hasUnsafeIDRune(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return true
		}
	}
	return false
}

// NormalizeModelSelection 清洗模型选择；不合法或为空时返回 nil。
func NormalizeModelSelection(value *ModelSelection) *ModelSelection {
	if value == nil {
		return nil
	}
	provider := strings.TrimSpace(value.Provider)
	model := strings.TrimSpace(value.Model)
	if provider == "" || len(provider) > 256 || hasUnsafeIDRune(provider) {
		return nil
	}
	if model == "" || len(model) > 1024 || hasUnsafeIDRune(model) {
		return nil
	}
	var effort string
	if value.ReasoningEffort != "" {
		effort = strings.TrimSpace(value.ReasoningEffort)
		if effort == "" || len(effort) > 256 || hasUnsafeIDRune(effort) {
			return nil
		}
	}
	return &ModelSelection{
		Provider:        provider,
		Model:           model,
		ReasoningEffort: effort,
	}
}

// ValidateModelSelection 校验模型选择，传 nil 表示清空跟随宿主默认。
func ValidateModelSelection(value *ModelSelection) (*ModelSelection, error) {
	if value == nil {
		return nil, nil
	}
	norm := NormalizeModelSelection(value)
	if norm == nil {
		return nil, &CodedError{Code: "model-selection-invalid", Message: "模型无效。"}
	}
	return norm, nil
}

// NormalizeAgentPresetID 规范化 Agent Preset 标识。
func NormalizeAgentPresetID(value string) string {
	id := strings.TrimSpace(value)
	if id != "" && agentPresetIDPattern.MatchString(id) {
		return id
	}
	return ""
}

// ValidateAgentPresetID 校验 Agent Preset 标识（空串表示清空跟随宿主默认）。
func ValidateAgentPresetID(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	id := NormalizeAgentPresetID(value)
	if id == "" {
		return "", &CodedError{Code: "agent-preset-invalid", Message: "Agent Preset 无效。"}
	}
	return id, nil
}

// ValidateBotAlias 校验机器人展示别名（不含控制字符且不超过 80 字符）。
func ValidateBotAlias(value string) (string, error) {
	for _, r := range value {
		if r <= 0x1f || r == 0x7f {
			return "", errors.New("别名不能包含换行或控制字符，且最多 80 个字符。")
		}
	}
	trimmed := strings.TrimSpace(value)
	if len([]rune(trimmed)) > MaxBotAliasLength {
		return "", errors.New("别名不能包含换行或控制字符，且最多 80 个字符。")
	}
	return trimmed, nil
}

// NormalizeBusyMessageMode 规范化忙时消息处理模式（默认 queue）。
func NormalizeBusyMessageMode(value string) string {
	if value == BusyMessageModeSteer {
		return BusyMessageModeSteer
	}
	return BusyMessageModeQueue
}

// ValidateBusyMessageMode 校验忙时消息处理模式（仅允许 queue 或 steer）。
func ValidateBusyMessageMode(value string) (string, error) {
	if value != BusyMessageModeQueue && value != BusyMessageModeSteer {
		return "", errors.New("Message mode must be queue or steer")
	}
	return value, nil
}

// ContextEnhancementScope 描述私聊或群聊单侧的上下文增强配置。
type ContextEnhancementScope struct {
	Enabled  bool     `json:"enabled"`
	Fields   []string `json:"fields"`
	Guidance string   `json:"guidance"`
}

// ContextEnhancementConfig 描述机器人完整的上下文增强配置。
type ContextEnhancementConfig struct {
	Group  ContextEnhancementScope `json:"group"`
	Direct ContextEnhancementScope `json:"direct"`
}

// DefaultContextEnhancementConfig 返回与原版一致的默认上下文增强配置。
func DefaultContextEnhancementConfig() ContextEnhancementConfig {
	return ContextEnhancementConfig{
		Group: ContextEnhancementScope{
			Enabled:  false,
			Fields:   []string{"senderId"},
			Guidance: "",
		},
		Direct: ContextEnhancementScope{
			Enabled:  false,
			Fields:   []string{"senderId"},
			Guidance: "",
		},
	}
}

func (c ContextEnhancementConfig) Clone() ContextEnhancementConfig {
	return ContextEnhancementConfig{
		Group: ContextEnhancementScope{
			Enabled:  c.Group.Enabled,
			Fields:   append([]string(nil), c.Group.Fields...),
			Guidance: c.Group.Guidance,
		},
		Direct: ContextEnhancementScope{
			Enabled:  c.Direct.Enabled,
			Fields:   append([]string(nil), c.Direct.Fields...),
			Guidance: c.Direct.Guidance,
		},
	}
}

func validateContextEnhancementScope(scope ContextEnhancementScope) (ContextEnhancementScope, error) {
	if scope.Fields == nil {
		return ContextEnhancementScope{}, &CodedError{Code: "context-enhancement-invalid", Message: "请提交完整的上下文增强设置。"}
	}
	allowed := make(map[string]struct{}, len(ContextEnhancementFields))
	for _, f := range ContextEnhancementFields {
		allowed[f] = struct{}{}
	}
	selected := make(map[string]struct{}, len(scope.Fields))
	for _, f := range scope.Fields {
		if _, ok := allowed[f]; !ok {
			return ContextEnhancementScope{}, &CodedError{Code: "context-enhancement-invalid", Message: "来源字段只能选择已定义的字段。"}
		}
		selected[f] = struct{}{}
	}
	if len([]rune(scope.Guidance)) > ContextEnhancementGuidanceMaxLength {
		return ContextEnhancementScope{}, &CodedError{
			Code:    "context-enhancement-invalid",
			Message: fmt.Sprintf("增强提示词不得超过 %d 个字符。", ContextEnhancementGuidanceMaxLength),
		}
	}
	orderedFields := make([]string, 0, len(selected))
	for _, f := range ContextEnhancementFields {
		if _, ok := selected[f]; ok {
			orderedFields = append(orderedFields, f)
		}
	}
	guidance := ""
	if strings.TrimSpace(scope.Guidance) != "" {
		guidance = scope.Guidance
	}
	return ContextEnhancementScope{
		Enabled:  scope.Enabled,
		Fields:   orderedFields,
		Guidance: guidance,
	}, nil
}

// ValidateContextEnhancementConfig 校验完整的上下文增强设置。
func ValidateContextEnhancementConfig(cfg ContextEnhancementConfig) (ContextEnhancementConfig, error) {
	group, err := validateContextEnhancementScope(cfg.Group)
	if err != nil {
		return ContextEnhancementConfig{}, err
	}
	direct, err := validateContextEnhancementScope(cfg.Direct)
	if err != nil {
		return ContextEnhancementConfig{}, err
	}
	return ContextEnhancementConfig{Group: group, Direct: direct}, nil
}

// NormalizeContextEnhancementConfig 清洗上下文增强设置，损坏时回退至默认关闭状态。
func NormalizeContextEnhancementConfig(cfg *ContextEnhancementConfig) ContextEnhancementConfig {
	if cfg == nil {
		return DefaultContextEnhancementConfig()
	}
	valid, err := ValidateContextEnhancementConfig(*cfg)
	if err != nil {
		return DefaultContextEnhancementConfig()
	}
	return valid
}

// AccessPolicyUser 描述访问策略白名单或命令权限覆盖中的单个用户条目。
type AccessPolicyUser struct {
	ID                 string `json:"id"`
	CanExecuteCommands bool   `json:"canExecuteCommands"`
}

// AccessPolicyOpen 描述开放模式下的命令权限配置。
type AccessPolicyOpen struct {
	DefaultCanExecuteCommands  bool               `json:"defaultCanExecuteCommands"`
	CommandPermissionOverrides []AccessPolicyUser `json:"commandPermissionOverrides"`
}

// AccessPolicyAllowlist 描述白名单模式下的允许用户列表。
type AccessPolicyAllowlist struct {
	Users []AccessPolicyUser `json:"users"`
}

// AccessPolicyScope 描述私聊或群聊单侧的访问控制策略。
type AccessPolicyScope struct {
	Mode      string                `json:"mode"`
	Open      AccessPolicyOpen      `json:"open"`
	Allowlist AccessPolicyAllowlist `json:"allowlist"`
}

// AccessPolicy 描述机器人私聊与群聊完整访问策略。
type AccessPolicy struct {
	Direct AccessPolicyScope `json:"direct"`
	Group  AccessPolicyScope `json:"group"`
}

func (p *AccessPolicy) Clone() *AccessPolicy {
	if p == nil {
		return nil
	}
	cloneScope := func(s AccessPolicyScope) AccessPolicyScope {
		overrides := make([]AccessPolicyUser, len(s.Open.CommandPermissionOverrides))
		copy(overrides, s.Open.CommandPermissionOverrides)
		users := make([]AccessPolicyUser, len(s.Allowlist.Users))
		copy(users, s.Allowlist.Users)
		return AccessPolicyScope{
			Mode: s.Mode,
			Open: AccessPolicyOpen{
				DefaultCanExecuteCommands:  s.Open.DefaultCanExecuteCommands,
				CommandPermissionOverrides: overrides,
			},
			Allowlist: AccessPolicyAllowlist{Users: users},
		}
	}
	return &AccessPolicy{
		Direct: cloneScope(p.Direct),
		Group:  cloneScope(p.Group),
	}
}

func hasAccessControlRune(s string) bool {
	for _, r := range s {
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) || (r >= 0x202a && r <= 0x202e) || (r >= 0x2066 && r <= 0x2069) {
			return true
		}
	}
	return false
}

// NormalizeAccessPolicyUserID 校验并清理渠道用户标识。
func NormalizeAccessPolicyUserID(value string) (string, error) {
	id := strings.TrimSpace(value)
	if id == "" || len([]rune(id)) > AccessPolicyUserIDMaxLength || hasAccessControlRune(id) {
		return "", &CodedError{
			Code:    "access-policy-invalid",
			Message: fmt.Sprintf("用户标识不能为空、包含控制字符或超过 %d 个字符。", AccessPolicyUserIDMaxLength),
		}
	}
	return id, nil
}

func validateAccessPolicyUsers(users []AccessPolicyUser, listMsg, dupMsg string) ([]AccessPolicyUser, error) {
	if users == nil {
		return nil, &CodedError{Code: "access-policy-invalid", Message: listMsg}
	}
	seen := make(map[string]struct{}, len(users))
	out := make([]AccessPolicyUser, 0, len(users))
	for _, u := range users {
		id, err := NormalizeAccessPolicyUserID(u.ID)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[id]; dup {
			return nil, &CodedError{Code: "access-policy-invalid", Message: dupMsg}
		}
		seen[id] = struct{}{}
		out = append(out, AccessPolicyUser{
			ID:                 id,
			CanExecuteCommands: u.CanExecuteCommands,
		})
	}
	return out, nil
}

func validateAccessPolicyScope(scope AccessPolicyScope) (AccessPolicyScope, error) {
	if scope.Mode != AccessPolicyModeOpen && scope.Mode != AccessPolicyModeAllowlist {
		return AccessPolicyScope{}, &CodedError{Code: "access-policy-invalid", Message: "访问模式只能是 open 或 allowlist。"}
	}
	overrides, err := validateAccessPolicyUsers(
		scope.Open.CommandPermissionOverrides,
		"开放模式命令权限覆盖用户必须是数组。",
		"开放模式命令权限覆盖用户不能包含重复的用户标识。",
	)
	if err != nil {
		return AccessPolicyScope{}, err
	}
	allowUsers, err := validateAccessPolicyUsers(
		scope.Allowlist.Users,
		"白名单模式用户必须是数组。",
		"白名单模式用户不能包含重复的用户标识。",
	)
	if err != nil {
		return AccessPolicyScope{}, err
	}
	return AccessPolicyScope{
		Mode: scope.Mode,
		Open: AccessPolicyOpen{
			DefaultCanExecuteCommands:  scope.Open.DefaultCanExecuteCommands,
			CommandPermissionOverrides: overrides,
		},
		Allowlist: AccessPolicyAllowlist{Users: allowUsers},
	}, nil
}

// ValidateAccessPolicy 校验私聊与群聊完整访问策略。
func ValidateAccessPolicy(policy AccessPolicy) (AccessPolicy, error) {
	direct, err := validateAccessPolicyScope(policy.Direct)
	if err != nil {
		return AccessPolicy{}, err
	}
	group, err := validateAccessPolicyScope(policy.Group)
	if err != nil {
		return AccessPolicy{}, err
	}
	return AccessPolicy{Direct: direct, Group: group}, nil
}

// NormalizeAccessPolicy 清洗访问策略；损坏时返回 nil（闭合失败 fail-closed）。
func NormalizeAccessPolicy(policy *AccessPolicy) *AccessPolicy {
	if policy == nil {
		return nil
	}
	valid, err := ValidateAccessPolicy(*policy)
	if err != nil {
		return nil
	}
	return &valid
}

// InitialWeixinAccessPolicy 返回微信机器人初始默认访问策略（私聊与群聊均为 allowlist，宿主 owner 由特权发件人放行）。
func InitialWeixinAccessPolicy() AccessPolicy {
	emptyScope := func() AccessPolicyScope {
		return AccessPolicyScope{
			Mode: AccessPolicyModeAllowlist,
			Open: AccessPolicyOpen{
				DefaultCanExecuteCommands:  false,
				CommandPermissionOverrides: []AccessPolicyUser{},
			},
			Allowlist: AccessPolicyAllowlist{
				Users: []AccessPolicyUser{},
			},
		}
	}
	return AccessPolicy{
		Direct: emptyScope(),
		Group:  emptyScope(),
	}
}

// AccessDecision 表示入站访问控制判定结果。
type AccessDecision struct {
	Allowed bool
	Reason  string
}

// EvaluateAccessPolicy 按原版策略评估单个发件人的普通消息或命令访问权限（不含 owner 特权旁路）。
func EvaluateAccessPolicy(policy *AccessPolicy, conversationType string, senderID string, isCommand bool) AccessDecision {
	norm := NormalizeAccessPolicy(policy)
	if norm == nil {
		return AccessDecision{Allowed: false, Reason: "policy-unavailable"}
	}
	var scope AccessPolicyScope
	switch conversationType {
	case "direct":
		scope = norm.Direct
	case "group":
		scope = norm.Group
	default:
		return AccessDecision{Allowed: false, Reason: "invalid-context"}
	}
	candidate, err := NormalizeAccessPolicyUserID(senderID)
	if err != nil {
		return AccessDecision{Allowed: false, Reason: "sender-unavailable"}
	}
	users := scope.Allowlist.Users
	if scope.Mode == AccessPolicyModeOpen {
		users = scope.Open.CommandPermissionOverrides
	}
	var matched []AccessPolicyUser
	for _, u := range users {
		if u.ID == candidate {
			matched = append(matched, u)
		}
	}
	if scope.Mode == AccessPolicyModeAllowlist && len(matched) == 0 {
		return AccessDecision{Allowed: false, Reason: "sender-not-allowed"}
	}
	if isCommand {
		canExec := true
		if scope.Mode == AccessPolicyModeOpen {
			if len(matched) > 0 {
				for _, u := range matched {
					if !u.CanExecuteCommands {
						canExec = false
						break
					}
				}
			} else {
				canExec = scope.Open.DefaultCanExecuteCommands
			}
		} else {
			for _, u := range matched {
				if !u.CanExecuteCommands {
					canExec = false
					break
				}
			}
		}
		if !canExec {
			return AccessDecision{Allowed: false, Reason: "command-not-allowed"}
		}
	}
	return AccessDecision{Allowed: true, Reason: "allowed"}
}

// DeliveryTarget 描述机器人登记的主动消息投递目标。
type DeliveryTarget struct {
	TargetID string         `json:"targetId"`
	Name     string         `json:"name,omitempty"`
	Kind     string         `json:"kind"`
	Route    map[string]any `json:"route"`
}

// ValidateWorkspacePath 校验工作区路径必须为已存在的本机绝对目录路径。
func ValidateWorkspacePath(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", &CodedError{Code: "workspace-not-absolute", Message: "工作区必须是绝对路径。"}
	}
	resolved, err := filepath.Abs(trimmed)
	if err != nil {
		return "", &CodedError{Code: "workspace-not-absolute", Message: "工作区必须是绝对路径。", Cause: err}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", &CodedError{Code: "workspace-not-found", Message: "工作区路径不存在。", Cause: err}
	}
	if !info.IsDir() {
		return "", &CodedError{Code: "workspace-not-directory", Message: "工作区路径必须指向一个目录。"}
	}
	return resolved, nil
}

type workspaceDocument struct {
	Version                int                                 `json:"version"`
	Workspaces             map[string]string                   `json:"workspaces"`
	ConversationWorkspaces map[string]map[string]string        `json:"conversationWorkspaces,omitempty"`
	AgentPresets           map[string]string                   `json:"agentPresets,omitempty"`
	Models                 map[string]*ModelSelection          `json:"models,omitempty"`
	ContextEnhancement     map[string]ContextEnhancementConfig `json:"contextEnhancement,omitempty"`
	DeliveryTargets        map[string]map[string]storedTarget  `json:"deliveryTargets,omitempty"`
	AccessPolicies         map[string]*AccessPolicy            `json:"accessPolicies,omitempty"`
	Aliases                map[string]string                   `json:"aliases,omitempty"`
	BusyMessageModes       map[string]string                   `json:"busyMessageModes,omitempty"`
}

type storedTarget struct {
	Name  string         `json:"name,omitempty"`
	Kind  string         `json:"kind"`
	Route map[string]any `json:"route"`
}

// WorkspaceEnsureOptions 配置首次为机器人补齐工作区与访问策略默认值时的参数。
type WorkspaceEnsureOptions struct {
	DefaultAgentPreset  string
	InitialAccessPolicy *AccessPolicy
}

// WorkspaceStore 管理单渠道各机器人的工作区、模型、预设、别名、忙时模式、上下文增强与访问策略（workspaces.json）。
type WorkspaceStore struct {
	path             string
	defaultWorkspace string

	mu                     sync.Mutex
	version                int
	workspaces             map[string]string
	conversationWorkspaces map[string]map[string]string
	agentPresets           map[string]string
	models                 map[string]*ModelSelection
	contextEnhancement     map[string]ContextEnhancementConfig
	deliveryTargets        map[string]map[string]storedTarget
	accessPolicies         map[string]*AccessPolicy
	aliases                map[string]string
	busyMessageModes       map[string]string
	generations            map[string]int64
	nextGeneration         int64
	convGenerations        map[string]int64
	nextConvGeneration     int64
	incarnations           map[string]int64
	nextIncarnation        int64
}

// NewWorkspaceStore 创建工作区与账号策略存储。
func NewWorkspaceStore(path, defaultWorkspace string) *WorkspaceStore {
	defWS := strings.TrimSpace(defaultWorkspace)
	if defWS != "" {
		if abs, err := filepath.Abs(defWS); err == nil {
			defWS = abs
		}
	}
	s := &WorkspaceStore{
		path:             path,
		defaultWorkspace: defWS,
	}
	s.resetLocked()
	return s
}

func (s *WorkspaceStore) resetLocked() {
	s.version = 1
	s.workspaces = make(map[string]string)
	s.conversationWorkspaces = make(map[string]map[string]string)
	s.agentPresets = make(map[string]string)
	s.models = make(map[string]*ModelSelection)
	s.contextEnhancement = make(map[string]ContextEnhancementConfig)
	s.deliveryTargets = make(map[string]map[string]storedTarget)
	s.accessPolicies = make(map[string]*AccessPolicy)
	s.aliases = make(map[string]string)
	s.busyMessageModes = make(map[string]string)
	s.generations = make(map[string]int64)
	s.nextGeneration = 1
	s.convGenerations = make(map[string]int64)
	s.nextConvGeneration = 1
	s.incarnations = make(map[string]int64)
	s.nextIncarnation = 1
}

// Load 读取并校验 workspaces.json；文件不存在时保持默认空文档。
func (s *WorkspaceStore) Load() (*WorkspaceStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			s.resetLocked()
			return s, nil
		}
		return nil, WithConfigResource(err, "workspace-config")
	}

	invalid := func(field, issue string) error {
		return WithConfigResource(ConfigValidationError("dsh-im workspace config is invalid", field, issue), "workspace-config")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		var probe any
		if uErr := json.Unmarshal(data, &probe); uErr != nil {
			return nil, WithConfigResource(uErr, "workspace-config")
		}
		return nil, invalid("$", "expected-object")
	}
	var doc workspaceDocument
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, WithConfigResource(err, "workspace-config")
	}
	if doc.Version < 1 || doc.Version > 5 {
		return nil, invalid("version", "unsupported-version")
	}
	if doc.Workspaces == nil {
		return nil, invalid("workspaces", "expected-object")
	}
	if doc.Version == 1 && doc.DeliveryTargets != nil {
		return nil, invalid("deliveryTargets", "unexpected-field")
	}

	ws := make(map[string]string, len(doc.Workspaces))
	idx := 0
	for botID, w := range doc.Workspaces {
		if !genericBotIDPattern.MatchString(botID) {
			return nil, invalid(fmt.Sprintf("workspaces[%d].key", idx), "invalid-identifier")
		}
		if strings.TrimSpace(w) == "" || !filepath.IsAbs(w) {
			return nil, invalid(fmt.Sprintf("workspaces[%d].value", idx), "invalid-workspace-path")
		}
		abs, _ := filepath.Abs(w)
		ws[botID] = abs
		idx++
	}

	presets := make(map[string]string)
	idx = 0
	for botID, p := range doc.AgentPresets {
		if !genericBotIDPattern.MatchString(botID) {
			return nil, invalid(fmt.Sprintf("agentPresets[%d].key", idx), "invalid-identifier")
		}
		norm := NormalizeAgentPresetID(p)
		if norm == "" {
			return nil, invalid(fmt.Sprintf("agentPresets[%d].value", idx), "invalid-agent-preset")
		}
		presets[botID] = norm
		idx++
	}

	models := make(map[string]*ModelSelection)
	idx = 0
	for botID, m := range doc.Models {
		if !genericBotIDPattern.MatchString(botID) {
			return nil, invalid(fmt.Sprintf("models[%d].key", idx), "invalid-identifier")
		}
		norm := NormalizeModelSelection(m)
		if norm == nil {
			return nil, invalid(fmt.Sprintf("models[%d].value", idx), "invalid-model-selection")
		}
		models[botID] = norm
		idx++
	}

	targets := make(map[string]map[string]storedTarget)
	botIdx := 0
	for botID, botTargets := range doc.DeliveryTargets {
		if !genericBotIDPattern.MatchString(botID) {
			return nil, invalid(fmt.Sprintf("deliveryTargets[%d].key", botIdx), "invalid-delivery-target")
		}
		if botTargets == nil {
			return nil, invalid(fmt.Sprintf("deliveryTargets[%d].targets", botIdx), "invalid-delivery-target")
		}
		normTargets := make(map[string]storedTarget, len(botTargets))
		tIdx := 0
		for targetID, t := range botTargets {
			if !targetIDPattern.MatchString(targetID) || !targetKindPattern.MatchString(t.Kind) || t.Route == nil {
				return nil, invalid(fmt.Sprintf("deliveryTargets[%d].targets[%d]", botIdx, tIdx), "invalid-delivery-target")
			}
			if t.Name != "" && (strings.TrimSpace(t.Name) == "" || len([]rune(strings.TrimSpace(t.Name))) > 80) {
				return nil, invalid(fmt.Sprintf("deliveryTargets[%d].targets[%d]", botIdx, tIdx), "invalid-delivery-target")
			}
			normTargets[targetID] = storedTarget{
				Name:  strings.TrimSpace(t.Name),
				Kind:  t.Kind,
				Route: cloneMapAny(t.Route),
			}
			tIdx++
		}
		targets[botID] = normTargets
		botIdx++
	}

	s.resetLocked()
	s.version = doc.Version
	if len(doc.AccessPolicies) > 0 && s.version < 2 {
		s.version = 2
	}
	s.workspaces = ws
	s.agentPresets = presets
	s.models = models
	s.deliveryTargets = targets

	for botID, overrides := range doc.ConversationWorkspaces {
		if !genericBotIDPattern.MatchString(botID) {
			continue
		}
		norm := make(map[string]string)
		for convKey, p := range overrides {
			if convKey != "" && filepath.IsAbs(p) {
				if abs, err := filepath.Abs(p); err == nil {
					norm[convKey] = abs
				}
			}
		}
		if len(norm) > 0 {
			s.conversationWorkspaces[botID] = norm
		}
	}
	for botID, ce := range doc.ContextEnhancement {
		if genericBotIDPattern.MatchString(botID) {
			s.contextEnhancement[botID] = NormalizeContextEnhancementConfig(&ce)
		}
	}
	for botID, ap := range doc.AccessPolicies {
		if genericBotIDPattern.MatchString(botID) {
			s.accessPolicies[botID] = NormalizeAccessPolicy(ap)
		}
	}
	for botID, alias := range doc.Aliases {
		if genericBotIDPattern.MatchString(botID) {
			if valid, err := ValidateBotAlias(alias); err == nil && valid != "" {
				s.aliases[botID] = valid
			}
		}
	}
	for botID, mode := range doc.BusyMessageModes {
		if _, exists := s.workspaces[botID]; exists && mode == BusyMessageModeSteer {
			s.busyMessageModes[botID] = BusyMessageModeSteer
		}
	}
	for botID := range s.workspaces {
		s.generations[botID] = s.nextGeneration
		s.nextGeneration++
		s.incarnations[botID] = s.nextIncarnation
		s.nextIncarnation++
	}
	return s, nil
}

func (s *WorkspaceStore) persistLocked() error {
	version := s.version
	if (len(s.deliveryTargets) > 0 || len(s.accessPolicies) > 0) && version < 2 {
		version = 2
	}
	doc := workspaceDocument{
		Version:    version,
		Workspaces: s.workspaces,
	}
	if len(s.busyMessageModes) > 0 {
		doc.BusyMessageModes = s.busyMessageModes
	}
	if len(s.aliases) > 0 {
		doc.Aliases = s.aliases
	}
	if len(s.conversationWorkspaces) > 0 {
		doc.ConversationWorkspaces = s.conversationWorkspaces
	}
	if len(s.agentPresets) > 0 {
		doc.AgentPresets = s.agentPresets
	}
	if len(s.models) > 0 {
		doc.Models = s.models
	}
	if len(s.contextEnhancement) > 0 {
		doc.ContextEnhancement = s.contextEnhancement
	}
	if version >= 2 && len(s.deliveryTargets) > 0 {
		doc.DeliveryTargets = s.deliveryTargets
	}
	if version >= 2 && len(s.accessPolicies) > 0 {
		doc.AccessPolicies = s.accessPolicies
	}
	if err := writeAtomicJSON(s.path, doc); err != nil {
		return WeixinStageError("workspace-save-failed", err, "")
	}
	s.version = version
	return nil
}

// Has 判断指定 botID 是否已登记工作区记录。
func (s *WorkspaceStore) Has(botID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.workspaces[botID]
	return ok
}

// Ensure 确保机器人在 workspaces.json 中拥有默认工作区与初始访问策略。
func (s *WorkspaceStore) Ensure(botID string, opts WorkspaceEnsureOptions) error {
	if !genericBotIDPattern.MatchString(botID) {
		return errors.New("Invalid bot id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	if _, ok := s.workspaces[botID]; !ok {
		s.workspaces[botID] = s.defaultWorkspace
		s.generations[botID] = s.nextGeneration
		s.nextGeneration++
		s.incarnations[botID] = s.nextIncarnation
		s.nextIncarnation++
		changed = true
	}
	if opts.DefaultAgentPreset != "" {
		if _, ok := s.agentPresets[botID]; !ok {
			if preset := NormalizeAgentPresetID(opts.DefaultAgentPreset); preset != "" {
				s.agentPresets[botID] = preset
				changed = true
			}
		}
	}
	if _, hasPolicy := s.accessPolicies[botID]; !hasPolicy && opts.InitialAccessPolicy != nil {
		if norm := NormalizeAccessPolicy(opts.InitialAccessPolicy); norm != nil {
			s.accessPolicies[botID] = norm
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.persistLocked()
}

// Reconcile 清理已不在 config.json 中的孤立机器人工作区条目。
func (s *WorkspaceStore) Reconcile(configuredBotIDs []string) error {
	keep := make(map[string]struct{}, len(configuredBotIDs))
	for _, id := range configuredBotIDs {
		keep[id] = struct{}{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	changed := false
	for botID := range s.workspaces {
		if _, ok := keep[botID]; !ok {
			s.deleteBotMapsLocked(botID)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.persistLocked()
}

func (s *WorkspaceStore) deleteBotMapsLocked(botID string) {
	delete(s.workspaces, botID)
	delete(s.conversationWorkspaces, botID)
	delete(s.agentPresets, botID)
	delete(s.models, botID)
	delete(s.contextEnhancement, botID)
	delete(s.deliveryTargets, botID)
	delete(s.accessPolicies, botID)
	delete(s.aliases, botID)
	delete(s.busyMessageModes, botID)
	delete(s.generations, botID)
	delete(s.incarnations, botID)
	prefix := botID + "\x00"
	for k := range s.convGenerations {
		if strings.HasPrefix(k, prefix) {
			delete(s.convGenerations, k)
		}
	}
}

// RemoveBot 移除单个机器人的所有工作区、模型、预设、别名、策略与投递目标记录，不影响其他账号。
func (s *WorkspaceStore) RemoveBot(botID string) error {
	if !genericBotIDPattern.MatchString(botID) {
		return errors.New("Invalid bot id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.workspaces[botID]; !exists {
		return nil
	}
	s.deleteBotMapsLocked(botID)
	if err := s.persistLocked(); err != nil {
		return WeixinStageError("workspace-cleanup-failed", err, "")
	}
	return nil
}

// WorkspaceFor 返回机器人的默认工作区路径。
func (s *WorkspaceStore) WorkspaceFor(botID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ws, ok := s.workspaces[botID]; ok && ws != "" {
		return ws
	}
	return s.defaultWorkspace
}

// ConversationWorkspaceFor 返回指定会话的有效工作区（优先会话级覆盖，其次机器人默认工作区）。
func (s *WorkspaceStore) ConversationWorkspaceFor(botID, conversationKey string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if overrides := s.conversationWorkspaces[botID]; overrides != nil && conversationKey != "" {
		if ws := overrides[conversationKey]; ws != "" {
			return ws
		}
	}
	if ws, ok := s.workspaces[botID]; ok && ws != "" {
		return ws
	}
	return s.defaultWorkspace
}

// HasConversationWorkspaceOverride 判断会话是否设置了独立工作区覆盖。
func (s *WorkspaceStore) HasConversationWorkspaceOverride(botID, conversationKey string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conversationKey == "" {
		return false
	}
	overrides := s.conversationWorkspaces[botID]
	return overrides != nil && overrides[conversationKey] != ""
}

// SetWorkspace 校验并更新机器人默认工作区，同时清空会话级覆盖并推进 generation。
func (s *WorkspaceStore) SetWorkspace(botID, workspace string, clearSessions func() error) (string, error) {
	resolved, err := ValidateWorkspacePath(workspace)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if _, ok := s.workspaces[botID]; !ok {
		s.mu.Unlock()
		return "", &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	prevWS := s.workspaces[botID]
	prevConv := s.conversationWorkspaces[botID]
	s.workspaces[botID] = resolved
	delete(s.conversationWorkspaces, botID)
	s.generations[botID] = s.nextGeneration
	s.nextGeneration++
	if err := s.persistLocked(); err != nil {
		s.workspaces[botID] = prevWS
		if prevConv != nil {
			s.conversationWorkspaces[botID] = prevConv
		}
		s.mu.Unlock()
		return "", err
	}
	s.mu.Unlock()

	if clearSessions != nil {
		_ = clearSessions()
	}
	return resolved, nil
}

// SetConversationWorkspace 为单个会话设置独立工作区覆盖并推进会话级 generation。
func (s *WorkspaceStore) SetConversationWorkspace(botID, conversationKey, workspace string) (string, error) {
	if strings.TrimSpace(conversationKey) == "" {
		return "", errors.New("conversationKey is required")
	}
	resolved, err := ValidateWorkspacePath(workspace)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return "", &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	if s.conversationWorkspaces[botID] == nil {
		s.conversationWorkspaces[botID] = make(map[string]string)
	}
	s.conversationWorkspaces[botID][conversationKey] = resolved
	s.convGenerations[botID+"\x00"+conversationKey] = s.nextConvGeneration
	s.nextConvGeneration++
	if err := s.persistLocked(); err != nil {
		return "", err
	}
	return resolved, nil
}

// GenerationFor 返回机器人工作区代数，用于并发会话失效隔离。
func (s *WorkspaceStore) GenerationFor(botID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.generations[botID]
}

// ConversationGenerationFor 返回会话级工作区代数。
func (s *WorkspaceStore) ConversationGenerationFor(botID, conversationKey string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conversationKey == "" {
		return 0
	}
	return s.convGenerations[botID+"\x00"+conversationKey]
}

// IncarnationFor 返回机器人实例代数。
func (s *WorkspaceStore) IncarnationFor(botID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.incarnations[botID]
}

// AgentPresetFor 返回机器人配置的默认 Agent Preset（空串表示跟随宿主默认）。
func (s *WorkspaceStore) AgentPresetFor(botID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.agentPresets[botID]
}

// SetAgentPreset 更新机器人默认 Agent Preset。
func (s *WorkspaceStore) SetAgentPreset(botID, preset string) error {
	norm, err := ValidateAgentPresetID(preset)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	if norm == "" {
		delete(s.agentPresets, botID)
	} else {
		s.agentPresets[botID] = norm
	}
	return s.persistLocked()
}

// ModelFor 返回机器人配置的默认模型选择拷贝。
func (s *WorkspaceStore) ModelFor(botID string) *ModelSelection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.models[botID].Clone()
}

// SetModel 更新机器人默认模型选择（nil 表示清空跟随宿主默认）。
func (s *WorkspaceStore) SetModel(botID string, selection *ModelSelection) error {
	norm, err := ValidateModelSelection(selection)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	if norm == nil {
		delete(s.models, botID)
	} else {
		s.models[botID] = norm
	}
	return s.persistLocked()
}

// AliasFor 返回机器人自定义别名。
func (s *WorkspaceStore) AliasFor(botID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return ""
	}
	return s.aliases[botID]
}

// SetAlias 更新机器人展示别名（空串清除别名）。
func (s *WorkspaceStore) SetAlias(botID, alias string) (string, error) {
	norm, err := ValidateBotAlias(alias)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return "", &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	if norm == "" {
		delete(s.aliases, botID)
	} else {
		s.aliases[botID] = norm
	}
	return norm, s.persistLocked()
}

// BusyMessageModeFor 返回机器人忙时消息处理模式（queue 或 steer）。
func (s *WorkspaceStore) BusyMessageModeFor(botID string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return BusyMessageModeQueue
	}
	return NormalizeBusyMessageMode(s.busyMessageModes[botID])
}

// SetBusyMessageMode 更新机器人忙时消息处理模式。
func (s *WorkspaceStore) SetBusyMessageMode(botID, mode string) (string, error) {
	norm, err := ValidateBusyMessageMode(mode)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return "", &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	if norm == BusyMessageModeSteer {
		s.busyMessageModes[botID] = BusyMessageModeSteer
	} else {
		delete(s.busyMessageModes, botID)
	}
	return norm, s.persistLocked()
}

// ContextEnhancementFor 返回机器人上下文增强配置拷贝。
func (s *WorkspaceStore) ContextEnhancementFor(botID string) ContextEnhancementConfig {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return DefaultContextEnhancementConfig()
	}
	if cfg, ok := s.contextEnhancement[botID]; ok {
		return cfg.Clone()
	}
	return DefaultContextEnhancementConfig()
}

// SetContextEnhancement 更新机器人上下文增强配置。
func (s *WorkspaceStore) SetContextEnhancement(botID string, cfg ContextEnhancementConfig) (ContextEnhancementConfig, error) {
	norm, err := ValidateContextEnhancementConfig(cfg)
	if err != nil {
		return ContextEnhancementConfig{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return ContextEnhancementConfig{}, &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	s.contextEnhancement[botID] = norm
	return norm.Clone(), s.persistLocked()
}

// AccessPolicyFor 返回机器人访问策略拷贝（缺失或损坏时返回 nil）。
func (s *WorkspaceStore) AccessPolicyFor(botID string) *AccessPolicy {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return nil
	}
	return s.accessPolicies[botID].Clone()
}

// SetAccessPolicy 更新机器人访问策略。
func (s *WorkspaceStore) SetAccessPolicy(botID string, policy AccessPolicy) (AccessPolicy, error) {
	norm, err := ValidateAccessPolicy(policy)
	if err != nil {
		return AccessPolicy{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return AccessPolicy{}, &CodedError{Code: "workspace-bot-not-found", Message: "找不到要修改的机器人。"}
	}
	s.accessPolicies[botID] = &norm
	return *norm.Clone(), s.persistLocked()
}

// ListDeliveryTargets 列出机器人已保存的所有主动投递目标。
func (s *WorkspaceStore) ListDeliveryTargets(botID string) ([]DeliveryTarget, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.workspaces[botID]; !ok {
		return nil, &CodedError{Code: "unknown-bot", Message: "Unknown bot"}
	}
	entries := s.deliveryTargets[botID]
	out := make([]DeliveryTarget, 0, len(entries))
	for targetID, t := range entries {
		out = append(out, DeliveryTarget{
			TargetID: targetID,
			Name:     t.Name,
			Kind:     t.Kind,
			Route:    cloneMapAny(t.Route),
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].TargetID < out[j].TargetID
	})
	return out, nil
}

func cloneMapAny(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func nowISOString() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
}

func writeAtomicJSON(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
