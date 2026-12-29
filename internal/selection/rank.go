package selection

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// CandidateInput 描述参与单次选型评估的一个模型档位只读快照。
// 选型引擎不维护批次计数，不扣减配额，也不执行任何外部 I/O。
type CandidateInput struct {
	Key                  api.ModelCandidateKey
	Pool                 string
	Readiness            string
	RateLimited          bool
	ExcludedByPolicy     bool
	ExcludedByPolicyNote string
	ExcludedByRetry      bool
	ExcludedByRetryNote  string
	Cost                 api.RelativeCost
	LegacyPrice          *int
	MetricScores         map[string]api.MetricValue
	Capabilities         []string
	LatencyMs            *float64
	LatencyScore         *float64
	SampleSummary        *api.EffectiveSampleSummary
	Correction           *api.ScoreCorrectionDetail
}

// EvaluateRequest 是无副作用选型引擎的完整入参，供真实下发与历史只读模拟共用。
type EvaluateRequest struct {
	Policy               api.SelectionPolicyConfig
	Facts                api.TaskFacts
	Candidates           []CandidateInput
	Corrections          map[string]api.ScoreCorrectionDetail
	DisableFeedback      bool
	EscalationLevel      int
	ExcludeCandidateKeys []string
	ExcludePools         []string
	DecidedAt            int64
	AsOfMs               int64
	Replayed             bool
}

// CandidateFactorBreakdown 保存单个候选在排序阶段的逐项得分与支配关系依据。
type CandidateFactorBreakdown struct {
	CandidateKey        string             `json:"candidateKey"`
	Pool                string             `json:"pool"`
	NormalizedMetrics   map[string]float64 `json:"normalizedMetrics,omitempty"`
	EffectiveMetrics    map[string]float64 `json:"effectiveMetrics,omitempty"`
	QualityScore        float64            `json:"qualityScore"`
	CostScore           float64            `json:"costScore"`
	TrackRecordScore    float64            `json:"trackRecordScore"`
	LatencyScore        float64            `json:"latencyScore"`
	ObjectiveScore      float64            `json:"objectiveScore"`
	ValueRatio          float64            `json:"valueRatio"`
	WithinBudget        bool               `json:"withinBudget"`
	WithinEscalationCap bool               `json:"withinEscalationCap"`
	DominatedBy         string             `json:"dominatedBy,omitempty"`
}

// EvaluateResult 是选型求值的完整输出，包含可持久化快照与各候选逐项依据。
type EvaluateResult struct {
	Snapshot          api.SelectionDecisionSnapshot       `json:"snapshot"`
	Requirements      RequirementBreakdown                `json:"requirements"`
	Breakdowns        map[string]CandidateFactorBreakdown `json:"breakdowns"`
	SelectedBreakdown *CandidateFactorBreakdown           `json:"selectedBreakdown,omitempty"`
}

// CandidateFromExecutorTier 将下发器列表中的模板与档位快照转换为选型输入。
func CandidateFromExecutorTier(template api.ExecutorTemplateItem, tier api.ExecutorTierItem, legacyMap api.LegacyPriceMapping) CandidateInput {
	key := api.ModelCandidateKey{
		Executor:    strings.TrimSpace(template.Name),
		Provider:    strings.TrimSpace(tier.Provider),
		AccountID:   strings.TrimSpace(tier.AccountID),
		ModelFamily: strings.TrimSpace(tier.ModelFamily),
		ModelID:     strings.TrimSpace(tier.ModelID),
		TierName:    strings.TrimSpace(tier.TierName),
		Reasoning:   strings.TrimSpace(tier.Reasoning),
		Version:     strings.TrimSpace(tier.Version),
		Coord:       strings.TrimSpace(tier.Coord),
	}

	metrics := make(map[string]api.MetricValue, len(tier.MetricScores)+3)
	for k, mv := range tier.MetricScores {
		nk := strings.TrimSpace(k)
		if nk != "" {
			metrics[nk] = cloneMetricValue(mv)
		}
	}
	fillLegacyMetric := func(name string, val *float64) {
		if _, exists := metrics[name]; exists {
			return
		}
		if val == nil {
			metrics[name] = api.MetricValue{
				Known:     false,
				Source:    api.MetricScoreSourceMissing,
				UpdatedAt: tier.UpdatedAt,
			}
			return
		}
		src := ""
		if tier.MetricSources != nil {
			src = strings.TrimSpace(tier.MetricSources[name])
		}
		if src == "" {
			src = strings.TrimSpace(tier.ScoreSource)
		}
		if src == "" {
			src = api.MetricScoreSourceUnknown
		}
		v := *val
		metrics[name] = api.MetricValue{
			Value:      &v,
			Known:      true,
			Source:     src,
			SourceNote: tier.ScoreSourceNote,
			UpdatedAt:  tier.UpdatedAt,
		}
	}
	fillLegacyMetric(MetricSWEAtlasQnA, tier.SWEAtlasQnA)
	fillLegacyMetric(MetricTerminalBench, tier.TerminalBench)
	fillLegacyMetric(MetricFrontierCode, tier.FrontierCode)

	var cost api.RelativeCost
	if tier.RelativeCost != nil {
		cost = *tier.RelativeCost
	}
	var legacyPrice *int
	if tier.Price > 0 {
		p := tier.Price
		legacyPrice = &p
	}
	resolvedCost := ResolveRelativeCost(cost, legacyPrice, legacyMap)

	var sampleCopy *api.EffectiveSampleSummary
	if tier.SampleSummary != nil {
		s := *tier.SampleSummary
		sampleCopy = &s
	}

	return CandidateInput{
		Key:           key,
		Pool:          CandidatePoolKey(key, ""),
		Readiness:     strings.TrimSpace(tier.Readiness),
		Cost:          resolvedCost,
		LegacyPrice:   legacyPrice,
		MetricScores:  metrics,
		Capabilities:  slices.Clone(tier.Capabilities),
		SampleSummary: sampleCopy,
	}
}

// CandidateFromCostProfile 将持久化成本配置档案转换为选型输入。
func CandidateFromCostProfile(profile api.SelectionCostProfile, coord string, legacyMap api.LegacyPriceMapping) CandidateInput {
	key := api.ModelCandidateKey{
		Executor:    strings.TrimSpace(profile.Executor),
		Provider:    strings.TrimSpace(profile.Provider),
		AccountID:   strings.TrimSpace(profile.AccountID),
		ModelFamily: strings.TrimSpace(profile.ModelFamily),
		ModelID:     strings.TrimSpace(profile.ModelID),
		TierName:    strings.TrimSpace(profile.TierName),
		Reasoning:   strings.TrimSpace(profile.Reasoning),
		Version:     strings.TrimSpace(profile.Version),
		Coord:       strings.TrimSpace(coord),
	}
	metrics := make(map[string]api.MetricValue, len(profile.MetricScores))
	for k, mv := range profile.MetricScores {
		nk := strings.TrimSpace(k)
		if nk != "" {
			metrics[nk] = cloneMetricValue(mv)
		}
	}
	return CandidateInput{
		Key:          key,
		Pool:         CandidatePoolKey(key, ""),
		Readiness:    strings.TrimSpace(profile.Readiness),
		Cost:         ResolveRelativeCost(profile.RelativeCost, profile.RelativeCost.LegacyPrice, legacyMap),
		MetricScores: metrics,
		Capabilities: slices.Clone(profile.Capabilities),
	}
}

type evaluatedCandidate struct {
	input          CandidateInput
	canonicalKey   string
	displayName    string
	pool           string
	caps           map[string]struct{}
	decision       api.CandidateDecision
	breakdown      CandidateFactorBreakdown
	rawScores      map[string]float64
	normScores     map[string]float64
	effScores      map[string]float64
	preBudgetOK    bool
	withinBudget   bool
	withinEscCap   bool
	dominated      bool
	trackSamplesOK bool
}

// Evaluate 执行无副作用的多指标规则求值与候选排序。
// 相同策略、任务特征、候选快照与修正输入下结果完全确定，与候选切片输入顺序无关。
func Evaluate(req EvaluateRequest) (EvaluateResult, error) {
	policy := NormalizePolicy(req.Policy)
	reqs, err := EvaluateTaskRequirements(policy, req.Facts, req.EscalationLevel)
	if err != nil {
		return EvaluateResult{}, err
	}

	factsCopy := cloneTaskFacts(req.Facts)
	threshold := reqs.Threshold
	budget := reqs.Budget
	escCap := reqs.EscalationCap

	snapshot := api.SelectionDecisionSnapshot{
		SelectionMode:     api.SelectionModeAuto,
		PolicyVersion:     policy.Version,
		PolicyHash:        policy.PolicyHash,
		DecidedAt:         req.DecidedAt,
		AsOfMs:            req.AsOfMs,
		Threshold:         floatPtr(threshold),
		Budget:            floatPtr(budget),
		EscalationCap:     floatPtr(escCap),
		TaskFactsSnapshot: &factsCopy,
		Candidates:        make([]api.CandidateDecision, 0, len(req.Candidates)),
		Replayed:          req.Replayed,
	}

	if len(req.Candidates) == 0 {
		snapshot.NoCandidateReason = "没有可供评估的模型候选"
		snapshot.Reason = snapshot.NoCandidateReason
		return EvaluateResult{
			Snapshot:     snapshot,
			Requirements: reqs,
			Breakdowns:   map[string]CandidateFactorBreakdown{},
		}, nil
	}

	metricKeys := sortedMapKeys(reqs.MetricWeights)
	excludedKeySet := buildNormalizedSet(req.ExcludeCandidateKeys)
	excludedPoolSet := buildNormalizedSet(req.ExcludePools)

	// 1. 标准化各候选状态、能力集合与成本，与输入顺序无关。
	items := make([]*evaluatedCandidate, len(req.Candidates))
	for i, c := range req.Candidates {
		ck := CandidateKeyString(c.Key)
		pool := CandidatePoolKey(c.Key, c.Pool)
		cost := ResolveRelativeCost(c.Cost, c.LegacyPrice, policy.LegacyPriceMap)
		capSet := buildNormalizedSet(c.Capabilities)

		ec := &evaluatedCandidate{
			input:        c,
			canonicalKey: ck,
			displayName:  CandidateDisplayName(c.Key),
			pool:         pool,
			caps:         capSet,
			rawScores:    make(map[string]float64, len(metricKeys)),
			normScores:   make(map[string]float64, len(metricKeys)),
			effScores:    make(map[string]float64, len(metricKeys)),
			decision: api.CandidateDecision{
				Candidate:     c.Key,
				Eligible:      true,
				Readiness:     strings.TrimSpace(c.Readiness),
				Cost:          cost,
				MetricSources: make(map[string]string, len(metricKeys)),
				Threshold:     floatPtr(threshold),
				Budget:        floatPtr(budget),
			},
			breakdown: CandidateFactorBreakdown{
				CandidateKey:      ck,
				Pool:              pool,
				NormalizedMetrics: make(map[string]float64, len(metricKeys)),
				EffectiveMetrics:  make(map[string]float64, len(metricKeys)),
			},
		}

		// 可用状态与显式排除检查
		checkAvailability(ec, excludedKeySet, excludedPoolSet)
		// 必要能力检查
		checkRequiredCapabilities(ec, reqs.RequiredCapabilities)
		// 相对成本检查
		if !cost.Known || cost.Amount == nil || isInvalidFloat(*cost.Amount) || *cost.Amount <= 0 {
			addExclusion(ec, api.ExclusionReasonMissingCost, "缺少有效的相对成本（须为正小数）")
		}

		items[i] = ec
	}

	// 2. 计算各指标归一化基准（沿用原脚本：优先取就绪档位最高分，避免被不可用档位拉偏）。
	tops := computeMetricTops(items, metricKeys, policy.AllowEstimatedScores)

	// 3. 逐候选归一化评分、区分缺分与估算，并应用 S06 有界修正后再判门槛。
	for _, ec := range items {
		evaluateCandidateScore(ec, metricKeys, reqs.MetricWeights, tops, policy, req)
		if ec.decision.ScoreKnown && ec.decision.FinalScore != nil {
			if *ec.decision.FinalScore+floatEpsilon < threshold {
				addExclusion(ec, api.ExclusionReasonBelowThreshold,
					fmt.Sprintf("有效分 %.2f 低于任务门槛 %.2f", *ec.decision.FinalScore, threshold))
			}
		}
		if ec.decision.FinalScore != nil && ec.decision.Cost.Known && ec.decision.Cost.Amount != nil && *ec.decision.Cost.Amount > 0 {
			vr := *ec.decision.FinalScore / *ec.decision.Cost.Amount
			ec.decision.ValueRatio = floatPtr(vr)
			ec.breakdown.ValueRatio = vr
		}
		ec.preBudgetOK = len(ec.decision.ExcludedReasons) == 0
		if ec.preBudgetOK && ec.decision.Cost.Known && ec.decision.Cost.Amount != nil {
			amt := *ec.decision.Cost.Amount
			ec.withinBudget = amt <= budget+floatEpsilon
			ec.withinEscCap = amt <= escCap+floatEpsilon
			ec.breakdown.WithinBudget = ec.withinBudget
			ec.breakdown.WithinEscalationCap = ec.withinEscCap
		}
	}

	// 4. 按单任务预算与策略超额上限判定预算资格（不扣减全局或批次余额）。
	hasWithinBudget := false
	hasWithinEscCap := false
	for _, ec := range items {
		if !ec.preBudgetOK {
			continue
		}
		if ec.withinBudget {
			hasWithinBudget = true
		}
		if ec.withinEscCap {
			hasWithinEscCap = true
		}
	}

	activeBudgetLimit := budget
	if !hasWithinBudget && hasWithinEscCap && escCap > budget+floatEpsilon {
		snapshot.Escalated = true
		activeBudgetLimit = escCap
	}

	eligible := make([]*evaluatedCandidate, 0, len(items))
	for _, ec := range items {
		if !ec.preBudgetOK {
			ec.decision.Eligible = false
			continue
		}
		amt := *ec.decision.Cost.Amount
		if amt > activeBudgetLimit+floatEpsilon {
			if snapshot.Escalated {
				addExclusion(ec, api.ExclusionReasonOverBudget,
					fmt.Sprintf("相对成本 %.4g 超过单任务预算 %.4g 与策略超额上限 %.4g", amt, budget, escCap))
			} else {
				addExclusion(ec, api.ExclusionReasonOverBudget,
					fmt.Sprintf("相对成本 %.4g 超过单任务预算 %.4g", amt, budget))
			}
			ec.decision.Eligible = false
			continue
		}
		ec.decision.Eligible = true
		eligible = append(eligible, ec)
	}

	// 5. 计算合格候选的多目标分项得分（质量、成本、实绩、时效），用于排序与同池支配依据。
	scoreEligibleObjectives(eligible, policy)

	// 6. 同池严格支配检查：同池、可用与能力条件相同时，排除各项有效能力更低且更贵的档位。
	markSamePoolDominated(eligible, metricKeys, policy)

	// 重新收集未被支配的合格候选并基于最终合格集重算归一化客观指标与排序。
	finalEligible := make([]*evaluatedCandidate, 0, len(eligible))
	for _, ec := range eligible {
		if !ec.dominated {
			finalEligible = append(finalEligible, ec)
		}
	}
	scoreEligibleObjectives(finalEligible, policy)

	// 7. 对最终合格候选执行确定性全序排序（与输入顺序完全无关）。
	slices.SortFunc(finalEligible, compareEligible)
	for i, ec := range finalEligible {
		ec.decision.Rank = i + 1
		ec.decision.Reason = buildEligibleReason(ec, snapshot.Escalated)
	}

	// 补齐不合格候选的说明理由，并按确定性顺序汇总全部候选。
	ineligible := make([]*evaluatedCandidate, 0, len(items)-len(finalEligible))
	for _, ec := range items {
		if ec.decision.Eligible {
			continue
		}
		ec.decision.Reason = buildIneligibleReason(ec)
		ineligible = append(ineligible, ec)
	}
	slices.SortFunc(ineligible, compareIneligible)

	breakdowns := make(map[string]CandidateFactorBreakdown, len(items))
	for _, ec := range finalEligible {
		snapshot.Candidates = append(snapshot.Candidates, ec.decision)
		breakdowns[ec.canonicalKey] = ec.breakdown
	}
	for _, ec := range ineligible {
		snapshot.Candidates = append(snapshot.Candidates, ec.decision)
		breakdowns[ec.canonicalKey] = ec.breakdown
	}

	var selectedBreakdown *CandidateFactorBreakdown
	if len(finalEligible) > 0 {
		best := finalEligible[0]
		keyCopy := best.decision.Candidate
		costCopy := best.decision.Cost
		snapshot.Selected = &keyCopy
		snapshot.SelectedBaseScore = copyFloatPtr(best.decision.BaseScore)
		if best.decision.Correction != nil {
			snapshot.SelectedDelta = floatPtr(best.decision.Correction.Delta)
		} else {
			snapshot.SelectedDelta = floatPtr(0)
		}
		snapshot.SelectedFinalScore = copyFloatPtr(best.decision.FinalScore)
		snapshot.SelectedCost = &costCopy
		snapshot.Reason = buildSelectionSummary(best, len(finalEligible), reqs, snapshot.Escalated)
		bdCopy := best.breakdown
		selectedBreakdown = &bdCopy
	} else {
		snapshot.NoCandidateReason = buildNoCandidateReason(items, reqs)
		snapshot.Reason = snapshot.NoCandidateReason
	}

	return EvaluateResult{
		Snapshot:          snapshot,
		Requirements:      reqs,
		Breakdowns:        breakdowns,
		SelectedBreakdown: selectedBreakdown,
	}, nil
}

func checkAvailability(ec *evaluatedCandidate, excludedKeys, excludedPools map[string]struct{}) {
	switch strings.ToLower(strings.TrimSpace(ec.input.Readiness)) {
	case ReadinessReady:
		// 正常就绪
	case ReadinessDisabled:
		addExclusion(ec, api.ExclusionReasonDisabled, "档位已禁用")
	case ReadinessStopped:
		addExclusion(ec, api.ExclusionReasonStopped, "档位已停用")
	default:
		addExclusion(ec, api.ExclusionReasonNotReady, fmt.Sprintf("档位未就绪（readiness=%q）", ec.input.Readiness))
	}
	if ec.input.RateLimited {
		addExclusion(ec, api.ExclusionReasonRateLimited, "当前快照处于限流状态")
	}
	if ec.input.ExcludedByPolicy {
		detail := strings.TrimSpace(ec.input.ExcludedByPolicyNote)
		if detail == "" {
			detail = "已被策略规则排除"
		}
		addExclusion(ec, api.ExclusionReasonExcludedByPolicy, detail)
	}
	if ec.input.ExcludedByRetry {
		detail := strings.TrimSpace(ec.input.ExcludedByRetryNote)
		if detail == "" {
			detail = "已被重试规则排除"
		}
		addExclusion(ec, api.ExclusionReasonExcludedByRetry, detail)
	}
	if _, ok := excludedKeys[strings.ToLower(ec.canonicalKey)]; ok {
		addExclusion(ec, api.ExclusionReasonExcludedByRetry, "本次重选排除了该候选档位")
	} else if coord := strings.ToLower(strings.TrimSpace(ec.input.Key.Coord)); coord != "" {
		if _, ok := excludedKeys[coord]; ok {
			addExclusion(ec, api.ExclusionReasonExcludedByRetry, "本次重选排除了该执行坐标")
		}
	}
	if _, ok := excludedPools[strings.ToLower(ec.pool)]; ok {
		addExclusion(ec, api.ExclusionReasonExcludedByRetry, fmt.Sprintf("本次重选排除了同池 %s", ec.pool))
	}
}

func checkRequiredCapabilities(ec *evaluatedCandidate, required []string) {
	if len(required) == 0 {
		return
	}
	var missing []string
	for _, capName := range required {
		if _, ok := ec.caps[capName]; !ok {
			missing = append(missing, capName)
		}
	}
	if len(missing) > 0 {
		addExclusion(ec, api.ExclusionReasonMissingCapability,
			"缺少必要能力: "+strings.Join(missing, ", "))
	}
}

func computeMetricTops(items []*evaluatedCandidate, metricKeys []string, allowEstimated bool) map[string]float64 {
	readyTops := make(map[string]float64, len(metricKeys))
	allTops := make(map[string]float64, len(metricKeys))
	for _, ec := range items {
		isReady := strings.EqualFold(strings.TrimSpace(ec.input.Readiness), ReadinessReady)
		for _, m := range metricKeys {
			mv, ok := ec.input.MetricScores[m]
			if !ok || !isUsableMetricValue(mv, allowEstimated) {
				continue
			}
			v := *mv.Value
			if v > allTops[m] {
				allTops[m] = v
			}
			if isReady && v > readyTops[m] {
				readyTops[m] = v
			}
		}
	}
	tops := make(map[string]float64, len(metricKeys))
	for _, m := range metricKeys {
		if readyTops[m] > 0 {
			tops[m] = readyTops[m]
		} else if allTops[m] > 0 {
			tops[m] = allTops[m]
		}
	}
	return tops
}

func evaluateCandidateScore(
	ec *evaluatedCandidate,
	metricKeys []string,
	weights map[string]float64,
	tops map[string]float64,
	policy api.SelectionPolicyConfig,
	req EvaluateRequest,
) {
	var missing []string
	var missingDetails []string
	weightedSum := 0.0

	for _, m := range metricKeys {
		mv, exists := ec.input.MetricScores[m]
		if !exists || !mv.Known || mv.Value == nil || isInvalidFloat(*mv.Value) || *mv.Value < 0 ||
			strings.EqualFold(strings.TrimSpace(mv.Source), api.MetricScoreSourceMissing) {
			ec.decision.MetricSources[m] = api.MetricScoreSourceMissing
			missing = append(missing, m)
			continue
		}

		src := strings.ToLower(strings.TrimSpace(mv.Source))
		if src == "" {
			src = api.MetricScoreSourceUnknown
		}
		ec.decision.MetricSources[m] = src

		if src == api.MetricScoreSourceEstimated || src == api.MetricScoreSourceUnknown {
			ec.decision.EstimatedUsed = true
			if src == api.MetricScoreSourceEstimated && !policy.AllowEstimatedScores {
				missing = append(missing, m)
				missingDetails = append(missingDetails, fmt.Sprintf("指标 %s 为估算分且当前策略禁止使用估算分", m))
				continue
			}
		}

		rawVal := *mv.Value
		ec.rawScores[m] = rawVal

		var normVal float64
		if top := tops[m]; top > 0 {
			normVal = clampFloat(100.0*(rawVal/top), 0, 100)
		} else {
			normVal = 0
		}
		srcWeight := resolveSourceWeight(policy.ScoreSourceWeights, src)
		effVal := clampFloat(normVal*srcWeight, 0, 100)

		ec.normScores[m] = normVal
		ec.effScores[m] = effVal
		ec.breakdown.NormalizedMetrics[m] = normVal
		ec.breakdown.EffectiveMetrics[m] = effVal

		weightedSum += weights[m] * effVal
	}

	if len(missing) > 0 {
		slices.Sort(missing)
		ec.decision.MissingMetrics = missing
		ec.decision.ScoreKnown = false
		detail := "缺少必需评分项: " + strings.Join(missing, ", ")
		if len(missingDetails) > 0 {
			detail += "（" + strings.Join(missingDetails, "；") + "）"
		}
		addExclusion(ec, api.ExclusionReasonMissingScore, detail)
		return
	}

	baseScore := clampFloat(weightedSum, 0, 100)
	ec.decision.BaseScore = floatPtr(baseScore)
	ec.decision.ScoreKnown = true

	// 应用 S06 提供的有界历史反馈修正后再判定门槛
	finalScore := baseScore
	corr := lookupCorrection(ec, req.Corrections)
	if corr != nil {
		applied := cloneCorrection(*corr)
		applied.BaseScore = baseScore
		if applied.PolicyVersion == 0 {
			applied.PolicyVersion = policy.Version
		}
		if req.DisableFeedback || !policy.Feedback.Enabled {
			applied.Delta = 0
			applied.AdjustedScore = baseScore
			applied.Clamped = false
			if applied.Reason == "" {
				applied.Reason = "历史反馈修正已关闭"
			}
		} else {
			delta := applied.Delta
			if isInvalidFloat(delta) {
				delta = 0
			}
			maxCap := resolveCorrectionCap(policy.Feedback, applied.Samples)
			if maxCap >= 0 {
				if delta > maxCap {
					delta = maxCap
					applied.Clamped = true
				} else if delta < -maxCap {
					delta = -maxCap
					applied.Clamped = true
				}
			}
			applied.Delta = delta
			finalScore = clampFloat(baseScore+delta, 0, 100)
			applied.AdjustedScore = finalScore
		}
		ec.decision.Correction = &applied
	}
	ec.decision.FinalScore = floatPtr(finalScore)
}

func resolveSourceWeight(weights map[string]float64, src string) float64 {
	if w, ok := weights[src]; ok && !isInvalidFloat(w) && w >= 0 {
		return w
	}
	switch src {
	case api.MetricScoreSourceMeasured:
		return 1.0
	case api.MetricScoreSourceFolded:
		return 0.85
	case api.MetricScoreSourceUserGiven:
		return 0.75
	case api.MetricScoreSourceEstimated:
		return 0.60
	default:
		if w, ok := weights[api.MetricScoreSourceEstimated]; ok && !isInvalidFloat(w) && w >= 0 {
			return w
		}
		return 0.60
	}
}

func resolveCorrectionCap(fb api.FeedbackCorrectionPolicy, samples api.EffectiveSampleSummary) float64 {
	// 统一按同类有效任务数判定分档限幅，并与摘要限幅取严。
	gateCount := SampleGateCount(samples)
	if gateCount > 0 {
		bucketCap, _ := CorrectionCapForSamples(fb, samples)
		if samples.MaxCorrection > 0 && samples.MaxCorrection < bucketCap {
			return samples.MaxCorrection
		}
		return bucketCap
	}
	// 已存在原始或归因样本但同类有效任务数为 0（如仅弱参考样本）时，不允许跨越门槛。
	if samples.AttributedCount > 0 || samples.RawCount > 0 {
		return 0
	}
	// 零样本时若未显式声明 Sufficient，不允许产生非零修正。
	if !samples.Sufficient {
		return 0
	}
	if samples.MaxCorrection > 0 {
		return samples.MaxCorrection
	}
	return 0
}

func lookupCorrection(ec *evaluatedCandidate, corrections map[string]api.ScoreCorrectionDetail) *api.ScoreCorrectionDetail {
	if ec.input.Correction != nil {
		return ec.input.Correction
	}
	if len(corrections) == 0 {
		return nil
	}
	if c, ok := corrections[ec.canonicalKey]; ok {
		return &c
	}
	if coord := strings.TrimSpace(ec.input.Key.Coord); coord != "" {
		if c, ok := corrections[coord]; ok {
			return &c
		}
	}
	if exec, tier := strings.TrimSpace(ec.input.Key.Executor), strings.TrimSpace(ec.input.Key.TierName); exec != "" && tier != "" {
		if c, ok := corrections[exec+"/"+tier]; ok {
			return &c
		}
	}
	return nil
}

func scoreEligibleObjectives(eligible []*evaluatedCandidate, policy api.SelectionPolicyConfig) {
	if len(eligible) == 0 {
		return
	}
	minCost := math.Inf(1)
	minLatency := math.Inf(1)
	for _, ec := range eligible {
		if ec.decision.Cost.Known && ec.decision.Cost.Amount != nil && *ec.decision.Cost.Amount > 0 {
			if *ec.decision.Cost.Amount < minCost {
				minCost = *ec.decision.Cost.Amount
			}
		}
		if ec.input.LatencyMs != nil && !isInvalidFloat(*ec.input.LatencyMs) && *ec.input.LatencyMs > 0 {
			if *ec.input.LatencyMs < minLatency {
				minLatency = *ec.input.LatencyMs
			}
		}
	}

	wSum := policy.Weights.Quality + policy.Weights.Cost + policy.Weights.TrackRecord + policy.Weights.Latency
	if wSum <= 0 {
		wSum = 1.0
	}
	wq := policy.Weights.Quality / wSum
	wc := policy.Weights.Cost / wSum
	wt := policy.Weights.TrackRecord / wSum
	wl := policy.Weights.Latency / wSum

	minSamples := policy.Feedback.MinSamples
	if minSamples <= 0 {
		minSamples = api.DefaultFeedbackMinSamples
	}

	for _, ec := range eligible {
		quality := 0.0
		if ec.decision.FinalScore != nil {
			quality = *ec.decision.FinalScore
		}

		costScore := 0.0
		if ec.decision.Cost.Known && ec.decision.Cost.Amount != nil && *ec.decision.Cost.Amount > 0 && !math.IsInf(minCost, 1) {
			costScore = clampFloat(100.0*(minCost / *ec.decision.Cost.Amount), 0, 100)
		}

		trackScore, trackOK := computeTrackRecordScore(ec, minSamples, policy.Feedback.IncludePartialAsPassWeight)
		ec.trackSamplesOK = trackOK

		latencyScore := 50.0
		if ec.input.LatencyScore != nil && !isInvalidFloat(*ec.input.LatencyScore) {
			latencyScore = clampFloat(*ec.input.LatencyScore, 0, 100)
		} else if ec.input.LatencyMs != nil && !isInvalidFloat(*ec.input.LatencyMs) && *ec.input.LatencyMs > 0 && !math.IsInf(minLatency, 1) {
			latencyScore = clampFloat(100.0*(minLatency / *ec.input.LatencyMs), 0, 100)
		}

		obj := wq*quality + wc*costScore + wt*trackScore + wl*latencyScore
		ec.breakdown.QualityScore = quality
		ec.breakdown.CostScore = costScore
		ec.breakdown.TrackRecordScore = trackScore
		ec.breakdown.LatencyScore = latencyScore
		ec.breakdown.ObjectiveScore = obj
	}
}

func computeTrackRecordScore(ec *evaluatedCandidate, minSamples int, partialWeight float64) (float64, bool) {
	var samples *api.EffectiveSampleSummary
	if ec.decision.Correction != nil && (ec.decision.Correction.Samples.EffectiveSamples > 0 || ec.decision.Correction.Samples.RawCount > 0 || ec.decision.Correction.Samples.DistinctTasks > 0) {
		s := ec.decision.Correction.Samples
		samples = &s
	} else if ec.input.SampleSummary != nil {
		samples = ec.input.SampleSummary
	}
	if samples == nil || isInvalidFloat(samples.EffectiveSamples) || samples.EffectiveSamples <= 0 {
		return 50.0, false
	}

	netRatio := samples.NetPassRatio
	if netRatio == 0 && (samples.PassCount != 0 || samples.FailCount != 0 || samples.PartialCount != 0) {
		netRatio = (samples.PassCount + partialWeight*samples.PartialCount - samples.FailCount) / samples.EffectiveSamples
	}
	netRatio = clampFloat(netRatio, -1.0, 1.0)
	gateCount := SampleGateCount(*samples)
	hasExplicitCounts := samples.DistinctTasks > 0 || samples.AttributedCount > 0 || samples.RawCount > 0
	confidence := clampFloat(float64(gateCount)/float64(minSamples), 0, 1.0)
	strength := 1.0
	if samples.AttributedCount > 0 {
		strength = clampFloat(samples.EffectiveSamples/float64(samples.AttributedCount), 0, 1.0)
	}
	score := clampFloat(50.0+50.0*netRatio*confidence*strength, 0, 100)
	sufficient := gateCount >= minSamples
	if !hasExplicitCounts {
		sufficient = samples.Sufficient || sufficient
	}
	return score, sufficient
}

func markSamePoolDominated(eligible []*evaluatedCandidate, metricKeys []string, policy api.SelectionPolicyConfig) {
	if len(eligible) <= 1 {
		return
	}
	for _, b := range eligible {
		var bestDom *evaluatedCandidate
		for _, a := range eligible {
			if a == b {
				continue
			}
			if !dominatesInSamePool(a, b, metricKeys, policy) {
				continue
			}
			if bestDom == nil || compareEligible(a, bestDom) < 0 {
				bestDom = a
			}
		}
		if bestDom != nil {
			b.dominated = true
			b.decision.Eligible = false
			b.decision.DominatedBy = bestDom.canonicalKey
			b.breakdown.DominatedBy = bestDom.canonicalKey
			addExclusion(b, api.ExclusionReasonDominated,
				fmt.Sprintf("同池(%s)被更优档位 %s 支配（能力 %.2f >= %.2f 且相对成本 %.4g <= %.4g）",
					b.pool, bestDom.displayName,
					derefFloat(bestDom.decision.FinalScore), derefFloat(b.decision.FinalScore),
					derefFloat(bestDom.decision.Cost.Amount), derefFloat(b.decision.Cost.Amount)))
		}
	}
}

func dominatesInSamePool(a, b *evaluatedCandidate, metricKeys []string, policy api.SelectionPolicyConfig) bool {
	if a.pool == "" || a.pool != b.pool {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(a.input.Readiness), strings.TrimSpace(b.input.Readiness)) {
		return false
	}
	// 可用能力条件：A 必须覆盖 B 具备的全部能力标签。
	if !isCapSuperset(a.caps, b.caps) {
		return false
	}
	aCost := derefFloat(a.decision.Cost.Amount)
	bCost := derefFloat(b.decision.Cost.Amount)
	aScore := derefFloat(a.decision.FinalScore)
	bScore := derefFloat(b.decision.FinalScore)

	if aCost > bCost+floatEpsilon {
		return false
	}
	if aScore+floatEpsilon < bScore {
		return false
	}
	// 各项有效能力指标上 A 均不得低于 B。
	allMetricsBetter := len(metricKeys) > 0
	for _, m := range metricKeys {
		aVal, aOK := a.effScores[m]
		bVal, bOK := b.effScores[m]
		if bOK && !aOK {
			return false
		}
		if aOK && bOK {
			if aVal+floatEpsilon < bVal {
				return false
			}
			if aVal <= bVal+floatEpsilon {
				allMetricsBetter = false
			}
		}
	}
	// 若 B 有经充分样本验证的更高实战表现，则不认定被支配。
	if b.trackSamplesOK && b.breakdown.TrackRecordScore > a.breakdown.TrackRecordScore+floatEpsilon {
		return false
	}
	// 若策略重视时效且 B 有明确观测的更高时效并带来更高综合分，则不认定被支配。
	if policy.Weights.Latency > 0 && hasExplicitLatency(b.input) &&
		b.breakdown.LatencyScore > a.breakdown.LatencyScore+floatEpsilon &&
		b.breakdown.ObjectiveScore > a.breakdown.ObjectiveScore+floatEpsilon {
		return false
	}
	// 严格优于：能力严格更高且成本不更高，或成本严格更低且能力不更低（含全项指标严格更高且更便宜的典型同池案例）。
	strictlyBetterScore := aScore > bScore+floatEpsilon || allMetricsBetter
	strictlyCheaper := aCost+floatEpsilon < bCost
	return strictlyBetterScore || strictlyCheaper
}

func hasExplicitLatency(c CandidateInput) bool {
	if c.LatencyScore != nil && !isInvalidFloat(*c.LatencyScore) {
		return true
	}
	return c.LatencyMs != nil && !isInvalidFloat(*c.LatencyMs) && *c.LatencyMs > 0
}

func compareEligible(a, b *evaluatedCandidate) int {
	if diff := b.breakdown.ObjectiveScore - a.breakdown.ObjectiveScore; math.Abs(diff) > floatEpsilon {
		if diff > 0 {
			return 1
		}
		return -1
	}
	if diff := derefFloat(b.decision.FinalScore) - derefFloat(a.decision.FinalScore); math.Abs(diff) > floatEpsilon {
		if diff > 0 {
			return 1
		}
		return -1
	}
	if diff := derefFloat(a.decision.Cost.Amount) - derefFloat(b.decision.Cost.Amount); math.Abs(diff) > floatEpsilon {
		if diff > 0 {
			return 1
		}
		return -1
	}
	if diff := b.breakdown.ValueRatio - a.breakdown.ValueRatio; math.Abs(diff) > floatEpsilon {
		if diff > 0 {
			return 1
		}
		return -1
	}
	return strings.Compare(a.canonicalKey, b.canonicalKey)
}

func compareIneligible(a, b *evaluatedCandidate) int {
	ga, gb := ineligiblePriority(a), ineligiblePriority(b)
	if ga != gb {
		return ga - gb
	}
	if a.decision.ScoreKnown != b.decision.ScoreKnown {
		if a.decision.ScoreKnown {
			return -1
		}
		return 1
	}
	if a.decision.ScoreKnown && b.decision.ScoreKnown {
		if diff := derefFloat(b.decision.FinalScore) - derefFloat(a.decision.FinalScore); math.Abs(diff) > floatEpsilon {
			if diff > 0 {
				return 1
			}
			return -1
		}
	}
	if a.decision.Cost.Known && b.decision.Cost.Known {
		if diff := derefFloat(a.decision.Cost.Amount) - derefFloat(b.decision.Cost.Amount); math.Abs(diff) > floatEpsilon {
			if diff > 0 {
				return 1
			}
			return -1
		}
	}
	return strings.Compare(a.canonicalKey, b.canonicalKey)
}

func ineligiblePriority(ec *evaluatedCandidate) int {
	if ec.dominated {
		return 1
	}
	if hasExclusionReason(ec.decision.ExcludedReasons, api.ExclusionReasonOverBudget) && ec.preBudgetOK {
		return 2
	}
	if hasExclusionReason(ec.decision.ExcludedReasons, api.ExclusionReasonBelowThreshold) &&
		len(ec.decision.ExcludedReasons) == 1 {
		return 3
	}
	return 4
}

func buildEligibleReason(ec *evaluatedCandidate, escalated bool) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("综合=%.2f(能力=%.2f,成本分=%.2f,实绩=%.2f,时效=%.2f)",
		ec.breakdown.ObjectiveScore, ec.breakdown.QualityScore, ec.breakdown.CostScore,
		ec.breakdown.TrackRecordScore, ec.breakdown.LatencyScore))
	if ec.decision.BaseScore != nil && ec.decision.FinalScore != nil {
		if ec.decision.Correction != nil && math.Abs(ec.decision.Correction.Delta) > floatEpsilon {
			parts = append(parts, fmt.Sprintf("基分=%.2f,修正=%+.2f,有效分=%.2f",
				*ec.decision.BaseScore, ec.decision.Correction.Delta, *ec.decision.FinalScore))
		} else {
			parts = append(parts, fmt.Sprintf("有效分=%.2f", *ec.decision.FinalScore))
		}
	}
	if ec.decision.Correction != nil {
		s := ec.decision.Correction.Samples
		if s.RawCount > 0 || s.AttributedCount > 0 || s.DistinctTasks > 0 || s.EffectiveSamples > 0 {
			parts = append(parts, fmt.Sprintf("样本=原始%d/有效任务%d/权重%.2f",
				s.RawCount, SampleGateCount(s), s.EffectiveSamples))
		}
	}
	if ec.decision.Cost.Known && ec.decision.Cost.Amount != nil {
		parts = append(parts, fmt.Sprintf("成本=%.4g", *ec.decision.Cost.Amount))
	}
	if ec.decision.EstimatedUsed {
		parts = append(parts, "含估算/未标注来源分")
	}
	if escalated && !ec.withinBudget {
		parts = append(parts, "预算内无合格项，按策略超额上限放行")
	}
	return strings.Join(parts, "；")
}

func buildIneligibleReason(ec *evaluatedCandidate) string {
	if len(ec.decision.ExclusionDetails) > 0 {
		return strings.Join(ec.decision.ExclusionDetails, "；")
	}
	if len(ec.decision.ExcludedReasons) > 0 {
		return "已排除: " + strings.Join(ec.decision.ExcludedReasons, ", ")
	}
	return "不符合选型条件"
}

func buildSelectionSummary(best *evaluatedCandidate, eligibleCount int, reqs RequirementBreakdown, escalated bool) string {
	prefix := fmt.Sprintf("选中 %s（第 1/%d 位合格候选，门槛 %.2f，预算 %.4g）",
		best.displayName, eligibleCount, reqs.Threshold, reqs.Budget)
	if escalated {
		prefix = fmt.Sprintf("预算 %.4g 内无合格候选，按策略上限 %.4g 升额后选中 %s（第 1/%d 位）",
			reqs.Budget, reqs.EscalationCap, best.displayName, eligibleCount)
	}
	return prefix + "：" + best.decision.Reason
}

func buildNoCandidateReason(items []*evaluatedCandidate, reqs RequirementBreakdown) string {
	counts := map[string]int{}
	for _, ec := range items {
		for _, r := range ec.decision.ExcludedReasons {
			counts[r]++
		}
	}
	reasonKeys := sortedMapKeysInt(counts)
	parts := make([]string, 0, len(reasonKeys))
	for _, r := range reasonKeys {
		parts = append(parts, fmt.Sprintf("%s=%d", r, counts[r]))
	}
	return fmt.Sprintf("无合格候选（共评估 %d 项，门槛 %.2f，预算 %.4g，超额上限 %.4g；排除分布：%s）",
		len(items), reqs.Threshold, reqs.Budget, reqs.EscalationCap, strings.Join(parts, ", "))
}

func addExclusion(ec *evaluatedCandidate, code, detail string) {
	ec.decision.Eligible = false
	if !slices.Contains(ec.decision.ExcludedReasons, code) {
		ec.decision.ExcludedReasons = append(ec.decision.ExcludedReasons, code)
	}
	if detail != "" {
		ec.decision.ExclusionDetails = append(ec.decision.ExclusionDetails, detail)
	}
}

func hasExclusionReason(reasons []string, code string) bool {
	return slices.Contains(reasons, code)
}

func isUsableMetricValue(mv api.MetricValue, allowEstimated bool) bool {
	if !mv.Known || mv.Value == nil || isInvalidFloat(*mv.Value) || *mv.Value < 0 {
		return false
	}
	src := strings.ToLower(strings.TrimSpace(mv.Source))
	if src == api.MetricScoreSourceMissing {
		return false
	}
	if src == api.MetricScoreSourceEstimated && !allowEstimated {
		return false
	}
	return true
}

func isCapSuperset(a, b map[string]struct{}) bool {
	for capName := range b {
		if _, ok := a[capName]; !ok {
			return false
		}
	}
	return true
}

func buildNormalizedSet(list []string) map[string]struct{} {
	set := make(map[string]struct{}, len(list))
	for _, item := range list {
		n := strings.ToLower(strings.TrimSpace(item))
		if n != "" {
			set[n] = struct{}{}
		}
	}
	return set
}

func sortedMapKeys(m map[string]float64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func sortedMapKeysInt(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func cloneMetricValue(mv api.MetricValue) api.MetricValue {
	out := mv
	if mv.Value != nil {
		v := *mv.Value
		out.Value = &v
	}
	return out
}

func cloneCorrection(c api.ScoreCorrectionDetail) api.ScoreCorrectionDetail {
	out := c
	if c.EvidenceRunIDs != nil {
		out.EvidenceRunIDs = slices.Clone(c.EvidenceRunIDs)
	}
	if c.RevisionRefs != nil {
		out.RevisionRefs = slices.Clone(c.RevisionRefs)
	}
	return out
}

func cloneTaskFacts(f api.TaskFacts) api.TaskFacts {
	out := f
	out.TechStack = slices.Clone(f.TechStack)
	out.Complexity = copyFloatPtr(f.Complexity)
	out.Granularity = copyIntPtr(f.Granularity)
	out.ScopeFileCount = copyIntPtr(f.ScopeFileCount)
	out.CrossModule = copyBoolPtr(f.CrossModule)
	out.HasReferenceImpl = copyBoolPtr(f.HasReferenceImpl)
	out.ReferenceFiles = slices.Clone(f.ReferenceFiles)
	out.Dependencies = slices.Clone(f.Dependencies)
	out.RequiredCapabilities = slices.Clone(f.RequiredCapabilities)
	out.AcceptanceCriteria = slices.Clone(f.AcceptanceCriteria)
	out.VerificationStrict = copyBoolPtr(f.VerificationStrict)
	out.SpecClarity = copyFloatPtr(f.SpecClarity)
	out.Tags = slices.Clone(f.Tags)
	if f.Extra != nil {
		out.Extra = slices.Clone(f.Extra)
	}
	return out
}

func floatPtr(v float64) *float64 {
	return &v
}

func copyFloatPtr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func copyBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// SelectAvailable 在评分无法产生推荐时优先采用能力分最高的可执行档位，同分保持目录顺序。
func SelectAvailable(snap *api.SelectionDecisionSnapshot, inputs []CandidateInput, required []string) {
	var best *api.CandidateDecision
	for i := range snap.Candidates {
		c := &snap.Candidates[i]
		for _, in := range inputs {
			if in.Key != c.Candidate || in.Readiness != ReadinessReady || in.RateLimited || in.ExcludedByPolicy || in.ExcludedByRetry {
				continue
			}
			caps := buildNormalizedSet(in.Capabilities)
			if !isCapSuperset(caps, buildNormalizedSet(required)) {
				continue
			}
			if best == nil || c.FinalScore != nil && (best.FinalScore == nil || *c.FinalScore > *best.FinalScore) {
				best = c
			}
		}
	}
	if best == nil {
		return
	}
	snap.Selected, snap.SelectedCost = &best.Candidate, &best.Cost
	snap.SelectedBaseScore, snap.SelectedFinalScore = best.BaseScore, best.FinalScore
	snap.FallbackUsed = true
	snap.Reason = "常规评分未选出模型，按可用性与必要能力选择。" + snap.NoCandidateReason
	snap.NoCandidateReason = ""
}
