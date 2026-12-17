# Virtual Desktop for Claude Code Computer Use & Shared Browser (`packaging/desktop/`)

Turns a headless Linux server (**Amazon Linux 2023** or **Ubuntu/Debian**) into a dedicated
virtual desktop built specifically for **Claude Code computer use** and **KARMAX's shared
browser** (`karmax browser` + Playwright MCP over CDP).

## Why it is built this way

- **1280×800×24 @ 96 DPI (1:1 computer-use sweet spot):** Matches Anthropic's native computer-use
  resolution with zero downscaling blur and crisp coordinate alignment.
- **Single-process `Xvnc` (TigerVNC):** Acts as both the virtual X11 display (`DISPLAY=:1`) and a
  loopback-only VNC server (`127.0.0.1:5901`). Paired with **noVNC** (`127.0.0.1:6080`), you can
  open the live desktop in your local browser over an SSH tunnel to sign into accounts or watch
  Claude drive the UI.
- **Deterministic, computer-use-first desktop UI:** `metacity --no-composite` (AL2023) or `openbox`
  (Debian/Ubuntu), `dbus-launch`, zero animations/blanking (`GSK_RENDERER=cairo` so GTK4 apps render
  fast with zero GPU), and **`karmax-panel.py`** — a crisp 36 px EWMH top dock (`_NET_WM_STRUT_PARTIAL`)
  with explicitly labeled app buttons (`Chrome`, `Terminal`, `Files`, `Editor`, `Apps ▾`), a live
  open-window switcher, a `Fit Window` button, and a clock. Ships with real desktop apps: Files
  (`nautilus`/`thunar`), Terminal (`ptyxis`/`xfce4-terminal`), Text Editor (`gnome-text-editor`/`mousepad`),
  PDF Viewer (`papers`/`evince`), Image Viewer (`loupe`), Calculator, and System Monitor.
- **Fast Computer Use MCP (`desktop`):** Uses `mss` (X11 SHM) for ~15 ms screenshots with a
  high-contrast cursor target indicator and optional crop zoom, plus `xdotool` input, window focus,
  app launching, and `xclip` clipboard helpers (registered in Claude Code as `desktop`, since
  `computer-use` is reserved by Claude Code).
- **Shared KARMAX Browser (`karmax-browser.service` + `playwright` MCP):** Runs real Google Chrome
  Stable headed on `:1` via `karmax browser start` (profile `~/.karmax/browser`, live CDP in
  `~/.karmax/browser/session.json`). Both KARMAX-spawned harnesses and standalone `claude` sessions
  attach to the same signed-in Chrome via `@playwright/mcp@0.0.80`.

## Files

| File | What it is |
| --- | --- |
| `install.sh` | Idempotent installer for Amazon Linux 2023 (`dnf`) and Ubuntu/Debian (`apt`) |
| `desktop-session.sh` | Starts and supervises `Xvnc` (`:1`, `1280x800`), D-Bus, WM, and `karmax-panel.py` |
| `karmax-panel.py` | High-contrast GTK3 EWMH top dock (labeled launchers, live window switcher, clock) |
| `browser-session.sh` | Keeps `karmax browser` running headed on `:1`, maximized to the desktop |
| `computer_use_mcp.py` | Python MCP server exposing screenshots, mouse/keyboard, windows, clipboard |
| `karmax-playwright-mcp.sh` | Dynamic Playwright MCP launcher attached to `~/.karmax/browser/session.json` |
| `test_computer_use_mcp.py` | Unit tests for key normalization, coordinate clamping, and region crops |

## Install

```bash
./install.sh                  # full idempotent install
./install.sh --dry-run        # inspect actions without making changes
./install.sh --only units     # run one step: packages xtools chrome python claude files units mcp verify
./install.sh check            # read-only status check
```

Overrides (environment variables): `KARMAX_DESKTOP_DISPLAY` (`:1`), `KARMAX_DESKTOP_GEOMETRY`
(`1280x800`), `KARMAX_VNC_PORT` (`5901`), `KARMAX_NOVNC_PORT` (`6080`).

## Viewing the desktop (to sign in or observe)

VNC and noVNC bind strictly to `127.0.0.1` — never exposed publicly. Tunnel over SSH:

```bash
ssh -L 6080:127.0.0.1:6080 ec2-user@<host>
```

Then open in your local browser:

```
http://127.0.0.1:6080/vnc.html?autoconnect=true&resize=scale
```

Or use any native VNC client on `127.0.0.1:5901` with `ssh -L 5901:127.0.0.1:5901 ec2-user@<host>`.

## Services

All services run under `systemd --user` with lingering enabled (survive SSH logout and reboot):

```bash
systemctl --user status karmax-desktop karmax-novnc karmax-browser karmax
```
