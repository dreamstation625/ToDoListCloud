-- 第三阶段：附件。
--
-- 1. attachments.task_id 原本是 NOT NULL ON DELETE CASCADE，但 task.Purge 里
--    执行的是 `UPDATE attachments SET task_id = NULL`。实测该语句必然失败：
--      constraint failed: NOT NULL constraint failed: attachments.task_id (1299)
--    也就是说「彻底删除一条带附件的任务」这一步根本走不通。
--    改为可空：先把附件变成「孤儿」（task_id = NULL 且 deleted_at 已写），
--    再由回收流程按 deleted_at 找回物理文件删除。这样「进回收站不删文件、
--    彻底删除才删文件」两条要求都能满足，而不是二选一。
-- 2. 附件本身需要独立软删除标记，才能与任务的生命周期解耦。
-- 3. 正文图片引用按附件 id 记，移除附件时才能查「还有几处引用」。

-- SQLite 不能直接放宽 NOT NULL，只能重建表。旧表若已有数据会一并搬迁
-- （阶段 2 及以前没有任何写入附件记录的接口，实际为空，但不假设为空）。
CREATE TABLE attachments_new (
    id           TEXT    PRIMARY KEY,
    -- 允许为空：任务被彻底删除后附件转为孤儿，等待物理清理。
    task_id      TEXT    REFERENCES tasks(id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    storage_key  TEXT    NOT NULL UNIQUE,
    media_type   TEXT    NOT NULL,
    size_bytes   INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    preview_state TEXT   NOT NULL DEFAULT 'none'
                 CHECK (preview_state IN ('none','pending','ready','failed','unsupported')),
    preview_key  TEXT,
    -- 写入时为 NULL。彻底删除任务时置为当前时刻，表示「记录可回收」。
    deleted_at   TEXT,
    created_at   TEXT    NOT NULL
);

INSERT INTO attachments_new
    (id, task_id, name, storage_key, media_type, size_bytes, sha256,
     preview_state, preview_key, deleted_at, created_at)
SELECT
    id, task_id, name, storage_key, media_type, size_bytes, sha256,
    preview_state, preview_key, NULL, created_at
FROM attachments;

DROP TABLE attachments;
ALTER TABLE attachments_new RENAME TO attachments;

CREATE INDEX idx_attachments_task ON attachments(task_id);
-- 物理清理按 deleted_at 扫，单独建索引。
CREATE INDEX idx_attachments_deleted ON attachments(deleted_at) WHERE deleted_at IS NOT NULL;
-- 同一任务下不允许同名文件：附件区按名字展示，重名会让用户分不清点哪个。
CREATE UNIQUE INDEX uq_attachments_task_name
    ON attachments(task_id, name) WHERE task_id IS NOT NULL AND deleted_at IS NULL;

-- 正文引用不单独建表：Markdown 里的图片以 attachment://<id> 形式出现，
-- 移除附件时扫一遍正文即可知道引用数。任务量级是 5 万、单任务正文不大，
-- 为它建一张反向索引表收益不抵维护成本。