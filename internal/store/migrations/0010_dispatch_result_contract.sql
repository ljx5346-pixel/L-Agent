-- S02 增量迁移：记录任务的结果契约与模型坐标，供排队、重启恢复和结果收尾复用。
ALTER TABLE dispatches ADD COLUMN result_mode TEXT NOT NULL DEFAULT '';
ALTER TABLE dispatches ADD COLUMN result_schema TEXT NOT NULL DEFAULT '';
ALTER TABLE dispatches ADD COLUMN model_source TEXT NOT NULL DEFAULT '';
ALTER TABLE dispatches ADD COLUMN model_id TEXT NOT NULL DEFAULT '';
ALTER TABLE dispatches ADD COLUMN reasoning TEXT NOT NULL DEFAULT '';
