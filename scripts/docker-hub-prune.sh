#!/usr/bin/env bash
# 清理 Docker Hub 上已经没有标签指向的镜像清单。
#
# 为什么流程必须是这样：
#   Docker Hub 没有「列出无标签镜像」的接口。两个旧接口
#   `/v2/namespaces/{ns}/repositories/{repo}/images` 与
#   `/v2/namespaces/{ns}/delete-images` 已于 2023-12-11 退役，实测均返回 404。
#   官方 Registry API 只支持按 digest 删除清单，而且明确要求该 digest
#   已经没有任何标签指向，否则返回 403 Forbidden。
#
#   所以「删掉没有 tag 的镜像」只能反过来做：
#     1. 推送前记下目标标签当前指向的 digest（tag-digest）；
#     2. 覆盖推送新镜像，旧 digest 自然失去标签；
#     3. 按 digest 删除旧清单（delete）。
#
#   删除失败不中止流程：403 表示还有别的标签指向它（例如历史版本标签），
#   这种情况本就应当保留。
#
# 用法：
#   scripts/docker-hub-prune.sh tag-digest <repo> <tag>
#       打印该标签当前指向的 digest，不存在时打印空行并以 0 退出。
#   scripts/docker-hub-prune.sh delete <repo> <digest> [<digest>...]
#       按 digest 删除清单。已不存在或仍被引用的项跳过。
#
# 环境变量：
#   DOCKERHUB_USERNAME  Docker Hub 用户名
#   DOCKERHUB_TOKEN     访问令牌，需要该仓库的读、写、删权限
set -euo pipefail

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

require_env() {
  [[ -n "${DOCKERHUB_USERNAME:-}" ]] || die "缺少环境变量 DOCKERHUB_USERNAME"
  [[ -n "${DOCKERHUB_TOKEN:-}" ]] || die "缺少环境变量 DOCKERHUB_TOKEN"
}

# 取仓库范围的 bearer token。delete 权限必须在 scope 里显式声明，
# 只申请 push,pull 的话后续 DELETE 会被判 401。
registry_token() {
  local repo="$1"
  local response
  response="$(curl -fsS -u "${DOCKERHUB_USERNAME}:${DOCKERHUB_TOKEN}" \
    "${AUTH}?service=registry.docker.io&scope=repository:${repo}:pull,push,delete")" ||
    die "获取 registry token 失败"

  # 不依赖 jq：token 是响应里唯一的 "token" 字段，用 sed 提取足够稳。
  printf '%s' "$response" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'
}

cmd_tag_digest() {
  local repo="$1" tag="$2"
  local token digest
  token="$(registry_token "$repo")"
  [[ -n "$token" ]] || die "registry token 为空"

  # 标签不存在时 HEAD 返回 404，这里按「无历史镜像」处理，不算错误。
  digest="$(curl -sS -I -H "Authorization: Bearer ${token}" -H "Accept: ${ACCEPT}" \
    "${REGISTRY}/v2/${repo}/manifests/${tag}" |
    sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest: *//p' | tr -d '\r')"

  printf '%s\n' "$digest"
}

cmd_delete() {
  local repo="$1"
  shift
  [[ $# -gt 0 ]] || die "delete 至少需要一个 digest"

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
  require_env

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