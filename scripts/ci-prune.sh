#!/usr/bin/env bash
# CI 里「按 digest 清理悬空镜像」的统一入口。
#
# ── 为什么要单独抽一个脚本 ───────────────────────────────────────────────
#
# dev-release.yml 和 release.yml 各有一个 prune job，原本每个都内联了一大段
# shell。结果两边反复漂移：一边加了 continue-on-error 把失败吞掉、另一边没有，
# 排查时看到的现象互相矛盾，绕了很久。诊断逻辑（凭据是否就位、保护区是否读到、
# 失败原因怎么落成 annotation）只应该有一份。
#
# ── 这里做的三件事 ────────────────────────────────────────────────────
#
# 1. 把凭据可用性和「当前标签 → digest」写进 GITHUB_STEP_SUMMARY。
#    job 失败时日志要 actions:read 才读得到、step summary 又没有 API，
#    这两条信息是事后唯一能看的东西。
# 2. 调 docker-hub-prune.sh sweep 做真正的清理（它会先取保护区再删）。
# 3. 失败时输出 ::error::。它会进 check-runs 的 annotations 接口，
#    只需要普通读权限，因此不登网页也能拿到真实原因。
#    之前只有一句 "Process completed with exit code 2"，而 2 同时覆盖
#    「用法错 / 凭据缺失 / 凭据无效 / 权限不足」，等于什么也没说。
#
# ── 输入（环境变量） ──────────────────────────────────────────────────
#   DOCKERHUB_USERNAME  Docker Hub 用户名
#   DOCKERHUB_TOKEN     访问令牌，删除镜像需要 Read, Write, Delete 权限
#   IMAGE_NAME          仓库名（不含用户名），如 todolistcloud
#   DIGESTS             空格分隔的候选 digest
#
# 退出码沿用 docker-hub-prune.sh：0 成功/跳过，1 有删除真实失败，2 用法或凭据错误。
set -uo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
prune="${script_dir}/docker-hub-prune.sh"

summary="${GITHUB_STEP_SUMMARY:-/dev/null}"
repo="${DOCKERHUB_USERNAME:-}/${IMAGE_NAME:-}"
# 先固化成本地变量：${#VAR} 在 set -u 下遇到未定义会直接报 unbound variable，
# 而「凭据没配」正是最需要打印诊断的那种情况，不能让它先把脚本炸掉。
token="${DOCKERHUB_TOKEN:-}"

{
  echo "## 清理悬空镜像"
  echo
  echo "- 仓库：\`${repo}\`"
  echo "- 用户名是否为空：$([[ -n "${DOCKERHUB_USERNAME:-}" ]] && echo 否 || echo 是)"
  # 只报长度不报内容：长度为 0 说明 environment 下的 secret 没配上，
  # 这是和前一种「令牌值不对」完全不同的故障，必须能一眼区分。
  echo "- 令牌长度：${#token}"
  echo "- 候选：\`${DIGESTS:-（空）}\`"
  echo
} >> "$summary"

# 凭据缺失在这里就判掉，返回 2（用法/凭据错误），
# 免得漏到下游被当成「有镜像删不掉」的 1，误导排查方向。
missing=""
[[ -n "${DOCKERHUB_USERNAME:-}" ]] || missing="DOCKERHUB_USERNAME"
[[ -n "$token" ]] || missing="${missing:+${missing}, }DOCKERHUB_TOKEN"
if [[ -n "$missing" ]]; then
  echo "::error::缺少凭据：${missing}。请确认 environment DOCKERHUB 下已配置该 secret/variable。"
  exit 2
fi

# 先单独列一遍标签：一是写进 summary 留档，二是让「读不到标签」这种
# 环境问题和「删不掉」这类权限问题在输出里能分开看见。
tags="$(bash "$prune" list-tags "$repo" 2>&1)"
tags_code=$?
{
  echo "**当前标签与 digest**"
  echo
  echo '```'
  echo "${tags:-（读不到标签，退出码 ${tags_code}）}"
  echo '```'
  echo
} >> "$summary"

if [[ "$tags_code" -ne 0 ]]; then
  echo "::error::读取标签列表失败(退出码 ${tags_code})：$(printf '%s\n' "$tags" | head -n1)"
  exit "$tags_code"
fi

# 把令牌实际获得的 actions 也打出来（只读，不解 token 内容以外的任何东西）。
# 之前 exit 2 查了很久，本质上就是「不知道令牌到底有没有 delete」，
# 有了这一行，权限状态从推测变成可读。
scope="$(bash "$prune" check-scope "$repo" 2>&1)"
scope_code=$?
printf '%s\n' "$scope"
{
  echo "**令牌权限**"
  echo
  echo '```'
  printf '%s\n' "$scope"
  echo '```'
  echo
} >> "$summary"

if [[ "$scope_code" -ne 0 ]]; then
  echo "::error::令牌未获得删除权限，清理必然失败：$(printf '%s\n' "$scope" | tail -n2 | head -n1)"
  exit 2
fi
# 权限结论同时写成 notice：summary 没有 API 可读，只有 annotation 能事后取到。
echo "::notice::$(printf '%s\n' "$scope" | grep -E '获授的 actions|结论' | tr '\n' ' ')"

# 候选拆成数组再传，不用 `${DIGESTS}` 直接展开：
# 一是 set -u 下未定义会炸，二是空串展开成「零个参数」时
# sweep 会因缺少 digest 而报用法错(2)，那种红是噪音。
candidates=()
read -ra candidates <<< "${DIGESTS:-}"
if [[ ${#candidates[@]} -eq 0 ]]; then
  echo "没有候选 digest，跳过本轮清理"
  echo "退出码：\`0\`（无候选）" >> "$summary"
  exit 0
fi

out="$(bash "$prune" sweep "$repo" "${candidates[@]}" 2>&1)"
code=$?

printf '%s\n' "$out"
{
  echo "**结果**"
  echo
  echo '```'
  printf '%s\n' "$out"
  echo '```'
  echo
  echo "退出码：\`${code}\`"
  echo
} >> "$summary"

# 候选全部「已不存在」时（通常是拿假 digest 验权限），顺手做一次无损探针：
# 对某个仍被标签引用的 digest 发 DELETE，期望 403。
# 这样「权限是否真的在 registry 侧生效」有了确定性答案，
# 而不仅仅依赖 JWT 里的声明。被引用的 manifest 删不掉，零风险。
#
# 注意这里用 grep -F 精确匹配「跳过 ... 已不存在」里的固定片段，
# 并用 || true 兜住 grep 无匹配时的非零退出——虽然当前 shell 没开 -e，
# 但不该依赖这一点。
all_gone=0
if [[ "$code" -eq 0 ]] && printf '%s\n' "$out" | grep -qF "已不存在"; then
  all_gone=1
fi
echo "::notice::探针判定: code=${code} 已不存在命中=${all_gone} 标签首行=${tags%%$'\n'*}"

if [[ "$all_gone" -eq 1 ]]; then
  protected_digest="$(printf '%s\n' "$tags" | head -n1 | cut -f2)"
  echo "::notice::探针目标 digest=${protected_digest}"
  if [[ -n "$protected_digest" ]]; then
    probe_out="$(bash "$prune" probe "$repo" "$protected_digest" 2>&1)"
    probe_code=$?
    printf '%s\n' "$probe_out"
    {
      echo "**权限探针**（对仍被引用的 \`${protected_digest:0:19}…\` 发 DELETE，期望 403）"
      echo
      echo '```'
      printf '%s\n' "$probe_out"
      echo '```'
      echo
    } >> "$summary"
    # 探针结论也写成 annotation。step summary 没有 API，
    # 只有 annotation 能事后取到，否则这个验证等于没留下证据。
    if [[ "$probe_code" -ne 0 ]]; then
      echo "::error::权限探针未通过：$(printf '%s\n' "$probe_out" | tail -n1)"
    else
      echo "::notice::权限探针：$(printf '%s\n' "$probe_out" | tail -n1)"
    fi
  fi
fi

if [[ "$code" -ne 0 ]]; then
  first_line="$(printf '%s\n' "$out" | grep -m1 -E '错误|失败' || printf '%s\n' "$out" | head -n1)"
  echo "::error::清理失败(退出码 ${code})：${first_line}"
fi

exit "$code"