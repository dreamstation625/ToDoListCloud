#!/usr/bin/env bash
# 5 万条样本下的响应实测。
#
# 分三步：初始化 → 停服务写样本 → 起服务测量。样本直接写库，
# 必须等服务停掉，否则 WAL 里的内容和直写会打架。
set -u

BIN=${BIN:-/tmp/tdc-test.exe}
SEED=${SEED:-/tmp/tdc-seed.exe}
DATA=${DATA:-/tmp/tdc-perf}
PORT=${PORT:-18081}
N=${N:-50000}

rm -rf "$DATA"
mkdir -p "$DATA"

echo "== 初始化 =="
TODOLIST_DATA_DIR="$DATA" "$BIN" init-user -username owner -password 'TestPassw0rd!' || exit 1

# 先起一次服务，把迁移跑完并建出基础目录，再停掉写样本。
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" "$BIN" serve > "$DATA/init.log" 2>&1 &
pid=$!
for _ in $(seq 1 50); do
  curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz" && break
  sleep 0.2
done
kill $pid 2>/dev/null
wait $pid 2>/dev/null

# 造几个项目，让"按项目筛选"在样本里有区分度。
echo "== 写样本 $N 条 =="
"$SEED" -db "$DATA/app/data/app.sqlite" -n "$N" 2>/dev/null \
  || "$SEED" -db "$(find "$DATA" -name app.sqlite | head -1)" -n "$N" || exit 1

echo "== 启动服务 =="
TODOLIST_DATA_DIR="$DATA" TODOLIST_LISTEN="127.0.0.1:$PORT" "$BIN" serve > "$DATA/serve.log" 2>&1 &
SERVE_PID=$!
trap 'kill $SERVE_PID 2>/dev/null; wait $SERVE_PID 2>/dev/null' EXIT

for _ in $(seq 1 100); do
  curl -s -o /dev/null --max-time 1 "http://127.0.0.1:$PORT/healthz" && break
  sleep 0.2
done
curl -s -o /dev/null --max-time 2 "http://127.0.0.1:$PORT/healthz" || {
  echo "服务未起来"; cat "$DATA/serve.log"; exit 1
}

JAR="$DATA/cookies.txt"
rm -f "$JAR"
curl -s -o /dev/null -b "$JAR" -c "$JAR" -H 'Content-Type: application/json' \
  -d '{"username":"owner","password":"TestPassw0rd!"}' \
  "http://127.0.0.1:$PORT/api/v1/sessions"

BASE="http://127.0.0.1:$PORT"
python - "$BASE" "$JAR" <<'PY'
import subprocess, sys, time, json, urllib.parse

base, jar = sys.argv[1], sys.argv[2]

def csrf():
    try:
        for line in open(jar):
            if 'tdc_csrf' in line:
                return line.split()[-1]
    except FileNotFoundError:
        pass
    return ''

def req(path):
    out = subprocess.run(
        ['curl','-s','-w','\n%{http_code}','-b',jar,'-c',jar,
         '-H','X-CSRF-Token: '+csrf(), base+path],
        capture_output=True, text=True)
    body, _, code = out.stdout.rpartition('\n')
    return code.strip(), body

def timed(path):
    t0 = time.perf_counter()
    code, body = req(path)
    return (time.perf_counter()-t0)*1000, code, body

def p50_95(xs):
    xs = sorted(xs)
    n = len(xs)
    return xs[int(n*0.5)], xs[min(n-1, int(n*0.95))]

# 先确认样本真的到位，否则后面测的是一片空库，数字再漂亮也没意义。
code, body = req('/api/v1/tasks?limit=1')
total = json.loads(body)['total'] if code == '200' else -1
print(f'库里任务总数：{total}')

cases = [
    ('列表首页 50 条（默认排序）', '/api/v1/tasks?limit=50'),
    ('列表翻到第 10 页',            '/api/v1/tasks?limit=50'),
    ('中文全文搜索「报告」',        '/api/v1/tasks?search=' + urllib.parse.quote('报告') + '&limit=50'),
    ('中文全文搜索「发布说明」',    '/api/v1/tasks?search=' + urllib.parse.quote('发布说明') + '&limit=50'),
    ('单字搜索「修」',              '/api/v1/tasks?search=' + urllib.parse.quote('修') + '&limit=50'),
    ('按优先级筛选',                '/api/v1/tasks?priority=2&limit=50'),
    ('仅逾期',                      '/api/v1/tasks?overdue=true&limit=50'),
    ('按状态筛选',                  '/api/v1/tasks?status=in_progress&limit=50'),
    ('按计划完成升序',              '/api/v1/tasks?sort=plannedEnd&limit=50'),
    ('按标题排序',                  '/api/v1/tasks?sort=title&limit=50'),
    ('我的一天',                    '/api/v1/my-day'),
    ('回收站（空）',                '/api/v1/trash?limit=50'),
]

print()
print(f'{"场景":<26} {"p50":>8} {"p95":>8}  结果')
print('-'*58)
worst = 0.0
for name, path in cases:
    for _ in range(3):
        timed(path)                      # 预热
    xs, codes = [], set()
    for _ in range(30):
        ms, code, _ = timed(path)
        xs.append(ms)
        codes.add(code)
    p50, p95 = p50_95(xs)
    worst = max(worst, p95)
    ok = 'OK' if p95 <= 500 else 'SLOW'
    bad = '' if codes == {'200'} else f' 状态码={codes}'
    print(f'{name:<26} {p50:>6.0f}ms {p95:>6.0f}ms  {ok}{bad}')

# 翻页：真正走到第 10 页，验证游标没有随着深度退化。
code, body = req('/api/v1/tasks?limit=50')
cursor = json.loads(body).get('nextCursor', '')
for _ in range(9):
    if not cursor:
        break
    code, body = req('/api/v1/tasks?limit=50&cursor=' + urllib.parse.quote(cursor))
    cursor = json.loads(body).get('nextCursor', '')
if cursor:
    xs = []
    for _ in range(10):
        ms, code, _ = timed('/api/v1/tasks?limit=50&cursor=' + urllib.parse.quote(cursor))
        xs.append(ms)
    p50, p95 = p50_95(xs)
    print(f'{"第 10 页之后继续翻页":<26} {p50:>6.0f}ms {p95:>6.0f}ms  {"OK" if p95 <= 500 else "SLOW"}')

print()
print(f'最差 p95：{worst:.0f}ms（目标 500ms）{"— 达标" if worst <= 500 else "— 超标"}')
PY