#!/usr/bin/env bash
set -euo pipefail
ROOT="${1:-assets}"
ROOT_ABS="$(cd "$ROOT" && pwd)"
OUT="$ROOT_ABS/manifests/preview-reels"
mkdir -p "$OUT"

if command -v ffmpeg >/dev/null 2>&1; then
  FFMPEG="ffmpeg"
elif FFMPEG="$(node -e "const { createRequire } = require('node:module'); const req = createRequire(process.argv[1]); process.stdout.write(req('ffmpeg-static'))" "$ROOT_ABS/tools/package.json" 2>/dev/null)"; then
  :
else
  printf 'ffmpeg unavailable; install system FFmpeg or ffmpeg-static before building audio reel\n' >&2
  exit 1
fi

LIST="$OUT/audio-sfx.txt"
: > "$LIST"
while IFS= read -r sound; do
  printf "file '%s'\n" "$sound" >> "$LIST"
done < <(find "$ROOT_ABS/games" -path '*/audio/*_sfx.mp3' -type f | sort)

"$FFMPEG" -y -hide_banner -loglevel error -f concat -safe 0 -i "$LIST" -c copy "$OUT/audio-sfx-reel.mp3"
printf 'audio-sfx-reel=%s\n' "$OUT/audio-sfx-reel.mp3"
