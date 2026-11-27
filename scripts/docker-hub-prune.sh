#!/usr/bin/env bash
# 清理 Docker Hub 上已经没有标签指向的镜像清单。
#
# 为什么流程必须是这样：
#   Docker Hub 没有「列出无标签镜像」的接口。两个旧接口
#   `/v2/namespaces/{ns}/repositories/{repo}/images` 与
#   `/v2/namespaces/{ns}/delete-images` 已于 2023-12-11 退役，实测均返回 404。
#   官方 Registry API 只支持按 digest 删除清单，且明确要求该 digest
#   已没有任何标签指向，否则返回 403 Forbidden。
#
#   所以「删掉没有 tag 的镜像」只能反过来做：
#     1. 推送前记下目标标签当前指向的 digest；
#     2. 覆盖推送新镜像，旧 digest 自然失去标签；
#     3. 按 digest 删除旧清单。
#
#   删除失败不中止流程：403 表示还有别的标签指向它（例如历史版本标签），
#   这种情况本就应当保留。
#
# 两个接口的分工：
#   - 读 digest 用 Hub API（hub.docker.com/v2，tag 响应里直接带 digest 字段），
#     匿名即可，不需要换 registry token。
#   - 删除必须走 Registry API（registry-1.docker.io），并申请带 delete 的 token。
#     早先版本用带 -u 的 auth 请求读 digest，凭据稍有偏差就整段失败，
#     而 || true 又把错误吞掉，表现为「永远跳过清理」，故改为现在这样。
#
# 用法：
#   scripts/docker-hub-prune.sh tag-digest <repo> <tag>
#       打印该标签当前指向的 digest，不存在时打印空行并以 0 退出。
#   scripts/docker-hub-prune.sh delete <repo> <digest> [<digest>...]
#       按 digest 删除清单。已不存在或仍被引用的项跳过。
#
# 环境变量：
#   DOCKERHUB_USERNAME  Docker Hub 用户名（删除时需要）
#   DOCKERHUB_TOKEN     访问令牌，需要该仓库的读、写、删权限（删除时需要）
set -euo pipefail

HUB_API="https://hub.docker.com/v2"
REGISTRY="https://registry-1.docker.io"
AUTH="https://auth.docker.io/token"

# 覆盖单架构清单与多架构索引，避免 HEAD 拿到错误的 digest。
ACCEPT="application/vnd.oci.image.index.v1+json,\
application/vnd.docker.distribution.manifest.list.v2+json,\
application/vnd.oci.image.manifest.v1+json,\
application/vnd.docker.distribution.manifest.v2+json"

die() {
  printf '错误: %s\n' "$*" >&2
  exit 1
}

# 读 digest 只需要能访问 Hub API，删才需要写凭据。
require_credentials() {
  [[ -n "${DOCKERHUB_USERNAME:-}" ]] || die "缺少环境变量 DOCKERHUB_USERNAME"
  [[ -n "${DOCKERHUB_TOKEN:-}" ]] || die "缺少环境变量 DOCKERHUB_TOKEN"
}

# 从 Hub API 取某个 tag 的 digest。
# 响应里顶层 `digest` 是该 tag 的清单摘要，正是删除时需要的值。
cmd_tag_digest() {
  local repo="$1" tag="$2"
  local response code digest

  response="$(curl -sS -w '\n%{http_code}' "${HUB_API}/repositories/${repo}/tags/${tag}/" || true)"
  code="$(printf '%s' "$response" | tail -n1)"
  response="$(printf '%s' "$response" | sed '$d')"

  case "$code" in
    200)
      # 不依赖 jq：取最后一个 "digest":"..." ，即顶层字段
      # （images 数组里的 digest 与之相同，取哪个都不影响结果）。
      digest="$(printf '%s' "$response" |
        grep -o '"digest":"[^"]*"' | tail -n1 | sed 's/.*"digest":"//; s/"$//')"
      printf '%s\n' "$digest"
      ;;
    404)
      # 仓库不存在和标签不存在都返回 404，必须区分，否则仓库名写错
      # 会被当成「首次推送」静默跳过，清理永远不生效：
      #   仓库不存在 -> {"message":"object not found"}
      #   标签不存在 -> {"message":"httperror 404: tag 'x' not found"}
      if printf '%s' "$response" | grep -q "tag .* not found"; then
        printf '\n'
      else
        die "仓库 ${repo} 不存在或不可读 (HTTP 404)"
      fi
      ;;
    401|403)
      die "无权读取 ${repo} (HTTP ${code})，请检查 DOCKERHUB_USERNAME/TOKEN"
      ;;
    *)
      die "读取 tag ${repo}:${tag} 失败 (HTTP ${code})"
      ;;
  esac
}

# 取仓库范围的 bearer token。
# delete 权限必须在 scope 里显式声明，只申请 pull,push 时 DELETE 会被判 401。
registry_token() {
  local repo="$1"
  local response
  # 不加 -f：认证失败时也要拿到响应体，便于报出真实原因。
  response="$(curl -sS -u "${DOCKERHUB_USERNAME}:${DOCKERHUB_TOKEN}" \
    "${AUTH}?service=registry.docker.io&scope=repository:${repo}:pull,push,delete" || true)"

  if ! printf '%s' "$response" | grep -q '"token"'; then
    # 认证接口会把原因写在 details 里，例如 incorrect username or password。
    local detail
    detail="$(printf '%s' "$response" | sed -n 's/.*"details":"\([^"]*\)".*/\1/p')"
    detail="${detail:-${response:0:120}}"

    # 令牌有效但权限范围不足时，token 里显示的 scope 会缺少 delete。
    # 这是配置问题而非代码问题，必须给出可操作的提示，避免被当成偶发故障。
    if printf '%s' "$detail" | grep -qi "insufficient scope"; then
      die "令牌权限不足：${detail}
  DOCKERHUB_TOKEN 缺少 Delete 权限。请到 Docker Hub
  Account settings -> Personal access tokens 重新生成令牌，
  并勾选 Read & Write & Delete（只勾 Read & Write 无法删除镜像）。"
    fi
    die "获取 registry token 失败: ${detail}"
  fi

  printf '%s' "$response" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'
}

cmd_delete() {
  local repo="$1"
  shift
  [[ $# -gt 0 ]] || die "delete 至少需要一个 digest"

  require_credentials

  local token
  token="$(registry_token "$repo")"
  [[ -n "$token" ]] || die "registry token 为空"

  local digest code failed=0
  for digest in "$@"; do
    if [[ -z "$digest" ]]; then
      continue
    fi
    code="$(curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
      -H "Authorization: Bearer ${token}" \
      "${REGISTRY}/v2/${repo}/manifests/${digest}")" || code="000"

    case "$code" in
      202)
        echo "已删除无标签镜像 ${repo}@${digest}"
        ;;
      403)
        # 仍有标签指向它，说明是被保留的版本，属预期情况。
        echo "跳过 ${digest}：仍被其他标签引用"
        ;;
      404)
        echo "跳过 ${digest}：已不存在"
        ;;
      *)
        echo "警告：删除 ${digest} 返回 HTTP ${code}" >&2
        failed=1
        ;;
    esac
  done

  # 清理失败不阻断发布流程，只以退出码提示。
  return "$failed"
}

main() {
  [[ $# -ge 1 ]] || die "用法: $0 {tag-digest|delete} <repo> ..."
  local cmd="$1"
  shift

  case "$cmd" in
    tag-digest)
      [[ $# -eq 2 ]] || die "用法: $0 tag-digest <repo> <tag>"
      cmd_tag_digest "$@"
      ;;
    delete)
      [[ $# -ge 2 ]] || die "用法: $0 delete <repo> <digest> [<digest>...]"
      cmd_delete "$@"
      ;;
    *)
      die "未知子命令: $cmd"
      ;;
  esac
}

main "$@"