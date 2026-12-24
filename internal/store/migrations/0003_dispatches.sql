CREATE TABLE dispatches (
    run_id          TEXT    NOT NULL PRIMARY KEY,
    task_key        TEXT    NOT NULL,
    workspace_path  TEXT    NOT NULL COLLATE NOCASE,
    list_id         TEXT    NOT NULL,
    slice_id        TEXT    NOT NULL,
    title           TEXT    NOT NULL DEFAULT '',
    tier            TEXT    NOT NULL DEFAULT '',
    session_id      TEXT    NOT NULL DEFAULT '',
    log_path        TEXT    NOT NULL DEFAULT '',
    result_path     TEXT    NOT NULL DEFAULT '',
    status          TEXT    NOT NULL CHECK (status IN ('running', 'done', 'failed', 'timeout', 'cancelled')),
    exit_code       INTEGER NOT NULL DEFAULT -1,
    files_changed   INTEGER NOT NULL DEFAULT 0,
    result_status   TEXT    NOT NULL DEFAULT '' CHECK (result_status IN ('', 'done', 'partial', 'blocked')),
    error_message   TEXT    NOT NULL DEFAULT '',
    started_at      INTEGER NOT NULL,
    finished_at     INTEGER NOT NULL DEFAULT 0,
    elapsed_sec     REAL    NOT NULL DEFAULT 0
);

CREATE INDEX idx_dispatches_workspace ON dispatches (workspace_path, started_at DESC);
CREATE INDEX idx_dispatches_task ON dispatches (task_key, started_at DESC);
