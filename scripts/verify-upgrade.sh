#!/usr/bin/env bash
# 升级与回退验收（AC-12「升级后数据保留」、需求文档第 7 节「升级与回退」）。
#
# 验的是四件事：
#   1. 升级前有数据 → 换上新二进制启动 → 数据一条不少；
#   2. 迁移前自动生成快照，且快照能独立打开、内容与升级前一致；
#   3. 用旧快照覆盖主库能回到升级前状态（回退路径可复现）；
#   4. 库里缺列/缺表时，新版启动会把缺的补上（真正的结构升级）。
#
# 关于第 4 点为什么必须单独构造：本仓库到 v1.0.0 只有 6 个迁移，而它们
# 全在第一个正式版本之前就已就位——换句话说，从「任何已发布版本」升级到
# v1.0.0 都不会有 pending 迁移，真实路径恰好是「没有迁移要跑」。
# 如果只测这条路径，等于根本没验到迁移。所以这里额外按 0001–0004 的真实
# SQL 重放出一个旧版本库，让迁移真的跑一次。
#
# 用法：
#   BIN=bin/todolistcloud.exe bash scripts/verify-upgrade.sh
set -uo pipefail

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

# Git Bash 里 PATH 常缺 coreutils。
for cand in "${HOME:-}/.workbuddy/binaries/PortableGit/versions/1.2.0/usr/bin"; do
  cand="${cand//\\//}"
  case "$cand" in [A-Za-z]:/*) cand="/$(printf '%s' "${cand:0:1}" | tr 'A-Z' 'a-z')${cand:2}" ;; esac
  [ -d "$cand" ] && case ":$PATH:" in *":$cand:"*) ;; *) PATH="$cand:$PATH" ;; esac
done

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${BIN:-$ROOT/bin/todolistcloud.exe}"
PORT="${PORT:-18341}"
PASS=0; FAIL=0
WORK="${WORK:-/tmp/upgrade-verify}"

ok()   { PASS=$((PASS+1)); printf '  \033[32m✓\033[0m %s\n' "$1"; }
bad()  { FAIL=$((FAIL+1)); printf '  \033[31m✗\033[0m %s\n' "$1"; }
say()  { printf '\n\033[36m== %s ==\033[0m\n' "$*"; }
check(){ if [ "$2" = "$3" ]; then ok "$1（$2）"; else bad "$1：期望 $3 实际 $2"; fi; }
ge()   { if [ "${2:-0}" -ge "$3" ] 2>/dev/null; then ok "$1（$2 ≥ $3）"; else bad "$1：$2 < $3"; fi; }

[ -f "$BIN" ] || { echo "找不到二进制 $BIN，先跑 ./build.sh" >&2; exit 1; }

# 路径转换：bash 看到的 /tmp 与 Windows 版二进制看到的不是同一个目录，
# 交给二进制的必须是 Windows 形式。
winpath() { cygpath -w "$1" 2>/dev/null || printf '%s' "$1"; }

rm -rf "$WORK"; mkdir -p "$WORK"
DATA="$WORK/data"
export TODOLIST_DATA_DIR="$(winpath "$DATA")"
export TODOLIST_LISTEN="127.0.0.1:$PORT"
export TODOLIST_PUBLIC_URL="http://127.0.0.1:$PORT"
export TODOLIST_PASSWORD='UpgradePassw0rd!1'

serve_log="$WORK/serve.log"
pid=""

start_srv() {
  "$BIN" serve > "$serve_log" 2>&1 &
  pid=$!
  for _ in $(seq 1 40); do
    if [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/healthz" 2>/dev/null)" = "200" ]; then
      return 0
    fi
    sleep 0.5
  done
  return 1
}
stop_srv() {
  [ -n "$pid" ] || return 0
  kill "$pid" 2>/dev/null
  wait "$pid" 2>/dev/null
  pid=""
}

# 异常退出（断言中途 exit、Ctrl-C、工具超时）也必须把服务收掉。
#
# 不加这一条的后果不是「留下一个多余进程」这么简单：脚本退出后端口还
# 被占着，下一次运行起来的是**上一个实例**，所有断言都在读旧库；而在
# Windows 上更直接——占着 bin/todolistcloud.exe 这个文件，下一次
# ./build.sh 会以 "The process cannot access the file" 失败，
# 看起来像构建坏了，根因却在上一轮测试没收尾。
trap 'stop_srv' EXIT INT TERM

# 直接读库：不经过 HTTP，避免「接口改了但数据没动」这类混淆。
# 没有 sqlite3 CLI，用 python —— 注意路径要转成 Windows 形式，
# 否则 python 会在当前盘符下找 \tmp\... 而 bash 的 /tmp 在 %TEMP%。
q() {
  python3 - "$(winpath "$DATA/app.sqlite")" "$1" <<'PY'
import sqlite3, sys
db, sql = sys.argv[1], sys.argv[2]
try:
    c = sqlite3.connect(f"file:{db}?mode=ro", uri=True)
    rows = c.execute(sql).fetchall()
    print(rows[0][0] if rows and len(rows[0]) == 1 else (rows if rows else ""))
except Exception as e:
    print(f"ERR:{e}")
PY
}

# 把 WAL 合并回主文件再复制。
#
# 不这么做，`cp app.sqlite` 拿到的可能是一个「少最后几次提交」的库：
# 数据在 -wal 里还没落进主文件。后面所有「数据一条不少」的断言都会
# 用一个不完整的基准去比，比出来还是绿的——最糟的那种绿。
checkpoint() {
  python3 - "$1" <<'PY'
import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
c.execute("PRAGMA wal_checkpoint(TRUNCATE)")
c.commit(); c.close()
PY
}

say "准备：初始化账号并启动首次实例"
"$BIN" init-user -username owner -password "$TODOLIST_PASSWORD" > "$WORK/init.log" 2>&1
[ -f "$DATA/app.sqlite" ] && ok "初始化后生成 app.sqlite" || bad "初始化后没有 app.sqlite"

start_srv && ok "实例启动" || { bad "实例启动失败"; cat "$serve_log"; exit 1; }
grep -q '监听失败' "$serve_log" && { bad "端口被占用，测的不是本实例"; exit 1; }

say "造数据：项目 / 任务 / 工时 / 标签 / 附件"
jar="$WORK/jar.txt"
curl -s -c "$jar" -X POST "http://127.0.0.1:$PORT/api/v1/sessions" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"owner\",\"password\":\"$TODOLIST_PASSWORD\"}" > /dev/null
CSRF=$(grep tdc_csrf "$jar" | awk '{print $7}')
[ -n "$CSRF" ] && ok "登录拿到 CSRF" || bad "登录失败"
H=(-b "$jar" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json')

PROJ=$(curl -s "${H[@]}" -X POST "http://127.0.0.1:$PORT/api/v1/projects" \
  -d '{"name":"升级前就有的项目"}' | python3 -c 'import sys,json;print(json.load(sys.stdin).get("id") or "")')
[ -n "$PROJ" ] && ok "建项目 $PROJ" || bad "建项目失败"

TASK=$(curl -s "${H[@]}" -X POST "http://127.0.0.1:$PORT/api/v1/tasks" \
  -d "{\"projectId\":\"$PROJ\",\"title\":\"升级前就有的任务\"}" \
  | python3 -c 'import sys,json;print(json.load(sys.stdin).get("id") or "")')
[ -n "$TASK" ] && ok "建任务 $TASK" || bad "建任务失败"

curl -s "${H[@]}" -X POST "http://127.0.0.1:$PORT/api/v1/tasks/$TASK/work-logs" \
  -d '{"date":"2026-11-27","minutes":90,"note":"升级前登记的工时"}' > /dev/null

# 标签没有独立的 CRUD 接口，它是任务 payload 里的 labelIds。
# 直接往库里插一条再关联，比绕道接口更贴近「旧库里有数据」这个前提。
python3 - "$(winpath "$DATA/app.sqlite")" "$TASK" <<'PY'
import sqlite3, sys
db, task = sys.argv[1], sys.argv[2]
c = sqlite3.connect(db)
c.execute("INSERT OR IGNORE INTO labels(id,name,color,version) "
          "VALUES ('lb_upgrade','升级前标签','#888888',1)")
c.execute("INSERT OR IGNORE INTO task_labels(task_id,label_id) VALUES (?, 'lb_upgrade')", (task,))
c.commit(); c.close()
print("    已写入标签与关联")
PY

# 附件：真上传一个文件，验证文件系统内容也随升级保留。
#
# 这里**不能复用 $H**：它带着 `-H 'Content-Type: application/json'`，
# 而 curl 的 -F 只在没有显式 Content-Type 时才写 multipart 边界。
# 复用 $H 的结果是请求被标成 JSON、body 却是 multipart，
# 服务端 ParseMultipartForm 返回 "request Content-Type isn't
# multipart/form-data"，上传静默失败——后面的「附件文件数」变成 0，
# 看起来像附件功能坏了。所以只带 cookie 与 CSRF。
HC=(-b "$jar" -H "X-CSRF-Token: $CSRF")
printf '升级前写进去的附件内容\n' > "$WORK/att.txt"
UP=$(curl -s "${HC[@]}" -F "file=@$WORK/att.txt" \
  -X POST "http://127.0.0.1:$PORT/api/v1/tasks/$TASK/attachments")
AID=$(printf '%s' "$UP" | python3 -c 'import sys,json;print(json.load(sys.stdin).get("id") or "")' 2>/dev/null)
[ -n "$AID" ] && ok "上传附件 $AID" || bad "上传附件失败：$(printf '%s' "$UP" | head -c 200)"

say "记录升级前的状态"
BEFORE_TASKS=$(q "SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL")
BEFORE_PROJECTS=$(q "SELECT COUNT(*) FROM projects")
BEFORE_WORKLOGS=$(q "SELECT COUNT(*) FROM work_logs")
BEFORE_LABELS=$(q "SELECT COUNT(*) FROM labels")
BEFORE_ATT=$(q "SELECT COUNT(*) FROM attachments WHERE deleted_at IS NULL")
BEFORE_TITLE=$(q "SELECT title FROM tasks WHERE id='$TASK'")
BEFORE_MIG=$(q "SELECT MAX(version) FROM schema_migrations")
echo "    任务 $BEFORE_TASKS / 项目 $BEFORE_PROJECTS / 工时 $BEFORE_WORKLOGS / 标签 $BEFORE_LABELS / 附件 $BEFORE_ATT / 迁移到 $BEFORE_MIG"
check "升级前任务数" "$BEFORE_TASKS" "1"
check "升级前工时数" "$BEFORE_WORKLOGS" "1"
check "升级前标签数" "$BEFORE_LABELS" "1"
check "升级前附件记录数" "$BEFORE_ATT" "1"
ge "升级前迁移版本" "${BEFORE_MIG:-0}" "6"

# 附件文件按 sha256 前两位分片存放（<attachments>/<2位>/<id><ext>），
# 所以直接 `ls attachments | wc -l` 数到的是分片目录数，不是文件数。
# 必须递归数普通文件，否则「上传成功」也会显示 0。
att_files() { find "$DATA/attachments" -type f 2>/dev/null | wc -l | tr -d ' '; }

ATT_COUNT=$(att_files)
ge "升级前附件文件数" "$ATT_COUNT" "1"

stop_srv
ok "停服务"

say "回退路径：用「上一版」的库文件覆盖（模拟把旧二进制换回去）"
# 真实回退是把旧二进制换回来，它看到的是迁移前的库。这里保存一份
# 「升级前」的库作为回退基准——没有旧版本二进制可用，但回退的实质就是
# 「拿旧库启动新二进制」，这一步能验到这个实质。
#
# 先 checkpoint 再 cp：否则这份基准可能缺掉还在 -wal 里的最后几次提交，
# 拿它当「一条不少」的对照物，断言会以错误的前提通过。
checkpoint "$(winpath "$DATA/app.sqlite")"
cp "$DATA/app.sqlite" "$WORK/pre-upgrade.sqlite"
ok "已保存升级前库副本"

say "模拟结构升级：按 0001–0004 的真实 SQL 重建一个旧库"
# 做法：在一个**全新的**库里按顺序重放 0001–0004 的真实迁移 SQL，
# 再把当前库的业务数据搬进去，最后拿它替换数据根里的 app.sqlite。
#
# 为什么不「只删 schema_migrations 里 0005/0006 的记录」：0005 里有一堆
# `ALTER TABLE ... ADD COLUMN`，列已经在表上了，重跑必然报
# `duplicate column name: project_id`，迁移中止、启动拒绝。
#
# 为什么不「先装数据再补迁移记录」：**schema_migrations 不来自任何 .sql**
# ——它由 Go 侧的 ensureMigrationTable 单独建。所以那条 INSERT 会先撞上
# `no such table: schema_migrations`，而 executescript 在报错前已经把
# 0001 的对象建完了。结果是库里一堆表、却没有一条迁移记录：新版启动
# 从 0001 重跑，撞上 `table users already exists`。
# 这一版就是这么挂的两次——**它检验的不是产品的升级能力，而是脚本的
# 构造能力**。加载顺序必须是「先把结构建全，再搬数据」。
#
# 还有 0002 里的 `DROP TABLE IF EXISTS task_fts` + 重建 FTS5 虚拟表：
# 这更说明只有按原 SQL 顺序重放才忠实。任何「挑表复制」的做法都造不出
# 一个真实的旧库——影子表、索引、FTS 分词配置都还原不了。
PREV_VER=4
OLDDB="$WORK/old.sqlite"
rm -f "$OLDDB"
python3 - "$(winpath "$OLDDB")" "$PREV_VER" "$ROOT/internal/db/migrations" <<'PY'
import glob, os, sqlite3, sys

db, prev, migdir = sys.argv[1], int(sys.argv[2]), sys.argv[3]
con = sqlite3.connect(db)

# 先建 schema_migrations：它不在任何 .sql 里（由 Go 的 ensureMigrationTable
# 创建），晚建一步，第一个 INSERT 就会在「表已建好、记录为空」的状态下崩掉。
con.execute("""CREATE TABLE IF NOT EXISTS schema_migrations (
    version    INTEGER PRIMARY KEY,
    name       TEXT NOT NULL,
    applied_at TEXT NOT NULL
)""")

for f in sorted(glob.glob(os.path.join(migdir, "*.sql"))):
    ver = int(os.path.basename(f)[:4])
    if ver > prev:
        break
    con.executescript(open(f, encoding="utf-8").read())
    con.execute("INSERT OR IGNORE INTO schema_migrations(version,name,applied_at) VALUES (?,?,?)",
                (ver, os.path.basename(f), "2026-01-01T00:00:00Z"))

con.commit()
vers = [r[0] for r in con.execute("SELECT version FROM schema_migrations ORDER BY version")]
print("    旧库迁移记录:", vers)
if vers != list(range(1, prev + 1)):
    sys.exit(f"重建的旧库迁移记录不符：{vers}")
con.close()
PY
[ $? -eq 0 ] || { bad "重建旧库失败，后续断言全部无意义"; exit 1; }

# 把业务数据从「当前库」搬到「旧库」。
python3 - "$(winpath "$DATA/app.sqlite")" "$(winpath "$OLDDB")" <<'PY'
import sqlite3, sys

cur_db, old_db = sys.argv[1], sys.argv[2]
src = sqlite3.connect(f"file:{cur_db}?mode=ro", uri=True)
dst = sqlite3.connect(old_db)
dst.execute("ATTACH DATABASE ? AS s", (cur_db,))

def cols(con, t):
    return [r[1] for r in con.execute(f"PRAGMA table_info({t})")]

# 表清单取「旧库有的 ∩ 当前库有的」，而不是手写一份名单：
# 手写名单漏掉一张表时不会报任何错，只会让「升级后数据一条不少」
# 这条断言悄悄失去意义——它仍然会绿，因为两边都没搬。
#
# 排除三类：sqlite 内部表；schema_migrations（旧库要保留自己 1–4 的记录，
# 不能被当前库的 1–6 覆盖）；FTS5 虚拟表及其影子表（数据由虚拟表自己维护，
# 逐表复制会破坏索引，重建时由迁移负责）。
def skip(t):
    return (t.startswith("sqlite_") or t == "schema_migrations"
            or t == "task_fts" or t.startswith("task_fts_"))

old_t = {r[0] for r in dst.execute("SELECT name FROM sqlite_master WHERE type='table'")}
cur_t = {r[0] for r in src.execute("SELECT name FROM sqlite_master WHERE type='table'")}

moved, dropped_cols = [], 0
for t in sorted(old_t & cur_t):
    if skip(t):
        continue
    ocols, scols = cols(dst, t), cols(src, t)
    common = [c for c in ocols if c in scols]
    if not common:
        print(f"    跳过 {t}: 两边没有公共列")
        continue
    # 只搬两边都有的列。旧结构缺的那些（例如 tasks.nudge_enabled，
    # 0005 才加）本来就该缺——这正是「旧库」的定义。
    dropped_cols += len([c for c in scols if c not in ocols])
    dst.execute(f"INSERT OR REPLACE INTO {t}({','.join(common)}) "
                f"SELECT {','.join(common)} FROM s.{t}")
    moved.append(t)

dst.commit()
print("    已搬表:", ",".join(moved))
print(f"    丢弃的新增列共 {dropped_cols} 个（旧结构里确实没有）")
dst.execute("DETACH DATABASE s")
dst.close(); src.close()
PY

# 换库。先删主库旁边的 -wal/-shm：它们属于**原来那个库**，
# 留着会让新版把旧日志套到新主文件上，读到一半存在一半不存在的页。
checkpoint "$(winpath "$OLDDB")"
cp "$OLDDB" "$DATA/app.sqlite"
rm -f "$DATA/app.sqlite-wal" "$DATA/app.sqlite-shm"

AFTER_SIM=$(q "SELECT MAX(version) FROM schema_migrations")
check "伪造旧库的迁移版本" "$AFTER_SIM" "$PREV_VER"
check "backup_settings 不存在（真的是旧结构）" \
  "$(q "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='backup_settings'")" "0"
check "tasks.nudge_enabled 不存在（0005 的列）" \
  "$(q "SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name='nudge_enabled'")" "0"
check "旧库里的任务数" "$(q "SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL")" "$BEFORE_TASKS"
check "旧库里的工时数" "$(q "SELECT COUNT(*) FROM work_logs")" "$BEFORE_WORKLOGS"
check "旧库里的附件数" "$(q "SELECT COUNT(*) FROM attachments WHERE deleted_at IS NULL")" "$BEFORE_ATT"

say "换新版启动：应自动生成快照并补齐迁移"
: > "$serve_log"
start_srv && ok "升级后启动成功" || { bad "升级后启动失败"; sed -n '1,20p' "$serve_log"; }
grep -q '监听失败' "$serve_log" && { bad "端口被占用"; exit 1; }

AFTER_MIG=$(q "SELECT MAX(version) FROM schema_migrations")
check "升级后迁移版本补到 6" "$AFTER_MIG" "6"
check "backup_settings 已重建" \
  "$(q "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='backup_settings'")" "1"
check "tasks.nudge_enabled 已补上" \
  "$(q "SELECT COUNT(*) FROM pragma_table_info('tasks') WHERE name='nudge_enabled'")" "1"

say "核对数据一条不少"
check "升级后任务数" "$(q "SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL")" "$BEFORE_TASKS"
check "升级后项目数" "$(q "SELECT COUNT(*) FROM projects")" "$BEFORE_PROJECTS"
check "升级后工时数" "$(q "SELECT COUNT(*) FROM work_logs")" "$BEFORE_WORKLOGS"
check "升级后标签数" "$(q "SELECT COUNT(*) FROM labels")" "$BEFORE_LABELS"
check "任务标题未变" "$(q "SELECT title FROM tasks WHERE id='$TASK'")" "$BEFORE_TITLE"
check "附件记录仍在" "$(q "SELECT COUNT(*) FROM attachments WHERE deleted_at IS NULL")" "$BEFORE_ATT"
check "附件文件仍在" "$(att_files)" "$ATT_COUNT"
check "任务标签关联仍在" "$(q "SELECT COUNT(*) FROM task_labels")" "1"

say "迁移前快照：必须存在、能独立打开、内容与升级前一致"
SNAP_N=$(ls "$DATA/snapshots"/pre-migrate-*.sqlite 2>/dev/null | wc -l | tr -d ' ')
ge "快照份数" "$SNAP_N" "1"
SNAP=$(ls -t "$DATA/snapshots"/pre-migrate-*.sqlite 2>/dev/null | head -1)
if [ -n "$SNAP" ]; then
  ok "最新快照 $(basename "$SNAP")"
  # 快照必须正好落在「第一条待执行迁移之前」。文件名里的 before-NNNN
  # 是唯一能证明这一点的地方：拿错一份快照（例如上一次运行留下的）
  # 会让后面的回退验证全部建立在一个错误基准上，而它照样能绿。
  case "$(basename "$SNAP")" in
    *before-0005*) ok "快照取名在第一条待执行迁移（0005）之前" ;;
    *) bad "快照不是 before-0005：$(basename "$SNAP")" ;;
  esac
  # 快照应该是「迁移前」的状态，也就是迁移版本停在 4
  SNAP_MIG=$(python3 - "$(winpath "$SNAP")" <<'PY'
import sqlite3, sys
c = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
print(c.execute("SELECT MAX(version) FROM schema_migrations").fetchone()[0])
PY
)
  check "快照反映迁移前状态（版本 $PREV_VER）" "$SNAP_MIG" "$PREV_VER"
  SNAP_TASKS=$(python3 - "$(winpath "$SNAP")" <<'PY'
import sqlite3, sys
c = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
print(c.execute("SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL").fetchone()[0])
PY
)
  check "快照里的任务数" "$SNAP_TASKS" "$BEFORE_TASKS"
  INTEG=$(python3 - "$(winpath "$SNAP")" <<'PY'
import sqlite3, sys
c = sqlite3.connect(f"file:{sys.argv[1]}?mode=ro", uri=True)
print(c.execute("PRAGMA integrity_check").fetchone()[0])
PY
)
  check "快照完整性" "$INTEG" "ok"
else
  bad "没有找到迁移前快照"
fi

say "回退：用快照覆盖主库，旧版本程序可直接使用"
stop_srv
python3 - "$(winpath "$DATA/app.sqlite")" "$(winpath "$SNAP")" <<'PY'
import shutil, sys
shutil.copyfile(sys.argv[2], sys.argv[1])
print("    已用快照覆盖主库")
PY
rm -f "$DATA/app.sqlite-wal" "$DATA/app.sqlite-shm"
RB_MIG=$(q "SELECT MAX(version) FROM schema_migrations")
check "回退后迁移版本" "$RB_MIG" "$PREV_VER"
check "回退后任务仍在" "$(q "SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL")" "$BEFORE_TASKS"
check "回退后附件记录仍在" "$(q "SELECT COUNT(*) FROM attachments WHERE deleted_at IS NULL")" "$BEFORE_ATT"

# 回退后仍能启动（旧结构 + 新二进制会再次迁移，这正是「回退后再升级」的真实场景）
: > "$serve_log"
start_srv && ok "回退后启动成功（会重新迁移到 6）" || bad "回退后无法启动"
check "回退再启动后迁移版本" "$(q "SELECT MAX(version) FROM schema_migrations")" "6"
check "回退再启动后任务数" "$(q "SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL")" "$BEFORE_TASKS"
stop_srv

say "重复执行幂等性：没有 pending 迁移时不应再生成快照"
SNAP_BEFORE=$(ls "$DATA/snapshots"/pre-migrate-*.sqlite 2>/dev/null | wc -l | tr -d ' ')
: > "$serve_log"
start_srv >/dev/null 2>&1
stop_srv
SNAP_AFTER=$(ls "$DATA/snapshots"/pre-migrate-*.sqlite 2>/dev/null | wc -l | tr -d ' ')
check "无 pending 迁移时不新增快照" "$SNAP_AFTER" "$SNAP_BEFORE"

printf '\n\033[1m通过 %d，失败 %d\033[0m\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] || exit 1