#!/bin/sh
# Render poster.html to PNG: 1200×1600 (1x) and 2400×3200 (2x).
# Usage: ./render.sh [name]   → name.png and name@2x.png next to this script
cd "$(dirname "$0")"
N="${1:-poster}"
CH="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
for S in 1 2; do
  OUT="$N.png"; [ "$S" = 2 ] && OUT="$N@2x.png"
  "$CH" --headless=new --disable-gpu --hide-scrollbars --allow-file-access-from-files \
    --force-device-scale-factor=$S --window-size=1200,1600 --virtual-time-budget=4000 \
    --screenshot="$PWD/$OUT" "file://$PWD/poster.html" 2>/dev/null
  echo "$OUT"
done
