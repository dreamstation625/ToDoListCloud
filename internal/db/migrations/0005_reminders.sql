-- 第五阶段：提醒、通知与渠道。
--
-- 0001 已经预建了 reminders / reminder_jobs / notifications /
-- notification_channels / push_subscriptions 五张表，但那是「形状」而不是
-- 「够用的形状」。本迁移补齐三类缺失，每一类都会在实现时立刻卡住：
--
--   A. 提醒规则说不清「什么时候响」；
--   B. 作业无法记录「这是哪一次实例的提醒」，也无法承载「逾期催办」；
--   C. 渠道配置没有「谁能读」的边界，通知中心没有「未读数」的索引。
--
-- migrate:notx
--
-- 为什么整个迁移不进事务：B 段要重建 reminder_jobs（SQLite 不能用 ALTER
-- 去掉 NOT NULL 约束），而重建表需要 PRAGMA foreign_keys=OFF，这个 PRAGMA
-- 在事务里是空操作——「关掉外键 → 搬数据 → 删旧表」如果都在事务里，
-- 删旧表时的级联会把刚搬好的数据一起带走。

-- ---------------------------------------------------------------------------
-- A. 提醒规则的时间语义
-- ---------------------------------------------------------------------------

-- 0001 的 trigger_kind 只有 before_start / before_end / at_time 三种，
-- 但需求里「也可选具体日期和时刻」这一条 at_time 表达不了：
-- at_time 是个相对概念——相对于什么？它需要一个绝对时刻列。
--
-- 好消息是 0001 已经预留了 at_local 这一列，这里**不要**再加一次
-- （加了会撞 duplicate column name）。它存的是本地墙钟时间而不是
-- 时间戳：「任务只填了 11 月 27 日，要在当天 09:00 提醒我」里的 09:00
-- 是墙钟时间，存 UTC 时间戳会在夏令时切换日漂成 08:00 或 10:00。
-- 本迁移对 reminders 只补下面两列。

-- 提醒属于哪个项目，用于「按项目批量停用」与统计时的归属。
-- 冗余保存而不是每次 JOIN 回 tasks/events：提醒是跨两张表的资源
-- （resource_type 决定去哪张表），JOIN 要写 CASE 分支，读路径上不值得。
ALTER TABLE reminders ADD COLUMN project_id TEXT;

-- 用户手动停用单条提醒（区别于 enabled 的整体开关）。
-- 「临时忽略这一次」是很常见的动作，没有这一列就只能删规则再重建，
-- 而重建会让 dedupe_key 变化，历史投递记录就断了。
ALTER TABLE reminders ADD COLUMN snoozed_until TEXT;

-- ---------------------------------------------------------------------------
-- B. 重建作业表：让它能承载「逾期催办」
-- ---------------------------------------------------------------------------
--
-- 0001 的 reminder_jobs.reminder_id 是 NOT NULL 且带外键指向 reminders。
-- 这对「普通提醒」是对的——每条作业都由某条规则算出。
--
-- 但逾期催办不是：它没有提醒规则（催办是任务上的一个持续性策略，
-- 不是「在某时刻响一次」），塞一条假规则进去会让 reminders 表里出现
-- 用户从未创建、也无法在界面上找到的记录。而外键又是开着的
-- （pools.go 里 _pragma=foreign_keys(1)），插 reminder_id='' 会直接
-- 报 FOREIGN KEY constraint failed。
--
-- 因此重建这张表：reminder_id 改为可空，NULL 表示这是一条催办作业。
-- 同时把 A 段原本用 ALTER 加的四个新列一次建进去——反正已经在重建了，
-- 两步合一步，避免「先加列再重建」时忘记把新列搬过去。

PRAGMA foreign_keys = OFF;

CREATE TABLE reminder_jobs_new (
    id             TEXT    PRIMARY KEY,
    -- NULL 表示这是一条逾期催办作业，不属于任何提醒规则。
    reminder_id    TEXT    REFERENCES reminders(id) ON DELETE CASCADE,
    resource_type  TEXT    NOT NULL,
    resource_id    TEXT    NOT NULL,
    -- 重复系列的这一次发生的标识。空表示非重复资源。
    occurrence_key TEXT,
    fire_at        TEXT    NOT NULL,
    -- 下次该重试的时刻。空表示「立刻可发」。
    --
    -- 0001 只有 attempts 计数，调度器每次都得按 attempts 反算退避，
    -- 反算逻辑一旦与写入端不一致就会出现「重试间隔看着对、实际永远
    -- 不满足条件」的活锁。写端算一次，读端只做 next_attempt_at <= now。
    next_attempt_at TEXT,
    channel        TEXT    NOT NULL,
    dedupe_key     TEXT    NOT NULL UNIQUE,
    rule_version   INTEGER NOT NULL DEFAULT 0,
    state          TEXT    NOT NULL DEFAULT 'pending'
                   CHECK (state IN ('pending','sending','sent','failed','canceled')),
    attempts       INTEGER NOT NULL DEFAULT 0,
    last_error     TEXT,
    -- 发出去的内容快照。
    --
    -- 为什么不投递时再读库：通知内容来自任务标题、计划时间、所属项目，
    -- 这些都可能在排队期间被改动。投递时再读会得到与「用户当时看到的
    -- 那次提醒」不一致的内容，而且任务被删时甚至拼不出标题。
    payload        TEXT,
    -- 外部渠道的响应摘要（HTTP 状态码 + 前若干字节），供界面上
    -- 「能查看发送状态和可读原因」。last_error 只放给人看的短句。
    last_response  TEXT,
    updated_at     TEXT    NOT NULL
);

INSERT INTO reminder_jobs_new (
    id, reminder_id, resource_type, resource_id, fire_at, channel,
    dedupe_key, rule_version, state, attempts, last_error, updated_at)
SELECT
    id, reminder_id, resource_type, resource_id, fire_at, channel,
    dedupe_key, rule_version, state, attempts, last_error, updated_at
FROM reminder_jobs;

DROP TABLE reminder_jobs;
ALTER TABLE reminder_jobs_new RENAME TO reminder_jobs;

-- 0001 的 idx_jobs_due 随旧表一起被删了，重建。
CREATE INDEX idx_jobs_due ON reminder_jobs(state, fire_at);

-- 调度器要按 next_attempt_at 找下一批，idx_jobs_due 只覆盖 (state, fire_at)。
-- 重试中的作业 state 仍是 pending 但 fire_at 是过去，用它排序会
-- 反复扫同一批历史行。
CREATE INDEX idx_jobs_next_attempt ON reminder_jobs(state, next_attempt_at)
    WHERE state IN ('pending','sending');

-- 按资源查它的作业（改期时批量失效、界面显示发送历史）。
CREATE INDEX idx_jobs_resource ON reminder_jobs(resource_type, resource_id, fire_at);

-- 同一「发生 + 渠道」只允许一条**活跃**作业。
--
-- 为什么必须带 WHERE state IN ('pending','sending')：这是一条踩过的坑。
-- 第一版写成了全表唯一，结果「改了提前量再保存」时新作业插不进去——
-- 旧作业只是被标成 canceled，那一行仍然占着位置，而 enqueueInTx 用的是
-- INSERT OR IGNORE，冲突被静默吸收，表现成「改了提醒时间，提醒再也没响过」。
-- 只约束活跃状态后，历史行（canceled/sent/failed）不参与唯一性，
-- 改规则能正常重排，而「同一次发生不要并发发两条」这个真正需要的保护还在。
--
-- 另注意不是对 dedupe_key 单列建：上面已经给它建了 UNIQUE，那里防的是
-- 「完全同一次提醒重复入队」（键里含规则版本与触发时刻），与这里的
-- 「同一发生同一渠道不要有两条在排队」是两个不同层面的保护。
CREATE UNIQUE INDEX uq_jobs_occurrence_channel
    ON reminder_jobs(reminder_id, IFNULL(occurrence_key, ''), channel)
    WHERE state IN ('pending','sending');

-- 催办按「任务 + 本地日期」去重（开发文档 3.3）。0001 没有这样的
-- 唯一约束，重启补发时会重复催办同一天。用 dedupe_key 兜住即可，
-- 这里只加一个查询用的部分索引。
CREATE INDEX idx_jobs_digest ON reminder_jobs(dedupe_key)
    WHERE state IN ('pending','sending','sent');

PRAGMA foreign_keys = ON;

-- ---------------------------------------------------------------------------
-- C. 渠道与通知中心
-- ---------------------------------------------------------------------------

-- 渠道配置里含机器人地址、SMTP 密码这类凭据。它们必须能被整体替换
-- （换 token）而不是逐字段改，因此加一个配置版本让「读到的旧配置」
-- 在提交时能发现自己过期了。
ALTER TABLE notification_channels ADD COLUMN last_tested_at TEXT;
ALTER TABLE notification_channels ADD COLUMN last_test_ok INTEGER;
ALTER TABLE notification_channels ADD COLUMN last_test_error TEXT;

-- 渠道类型补一个 smtp 之外的区分：邮件本身用 SMTP 发，
-- 但「邮件」和「SMTP」不是同义的——以后可能接第三方邮件 API。
-- 0001 的 CHECK 已经包含 email，这里不动它，只补一个名称列，
-- 让界面能显示「工作邮箱」而不是 "email"。
ALTER TABLE notification_channels ADD COLUMN name TEXT NOT NULL DEFAULT '';

-- 通知中心要按「未读优先、时间倒序」翻页，0001 只有 created_at 单列索引。
CREATE INDEX idx_notifications_unread ON notifications(read_at, created_at)
    WHERE read_at IS NULL;

-- 通知要能指回具体是哪条作业发出来的，界面才能显示「通过邮件发送失败」
-- 这类状态。同时保留 resource_type/resource_id 供跳转。
ALTER TABLE notifications ADD COLUMN job_id TEXT;
ALTER TABLE notifications ADD COLUMN channel TEXT;

-- 催办开关存在任务上。
--
-- 为什么不放在 reminders 里：催办是「这条任务到期没做完就每天催」，
-- 它没有自己的触发点（不是 before_start 也不是 at_time），而是一个
-- 针对任务的持续性策略。塞进 reminders 会让 trigger_kind 多出第四种
-- 语义完全不同的值，之后每个用到 trigger_kind 的地方都要分支。
ALTER TABLE tasks ADD COLUMN nudge_enabled INTEGER NOT NULL DEFAULT 0;
ALTER TABLE tasks ADD COLUMN nudge_local   TEXT NOT NULL DEFAULT '09:00';

-- 催办走哪些渠道。
--
-- 放在项目上而不是任务上：催办是「这个项目里的任务逾期了就每天提醒」
-- 这类项目级策略，「发到哪个群」也是按项目定的（团队群 vs 个人邮箱）。
-- 逐任务配置会让「新增任务时忘了配渠道 → 收不到催办」变成常态。
--
-- 存逗号分隔的渠道标识而不是关联表：候选值与 reminder.ValidChannel
-- 一致，数量固定六个，用关联表要多两次 JOIN 才能回答「这个项目催办
-- 走哪几个渠道」，而这个问题每次催办循环都要问一遍。
ALTER TABLE projects ADD COLUMN nudge_channels TEXT NOT NULL DEFAULT '';

-- Web Push 订阅需要知道「这台设备多久没成功过了」。
-- 410 Gone 时浏览器会把订阅作废，服务端必须能把它摘掉，
-- 否则每次广播都会重试一批死订阅。
ALTER TABLE push_subscriptions ADD COLUMN last_ok_at TEXT;
ALTER TABLE push_subscriptions ADD COLUMN fail_count INTEGER NOT NULL DEFAULT 0;

-- 按「作业 + 订阅设备」记录已投递。
--
-- 为什么必须单独一张表：Web Push 是唯一一个「一条作业扇出到多台设备」的
-- 渠道。三台设备里一台网络失败时，整条作业要重试；没有这张表，重试会把
-- 已经收到通知的两台再推一遍——用户看到重复提醒，而且这正是开发文档
-- 「按规则版本 + 实例 + 触发时刻 + 渠道**或订阅设备**去重」要求防住的情况。
--
-- 只存 ID 不存内容：它的用途只有「这次别再发给他」，保留内容会变成
-- 一份没人看、也没人清理的推送历史副本。
CREATE TABLE push_deliveries (
    job_id          TEXT NOT NULL,
    subscription_id TEXT NOT NULL,
    sent_at         TEXT NOT NULL,
    PRIMARY KEY (job_id, subscription_id)
);

-- 清理用：按时间删掉过期记录。作业表本身也有保留策略，两者独立清理，
-- 否则删作业时会把这个「已发过」的证据一起带走，之后重试又会重发。
CREATE INDEX idx_push_deliveries_sent ON push_deliveries(sent_at);