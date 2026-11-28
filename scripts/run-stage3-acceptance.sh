#!/usr/bin/env bash
# 起一个干净的实例，跑阶段 3 验收，结束后收掉服务。
#
# 之所以把「起服务」和「跑断言」放进同一个脚本：后台子进程会在启动
# 它的 shell 退出时被回收，分两次执行会出现「验收跑到一半服务已经
# 没了，后面全是 000」的假故障。阶段 2 已经踩过这个坑。
#
# 用法：
#   BIN=build/tdc.exe scripts/run-stage3-acceptance.sh
#   # 想同时跑界面验证（需要本机 Chrome）：
#   UI=1 BIN=build/tdc.exe scripts/run-stage3-acceptance.sh
set -u

BIN=${BIN:-/tmp/tdc-test.exe}
DATA=${DATA:-/tmp/tdc-stage3}
PORT=${PORT:-18083}
UI=${UI:-0}

if [ ! -x "$BIN" ]; then
  echo "找不到可执行文件：$BIN"
  echo "先编译：go build -o build/tdc.exe ./cmd/todolistcloud"
  exit 1
fi

rm -rf "$DATA"
mkdir -p "$DATA"

echo "== 初始化实例 =="
TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username owner -password 'TestPassw0rd!' || exit 1

echo "== 启动服务（:$PORT）=="
# 不设 TODOLIST_SECURE_COOKIE：验证默认的 auto 策略在纯 HTTP 下
# 也能让浏览器/curl 正常保留会话 Cookie，无需额外配置。
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  "$BIN" serve > "$DATA/serve.log" 2>&1 &
SERVE_PID=$!

cleanup() {
  kill "$SERVE_PID" 2>/dev/null
  wait "$SERVE_PID" 2>/dev/null
}
trap cleanup EXIT

# 等端口就绪。不用固定 sleep：数据库初始化慢一点就会误判成「服务没起来」。
for _ in $(seq 1 60); do
  if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz"; then
    break
  fi
  sleep 0.2
done

if ! curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$PORT/healthz"; then
  echo "服务未能启动，日志："
  cat "$DATA/serve.log"
  exit 1
fi
echo "== 服务已就绪 =="
echo

rc=0

echo "########## 接口断言 ##########"
BASE="http://127.0.0.1:$PORT" bash "$(dirname "$0")/verify-stage3.sh"
[ $? -ne 0 ] && rc=1

if [ "$UI" = "1" ]; then
  echo
  echo "########## 界面断言（真实浏览器） ##########"
  # 界面验证走 CDP 直连 Chrome：本机 agent-browser 的 daemon 连续调用
  # 会被卡死（eval/snapshot 全部 SIGTERM 超时），排查界面问题时它反而
  # 制造假故障。
  NODE=${NODE:-node}
  SCRIPT="$(dirname "$0")/../tools/verify-stage3-ui.mjs"
  if [ -f "$SCRIPT" ]; then
    SHOTS=${SHOTS:-$DATA/shots}
    mkdir -p "$SHOTS"
    "$NODE" "$SCRIPT" "http://127.0.0.1:$PORT" "$SHOTS"
    [ $? -ne 0 ] && rc=1
    echo "截图：$SHOTS"
  else
    echo "跳过：找不到 $SCRIPT"
    rc=1
  fi
fi

echo
echo "== 服务端错误日志 =="
if grep -iE '"level":"ERROR"|panic' "$DATA/serve.log" | head -20; then
  rc=1
else
  echo "（无错误）"
fi

exit $rc