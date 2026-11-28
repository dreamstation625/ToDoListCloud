-- 第四阶段：重复系列。
--
-- 1. recurrence_series 只记了规则与进度，没有指向「模板任务/模板日程」的列。
--    后果是一条系列无法回到它的宿主：物化出来的实例知道自己的 series_id，
--    系列却不知道实例该长什么样（标题、正文、所属项目、工时）。只剩规则
--    只能算出**时间**，算不出**内容**。
--    → 补 resource_id（宿主资源，模板）与 project_id（实例落在哪个项目）。
--
-- 2. occurrence_key 是「系列 + 原计划锚点」，实例与它的对应关系反过来
--    记在 recurrence_occurrences.resource_id 上。为了能从任务反查它属于
--    哪一次发生（改期、跳过、完成后派生都要用），给 tasks 加两列冗余。
--    冗余而不是每次都走 JOIN：完成动作在热路径上，凭 series_id +
--    occurrence_key 一次索引命中就够，不必回表。
--
-- 3. 完成后重复按「系列 + 前一次实例」去重（见开发文档 3.2），
--    因此实例需要记住自己是第几次、由哪一次派生而来。

ALTER TABLE recurrence_series ADD COLUMN resource_id TEXT;
ALTER TABLE recurrence_series ADD COLUMN project_id  TEXT;

CREATE INDEX idx_series_resource ON recurrence_series(resource_type, resource_id);

-- 任务上的两列必须先加，后面才能给它们建索引。
ALTER TABLE tasks ADD COLUMN series_id      TEXT;
ALTER TABLE tasks ADD COLUMN occurrence_key TEXT;

-- 一条资源最多属于一条系列。允许为空：历史与非重复任务都没有系列。
--
-- 注意这里的唯一性是 (series_id, occurrence_key) 而不是 series_id 单列：
-- 一条系列**本来就该有多个**实例，只对 series_id 建唯一索引会让系列
-- 在生成第二个实例时就撞 UNIQUE 约束。真正需要唯一的是「同一次发生
-- 只能有一条任务」。
CREATE UNIQUE INDEX uq_tasks_occurrence ON tasks(series_id, occurrence_key)
    WHERE series_id IS NOT NULL;

CREATE INDEX idx_tasks_series ON tasks(series_id, occurrence_key)
    WHERE series_id IS NOT NULL;

-- 系列的结束条件有两个来源：规则里的 until（本地日期）与需求允许的
-- 「暂停后手动指定下一次」。后者需要能直接写 next_run_at，0001 已有该列，
-- 这里只补一个「暂停原因」，让界面能解释为什么系列停了。
ALTER TABLE recurrence_series ADD COLUMN paused_reason TEXT;

-- 实例的精度。
--
-- 光看规则推不出实例该用哪种计划精度：同一条「每周三」规则，任务可能
-- 只填日期（周三整天），日程可能带具体时刻（周三 09:00）。精度决定了
-- 物化出来的实例是 date 还是 date_time，必须跟着系列存下来。
ALTER TABLE recurrence_series ADD COLUMN all_day INTEGER NOT NULL DEFAULT 0
    CHECK (all_day IN (0, 1));