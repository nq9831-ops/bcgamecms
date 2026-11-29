#!/usr/bin/env bash
set -euo pipefail
ROOT="${1:-assets}"
OUT="$ROOT/manifests/preview-reels"
mkdir -p "$OUT"

if command -v ffmpeg >/dev/null 2>&1; then
  FFMPEG="ffmpeg"
elif FFMPEG="$(node -e "const { createRequire } = require('node:module'); const req = createRequire(process.argv[1]); process.stdout.write(req('ffmpeg-static'))" "$ROOT/tools/package.json" 2>/dev/null)"; then
  :
else
  printf 'ffmpeg unavailable; install system FFmpeg or ffmpeg-static before building preview reels\n' >&2
  exit 1
fi

for batch in "$ROOT"/manifests/batches/*.json; do
  batch_id="$(basename "$batch" .json)"
  list="$OUT/${batch_id}.txt"
  : > "$list"
  while IFS= read -r game; do
    video="$ROOT/games/$game/video/${game}_3d-demo_16x9_muted.mp4"
    if [ ! -f "$video" ]; then
      video="$ROOT/games/$game/video/${game}_canvas-demo_16x9_muted.mp4"
    fi
    if [ ! -f "$video" ]; then
      video="$ROOT/games/$game/video/${game}_demo_16x9_muted.mp4"
    fi
    if [ -f "$video" ]; then
      printf "file '%s'\n" "$(cd "$(dirname "$video")" && pwd)/$(basename "$video")" >> "$list"
    fi
  done < <(node -e "console.log(JSON.parse(require('fs').readFileSync('$batch','utf8')).gameIds.join('\n'))")
  if [ -s "$list" ]; then
    "$FFMPEG" -y -f concat -safe 0 -i "$list" -c copy "$OUT/${batch_id}.mp4"
  fi
done

printf 'preview-reels=%s\n' "$(find "$OUT" -name '*.mp4' | wc -l | tr -d ' ')"
