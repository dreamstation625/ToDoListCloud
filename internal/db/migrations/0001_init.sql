-- 初始表结构。
-- 所有可编辑实体带 version 字段用于写入冲突检测；
-- 任务和项目带 deleted_at 实现回收站。

CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT    NOT NULL UNIQUE,
    password_hash TEXT    NOT NULL,
    created_at    TEXT    NOT NULL,
    updated_at    TEXT    NOT NULL
);

CREATE TABLE sessions (
    id         TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TEXT    NOT NULL,
    expires_at TEXT    NOT NULL,
    revoked_at TEXT,
    user_agent TEXT,
    remote_ip  TEXT
);

CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE INDEX idx_sessions_expiry ON sessions(expires_at);

CREATE TABLE preferences (
    user_id        INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    time_zone      TEXT    NOT NULL DEFAULT 'Asia/Shanghai',
    theme          TEXT    NOT NULL DEFAULT 'system',
    gantt_warn     INTEGER NOT NULL DEFAULT 1,
    overdue_limit  INTEGER NOT NULL DEFAULT 10,
    version        INTEGER NOT NULL DEFAULT 1,
    updated_at     TEXT    NOT NULL
);

CREATE TABLE projects (
    id         TEXT    PRIMARY KEY,
    parent_id  TEXT    REFERENCES projects(id) ON DELETE RESTRICT,
    name       TEXT    NOT NULL,
    is_inbox   INTEGER NOT NULL DEFAULT 0,
    sort_order INTEGER NOT NULL DEFAULT 0,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL,
    deleted_at TEXT
);

CREATE INDEX idx_projects_parent ON projects(parent_id);
CREATE INDEX idx_projects_deleted ON projects(deleted_at);
-- 同一父项目下不允许重名（仅在未删除范围内）。
CREATE UNIQUE INDEX uq_projects_sibling_name
    ON projects(IFNULL(parent_id, ''), name) WHERE deleted_at IS NULL;

CREATE TABLE tasks (
    id              TEXT    PRIMARY KEY,
    project_id      TEXT    NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    parent_id       TEXT    REFERENCES tasks(id) ON DELETE RESTRICT,
    title           TEXT    NOT NULL,
    body            TEXT    NOT NULL DEFAULT '',
    status          TEXT    NOT NULL DEFAULT 'not_started'
                    CHECK (status IN ('not_started','in_progress','completed','canceled')),
    priority        INTEGER NOT NULL DEFAULT 0,
    -- 计划字段：kind 为 date 时 start_date 有值，为 date_time 时 start_at 有值。
    start_kind      TEXT    CHECK (start_kind IN ('date','date_time')),
    start_date      TEXT,
    start_at        TEXT,
    start_tz        TEXT,
    end_kind        TEXT    CHECK (end_kind IN ('date','date_time')),
    end_date        TEXT,
    end_at          TEXT,
    end_tz          TEXT,
    -- 完成时的截止快照，用于「改期后仍按当时判断按时」。
    completed_at    TEXT,
    completed_due_at TEXT,
    canceled_at     TEXT,
    estimate_minutes INTEGER,
    version         INTEGER NOT NULL DEFAULT 1,
    created_at      TEXT    NOT NULL,
    updated_at      TEXT    NOT NULL,
    deleted_at      TEXT,
    deleted_by_task TEXT
);

CREATE INDEX idx_tasks_project ON tasks(project_id, deleted_at);
CREATE INDEX idx_tasks_parent ON tasks(parent_id);
CREATE INDEX idx_tasks_status ON tasks(status, deleted_at);
CREATE INDEX idx_tasks_end_at ON tasks(end_at);
CREATE INDEX idx_tasks_end_date ON tasks(end_date);
CREATE INDEX idx_tasks_start_at ON tasks(start_at);
CREATE INDEX idx_tasks_start_date ON tasks(start_date);
CREATE INDEX idx_tasks_created ON tasks(created_at);
CREATE INDEX idx_tasks_deleted ON tasks(deleted_at);

CREATE TABLE labels (
    id      TEXT PRIMARY KEY,
    name    TEXT NOT NULL UNIQUE,
    color   TEXT,
    version INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE task_labels (
    task_id  TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    label_id TEXT NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, label_id)
);

CREATE INDEX idx_task_labels_label ON task_labels(label_id);

CREATE TABLE saved_views (
    id         TEXT    PRIMARY KEY,
    name       TEXT    NOT NULL,
    filter     TEXT    NOT NULL,
    sort       TEXT    NOT NULL,
    position   INTEGER NOT NULL DEFAULT 0,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL
);

-- 我的一天：kind = picked 表示手动加入，dismissed 表示当天压制。
CREATE TABLE my_day_entries (
    local_date TEXT    NOT NULL,
    task_id    TEXT    NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind       TEXT    NOT NULL CHECK (kind IN ('picked','dismissed')),
    created_at TEXT    NOT NULL,
    PRIMARY KEY (local_date, task_id)
);

CREATE INDEX idx_my_day_date ON my_day_entries(local_date, kind);

CREATE TABLE task_dependencies (
    predecessor_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    successor_id   TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    created_at     TEXT NOT NULL,
    PRIMARY KEY (predecessor_id, successor_id),
    CHECK (predecessor_id <> successor_id)
);

CREATE INDEX idx_dep_successor ON task_dependencies(successor_id);

CREATE TABLE events (
    id         TEXT    PRIMARY KEY,
    title      TEXT    NOT NULL,
    note       TEXT    NOT NULL DEFAULT '',
    is_all_day INTEGER NOT NULL DEFAULT 0,
    -- 全天日程使用左闭右开日期区间；定时日程使用时间戳。
    start_date TEXT,
    end_date   TEXT,
    start_at   TEXT,
    end_at     TEXT,
    time_zone  TEXT    NOT NULL,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL
);

CREATE INDEX idx_events_start_at ON events(start_at);
CREATE INDEX idx_events_start_date ON events(start_date);

CREATE TABLE recurrence_series (
    id             TEXT    PRIMARY KEY,
    resource_type  TEXT    NOT NULL CHECK (resource_type IN ('task','event')),
    rule           TEXT    NOT NULL,
    time_zone      TEXT    NOT NULL,
    anchor_at      TEXT    NOT NULL,
    until_at       TEXT,
    state          TEXT    NOT NULL DEFAULT 'active' CHECK (state IN ('active','paused','ended')),
    next_run_at    TEXT,
    generation     INTEGER NOT NULL DEFAULT 0,
    version        INTEGER NOT NULL DEFAULT 1,
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL
);

CREATE INDEX idx_series_next_run ON recurrence_series(state, next_run_at);

CREATE TABLE recurrence_occurrences (
    series_id      TEXT    NOT NULL REFERENCES recurrence_series(id) ON DELETE CASCADE,
    occurrence_key TEXT    NOT NULL,
    planned_at     TEXT    NOT NULL,
    resource_id    TEXT,
    state          TEXT    NOT NULL DEFAULT 'pending'
                   CHECK (state IN ('pending','materialized','skipped','exception')),
    prev_occurrence_key TEXT,
    created_at     TEXT    NOT NULL,
    updated_at     TEXT    NOT NULL,
    PRIMARY KEY (series_id, occurrence_key)
);

CREATE INDEX idx_occurrence_planned ON recurrence_occurrences(series_id, planned_at);
CREATE UNIQUE INDEX uq_occurrence_resource ON recurrence_occurrences(resource_id)
    WHERE resource_id IS NOT NULL;

CREATE TABLE work_logs (
    id         TEXT    PRIMARY KEY,
    task_id    TEXT    NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    log_date   TEXT    NOT NULL,
    minutes    INTEGER NOT NULL CHECK (minutes > 0),
    note       TEXT    NOT NULL DEFAULT '',
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL
);

CREATE INDEX idx_work_logs_task ON work_logs(task_id);
CREATE INDEX idx_work_logs_date ON work_logs(log_date);

CREATE TABLE attachments (
    id           TEXT    PRIMARY KEY,
    task_id      TEXT    NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    name         TEXT    NOT NULL,
    storage_key  TEXT    NOT NULL UNIQUE,
    media_type   TEXT    NOT NULL,
    size_bytes   INTEGER NOT NULL,
    sha256       TEXT    NOT NULL,
    preview_state TEXT   NOT NULL DEFAULT 'none'
                 CHECK (preview_state IN ('none','pending','ready','failed','unsupported')),
    preview_key  TEXT,
    created_at   TEXT    NOT NULL
);

CREATE INDEX idx_attachments_task ON attachments(task_id);

CREATE TABLE reminders (
    id           TEXT    PRIMARY KEY,
    resource_type TEXT   NOT NULL CHECK (resource_type IN ('task','event')),
    resource_id  TEXT    NOT NULL,
    -- trigger_kind: before_start / before_end / at_time
    trigger_kind TEXT    NOT NULL,
    offset_minutes INTEGER,
    at_local     TEXT,
    channels     TEXT    NOT NULL DEFAULT '[]',
    enabled      INTEGER NOT NULL DEFAULT 1,
    version      INTEGER NOT NULL DEFAULT 1,
    created_at   TEXT    NOT NULL,
    updated_at   TEXT    NOT NULL
);

CREATE INDEX idx_reminders_resource ON reminders(resource_type, resource_id);

CREATE TABLE reminder_jobs (
    id             TEXT    PRIMARY KEY,
    reminder_id    TEXT    NOT NULL REFERENCES reminders(id) ON DELETE CASCADE,
    resource_type  TEXT    NOT NULL,
    resource_id    TEXT    NOT NULL,
    fire_at        TEXT    NOT NULL,
    channel        TEXT    NOT NULL,
    dedupe_key     TEXT    NOT NULL UNIQUE,
    rule_version   INTEGER NOT NULL,
    state          TEXT    NOT NULL DEFAULT 'pending'
                   CHECK (state IN ('pending','sending','sent','failed','canceled')),
    attempts       INTEGER NOT NULL DEFAULT 0,
    last_error     TEXT,
    updated_at     TEXT    NOT NULL
);

CREATE INDEX idx_jobs_due ON reminder_jobs(state, fire_at);

CREATE TABLE notifications (
    id         TEXT    PRIMARY KEY,
    title      TEXT    NOT NULL,
    body       TEXT    NOT NULL DEFAULT '',
    resource_type TEXT,
    resource_id   TEXT,
    read_at    TEXT,
    created_at TEXT    NOT NULL
);

CREATE INDEX idx_notifications_created ON notifications(created_at);

CREATE TABLE notification_channels (
    id         TEXT    PRIMARY KEY,
    kind       TEXT    NOT NULL CHECK (kind IN ('email','dingtalk','feishu','webhook')),
    config     TEXT    NOT NULL,
    enabled    INTEGER NOT NULL DEFAULT 1,
    version    INTEGER NOT NULL DEFAULT 1,
    created_at TEXT    NOT NULL,
    updated_at TEXT    NOT NULL
);

CREATE TABLE push_subscriptions (
    id         TEXT    PRIMARY KEY,
    endpoint   TEXT    NOT NULL UNIQUE,
    p256dh     TEXT    NOT NULL,
    auth       TEXT    NOT NULL,
    user_agent TEXT,
    created_at TEXT    NOT NULL,
    failed_at  TEXT
);

-- 全文索引。content 存放按二元组切分后的 token，供中文子串检索。
CREATE VIRTUAL TABLE task_fts USING fts5(
    content,
    content='',
    tokenize='unicode61'
);