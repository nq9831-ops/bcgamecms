#!/usr/bin/env bash
# 账本数据库恢复（pg_restore，先清理再导入）
# 用法: ./restore.sh <dump文件> [数据库URL]
# 默认目标: 本地开发实例 bcgame_test
set -euo pipefail

DUMP="${1:?usage: restore.sh <dump-file> [db-url]}"
DB_URL="${2:-postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable}"

command -v pg_restore >/dev/null || { echo "pg_restore not found (install PostgreSQL)"; exit 1; }

pg_restore --clean --if-exists --dbname="$DB_URL" "$DUMP"
echo "restored from: $DUMP"
