package api

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

// ExecutorsList 列出已接入下发器的模型、评分与就绪状态；只读，不接受任何写操作。
var (
	ExecutorsList             = Method[Empty, ExecutorsListResult]{"executors.list"}
	ExecutorsTierSetReadiness = Method[ExecutorsTierSetReadinessParams, ExecutorTierItem]{"executors.tier.set_readiness"}
	ExecutorsTierSave         = Method[ExecutorsTierSaveParams, ExecutorTierItem]{"executors.tier.save"}
	ExecutorsTierDelete       = Method[ExecutorsTierDeleteParams, Empty]{"executors.tier.delete"}
)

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
}

// ListExecutors 查 ExecutorRepo 的全量模板与评分并聚合为列表视图；只读，不做任何写操作。
func ListExecutors(ctx context.Context, repo store.ExecutorRepo) (ExecutorsListResult, error) {
	templates, err := repo.ListTemplates(ctx)
	if err != nil {
		return ExecutorsListResult{}, fmt.Errorf("查询下发器模板: %w", err)
	}
	scores, err := repo.ListScores(ctx, "")
	if err != nil {
		return ExecutorsListResult{}, fmt.Errorf("查询下发器评分: %w", err)
	}
	return BuildExecutorsList(templates, scores), nil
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
		item.Tiers = append(item.Tiers, ExecutorTierItem{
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
		})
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
	return ExecutorTierItem{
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
	saved, err := repo.SaveScore(ctx, cur)
	if err != nil {
		return ExecutorTierItem{}, err
	}
	return scoreToTierItem(saved), nil
}

// SaveExecutorTier 新增或更新指定模板下的档位配置与评分。
func SaveExecutorTier(ctx context.Context, repo store.ExecutorRepo, p ExecutorsTierSaveParams) (ExecutorTierItem, error) {
	tplName := strings.TrimSpace(p.TemplateName)
	tierName := strings.TrimSpace(p.TierName)
	if tplName == "" || tierName == "" {
		return ExecutorTierItem{}, fmt.Errorf("%w: templateName 与 tierName 不能为空", store.ErrInvalidConfig)
	}
	source := strings.TrimSpace(p.ScoreSource)
	if source == "" {
		source = store.ScoreSourceUserGiven
	}
	readiness := strings.TrimSpace(p.Readiness)
	if readiness == "" {
		readiness = store.ScoreReadinessReady
	}
	saved, err := repo.SaveScore(ctx, store.ExecutorScore{
		TemplateName:      tplName,
		TierName:          tierName,
		Coord:             strings.TrimSpace(p.Coord),
		Price:             p.Price,
		TokenQuota:        p.TokenQuota,
		IntelligenceIndex: p.IntelligenceIndex,
		SWEAtlasQnA:       p.SWEAtlasQnA,
		TerminalBench:     p.TerminalBench,
		FrontierCode:      p.FrontierCode,
		ScoreSource:       source,
		ScoreSourceNote:   strings.TrimSpace(p.ScoreSourceNote),
		Readiness:         readiness,
	})
	if err != nil {
		return ExecutorTierItem{}, err
	}
	return scoreToTierItem(saved), nil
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
