#!/usr/bin/env bash
# 在真实容器里验证 Office 三类文件的在线预览。
#
# 为什么需要单独一个脚本：
#   本机很可能装不上 LibreOffice（Windows 上 MSI 安装强制要求管理员权限，
#   非交互会话里 UAC 弹不出来，实测 msiexec 会卡在 0.06s CPU 不动）。
#   容器里装 LibreOffice 没有这个限制，而且这正是正式部署形态——
#   在 Windows 上装的 LibreOffice 转出来的 PDF，不能代表 Alpine 容器里
#   的表现（字体、度量、渲染后端都不同）。
#
# 用法：
#   scripts/verify-office-docker.sh
#   # 只跑接口断言（不跑界面）：
#   UI=0 scripts/verify-office-docker.sh
#
# 前置：docker 可用，bin/todolistcloud-linux-amd64 已构建（scripts/build.sh linux）。
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

IMAGE=${IMAGE:-todolistcloud:office-test}
CONTAINER=${CONTAINER:-tdc-office-test}
PORT=${PORT:-18090}
BIN=bin/todolistcloud-linux-amd64
KEEP=${KEEP:-0}

fail() { echo "失败：$*" >&2; exit 1; }

command -v docker >/dev/null 2>&1 || fail "找不到 docker。装好 Docker Desktop 后重试；不想装就在有管理员权限的终端里装本机 LibreOffice，然后直接跑 scripts/run-stage3-acceptance.sh"
[ -f "$BIN" ] || fail "缺 $BIN。先跑：./scripts/build.sh linux"

cleanup() {
  if [ "$KEEP" = "1" ]; then
    echo "KEEP=1，保留容器 $CONTAINER（端口 $PORT）"
    return
  fi
  docker rm -f "$CONTAINER" >/dev/null 2>&1
}
trap cleanup EXIT

echo "== 构建镜像（首次会拉 LibreOffice，约需几分钟）=="
# SKIP_BUILD=1 时直接用已有镜像。
#
# 需要这一条的实际场景：Alpine 官方源在某些网络下极慢（实测 8 秒才拿到
# APKINDEX，装完 284 个包要十几分钟），本地往往先用换源的临时 Dockerfile
# 建好一次，之后只想反复跑断言。每次都重建既慢又让「验证」变成「等下载」。
if [ "${SKIP_BUILD:-0}" = "1" ]; then
  docker image inspect "$IMAGE" >/dev/null 2>&1 \
    || fail "SKIP_BUILD=1 但镜像 $IMAGE 不存在；先不带 SKIP_BUILD 跑一次"
  echo "跳过构建，使用已有镜像 $IMAGE"
else
  docker build -f Dockerfile.office -t "$IMAGE" . || fail "镜像构建失败"
fi

echo
echo "== 启动容器 =="
docker rm -f "$CONTAINER" >/dev/null 2>&1
docker run -d --name "$CONTAINER" \
  -p "127.0.0.1:$PORT:8080" \
  "$IMAGE" >/dev/null || fail "容器启动失败"
# 不再传 TODOLIST_SECURE_COOKIE=false：默认的 auto 策略会按请求协议
# 自行判断，纯 HTTP 下本来就写非 Secure 的 Cookie。

# 等健康检查。容器里首次启动要初始化数据库，给足时间。
for _ in $(seq 1 90); do
  if curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz"; then break; fi
  sleep 1
done
if ! curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$PORT/healthz"; then
  echo "容器未就绪，日志："
  docker logs "$CONTAINER" 2>&1 | tail -40
  exit 1
fi

echo "== 初始化账号 =="
# 用绝对路径，不写 `./todolistcloud`。
#
# 镜像的 WORKDIR 是 /data（数据卷），二进制在 /usr/local/bin——
# 写相对路径会得到
#   OCI runtime exec failed: exec: "./todolistcloud": stat ./todolistcloud:
#   no such file or directory
# 错误信息看着像镜像里没装二进制，实际只是工作目录不对。
docker exec "$CONTAINER" /usr/local/bin/todolistcloud init-user \
  -username owner -password 'TestPassw0rd!' \
  || fail "初始化账号失败"

echo
echo "== 确认实例真的启用了 Office 预览 =="
# 这一步是整件事的前提：镜像里装了 LibreOffice，但探测失败时会静默退回
# Nop，然后就变成"跑了半天全绿，其实压根没测转换"。
meta=$(curl -s "http://127.0.0.1:$PORT/api/v1/meta")
case "$meta" in
  *'"officePreview":true'*)
    echo "PASS  容器内已启用 Office 预览"
    ;;
  *)
    echo "FAIL  officePreview 不为 true：$meta"
    echo "容器日志："
    docker logs "$CONTAINER" 2>&1 | tail -30
    exit 1
    ;;
esac

echo
echo "== 转换器就绪情况 =="
docker logs "$CONTAINER" 2>&1 | grep -i "转换器" || true

echo
echo "########## 接口断言 ##########"
BASE="http://127.0.0.1:$PORT" bash scripts/verify-stage3.sh
rc=$?

if [ "${UI:-1}" = "1" ]; then
  echo
  echo "########## 界面断言 ##########"
  if command -v node >/dev/null 2>&1; then
    SHOTS=${SHOTS:-build/office-shots}
    mkdir -p "$SHOTS"
    node tools/verify-stage3-ui.mjs "http://127.0.0.1:$PORT" "$SHOTS" || rc=1
    echo "截图：$SHOTS"
  else
    echo "跳过：找不到 node"
  fi
fi

echo
echo "== 容器错误日志 =="
# 先取到变量里再判断，不要直接 `if grep ... | head`。
#
# `head` 会提前关闭管道，grep 收到 EPIPE 后以非零退出——于是**即使日志
# 里真有错误**，`if` 也可能走进 else 分支，把错误当成"无错误"。
# 反过来，`grep` 零匹配本身也返回 1，这时 `if` 进 else、打印"（无错误）"，
# 看着是对的——但只要中间有 head，管道的退出码取的是最后一个命令，
# 判断依据就变得不可靠了。
# 这里用命令替换把输出抓住，再用 `[ -n ]` 判断，语义明确。
errlog=$(docker logs "$CONTAINER" 2>&1 | grep -iE '"level":"ERROR"|panic' | head -20 || true)
if [ -n "$errlog" ]; then
  echo "$errlog"
  rc=1
else
  echo "（无错误）"
fi

exit $rc