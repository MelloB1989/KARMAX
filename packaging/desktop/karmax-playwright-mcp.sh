#!/usr/bin/env bash
# Dynamic Playwright MCP launcher for standalone Claude Code sessions.
#
# Reads KARMAX's live shared browser CDP port from ~/.karmax/browser/session.json
# (starting `karmax browser start` if needed) and execs the pinned @playwright/mcp
# release attached to that exact browser — so standalone `claude` sessions share
# the operator's signed-in tabs just like KARMAX-spawned harnesses do.
set -euo pipefail

export DISPLAY="${KARMAX_DESKTOP_DISPLAY:-:1}"
export XAUTHORITY="${XAUTHORITY:-$HOME/.Xauthority}"
export PATH="$HOME/.local/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

DATA_DIR="${KARMAX_DATA_DIR:-$HOME/.karmax}"
SESSION_JSON="$DATA_DIR/browser/session.json"
PLAYWRIGHT_MCP_VERSION="${KARMAX_PLAYWRIGHT_MCP_VERSION:-0.0.80}"

read_port() {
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

PORT="$(read_port || true)"
if ! cdp_alive "$PORT"; then
  if command -v karmax >/dev/null 2>&1; then
    karmax browser start >/dev/null 2>&1 || true
    PORT="$(read_port || true)"
  fi
fi

if ! cdp_alive "$PORT"; then
  echo "karmax-playwright-mcp: shared browser is not running (run: karmax browser start)" >&2
  exit 1
fi

exec npx -y "@playwright/mcp@${PLAYWRIGHT_MCP_VERSION}" --cdp-endpoint "http://127.0.0.1:${PORT}" "$@"
