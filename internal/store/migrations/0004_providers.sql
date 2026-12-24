-- M3 渠道中心：渠道启停与配置、账号非敏感元数据、聚合路由配置、续期与探测日志、
-- Token 用量账本，以及 myagent migrate 只读导入的自动化任务草稿与微信通讯录。
-- 账号凭据正文不落库，仅以 credential_ref 指向 credentials/ 下的 DPAPI 加密文件。

CREATE TABLE provider_configs (
    provider      TEXT    NOT NULL PRIMARY KEY,
    enabled       INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    order_index   INTEGER NOT NULL DEFAULT 0,
    settings_json TEXT    NOT NULL DEFAULT '{}',
    updated_at    INTEGER NOT NULL
);

CREATE TABLE provider_accounts (
    id              TEXT    NOT NULL PRIMARY KEY,
    provider        TEXT    NOT NULL,
    nickname        TEXT    NOT NULL DEFAULT '',
    enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    credential_ref  TEXT    NOT NULL,
    refreshable     INTEGER NOT NULL DEFAULT 0 CHECK (refreshable IN (0, 1)),
    status          TEXT    NOT NULL DEFAULT 'ok',
    last_error      TEXT    NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL,
    expires_at      INTEGER NOT NULL DEFAULT 0,
    last_refresh_at INTEGER NOT NULL DEFAULT 0,
    rate_limits_json TEXT   NOT NULL DEFAULT '{}',
    quota_json      TEXT    NOT NULL DEFAULT '{}',
    meta_json       TEXT    NOT NULL DEFAULT '{}'
);

CREATE INDEX idx_provider_accounts_provider ON provider_accounts (provider, enabled, created_at);

CREATE TABLE aggregate_settings (
    id              INTEGER NOT NULL PRIMARY KEY CHECK (id = 1),
    order_mode      TEXT    NOT NULL DEFAULT 'expiry' CHECK (order_mode IN ('expiry', 'manual')),
    merges_json     TEXT    NOT NULL DEFAULT '{}',
    allowed_json    TEXT    NOT NULL DEFAULT '{}',
    rejections_json TEXT    NOT NULL DEFAULT '{}',
    order_json      TEXT    NOT NULL DEFAULT '{}',
    updated_at      INTEGER NOT NULL
);

CREATE TABLE refresh_logs (
    id         INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    ts         INTEGER NOT NULL,
    provider   TEXT    NOT NULL,
    account_id TEXT    NOT NULL DEFAULT '',
    action     TEXT    NOT NULL,
    status     TEXT    NOT NULL,
    summary    TEXT    NOT NULL DEFAULT '',
    detail     TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_refresh_logs_ts ON refresh_logs (ts DESC);

CREATE TABLE token_ledger_daily (
    day                TEXT    NOT NULL,
    provider           TEXT    NOT NULL,
    model              TEXT    NOT NULL,
    requests           INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    updated_at         INTEGER NOT NULL,
    PRIMARY KEY (day, provider, model)
);

CREATE TABLE token_ledger_tasks (
    task_id            TEXT    NOT NULL,
    title              TEXT    NOT NULL DEFAULT '',
    provider           TEXT    NOT NULL,
    model              TEXT    NOT NULL,
    requests           INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    first_ts           INTEGER NOT NULL,
    last_ts            INTEGER NOT NULL,
    PRIMARY KEY (task_id, provider, model)
);

CREATE INDEX idx_token_ledger_tasks_last ON token_ledger_tasks (last_ts DESC);

CREATE TABLE imported_automations (
    id              TEXT    NOT NULL PRIMARY KEY,
    name            TEXT    NOT NULL DEFAULT '',
    enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    payload_json    TEXT    NOT NULL DEFAULT '{}',
    updated_at      INTEGER NOT NULL
);

CREATE TABLE imported_contacts (
    id              TEXT    NOT NULL PRIMARY KEY,
    name            TEXT    NOT NULL DEFAULT '',
    enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    payload_json    TEXT    NOT NULL DEFAULT '{}',
    updated_at      INTEGER NOT NULL
);