#!/usr/bin/env python3
"""把验收脚本里硬编码的 `python` 换成探测出来的解释器。

背景：Debian 12 / Ubuntu 22.04 起没有 `python` 这个别名（PEP 394），
而脚本里到处写 `python -c` / `python - <<PY`。命令不存在时，
命令行末尾的 `2>/dev/null` 会把 "command not found" 吞掉，于是
JSON 解析静默返回空串——所有 id 变空、所有断言跟着红，报出来的是
「未归入收件箱」「307 重定向」这类离根因很远的现象。

在 Linux 目标机上跑全量复测时实测踩到（verify-stage3 的 30 条断言
全红，根因只是一个解释器别名）。

这个脚本一次性改完所有验收脚本，避免逐个手改漏掉。

用法：
    python3 scripts/fix-python-alias.py
"""

import re
import sys

# 需要处理的脚本。
TARGETS = [
    "scripts/verify-stage2.sh",
    "scripts/verify-stage3.sh",
    "scripts/verify-stage4.sh",
    "scripts/verify-stage5.sh",
    "scripts/verify-stage6.sh",
    "scripts/verify-upgrade.sh",
]

# 探测块。插在 set -u 之后（或 shebang 注释块之后的第一处可执行位置）。
PROBE = '''
# 解释器名不能写死 `python`。
#
# Debian 12 / Ubuntu 22.04 起，`python` 这个别名已随 PEP 394 被各发行版
# 移除，只有 `python3`。而本脚本里大量 `python -c` / `python - <<PY`
# 的末尾都跟着 `2>/dev/null`——命令不存在时的 "command not found" 被
# 一起吞掉，于是 JSON 解析静默返回空串：
#
#   取不到 id → 路径变成 /api/v1/tasks//attachments → 服务端 307 规范化
#   → 后续每条断言都红，报出来的是「路由坏了」「鉴权坏了」。
#
# 在 Linux 目标机上跑全量复测时实测踩到，一次红了 30 条。
PY_BIN=$(command -v python3 || command -v python || true)
if [ -z "$PY_BIN" ]; then
  echo "需要 python3（用来解析 JSON 响应）；没找到。" >&2
  exit 1
fi
'''

# `python ` 出现在命令位置的各种形态。刻意不匹配注释（行首 # ）。
PATTERNS = [
    (re.compile(r'(?<![\w./-])python -c '), '"$PY_BIN" -c '),
    (re.compile(r'(?<![\w./-])python - '), '"$PY_BIN" - '),
    (re.compile(r'(?<![\w./-])python "\$'), '"$PY_BIN" "$'),
]


def already_has_probe(src):
    return "PY_BIN=" in src


def insert_probe(src):
    """插到 `set -u` / `set -uo pipefail` 之；没有就插在最后一行
    import 式的注释块之后。

    之所以认 `set -u`：这些脚本都在开头紧跟注释块写这一句，插在它后面
    能保证「先设好变量再使用」，不会出现 PY_BIN 尚未赋值的空串。
    """
    for i, line in enumerate(src.split("\n")):
        if line.strip().startswith("set -") or line.strip() == "set -euo pipefail":
            lines = src.split("\n")
            lines.insert(i + 1, PROBE.rstrip("\n"))
            return "\n".join(lines)
    return src + "\n" + PROBE


def fix(path):
    src = open(path, encoding="utf-8").read()
    if already_has_probe(src):
        print(f"{path}: 已有 PY_BIN，跳过")
        return False

    out_lines = []
    n_sub = 0
    for line in src.split("\n"):
        # 注释行不动：里面有大量「用 python 读」的说明。
        if line.lstrip().startswith("#"):
            out_lines.append(line)
            continue
        new = line
        for pat, rep in PATTERNS:
            new, k = pat.subn(rep, new)
            n_sub += k
        out_lines.append(new)

    fixed = "\n".join(out_lines)
    fixed = insert_probe(fixed)
    open(path, "w", encoding="utf-8", newline="\n").write(fixed)
    print(f"{path}: 替换 {n_sub} 处调用，已插入解释器探测")
    return True


def main():
    changed = 0
    for t in TARGETS:
        try:
            if fix(t):
                changed += 1
        except FileNotFoundError:
            print(f"{t}: 不存在，跳过", file=sys.stderr)
    print(f"\n共修改 {changed} 个文件")


if __name__ == "__main__":
    main()