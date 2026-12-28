package api

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// ExecutorsList 列出已接入下发器的模型、评分与就绪状态；只读，不接受任何写操作。
var (
	ExecutorsList             = Method[Empty, ExecutorsListResult]{"executors.list"}
	ExecutorsTierSetReadiness = Method[ExecutorsTierSetReadinessParams, ExecutorTierItem]{"executors.tier.set_readiness"}
	ExecutorsTierSave         = Method[ExecutorsTierSaveParams, ExecutorTierItem]{"executors.tier.save"}
	ExecutorsTierCostClear    = Method[ExecutorsTierCostClearParams, ExecutorTierItem]{"executors.tier.cost_clear"}
	ExecutorsTierDelete       = Method[ExecutorsTierDeleteParams, Empty]{"executors.tier.delete"}
)

// selectionMetricKeys 是选型评分允许出现的指标键，与 selection.Metric* 一致。
var selectionMetricKeys = map[string]bool{
	"intelligence_index": true, "swe_atlas_qna": true, "terminal_bench": true, "frontier_code": true,
}

// selectionMetricSources 是分项评分来源允许的取值，与 core 工具契约一致。
var selectionMetricSources = map[string]bool{
	store.ScoreSourceMeasured: true, store.ScoreSourceUserGiven: true, store.ScoreSourceFolded: true,
	"estimated": true, "unknown": true, "missing": true,
}

// ExecutorsTierSetReadinessParams 切换单个下发器档位的就绪状态（ready / disabled / stopped）。
type ExecutorsTierSetReadinessParams struct {
	TemplateName string `json:"templateName"`
	TierName     string `json:"tierName"`
	Readiness    string `json:"readiness"`
}

// ExecutorsTierSaveParams 新增或更新一个下发器档位的配置、评分与就绪状态。
type ExecutorsTierSaveParams struct {
	TemplateName      string   `json:"templateName"`
	TierName          string   `json:"tierName"`
	Coord             string   `json:"coord"`
	Price             int      `json:"price"`
	TokenQuota        int      `json:"tokenQuota"`
	IntelligenceIndex float64  `json:"intelligenceIndex"`
	SWEAtlasQnA       *float64 `json:"sweAtlasQna"`
	TerminalBench     *float64 `json:"terminalBench"`
	FrontierCode      *float64 `json:"frontierCode"`
	ScoreSource       string   `json:"scoreSource"`
	ScoreSourceNote   string   `json:"scoreSourceNote,omitempty"`
	Readiness         string   `json:"readiness"`
	// 可选选型元数据字段；省略时兼容旧档位保存契约。
	Provider      string                 `json:"provider,omitempty"`
	AccountID     string                 `json:"accountId,omitempty"`
	ModelFamily   string                 `json:"modelFamily,omitempty"`
	ModelID       string                 `json:"modelId,omitempty"`
	Version       string                 `json:"version,omitempty"`
	Reasoning     string                 `json:"reasoning,omitempty"`
	RelativeCost  *RelativeCost          `json:"relativeCost,omitempty"`
	MetricSources map[string]string      `json:"metricSources,omitempty"`
	MetricScores  map[string]MetricValue `json:"metricScores,omitempty"`
	Capabilities  []string               `json:"capabilities,omitempty"`
}

// ExecutorsTierDeleteParams 删除指定模板下的单个档位评分行。
type ExecutorsTierDeleteParams struct {
	TemplateName string `json:"templateName"`
	TierName     string `json:"tierName"`
}

// ExecutorsTierCostClearParams 清除某渠道或账号的覆盖配置，使其回退到渠道默认或档位默认值。
type ExecutorsTierCostClearParams struct {
	TemplateName string `json:"templateName"`
	TierName     string `json:"tierName"`
	Provider     string `json:"provider,omitempty"`
	AccountID    string `json:"accountId,omitempty"`
}

// ExecutorsListResult 是 executors.list 的返回结果，按宿主类别、模板名、档位名三层聚合。
type ExecutorsListResult struct {
	Hosts []ExecutorHostGroup `json:"hosts"`
}

// ExecutorHostGroup 是同一宿主类别下的全部模板。
// HostKind 取 store.ExecutorHostExternalCLI 或 store.ExecutorHostSelf；为空表示组内模板行缺失，宿主类别未知。
type ExecutorHostGroup struct {
	HostKind  string                 `json:"hostKind"`
	Templates []ExecutorTemplateItem `json:"templates"`
}

// ExecutorTemplateItem 是一个下发器模板及其下的全部档位评分。
// 命令参数与环境变量不进入列表视图，列表只承载模型、评分与状态三类信息。
type ExecutorTemplateItem struct {
	Name string `json:"name"`
	// HostKind 来自 executor_templates.host_kind；模板行缺失时为空。
	HostKind string `json:"hostKind"`
	// TemplateMissing 表示 executor_templates 中没有同名行：评分行允许先于模板存在，
	// 此时宿主类别与命令形态均未知，只有评分可用。
	TemplateMissing bool   `json:"templateMissing,omitempty"`
	Command         string `json:"command,omitempty"`
	PromptMode      string `json:"promptMode,omitempty"`
	LogFormat       string `json:"logFormat,omitempty"`
	ResultMode      string `json:"resultMode,omitempty"`
	RequireSchema   bool   `json:"requireSchema"`
	WSL             bool   `json:"wsl"`
	IdleTimeoutSec  int    `json:"idleTimeoutSec"`
	// UpdatedAt 是 Unix 毫秒；模板行缺失时为 0。
	UpdatedAt int64              `json:"updatedAt"`
	Tiers     []ExecutorTierItem `json:"tiers"`
}

// ExecutorTierItem 是一个档位的执行坐标、评分与就绪状态。
type ExecutorTierItem struct {
	TierName string `json:"tierName"`
	// Coord 是执行坐标，如 self --tier flash。
	Coord             string  `json:"coord"`
	Price             int     `json:"price"`
	TokenQuota        int     `json:"tokenQuota"`
	IntelligenceIndex float64 `json:"intelligenceIndex"`
	// 三项编码跑分为 nil 表示缺分（表中记为 —），与实测的 0 分不同。
	SWEAtlasQnA   *float64 `json:"sweAtlasQna"`
	TerminalBench *float64 `json:"terminalBench"`
	FrontierCode  *float64 `json:"frontierCode"`
	// ScoreSource 取 measured、user_given 或 folded。
	ScoreSource string `json:"scoreSource"`
	// ScoreSourceNote 记录榜单出处、折算公式或补录依据。
	ScoreSourceNote string `json:"scoreSourceNote,omitempty"`
	// Readiness 取 ready、disabled 或 stopped；只有 ready 可参与选型。
	Readiness string `json:"readiness"`
	// UpdatedAt 是 Unix 毫秒。
	UpdatedAt int64 `json:"updatedAt"`
	// 以下为可选选型扩展字段；旧存储行缺省时为空/nil，不以旧价格或默认零值推定。
	Provider      string                  `json:"provider,omitempty"`
	AccountID     string                  `json:"accountId,omitempty"`
	ModelFamily   string                  `json:"modelFamily,omitempty"`
	ModelID       string                  `json:"modelId,omitempty"`
	Version       string                  `json:"version,omitempty"`
	Reasoning     string                  `json:"reasoning,omitempty"`
	RelativeCost  *RelativeCost           `json:"relativeCost,omitempty"`
	MetricSources map[string]string       `json:"metricSources,omitempty"`
	MetricScores  map[string]MetricValue  `json:"metricScores,omitempty"`
	Capabilities  []string                `json:"capabilities,omitempty"`
	SampleSummary *EffectiveSampleSummary `json:"sampleSummary,omitempty"`
	PolicyVersion *int                    `json:"policyVersion,omitempty"`
	// Overrides 列出该档位按渠道与账号保存的覆盖值，读取时优先于档位默认值。
	Overrides []ExecutorTierOverride `json:"overrides,omitempty"`
}

// ExecutorTierOverride 是一个渠道或账号维度的档位覆盖配置；键为空表示不限定该维度。
type ExecutorTierOverride struct {
	Provider      string                 `json:"provider,omitempty"`
	AccountID     string                 `json:"accountId,omitempty"`
	ModelFamily   string                 `json:"modelFamily,omitempty"`
	ModelID       string                 `json:"modelId,omitempty"`
	Version       string                 `json:"version,omitempty"`
	Reasoning     string                 `json:"reasoning,omitempty"`
	RelativeCost  *RelativeCost          `json:"relativeCost,omitempty"`
	MetricSources map[string]string      `json:"metricSources,omitempty"`
	MetricScores  map[string]MetricValue `json:"metricScores,omitempty"`
	Capabilities  []string               `json:"capabilities,omitempty"`
	PolicyVersion *int                   `json:"policyVersion,omitempty"`
}

// ListExecutors 查 ExecutorRepo 的全量模板与评分并聚合为列表视图；只读，不做任何写操作。
// 档位默认成本配置随评分行返回，渠道与账号覆盖另经 ListOverrides 挂到对应档位。
func ListExecutors(ctx context.Context, repo store.ExecutorRepo) (ExecutorsListResult, error) {
	templates, err := repo.ListTemplates(ctx)
	if err != nil {
		return ExecutorsListResult{}, fmt.Errorf("查询下发器模板: %w", err)
	}
	scores, err := repo.ListScores(ctx, "")
	if err != nil {
		return ExecutorsListResult{}, fmt.Errorf("查询下发器评分: %w", err)
	}
	overrides, err := repo.ListOverrides(ctx)
	if err != nil {
		return ExecutorsListResult{}, fmt.Errorf("查询档位覆盖配置: %w", err)
	}
	res := BuildExecutorsList(templates, scores)
	attachOverrides(&res, overrides)
	return res, nil
}

// BuildExecutorsList 把两组表行聚合为宿主类别 → 模板 → 档位三层视图。
// 缺少同名模板行的评分行仍要返回：它们归入 HostKind 为空的分组并排在最后，不因缺模板而丢失评分。
func BuildExecutorsList(templates []store.ExecutorTemplate, scores []store.ExecutorScore) ExecutorsListResult {
	items := make([]*ExecutorTemplateItem, 0, len(templates))
	byName := make(map[string]*ExecutorTemplateItem, len(templates))
	for _, tpl := range templates {
		item := &ExecutorTemplateItem{
			Name:           tpl.Name,
			HostKind:       tpl.HostKind,
			Command:        tpl.Command,
			PromptMode:     tpl.PromptMode,
			LogFormat:      tpl.LogFormat,
			ResultMode:     tpl.ResultMode,
			RequireSchema:  tpl.RequireSchema,
			WSL:            tpl.WSL,
			IdleTimeoutSec: tpl.IdleTimeoutSec,
			UpdatedAt:      tpl.UpdatedAt,
			Tiers:          []ExecutorTierItem{},
		}
		items = append(items, item)
		byName[tpl.Name] = item
	}
	for _, score := range scores {
		item, ok := byName[score.TemplateName]
		if !ok {
			item = &ExecutorTemplateItem{
				Name:            score.TemplateName,
				TemplateMissing: true,
				Tiers:           []ExecutorTierItem{},
			}
			items = append(items, item)
			byName[score.TemplateName] = item
		}
		item.Tiers = append(item.Tiers, scoreToTierItem(score))
	}
	slices.SortFunc(items, func(a, b *ExecutorTemplateItem) int { return strings.Compare(a.Name, b.Name) })
	for _, item := range items {
		slices.SortFunc(item.Tiers, func(a, b ExecutorTierItem) int { return strings.Compare(a.TierName, b.TierName) })
	}

	groups := make([]ExecutorHostGroup, 0, 2)
	index := make(map[string]int, 2)
	for _, item := range items {
		pos, ok := index[item.HostKind]
		if !ok {
			pos = len(groups)
			index[item.HostKind] = pos
			groups = append(groups, ExecutorHostGroup{HostKind: item.HostKind, Templates: []ExecutorTemplateItem{}})
		}
		groups[pos].Templates = append(groups[pos].Templates, *item)
	}
	slices.SortFunc(groups, func(a, b ExecutorHostGroup) int {
		if (a.HostKind == "") != (b.HostKind == "") {
			if a.HostKind == "" {
				return 1
			}
			return -1
		}
		return strings.Compare(a.HostKind, b.HostKind)
	})
	return ExecutorsListResult{Hosts: groups}
}

func scoreToTierItem(score store.ExecutorScore) ExecutorTierItem {
	item := ExecutorTierItem{
		TierName:          score.TierName,
		Coord:             score.Coord,
		Price:             score.Price,
		TokenQuota:        score.TokenQuota,
		IntelligenceIndex: score.IntelligenceIndex,
		SWEAtlasQnA:       score.SWEAtlasQnA,
		TerminalBench:     score.TerminalBench,
		FrontierCode:      score.FrontierCode,
		ScoreSource:       score.ScoreSource,
		ScoreSourceNote:   score.ScoreSourceNote,
		Readiness:         score.Readiness,
		UpdatedAt:         score.UpdatedAt,
	}
	p := score.Profile
	item.ModelFamily, item.ModelID = p.ModelFamily, p.ModelID
	item.Version, item.Reasoning, item.Capabilities = p.Version, p.Reasoning, p.Capabilities
	item.RelativeCost = toRelativeCost(p.RelativeCost, p.CostSource, p.LegacyPrice, p.CostSourceNote)
	item.MetricSources, item.MetricScores = toMetricValues(p.MetricScores)
	if p.PolicyVersion != 0 {
		version := p.PolicyVersion
		item.PolicyVersion = &version
	}
	return item
}

// toRelativeCost 把存储层的相对成本映射为返回值；nil 金额保持未知，不用旧整数价格顶替。
func toRelativeCost(amount *float64, source string, legacyPrice *int, note string) *RelativeCost {
	out := &RelativeCost{Known: amount != nil, Source: source, LegacyPrice: legacyPrice, SourceNote: note}
	if amount != nil {
		v := *amount
		out.Amount = &v
	}
	return out
}

// toMetricValues 把存储层的逐项指标拆成分项来源与带已知状态的指标分值。
func toMetricValues(in map[string]store.SelectionMetric) (map[string]string, map[string]MetricValue) {
	if len(in) == 0 {
		return nil, nil
	}
	sources := make(map[string]string, len(in))
	scores := make(map[string]MetricValue, len(in))
	for name, metric := range in {
		if metric.Source != "" {
			sources[name] = metric.Source
		}
		scores[name] = MetricValue{
			Value: metric.Value, Known: metric.Value != nil,
			Source: metric.Source, SourceNote: metric.SourceNote,
		}
	}
	return sources, scores
}

// attachOverrides 把按渠道与账号保存的覆盖配置挂到列表结果对应档位上，读取优先级高于档位默认值。
func attachOverrides(list *ExecutorsListResult, overrides []store.SelectionCostProfile) {
	if len(overrides) == 0 {
		return
	}
	for _, host := range list.Hosts {
		for _, tpl := range host.Templates {
			for i := range tpl.Tiers {
				tier := &tpl.Tiers[i]
				tier.Overrides = tierOverridesOf(overrides, tpl.Name, tier.TierName)
			}
		}
	}
}

// tierOverridesOf 过滤出指定档位的渠道与账号覆盖配置并按渠道与账号键映射，供列表与单档位返回复用。
// 键为空的档位默认值由评分行本身携带，不在此重复列出。成本为继承时按上级已补全的结果返回。
func tierOverridesOf(overrides []store.SelectionCostProfile, tplName, tierName string) []ExecutorTierOverride {
	var out []ExecutorTierOverride
	for _, p := range overrides {
		if p.TemplateName != tplName || p.TierName != tierName {
			continue
		}
		if p.Provider == "" && p.AccountID == "" {
			continue
		}
		out = append(out, toTierOverride(p))
	}
	return out
}

// toTierOverride 把一条存储覆盖配置映射为返回值。
func toTierOverride(p store.SelectionCostProfile) ExecutorTierOverride {
	item := ExecutorTierOverride{
		Provider: p.Provider, AccountID: p.AccountID,
		ModelFamily: p.ModelFamily, ModelID: p.ModelID,
		Version: p.Version, Reasoning: p.Reasoning,
		RelativeCost: toRelativeCost(p.RelativeCost, p.CostSource, p.LegacyPrice, p.CostSourceNote),
		Capabilities: p.Capabilities,
	}
	item.MetricSources, item.MetricScores = toMetricValues(p.MetricScores)
	if p.PolicyVersion != 0 {
		version := p.PolicyVersion
		item.PolicyVersion = &version
	}
	return item
}

// SetExecutorTierReadiness 仅更新指定档位的就绪状态（ready / disabled / stopped），保留其余评分与坐标字段。
func SetExecutorTierReadiness(ctx context.Context, repo store.ExecutorRepo, p ExecutorsTierSetReadinessParams) (ExecutorTierItem, error) {
	tplName := strings.TrimSpace(p.TemplateName)
	tierName := strings.TrimSpace(p.TierName)
	readiness := strings.TrimSpace(p.Readiness)
	if tplName == "" || tierName == "" {
		return ExecutorTierItem{}, fmt.Errorf("%w: templateName 与 tierName 不能为空", store.ErrInvalidConfig)
	}
	cur, err := repo.GetScore(ctx, tplName, tierName)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	cur.Readiness = readiness
	if _, err := repo.SaveScore(ctx, cur); err != nil {
		return ExecutorTierItem{}, err
	}
	return tierItemWithOverrides(ctx, repo, tplName, tierName)
}

// SaveExecutorTier 新增或更新指定模板下的档位配置与评分。
// 未给出渠道与账号时保存档位默认值（与评分行同一事务、同一版本）；给出渠道或账号时只保存覆盖配置，
// 不改动评分行，读取时优先级为账号覆盖、渠道默认、档位默认值。
func SaveExecutorTier(ctx context.Context, repo store.ExecutorRepo, p ExecutorsTierSaveParams) (ExecutorTierItem, error) {
	tplName := strings.TrimSpace(p.TemplateName)
	tierName := strings.TrimSpace(p.TierName)
	if tplName == "" || tierName == "" {
		return ExecutorTierItem{}, fmt.Errorf("%w: templateName 与 tierName 不能为空", store.ErrInvalidConfig)
	}
	profile, err := tierProfileFromParams(tplName, tierName, p)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	if profile.Provider != "" || profile.AccountID != "" {
		// 覆盖行不改动评分行；但档位行本身还不存在时先建出来，否则列表中看不到这个档位。
		if _, err := repo.GetScore(ctx, tplName, tierName); errors.Is(err, store.ErrNotFound) {
			if _, err := repo.SaveScore(ctx, scoreParams(p, tierDefaultProfile(profile))); err != nil {
				return ExecutorTierItem{}, err
			}
		} else if err != nil {
			return ExecutorTierItem{}, err
		}
		if _, err := repo.SaveTierProfile(ctx, profile); err != nil {
			return ExecutorTierItem{}, err
		}
		return tierItemWithOverrides(ctx, repo, tplName, tierName)
	}
	if _, err := repo.SaveScore(ctx, scoreParams(p, profile)); err != nil {
		return ExecutorTierItem{}, err
	}
	return tierItemWithOverrides(ctx, repo, tplName, tierName)
}

// tierDefaultProfile 去掉渠道与账号键，得到该档位的默认配置。
// 成本字段留空（不是显式未知），使新建档位按旧整数价格做首次映射，不被覆盖值顶替。
func tierDefaultProfile(p store.SelectionCostProfile) store.SelectionCostProfile {
	out := p
	out.Provider, out.AccountID = "", ""
	out.RelativeCost, out.CostSource = nil, ""
	return out
}

// scoreParams 组装 SaveScore 的入参；档位默认值保存与「新建档位同时带覆盖」共用同一份组装逻辑。
func scoreParams(p ExecutorsTierSaveParams, profile store.SelectionCostProfile) store.ExecutorScore {
	source := strings.TrimSpace(p.ScoreSource)
	if source == "" {
		source = store.ScoreSourceUserGiven
	}
	readiness := strings.TrimSpace(p.Readiness)
	if readiness == "" {
		readiness = store.ScoreReadinessReady
	}
	return store.ExecutorScore{
		TemplateName:      strings.TrimSpace(p.TemplateName),
		TierName:          strings.TrimSpace(p.TierName),
		Coord:             strings.TrimSpace(p.Coord),
		Price:             p.Price,
		TokenQuota:        p.TokenQuota,
		Profile:           profile,
		IntelligenceIndex: p.IntelligenceIndex,
		SWEAtlasQnA:       p.SWEAtlasQnA,
		TerminalBench:     p.TerminalBench,
		FrontierCode:      p.FrontierCode,
		ScoreSource:       source,
		ScoreSourceNote:   strings.TrimSpace(p.ScoreSourceNote),
		Readiness:         readiness,
	}
}

// ClearExecutorTierOverride 清除某渠道或账号的覆盖配置，使其回退到渠道默认或档位默认值。
func ClearExecutorTierOverride(ctx context.Context, repo store.ExecutorRepo, p ExecutorsTierCostClearParams) (ExecutorTierItem, error) {
	tplName := strings.TrimSpace(p.TemplateName)
	tierName := strings.TrimSpace(p.TierName)
	if tplName == "" || tierName == "" {
		return ExecutorTierItem{}, fmt.Errorf("%w: templateName 与 tierName 不能为空", store.ErrInvalidConfig)
	}
	key := store.SelectionProfileKey{
		TemplateName: tplName, TierName: tierName,
		Provider: strings.TrimSpace(p.Provider), AccountID: strings.TrimSpace(p.AccountID),
	}
	if err := repo.ClearTierProfile(ctx, key); err != nil {
		return ExecutorTierItem{}, err
	}
	score, err := repo.GetScore(ctx, tplName, tierName)
	if errors.Is(err, store.ErrNotFound) {
		score = store.ExecutorScore{TemplateName: tplName, TierName: tierName}
	} else if err != nil {
		return ExecutorTierItem{}, err
	}
	// 清除覆盖后返回该键当前生效的配置，体现回退到渠道默认或档位默认值的结果。
	resolved, ok, err := resolveEffectiveTier(ctx, repo, key)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	if ok {
		score.Profile = resolved
	}
	item := scoreToTierItem(score)
	overrides, err := repo.ListOverrides(ctx)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	item.Overrides = tierOverridesOf(overrides, tplName, tierName)
	return item, nil
}

// tierItemWithOverrides 读取档位评分与全部覆盖配置，组装单档位的返回值；评分行缺失时只返回覆盖内容。
func tierItemWithOverrides(ctx context.Context, repo store.ExecutorRepo, tplName, tierName string) (ExecutorTierItem, error) {
	score, err := repo.GetScore(ctx, tplName, tierName)
	if errors.Is(err, store.ErrNotFound) {
		score = store.ExecutorScore{TemplateName: tplName, TierName: tierName}
	} else if err != nil {
		return ExecutorTierItem{}, err
	}
	item := scoreToTierItem(score)
	overrides, err := repo.ListOverrides(ctx)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	item.Overrides = tierOverridesOf(overrides, tplName, tierName)
	return item, nil
}

// resolveEffectiveTier 读取指定渠道或账号键的有效配置（账号覆盖优先于渠道默认，再退到档位默认值）。
func resolveEffectiveTier(ctx context.Context, repo store.ExecutorRepo, key store.SelectionProfileKey) (store.SelectionCostProfile, bool, error) {
	resolved, err := repo.ResolveCostProfile(ctx, key)
	if errors.Is(err, store.ErrNotFound) {
		return store.SelectionCostProfile{}, false, nil
	}
	if err != nil {
		return store.SelectionCostProfile{}, false, err
	}
	return resolved, true, nil
}

// tierProfileFromParams 把保存参数中的选型元数据转换为档位配置，并校验指标键、来源与相对成本。
func tierProfileFromParams(tplName, tierName string, p ExecutorsTierSaveParams) (store.SelectionCostProfile, error) {
	profile := store.SelectionCostProfile{SelectionProfileKey: store.SelectionProfileKey{
		TemplateName: tplName, TierName: tierName,
		Provider: strings.TrimSpace(p.Provider), AccountID: strings.TrimSpace(p.AccountID),
	}}
	details := store.SelectionProfileDetails{
		ModelFamily:  strings.TrimSpace(p.ModelFamily),
		ModelID:      strings.TrimSpace(p.ModelID),
		Version:      strings.TrimSpace(p.Version),
		Reasoning:    strings.TrimSpace(p.Reasoning),
		Capabilities: trimStringList(p.Capabilities),
	}
	if p.RelativeCost != nil {
		details.CostSourceNote = strings.TrimSpace(p.RelativeCost.SourceNote)
		if p.RelativeCost.Known && p.RelativeCost.Amount == nil {
			return profile, fmt.Errorf("%w: 相对成本标记为已知但缺少数值", store.ErrInvalidConfig)
		}
		if !p.RelativeCost.Known || p.RelativeCost.Amount == nil {
			// 明确留空表示成本未知：覆盖掉旧的价格映射结果，旧整数价格原值仍保留用于溯源。
			profile.RelativeCost, profile.CostSource = nil, store.CostSourceUnknown
		} else {
			amount := *p.RelativeCost.Amount
			if amount <= 0 || math.IsNaN(amount) || math.IsInf(amount, 0) {
				return profile, fmt.Errorf("%w: 相对成本必须为有限正数", store.ErrInvalidConfig)
			}
			source := store.CostSourceUserGiven
			if strings.TrimSpace(p.RelativeCost.Source) == store.CostSourceLegacyPrice {
				// 保留旧价格来源便于溯源；数值与旧价格原值不一致时由存储层改记为用户填写。
				source = store.CostSourceLegacyPrice
			}
			profile.RelativeCost, profile.CostSource = &amount, source
		}
	}
	metrics, err := tierMetricsFromParams(p)
	if err != nil {
		return profile, err
	}
	// 覆盖行省略 relativeCost 表示成本沿用上级（渠道默认或档位默认值）；
	// 显式传入未知值才是「明确未知」，不得被上级覆盖。
	if p.RelativeCost == nil && (profile.Provider != "" || profile.AccountID != "") {
		profile.CostSource = store.CostSourceInherit
	}
	details.MetricScores = metrics
	profile.SelectionProfileDetails = details
	return profile, nil
}

// tierMetricsFromParams 合并分项来源与来源说明，只接受已知指标键与合法来源取值。
// 指标分值与基准版本来自评分行与已有配置，覆盖行不改写，避免同一模型在不同账号上分值分裂。
func tierMetricsFromParams(p ExecutorsTierSaveParams) (map[string]store.SelectionMetric, error) {
	if len(p.MetricSources) == 0 && len(p.MetricScores) == 0 {
		return nil, nil
	}
	out := make(map[string]store.SelectionMetric, len(p.MetricSources)+len(p.MetricScores))
	for name, source := range p.MetricSources {
		source = strings.TrimSpace(source)
		if !selectionMetricKeys[name] {
			return nil, fmt.Errorf("%w: 未知评分指标 %q", store.ErrInvalidConfig, name)
		}
		if source == "" {
			continue
		}
		if !selectionMetricSources[source] {
			return nil, fmt.Errorf("%w: 指标 %s 的来源无效", store.ErrInvalidConfig, name)
		}
		out[name] = store.SelectionMetric{Source: source}
	}
	for name, metric := range p.MetricScores {
		if !selectionMetricKeys[name] {
			return nil, fmt.Errorf("%w: 未知评分指标 %q", store.ErrInvalidConfig, name)
		}
		source := strings.TrimSpace(metric.Source)
		if source != "" && !selectionMetricSources[source] {
			return nil, fmt.Errorf("%w: 指标 %s 的来源无效", store.ErrInvalidConfig, name)
		}
		merged := out[name]
		if source != "" {
			merged.Source = source
		}
		if note := strings.TrimSpace(metric.SourceNote); note != "" {
			merged.SourceNote = note
		}
		if merged.Source != "" || merged.SourceNote != "" {
			out[name] = merged
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// trimStringList 去掉空串与首尾空白，保留原有顺序。
// 显式传入空数组返回非 nil 空切片表示清空能力，省略（nil）则沿用已有配置。
func trimStringList(in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, item := range in {
		if v := strings.TrimSpace(item); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// DeleteExecutorTier 删除指定模板下的单个档位。
func DeleteExecutorTier(ctx context.Context, repo store.ExecutorRepo, p ExecutorsTierDeleteParams) error {
	tplName := strings.TrimSpace(p.TemplateName)
	tierName := strings.TrimSpace(p.TierName)
	if tplName == "" || tierName == "" {
		return fmt.Errorf("%w: templateName 与 tierName 不能为空", store.ErrInvalidConfig)
	}
	return repo.DeleteScore(ctx, tplName, tierName)
}
