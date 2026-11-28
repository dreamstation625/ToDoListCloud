#!/usr/bin/env bash
# Windows x64 交付形态验收：按下载方的路径走一遍解压、初始化、启动、登录。
#
# 与 stage2/3 那些脚本的区别：这里**只依赖发行包里的东西**，不读仓库内的
# 源码与配置。AC-12 要验的是「发行物能不能用」，而不是「仓库能不能跑」——
# 后者一直是对的，前者曾经是缺的（包里只有一个裸二进制）。
set -u

WIN_TMP="${WIN_TMP:-/c/Users/dream/AppData/Local/Temp/tlc-dist-win}"
PKG="${1:?用法: verify-dist-windows.sh <zip 包>}"
PORT="${PORT:-18360}"

pass=0; fail=0
ok()  { pass=$((pass+1)); echo "  PASS  $1"; }
bad() { fail=$((fail+1)); echo "  FAIL  $1"; }

# Windows 路径给原生程序用时要用反斜杠形式的盘符路径，Git Bash 的
# /c/... 它们认不出来（会给 "系统找不到指定的路径"）。
winp() { command -v cygpath >/dev/null 2>&1 && cygpath -w "$1" || echo "$1"; }

cleanup() {
  if [ -n "${SRV_PID:-}" ]; then
    kill "$SRV_PID" 2>/dev/null
    wait "$SRV_PID" 2>/dev/null
  fi
}
trap cleanup EXIT

echo "########## 发行包内容 ##########"
[ -f "$PKG" ] || { echo "找不到包 $PKG" >&2; exit 1; }
echo "包：$PKG  ($(ls -lh "$PKG" | awk '{print $5}'))"

rm -rf "$WIN_TMP"
mkdir -p "$WIN_TMP"
python3 - "$(winp "$PKG")" "$(winp "$WIN_TMP")" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as z:
    names = z.namelist()
    print("  成员:", sorted(names))
    z.extractall(sys.argv[2])
PY

for f in todolistcloud.exe README.md LICENSE config.env.example openapi.yaml; do
  [ -s "$WIN_TMP/$f" ] && ok "包内有 $f" || bad "包内缺 $f"
done

echo
echo "########## 独立启动（不依赖仓库）##########"
EXE="$WIN_TMP/todolistcloud.exe"
"$EXE" version > /tmp/tlc-win-ver.txt 2>&1 && ok "version 可执行" || bad "version 失败"
sed 's/^/        /' /tmp/tlc-win-ver.txt | head -3

DATA="$WIN_TMP/data"
rm -rf "$DATA"
TODOLIST_DATA_DIR="$(winp "$DATA")" "$EXE" init-user -username owner -password 'TestPassw0rd!' > /tmp/tlc-win-init.txt 2>&1 \
  && ok "init-user 成功" || { bad "init-user 失败"; sed 's/^/        /' /tmp/tlc-win-init.txt; }

for d in attachments backups logs preview-cache snapshots tmp; do
  [ -d "$DATA/$d" ] && ok "数据子目录 $d 已建" || bad "数据子目录 $d 缺失"
done
[ -f "$DATA/app.sqlite" ] && ok "app.sqlite 已建" || bad "app.sqlite 缺失"

INBOX=$(sed -n 's/.*收件箱 ID \([A-Za-z0-9_-]*\).*/\1/p' /tmp/tlc-win-init.txt | head -1)
[ -n "$INBOX" ] && ok "初始化输出了收件箱 ID（$INBOX）" || bad "初始化未输出收件箱 ID"

TODOLIST_DATA_DIR="$(winp "$DATA")" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  "$EXE" serve > "$WIN_TMP/serve.log" 2>&1 &
SRV_PID=$!

ready=0
for _ in $(seq 1 60); do
  if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz"; then ready=1; break; fi
  sleep 0.2
done
[ "$ready" = 1 ] && ok "healthz 200" || { bad "服务未就绪"; tail -20 "$WIN_TMP/serve.log"; }

[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/api/v1/me")" = "401" ] \
  && ok "未登录 /api/v1/me 401" || bad "未登录未拒绝"
[ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$PORT/")" = "200" ] \
  && ok "根路径 200（界面已嵌入）" || bad "根路径非 200"

echo
echo "########## 登录与数据面 ##########"
JAR="$WIN_TMP/ck.txt"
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
  -d '{"title":"Windows 发行包验收"}' "http://127.0.0.1:$PORT/api/v1/tasks")
TID=$(echo "$t" | python3 -c 'import json,sys;print(json.load(sys.stdin).get("id",""))' 2>/dev/null)
[ -n "$TID" ] && ok "建任务成功（$TID）" || bad "建任务失败: $t"

echo
echo "########## OpenAPI 与示例可调用 ##########"
spec_code=$(curl -s -o "$WIN_TMP/spec.yaml" -w '%{http_code}' -b "$JAR" "http://127.0.0.1:$PORT/api/v1/openapi.yaml")
[ "$spec_code" = "200" ] && ok "OpenAPI 可取（200）" || bad "OpenAPI 返回 $spec_code"
if [ -s "$WIN_TMP/spec.yaml" ]; then
  # 包里那份应当与运行中接口返回的完全一致——它们来自同一个 go:embed。
  if diff -q "$WIN_TMP/openapi.yaml" "$WIN_TMP/spec.yaml" >/dev/null 2>&1; then
    ok "包内 openapi.yaml 与接口返回一致"
  else
    bad "包内 openapi.yaml 与接口返回不一致"
  fi
fi

# 用规范里的示例真的发一次请求。字段名写错会因 DisallowUnknownFields 变 400。
ex_code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" -X POST \
  -H 'Content-Type: application/json' -H "X-CSRF-Token: $CSRF" \
  -d '{"title":"照文档示例建的任务"}' "http://127.0.0.1:$PORT/api/v1/tasks")
[ "$ex_code" = "201" ] && ok "按文档示例调用成功（201）" || bad "按文档示例调用返回 $ex_code"

echo
echo "########## 结束后清理 ##########"
cleanup
sleep 1
[ "$(curl -s -o /dev/null -w '%{http_code}' --max-time 1 "http://127.0.0.1:$PORT/healthz")" = "000" ] \
  && ok "服务已停止（端口释放）" || bad "服务仍在监听"

echo
echo "===== 汇总：$pass 通过 / $fail 失败 ====="
[ "$fail" -eq 0 ] || exit 1