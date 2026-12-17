#!/usr/bin/env bash
# Keeps KARMAX's shared browser running headed on the virtual desktop.
#
# Uses `karmax browser start` so the profile (~/.karmax/browser), CDP port
# (~/.karmax/browser/session.json), and network capture stay owned by KARMAX.
# Maximizes Chrome cleanly onto the virtual display geometry, then watches the
# CDP /json/version endpoint so systemd restarts it if Chrome ever crashes.
set -euo pipefail

export DISPLAY="${KARMAX_DESKTOP_DISPLAY:-:1}"
export XAUTHORITY="${XAUTHORITY:-$HOME/.Xauthority}"
export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

DATA_DIR="${KARMAX_DATA_DIR:-$HOME/.karmax}"
SESSION_JSON="$DATA_DIR/browser/session.json"
GEOM="${KARMAX_DESKTOP_GEOMETRY:-1280x800}"
WIN_W="${GEOM%x*}"
WIN_H="${GEOM#*x}"
PANEL_H="${KARMAX_PANEL_HEIGHT:-36}"
WORK_H=$((WIN_H - PANEL_H))
KARMAX_BIN="${KARMAX_BIN:-$(command -v karmax || echo "$HOME/.local/bin/karmax")}"

# Wait for X11 desktop to come up.
for _ in $(seq 1 60); do
  if xdpyinfo -display "$DISPLAY" >/dev/null 2>&1; then
    break
  fi
  sleep 0.5
done

if ! xdpyinfo -display "$DISPLAY" >/dev/null 2>&1; then
  echo "karmax-browser: virtual display $DISPLAY is not reachable" >&2
  exit 1
fi

cdp_port() {
  [ -r "$SESSION_JSON" ] || return 1
  python3 - "$SESSION_JSON" <<'PY'
import json, sys
try:
    d = json.load(open(sys.argv[1]))
    p = int(d.get("port") or 0)
    if p > 0:
        print(p)
except Exception:
    pass
PY
}

cdp_alive() {
  local p="${1:-}"
  [ -n "$p" ] && curl -fsS --max-time 2 "http://127.0.0.1:${p}/json/version" >/dev/null 2>&1
}

fit_browser_window() {
  command -v xdotool >/dev/null 2>&1 || return 0
  for _ in $(seq 1 20); do
    local wid
    wid="$(xdotool search --onlyvisible --class "google-chrome|chromium|chrome" 2>/dev/null | tail -n1 || true)"
    if [ -n "$wid" ]; then
      xdotool windowmove "$wid" 0 "$PANEL_H" windowsize "$wid" "$WIN_W" "$WORK_H" windowactivate "$wid" 2>/dev/null || true
      return 0
    fi
    sleep 0.3
  done
}

# Start KARMAX's shared browser if it isn't already answering on CDP.
PORT="$(cdp_port || true)"
if ! cdp_alive "$PORT"; then
  "$KARMAX_BIN" browser start
  PORT="$(cdp_port || true)"
fi

if ! cdp_alive "$PORT"; then
  echo "karmax-browser: browser started but CDP endpoint is not answering" >&2
  exit 1
fi

fit_browser_window
echo "karmax-browser: running on DISPLAY=$DISPLAY (CDP http://127.0.0.1:${PORT})"

# Supervise while alive; if Chrome dies, exit non-zero so systemd restarts it.
while cdp_alive "$PORT"; do
  sleep 5
done

echo "karmax-browser: CDP endpoint on port $PORT stopped answering" >&2
exit 1
