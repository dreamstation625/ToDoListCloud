-- 第六阶段：备份记录与定时配置。
--
-- 备份包本身是磁盘上的一个 zip 文件，但「有哪些备份、哪个是手动的、
-- 哪个是定时的、有没有校验过」这三件事必须有地方落库：
--
--   1. 保留策略只对**已发布**的定时包生效。判断「已发布」「定时」
--      不能靠解析文件名——文件名是给人看的，改一下前缀就能骗过
--      清理逻辑，把用户手动存下来的包删掉。
--   2. 生成过程要能被界面查到「正在生成 / 失败原因」。只靠目录里
--      有没有文件表达不了「失败」这个状态：半个临时文件和不存在的
--      文件在目录列表里看起来一样。
--   3. 恢复要能引用一份已校验的包并记住校验结论，避免每次恢复都
--      把 25 GB 附件重算一遍哈希。
--
-- 定时配置放单行表而不是环境变量：需求里「配置定时本地备份、
-- 设置保留期限」是管理页上的可改项，改完立刻生效，不重启进程。

CREATE TABLE backup_runs (
    id            TEXT    PRIMARY KEY,
    -- manual / scheduled。保留策略只清 scheduled。
    kind          TEXT    NOT NULL CHECK (kind IN ('manual','scheduled')),
    -- pending 表示正在写临时文件；只有 published 的包可以被下载和恢复。
    state         TEXT    NOT NULL CHECK (state IN ('pending','published','failed')),
    file_name     TEXT    NOT NULL DEFAULT '',
    size_bytes    INTEGER NOT NULL DEFAULT 0,
    -- 整个包（zip）的 sha256。下载后核对一个值就知道有没有传输损坏。
    sha256        TEXT    NOT NULL DEFAULT '',
    -- 清单里的应用版本，便于恢复前判断跨版本兼容性。
    app_version   TEXT    NOT NULL DEFAULT '',
    format_version INTEGER NOT NULL DEFAULT 0,
    -- 包内条目数：数据库 1 个 + 附件 N 个。恢复前给用户看的摘要。
    attachment_count INTEGER NOT NULL DEFAULT 0,
    task_count    INTEGER NOT NULL DEFAULT 0,
    error         TEXT    NOT NULL DEFAULT '',
    created_at    TEXT    NOT NULL,
    published_at  TEXT
);

-- 列出备份按时间倒序；保留策略也走这条索引。
CREATE INDEX idx_backup_runs_created ON backup_runs(created_at DESC);
-- 清理只扫已发布的定时包，用部分索引避免每轮读全表。
CREATE INDEX idx_backup_runs_prunable ON backup_runs(kind, state, created_at)
    WHERE state = 'published' AND kind = 'scheduled';

CREATE TABLE backup_settings (
    -- 单行表。id 恒为 1，用主键 + CHECK 从结构上禁掉第二行，
    -- 而不是靠「代码里永远只查询第一条」这种约定。
    id             INTEGER PRIMARY KEY CHECK (id = 1),
    enabled        INTEGER NOT NULL DEFAULT 0,
    -- 每天几点跑一次，本地时间 HH:MM。
    daily_at       TEXT    NOT NULL DEFAULT '03:00',
    -- 保留份数：只保留最近 N 份已发布的定时包。
    keep           INTEGER NOT NULL DEFAULT 7,
    updated_at     TEXT    NOT NULL
);

INSERT INTO backup_settings (id, enabled, daily_at, keep, updated_at)
VALUES (1, 0, '03:00', 7, '1970-01-01T00:00:00Z');