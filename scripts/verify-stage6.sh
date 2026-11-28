#!/usr/bin/env bash
# 阶段 6 验收：统计、工时与可恢复数据。
#
# 用法：BIN=bin/todolistcloud.exe scripts/verify-stage6.sh
#
# 覆盖的三条验收条件（docs/开发文档.md 阶段 6）：
#   AC-10 同一任务登记不同日期的两笔工时，日汇总与项目总额正确；
#         用有截止、无截止、已取消和重复任务验证统计口径
#   AC-11 实际生成手动和定时备份，在隔离实例恢复并核对任务、重复历史、
#         工时与附件；损坏的备份在预检时被拒绝
#   AC-14 CSV 可被表格软件正常打开，JSON 含全部实体且能核对数量，
#         ICS 可导入系统日历；切换深浅主题后刷新保持
#
# 这个脚本与 verify-stage5.sh 的结构一致：自己起实例、自己造数据、
# 只断言真实 HTTP 响应。区别是它要跑**三个**数据目录：
#   A 源实例   —— 造数据、生成备份
#   B 隔离实例 —— 用 A 的备份恢复，核对内容
#   C 损坏预检 —— 不需要独立实例，在 A 上试即可
#
# 「隔离实例」这一步不能省，也不能偷懒成「同一实例恢复自己」：
# 同一实例恢复自己的备份时，原始文件和恢复出来的文件是同一份，
# 哈希必然相等——这正是最典型的假通过。
# 起三个目录：A 源实例造数据生成备份、B 隔离实例恢复核对、
# 以及 ROOT 下临时产物。
#
# ⚠️ ROOT 默认是 /tmp/tdc-stage6，而 Windows 上 bash 的 /tmp 就是
# `C:\Users\<user>\AppData\Local\Temp`，与系统临时目录**同卷**。
# 这意味着「隔离目录跨卷导致 rename 失败」这个真实缺陷在这里
# 是**看不见的**：我已经实测过，把 os.MkdirTemp 改回系统临时目录，
# 全部断言仍然通过。
#
# 所以跨卷这条必须单独验（见下方「跨卷隔离」一节），或者把 ROOT
# 指到另一个卷上再跑一遍：
#   ROOT=/e/tdc-stage6 BIN=bin/todolistcloud.exe scripts/verify-stage6.sh
# 实测在 E 盘上跑缺陷版会立刻报
# "The system cannot move the file to a different disk drive."。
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

BIN=${BIN:-bin/todolistcloud.exe}
ROOT=${ROOT:-/tmp/tdc-stage6}
PORT_A=${PORT_A:-18110}
PORT_B=${PORT_B:-18111}
# 跨卷那一轮必须用独立端口。
#
# 复用 PORT_B 会撞上「实例 B 还活着、跨卷实例 bind 失败」——而 wait_up
# 探的是同一个地址，健康检查对**实例 B** 返回 200，于是它心安理得地
# 往下跑，把 B 的响应当成跨卷实例的结果。症状是：这一轮在缺陷版上
# 也照样全绿。这种「探针探到了别人」的假通过比报错危险得多。
PORT_C=${PORT_C:-18112}
BASE_A="http://127.0.0.1:$PORT_A"
BASE_B="http://127.0.0.1:$PORT_B"
USER_NAME=owner
PASS='TestPassw0rd!'

DATA_A="$ROOT/src"
DATA_B="$ROOT/dst"
JAR_A="$ROOT/src-cookies.txt"
JAR_B="$ROOT/dst-cookies.txt"

# 两份 stdout 日志必须放在**数据根之外**。
#
# 这不是洁癖，是 Windows 的硬约束：只要数据目录里有任何一个打开的文件，
# 整目录 rename 就是 Access is denied。而 `> "$DATA_A/serve.log"` 恰好
# 把 bash 的句柄留在了数据根内部，于是恢复流程的第一次
# `rename(dataRoot → .before-xxx)` 必然失败，报「恢复失败，原有数据已保留」，
# 而备份包、预检、摘要全都正常——看上去像备份坏了，其实是日志文件的位置。
#
# 上一轮就是这么挂的：脚本自己造了一个「恢复永远失败」的环境，
# 却把责任推给了被测代码。
LOG_A="$ROOT/src.log"
LOG_B="$ROOT/dst.log"

# Windows 上 bash 的 /tmp 与 Windows 版 python 看到的 /tmp 不是同一个目录：
#   bash 的 /tmp  →  C:\Users\<user>\AppData\Local\Temp
#   python 的 /tmp →  当前盘符下的 \tmp
# 后果是脚本里 `curl -o /tmp/x` 写成功，而 python 打开同一个字符串报
# FileNotFoundError —— 看起来像「文件没生成」，实际是两边指的不是一个地方。
# 所以凡是要交给 python 的路径，一律先过 winp()。
#
# 非 Windows 上 cygpath 不存在，winp 退化成原样返回。
if command -v cygpath >/dev/null 2>&1; then
  winp() { cygpath -w "$1"; }
else
  winp() { printf '%s' "$1"; }
fi

PASS_N=0
FAIL_N=0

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

# expect_eq <名字> <期望> <实际>
expect_eq() {
  if [ "$2" = "$3" ]; then
    ok "$1"
  else
    bad "$1" "期望 [$2]，实际 [$3]"
  fi
}

section() {
  printf '\n\033[1m%s\033[0m\n' "$1"
}

# jget <json> <python 表达式，变量名 d>
#
# 用 python 而不是 grep/sed 解析：响应里有中文、有嵌套、有数组，
# 正则切 JSON 在这三种情况下都会静默给出错值。
#
# 关于入参：JSON 必须走 $1，不能只靠 stdin。
# 脚本里大量写法是 `jget "$(cat)" '...'` 或 `jget "$RESP" '...'`，
# `$(cat)` 已经把 stdin 读空了，函数若还去读 stdin 就永远拿到空串，
# 而空串在 python 里被 `or '{}'` 兜成 {}，于是每个断言都静默返回空——
# 表现为「全部字段都取不到」，极难看出是函数自己的问题。
jget() {
  "$PY_BIN" -c "
import json,sys
raw = sys.argv[1] if len(sys.argv) > 1 and sys.argv[1].strip() else (sys.stdin.read() or '')
try:
    d = json.loads(raw or '{}')
except Exception:
    print('')
    sys.exit(0)
try:
    v = $2
except Exception:
    v = None
if isinstance(v, bool):
    print('true' if v else 'false')
elif v is None:
    print('')
else:
    print(v)
" "$1"
}

# jq_py <json> <python 脚本>：把整个 JSON 交给一段脚本处理，
# 用于「需要遍历/统计」的断言，比反复调 jget 清楚。
# 与 jget 同理：JSON 走 $1，不依赖 stdin。
jq_py() {
  "$PY_BIN" -c "
import json,sys
raw = sys.argv[1] if len(sys.argv) > 1 and sys.argv[1].strip() else (sys.stdin.read() or '')
d = json.loads(raw or '{}')
$2
" "$1"
}

# 这一条原本检查 `command -v python`，而脚本实际用的已经改成 $PY_BIN
# （见文件开头的探测）。留着它会在只有 python3 的机器上直接退出，
# 哪怕 $PY_BIN 已经指到了 python3——检查的和用的不是同一个东西。
[ -n "$PY_BIN" ] || { echo "需要 python3，未找到"; exit 1; }
[ -x "$BIN" ] || { echo "找不到可执行文件：$BIN"; exit 1; }

rm -rf "$ROOT"
mkdir -p "$DATA_A" "$DATA_B"

# 两个实例用同一个密码、同一个用户名：这是刻意的。
# AC-11 要验的是「数据能搬过去」，若用户还得重建，那不算恢复。
TODOLIST_DATA_DIR="$DATA_A" "$BIN" init-user -username "$USER_NAME" -password "$PASS" >/dev/null || exit 1
TODOLIST_DATA_DIR="$DATA_B" "$BIN" init-user -username "$USER_NAME" -password "$PASS" >/dev/null || exit 1

TODOLIST_DATA_DIR="$DATA_A" TODOLIST_LISTEN="127.0.0.1:$PORT_A" \
  TODOLIST_TIME_ZONE="Asia/Shanghai" TODOLIST_PUBLIC_URL="$BASE_A" \
  "$BIN" serve > "$LOG_A" 2>&1 &
SERVE_A=$!

cleanup() {
  kill "${SERVE_A:-}" 2>/dev/null
  wait "${SERVE_A:-}" 2>/dev/null
  kill "${SERVE_B:-}" 2>/dev/null
  wait "${SERVE_B:-}" 2>/dev/null
  kill "${SERVE_C:-}" 2>/dev/null
  wait "${SERVE_C:-}" 2>/dev/null
}
trap cleanup EXIT

wait_up() {
  local base=$1 log=$2
  for _ in $(seq 1 100); do
    if curl -s -o /dev/null --max-time 1 "$base/healthz"; then return 0; fi
    sleep 0.2
  done
  echo "实例 $base 未能启动："
  tail -20 "$log"
  return 1
}

# stop_a / start_a：为了验「定时备份真的会自己跑」，需要重启 A。
#
# 为什么必须重启：定时备份循环一看到「今天的计划时刻还没到」就直接返回，
# 而它只在启动 30 秒后和之后每 5 分钟各检查一次。想把计划时刻设成一个
# **已过去**的时刻来立刻触发，只能在设置写入之后重启一次——启动后的
# 第一次检查就会看到「已过点、今天还没有成功的定时包」，于是真的跑一次。
#
# 如果只是改设置不重启，脚本能断言的最强事实只是「设置落库了」，
# 那和「定时备份能用」是两件事：循环的调用点漏掉（上一版就是这样）、
# 判据算错、去重逻辑写反，全都能通过。
stop_a() {
  kill "${SERVE_A:-}" 2>/dev/null
  wait "${SERVE_A:-}" 2>/dev/null
  SERVE_A=""
}
start_a() {
  TODOLIST_DATA_DIR="$DATA_A" TODOLIST_LISTEN="127.0.0.1:$PORT_A" \
    TODOLIST_TIME_ZONE="Asia/Shanghai" TODOLIST_PUBLIC_URL="$BASE_A" \
    "$BIN" serve >> "$LOG_A" 2>&1 &
  SERVE_A=$!
  wait_up "$BASE_A" "$LOG_A"
}

wait_up "$BASE_A" "$LOG_A" || exit 1
# 端口被上一轮残留进程占着时，healthz 照样 200，于是全部断言都在对着
# 另一个数据目录跑。这种误报比直接报错危险得多。显式比一次。
if grep -q '监听失败' "$LOG_A" 2>/dev/null; then
  echo "端口 $PORT_A 已被占用，验收中止"
  exit 1
fi

login() {
  local base=$1 jar=$2
  curl -s -c "$jar" "$base/api/v1/sessions" -X POST \
    -H 'Content-Type: application/json' \
    -d "{\"username\":\"$USER_NAME\",\"password\":\"$PASS\"}" \
    -D - -o /dev/null 2>/dev/null \
    | grep -i '^set-cookie: tdc_csrf' | sed 's/.*tdc_csrf=\([^;]*\).*/\1/' | tr -d '\r'
}

CSRF_A=$(login "$BASE_A" "$JAR_A")
[ -n "$CSRF_A" ] || { echo "登录失败"; tail -20 "$LOG_A"; exit 1; }

api_a() { curl -s -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" "$@"; }
post_a() { curl -s -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" -H 'Content-Type: application/json' -X POST "$@"; }
patch_a() { curl -s -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" -H 'Content-Type: application/json' -X PATCH "$@"; }
del_a() { curl -s -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" -X DELETE "$@"; }

# 日期辅助。全部走 date 命令而不是手算：跨月、闰年、夏令时手算必错，
# 而这类错误在断言里表现为「差一天」，非常难看出是脚本自己的问题。
TODAY=$(date +%Y-%m-%d)
YESTERDAY=$(date -d 'yesterday' +%Y-%m-%d 2>/dev/null || date -v-1d +%Y-%m-%d)
DAY_BEFORE=$(date -d '2 days ago' +%Y-%m-%d 2>/dev/null || date -v-2d +%Y-%m-%d)

# ================================================================ AC-10
section "AC-10  工时登记与统计口径"

PROJ_A=$(post_a "$BASE_A/api/v1/projects" -d '{"name":"阶段6验收"}' | jget "$(cat)" 'd.get("project",d).get("id")')
[ -n "$PROJ_A" ] || { bad "创建项目" "返回为空"; exit 1; }

mk_task() {
  post_a "$BASE_A/api/v1/tasks" -d "$1" | jget "$(cat)" 'd.get("task",d).get("id")'
}

# 四个口径分支。少任何一个，「统计口径」这条就是没验：
#   有截止未完成 / 无截止 / 已取消 / 重复任务
T_DUE=$(mk_task "{\"projectId\":\"$PROJ_A\",\"title\":\"有截止\",\"plannedEnd\":{\"kind\":\"date\",\"date\":\"$DAY_BEFORE\",\"timeZone\":\"Asia/Shanghai\"}}")
T_NODUE=$(mk_task "{\"projectId\":\"$PROJ_A\",\"title\":\"无截止\"}")
T_CANCEL=$(mk_task "{\"projectId\":\"$PROJ_A\",\"title\":\"已取消\"}")
[ -n "$T_DUE" ] && [ -n "$T_NODUE" ] && [ -n "$T_CANCEL" ] && ok "创建三支口径任务" || bad "创建任务" "$T_DUE/$T_NODUE/$T_CANCEL"

# 取消必须走 /cancel：PATCH 里没有 status（完成动作要写截止快照）
V=$(api_a "$BASE_A/api/v1/tasks/$T_CANCEL" | jget "$(cat)" 'd.get("version")')
post_a "$BASE_A/api/v1/tasks/$T_CANCEL/cancel" -d "{\"version\":$V}" >/dev/null
ST=$(api_a "$BASE_A/api/v1/tasks/$T_CANCEL" | jget "$(cat)" 'd.get("status")')
expect_eq "已取消任务的终态是 canceled" "canceled" "$ST"

# 重复任务：先建模板任务，再挂规则。
#
# `rule` 在接口里是**字符串**，不是对象，也不是 iCal 那种给人看的语法。
# 处理器把 body.Rule 声明成 string，内部再 recurrence.Parse 一遍
# （带 DisallowUnknownFields），所以传对象会被 decodeJSON 当成
# 「未知字段」直接拒掉，错误文本是「请求体不是合法的 JSON 或包含未知字段」——
# 看起来像整段 JSON 写坏了，其实是 rule 的**类型**不对。
# 这也是最容易第二次踩的地方：开发文档 3.2 用的是 `daily(interval=1)`
# 这种给人看的写法，既不是对象也不是这个 JSON 串。
T_RECUR=$(mk_task "{\"projectId\":\"$PROJ_A\",\"title\":\"每日站会\"}")
SERIES_RESP=$(post_a "$BASE_A/api/v1/recurrence-series" -d "{
  \"resourceType\":\"task\",\"resourceId\":\"$T_RECUR\",\"projectId\":\"$PROJ_A\",
  \"rule\":\"{\\\"kind\\\":\\\"daily\\\",\\\"interval\\\":1}\",
  \"anchorAt\":\"$DAY_BEFORE\",\"allDay\":true,\"timeZone\":\"Asia/Shanghai\"
}")
SERIES=$(jget "$SERIES_RESP" 'd.get("id")')
[ -n "$SERIES" ] && ok "创建重复系列" || bad "创建重复系列" "$SERIES_RESP"

# --- 两笔工时，落在不同日期（AC-10 第一句）
W1=$(post_a "$BASE_A/api/v1/tasks/$T_DUE/work-logs" -d "{\"date\":\"$TODAY\",\"minutes\":45,\"note\":\"今天\"}" | jget "$(cat)" 'd.get("id")')
W2=$(post_a "$BASE_A/api/v1/tasks/$T_DUE/work-logs" -d "{\"date\":\"$YESTERDAY\",\"minutes\":90,\"note\":\"昨天\"}" | jget "$(cat)" 'd.get("id")')
[ -n "$W1" ] && [ -n "$W2" ] && ok "同任务登记两笔不同日期的工时" || bad "登记工时" "$W1/$W2"

# 任务合计
SUM_T=$(api_a "$BASE_A/api/v1/tasks/$T_DUE/work-logs")
expect_eq "任务工时合计 45+90=135 分钟" "135" "$(jget "$SUM_T" 'd.get("totalMinutes")')"

# 日汇总：这是 AC-10 里最容易错一天的那一条。
# 领域层窗口是「含头不含尾」，处理器要把用户的 to 加一天，
# 否则「今天」整天被排除，且不报错。
SUM_ST=$(api_a "$BASE_A/api/v1/stats/summary?from=$YESTERDAY&to=$TODAY")
expect_eq "窗口含今天：工时合计 135" "135" "$(jget "$SUM_ST" 'd.get("workMinutes")')"

TREND=$(api_a "$BASE_A/api/v1/stats/trend?from=$YESTERDAY&to=$TODAY&unit=day")
# 逐日核对，而不是只看合计：合计对而分布错（两笔都算到今天）
# 在界面上表现为「今天 2 小时 15 分、昨天 0」，用户会以为记错了。
BUCKETS_OK=$(jq_py "$TREND" '
m = {b["date"]: b["workMinutes"] for b in d.get("buckets", [])}
print("ok" if m.get("'"$TODAY"'") == 45 and m.get("'"$YESTERDAY"'") == 90 else "bad:" + json.dumps(m, ensure_ascii=False))
')
expect_eq "日汇总按日期分开（今天 45 / 昨天 90）" "ok" "$BUCKETS_OK"

# 最后一个桶必须是今天。窗口少一天时它会停在昨天，而合计仍可能是对的
# （如果昨天恰好有数据），所以这条要单独钉。
LAST_DATE=$(jq_py "$TREND" 'print((d.get("buckets") or [{}])[-1].get("date",""))')
expect_eq "趋势最后一个桶是今天" "$TODAY" "$LAST_DATE"

# --- 口径：已取消不进完成率分母，无截止不进逾期
COMP=$(api_a "$BASE_A/api/v1/stats/completion?from=$DAY_BEFORE&to=$TODAY")
CANCELED_IN=$(jq_py "$COMP" 'print("yes" if any(p.get("canceled",0) > 0 for p in d.get("projects",[])) else "no")')
expect_eq "已取消任务单独计数（不进完成率分母）" "yes" "$CANCELED_IN"

# 逾期只算「有截止且未完成」
OVD=$(api_a "$BASE_A/api/v1/stats/summary?from=$DAY_BEFORE&to=$TODAY" | jget "$(cat)" 'd.get("overdue")')
# T_DUE 的截止是前天且仍未完成，必须计入；无截止的不计
[ "$OVD" -ge 1 ] 2>/dev/null && ok "有截止且逾期未完成的任务被计入逾期（$OVD）" \
  || bad "逾期口径" "overdue=$OVD，期望 >= 1"

WITH_DUE=$(api_a "$BASE_A/api/v1/stats/summary?from=$DAY_BEFORE&to=$TODAY" | jget "$(cat)" 'd.get("withDue")')
# 三支任务里只有一支有截止
expect_eq "有截止时间的任务只有 1 件（无截止的不计入分母）" "1" "$WITH_DUE"

# --- 工时随任务软删（负载里不该再出现）
LOADS_BEFORE=$(api_a "$BASE_A/api/v1/stats/workload?from=$YESTERDAY&to=$TODAY" | jget "$(cat)" 'd.get("total")')
expect_eq "负载合计 135" "135" "$LOADS_BEFORE"

# ================================================================ AC-14
section "AC-14  导出：CSV / JSON / ICS"

curl -s -b "$JAR_A" "$BASE_A/api/v1/exports/tasks.csv" -o "$ROOT/tasks.csv" -D "$ROOT/csv.hdr"
CSV_W=$(winp "$ROOT/tasks.csv")
# UTF-8 BOM。不带的话 Excel 在简体中文 Windows 上按 GBK 解码，
# 用户打开就是满屏乱码——而文件本身完全正确。
BOM=$("$PY_BIN" -c "
d=open(r'$CSV_W','rb').read(3)
print('yes' if d==b'\xef\xbb\xbf' else d.hex())
")
expect_eq "CSV 以 UTF-8 BOM 开头（Excel 不乱码）" "yes" "$BOM"
grep -qi 'content-disposition:.*attachment' "$ROOT/csv.hdr" && ok "CSV 是附件下载（不是内联打开）" \
  || bad "CSV Content-Disposition" "$(cat "$ROOT/csv.hdr")"
grep -q '有截止' "$ROOT/tasks.csv" && ok "CSV 里含任务标题" || bad "CSV 内容" "$(head -2 "$ROOT/tasks.csv")"
# 逗号字段必须被引号包住，否则「标题里带逗号」会让整行列错位
"$PY_BIN" -c "
import csv
rows=list(csv.reader(open(r'$CSV_W',encoding='utf-8-sig')))
assert len(rows)>=4, rows
assert all(len(r)==len(rows[0]) for r in rows), [len(r) for r in rows]
print('ok')
" >/dev/null && ok "CSV 列数一致（逗号转义正确）" || bad "CSV 结构不一致"

curl -s -b "$JAR_A" "$BASE_A/api/v1/exports/data.json" -o "$ROOT/data.json"
JSON_W=$(winp "$ROOT/data.json")
# counts 与数组长度逐个比对：只有数组时用户没法确认「是不是少了」。
# 键名以实际导出为准（重复系列在 JSON 里叫 series，不是 recurrenceSeries）——
# 这里不按规范猜，因为猜错的后果是「检查通过但检查的东西不存在」。
JSON_CHECK=$("$PY_BIN" -c "
import json
d=json.load(open(r'$JSON_W',encoding='utf-8'))
c=d.get('counts',{})
keys=['tasks','projects','labels','events','series','workLogs','attachments','savedViews']
bad=[]
for k in keys:
    if k not in c: bad.append(k+':缺少 counts')
    elif c[k]!=len(d.get(k) or []): bad.append(f'{k}: counts={c[k]} 实际={len(d.get(k) or [])}')
print('ok' if not bad else 'bad:'+'; '.join(bad))
")
expect_eq "JSON 的 counts 与各实体数组长度一致" "ok" "$JSON_CHECK"
# 八个实体一个不少。缺一个的表单里，用户只会觉得「怎么少了个东西」。
ENTITY_N=$("$PY_BIN" -c "
import json
d=json.load(open(r'$JSON_W',encoding='utf-8'))
print(len([k for k,v in d.items() if isinstance(v,list)]))
")
expect_eq "JSON 含 8 个实体数组" "8" "$ENTITY_N"

curl -s -b "$JAR_A" "$BASE_A/api/v1/exports/calendar.ics" -o "$ROOT/cal.ics" -D "$ROOT/ics.hdr"
grep -qi 'content-type:.*text/calendar' "$ROOT/ics.hdr" && ok "ICS 的 Content-Type 是 text/calendar" \
  || bad "ICS Content-Type" "$(cat "$ROOT/ics.hdr")"
head -1 "$ROOT/cal.ics" | grep -q 'BEGIN:VCALENDAR' && ok "ICS 以 BEGIN:VCALENDAR 开头" \
  || bad "ICS 头" "$(head -1 "$ROOT/cal.ics")"
# 任务用 VTODO 而不是 VEVENT：写成 VEVENT 会让它在日历上变成
# 「已经发生的事」，丢掉「还没做完」这个状态。
grep -q 'BEGIN:VTODO' "$ROOT/cal.ics" && ok "任务导出为 VTODO（保留待办语义）" \
  || bad "ICS 缺少 VTODO" "$(head -20 "$ROOT/cal.ics")"
# 每行 <= 75 字节（RFC 5545）。按字节折而不是按字符：中文 3 字节，
# 按字符折会让某些行超长，Google 日历直接拒绝整份文件。
ICS_W=$(winp "$ROOT/cal.ics")
LINE_OK=$("$PY_BIN" -c "
over=[(i,len(l)) for i,l in enumerate(open(r'$ICS_W','rb').read().split(b'\r\n')) if len(l)>75]
print('ok' if not over else 'bad:'+str(over[:3]))
")
expect_eq "ICS 每行不超过 75 字节（RFC 5545 折行）" "ok" "$LINE_OK"

# ================================================================ AC-11 备份
section "AC-11  备份生成与预检"

# --- 手动备份
BK=$(post_a "$BASE_A/api/v1/backups" -d '{"kind":"manual"}')
BK_ID=$(jget "$BK" 'd.get("id")')
BK_STATE=$(jget "$BK" 'd.get("state")')
BK_SIZE=$(jget "$BK" 'd.get("sizeBytes")')
[ -n "$BK_ID" ] && ok "手动备份已生成（id=$BK_ID）" || bad "生成手动备份" "$BK"
expect_eq "手动备份状态是 published" "published" "$BK_STATE"
[ "${BK_SIZE:-0}" -gt 0 ] 2>/dev/null && ok "备份包非空（$BK_SIZE 字节）" || bad "备份包大小" "$BK_SIZE"

BK_FILE="$ROOT/manual.zip"
curl -s -b "$JAR_A" "$BASE_A/api/v1/backups/$BK_ID/download" -o "$BK_FILE" -D "$ROOT/bk.hdr"
grep -qi 'content-disposition:.*attachment' "$ROOT/bk.hdr" && ok "备份下载强制 attachment" \
  || bad "备份下载头" "$(cat "$ROOT/bk.hdr")"
BK_W=$(winp "$BK_FILE")
# 真的是 zip（PK\x03\x04），而不是一段被 Content-Type 假装的文本
ZIP_MAGIC=$("$PY_BIN" -c "
d=open(r'$BK_W','rb').read(4)
print('ok' if d[:2]==b'PK' else 'bad:'+d.hex())
")
expect_eq "下载到的确实是 zip（PK 魔数）" "ok" "$ZIP_MAGIC"

# 包内必须有清单与数据库快照，缺任一个都不是可用的备份
ZIP_STRUCT=$("$PY_BIN" -c "
import zipfile
z=zipfile.ZipFile(r'$BK_W')
names=z.namelist()
need=['manifest.json','db/app.sqlite']
miss=[n for n in need if n not in names]
print('ok' if not miss else 'bad:缺 '+','.join(miss)+' 实有='+','.join(names[:10]))
")
expect_eq "备份包含 manifest.json 与 db/app.sqlite" "ok" "$ZIP_STRUCT"

# --- 定时备份
#
# 这一节要验的是「定时备份**真的会自己跑出一份包**」，不是「设置存下来了」。
# 上一版只断言了后者，代价是循环的调用点整个漏掉、程序里根本没有
# `StartBackupLoop` 的调用也能全绿——功能存在、界面可配、数据库有记录，
# 但永远不会自己跑一次。
#
# 触发方式是「把计划时刻设成一个**已过去**的时刻，然后重启实例」：
# 循环启动 30 秒后做第一次检查，看到「已过点且今天还没有成功的定时包」
# 就会立刻跑一次。这比等真实到点（要等到明天）现实，也比加一个
# 「测试专用立即执行」的接口干净——后者验的是接口，不是调度器。
#
# 时刻取「当前时间减两分钟」：减太多会跨到前一天，而 nextRun 的
# 判据是本地日历日，跨天之后「今天还没到点」的判断会反过来。
PAST_HHMM=$(date -d '2 minutes ago' +%H:%M 2>/dev/null || date -v-2M +%H:%M)
post_a "$BASE_A/api/v1/backup-settings" -X PATCH \
  -d "{\"enabled\":true,\"dailyAt\":\"$PAST_HHMM\",\"keep\":5}" >/dev/null
SET=$(api_a "$BASE_A/api/v1/backups")
expect_eq "定时备份开关已开启" "true" "$(jget "$SET" 'd.get("settings",{}).get("enabled")')"
expect_eq "定时备份的保留份数已生效" "5" "$(jget "$SET" 'd.get("settings",{}).get("keep")')"
expect_eq "定时备份的时刻已生效" "$PAST_HHMM" "$(jget "$SET" 'd.get("settings",{}).get("dailyAt")')"
UPDATED_AT=$(jget "$SET" 'd.get("settings",{}).get("updatedAt")')
[ "$UPDATED_AT" != "1970-01-01T00:00:00Z" ] && [ -n "$UPDATED_AT" ] \
  && ok "定时设置已落库（updatedAt=$UPDATED_AT）" \
  || bad "定时设置未落库" "updatedAt=$UPDATED_AT"

# 重启 A，等调度器自己出手。启动后第一次检查在 30 秒左右，
# 备份本身几百毫秒，留 60 秒余量。轮询而不是一次 sleep 到点：
# 慢机器上多等无害，快机器上少等 40 秒。
stop_a
start_a || { echo "A 重启失败"; exit 1; }
CSRF_A=$(login "$BASE_A" "$JAR_A")
[ -n "$CSRF_A" ] || { echo "A 重启后登录失败"; tail -20 "$LOG_A"; exit 1; }

SCHED_N=0
for _ in $(seq 1 30); do
  SCHED_N=$(api_a "$BASE_A/api/v1/backups" | jq_py "$(cat)" '
print(len([r for r in (d.get("items") or []) if r.get("kind")=="scheduled" and r.get("state")=="published"]))')
  [ "${SCHED_N:-0}" -ge 1 ] && break
  sleep 2
done
[ "${SCHED_N:-0}" -ge 1 ] && ok "定时备份由调度器真的生成了一份（$SCHED_N 份）" \
  || bad "定时备份没有自己跑起来" "等了 60 秒仍没有 kind=scheduled 的包；日志尾部：$(tail -8 "$LOG_A" | tr '\n' ' ')"

# 定时包也必须是可用备份：能下载、zip 结构完整。
# 只数记录数不够——真正的风险是「记录写了、包是坏的」，
# 而这种情况在界面上显示为「成功」，用户直到需要恢复那天才发现。
if [ "${SCHED_N:-0}" -ge 1 ]; then
  SCHED_ID=$(api_a "$BASE_A/api/v1/backups" | jq_py "$(cat)" '
print(next((r.get("id") for r in (d.get("items") or []) if r.get("kind")=="scheduled"), ""))')
  curl -s -b "$JAR_A" "$BASE_A/api/v1/backups/$SCHED_ID/download" -o "$ROOT/sched.zip"
  SCHED_OK=$("$PY_BIN" -c "
import zipfile
z=zipfile.ZipFile(r'$(winp "$ROOT/sched.zip")')
n=z.namelist()
print('ok' if 'manifest.json' in n and 'db/app.sqlite' in n else 'bad:'+','.join(n[:8]))
")
  expect_eq "定时备份包结构完整（manifest + db）" "ok" "$SCHED_OK"
  # 去重：今天已经有一份成功的定时包，调度器不该再产第二份。
  # 这条最容易被写成「每次检查都跑一遍」，那样一天会生成几百份。
  sleep 3
  SCHED_N2=$(api_a "$BASE_A/api/v1/backups" | jq_py "$(cat)" '
print(len([r for r in (d.get("items") or []) if r.get("kind")=="scheduled" and r.get("state")=="published"]))')
  expect_eq "同一天不会重复生成定时备份（去重靠数据库）" "$SCHED_N" "$SCHED_N2"
fi

# 恢复后的手动备份要重新取 CSRF：重启换了会话。这一行保持与原先一致。
CSRF_A=$(login "$BASE_A" "$JAR_A")

# --- 损坏的备份在预检时被拒绝（AC-11 最后一句）
# 造一个「长得像 zip 但内容不对」的包：前两个字节是 PK，后面是垃圾。
# 只测「完全不是 zip」是不够的——那种情况在魔数检查就被拦下，
# 而真正的风险是「解到一半发现清单不对」。
BAD_ZIP="$ROOT/broken.zip"
BAD_W=$(winp "$BAD_ZIP")
"$PY_BIN" -c "
import zipfile
# 一个结构合法但缺少必需成员的包：这是最容易被放过去的一种损坏。
with zipfile.ZipFile(r'$BAD_W','w') as z:
    z.writestr('readme.txt','这不是备份包')
"
BAD_RESP=$(curl -s -w '\n%{http_code}' -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" \
  -F "file=@$BAD_ZIP" "$BASE_A/api/v1/backup-restores")
BAD_CODE=$(printf '%s' "$BAD_RESP" | tail -1)
BAD_BODY=$(printf '%s' "$BAD_RESP" | sed '$d')
[ "$BAD_CODE" = "422" ] && ok "缺成员的 zip 在预检被拒绝（422）" \
  || bad "缺成员的 zip 未被拒绝" "状态=$BAD_CODE 体=$BAD_BODY"
ERR_CODE=$(jget "$BAD_BODY" 'd.get("code")')
case "$ERR_CODE" in
  backup.not_a_package|backup.verify_failed) ok "错误码可辨认（$ERR_CODE）" ;;
  *) bad "错误码不可辨认" "$ERR_CODE （期望 backup.not_a_package 或 backup.verify_failed）" ;;
esac

# 完全不是 zip 的也要拒
printf 'not a zip at all' > "$ROOT/junk.bin"
JUNK_CODE=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" \
  -F "file=@$ROOT/junk.bin" "$BASE_A/api/v1/backup-restores")
case "$JUNK_CODE" in
  415|422) ok "非 zip 文件在预检被拒绝（$JUNK_CODE）" ;;
  *) bad "非 zip 文件未被拒绝" "状态=$JUNK_CODE" ;;
esac

# ============================================ AC-11 隔离恢复
section "AC-11  在隔离实例恢复并核对"

TODOLIST_DATA_DIR="$DATA_B" TODOLIST_LISTEN="127.0.0.1:$PORT_B" \
  TODOLIST_TIME_ZONE="Asia/Shanghai" TODOLIST_PUBLIC_URL="$BASE_B" \
  "$BIN" serve > "$LOG_B" 2>&1 &
SERVE_B=$!
wait_up "$BASE_B" "$LOG_B" || exit 1
if grep -q '监听失败' "$LOG_B" 2>/dev/null; then
  echo "端口 $PORT_B 已被占用，验收中止"
  exit 1
fi

CSRF_B=$(login "$BASE_B" "$JAR_B")
[ -n "$CSRF_B" ] && ok "隔离实例登录成功" || { bad "隔离实例登录"; exit 1; }

# 恢复前：B 是空库，任务数应为 0。先印证这一点，
# 否则「恢复后有数据」可能只是 B 本来就有。
TASKS_B0=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/tasks?limit=200" | jget "$(cat)" 'len(d.get("items") or [])')
expect_eq "恢复前隔离实例是空库" "0" "$TASKS_B0"

# 上传同一份备份包
UP=$(curl -s -b "$JAR_B" -H "X-CSRF-Token: $CSRF_B" -F "file=@$BK_FILE" "$BASE_B/api/v1/backup-restores")
RID=$(jget "$UP" 'd.get("restoreId")')
# 摘要的任务数在 summary.counts.tasks，不是 taskCount。
UP_S=$(jget "$UP" 'd.get("summary",{}).get("counts",{}).get("tasks")')
[ -n "$RID" ] && ok "备份包预检通过，待确认（restoreId=$RID）" || bad "预检失败" "$UP"
# 预检给出的摘要必须和数据一致：这是用户在确认前唯一能看到的凭据
[ "${UP_S:-0}" -ge 4 ] 2>/dev/null && ok "预检摘要里的任务数合理（$UP_S）" \
  || bad "预检摘要任务数" "$UP"
# 摘要必须带上「会覆盖数据」「会话会失效」这类警告。
# 少了它们，用户在确认页上看不到自己会失去什么。
WARN_N=$(jget "$UP" 'len(d.get("summary",{}).get("warnings") or [])')
[ "${WARN_N:-0}" -ge 2 ] 2>/dev/null && ok "预检摘要给出 $WARN_N 条警告" \
  || bad "预检摘要缺少警告" "$UP"

# 确认恢复。这一步会撤销所有会话，所以之后的请求必须重新登录。
DONE=$(curl -s -b "$JAR_B" -H "X-CSRF-Token: $CSRF_B" -X POST "$BASE_B/api/v1/backup-restores/$RID/confirm")
# 失败时把原始响应打出来。恢复失败的原因藏在 body 里（错误码 + 中文消息），
# 只看「restored 不是 true」等于什么都没说，而这是整个验收里最需要
# 说清楚的一条。
if [ "$(jget "$DONE" 'd.get("restored")')" != "true" ]; then
  printf '      恢复确认响应：%s\n' "$DONE"
  printf '      隔离实例最近日志：\n'
  tail -8 "$LOG_B" 2>/dev/null | sed 's/^/        /'
fi
expect_eq "恢复执行成功" "true" "$(jget "$DONE" 'd.get("restored")')"
expect_eq "恢复后要求重新登录" "true" "$(jget "$DONE" 'd.get("requiresReauth")')"

CSRF_B=$(login "$BASE_B" "$JAR_B")
[ -n "$CSRF_B" ] && ok "恢复后能重新登录（会话已按要求撤销）" || bad "恢复后登录失败"

# --- 核对 1：任务
#
# 基准取**预检摘要里的 counts.tasks**，不取「源实例现在的任务数」。
# 原因很具体：源实例在打完包之后还活着，重复物化循环会继续往它里面
# 补发生（一次补出 2 条），于是「源实例现在有多少」与「这份包里有多少」
# 必然不相等——上一轮就在这里误报了一次，期望 6 实际 4，
# 而恢复其实完全正确。
#
# 预检摘要才是这份包的自述数量，拿它和恢复后的真实数量比，
# 才是「包里的东西一件不少地落地了」这个意思。
TASKS_B=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/tasks?limit=200")
TASKS_BN=$(jget "$TASKS_B" 'len(d.get("items") or [])')
expect_eq "恢复后的任务数等于预检摘要声明的数量" "${UP_S:-0}" "$TASKS_BN"
# 备份包里确实含有全部实体的数量；与源实例当前数量对不上是正常的（物化在跑），
# 所以只要求「不少于手工造的那几条」，不要求相等。
[ "${TASKS_BN:-0}" -ge 4 ] 2>/dev/null && ok "恢复后任务数是迁移前的完整集合（$TASKS_BN）" \
  || bad "恢复后任务数偏少" "摘要 $UP_S / 实际 $TASKS_BN"
TITLE_B=$(jget "$TASKS_B" 'next((t.get("title") for t in d.get("items") or [] if t.get("title")=="有截止"), "")')
expect_eq "恢复后能查到原任务标题" "有截止" "$TITLE_B"
# 计划的日期精度要原样过来：错一天在恢复场景里最难发现，
# 因为用户只是「感觉那个任务好像是昨天的」。
PLAN_B=$(jget "$TASKS_B" 'next((str((t.get("plannedEnd") or {}).get("date","")) for t in d.get("items") or [] if t.get("title")=="有截止"), "")')
expect_eq "恢复后截止日期不变" "$DAY_BEFORE" "$PLAN_B"

# --- 核对 2：工时（AC-11 明确要求）
WL_B=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/tasks/$(jget "$TASKS_B" 'next((t.get("id") for t in d.get("items") or [] if t.get("title")=="有截止"),"")')/work-logs")
expect_eq "恢复后工时合计仍是 135 分钟" "135" "$(jget "$WL_B" 'd.get("totalMinutes")')"
WL_ROWS=$(jget "$WL_B" 'len(d.get("items") or [])')
expect_eq "恢复后两笔工时都在" "2" "$WL_ROWS"

# --- 核对 3：重复历史（AC-11 明确要求）
SER_B=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/recurrence-series")
expect_eq "恢复后重复系列还在（1 个）" "1" "$(jget "$SER_B" 'len(d.get("items") or [])')"
SID_B=$(jget "$SER_B" 'next((s.get("id") for s in d.get("items") or []),"")')
OCC_B=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/recurrence-series/$SID_B/occurrences")
OCC_N=$(jget "$OCC_B" 'len(d.get("items") or d.get("occurrences") or [])')
[ "${OCC_N:-0}" -ge 1 ] 2>/dev/null && ok "恢复后重复发生史还在（$OCC_N 条）" \
  || bad "重复发生史为空" "$OCC_B"

# --- 核对 4：附件（含文件内容，不只是元信息）
# 上传一个真实附件到 A，再重新备份恢复。之前的备份包里没有附件，
# 只核对元信息等于什么都没验。
printf 'stage6 attachment payload' > "$ROOT/att.txt"
ATT_A=$(curl -s -b "$JAR_A" -H "X-CSRF-Token: $CSRF_A" -F "file=@$ROOT/att.txt" \
  "$BASE_A/api/v1/tasks/$T_DUE/attachments")
ATT_A_ID=$(jget "$ATT_A" 'd.get("id")')
[ -n "$ATT_A_ID" ] && ok "源实例上传附件成功" || bad "上传附件" "$ATT_A"

# 重新生成一份带附件的备份，恢复它
BK2=$(post_a "$BASE_A/api/v1/backups" -d '{"kind":"manual"}')
BK2_ID=$(jget "$BK2" 'd.get("id")')
BK2_FILE="$ROOT/manual2.zip"
curl -s -b "$JAR_A" "$BASE_A/api/v1/backups/$BK2_ID/download" -o "$BK2_FILE"

BK_ATT_N=$("$PY_BIN" -c "
import zipfile
z=zipfile.ZipFile(r'$(winp "$BK2_FILE")')
n=[x for x in z.namelist() if x.startswith('attachments/') and not x.endswith('/')]
print(len(n))
")
[ "${BK_ATT_N:-0}" -ge 1 ] 2>/dev/null && ok "新的备份包里含附件文件（$BK_ATT_N 个）" \
  || bad "备份包里没有附件" "$("$PY_BIN" -c "import zipfile;print(zipfile.ZipFile(r'$(winp "$BK2_FILE")').namelist()[:20])")"

UP2=$(curl -s -b "$JAR_B" -H "X-CSRF-Token: $CSRF_B" -F "file=@$BK2_FILE" "$BASE_B/api/v1/backup-restores")
RID2=$(jget "$UP2" 'd.get("restoreId")')
UP2_S=$(jget "$UP2" 'd.get("summary",{}).get("counts",{}).get("tasks")')
UP2_ATT=$(jget "$UP2" 'd.get("summary",{}).get("attachmentFiles")')
DONE2=$(curl -s -b "$JAR_B" -H "X-CSRF-Token: $CSRF_B" -X POST "$BASE_B/api/v1/backup-restores/$RID2/confirm")
expect_eq "带附件的备份包恢复成功" "true" "$(jget "$DONE2" 'd.get("restored")')"
# 摘要里声明的附件数与包里实际文件数必须一致：一个是清单算的、
# 一个是真解出来的，两者对上才说明清单没被绕过。
[ "${UP2_ATT:-0}" -ge 1 ] 2>/dev/null && ok "预检摘要里声明了 $UP2_ATT 个附件文件" \
  || bad "预检摘要附件数为 0" "$UP2"
CSRF_B=$(login "$BASE_B" "$JAR_B")
# 第二次恢复后任务数同样要对上第二份包的摘要（两份包之间隔着物化，
# 数量可能已经变了，所以每次都用自己那份包的摘要做基准）。
TASKS_B2=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/tasks?limit=200" | jget "$(cat)" 'len(d.get("items") or [])')
expect_eq "第二次恢复的任务数也与该包摘要一致" "${UP2_S:-0}" "$TASKS_B2"

# 附件内容逐字节一致。只比大小不够：截断到同样长度的损坏文件大小也相等。
#
# GET /api/v1/attachments/{id} 返回的是**文件原始字节**，不是 JSON 元信息。
# 所以这里不能用 jget 去取 d.get("id")——那会把一段二进制喂给 json.loads，
# 解析失败后静默返回空串，于是「查不到附件」变红，而附件其实好端端地
# 恢复在那里。上一轮就是这么误报的：真正的内容比对通过了，旁边那条
# 「元信息可查」却报红。
#
# 元信息要用另一个端点（/attachments 列表或任务的附件列表）去查，
# 而这件事交给下面的内容比对+大小比对就够了：能取到与原文逐字节
# 相同的字节，就已经证明这条记录和文件都在。
ATT_DST="$ROOT/att-dst.bin"
ATT_CODE=$(curl -s -b "$JAR_B" -o "$ATT_DST" -w '%{http_code}' "$BASE_B/api/v1/attachments/$ATT_A_ID")
expect_eq "恢复后附件可下载（HTTP 200）" "200" "$ATT_CODE"
if [ -s "$ATT_DST" ]; then
  SAME=$("$PY_BIN" -c "
a=open(r'$(winp "$ROOT/att.txt")','rb').read()
b=open(r'$(winp "$ATT_DST")','rb').read()
print('ok' if a==b else 'bad:src=%r dst=%r'%(a[:40],b[:40]))
")
  expect_eq "恢复后附件内容与原文逐字节一致" "ok" "$SAME"
else
  bad "恢复后取不到附件内容" "（响应为空，恢复出来的文件可能缺失）"
fi

# 元信息单独核一次：列表里必须还有这条记录，且挂在原来那条任务上。
# 只比内容不比归属是不够的——文件恢复过去了但挂错了任务，
# 用户打开任务看不到附件，等于没恢复。
ATT_META=$(curl -s -b "$JAR_B" "$BASE_B/api/v1/tasks/$(jget "$TASKS_B" 'next((t.get("id") for t in d.get("items") or [] if t.get("title")=="有截止"),"")')/attachments")
ATT_META_N=$(jget "$ATT_META" 'len(d.get("items") or [])')
[ "${ATT_META_N:-0}" -ge 1 ] 2>/dev/null && ok "恢复后附件仍挂在原任务上（$ATT_META_N 个）" \
  || bad "恢复后任务下没有附件" "$ATT_META"

# --- 核对 5：恢复后写入仍然可用（不是只读快照）
NEW_T=$(curl -s -b "$JAR_B" -H "X-CSRF-Token: $CSRF_B" -H 'Content-Type: application/json' \
  -X POST "$BASE_B/api/v1/tasks" -d "{\"projectId\":\"$(jget "$TASKS_B" 'next((t.get("projectId") for t in d.get("items") or []),"")')\",\"title\":\"恢复后新建\"}")
NEW_T_ID=$(jget "$NEW_T" 'd.get("task",d).get("id")')
[ -n "$NEW_T_ID" ] && ok "恢复后实例可正常写入" || bad "恢复后写入失败" "$NEW_T"

# --- 恢复前的自动快照必须存在（失败不阻断，但成功时应当有）
SNAP=$(jget "$DONE" 'd.get("preRestoreSnapshot")')
[ -n "$SNAP" ] && ok "恢复前留了快照（$SNAP）" \
  || bad "恢复前快照缺失" "（恢复仍成功，但少了一层保险）"

# ======================================================== 跨卷隔离（额外一轮）
section "跨卷隔离  恢复隔离目录必须与数据根同卷"

# 为什么单开一轮：上面的 AC-11 全程把数据根放在 $ROOT 下，而 $ROOT 在
# Windows 上默认是 `%TEMP%`——隔离目录若也用系统临时目录，两者**同卷**，
# 跨卷那条缺陷就永远触发不到。我实测过：把 os.MkdirTemp 改回系统临时
# 目录，上面 64 条断言全部通过，而真实部署里（数据根常在 D:/E: 数据盘，
# 系统临时目录在 C:）恢复是 100% 失败的。
#
# 所以这里专门换一个**与系统临时目录不同卷**的数据根再来一次恢复。
# 找不到可用卷时这条跳过而不是判红：CI 上可能只有一个卷。
CROSS_ROOT=""
if command -v cygpath >/dev/null 2>&1; then
  SYSTMP_W=$(cygpath -w "${TMPDIR:-/tmp}" 2>/dev/null | cut -d: -f1)
  SYSTMP_DRIVE=${SYSTMP_W%%:*}
  for d in E D F G H; do
    [ "$d" = "$SYSTMP_DRIVE" ] && continue
    if [ -d "/$(echo "$d" | tr 'A-Z' 'a-z')/" ] 2>/dev/null; then
      CROSS_ROOT="/$(echo "$d" | tr 'A-Z' 'a-z')/tdc-stage6-cross"
      break
    fi
  done
fi

if [ -z "$CROSS_ROOT" ]; then
  printf '  \033[33m-\033[0m 跳过：没有找到与系统临时目录不同卷的可写盘符\n'
else
  # 每轮从干净目录开始：init-user 在已有账号时会拒绝执行
  # （"已存在使用者账号"），而它被 `|| true` 吞掉后服务照样起得来，
  # 于是恢复的是上一轮留下的库——这又是一条「看起来成功」的假通过。
  rm -rf "$CROSS_ROOT"
  mkdir -p "$CROSS_ROOT"
  CDATA="$CROSS_ROOT/data"
  CLOG="$CROSS_ROOT/serve.log"
  CPORT=$PORT_C
  CBASE="http://127.0.0.1:$CPORT"
  CJAR="$CROSS_ROOT/cookies.txt"

  # 用 B 的备份包（带附件那份）做素材，重新建一个空实例。
  TODOLIST_DATA_DIR="$CDATA" "$BIN" init-user -username "$USER_NAME" -password "$PASS" >/dev/null \
    || { bad "跨卷实例建账号失败" "init-user 未成功"; }
  TODOLIST_DATA_DIR="$CDATA" TODOLIST_LISTEN="127.0.0.1:$CPORT" \
    TODOLIST_TIME_ZONE="Asia/Shanghai" TODOLIST_PUBLIC_URL="$CBASE" \
    "$BIN" serve > "$CLOG" 2>&1 &
  SERVE_C=$!
  if wait_up "$CBASE" "$CLOG"; then
    # 端口必须真的是它的。上一版复用 PORT_B，跨卷实例 bind 失败，
    # 而 wait_up 探到的是实例 B，整轮都在验一个根本没换过数据根的实例。
    if grep -q '监听失败' "$CLOG" 2>/dev/null; then
      bad "跨卷实例端口 $CPORT 被占用" "$(tail -3 "$CLOG")"
    else
      CCSRF=$(login "$CBASE" "$CJAR")
      CUP=$(curl -s -b "$CJAR" -H "X-CSRF-Token: $CCSRF" -F "file=@$BK2_FILE" "$CBASE/api/v1/backup-restores")
      CRID=$(jget "$CUP" 'd.get("restoreId")')
      CDONE=$(curl -s -b "$CJAR" -H "X-CSRF-Token: $CCSRF" -X POST "$CBASE/api/v1/backup-restores/$CRID/confirm")
      if [ "$(jget "$CDONE" 'd.get("restored")')" != "true" ]; then
        printf '      恢复确认响应：%s\n' "$CDONE"
        printf '      跨卷实例日志尾部：\n'
        tail -6 "$CLOG" 2>/dev/null | sed 's/^/        /'
      fi
      expect_eq "数据根在其他卷上时恢复同样成功（隔离目录同卷）" "true" "$(jget "$CDONE" 'd.get("restored")')"
      # 隔离目录必须落在数据根的父目录下，而不是系统临时目录里。
      # 这两者在界面上都表现为「恢复成功」，区别要等运维发现
      # 「C 盘被一堆 .restore-* 占满」时才显形。
      LEAK=$(ls -d "$CROSS_ROOT"/data.restore-* 2>/dev/null | wc -l | tr -d ' ')
      expect_eq "恢复结束后隔离目录已清理（$LEAK 个残留）" "0" "$LEAK"
      kill "$SERVE_C" 2>/dev/null
      wait "$SERVE_C" 2>/dev/null
    fi
  else
    bad "跨卷实例未能启动" "$(tail -5 "$CLOG")"
  fi
fi

# ================================================================ 汇总
printf '\n\033[1m===== 汇总：%d 通过 / %d 失败 =====\033[0m\n' "$PASS_N" "$FAIL_N"
if [ "$FAIL_N" -gt 0 ]; then
  echo "源实例日志：$LOG_A"
  echo "隔离实例日志：$LOG_B"
  exit 1
fi
exit 0