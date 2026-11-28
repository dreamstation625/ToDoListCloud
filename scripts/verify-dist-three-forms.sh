#!/usr/bin/env bash
# 三种交付形态（AC-12）的验收总入口。
#
# AC-12 原文：「Windows x64、Linux x64 二进制与 Linux x64 Docker 分别验证
# 启动、升级后数据保留、Office 样本和必要配置。OpenAPI 示例可调用运行中的 API」
#
# 四种要验的项目，三种形态各有各的缺省：
#   - 启动与登录：三种形态都能验
#   - 升级后数据保留：三种形态都能验
#   - Office 样本：**只有 Docker 的 office 变体能验**（本机装不上
#     LibreOffice，见开发文档 6.8.3；Linux 主机上通常也没有）
#   - OpenAPI 示例可调用：三种形态都能验
#
# 所以这里不是「三种形态各跑一遍同样的东西」，而是「三种形态各自跑它
# 能跑的那部分，跑不了的明确标出来」——把跑不了的标成通过，等于宣称
# 一件没验过的事，比不验更糟。
#
# 用法：
#   scripts/verify-dist-three-forms.sh                 # 全部（需本机 + SSH + Docker）
#   FORMS=windows scripts/verify-dist-three-forms.sh   # 只验 Windows
#   FORMS=linux,office scripts/verify-dist-three-forms.sh
#
# 环境变量：
#   SSH_HOST / SSH_PORT / SSH_KEY   远程 Linux 目标（默认从下面的默认值取）
#   FORMS                           逗号分隔：windows,linux,office
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

for cand in "${HOME:-}/.workbuddy/binaries/PortableGit/versions/1.3.0/usr/bin"; do
  cand="${cand//\\//}"
  case "$cand" in [A-Za-z]:/*) cand="/$(printf '%s' "${cand:0:1}" | tr 'A-Z' 'a-z')${cand:2}" ;; esac
  [ -d "$cand" ] && case ":$PATH:" in *":$cand:"*) ;; *) PATH="$cand:$PATH" ;; esac
done

FORMS="${FORMS:-windows,linux,office}"
SSH_HOST="${SSH_HOST:-106.74.24.210}"
SSH_PORT="${SSH_PORT:-2026}"
SSH_KEY="${SSH_KEY:-/tmp/tdc_key}"
WORK="${WORK:-/tmp/dist-forms}"

say() { printf '\n\033[1;36m===== %s =====\033[0m\n' "$*"; }
have() { case ",$FORMS," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }

mkdir -p "$WORK"
SSH_OPTS=(-o StrictHostKeyChecking=no -o ConnectTimeout=15 -i "$SSH_KEY" -p "$SSH_PORT")
remote() { ssh "${SSH_OPTS[@]}" "root@$SSH_HOST" "$@"; }

declare -A RESULT
ORDER=()

# ---------- 构建 ----------
#
# 先产出发行包，再验。顺序不能反：验的是「发行包里的东西」，不是
# bin/ 下的裸二进制——两者差着 stage-dist.sh 那一层，而历史缺陷恰恰
# 出在那一层（包里少了配置示例、OpenAPI、README）。
build_pkg() {
  local target="$1"
  say "构建 $target 发行包"
  ./build.sh "$target" --package 2>&1 | tail -6
}

# ---------- Windows x64 ----------
run_windows() {
  have windows || return 0
  say "Windows x64"
  build_pkg windows
  local pkg
  pkg=$(ls -t dist/*windows-amd64.zip 2>/dev/null | head -1)
  if [ -z "$pkg" ]; then
    RESULT[windows]="0/1/1"; ORDER+=(windows); echo "找不到 Windows 发行包" >&2; return 1
  fi
  bash scripts/verify-dist-windows.sh "$pkg" > "$WORK/windows.log" 2>&1
  local rc=$?
  tail -30 "$WORK/windows.log"
  local p f
  p=$(grep -c '^  PASS' "$WORK/windows.log" 2>/dev/null || true)
  f=$(grep -c '^  FAIL' "$WORK/windows.log" 2>/dev/null || true)
  RESULT[windows]="${p:-0}/${f:-0}/$rc"; ORDER+=(windows)
  return $rc
}

# ---------- Linux x64 ----------
run_linux() {
  have linux || return 0
  say "Linux x64（远程 $SSH_HOST:$SSH_PORT）"
  build_pkg linux

  local pkg
  pkg=$(ls -t dist/*linux-amd64.tar.gz 2>/dev/null | head -1)
  [ -n "$pkg" ] || { RESULT[linux]="0/1/1"; ORDER+=(linux); echo "找不到 Linux 发行包" >&2; return 1; }

  # 上传要用**发行包里那一份**二进制，不能直接传 bin/ 下的——
  # 前者经过了 stage-dist + make-dist-archive，权限位与成员都定死了；
  # 后者没经过打包环节，验不出打包引入的问题（这正是本次发现的缺陷）。
  scp -o StrictHostKeyChecking=no -i "$SSH_KEY" -P "$SSH_PORT" \
    "$pkg" scripts/verify-dist-linux.sh "root@$SSH_HOST:/tmp/" > /dev/null 2>&1 \
    || { RESULT[linux]="0/1/1"; ORDER+=(linux); echo "上传失败" >&2; return 1; }

  remote "bash /tmp/verify-dist-linux.sh /tmp/$(basename "$pkg") /tmp/tlc-dl-data 18361" \
    > "$WORK/linux.log" 2>&1
  local rc=$?
  tail -30 "$WORK/linux.log"
  local p f
  p=$(grep -c '^  PASS' "$WORK/linux.log" 2>/dev/null || true)
  f=$(grep -c '^  FAIL' "$WORK/linux.log" 2>/dev/null || true)
  RESULT[linux]="${p:-0}/${f:-0}/$rc"; ORDER+=(linux)
  return $rc
}

# ---------- Linux x64 Docker（含 Office 样本）----------
run_office() {
  have office || return 0
  say "Linux x64 Docker（Office 变体）"

  # Docker 只在远端可用（本机没有）。镜像里的二进制同样来自发行包解压，
  # 而不是 bin/ 下的裸产物。
  build_pkg linux
  local pkg
  pkg=$(ls -t dist/*linux-amd64.tar.gz 2>/dev/null | head -1)
  [ -n "$pkg" ] || { RESULT[office]="0/1/1"; ORDER+=(office); echo "找不到 Linux 发行包" >&2; return 1; }

  remote 'rm -rf /opt/tlc-build && mkdir -p /opt/tlc-build/{bin,scripts/testdata,tools}' > /dev/null 2>&1
  scp -o StrictHostKeyChecking=no -i "$SSH_KEY" -P "$SSH_PORT" \
    Dockerfile.office "root@$SSH_HOST:/opt/tlc-build/" > /dev/null 2>&1
  scp -o StrictHostKeyChecking=no -i "$SSH_KEY" -P "$SSH_PORT" \
    "$pkg" "root@$SSH_HOST:/tmp/" > /dev/null 2>&1

  # 解出包内二进制再放进镜像上下文。
  remote "cd /opt/tlc-build && rm -rf x && mkdir x && tar -xzf /tmp/$(basename "$pkg") -C x && cp x/todolistcloud bin/todolistcloud-linux-amd64" > /dev/null 2>&1

  scp -o StrictHostKeyChecking=no -i "$SSH_KEY" -P "$SSH_PORT" \
    scripts/verify-stage3.sh scripts/verify-office-docker.sh \
    "root@$SSH_HOST:/opt/tlc-build/scripts/" > /dev/null 2>&1
  scp -o StrictHostKeyChecking=no -i "$SSH_KEY" -P "$SSH_PORT" \
    scripts/testdata/样本.docx scripts/testdata/样本.xlsx scripts/testdata/样本.pptx \
    "root@$SSH_HOST:/opt/tlc-build/scripts/testdata/" > /dev/null 2>&1

  # 远端跑 Office 验证。UI=0：远端没有 Chrome，界面断言在本机跑过（ui3）。
  remote "cd /opt/tlc-build && UI=0 bash scripts/verify-office-docker.sh" > "$WORK/office.log" 2>&1
  local rc=$?
  tail -30 "$WORK/office.log"
  local p f
  p=$(grep -c '^PASS' "$WORK/office.log" 2>/dev/null || true)
  f=$(grep -c '^FAIL' "$WORK/office.log" 2>/dev/null || true)
  RESULT[office]="${p:-0}/${f:-0}/$rc"; ORDER+=(office)
  return $rc
}

# ---------- 跑 ----------
BAD=0
run_windows || BAD=$((BAD+1))
run_linux   || BAD=$((BAD+1))
run_office  || BAD=$((BAD+1))

say "三种交付形态汇总"
printf '%-10s %-6s %-6s %s\n' 形态 通过 失败 日志
for name in "${ORDER[@]}"; do
  IFS='/' read -r p f rc <<< "${RESULT[$name]}"
  printf '%-10s %-6s %-6s %s\n' "$name" "$p" "$f" "$WORK/$name.log"
done

cat <<'NOTE'

说明：
- Office 样本只在 Docker 的 office 变体里验：Linux 主机上通常没装
  LibreOffice，而 Windows 上装不上（需管理员权限，见开发文档 6.8.3）。
  Docker 正是正式部署形态，容器里的字体与渲染后端也是真实用户看到的。
- 界面断言（Vditor 双模式、导出、主题）不在这里，由
  scripts/verify-all-ac.sh 的 ui3 / ui6 覆盖。
NOTE

[ "$BAD" -eq 0 ] || exit 1