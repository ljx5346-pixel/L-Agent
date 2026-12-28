package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// SelectionPolicy 的 ConfigJSON 对应 api.SelectionPolicyConfig，包含版本号与 Unix 毫秒更新时间。
// 存储层保留完整规则，避免新增任务类别或反馈参数在旧客户端读写时被截断。
type SelectionPolicy struct {
	Version    int
	ConfigJSON json.RawMessage
	UpdatedAt  int64
}

// SelectionProfileKey 的空账号表示渠道默认值，两者都为空表示档位默认值。
type SelectionProfileKey struct {
	TemplateName string
	TierName     string
	Provider     string
	AccountID    string
}

// SelectionMetric 的 Version 是基准版本，与模型版本独立。Value 为 nil 表示缺分，零分有效。
type SelectionMetric struct {
	Value      *float64 `json:"value,omitempty"`
	Version    string   `json:"version,omitempty"`
	Source     string   `json:"source,omitempty"`
	SourceNote string   `json:"sourceNote,omitempty"`
}

type SelectionProfileDetails struct {
	Coord       string `json:"coord,omitempty"`
	Readiness   string `json:"readiness,omitempty"`
	ModelFamily string `json:"modelFamily,omitempty"`
	ModelID     string `json:"modelId,omitempty"`
	Version     string `json:"version,omitempty"`
	Reasoning   string `json:"reasoning,omitempty"`
	// nil 沿用上级能力，空数组表示显式清空。
	Capabilities []string                   `json:"capabilities"`
	MetricScores map[string]SelectionMetric `json:"metricScores,omitempty"`
}

// SelectionCostProfile 的 PolicyVersion 是该行首次生效的版本。RelativeCost 为 nil 表示未知。
type SelectionCostProfile struct {
	SelectionProfileKey
	SelectionProfileDetails
	PolicyVersion int
	RelativeCost  *float64
	CostSource    string
	// LegacyPrice 只记录首次映射的原值，不随旧管理工具改价。
	LegacyPrice *int
}

// SelectionPolicyRepo 的写入入口供已鉴权的用户配置调用，不注入普通管理会话。
type SelectionPolicyRepo struct {
	db *sql.DB
}

func NewSelectionPolicyRepo(db *DB) *SelectionPolicyRepo {
	return &SelectionPolicyRepo{db: db.sql}
}

func (d *DB) SelectionPolicies() *SelectionPolicyRepo { return NewSelectionPolicyRepo(d) }

// 版本号和时间由数据库生成，不能信任客户端回传的旧快照标识。
const selectionPolicyColumns = `version, json_set(config_json, '$.version', version, '$.updatedAt', updated_at), updated_at`

func scanSelectionPolicy(row rowScanner) (SelectionPolicy, error) {
	var p SelectionPolicy
	var raw string
	if err := row.Scan(&p.Version, &raw, &p.UpdatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return p, fmt.Errorf("%w: 选型策略", ErrNotFound)
		}
		return p, fmt.Errorf("读取选型策略: %w", err)
	}
	p.ConfigJSON = json.RawMessage(raw)
	return p, nil
}

// GetPolicy 的版本 0 表示最新已提交配置。禁用状态也要返回，不能回退到旧版启用规则。
func (r *SelectionPolicyRepo) GetPolicy(ctx context.Context, version int) (SelectionPolicy, error) {
	return scanSelectionPolicy(r.db.QueryRowContext(ctx, `SELECT `+selectionPolicyColumns+`
		FROM selection_policy_versions WHERE version = ? OR ? = 0 ORDER BY version DESC LIMIT 1`, version, version))
}

func (r *SelectionPolicyRepo) ListPolicies(ctx context.Context) ([]SelectionPolicy, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT `+selectionPolicyColumns+` FROM selection_policy_versions ORDER BY version DESC`)
	if err != nil {
		return nil, fmt.Errorf("查询策略版本: %w", err)
	}
	defer rows.Close()
	var list []SelectionPolicy
	for rows.Next() {
		p, err := scanSelectionPolicy(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// SavePolicy 接受完整的用户规则。单条 INSERT 分配版本，避免并发保存覆盖历史记录。
func (r *SelectionPolicyRepo) SavePolicy(ctx context.Context, config json.RawMessage) (SelectionPolicy, error) {
	var rule struct {
		BaselineTotal   float64                    `json:"baselineTotal"`
		Weights         map[string]float64         `json:"weights"`
		DefaultCategory map[string]json.RawMessage `json:"defaultCategory"`
		Feedback        map[string]json.RawMessage `json:"feedback"`
		Retry           map[string]json.RawMessage `json:"retry"`
	}
	if err := json.Unmarshal(config, &rule); err != nil || rule.BaselineTotal <= 0 || rule.Weights == nil ||
		rule.DefaultCategory == nil || rule.Feedback == nil || rule.Retry == nil {
		return SelectionPolicy{}, fmt.Errorf("%w: 选型策略须包含正基准总量、权重、默认类别、反馈与返工规则", ErrInvalidConfig)
	}
	return scanSelectionPolicy(r.db.QueryRowContext(ctx, `INSERT INTO selection_policy_versions(config_json, updated_at)
		VALUES (json_remove(?, '$.version', '$.policyHash', '$.updatedAt'), ?) RETURNING `+selectionPolicyColumns,
		string(config), time.Now().UnixMilli()))
}

const profileColumns = `template_name, tier_name, provider, account_id, policy_version,
	relative_cost, cost_source, legacy_price, details_json`

// 先定位每个键在指定版本的最后一次写入，再排除删除标记，否则已删除的档位会在回放时复活。
const profilesAtVersion = `SELECT ` + profileColumns + ` FROM selection_cost_profiles AS p
	WHERE deleted = 0 AND policy_version = (
		SELECT max(h.policy_version) FROM selection_cost_profiles AS h
		WHERE h.template_name = p.template_name AND h.tier_name = p.tier_name
		AND h.provider = p.provider AND h.account_id = p.account_id AND h.policy_version <= ?
	)`

func scanSelectionProfile(row rowScanner) (SelectionCostProfile, error) {
	var p SelectionCostProfile
	var raw string
	if err := row.Scan(&p.TemplateName, &p.TierName, &p.Provider, &p.AccountID, &p.PolicyVersion,
		&p.RelativeCost, &p.CostSource, &p.LegacyPrice, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return p, ErrNotFound
		}
		return p, fmt.Errorf("读取档位配置: %w", err)
	}
	if err := json.Unmarshal([]byte(raw), &p.SelectionProfileDetails); err != nil {
		return p, fmt.Errorf("解析档位配置: %w", err)
	}
	return p, nil
}

// ListCostProfiles 使用 GetPolicy 返回的版本号，保证分两次读取时仍得到同一批配置。
func (r *SelectionPolicyRepo) ListCostProfiles(ctx context.Context, version int) ([]SelectionCostProfile, error) {
	return r.costProfiles(ctx, version, "")
}

func (r *SelectionPolicyRepo) costProfiles(ctx context.Context, version int, filter string, args ...any) ([]SelectionCostProfile, error) {
	if version == 0 {
		version = math.MaxInt
	}
	// 空键先于具体渠道和账号返回。按同一历史版本继承资料，避免只改成本就冻结当时的评分和就绪状态。
	rows, err := r.db.QueryContext(ctx, profilesAtVersion+filter+` ORDER BY template_name, tier_name, provider, account_id`,
		append([]any{version}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("查询档位配置: %w", err)
	}
	defer rows.Close()
	var list []SelectionCostProfile
	defaults := make(map[SelectionProfileKey]SelectionCostProfile)
	for rows.Next() {
		p, err := scanSelectionProfile(rows)
		if err != nil {
			return nil, err
		}
		parent := p.SelectionProfileKey
		parent.AccountID = ""
		base, ok := defaults[parent]
		if !ok {
			parent.Provider = ""
			base = defaults[parent]
		}
		p.inherit(base.SelectionProfileDetails)
		if p.AccountID == "" {
			defaults[p.SelectionProfileKey] = p
		}
		list = append(list, p)
	}
	return list, rows.Err()
}

// ResolveCostProfile 优先使用账号配置，其次为同渠道默认值，最后为档位默认值。
func (r *SelectionPolicyRepo) ResolveCostProfile(ctx context.Context, key SelectionProfileKey, version int) (SelectionCostProfile, error) {
	list, err := r.costProfiles(ctx, version, `
		AND template_name = ? AND tier_name = ?
		AND ((provider = ? AND account_id IN (?, '')) OR (provider = '' AND account_id = ''))`,
		key.TemplateName, key.TierName, key.Provider, key.AccountID)
	if err != nil {
		return SelectionCostProfile{}, err
	}
	if len(list) == 0 {
		return SelectionCostProfile{}, ErrNotFound
	}
	return list[len(list)-1], nil
}

func (d *SelectionProfileDetails) inherit(base SelectionProfileDetails) {
	d.Coord = cmp.Or(d.Coord, base.Coord)
	d.Readiness = cmp.Or(d.Readiness, base.Readiness)
	d.ModelFamily = cmp.Or(d.ModelFamily, base.ModelFamily)
	d.ModelID = cmp.Or(d.ModelID, base.ModelID)
	d.Version = cmp.Or(d.Version, base.Version)
	d.Reasoning = cmp.Or(d.Reasoning, base.Reasoning)
	if d.Capabilities == nil {
		d.Capabilities = base.Capabilities
	}
	if d.MetricScores == nil {
		d.MetricScores = base.MetricScores
	}
}

func nextProfileVersion(ctx context.Context, tx *sql.Tx) (int, error) {
	var version int
	err := tx.QueryRowContext(ctx, `INSERT INTO selection_policy_versions(config_json, updated_at)
		SELECT config_json, ? FROM selection_policy_versions ORDER BY version DESC LIMIT 1 RETURNING version`,
		time.Now().UnixMilli()).Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("创建档位配置版本: %w", err)
	}
	return version, nil
}

func currentProfile(ctx context.Context, tx *sql.Tx, key SelectionProfileKey) (SelectionCostProfile, error) {
	p, err := scanSelectionProfile(tx.QueryRowContext(ctx, profilesAtVersion+`
		AND template_name = ? AND tier_name = ? AND provider = ? AND account_id = ?`,
		math.MaxInt, key.TemplateName, key.TierName, key.Provider, key.AccountID))
	if errors.Is(err, ErrNotFound) {
		return SelectionCostProfile{SelectionProfileKey: key}, nil
	}
	return p, err
}

// applyScore 只在首次接收旧格式档位时映射价格。后续整数改价不影响用户配置的小数成本。
func (p *SelectionCostProfile) applyScore(score ExecutorScore) {
	input := score.Profile
	if p.PolicyVersion == 0 && score.Price > 0 {
		cost := float64(score.Price)
		p.RelativeCost, p.CostSource, p.LegacyPrice = &cost, "legacy_price", &score.Price
	}
	if input.RelativeCost != nil {
		p.RelativeCost, p.CostSource = input.RelativeCost, input.CostSource
	}
	details := input.SelectionProfileDetails
	details.MetricScores = p.MetricScores
	details.inherit(p.SelectionProfileDetails)
	p.SelectionProfileDetails = details
	p.Coord, p.Readiness = score.Coord, score.Readiness
	if p.MetricScores == nil {
		p.MetricScores = make(map[string]SelectionMetric)
	}
	var intelligence *float64
	if score.IntelligenceIndex != 0 {
		intelligence = &score.IntelligenceIndex
	}
	for name, value := range map[string]*float64{
		"intelligence_index": intelligence, "swe_atlas_qna": score.SWEAtlasQnA,
		"terminal_bench": score.TerminalBench, "frontier_code": score.FrontierCode,
	} {
		metric := p.MetricScores[name]
		if metric.Source == "" || (metric.Value == nil) != (value == nil) ||
			(value != nil && metric.Value != nil && *metric.Value != *value) {
			metric.Source, metric.SourceNote = score.ScoreSource, score.ScoreSourceNote
		}
		metric.Value = value
		if m, ok := input.MetricScores[name]; ok {
			if m.Version != "" {
				metric.Version = m.Version
			}
			if m.Source != "" {
				metric.Source, metric.SourceNote = m.Source, m.SourceNote
			}
		}
		p.MetricScores[name] = metric
	}
}

func insertCostProfile(ctx context.Context, tx *sql.Tx, p SelectionCostProfile) (SelectionCostProfile, error) {
	if strings.TrimSpace(p.TemplateName) == "" || strings.TrimSpace(p.TierName) == "" {
		return p, fmt.Errorf("%w: 档位配置缺少模板名或档位名", ErrInvalidConfig)
	}
	if p.RelativeCost == nil {
		p.CostSource = "unknown"
	} else if *p.RelativeCost <= 0 || math.IsNaN(*p.RelativeCost) || math.IsInf(*p.RelativeCost, 0) {
		return p, fmt.Errorf("%w: 相对成本必须为有限正数", ErrInvalidConfig)
	} else if p.CostSource == "" || p.CostSource == "unknown" ||
		(p.CostSource == "legacy_price" && (p.LegacyPrice == nil || *p.RelativeCost != float64(*p.LegacyPrice))) {
		p.CostSource = ScoreSourceUserGiven
	}
	raw, err := json.Marshal(p.SelectionProfileDetails)
	if err != nil {
		return p, fmt.Errorf("%w: 档位配置无法编码: %v", ErrInvalidConfig, err)
	}
	p.PolicyVersion, err = nextProfileVersion(ctx, tx)
	if err != nil {
		return p, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO selection_cost_profiles (`+profileColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		p.TemplateName, p.TierName, p.Provider, p.AccountID, p.PolicyVersion, p.RelativeCost, p.CostSource, p.LegacyPrice, string(raw))
	if err != nil {
		return p, fmt.Errorf("保存档位配置: %w", err)
	}
	return p, nil
}

// SaveCostProfile 保存完整档位或渠道账号覆盖，成本留空表示显式未知。
func (r *SelectionPolicyRepo) SaveCostProfile(ctx context.Context, p SelectionCostProfile) (SelectionCostProfile, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	current, err := currentProfile(ctx, tx, p.SelectionProfileKey)
	if err != nil {
		return p, err
	}
	p.LegacyPrice = current.LegacyPrice
	p.inherit(current.SelectionProfileDetails)
	p, err = insertCostProfile(ctx, tx, p)
	if err != nil {
		return p, err
	}
	return p, tx.Commit()
}
