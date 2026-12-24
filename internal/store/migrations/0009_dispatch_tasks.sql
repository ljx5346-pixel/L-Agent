-- S01 增量迁移：在既有 dispatches 上补充任务受理与生命周期字段。
-- SQLite 无法直接修改 CHECK 约束，故以重建表方式迁移：旧行按原值完整复制，
-- 旧终态（running/done/failed/timeout/cancelled）原样保留，新列取缺省值。
CREATE TABLE dispatches_next (
    run_id              TEXT    NOT NULL PRIMARY KEY,
    task_key            TEXT    NOT NULL,
    workspace_path      TEXT    NOT NULL COLLATE NOCASE,
    list_id             TEXT    NOT NULL,
    slice_id            TEXT    NOT NULL,
    title               TEXT    NOT NULL DEFAULT '',
    tier                TEXT    NOT NULL DEFAULT '',
    session_id          TEXT    NOT NULL DEFAULT '',
    log_path            TEXT    NOT NULL DEFAULT '',
    result_path         TEXT    NOT NULL DEFAULT '',
    status              TEXT    NOT NULL CHECK (status IN ('queued', 'running', 'done', 'failed', 'timeout', 'cancelled')),
    exit_code           INTEGER NOT NULL DEFAULT -1,
    files_changed       INTEGER NOT NULL DEFAULT 0,
    result_status       TEXT    NOT NULL DEFAULT '' CHECK (result_status IN ('', 'done', 'partial', 'blocked')),
    error_message       TEXT    NOT NULL DEFAULT '',
    started_at          INTEGER NOT NULL,
    finished_at         INTEGER NOT NULL DEFAULT 0,
    elapsed_sec         REAL    NOT NULL DEFAULT 0,
    request_id          TEXT    NOT NULL DEFAULT '',
    request_fingerprint TEXT    NOT NULL DEFAULT '',
    origin              TEXT    NOT NULL DEFAULT '',
    executor            TEXT    NOT NULL DEFAULT '',
    metadata            TEXT    NOT NULL DEFAULT '{}',
    seq                 INTEGER NOT NULL DEFAULT 0,
    prompt              TEXT    NOT NULL DEFAULT '',
    coord               TEXT    NOT NULL DEFAULT '',
    timeout_sec         INTEGER NOT NULL DEFAULT 0
);

INSERT INTO dispatches_next (
    run_id, task_key, workspace_path, list_id, slice_id, title, tier, session_id,
    log_path, result_path, status, exit_code, files_changed, result_status, error_message,
    started_at, finished_at, elapsed_sec
)
SELECT
    run_id, task_key, workspace_path, list_id, slice_id, title, tier, session_id,
    log_path, result_path, status, exit_code, files_changed, result_status, error_message,
    started_at, finished_at, elapsed_sec
FROM dispatches;

DROP TABLE dispatches;
ALTER TABLE dispatches_next RENAME TO dispatches;

CREATE INDEX idx_dispatches_workspace ON dispatches (workspace_path, started_at DESC);
CREATE INDEX idx_dispatches_task ON dispatches (task_key, started_at DESC);

-- 请求幂等键：同一工作区内非空 request_id 唯一；未提供键时该列空串，多条重复标题互不冲突。
CREATE UNIQUE INDEX idx_dispatches_request ON dispatches (workspace_path, request_id) WHERE request_id <> '';

-- 排队与先到先服务顺序依赖 seq 单调递增；旧行 seq 为 0，按 started_at 排在前面。
CREATE INDEX idx_dispatches_seq ON dispatches (workspace_path, seq);
