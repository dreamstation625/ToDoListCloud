#!/usr/bin/env python3
"""核对发行压缩包里到底有哪些文件，与发行清单逐项比对。

这个脚本存在的理由，和它检查的那种缺陷一样具体：**包里少一个文件
不会让任何构建步骤失败**。上一版的 release.yml 在打包时只写了二进制，
配置示例、OpenAPI、README、LICENSE 全都没进去，而 CI 从头到尾是绿的。
下载方解压后发现只有一个 todolistcloud，既不知道要配哪些环境变量，
也不知道 API 有哪些端点——而这条链路上一处报错都没有。

所以这里不看「构建成不成功」，只看「包里实际有什么」。

**另外还要看成员的权限位。** 这一点同样是被真实故障逼出来的：
在 Windows 上打的 Linux tar.gz，二进制是 0644——Linux 用户解压后
`./todolistcloud` 得到 `Permission denied`，而上面所有检查（成员齐、
非空、能解开）全部通过。原因是 NTFS 经 Git Bash 的 POSIX 模拟层不存
执行位，`chmod 0755` 返回成功但 `stat` 仍报 0644，`tar -czf` 就照抄了。
现在打包改走 scripts/make-dist-archive.py 显式写 mode，而这个脚本负责
在打包之后把它核对出来——否则同一个缺陷会以「本地产的包不能用、
CI 产的包能用」的形式再回来一次。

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


def modes_tar(path):
    """返回 {包内文件名: 权限位}，只取普通文件。"""
    with tarfile.open(path) as t:
        return {os.path.basename(m.name): m.mode for m in t.getmembers() if m.isfile()}


def modes_zip(path):
    """从外部属性的高 16 位取出 POSIX mode。

    zip 没有独立的权限字段，Unix 打包工具把它塞进 external_attr 的高位
    （低 16 位留给 DOS 属性）。没写过这个字段的包，高 16 位是 0，
    此时**不能判失败**——那是「打包工具没记」，不是「权限错了」，
    我们无从判断。只在有值时核对。
    """
    out = {}
    with zipfile.ZipFile(path) as z:
        for i in z.infolist():
            if i.filename.endswith("/"):
                continue
            high = (i.external_attr >> 16) & 0o777
            if high:
                out[os.path.basename(i.filename)] = high
    return out


def check_exec_bit(path, bin_name):
    """Linux 包里的二进制必须可执行。

    这不是「风格问题」。tar 会原样保留归档里的 mode，解压后由内核据此
    决定能不能执行；0644 的二进制解压出来就是一个「存在但跑不起来」的
    文件，报错是 `Permission denied`，看起来像用户没 chmod，实际是包里
    就没给位。下载方的第一个动作恰好就是 `./todolistcloud serve`。
    """
    if path.endswith(".zip"):
        modes = modes_zip(path)
    else:
        modes = modes_tar(path)

    if bin_name not in modes:
        return []  # 成员缺失已由前面的检查报过，不重复报。
    mode = modes[bin_name]
    if not mode & 0o111:
        return [
            f"{path}: {bin_name} 没有执行位（mode={oct(mode)}）；"
            f"解压后 ./{bin_name} 会报 Permission denied。"
            f"打包请走 scripts/make-dist-archive.py"
        ]
    return []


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
    else:
        # 只有 Windows 包不查执行位：zip 装的 .exe 靠扩展名识别，
        # Unix mode 对它没有意义。
        if bin_name != "todolistcloud.exe":
            problems.extend(check_exec_bit(path, bin_name))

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