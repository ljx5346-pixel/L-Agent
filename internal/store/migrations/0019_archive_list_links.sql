-- 跨入口下发的清单任务只关联实际运行，不复制运行或验收记录。
CREATE TABLE archive_list_links (
    task_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    PRIMARY KEY(task_id,run_id)
);
