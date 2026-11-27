#!/usr/bin/env bash
# 阶段 3 验收断言：内容与附件（AC-09 的后端部分）。
#
# 覆盖范围（逐条对应 docs/开发文档.md 的退出条件）：
#   - 附件上传、下载、预览、删除
#   - 中文文件名的 Content-Disposition 编码
#   - Range 请求（206 / 416）
#   - 权限：未登录一律 401
#   - 大小上限（413）
#   - 同名冲突
#   - 正文引用保护（409 + force）
#   - 回收站不动物理文件，彻底删除才清
#   - 类型识别与 Office 无转换器时的降级
#
# 每条断言都打 PASS/FAIL，最后汇总；有任何 FAIL 退出码非 0，
# 避免「跑完看到一堆输出但其实是红」。
set -u

BASE=${BASE:-http://127.0.0.1:18080}
USER=${USER_NAME:-owner}
PASS=${USER_PASS:-TestPassw0rd!}
JAR=$(mktemp)
TMPD=$(mktemp -d)

cleanup() {
  rm -f "$JAR"
  rm -rf "$TMPD"
}
trap cleanup EXIT

pass=0
fail=0
declare -a failures=()

ok() {
  local label=$1 cond=$2 extra=${3:-}
  if [ "$cond" = "1" ]; then
    pass=$((pass + 1))
    echo "PASS  $label"
  else
    fail=$((fail + 1))
    failures+=("$label${extra:+ — $extra}")
    echo "FAIL  $label${extra:+  — $extra}"
  fi
}

# 取 CSRF：登录后服务端会下发 tdc_csrf cookie，写请求必须回填这个头。
csrf() {
  awk '/tdc_csrf/ {print $7}' "$JAR" | tail -1
}

# 取 JSON 字段。sed 对 JSON 不可靠（对象嵌套、字段顺序都不可控），
# 这里统一用 python 读；容器里没 python 时退回 sed。
jget() {
  # jget <file> <key> [subkey]
  python - "$1" "$2" "${3:-}" <<'PY' 2>/dev/null
import json, sys
d = json.load(open(sys.argv[1]))
if len(sys.argv) > 3 and sys.argv[3]:
    print((d.get(sys.argv[2]) or {}).get(sys.argv[3], "") if isinstance(d.get(sys.argv[2]), dict) else "")
else:
    print(d.get(sys.argv[2], ""))
PY
}

api() {
  # api <method> <path> [extra curl args...]
  local method=$1 path=$2
  shift 2
  curl -s -o "$TMPD/body" -w '%{http_code}' -X "$method" \
    -b "$JAR" -c "$JAR" \
    -H "X-CSRF-Token: $(csrf)" \
    "$@" "$BASE$path"
}

echo "== 登录 =="
code=$(curl -s -o /dev/null -w '%{http_code}' -c "$JAR" \
  -H 'Content-Type: application/json' \
  -d "{\"username\":\"$USER\",\"password\":\"$PASS\"}" \
  "$BASE/api/v1/sessions")
ok "登录成功" "$([ "$code" = 201 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 建项目与任务 =="
code=$(api POST /api/v1/projects -H 'Content-Type: application/json' -d '{"name":"阶段3验收"}')
PID=$(jget "$TMPD/body" id)
ok "创建项目" "$([ "$code" = 201 ] && echo 1 || echo 0)" "status=$code"

code=$(api POST /api/v1/tasks -H 'Content-Type: application/json' \
  -d "{\"projectId\":\"$PID\",\"title\":\"附件与正文往返\"}")
TID=$(jget "$TMPD/body" id)
ok "创建任务" "$([ "$code" = 201 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 上传：中文名文本 =="
printf '一二三四五六七八九十' > "$TMPD/笔记.txt"
code=$(api POST "/api/v1/tasks/$TID/attachments" -F "file=@$TMPD/笔记.txt;type=text/plain")
AID=$(jget "$TMPD/body" id)
media=$(jget "$TMPD/body" mediaType)
pstate=$(jget "$TMPD/body" previewState)
ok "上传成功" "$([ "$code" = 201 ] && echo 1 || echo 0)" "status=$code"
ok "识别为 text/plain" "$([ "$media" = "text/plain" ] && echo 1 || echo 0)" "media=$media"
ok "文本预览态为 ready" "$([ "$pstate" = "ready" ] && echo 1 || echo 0)" "state=$pstate"

echo
echo "== 下载：Content-Disposition 与安全头 =="
headers=$(curl -s -D - -o "$TMPD/dl.txt" -b "$JAR" "$BASE/api/v1/attachments/$AID")
echo "$headers" > "$TMPD/dl.headers"
cd_ascii=$(printf '%s' "$headers" | grep -i '^content-disposition' || true)
ok "使用 attachment 语义" "$(printf '%s' "$cd_ascii" | grep -qi 'attachment' && echo 1 || echo 0)" "$cd_ascii"
ok "中文名走 RFC 5987" \
  "$(printf '%s' "$cd_ascii" | grep -q "filename\*=UTF-8''" && echo 1 || echo 0)" "$cd_ascii"
ok "有 ASCII 兜底名" \
  "$(printf '%s' "$cd_ascii" | grep -q 'filename="' && echo 1 || echo 0)" "$cd_ascii"
ok "带 nosniff" "$(printf '%s' "$headers" | grep -qi 'x-content-type-options: *nosniff' && echo 1 || echo 0)"
ok "带 CSP sandbox" "$(printf '%s' "$headers" | grep -qi 'content-security-policy: *sandbox' && echo 1 || echo 0)"
ok "禁止共享缓存" "$(printf '%s' "$headers" | grep -qi 'cache-control: *private' && echo 1 || echo 0)"
ok "下载内容一致" "$([ "$(cat "$TMPD/dl.txt")" = "一二三四五六七八九十" ] && echo 1 || echo 0)"

echo
echo "== Range 请求（音视频拖进度条依赖它）=="
code=$(curl -s -o "$TMPD/range.bin" -w '%{http_code}' -b "$JAR" \
  -H 'Range: bytes=0-2' "$BASE/api/v1/attachments/$AID")
crange=$(curl -s -D - -o /dev/null -b "$JAR" -H 'Range: bytes=0-2' \
  "$BASE/api/v1/attachments/$AID" | grep -i '^content-range' || true)
ok "分片请求返回 206" "$([ "$code" = 206 ] && echo 1 || echo 0)" "status=$code"
ok "Content-Range 正确" "$(printf '%s' "$crange" | grep -q 'bytes 0-2/' && echo 1 || echo 0)" "$crange"
ok "返回 3 字节" "$([ "$(wc -c < "$TMPD/range.bin")" = 3 ] && echo 1 || echo 0)" \
  "len=$(wc -c < "$TMPD/range.bin")"

code=$(curl -s -o /dev/null -w '%{http_code}' -b "$JAR" \
  -H 'Range: bytes=9999-' "$BASE/api/v1/attachments/$AID")
ok "越界 Range 返回 416" "$([ "$code" = 416 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 预览 =="
code=$(api GET "/api/v1/attachments/$AID/preview")
ok "文本预览 200" "$([ "$code" = 200 ] && echo 1 || echo 0)" "status=$code"
pv=$(curl -s -D - -o /dev/null -b "$JAR" "$BASE/api/v1/attachments/$AID/preview" |
  grep -i '^content-disposition' || true)
ok "预览用 inline" "$(printf '%s' "$pv" | grep -qi 'inline' && echo 1 || echo 0)" "$pv"

echo
echo "== 权限：未登录不得访问附件 =="
code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/v1/attachments/$AID")
ok "未登录下载 401" "$([ "$code" = 401 ] && echo 1 || echo 0)" "status=$code"
code=$(curl -s -o /dev/null -w '%{http_code}' "$BASE/api/v1/attachments/$AID/preview")
ok "未登录预览 401" "$([ "$code" = 401 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 冲突与错误码 =="
code=$(api POST "/api/v1/tasks/$TID/attachments" -F "file=@$TMPD/笔记.txt;type=text/plain")
ok "同名上传被拒" "$([ "$code" = 400 ] && echo 1 || echo 0)" "status=$code"

code=$(api GET "/api/v1/attachments/does-not-exist")
ok "不存在的附件 404" "$([ "$code" = 404 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 大小上限 =="
# 100 MiB + 1 字节。用 truncate 造稀疏文件：head -c 100MB /dev/zero
# 会真的写 100MB 到磁盘，慢且没必要——curl 读稀疏空洞得到的就是全零。
BIG=$((100 * 1024 * 1024 + 1))
truncate -s "$BIG" "$TMPD/big.bin" 2>/dev/null || head -c "$BIG" /dev/zero > "$TMPD/big.bin"
code=$(api POST "/api/v1/tasks/$TID/attachments" -F "file=@$TMPD/big.bin")
ok "超限返回 413" "$([ "$code" = 413 ] && echo 1 || echo 0)" "status=$code"
rm -f "$TMPD/big.bin"

echo
echo "== 类型识别与 Office 降级 =="
# 假的 docx：只是个 zip 头，转换器不在时应当归到 unsupported 而不是 500。
printf 'PK\003\004fake' > "$TMPD/报告.docx"
code=$(api POST "/api/v1/tasks/$TID/attachments" -F "file=@$TMPD/报告.docx")
OID=$(jget "$TMPD/body" id)
ostate=$(jget "$TMPD/body" previewState)
ok "假 docx 不报 500" "$([ "$code" = 201 ] && echo 1 || echo 0)" "status=$code"
ok "无转换器时降级为 unsupported" \
  "$([ "$ostate" = "unsupported" ] && echo 1 || echo 0)" "state=$ostate"
ok "降级时不返回 previewUrl" \
  "$(grep -q 'previewUrl' "$TMPD/body" && echo 0 || echo 1)"

code=$(api GET "/api/v1/attachments/$OID/preview")
ok "Office 预览返回 415" "$([ "$code" = 415 ] && echo 1 || echo 0)" "status=$code"
code=$(api GET "/api/v1/attachments/$OID")
ok "Office 仍可下载" "$([ "$code" = 200 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 正文引用保护 =="
code=$(api PATCH "/api/v1/tasks/$TID" -H 'Content-Type: application/json' \
  -d "{\"body\":\"见 ![](attachment://$AID) 这张图\",\"version\":1}")
ok "正文写入 attachment:// 引用" "$([ "$code" = 200 ] && echo 1 || echo 0)" "status=$code"

code=$(api DELETE "/api/v1/attachments/$AID")
# 用 python 取嵌套的 fields.references。sed 对 JSON 不可靠：
# references 在 fields 对象里，正则贪心匹配很容易抓到别的数字。
refs=$(jget "$TMPD/body" fields references)
ok "被引用的附件拒绝删除（409）" "$([ "$code" = 409 ] && echo 1 || echo 0)" "status=$code"
ok "409 里带引用次数" "$([ "${refs:-0}" = "1" ] && echo 1 || echo 0)" "references=$refs"

code=$(api DELETE "/api/v1/attachments/$AID?force=1")
ok "force=1 可强制移除" "$([ "$code" = 204 ] && echo 1 || echo 0)" "status=$code"

code=$(api GET "/api/v1/attachments/$AID")
ok "移除后下载 404" "$([ "$code" = 404 ] && echo 1 || echo 0)" "status=$code"

echo
echo "== 回收站不动物理文件，彻底删除才清 =="
printf '回收站测试' > "$TMPD/留存.txt"
api POST "/api/v1/tasks/$TID/attachments" -F "file=@$TMPD/留存.txt" > /dev/null
KID=$(jget "$TMPD/body" id)

api GET "/api/v1/tasks/$TID" > /dev/null
TV=$(jget "$TMPD/body" version)
code=$(api DELETE "/api/v1/tasks/$TID?version=$TV")
ok "任务移入回收站" "$([ "$code" = 200 ] || [ "$code" = 204 ] && echo 1 || echo 0)" "status=$code"

code=$(api GET "/api/v1/attachments/$KID")
ok "回收站中附件仍可下载" "$([ "$code" = 200 ] && echo 1 || echo 0)" "status=$code"

code=$(api DELETE "/api/v1/trash/$TID")
ok "彻底删除任务" "$([ "$code" = 204 ] || [ "$code" = 200 ] && echo 1 || echo 0)" "status=$code"

code=$(api GET "/api/v1/attachments/$KID")
ok "彻底删除后附件记录消失" "$([ "$code" = 404 ] && echo 1 || echo 0)" "status=$code"

echo
echo "======================================"
echo "汇总：$pass 通过 / $fail 失败"
if [ "$fail" -gt 0 ]; then
  for f in "${failures[@]}"; do
    echo "  ✗ $f"
  done
  exit 1
fi
exit 0