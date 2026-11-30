#!/usr/bin/env python3
"""从发行压缩包里取出单个二进制，改名后落到指定目录。

这个脚本诞生的原因是一次真实的发布事故：v1.0.0 打上标签后，
release.yml 里推送镜像那个 job 在第一步就红了——

    tar: ./todolistcloud: Not found in archive

而前端的构建、两平台的编译、打包、核对包内容、上传产物**全部是绿的**。
也就是说，`scripts/check-dist-package.py` 已经确认「包里有 todolistcloud」，
下一行 `tar -xzf ... ./todolistcloud` 却说找不到它。

两边都没错。错的是它们对「成员叫什么」有两种假设：

  - 归档由 `scripts/make-dist-archive.py` 生成，arcname 就是裸文件名
    `todolistcloud`；
  - 解包写的是 `./todolistcloud`。

v0.1.1 那次能过，是因为当时归档还是 `tar -czf ... -C stage .` 打的，
成员名自带 `./` 前缀。后来打包改走 make-dist-archive.py 去掉前缀，
而解包这一行没跟着改——**打包器的 arcname 与解包器的字面路径被隐式地
绑在了一起，中间没有任何一处校验**。

所以这里不写死任何前缀：打开归档，按 basename 找到那个二进制，
只解出它一个成员，写出时直接改成调用方要的名字。

两条约束是刻意的：

1. **只抽二进制，不整包解开**。包里还带着 README / LICENSE / openapi.yaml，
   整包解进 bin/ 会让它们跟着 `COPY` 进镜像（.dockerignore 管不到
   构建过程中新出现的文件）。
2. **权限显式写成 0755**，不沿用归档里的 mode。归档里本来就是 0755，
   但这一步再写一次成本为零，而 Windows 上构建、或产物经中转后丢位，
   镜像能构建成功却在容器启动时 `exec: permission denied`——这个坑
   踩过了。

用法：
    extract-dist-binary.py <归档路径> <输出目录> <输出文件名> [包内成员名]

最后一个参数默认 `todolistcloud`，即发行包内二进制的固定名字。
"""

import os
import sys
import tarfile
import zipfile

# 发行包内二进制的固定名字（Windows 包是 .exe，这里只处理 Linux 包）。
DEFAULT_MEMBER = "todolistcloud"


def find_member(names, want):
    """在成员名列表里按 basename 找目标，返回归档内的完整路径。

    `names` 里可能同时存在 `todolistcloud`、`./todolistcloud`、
    `todolistcloud-v1.0.0/todolistcloud` 这些写法，全部视为命中——
    解包方不该关心打包方用了哪种前缀。
    """
    hits = [n for n in names if os.path.basename(n) == want]
    if not hits:
        return None
    # 命中多个时取路径层级最浅的那个：`todolistcloud` 优先于
    # `pkg/todolistcloud`，避免把包里的副本当成主件。
    return min(hits, key=lambda n: (n.count("/"), n))


def extract_tar(archive, dest_dir, out_name, want):
    with tarfile.open(archive) as t:
        members = [m for m in t.getmembers() if m.isfile()]
        found = find_member([m.name for m in members], want)
        if found is None:
            actual = sorted(os.path.basename(m.name) for m in members)
            raise SystemExit(
                f"错误: 归档 {archive} 里找不到成员 {want}（实际有: {actual}）"
            )
        member = next(m for m in members if m.name == found)
        src = t.extractfile(member)
        if src is None:
            raise SystemExit(f"错误: 无法读取 {archive}:{found}")

        out_path = os.path.join(dest_dir, out_name)
        with src, open(out_path, "wb") as f:
            while True:
                chunk = src.read(1024 * 1024)
                if not chunk:
                    break
                f.write(chunk)
        # 不继承归档里的 mode，显式给执行位。
        os.chmod(out_path, 0o755)
        return out_path, member.size


def extract_zip(archive, dest_dir, out_name, want):
    with zipfile.ZipFile(archive) as z:
        infos = [i for i in z.infolist() if not i.filename.endswith("/")]
        found = find_member([i.filename for i in infos], want)
        if found is None:
            actual = sorted(os.path.basename(i.filename) for i in infos)
            raise SystemExit(
                f"错误: 归档 {archive} 里找不到成员 {want}（实际有: {actual}）"
            )
        info = next(i for i in infos if i.filename == found)
        out_path = os.path.join(dest_dir, out_name)
        with z.open(info) as src, open(out_path, "wb") as f:
            while True:
                chunk = src.read(1024 * 1024)
                if not chunk:
                    break
                f.write(chunk)
        os.chmod(out_path, 0o755)
        return out_path, info.file_size


def main(argv):
    if len(argv) not in (4, 5):
        print(
            "用法: extract-dist-binary.py <归档路径> <输出目录> <输出文件名> [包内成员名]",
            file=sys.stderr,
        )
        return 2

    archive, dest_dir, out_name = argv[1], argv[2], argv[3]
    want = argv[4] if len(argv) == 5 else DEFAULT_MEMBER

    if not os.path.isfile(archive):
        print(f"错误: 归档不存在: {archive}", file=sys.stderr)
        return 1

    os.makedirs(dest_dir, exist_ok=True)

    # 按扩展名分派，不靠「试着 open 一下」——tarfile 对 zip 会抛
    # ReadError，而对损坏的 tar.gz 也一样，两者分不开。
    if archive.endswith(".zip"):
        out_path, size = extract_zip(archive, dest_dir, out_name, want)
    elif archive.endswith((".tar.gz", ".tgz")):
        out_path, size = extract_tar(archive, dest_dir, out_name, want)
    else:
        print(f"错误: 不认识的包格式（只支持 .zip / .tar.gz）: {archive}", file=sys.stderr)
        return 1

    if size == 0:
        # 空文件比缺文件更难发现：解压「成功」了，跑起来才报格式错误。
        print(f"错误: 取出的 {out_path} 是空文件", file=sys.stderr)
        return 1

    print(f"已取出 {archive}:{want} → {out_path}（{size} 字节，mode 0755）")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))