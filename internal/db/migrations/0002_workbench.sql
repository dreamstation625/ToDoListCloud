-- 第二阶段补充。
--
-- 1. 搜索索引原本用 content='' 的无内容表。实测无内容表不支持 DELETE，
--    恢复、彻底删除和正文编辑都会失败，因此改为普通 FTS5 表按任务 rowid 关联。
-- 2. 项目需要「收件箱唯一」的约束，避免收件箱被重复创建。
-- 3. 排序需要计划时间的绝对时刻列，才能在索引上比较，而不必每行换算时区。

-- 重建搜索索引。旧表在 0001 中建立且没有任何数据依赖，直接替换。
DROP TABLE IF EXISTS task_fts;

CREATE VIRTUAL TABLE task_fts USING fts5(
    content,
    tokenize='unicode61'
);

-- 任务与索引行按 rowid 一一对应。实测 VACUUM 不会重排 rowid，
-- 但仍提供 reindex 能力兜底：索引损坏时可从 tasks 完整重建。
CREATE UNIQUE INDEX uq_projects_single_inbox ON projects(is_inbox) WHERE is_inbox = 1;

-- 计划时间的绝对时刻（UTC 微秒），由应用按记录的时区算出后写入。
-- 列表排序、日期窗口查询和逾期判断都在这些列上比较，避免逐行做时区换算。
ALTER TABLE tasks ADD COLUMN start_sort INTEGER;
ALTER TABLE tasks ADD COLUMN end_sort   INTEGER;

CREATE INDEX idx_tasks_start_sort ON tasks(start_sort) WHERE deleted_at IS NULL;
CREATE INDEX idx_tasks_end_sort   ON tasks(end_sort)   WHERE deleted_at IS NULL;

-- 默认排序的第一段是「未完成优先」，把它做成可索引的常量列，
-- 让 (open_first, end_sort, id) 成为一条可用的复合索引。
ALTER TABLE tasks ADD COLUMN open_first INTEGER NOT NULL DEFAULT 1
    CHECK (open_first IN (0, 1));

CREATE INDEX idx_tasks_default_order
    ON tasks(open_first, end_sort, id) WHERE deleted_at IS NULL;

-- 项目树查询会按 parent_id 递归，补一个包含未删除条件的索引。
CREATE INDEX idx_projects_live_parent ON projects(parent_id, sort_order) WHERE deleted_at IS NULL;