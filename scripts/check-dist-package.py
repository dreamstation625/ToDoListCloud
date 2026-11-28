#!/usr/bin/env python3
"""核对发行压缩包里到底有哪些文件，与发行清单逐项比对。

这个脚本存在的理由，和它检查的那种缺陷一样具体：**包里少一个文件
不会让任何构建步骤失败**。上一版的 release.yml 在打包时只写了二进制，
配置示例、OpenAPI、README、LICENSE 全都没进去，而 CI 从头到尾是绿的。
下载方解压后发现只有一个 todolistcloud，既不知道要配哪些环境变量，
也不知道 API 有哪些端点——而这条链路上一处报错都没有。

所以这里不看「构建成不成功」，只看「包里实际有什么」。

用法：
    check-dist-package.py out/*.zip out/*.tar.gz

可同时给出多个包；任何一个不合格都返回非零。
"""

import os
import sys
import tarfile
import zipfile

# 必需的成员。二进制按平台二选一，其余文档两份包都必须有。
REQUIRED_DOCS = [
    "README.md",
    "LICENSE",
    "config.env.example",
    "openapi.yaml",
]

# 允许出现在包里、但不强求的成员。
# 列出来是为了让「多出来的东西」也能被看见——发行包不该悄悄长出别的内容。
OPTIONAL = set()


def members_zip(path):
    with zipfile.ZipFile(path) as z:
        return [
            # 包内路径统一成 basename 比较：zip 里可能出现目录前缀。
            os.path.basename(n)
            for n in z.namelist()
            if not n.endswith("/")
        ]


def members_tar(path):
    with tarfile.open(path) as t:
        return [
            os.path.basename(m.name)
            for m in t.getmembers()
            if m.isfile()
        ]


def check(path):
    """返回该包的问题列表；空列表表示通过。"""
    problems = []

    if path.endswith(".zip"):
        names = members_zip(path)
    elif path.endswith((".tar.gz", ".tgz")):
        names = members_tar(path)
    else:
        return [f"{path}: 不认识的包格式（只支持 .zip / .tar.gz）"]

    present = set(names)

    # 二进制：Windows 包要 .exe，其它包要不带扩展名的。
    if path.endswith(".zip"):
        bin_name = "todolistcloud.exe"
    else:
        bin_name = "todolistcloud"

    if bin_name not in present:
        problems.append(
            f"{path}: 缺少二进制 {bin_name}（实际有: {sorted(present)}）"
        )

    for doc in REQUIRED_DOCS:
        if doc not in present:
            problems.append(f"{path}: 缺少 {doc}")

    # 非空检查：0 字节的 README 比没有更难发现，解压后才看出是空的。
    for name, info in _sizes(path).items():
        if info == 0:
            problems.append(f"{path}: {name} 是空文件（0 字节）")

    expected = {bin_name, *REQUIRED_DOCS} | OPTIONAL
    extra = present - expected
    if extra:
        # 不判失败，只提示。多出文件通常无害，但往往意味着打包脚本
        # 的清理逻辑失效（比如把 stage 目录里的临时产物也带进去了）。
        print(f"  提示: {path} 里有清单外的成员: {sorted(extra)}")

    return problems


def _sizes(path):
    """返回 {包内文件名: 字节数}。读不出来就跳过，不因它中断核对。"""
    out = {}
    try:
        if path.endswith(".zip"):
            with zipfile.ZipFile(path) as z:
                for i in z.infolist():
                    if not i.filename.endswith("/"):
                        out[os.path.basename(i.filename)] = i.file_size
        else:
            with tarfile.open(path) as t:
                for m in t.getmembers():
                    if m.isfile():
                        out[os.path.basename(m.name)] = m.size
    except Exception as e:  # noqa: BLE001
        print(f"  警告: 读取 {path} 成员大小失败: {e}")
    return out


def main(argv):
    if len(argv) < 2:
        print("用法: check-dist-package.py <包> [包...]", file=sys.stderr)
        return 2

    all_problems = []
    for path in argv[1:]:
        if not os.path.exists(path):
            all_problems.append(f"{path}: 文件不存在")
            continue
        print(f"检查 {path}")
        problems = check(path)
        if problems:
            for p in problems:
                print(f"  错误: {p}")
            all_problems.extend(problems)
        else:
            print("  通过")

    if all_problems:
        print(f"\n共 {len(all_problems)} 个问题", file=sys.stderr)
        return 1

    print(f"\n{len(argv) - 1} 个包全部合格")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))