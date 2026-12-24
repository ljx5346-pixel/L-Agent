package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// 会话模型来源取值，对应 sessions.model_source。
const (
	ModelSourceAggregate = "aggregate"
	ModelSourceProvider  = "provider"
	ModelSourceOfficial  = "official"
	ModelSourceTier      = "tier"
)

// 官方端点预置模板标识，对应 official_endpoints.preset。
const (
	EndpointPresetDeepSeek  = "deepseek"
	EndpointPresetOpenAI    = "openai"
	EndpointPresetAnthropic = "anthropic"
)

// 官方 API 端点协议取值，与 llm.Protocol* 一致。
const (
	EndpointProtocolOpenAI    = "openai"
	EndpointProtocolAnthropic = "anthropic"
)

// OfficialEndpointModel 是官方端点模型清单的一项。
type OfficialEndpointModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ContextWindow int    `json:"context_window"`
	// Reasoning 是该模型默认推理强度，取 low、medium、high 或 max。
	Reasoning string `json:"reasoning"`
}

// OfficialEndpoint 是 official_endpoints 的一行：可视化配置的官方 API 或自定义端点。
type OfficialEndpoint struct {
	ID       string
	Name     string
	Preset   string
	Protocol string
	BaseURL  string
	// CredentialRef 是 DPAPI 凭据文件引用名；API Key 明文不入库。
	CredentialRef    string
	Enabled          bool
	Models           []OfficialEndpointModel
	DefaultReasoning string
	SupportsBalance  bool
	CreatedAt        int64
	UpdatedAt        int64
}

// OfficialEndpointRepo 管理 official_endpoints 表。记录不存在时返回包装 ErrNotFound 的错误。
type OfficialEndpointRepo interface {
	// List 按创建时间、id 升序返回全部官方端点。
	List(ctx context.Context) ([]OfficialEndpoint, error)
	Get(ctx context.Context, id string) (OfficialEndpoint, error)
	// Save 按 ID 写入或覆盖端点；CreatedAt 为零时取当前时间。
	Save(ctx context.Context, ep OfficialEndpoint) (OfficialEndpoint, error)
	Delete(ctx context.Context, id string) error
}

// NewOfficialEndpointRepo 基于已迁移的 DB 创建官方端点仓库。
func NewOfficialEndpointRepo(db *DB) OfficialEndpointRepo {
	return &officialEndpointRepo{db: db.sql}
}

type officialEndpointRepo struct {
	db *sql.DB
}

const officialEndpointColumns = `id, name, preset, protocol, base_url, credential_ref, enabled,
	models_json, default_reasoning, supports_balance, created_at, updated_at`

// OfficialEndpointTemplates 返回内置只读的官方端点模板清单（不自动启用、不落库），
// 供前端「一键添加」使用；返回新副本。
func OfficialEndpointTemplates() []OfficialEndpoint {
	return []OfficialEndpoint{
		{
			ID:       "deepseek-official",
			Name:     "DeepSeek 官方 API",
			Preset:   EndpointPresetDeepSeek,
			Protocol: EndpointProtocolOpenAI,
			BaseURL:  "https://api.deepseek.com/v1",
			Enabled:  true,
			Models: []OfficialEndpointModel{
				{ID: "deepseek-chat", Name: "DeepSeek Chat", ContextWindow: 128000, Reasoning: "high"},
				{ID: "deepseek-reasoner", Name: "DeepSeek Reasoner", ContextWindow: 128000, Reasoning: "high"},
			},
			DefaultReasoning: "high",
			SupportsBalance:  true,
		},
		{
			ID:       "openai-official",
			Name:     "OpenAI 官方 API",
			Preset:   EndpointPresetOpenAI,
			Protocol: EndpointProtocolOpenAI,
			BaseURL:  "https://api.openai.com/v1",
			Enabled:  true,
			Models: []OfficialEndpointModel{
				{ID: "gpt-4o", Name: "GPT-4o", ContextWindow: 128000, Reasoning: "medium"},
			},
			DefaultReasoning: "medium",
			SupportsBalance:  false,
		},
		{
			ID:       "anthropic-official",
			Name:     "Anthropic 官方 API",
			Preset:   EndpointPresetAnthropic,
			Protocol: EndpointProtocolAnthropic,
			BaseURL:  "https://api.anthropic.com",
			Enabled:  true,
			Models: []OfficialEndpointModel{
				{ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", ContextWindow: 200000, Reasoning: "high"},
			},
			DefaultReasoning: "high",
			SupportsBalance:  false,
		},
	}
}

func (r *officialEndpointRepo) List(ctx context.Context) ([]OfficialEndpoint, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+officialEndpointColumns+` FROM official_endpoints ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("查询 official_endpoints: %w", err)
	}
	defer rows.Close()
	var list []OfficialEndpoint
	for rows.Next() {
		ep, err := scanOfficialEndpoint(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, ep)
	}
	return list, rows.Err()
}

func (r *officialEndpointRepo) Get(ctx context.Context, id string) (OfficialEndpoint, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+officialEndpointColumns+` FROM official_endpoints WHERE id = ?`, id)
	ep, err := scanOfficialEndpoint(row)
	if errors.Is(err, sql.ErrNoRows) {
		return OfficialEndpoint{}, fmt.Errorf("%w: 官方端点 %s", ErrNotFound, id)
	}
	return ep, err
}

// Save 写入或覆盖官方端点。协议只接受 openai 或 anthropic，BaseURL 不能为空。
func (r *officialEndpointRepo) Save(ctx context.Context, ep OfficialEndpoint) (OfficialEndpoint, error) {
	if ep.ID == "" {
		return OfficialEndpoint{}, fmt.Errorf("%w: 官方端点 id 不能为空", ErrInvalidConfig)
	}
	if ep.BaseURL == "" {
		return OfficialEndpoint{}, fmt.Errorf("%w: 官方端点 base_url 不能为空", ErrInvalidConfig)
	}
	switch ep.Protocol {
	case EndpointProtocolOpenAI, EndpointProtocolAnthropic:
	default:
		return OfficialEndpoint{}, fmt.Errorf("%w: 官方端点 protocol 只接受 openai 或 anthropic，实际为 %q", ErrInvalidConfig, ep.Protocol)
	}
	if ep.CreatedAt == 0 {
		ep.CreatedAt = time.Now().UnixMilli()
	}
	ep.UpdatedAt = time.Now().UnixMilli()
	models := ep.Models
	if models == nil {
		models = []OfficialEndpointModel{}
	}
	raw, err := json.Marshal(models)
	if err != nil {
		return OfficialEndpoint{}, fmt.Errorf("%w: 编码模型清单: %v", ErrInvalidConfig, err)
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO official_endpoints (`+officialEndpointColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET name = excluded.name, preset = excluded.preset,
			protocol = excluded.protocol, base_url = excluded.base_url,
			credential_ref = excluded.credential_ref, enabled = excluded.enabled,
			models_json = excluded.models_json, default_reasoning = excluded.default_reasoning,
			supports_balance = excluded.supports_balance, updated_at = excluded.updated_at`,
		ep.ID, ep.Name, ep.Preset, ep.Protocol, ep.BaseURL, ep.CredentialRef, boolInt(ep.Enabled),
		string(raw), ep.DefaultReasoning, boolInt(ep.SupportsBalance), ep.CreatedAt, ep.UpdatedAt)
	if err != nil {
		return OfficialEndpoint{}, fmt.Errorf("写入 official_endpoints %s: %w", ep.ID, err)
	}
	return r.Get(ctx, ep.ID)
}

func (r *officialEndpointRepo) Delete(ctx context.Context, id string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM official_endpoints WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除 official_endpoints %s: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除 official_endpoints %s: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 官方端点 %s", ErrNotFound, id)
	}
	return nil
}

func scanOfficialEndpoint(s rowScanner) (OfficialEndpoint, error) {
	var (
		out     OfficialEndpoint
		enabled int
		balance int
		raw     string
	)
	err := s.Scan(&out.ID, &out.Name, &out.Preset, &out.Protocol, &out.BaseURL, &out.CredentialRef,
		&enabled, &raw, &out.DefaultReasoning, &balance, &out.CreatedAt, &out.UpdatedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return OfficialEndpoint{}, err
		}
		return OfficialEndpoint{}, fmt.Errorf("读取 official_endpoints 行: %w", err)
	}
	out.Enabled = enabled != 0
	out.SupportsBalance = balance != 0
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &out.Models); err != nil {
			return OfficialEndpoint{}, fmt.Errorf("解析 official_endpoints %s 的 models_json: %w", out.ID, err)
		}
	}
	if out.Models == nil {
		out.Models = []OfficialEndpointModel{}
	}
	return out, nil
}
