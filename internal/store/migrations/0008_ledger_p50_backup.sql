-- 真实逐包积分对账结果、UTC+8 90 天日明细聚合树（均值 + P50/P90 直方图）。
-- 日明细按 (day, source, provider, account_id, model) 聚合，与实时通信流水同源；
-- day 一律按 UTC+8 日界（见 store.LedgerZone），超 90 天的日键由仓储在写入与启动时淘汰。

-- task_runs 补列：真实消耗、到期作废与「是否采到快照」标记。
-- reconciled = 0 表示未采到余额快照，此时 used_credits / expired_credits 保持 0，
-- 界面继续展示 estimated_credits 的估算值。
ALTER TABLE task_runs ADD COLUMN used_credits REAL NOT NULL DEFAULT 0;
ALTER TABLE task_runs ADD COLUMN expired_credits REAL NOT NULL DEFAULT 0;
ALTER TABLE task_runs ADD COLUMN reconciled INTEGER NOT NULL DEFAULT 0;

CREATE TABLE token_ledger_daily_tree (
    day                TEXT    NOT NULL,
    source             TEXT    NOT NULL DEFAULT 'direct',
    provider           TEXT    NOT NULL DEFAULT '',
    account_id         TEXT    NOT NULL DEFAULT '',
    model              TEXT    NOT NULL DEFAULT '',
    requests           INTEGER NOT NULL DEFAULT 0,
    errors             INTEGER NOT NULL DEFAULT 0,
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    reasoning_tokens   INTEGER NOT NULL DEFAULT 0,
    -- 均值由读取方按 Σ/份数 计算，避免落盘小数漂移。
    ttft_sum_ms        INTEGER NOT NULL DEFAULT 0,
    ttft_count         INTEGER NOT NULL DEFAULT 0,
    tps_sum            REAL    NOT NULL DEFAULT 0,
    tps_count          INTEGER NOT NULL DEFAULT 0,
    -- 稀疏对数直方图（JSON 对象：桶号 → 样本数），P50/P90 由它估算。
    ttft_histogram     TEXT    NOT NULL DEFAULT '{}',
    tps_histogram      TEXT    NOT NULL DEFAULT '{}',
    updated_at         INTEGER NOT NULL,
    PRIMARY KEY (day, source, provider, account_id, model)
);

CREATE INDEX idx_token_ledger_daily_tree_day ON token_ledger_daily_tree (day);
