package api

// 选型策略默认常量与三类榜单标识。
const (
	// DefaultSelectionBaselineTotal 是相对成本的默认基准总量。
	DefaultSelectionBaselineTotal = 100.0
	// DefaultSelectionPolicyVersion 是新建默认策略的起始版本号。
	DefaultSelectionPolicyVersion = 1
	// DefaultFeedbackMinSamples 是触发历史修正的默认最小有效样本数。
	DefaultFeedbackMinSamples = 3

	// 三类模型榜单标识。
	RankBoardCapability  = "capability"
	RankBoardTrackRecord = "track_record"
	RankBoardValue       = "value"

	// 历史样本相似度分层标识。
	SampleSimilarityExact   = "exact"
	SampleSimilarityClose   = "close"
	SampleSimilarityPartial = "partial"
	SampleSimilarityNone    = "none"
)

// SelectionObjectiveWeights 定义合格候选综合比较的维度权重。
type SelectionObjectiveWeights struct {
	Quality     float64 `json:"quality"`
	Cost        float64 `json:"cost"`
	TrackRecord float64 `json:"trackRecord"`
	Latency     float64 `json:"latency"`
}

// CategorySelectionRule 定义单个任务类别的指标权重、门槛、预算与必要能力。
type CategorySelectionRule struct {
	Category                  string             `json:"category"`
	MetricWeights             map[string]float64 `json:"metricWeights,omitempty"`
	RequiredCapabilities      []string           `json:"requiredCapabilities,omitempty"`
	BaseThreshold             float64            `json:"baseThreshold"`
	MaxThreshold              float64            `json:"maxThreshold"`
	BaseBudget                float64            `json:"baseBudget"`
	MaxBudget                 float64            `json:"maxBudget"`
	DifficultyThresholdScale  float64            `json:"difficultyThresholdScale"`
	ImportanceBudgetScale     float64            `json:"importanceBudgetScale"`
	ReferenceDiscount         float64            `json:"referenceDiscount"`
	DependencyBoost           float64            `json:"dependencyBoost"`
	AllowSubjectiveEscalation bool               `json:"allowSubjectiveEscalation"`
	MaxSubjectiveBoost        float64            `json:"maxSubjectiveBoost"`
}

// SampleCapBucket 定义有效样本区间对应的修正分限幅上限。
type SampleCapBucket struct {
	MinSamples int `json:"minSamples"`
	// MaxSamples 为 nil 表示无上限（如 51+）。
	MaxSamples *int    `json:"maxSamples,omitempty"`
	MaxDelta   float64 `json:"maxDelta"`
	Label      string  `json:"label"`
}

// FeedbackCorrectionPolicy 定义历史反馈修正、衰减与样本分档限幅规则。
type FeedbackCorrectionPolicy struct {
	Enabled                    bool               `json:"enabled"`
	MinSamples                 int                `json:"minSamples"`
	Buckets                    []SampleCapBucket  `json:"buckets,omitempty"`
	HalfLifeDays               float64            `json:"halfLifeDays"`
	VersionDecayFactor         float64            `json:"versionDecayFactor"`
	GradeWeights               map[string]float64 `json:"gradeWeights,omitempty"`
	CountedResponsibilities    []string           `json:"countedResponsibilities,omitempty"`
	DedupeByTaskTier           bool               `json:"dedupeByTaskTier"`
	IncludePartialAsPassWeight float64            `json:"includePartialAsPassWeight"`
}

// RetryEscalationPolicy 定义返工、换渠道、升档次数与超额幅度限制。
type RetryEscalationPolicy struct {
	MaxReworkSameTier     int     `json:"maxReworkSameTier"`
	MaxChannelSwitches    int     `json:"maxChannelSwitches"`
	MaxEscalations        int     `json:"maxEscalations"`
	MaxTotalAttempts      int     `json:"maxTotalAttempts"`
	MaxBudgetOverrunRatio float64 `json:"maxBudgetOverrunRatio"`
	MaxThresholdStep      float64 `json:"maxThresholdStep"`
	AllowAutoDowngrade    bool    `json:"allowAutoDowngrade"`
}

// LegacyPriceMapping 记录旧整数价格到正小数相对成本的显式映射口径。
type LegacyPriceMapping struct {
	Formula          string  `json:"formula,omitempty"`
	Scale            float64 `json:"scale"`
	BaselineTotal    float64 `json:"baselineTotal"`
	PreserveOriginal bool    `json:"preserveOriginal"`
	Note             string  `json:"note,omitempty"`
}

// SelectionPolicyConfig 是带版本号的完整选型策略配置。
type SelectionPolicyConfig struct {
	Version              int                              `json:"version"`
	Name                 string                           `json:"name,omitempty"`
	Description          string                           `json:"description,omitempty"`
	BaselineTotal        float64                          `json:"baselineTotal"`
	Enabled              bool                             `json:"enabled"`
	Weights              SelectionObjectiveWeights        `json:"weights"`
	Categories           map[string]CategorySelectionRule `json:"categories,omitempty"`
	DefaultCategory      CategorySelectionRule            `json:"defaultCategory"`
	Feedback             FeedbackCorrectionPolicy         `json:"feedback"`
	Retry                RetryEscalationPolicy            `json:"retry"`
	LegacyPriceMap       LegacyPriceMapping               `json:"legacyPriceMap"`
	ScoreSourceWeights   map[string]float64               `json:"scoreSourceWeights,omitempty"`
	AllowEstimatedScores bool                             `json:"allowEstimatedScores"`
	UpdatedAt            int64                            `json:"updatedAt,omitempty"`
	UpdatedBy            string                           `json:"updatedBy,omitempty"`
	ChangeNote           string                           `json:"changeNote,omitempty"`
	PolicyHash           string                           `json:"policyHash,omitempty"`
}

// SelectionCostProfile 按执行器、渠道、账号与版本档位描述模型家族、相对成本与逐项分值来源。
type SelectionCostProfile struct {
	Executor     string                 `json:"executor"`
	Provider     string                 `json:"provider,omitempty"`
	AccountID    string                 `json:"accountId,omitempty"`
	TierName     string                 `json:"tierName"`
	ModelFamily  string                 `json:"modelFamily,omitempty"`
	ModelID      string                 `json:"modelId,omitempty"`
	Version      string                 `json:"version,omitempty"`
	Reasoning    string                 `json:"reasoning,omitempty"`
	RelativeCost RelativeCost           `json:"relativeCost"`
	Capabilities []string               `json:"capabilities,omitempty"`
	MetricScores map[string]MetricValue `json:"metricScores,omitempty"`
	Readiness    string                 `json:"readiness,omitempty"`
	UpdatedAt    int64                  `json:"updatedAt,omitempty"`
}

// SelectionReplayParams 是只读选型模拟/对比的入参；不会触发真实下发或写评价。
type SelectionReplayParams struct {
	WorkspacePath        string                 `json:"workspacePath,omitempty"`
	PolicyVersion        *int                   `json:"policyVersion,omitempty"`
	Policy               *SelectionPolicyConfig `json:"policy,omitempty"`
	ComparePolicyVersion *int                   `json:"comparePolicyVersion,omitempty"`
	ComparePolicy        *SelectionPolicyConfig `json:"comparePolicy,omitempty"`
	TaskUIDs             []string               `json:"taskUids,omitempty"`
	RunIDs               []string               `json:"runIds,omitempty"`
	Category             string                 `json:"category,omitempty"`
	AsOfMs               *int64                 `json:"asOfMs,omitempty"`
	DisableFeedback      bool                   `json:"disableFeedback,omitempty"`
	IncludeCandidates    bool                   `json:"includeCandidates,omitempty"`
	Offset               int                    `json:"offset,omitempty"`
	Limit                int                    `json:"limit,omitempty"`
}

// SelectionReplayItem 描述单条历史任务在新旧规则下的对比结果。
type SelectionReplayItem struct {
	RunID           string                     `json:"runId"`
	TaskUID         string                     `json:"taskUid,omitempty"`
	ListID          string                     `json:"listId,omitempty"`
	TaskID          string                     `json:"taskId,omitempty"`
	SliceID         string                     `json:"sliceId,omitempty"`
	Category        string                     `json:"category,omitempty"`
	ActualCandidate *ModelCandidateKey         `json:"actualCandidate,omitempty"`
	ActualDelivery  string                     `json:"actualDelivery,omitempty"`
	ActualGrade     string                     `json:"actualGrade,omitempty"`
	Baseline        *SelectionDecisionSnapshot `json:"baseline,omitempty"`
	Proposed        *SelectionDecisionSnapshot `json:"proposed,omitempty"`
	Changed         bool                       `json:"changed"`
	CostDelta       *float64                   `json:"costDelta,omitempty"`
	ScoreDelta      *float64                   `json:"scoreDelta,omitempty"`
	Notes           string                     `json:"notes,omitempty"`
}

// SelectionReplayResult 是只读选型模拟对比结果。
type SelectionReplayResult struct {
	BaselineVersion int                   `json:"baselineVersion"`
	ProposedVersion int                   `json:"proposedVersion"`
	AsOfMs          *int64                `json:"asOfMs,omitempty"`
	Total           int                   `json:"total"`
	ChangedCount    int                   `json:"changedCount"`
	Items           []SelectionReplayItem `json:"items"`
	ReadOnly        bool                  `json:"readOnly"`
}

// ModelRankRow 是三类榜单（能力、实战、性价比）中的单行模型统计。
type ModelRankRow struct {
	Rank             int                    `json:"rank"`
	Candidate        ModelCandidateKey      `json:"candidate"`
	Readiness        string                 `json:"readiness,omitempty"`
	Cost             RelativeCost           `json:"cost"`
	CapabilityScore  *float64               `json:"capabilityScore,omitempty"`
	TrackRecordScore *float64               `json:"trackRecordScore,omitempty"`
	ValueScore       *float64               `json:"valueScore,omitempty"`
	EfficiencyScore  *float64               `json:"efficiencyScore,omitempty"`
	ReliabilityRate  *float64               `json:"reliabilityRate,omitempty"`
	CoverageRate     *float64               `json:"coverageRate,omitempty"`
	ReworkRate       *float64               `json:"reworkRate,omitempty"`
	ReworkCost       *float64               `json:"reworkCost,omitempty"`
	SampleCount      int                    `json:"sampleCount"`
	EffectiveSamples float64                `json:"effectiveSamples"`
	DistinctTasks    int                    `json:"distinctTasks,omitempty"`
	SampleWeight     float64                `json:"sampleWeight,omitempty"`
	SampleSufficient bool                   `json:"sampleSufficient"`
	CorrectionReason string                 `json:"correctionReason,omitempty"`
	EstimatedUsed    bool                   `json:"estimatedUsed"`
	MissingMetrics   []string               `json:"missingMetrics,omitempty"`
	Correction       *ScoreCorrectionDetail `json:"correction,omitempty"`
	PredictedOnly    bool                   `json:"predictedOnly,omitempty"`
}

// ModelRankBoard 描述单个榜单视图的返回结果。
type ModelRankBoard struct {
	Board         string         `json:"board"`
	Category      string         `json:"category,omitempty"`
	PolicyVersion int            `json:"policyVersion"`
	AsOfMs        *int64         `json:"asOfMs,omitempty"`
	Rows          []ModelRankRow `json:"rows"`
}

// DefaultSampleCapBuckets 返回约定的六档有效样本修正限幅（0、±1、±2、±3、±5、±8）。
func DefaultSampleCapBuckets() []SampleCapBucket {
	m2, m5, m10, m20, m50 := 2, 5, 10, 20, 50
	return []SampleCapBucket{
		{MinSamples: 0, MaxSamples: &m2, MaxDelta: 0, Label: "0-2"},
		{MinSamples: 3, MaxSamples: &m5, MaxDelta: 1, Label: "3-5"},
		{MinSamples: 6, MaxSamples: &m10, MaxDelta: 2, Label: "6-10"},
		{MinSamples: 11, MaxSamples: &m20, MaxDelta: 3, Label: "11-20"},
		{MinSamples: 21, MaxSamples: &m50, MaxDelta: 5, Label: "21-50"},
		{MinSamples: 51, MaxSamples: nil, MaxDelta: 8, Label: "51+"},
	}
}

// DefaultSelectionPolicyConfig 返回基准总量 100 的默认选型策略配置。
func DefaultSelectionPolicyConfig() SelectionPolicyConfig {
	return SelectionPolicyConfig{
		Version:       DefaultSelectionPolicyVersion,
		Name:          "default",
		BaselineTotal: DefaultSelectionBaselineTotal,
		Enabled:       true,
		Weights: SelectionObjectiveWeights{
			Quality:     0.45,
			Cost:        0.30,
			TrackRecord: 0.20,
			Latency:     0.05,
		},
		Categories: map[string]CategorySelectionRule{},
		DefaultCategory: CategorySelectionRule{
			Category:                  "general",
			BaseThreshold:             60,
			MaxThreshold:              95,
			BaseBudget:                10,
			MaxBudget:                 DefaultSelectionBaselineTotal,
			DifficultyThresholdScale:  1.0,
			ImportanceBudgetScale:     1.0,
			AllowSubjectiveEscalation: false,
		},
		Feedback: FeedbackCorrectionPolicy{
			Enabled:                 true,
			MinSamples:              DefaultFeedbackMinSamples,
			Buckets:                 DefaultSampleCapBuckets(),
			HalfLifeDays:            30,
			VersionDecayFactor:      0.5,
			CountedResponsibilities: []string{AttributionModel},
			DedupeByTaskTier:        true,
		},
		Retry: RetryEscalationPolicy{
			MaxReworkSameTier:     1,
			MaxChannelSwitches:    2,
			MaxEscalations:        1,
			MaxTotalAttempts:      4,
			MaxBudgetOverrunRatio: 0.5,
			AllowAutoDowngrade:    false,
		},
		LegacyPriceMap: LegacyPriceMapping{
			Scale:            1.0,
			BaselineTotal:    DefaultSelectionBaselineTotal,
			PreserveOriginal: true,
		},
		ScoreSourceWeights: map[string]float64{
			MetricScoreSourceMeasured:  1.0,
			MetricScoreSourceFolded:    0.85,
			MetricScoreSourceUserGiven: 0.75,
			MetricScoreSourceEstimated: 0.6,
		},
		AllowEstimatedScores: true,
	}
}
