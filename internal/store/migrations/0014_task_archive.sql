-- T018/S02 增量迁移：用户级任务档案，在 state.db 跨项目保留每次任务执行。
-- 归档的对象是「任务」，一次任务可被多次下发并在不同档位上执行，因此拆成四张表：
-- archive_tasks 按工作区、清单编号与任务编号归组，archive_runs 按 run_id 挂每次执行，
-- archive_invocations 保留各次委派的原文与执行档位，archive_decisions 保留当时的选型快照。
-- 历史空值一律留空串或 NULL，不做任何推定补值。

-- 任务身份：清单任务按工作区加清单编号加任务编号唯一；独立任务没有清单编号，
-- 按工作区加归档键唯一（归档键含记录时生成，无编号的历史独立任务不会被合并）。
CREATE TABLE archive_tasks (
    task_id      TEXT    NOT NULL PRIMARY KEY,
    workspace_path TEXT  NOT NULL COLLATE NOCASE,
    list_id      TEXT    NOT NULL DEFAULT '',
    task_no      TEXT    NOT NULL DEFAULT '',
    title        TEXT    NOT NULL DEFAULT '',
    standalone   INTEGER NOT NULL DEFAULT 0 CHECK (standalone IN (0, 1)),
    category     TEXT    NOT NULL DEFAULT '',
    stack        TEXT    NOT NULL DEFAULT '',
    version      TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL,
    updated_at   INTEGER NOT NULL
);

CREATE UNIQUE INDEX idx_archive_tasks_identity
    ON archive_tasks (workspace_path, list_id, task_no)
    WHERE standalone = 0;

CREATE UNIQUE INDEX idx_archive_tasks_standalone
    ON archive_tasks (workspace_path, task_no)
    WHERE standalone = 1;

-- 过滤索引：项目、类别、技术栈、版本与时间检索都从这里走。
CREATE INDEX idx_archive_tasks_category ON archive_tasks (category, created_at DESC);
CREATE INDEX idx_archive_tasks_stack ON archive_tasks (stack, created_at DESC);
CREATE INDEX idx_archive_tasks_version ON archive_tasks (version, created_at DESC);
CREATE INDEX idx_archive_tasks_created ON archive_tasks (created_at DESC, task_id DESC);

-- 单次执行：一个 run_id 只有一行，同一任务的历次换档执行各自成行。
CREATE TABLE archive_runs (
    run_id        TEXT    NOT NULL PRIMARY KEY,
    task_id       TEXT    NOT NULL,
    request_id    TEXT    NOT NULL DEFAULT '',
    request_fingerprint TEXT NOT NULL DEFAULT '',
    executor      TEXT    NOT NULL DEFAULT '',
    tier          TEXT    NOT NULL DEFAULT '',
    coord         TEXT    NOT NULL DEFAULT '',
    model_source  TEXT    NOT NULL DEFAULT '',
    model_id      TEXT    NOT NULL DEFAULT '',
    reasoning     TEXT    NOT NULL DEFAULT '',
    status        TEXT    NOT NULL DEFAULT '',
    result_status TEXT    NOT NULL DEFAULT '' CHECK (result_status IN ('', 'done', 'partial', 'blocked')),
    exit_code     INTEGER NOT NULL DEFAULT -1,
    files_changed INTEGER NOT NULL DEFAULT 0,
    error_message TEXT    NOT NULL DEFAULT '',
    started_at    INTEGER NOT NULL DEFAULT 0,
    finished_at   INTEGER NOT NULL DEFAULT 0,
    elapsed_sec   REAL    NOT NULL DEFAULT 0,
    recorded_at   INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL
);

CREATE INDEX idx_archive_runs_task ON archive_runs (task_id, started_at ASC, run_id ASC);

-- 同一任务内请求键唯一，沿用 dispatches 的 request_id 去重口径；未提供键时为空串，不参与唯一性。
CREATE UNIQUE INDEX idx_archive_runs_request ON archive_runs (task_id, request_id) WHERE request_id <> '';

-- 委派原文：每次委派追加一行，重复关联同一 run_id 时原样保留首次记录的正文。
CREATE TABLE archive_invocations (
    id            INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    task_id       TEXT    NOT NULL,
    run_id        TEXT    NOT NULL DEFAULT '',
    request_id    TEXT    NOT NULL DEFAULT '',
    source_path   TEXT    NOT NULL DEFAULT '',
    prompt        TEXT    NOT NULL DEFAULT '',
    tier          TEXT    NOT NULL DEFAULT '',
    executor      TEXT    NOT NULL DEFAULT '',
    coord         TEXT    NOT NULL DEFAULT '',
    recorded_at   INTEGER NOT NULL
);

CREATE INDEX idx_archive_invocations_run ON archive_invocations (run_id);
CREATE INDEX idx_archive_invocations_task ON archive_invocations (task_id, id);

-- 按 run_id 回填，重复执行不产生重复关联。
CREATE UNIQUE INDEX idx_archive_invocations_dedup
    ON archive_invocations (task_id, run_id) WHERE run_id <> '';

-- 选型决策快照：为 S07 的评价修订留版本位，同一运行可追加多个修订版本，有效版本由 S07 切换。
CREATE TABLE archive_decisions (
    id               INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    task_id          TEXT    NOT NULL,
    run_id           TEXT    NOT NULL,
    revision         INTEGER NOT NULL DEFAULT 0,
    policy_version   TEXT    NOT NULL DEFAULT '',
    policy_json      TEXT    NOT NULL DEFAULT '{}',
    candidates_json  TEXT    NOT NULL DEFAULT '[]',
    sample_json      TEXT    NOT NULL DEFAULT '{}',
    chosen_json      TEXT    NOT NULL DEFAULT '',
    cost_json        TEXT    NOT NULL DEFAULT '',
    manual_override  INTEGER NOT NULL DEFAULT 0 CHECK (manual_override IN (0, 1)),
    reason           TEXT    NOT NULL DEFAULT '',
    decided_at       INTEGER NOT NULL DEFAULT 0,
    recorded_at      INTEGER NOT NULL
);

-- 同一运行的同一修订版本只落一行，重复入库不覆盖首次决策快照。
CREATE UNIQUE INDEX idx_archive_decisions_version ON archive_decisions (run_id, revision);

-- S07 的评价修订按任务与运行读取，评价表的物理结构由 S07 的迁移与仓库负责，这里只留查询索引。
CREATE INDEX idx_archive_decisions_task ON archive_decisions (task_id, decided_at DESC, id DESC);
