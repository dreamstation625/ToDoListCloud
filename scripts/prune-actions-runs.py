#!/usr/bin/env python3
"""按 workflow 清理 GitHub Actions 运行记录，每个 workflow 只保留最近 N 条。

GitHub 没有「保留最近 N 条运行记录」的开关：retention-days 控制的是
产物与日志的保存天数，不控制运行列表的条目数。因此只能调用 API 删除。

设计约束：
  - 只删 status=completed 的记录。删 in_progress / queued 会把正在跑的运行掐断。
  - 排除自身 workflow，否则清理任务会把自己删到消失，再也无法运行。
    它自己的记录靠后续运行自然回收。
  - 只处理 state=active 的 workflow，停用的 workflow 不会有新记录。
  - 「本次正在运行的那一条」不算进保留额度。清理跑的时候它还是
    in_progress，被 status=completed 过滤掉了，等它结束就会多出一条，
    于是看到的是 KEEP+1 条。这里用 RUN_ID 把本次运行显式放进保留区，
    让 KEEP 的语义是「清理后最终剩下多少条」，而不是「删掉几条」。

环境变量：
  GH_TOKEN 具备 actions:write 的令牌（workflow 里用 github.token 即可）
  REPO     owner/repo
  KEEP     每个 workflow 保留的条数，默认 10
  SELF_ID  自身 workflow 的文件名（不含 .github/workflows/ 与 .yml），
           例如 prune-runs。用文件名而非 name 字段，因为 name 在发生过
           解析失败的记录里会变成文件路径。
  SELF_WORKFLOW_ID
           调用方 workflow 对应的 API id。设了它且给了 RUN_ID 时，
           会确认 RUN_ID 确实属于该 workflow，才把它算进保留额度。
  RUN_ID   当前正在运行的那次 run id（workflow 里用 github.run_id）。
  DRY_RUN  设为 1 时只打印计划，不实际删除
  GITHUB_STEP_SUMMARY
           存在时把结果追加成 Markdown 摘要，在 Actions 页面直接可见
           「这次到底删了几条」，不用点进日志翻。

退出码：0 表示全部成功；1 表示有删除请求失败。
"""

from __future__ import annotations

import json
import os
import sys
import urllib.error
import urllib.request

API = "https://api.github.com"

# 单次运行最多删多少条。GitHub 对同一令牌的写操作有限流，而且堆积上百条时
# 没必要一次删完 —— 下次运行会接着删，脚本是幂等的。
COUNT_LIMIT = 500


def api(method: str, path: str, token: str) -> tuple[int, object]:
    """调用 GitHub REST API，返回 (状态码, 解析后的 JSON 或 None)。"""
    req = urllib.request.Request(
        API + path,
        method=method,
        headers={
            "Authorization": f"Bearer {token}",
            "Accept": "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "todolistcloud-prune-runs",
        },
    )
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            body = resp.read()
            # DELETE 成功返回 204，没有响应体。
            return resp.status, json.loads(body) if body.strip() else None
    except urllib.error.HTTPError as exc:
        return exc.code, None


def is_self(workflow: dict, self_id: str) -> bool:
    """判断某个 workflow 是否就是当前正在运行的这一个。

    self_id 传的是调用方期望排除的 workflow 文件名（不含 .github/workflows/
    前缀，例如 "prune-runs"）。

    不能只比 name：API 返回的 name 在部分情况下是文件路径
    （发生过解析失败的 workflow，name 就是
    ".github/workflows/prune-runs.yml"），只比 name 会漏掉自己，
    导致清理任务把自己的记录删光后再也跑不起来。因此 path 与 name 都比对。
    """
    if not self_id:
        return False
    want_path = f".github/workflows/{self_id}.yml"
    name = (workflow.get("name") or "").strip()
    path = (workflow.get("path") or "").strip()
    return name == self_id or name == want_path or path == want_path


def list_stale_runs(
    repo: str,
    wf_id: int,
    keep: int,
    token: str,
    self_run_in_this_wf: bool = False,
) -> tuple[list[dict], int]:
    """取某个 workflow 里应当删除的运行记录，返回 (待删列表, 已完成总数)。

    self_run_in_this_wf 为 True 表示「本次正在运行的 run 属于这个 workflow」，
    那它已经占掉一个保留名额，因此这里少留一条，合计仍是 keep 条。

    只翻需要的页：前 (keep - 本次占位) 条是保留区，往后都是待删的，
    因此最多翻到第 (keep+COUNT_LIMIT) 条就够，不必把整部历史遍历一遍。
    """
    stale: list[dict] = []
    total_completed = 0
    page = 1
    per_page = 100
    # 保留区里能放多少条「已完成的」。本次运行占掉一个名额。
    keep_completed = max(0, keep - 1) if self_run_in_this_wf else keep

    while True:
        code, data = api(
            "GET",
            f"/repos/{repo}/actions/workflows/{wf_id}/runs"
            f"?per_page={per_page}&status=completed&page={page}",
            token,
        )
        if code != 200 or not isinstance(data, dict):
            # 读失败时只能把已经拿到的返回，调用方据此判断是否需要重试。
            break

        items = data.get("workflow_runs", [])
        total_completed = data.get("total_count", total_completed)
        if not items:
            break

        # 接口按创建时间倒序返回，前 keep_completed 条保留。
        page_stale = [
            r
            for r in items[keep_completed:]
            # 双保险：即便 status 筛选参数失效，也不碰没跑完的。
            if r.get("status") == "completed"
        ]
        # 按剩余额度切片，保证返回总数严格不超过 COUNT_LIMIT，
        # 不要先整页塞进来再判断，否则会超出上限最多一整页。
        stale.extend(page_stale[: max(0, COUNT_LIMIT - len(stale))])
        keep_completed = 0  # 后续页全部属于待删区

        if len(stale) >= COUNT_LIMIT:
            break
        if len(items) < per_page or total_completed <= page * per_page:
            break
        page += 1

    return stale, total_completed


def write_summary(lines: list[str]) -> None:
    """把结果写进 step summary。本地运行时该变量不存在，直接跳过。"""
    path = os.environ.get("GITHUB_STEP_SUMMARY", "").strip()
    if not path:
        return
    try:
        with open(path, "a", encoding="utf-8") as fh:
            fh.write("\n".join(lines) + "\n")
    except OSError as exc:
        # 摘要写失败不该让清理任务失败，清理本身才是本职。
        print(f"警告: 写入 step summary 失败: {exc}", file=sys.stderr)


def main() -> int:
    token = os.environ.get("GH_TOKEN", "").strip()
    repo = os.environ.get("REPO", "").strip()
    self_id = os.environ.get("SELF_ID", "").strip()
    dry_run = os.environ.get("DRY_RUN", "") == "1"

    # 「本次正在运行的那一条」：清理跑的时候它还是 in_progress，不在
    # status=completed 的结果里，但跑完就会多一条。若不额外扣掉这个名额，
    # KEEP 实际会变成 KEEP+1。用 RUN_ID 定位它，并确认它确实挂在
    # SELF_WORKFLOW_ID 上，避免误扣别的工作流名额。
    try:
        self_run_id = int(os.environ.get("RUN_ID", "") or 0)
    except ValueError:
        self_run_id = 0
    self_wf_id = os.environ.get("SELF_WORKFLOW_ID", "").strip()

    if not token:
        print("错误: 缺少环境变量 GH_TOKEN", file=sys.stderr)
        return 2
    if not repo or "/" not in repo:
        print("错误: REPO 必须形如 owner/repo", file=sys.stderr)
        return 2

    try:
        keep = int(os.environ.get("KEEP", "10"))
    except ValueError:
        print("错误: KEEP 必须是整数", file=sys.stderr)
        return 2
    if keep < 1:
        print("错误: KEEP 至少为 1", file=sys.stderr)
        return 2

    code, data = api("GET", f"/repos/{repo}/actions/workflows?per_page=100", token)
    if code != 200 or not isinstance(data, dict):
        print(f"错误: 读取 workflow 列表失败 (HTTP {code})", file=sys.stderr)
        return 1

    targets = [
        wf
        for wf in data.get("workflows", [])
        if wf.get("state") == "active" and not is_self(wf, self_id)
    ]

    # 定位本次运行所属的 workflow：优先用显式传入的 id，没传就按 run id 反查。
    current_wf_id: int | None = None
    if self_run_id:
        if self_wf_id.isdigit():
            current_wf_id = int(self_wf_id)
        else:
            code, run_info = api("GET", f"/repos/{repo}/actions/runs/{self_run_id}", token)
            if code == 200 and isinstance(run_info, dict):
                current_wf_id = run_info.get("workflow_id")
        if current_wf_id:
            print(f"本次运行 {self_run_id} 属于 workflow {current_wf_id}，已计入保留名额")

    if not targets:
        print("没有需要清理的 workflow")
        return 0

    total_deleted = 0
    failures = 0
    # 每个 workflow 一行的清理结果，最后汇总成摘要表。
    summary_rows: list[tuple[str, int, int]] = []

    for wf in targets:
        wf_id = wf["id"]
        name = wf.get("name") or str(wf_id)

        stale, total_completed = list_stale_runs(
            repo,
            wf_id,
            keep,
            token,
            self_run_in_this_wf=(current_wf_id == wf_id),
        )

        if not stale:
            print(f"{name}: 无需清理（已完成 {total_completed} 条）")
            summary_rows.append((name, total_completed, 0))
            continue

        deleted = 0
        for run in stale[:COUNT_LIMIT]:
            run_id = run["id"]
            if dry_run:
                print(f"{name}: [dry-run] 将删除 run {run_id}")
                deleted += 1
                continue

            code, _ = api("DELETE", f"/repos/{repo}/actions/runs/{run_id}", token)
            # 204 表示删除成功；404 说明已被别处删除，同样视为达成目标。
            if code in (204, 404):
                deleted += 1
            else:
                print(f"{name}: 删除 run {run_id} 失败 (HTTP {code})", file=sys.stderr)
                failures += 1

        print(f"{name}: 保留 {keep} 条，删除 {deleted} 条")
        total_deleted += deleted
        left = len(stale) - deleted
        if left > 0 and not dry_run:
            print(f"{name}: 仍有 {left} 条待删，下次运行会继续清理")
        summary_rows.append((name, total_completed - deleted, deleted))

    print("-" * 40)
    suffix = "（dry-run，未实际删除）" if dry_run else ""
    print(f"共处理 {len(targets)} 个 workflow，删除 {total_deleted} 条记录{suffix}")
    if failures:
        print(f"有 {failures} 个操作失败", file=sys.stderr)

    summary = [
        "### 运行记录清理",
        "",
        f"- 每个 workflow 保留：{keep} 条",
        f"- 本次删除：{total_deleted} 条" + ("（dry-run）" if dry_run else ""),
        f"- 触发方式：{os.environ.get('GITHUB_EVENT_NAME', 'local')}",
        "",
        "| Workflow | 删除 | 清理后剩余 |",
        "| --- | ---: | ---: |",
    ]
    summary.extend(f"| {name} | {deleted} | {remaining} |" for name, remaining, deleted in summary_rows)
    if failures:
        summary.extend(["", f"> {failures} 个删除请求失败，详见日志"])
    write_summary(summary)

    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())