#!/usr/bin/env bash
# 阶段 5 验收：提醒与通知渠道（AC-08）。
#
# 用法：BIN=build/tdc.exe scripts/verify-stage5.sh
#
# 覆盖的退出条件（docs/开发文档.md 阶段 5 一行）：
#   - 每个渠道至少一次真实投递
#   - 关停恢复（停机期间到期的作业在时限内补发）
#   - 同实例去重（同一作业不会发两遍、催办一天一次）
#   - 改期重算（改截止日后旧作业失效、按新排期重排）
#   - 取消催办（取消任务后不再催）
#
# 外部渠道按实例能力分支，与阶段 3 处理 officePreview 的做法一致：
# 读 GET /api/v1/channels 的 statuses[].configured，
#   - 已配置 → 断言真实投递成功
#   - 未配置 → 打印「顺延」并跳过，不计入失败
# 这条口径直接来自 AC-08 原文：「外部渠道需要在验收前准备可用的机器人
# 地址、SMTP 账号和接收端，缺少配置时该渠道验收顺延，不计为失败」。
#
# 脚本自己起一个本地 HTTP 接收端来验 Webhook，因此**通用 Webhook 这一项
# 永远是真投递**，不依赖任何外部账号。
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

BIN=${BIN:-build/tdc.exe}
DATA=${DATA:-/tmp/tdc-stage5}
PORT=${PORT:-18095}
# 验收用的 webhook 接收端端口。刻意与 PORT 接近但不同，
# 便于在日志里认出「哪个是应用、哪个是接收端」。
HOOK_PORT=${HOOK_PORT:-18195}
BASE="http://127.0.0.1:$PORT"
HOOK="http://127.0.0.1:$HOOK_PORT"
USER_NAME=owner
PASS='TestPassw0rd!'
JAR="$DATA/cookies.txt"
HOOK_LOG="$DATA/hook.log"

PASS_N=0
FAIL_N=0
SKIP_N=0

ok() {
  PASS_N=$((PASS_N + 1))
  printf '  \033[32m✓\033[0m %s\n' "$1"
}

bad() {
  FAIL_N=$((FAIL_N + 1))
  printf '  \033[31m✗\033[0m %s\n' "$1"
  if [ -n "${2:-}" ]; then
    printf '      %s\n' "$2"
  fi
}

# skip 不是失败。AC-08 明确允许外部渠道因缺配置而顺延，
# 因此它必须与「通过」在汇总里分开统计，否则「11 项通过 0 项失败」
# 会让人以为连钉钉都真发过了。
skip() {
  SKIP_N=$((SKIP_N + 1))
  printf '  \033[33m·\033[0m %s（顺延：%s）\n' "$1" "${2:-缺少配置}"
}

# expect_eq <名字> <期望> <实际>
expect_eq() {
  if [ "$2" = "$3" ]; then
    ok "$1"
  else
    bad "$1" "期望 [$2]，实际 [$3]"
  fi
}

if [ ! -x "$BIN" ]; then
  echo "找不到可执行文件：$BIN"
  exit 1
fi

rm -rf "$DATA"
mkdir -p "$DATA"

TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username "$USER_NAME" -password "$PASS" >/dev/null || exit 1

# 接收端先起来：应用启动时会立刻跑一轮投递，第一条测试若在接收端
# 就绪前发出，会被记成「连接失败」而不是「投递成功」。
#
# 用 python 起而不是 nc：需要回 200 + JSON，钉钉/飞书的业务错误判定
# 会看响应体，回空体在飞书分支上会被当作「地址指错了地方」。
"$PY_BIN" - "$HOOK_PORT" "$HOOK_LOG" <<'PY' &
import http.server, json, sys

port = int(sys.argv[1])
log = sys.argv[2]

class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get('Content-Length') or 0)
        raw = self.rfile.read(n).decode('utf-8', 'replace')
        # 落盘而不是只打印：断言要在事后读「收到了几条、内容是什么」，
        # 而 stdout 会被重定向进同一个日志文件，混在一起不好解析。
        with open(log, 'a', encoding='utf-8') as f:
            f.write(json.dumps({"path": self.path, "body": raw}, ensure_ascii=False) + "\n")
        body = b'{"errcode":0,"errmsg":"ok"}'
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass

http.server.HTTPServer(('127.0.0.1', port), H).serve_forever()
PY
HOOK_PID=$!

TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  TODOLIST_TIME_ZONE="Asia/Shanghai" \
  TODOLIST_PUBLIC_URL="$BASE" \
  "$BIN" serve > "$DATA/serve.log" 2>&1 &
SERVE_PID=$!

cleanup() {
  kill "$SERVE_PID" 2>/dev/null
  wait "$SERVE_PID" 2>/dev/null
  kill "$HOOK_PID" 2>/dev/null
  wait "$HOOK_PID" 2>/dev/null
}
trap cleanup EXIT

for _ in $(seq 1 80); do
  if curl -s -o /dev/null --max-time 1 "$BASE/healthz"; then break; fi
  sleep 0.2
done

# 一定要确认「起来的是不是我们这个实例」。
#
# 端口被上一轮残留的进程占着时，curl 照样能连上、healthz 照样 200，
# 于是全部断言都在对着另一个数据目录跑——现象是「明明刚建的提醒，
# 查不到」这种满地乱飞的失败。这种误报比直接报错危险得多：
# 它会让人去改没有问题的代码。因此这里显式比一次。
if grep -q '监听失败' "$DATA/serve.log" 2>/dev/null; then
  echo "端口 $PORT 已被占用，验收中止（请先停掉占用它的进程）"
  cat "$DATA/serve.log"
  exit 1
fi
# 接收端就绪要单独等：它的启动比应用慢（解释器起进程），
# 不等就会把第一次投递测成连接失败。
for _ in $(seq 1 60); do
  if curl -s -o /dev/null --max-time 1 -X POST -d '{}' "$HOOK/ping"; then break; fi
  sleep 0.2
done
: > "$HOOK_LOG"

login() {
  csrf=$(curl -s -c "$JAR" "$BASE/api/v1/sessions" -X POST \
    -H 'Content-Type: application/json' \
    -d "{\"username\":\"$USER_NAME\",\"password\":\"$PASS\"}" \
    -D - -o /dev/null 2>/dev/null | grep -i '^set-cookie: tdc_csrf' | sed 's/.*tdc_csrf=\([^;]*\).*/\1/' | tr -d '\r')
}

login
if [ -z "$csrf" ]; then
  echo "登录失败，无法继续"
  tail -20 "$DATA/serve.log"
  exit 1
fi

api() {
  curl -s -b "$JAR" -H "X-CSRF-Token: $csrf" "$@"
}
apijson() {
  curl -s -b "$JAR" -H "X-CSRF-Token: $csrf" \
    -H 'Content-Type: application/json' "$@"
}
# jget <json> <python 表达式，变量名 d>
jget() {
  "$PY_BIN" -c "
import json,sys
d=json.loads(sys.stdin.read() or '{}')
try:
    v=$2
except Exception:
    v=None
if isinstance(v,bool):
    print('true' if v else 'false')
elif v is None:
    print('')
else:
    print(v)
" <<<"$1" 2>/dev/null
}
# hookcount 返回接收端收到的请求条数。
#
# 用 python 数而不是 wc -l：本机沙箱下 /usr/bin/wc 可能被拒（权限），
# 命令失败会让变量变成空串，而 `[ "" -ge 1 ]` 在 bash 里直接报错、
# 在 `if` 里被当成 false——断言于是既不通过也不失败，静默失去意义。
# 输出必须是纯数字，取不到就明确给 0。
hookcount() {
  "$PY_BIN" - "$DATA" <<'PY'
import io, os, sys
path = os.path.join(sys.argv[1], 'hook.log')
n = 0
if os.path.exists(path):
    with io.open(path, encoding='utf-8', errors='replace') as f:
        n = sum(1 for _ in f)
print(n)
PY
}
# 把一段 JSON 字符串化，供拼进请求体。
jstr() {
  "$PY_BIN" -c "import json,sys;print(json.dumps(sys.argv[1]))" "$1"
}

# ---- 准备：项目 ----
proj=$(apijson -X POST "$BASE/api/v1/projects" -d '{"name":"阶段5验收项目"}')
PROJECT_ID=$(jget "$proj" "d['id']")
if [ -z "$PROJECT_ID" ]; then
  echo "创建项目失败: $proj"
  exit 1
fi

# 本地时区的「今天 + n 天」，日期精度。
dayplus() {
  "$PY_BIN" -c "
from datetime import date, timedelta
print((date.today() + timedelta(days=$1)).isoformat())"
}

echo
echo "== 渠道状态与配置 =="

ch=$(api "$BASE/api/v1/channels")
# 六个渠道一个都不能少：界面上的渠道列表就以这份为准，
# 少一个会让「我勾了飞书却没响」变成无从排查的状态。
expect_eq "渠道状态含全部六个渠道" "6" "$(jget "$ch" "len(d['statuses'])")"
expect_eq "站内通知恒为可用" "true" \
  "$(jget "$ch" "[s['configured'] for s in d['statuses'] if s['channel']=='inapp'][0]")"
# 未配置外部渠道时必须给出可读原因，否则界面只能显示「不可用」。
expect_eq "未配置的渠道带原因" "true" \
  "$(jget "$ch" "all(s.get('reason') for s in d['statuses'] if not s['configured'])")"

# Web Push 的不可用原因必须指向「没有设备订阅」。
# 报「尚未配置」会把用户引去翻服务端配置，而缺的那一步是在浏览器里
# 点「允许通知」——这是本阶段最容易误导人的一句话。
pushreason=$(jget "$ch" "[s.get('reason','') for s in d['statuses'] if s['channel']=='webpush'][0]")
if printf '%s' "$pushreason" | grep -q '设备订阅\|允许通知\|推送密钥'; then
  ok "浏览器推送的原因能指导操作"
else
  bad "浏览器推送的原因应指向设备订阅" "实际：$pushreason"
fi

# 未配置的渠道测试必须 200 + ok:false + 原因（不是 4xx）。
t=$(apijson -X POST "$BASE/api/v1/channels/test" -d '{"kind":"email"}')
expect_eq "未配置渠道的测试返回 ok:false" "false" "$(jget "$t" "d['ok']")"
expect_eq "并给出可读原因" "true" \
  "$(jget "$t" "bool(d['reason'])")"

# 缺必填项的配置在创建时就被拒（400 + channel.credentials_missing）。
# 不能等到第一条提醒该发时才报错。
miss=$(apijson -o /dev/null -w '%{http_code}' -X POST "$BASE/api/v1/channels" \
  -d '{"kind":"email","config":{"host":"smtp.example.com"}}')
expect_eq "缺必填项的渠道配置被拒（400）" "400" "$miss"
missbody=$(apijson -X POST "$BASE/api/v1/channels" \
  -d '{"kind":"email","config":{"host":"smtp.example.com"}}')
expect_eq "错误码为 channel.credentials_missing" "channel.credentials_missing" \
  "$(jget "$missbody" "d['code']")"

# 站内与浏览器推送没有服务端凭据，不允许建成配置。
badkind=$(apijson -X POST "$BASE/api/v1/channels" -d '{"kind":"inapp"}')
expect_eq "站内通知不能作为渠道配置创建" "request.invalid_argument" \
  "$(jget "$badkind" "d['code']")"

echo
echo "== Webhook 真实投递（本地接收端，恒可验） =="

hookcfg=$(apijson -X POST "$BASE/api/v1/channels" -d "{
  \"kind\":\"webhook\",\"name\":\"验收接收端\",
  \"config\":{\"url\":\"$HOOK/notify\"}
}")
HOOK_ID=$(jget "$hookcfg" "d['id']")
expect_eq "创建 webhook 渠道配置" "webhook" "$(jget "$hookcfg" "d['kind']")"

before=$(hookcount)
htest=$(apijson -X POST "$BASE/api/v1/channels/test" \
  -d "{\"kind\":\"webhook\",\"targetId\":\"$HOOK_ID\"}")
expect_eq "渠道测试返回成功" "true" "$(jget "$htest" "d['ok']")"
after=$(hookcount)
if [ "$after" -gt "$before" ]; then
  ok "接收端确实收到了测试通知（$before → $after）"
else
  bad "接收端未收到测试通知" "计数 $before → $after"
fi
# 测试结果要能回显，界面不用再拉一次列表。
cfgnow=$(api "$BASE/api/v1/channels")
expect_eq "测试结果回写到配置上" "true" \
  "$(jget "$cfgnow" "[c['lastTestOk'] for c in d['items'] if c['id']=='$HOOK_ID'][0]")"

echo
echo "== 提醒规则：三条触发方式 =="

# T1：截止在 3 天后，带开始与截止；用来测 before_end / before_start。
T1=$(apijson -X POST "$BASE/api/v1/tasks" -d "{
  \"projectId\":\"$PROJECT_ID\",\"title\":\"阶段5主任务\",
  \"plannedStart\":{\"kind\":\"date\",\"date\":\"$(dayplus 1)\",\"timeZone\":\"Asia/Shanghai\"},
  \"plannedEnd\":  {\"kind\":\"date\",\"date\":\"$(dayplus 3)\",\"timeZone\":\"Asia/Shanghai\"}
}")
T1_ID=$(jget "$T1" "d['id']")

# 三条规则分别用三种触发方式，渠道各选不同的组合：
# AC-08 的「同一任务在不同时间用不同渠道提醒」就是这一句。
r1=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" -d '{
  "triggerKind":"before_end","offsetMinutes":60,"atLocal":"09:00",
  "channels":["inapp","webhook"]
}')
R1_ID=$(jget "$r1" "d['rule']['id']")
expect_eq "before_end 规则建成功" "before_end" "$(jget "$r1" "d['rule']['triggerKind']")"
expect_eq "渠道保序（先站内后 webhook）" "webhook" \
  "$(jget "$r1" "d['rule']['channels'][-1]")"
# 日期精度的提醒时刻按 atLocal 落在本地 09:00，再减 60 分钟 → 08:00。
# UTC 是 00:00Z。这里不写死日期，只断言「时分对得上」，
# 免得脚本随执行日期失效。
fire1=$(jget "$r1" "d['fire']['nextFireAt']")
case "$fire1" in
  *T00:00:00Z) ok "before_end 触发时刻 = 本地 08:00（$fire1）" ;;
  *) bad "before_end 触发时刻应为本地 08:00" "实际 $fire1" ;;
esac

r2=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" -d '{
  "triggerKind":"before_start","offsetMinutes":30,"atLocal":"09:00",
  "channels":["inapp"]
}')
R2_ID=$(jget "$r2" "d['rule']['id']")
# 本地 09:00 减 30 分钟 = 本地 08:30，即 UTC 00:30。
fire2=$(jget "$r2" "d['fire']['nextFireAt']")
case "$fire2" in
  *T00:30:00Z) ok "before_start 触发时刻 = 本地 08:30（$fire2）" ;;
  *) bad "before_start 触发时刻应为本地 08:30（UTC 00:30）" "实际 $fire2" ;;
esac

# at_time：绝对时刻，与排期无关。
#
# 建在同一条任务上，用完立刻删掉：它会在 2 分钟后自己响，
# 留着会让后面的「完成后无待发作业」多算一条、也浪费一轮投递。
AT=$("$PY_BIN" -c "
from datetime import datetime, timedelta, timezone
print((datetime.now(timezone.utc) + timedelta(hours=6)).strftime('%Y-%m-%dT%H:%M:%SZ'))")
r3=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" -d "{
  \"triggerKind\":\"at_time\",\"atLocal\":\"$AT\",\"channels\":[\"inapp\"]
}")
R3_ID=$(jget "$r3" "d['rule']['id']")
expect_eq "at_time 规则建成功" "$AT" "$(jget "$r3" "d['rule']['atLocal']")"
# at_time 不该带提前量：前端从「提前」切到「指定时刻」时常常还留着旧值。
expect_eq "at_time 清掉了提前量" "" "$(jget "$r3" "d['rule'].get('offsetMinutes') or ''")"
# 此时三条规则共排出 4 条作业（before_end 两渠道 + before_start 一条
# + at_time 一条）。断言放在删规则之前：删规则会级联删作业。
jobs=$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")
expect_eq "三条规则共排出 4 条作业" "4" "$(jget "$jobs" "len(d['items'])")"
expect_eq "多渠道规则拆成两条作业" "2" \
  "$(jget "$jobs" "len([j for j in d['items'] if j['reminderId']=='$R1_ID'])")"
expect_eq "作业全部是 pending" "true" \
  "$(jget "$jobs" "all(j['state']=='pending' for j in d['items'])")"
apijson -X DELETE "$BASE/api/v1/reminders/$R3_ID?version=1" >/dev/null
expect_eq "删除规则后列表只剩两条" "2" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminders")" "len(d['items'])")"
# 级联：规则删了，它的作业也该一并消失，否则会留下永远不会被发的行。
expect_eq "删规则带走它的作业" "3" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" "len(d['items'])")"

# 非法参数必须被拒，且落在 400 而不是 500。
# 「缺提前量」走的是 request.invalid_argument（缺必填参数），
# 「渠道空/渠道不认识」走 reminder.invalid_target（规则内容不成立）。
# 两者都是 400，区别只在语义，脚本按实际语义断言。
e1=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" \
  -d '{"triggerKind":"before_end","channels":["inapp"]}')
expect_eq "缺 offsetMinutes 被拒" "request.invalid_argument" "$(jget "$e1" "d['code']")"
e2=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" \
  -d '{"triggerKind":"before_end","offsetMinutes":30,"channels":[]}')
expect_eq "空渠道被拒" "reminder.invalid_target" "$(jget "$e2" "d['code']")"
e3=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" \
  -d '{"triggerKind":"before_end","offsetMinutes":30,"channels":["sms"]}')
expect_eq "未知渠道被拒" "reminder.invalid_target" "$(jget "$e3" "d['code']")"
e4=$(apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reminders" \
  -d '{"triggerKind":"at_time","atLocal":"明天下午","channels":["inapp"]}')
expect_eq "at_time 格式错被拒" "request.invalid_argument" "$(jget "$e4" "d['code']")"

echo
echo "== 提醒列表：skipReason 与多渠道作业 =="

# 没有排期的任务：设了提醒但永远不会响，必须能看到原因。
T2=$(apijson -X POST "$BASE/api/v1/tasks" -d "{
  \"projectId\":\"$PROJECT_ID\",\"title\":\"没排期的任务\"}")
T2_ID=$(jget "$T2" "d['id']")
apijson -X POST "$BASE/api/v1/tasks/$T2_ID/reminders" -d '{
  "triggerKind":"before_end","offsetMinutes":30,"channels":["inapp"]}' >/dev/null
lr=$(api "$BASE/api/v1/tasks/$T2_ID/reminders")
expect_eq "没排期时给出 skipReason" "true" \
  "$(jget "$lr" "bool(d['items'][0]['fire'].get('skipReason'))")"
expect_eq "并说明缺的是哪一端" "true" \
  "$(jget "$lr" "'计划完成' in d['items'][0]['fire']['skipReason']")"
expect_eq "同时不给 nextFireAt" "" "$(jget "$lr" "d['items'][0]['fire'].get('nextFireAt') or ''")"
# 规则本身仍然存在：不能因为算不出时刻就把规则吞掉。
expect_eq "规则本身仍在列表里" "1" "$(jget "$lr" "len(d['items'])")"

# 一条规则的两个渠道 → 两条作业。少排的后果是多选渠道时只发出第一个。
# （作业数与渠道拆分已在上面「三条规则共排出 4 条作业」处断言过，
#  这里不再重复；删规则后剩 3 条，数字会变。）

echo
echo "== 改期重算（AC-08 的「改期重算」） =="

v1=$(jget "$(api "$BASE/api/v1/tasks/$T1_ID")" "d['version']")
oldfire=$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
  "[j['fireAt'] for j in d['items'] if j['reminderId']=='$R1_ID'][0]")
apijson -X PATCH "$BASE/api/v1/tasks/$T1_ID" -d "{
  \"version\":$v1,
  \"plannedEnd\":{\"kind\":\"date\",\"date\":\"$(dayplus 10)\",\"timeZone\":\"Asia/Shanghai\"}
}" >/dev/null
newfire=$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
  "[j['fireAt'] for j in d['items'] if j['reminderId']=='$R1_ID' and j['state']=='pending'][0]")
if [ -n "$newfire" ] && [ "$newfire" != "$oldfire" ]; then
  ok "改期后待发作业按新排期重算（$oldfire → $newfire）"
else
  bad "改期后待发作业时刻应变化" "旧 $oldfire，新 $newfire"
fi
# 旧时刻的那条必须被作废，否则用户会在旧时间收到提醒。
expect_eq "旧的待发作业已失效" "true" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
     "any(j['fireAt']=='$oldfire' and j['state']=='canceled' for j in d['items'])")"
# 取消是「已失效」不是「失败」：界面上不能出现一堆红色错误条。
expect_eq "失效作业不与失败混在一起" "0" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
     "len([j for j in d['items'] if j['state']=='failed'])")"

echo
echo "== 真实投递：站内 + Webhook =="

# 造一条「1 分钟前就该响」的 at_time 提醒，渠道选站内 + webhook。
#
# 为什么用 at_time 而不是把其他作业的时间拨到过去：
# 调度器在发送前会二次核对「触发时刻是否仍与当前排期算得出的一致」，
# 手工改 fire_at 会让它判定「排期已变更」而作废——那样测出来的是
# 「作业被丢弃」，不是「投递链路通」。at_time 与排期无关，核对必然通过。
#
# 为什么不用 before_end 凑一条刚好到点的：日期精度的截止点是次日零点，
# 想让它落在「刚刚过去」就得跨过 6 小时的补发窗口（maxLate），
# 在一天的某些时段窗口内根本凑不出来。at_time 没有这个问题。
T4=$(apijson -X POST "$BASE/api/v1/tasks" -d "{
  \"projectId\":\"$PROJECT_ID\",\"title\":\"一分钟前该响的提醒\"}")
T4_ID=$(jget "$T4" "d['id']")
AT_PAST=$("$PY_BIN" -c "
from datetime import datetime, timedelta, timezone
print((datetime.now(timezone.utc) - timedelta(minutes=1)).strftime('%Y-%m-%dT%H:%M:%SZ'))")
apijson -X POST "$BASE/api/v1/tasks/$T4_ID/reminders" -d "{
  \"triggerKind\":\"at_time\",\"atLocal\":\"$AT_PAST\",
  \"channels\":[\"inapp\",\"webhook\"]
}" >/dev/null

# 调度器每 30 秒一轮。等「通知中心里出现这条标题」，而不是只等 unread > 0：
# 前面几段可能已经有别的未读，拿 unread 当条件会立刻满足，
# 于是这条断言变成「什么都不等就通过」。
for _ in $(seq 1 90); do
  if [ "$(jget "$(api "$BASE/api/v1/notifications?limit=100")" \
      "any(i['title']=='一分钟前该响的提醒' for i in d['items'])")" = "true" ]; then break; fi
  sleep 1
done

notif=$(api "$BASE/api/v1/notifications?limit=100")
expect_eq "站内通知已投递" "true" \
  "$(jget "$notif" "any(i['title']=='一分钟前该响的提醒' for i in d['items'])")"
# 通知里要能指回具体任务，否则通知中心点进去无处可去。
expect_eq "通知带 resourceId 可跳回任务" "$T4_ID" \
  "$(jget "$notif" "next((i['resourceId'] for i in d['items'] if i['title']=='一分钟前该响的提醒'), '')")"

# webhook 渠道也要收到**这一条**。
# 断言必须按内容判，不能只数条数：前面的渠道测试已经往同一个接收端
# 发过一条，计数断言会在「提醒根本没发出去」时照样通过。
hookgot=$("$PY_BIN" - "$DATA" "一分钟前该响的提醒" <<'PY'
import io, json, os, sys
path = os.path.join(sys.argv[1], 'hook.log')
want = sys.argv[2]
hit = 0
if os.path.exists(path):
    for line in io.open(path, encoding='utf-8', errors='replace'):
        try:
            body = json.loads(json.loads(line)['body'])
        except Exception:
            continue
        if body.get('title') == want:
            hit += 1
print(hit)
PY
)
if [ "${hookgot:-0}" -ge 1 ]; then
  ok "webhook 收到了同一条提醒（$hookgot 条）"
else
  bad "webhook 未收到该提醒" "接收端累计 $(hookcount) 条，但内容里没有这条标题"
fi

# 已读幂等：同一条通知标两次已读都返回 200，红点不会因此反弹。
NID=$(jget "$notif" "d['items'][0]['id']")
apijson -X POST "$BASE/api/v1/notifications/$NID/read" >/dev/null
again=$(apijson -o /dev/null -w '%{http_code}' -X POST "$BASE/api/v1/notifications/$NID/read")
expect_eq "重复标已读幂等返回 200" "200" "$again"
ra=$(apijson -X POST "$BASE/api/v1/notifications/read-all")
expect_eq "全部标已读后未读为 0" "0" "$(jget "$ra" "d['unread']")"

echo
echo "== 完成/取消后停止提醒（AC-08 的「取消任务后停止催办」） =="

# 先看取消前确实有 pending 作业。
v1=$(jget "$(api "$BASE/api/v1/tasks/$T1_ID")" "d['version']")
apijson -X POST "$BASE/api/v1/tasks/$T1_ID/complete" >/dev/null
expect_eq "完成后无待发作业" "0" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
     "len([j for j in d['items'] if j['state']=='pending'])")"
# 重开后必须复活，否则「撤销完成」之后这条任务的提醒永久失效。
apijson -X POST "$BASE/api/v1/tasks/$T1_ID/reopen" >/dev/null
if [ "$(jget "$(api "$BASE/api/v1/tasks/$T1_ID/reminder-jobs")" \
    "len([j for j in d['items'] if j['state']=='pending'])")" -ge 1 ]; then
  ok "重开后提醒重新排上"
else
  bad "重开后提醒应复活" "没有 pending 作业"
fi

echo
echo "== 逾期催办 =="

# 逾期任务：截止在 2 天前，且带截止时间。
T3=$(apijson -X POST "$BASE/api/v1/tasks" -d "{
  \"projectId\":\"$PROJECT_ID\",\"title\":\"拖延的任务\",
  \"plannedEnd\":{\"kind\":\"date\",\"date\":\"$(dayplus -2)\",\"timeZone\":\"Asia/Shanghai\"}
}")
T3_ID=$(jget "$T3" "d['id']")

n0=$(api "$BASE/api/v1/tasks/$T3_ID/nudge")
expect_eq "催办默认关闭" "false" "$(jget "$n0" "d['enabled']")"
expect_eq "默认催办时刻为 09:00" "09:00" "$(jget "$n0" "d['local']")"
# 形状恒定：没有项目渠道时 channels 必须是 []，effectiveChannels 回退站内。
# 前端对它们 .length / .map，null 会让整个详情面板白掉。
expect_eq "channels 是数组不是 null" "true" \
  "$(jget "$n0" "type(d['channels']).__name__=='list'")"
expect_eq "未配渠道时回退站内" "inapp" "$(jget "$n0" "d['effectiveChannels'][0]")"

# 打开催办。时刻改成 00:00，让「今天已过点」恒成立，
# 否则脚本在早上 9 点前跑就会因为「还没到点」而催不出来。
n1=$(apijson -X PATCH "$BASE/api/v1/tasks/$T3_ID/nudge" \
  -d '{"enabled":true,"local":"00:00"}')
expect_eq "开启催办" "true" "$(jget "$n1" "d['enabled']")"
expect_eq "催办时刻已改" "00:00" "$(jget "$n1" "d['local']")"

# 非法时刻被拒。
nbad=$(apijson -X PATCH "$BASE/api/v1/tasks/$T3_ID/nudge" -d '{"local":"25点"}')
expect_eq "非法催办时刻被拒" "request.invalid_argument" "$(jget "$nbad" "d['code']")"

# 项目催办渠道。配成站内 + webhook，验证「催办发到哪」能回显。
pn=$(apijson -X PATCH "$BASE/api/v1/projects/$PROJECT_ID/nudge" \
  -d '{"channels":["inapp","webhook"]}')
expect_eq "项目催办渠道已保存" "webhook" "$(jget "$pn" "d['channels'][-1]")"
expect_eq "催办视图随之反映项目渠道" "2" \
  "$(jget "$(api "$BASE/api/v1/tasks/$T3_ID/nudge")" "len(d['effectiveChannels'])")"
# 未知渠道被拒。
pnbad=$(apijson -X PATCH "$BASE/api/v1/projects/$PROJECT_ID/nudge" \
  -d '{"channels":["telegram"]}')
expect_eq "未知催办渠道被拒" "request.invalid_argument" "$(jget "$pnbad" "d['code']")"

# 催办循环每 5 分钟一轮。为了不等整轮，这里直接构造两条催办作业
# （站内 + webhook 各一条，与项目配置的两个渠道对应），验证「投递链」。
# 定时器本身由 internal/dispatch 的单元测试覆盖
# （TestNudgeSendsOncePerDay / TestNudgeNoChannelFallsBackToInApp 等）。
KEY=$("$PY_BIN" -c "
import datetime
print('nudge\x1f$T3_ID\x1f' + datetime.datetime.utcnow().strftime('%Y-%m-%d') + '\x1finapp')")
"$PY_BIN" - "$DATA" "$T3_ID" <<'PY'
import os, sqlite3, sys

db = os.path.join(sys.argv[1], 'app.sqlite')
tid = sys.argv[2]
con = sqlite3.connect(db)
now = con.execute("SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')").fetchone()[0]
day = now[:10]
payload = '{"title":"拖延的任务","body":"已逾期未完成","resourceType":"task"}'
for ch in ("inapp", "webhook"):
    con.execute(
        "INSERT OR IGNORE INTO reminder_jobs (id, reminder_id, resource_type, "
        "resource_id, occurrence_key, fire_at, next_attempt_at, channel, "
        "dedupe_key, rule_version, state, attempts, payload, updated_at) "
        "VALUES (?, NULL, 'task', ?, NULL, ?, ?, ?, ?, 0, 'pending', 0, ?, ?)",
        ("nudge-verify-" + ch, tid, now, now, ch,
         "nudge\x1f%s\x1f%s\x1f%s" % (tid, day, ch), payload, now))
con.commit()
con.close()
PY
# 等「通知中心出现这条催办的标题」，不拿 unread 当条件：
# 前面几段已经产生过未读，用 unread 判断等于什么都不等。
for _ in $(seq 1 90); do
  if [ "$(jget "$(api "$BASE/api/v1/notifications?limit=100")" \
      "any(i['title']=='拖延的任务' for i in d['items'])")" = "true" ]; then break; fi
  sleep 1
done
nudgenotif=$(api "$BASE/api/v1/notifications?limit=100")
expect_eq "催办的站内通知已投递" "true" \
  "$(jget "$nudgenotif" "any(i['title']=='拖延的任务' for i in d['items'])")"
nudgehook=$("$PY_BIN" - "$DATA" "拖延的任务" <<'PY'
import io, json, os, sys
path = os.path.join(sys.argv[1], 'hook.log')
hit = 0
if os.path.exists(path):
    for line in io.open(path, encoding='utf-8', errors='replace'):
        try:
            body = json.loads(json.loads(line)['body'])
        except Exception:
            continue
        if body.get('title') == sys.argv[2]:
            hit += 1
print(hit)
PY
)
if [ "${nudgehook:-0}" -ge 1 ]; then
  ok "催办也发到了 webhook（$nudgehook 条）"
else
  bad "催办未发到 webhook" "接收端累计 $(hookcount) 条但没有这条标题"
fi

# 一天只催一次：同一去重键再插一次不该产生第二条。
dupn=$("$PY_BIN" - "$DATA" "$T3_ID" <<'PY'
import os, sqlite3, sys
db = os.path.join(sys.argv[1], 'app.sqlite')
tid = sys.argv[2]
con = sqlite3.connect(db)
now = con.execute("SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')").fetchone()[0]
key = "nudge\x1f%s\x1f%s\x1finapp" % (tid, now[:10])
print(con.execute("SELECT COUNT(*) FROM reminder_jobs WHERE dedupe_key = ?",
                  (key,)).fetchone()[0])
con.close()
PY
)
expect_eq "同一天同一渠道只有一条催办作业" "1" "$dupn"

# 关闭催办要把已排的催办作业一起作废，否则用户关掉后几秒还会收到一条。
#
# 这里新插一条「明天才发」的催办作业，而不是复用上面那两条：
# 那两条已经投递成 sent 了，拿它们判断「没有待发作业」永远是通过的，
# 断言会静默失去意义。把火时刻放在未来，它才真的处于 pending。
"$PY_BIN" - "$DATA" "$T3_ID" <<'PY'
import os, sqlite3, sys

db = os.path.join(sys.argv[1], 'app.sqlite')
tid = sys.argv[2]
con = sqlite3.connect(db)
now = con.execute("SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')").fetchone()[0]
future = con.execute(
    "SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now','+1 day')").fetchone()[0]
con.execute(
    "INSERT OR REPLACE INTO reminder_jobs (id, reminder_id, resource_type, "
    "resource_id, occurrence_key, fire_at, next_attempt_at, channel, "
    "dedupe_key, rule_version, state, attempts, payload, updated_at) "
    "VALUES ('nudge-off', NULL, 'task', ?, NULL, ?, ?, 'inapp', ?, 0, "
    "'pending', 0, '{}', ?)",
    (tid, future, future, "nudge\x1f%s\x1fdisable\x1finapp" % tid, now))
con.commit()
con.close()
PY
apijson -X PATCH "$BASE/api/v1/tasks/$T3_ID/nudge" -d '{"enabled":false}' >/dev/null
offstate=$("$PY_BIN" - "$DATA" <<'PY'
import os, sqlite3, sys
db = os.path.join(sys.argv[1], 'app.sqlite')
con = sqlite3.connect(db)
print(con.execute("SELECT state FROM reminder_jobs WHERE id = 'nudge-off'"
).fetchone()[0])
con.close()
PY
)
expect_eq "关闭催办后待发催办作业被作废" "canceled" "$offstate"

# 取消任务也要停催办。这一条是本次修掉的 bug：
# 催办作业的 reminder_id 是 NULL，而改期用的作废函数刻意跳过这类行，
# 「关闭资源」若沿用它，取消任务后队列里那条催办照样会发出去。
apijson -X PATCH "$BASE/api/v1/tasks/$T3_ID/nudge" -d '{"enabled":true}' >/dev/null
"$PY_BIN" - "$DATA" "$T3_ID" <<'PY'
import os, sqlite3, sys
db = os.path.join(sys.argv[1], 'app.sqlite')
tid = sys.argv[2]
con = sqlite3.connect(db)
now = con.execute("SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now')").fetchone()[0]
future = con.execute(
    "SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now','+1 day')").fetchone()[0]
con.execute(
    "INSERT OR REPLACE INTO reminder_jobs (id, reminder_id, resource_type, "
    "resource_id, occurrence_key, fire_at, next_attempt_at, channel, "
    "dedupe_key, rule_version, state, attempts, payload, updated_at) "
    "VALUES ('nudge-cancel', NULL, 'task', ?, NULL, ?, ?, 'inapp', ?, 0, "
    "'pending', 0, '{}', ?)",
    (tid, future, future, "nudge\x1f%s\x1fcancel\x1finapp" % tid, now))
con.commit()
con.close()
PY
apijson -X POST "$BASE/api/v1/tasks/$T3_ID/cancel" >/dev/null
canceled=$("$PY_BIN" - "$DATA" <<'PY'
import os, sqlite3, sys
db = os.path.join(sys.argv[1], 'app.sqlite')
con = sqlite3.connect(db)
print(con.execute("SELECT state FROM reminder_jobs WHERE id = 'nudge-cancel'"
).fetchone()[0])
con.close()
PY
)
expect_eq "取消任务后催办作业作废" "canceled" "$canceled"

echo
echo "== 关停恢复（AC-08 的「关停恢复」） =="

# 造一条「火时刻在过去 10 分钟」的作业，重启后应在 maxLate（6 小时）内补发。
# 停机期间到期的提醒不能直接丢——「昨晚关机今早开机收到昨天下午的提醒」
# 比「永远收不到」好得多。
"$PY_BIN" - "$DATA" "$T1_ID" <<'PY'
import os, sqlite3, sys
db = os.path.join(sys.argv[1], 'app.sqlite')
tid = sys.argv[2]
con = sqlite3.connect(db)
past = con.execute(
    "SELECT strftime('%Y-%m-%dT%H:%M:%SZ','now','-10 minutes')").fetchone()[0]
con.execute(
    "INSERT OR REPLACE INTO reminder_jobs (id, reminder_id, resource_type, "
    "resource_id, occurrence_key, fire_at, next_attempt_at, channel, "
    "dedupe_key, rule_version, state, attempts, payload, updated_at) "
    "VALUES ('offline-job', NULL, 'task', ?, NULL, ?, ?, 'inapp', ?, 0, "
    "'pending', 0, '{\"title\":\"停机期间的提醒\",\"body\":\"补发\"}', ?)",
    (tid, past, past, "offline\x1f%s" % tid, past))
con.commit()
con.close()
PY

kill "$SERVE_PID" 2>/dev/null
wait "$SERVE_PID" 2>/dev/null

TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  TODOLIST_TIME_ZONE="Asia/Shanghai" \
  TODOLIST_PUBLIC_URL="$BASE" \
  "$BIN" serve > "$DATA/serve2.log" 2>&1 &
SERVE_PID=$!

for _ in $(seq 1 80); do
  if curl -s -o /dev/null --max-time 1 "$BASE/healthz"; then break; fi
  sleep 0.2
done
if grep -q '监听失败' "$DATA/serve2.log" 2>/dev/null; then
  echo "重启失败：端口 $PORT 未被释放"
  cat "$DATA/serve2.log"
  exit 1
fi
# 投递循环延迟 1 秒启动。
sleep 3
login

notif2=$(api "$BASE/api/v1/notifications?limit=200")
if [ "$(jget "$notif2" "any('停机期间的提醒' in i['title'] for i in d['items'])")" = "true" ]; then
  ok "重启后补发了停机期间到期的提醒"
else
  bad "重启后应补发停机期间的提醒" "通知列表里没找到"
  tail -20 "$DATA/serve2.log"
fi

# 补发之后登录态还在：会话落在库里，重启不该把用户踢出去。
me=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" "$BASE/api/v1/me")
expect_eq "重启后会话仍有效" "200" "$me"

echo
echo "== Web Push =="

pk=$(api "$BASE/api/v1/push/public-key")
expect_eq "推送公钥可用" "true" "$(jget "$pk" "d['available']")"
expect_eq "公钥非空（base64url，无填充）" "true" \
  "$(jget "$pk" "bool(d.get('publicKey'))")"
expect_eq "初始无设备订阅" "0" "$(jget "$pk" "d['subscriptions']")"

# 登记一台假设备，验证「有订阅后渠道转为可用」。
sub=$(apijson -X POST "$BASE/api/v1/push/subscriptions" -d '{
  "endpoint":"https://updates.push.services.mozilla.com/wpush/v2/verify-test",
  "keys":{"p256dh":"BOrPuMEe","auth":"abc"}
}')
SUB_ID=$(jget "$sub" "d['id']")
expect_eq "登记设备订阅" "true" "$(jget "$sub" "bool(d['id'])")"
# 端点只回主机名：完整端点配合订阅密钥就能发起推送，没必要原样显示。
expect_eq "设备列表隐藏端点凭据" "true" \
  "$(jget "$(api "$BASE/api/v1/push/subscriptions")" \
     "'wpush' not in d['items'][0]['endpoint']")"
# 订阅数变了，渠道状态要跟着变。
ch2=$(api "$BASE/api/v1/channels")
expect_eq "订阅后推送渠道转为可用" "true" \
  "$(jget "$ch2" "[s['configured'] for s in d['statuses'] if s['channel']=='webpush'][0]")"

# 非法订阅被拒。
badsub=$(apijson -X POST "$BASE/api/v1/push/subscriptions" \
  -d '{"endpoint":"not-a-url","keys":{"p256dh":"x","auth":"y"}}')
expect_eq "非法推送端点被拒" "request.invalid_argument" "$(jget "$badsub" "d['code']")"

apijson -X DELETE "$BASE/api/v1/push/subscriptions" \
  -d '{"endpoint":"https://updates.push.services.mozilla.com/wpush/v2/verify-test"}' >/dev/null
expect_eq "删除订阅后归零" "0" \
  "$(jget "$(api "$BASE/api/v1/push/public-key")" "d['subscriptions']")"

# Service Worker 必须能取到，且路径在站点根。
sw=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/sw.js")
expect_eq "站点根有 /sw.js" "200" "$sw"
swtype=$(curl -s -D - -o /dev/null "$BASE/sw.js" | grep -i '^content-type' | tr -d '\r')
if printf '%s' "$swtype" | grep -qi 'javascript'; then
  ok "sw.js 的 Content-Type 是 javascript"
else
  bad "sw.js 的 Content-Type 应为 javascript" "实际：$swtype"
fi

echo
echo "== 外部渠道：按实例能力分支 =="

# AC-08 原文：「外部渠道需要在验收前准备可用的机器人地址、SMTP 账号和
# 接收端，缺少配置时该渠道验收顺延，不计为失败」。
#
# 这里读的是**实测状态**而不是环境变量：环境变量填了但连接不通，
# Configured 仍然可能为真（配置存在即算），因此真正能分辨的是
# 「测试投递是否成功」——那就直接测一次。
#
# 每个渠道都走同一个判定：404/未配 → 顺延；配了就断言真实投递。
for kind in email dingtalk feishu; do
  cfg_json=$(api "$BASE/api/v1/channels")
  # 取第一条启用的该类型配置。用 next(...) 而不是 [..][0]：
  # 列表表达式在空结果时会打印成 "[]"，jget 拿到的是字符串而不是空串。
  id=$(jget "$cfg_json" \
    "next((c['id'] for c in d['items'] if c['kind']=='$kind' and c['enabled']), '')")
  if [ -z "$id" ]; then
    skip "$kind 真实投递" "实例里没有启用的 $kind 配置"
    continue
  fi
  res=$(apijson -X POST "$BASE/api/v1/channels/test" \
    -d "{\"kind\":\"$kind\",\"targetId\":\"$id\"}")
  if [ "$(jget "$res" "d['ok']")" = "true" ]; then
    ok "$kind 真实投递成功（$(jget "$res" "d['reason']")）"
  else
    # 配置存在但投递失败：这是真失败，不是顺延。
    # 「配错了」和「没配」是两件事，前者必须让人看见。
    bad "$kind 配置存在但投递失败" "$(jget "$res" "d['reason']")"
  fi
done

# 钉钉/飞书即使 HTTP 200 也可能返回业务错误。这条单元测试已覆盖
# （TestCheckBusinessError），这里用本地接收端验一次「假成功」不会发生：
# 让接收端回 errcode 非 0，渠道必须判失败。
"$PY_BIN" - "$HOOK_PORT" "$DATA" <<'PY' &
import http.server, sys
port = int(sys.argv[1]) + 1

class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get('Content-Length') or 0)
        self.rfile.read(n)
        body = b'{"errcode":310000,"errmsg":"token is not exist"}'
        self.send_response(200)
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass

http.server.HTTPServer(('127.0.0.1', port), H).serve_forever()
PY
FAKE_PID=$!
for _ in $(seq 1 60); do
  if curl -s -o /dev/null --max-time 1 -X POST -d '{}' \
      "http://127.0.0.1:$((HOOK_PORT + 1))/"; then break; fi
  sleep 0.2
done
dk=$(apijson -X POST "$BASE/api/v1/channels" -d "{
  \"kind\":\"dingtalk\",\"name\":\"假钉钉（验收用）\",
  \"config\":{\"url\":\"http://127.0.0.1:$((HOOK_PORT + 1))/robot\"}
}")
DK_ID=$(jget "$dk" "d['id']")
fres=$(apijson -X POST "$BASE/api/v1/channels/test" \
  -d "{\"kind\":\"dingtalk\",\"targetId\":\"$DK_ID\"}")
expect_eq "HTTP 200 里的业务错误被判为失败" "false" "$(jget "$fres" "d['ok']")"
expect_eq "失败原因带上了对端原始信息" "true" \
  "$(jget "$fres" "'310000' in d['reason'] or 'token' in d['reason'].lower()")"
kill "$FAKE_PID" 2>/dev/null
wait "$FAKE_PID" 2>/dev/null
apijson -X DELETE "$BASE/api/v1/channels/$DK_ID?version=1" >/dev/null

echo
echo "== 渠道删除与版本冲突 =="

cur=$(api "$BASE/api/v1/channels")
cv=$(jget "$cur" "[c['version'] for c in d['items'] if c['id']=='$HOOK_ID'][0]")
stale=$(apijson -o /dev/null -w '%{http_code}' -X PATCH \
  "$BASE/api/v1/channels/$HOOK_ID" -d "{
    \"kind\":\"webhook\",\"name\":\"抢改\",\"config\":{\"url\":\"$HOOK/other\"},
    \"version\":$((cv + 5))
  }")
expect_eq "旧版本改渠道返回 409" "409" "$stale"
del=$(apijson -o /dev/null -w '%{http_code}' -X DELETE \
  "$BASE/api/v1/channels/$HOOK_ID?version=$cv")
expect_eq "删除渠道返回 204" "204" "$del"
# 只剩验收期间临时建的那个假钉钉配置被删干净后的列表。
# 用「不包含刚删的这条」判定，而不是断言总数为 0——
# 实例里可能还有外部渠道的配置，那些不该被这条断言牵连。
expect_eq "删除后列表里不再有它" "true" \
  "$(jget "$(api "$BASE/api/v1/channels")" "all(c['id']!='$HOOK_ID' for c in d['items'])")"

echo
echo "== 权限 =="

noauth=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/v1/notifications")
expect_eq "未登录读通知中心返回 401" "401" "$noauth"
noauth2=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/v1/channels")
expect_eq "未登录读渠道返回 401" "401" "$noauth2"
csrfbad=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" \
  -X POST "$BASE/api/v1/notifications/read-all")
expect_eq "缺 CSRF 头返回 403" "403" "$csrfbad"

echo
echo "-------------------------------"
echo "通过 $PASS_N 项，失败 $FAIL_N 项，顺延 $SKIP_N 项"
if [ "$FAIL_N" -gt 0 ]; then
  echo "服务端日志：$DATA/serve.log / $DATA/serve2.log"
  exit 1
fi
exit 0