-- T018/S07 增量迁移：运行验收评价与修订版本，把运行证据、主 Agent 验收与用户纠正连成可追溯样本。
-- 同一运行按修订版本追加多行，effective 标记当前有效版本，created_at 与 superseded_at 组成
-- 该版本的有效区间，使纠正后仍能按旧截止时点复算。等级与是否计入能力样本由仓库按交付、
-- 补救量与责任推导后落库，缺省值保持「不计入」，不推定通过。

CREATE TABLE task_reviews (
    review_id        TEXT    NOT NULL PRIMARY KEY,
    task_id          TEXT    NOT NULL,
    run_id           TEXT    NOT NULL,
    workspace_path   TEXT    NOT NULL COLLATE NOCASE,
    revision         INTEGER NOT NULL DEFAULT 0,
    previous_review_id TEXT  NOT NULL DEFAULT '',
    idempotency_key  TEXT    NOT NULL DEFAULT '',
    executor         TEXT    NOT NULL DEFAULT '',
    tier             TEXT    NOT NULL DEFAULT '',
    coord            TEXT    NOT NULL DEFAULT '',
    model_source     TEXT    NOT NULL DEFAULT '',
    model_id         TEXT    NOT NULL DEFAULT '',
    reasoning        TEXT    NOT NULL DEFAULT '',
    execution_status TEXT    NOT NULL DEFAULT '',
    delivery_status  TEXT    NOT NULL DEFAULT '',
    review_status    TEXT    NOT NULL DEFAULT 'unreviewed'
                     CHECK (review_status IN ('unreviewed', 'reviewed', 'corrected', 'voided')),
    grade            TEXT    NOT NULL DEFAULT 'N' CHECK (grade IN ('A', 'B', 'C', 'D', 'E', 'N')),
    counts_toward_sample INTEGER NOT NULL DEFAULT 0 CHECK (counts_toward_sample IN (0, 1)),
    responsibility   TEXT    NOT NULL DEFAULT 'unknown',
    remediation      TEXT    NOT NULL DEFAULT 'none',
    remediation_rounds INTEGER NOT NULL DEFAULT 0,
    remediation_files_changed INTEGER NOT NULL DEFAULT 0,
    remediation_elapsed_sec REAL NOT NULL DEFAULT 0,
    reviewer_kind    TEXT    NOT NULL DEFAULT '',
    reviewer_id      TEXT    NOT NULL DEFAULT '',
    reviewer_version TEXT    NOT NULL DEFAULT '',
    is_user_correction INTEGER NOT NULL DEFAULT 0 CHECK (is_user_correction IN (0, 1)),
    voided           INTEGER NOT NULL DEFAULT 0 CHECK (voided IN (0, 1)),
    void_reason      TEXT    NOT NULL DEFAULT '',
    criteria_json    TEXT    NOT NULL DEFAULT '[]',
    evidence_json    TEXT    NOT NULL DEFAULT 'null',
    summary          TEXT    NOT NULL DEFAULT '',
    notes            TEXT    NOT NULL DEFAULT '',
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL,
    superseded_at    INTEGER NOT NULL DEFAULT 0,
    effective        INTEGER NOT NULL DEFAULT 0 CHECK (effective IN (0, 1))
);

-- 同一运行的修订版本号唯一，重复提交同版本不落第二行。
CREATE UNIQUE INDEX idx_task_reviews_run_revision ON task_reviews (run_id, revision);

-- 同一运行同一时刻只允许一个有效版本，切换在事务内完成。
CREATE UNIQUE INDEX idx_task_reviews_effective ON task_reviews (run_id) WHERE effective = 1;

-- 幂等键在同一工作区内唯一，重复提交返回既有记录且不增样本。
CREATE UNIQUE INDEX idx_task_reviews_idem
    ON task_reviews (workspace_path, idempotency_key) WHERE idempotency_key <> '';

-- 按任务与档位读取有效证据。
CREATE INDEX idx_task_reviews_task ON task_reviews (task_id, created_at ASC, review_id ASC);
CREATE INDEX idx_task_reviews_candidate ON task_reviews (executor, tier, created_at ASC);

-- 按截止时点复算有效版本时走有效区间。
CREATE INDEX idx_task_reviews_effective_span ON task_reviews (created_at, superseded_at);
