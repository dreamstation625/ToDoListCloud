#!/usr/bin/env bash
# AC-01 至 AC-14 全量复测总入口。
#
# 阶段 7 的退出条件之一是「端到端复测 AC-01 至 AC-14」。这些验收分散在
# 五个阶段脚本与两个界面脚本里，此前没有任何一处能回答「AC 全覆盖了吗」。
# 于是有两个问题一直存在：
#
#   1. **没人知道覆盖缺口在哪。** 想知道 AC-09 是否验过，只能去翻
#      verify-stage3.sh 的注释；而注释会过期——它写「逐条对应
#      AC-02/03/04/13」的时候是准的，后来功能迁走了就没人回来改。
#   2. **跑一遍全量要记七条命令。** 每条都有各自的 BIN/PORT/DATA 约定
#      （stage2 需要外部服务先起来、stage3 有包装脚本、stage6 自己起两个
#      实例），记错一个就得到「跑到一半全是 000」的假故障。
#
# 这个脚本做两件事：按依赖顺序跑完全部脚本，然后输出一张 AC 对照表，
# 把每个 AC 指到真正验它的那个脚本与断言数量。
#
# 用法：
#   BIN=bin/todolistcloud.exe bash scripts/verify-all-ac.sh
#   # 跳过界面部分（没有 Chrome 或只想快速看接口）
#   UI=0 BIN=bin/todolistcloud.exe bash scripts/verify-all-ac.sh
#   # 只跑某几个阶段
#   ONLY=stage2,stage6 BIN=bin/todolistcloud.exe bash scripts/verify-all-ac.sh
set -uo pipefail

for cand in "${HOME:-}/.workbuddy/binaries/PortableGit/versions/1.2.0/usr/bin"; do
  cand="${cand//\\//}"
  case "$cand" in [A-Za-z]:/*) cand="/$(printf '%s' "${cand:0:1}" | tr 'A-Z' 'a-z')${cand:2}" ;; esac
  [ -d "$cand" ] && case ":$PATH:" in *":$cand:"*) ;; *) PATH="$cand:$PATH" ;; esac
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

BIN="${BIN:-$ROOT/bin/todolistcloud.exe}"
UI="${UI:-1}"
ONLY="${ONLY:-}"
WORK="${WORK:-/tmp/ac-all}"
LOGDIR="$WORK/logs"
mkdir -p "$LOGDIR"

[ -f "$BIN" ] || { echo "找不到二进制 $BIN，先跑 ./build.sh" >&2; exit 1; }

say() { printf '\n\033[1;36m===== %s =====\033[0m\n' "$*"; }

# count_matches <正则> <文件> → 匹配行数。
#
# 不能写成 `$(grep -c ... || echo 0)`：grep -c 在**零匹配时自己会打印 0
# 并且以状态 1 退出**，于是 `|| echo 0` 再补一个 0，变量里成了两行。
# 后果很隐蔽——那个值拼进 "通过/失败/退出码/秒" 之后，`read` 只读第一行，
# 于是退出码与耗时都变成空串，一个本该判通过的阶段会被算成失败。
# 这里靠命令替换拿输出（不做状态判断），空结果再兜底。
count_matches() {
  local n
  n=$(grep -cE "$1" "$2" 2>/dev/null)
  printf '%s' "${n:-0}"
}

# 三处地方都要数「通过/失败」，而各脚本用的标记并不统一：
#   接口类脚本（stage2/4/5/6、upgrade）用 `✓` / `✗`，压测行用 `OK ` / `FAIL`
#   界面类脚本（ui3/ui6）与 stage3 用 `PASS ` / `FAIL `——纯 ASCII，
#   因为它们是 Node 脚本，早先为了避免 Windows 控制台编码问题没敢用对勾。
# 不把 `PASS ` 收进来会怎样：ui3 与 ui6 明明各有 33 和 55 条通过，
# 表格里却显示 0——而 rc 是 0，于是「0 项断言的阶段也算通过」，
# 一条本来能暴露「界面根本没验」的信号就这么被吞掉了。
#
# 行首必须允许 ANSI 颜色序列：stage4/5/6 的 ok/bad 函数把对勾包在
# `\033[32m…\033[0m` 里输出。锚定成 `^ *[✓]` 会一条都匹配不到——
# **但退出码是 0、表格照样渲染**，看起来只是「这个阶段没有断言」。
# 上一版就是这么让 stage4 的 62 条通过显示成 0 的。
#
# 注意这里不能用 `\x1b` 这种写法：grep -E 只认 POSIX 方括号表达式，
# 不解析 C 风格转义（GNU grep 也只认 `\x1b` 之外的少数几种）。写了会
# 变成「匹配字面量 x1b」，于是又回到全 0。
# 用 printf 生成一个真正的 ESC 字节拼进正则，跨 GNU/BSD grep 都成立。
ESC=$(printf '\033')
count_pass() { count_matches "^ *($ESC\[[0-9;]*m)*[[:space:]]*(✓|OK |PASS )" "$1"; }
count_fail() { count_matches "^ *($ESC\[[0-9;]*m)*[[:space:]]*(✗|FAIL)" "$1"; }

# 顺延（skip）单独一列，绝不能并进「通过」。
#
# stage5 用 `·`（黄色）标记顺延项，例如「email 真实投递（顺延：实例里没有
# 启用的 email 配置）」。这类条目**什么都没验**——只是确认了「没配就没跑」。
# 把它们算进通过会让一个虚高的数字出现在汇总里：某次跑 stage5 显示 77 项
# 全绿，其中 3 项其实是这个意思。汇总表的用途是「还有多少没验」，而
# 把没验的算成验过，恰好把这个用途废掉。
count_skip() { count_matches "^ *($ESC\[[0-9;]*m)*[[:space:]]*·" "$1"; }

# 列宽按**显示宽度**对齐，不能用 printf 的 %-Ns。
#
# printf 的宽度修饰符数的是字节数，而一个中文字在终端里占两列、在 UTF-8
# 里占三个字节。中英混排的表格用 %-Ns 会得到一片错位的列——而错位的表格
# 比不对齐的纯文本更难读，因为读者会以为列边界有含义。
# 这里用 python 统一补空格：宽字符（W/F）算 2，其余算 1。
#
# **数据从文件读，不从 stdin 读**：这个函数是用管道调用的（`{ ...; } | pad`），
# 而 `python3 - <<'PY'` 会把 stdin 换成 heredoc 里的脚本本身——管道上的
# 表格数据被直接丢弃，输出为空。第一次就是这么写的，结果是「表格区一片空白
# 但退出码 0」，看起来像功能正常、只是没数据。
#
# **不要用 mktemp**：Git Bash 下它返回的是 `C:\Users\...\Temp/tmp.XXXX`
# 这种「盘符路径 + 正斜杠」的混合形态，而本机的安全删除守卫对带盘符前缀的
# 路径一律拒绝（`rm` 返回 1，文件留在盘上），并在输出里插一行
# `[safe-delete][SAFE_DELETE_INVALID_PATH] embedded drive prefix is not allowed`
# ——每次跑都多两行谁也没要的噪音，而真正要紧的失败信息被它挤散了。
# 落到 $WORK 下面：那是本脚本自己建的目录，纯 POSIX 路径，清理没有争议。
padfile="$WORK/.pad-table"
pad() {
  python3 - "$padfile" "$@" <<'PY'
import re, sys, unicodedata

ANSI = re.compile(r"\x1b\[[0-9;]*m")

rows = [l.split("\x1f") for l in open(sys.argv[1], encoding="utf-8").read().split("\n") if l]
if not rows:
    sys.exit(0)
ncol = max(len(r) for r in rows)

# 算宽度前先剥掉 ANSI 转义。
# 不剥的话，带颜色的那一行会把 `\x1b[31m` 这 5 个可见字符算进第一列宽度，
# 于是**整张表按最宽的那一行对齐**之后，其它行反而多出 5 个空格——
# 一条红色告警换来全表错位，不值。
def w(s):
    return sum(2 if unicodedata.east_asian_width(c) in "WF" else 1 for c in ANSI.sub("", s))

widths = [max(w(r[i]) if i < len(r) else 0 for r in rows) for i in range(ncol)]
for r in rows:
    out = []
    for i in range(ncol):
        cell = r[i] if i < len(r) else ""
        out.append(cell + " " * (widths[i] - w(cell) + 2))
    print("".join(out).rstrip())
PY
}

want() {
  [ -z "$ONLY" ] && return 0
  case ",$ONLY," in *",$1,"*) return 0 ;; *) return 1 ;; esac
}

# 每个阶段的结果，供最后的对照表使用。
# 用关联数组记：阶段名 → "通过数/失败数/状态"。
declare -A RESULT
declare -A RSEC
ORDER=()

# run_stage <名字> <脚本> [额外环境]
#
# 统一的跑法：单独一个子进程、输出同时进日志与屏幕、记录耗时与退出码。
# 不用 `set -e`：一个阶段失败不应中断其余阶段——恰恰相反，一次全量跑完
# 拿到「哪几条红」比在中途停下更有用。
run_stage() {
  local name="$1" script="$2" extra="${3:-}"
  want "$name" || { echo "跳过 $name（ONLY 未包含）"; return 0; }

  local log="$LOGDIR/$name.log"
  local start end rc
  start=$(date +%s)
  say "$name ← $script"

  # 额外环境用 `env` 传，避免 eval；extra 形如 "PORT=18094 DATA=/tmp/x"。
  # shellcheck disable=SC2086
  ( env BIN="$BIN" $extra bash "$script" ) > "$log" 2>&1
  rc=$?
  end=$(date +%s)

  # 全量输出可能几千行，看屏幕只需尾巴；完整内容在日志里。
  tail -28 "$log"

  local pass fail skip
  pass=$(count_pass "$log")
  fail=$(count_fail "$log")
  skip=$(count_skip "$log")
  # 记成 "通过/失败/顺延/退出码/秒"。用 / 分隔，`read -r a b c d e` 按序取。
  RESULT[$name]="$pass/$fail/$skip/$rc/$((end-start))"
  ORDER+=("$name")

  if [ "$rc" -eq 0 ]; then
    printf '\033[32m%s 通过\033[0m（%d 项断言' "$name" "$pass"
    [ "$skip" -gt 0 ] && printf '，%d 项顺延' "$skip"
    printf '，%ds）日志：%s\n' "$((end-start))" "$log"
  else
    printf '\033[31m%s 失败\033[0m（%d 通过 / %d 失败' "$name" "$pass" "$fail"
    [ "$skip" -gt 0 ] && printf ' / %d 顺延' "$skip"
    printf '，%ds）日志：%s\n' "$((end-start))" "$log"
  fi
}

# 起一个外部实例供 verify-stage3.sh 使用。
#
# stage3 的验收脚本本身不起服务（它是被 run-stage3-acceptance.sh 包装的
# 那种形态），而包装脚本又会把「界面断言」一起做掉。为了不重复起两次
# 实例，这里只跑接口部分：自己起、自己收。
run_stage3_api() {
  want stage3 || { echo "跳过 stage3（ONLY 未包含）"; return 0; }

  local data="$WORK/stage3" port=18083 log="$LOGDIR/stage3.log"
  rm -rf "$data"; mkdir -p "$data"
  say "stage3 ← verify-stage3.sh（外部实例 :$port）"

  TODOLIST_DATA_DIR="$data" "$BIN" init-user -username owner -password 'TestPassw0rd!' > "$log" 2>&1 || {
    echo "stage3 初始化失败"; RESULT[stage3]="0/0/0/1/0"; ORDER+=("stage3"); return 1
  }

  TODOLIST_DATA_DIR="$data" TODOLIST_LISTEN="127.0.0.1:$port" \
    "$BIN" serve >> "$log" 2>&1 &
  local pid=$!

  local ready=0
  for _ in $(seq 1 60); do
    if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$port/healthz"; then ready=1; break; fi
    sleep 0.2
  done
  if [ "$ready" -ne 1 ]; then
    echo "stage3 服务未能启动"; tail -20 "$log"
    kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
    RESULT[stage3]="0/0/0/1/0"; ORDER+=("stage3"); return 1
  fi

  local start end rc
  start=$(date +%s)
  BASE="http://127.0.0.1:$port" bash scripts/verify-stage3.sh >> "$log" 2>&1
  rc=$?
  end=$(date +%s)

  kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null

  tail -20 "$log"
  local pass fail skip
  pass=$(count_pass "$log")
  fail=$(count_fail "$log")
  skip=$(count_skip "$log")
  RESULT[stage3]="$pass/$fail/$skip/$rc/$((end-start))"
  ORDER+=("stage3")
  if [ "$rc" -eq 0 ]; then
    printf '\033[32mstage3 通过\033[0m（%d 项断言' "$pass"
    [ "$skip" -gt 0 ] && printf '，%d 项顺延' "$skip"
    printf '，%ds）日志：%s\n' "$((end-start))" "$log"
  else
    printf '\033[31mstage3 失败\033[0m（%d 通过 / %d 失败' "$pass" "$fail"
    [ "$skip" -gt 0 ] && printf ' / %d 顺延' "$skip"
    printf '，%ds）日志：%s\n' "$((end-start))" "$log"
  fi
}

# ---- 按顺序跑 ----

# stage2 用脚本自带的包装（它负责起服务、收服务、并在结束时抓 ERROR 日志）。
run_stage stage2 scripts/run-stage2-acceptance.sh "DATA=$WORK/stage2 PORT=18080"

run_stage3_api

run_stage stage4 scripts/verify-stage4.sh "PORT=18094 DATA=$WORK/stage4"
run_stage stage5 scripts/verify-stage5.sh "PORT=18095 HOOK_PORT=18195 DATA=$WORK/stage5"
run_stage stage6 scripts/verify-stage6.sh "PORT_A=18110 PORT_B=18111 ROOT=$WORK/stage6"
run_stage upgrade scripts/verify-upgrade.sh "PORT=18341 WORK=$WORK/upgrade"

# 界面部分：需要本机 Chrome。没有 Chrome 时如实标成「跳过」而不是失败，
# 但**绝不能静默当成通过**——那会让「界面验过了」变成一句无人核实的话。
run_ui() {
  local name="$1" script="$2" base="$3"
  want "$name" || { echo "跳过 $name（ONLY 未包含）"; return 0; }

  if [ "$UI" != "1" ]; then
    RESULT[$name]="-/-/-/0/0"      # 明确记为「未跑」，不是通过
    ORDER+=("$name")
    echo "跳过 $name（UI=0）"
    return 0
  fi
  if [ ! -f "C:/Program Files/Google/Chrome/Application/chrome.exe" ]; then
    RESULT[$name]="-/-/-/0/0"
    ORDER+=("$name")
    echo "跳过 $name（找不到本机 Chrome）"
    return 0
  fi

  local dir="$WORK/shots-$name"
  mkdir -p "$dir"
  local log="$LOGDIR/$name.log"
  say "$name ← $script"
  local start end rc
  start=$(date +%s)
  node "$script" "$base" "$dir" > "$log" 2>&1
  rc=$?
  end=$(date +%s)
  tail -20 "$log"
  local pass fail skip
  pass=$(count_pass "$log")
  fail=$(count_fail "$log")
  skip=$(count_skip "$log")
  RESULT[$name]="$pass/$fail/$skip/$rc/$((end-start))"
  ORDER+=("$name")
  if [ "$rc" -eq 0 ]; then
    printf '\033[32m%s 通过\033[0m（%d 项断言' "$name" "$pass"
    [ "$skip" -gt 0 ] && printf '，%d 项顺延' "$skip"
    printf '，%ds）截图：%s\n' "$((end-start))" "$dir"
  else
    printf '\033[31m%s 失败\033[0m（%d 通过 / %d 失败' "$name" "$pass" "$fail"
    [ "$skip" -gt 0 ] && printf ' / %d 顺延' "$skip"
    printf '，%ds）截图：%s\n' "$((end-start))" "$dir"
  fi
}

# 界面脚本要连一个活着的实例。这里复用 stage6 的数据根另起一个，
# 端口避开 stage6 用过的两个，否则会撞上「bind 失败」而看不出是端口问题。
UI_DATA="$WORK/ui"
UI_PORT=18120
if [ "$UI" = "1" ] && { want ui3 || want ui6; }; then
  rm -rf "$UI_DATA"; mkdir -p "$UI_DATA"
  TODOLIST_DATA_DIR="$UI_DATA" "$BIN" init-user -username owner -password 'TestPassw0rd!' >/dev/null 2>&1
  TODOLIST_DATA_DIR="$UI_DATA" TODOLIST_LISTEN="127.0.0.1:$UI_PORT" \
    "$BIN" serve > "$LOGDIR/ui-serve.log" 2>&1 &
  UI_PID=$!
  trap 'kill "$UI_PID" 2>/dev/null; wait "$UI_PID" 2>/dev/null' EXIT
  for _ in $(seq 1 60); do
    curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$UI_PORT/healthz" && break
    sleep 0.2
  done

  run_ui ui3 tools/verify-stage3-ui.mjs "http://127.0.0.1:$UI_PORT"
  run_ui ui6 tools/verify-stage6-ui.mjs "http://127.0.0.1:$UI_PORT"
else
  for n in ui3 ui6; do
    want "$n" || continue
    RESULT[$n]="-/-/-/0/0"; ORDER+=("$n"); echo "跳过 $n（未启用界面验证）"
  done
fi

# ---- AC 对照表 ----
#
# 这张表是这个脚本存在的主要理由。左边是需求文档第 8 节的 14 条验收标准，
# 右边是真正验它的脚本。**没有任何一列写「已覆盖」而实际没跑**：
# 状态列直接取自上面各阶段的退出码。
#
# 几条 AC 由多个脚本共同覆盖（AC-12 就横跨 upgrade、发行包、Docker 与
# OpenAPI 四处），所以这里允许一条 AC 对应多个来源。
cat <<'TABLE'

╔══════════════════════════════════════════════════════════════════════════════╗
║                            AC-01 … AC-14 覆盖表                              ║
╚══════════════════════════════════════════════════════════════════════════════╝
TABLE

printf '%s\n' "--------------------------------------------------------------------------------"

# ac_of <AC> <简述> <来源...>
ac_of() {
  local ac="$1" desc="$2"; shift 2
  printf '%s\x1f%s\x1f%s\n' "$ac" "$desc" "$*"
}

{
  printf 'AC\x1f验收内容\x1f由哪个脚本验证\n'
  ac_of "AC-01" "外网登录与跨设备"        "stage2（认证拦截）、stage3（附件鉴权）"
  ac_of "AC-02" "收件箱与项目树"          "stage2"
  ac_of "AC-03" "日期和状态"              "stage2"
  ac_of "AC-04" "首页与保存视图"          "stage2"
  ac_of "AC-05" "甘特图"                  "stage4"
  ac_of "AC-06" "日历"                    "stage4"
  ac_of "AC-07" "重复"                    "stage4、upgrade（重启去重）"
  ac_of "AC-08" "提醒"                    "stage5（外部渠道缺配置时顺延）"
  ac_of "AC-09" "Markdown 与附件"         "stage3、ui3"
  ac_of "AC-10" "统计和工时"              "stage6、ui6"
  ac_of "AC-11" "备份恢复"                "stage6、verify-restore-snapshot.sh"
  ac_of "AC-12" "三种交付形态"            "upgrade、check-dist-package.py、spec_example_test.go"
  ac_of "AC-13" "删除与回收站"            "stage2、stage3"
  ac_of "AC-14" "导出与外观"              "stage6、ui6"
} > "$padfile"
pad
rm -f "$padfile"

cat <<'NOTE'

说明：
- AC-12 的「三种交付形态」需要 Windows / Linux / Docker 三个真实环境，
  本脚本只覆盖其中的升级与回退（upgrade）；三种形态的实测见
  docs/开发文档.md 第 6.20 节与 scripts/verify-office-docker.sh。
- AC-08 的六个渠道里，站内与 Web Push 可本地验证，邮件/钉钉/飞书/Webhook
  需要真实凭据；缺配置时 stage5 记为「顺延」而非失败，这是需求文档
  第 8 节允许的。
NOTE

printf '\n%s\n' "--------------------------------------------------------------------------------"

TOTAL_PASS=0; TOTAL_FAIL=0; TOTAL_SKIP=0; BAD=0
{
  printf '阶段\x1f通过\x1f失败\x1f顺延\x1f耗时\n'
  for name in "${ORDER[@]}"; do
    IFS='/' read -r p f s rc secs <<< "${RESULT[$name]}"
    if [ "$p" = "-" ]; then
      printf '%s\x1f未跑\x1f-\x1f-\x1f（跳过）\n' "$name"
      continue
    fi
    TOTAL_PASS=$((TOTAL_PASS + p))
    TOTAL_FAIL=$((TOTAL_FAIL + f))
    TOTAL_SKIP=$((TOTAL_SKIP + s))
    if [ "$rc" -eq 0 ]; then
      printf '%s\x1f%s\x1f%s\x1f%s\x1f%ss\n' "$name" "$p" "$f" "$s" "$secs"
    else
      printf '\033[31m%s\x1f%s\x1f%s\x1f%s\x1f%ss\033[0m\n' "$name" "$p" "$f" "$s" "$secs"
      BAD=$((BAD + 1))
    fi
  done
} > "$padfile"
pad
rm -f "$padfile"

printf '%s\n' "--------------------------------------------------------------------------------"
printf '合计：%d 项断言通过，%d 失败，%d 顺延，%d 个阶段失败\n' \
  "$TOTAL_PASS" "$TOTAL_FAIL" "$TOTAL_SKIP" "$BAD"
printf '日志目录：%s\n' "$LOGDIR"

# 顺延项必须让读者看见，但**不让脚本判失败**。
#
# 「顺延」是需求文档第 8 节明确允许的：邮件/钉钉/飞书/Webhook 四种渠道需要
# 真实凭据，没有就跳过。把它们判成失败会让每次本地全量跑都红，于是没人再看
# 这个脚本；判成通过则等于把「没验」谎报成「验过」。所以既不计入失败，
# 也不并进通过——单独一行说明「这几项还得在配好凭据的环境里补」。
if [ "$TOTAL_SKIP" -gt 0 ]; then
  printf '其中 %d 项因缺少外部配置顺延（不计失败，但需在真实凭据环境下补验，见 stage5.log）\n' \
    "$TOTAL_SKIP"
fi

[ "$BAD" -eq 0 ] || exit 1