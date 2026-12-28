package selection

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

// 历史反馈样本对能力修正的方向取值。
const (
	FeedbackOutcomeIgnore   = "ignore"
	FeedbackOutcomePositive = "positive"
	FeedbackOutcomeNegative = "negative"

	// 毫秒级天数换算常量，用于时点半衰期衰减。
	millisPerDay = 24.0 * 60.0 * 60.0 * 1000.0

	// 当一侧缺少推理档位/档位/版本元数据时采用的保守衰减系数，避免缺失元数据直接继承满权。
	defaultMissingTierDecayFactor = 0.5

	// 同类同栈相近匹配时各维度折减系数（相乘累积）。
	simWeightStackPartial = 0.85
	simWeightDiffAdjacent = 0.80
	simWeightGranAdjacent = 0.80
	simWeightRiskAdjacent = 0.90
	simWeightRiskMismatch = 0.80
	simWeightTypeMismatch = 0.85
	simWeightFlagMismatch = 0.90
	simWeightModeMismatch = 0.90

	// 同类部分匹配（相关弱样本）基础折减系数与上限，不计入跨门槛有效任务数。
	simWeightPartialBase = 0.35
	simWeightPartialCap  = 0.40

	// 版本匹配状态标识。
	versionMatchSame     = "same"
	versionMatchMismatch = "mismatch"
	versionMatchUnknown  = "unknown"
)

type similarityMatch struct {
	tier               string
	weight             float64
	countsForThreshold bool
	reasons            []string
}

// FeedbackRecord 描述一条历史运行及其某次验收评价修订版本。
// 同一运行可传入多条修订版本，引擎会按 AsOfMs 与修订规则选出该时点唯一有效版本，
// 处理撤销、重评、用户纠正与重复回报。
type FeedbackRecord struct {
	TaskUID     string
	RunID       string
	ParentRunID string
	Attempt     int

	Candidate api.ModelCandidateKey
	Facts     api.TaskFacts
	Review    api.TaskReviewRecord

	// 补救量（与 store.TaskReview 对齐）；未提供时默认 0。
	RemediationRounds       int
	RemediationFilesChanged int

	// 运行或事件发生时刻（Unix 毫秒）；缺省时回退取 Review.CreatedAt / Review.UpdatedAt。
	OccurredAt int64
}

// FeedbackRequest 是无副作用历史反馈修正计算的入参，供 S08 真实选型与 S10 历史重放共用。
// 计算过程不读取系统时钟，不修改策略、基础分、能力硬条件或用户成本。
type FeedbackRequest struct {
	Policy     api.SelectionPolicyConfig
	Facts      api.TaskFacts
	Candidates []api.ModelCandidateKey
	Records    []FeedbackRecord
	// AsOfMs 为取样截止时刻（Unix 毫秒）；为 0 时取传入记录中的最新有效版本且不做时间衰减。
	AsOfMs int64
}

// FeedbackResult 保存按候选规范键索引的修正明细与有效样本汇总。
type FeedbackResult struct {
	AsOfMs      int64
	ScopeKey    string
	Corrections map[string]api.ScoreCorrectionDetail
	Summaries   map[string]api.EffectiveSampleSummary
}

type resolvedFeedback struct {
	record    FeedbackRecord
	runKey    string
	taskKey   string
	eventTime int64
	outcome   string
	baseWt    float64
	sim       similarityMatch
}

// ComputeFeedback 将既往验收证据转化为下一次选型可用的有界增减分与样本依据。
// 相同策略、任务特征、候选集合、历史记录与截止时点下结果完全确定，与输入顺序无关。
func ComputeFeedback(req FeedbackRequest) FeedbackResult {
	policy := NormalizePolicy(req.Policy)
	scopeKey := BuildFeedbackScopeKey(req.Facts)
	res := FeedbackResult{
		AsOfMs:      req.AsOfMs,
		ScopeKey:    scopeKey,
		Corrections: make(map[string]api.ScoreCorrectionDetail, len(req.Candidates)),
		Summaries:   make(map[string]api.EffectiveSampleSummary, len(req.Candidates)),
	}
	if len(req.Candidates) == 0 {
		return res
	}

	// 1. 先按截止时点筛选每个运行唯一有效的评价版本（处理撤销、重评与重复回报）。
	effectiveRuns := resolveEffectiveReviews(req.Records, req.AsOfMs)
	countedResps := buildNormalizedSet(policy.Feedback.CountedResponsibilities)
	if len(countedResps) == 0 {
		countedResps[api.AttributionModel] = struct{}{}
	}

	// 2. 按类别与任务特征分层计算相似度，并预先判定单次运行的正负向归因。
	matched := make([]resolvedFeedback, 0, len(effectiveRuns))
	for _, rf := range effectiveRuns {
		sim := classifyFeedbackSimilarity(req.Facts, rf.record.Facts)
		if sim.tier == api.SampleSimilarityNone || sim.weight <= 0 {
			continue
		}
		rf.sim = sim
		rf.outcome = classifyFeedbackOutcome(rf.record, countedResps)
		rf.baseWt = resolveGradeWeight(policy.Feedback.GradeWeights, rf.record.Review.Grade)
		matched = append(matched, rf)
	}

	// 3. 逐候选匹配同模型同档位样本、按 (任务, 版本, 档位) 聚合，并执行时点/版本/档位衰减与分档限幅。
	seenKeys := make(map[string]struct{}, len(req.Candidates))
	for _, cand := range req.Candidates {
		ck := CandidateKeyString(cand)
		if _, dup := seenKeys[ck]; dup {
			continue
		}
		seenKeys[ck] = struct{}{}
		detail := computeCandidateCorrection(cand, matched, policy, req.AsOfMs, scopeKey)
		res.Corrections[ck] = detail
		res.Summaries[ck] = detail.Samples
	}
	return res
}

// EvaluateWithFeedback 使用历史反馈证据计算各候选修正分后执行多指标选型求值。
// 显式传入的 req.Corrections 优先于计算结果，便于局部覆盖或对照验证。
func EvaluateWithFeedback(req EvaluateRequest, records []FeedbackRecord) (EvaluateResult, error) {
	keys := make([]api.ModelCandidateKey, len(req.Candidates))
	for i, c := range req.Candidates {
		keys[i] = c.Key
	}
	fbRes := ComputeFeedback(FeedbackRequest{
		Policy:     req.Policy,
		Facts:      req.Facts,
		Candidates: keys,
		Records:    records,
		AsOfMs:     req.AsOfMs,
	})
	merged := make(map[string]api.ScoreCorrectionDetail, len(fbRes.Corrections)+len(req.Corrections))
	for k, v := range fbRes.Corrections {
		merged[k] = v
	}
	for k, v := range req.Corrections {
		merged[k] = v
	}
	evalReq := req
	evalReq.Corrections = merged
	return Evaluate(evalReq)
}

// BuildFeedbackScopeKey 构造确定性的匹配条件标识，便于审计与重放核对。
func BuildFeedbackScopeKey(facts api.TaskFacts) string {
	var parts []string
	if cat := strings.ToLower(strings.TrimSpace(facts.Category)); cat != "" {
		parts = append(parts, "cat="+cat)
	}
	if stacks := normalizedSortedList(facts.TechStack); len(stacks) > 0 {
		parts = append(parts, "stack="+strings.Join(stacks, ","))
	}
	if diff := strings.ToLower(strings.TrimSpace(facts.Difficulty)); diff != "" {
		parts = append(parts, "diff="+diff)
	}
	if tt := strings.ToLower(strings.TrimSpace(facts.TaskType)); tt != "" {
		parts = append(parts, "type="+tt)
	}
	if facts.CrossModule != nil {
		parts = append(parts, fmt.Sprintf("cross=%t", *facts.CrossModule))
	}
	if facts.HasReferenceImpl != nil {
		parts = append(parts, fmt.Sprintf("ref=%t", *facts.HasReferenceImpl))
	}
	if vm := strings.ToLower(strings.TrimSpace(facts.VerificationMode)); vm != "" {
		parts = append(parts, "verify="+vm)
	}
	if risk := strings.ToLower(strings.TrimSpace(facts.RiskLevel)); risk != "" {
		parts = append(parts, "risk="+risk)
	}
	if facts.Granularity != nil {
		parts = append(parts, fmt.Sprintf("gran=%d", *facts.Granularity))
	}
	if len(parts) == 0 {
		return "all"
	}
	return strings.Join(parts, ";")
}

func resolveEffectiveReviews(records []FeedbackRecord, asOfMs int64) []resolvedFeedback {
	winners := make(map[string]FeedbackRecord, len(records))
	for _, rec := range records {
		createdAt := reviewCreatedTime(rec)
		eventTime := sampleEventTime(rec)
		if asOfMs > 0 {
			if createdAt > asOfMs || eventTime > asOfMs {
				continue
			}
			if rec.Review.SupersededAt > 0 && rec.Review.SupersededAt <= asOfMs {
				continue
			}
		} else if rec.Review.SupersededAt > 0 {
			continue
		}

		rk := feedbackRunKey(rec)
		cur, exists := winners[rk]
		if !exists || compareReviewRevision(rec.Review, cur.Review) > 0 {
			winners[rk] = rec
		}
	}

	out := make([]resolvedFeedback, 0, len(winners))
	for rk, rec := range winners {
		// 选出该运行在截止时点的唯一有效修订后，再判定是否已撤销或未评价；
		// 撤销修订会正确覆盖同一运行早先的通过修订。
		if !rec.Review.IsEvaluated() {
			continue
		}
		out = append(out, resolvedFeedback{
			record:    rec,
			runKey:    rk,
			taskKey:   feedbackTaskKey(rec, rk),
			eventTime: sampleEventTime(rec),
		})
	}
	slices.SortFunc(out, func(a, b resolvedFeedback) int {
		return compareAttemptOrder(a, b)
	})
	return out
}

func compareReviewRevision(a, b api.TaskReviewRecord) int {
	if a.Revision != b.Revision {
		if a.Revision > b.Revision {
			return 1
		}
		return -1
	}
	if a.IsUserCorrection != b.IsUserCorrection {
		if a.IsUserCorrection {
			return 1
		}
		return -1
	}
	if a.CreatedAt != b.CreatedAt {
		if a.CreatedAt > b.CreatedAt {
			return 1
		}
		return -1
	}
	if a.UpdatedAt != b.UpdatedAt {
		if a.UpdatedAt > b.UpdatedAt {
			return 1
		}
		return -1
	}
	return strings.Compare(a.ReviewID, b.ReviewID)
}

func compareAttemptOrder(a, b resolvedFeedback) int {
	if a.record.Attempt > 0 && b.record.Attempt > 0 && a.record.Attempt != b.record.Attempt {
		return a.record.Attempt - b.record.Attempt
	}
	if a.eventTime != b.eventTime {
		if a.eventTime < b.eventTime {
			return -1
		}
		return 1
	}
	if a.record.Review.CreatedAt != b.record.Review.CreatedAt {
		if a.record.Review.CreatedAt < b.record.Review.CreatedAt {
			return -1
		}
		return 1
	}
	return strings.Compare(a.runKey, b.runKey)
}

func feedbackRunKey(rec FeedbackRecord) string {
	if id := strings.TrimSpace(rec.RunID); id != "" {
		return id
	}
	if id := strings.TrimSpace(rec.Review.RunID); id != "" {
		return id
	}
	if id := strings.TrimSpace(rec.Review.ReviewID); id != "" {
		return "rv:" + id
	}
	if id := strings.TrimSpace(rec.Review.IdempotencyKey); id != "" {
		return "idem:" + id
	}
	return "task:" + strings.TrimSpace(rec.TaskUID) + "|" + CandidateKeyString(effectiveRecordCandidate(rec))
}

func feedbackTaskKey(rec FeedbackRecord, runKey string) string {
	if id := strings.TrimSpace(rec.TaskUID); id != "" {
		return id
	}
	if id := strings.TrimSpace(rec.Review.TaskUID); id != "" {
		return id
	}
	return runKey
}

func effectiveRecordCandidate(rec FeedbackRecord) api.ModelCandidateKey {
	if rec.Review.ActualCandidate != nil {
		ac := *rec.Review.ActualCandidate
		// 若评价上的实际候选缺失局部元数据，回填运行记录的候选字段。
		if strings.TrimSpace(ac.Executor) == "" {
			ac.Executor = rec.Candidate.Executor
		}
		if strings.TrimSpace(ac.Provider) == "" {
			ac.Provider = rec.Candidate.Provider
		}
		if strings.TrimSpace(ac.AccountID) == "" {
			ac.AccountID = rec.Candidate.AccountID
		}
		if strings.TrimSpace(ac.ModelFamily) == "" {
			ac.ModelFamily = rec.Candidate.ModelFamily
		}
		if strings.TrimSpace(ac.ModelID) == "" {
			ac.ModelID = rec.Candidate.ModelID
		}
		if strings.TrimSpace(ac.TierName) == "" {
			ac.TierName = rec.Candidate.TierName
		}
		if strings.TrimSpace(ac.Reasoning) == "" {
			ac.Reasoning = rec.Candidate.Reasoning
		}
		if strings.TrimSpace(ac.Version) == "" {
			ac.Version = rec.Candidate.Version
		}
		if strings.TrimSpace(ac.Coord) == "" {
			ac.Coord = rec.Candidate.Coord
		}
		return ac
	}
	return rec.Candidate
}

func reviewCreatedTime(rec FeedbackRecord) int64 {
	if rec.Review.CreatedAt > 0 {
		return rec.Review.CreatedAt
	}
	if rec.Review.UpdatedAt > 0 {
		return rec.Review.UpdatedAt
	}
	return rec.OccurredAt
}

func sampleEventTime(rec FeedbackRecord) int64 {
	if rec.OccurredAt > 0 {
		return rec.OccurredAt
	}
	if rec.Review.CreatedAt > 0 {
		return rec.Review.CreatedAt
	}
	return rec.Review.UpdatedAt
}

func matchesFeedbackScope(target, actual api.TaskFacts) bool {
	return classifyFeedbackSimilarity(target, actual).tier != api.SampleSimilarityNone
}

func classifyFeedbackSimilarity(target, actual api.TaskFacts) similarityMatch {
	tCat := strings.ToLower(strings.TrimSpace(target.Category))
	aCat := strings.ToLower(strings.TrimSpace(actual.Category))
	if tCat != "" && aCat != tCat {
		return similarityMatch{tier: api.SampleSimilarityNone}
	}

	weight := 1.0
	isExact := true
	isClose := true
	var reasons []string

	targetStacks := buildNormalizedSet(target.TechStack)
	stackOverlap := 0
	if len(targetStacks) > 0 {
		actualStacks := buildNormalizedSet(actual.TechStack)
		stackOverlap = countSetOverlap(targetStacks, actualStacks)
		if stackOverlap == 0 {
			isExact = false
			isClose = false
			reasons = append(reasons, "技术栈不重合")
		} else if !equalStringSets(targetStacks, actualStacks) {
			isExact = false
			weight *= simWeightStackPartial
			reasons = append(reasons, fmt.Sprintf("技术栈部分重合(%d/%d)", stackOverlap, len(targetStacks)))
		}
	}

	if tDiff := strings.ToLower(strings.TrimSpace(target.Difficulty)); tDiff != "" {
		aDiff := strings.ToLower(strings.TrimSpace(actual.Difficulty))
		tOrd, tOK := difficultyOrdinal(tDiff)
		aOrd, aOK := difficultyOrdinal(aDiff)
		switch {
		case aDiff == "":
			isExact = false
			isClose = false
			reasons = append(reasons, "历史难度缺失")
		case tOK && aOK:
			gap := absInt(tOrd - aOrd)
			if gap == 1 {
				isExact = false
				weight *= simWeightDiffAdjacent
				reasons = append(reasons, fmt.Sprintf("难度相差1级(%s→%s)", tDiff, aDiff))
			} else if gap >= 2 {
				isExact = false
				isClose = false
				reasons = append(reasons, fmt.Sprintf("难度相差%d级(%s→%s)", gap, tDiff, aDiff))
			}
		case tDiff != aDiff:
			isExact = false
			isClose = false
			reasons = append(reasons, fmt.Sprintf("难度不同(%s→%s)", tDiff, aDiff))
		}
	}

	if target.Granularity != nil {
		if actual.Granularity == nil {
			isExact = false
			isClose = false
			reasons = append(reasons, "历史粒度缺失")
		} else {
			gap := absInt(*target.Granularity - *actual.Granularity)
			if gap == 1 {
				isExact = false
				weight *= simWeightGranAdjacent
				reasons = append(reasons, fmt.Sprintf("粒度相差1级(%d→%d)", *target.Granularity, *actual.Granularity))
			} else if gap >= 2 {
				isExact = false
				isClose = false
				reasons = append(reasons, fmt.Sprintf("粒度相差%d级(%d→%d)", gap, *target.Granularity, *actual.Granularity))
			}
		}
	}

	if tType := strings.ToLower(strings.TrimSpace(target.TaskType)); tType != "" {
		aType := strings.ToLower(strings.TrimSpace(actual.TaskType))
		if aType != tType {
			isExact = false
			weight *= simWeightTypeMismatch
			if aType == "" {
				reasons = append(reasons, "任务类型缺失")
			} else {
				reasons = append(reasons, fmt.Sprintf("任务类型不同(%s→%s)", tType, aType))
			}
		}
	}

	if target.CrossModule != nil {
		if actual.CrossModule == nil || *actual.CrossModule != *target.CrossModule {
			isExact = false
			weight *= simWeightFlagMismatch
			reasons = append(reasons, "跨模块条件不同/缺失")
		}
	}

	if target.HasReferenceImpl != nil {
		if actual.HasReferenceImpl == nil || *actual.HasReferenceImpl != *target.HasReferenceImpl {
			isExact = false
			weight *= simWeightFlagMismatch
			reasons = append(reasons, "参考实现条件不同/缺失")
		}
	}

	if tVM := strings.ToLower(strings.TrimSpace(target.VerificationMode)); tVM != "" {
		aVM := strings.ToLower(strings.TrimSpace(actual.VerificationMode))
		if aVM != tVM {
			isExact = false
			weight *= simWeightModeMismatch
			if aVM == "" {
				reasons = append(reasons, "验证方式缺失")
			} else {
				reasons = append(reasons, fmt.Sprintf("验证方式不同(%s→%s)", tVM, aVM))
			}
		}
	}

	if tRisk := strings.ToLower(strings.TrimSpace(target.RiskLevel)); tRisk != "" {
		aRisk := strings.ToLower(strings.TrimSpace(actual.RiskLevel))
		if aRisk != tRisk {
			isExact = false
			tOrd, tOK := riskOrdinal(tRisk)
			aOrd, aOK := riskOrdinal(aRisk)
			if tOK && aOK && absInt(tOrd-aOrd) == 1 {
				weight *= simWeightRiskAdjacent
				reasons = append(reasons, fmt.Sprintf("风险相差1级(%s→%s)", tRisk, aRisk))
			} else {
				weight *= simWeightRiskMismatch
				reasons = append(reasons, "风险等级不同/缺失")
			}
		}
	}

	// 目标未指定类别时，若技术栈完全不重合且非相近难度/粒度，按无关任务排除。
	if tCat == "" && len(targetStacks) > 0 && stackOverlap == 0 && !isClose {
		return similarityMatch{tier: api.SampleSimilarityNone}
	}

	if isExact {
		return similarityMatch{
			tier:               api.SampleSimilarityExact,
			weight:             1.0,
			countsForThreshold: true,
		}
	}
	if isClose && weight >= simWeightPartialCap {
		return similarityMatch{
			tier:               api.SampleSimilarityClose,
			weight:             clampFloat(weight, simWeightPartialCap, 1.0),
			countsForThreshold: true,
			reasons:            reasons,
		}
	}
	partialWt := math.Min(weight*simWeightPartialBase, simWeightPartialCap)
	if partialWt < 0.05 {
		partialWt = 0.05
	}
	return similarityMatch{
		tier:               api.SampleSimilarityPartial,
		weight:             partialWt,
		countsForThreshold: false,
		reasons:            reasons,
	}
}

func countSetOverlap(a, b map[string]struct{}) int {
	n := 0
	for k := range a {
		if _, ok := b[k]; ok {
			n++
		}
	}
	return n
}

func equalStringSets(a, b map[string]struct{}) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

func difficultyOrdinal(d string) (int, bool) {
	switch d {
	case api.TaskDifficultyTrivial:
		return 0, true
	case api.TaskDifficultyLow:
		return 1, true
	case api.TaskDifficultyMedium:
		return 2, true
	case api.TaskDifficultyHigh:
		return 3, true
	case api.TaskDifficultyExtreme:
		return 4, true
	default:
		return 0, false
	}
}

func riskOrdinal(r string) (int, bool) {
	switch r {
	case api.TaskRiskLow:
		return 0, true
	case api.TaskRiskNormal:
		return 1, true
	case api.TaskRiskHigh:
		return 2, true
	case api.TaskRiskCritical:
		return 3, true
	default:
		return 0, false
	}
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func classifyFeedbackOutcome(rec FeedbackRecord, countedResps map[string]struct{}) string {
	rv := rec.Review
	if !rv.IsEvaluated() {
		return FeedbackOutcomeIgnore
	}
	if rv.CountsTowardSample != nil && !*rv.CountsTowardSample {
		return FeedbackOutcomeIgnore
	}
	grade := strings.ToUpper(strings.TrimSpace(rv.Grade))
	if grade == api.ReviewGradeN {
		return FeedbackOutcomeIgnore
	}

	resp := strings.ToLower(strings.TrimSpace(rv.Responsibility))
	switch resp {
	case api.AttributionSpec, api.AttributionRateLimit, api.AttributionUpstream,
		api.AttributionCancelled, api.AttributionTimeout, api.AttributionTooling, api.AttributionUnknown:
		return FeedbackOutcomeIgnore
	}

	delivery := strings.ToLower(strings.TrimSpace(rv.DeliveryStatus))
	remediation := strings.ToLower(strings.TrimSpace(rv.Remediation))
	if remediation == "" {
		remediation = api.RetryActionNone
	}
	if remediation == api.RetryActionReturnSpec {
		return FeedbackOutcomeIgnore
	}

	_, respCounted := countedResps[resp]
	hasRework := remediation != api.RetryActionNone ||
		rec.RemediationRounds > 0 ||
		rec.RemediationFilesChanged > 0

	// 明确可归责返工或失败记负向。
	isFailureOrRework := delivery == api.DeliveryOutcomeFailed ||
		delivery == api.DeliveryOutcomePartial ||
		delivery == api.DeliveryOutcomeBlocked ||
		hasRework ||
		grade == api.ReviewGradeB ||
		grade == api.ReviewGradeC ||
		grade == api.ReviewGradeD ||
		grade == api.ReviewGradeE
	if isFailureOrRework {
		if respCounted {
			return FeedbackOutcomeNegative
		}
		return FeedbackOutcomeIgnore
	}

	// 首次直接通过记正向（无返工且责任为空或归属可计入范围）。
	if delivery == api.DeliveryOutcomeDone && (grade == "" || grade == api.ReviewGradeA) {
		if resp == "" || respCounted {
			return FeedbackOutcomePositive
		}
		return FeedbackOutcomeIgnore
	}
	if delivery == "" && grade == api.ReviewGradeA && !hasRework {
		if resp == "" || respCounted {
			return FeedbackOutcomePositive
		}
	}
	return FeedbackOutcomeIgnore
}

func resolveGradeWeight(weights map[string]float64, grade string) float64 {
	if len(weights) == 0 {
		return 1.0
	}
	g := strings.ToUpper(strings.TrimSpace(grade))
	if w, ok := weights[g]; ok && !isInvalidFloat(w) && w >= 0 {
		return w
	}
	return 1.0
}

type aggregatedSample struct {
	rf            resolvedFeedback
	weight        float64
	attenuation   float64
	tierWeight    float64
	versionWeight float64
	versionState  string
	timeWeight    float64
	decayUsed     bool
	cand          api.ModelCandidateKey
	hasNegativ    bool
	hasPositiv    bool
}

func computeCandidateCorrection(
	target api.ModelCandidateKey,
	matched []resolvedFeedback,
	policy api.SelectionPolicyConfig,
	asOfMs int64,
	scopeKey string,
) api.ScoreCorrectionDetail {
	fb := policy.Feedback
	minSamples := fb.MinSamples
	if minSamples < 0 {
		minSamples = api.DefaultFeedbackMinSamples
	}

	rawCount := 0
	aggMap := make(map[string]*aggregatedSample)
	var aggOrder []string

	for _, rf := range matched {
		recCand := effectiveRecordCandidate(rf.record)
		tierWeight, ok := matchCandidateDecay(target, recCand)
		if !ok {
			continue
		}
		rawCount++

		if rf.outcome == FeedbackOutcomeIgnore || rf.baseWt <= 0 {
			continue
		}

		simWeight := rf.sim.weight
		if simWeight <= 0 {
			continue
		}
		versionWeight, versionState := computeVersionDecay(target.Version, recCand.Version, fb.VersionDecayFactor)
		timeWeight := computeTimeDecay(asOfMs, rf.eventTime, fb.HalfLifeDays)
		attenuation := simWeight * tierWeight * versionWeight * timeWeight
		totalWeight := rf.baseWt * attenuation
		if isInvalidFloat(totalWeight) || totalWeight <= 0 {
			continue
		}
		decayUsed := attenuation < 1.0-floatEpsilon

		key := rf.runKey
		if fb.DedupeByTaskTier {
			key = buildTaskVersionTierKey(rf.taskKey, recCand)
		}

		agg, exists := aggMap[key]
		if !exists {
			agg = &aggregatedSample{
				rf:            rf,
				weight:        totalWeight,
				attenuation:   attenuation,
				tierWeight:    tierWeight,
				versionWeight: versionWeight,
				versionState:  versionState,
				timeWeight:    timeWeight,
				decayUsed:     decayUsed,
				cand:          recCand,
				hasNegativ:    rf.outcome == FeedbackOutcomeNegative,
				hasPositiv:    rf.outcome == FeedbackOutcomePositive,
			}
			aggMap[key] = agg
			aggOrder = append(aggOrder, key)
			continue
		}

		// 同任务同版本档位聚合一次：重试成功不抹去首次返工，重复正向回报不涨分。
		if rf.outcome == FeedbackOutcomeNegative && !agg.hasNegativ {
			agg.rf = rf
			agg.weight = totalWeight
			agg.attenuation = attenuation
			agg.tierWeight = tierWeight
			agg.versionWeight = versionWeight
			agg.versionState = versionState
			agg.timeWeight = timeWeight
			agg.decayUsed = decayUsed
			agg.cand = recCand
			agg.hasNegativ = true
		} else if rf.outcome == FeedbackOutcomePositive {
			agg.hasPositiv = true
		}
	}

	var (
		passWeight                float64
		failWeight                float64
		baseQualifiedWeight       float64
		attenuatedQualifiedWeight float64
		countedCount              int
		exactCount                int
		closeCount                int
		partialCount              int
		decayApplied              bool
		hasTimeDecay              bool
		hasOldVersionDecay        bool
		hasUnknownVersionDecay    bool
		hasTierDecay              bool
		evidenceRuns              []string
		revisionRefs              []string
		simReasonSet              = make(map[string]struct{})
		qualifiedTaskSet          = make(map[string]struct{}, len(aggOrder))
	)
	for _, key := range aggOrder {
		agg := aggMap[key]
		countedCount++
		switch agg.rf.sim.tier {
		case api.SampleSimilarityExact:
			exactCount++
		case api.SampleSimilarityClose:
			closeCount++
		case api.SampleSimilarityPartial:
			partialCount++
		}
		if agg.rf.sim.countsForThreshold {
			qualifiedTaskSet[strings.ToLower(agg.rf.taskKey)] = struct{}{}
			baseQualifiedWeight += agg.rf.baseWt
			attenuatedQualifiedWeight += agg.weight
		}
		for _, r := range agg.rf.sim.reasons {
			if r != "" {
				simReasonSet[r] = struct{}{}
			}
		}
		if agg.decayUsed {
			decayApplied = true
		}
		if agg.timeWeight < 1.0-floatEpsilon {
			hasTimeDecay = true
		}
		if agg.versionWeight < 1.0-floatEpsilon {
			if agg.versionState == versionMatchUnknown {
				hasUnknownVersionDecay = true
			} else {
				hasOldVersionDecay = true
			}
		}
		if agg.tierWeight < 1.0-floatEpsilon {
			hasTierDecay = true
		}
		if agg.hasNegativ {
			failWeight += agg.weight
		} else if agg.hasPositiv {
			passWeight += agg.weight
		}
		if agg.rf.runKey != "" {
			evidenceRuns = append(evidenceRuns, agg.rf.runKey)
		}
		if id := strings.TrimSpace(agg.rf.record.Review.ReviewID); id != "" {
			revisionRefs = append(revisionRefs, id)
		}
	}

	slices.Sort(evidenceRuns)
	slices.Sort(revisionRefs)
	simReasons := make([]string, 0, len(simReasonSet))
	for r := range simReasonSet {
		simReasons = append(simReasons, r)
	}
	slices.Sort(simReasons)

	effectiveWeight := passWeight + failWeight
	qualifiedTasks := len(qualifiedTaskSet)
	sufficient := qualifiedTasks >= minSamples

	netPassRatio := 0.0
	if effectiveWeight > 0 {
		netPassRatio = clampFloat((passWeight-failWeight)/effectiveWeight, -1.0, 1.0)
	}
	strengthFactor := 0.0
	if baseQualifiedWeight > 0 {
		strengthFactor = clampFloat(attenuatedQualifiedWeight/baseQualifiedWeight, 0, 1.0)
	}

	summary := api.EffectiveSampleSummary{
		RawCount:         rawCount,
		AttributedCount:  countedCount,
		EffectiveSamples: effectiveWeight,
		DistinctTasks:    qualifiedTasks,
		PassCount:        passWeight,
		FailCount:        failWeight,
		NetPassRatio:     netPassRatio,
		Sufficient:       sufficient,
		AsOfMs:           asOfMs,
	}
	maxCap, bucketLabel := CorrectionCapForSamples(fb, summary)
	summary.BucketLabel = bucketLabel
	summary.MaxCorrection = maxCap

	delta := 0.0
	reason := ""
	if !fb.Enabled {
		reason = "历史反馈修正已关闭"
	} else if countedCount == 0 || effectiveWeight <= 0 {
		reason = fmt.Sprintf("原始=%d，归因=0，同类有效任务=0，修正为 0", rawCount)
	} else if !sufficient || maxCap <= 0 {
		reason = fmt.Sprintf("原始=%d，归因=%d，同类有效任务=%d（完全一致=%d，同类相近=%d，弱参考=%d），有效权重=%.2f，分档=%s，限幅=0，修正为 0",
			rawCount, countedCount, qualifiedTasks, exactCount, closeCount, partialCount, effectiveWeight, bucketLabel)
		if partialCount > 0 && qualifiedTasks < minSamples {
			reason += "（弱参考样本不计入跨门槛任务数）"
		}
	} else {
		delta = maxCap * netPassRatio * strengthFactor
		reason = fmt.Sprintf("原始=%d，归因=%d，同类有效任务=%d（完全一致=%d，同类相近=%d，弱参考=%d），有效权重=%.2f，强度系数=%.2f，分档=%s，限幅=±%.0f，正=%.2f，负=%.2f，净比例=%.2f，修正=%+.2f",
			rawCount, countedCount, qualifiedTasks, exactCount, closeCount, partialCount, effectiveWeight, strengthFactor, bucketLabel, maxCap, passWeight, failWeight, netPassRatio, delta)
	}

	var notes []string
	if len(simReasons) > 0 {
		notes = append(notes, "相似度折减："+strings.Join(simReasons, "、"))
	}
	if hasTimeDecay {
		notes = append(notes, "含时间衰减")
	}
	if hasOldVersionDecay {
		notes = append(notes, "含旧版本衰减")
	}
	if hasUnknownVersionDecay {
		notes = append(notes, "含未知版本衰减")
	}
	if hasTierDecay {
		notes = append(notes, "含档位元数据缺失衰减")
	}
	if len(notes) > 0 && reason != "" {
		reason += "（" + strings.Join(notes, "；") + "）"
	}

	return api.ScoreCorrectionDetail{
		Delta:          delta,
		AdjustedScore:  delta,
		Clamped:        false,
		Samples:        summary,
		DecayApplied:   decayApplied,
		ScopeKey:       scopeKey,
		EvidenceRunIDs: evidenceRuns,
		RevisionRefs:   revisionRefs,
		Reason:         reason,
		PolicyVersion:  policy.Version,
	}
}

func matchCandidateDecay(target, rec api.ModelCandidateKey) (float64, bool) {
	tExec := strings.ToLower(strings.TrimSpace(target.Executor))
	rExec := strings.ToLower(strings.TrimSpace(rec.Executor))
	if tExec != "" && rExec != "" && tExec != rExec {
		return 0, false
	}

	tProv := strings.ToLower(strings.TrimSpace(target.Provider))
	rProv := strings.ToLower(strings.TrimSpace(rec.Provider))
	if tProv != "" && rProv != "" && tProv != rProv {
		return 0, false
	}

	tAcct := strings.ToLower(strings.TrimSpace(target.AccountID))
	rAcct := strings.ToLower(strings.TrimSpace(rec.AccountID))
	if tAcct != "" && rAcct != "" && tAcct != rAcct {
		return 0, false
	}

	tModel := strings.ToLower(strings.TrimSpace(target.ModelID))
	rModel := strings.ToLower(strings.TrimSpace(rec.ModelID))
	if tModel != "" && rModel != "" && tModel != rModel {
		return 0, false
	}

	tFam := strings.ToLower(strings.TrimSpace(target.ModelFamily))
	rFam := strings.ToLower(strings.TrimSpace(rec.ModelFamily))
	if tFam != "" && rFam != "" && tFam != rFam {
		return 0, false
	}

	tCoord := strings.ToLower(strings.TrimSpace(target.Coord))
	rCoord := strings.ToLower(strings.TrimSpace(rec.Coord))
	hasModelAnchor := (tModel != "" && rModel != "") || (tFam != "" && rFam != "")
	hasExecAnchor := tExec != "" && rExec != ""
	if !hasModelAnchor && !hasExecAnchor {
		if tCoord == "" || rCoord == "" || tCoord != rCoord {
			return 0, false
		}
	}

	// 换档按各自责任记：已知不同档位或不同推理等级严格隔离，仅在单侧缺失元数据时做衰减。
	decay := 1.0
	tTier := strings.ToLower(strings.TrimSpace(target.TierName))
	rTier := strings.ToLower(strings.TrimSpace(rec.TierName))
	switch {
	case tTier != "" && rTier != "":
		if tTier != rTier {
			return 0, false
		}
	case tTier != "" || rTier != "":
		if !hasModelAnchor && (tCoord == "" || tCoord != rCoord) {
			return 0, false
		}
		decay *= defaultMissingTierDecayFactor
	default:
		if !hasModelAnchor && tCoord != "" && rCoord != "" && tCoord != rCoord {
			return 0, false
		}
	}

	tReason := strings.ToLower(strings.TrimSpace(target.Reasoning))
	rReason := strings.ToLower(strings.TrimSpace(rec.Reasoning))
	switch {
	case tReason != "" && rReason != "":
		if tReason != rReason {
			return 0, false
		}
	case tReason != "" || rReason != "":
		decay *= defaultMissingTierDecayFactor
	}

	return decay, true
}

func computeVersionDecay(targetVersion, recordVersion string, factor float64) (float64, string) {
	tv := strings.ToLower(strings.TrimSpace(targetVersion))
	rv := strings.ToLower(strings.TrimSpace(recordVersion))
	// 未知版本（任一侧缺失）不得继承满权。
	if tv == "" || rv == "" {
		d := resolveConservativeDecay(factor)
		if d > defaultMissingTierDecayFactor {
			d = defaultMissingTierDecayFactor
		}
		return d, versionMatchUnknown
	}
	if tv == rv {
		return 1.0, versionMatchSame
	}
	return resolveConservativeDecay(factor), versionMatchMismatch
}

func resolveConservativeDecay(factor float64) float64 {
	if isInvalidFloat(factor) {
		return 0
	}
	return clampFloat(factor, 0, 1.0)
}

func computeTimeDecay(asOfMs, eventTimeMs int64, halfLifeDays float64) float64 {
	if asOfMs <= 0 || eventTimeMs <= 0 || asOfMs <= eventTimeMs {
		return 1.0
	}
	if isInvalidFloat(halfLifeDays) || halfLifeDays <= 0 {
		return 1.0
	}
	ageDays := float64(asOfMs-eventTimeMs) / millisPerDay
	return clampFloat(math.Pow(0.5, ageDays/halfLifeDays), 0, 1.0)
}

func buildTaskVersionTierKey(taskKey string, cand api.ModelCandidateKey) string {
	return strings.Join([]string{
		strings.ToLower(strings.TrimSpace(taskKey)),
		strings.ToLower(strings.TrimSpace(cand.Version)),
		strings.ToLower(strings.TrimSpace(cand.TierName)),
		strings.ToLower(strings.TrimSpace(cand.Reasoning)),
	}, "|")
}

func normalizedSortedList(list []string) []string {
	set := buildNormalizedSet(list)
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
