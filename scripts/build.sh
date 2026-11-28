#!/usr/bin/env bash
# 兼容入口：真正的构建逻辑在仓库根目录的 build.sh。
#
# 这个文件只做转发，原因是有地方（文档、习惯、脚本）已经在调用
# scripts/build.sh，删掉会让它们静默失效；而保留一份完整实现必然与
# 根目录的版本漂移——两边都要维护「先前端后后端」的顺序、都要注入
# 同一组 ldflags，迟早出现「用这个脚本构建的产物少个字段」。
#
# 新代码请直接调用 ./build.sh。
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
exec "$ROOT/build.sh" "$@"