#!/usr/bin/env bash
# Linux x64 交付形态验收：在真实 Linux 主机上按下载方的方式走一遍。
#
# 这个脚本刻意**不使用仓库里的任何东西**：它只解压发行包、只用包里带的
# 二进制和配置示例。理由与 AC-12 的原文一致——要验的是「发行物能不能用」，
# 而不是「仓库能不能跑」。后者一直是绿的，前者曾经是缺的。
#
# 用法（在 Linux 目标机上）：
#   ./verify-dist-linux.sh <tar.gz 包> [数据目录] [端口]
#
# 也可以从开发机远程驱动：
#   scp 包与脚本到目标机后 ssh 执行。scripts/verify-dist-three-forms.sh
#   就是这么用的。
set -u

PKG="${1:?用法: verify-dist-linux.sh <tar.gz> [数据目录] [端口]}"
DATA="${2:-/tmp/tlc-dist-linux-data}"
PORT="${3:-18361}"
WORK="${WORK:-/tmp/tlc-dist-linux}"

pass=0; fail=0
ok()  { pass=$((pass+1)); echo "  PASS  $1"; }
bad() { fail=$((fail+1)); echo "  FAIL  $1"; }

SRV_PID=""
cleanup() {
  if [ -n "$SRV_PID" ]; then
    kill "$SRV_PID" 2>/dev/null
    wait "$SRV_PID" 2>/dev/null
  fi
}
trap cleanup EXIT

echo "########## 解压发行包 ##########"
[ -f "$PKG" ] || { echo "找不到包 $PKG" >&2; exit 1; }
echo "包：$PKG  ($(ls -lh "$PKG" | awk '{print $5}'))"

rm -rf "$WORK" && mkdir -p "$WORK"
tar -xzf "$PKG" -C "$WORK" || { echo "解压失败" >&2; exit 1; }

for f in todolistcloud README.md LICENSE config.env.example openapi.yaml; do
  [ -s "$WORK/$f" ] && ok "包内有 $f" || bad "包内缺 $f"
done

echo
echo "########## 执行位（最关键的一条）##########"
# 这一条不是形式检查。Windows 上打的 tar.gz 曾把二进制写成 0644，
# 解压后 ./todolistcloud 直接 Permission denied，而包本身「内容齐全」。
mode=$(stat -c '%a' "$WORK/todolistcloud" 2>/dev/null || stat -f '%Lp' "$WORK/todolistcloud")
case "$mode" in
  *[1357]) ok "二进制可执行（mode=$mode）" ;;
  *) bad "二进制不可执行（mode=$mode），解压后 ./todolistcloud 会 Permission denied" ;;
esac

echo
echo "########## 独立启动（只用包里的东西）##########"
EXE="$WORK/todolistcloud"
ver=$("$EXE" version 2>&1) && ok "version 可执行" || bad "version 失败"
echo "$ver" | sed 's/^/        /' | head -2

rm -rf "$DATA"
TODOLIST_DATA_DIR="$DATA" "$EXE" init-user -username owner -password 'TestPassw0rd!' \
  > "$WORK/init.log" 2>&1 && ok "init-user 成功" || { bad "init-user 失败"; sed 's/^/        /' "$WORK/init.log"; }

for d in attachments backups logs preview-cache snapshots tmp; do
  [ -d "$DATA/$d" ] && ok "数据子目录 $d 已建" || bad "数据子目录 $d 缺失"
done
[ -f "$DATA/app.sqlite" ] && ok "app.sqlite 已建" || bad "app.sqlite 缺失"

INBOX=$(sed -n 's/.*收件箱 ID \([A-Za-z0-9_-]*\).*/\1/p' "$WORK/init.log" | head -1)
[ -n "$INBOX" ] && ok "初始化输出了收件箱 ID（$INBOX）" || bad "初始化未输出收件箱 ID"

TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  "$EXE" serve > "$WORK/serve.log" 2>&1 &
SRV_PID=$!

ready=0
for _ in $(seq 1 80); do
  if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz"; then ready=1; break; fi
  sleep 0.2
done
[ "$ready" = 1 ] && ok "healthz 200" || { bad "服务未就绪"; tail -20 "$WORK/serve.log"; }

[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/api/v1/me")" = "401" ] \
  && ok "未登录 /api/v1/me 401" || bad "未登录未拒绝"
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/")" = "200" ] \
  && ok "根路径 200（界面已嵌入）" || bad "根路径非 200"

echo
echo "########## 登录与数据面 ##########"
JAR="$WORK/ck.txt"
code=$(curl -s -o /dev/null -w '%{http_code}' -c "$JAR" -X POST \
  -H 'Content-Type: application/json' \
  -d '{"username":"owner","password":"TestPassw0rd!"}' \
  "http://127.0.0.1:$PORT/api/v1/sessions")
[ "$code" = "201" ] && ok "登录 201" || bad "登录返回 $code"

CSRF=$(sed -n 's/.*tdc_csrf[[:space:]]*//p' "$JAR" | tail -1 | tr -d '\r')

me=$(curl -s -b "$JAR" "http://127.0.0.1:$PORT/api/v1/me")
echo "$me" | grep -q '"username"' && ok "/api/v1/me 200 且含用户" || bad "/api/v1/me 异常: $me"

proj=$(curl -s -b "$JAR" "http://127.0.0.1:$PORT/api/v1/projects")
echo "$proj" | grep -q "$INBOX" && ok "项目树含初始化时的收件箱（ID 一致）" || bad "收件箱 ID 不一致"

t=$(curl -s -b "$JAR" -X POST -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"title":"Linux 发行包验收"}' "http://127.0.0.1:$PORT/api/v1/tasks")
TID=$(echo "$t" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("id",""))' 2>/dev/null)
[ -n "$TID" ] && ok "建任务成功（$TID）" || bad "建任务失败: $t"

echo
echo "########## OpenAPI ##########"
spec_code=$(curl -s -o "$WORK/spec.yaml" -w '%{http_code}' -b "$JAR" "http://127.0.0.1:$PORT/api/v1/openapi.yaml")
[ "$spec_code" = "200" ] && ok "OpenAPI 可取（200）" || bad "OpenAPI 返回 $spec_code"
if [ -s "$WORK/spec.yaml" ]; then
  if diff -q "$WORK/openapi.yaml" "$WORK/spec.yaml" >/dev/null 2>&1; then
    ok "包内 openapi.yaml 与接口返回一致"
  else
    bad "包内 openapi.yaml 与接口返回不一致"
  fi
fi

ex_code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -X POST \
  -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"title":"照文档示例建的任务"}' "http://127.0.0.1:$PORT/api/v1/tasks")
[ "$ex_code" = "201" ] && ok "按文档示例调用成功（201）" || bad "按文档示例调用返回 $ex_code"

echo
echo "########## 升级后数据保留（AC-12 明确要求）##########"
# 这里模拟的是「同一份数据目录换一个新版本二进制」。版本号在这个测试里
# 不变，所以迁移列表没有差异——真正验的是「换二进制不会丢数据、不会重复
# 迁移、旧账号仍能登录」。带 pending 迁移的升级路径由 verify-upgrade.sh
# 专门覆盖（它会伪造一个旧版本库），两者互补。
before=$(python3 - "$DATA/app.sqlite" <<'PY'
import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
print(c.execute("select count(*) from tasks").fetchone()[0],
      c.execute("select count(*) from users").fetchone()[0],
      c.execute("select count(*) from projects").fetchone()[0])
c.close()
PY
)
ok "升级前数据：tasks/users/projects = $before"

cleanup; SRV_PID=""

cp -f "$WORK/todolistcloud" "$WORK/todolistcloud.new"
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  "$WORK/todolistcloud.new" serve > "$WORK/serve2.log" 2>&1 &
SRV_PID=$!
ready=0
for _ in $(seq 1 80); do
  if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz"; then ready=1; break; fi
  sleep 0.2
done
[ "$ready" = 1 ] && ok "换二进制后服务正常启动" || { bad "换二进制后启动失败"; tail -20 "$WORK/serve2.log"; }

after=$(python3 - "$DATA/app.sqlite" <<'PY'
import sqlite3, sys
c = sqlite3.connect(sys.argv[1])
print(c.execute("select count(*) from tasks").fetchone()[0],
      c.execute("select count(*) from users").fetchone()[0],
      c.execute("select count(*) from projects").fetchone()[0])
c.close()
PY
)
[ "$before" = "$after" ] && ok "升级后数据一条不少（$after）" || bad "升级后数据变化：$before → $after"

code=$(curl -s -o /dev/null -w '%{http_code}' -c "$WORK/ck2.txt" -X POST \
  -H 'Content-Type: application/json' \
  -d '{"username":"owner","password":"TestPassw0rd!"}' \
  "http://127.0.0.1:$PORT/api/v1/sessions")
[ "$code" = "201" ] && ok "升级后原账号仍能登录" || bad "升级后登录返回 $code"

n=$(curl -s -b "$WORK/ck2.txt" "http://127.0.0.1:$PORT/api/v1/tasks" \
  | python3 -c 'import json,sys;print(len(json.load(sys.stdin).get("items",[])))' 2>/dev/null)

# 与升级前的**实际**条数比，不要写死。
#
# 第一版这里写的是 `[ "$n" = "1" ]`——因为当时脑子里只有「我建了一条任务」。
# 实际脚本前面为了验示例可调用又建了第二条，于是这一条在所有其它断言都
# 通过的情况下无端变红。写死期望值在数据驱动的检查里几乎总是错的：
# 让期望值来自同一份数据在改动前的快照，断言才真的在验「有没有丢」。
want_n=$(echo "$before" | awk '{print $1}')
[ "$n" = "$want_n" ] && ok "升级后 API 仍能读回全部 $want_n 条任务" \
  || bad "升级后 API 返回 $n 条任务，升级前为 $want_n 条"

echo
echo "========== 汇总：$pass 通过 / $fail 失败 =========="
[ "$fail" -eq 0 ] || exit 1