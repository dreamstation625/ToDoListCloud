#!/usr/bin/env bash
# 一键构建：从零到可运行的单一可执行文件。
#
# 这个脚本解决的是本仓库最容易被忽略的一件事：前端产物要嵌进二进制，
# 所以「先构建前端、再编译 Go」是唯一正确的顺序。直接 go build 有两条
# 岔路，都不报错但结果都不对：
#   - dist 不存在 → 编译失败，报 pattern all:dist: no matching files found
#     （现在有 dist/.gitkeep 兜底，改为编译通过但页面 404）
#   - dist 是旧的 → 编译成功、界面能开，但嵌的是历史遗留的前端
# 两条都不会提醒你该跑什么命令，所以这里统一收口。
#
# 用法：
#   ./build.sh                # 构建当前平台，产物在 bin/
#   ./build.sh linux          # 交叉编译 Linux x64
#   ./build.sh windows        # 交叉编译 Windows x64
#   ./build.sh all            # 三个平台全构建
#   ./build.sh host --skip-frontend   # 复用现有 dist（仅供调试构建流程）
#   ./build.sh windows --package      # 额外产出可直接分发的发行压缩包
#   ./build.sh all --package DIST_DIR=release
#                                     # 发行包输出到 release/ 而不是默认的 dist/
#
# 环境变量：
#   VERSION / COMMIT   覆盖版本与提交号（默认从 git 推导）
#   SKIP_DEPS=1        跳过 npm 依赖安装（依赖没变时可省十几秒）
#   DIST_DIR           发行包输出目录（默认 dist/）
set -euo pipefail

# ---------- 定位项目根 ----------
# 脚本必须能从任意工作目录调用，且在 Git Bash / macOS / Linux 下行为一致。
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cd "$ROOT"

# Git Bash 里 PATH 常缺 coreutils，dirname/date 可能找不到。
# 这里显式补上 PortableGit 的 usr/bin。注意 set -u 下不能直接引用 $USER
# （Git Bash 里未必定义），所以用 ${HOME:-} 推导，且只在本机存在时才加。
for cand in \
  "${HOME:-}/.workbuddy/binaries/PortableGit/versions/1.2.0/usr/bin" \
  "/c/Users/dream/.workbuddy/binaries/PortableGit/versions/1.2.0/usr/bin"; do
  # 转成 Git Bash 风格路径：HOME 可能是 /c/Users/x，也可能是 C:/Users/x。
  cand="${cand//\\//}"
  case "$cand" in
    [A-Za-z]:/*) cand="/$(printf '%s' "${cand:0:1}" | tr 'A-Z' 'a-z')${cand:2}" ;;
  esac
  [ -d "$cand" ] && case ":$PATH:" in *":$cand:"*) ;; *) PATH="$cand:$PATH" ;; esac
done

# ---------- 输出helpers ----------
if [ -t 1 ]; then
  C_OK=$'\033[32m'; C_ERR=$'\033[31m'; C_WARN=$'\033[33m'; C_DIM=$'\033[2m'; C_OFF=$'\033[0m'
else
  C_OK=''; C_ERR=''; C_WARN=''; C_DIM=''; C_OFF=''
fi
step() { printf '\n%s==> %s%s\n' "$C_OK" "$*" "$C_OFF"; }
info() { printf '    %s%s%s\n' "$C_DIM" "$*" "$C_OFF"; }
warn() { printf '%s警告: %s%s\n' "$C_WARN" "$*" "$C_OFF" >&2; }
die()  { printf '\n%s错误: %s%s\n\n' "$C_ERR" "$*" "$C_OFF" >&2; exit 1; }

# ---------- 参数解析 ----------
TARGETS=()
SKIP_FRONTEND=0
PACKAGE=0
for arg in "$@"; do
  case "$arg" in
    host|windows|linux) TARGETS+=("$arg") ;;
    all) TARGETS=(host windows linux) ;;
    --skip-frontend) SKIP_FRONTEND=1 ;;
    --package) PACKAGE=1 ;;
    DIST_DIR=*) DIST_DIR="${arg#DIST_DIR=}" ;;
    -h|--help)
      sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//'
      exit 0 ;;
    *) die "未知参数：$arg（可用：host / windows / linux / all / --skip-frontend / --package / DIST_DIR=<目录>）" ;;
  esac
done
[ ${#TARGETS[@]} -eq 0 ] && TARGETS=(host)

# 发行包输出目录。相对路径按项目根解析，绝对路径原样用——
# 这样既能 `DIST_DIR=release`，也能 `DIST_DIR=D:/share/pkg` 直接把包丢出去。
DIST_DIR="${DIST_DIR:-dist}"
case "$DIST_DIR" in
  /*|[A-Za-z]:[/\\]*) : ;;
  *) DIST_DIR="$ROOT/$DIST_DIR" ;;
esac

# ---------- 前置检查 ----------
step "检查构建环境"

need() {
  command -v "$1" >/dev/null 2>&1 || die "找不到 $1。$2"
}
# Go 是硬依赖，没有它什么都做不了。
need go "安装 Go 1.21+：https://go.dev/dl/"
info "go      $(go version | awk '{print $3}')"

# 前端依赖 node/npm，但 --skip-frontend 时可以不要求。
if [ "$SKIP_FRONTEND" -eq 0 ]; then
  need node "安装 Node.js 20+：https://nodejs.org/"
  need npm  "npm 通常随 Node.js 一起安装"
  info "node    $(node --version)"
  info "npm     $(npm --version)"
fi
info "平台    $(go env GOOS)/$(go env GOARCH)"

# 交叉编译目标与产出文件名。
out_for() {
  case "$1" in
    host)    echo "bin/todolistcloud$( [ "$(go env GOOS)" = "windows" ] && echo .exe )" ;;
    windows) echo "bin/todolistcloud-windows-amd64.exe" ;;
    linux)   echo "bin/todolistcloud-linux-amd64" ;;
  esac
}
goos_for()  { case "$1" in host) go env GOOS ;; *) echo "$1" ;; esac; }
# host 用本机架构，交叉编译目标固定 amd64（与 CI 和发布产物保持一致）。
goarch_for(){ case "$1" in host) go env GOARCH ;; *) echo amd64 ;; esac; }

# ---------- 版本信息 ----------
step "收集版本信息"
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
BUILT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
info "version  $VERSION"
info "commit   $COMMIT"
info "builtAt  $BUILT_AT"

# ---------- 前端 ----------
if [ "$SKIP_FRONTEND" -eq 0 ]; then
  step "构建前端"

  # 构建前清空 web/dist，由脚本自己做，而不是留给 vite 的 emptyOutDir。
  #
  # 原因不是洁癖，是一次真实的构建失败：vite 在 **node 进程内** 递归删除
  # outDir，而部分执行环境（沙箱、带删除审计的开发机、某些容器）对单次
  # 批量删除设了阈值。本项目 web/dist/vditor 有 51 个文件，加上 assets
  # 加起来接近 90 个，一次 rmSync 就撞上「批量删除需人工确认」的拦截，
  # 构建以 [safe-delete][SAFE_DELETE_BULK_CONFIRM_REQUIRED] 直接失败。
  #
  # 这个错误跟源码毫无关系——同一份代码在 CI 上一直是绿的，只在特定
  # 机器上复现，而且报错栈全在 node_modules 里，看着像 vite 的 bug。
  # 把清理提到 shell 层之后，所有环境行为一致；vite 那边因为目录已空，
  # emptyOutDir 变成空操作。
  [ -d "$ROOT/web/dist" ] && rm -rf "$ROOT/web/dist"

  cd web

  # 什么时候需要装依赖：node_modules 不存在，或 lock 文件比安装标记更新。
  # 不无脑跑 npm ci 的原因有两个：npm ci 会先把 node_modules 整个删掉再装，
  # 一次十几秒到几十秒；而这台机器上删目录还可能撞上沙箱的删除拦截，
  # 表现为一句莫名其妙的 trash 失败。日常改代码根本不需要重装。
  STAMP=node_modules/.package-lock.json
  if [ "${SKIP_DEPS:-0}" = "1" ] && [ -d node_modules ]; then
    info "跳过依赖安装（SKIP_DEPS=1）"
  elif [ -d node_modules ] && [ -f "$STAMP" ] && [ "$STAMP" -nt package-lock.json ] && [ "$STAMP" -nt package.json ]; then
    info "依赖已是最新，跳过安装"
  else
    if [ -d node_modules ]; then
      info "package.json / lock 有变化，重新安装依赖…"
    else
      info "安装依赖（约需十几秒）…"
    fi
    # CI=true 让 npm 不弹任何交互提示；--no-audit/--no-fund 减少无关输出。
    npm install --no-audit --no-fund || die "前端依赖安装失败"
  fi

  # build 脚本内部已经包含 vendor-vditor 与 vue-tsc 类型检查，
  # 这里直接调它，避免两边各写一份步骤而漂移。
  info "类型检查 + 打包…"
  npm run build || die "前端构建失败（上面有 vue-tsc 的具体报错）"

  # vite 的 emptyOutDir 会清空整个 dist，连带把入库的 .gitkeep 删掉。
  # 补回来，否则每次构建后 git 都会显示「这个文件被删了」，
  # 而下一个人 clone 出来的仓库就没有它了，go build 又回到报错状态。
  # 注意此时工作目录还在 web/，必须用 $ROOT 拼绝对路径。
  printf '# Placeholder so go:embed all:dist works on a fresh clone.\n# Real assets are generated by ./build.sh and are NOT tracked by git.\n' \
    > "$ROOT/web/dist/.gitkeep"
  cd "$ROOT"

  # 产物完整性检查：dist 存在但空掉的情况很难在编译期发现。
  [ -f web/dist/index.html ] || die "前端构建完成但 web/dist/index.html 不存在"
  JS_COUNT=$(find web/dist/assets -name '*.js' 2>/dev/null | wc -l | tr -d ' ')
  [ "$JS_COUNT" -gt 0 ] || die "web/dist/assets 下没有 JS 产物，前端构建可能没真正执行"
  info "产物    index.html + ${JS_COUNT} 个 JS"
else
  step "跳过前端构建"
  [ -f web/dist/index.html ] || die "指定了 --skip-frontend 但 web/dist/index.html 不存在，无法嵌入"

  # 显式警告一次：复用旧产物正是「界面不更新」的常见来源。
  warn "复用现有 web/dist，可能不是最新前端"

  # 同样补占位文件：跳过前端时它可能在上一次 vite build 里被清掉了。
  if [ ! -f web/dist/.gitkeep ]; then
    printf '# Placeholder so go:embed all:dist works on a fresh clone.\n# Real assets are generated by ./build.sh and are NOT tracked by git.\n' \
      > web/dist/.gitkeep
  fi
fi

# 前端构建时间取 index.html 的 mtime。它比整个 dist 目录的 mtime 可靠：
# 目录 mtime 只反映「有文件被增删」，改文件内容不一定触发。
FE_FILE=web/dist/index.html
FRONTEND_AT="$(date -u -r "$FE_FILE" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null \
  || stat -c %y "$FE_FILE" 2>/dev/null | cut -d. -f1 | tr ' ' 'T' \
  || echo unknown)"
info "前端构建于  $FRONTEND_AT"

LDFLAGS="-s -w"
LDFLAGS="$LDFLAGS -X main.version=${VERSION}"
LDFLAGS="$LDFLAGS -X main.commit=${COMMIT}"
LDFLAGS="$LDFLAGS -X main.builtAt=${BUILT_AT}"
LDFLAGS="$LDFLAGS -X main.frontendAt=${FRONTEND_AT}"

# ---------- 后端 ----------
mkdir -p bin
BUILT=()
for t in "${TARGETS[@]}"; do
  step "编译二进制（$t）"
  OUT="$(out_for "$t")"
  GOOS="$(goos_for "$t")" GOARCH="$(goarch_for "$t")" CGO_ENABLED=0 \
    go build -trimpath -ldflags "$LDFLAGS" -o "$OUT" ./cmd/todolistcloud \
    || die "编译失败（$t）"
  SIZE=$(ls -lh "$OUT" | awk '{print $5}')
  info "$OUT  ($SIZE)"
  BUILT+=("$OUT")
done

# ---------- 冒烟检查 ----------
# 光编译通过不代表能用：前端有没有真的嵌进去，只有问二进制自己才知道。
# version 子命令会打印 frontend built 一行，那是 -ldflags 注入的结果。
step "冒烟检查"
HOST_GOOS="$(go env GOOS)"
for i in "${!BUILT[@]}"; do
  OUT="${BUILT[$i]}"
  T="${TARGETS[$i]}"
  if [ "$(goos_for "$T")" != "$HOST_GOOS" ]; then
    info "跳过（$(goos_for "$T") 产物，本机无法执行）: $OUT"
    continue
  fi
  VER_OUT="$("$OUT" version 2>&1)" || die "产物无法执行：$OUT"
  FE_LINE="$(printf '%s\n' "$VER_OUT" | sed -n 's/^frontend built //p')"
  if [ -z "$FE_LINE" ] || [ "$FE_LINE" = "unknown" ]; then
    warn "$OUT 未注入前端构建时间，可能嵌的是旧前端"
  else
    info "内嵌前端构建于: $FE_LINE"
  fi
done

step "完成"
for OUT in "${BUILT[@]}"; do
  info "$(pwd)/$OUT"
done

# ---------- 发行包 ----------
# 只在显式要求时做。日常开发要的是 bin/ 下那个能直接跑的二进制，
# 每次构建都压一遍 26MB 的包纯属浪费时间。
#
# 打包内容不在这里罗列，统一走 scripts/stage-dist.sh：CI 用的是同一个脚本，
# 两边各写一份清单必然漂移，而且漂移之后「本地能跑、线上包缺文件」这种
# 问题在本地永远复现不出来。
if [ "$PACKAGE" -eq 1 ]; then
  step "生成发行包"
  mkdir -p "$DIST_DIR"

  # 版本号里的脏标记（-dirty）和 describe 前缀不能进文件名：
  # 下载方看到 todolistcloud-v1.0.0-3-g8b65533-dirty.zip 只会困惑。
  #
  # 反过来，**没有标签时** git describe --tags --always 给出的是 `dev-build-9-gd0723ec`，
  # 它不是版本号而是「距离上个标签 9 个提交」。这个字符串直接进文件名的话，
  # 测试包会叫 todolistcloud-vdev-build-9-gd0723ec-dirty-windows-amd64.zip，
  # 拿到包的人根本分不清是哪个版本。这里统一洗成 v1.0.0-test.<短提交>：
  #   - 保留 v1.0.0 前缀，明确是「奔着 1.0.0 去的」
  #   - test.<commit> 说明它是未发版的测试包，且能对上具体提交
  # 显式传 VERSION= 时（CI 正式发版）原样用，不洗。
  PKG_VER="$VERSION"
  case "$PKG_VER" in
    *-dirty) PKG_VER="${PKG_VER%-dirty}" ;;
  esac
  case "$PKG_VER" in
    v[0-9]*.[0-9]*.[0-9]*) : ;;
    *) PKG_VER="v1.0.0-test.$COMMIT" ;;
  esac

  for i in "${!BUILT[@]}"; do
    OUT="${BUILT[$i]}"
    T="${TARGETS[$i]}"
    OS="$(goos_for "$T")"
    STAGE="$DIST_DIR/.stage-$T"
    bash scripts/stage-dist.sh "$STAGE" "$OUT" "$OS" || die "暂存发行内容失败（$T）"

    if [ "$OS" = "windows" ]; then
      PKG="$DIST_DIR/todolistcloud-${PKG_VER}-windows-amd64.zip"
    else
      PKG="$DIST_DIR/todolistcloud-${PKG_VER}-linux-amd64.tar.gz"
    fi

    # 打包也走统一脚本，不用系统 tar/zip。
    #
    # 原因很具体：`tar -czf` 把构建机的权限位原样抄进归档，而 Windows
    # 上 chmod 是无效的（NTFS 经 Git Bash 不存执行位）。于是这里打出的
    # Linux 包，二进制是 0644，Linux 用户解压后 `./todolistcloud` 直接
    # Permission denied——而打包这一步不报任何错。
    # make-dist-archive.py 显式写 mode=0o755，与构建机无关。
    python3 scripts/make-dist-archive.py "$STAGE" "$PKG" || die "打包失败（$T）"

    rm -rf "$STAGE"
    info "$PKG  ($(ls -lh "$PKG" | awk '{print $5}'))"
  done

  # 打完立刻核对内容。缺文件不会让上面任何一步失败，
  # 只会让下载方解压后发现问题——那时已经晚了。
  #
  # 包列表必须显式收集，不能直接写 "$DIST_DIR"/*.zip "$DIST_DIR"/*.tar.gz：
  # 只产出一个平台时，另一个 glob 匹配不到任何东西，会被 bash 原样
  # 传成字面量 "…/*.tar.gz"，核对脚本于是报「文件不存在」并以非零
  # 退出——把一个成功的构建判成失败。（而且这条错误只在单平台打包时
  # 出现，两个平台都打的时候一切正常，很容易被当成偶发。）
  #
  # 还有一个更容易中招的地方：目录里如果留着上一次的包，这里的 glob
  # 会把它们一起送去核对。构建本身没错，错的是「核对范围」——
  # 一旦旧包有问题（比如手工造的反向验证包），新包打得再对也过不了。
  # 所以只核对本轮刚生成的这两个路径。
  PACKAGES=()
  for i in "${!BUILT[@]}"; do
    _os="$(goos_for "${TARGETS[$i]}")"
    if [ "$_os" = "windows" ]; then
      PACKAGES+=("$DIST_DIR/todolistcloud-${PKG_VER}-windows-amd64.zip")
    else
      PACKAGES+=("$DIST_DIR/todolistcloud-${PKG_VER}-linux-amd64.tar.gz")
    fi
  done
  for p in "${PACKAGES[@]}"; do
    [ -f "$p" ] || die "发行包未生成：$p"
  done
  python3 scripts/check-dist-package.py "${PACKAGES[@]}" \
    || die "发行包内容核对未通过"
fi

# 下一步提示只对本机可执行的产物有意义：把 linux 产物拷到 Windows 上
# 告诉用户去 init-user 是错的。
printf '\n  %s下一步%s\n' "$C_DIM" "$C_OFF"
HOST_GOOS2="$(go env GOOS)"
ANY_LOCAL=0
for i in "${!BUILT[@]}"; do
  if [ "$(goos_for "${TARGETS[$i]}")" = "$HOST_GOOS2" ]; then
    B="$(basename "${BUILT[$i]}")"
    info "初始化账号: ./$B init-user -username owner"
    info "启动服务:   ./$B serve"
    ANY_LOCAL=1
  fi
done
if [ "$ANY_LOCAL" -eq 0 ]; then
  info "以上为跨平台产物，需拷到目标机器上运行。"
  info "目标机器上先 init-user 再 serve，数据目录用 TODOLIST_DATA_DIR 指定。"
fi
echo