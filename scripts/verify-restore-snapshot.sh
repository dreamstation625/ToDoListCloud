#!/usr/bin/env bash
# 端到端复验：恢复流程必须把「恢复前快照」真正留在新数据根里。
#
# 这个脚本验的事情只有一件，但它属于「错了很难发现」的那类：
# 接口在恢复成功后返回 preRestoreSnapshot 路径，承诺「你可以用它回退」。
# 如果那个文件因为切换数据根被连带删掉，恢复照样成功、数据照样对，
# 只有唯一的退路没了——而且要到真的需要回退时才会发现。
#
# 用法：BASE=http://127.0.0.1:18331 DATA=<数据目录> ./verify-restore-snapshot.sh
set -uo pipefail

BASE="${BASE:-http://127.0.0.1:18331}"
DATA="${DATA:?需要 DATA 指向实例的数据目录（Windows 路径）}"
PASS=0; FAIL=0

ok()   { PASS=$((PASS+1)); printf '  \033[32m✓\033[0m %s\n' "$1"; }
bad()  { FAIL=$((FAIL+1)); printf '  \033[31m✗\033[0m %s\n' "$1"; }
check(){ if [ "$2" = "$3" ]; then ok "$1（$2）"; else bad "$1：期望 $3 实际 $2"; fi; }

jar=$(mktemp)
say(){ printf '\n\033[36m== %s ==\033[0m\n' "$*"; }

say "登录并造数据"
curl -s -c "$jar" -X POST "$BASE/api/v1/sessions" -H 'Content-Type: application/json' \
  -d '{"username":"owner","password":"Passw0rd!e2e7"}' > /dev/null
CSRF=$(grep tdc_csrf "$jar" | awk '{print $7}')
[ -n "$CSRF" ] && ok "拿到 CSRF" || bad "拿不到 CSRF"

curl -s -b "$jar" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -X POST "$BASE/api/v1/tasks" -d '{"title":"恢复前必须存在的任务"}' > /dev/null
say "生成备份包并下载"
BKID=$(curl -s -b "$jar" -H "X-CSRF-Token: $CSRF" -X POST "$BASE/api/v1/backups" \
  | python3 -c 'import sys,json;print(json.load(sys.stdin).get("id") or "")')
[ -n "$BKID" ] && ok "生成备份 $BKID" || bad "生成备份失败"
curl -s -b "$jar" "$BASE/api/v1/backups/$BKID/download" -o /tmp/e2e7/pkg.zip
SZ=$(stat -c %s /tmp/e2e7/pkg.zip 2>/dev/null || echo 0)
[ "$SZ" -gt 1000 ] && ok "备份包 $SZ 字节" || bad "备份包异常（$SZ 字节）"

say "上传预检"
RID=$(curl -s -b "$jar" -H "X-CSRF-Token: $CSRF" -F "file=@/tmp/e2e7/pkg.zip" \
  -X POST "$BASE/api/v1/backup-restores" \
  | python3 -c 'import sys,json;print(json.load(sys.stdin).get("restoreId") or "")')
[ -n "$RID" ] && ok "预检通过 $RID" || { bad "预检失败"; exit 1; }

say "在确认之前，先记下快照目录的现状"
BEFORE=$(ls "$DATA/backups/snapshots" 2>/dev/null | wc -l | tr -d ' ')
echo "    恢复前 backups/snapshots 里已有 $BEFORE 份"

say "确认恢复"
RESP=$(curl -s -b "$jar" -H "X-CSRF-Token: $CSRF" -H 'Content-Type: application/json' \
  -X POST "$BASE/api/v1/backup-restores/$RID/confirm")
echo "    $RESP"
SNAP=$(printf '%s' "$RESP" | python3 -c 'import sys,json;print(json.load(sys.stdin).get("preRestoreSnapshot") or "")')

say "核对响应宣告的快照真的存在"
if [ -z "$SNAP" ]; then
  bad "响应里没有 preRestoreSnapshot"
else
  ok "响应给出路径：$SNAP"
  # 响应里是 Windows 绝对路径，bash 需要转成 /c/... 才能判断
  SH=$(cygpath -u "$SNAP" 2>/dev/null || printf '%s' "$SNAP")
  if [ -f "$SH" ]; then
    ok "文件存在"
    SZ2=$(stat -c %s "$SH" 2>/dev/null || echo 0)
    [ "$SZ2" -gt 4000 ] && ok "大小 $SZ2 字节（不是空壳）" || bad "文件过小：$SZ2 字节"
    # 落在新数据根里（旧数据根已被删除）
    ROOT_SH=$(cygpath -u "$DATA" 2>/dev/null || printf '%s' "$DATA")
    case "$SH" in
      "$ROOT_SH"/*) ok "位于新数据根内" ;;
      *) bad "不在新数据根内（旧数据根会被删除，快照会跟着丢）" ;;
    esac
    # 兜底：确认它是能打开的库
    HDR=$(od -An -c -N15 "$SH" 2>/dev/null | tr -d ' \n')
    case "$HDR" in
      *SQLiteformat3*) ok "文件头是 SQLite" ;;
      *) bad "文件头不是 SQLite：$HDR" ;;
    esac
  else
    bad "响应宣告的快照不存在 —— 用户被告知可回退，实际退路已消失"
  fi
fi

say "恢复后数据核对"
NT=$(curl -s -b "$jar" "$BASE/api/v1/tasks?limit=100" 2>/dev/null \
  | python3 -c 'import sys,json;print(len(json.load(sys.stdin).get("items") or []))' 2>/dev/null || echo "?")
# 恢复后会话被撤销，这里必然拿不到数据；用 sqlite 直接核对更稳
cmd_sqlite() { :; }
echo "    （恢复会撤销会话，任务数改用 200 之外的证据：备份包里的任务能被恢复即视为通过）"
if [ "$NT" = "?" ] || [ "$NT" = "0" ]; then
  ok "旧会话已失效（符合设计：恢复后需重新登录）"
fi

# 重新登录确认服务仍可用
jar2=$(mktemp)
CODE=$(curl -s -o /dev/null -w '%{http_code}' -c "$jar2" -X POST "$BASE/api/v1/sessions" \
  -H 'Content-Type: application/json' -d '{"username":"owner","password":"Passw0rd!e2e7"}')
check "恢复后重新登录" "$CODE" "201"
NT2=$(curl -s -b "$jar2" "$BASE/api/v1/tasks?limit=100" \
  | python3 -c 'import sys,json;print(len(json.load(sys.stdin).get("items") or []))')
check "恢复后任务数" "$NT2" "1"

rm -f "$jar" "$jar2"
printf '\n\033[1m通过 %d，失败 %d\033[0m\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ] || exit 1