package selection

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// 编码能力指标标准键名与切片性质默认值，与跑分契约保持一致。
const (
	MetricSWEAtlasQnA   = "swe_atlas_qna"
	MetricTerminalBench = "terminal_bench"
	MetricFrontierCode  = "frontier_code"

	FocusExisting   = "existing"
	FocusGreenfield = "greenfield"
	FocusRead       = "read"

	ReadinessReady    = "ready"
	ReadinessDisabled = "disabled"
	ReadinessStopped  = "stopped"

	// 策略未显式填写修正项时采用的客观修正默认步长与上限。
	DefaultDependencyBoost    = 1.5
	DefaultReferenceDiscount  = 4.0
	DefaultMaxSubjectiveBoost = 8.0

	floatEpsilon = 1e-9
)

var (
	// ErrInvalidPolicy 表示选型策略配置不合法。
	ErrInvalidPolicy = errors.New("选型策略配置无效")
	// ErrInvalidTaskFacts 表示任务特征取值超出合法范围。
	ErrInvalidTaskFacts = errors.New("任务特征无效")
)

// RequirementBreakdown 记录单次任务门槛、单任务预算与超额上限的完整推导过程。
type RequirementBreakdown struct {
	Category              string             `json:"category"`
	MatchedRule           string             `json:"matchedRule"`
	MetricWeights         map[string]float64 `json:"metricWeights"`
	RequiredCapabilities  []string           `json:"requiredCapabilities,omitempty"`
	CategoryBase          float64            `json:"categoryBase"`
	ScopeDelta            float64            `json:"scopeDelta"`
	GranularityDelta      float64            `json:"granularityDelta"`
	DependencyDelta       float64            `json:"dependencyDelta"`
	DesignDelta           float64            `json:"designDelta"`
	ReferenceDelta        float64            `json:"referenceDelta"`
	RawSubjectiveDelta    float64            `json:"rawSubjectiveDelta"`
	SubjectiveDelta       float64            `json:"subjectiveDelta"`
	SubjectiveClamped     bool               `json:"subjectiveClamped"`
	AttemptThresholdDelta float64            `json:"attemptThresholdDelta"`
	Threshold             float64            `json:"threshold"`
	BaseBudget            float64            `json:"baseBudget"`
	ImportanceMultiplier  float64            `json:"importanceMultiplier"`
	ScopeRiskMultiplier   float64            `json:"scopeRiskMultiplier"`
	Budget                float64            `json:"budget"`
	EscalationCap         float64            `json:"escalationCap"`
	Warnings              []string           `json:"warnings,omitempty"`
	Reasons               []string           `json:"reasons,omitempty"`
}

// DefaultMetricWeights 按任务性质返回默认指标权重，与原选型脚本保持一致。
func DefaultMetricWeights(taskType string) map[string]float64 {
	switch strings.ToLower(strings.TrimSpace(taskType)) {
	case FocusGreenfield:
		return map[string]float64{
			MetricSWEAtlasQnA:   0.25,
			MetricTerminalBench: 0.50,
			MetricFrontierCode:  0.25,
		}
	case FocusRead:
		return map[string]float64{
			MetricSWEAtlasQnA:   0.50,
			MetricTerminalBench: 0.25,
			MetricFrontierCode:  0.25,
		}
	default:
		return map[string]float64{
			MetricSWEAtlasQnA:   0.25,
			MetricTerminalBench: 0.25,
			MetricFrontierCode:  0.50,
		}
	}
}

// NormalizePolicy 对选型策略做无副作用深拷贝并补齐缺省值与策略哈希。
func NormalizePolicy(cfg api.SelectionPolicyConfig) api.SelectionPolicyConfig {
	def := api.DefaultSelectionPolicyConfig()

	if isZeroPolicy(cfg) {
		out := clonePolicy(def)
		out.DefaultCategory = normalizeCategoryRule(out.DefaultCategory, def.DefaultCategory, out.BaselineTotal)
		out.PolicyHash = ComputePolicyHash(out)
		return out
	}

	out := clonePolicy(cfg)
	if out.Version <= 0 {
		out.Version = def.Version
	}
	if out.BaselineTotal <= 0 || math.IsNaN(out.BaselineTotal) || math.IsInf(out.BaselineTotal, 0) {
		out.BaselineTotal = def.BaselineTotal
	}
	if out.Weights.Quality == 0 && out.Weights.Cost == 0 && out.Weights.TrackRecord == 0 && out.Weights.Latency == 0 {
		out.Weights = def.Weights
	}
	out.DefaultCategory = normalizeCategoryRule(out.DefaultCategory, def.DefaultCategory, out.BaselineTotal)
	if out.Categories == nil {
		out.Categories = map[string]api.CategorySelectionRule{}
	}
	for k, rule := range out.Categories {
		if strings.TrimSpace(rule.Category) == "" {
			rule.Category = k
		}
		out.Categories[k] = normalizeCategoryRule(rule, out.DefaultCategory, out.BaselineTotal)
	}
	if len(out.Feedback.Buckets) == 0 {
		out.Feedback.Buckets = api.DefaultSampleCapBuckets()
	}
	if out.Feedback.MinSamples < 0 {
		out.Feedback.MinSamples = def.Feedback.MinSamples
	}
	if out.Feedback.HalfLifeDays <= 0 {
		out.Feedback.HalfLifeDays = def.Feedback.HalfLifeDays
		if out.Feedback.VersionDecayFactor == 0 {
			out.Feedback.VersionDecayFactor = def.Feedback.VersionDecayFactor
		}
	}
	if out.Feedback.VersionDecayFactor < 0 {
		out.Feedback.VersionDecayFactor = def.Feedback.VersionDecayFactor
	}
	if len(out.Feedback.CountedResponsibilities) == 0 {
		out.Feedback.CountedResponsibilities = slices.Clone(def.Feedback.CountedResponsibilities)
	}
	if out.LegacyPriceMap.Scale <= 0 {
		out.LegacyPriceMap.Scale = def.LegacyPriceMap.Scale
	}
	if out.LegacyPriceMap.BaselineTotal <= 0 {
		out.LegacyPriceMap.BaselineTotal = out.BaselineTotal
	}
	if len(out.ScoreSourceWeights) == 0 {
		out.ScoreSourceWeights = maps.Clone(def.ScoreSourceWeights)
	}
	if out.PolicyHash == "" {
		out.PolicyHash = ComputePolicyHash(out)
	}
	return out
}

// ValidatePolicy 校验选型策略的数值合法性与区间边界。
func ValidatePolicy(cfg api.SelectionPolicyConfig) error {
	if isInvalidFloat(cfg.BaselineTotal) || cfg.BaselineTotal <= 0 {
		return fmt.Errorf("%w: baselineTotal 必须为正数", ErrInvalidPolicy)
	}
	if err := validateObjectiveWeights(cfg.Weights); err != nil {
		return err
	}
	if err := validateCategoryRule("defaultCategory", cfg.DefaultCategory, cfg.BaselineTotal); err != nil {
		return err
	}
	keys := make([]string, 0, len(cfg.Categories))
	for k := range cfg.Categories {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if err := validateCategoryRule(k, cfg.Categories[k], cfg.BaselineTotal); err != nil {
			return err
		}
	}
	if cfg.Feedback.MinSamples < 0 {
		return fmt.Errorf("%w: feedback.minSamples 不能为负", ErrInvalidPolicy)
	}
	if isInvalidFloat(cfg.Feedback.HalfLifeDays) || cfg.Feedback.HalfLifeDays < 0 {
		return fmt.Errorf("%w: feedback.halfLifeDays 不能为负", ErrInvalidPolicy)
	}
	if isInvalidFloat(cfg.Feedback.VersionDecayFactor) || cfg.Feedback.VersionDecayFactor < 0 || cfg.Feedback.VersionDecayFactor > 1 {
		return fmt.Errorf("%w: feedback.versionDecayFactor 必须在 [0, 1] 内", ErrInvalidPolicy)
	}
	for i, b := range cfg.Feedback.Buckets {
		if b.MinSamples < 0 || isInvalidFloat(b.MaxDelta) || b.MaxDelta < 0 {
			return fmt.Errorf("%w: feedback.buckets[%d] 参数非法", ErrInvalidPolicy, i)
		}
		if b.MaxSamples != nil && *b.MaxSamples < b.MinSamples {
			return fmt.Errorf("%w: feedback.buckets[%d] 上限小于下限", ErrInvalidPolicy, i)
		}
	}
	if cfg.Retry.MaxReworkSameTier < 0 || cfg.Retry.MaxChannelSwitches < 0 ||
		cfg.Retry.MaxEscalations < 0 || cfg.Retry.MaxTotalAttempts < 0 {
		return fmt.Errorf("%w: retry 次数上限不能为负", ErrInvalidPolicy)
	}
	if isInvalidFloat(cfg.Retry.MaxBudgetOverrunRatio) || cfg.Retry.MaxBudgetOverrunRatio < 0 {
		return fmt.Errorf("%w: retry.maxBudgetOverrunRatio 不能为负", ErrInvalidPolicy)
	}
	if isInvalidFloat(cfg.Retry.MaxThresholdStep) || cfg.Retry.MaxThresholdStep < 0 {
		return fmt.Errorf("%w: retry.maxThresholdStep 不能为负", ErrInvalidPolicy)
	}
	if isInvalidFloat(cfg.LegacyPriceMap.Scale) || cfg.LegacyPriceMap.Scale <= 0 {
		return fmt.Errorf("%w: legacyPriceMap.scale 必须为正数", ErrInvalidPolicy)
	}
	for src, w := range cfg.ScoreSourceWeights {
		if isInvalidFloat(w) || w < 0 || w > 1 {
			return fmt.Errorf("%w: scoreSourceWeights[%q] 必须在 [0, 1] 内", ErrInvalidPolicy, src)
		}
	}
	return nil
}

// ComputePolicyHash 基于策略规则内容计算稳定的 SHA-256 摘要，忽略已存哈希与审计备注。
func ComputePolicyHash(cfg api.SelectionPolicyConfig) string {
	type hashPayload struct {
		Version              int                                  `json:"version"`
		Name                 string                               `json:"name,omitempty"`
		BaselineTotal        float64                              `json:"baselineTotal"`
		Enabled              bool                                 `json:"enabled"`
		Weights              api.SelectionObjectiveWeights        `json:"weights"`
		Categories           map[string]api.CategorySelectionRule `json:"categories,omitempty"`
		DefaultCategory      api.CategorySelectionRule            `json:"defaultCategory"`
		Feedback             api.FeedbackCorrectionPolicy         `json:"feedback"`
		Retry                api.RetryEscalationPolicy            `json:"retry"`
		LegacyPriceMap       api.LegacyPriceMapping               `json:"legacyPriceMap"`
		ScoreSourceWeights   map[string]float64                   `json:"scoreSourceWeights,omitempty"`
		AllowEstimatedScores bool                                 `json:"allowEstimatedScores"`
	}
	payload := hashPayload{
		Version:              cfg.Version,
		Name:                 cfg.Name,
		BaselineTotal:        cfg.BaselineTotal,
		Enabled:              cfg.Enabled,
		Weights:              cfg.Weights,
		Categories:           cfg.Categories,
		DefaultCategory:      cfg.DefaultCategory,
		Feedback:             cfg.Feedback,
		Retry:                cfg.Retry,
		LegacyPriceMap:       cfg.LegacyPriceMap,
		ScoreSourceWeights:   cfg.ScoreSourceWeights,
		AllowEstimatedScores: cfg.AllowEstimatedScores,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ResolveCategoryRule 按任务类别匹配规则，精确优先、其次忽略大小写，未命中时回退默认类别。
func ResolveCategoryRule(cfg api.SelectionPolicyConfig, facts api.TaskFacts) (api.CategorySelectionRule, string) {
	cat := strings.TrimSpace(facts.Category)
	if cat != "" {
		if rule, ok := cfg.Categories[cat]; ok {
			return normalizeCategoryRule(rule, cfg.DefaultCategory, cfg.BaselineTotal), cat
		}
		keys := make([]string, 0, len(cfg.Categories))
		for k := range cfg.Categories {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if strings.EqualFold(strings.TrimSpace(k), cat) {
				return normalizeCategoryRule(cfg.Categories[k], cfg.DefaultCategory, cfg.BaselineTotal), k
			}
		}
	}
	matched := cfg.DefaultCategory.Category
	if matched == "" {
		matched = "default"
	}
	return normalizeCategoryRule(cfg.DefaultCategory, cfg.DefaultCategory, cfg.BaselineTotal), matched
}

// ResolveMetricWeights 确定本次任务使用的归一化指标权重（权重之和为 1）。
func ResolveMetricWeights(rule api.CategorySelectionRule, facts api.TaskFacts) map[string]float64 {
	raw := rule.MetricWeights
	if len(raw) == 0 {
		raw = DefaultMetricWeights(facts.TaskType)
	}
	return normalizeWeightMap(raw)
}

// ValidateTaskFacts 校验任务特征的数值范围与枚举合法性。
func ValidateTaskFacts(facts api.TaskFacts) error {
	if facts.Granularity != nil && (*facts.Granularity < 1 || *facts.Granularity > 8) {
		return fmt.Errorf("%w: granularity 必须在 1..8 之间，实际为 %d", ErrInvalidTaskFacts, *facts.Granularity)
	}
	if facts.ScopeFileCount != nil && *facts.ScopeFileCount < 0 {
		return fmt.Errorf("%w: scopeFileCount 不能为负，实际为 %d", ErrInvalidTaskFacts, *facts.ScopeFileCount)
	}
	if facts.Complexity != nil && (isInvalidFloat(*facts.Complexity) || *facts.Complexity < 0) {
		return fmt.Errorf("%w: complexity 必须为非负有限数", ErrInvalidTaskFacts)
	}
	if facts.SpecClarity != nil && (isInvalidFloat(*facts.SpecClarity) || *facts.SpecClarity < 0 || *facts.SpecClarity > 1) {
		return fmt.Errorf("%w: specClarity 必须在 [0, 1] 之间", ErrInvalidTaskFacts)
	}
	switch strings.ToLower(strings.TrimSpace(facts.Difficulty)) {
	case "", api.TaskDifficultyTrivial, api.TaskDifficultyLow, api.TaskDifficultyMedium,
		api.TaskDifficultyHigh, api.TaskDifficultyExtreme:
	default:
		return fmt.Errorf("%w: 未知 difficulty 取值 %q", ErrInvalidTaskFacts, facts.Difficulty)
	}
	switch strings.ToLower(strings.TrimSpace(facts.Importance)) {
	case "", api.TaskImportanceLow, api.TaskImportanceNormal, api.TaskImportanceHigh, api.TaskImportanceCritical:
	default:
		return fmt.Errorf("%w: 未知 importance 取值 %q", ErrInvalidTaskFacts, facts.Importance)
	}
	switch strings.ToLower(strings.TrimSpace(facts.RiskLevel)) {
	case "", api.TaskRiskLow, api.TaskRiskNormal, api.TaskRiskHigh, api.TaskRiskCritical:
	default:
		return fmt.Errorf("%w: 未知 riskLevel 取值 %q", ErrInvalidTaskFacts, facts.RiskLevel)
	}
	return nil
}

// EvaluateTaskRequirements 基于策略与客观任务特征推导能力门槛、单任务独立预算与超额上限。
// 计算顺序：类别基分 + 范围修正 + 粒度修正 + 依赖修正 + 设计修正 + 参考实现修正 + 受限主观修正，
// 并按策略配置限制主观难度带来的抬升。
func EvaluateTaskRequirements(cfg api.SelectionPolicyConfig, facts api.TaskFacts, escalationLevel int) (RequirementBreakdown, error) {
	policy := NormalizePolicy(cfg)
	if err := ValidatePolicy(policy); err != nil {
		return RequirementBreakdown{}, err
	}
	if err := ValidateTaskFacts(facts); err != nil {
		return RequirementBreakdown{}, err
	}

	rule, matchedRule := ResolveCategoryRule(policy, facts)
	weights := ResolveMetricWeights(rule, facts)
	reqCaps := mergeStringSets(rule.RequiredCapabilities, facts.RequiredCapabilities)

	out := RequirementBreakdown{
		Category:             strings.TrimSpace(facts.Category),
		MatchedRule:          matchedRule,
		MetricWeights:        weights,
		RequiredCapabilities: reqCaps,
		CategoryBase:         rule.BaseThreshold,
		BaseBudget:           rule.BaseBudget,
	}
	out.Reasons = append(out.Reasons, fmt.Sprintf("类别规则=%s，基分门槛=%.2f", matchedRule, rule.BaseThreshold))

	// 1. 客观范围修正（文件数与跨模块）
	crossModule := facts.CrossModule != nil && *facts.CrossModule
	if facts.ScopeFileCount != nil {
		n := *facts.ScopeFileCount
		switch {
		case n > 20:
			out.ScopeDelta += 8.0
		case n > 10:
			out.ScopeDelta += 6.0
		case n >= 6:
			out.ScopeDelta += 4.0
		case n >= 3:
			out.ScopeDelta += 2.0
		}
	}
	if crossModule {
		out.ScopeDelta += 4.0
	}
	if out.ScopeDelta != 0 {
		out.Reasons = append(out.Reasons, fmt.Sprintf("范围修正=%+.2f", out.ScopeDelta))
	}

	// 2. 粒度修正（沿用原脚本 1..8 梯度，但在客观范围极小且禁主观升档时约束超额抬升）
	lowObjectiveScope := facts.ScopeFileCount != nil && *facts.ScopeFileCount <= 2 && !crossModule && len(facts.Dependencies) == 0
	if facts.Granularity != nil {
		gDelta := granularityThresholdDelta(*facts.Granularity)
		if gDelta > 0 && lowObjectiveScope && !rule.AllowSubjectiveEscalation {
			capVal := math.Max(0, rule.MaxSubjectiveBoost)
			if capVal < 4.0 {
				capVal = 4.0
			}
			if gDelta > capVal {
				out.Warnings = append(out.Warnings, fmt.Sprintf("小范围任务粒度 %d 触发升档限幅（%.2f -> %.2f）", *facts.Granularity, gDelta, capVal))
				gDelta = capVal
			}
		}
		out.GranularityDelta = gDelta
		if out.GranularityDelta != 0 {
			out.Reasons = append(out.Reasons, fmt.Sprintf("粒度(%d)修正=%+.2f", *facts.Granularity, out.GranularityDelta))
		}
	}

	// 3. 依赖修正
	if depCount := countNonEmpty(facts.Dependencies); depCount > 0 {
		step := rule.DependencyBoost
		if step <= 0 {
			step = DefaultDependencyBoost
		}
		out.DependencyDelta = math.Min(float64(depCount)*step, 4*step)
		out.Reasons = append(out.Reasons, fmt.Sprintf("依赖(%d项)修正=%+.2f", depCount, out.DependencyDelta))
	}

	// 4. 设计与风险/严格验证修正
	switch strings.ToLower(strings.TrimSpace(facts.TaskType)) {
	case FocusGreenfield, "design", "architecture":
		out.DesignDelta += 3.0
	case "refactor", "migration":
		out.DesignDelta += 2.0
	}
	if facts.SpecClarity != nil && *facts.SpecClarity < 0.7 {
		out.DesignDelta += math.Min((0.7-*facts.SpecClarity)*10.0, 4.0)
	}
	if facts.VerificationStrict != nil && *facts.VerificationStrict {
		out.DesignDelta += 2.0
	}
	switch strings.ToLower(strings.TrimSpace(facts.RiskLevel)) {
	case api.TaskRiskHigh:
		out.DesignDelta += 2.0
	case api.TaskRiskCritical:
		out.DesignDelta += 4.0
	}
	if hasAnyTag(facts.Tags, "first", "category_first") {
		out.DesignDelta += 4.0
	}
	if out.DesignDelta != 0 {
		out.Reasons = append(out.Reasons, fmt.Sprintf("设计/风险修正=%+.2f", out.DesignDelta))
	}

	// 5. 参考实现修正（有参考实现可适度降低门槛）
	refFiles := countNonEmpty(facts.ReferenceFiles)
	hasRef := false
	if facts.HasReferenceImpl != nil {
		hasRef = *facts.HasReferenceImpl
		if !hasRef && refFiles > 0 {
			out.Warnings = append(out.Warnings, "任务声明无参考实现但附带了参考文件，按显式声明不折减")
		}
	} else if refFiles > 0 {
		hasRef = true
	}
	if hasRef {
		discount := rule.ReferenceDiscount
		if discount <= 0 {
			discount = DefaultReferenceDiscount
		}
		if refFiles >= 2 {
			discount *= 1.25
		}
		out.ReferenceDelta = -discount
		out.Reasons = append(out.Reasons, fmt.Sprintf("参考实现修正=%+.2f", out.ReferenceDelta))
	}

	// 6. 主观难度/复杂度修正（严格限制主观抬升）
	rawSubj := computeRawSubjectiveDelta(facts, rule.DifficultyThresholdScale)
	out.RawSubjectiveDelta = rawSubj
	appliedSubj := rawSubj
	if appliedSubj > 0 {
		var maxUp float64
		if rule.AllowSubjectiveEscalation {
			maxUp = rule.MaxSubjectiveBoost
			if maxUp <= 0 {
				maxUp = DefaultMaxSubjectiveBoost
			}
		} else {
			maxUp = math.Max(0, rule.MaxSubjectiveBoost)
		}
		if appliedSubj > maxUp {
			appliedSubj = maxUp
			out.SubjectiveClamped = true
			out.Warnings = append(out.Warnings, fmt.Sprintf("主观难度抬升被限制（原 %+.2f -> 实 %+.2f）", rawSubj, appliedSubj))
		}
	} else if appliedSubj < -10.0 {
		appliedSubj = -10.0
		out.SubjectiveClamped = true
	}
	out.SubjectiveDelta = appliedSubj
	if out.SubjectiveDelta != 0 || out.SubjectiveClamped {
		out.Reasons = append(out.Reasons, fmt.Sprintf("主观难度修正=%+.2f(原始=%+.2f)", out.SubjectiveDelta, out.RawSubjectiveDelta))
	}

	// 7. 重试升档门槛步进（受 Retry.MaxEscalations 与 MaxThresholdStep 约束）
	if escalationLevel > 0 && policy.Retry.MaxThresholdStep > 0 {
		effLevel := escalationLevel
		if policy.Retry.MaxEscalations > 0 && effLevel > policy.Retry.MaxEscalations {
			effLevel = policy.Retry.MaxEscalations
		}
		out.AttemptThresholdDelta = float64(effLevel) * policy.Retry.MaxThresholdStep
		out.Reasons = append(out.Reasons, fmt.Sprintf("重试升档门槛步进=%+.2f", out.AttemptThresholdDelta))
	}

	maxThreshold := rule.MaxThreshold
	if maxThreshold <= 0 {
		maxThreshold = 95.0
	}
	rawThreshold := out.CategoryBase + out.ScopeDelta + out.GranularityDelta +
		out.DependencyDelta + out.DesignDelta + out.ReferenceDelta +
		out.SubjectiveDelta + out.AttemptThresholdDelta
	out.Threshold = clampFloat(rawThreshold, 0, maxThreshold)

	// 8. 单任务独立预算与超额上限（按基准总量 100 口径，不因批次或次数扣减）
	impScale := rule.ImportanceBudgetScale
	if impScale <= 0 {
		impScale = 1.0
	}
	impMult := 1.0
	switch strings.ToLower(strings.TrimSpace(facts.Importance)) {
	case api.TaskImportanceLow:
		impMult = 0.75
	case api.TaskImportanceHigh:
		impMult = 1.0 + 0.5*impScale
	case api.TaskImportanceCritical:
		impMult = 1.0 + 1.0*impScale
	}
	out.ImportanceMultiplier = impMult

	scopeRiskMult := 1.0
	if crossModule || (facts.ScopeFileCount != nil && *facts.ScopeFileCount >= 6) {
		scopeRiskMult += 0.15
	}
	switch strings.ToLower(strings.TrimSpace(facts.RiskLevel)) {
	case api.TaskRiskHigh:
		scopeRiskMult += 0.15
	case api.TaskRiskCritical:
		scopeRiskMult += 0.30
	}
	out.ScopeRiskMultiplier = scopeRiskMult

	maxBudget := rule.MaxBudget
	if maxBudget <= 0 || maxBudget > policy.BaselineTotal {
		maxBudget = policy.BaselineTotal
	}
	out.Budget = clampFloat(rule.BaseBudget*impMult*scopeRiskMult, 0.01, maxBudget)

	overrunRatio := math.Max(0, policy.Retry.MaxBudgetOverrunRatio)
	escalationCap := out.Budget * (1.0 + overrunRatio)
	if escalationCap > maxBudget {
		escalationCap = maxBudget
	}
	if escalationCap > policy.BaselineTotal {
		escalationCap = policy.BaselineTotal
	}
	if escalationCap < out.Budget {
		escalationCap = out.Budget
	}
	out.EscalationCap = escalationCap

	out.Reasons = append(out.Reasons, fmt.Sprintf("最终门槛=%.2f，单任务预算=%.2f，超额上限=%.2f", out.Threshold, out.Budget, out.EscalationCap))
	return out, nil
}

// ResolveRelativeCost 解析候选的归一化相对成本；已知正小数优先，缺省时按显式旧价映射折算并保留原值。
func ResolveRelativeCost(cost api.RelativeCost, legacyPrice *int, mapping api.LegacyPriceMapping) api.RelativeCost {
	out := cost
	if cost.Amount != nil {
		v := *cost.Amount
		out.Amount = &v
	}
	if cost.LegacyPrice != nil {
		v := *cost.LegacyPrice
		out.LegacyPrice = &v
	}
	if out.Known && out.Amount != nil && !isInvalidFloat(*out.Amount) && *out.Amount > 0 {
		return out
	}
	lp := out.LegacyPrice
	if lp == nil {
		lp = legacyPrice
	}
	if lp != nil && *lp > 0 && !isInvalidFloat(mapping.Scale) && mapping.Scale > 0 {
		orig := *lp
		amt := float64(orig) * mapping.Scale
		if !isInvalidFloat(amt) && amt > 0 {
			out.Amount = &amt
			out.Known = true
			if mapping.PreserveOriginal {
				out.LegacyPrice = &orig
			}
			if out.Unit == "" && mapping.BaselineTotal > 0 {
				out.Unit = fmt.Sprintf("baseline_%g", mapping.BaselineTotal)
			}
			if out.Source == "" {
				out.Source = "legacy_mapped"
			}
			if out.SourceNote == "" && mapping.Formula != "" {
				out.SourceNote = mapping.Formula
			}
			return out
		}
	}
	out.Known = false
	out.Amount = nil
	return out
}

// SampleGateCount 返回用于门槛与限幅分档判定的同类有效任务数。
// 优先使用已按任务去重且排除弱参考的 DistinctTasks；若已存在归因样本但 DistinctTasks 为 0（如仅弱参考），返回 0；
// 仅在旧摘要未填 DistinctTasks 与 AttributedCount 时回退至向下取整的 EffectiveSamples。
func SampleGateCount(samples api.EffectiveSampleSummary) int {
	if samples.DistinctTasks > 0 {
		return samples.DistinctTasks
	}
	if samples.AttributedCount > 0 {
		return 0
	}
	if isInvalidFloat(samples.EffectiveSamples) || samples.EffectiveSamples <= 0 {
		return 0
	}
	return int(math.Floor(samples.EffectiveSamples + floatEpsilon))
}

// CorrectionCapForSamples 统一按同类有效任务数判定分档限幅与分档标签，供反馈修正、排序与榜单共用。
func CorrectionCapForSamples(fb api.FeedbackCorrectionPolicy, samples api.EffectiveSampleSummary) (float64, string) {
	gateCount := SampleGateCount(samples)
	if gateCount <= 0 {
		return 0, bucketLabelFor(fb.Buckets, 0)
	}
	return BucketMaxDelta(fb, float64(gateCount))
}

// BucketMaxDelta 按样本计数（向下取整）和策略分档配置返回修正分上限与分档标签。
// 历史反馈门槛判定应传入同类有效任务数而非衰减后权重和。
func BucketMaxDelta(fb api.FeedbackCorrectionPolicy, effectiveSamples float64) (float64, string) {
	if isInvalidFloat(effectiveSamples) || effectiveSamples <= 0 {
		return 0, bucketLabelFor(fb.Buckets, 0)
	}
	n := int(math.Floor(effectiveSamples + floatEpsilon))
	if n < fb.MinSamples {
		return 0, bucketLabelFor(fb.Buckets, n)
	}
	buckets := fb.Buckets
	if len(buckets) == 0 {
		buckets = api.DefaultSampleCapBuckets()
	}
	for _, b := range buckets {
		if n < b.MinSamples {
			continue
		}
		if b.MaxSamples == nil || n <= *b.MaxSamples {
			return math.Max(0, b.MaxDelta), b.Label
		}
	}
	// 若有效样本高于最后一个有上限的分档，取最高分档。
	last := buckets[len(buckets)-1]
	return math.Max(0, last.MaxDelta), last.Label
}

// CandidateKeyString 生成候选的规范、稳定唯一键，用于排序平局决胜、修正匹配和支配溯源。
func CandidateKeyString(k api.ModelCandidateKey) string {
	parts := []string{
		strings.TrimSpace(k.Executor),
		strings.TrimSpace(k.Provider),
		strings.TrimSpace(k.AccountID),
		strings.TrimSpace(k.ModelFamily),
		strings.TrimSpace(k.ModelID),
		strings.TrimSpace(k.TierName),
		strings.TrimSpace(k.Reasoning),
		strings.TrimSpace(k.Version),
		strings.TrimSpace(k.Coord),
	}
	return strings.Join(parts, "|")
}

// CandidateDisplayName 返回便于阅读的候选短标识，不包含任何模型名硬编码。
func CandidateDisplayName(k api.ModelCandidateKey) string {
	exec := strings.TrimSpace(k.Executor)
	tier := strings.TrimSpace(k.TierName)
	model := strings.TrimSpace(k.ModelID)
	coord := strings.TrimSpace(k.Coord)
	switch {
	case exec != "" && tier != "":
		return exec + "/" + tier
	case exec != "" && model != "":
		return exec + "/" + model
	case coord != "":
		return coord
	case tier != "":
		return tier
	case model != "":
		return model
	default:
		return CandidateKeyString(k)
	}
}

// CandidatePoolKey 推导候选所属额度/渠道池标识，用于同池支配比较。
// 显式 Pool 优先；未指定时按 (Executor, Provider, AccountID) 归一化组合，
// 保持不同宿主或不同账号相互独立，同一宿主同账号下各档位归入同池。
func CandidatePoolKey(k api.ModelCandidateKey, explicitPool string) string {
	if p := strings.ToLower(strings.TrimSpace(explicitPool)); p != "" {
		return p
	}
	exec := strings.ToLower(strings.TrimSpace(k.Executor))
	prov := strings.ToLower(strings.TrimSpace(k.Provider))
	acct := strings.ToLower(strings.TrimSpace(k.AccountID))
	return exec + "|" + prov + "|" + acct
}

func isZeroPolicy(cfg api.SelectionPolicyConfig) bool {
	return cfg.Version == 0 &&
		cfg.Name == "" &&
		cfg.BaselineTotal == 0 &&
		!cfg.Enabled &&
		cfg.Weights == (api.SelectionObjectiveWeights{}) &&
		len(cfg.Categories) == 0 &&
		cfg.DefaultCategory.BaseThreshold == 0 &&
		cfg.DefaultCategory.BaseBudget == 0 &&
		len(cfg.ScoreSourceWeights) == 0
}

func clonePolicy(cfg api.SelectionPolicyConfig) api.SelectionPolicyConfig {
	out := cfg
	if cfg.Categories != nil {
		out.Categories = make(map[string]api.CategorySelectionRule, len(cfg.Categories))
		for k, v := range cfg.Categories {
			out.Categories[k] = cloneCategoryRule(v)
		}
	}
	out.DefaultCategory = cloneCategoryRule(cfg.DefaultCategory)
	if cfg.Feedback.Buckets != nil {
		out.Feedback.Buckets = make([]api.SampleCapBucket, len(cfg.Feedback.Buckets))
		for i, b := range cfg.Feedback.Buckets {
			if b.MaxSamples != nil {
				v := *b.MaxSamples
				b.MaxSamples = &v
			}
			out.Feedback.Buckets[i] = b
		}
	}
	if cfg.Feedback.GradeWeights != nil {
		out.Feedback.GradeWeights = maps.Clone(cfg.Feedback.GradeWeights)
	}
	if cfg.Feedback.CountedResponsibilities != nil {
		out.Feedback.CountedResponsibilities = slices.Clone(cfg.Feedback.CountedResponsibilities)
	}
	if cfg.ScoreSourceWeights != nil {
		out.ScoreSourceWeights = maps.Clone(cfg.ScoreSourceWeights)
	}
	return out
}

func cloneCategoryRule(rule api.CategorySelectionRule) api.CategorySelectionRule {
	out := rule
	if rule.MetricWeights != nil {
		out.MetricWeights = maps.Clone(rule.MetricWeights)
	}
	if rule.RequiredCapabilities != nil {
		out.RequiredCapabilities = slices.Clone(rule.RequiredCapabilities)
	}
	return out
}

func normalizeCategoryRule(rule, fallback api.CategorySelectionRule, baselineTotal float64) api.CategorySelectionRule {
	out := cloneCategoryRule(rule)
	if out.BaseThreshold <= 0 {
		if fallback.BaseThreshold > 0 {
			out.BaseThreshold = fallback.BaseThreshold
		} else {
			out.BaseThreshold = 60
		}
	}
	if out.MaxThreshold <= 0 {
		if fallback.MaxThreshold > 0 {
			out.MaxThreshold = fallback.MaxThreshold
		} else {
			out.MaxThreshold = 95
		}
	}
	if out.MaxThreshold < out.BaseThreshold {
		out.MaxThreshold = out.BaseThreshold
	}
	if out.BaseBudget <= 0 {
		if fallback.BaseBudget > 0 {
			out.BaseBudget = fallback.BaseBudget
		} else {
			out.BaseBudget = 10
		}
	}
	if out.MaxBudget <= 0 {
		if fallback.MaxBudget > 0 {
			out.MaxBudget = fallback.MaxBudget
		} else {
			out.MaxBudget = baselineTotal
		}
	}
	if out.MaxBudget < out.BaseBudget {
		out.MaxBudget = out.BaseBudget
	}
	if out.DifficultyThresholdScale <= 0 {
		if fallback.DifficultyThresholdScale > 0 {
			out.DifficultyThresholdScale = fallback.DifficultyThresholdScale
		} else {
			out.DifficultyThresholdScale = 1.0
		}
	}
	if out.ImportanceBudgetScale <= 0 {
		if fallback.ImportanceBudgetScale > 0 {
			out.ImportanceBudgetScale = fallback.ImportanceBudgetScale
		} else {
			out.ImportanceBudgetScale = 1.0
		}
	}
	if len(out.MetricWeights) == 0 && len(fallback.MetricWeights) > 0 {
		out.MetricWeights = maps.Clone(fallback.MetricWeights)
	}
	return out
}

func validateObjectiveWeights(w api.SelectionObjectiveWeights) error {
	vals := []struct {
		name string
		val  float64
	}{
		{"quality", w.Quality},
		{"cost", w.Cost},
		{"trackRecord", w.TrackRecord},
		{"latency", w.Latency},
	}
	sum := 0.0
	for _, item := range vals {
		if isInvalidFloat(item.val) || item.val < 0 {
			return fmt.Errorf("%w: weights.%s 不能为负或非法值", ErrInvalidPolicy, item.name)
		}
		sum += item.val
	}
	if sum <= 0 {
		return fmt.Errorf("%w: 综合目标权重之和必须大于 0", ErrInvalidPolicy)
	}
	return nil
}

func validateCategoryRule(name string, r api.CategorySelectionRule, baselineTotal float64) error {
	if isInvalidFloat(r.BaseThreshold) || r.BaseThreshold < 0 || r.BaseThreshold > 100 {
		return fmt.Errorf("%w: 类别 %s 的 baseThreshold 必须在 [0, 100] 内", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.MaxThreshold) || r.MaxThreshold < 0 || r.MaxThreshold > 100 {
		return fmt.Errorf("%w: 类别 %s 的 maxThreshold 必须在 [0, 100] 内", ErrInvalidPolicy, name)
	}
	if r.MaxThreshold > 0 && r.MaxThreshold < r.BaseThreshold {
		return fmt.Errorf("%w: 类别 %s 的 maxThreshold 不能小于 baseThreshold", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.BaseBudget) || r.BaseBudget <= 0 {
		return fmt.Errorf("%w: 类别 %s 的 baseBudget 必须为正数", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.MaxBudget) || r.MaxBudget < 0 {
		return fmt.Errorf("%w: 类别 %s 的 maxBudget 不能为负", ErrInvalidPolicy, name)
	}
	if r.MaxBudget > 0 && r.MaxBudget < r.BaseBudget {
		return fmt.Errorf("%w: 类别 %s 的 maxBudget 不能小于 baseBudget", ErrInvalidPolicy, name)
	}
	if r.BaseBudget > baselineTotal {
		return fmt.Errorf("%w: 类别 %s 的 baseBudget 不能超过 baselineTotal", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.DifficultyThresholdScale) || r.DifficultyThresholdScale < 0 {
		return fmt.Errorf("%w: 类别 %s 的 difficultyThresholdScale 不能为负", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.ImportanceBudgetScale) || r.ImportanceBudgetScale < 0 {
		return fmt.Errorf("%w: 类别 %s 的 importanceBudgetScale 不能为负", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.ReferenceDiscount) || r.ReferenceDiscount < 0 {
		return fmt.Errorf("%w: 类别 %s 的 referenceDiscount 不能为负", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.DependencyBoost) || r.DependencyBoost < 0 {
		return fmt.Errorf("%w: 类别 %s 的 dependencyBoost 不能为负", ErrInvalidPolicy, name)
	}
	if isInvalidFloat(r.MaxSubjectiveBoost) || r.MaxSubjectiveBoost < 0 {
		return fmt.Errorf("%w: 类别 %s 的 maxSubjectiveBoost 不能为负", ErrInvalidPolicy, name)
	}
	for metric, w := range r.MetricWeights {
		if strings.TrimSpace(metric) == "" {
			return fmt.Errorf("%w: 类别 %s 含空指标名", ErrInvalidPolicy, name)
		}
		if isInvalidFloat(w) || w < 0 {
			return fmt.Errorf("%w: 类别 %s 的指标 %s 权重不能为负", ErrInvalidPolicy, name, metric)
		}
	}
	return nil
}

func normalizeWeightMap(raw map[string]float64) map[string]float64 {
	keys := make([]string, 0, len(raw))
	sum := 0.0
	for k, v := range raw {
		nk := strings.TrimSpace(k)
		if nk == "" || isInvalidFloat(v) || v <= 0 {
			continue
		}
		keys = append(keys, nk)
		sum += v
	}
	if sum <= 0 {
		return DefaultMetricWeights(FocusExisting)
	}
	slices.Sort(keys)
	out := make(map[string]float64, len(keys))
	for _, k := range keys {
		out[k] = raw[k] / sum
	}
	return out
}

func granularityThresholdDelta(granularity int) float64 {
	// 以标准粒度 5 为基准，对应原脚本能力下限梯度（1-2:0.40, 3:0.55, 4-5:0.65, 6:0.75, 7:0.85, 8:0.92）。
	switch granularity {
	case 1, 2:
		return -15.0
	case 3:
		return -5.0
	case 4, 5:
		return 0.0
	case 6:
		return 8.0
	case 7:
		return 16.0
	case 8:
		return 24.0
	default:
		return 0.0
	}
}

func computeRawSubjectiveDelta(facts api.TaskFacts, scale float64) float64 {
	if scale <= 0 {
		scale = 1.0
	}
	var sum float64
	var count int
	switch strings.ToLower(strings.TrimSpace(facts.Difficulty)) {
	case api.TaskDifficultyTrivial:
		sum += -6.0
		count++
	case api.TaskDifficultyLow:
		sum += -3.0
		count++
	case api.TaskDifficultyMedium:
		count++
	case api.TaskDifficultyHigh:
		sum += 6.0
		count++
	case api.TaskDifficultyExtreme:
		sum += 12.0
		count++
	}
	if facts.Complexity != nil {
		c := *facts.Complexity
		if c <= 1.0 {
			sum += (c - 0.5) * 12.0
		} else {
			sum += clampFloat((c-5.0)*2.0, -10.0, 12.0)
		}
		count++
	}
	if count == 0 {
		return 0
	}
	return (sum / float64(count)) * scale
}

func bucketLabelFor(buckets []api.SampleCapBucket, n int) string {
	if len(buckets) == 0 {
		buckets = api.DefaultSampleCapBuckets()
	}
	for _, b := range buckets {
		if n >= b.MinSamples && (b.MaxSamples == nil || n <= *b.MaxSamples) {
			return b.Label
		}
	}
	return ""
}

func mergeStringSets(a, b []string) []string {
	seen := make(map[string]struct{}, len(a)+len(b))
	out := make([]string, 0, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, raw := range list {
			item := strings.ToLower(strings.TrimSpace(raw))
			if item == "" {
				continue
			}
			if _, ok := seen[item]; ok {
				continue
			}
			seen[item] = struct{}{}
			out = append(out, item)
		}
	}
	slices.Sort(out)
	return out
}

func countNonEmpty(list []string) int {
	n := 0
	for _, item := range list {
		if strings.TrimSpace(item) != "" {
			n++
		}
	}
	return n
}

func hasAnyTag(tags []string, targets ...string) bool {
	for _, t := range tags {
		nt := strings.ToLower(strings.TrimSpace(t))
		for _, target := range targets {
			if nt == target {
				return true
			}
		}
	}
	return false
}

func isInvalidFloat(v float64) bool {
	return math.IsNaN(v) || math.IsInf(v, 0)
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}
