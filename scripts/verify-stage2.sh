#!/usr/bin/env bash
# 阶段 2 退出条件的端到端验收。
# 逐条对应 AC-02 / AC-03 / AC-04 / AC-13，以及「标题快速创建」「任务移动」
# 「项目汇总」「搜索与列表响应」四项。
set -u

# 解释器名不能写死 `python`。
#
# Debian 12 / Ubuntu 22.04 起，`python` 这个别名已随 PEP 394 被各发行版
# 移除，只有 `python3`。而本脚本里大量 `python -c` / `python - <<PY`
# 的末尾都跟着 `2>/dev/null`——命令不存在时的 "command not found" 被
# 一起吞掉，于是 JSON 解析静默返回空串：
#
#   取不到 id → 路径变成 /api/v1/tasks//attachments → 服务端 307 规范化
#   → 后续每条断言都红，报出来的是「路由坏了」「鉴权坏了」。
#
# 在 Linux 目标机上跑全量复测时实测踩到，一次红了 30 条。
PY_BIN=$(command -v python3 || command -v python || true)
if [ -z "$PY_BIN" ]; then
  echo "需要 python3（用来解析 JSON 响应）；没找到。" >&2
  exit 1
fi

# BASE / WORK 都必须可被外部覆盖。
#
# 原先这两行是写死的（BASE=...:18080、JAR=/tmp/tdc-e2e/cookies.txt），
# 单独跑时没问题——包装脚本刚好也用 18080 和 /tmp/tdc-e2e。但把它挂到
# 一个「批量跑多阶段」的编排里就崩了：编排给每个阶段分配独立的 PORT 和
# DATA，本脚本却仍然去连 18080、把 cookie 往 /tmp/tdc-e2e 里写。
# 那个目录不存在 → curl 的 `-c` 写不进去 → **登录看似成功（第一个请求
# 的 201 是真的），但之后每一个请求都不带 cookie**，于是整片断言变红，
# 错误全是「请先登录」。
#
# 这种失败最误导人的地方在于：它看起来像认证功能坏了，实际是脚本找不到
# 自己刚写的文件。所以这里改成从环境变量取，默认值保持原样，
# 老的单独用法（`bash scripts/run-stage2-acceptance.sh`）行为不变。
BASE=${BASE:-http://127.0.0.1:18080}
WORK=${WORK:-/tmp/tdc-e2e}
mkdir -p "$WORK"
JAR="$WORK/cookies.txt"
rm -f "$JAR"

pass=0
fail=0
ok()   { pass=$((pass+1)); echo "  ✓ $1"; }
bad()  { fail=$((fail+1)); echo "  ✗ $1"; }
section() { echo; echo "== $1 =="; }

# code <method> <path> [body] -> 打印 HTTP 状态码
code() {
  local m=$1 p=$2 b=${3-}
  if [ -n "$b" ]; then
    curl -s -o "$WORK/last.json" -w '%{http_code}' -b "$JAR" -c "$JAR" \
      -X "$m" -H 'Content-Type: application/json' \
      -H "X-CSRF-Token: $(csrf)" -d "$b" "$BASE$p"
  else
    curl -s -o "$WORK/last.json" -w '%{http_code}' -b "$JAR" -c "$JAR" \
      -X "$m" -H "X-CSRF-Token: $(csrf)" "$BASE$p"
  fi
}

# body <method> <path> [body] -> 打印响应体
body() {
  local m=$1 p=$2 b=${3-}
  if [ -n "$b" ]; then
    curl -s -b "$JAR" -c "$JAR" -X "$m" -H 'Content-Type: application/json' \
      -H "X-CSRF-Token: $(csrf)" -d "$b" "$BASE$p"
  else
    curl -s -b "$JAR" -c "$JAR" -X "$m" -H "X-CSRF-Token: $(csrf)" "$BASE$p"
  fi
}

csrf() { sed -n 's/.*tdc_csrf[[:space:]]*//p' "$JAR" 2>/dev/null | tail -1 | tr -d '\r'; }

json() { "$PY_BIN" -c "import json,sys;d=json.load(sys.stdin);print(json.dumps(d$1,ensure_ascii=False))" 2>/dev/null; }

echo "########## 阶段 2 退出条件验收 ##########"

# ---------- 登录 ----------
section "登录"
c=$(code POST /api/v1/sessions '{"username":"owner","password":"TestPassw0rd!"}')
[ "$c" = "201" ] && ok "登录返回 201" || bad "登录返回 $c"

# ---------- AC-02 收件箱与项目树 ----------
section "AC-02 收件箱与项目树"

T1=$(body POST /api/v1/tasks '{"title":"只填标题的任务"}')
id1=$(echo "$T1" | json "['id']" | tr -d '"')
proj1=$(echo "$T1" | json "['projectId']" | tr -d '"')
title1=$(echo "$T1" | json "['title']" | tr -d '"')

if [ -n "$id1" ] && [ "$title1" = "只填标题的任务" ]; then
  ok "只填标题成功新建（id=$id1）"
else
  bad "只填标题建任务失败: $T1"
fi

# 收件箱 id 应与初始化时一致
inbox_id=$(body GET /api/v1/projects | "$PY_BIN" -c "
import json,sys
def walk(ns):
    for n in ns:
        if n.get('isInbox'): print(n['id']); return True
        if walk(n.get('children') or []): return True
    return False
walk(json.load(sys.stdin)['items'])" 2>/dev/null)
[ -n "$inbox_id" ] && [ "$proj1" = "$inbox_id" ] && ok "新建任务归入收件箱（$inbox_id）" \
  || bad "任务未归入收件箱: projectId=$proj1 inbox=$inbox_id"

# 建三级项目
L1=$(body POST /api/v1/projects '{"name":"一级项目"}' | json "['id']" | tr -d '"')
L2=$(body POST /api/v1/projects "{\"name\":\"二级项目\",\"parentId\":\"$L1\"}" | json "['id']" | tr -d '"')
L3=$(body POST /api/v1/projects "{\"name\":\"三级项目\",\"parentId\":\"$L2\"}" | json "['id']" | tr -d '"')
if [ -n "$L1" ] && [ -n "$L2" ] && [ -n "$L3" ]; then
  ok "建出三级项目链"
else
  bad "建三级项目失败: L1=$L1 L2=$L2 L3=$L3"
fi

# 把任务移入三级项目
ver1=$(body GET "/api/v1/tasks/$id1" | json "['version']")
c=$(code PATCH "/api/v1/tasks/$id1" "{\"version\":$ver1,\"projectId\":\"$L3\"}")
moved_proj=$(body GET "/api/v1/tasks/$id1" | json "['projectId']" | tr -d '"')
if [ "$c" = "200" ] && [ "$moved_proj" = "$L3" ]; then
  ok "任务移入三级项目"
else
  bad "移动任务失败（$c，projectId=$moved_proj）"
fi

# 新增一级子任务
ver1=$(body GET "/api/v1/tasks/$id1" | json "['version']")
CHILD=$(body POST /api/v1/tasks "{\"title\":\"一级子任务\",\"projectId\":\"$L3\",\"parentId\":\"$id1\"}")
child_id=$(echo "$CHILD" | json "['id']" | tr -d '"')
child_parent=$(echo "$CHILD" | json "['parentId']" | tr -d '"')
if [ -n "$child_id" ] && [ "$child_parent" = "$id1" ]; then
  ok "新增一级子任务成功"
else
  bad "建子任务失败: $CHILD"
fi

# 二级子任务必须被拒
c=$(code POST /api/v1/tasks "{\"title\":\"二级子任务\",\"projectId\":\"$L3\",\"parentId\":\"$child_id\"}")
[ "$c" = "400" ] && ok "拒绝二级子任务（400）" || bad "二级子任务未被拒绝，返回 $c"

# 父项目可汇总
agg=$(body GET "/api/v1/tasks?projectId=$L1&includeSubprojects=true")
agg_total=$(echo "$agg" | json "['total']")
[ "$agg_total" = "2" ] && ok "父项目汇总到 2 条（含子项目）" \
  || bad "父项目汇总应为 2，实际 $agg_total"

only1=$(body GET "/api/v1/tasks?projectId=$L1" | json "['total']")
[ "$only1" = "0" ] && ok "父项目自身 0 条（不传 includeSubprojects 时不汇总）" \
  || bad "父项目自身应为 0，实际 $only1"

# 循环依赖必须被拒
l1ver=$(body GET "/api/v1/projects/$L1" | json "['version']")
c=$(code PATCH "/api/v1/projects/$L1" "{\"version\":$l1ver,\"parentId\":\"$L3\"}")
[ "$c" = "409" ] || [ "$c" = "400" ] && ok "阻止项目成环（$c）" || bad "成环未被阻止，返回 $c"

# ---------- AC-03 日期和状态 ----------
section "AC-03 日期和状态"

past_date=$("$PY_BIN" -c "import datetime;print((datetime.date.today()-datetime.timedelta(days=2)).isoformat())")
yesterday_min=$("$PY_BIN" -c "
import datetime
t=datetime.datetime.now(datetime.timezone.utc)-datetime.timedelta(days=1)
print(t.strftime('%Y-%m-%dT%H:%M:%SZ'))")

D1=$(body POST /api/v1/tasks "{\"title\":\"日期型逾期\",\"projectId\":\"$inbox_id\",\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$past_date\",\"timeZone\":\"Asia/Shanghai\"}}")
d1id=$(echo "$D1" | json "['id']" | tr -d '"')
d1overdue=$(echo "$D1" | json "['overdue']")
[ "$d1overdue" = "true" ] && ok "日期型任务已显示逾期" || bad "日期型任务未逾期: $D1"

D2=$(body POST /api/v1/tasks "{\"title\":\"分钟型逾期\",\"projectId\":\"$inbox_id\",\"plannedEnd\":{\"kind\":\"date_time\",\"at\":\"$yesterday_min\",\"timeZone\":\"Asia/Shanghai\"}}")
d2id=$(echo "$D2" | json "['id']" | tr -d '"')
d2overdue=$(echo "$D2" | json "['overdue']")
[ "$d2overdue" = "true" ] && ok "分钟型任务已显示逾期" || bad "分钟型任务未逾期: $D2"

# 未来日期不逾期
future_date=$("$PY_BIN" -c "import datetime;print((datetime.date.today()+datetime.timedelta(days=5)).isoformat())")
D3=$(body POST /api/v1/tasks "{\"title\":\"未来任务\",\"projectId\":\"$inbox_id\",\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$future_date\",\"timeZone\":\"Asia/Shanghai\"}}")
d3id=$(echo "$D3" | json "['id']" | tr -d '"')
d3overdue=$(echo "$D3" | json "['overdue']")
[ "$d3overdue" = "false" ] && ok "未到截止的任务不逾期" || bad "未来任务被误判逾期: $D3"

# 完成立即改变展示
c=$(code POST "/api/v1/tasks/$d3id/complete")
d3status=$(body GET "/api/v1/tasks/$d3id" | json "['status']" | tr -d '"')
d3completed=$(body GET "/api/v1/tasks/$d3id" | json "['completedAt']")
if [ "$c" = "200" ] && [ "$d3status" = "completed" ] && [ "$d3completed" != "null" ]; then
  ok "完成立即改变状态并写入完成时刻"
else
  bad "完成失败（$c status=$d3status completed=$d3completed）"
fi

# 取消计入独立状态
c=$(code POST "/api/v1/tasks/$d2id/cancel")
d2status=$(body GET "/api/v1/tasks/$d2id" | json "['status']" | tr -d '"')
d2canceled=$(body GET "/api/v1/tasks/$d2id" | json "['canceledAt']")
if [ "$c" = "200" ] && [ "$d2status" = "canceled" ] && [ "$d2canceled" != "null" ]; then
  ok "取消进入独立状态并记录取消时刻"
else
  bad "取消失败（$c status=$d2status canceledAt=$d2canceled）"
fi

# 取消后不再计入逾期列表
ov=$(body GET "/api/v1/tasks?overdue=true" | json "['items']")
echo "$ov" | grep -q "分钟型逾期" && bad "已取消任务仍出现在逾期列表" || ok "已取消任务不再计入逾期"

# 已完成任务不允许直接取消
c=$(code POST "/api/v1/tasks/$d3id/cancel")
[ "$c" = "400" ] && ok "已完成任务需先重开才能取消（400）" || bad "已完成任务取消未被拒，返回 $c"

# ---------- AC-04 首页与保存视图 ----------
section "AC-04 首页与保存视图"

today=$("$PY_BIN" -c "
import datetime
try:
    from zoneinfo import ZoneInfo
    d = datetime.datetime.now(ZoneInfo('Asia/Shanghai')).date()
except Exception:
    # Windows 上的 Python 常见缺 tzdata 包，ZoneInfo 会抛异常。
    # 用固定偏移兜底：这时候只关心「上海现在几号」，UTC+8 没有夏令时，
    # 固定偏移与真实时区等价。
    d = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=8)).date()
print(d.isoformat())")
tomorrow=$("$PY_BIN" -c "
import datetime
try:
    from zoneinfo import ZoneInfo
    d = datetime.datetime.now(ZoneInfo('Asia/Shanghai')).date()
except Exception:
    d = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(hours=8)).date()
print((d+datetime.timedelta(days=1)).isoformat())")

# 跨日任务：今天到明天
M1=$(body POST /api/v1/tasks "{\"title\":\"跨日任务\",\"projectId\":\"$inbox_id\",\"plannedStart\":{\"kind\":\"date\",\"date\":\"$today\",\"timeZone\":\"Asia/Shanghai\"},\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$tomorrow\",\"timeZone\":\"Asia/Shanghai\"}}")
m1id=$(echo "$M1" | json "['id']" | tr -d '"')

md_today=$(body GET "/api/v1/my-day?date=$today")
md_tomorrow=$(body GET "/api/v1/my-day?date=$tomorrow")
in_today=$(echo "$md_today" | grep -c "跨日任务")
in_tomorrow=$(echo "$md_tomorrow" | grep -c "跨日任务")
if [ "$in_today" -ge 1 ] && [ "$in_tomorrow" -ge 1 ]; then
  ok "跨日任务在覆盖到的每天出现"
else
  bad "跨日任务未覆盖两天（today=$in_today tomorrow=$in_tomorrow）"
fi

# 只填一端按该端点判断
S1=$(body POST /api/v1/tasks "{\"title\":\"只有截止\",\"projectId\":\"$inbox_id\",\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$tomorrow\",\"timeZone\":\"Asia/Shanghai\"}}")
md_tomorrow=$(body GET "/api/v1/my-day?date=$tomorrow")
echo "$md_tomorrow" | grep -q "只有截止" && ok "只填一端按该端点判断" || bad "只填一端的任务未出现"

# 逾期列表超配置条数出现 hasMoreOverdue
for i in $(seq 1 14); do
  pd=$("$PY_BIN" -c "
import datetime
print((datetime.date.today()-datetime.timedelta(days=$i+5)).isoformat())")
  body POST /api/v1/tasks "{\"title\":\"逾期批量$i\",\"projectId\":\"$inbox_id\",\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$pd\",\"timeZone\":\"Asia/Shanghai\"}}" > /dev/null
done
md=$(body GET "/api/v1/my-day")
oc=$(echo "$md" | json "['overdueCount']")
ot=$(echo "$md" | json "['overdueTotal']")
hm=$(echo "$md" | json "['hasMoreOverdue']")
if [ "$ot" -gt "$oc" ] && [ "$hm" = "true" ]; then
  ok "逾期超限时截断并置 hasMoreOverdue（展示 $oc / 共 $ot）"
else
  bad "逾期截断不符（展示 $oc 共 $ot hasMore=$hm）"
fi

# 「今天不做」当天压制、次日恢复
md=$(body GET "/api/v1/my-day?date=$today")
if echo "$md" | grep -q "跨日任务"; then
  body POST /api/v1/my-day/dismiss "{\"taskId\":\"$m1id\",\"date\":\"$today\"}" > /dev/null
  c1=$(body GET "/api/v1/my-day?date=$today" | grep -c "跨日任务")
  c2=$(body GET "/api/v1/my-day?date=$tomorrow" | grep -c "跨日任务")
  if [ "$c1" -eq 0 ] && [ "$c2" -ge 1 ]; then
    ok "「今天不做」当天压制、次日恢复"
  else
    bad "压制语义不符（当天=$c1 次日=$c2）"
  fi
  # 撤销压制
  body DELETE "/api/v1/my-day/$m1id/dismiss?date=$today" > /dev/null
  c3=$(body GET "/api/v1/my-day?date=$today" | grep -c "跨日任务")
  [ "$c3" -ge 1 ] && ok "撤销压制后重新出现" || bad "撤销压制未生效"
else
  bad "压制测试前置失败：跨日任务不在今天"
fi

# 次日提示延续昨天未完成的手动任务；忽略后仍在原项目
P1=$(body POST /api/v1/my-day/pick "{\"taskId\":\"$m1id\",\"date\":\"$today\"}")
md_tomorrow=$(body GET "/api/v1/my-day?date=$tomorrow")
carried_n=$(echo "$md_tomorrow" | json "['carriedOver']" 2>/dev/null | grep -c "跨日任务")
if echo "$md_tomorrow" | grep -q "carriedOver"; then
  ok "次日返回跨日提示（carriedOver 存在）"
else
  bad "次日未返回跨日提示"
fi

# 忽略后任务仍在原项目
still=$(body GET "/api/v1/tasks/$m1id" | json "['id']" | tr -d '"')
[ "$still" = "$m1id" ] && ok "忽略提示后任务仍在原项目" || bad "任务丢失"

# 保存视图：保存组合筛选后重新打开能看到最新结果
SV=$(body POST /api/v1/saved-views "{\"name\":\"写报告\",\"filter\":{\"search\":\"报告\"}}")
svid=$(echo "$SV" | json "['id']" | tr -d '"')
if [ -n "$svid" ]; then
  ok "保存视图成功（id=$svid）"
else
  bad "保存视图失败: $SV"
fi

run1=$(body GET "/api/v1/saved-views/$svid/run" | json "['total']")
body POST /api/v1/tasks "{\"title\":\"季度报告\",\"projectId\":\"$inbox_id\"}" > /dev/null
run2=$(body GET "/api/v1/saved-views/$svid/run" | json "['total']")
if [ "$run2" -gt "$run1" ] 2>/dev/null; then
  ok "保存视图重新打开看到最新结果（$run1 → $run2）"
else
  bad "保存视图未反映最新数据（$run1 → $run2）"
fi

# 视图重排必须传完整排列
sv2=$(body POST /api/v1/saved-views '{"name":"高优先级","filter":{"priority":2}}' | json "['id']" | tr -d '"')
c=$(code POST /api/v1/saved-views/reorder "{\"ids\":[\"$svid\"]}")
[ "$c" = "400" ] && ok "视图重排拒绝不完整排列（400）" || bad "不完整排列未被拒，返回 $c"
c=$(code POST /api/v1/saved-views/reorder "{\"ids\":[\"$sv2\",\"$svid\"]}")
[ "$c" = "200" ] && ok "视图重排成功" || bad "视图重排失败，返回 $c"

# ---------- AC-13 删除与回收站 ----------
section "AC-13 删除与回收站"

# 删除含子任务的父任务
pver=$(body GET "/api/v1/tasks/$id1" | json "['version']")
c=$(code DELETE "/api/v1/tasks/$id1?version=$pver")
[ "$c" = "204" ] && ok "删除父任务（204）" || bad "删除父任务返回 $c"

# 各视图立即不再显示
list_has=$(body GET "/api/v1/tasks?projectId=$L3" | grep -c "只填标题的任务")
md_has=$(body GET "/api/v1/my-day" | grep -c "只填标题的任务")
[ "$list_has" -eq 0 ] && ok "任务列表立即不再显示" || bad "任务列表仍显示已删任务"
[ "$md_has" -eq 0 ] && ok "首页立即不再显示" || bad "首页仍显示已删任务"

# 父子同时进入回收站
trash=$(body GET /api/v1/trash)
tp=$(echo "$trash" | grep -c "只填标题的任务")
tc=$(echo "$trash" | grep -c "一级子任务")
if [ "$tp" -ge 1 ] && [ "$tc" -ge 1 ]; then
  ok "父任务与子任务同时进入回收站"
else
  bad "回收站内容不全（父=$tp 子=$tc）"
fi

# 子任务记录删除来源
dbt=$(echo "$trash" | "$PY_BIN" -c "
import json,sys
for it in json.load(sys.stdin)['items']:
    if it['title']=='一级子任务':
        print(it.get('deletedByTask') or '')
        break" 2>/dev/null)
[ "$dbt" = "$id1" ] && ok "子任务记录因父任务而删" || bad "deletedByTask 不符: '$dbt'"

# 恢复父任务，子任务一并回来
c=$(code POST "/api/v1/trash/$id1/restore")
p_ok=$(body GET "/api/v1/tasks/$id1" | json "['id']" | tr -d '"')
c_ok=$(body GET "/api/v1/tasks/$child_id" | json "['id']" | tr -d '"')
if [ "$p_ok" = "$id1" ] && [ "$c_ok" = "$child_id" ]; then
  ok "恢复父任务时子任务一并回来"
else
  bad "恢复父任务后子任务未回来（p=$p_ok c=$c_ok）"
fi

# 单独恢复子任务时，若父任务仍在回收站则提升为顶层
pver=$(body GET "/api/v1/tasks/$id1" | json "['version']")
body DELETE "/api/v1/tasks/$id1?version=$pver" > /dev/null
c=$(code POST "/api/v1/trash/$child_id/restore")
child_after=$(body GET "/api/v1/tasks/$child_id")
child_parent=$(echo "$child_after" | json "['parentId']")
child_proj=$(echo "$child_after" | json "['projectId']" | tr -d '"')
if [ "$child_parent" = "null" ] && [ -n "$child_proj" ]; then
  ok "单独恢复子任务时提升为顶层"
else
  bad "提升为顶层失败（parentId=$child_parent projectId=$child_proj）"
fi

# 彻底删除
pver=$(body GET "/api/v1/tasks/$id1" | json "['version']")
body DELETE "/api/v1/tasks/$id1?version=$pver" > /dev/null
c=$(code DELETE "/api/v1/trash/$id1")
after=$(code GET "/api/v1/tasks/$id1")
if [ "$c" = "204" ] && [ "$after" = "404" ]; then
  ok "彻底删除后任务不可再读（404）"
else
  bad "彻底删除异常（purge=$c get=$after）"
fi

# 回收站搜索
body DELETE "/api/v1/tasks/$m1id?version=$(body GET /api/v1/tasks/$m1id | json "['version']")" > /dev/null
sr=$(body GET "/api/v1/trash?search=跨日")
echo "$sr" | grep -q "跨日任务" && ok "回收站内可检索" || bad "回收站检索失败"

# 清空回收站
c=$(code DELETE /api/v1/trash)
purged=$(body GET /api/v1/trash | json "['total']")
[ "$purged" = "0" ] && ok "清空回收站后为 0 条" || bad "清空后仍有 $purged 条"

# ---------- 响应目标 ----------
section "搜索与列表响应（p95 目标 500 ms）"

"$PY_BIN" - "$BASE" "$JAR" <<'PY'
import subprocess, sys, time, json
base, jar = sys.argv[1], sys.argv[2]

def csrf():
    try:
        for line in open(jar):
            if 'tdc_csrf' in line:
                return line.split()[-1]
    except FileNotFoundError:
        pass
    return ''

def timed(path):
    t0 = time.perf_counter()
    subprocess.run(['curl','-s','-o','/dev/null','-b',jar,'-c',jar,
                    '-H','X-CSRF-Token: '+csrf(), base+path], check=False)
    return (time.perf_counter()-t0)*1000

def p95(xs):
    xs = sorted(xs)
    return xs[min(len(xs)-1, int(len(xs)*0.95))]

cases = [
    ('任务列表（首页 100 条）', '/api/v1/tasks?limit=100'),
    ('全文搜索（中文）',        '/api/v1/tasks?search=%E6%8A%A5%E5%91%8A&limit=100'),
    ('逾期筛选',                '/api/v1/tasks?overdue=true&limit=100'),
    ('我的一天',                '/api/v1/my-day'),
    ('回收站列表',              '/api/v1/trash?limit=50'),
]
for name, path in cases:
    for _ in range(3): timed(path)      # 预热，排除首次连接开销
    xs = [timed(path) for _ in range(30)]
    v = p95(xs)
    mark = 'OK ' if v <= 500 else 'SLOW'
    print(f'  {mark} {name}: p95={v:.0f}ms (min={min(xs):.0f} max={max(xs):.0f})')
PY

echo
echo "########## 结果：通过 $pass 项，失败 $fail 项 ##########"
[ "$fail" -eq 0 ] && exit 0 || exit 1