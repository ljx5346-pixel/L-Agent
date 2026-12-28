-- 规划时还没有 runId。清单任务按工作区和编号定位，跨仓独立任务用预留的请求键定位。
CREATE TABLE task_plans (
    workspace_path TEXT NOT NULL COLLATE NOCASE,
    list_id TEXT NOT NULL,
    task_key TEXT NOT NULL,
    snapshot TEXT NOT NULL CHECK(json_valid(snapshot)),
    PRIMARY KEY(workspace_path, list_id, task_key)
);
