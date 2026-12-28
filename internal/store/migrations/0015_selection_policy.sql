-- 每次发布追加一个版本。规则与档位共用版本号，决策只需记录一个时间点。
CREATE TABLE selection_policy_versions (
    version      INTEGER PRIMARY KEY,
    config_json  TEXT NOT NULL CHECK (json_type(config_json) = 'object'),
    updated_at   INTEGER NOT NULL
);

-- 与 api.DefaultSelectionPolicyConfig 对齐，基准总量仅用于单次选型，不继承 token_quota。
INSERT INTO selection_policy_versions (version, config_json, updated_at) VALUES (1, '{
    "name":"default","enabled":true,"baselineTotal":100,
    "weights":{"quality":0.45,"cost":0.30,"trackRecord":0.20,"latency":0.05},
    "categories":{},
    "defaultCategory":{"category":"general","baseThreshold":60,"maxThreshold":95,
        "baseBudget":10,"maxBudget":100,"difficultyThresholdScale":1,"importanceBudgetScale":1},
    "feedback":{"enabled":true,"minSamples":3,"halfLifeDays":30,"versionDecayFactor":0.5,
        "countedResponsibilities":["model"],"dedupeByTaskTier":true,"buckets":[
            {"minSamples":0,"maxSamples":2,"maxDelta":0,"label":"0-2"},
            {"minSamples":3,"maxSamples":5,"maxDelta":1,"label":"3-5"},
            {"minSamples":6,"maxSamples":10,"maxDelta":2,"label":"6-10"},
            {"minSamples":11,"maxSamples":20,"maxDelta":3,"label":"11-20"},
            {"minSamples":21,"maxSamples":50,"maxDelta":5,"label":"21-50"},
            {"minSamples":51,"maxDelta":8,"label":"51+"}]},
    "retry":{"maxReworkSameTier":1,"maxChannelSwitches":2,"maxEscalations":1,
        "maxTotalAttempts":4,"maxBudgetOverrunRatio":0.5},
    "legacyPriceMap":{"scale":1,"baselineTotal":100,"preserveOriginal":true},
    "scoreSourceWeights":{"measured":1,"folded":0.85,"user_given":0.75,"estimated":0.6},
    "allowEstimatedScores":true
}', unixepoch() * 1000);

-- 空渠道与空账号对应档位默认值。只追加变更的档位，删除标记阻止重建同名档位时复用旧覆盖。
CREATE TABLE selection_cost_profiles (
    template_name   TEXT NOT NULL,
    tier_name       TEXT NOT NULL,
    provider        TEXT NOT NULL DEFAULT '',
    account_id      TEXT NOT NULL DEFAULT '',
    policy_version  INTEGER NOT NULL REFERENCES selection_policy_versions(version),
    relative_cost   REAL CHECK (relative_cost > 0 AND relative_cost <= 1.7976931348623157e308),
    cost_source     TEXT NOT NULL DEFAULT '',
    legacy_price    INTEGER,
    details_json    TEXT NOT NULL CHECK (json_type(details_json) = 'object'),
    deleted         INTEGER NOT NULL DEFAULT 0 CHECK (deleted IN (0, 1)),
    PRIMARY KEY (template_name, tier_name, provider, account_id, policy_version)
);

-- SQLite 的 INTEGER 亲和性仍允许写入非数字文本。只映射合法正价格，原表和原始来源说明保持不变。
INSERT INTO selection_cost_profiles (
    template_name, tier_name, policy_version, relative_cost, cost_source, legacy_price, details_json
)
SELECT template_name, tier_name, 1,
    CASE WHEN typeof(price) = 'integer' AND price > 0 THEN price END,
    CASE WHEN typeof(price) = 'integer' AND price > 0 THEN 'legacy_price' ELSE 'unknown' END,
    CASE WHEN typeof(price) = 'integer' THEN price END,
    json_object('coord', coord, 'readiness', readiness, 'metricScores', json_object(
        'intelligence_index', json_object('value', nullif(intelligence_index, 0), 'source', score_source, 'sourceNote', score_source_note),
        'swe_atlas_qna', json_object('value', swe_atlas_qna, 'source', score_source, 'sourceNote', score_source_note),
        'terminal_bench', json_object('value', terminal_bench, 'source', score_source, 'sourceNote', score_source_note),
        'frontier_code', json_object('value', frontier_code, 'source', score_source, 'sourceNote', score_source_note)
    ))
FROM executor_scores;
