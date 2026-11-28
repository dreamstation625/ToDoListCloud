#!/usr/bin/env bash
# 起一个干净的实例，跑阶段 2 验收，结束后收掉服务。
#
# 之所以把「起服务」和「跑验收」放进同一个脚本：后台子进程会在
# 启动它的 shell 退出时被回收，分两次执行会出现「验收跑到一半
# 服务已经没了，后面全是 000」的假故障。
set -u

BIN=${BIN:-/tmp/tdc-test.exe}
DATA=${DATA:-/tmp/tdc-e2e}
PORT=${PORT:-18080}

rm -rf "$DATA"
mkdir -p "$DATA"

echo "== 初始化实例 =="
TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username owner -password 'TestPassw0rd!' || exit 1

echo "== 启动服务（:$PORT）=="
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" \
  "$BIN" serve > "$DATA/serve.log" 2>&1 &
SERVE_PID=$!

cleanup() {
  kill "$SERVE_PID" 2>/dev/null
  wait "$SERVE_PID" 2>/dev/null
}
trap cleanup EXIT

# 等端口就绪。不用 sleep 硬等：数据库初始化慢一点就会误判。
for _ in $(seq 1 50); do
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

# 把实际使用的端口与数据目录一起传下去。
#
# 不传会怎样：verify-stage2.sh 有它自己的默认值（18080 / /tmp/tdc-e2e），
# 而本脚本听的是 $PORT / $DATA。两者在默认情况下恰好一致，所以单独跑
# 一直是对的；一旦有人（比如全量复测的编排）指定了别的 PORT/DATA，
# 验收脚本就会连错端口、把 cookie 写进一个不存在的目录——登录那一条
# 仍然是 201（那是真的），此后每条请求都不带 cookie，满屏「请先登录」。
# 一句话：「默认值相同」不是「参数已传递」，这是个只在非默认场景才炸的坑。
BASE="http://127.0.0.1:$PORT" WORK="$DATA" bash "$(dirname "$0")/verify-stage2.sh"
rc=$?

echo
echo "== 服务端日志（错误级别）=="
grep -iE '"level":"ERROR"|panic' "$DATA/serve.log" | head -20 || echo "（无错误）"

exit $rc