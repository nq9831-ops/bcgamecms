#!/usr/bin/env bash
# 账本数据库备份（pg_dump 自定义格式，支持并行恢复）
# 用法: ./backup.sh [数据库URL] [输出目录]
# 默认目标: 本地开发实例 bcgame_test
set -euo pipefail

DB_URL="${1:-postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable}"
OUT_DIR="${2:-./backups}"

command -v pg_dump >/dev/null || { echo "pg_dump not found (install PostgreSQL)"; exit 1; }

mkdir -p "$OUT_DIR"
TIMESTAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$OUT_DIR/ledger-$TIMESTAMP.dump"

pg_dump "$DB_URL" --format=custom --file="$OUT"
echo "backup written: $OUT"
