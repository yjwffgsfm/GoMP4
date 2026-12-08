#!/usr/bin/env bash
# 本地基准：vet → 测试 → 全部 benchmark，结果直接打印（不落文件）。
# Go 不在 PATH 时用便携工具链（Windows：%LOCALAPPDATA%/gomp4-toolchain/go/bin/go.exe）。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
GO_BIN="${GO_BIN:-}"

if [ -z "$GO_BIN" ]; then
  if command -v go >/dev/null 2>&1; then
    GO_BIN=go
  elif [ -x "${LOCALAPPDATA:-$HOME}/gomp4-toolchain/go/bin/go.exe" ]; then
    GO_BIN="${LOCALAPPDATA:-$HOME}/gomp4-toolchain/go/bin/go.exe"
  elif [ -x "$HOME/gomp4-toolchain/go/bin/go" ]; then
    GO_BIN="$HOME/gomp4-toolchain/go/bin/go"
  else
    echo "找不到 go：装一个 Go 1.24+，或用 GO_BIN=/path/to/go 指定" >&2
    exit 1
  fi
fi

cd "$ROOT/lite"
"$GO_BIN" version
"$GO_BIN" vet ./...
"$GO_BIN" test ./... -count=1

"$GO_BIN" test -run '^$' -bench . -benchmem -count=3 -benchtime=100ms

echo
echo "产品代码行数（非注释）："
"$ROOT/scripts/loc.sh"
