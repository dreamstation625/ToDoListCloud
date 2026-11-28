#!/usr/bin/env python
"""校验 deploy/config.env.example 与代码里真实读取的环境变量一一对应。

这个脚本存在的理由：配置项名字写错**不会报错**。程序读的是
`TODOLIST_TIME_ZONE`，而示例里写成 `TODOLIST_TIMEZONE`（正确），
或者反过来少一个下划线，用户照着示例配完，那一项静默不生效——
他看到的现象是「我明明设了时区，怎么还是北京时间」，而无论怎么翻
日志都不会有线索，因为程序从来没问过那个名字。

同类事故还有三种形态：
  - 代码新增了配置项，示例没跟上 → 用户不知道有这个开关；
  - 示例里留着一个代码已删掉的项 → 用户设了，以为生效；
  - 示例把单位写错（MB 写成字节）→ 值差 100 万倍，且不报错。

所以这条检查必须进 CI：它便宜、确定、失败原因清晰。

用法：python scripts/check-config-example.py
退出码 0 表示一致，1 表示有偏差。
"""
import io
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
CONFIG_GO = ROOT / "internal" / "config" / "config.go"
ADMIN_GO = ROOT / "cmd" / "todolistcloud" / "admin.go"
EXAMPLE = ROOT / "deploy" / "config.env.example"


def code_vars() -> dict[str, str]:
    """返回 {变量名: 出现位置}。位置用于报错时指路。"""
    found: dict[str, str] = {}

    cfg = io.open(CONFIG_GO, encoding="utf-8").read()
    # env / envBool / envInt64 / envCookieSecure 四种读取方式，
    # 名字都在第一个参数里。
    for name in re.findall(
        r'env(?:Bool|Int64|CookieSecure)?\("(TODOLIST_[A-Z0-9_]+)"', cfg
    ):
        found[name] = str(CONFIG_GO.relative_to(ROOT))

    # config 包之外还有读取点（init-user / reset-password 的密码）。
    # 漏掉这里会误判成「示例里多了一项」。
    for gofile in (ADMIN_GO,):
        if not gofile.exists():
            continue
        txt = io.open(gofile, encoding="utf-8").read()
        for name in re.findall(r'Getenv\("(TODOLIST_[A-Z0-9_]+)"', txt):
            found[name] = str(gofile.relative_to(ROOT))

    return found


def example_vars() -> tuple[set[str], set[str]]:
    """返回 (已赋值的变量, 仅注释出现但仍有说明的变量)。

    分开返回是因为两者都算「示例覆盖了」，但语义不同：
      - 赋值的：默认就生效；
      - 注释的：可选项，用户按需取消注释。
    只有**完全没出现**才算遗漏——那种情况下用户根本不知道有这个开关。
    """
    txt = io.open(EXAMPLE, encoding="utf-8").read()
    assigned = set(re.findall(r"^(TODOLIST_[A-Z0-9_]+)=", txt, re.M))
    commented = set(re.findall(r"^#\s*(TODOLIST_[A-Z0-9_]+)=", txt, re.M))
    return assigned, commented - assigned


def main() -> int:
    if not EXAMPLE.exists():
        print(f"缺少配置文件示例：{EXAMPLE.relative_to(ROOT)}", file=sys.stderr)
        return 1

    code = code_vars()
    assigned, commented = example_vars()
    documented = assigned | commented

    problems: list[str] = []

    missing = sorted(set(code) - documented)
    if missing:
        problems.append(
            "示例里完全没有提到这些配置项（用户不知道存在）:\n"
            + "\n".join(
                f"    {name}  （在 {code[name]} 读取）" for name in missing
            )
        )

    unknown = sorted(documented - set(code))
    if unknown:
        problems.append(
            "示例里写了这些项，但代码从不读取（设了也不生效）:\n"
            + "\n".join(f"    {name}" for name in unknown)
        )

    if problems:
        print("配置示例与代码不一致：", file=sys.stderr)
        for p in problems:
            print(p, file=sys.stderr)
        print(
            "\n修法：改 deploy/config.env.example，或在代码里补上对应读取点。",
            file=sys.stderr,
        )
        return 1

    print(
        f"配置示例一致：代码读取 {len(code)} 项，示例覆盖 {len(documented)} 项"
        f"（默认生效 {len(assigned)}，可选注释 {len(commented)}）"
    )
    return 0


if __name__ == "__main__":
    sys.exit(main())