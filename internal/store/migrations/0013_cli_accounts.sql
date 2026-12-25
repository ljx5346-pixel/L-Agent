-- claude/codex 登录账号快照：账号本体（凭证文件原始内容）经 DPAPI 加密落盘在
-- <home>/credentials/<credential_ref>.dpapi，本表只存元信息与引用名，和 provider_accounts
-- 的凭证托管方式一致。agy 走系统密钥环而非普通文件，不在本表管理范围内。
CREATE TABLE cli_accounts (
    id               TEXT    NOT NULL PRIMARY KEY,
    tool             TEXT    NOT NULL CHECK (tool IN ('claude', 'codex')),
    label            TEXT    NOT NULL,
    credential_ref   TEXT    NOT NULL,
    is_active        INTEGER NOT NULL DEFAULT 0 CHECK (is_active IN (0, 1)),
    created_at       INTEGER NOT NULL,
    last_switched_at INTEGER NOT NULL DEFAULT 0,
    UNIQUE (tool, label)
);

CREATE INDEX idx_cli_accounts_tool ON cli_accounts (tool);

-- 切换动作留痕，供用户事后核对"从哪个账号切到哪个账号"。
CREATE TABLE cli_account_switch_logs (
    id         INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    tool       TEXT    NOT NULL,
    from_label TEXT    NOT NULL DEFAULT '',
    to_label   TEXT    NOT NULL,
    ts         INTEGER NOT NULL,
    note       TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_cli_account_switch_logs_tool ON cli_account_switch_logs (tool, ts DESC);
