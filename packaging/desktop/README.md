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
- **Deterministic, computer-use-first desktop UI:** `metacity --compositor=none` (AL2023) or `openbox`
  (Debian/Ubuntu), `dbus-launch`, zero animations/blanking, `GSK_RENDERER=cairo` (GTK4 renders with
  zero GPU), and a native desktop (Files, Terminal, Text/Code Editor, PDF + Image viewers) driven from
  `karmax-panel.py` and `karmax-launcher.py`. See [Desktop UX](#desktop-ux).
- **Computer Use MCP (`desktop`):** `mss` (X11 SHM) screenshots with an optional coordinate grid,
  `xdotool` input, clipboard paste, window tiling, native app discovery and best-effort AT-SPI2
  inspection (registered in Claude Code as `desktop`, since `computer-use` is reserved).
- **Shared KARMAX Browser (`karmax-browser.service` + `playwright` MCP):** Runs real Google Chrome
  Stable headed on `:1` via `karmax browser start` (profile `~/.karmax/browser`, live CDP in
  `~/.karmax/browser/session.json`). Both KARMAX-spawned harnesses and standalone `claude` sessions
  attach to the same signed-in Chrome via `@playwright/mcp@0.0.80`.

## Files

| File | What it is |
| --- | --- |
| `install.sh` | Idempotent installer for Amazon Linux 2023 (`dnf`) and Ubuntu/Debian (`apt`) |
| `desktop-session.sh` | Starts and supervises `Xvnc` (`:1`, `1280x800`), D-Bus, WM, and `karmax-panel.py` |
| `karmax-panel.py` | GTK3 EWMH top dock: launchers, window tabs + right-click menu, tiling, CPU/RAM, clock |
| `karmax-launcher.py` | Searchable GTK3 app launcher (installed as `~/.local/bin/karmax-launcher`) |
| `desktop_entries.py` | Pure-Python `.desktop` parser/filter shared by the launcher and MCP `list_apps` |
| `atspi_dump.py` | AT-SPI2 tree dump; `inspect_ui` runs it under `/usr/bin/python3` when the MCP venv lacks PyGObject |
| `panel_helpers.py` | Pure helpers: `compute_tile_geometry`, `/proc` CPU/RAM parsing |
| `desktop-seed.sh` | Idempotent seeding of XDG dirs, `~/Desktop` shortcuts, GTK bookmarks, `xdg-mime` defaults |
| `browser-session.sh` | Keeps `karmax browser` running headed on `:1`, maximized to the desktop |
| `computer_use_mcp.py` | Python MCP server: screenshots, mouse/keyboard, windows/tiling, clipboard, apps, AT-SPI |
| `karmax-playwright-mcp.sh` | Dynamic Playwright MCP launcher attached to `~/.karmax/browser/session.json` |
| `test_computer_use_mcp.py` | Unit tests for MCP helpers (keys, regions, tiling, grid, paste, `.desktop`) |
| `test_desktop.py` | Tests for the parser, panel helpers, shell lint, `install.sh --dry-run`, seeding, optional Xvfb |

## Desktop UX

Panel (36 px strip at the top, reserved with `_NET_WM_STRUT_PARTIAL`, never covered by windows):

| Area | Contents |
| --- | --- |
| Left | Labeled quick-launch buttons `Chrome`, `Terminal`, `Files`, `Editor`, and `Apps` (opens the launcher) |
| Center | Live taskbar of open windows with the active one highlighted; click to focus, **right-click** for `Focus`, `Tile Left`, `Tile Right`, `Maximize`, `Minimize`, `Close` |
| Right | `Left` / `Right` / `Max` tile the active window below the panel, `Desktop` minimizes all (press again to restore), then `CPU n%  RAM n%` (from `/proc`) and the clock |

**App launcher** (`karmax-launcher`): reads `.desktop` files from `~/.local/share/applications` and
`/usr/share/applications`, hides `NoDisplay=true` / `Hidden=true`, and filters as you type (name, comment,
category). `Up`/`Down` select, `Enter` or click launches, `Esc` closes; running it again toggles it closed.

**Native apps:** Files (`nautilus`/`thunar`), Terminal (`ptyxis`/`xfce4-terminal`), Text/Code Editor
(`gnome-text-editor`/`mousepad`), PDF viewer (`papers`/`evince`), Image viewer (`loupe`/`eog`). On start
`desktop-seed.sh` creates `~/Desktop`, `~/Downloads`, `~/Documents`, `~/.config/user-dirs.dirs`, Desktop
shortcuts (Chrome, Terminal, Files, Text Editor), GTK bookmarks, and `xdg-mime` defaults so `xdg-open`
uses these apps (Chrome for http/https). Existing files are never overwritten.

## Computer Use MCP tools

All tools from the original server are unchanged. New or extended ones are in bold.

| Tool | Purpose |
| --- | --- |
| `screenshot(region, include_cursor, grid)` | PNG + metadata. **`grid=True`** overlays a faint 100 px grid labeled with absolute screen coordinates (top/left edges), even for cropped regions |
| `screen_size`, `cursor_position`, `mouse_move` | Display geometry and pointer |
| `left_click`, `right_click`, `middle_click`, `double_click`, `triple_click`, `left_click_drag`, `mouse_down`, `mouse_up`, `scroll` | Mouse input (coordinates clamped to the screen) |
| `type_text(text, delay_ms)` | `xdotool type`; best for single-line ASCII. **Newlines become `Return`, tabs `Tab`, long text is chunked.** Auto-indenting editors will compound indentation of pasted code, so prefer `paste_text` there |
| **`paste_text(text, terminal=False)`** | Sets the clipboard (`xclip`/`xsel`) and presses `ctrl+v` (`ctrl+shift+v` with `terminal=True`). Reliable for Unicode, multiline text and code |
| `key`, `hold_key` | Key chords (`ctrl+shift+t`, `Return`, ...) |
| `list_windows`, `focus_window`, `launch_app`, `clipboard_get`, `clipboard_set`, `wait` | Windows, apps, clipboard, timing |
| **`tile_window(window, layout)`** | `left`, `right`, `full`, `center`, always below the 36 px panel (`KARMAX_PANEL_HEIGHT`) |
| **`resize_window(window, x, y, width, height)`** | Move and resize (clamped to the screen) |
| **`minimize_window(window)`**, **`close_window(window)`** | Iconify / polite close (`wmctrl -ic`, falling back to `xdotool windowquit`). Minimized windows are not listed; restore with `focus_window <id>` |
| **`list_apps(query)`** | Installed GUI apps from `.desktop` files: name, exec, comment, categories |
| **`open_file(target)`** | Detached `xdg-open` of a file, folder or URL |
| **`inspect_ui(max_depth, max_nodes)`** | AT-SPI2 tree of interactive widgets with names and screen bounds, or `{"available": false, "reason": ...}` when bindings or the bus are missing |

`window` accepts a numeric X11 id or a title substring. The server works with `mcp` 2.x (`MCPServer`)
and 1.x (`FastMCP`). Tips: take a `screenshot(grid=True)` before clicking small targets; use
`list_apps` then `launch_app`; try `inspect_ui` for exact widget bounds (GTK3 and Qt expose the most;
GTK4 and Chrome can be sparse).

## Tests

```bash
bash -n packaging/desktop/*.sh
python3 -B -m py_compile packaging/desktop/*.py
python3 -B -m unittest discover -s packaging/desktop -p 'test_*.py' -v
```

No X server, GTK or `mcp` is needed (lightweight stubs are used). The coordinate-grid test needs Pillow
and an Xvfb smoke test needs `Xvfb` + `xdotool`; each is skipped cleanly if missing.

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
