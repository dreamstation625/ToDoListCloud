#!/usr/bin/env python3
"""把暂存目录打成发行压缩包，并保证包内权限位正确。

为什么不用系统 `tar` / `zip`：**它们会把构建机的文件权限原样带进包里**，
而 Windows 的 NTFS 经 Git Bash 的 POSIX 模拟层不保存执行位——`chmod 0755`
返回成功，`stat` 仍报 0644。于是在 Windows 上打出的 Linux tar.gz 里，
二进制是 0644；Linux 用户解压后 `./todolistcloud` 得到
`Permission denied`，而这个包在构建侧一处报错都没有。

`scripts/stage-dist.sh` 里已经为这件事留了一段警告，但警告只出现在
**构建者**的终端里。下载方拿到的是一个跑不起来的包，且没有任何线索。

所以打包这一步改用 Python 的 tarfile / zipfile，对二进制显式写
`mode=0o755`，与构建机是什么系统无关。CI 在 Linux 上跑时结果完全一致，
本地在 Windows 上打出的包也照样能直接执行——两边不再是「正式包能用、
本地包将就」。

用法：
    make-dist-archive.py <暂存目录> <输出包路径>

按输出路径的扩展名决定格式：
    .zip     → zip，二进制为 todolistcloud.exe
    .tar.gz  → tar.gz，二进制为 todolistcloud，权限 0755
"""

import os
import sys
import tarfile
import zipfile

# 需要带执行位的成员。目录里其余文件（README、LICENSE 等）保持 0644：
# 文档没有理由可执行，给 0755 只会在解压时多出一堆不该点的文件。
EXECUTABLES = {"todolistcloud"}


def collect(src):
    """返回 [(文件名, 绝对路径)]，按名字排序保证包内容稳定。

    排序不是为了好看：同样的输入每次产出字节一致的包，才能对
    「这个包是不是从这次提交打出来的」做校验和比对。
    """
    out = []
    for name in sorted(os.listdir(src)):
        p = os.path.join(src, name)
        if os.path.isfile(p):
            out.append((name, p))
    return out


def write_tar(items, dst):
    """打 tar.gz。只用 USTAR + gzip，不用 PAX。

    不加 format 时 tarfile 在遇到超长名字或非 ASCII 时会自动切到 PAX，
    产出里多出 ./.PAX 之类的伪成员——Linux 的 tar 认，但一些老工具
    （以及我们自己的 check-dist-package.py 的成员枚举）会被弄糊涂。
    这里的成员名都是 ASCII 短名，USTAR 完全够用。
    """
    with tarfile.open(dst, "w:gz", format=tarfile.USTAR_FORMAT) as t:
        for name, path in items:
            info = t.gettarinfo(path, arcname=name)
            # 显式覆盖权限，不继承源文件。
            info.mode = 0o755 if name in EXECUTABLES else 0o644
            info.uid = info.gid = 0
            info.uname = info.gname = ""
            with open(path, "rb") as f:
                t.addfile(info, f)


def write_zip(items, dst):
    """打 zip。

    zip 在 Unix 上没有真正的权限位概念，只有「外部属性」的高 16 位可以
    塞 POSIX mode。这里一并写上：解压方若是 Linux（或用 unzip 的
    `-X` 行为），拿到的 exe 也不会变成一个无意义的 0644 文件。
    对 Windows 用户而言这段是透明的。
    """
    with zipfile.ZipFile(dst, "w", zipfile.ZIP_DEFLATED) as z:
        for name, path in items:
            zi = zipfile.ZipInfo.from_file(path, arcname=name)
            zi.compress_type = zipfile.ZIP_DEFLATED
            mode = 0o755 if name in EXECUTABLES else 0o644
            zi.external_attr = (0o100000 | mode) << 16
            with open(path, "rb") as f:
                z.writestr(zi, f.read())


def main(argv):
    if len(argv) != 3:
        print("用法: make-dist-archive.py <暂存目录> <输出包路径>", file=sys.stderr)
        return 2

    src, dst = argv[1], argv[2]
    if not os.path.isdir(src):
        print(f"错误: 暂存目录不存在: {src}", file=sys.stderr)
        return 1

    items = collect(src)
    if not items:
        print(f"错误: 暂存目录是空的: {src}", file=sys.stderr)
        return 1

    if dst.endswith(".zip"):
        write_zip(items, dst)
    elif dst.endswith((".tar.gz", ".tgz")):
        write_tar(items, dst)
    else:
        print(f"错误: 不认识的包格式（只支持 .zip / .tar.gz）: {dst}", file=sys.stderr)
        return 1

    print(f"已打包 {len(items)} 个成员 → {dst}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))