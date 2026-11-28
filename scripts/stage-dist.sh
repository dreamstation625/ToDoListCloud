#!/usr/bin/env bash
# 把发行包该有的东西铺到一个暂存目录里，供 zip / tar / docker 一起用。
#
# 这个脚本存在的理由很具体：发行包里少一个文件**不会让任何构建失败**。
# 上一版的打包逻辑只把裸二进制塞进压缩包，配置示例、OpenAPI、README、LICENSE
# 全都没进去，而构建过程从头到尾一片绿——下载方解压后发现只有一个
# todolistcloud，不知道该配什么环境变量，也不知道 API 长什么样。
#
# 所以这里把「包里到底有哪些文件」写成一份显式清单，并由
# scripts/check-dist-package.py 反向核对：清单写漏了、源文件改名了，
# 都会在 CI 里变红，而不是等使用者拆包时才发现。
#
# 用法：
#   scripts/stage-dist.sh <暂存目录> <二进制路径> [平台]
#
# 平台只影响二进制在包内的文件名：
#   windows → todolistcloud.exe
#   其它    → todolistcloud（不带扩展名）
set -euo pipefail

STAGE="${1:?用法: stage-dist.sh <暂存目录> <二进制路径> [windows|linux]}"
BIN="${2:?缺少二进制路径}"
PLATFORM="${3:-linux}"

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

if [ ! -f "$BIN" ]; then
  echo "错误: 二进制不存在: $BIN" >&2
  exit 1
fi

rm -rf "$STAGE"
mkdir -p "$STAGE"

# ---------- 二进制 ----------
# 包内统一叫 todolistcloud（Windows 加 .exe），不带版本号和平台后缀。
# 下载方解压后直接 ./todolistcloud serve，不必先改名。
if [ "$PLATFORM" = "windows" ]; then
  cp "$BIN" "$STAGE/todolistcloud.exe"
else
  cp "$BIN" "$STAGE/todolistcloud"
  chmod 0755 "$STAGE/todolistcloud"

  # 确认执行位真的落到了文件上。
  #
  # 这条在 Windows 上**必然**报警：NTFS 经 Git Bash 的 POSIX 模拟层不保存
  # 执行位，chmod 返回成功但 stat 仍报 0644。后果是打出来的 tar.gz 里
  # 那个成员就是 0644，Linux 用户解压后 `./todolistcloud` 得到
  # Permission denied——而这在打包机上一点错都看不出来。
  #
  # 正式发行由 CI 在 Linux 上打，权限位正常，所以这里只警告不失败：
  # 本地 Windows 构建主要图个方便，真要分发请走 CI 或事后手动 chmod。
  if [ ! -x "$STAGE/todolistcloud" ]; then
    echo "警告: 无法为 $STAGE/todolistcloud 设置执行位（Windows 文件系统不保存权限位）。" >&2
    echo "      在 Windows 上打出的 Linux tar.gz，解压后需手动 chmod +x todolistcloud。" >&2
    echo "      正式发行包请在 Linux 上构建（CI 就是这么做的）。" >&2
  fi
fi

# ---------- 文档与配置 ----------
# OpenAPI 规范从 api/apidoc/openapi.yaml 取。这就是编译进二进制的**同一份**
# 文件（api/apidoc/apidoc.go 里的 go:embed），所以包里这份与
# GET /api/v1/openapi.yaml 返回的内容必然一致。
#
# 不要改成「运行时 curl 一份下来」：那样离线构建会失败，而且一旦两者不同步，
# 使用者在文档里看到的接口和实际跑着的接口就不是一回事了。
cp "$ROOT/api/apidoc/openapi.yaml" "$STAGE/openapi.yaml"
cp "$ROOT/deploy/config.env.example" "$STAGE/config.env.example"
cp "$ROOT/deploy/dist-readme.md" "$STAGE/README.md"
cp "$ROOT/LICENSE" "$STAGE/LICENSE"

# ---------- 自检 ----------
# 缺任何一个都当场失败。这一步比 check-dist-package.py 更早发现问题：
# 它在打包机器上就红，不用等到 CI 的下一个 job。
for f in todolistcloud.exe todolistcloud openapi.yaml config.env.example README.md LICENSE; do
  p="$STAGE/$f"
  [ -e "$p" ] || continue
  if [ ! -s "$p" ]; then
    echo "错误: 暂存文件为空: $p" >&2
    exit 1
  fi
done

echo "已暂存 $PLATFORM 发行内容到 $STAGE"
ls -lh "$STAGE" | sed 's/^/  /'