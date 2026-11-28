#!/usr/bin/env bash
set -euo pipefail
ROOT="${1:-assets}"
BATCH="${2:?usage: package-assets.sh <root> <batch-id>}"
ROOT_ABS="$(cd "$ROOT" && pwd)"
MANIFEST="$ROOT_ABS/manifests/batches/$BATCH.json"
OUT="$ROOT_ABS/packages/games-$BATCH.tar.gz"
mkdir -p "$ROOT_ABS/packages"

args=()
while IFS= read -r game; do
  args+=("games/$game")
done < <(node -e "console.log(JSON.parse(require('fs').readFileSync('$MANIFEST','utf8')).gameIds.join('\n'))")

tar -C "$ROOT_ABS" -czf "$OUT" "${args[@]}" manifests/catalog.json manifests/recipes.json manifests/licenses.json
shasum -a 256 "$OUT" > "$OUT.sha256"
printf '%s\n' "$OUT"
