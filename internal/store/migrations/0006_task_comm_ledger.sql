-- 按任务追踪中心与按通信实时流水：任务级生命周期/统计与分项明细。
-- 实时通信流水本体保存在进程内存环形缓冲，落库的只有任务聚合。

CREATE TABLE task_runs (
    task_id            TEXT    NOT NULL PRIMARY KEY,
    title              TEXT    NOT NULL DEFAULT '',
    description        TEXT    NOT NULL DEFAULT '',
    source             TEXT    NOT NULL DEFAULT 'session',
    status             TEXT    NOT NULL DEFAULT 'running',
    manual_status      TEXT    NOT NULL DEFAULT '',
    resume_count       INTEGER NOT NULL DEFAULT 0,
    work_ms            INTEGER NOT NULL DEFAULT 0,
    requests           INTEGER NOT NULL DEFAULT 0,
    errors             INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
    estimated_credits  REAL    NOT NULL DEFAULT 0,
    started_at         INTEGER NOT NULL DEFAULT 0,
    ended_at           INTEGER NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL
);

CREATE INDEX idx_task_runs_updated ON task_runs (updated_at DESC);

CREATE TABLE task_run_breakdowns (
    task_id            TEXT    NOT NULL,
    provider           TEXT    NOT NULL,
    model              TEXT    NOT NULL,
    account_id         TEXT    NOT NULL DEFAULT '',
    account_nickname   TEXT    NOT NULL DEFAULT '',
    requests           INTEGER NOT NULL DEFAULT 0,
    errors             INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
    duration_ms        INTEGER NOT NULL DEFAULT 0,
    estimated_credits  REAL    NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL,
    PRIMARY KEY (task_id, provider, model, account_id)
);

CREATE INDEX idx_task_run_breakdowns_updated ON task_run_breakdowns (updated_at DESC);
