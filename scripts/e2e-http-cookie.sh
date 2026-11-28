#!/usr/bin/env bash
# 验证「不限制 HTTPS」：同一个二进制，纯 HTTP 与「反代声明 HTTPS」两种
# 访问方式各自拿到正确的 Cookie，且会话都能留住。
#
# 用法：BIN=build/tdc.exe scripts/e2e-http-cookie.sh
set -u

BIN=${BIN:-build/tdc.exe}
DATA=${DATA:-/tmp/tdc-e2e-http}
PORT=${PORT:-18091}
BASE="http://127.0.0.1:$PORT"
USER_NAME=owner
PASS='TestPassw0rd!'

if [ ! -x "$BIN" ]; then
  echo "找不到可执行文件：$BIN"
  exit 1
fi

rm -rf "$DATA"
mkdir -p "$DATA"

"$BIN" init-user 2>/dev/null >/dev/null
TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username "$USER_NAME" -password "$PASS" >/dev/null || exit 1

# 关键：不设 TODOLIST_SECURE_COOKIE，走默认 auto。
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  TODOLIST_TRUST_PROXY=true \
  "$BIN" serve > "$DATA/serve.log" 2>&1 &
SERVE_PID=$!

cleanup() {
  kill "$SERVE_PID" 2>/dev/null
  wait "$SERVE_PID" 2>/dev/null
}
trap cleanup EXIT

for _ in $(seq 1 60); do
  if curl -s -o /dev/null --max-time 1 "$BASE/healthz"; then break; fi
  sleep 0.2
done
if ! curl -s -o /dev/null --max-time 2 "$BASE/healthz"; then
  echo "服务未启动，日志："
  cat "$DATA/serve.log"
  exit 1
fi

pass=0
fail=0
ck() {
  local label=$1 got=$2 want=$3
  if [ "$got" = "$want" ]; then
    pass=$((pass + 1)); echo "PASS  $label"
  else
    fail=$((fail + 1)); echo "FAIL  $label  — got [$got] want [$want]"
  fi
}
has() { case "$1" in *"$2"*) echo 1 ;; *) echo 0 ;; esac; }

echo "== 场景 1：纯 HTTP 直连（无任何代理头）=="
H1="$DATA/h1.txt"
curl -s -D "$H1" -o /dev/null -c "$DATA/jar1" -H 'Content-Type: application/json' \
  -d "{\"username\":\"$USER_NAME\",\"password\":\"$PASS\"}" "$BASE/api/v1/sessions"
SC1=$(grep -i '^set-cookie: tdc_session=' "$H1" | head -1)
ck "HTTP 下发 tdc_session" "$([ -n "$SC1" ] && echo 1 || echo 0)" 1
ck "HTTP Cookie 不带 Secure" "$(has "$SC1" 'Secure')" 0
ck "HTTP 不下发 __Host- 前缀 Cookie" \
   "$(grep -ci 'set-cookie: __Host-' "$H1")" 0
ck "HTTP 响应无 HSTS" "$(grep -ci 'strict-transport-security' "$H1")" 0
ck "HTTP 登录后 /api/v1/me 为 200" \
   "$(curl -s -o /dev/null -w '%{http_code}' -b "$DATA/jar1" "$BASE/api/v1/me")" 200

echo
echo "== 场景 2：反代声明 X-Forwarded-Proto: https =="
H2="$DATA/h2.txt"
curl -s -D "$H2" -o /dev/null -c "$DATA/jar2" \
  -H 'X-Forwarded-Proto: https' \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$USER_NAME\",\"password\":\"$PASS\"}" "$BASE/api/v1/sessions"
SC2=$(grep -i '^set-cookie: __Host-tdc_session=' "$H2" | head -1)
ck "HTTPS 下发 __Host-tdc_session" "$([ -n "$SC2" ] && echo 1 || echo 0)" 1
ck "HTTPS Cookie 带 Secure" "$(has "$SC2" 'Secure')" 1
ck "HTTPS 下发 HSTS" "$(grep -ci 'strict-transport-security' "$H2")" 1
ck "HTTPS 登录后 /api/v1/me 为 200" \
   "$(curl -s -o /dev/null -w '%{http_code}' -b "$DATA/jar2" \
       -H 'X-Forwarded-Proto: https' "$BASE/api/v1/me")" 200

echo
echo "== 场景 3：两种 Cookie 名字都能被读取 =="
# 手工把 HTTPS 那次拿到的 __Host- Cookie 送给一个纯 HTTP 请求，
# 模拟「先在反代下登录，随后改直连」的切换过程。
TK=$(awk '/__Host-tdc_session/ {print $7}' "$DATA/jar2" | tail -1)
ck "切换后仍能识别会话" \
   "$(curl -s -o /dev/null -w '%{http_code}' \
       -H "Cookie: __Host-tdc_session=$TK" "$BASE/api/v1/me")" 200

echo
echo "== 场景 4：退出登录能清掉两种名字 =="
H4="$DATA/h4.txt"
curl -s -D "$H4" -o /dev/null -X DELETE -b "$DATA/jar1" \
  -H "X-CSRF-Token: $(awk '/tdc_csrf/ {print $7}' "$DATA/jar1" | tail -1)" \
  "$BASE/api/v1/sessions/current"
ck "清除 tdc_session" "$(grep -ci 'set-cookie: tdc_session=;' "$H4")" 1
ck "清除 __Host-tdc_session" "$(grep -ci 'set-cookie: __Host-tdc_session=;' "$H4")" 1
ck "退出后 /api/v1/me 为 401" \
   "$(curl -s -o /dev/null -w '%{http_code}' -b "$DATA/jar1" "$BASE/api/v1/me")" 401

echo
echo "通过 $pass 项，失败 $fail 项"
[ "$fail" -eq 0 ]