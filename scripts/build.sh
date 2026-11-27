#!/usr/bin/env bash
# 构建脚本：先编译前端，再把产物嵌入二进制。
#
# 用法：
#   ./scripts/build.sh                # 当前平台
#   ./scripts/build.sh windows        # 交叉编译 Windows x64
#   ./scripts/build.sh linux          # 交叉编译 Linux x64
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"
COMMIT="${COMMIT:-$(git rev-parse --short HEAD 2>/dev/null || echo none)}"
BUILT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.builtAt=${BUILT_AT}"

TARGET="${1:-host}"
mkdir -p bin

# 前端必须先构建，否则 embed 的 dist 是旧的或占位内容。
echo "==> 构建前端"
(cd web && npm run build)

echo "==> 构建二进制 (${TARGET})"
case "$TARGET" in
  windows)
    GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" \
      -o bin/todolistcloud-windows-amd64.exe ./cmd/todolistcloud
    ;;
  linux)
    GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" \
      -o bin/todolistcloud-linux-amd64 ./cmd/todolistcloud
    ;;
  host)
    GOOS=$(go env GOOS) GOARCH=$(go env GOARCH) CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" \
      -o bin/todolistcloud ./cmd/todolistcloud
    ;;
  *)
    echo "未知目标: $TARGET（可选 host / windows / linux）" >&2
    exit 2
    ;;
esac

echo "==> 完成"
ls -lh bin/