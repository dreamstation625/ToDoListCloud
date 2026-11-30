#!/usr/bin/env bash
# 发行链路冒烟：真的打一次包，再真的从包里把二进制取出来。
#
# 为什么需要它——v1.0.0 发布时的事实经过：
#
#   编译 windows  ✅   编译 linux  ✅   打包  ✅
#   核对包内容    ✅   ← 刚确认过包里有 todolistcloud
#   还原 Linux 二进制 ❌  tar: ./todolistcloud: Not found in archive
#
# 前九步全绿，只有第十步红。原因是打包器的 arcname 与解包器的字面路径
# 被隐式绑在一起：make-dist-archive.py 写的是裸文件名 `todolistcloud`，
# 而解包写的是 `./todolistcloud`。v0.1.1 能过，只因为当时打包还走
# `tar -czf ... -C stage .`，成员名自带 `./` 前缀。换打包器时没有任何
# 一处校验会因此变红——直到你推了标签、等了两分钟、发现镜像没上去。
#
# CI 的常规检查覆盖不到这里：它只验「能不能编译、能不能过测试」，
# 从不生成发行包，也就不可能发现「包生成了但取不出东西」。
#
# 所以这个脚本把 release.yml 里那条链在 CI 上原样走一遍，并且**只调用
# 生产用的那几个脚本**（stage-dist.sh / make-dist-archive.py /
# check-dist-package.py / extract-dist-binary.py）。改动链路时只改一处，
# 冒烟跟着一起变，不会出现「冒烟脚本里是一套、发布流水线里另一套」。
#
# 额外加了一项反向验证：把归档成员名改回带 `./` 前缀再取一次。
# 那不是「顺手测测」，而是**这次事故的根因本身**——历史上两种前缀都
# 真实存在过，打包器以后再换一次写法就是同一个坑。取包方必须对前缀
# 免疫，这一条把它钉住。
#
# 用法：
#   scripts/verify-dist-chain.sh            # 在仓库根目录执行
#
# 全程只写 build/verify-dist-* 这个临时目录，不碰 dist/ 与 bin/，
# 避免把一次冒烟产出的二进制混进真正的发布物。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

WORK="build/verify-dist-chain"
rm -rf "$WORK"
mkdir -p "$WORK/out"

step() { printf '\n=== %s ===\n' "$1"; }
fail() { printf '错误: %s\n' "$1" >&2; exit 1; }

# ---------- 1. 编译一个真的 Linux 二进制 ----------
# 不用占位文件：发行链路里唯一会被「内容」影响到的地方就是从包里取出
# 二进制这一步，用 4 KB 的随机数试不出任何东西。
step "编译 Linux 二进制"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
  -o "$WORK/todolistcloud-linux-amd64" ./cmd/todolistcloud
[ -s "$WORK/todolistcloud-linux-amd64" ] || fail "编译产物为空"

# ---------- 2. 铺暂存目录 ----------
step "铺展开行内容"
bash scripts/stage-dist.sh "$WORK/stage" "$WORK/todolistcloud-linux-amd64" linux

# ---------- 3. 打包 ----------
# 版本号用固定的假值：这一步验的是成员名与权限位，不是版本号格式。
step "打包 tar.gz"
python3 scripts/make-dist-archive.py \
  "$WORK/stage" "$WORK/out/todolistcloud-v0.0.0-smoke-linux-amd64.tar.gz"

# ---------- 4. 反向核对包内容 ----------
step "核对包内容"
python3 scripts/check-dist-package.py "$WORK/out/"*.tar.gz

# ---------- 5. 关键一步：从包里取出二进制 ----------
# release.yml 的「还原 Linux 二进制」调的就是这个脚本。它与上一步之间
# 没有任何别的桥接，所以这两步能同时通过，才说明打包方和取包方一致。
step "从发行包里取出二进制"
python3 scripts/extract-dist-binary.py \
  "$WORK/out/"*.tar.gz "$WORK/bin" todolistcloud-linux-amd64

[ -s "$WORK/bin/todolistcloud-linux-amd64" ] || fail "取出的二进制为空"
# `file` 只是信息展示，不能成为成败条件：CI 的 ubuntu-latest 上有，
# 但本机 Git Bash 的受管 PATH 里没有 coreutils，缺了它整步会被 set -e 掐掉，
# 让人以为是发行链断了。
if command -v file >/dev/null 2>&1; then
  file "$WORK/bin/todolistcloud-linux-amd64"
else
  echo "（本机没有 file 命令，跳过文件类型识别）"
fi

# 只应该有这一个文件。整包解开会把 README/LICENSE/openapi.yaml 一起
# 倒进来，它们随后会被 Dockerfile 的 COPY 带进镜像。
count="$(find "$WORK/bin" -type f | wc -l | tr -d ' ')"
[ "$count" = "1" ] || fail "bin/ 里应当只有 1 个文件，实际 $count 个"

# 执行位只在 Linux 上可断言。Windows 的 NTFS 经 Git Bash 的 POSIX 模拟层
# 不保存它（同一件事 make-dist-archive.py 的文档里记了一遍），在那里
# 判会得到一个假失败。
if [ "$(uname -s)" = "Linux" ]; then
  [ -x "$WORK/bin/todolistcloud-linux-amd64" ] || fail "取出的二进制没有执行位"
  echo "执行位: 有"
else
  echo "执行位: 跳过（非 Linux，该平台不保存 POSIX 权限位）"
fi

# ---------- 6. 前缀免疫：把成员名改回 `./todolistcloud` 再取一次 ----------
# 这是本次事故的根因，单独钉一遍。两件事必须同时成立：
#   1. 造出来的包成员名确实是 `./todolistcloud`（否则这条测试是空转）；
#   2. 取包脚本仍然取得到。
step "成员名带 ./ 前缀时仍能取出"
python3 - "$WORK/out/todolistcloud-v0.0.0-smoke-linux-amd64.tar.gz" "$WORK/prefixed.tar.gz" <<'PY'
import sys, tarfile
src, dst = sys.argv[1], sys.argv[2]
with tarfile.open(src) as t, tarfile.open(dst, "w:gz") as o:
    for m in t.getmembers():
        if m.isfile():
            m.name = "./" + m.name          # 复刻老 tar -czf -C . 的成员名
        o.addfile(m, t.extractfile(m) if m.isfile() else None)
print("已重写成员名为 ./ 前缀")
PY

# 先确认这个包真的带前缀，不然下面那步无论怎样都会过。
prefix_names="$(tar -tzf "$WORK/prefixed.tar.gz" 2>/dev/null || python3 - "$WORK/prefixed.tar.gz" <<'PY'
import sys, tarfile
with tarfile.open(sys.argv[1]) as t:
    print("\n".join(m.name for m in t.getmembers() if m.isfile()))
PY
)"
printf '%s\n' "$prefix_names" | sed 's/^/  /'
printf '%s\n' "$prefix_names" | grep -q '^\./todolistcloud$' \
  || fail "测试前提不成立：prefixed.tar.gz 里没有 ./todolistcloud 成员"

python3 scripts/extract-dist-binary.py \
  "$WORK/prefixed.tar.gz" "$WORK/bin-prefixed" todolistcloud-linux-amd64
[ -s "$WORK/bin-prefixed/todolistcloud-linux-amd64" ] \
  || fail "带 ./ 前缀的包里取不出二进制"

printf '\n发行链路冒烟通过。\n'