#!/usr/bin/env bash
# 验证 TODOLIST_SECURE_COOKIE 的旧布尔写法仍被正确解释。
#
# 旧部署脚本里写的是 true/false，新语义下 true 等于 always、false 等于 never。
# 这条兼容必须实测：升级后线上实例的行为不能因为改了变量语义就悄悄变化。
set -u

BIN=${BIN:-build/tdc.exe}
DATA=${DATA:-/tmp/tdc-e2e-legacy}
PORT=${PORT:-18092}
BASE="http://127.0.0.1:$PORT"
PASS='TestPassw0rd!'

if [ ! -x "$BIN" ]; then echo "找不到可执行文件：$BIN"; exit 1; fi

pass=0; fail=0
ck() {
  local label=$1 got=$2 want=$3
  if [ "$got" = "$want" ]; then pass=$((pass+1)); echo "PASS  $label"
  else fail=$((fail+1)); echo "FAIL  $label  — got [$got] want [$want]"; fi
}
has() { case "$1" in *"$2"*) echo 1 ;; *) echo 0 ;; esac; }

# run_case <变量值> <标签> <期望的 Cookie 名> <期望是否带 Secure>
run_case() {
  local val=$1 label=$2 want_name=$3 want_secure=$4
  rm -rf "$DATA"; mkdir -p "$DATA"
  TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username owner -password "$PASS" >/dev/null || return

  local pid
  TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
    TODOLIST_SECURE_COOKIE="$val" \
    "$BIN" serve > "$DATA/serve.log" 2>&1 &
  pid=$!
  for _ in $(seq 1 60); do
    if curl -s -o /dev/null --max-time 1 "$BASE/healthz"; then break; fi
    sleep 0.2
  done

  local h="$DATA/h.txt"
  curl -s -D "$h" -o /dev/null -H 'Content-Type: application/json' \
    -d "{\"username\":\"owner\",\"password\":\"$PASS\"}" "$BASE/api/v1/sessions"

  local sc
  sc=$(grep -i "^set-cookie: $want_name=" "$h" | head -1)
  echo "-- $label（TODOLIST_SECURE_COOKIE=$val）"
  ck "  名字为 $want_name" "$([ -n "$sc" ] && echo 1 || echo 0)" 1
  ck "  Secure 期望 $want_secure" "$(has "$sc" 'Secure')" "$want_secure"

  kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null
}

echo "== 旧写法兼容 =="
run_case "true"  "旧 true → always（强制带 Secure）" "__Host-tdc_session" 1
run_case "false" "旧 false → never（强制不带）"      "tdc_session"         0

echo
echo "== 新写法 =="
run_case "always" "always" "__Host-tdc_session" 1
run_case "never"  "never"  "tdc_session"         0
run_case "auto"   "auto（HTTP 下不带）" "tdc_session" 0

echo
echo "== 打错字回落 auto 而非 true =="
run_case "yes-please" "无法识别的值" "tdc_session" 0

echo
echo "通过 $pass 项，失败 $fail 项"
[ "$fail" -eq 0 ]