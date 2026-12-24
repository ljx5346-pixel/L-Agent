-- 官方 API 端点可视化配置与会话模型来源透明化。
-- API Key 经 Windows DPAPI 加密存于 credentials/ 下的独立文件，本表只存 credential_ref。

CREATE TABLE official_endpoints (
    id                TEXT    NOT NULL PRIMARY KEY,
    name              TEXT    NOT NULL DEFAULT '',
    preset            TEXT    NOT NULL DEFAULT 'openai',
    protocol          TEXT    NOT NULL DEFAULT 'openai' CHECK (protocol IN ('openai', 'anthropic')),
    base_url          TEXT    NOT NULL,
    credential_ref    TEXT    NOT NULL DEFAULT '',
    enabled           INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    models_json       TEXT    NOT NULL DEFAULT '[]',
    default_reasoning TEXT    NOT NULL DEFAULT '',
    supports_balance  INTEGER NOT NULL DEFAULT 0 CHECK (supports_balance IN (0, 1)),
    created_at        INTEGER NOT NULL,
    updated_at        INTEGER NOT NULL
);

ALTER TABLE sessions ADD COLUMN model_source TEXT NOT NULL DEFAULT 'tier';
ALTER TABLE sessions ADD COLUMN model_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN reasoning TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN last_route_json TEXT NOT NULL DEFAULT '{}';
