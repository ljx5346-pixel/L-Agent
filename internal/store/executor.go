package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// 下发器宿主类别，对应 executor_templates.host_kind。
const (
	// ExecutorHostExternalCLI 是外部 CLI 执行器，命令与参数取自模板本身。
	ExecutorHostExternalCLI = "external_cli"
	// ExecutorHostSelf 是 MyAgent 自身的内部档位，命令不由模板决定。
	ExecutorHostSelf = "self"
)

// 评分来源类型，对应 executor_scores.score_source。
const (
	// ScoreSourceMeasured 是榜单实测分。
	ScoreSourceMeasured = "measured"
	// ScoreSourceUserGiven 是用户口头给定、未经榜单核对的分。
	ScoreSourceUserGiven = "user_given"
	// ScoreSourceFolded 是按既定折算公式推导出的分，待实测分公布后替换。
	ScoreSourceFolded = "folded"
)

// 档位就绪状态，对应 executor_scores.readiness，取值语义与 executor-dispatch.md 表格一致。
const (
	// ScoreReadinessReady 表示当前可用，可参与选型。
	ScoreReadinessReady = "ready"
	// ScoreReadinessDisabled 表示禁用，当前不可用。
	ScoreReadinessDisabled = "disabled"
	// ScoreReadinessStopped 表示停用，当前不可用。
	ScoreReadinessStopped = "stopped"
)

// ExecutorTemplate 是 executor_templates 的一行：一套外部 CLI 执行器模板或 self 内部档位宿主。
// 字段含义与 ExecutorTemplateConfig 一一对应，区别是 Args、StdinArgs、Env 以 JSON 列落库。
type ExecutorTemplate struct {
	Name string
	// HostKind 取 ExecutorHostExternalCLI 或 ExecutorHostSelf。
	HostKind       string
	Command        string
	Args           []string
	StdinArgs      []string
	PromptMode     string
	Env            map[string]string
	WSL            bool
	WSLProxyScript string
	LogFormat      string
	ResultMode     string
	RequireSchema  bool
	IdleTimeoutSec int
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

// ExecutorScore 是 executor_scores 的一行：一个档位的能力评分与就绪状态。
// TemplateName 与 executor_templates.name 逻辑关联但不设外键，允许评分行先于模板存在。
type ExecutorScore struct {
	TemplateName string
	// TierName 是档位名，同一模板下唯一。
	TierName string
	// Coord 是执行坐标，如 self --tier flash。
	Coord string
	// Price 与 TokenQuota 仅供旧接口展示，不参与单次预算计算。
	Price      int
	TokenQuota int
	// Profile 只对应档位默认配置，渠道与账号覆盖通过 SelectionPolicyRepo 维护。
	Profile SelectionCostProfile
	// IntelligenceIndex 是智能指数，仅供参考、不参与选型；0 表示缺分。
	IntelligenceIndex float64
	// SWEAtlasQnA、TerminalBench、FrontierCode 是三项编码跑分，nil 表示缺分（表中记为 —）。
	SWEAtlasQnA   *float64
	TerminalBench *float64
	FrontierCode  *float64
	// ScoreSource 取 ScoreSource* 之一。
	ScoreSource string
	// ScoreSourceNote 是来源说明文本，记录榜单出处、折算公式或补录依据。
	ScoreSourceNote string
	// Readiness 取 ScoreReadiness* 之一。
	Readiness string
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64
}

// ExecutorRepo 管理 executor_templates 与 executor_scores 两张表，是下发器配置的真相源。
// 模板按 name 定位、评分按 (template_name, tier_name) 定位；记录不存在时统一返回 ErrNotFound。
type ExecutorRepo interface {
	// ListTemplates 按 name 升序返回全部下发器模板。
	ListTemplates(ctx context.Context) ([]ExecutorTemplate, error)
	// GetTemplate 按名称返回模板。
	GetTemplate(ctx context.Context, name string) (ExecutorTemplate, error)
	// SaveTemplate 按名称写入或覆盖模板；UpdatedAt 由本方法补齐。
	SaveTemplate(ctx context.Context, tpl ExecutorTemplate) (ExecutorTemplate, error)
	// DeleteTemplate 删除模板；其下的评分行由调用方一并清理，本方法不做级联。
	DeleteTemplate(ctx context.Context, name string) error

	// ListScores 按 template_name、tier_name 升序返回全部评分；templateName 非空时只返回该模板的评分。
	ListScores(ctx context.Context, templateName string) ([]ExecutorScore, error)
	// GetScore 按模板名与档位名返回评分。
	GetScore(ctx context.Context, templateName, tierName string) (ExecutorScore, error)
	// SaveScore 按 (TemplateName, TierName) 写入或覆盖评分；UpdatedAt 由本方法补齐。
	// 同时原子写入档位默认成本配置（渠道与账号为空的 SelectionCostProfile），旧版本行保持不变。
	SaveScore(ctx context.Context, score ExecutorScore) (ExecutorScore, error)
	// DeleteScore 删除评分。
	DeleteScore(ctx context.Context, templateName, tierName string) error

	// SaveTierProfile 保存档位默认值或渠道账号覆盖配置，不改动评分行，每次追加新版本。
	SaveTierProfile(ctx context.Context, p SelectionCostProfile) (SelectionCostProfile, error)
	// ClearTierProfile 清除渠道或账号覆盖，读取时回退到渠道默认或档位默认值。
	ClearTierProfile(ctx context.Context, key SelectionProfileKey) error
	// ListOverrides 返回全部档位配置（含档位默认值，已按上级继承补全），供列表映射覆盖配置时过滤。
	ListOverrides(ctx context.Context) ([]SelectionCostProfile, error)
	// ResolveCostProfile 按账号覆盖、渠道默认、档位默认的优先级解析指定键的有效配置。
	ResolveCostProfile(ctx context.Context, key SelectionProfileKey) (SelectionCostProfile, error)
}

// NewExecutorRepo 基于已迁移的 DB 创建下发器仓库。
func NewExecutorRepo(db *DB) ExecutorRepo {
	return &executorRepo{db: db.sql}
}

type executorRepo struct {
	db *sql.DB
}

const executorTemplateColumns = `name, host_kind, command, args_json, stdin_args_json, prompt_mode,
	env_json, wsl, wsl_proxy_script, log_format, result_mode, require_schema, idle_timeout_sec, updated_at`

const executorScoreColumns = `template_name, tier_name, coord, price, token_quota, intelligence_index,
	swe_atlas_qna, terminal_bench, frontier_code, score_source, score_source_note, readiness, updated_at`

// 旧库的智能指数可为 NULL，非法整数价格仅在兼容接口显示为零，不能据此生成成本。
const selectExecutorScores = `SELECT template_name, tier_name, coord,
	CASE WHEN typeof(price) = 'integer' THEN price ELSE 0 END, token_quota, coalesce(intelligence_index, 0),
	swe_atlas_qna, terminal_bench, frontier_code, score_source, score_source_note, readiness, updated_at,
	p.policy_version, p.relative_cost, p.cost_source, p.legacy_price, p.details_json
	FROM executor_scores AS s JOIN selection_cost_profiles AS p USING (template_name, tier_name)
	WHERE p.provider = '' AND p.account_id = '' AND p.deleted = 0 AND p.policy_version = (
		SELECT max(h.policy_version) FROM selection_cost_profiles AS h
		WHERE h.template_name = s.template_name AND h.tier_name = s.tier_name
		AND h.provider = '' AND h.account_id = '')`

func (r *executorRepo) ListTemplates(ctx context.Context) ([]ExecutorTemplate, error) {
	rows, err := r.db.QueryContext(ctx,
		`SELECT `+executorTemplateColumns+` FROM executor_templates ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("查询 executor_templates: %w", err)
	}
	defer rows.Close()
	var list []ExecutorTemplate
	for rows.Next() {
		tpl, err := scanExecutorTemplate(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, tpl)
	}
	return list, rows.Err()
}

func (r *executorRepo) GetTemplate(ctx context.Context, name string) (ExecutorTemplate, error) {
	row := r.db.QueryRowContext(ctx,
		`SELECT `+executorTemplateColumns+` FROM executor_templates WHERE name = ?`, name)
	tpl, err := scanExecutorTemplate(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板 %s", ErrNotFound, name)
	}
	return tpl, err
}

// SaveTemplate 写入或覆盖模板。名称与宿主类别必填，宿主类别只接受 external_cli 或 self。
func (r *executorRepo) SaveTemplate(ctx context.Context, tpl ExecutorTemplate) (ExecutorTemplate, error) {
	if tpl.Name == "" {
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板名称不能为空", ErrInvalidConfig)
	}
	switch tpl.HostKind {
	case ExecutorHostExternalCLI, ExecutorHostSelf:
	default:
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板 %s 的 host_kind 只接受 external_cli 或 self，实际为 %q",
			ErrInvalidConfig, tpl.Name, tpl.HostKind)
	}
	args, err := marshalJSONColumn(tpl.Args, "[]")
	if err != nil {
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板 %s 的 args %v", ErrInvalidConfig, tpl.Name, err)
	}
	stdinArgs, err := marshalJSONColumn(tpl.StdinArgs, "[]")
	if err != nil {
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板 %s 的 stdin_args %v", ErrInvalidConfig, tpl.Name, err)
	}
	env, err := marshalJSONColumn(tpl.Env, "{}")
	if err != nil {
		return ExecutorTemplate{}, fmt.Errorf("%w: 下发器模板 %s 的 env %v", ErrInvalidConfig, tpl.Name, err)
	}
	if tpl.IdleTimeoutSec <= 0 {
		tpl.IdleTimeoutSec = DefaultExecutorIdleTimeoutSec
	}
	tpl.UpdatedAt = time.Now().UnixMilli()
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO executor_templates (`+executorTemplateColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(name) DO UPDATE SET host_kind = excluded.host_kind, command = excluded.command,
			args_json = excluded.args_json, stdin_args_json = excluded.stdin_args_json,
			prompt_mode = excluded.prompt_mode, env_json = excluded.env_json, wsl = excluded.wsl,
			wsl_proxy_script = excluded.wsl_proxy_script, log_format = excluded.log_format,
			result_mode = excluded.result_mode, require_schema = excluded.require_schema,
			idle_timeout_sec = excluded.idle_timeout_sec, updated_at = excluded.updated_at`,
		tpl.Name, tpl.HostKind, tpl.Command, string(args), string(stdinArgs), tpl.PromptMode,
		string(env), boolInt(tpl.WSL), tpl.WSLProxyScript, tpl.LogFormat, tpl.ResultMode,
		boolInt(tpl.RequireSchema), tpl.IdleTimeoutSec, tpl.UpdatedAt)
	if err != nil {
		return ExecutorTemplate{}, fmt.Errorf("写入 executor_templates %s: %w", tpl.Name, err)
	}
	return r.GetTemplate(ctx, tpl.Name)
}

func (r *executorRepo) DeleteTemplate(ctx context.Context, name string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM executor_templates WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("删除下发器模板 %s: %w", name, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除下发器模板 %s: %w", name, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 下发器模板 %s", ErrNotFound, name)
	}
	return nil
}

func (r *executorRepo) ListScores(ctx context.Context, templateName string) ([]ExecutorScore, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if templateName == "" {
		rows, err = r.db.QueryContext(ctx,
			selectExecutorScores+` ORDER BY template_name, tier_name`)
	} else {
		rows, err = r.db.QueryContext(ctx,
			selectExecutorScores+` AND template_name = ? ORDER BY tier_name`,
			templateName)
	}
	if err != nil {
		return nil, fmt.Errorf("查询 executor_scores: %w", err)
	}
	defer rows.Close()
	var list []ExecutorScore
	for rows.Next() {
		score, err := scanExecutorScore(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, score)
	}
	return list, rows.Err()
}

func (r *executorRepo) GetScore(ctx context.Context, templateName, tierName string) (ExecutorScore, error) {
	row := r.db.QueryRowContext(ctx,
		selectExecutorScores+` AND template_name = ? AND tier_name = ?`,
		templateName, tierName)
	score, err := scanExecutorScore(row)
	if errors.Is(err, sql.ErrNoRows) {
		return ExecutorScore{}, fmt.Errorf("%w: 评分 %s/%s", ErrNotFound, templateName, tierName)
	}
	return score, err
}

// SaveScore 写入或覆盖评分。模板名与档位名必填，来源类型与就绪状态只接受约定的枚举取值。
func (r *executorRepo) SaveScore(ctx context.Context, score ExecutorScore) (ExecutorScore, error) {
	if score.TemplateName == "" || score.TierName == "" {
		return ExecutorScore{}, fmt.Errorf("%w: 评分所属模板名与档位名不能为空", ErrInvalidConfig)
	}
	switch score.ScoreSource {
	case ScoreSourceMeasured, ScoreSourceUserGiven, ScoreSourceFolded:
	default:
		return ExecutorScore{}, fmt.Errorf("%w: 评分 %s/%s 的 score_source 只接受 measured、user_given 或 folded，实际为 %q",
			ErrInvalidConfig, score.TemplateName, score.TierName, score.ScoreSource)
	}
	switch score.Readiness {
	case ScoreReadinessReady, ScoreReadinessDisabled, ScoreReadinessStopped:
	default:
		return ExecutorScore{}, fmt.Errorf("%w: 评分 %s/%s 的 readiness 只接受 ready、disabled 或 stopped，实际为 %q",
			ErrInvalidConfig, score.TemplateName, score.TierName, score.Readiness)
	}
	if score.Profile.Provider != "" || score.Profile.AccountID != "" {
		return ExecutorScore{}, fmt.Errorf("%w: 渠道账号覆盖须通过 SaveCostProfile 保存", ErrInvalidConfig)
	}
	// 旧客户端不传选型字段。读取当前档位并与评分在同一事务发布，避免重置成本或丢失来源。
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return ExecutorScore{}, err
	}
	defer tx.Rollback()
	key := SelectionProfileKey{TemplateName: score.TemplateName, TierName: score.TierName}
	profile, err := currentProfile(ctx, tx, key)
	if err != nil {
		return ExecutorScore{}, err
	}
	profile.applyScore(score)
	score.Profile, err = insertCostProfile(ctx, tx, profile)
	if err != nil {
		return ExecutorScore{}, err
	}
	score.UpdatedAt = time.Now().UnixMilli()
	_, err = tx.ExecContext(ctx,
		`INSERT INTO executor_scores (`+executorScoreColumns+`)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(template_name, tier_name) DO UPDATE SET coord = excluded.coord, price = excluded.price,
			token_quota = excluded.token_quota, intelligence_index = excluded.intelligence_index,
			swe_atlas_qna = excluded.swe_atlas_qna, terminal_bench = excluded.terminal_bench,
			frontier_code = excluded.frontier_code, score_source = excluded.score_source,
			score_source_note = excluded.score_source_note, readiness = excluded.readiness,
			updated_at = excluded.updated_at`,
		score.TemplateName, score.TierName, score.Coord, score.Price, score.TokenQuota,
		score.IntelligenceIndex, score.SWEAtlasQnA, score.TerminalBench, score.FrontierCode,
		score.ScoreSource, score.ScoreSourceNote, score.Readiness, score.UpdatedAt)
	if err != nil {
		return ExecutorScore{}, fmt.Errorf("写入 executor_scores %s/%s: %w", score.TemplateName, score.TierName, err)
	}
	return score, tx.Commit()
}

func (r *executorRepo) DeleteScore(ctx context.Context, templateName, tierName string) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx,
		`DELETE FROM executor_scores WHERE template_name = ? AND tier_name = ?`, templateName, tierName)
	if err != nil {
		return fmt.Errorf("删除评分 %s/%s: %w", templateName, tierName, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("删除评分 %s/%s: %w", templateName, tierName, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: 评分 %s/%s", ErrNotFound, templateName, tierName)
	}
	version, err := nextProfileVersion(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO selection_cost_profiles
		(template_name, tier_name, provider, account_id, policy_version, details_json, deleted)
		SELECT template_name, tier_name, provider, account_id, ?, '{}', 1 FROM (`+profilesAtVersion+`)
		WHERE template_name = ? AND tier_name = ?`, version, version-1, templateName, tierName)
	if err != nil {
		return fmt.Errorf("停用档位配置: %w", err)
	}
	return tx.Commit()
}

// SaveTierProfile 保存档位默认值或渠道账号覆盖配置，不改动评分行，每次追加新版本。
func (r *executorRepo) SaveTierProfile(ctx context.Context, p SelectionCostProfile) (SelectionCostProfile, error) {
	return saveCostProfile(ctx, r.db, p)
}

// ClearTierProfile 清除渠道或账号覆盖，读取时回退到渠道默认或档位默认值。
func (r *executorRepo) ClearTierProfile(ctx context.Context, key SelectionProfileKey) error {
	return clearCostProfile(ctx, r.db, key)
}

// ListOverrides 返回全部渠道与账号覆盖配置（含档位默认值，以便按上级继承补全），已按上级继承补全。
func (r *executorRepo) ListOverrides(ctx context.Context) ([]SelectionCostProfile, error) {
	repo := &SelectionPolicyRepo{db: r.db}
	return repo.costProfiles(ctx, 0, "")
}

// ResolveCostProfile 按账号覆盖、渠道默认、档位默认的优先级解析指定键的有效配置。
func (r *executorRepo) ResolveCostProfile(ctx context.Context, key SelectionProfileKey) (SelectionCostProfile, error) {
	repo := &SelectionPolicyRepo{db: r.db}
	return repo.ResolveCostProfile(ctx, key, 0)
}

// marshalJSONColumn 把 Go 值编码为 JSON 列文本；nil 切片或映射回落到空列默认值，避免落库 NULL。
func marshalJSONColumn(v any, emptyValue string) ([]byte, error) {
	switch val := v.(type) {
	case []string:
		if len(val) == 0 {
			return []byte(emptyValue), nil
		}
	case map[string]string:
		if len(val) == 0 {
			return []byte(emptyValue), nil
		}
	case nil:
		return []byte(emptyValue), nil
	}
	return json.Marshal(v)
}

func scanExecutorTemplate(s rowScanner) (ExecutorTemplate, error) {
	var (
		out                       ExecutorTemplate
		argsTxt, stdinTxt, envTxt string
		wsl, requireSchema        int
	)
	if err := s.Scan(&out.Name, &out.HostKind, &out.Command, &argsTxt, &stdinTxt, &out.PromptMode,
		&envTxt, &wsl, &out.WSLProxyScript, &out.LogFormat, &out.ResultMode, &requireSchema,
		&out.IdleTimeoutSec, &out.UpdatedAt); err != nil {
		return ExecutorTemplate{}, fmt.Errorf("读取 executor_templates 行: %w", err)
	}
	if argsTxt != "" {
		if err := json.Unmarshal([]byte(argsTxt), &out.Args); err != nil {
			return ExecutorTemplate{}, fmt.Errorf("解析 executor_templates %s 的 args_json: %w", out.Name, err)
		}
	}
	if stdinTxt != "" {
		if err := json.Unmarshal([]byte(stdinTxt), &out.StdinArgs); err != nil {
			return ExecutorTemplate{}, fmt.Errorf("解析 executor_templates %s 的 stdin_args_json: %w", out.Name, err)
		}
	}
	if envTxt != "" {
		if err := json.Unmarshal([]byte(envTxt), &out.Env); err != nil {
			return ExecutorTemplate{}, fmt.Errorf("解析 executor_templates %s 的 env_json: %w", out.Name, err)
		}
	}
	out.WSL = wsl != 0
	out.RequireSchema = requireSchema != 0
	return out, nil
}

func scanExecutorScore(s rowScanner) (ExecutorScore, error) {
	var (
		out           ExecutorScore
		swe, term, fc sql.NullFloat64
		details       string
	)
	if err := s.Scan(&out.TemplateName, &out.TierName, &out.Coord, &out.Price, &out.TokenQuota,
		&out.IntelligenceIndex, &swe, &term, &fc, &out.ScoreSource, &out.ScoreSourceNote,
		&out.Readiness, &out.UpdatedAt, &out.Profile.PolicyVersion, &out.Profile.RelativeCost,
		&out.Profile.CostSource, &out.Profile.LegacyPrice, &details); err != nil {
		return ExecutorScore{}, fmt.Errorf("读取 executor_scores 行: %w", err)
	}
	out.Profile.TemplateName, out.Profile.TierName = out.TemplateName, out.TierName
	if err := json.Unmarshal([]byte(details), &out.Profile.SelectionProfileDetails); err != nil {
		return ExecutorScore{}, fmt.Errorf("解析档位配置: %w", err)
	}
	out.SWEAtlasQnA = nullFloatToPtr(swe)
	out.TerminalBench = nullFloatToPtr(term)
	out.FrontierCode = nullFloatToPtr(fc)
	return out, nil
}

// nullFloatToPtr 把可空浮点列转为指针；缺分（NULL）返回 nil，以区别于实测的 0 分。
func nullFloatToPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	f := v.Float64
	return &f
}

// ExecutionTiers 从执行目录直接取坐标和启停状态，避免成本快照损坏时连指定档位也无法解析。
func (d *DB) ExecutionTiers(ctx context.Context) ([]SelectionCostProfile, error) {
	rows, err := d.sql.QueryContext(ctx, `SELECT template_name,tier_name,coord,readiness FROM executor_scores ORDER BY template_name,tier_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tiers []SelectionCostProfile
	for rows.Next() {
		var p SelectionCostProfile
		if err := rows.Scan(&p.TemplateName, &p.TierName, &p.Coord, &p.Readiness); err != nil {
			return nil, err
		}
		tiers = append(tiers, p)
	}
	return tiers, rows.Err()
}
