#!/usr/bin/env bash
# Renders the share images (PNG) from their editable sources with headless
# Chrome, Chromium or Edge. Set BROWSER to pick a binary explicitly.
#   site/assets/og.svg                  -> site/assets/og.png             (1200x630)
#   marketing/images/architecture.svg   -> marketing/images/architecture.png   (1600x900)
#   marketing/images/replay-triage.html -> marketing/images/replay-triage.png  (1600x1400)
set -euo pipefail
cd "$(dirname "$0")/.."

browser="${BROWSER:-}"
if [ -z "$browser" ]; then
  for b in google-chrome chromium chromium-browser msedge \
    "/c/Program Files/Google/Chrome/Application/chrome.exe" \
    "/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe" \
    "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; do
    if command -v "$b" >/dev/null 2>&1 || [ -x "$b" ]; then browser="$b"; break; fi
  done
fi
[ -n "$browser" ] || { echo "no Chrome/Chromium/Edge found; set BROWSER" >&2; exit 1; }

python=python3
command -v python3 >/dev/null 2>&1 && python3 -c '' 2>/dev/null || python=python
port=8765
"$python" -m http.server "$port" --bind 127.0.0.1 >/dev/null 2>&1 &
server=$!
trap 'kill "$server"' EXIT
sleep 1

shot() { # url-path output width height
  "$browser" --headless --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
    --user-data-dir="$PWD/.render-profile" --virtual-time-budget=15000 \
    --window-size="$3,$4" --screenshot="$PWD/$2" "http://127.0.0.1:$port/$1" >/dev/null 2>&1
  echo "rendered $2"
}

shot site/assets/og.svg site/assets/og.png 1200 630
shot marketing/images/architecture.svg marketing/images/architecture.png 1600 900
shot marketing/images/replay-triage.html marketing/images/replay-triage.png 1600 1400
rm -rf .render-profile
