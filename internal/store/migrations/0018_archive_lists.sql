-- 清单仅证明曾经登记的分工，不能代替实际运行或验收。
ALTER TABLE archive_tasks ADD COLUMN listed_model TEXT NOT NULL DEFAULT '';
ALTER TABLE archive_tasks ADD COLUMN listed_status TEXT NOT NULL DEFAULT '';
ALTER TABLE archive_tasks ADD COLUMN list_path TEXT NOT NULL DEFAULT '';
