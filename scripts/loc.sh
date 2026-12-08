#!/usr/bin/env bash
# 统计产品 Go 代码行数：非空、非纯注释，排除 *_test.go。
# 用法：scripts/loc.sh
set -euo pipefail
cd "$(dirname "$0")/../lite"

files=$(ls *.go | grep -v '_test\.go$')
total=0
for f in $files; do
  n=$(awk '{ line=$0; gsub(/^[ \t]+|[ \t]+$/, "", line);
             if (line == "" || line ~ /^\/\//) next; c++ }
           END { print c+0 }' "$f")
  printf '%6d  %s\n' "$n" "$f"
  total=$((total + n))
done
printf '%6d  合计\n' "$total"
