#!/usr/bin/env bash
# KARMAX — Virtual Desktop + Computer Use + Shared Browser installer (Linux).
#
# Sets up a headless Linux host (Amazon Linux 2023 or Ubuntu/Debian) with:
#   - Persistent virtual X11 desktop tuned for Claude Code computer use
#     (Xvnc on :1 at 1280x800x24, 96 DPI, lightweight WM, zero blanking/animations)
#   - Loopback-only VNC (127.0.0.1:5901) + noVNC web viewer (127.0.0.1:6080)
#   - Searchable app launcher, EWMH panel with tiling, native Files/Terminal/Editor/PDF/Image apps
#   - xdotool + xclip (+ wmctrl on Debian) + ImageMagick + fast Python Computer Use MCP server
#   - Google Chrome Stable running headed on :1 via `karmax browser` (CDP + Playwright MCP)
#   - Claude Code CLI wired with both `computer-use` and `playwright` user MCP servers
#
# Usage:
#   ./install.sh                  # full idempotent install
#   ./install.sh --dry-run        # print commands without changing anything
#   ./install.sh --only <step>    # steps: packages xtools chrome python claude files units mcp verify
#   ./install.sh check            # read-only status check
#
# Overrides:
#   KARMAX_DESKTOP_DISPLAY   (default :1)
#   KARMAX_DESKTOP_GEOMETRY  (default 1280x800)
#   KARMAX_VNC_PORT          (default 5901)
#   KARMAX_NOVNC_PORT        (default 6080)
#   KARMAX_DATA_DIR          (default ~/.karmax)
#   KARMAX_PREFIX            (default ~/.local/bin)
set -euo pipefail

SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DATA_DIR="${KARMAX_DATA_DIR:-$HOME/.karmax}"
DESKTOP_DIR="$DATA_DIR/desktop"
VENV_DIR="$DESKTOP_DIR/venv"
NOVNC_DIR="$DESKTOP_DIR/novnc"
PREFIX="${KARMAX_PREFIX:-$HOME/.local/bin}"
UNIT_DIR="$HOME/.config/systemd/user"

DISP="${KARMAX_DESKTOP_DISPLAY:-:1}"
GEOM="${KARMAX_DESKTOP_GEOMETRY:-1280x800}"
WIN_W="${GEOM%x*}"
WIN_H="${GEOM#*x}"
VNC_PORT="${KARMAX_VNC_PORT:-5901}"
NOVNC_PORT="${KARMAX_NOVNC_PORT:-6080}"
PLAYWRIGHT_MCP_VERSION="${KARMAX_PLAYWRIGHT_MCP_VERSION:-0.0.80}"

DRY_RUN=0
ONLY_STEP=""
ACTION="install"

while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run) DRY_RUN=1; shift ;;
    --only) ONLY_STEP="${2:?missing step name}"; shift 2 ;;
    check) ACTION="check"; shift ;;
    -h|--help)
      sed -n '2,25p' "$0" | sed 's/^# \{0,1\}//'
      exit 0
      ;;
    *) echo "error: unknown argument: $1" >&2; exit 2 ;;
  esac
done

say()  { printf '\n==> %s\n' "$*"; }
note() { printf '    %s\n' "$*"; }
run()  {
  if [ "$DRY_RUN" = "1" ]; then
    printf '[dry-run] %s\n' "$*"
  else
    "$@"
  fi
}

export PATH="$PREFIX:$HOME/.local/bin:$HOME/.cargo/bin:/usr/local/bin:/usr/bin:/bin:$PATH"

detect_distro() {
  if [ -r /etc/os-release ]; then
    # shellcheck disable=SC1091
    . /etc/os-release
    case "${ID:-}" in
      amzn) echo "al2023"; return ;;
      ubuntu|debian) echo "debian"; return ;;
      fedora|rhel|rocky|almalinux) echo "rhel"; return ;;
    esac
    case " ${ID_LIKE:-} " in
      *" debian "*|*" ubuntu "*) echo "debian"; return ;;
      *" rhel "*|*" fedora "*) echo "rhel"; return ;;
    esac
  fi
  echo "unknown"
}

DISTRO="$(detect_distro)"

should_run() {
  [ -z "$ONLY_STEP" ] || [ "$ONLY_STEP" = "$1" ]
}

if [ "$ACTION" = "check" ]; then
  say "KARMAX desktop status ($DISTRO)"
  note "DISPLAY: $DISP (target geometry $GEOM)"
  note "karmax:  $(command -v karmax || echo 'not installed')"
  note "claude:  $(command -v claude || echo 'not installed')"
  note "chrome:  $(command -v google-chrome || command -v google-chrome-stable || command -v chromium || echo 'not installed')"
  note "Xvnc:    $(command -v Xvnc || echo 'not installed')"
  note "xdotool: $(command -v xdotool || echo 'not installed')"
  note "xclip:   $(command -v xclip || echo 'not installed')"
  note "wmctrl:  $(command -v wmctrl || echo 'not installed (close/tile fall back to xdotool)')"
  note "launcher: $(command -v karmax-launcher || echo 'not installed')"
  note "AT-SPI:  $(/usr/bin/python3 -c 'import gi; gi.require_version("Atspi","2.0")' 2>/dev/null && echo 'python bindings ok' || echo 'bindings missing (inspect_ui falls back)')"
  for svc in karmax-desktop karmax-novnc karmax-browser karmax; do
    note "service $svc: $(systemctl --user is-active "$svc.service" 2>/dev/null || echo inactive)"
  done
  if DISPLAY="$DISP" XAUTHORITY="$HOME/.Xauthority" xdpyinfo >/dev/null 2>&1; then
    note "X11 $DISP: reachable ($(DISPLAY="$DISP" XAUTHORITY="$HOME/.Xauthority" xdotool getdisplaygeometry 2>/dev/null || echo 'ok'))"
  else
    note "X11 $DISP: not reachable"
  fi
  if [ -r "$DATA_DIR/browser/session.json" ]; then
    note "browser session: $(cat "$DATA_DIR/browser/session.json")"
  fi
  exit 0
fi

[ "$(id -u)" != "0" ] || { echo "error: run as the normal user (not root); sudo is used where needed" >&2; exit 1; }

# ---------------------------------------------------------------------------
# Step 1: System packages
# ---------------------------------------------------------------------------
if should_run packages; then
  say "Step 1/9: System packages ($DISTRO)"
  case "$DISTRO" in
    al2023|rhel)
      run sudo dnf -y install \
        git jq tmux python3-pip sqlite gcc make pkgconfig \
        nodejs22 nodejs22-npm \
        tigervnc-server xorg-x11-server-Xvfb xorg-x11-xauth xorg-x11-utils xorg-x11-server-utils \
        xdpyinfo xrandr xterm dbus-x11 metacity ImageMagick \
        adwaita-icon-theme adwaita-cursor-theme python3-gobject \
        nautilus ptyxis gnome-text-editor papers loupe gnome-calculator gnome-system-monitor \
        dejavu-sans-fonts dejavu-serif-fonts dejavu-sans-mono-fonts liberation-fonts \
        libX11-devel libXtst-devel libXi-devel libXinerama-devel libxkbcommon-devel libXmu-devel \
        libXcomposite libXcursor libXdamage libXext libXi libXtst cups-libs \
        libXScrnSaver libXrandr gtk3 pango alsa-lib atk at-spi2-atk at-spi2-core \
        libdrm libxkbcommon nss libgbm mesa-dri-drivers mesa-libEGL mesa-libGL \
        vulkan-loader xdg-utils logrotate
      ;;
    debian)
      run sudo apt-get update -y
      run sudo apt-get install -y \
        git jq tmux python3-pip sqlite3 build-essential pkg-config curl ca-certificates gnupg \
        tigervnc-standalone-server xvfb xauth x11-utils x11-xserver-utils xterm dbus-x11 \
        openbox imagemagick xdotool xclip wmctrl \
        adwaita-icon-theme python3-gi gir1.2-gtk-3.0 gir1.2-atspi-2.0 at-spi2-core \
        thunar xfce4-terminal mousepad evince eog gnome-calculator \
        fonts-dejavu fonts-liberation fonts-noto-color-emoji xdg-utils logrotate
      if ! command -v node >/dev/null 2>&1; then
        run sudo apt-get install -y nodejs npm
      fi
      ;;
    *)
      echo "error: unsupported distro '$DISTRO' (expected Amazon Linux 2023 or Ubuntu/Debian)" >&2
      exit 1
      ;;
  esac
fi

# ---------------------------------------------------------------------------
# Step 2: xdotool & xclip (compiled from source on AL2023 where repos omit them)
# ---------------------------------------------------------------------------
if should_run xtools; then
  say "Step 2/9: X11 automation tools (xdotool, xclip)"
  if ! command -v xdotool >/dev/null 2>&1; then
    note "building xdotool from source -> /usr/local/bin/xdotool"
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] build xdotool -> /usr/local/bin/xdotool"
    else
      tmp="$(mktemp -d)"
      (
        cd "$tmp"
        curl -fsSL https://github.com/jordansissel/xdotool/releases/download/v3.20211022.1/xdotool-3.20211022.1.tar.gz -o xdotool.tar.gz
        tar xzf xdotool.tar.gz
        cd xdotool-3.20211022.1
        make -j"$(nproc)" WITHOUT_RPATH_FIX=1
        sudo make PREFIX=/usr/local install
        echo "/usr/local/lib" | sudo tee /etc/ld.so.conf.d/karmax-local.conf >/dev/null
        sudo ldconfig
      )
      rm -rf "$tmp"
    fi
  else
    note "xdotool already installed: $(command -v xdotool)"
  fi

  if ! command -v xclip >/dev/null 2>&1; then
    note "building xclip from source -> /usr/local/bin/xclip"
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] build xclip -> /usr/local/bin/xclip"
    else
      tmp="$(mktemp -d)"
      (
        cd "$tmp"
        curl -fsSL https://github.com/astrand/xclip/archive/refs/tags/0.13.tar.gz -o xclip.tar.gz
        tar xzf xclip.tar.gz
        cd xclip-0.13
        gcc -O2 -DHAVE_ICONV -DPACKAGE_NAME='"xclip"' -DPACKAGE_VERSION='"0.13"' -o xclip xclip.c xcprint.c xclib.c -lX11 -lXmu
        sudo install -m 0755 xclip /usr/local/bin/xclip
      )
      rm -rf "$tmp"
    fi
  else
    note "xclip already installed: $(command -v xclip)"
  fi
fi

# ---------------------------------------------------------------------------
# Step 3: Google Chrome Stable
# ---------------------------------------------------------------------------
if should_run chrome; then
  say "Step 3/9: Google Chrome Stable"
  if command -v google-chrome >/dev/null 2>&1 || command -v google-chrome-stable >/dev/null 2>&1; then
    note "Chrome already installed: $(google-chrome --version 2>/dev/null || google-chrome-stable --version)"
  else
    case "$DISTRO" in
      al2023|rhel)
        if [ "$DRY_RUN" = "1" ]; then
          echo "[dry-run] install google-chrome-stable_current_x86_64.rpm"
        else
          tmp="$(mktemp -d)"
          curl -fsSL https://dl.google.com/linux/direct/google-chrome-stable_current_x86_64.rpm -o "$tmp/chrome.rpm"
          sudo dnf -y install "$tmp/chrome.rpm"
          rm -rf "$tmp"
        fi
        ;;
      debian)
        if [ "$DRY_RUN" = "1" ]; then
          echo "[dry-run] install google-chrome-stable_current_amd64.deb"
        else
          tmp="$(mktemp -d)"
          curl -fsSL https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb -o "$tmp/chrome.deb"
          sudo apt-get install -y "$tmp/chrome.deb"
          rm -rf "$tmp"
        fi
        ;;
    esac
  fi
fi

# ---------------------------------------------------------------------------
# Step 4: Python venv (uv) + MCP deps + websockify + noVNC
# ---------------------------------------------------------------------------
if should_run python; then
  say "Step 4/9: Python desktop venv (uv) + noVNC"
  if ! command -v uv >/dev/null 2>&1; then
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] curl -LsSf https://astral.sh/uv/install.sh | sh"
    else
      curl -LsSf https://astral.sh/uv/install.sh | sh
    fi
  fi
  run mkdir -p "$DESKTOP_DIR"
  if [ "$DRY_RUN" = "1" ]; then
    echo "[dry-run] uv venv --python 3.12 $VENV_DIR && uv pip install mcp mss pillow websockify"
  else
    if [ ! -x "$VENV_DIR/bin/python" ]; then
      uv venv --python 3.12 "$VENV_DIR"
    fi
    uv pip install --python "$VENV_DIR/bin/python" --upgrade mcp mss pillow websockify
  fi

  if [ ! -f "$NOVNC_DIR/vnc.html" ]; then
    note "fetching noVNC static web client -> $NOVNC_DIR"
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] download noVNC v1.5.0 -> $NOVNC_DIR"
    else
      tmp="$(mktemp -d)"
      curl -fsSL https://github.com/novnc/noVNC/archive/refs/tags/v1.5.0.tar.gz -o "$tmp/novnc.tar.gz"
      mkdir -p "$NOVNC_DIR"
      tar xzf "$tmp/novnc.tar.gz" --strip-components=1 -C "$NOVNC_DIR"
      rm -rf "$tmp"
    fi
  else
    note "noVNC already present in $NOVNC_DIR"
  fi
fi

# ---------------------------------------------------------------------------
# Step 5: Claude Code CLI + pre-cache @playwright/mcp
# ---------------------------------------------------------------------------
if should_run claude; then
  say "Step 5/9: Claude Code CLI & Playwright MCP cache"
  if ! command -v claude >/dev/null 2>&1; then
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] curl -fsSL https://claude.ai/install.sh | bash"
    else
      curl -fsSL https://claude.ai/install.sh | bash
    fi
  else
    note "Claude Code already installed: $(claude --version 2>/dev/null || command -v claude)"
  fi

  note "pre-caching @playwright/mcp@${PLAYWRIGHT_MCP_VERSION}"
  if [ "$DRY_RUN" = "1" ]; then
    echo "[dry-run] npx -y @playwright/mcp@${PLAYWRIGHT_MCP_VERSION} --version"
  else
    npx -y "@playwright/mcp@${PLAYWRIGHT_MCP_VERSION}" --version >/dev/null 2>&1 || true
  fi
fi

# ---------------------------------------------------------------------------
# Step 6: Install desktop scripts & MCP launchers
# ---------------------------------------------------------------------------
if should_run files; then
  say "Step 6/9: Installing desktop scripts & MCP launchers"
  run mkdir -p "$DESKTOP_DIR" "$PREFIX"
  run install -m 0755 "$SELF_DIR/computer_use_mcp.py" "$DESKTOP_DIR/computer_use_mcp.py"
  run install -m 0755 "$SELF_DIR/karmax-panel.py" "$DESKTOP_DIR/karmax-panel.py"
  run install -m 0755 "$SELF_DIR/karmax-launcher.py" "$DESKTOP_DIR/karmax-launcher.py"
  run install -m 0644 "$SELF_DIR/desktop_entries.py" "$DESKTOP_DIR/desktop_entries.py"
  run install -m 0755 "$SELF_DIR/atspi_dump.py" "$DESKTOP_DIR/atspi_dump.py"
  run install -m 0644 "$SELF_DIR/panel_helpers.py" "$DESKTOP_DIR/panel_helpers.py"
  run install -m 0755 "$SELF_DIR/desktop-seed.sh" "$DESKTOP_DIR/desktop-seed.sh"
  run install -m 0755 "$SELF_DIR/desktop-session.sh" "$DESKTOP_DIR/desktop-session.sh"
  run install -m 0755 "$SELF_DIR/browser-session.sh" "$DESKTOP_DIR/browser-session.sh"
  run install -m 0755 "$SELF_DIR/karmax-playwright-mcp.sh" "$PREFIX/karmax-playwright-mcp"

  if [ "$DRY_RUN" = "1" ]; then
    echo "[dry-run] write $PREFIX/karmax-launcher"
    echo "[dry-run] seed ~/Desktop shortcuts, XDG dirs, gtk bookmarks, xdg-mime defaults"
    echo "[dry-run] write $PREFIX/karmax-computer-use-mcp"
  else
    cat > "$PREFIX/karmax-launcher" <<EOF
#!/usr/bin/env bash
export DISPLAY="\${DISPLAY:-$DISP}"
export XAUTHORITY="\${XAUTHORITY:-\$HOME/.Xauthority}"
export GSK_RENDERER=cairo
exec /usr/bin/python3 "$DESKTOP_DIR/karmax-launcher.py" "\$@"
EOF
    chmod 0755 "$PREFIX/karmax-launcher"
    "$DESKTOP_DIR/desktop-seed.sh" || true
    cat > "$PREFIX/karmax-computer-use-mcp" <<EOF
#!/usr/bin/env bash
set -euo pipefail
export DISPLAY="\${KARMAX_DESKTOP_DISPLAY:-$DISP}"
export XAUTHORITY="\${XAUTHORITY:-\$HOME/.Xauthority}"
export KARMAX_DESKTOP_WIDTH="$WIN_W"
export KARMAX_DESKTOP_HEIGHT="$WIN_H"
export PATH="/usr/local/bin:/usr/bin:/bin:\$PATH"
exec "$VENV_DIR/bin/python" "$DESKTOP_DIR/computer_use_mcp.py" "\$@"
EOF
    chmod 0755 "$PREFIX/karmax-computer-use-mcp"
  fi
fi

# ---------------------------------------------------------------------------
# Step 7: Systemd --user units + shell environment
# ---------------------------------------------------------------------------
if should_run units; then
  say "Step 7/9: Systemd user services & shell environment"
  run mkdir -p "$UNIT_DIR" "$UNIT_DIR/karmax.service.d"

  if [ "$DRY_RUN" = "1" ]; then
    echo "[dry-run] write karmax-desktop.service, karmax-novnc.service, karmax-browser.service, karmax.service.d/desktop.conf"
  else
    cat > "$UNIT_DIR/karmax-desktop.service" <<EOF
[Unit]
Description=KARMAX virtual X11 desktop (Xvnc + WM for Claude Code computer use)
After=network-online.target
StartLimitIntervalSec=0

[Service]
Type=simple
Environment=KARMAX_DESKTOP_DISPLAY=$DISP
Environment=KARMAX_DESKTOP_GEOMETRY=$GEOM
Environment=KARMAX_VNC_PORT=$VNC_PORT
Environment=XAUTHORITY=$HOME/.Xauthority
Environment=PATH=$PREFIX:/usr/local/bin:/usr/bin:/bin
ExecStart=$DESKTOP_DIR/desktop-session.sh
Restart=always
RestartSec=2
StandardOutput=append:$DESKTOP_DIR/desktop.log
StandardError=append:$DESKTOP_DIR/desktop.log

[Install]
WantedBy=default.target
EOF

    cat > "$UNIT_DIR/karmax-novnc.service" <<EOF
[Unit]
Description=KARMAX noVNC web viewer (loopback 127.0.0.1:$NOVNC_PORT -> 127.0.0.1:$VNC_PORT)
After=karmax-desktop.service
Wants=karmax-desktop.service
StartLimitIntervalSec=0

[Service]
Type=simple
ExecStart=$VENV_DIR/bin/websockify --web $NOVNC_DIR 127.0.0.1:$NOVNC_PORT 127.0.0.1:$VNC_PORT
Restart=always
RestartSec=2
StandardOutput=append:$DESKTOP_DIR/novnc.log
StandardError=append:$DESKTOP_DIR/novnc.log

[Install]
WantedBy=default.target
EOF

    cat > "$UNIT_DIR/karmax-browser.service" <<EOF
[Unit]
Description=KARMAX shared Chrome browser (headed on $DISP with CDP)
After=karmax-desktop.service
Requires=karmax-desktop.service
StartLimitIntervalSec=0

[Service]
Type=simple
Environment=KARMAX_DESKTOP_DISPLAY=$DISP
Environment=KARMAX_DESKTOP_GEOMETRY=$GEOM
Environment=KARMAX_DATA_DIR=$DATA_DIR
Environment=DISPLAY=$DISP
Environment=XAUTHORITY=$HOME/.Xauthority
Environment=PATH=$PREFIX:/usr/local/bin:/usr/bin:/bin
ExecStart=$DESKTOP_DIR/browser-session.sh
Restart=always
RestartSec=3
StandardOutput=append:$DESKTOP_DIR/browser.log
StandardError=append:$DESKTOP_DIR/browser.log

[Install]
WantedBy=default.target
EOF

    cat > "$UNIT_DIR/karmax.service.d/desktop.conf" <<EOF
[Service]
Environment=DISPLAY=$DISP
Environment=XAUTHORITY=$HOME/.Xauthority
EOF

    # Persist DISPLAY and PATH for interactive and non-interactive SSH shells.
    MARKER="# >>> karmax-desktop >>>"
    for rc in "$HOME/.bashrc" "$HOME/.bash_profile"; do
      touch "$rc"
      if ! grep -qF "$MARKER" "$rc"; then
        cat >> "$rc" <<EOF

$MARKER
export PATH="\$HOME/.local/bin:/usr/local/bin:\$PATH"
export DISPLAY="\${DISPLAY:-$DISP}"
export XAUTHORITY="\${XAUTHORITY:-\$HOME/.Xauthority}"
# <<< karmax-desktop <<<
EOF
      fi
    done

    sudo loginctl enable-linger "$USER" 2>/dev/null || loginctl enable-linger "$USER" 2>/dev/null || true
    systemctl --user set-environment "DISPLAY=$DISP" "XAUTHORITY=$HOME/.Xauthority"
    systemctl --user daemon-reload
    systemctl --user enable --now karmax-desktop.service
    systemctl --user enable --now karmax-novnc.service
    if command -v karmax >/dev/null 2>&1; then
      systemctl --user enable --now karmax-browser.service
    else
      note "karmax binary not on PATH yet — install karmax, then run: systemctl --user enable --now karmax-browser.service"
    fi
  fi
fi

# ---------------------------------------------------------------------------
# Step 8: Wire MCP servers into Claude Code
# ---------------------------------------------------------------------------
if should_run mcp; then
  say "Step 8/9: Registering desktop (computer use) & playwright MCP servers in Claude Code"
  if command -v claude >/dev/null 2>&1; then
    if [ "$DRY_RUN" = "1" ]; then
      echo "[dry-run] claude mcp add -s user desktop -- $PREFIX/karmax-computer-use-mcp"
      echo "[dry-run] claude mcp add -s user playwright -- $PREFIX/karmax-playwright-mcp"
    else
      claude mcp remove -s user desktop >/dev/null 2>&1 || true
      claude mcp add -s user desktop -- "$PREFIX/karmax-computer-use-mcp"
      claude mcp remove -s user playwright >/dev/null 2>&1 || true
      claude mcp add -s user playwright -- "$PREFIX/karmax-playwright-mcp"
    fi
  else
    note "claude CLI not found; skipping MCP registration"
  fi
fi

# ---------------------------------------------------------------------------
# Step 9: End-to-end verification
# ---------------------------------------------------------------------------
if should_run verify; then
  say "Step 9/9: Verifying virtual desktop, computer use, and browser"
  if [ "$DRY_RUN" = "1" ]; then
    echo "[dry-run] verify DISPLAY=$DISP, xdotool, screenshot, VNC, noVNC, CDP"
  else
    export DISPLAY="$DISP"
    export XAUTHORITY="$HOME/.Xauthority"
    for _ in $(seq 1 30); do
      xdpyinfo >/dev/null 2>&1 && break
      sleep 0.5
    done
    note "X11 geometry: $(xdotool getdisplaygeometry)"
    note "VNC port $VNC_PORT: $(ss -ltnH "sport = :$VNC_PORT" | wc -l) listener(s)"
    note "noVNC port $NOVNC_PORT: $(ss -ltnH "sport = :$NOVNC_PORT" | wc -l) listener(s)"
    "$VENV_DIR/bin/python" - <<PY
import os, sys
sys.path.insert(0, "$DESKTOP_DIR")
import computer_use_mcp as cu
res = cu.screenshot()
print("    screenshot test:", res[1].text)
PY
    if command -v karmax >/dev/null 2>&1; then
      for _ in $(seq 1 30); do
        if [ -r "$DATA_DIR/browser/session.json" ]; then
          PORT="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1])).get("port",""))' "$DATA_DIR/browser/session.json" 2>/dev/null || true)"
          if [ -n "$PORT" ] && curl -fsS --max-time 2 "http://127.0.0.1:${PORT}/json/version" >/dev/null 2>&1; then
            note "Chrome CDP answering on http://127.0.0.1:${PORT}"
            break
          fi
        fi
        sleep 0.5
      done
      karmax browser status || true
    fi
  fi
fi

say "Done!"
note "View desktop in your browser via SSH tunnel:"
note "  ssh -L ${NOVNC_PORT}:127.0.0.1:${NOVNC_PORT} <host>"
note "  open http://127.0.0.1:${NOVNC_PORT}/vnc.html?autoconnect=true&resize=scale"
