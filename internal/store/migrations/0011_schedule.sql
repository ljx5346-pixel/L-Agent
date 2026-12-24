-- S03 增量迁移：定时任务、投递历史与迁移导入草稿的关联。
-- 任务列保留原版 ScheduleTask 的规则、目标、修订与恢复状态；投递记录单独成表并按追加顺序编号，
-- 裁剪与游标分页都以该顺序为准，任务列只留最近一次回执与历史失效标志。

CREATE TABLE schedule_tasks (
    id                          TEXT    NOT NULL PRIMARY KEY,
    kind                        TEXT    NOT NULL CHECK (kind IN ('after', 'at', 'every', 'daily', 'weekly', 'cron', 'rrule')),
    title                       TEXT    NOT NULL,
    prompt                      TEXT    NOT NULL,
    after_seconds               INTEGER NOT NULL DEFAULT 0,
    every_seconds               INTEGER NOT NULL DEFAULT 0,
    local_time                  TEXT    NOT NULL DEFAULT '',
    time_zone                   TEXT    NOT NULL DEFAULT '',
    weekdays                    TEXT    NOT NULL DEFAULT '[]',
    expression                  TEXT    NOT NULL DEFAULT '',
    rrule                       TEXT    NOT NULL DEFAULT '',
    scheduled_at                TEXT    NOT NULL,
    target_kind                 TEXT    NOT NULL CHECK (target_kind IN ('session', 'new_once', 'new')),
    target_session_id           TEXT    NOT NULL DEFAULT '',
    create_cwd                  TEXT    NOT NULL DEFAULT '',
    create_agent_preset         TEXT    NOT NULL DEFAULT '',
    involved_session_ids        TEXT    NOT NULL DEFAULT '[]',
    status                      TEXT    NOT NULL CHECK (status IN ('active', 'paused', 'ended')),
    created_at                  TEXT    NOT NULL,
    updated_at                  TEXT    NOT NULL,
    last_scheduled_at           TEXT    NOT NULL DEFAULT '',
    last_delivered_at           TEXT    NOT NULL DEFAULT '',
    last_message_id             TEXT    NOT NULL DEFAULT '',
    last_target_session_id      TEXT    NOT NULL DEFAULT '',
    earlier_records_unavailable INTEGER NOT NULL DEFAULT 0 CHECK (earlier_records_unavailable IN (0, 1)),
    earlier_records_pruned      INTEGER NOT NULL DEFAULT 0 CHECK (earlier_records_pruned IN (0, 1)),
    pending_target_session_id   TEXT    NOT NULL DEFAULT ''
);

CREATE INDEX idx_schedule_tasks_status ON schedule_tasks (status, scheduled_at);

-- 投递记录按 seq 追加顺序排列：原版历史分页与裁剪都依赖追加顺序，而不是墙上时钟排序。
CREATE TABLE schedule_deliveries (
    seq               INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
    task_id           TEXT    NOT NULL,
    message_id        TEXT    NOT NULL,
    scheduled_at      TEXT    NOT NULL,
    delivered_at      TEXT    NOT NULL,
    target_session_id TEXT    NOT NULL,
    prompt            TEXT    NOT NULL DEFAULT '',
    has_prompt        INTEGER NOT NULL DEFAULT 0 CHECK (has_prompt IN (0, 1))
);

CREATE INDEX idx_schedule_deliveries_task ON schedule_deliveries (task_id, seq);

-- 同一任务内投递消息标识唯一，对应原版 deliveryHistorySchema 的唯一性约束。
CREATE UNIQUE INDEX idx_schedule_deliveries_message ON schedule_deliveries (task_id, message_id);

-- 迁移导入的自动化草稿与定时任务的关联；只记录已有映射，不修改 imported_automations 本体。
CREATE TABLE schedule_import_links (
    imported_id TEXT    NOT NULL PRIMARY KEY,
    task_id     TEXT    NOT NULL,
    linked_at   INTEGER NOT NULL
);
