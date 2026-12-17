#!/usr/bin/env bash
# Virtual X11 desktop session tuned for Claude Code computer use.
#
# Runs Xvnc (TigerVNC — virtual X11 server + loopback VNC in one process,
# falling back to Xvfb if Xvnc is absent), disables blanking/screensaver/
# animations, sets a clean dark backdrop and left_ptr cursor, starts a D-Bus
# session, and runs a lightweight window manager (metacity / openbox / fluxbox).
#
# Environment overrides:
#   KARMAX_DESKTOP_DISPLAY   default :1
#   KARMAX_DESKTOP_GEOMETRY  default 1280x800 (1:1 Anthropic computer-use sweet spot)
#   KARMAX_DESKTOP_DEPTH     default 24
#   KARMAX_DESKTOP_DPI       default 96
#   KARMAX_VNC_PORT          default 5901 (loopback-only unless KARMAX_VNC_BIND_ALL=1)
#   KARMAX_VNC_PASSWD        optional path to TigerVNC passwd file (default: None on localhost)
set -euo pipefail

DISP="${KARMAX_DESKTOP_DISPLAY:-:1}"
DISP_NUM="${DISP#:}"
GEOM="${KARMAX_DESKTOP_GEOMETRY:-1280x800}"
DEPTH="${KARMAX_DESKTOP_DEPTH:-24}"
DPI="${KARMAX_DESKTOP_DPI:-96}"
VNC_PORT="${KARMAX_VNC_PORT:-$((5900 + DISP_NUM))}"
XAUTH_FILE="${XAUTHORITY:-$HOME/.Xauthority}"

export DISPLAY="$DISP"
export XAUTHORITY="$XAUTH_FILE"
# AT-SPI2 stays enabled so the MCP inspect_ui tool can read accessibility trees.
export NO_AT_BRIDGE=0
export GTK_A11Y=atspi
export GTK_OVERLAY_SCROLLING=0
export GSK_RENDERER=cairo
export LIBGL_ALWAYS_SOFTWARE=1

DESKTOP_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# Seed crisp, zero-animation GTK3/GTK4 theme defaults for readable screenshots.
for gtk_ver in gtk-3.0 gtk-4.0; do
  mkdir -p "$HOME/.config/$gtk_ver"
  if [ ! -f "$HOME/.config/$gtk_ver/settings.ini" ]; then
    cat > "$HOME/.config/$gtk_ver/settings.ini" <<'EOF'
[Settings]
gtk-theme-name=Adwaita
gtk-icon-theme-name=Adwaita
gtk-cursor-theme-name=Adwaita
gtk-font-name=DejaVu Sans 10
gtk-enable-animations=0
gtk-application-prefer-dark-theme=0
EOF
  fi
done

# XDG dirs, ~/Desktop shortcuts, file-manager bookmarks and xdg-mime default apps.
if [ -x "$DESKTOP_DIR/desktop-seed.sh" ]; then
  "$DESKTOP_DIR/desktop-seed.sh" || true
fi

# Clean stale lock files left by an unclean reboot/crash.
rm -f "/tmp/.X${DISP_NUM}-lock" "/tmp/.X11-unix/X${DISP_NUM}" 2>/dev/null || true

# Seed a fresh MIT-MAGIC-COOKIE so local clients and systemd services share X11 auth.
touch "$XAUTH_FILE"
chmod 600 "$XAUTH_FILE"
if command -v xauth >/dev/null 2>&1; then
  COOKIE="$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')"
  xauth -f "$XAUTH_FILE" add "$DISP" . "$COOKIE" 2>/dev/null || true
fi

PIDS=()
cleanup() {
  for pid in "${PIDS[@]:-}"; do
    kill "$pid" 2>/dev/null || true
  done
  wait 2>/dev/null || true
}
trap cleanup EXIT INT TERM

if command -v Xvnc >/dev/null 2>&1; then
  VNC_ARGS=(
    "$DISP"
    -geometry "$GEOM"
    -depth "$DEPTH"
    -dpi "$DPI"
    -rfbport "$VNC_PORT"
    -AlwaysShared
    -AcceptSetDesktopSize=0
    -auth "$XAUTH_FILE"
    -pn
  )
  if [ "${KARMAX_VNC_BIND_ALL:-0}" != "1" ]; then
    VNC_ARGS+=(-localhost yes)
  fi
  if [ -n "${KARMAX_VNC_PASSWD:-}" ] && [ -r "${KARMAX_VNC_PASSWD}" ]; then
    VNC_ARGS+=(-SecurityTypes VncAuth -PasswordFile "$KARMAX_VNC_PASSWD")
  else
    VNC_ARGS+=(-SecurityTypes None)
  fi
  Xvnc "${VNC_ARGS[@]}" &
  X_PID=$!
elif command -v Xvfb >/dev/null 2>&1; then
  Xvfb "$DISP" -screen 0 "${GEOM}x${DEPTH}" -dpi "$DPI" -ac +extension GLX +render -noreset -auth "$XAUTH_FILE" &
  X_PID=$!
else
  echo "karmax-desktop: neither Xvnc nor Xvfb found" >&2
  exit 1
fi
PIDS+=("$X_PID")

# Wait for the X server to accept connections.
for _ in $(seq 1 50); do
  if ! kill -0 "$X_PID" 2>/dev/null; then
    echo "karmax-desktop: X server exited prematurely" >&2
    exit 1
  fi
  if xdpyinfo -display "$DISP" >/dev/null 2>&1; then
    break
  fi
  sleep 0.2
done

if ! xdpyinfo -display "$DISP" >/dev/null 2>&1; then
  echo "karmax-desktop: X server on $DISP did not become ready" >&2
  exit 1
fi

# Start a session D-Bus so Chrome, GTK, and clipboard integrations work without hangs.
if command -v dbus-launch >/dev/null 2>&1; then
  eval "$(dbus-launch --sh-syntax)"
  [ -n "${DBUS_SESSION_BUS_PID:-}" ] && PIDS+=("$DBUS_SESSION_BUS_PID")
fi

# Deterministic, zero-distraction desktop state: no blanking, no bell, flat dark backdrop.
command -v xset >/dev/null 2>&1 && xset s off -dpms s noblank b off || true
command -v xsetroot >/dev/null 2>&1 && xsetroot -solid "#1e1e2e" -cursor_name left_ptr || true

# Disable GNOME/GTK animations if gsettings is available.
if command -v gsettings >/dev/null 2>&1; then
  gsettings set org.gnome.desktop.interface enable-animations false 2>/dev/null || true
  gsettings set org.gnome.desktop.screensaver lock-enabled false 2>/dev/null || true
  gsettings set org.gnome.desktop.session idle-delay 0 2>/dev/null || true
  gsettings set org.gnome.desktop.interface toolkit-accessibility true 2>/dev/null || true
fi

# Start a lightweight X11 window manager (no compositor overhead, clean focus & borders).
WM_PID=""
if command -v openbox >/dev/null 2>&1; then
  openbox &
  WM_PID=$!
elif command -v metacity >/dev/null 2>&1; then
  metacity --compositor=none --replace &
  WM_PID=$!
elif command -v fluxbox >/dev/null 2>&1; then
  fluxbox &
  WM_PID=$!
fi
[ -n "$WM_PID" ] && PIDS+=("$WM_PID")

# Give the WM a moment to claim EWMH root properties, then launch the top panel.
sleep 0.6
if [ -x "$DESKTOP_DIR/karmax-panel.py" ] && /usr/bin/python3 -c 'import gi' >/dev/null 2>&1; then
  (
    while kill -0 "$X_PID" 2>/dev/null; do
      /usr/bin/python3 "$DESKTOP_DIR/karmax-panel.py" || true
      sleep 1
    done
  ) &
  PIDS+=("$!")
fi

# Monitor the X server; exit cleanly if it dies so systemd restarts the whole session.
wait "$X_PID"
