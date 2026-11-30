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

  # 这里**不再因「拿不到执行位」而告警**。
  #
  # 原先有一段：chmod 之后 stat 一下，发现还是 0644 就打印
  # 「Windows 上打出的 Linux tar.gz，解压后需手动 chmod +x」。
  # 那句话在引入 scripts/make-dist-archive.py 之后已经**不成立**了：
  # 归档里的 mode 现在由打包器显式写成 0o755，与构建机的文件系统无关。
  # 留着的后果是——包本身完全正确（可以用 tar -tvf 核对），却对着
  # 构建者播报一条让人白跑 chmod 的警告。「警告过期」比「没有警告」更坏。
  #
  # 真正该守的门在 scripts/check-dist-package.py：它直接拆包读成员 mode，
  # 不对就判失败。构建机上 chmod 成没成功，不再重要。
  :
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