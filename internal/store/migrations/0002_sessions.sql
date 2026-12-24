CREATE TABLE sessions (
    id             TEXT    NOT NULL PRIMARY KEY,
    workspace_path TEXT    NOT NULL COLLATE NOCASE,
    title          TEXT    NOT NULL DEFAULT '',
    mode           TEXT    NOT NULL CHECK (mode IN ('interactive', 'executor', 'subagent')),
    tier           TEXT    NOT NULL,
    status         TEXT    NOT NULL CHECK (status IN ('idle', 'running', 'waiting_approval', 'waiting_input', 'done', 'failed', 'cancelled')),
    parent_id      TEXT    NOT NULL DEFAULT '',
    fork_seq       INTEGER NOT NULL DEFAULT 0,
    task_id        TEXT    NOT NULL DEFAULT '',
    event_count    INTEGER NOT NULL DEFAULT 0,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL,
    updated_at     INTEGER NOT NULL
);

CREATE INDEX idx_sessions_workspace ON sessions (workspace_path, updated_at DESC);
