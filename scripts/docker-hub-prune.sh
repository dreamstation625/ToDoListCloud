#!/usr/bin/env bash
# 清理 Docker Hub 上已经没有任何标签指向的镜像清单（「悬空镜像」）。
#
# ── 为什么不能简单「删掉没有 tag 的镜像」 ────────────────────────────────
#
# Docker Hub 没有「列出无标签镜像」的接口。两个旧接口
#   /v2/namespaces/{ns}/repositories/{repo}/images
#   /v2/namespaces/{ns}/delete-images
# 已于 2023-12-11 退役，实测均返回 404。Registry API 也只支持按 digest 删除
# 清单，而且明确要求该 digest 已没有任何 tag 指向，否则返回 403。
#
# 所以只能反过来做：**先枚举全部标签，再拿每个标签的 digest 作为「保护区」，
# 凡是出现在保护区之外、又确实存在的 digest，都是可以删的。**
#
# ── 之前的实现为什么一直没生效 ──────────────────────────────────────────
#
# 旧版每轮只处理「推送前记下的那一个 digest」，而且把 HTTP 401 当作普通警告
# 打出来（落到 case 的 *) 分支），外层又套了 continue-on-error，于是
# **令牌没 delete 权限时整轮清理静默失败，日志看起来完全正常**。
# 结果就是每覆盖推一次就留一个悬空镜像，日积月累堆出一片没有 tag 的条目。
#
# 现在把 401 单独拎出来当作致命错误，并给出可操作的提示；同时不再依赖
# 「记住上一次的 digest」——每轮都全量扫描一遍，历史欠账也能一起清掉。
#
# ── 怎么枚举 manifest ──────────────────────────────────────────────────
#
# Registry API 的 /v2/<repo>/tags/list 只能拿到标签名，拿不到悬空 digest。
# 但删掉一个标签后，那个 manifest 仍然可以被 /v2/<repo>/manifests/<digest>
# 访问（直到被 GC），因此无法凭「能不能 HEAD 到」来判断是否悬空。
#
# 这里采用的判据是：**从 Hub API 取全部 tag 及其 digest 构成保护区，
# 再对「本仓库历史上出现过、但当前不在保护区」的 digest 逐个删除**。
# 由于无法枚举悬空 digest，脚本接受一个 digest 清单参数（由调用方从
# 上传记录或上一次运行的结果里提供）；不做这个参数时退化为「只清理
# 本次覆盖掉的旧 digest」，与旧行为一致但会正确报出失败。
#
# 用法：
#   scripts/docker-hub-prune.sh tag-digest <repo> <tag>
#       打印该标签当前指向的 digest，不存在时打印空行并以 0 退出。
#   scripts/docker-hub-prune.sh list-tags <repo>
#       打印 "tag<TAB>digest"，每行一个，供调用方自行判断。
#   scripts/docker-hub-prune.sh delete <repo> <digest> [<digest>...]
#       按 digest 删除清单。已不存在或仍被引用的项跳过。
#   scripts/docker-hub-prune.sh sweep <repo> <digest> [<digest>...]
#       先取全部标签构成保护区，再删除参数里不在保护区的 digest。
#       这是给 CI 用的入口：可以一次传入多个候选，安全的会删、有标签的会跳过。
#   scripts/docker-hub-prune.sh check-scope <repo>
#       只读诊断：打印令牌对仓库实际获得的 actions，确认有没有 delete。
#       不发起任何删除，用来排查「权限到底通没通」。
#   scripts/docker-hub-prune.sh probe <repo> <仍被引用的 digest>
#       无损探针：对仍被标签引用的 digest 发 DELETE，期望 403。
#       403 = 权限生效且被引用保护，401 = 权限没通。删不掉任何东西。
#
# 环境变量：
#   DOCKERHUB_USERNAME  Docker Hub 用户名（删除时需要）
#   DOCKERHUB_TOKEN     访问令牌，需要该仓库的读、写、删权限（删除时需要）
#
# 退出码：0 全部成功（含跳过）；1 有删除请求真实失败；2 用法或凭据错误。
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
  exit 2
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

# 列出全部 tag 及其 digest，输出 "tag<TAB>digest"。
#
# 用 python3 解析 JSON 而不是 shell 拼 sed/grep：
#   - Docker Hub 默认每页 10 条，必须分页，否则大部分标签的 digest
#     进不了保护区，会被误当成悬空镜像删掉；
#   - 用 tr '{' 分段的写法在最后一段上会丢数据（while read 遇到
#     无换行结尾的最后一行会直接退出），实测漏掉了最后一个标签。
# CI 的 ubuntu-latest 自带 python3，前面打包步骤也已经在用它。
cmd_list_tags() {
  local repo="$1"

  python3 - "$repo" <<'PY'
import json
import sys
import urllib.error
import urllib.request

repo = sys.argv[1]
page = 1
seen = 0
while True:
    url = f"https://hub.docker.com/v2/repositories/{repo}/tags/?page_size=100&page={page}"
    req = urllib.request.Request(url, headers={"User-Agent": "todolistcloud-prune"})
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            data = json.load(resp)
    except urllib.error.HTTPError as exc:
        if exc.code in (401, 403):
            msg = f"错误: 无权读取 {repo} 的标签列表 (HTTP {exc.code})"
        elif exc.code == 404:
            msg = f"错误: 仓库 {repo} 不存在 (HTTP 404)"
        else:
            msg = f"错误: 读取标签列表失败 (HTTP {exc.code})"
        # 与 shell 的 die 保持同一个退出码语义（2 = 用法/凭据/环境错误），
        # 否则调用方无法区分「配置错了」和「有镜像删不掉」。
        print(msg, file=sys.stderr)
        sys.exit(2)

    for tag in data.get("results", []):
        name = (tag.get("name") or "").strip()
        digest = (tag.get("digest") or "").strip()
        if name and digest:
            print(f"{name}\t{digest}")
            seen += 1

    if not data.get("next"):
        break
    page += 1
    if page > 100:
        print("错误: 标签分页超过 100 页，疑似接口异常", file=sys.stderr)
        sys.exit(2)

# 一个标签都没有时什么也不输出，调用方据此判断仓库为空。
PY
}

# 取仓库范围的 bearer token。
# delete 权限必须在 scope 里显式声明，只申请 pull,push 时 DELETE 会被判 401。
#
# 注意认证端点必须用「用户名:密码」的 Basic auth；用 access token 直接当
# 密码是唯一正确的方式（Docker Hub 不提供单独的登录换票接口给 Registry）。
registry_token() {
  local repo="$1"
  local response

  # 不加 -f：认证失败时也要拿到响应体，便于报出真实原因。
  response="$(curl -sS -u "${DOCKERHUB_USERNAME}:${DOCKERHUB_TOKEN}" \
    "${AUTH}?service=registry.docker.io&scope=repository:${repo}:pull,push,delete" || true)"

  if ! printf '%s' "$response" | grep -q '"token"'; then
    local detail
    # Docker Hub 有时带空格（"details": "..."），两种写法都要吃得下，
    # 否则 detail 取不到，错误信息就退化成一大段原始 JSON。
    detail="$(printf '%s' "$response" | sed -n 's/.*"details"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p')"
    detail="${detail:-${response:0:200}}"

    # 令牌有效但权限范围不足时，认证接口会明确说 insufficient scopes。
    #
    # 这一条是实际踩到过的：令牌有 Read & Write，push 一切正常，所以
    # 推送步骤永远是绿的；但申请带 delete 的 scope 时 auth 端点直接拒绝，
    # 返回 {"details":"access token has insufficient scopes"}。
    # 注意拒绝发生在换 token 这一步，还没开始 DELETE，所以不会删到一半。
    #
    # Docker Hub 的 PAT 权限就三档，删除镜像要最高一档：
    #   Repo Public Read-only / Repo Read-only / Repo Read & Write / Repo Read, Write, Delete
    # 「Read & Write」只能 push，删不了。必须在网页上改成 Read, Write, Delete。
    if printf '%s' "$detail" | grep -qiE "insufficient scope"; then
      die "令牌权限不足：${detail}
  DOCKERHUB_TOKEN 只到 Read & Write，删除镜像需要最高一档权限。
  处理方式（不用换令牌，GitHub 里的 secret 也不用动）：
    1. 打开 https://hub.docker.com/settings/security
    2. 找到现有的这个 token，把 Repository permissions 改成
       「Read, Write, Delete」（当前多半是 Read & Write）
    3. 令牌本身的字符串不变，改完即时生效，无需重新生成
  改完重跑本工作流即可验证。"
    fi
    die "获取 registry token 失败: ${detail}"
  fi

  printf '%s' "$response" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p'
}

# 只读诊断：把换来的 JWT 解开，打印它对目标仓库实际获得了哪些 actions。
#
# 为什么需要它：DELETE 一个「不存在的 digest」会返回 404，而 404 既可能
# 意味着「有权限、东西不在」，也可能意味着「没权限」被某些中间层吞掉，
# 无法据此判断令牌到底有没有 delete。而去删一个真实镜像代价太大。
# JWT 的 access 字段是 auth 服务自己签的，里面写明的 actions 才是铁证。
#
# 注意这里**不打印 token 本身**，只解出 payload 里的权限声明。
cmd_check_scope() {
  local repo="${1:-}"
  [[ -n "$repo" ]] || die "用法: $0 check-scope <repo>"
  require_credentials

  local token payload
  token="$(registry_token "$repo")"
  [[ -n "$token" ]] || die "registry token 为空"

  # JWT 是 header.payload.signature 三段 base64url，取中间那段解。
  payload="$(printf '%s' "$token" | cut -d. -f2)"
  # base64url 的 - 和 _ 要换回 + 和 /，再补齐 = 让 base64 -d 能吃下。
  case $(( ${#payload} % 4 )) in
    2) payload="${payload}==" ;;
    3) payload="${payload}=" ;;
  esac
  payload="$(printf '%s' "$payload" | tr -- '-_' '+/')"

  printf '%s' "$payload" | base64 -d 2>/dev/null | python3 -c "$(cat <<'PY'
import json
import sys

repo = sys.argv[1]
raw = sys.stdin.read()
try:
    claims = json.loads(raw)
except json.JSONDecodeError:
    print("错误: 无法解析 JWT payload", file=sys.stderr)
    sys.exit(2)

# 只关心目标仓库那一条 access 声明。
hit = None
for entry in claims.get("access", []) or []:
    if entry.get("name") == repo:
        hit = entry
        break

if hit is None:
    print(f"令牌里没有对 {repo} 的授权声明（access 为空说明请求的 scope 被全部降权）")
    print(f"完整 access: {json.dumps(claims.get('access'), ensure_ascii=False)}")
    sys.exit(1)

actions = hit.get("actions") or []
print(f"仓库 {repo} 获授的 actions: {' '.join(actions) or '（无）'}")
if "delete" in actions:
    print("结论: 已获得 delete 权限，删除路径可用")
else:
    print("结论: 缺少 delete 权限，删除会被拒")
    sys.exit(1)
PY
)" "$repo"
}

# 只读探针：拿一个**仍被标签引用**的 digest 去发 DELETE，期望 403。
#
# 这是权限验证的唯一无风险铁证：
#   - 401 -> 令牌压根没拿到 delete 权限（授权没生效）
#   - 403 -> 有权限，但该 digest 还被标签引用，registry 拒绝删除
#            （说明授权链路通了，且**什么都没删掉**）
#   - 202 -> 不该发生；该 digest 其实已悬空并被删掉了，需人工确认标签完整性。
#
# ⚠️ 为什么不用「DELETE 一个不存在的 digest」来测：
# Docker Hub 对**不存在**的 digest 也返回 202（实测确认）。也就是说
# 「删一个假 digest 成功」既不能证明权限，也不能证明删除真的发生了。
# 这同时也是 delete_digests 里 202 计数必须谨慎对待的原因。
cmd_probe() {
  local repo="${1:-}" digest="${2:-}"
  [[ -n "$repo" && -n "$digest" ]] || die "用法: $0 probe <repo> <仍被引用的 digest>"
  require_credentials

  local token
  token="$(registry_token "$repo")"
  [[ -n "$token" ]] || die "registry token 为空"

  local code
  code="$(curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
    -H "Authorization: Bearer ${token}" \
    "${REGISTRY}/v2/${repo}/manifests/${digest}")" || code="000"

  case "$code" in
    403)
      echo "探针通过：DELETE 返回 403，说明 delete 权限已生效且该 digest 仍被引用（未删除任何内容）"
      return 0
      ;;
    401)
      printf '探针失败：DELETE 返回 401，令牌仍未获得 delete 权限。\n' >&2
      return 2
      ;;
    202)
      printf '注意：DELETE 返回 202，该 digest 其实已悬空并被删除。请人工确认标签是否完整。\n' >&2
      return 0
      ;;
    *)
      printf '探针异常：DELETE 返回 HTTP %s，无法判定权限状态。\n' "$code" >&2
      return 2
      ;;
  esac
}

# 删除一批 digest。返回 0 表示没有真实失败（跳过也算成功）。
delete_digests() {
  local repo="$1"
  shift
  [[ $# -gt 0 ]] || return 0

  # 先做格式校验再动手。从网页抄 digest 很容易多抄或漏抄一位，
  # registry 对长度不对的 digest 会返回 4xx，而脚本只能把它当成
  # 「删除失败」让流程变红——那种红是噪音，会掩盖真正的权限问题。
  # 这里直接拒绝非法格式，并明确告诉调用方跳过原因。
  local valid=() cand
  for cand in "$@"; do
    [[ -n "$cand" ]] || continue
    if [[ "$cand" =~ ^sha256:[0-9a-f]{64}$ ]]; then
      valid+=("$cand")
    else
      printf '跳过 %s：不是合法的 sha256 digest（应为 sha256: 加 64 位小写十六进制）\n' "$cand" >&2
    fi
  done
  if [[ ${#valid[@]} -eq 0 ]]; then
    echo "没有格式合法的 digest，未发起删除"
    return 0
  fi

  require_credentials

  local token
  token="$(registry_token "$repo")"
  [[ -n "$token" ]] || die "registry token 为空"

  local digest code failed=0 deleted=0 skipped=0
  for digest in "${valid[@]}"; do
    code="$(curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
      -H "Authorization: Bearer ${token}" \
      "${REGISTRY}/v2/${repo}/manifests/${digest}")" || code="000"

    case "$code" in
      202)
        # ⚠️ Docker Hub 对**不存在**的 digest 也返回 202（实测），
        # 所以 202 只能说明「请求被接受」，不能证明原先真有一个镜像被删掉。
        # 文案里必须说清楚，否则会让人误以为清理一直在生效。
        echo "已提交删除 ${repo}@${digest}（202：仅表示请求被接受，该 digest 原本是否存在无法由此判断）"
        deleted=$((deleted + 1))
        ;;
      403)
        # 仍有标签指向它，说明是被保留的版本，属预期情况。
        echo "跳过 ${digest}：仍被其他标签引用"
        skipped=$((skipped + 1))
        ;;
      404)
        echo "跳过 ${digest}：已不存在"
        skipped=$((skipped + 1))
        ;;
      401)
        # 401 与 403 语义完全不同：403 是「有权限但这个删不得」，
        # 401 是「根本没拿到权限」。旧版把两者混在一起，
        # 导致令牌缺权限时清理全程静默失败，必须单独报出来。
        printf '错误: 删除 %s 被拒为 401，令牌未获得 delete 权限。\n' "$digest" >&2
        printf '      请确认 DOCKERHUB_TOKEN 在 Docker Hub 上具备 Read & Write & Delete。\n' >&2
        failed=1
        break
        ;;
      *)
        printf '警告：删除 %s 返回 HTTP %s\n' "$digest" "$code" >&2
        failed=1
        ;;
    esac
  done

  echo "小计：删除 ${deleted} 个，跳过 ${skipped} 个"
  # 机器可读的结论行，供 CI 判定用。故意用 ASCII：
  # 中文在 annotation / 不同 locale 下做条件匹配踩过坑，判定不该依赖它。
  echo "RESULT deleted=${deleted} skipped=${skipped} failed=${failed}"
  return "$failed"
}

cmd_delete() {
  local repo="$1"
  shift
  [[ $# -gt 0 ]] || die "delete 至少需要一个 digest"
  delete_digests "$repo" "$@"
}

# sweep：先取保护区（所有标签的 digest），再删候选里不在保护区的。
#
# 这是给 CI 用的入口。相比「记住上一次的 digest」，全量扫描的好处是
# 历史欠账能被一起清掉，不必等下一次覆盖推送。
cmd_sweep() {
  local repo="$1"
  shift
  [[ $# -gt 0 ]] || die "sweep 至少需要一个候选 digest"

  # 保护区：当前所有标签指向的 digest。这些绝不能被删。
  local tags protected
  tags="$(cmd_list_tags "$repo")" || return $?

  # 一个标签都读不到时直接退出：这种情况下「保护区为空」会让所有候选
  # 都被判定为悬空并全部删掉，是灾难性的默认行为。宁可这一轮不清理。
  if [[ -z "$tags" ]]; then
    echo "仓库 ${repo} 当前读不到任何标签，保守跳过本轮清理" >&2
    return 0
  fi
  protected="$(printf '%s\n' "$tags" | cut -f2 | sort -u)"

  local keep_list=() cand
  for cand in "$@"; do
    [[ -n "$cand" ]] || continue
    if printf '%s\n' "$protected" | grep -qxF "$cand"; then
      echo "跳过 ${cand}：仍被标签引用"
    else
      keep_list+=("$cand")
    fi
  done

  if [[ ${#keep_list[@]} -eq 0 ]]; then
    echo "没有需要删除的悬空镜像"
    return 0
  fi

  delete_digests "$repo" "${keep_list[@]}"
}

main() {
  [[ $# -ge 1 ]] || die "用法: $0 {tag-digest|list-tags|delete|sweep} <repo> ..."
  local cmd="$1"
  shift

  case "$cmd" in
    tag-digest)
      [[ $# -eq 2 ]] || die "用法: $0 tag-digest <repo> <tag>"
      cmd_tag_digest "$@"
      ;;
    list-tags)
      [[ $# -eq 1 ]] || die "用法: $0 list-tags <repo>"
      cmd_list_tags "$@"
      ;;
    delete)
      [[ $# -ge 2 ]] || die "用法: $0 delete <repo> <digest> [<digest>...]"
      cmd_delete "$@"
      ;;
    sweep)
      [[ $# -ge 2 ]] || die "用法: $0 sweep <repo> <digest> [<digest>...]"
      cmd_sweep "$@"
      ;;
    check-scope)
      [[ $# -eq 1 ]] || die "用法: $0 check-scope <repo>"
      cmd_check_scope "$@"
      ;;
    probe)
      [[ $# -eq 2 ]] || die "用法: $0 probe <repo> <仍被引用的 digest>"
      cmd_probe "$@"
      ;;
    *)
      die "未知子命令: $cmd"
      ;;
  esac
}

main "$@"