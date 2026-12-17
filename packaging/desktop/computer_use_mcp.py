#!/usr/bin/env python3
"""KARMAX Computer Use MCP server for X11 virtual desktops.

Bridges Claude Code to an X11 display (typically Xvnc :1 at 1280x800) with
low-latency screenshots (mss X11 SHM, ImageMagick fallback), xdotool input
control, window management, and clipboard helpers.
"""

from __future__ import annotations

import base64
import io
import json
import os
import re
import shlex
import shutil
import subprocess
import time
from typing import Any

try:
    from mcp.server.mcpserver import MCPServer as _MCPServer
except ImportError:  # pragma: no cover - mcp 1.x fallback
    from mcp.server.fastmcp import FastMCP as _MCPServer  # type: ignore[no-redef]
from mcp.types import ImageContent, TextContent
from PIL import Image, ImageDraw

try:
    import mss
except ImportError:  # pragma: no cover - optional in unit tests
    mss = None  # type: ignore[assignment]

DISPLAY = os.environ.get("DISPLAY", ":1")
DEFAULT_SCREEN_WIDTH = int(os.environ.get("KARMAX_DESKTOP_WIDTH", "1280"))
DEFAULT_SCREEN_HEIGHT = int(os.environ.get("KARMAX_DESKTOP_HEIGHT", "800"))
PANEL_HEIGHT = int(os.environ.get("KARMAX_PANEL_HEIGHT", "36"))
PANEL_TITLE = "KARMAX Desktop Panel"

mcp = _MCPServer("karmax-computer-use")

# Anthropic / human key aliases -> X11 keysym names understood by xdotool.
KEY_ALIASES: dict[str, str] = {
    "enter": "Return",
    "return": "Return",
    "ret": "Return",
    "esc": "Escape",
    "escape": "Escape",
    "tab": "Tab",
    "space": "space",
    "backspace": "BackSpace",
    "bs": "BackSpace",
    "del": "Delete",
    "delete": "Delete",
    "ins": "Insert",
    "insert": "Insert",
    "home": "Home",
    "end": "End",
    "pageup": "Page_Up",
    "page_up": "Page_Up",
    "pgup": "Page_Up",
    "pagedown": "Page_Down",
    "page_down": "Page_Down",
    "pgdn": "Page_Down",
    "up": "Up",
    "arrowup": "Up",
    "arrow_up": "Up",
    "down": "Down",
    "arrowdown": "Down",
    "arrow_down": "Down",
    "left": "Left",
    "arrowleft": "Left",
    "arrow_left": "Left",
    "right": "Right",
    "arrowright": "Right",
    "arrow_right": "Right",
    "ctrl": "ctrl",
    "control": "ctrl",
    "control_l": "Control_L",
    "control_r": "Control_R",
    "alt": "alt",
    "option": "alt",
    "alt_l": "Alt_L",
    "alt_r": "Alt_R",
    "shift": "shift",
    "shift_l": "Shift_L",
    "shift_r": "Shift_R",
    "super": "Super_L",
    "super_l": "Super_L",
    "super_r": "Super_R",
    "cmd": "Super_L",
    "command": "Super_L",
    "meta": "Super_L",
    "win": "Super_L",
    "capslock": "Caps_Lock",
    "caps_lock": "Caps_Lock",
    "print": "Print",
    "printscreen": "Print",
    "plus": "plus",
    "minus": "minus",
    "equal": "equal",
    "equals": "equal",
    "slash": "slash",
    "backslash": "backslash",
    "period": "period",
    "comma": "comma",
}

SCROLL_BUTTONS: dict[str, str] = {
    "up": "4",
    "down": "5",
    "left": "6",
    "right": "7",
}

MOUSE_BUTTONS: dict[str, str] = {
    "left": "1",
    "middle": "2",
    "right": "3",
}


def _env() -> dict[str, str]:
    env = os.environ.copy()
    env["DISPLAY"] = DISPLAY
    env.setdefault("GSK_RENDERER", "cairo")
    return env


def _run(args: list[str], *, input_text: str | None = None, timeout: float = 15.0) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        args,
        input=input_text,
        capture_output=True,
        text=True,
        env=_env(),
        timeout=timeout,
        check=False,
    )


def _xdotool(*args: str, timeout: float = 15.0) -> str:
    res = _run(["xdotool", *args], timeout=timeout)
    if res.returncode != 0:
        err = (res.stderr or res.stdout).strip()
        raise RuntimeError(f"xdotool {' '.join(args)} failed (exit {res.returncode}): {err}")
    return res.stdout.strip()


def normalize_key_combo(combo: str) -> str:
    """Normalize key names/chords like 'Ctrl+Shift+T' or 'Enter' for xdotool."""
    raw = combo.strip()
    if not raw:
        raise ValueError("key combo cannot be empty")

    # Handle multiple space-separated chords (e.g. "Escape Escape").
    if " " in raw and "+" not in raw:
        return " ".join(normalize_key_combo(part) for part in raw.split())

    parts = [p.strip() for p in raw.split("+") if p.strip()]
    if not parts:
        raise ValueError(f"invalid key combo: {combo!r}")

    normalized: list[str] = []
    has_modifier = False
    has_shift = False
    for part in parts:
        lower = part.lower()
        if lower in {"ctrl", "control", "alt", "option", "super", "cmd", "command", "meta", "win"}:
            has_modifier = True
        if lower in {"shift", "shift_l", "shift_r"}:
            has_shift = True

    for part in parts:
        lower = part.lower()
        if lower in KEY_ALIASES:
            normalized.append(KEY_ALIASES[lower])
        elif re.fullmatch(r"f([1-9]|1[0-2])", lower):
            normalized.append(lower.upper())
        elif len(part) == 1:
            # In xdotool, 'ctrl+L' implies Shift+l; lowercase single letters on
            # modified chords unless Shift was explicitly requested.
            if has_modifier and not has_shift and part.isalpha():
                normalized.append(lower)
            else:
                normalized.append(part)
        else:
            normalized.append(part)
    return "+".join(normalized)


def clamp_coord(x: int, y: int, width: int, height: int) -> tuple[int, int]:
    """Clamp coordinates into valid display bounds [0, width-1] x [0, height-1]."""
    cx = max(0, min(int(x), max(0, width - 1)))
    cy = max(0, min(int(y), max(0, height - 1)))
    return cx, cy


def parse_region(region: list[int] | None, width: int, height: int) -> tuple[int, int, int, int] | None:
    """Validate and clamp a [x, y, w, h] crop region to screen bounds."""
    if region is None:
        return None
    if len(region) != 4:
        raise ValueError("region must be [x, y, width, height]")
    x, y, w, h = (int(v) for v in region)
    if w <= 0 or h <= 0:
        raise ValueError("region width and height must be positive")
    x1 = max(0, min(x, width - 1))
    y1 = max(0, min(y, height - 1))
    x2 = max(x1 + 1, min(x + w, width))
    y2 = max(y1 + 1, min(y + h, height))
    return (x1, y1, x2, y2)


def get_screen_size() -> tuple[int, int]:
    """Query X11 root screen geometry."""
    if shutil.which("xdotool"):
        res = _run(["xdotool", "getdisplaygeometry"])
        if res.returncode == 0:
            parts = res.stdout.strip().split()
            if len(parts) == 2 and parts[0].isdigit() and parts[1].isdigit():
                return int(parts[0]), int(parts[1])
    if shutil.which("xdpyinfo"):
        res = _run(["xdpyinfo"])
        if res.returncode == 0:
            m = re.search(r"dimensions:\s+(\d+)x(\d+)\s+pixels", res.stdout)
            if m:
                return int(m.group(1)), int(m.group(2))
    return DEFAULT_SCREEN_WIDTH, DEFAULT_SCREEN_HEIGHT


def get_cursor_pos() -> dict[str, int]:
    """Return current cursor position on DISPLAY."""
    res = _run(["xdotool", "getmouselocation", "--shell"])
    out: dict[str, int] = {"x": 0, "y": 0}
    if res.returncode == 0:
        for line in res.stdout.splitlines():
            if line.startswith("X="):
                out["x"] = int(line.split("=", 1)[1])
            elif line.startswith("Y="):
                out["y"] = int(line.split("=", 1)[1])
    return out


def get_active_window_info() -> dict[str, Any]:
    """Return active X11 window ID and title if available."""
    wid_res = _run(["xdotool", "getactivewindow"])
    if wid_res.returncode != 0 or not wid_res.stdout.strip():
        return {"id": None, "title": ""}
    wid = wid_res.stdout.strip()
    name_res = _run(["xdotool", "getwindowname", wid])
    title = name_res.stdout.strip() if name_res.returncode == 0 else ""
    return {"id": wid, "title": title}


def _capture_image() -> Image.Image:
    """Capture the full X11 root screen as a PIL RGB Image."""
    if mss is not None:
        try:
            with mss.mss(display=DISPLAY) as sct:
                mon = sct.monitors[1] if len(sct.monitors) > 1 else sct.monitors[0]
                raw = sct.grab(mon)
                return Image.frombytes("RGB", raw.size, raw.rgb)
        except Exception:
            pass

    if shutil.which("import"):
        res = subprocess.run(
            ["import", "-window", "root", "png:-"],
            capture_output=True,
            env=_env(),
            timeout=15.0,
            check=False,
        )
        if res.returncode == 0 and res.stdout:
            return Image.open(io.BytesIO(res.stdout)).convert("RGB")

    raise RuntimeError("Unable to capture X11 screen (both mss and ImageMagick import failed)")


def _draw_cursor(img: Image.Image, x: int, y: int) -> None:
    """Draw a high-contrast target ring at the cursor location so the model sees pointer placement."""
    draw = ImageDraw.Draw(img)
    r = 7
    draw.ellipse((x - r, y - r, x + r, y + r), outline=(255, 64, 64), width=2)
    draw.line((x - r - 3, y, x + r + 3, y), fill=(255, 255, 255), width=1)
    draw.line((x, y - r - 3, x, y + r + 3), fill=(255, 255, 255), width=1)
    draw.ellipse((x - 2, y - 2, x + 2, y + 2), fill=(255, 64, 64))


@mcp.tool()
def screenshot(
    region: list[int] | None = None,
    include_cursor: bool = True,
) -> list[ImageContent | TextContent]:
    """Capture the virtual desktop screen (or a [x, y, w, h] crop region) as a PNG image.

    Returns the PNG screenshot along with screen dimensions, cursor coordinates, and active window.
    """
    img = _capture_image()
    width, height = img.size
    cursor = get_cursor_pos()

    if include_cursor:
        cx, cy = clamp_coord(cursor["x"], cursor["y"], width, height)
        _draw_cursor(img, cx, cy)

    crop = parse_region(region, width, height)
    if crop is not None:
        img = img.crop(crop)

    buf = io.BytesIO()
    img.save(buf, format="PNG", optimize=True)
    b64 = base64.b64encode(buf.getvalue()).decode("ascii")

    meta = {
        "display": DISPLAY,
        "screen_width": width,
        "screen_height": height,
        "image_width": img.size[0],
        "image_height": img.size[1],
        "region": list(crop) if crop else None,
        "cursor": cursor,
        "active_window": get_active_window_info(),
    }
    return [
        ImageContent(type="image", data=b64, mimeType="image/png"),
        TextContent(type="text", text=json.dumps(meta)),
    ]


@mcp.tool()
def screen_size() -> dict[str, Any]:
    """Return the virtual display geometry and current cursor position."""
    w, h = get_screen_size()
    return {
        "display": DISPLAY,
        "width": w,
        "height": h,
        "cursor": get_cursor_pos(),
        "active_window": get_active_window_info(),
    }


@mcp.tool()
def cursor_position() -> dict[str, int]:
    """Return the current mouse cursor (x, y) coordinates."""
    return get_cursor_pos()


@mcp.tool()
def mouse_move(x: int, y: int) -> dict[str, Any]:
    """Move the mouse cursor to (x, y)."""
    w, h = get_screen_size()
    cx, cy = clamp_coord(x, y, w, h)
    _xdotool("mousemove", "--sync", str(cx), str(cy))
    return {"ok": True, "x": cx, "y": cy}


def _click_at(x: int, y: int, button: str, repeat: int = 1) -> dict[str, Any]:
    w, h = get_screen_size()
    cx, cy = clamp_coord(x, y, w, h)
    args = ["mousemove", "--sync", str(cx), str(cy), "click"]
    if repeat > 1:
        args.extend(["--repeat", str(repeat), "--delay", "80"])
    args.append(button)
    _xdotool(*args)
    return {"ok": True, "x": cx, "y": cy, "button": button, "repeat": repeat}


@mcp.tool()
def left_click(x: int, y: int) -> dict[str, Any]:
    """Move to (x, y) and left-click."""
    return _click_at(x, y, "1", repeat=1)


@mcp.tool()
def right_click(x: int, y: int) -> dict[str, Any]:
    """Move to (x, y) and right-click."""
    return _click_at(x, y, "3", repeat=1)


@mcp.tool()
def middle_click(x: int, y: int) -> dict[str, Any]:
    """Move to (x, y) and middle-click."""
    return _click_at(x, y, "2", repeat=1)


@mcp.tool()
def double_click(x: int, y: int) -> dict[str, Any]:
    """Move to (x, y) and double left-click."""
    return _click_at(x, y, "1", repeat=2)


@mcp.tool()
def triple_click(x: int, y: int) -> dict[str, Any]:
    """Move to (x, y) and triple left-click (selects a line/paragraph)."""
    return _click_at(x, y, "1", repeat=3)


@mcp.tool()
def mouse_down(button: str = "left") -> dict[str, Any]:
    """Press and hold a mouse button ('left', 'middle', or 'right')."""
    btn = MOUSE_BUTTONS.get(button.lower())
    if not btn:
        raise ValueError("button must be one of: left, middle, right")
    _xdotool("mousedown", btn)
    return {"ok": True, "button": button.lower()}


@mcp.tool()
def mouse_up(button: str = "left") -> dict[str, Any]:
    """Release a held mouse button ('left', 'middle', or 'right')."""
    btn = MOUSE_BUTTONS.get(button.lower())
    if not btn:
        raise ValueError("button must be one of: left, middle, right")
    _xdotool("mouseup", btn)
    return {"ok": True, "button": button.lower()}


@mcp.tool()
def left_click_drag(start_x: int, start_y: int, end_x: int, end_y: int) -> dict[str, Any]:
    """Click and drag from (start_x, start_y) to (end_x, end_y)."""
    w, h = get_screen_size()
    sx, sy = clamp_coord(start_x, start_y, w, h)
    ex, ey = clamp_coord(end_x, end_y, w, h)
    _xdotool(
        "mousemove", "--sync", str(sx), str(sy),
        "mousedown", "1",
        "sleep", "0.08",
        "mousemove", "--sync", str(ex), str(ey),
        "sleep", "0.05",
        "mouseup", "1",
    )
    return {"ok": True, "from": [sx, sy], "to": [ex, ey]}


@mcp.tool()
def scroll(x: int, y: int, direction: str = "down", amount: int = 3) -> dict[str, Any]:
    """Move cursor to (x, y) and scroll in direction ('up', 'down', 'left', 'right') by amount clicks."""
    btn = SCROLL_BUTTONS.get(direction.lower())
    if not btn:
        raise ValueError("direction must be one of: up, down, left, right")
    clicks = max(1, min(int(amount), 50))
    w, h = get_screen_size()
    cx, cy = clamp_coord(x, y, w, h)
    _xdotool("mousemove", "--sync", str(cx), str(cy), "click", "--repeat", str(clicks), "--delay", "35", btn)
    return {"ok": True, "x": cx, "y": cy, "direction": direction.lower(), "amount": clicks}


@mcp.tool()
def type_text(text: str, delay_ms: int = 12) -> dict[str, Any]:
    """Type text into the currently focused X11 window using xdotool."""
    delay = max(1, min(int(delay_ms), 250))
    _xdotool("type", "--clearmodifiers", "--delay", str(delay), "--", text)
    return {"ok": True, "length": len(text)}


@mcp.tool()
def key(combo: str) -> dict[str, Any]:
    """Press a key or key combination (e.g. 'Return', 'Escape', 'ctrl+l', 'alt+Tab', 'BackSpace')."""
    normalized = normalize_key_combo(combo)
    tokens = normalized.split()
    _xdotool("key", "--clearmodifiers", *tokens)
    return {"ok": True, "combo": normalized}


@mcp.tool()
def hold_key(combo: str, duration_sec: float = 0.5) -> dict[str, Any]:
    """Hold a key down for duration_sec seconds (clamped 0.05..5.0) then release."""
    normalized = normalize_key_combo(combo)
    dur = max(0.05, min(float(duration_sec), 5.0))
    _xdotool("keydown", normalized)
    try:
        time.sleep(dur)
    finally:
        _xdotool("keyup", normalized)
    return {"ok": True, "combo": normalized, "duration_sec": dur}


@mcp.tool()
def list_windows() -> list[dict[str, Any]]:
    """List visible X11 windows with their window ID, title, and geometry."""
    res = _run(["xdotool", "search", "--onlyvisible", "--name", "."])
    if res.returncode != 0 or not res.stdout.strip():
        return []
    windows: list[dict[str, Any]] = []
    for wid in res.stdout.splitlines():
        wid = wid.strip()
        if not wid:
            continue
        name = _run(["xdotool", "getwindowname", wid]).stdout.strip()
        geom_raw = _run(["xdotool", "getwindowgeometry", "--shell", wid]).stdout
        geom: dict[str, int] = {}
        for line in geom_raw.splitlines():
            if "=" in line:
                k, v = line.split("=", 1)
                if k in {"X", "Y", "WIDTH", "HEIGHT"} and v.lstrip("-").isdigit():
                    geom[k.lower()] = int(v)
        # Skip the top desktop panel and invisible 1x1 window-manager sentinels.
        if name == PANEL_TITLE:
            continue
        if geom.get("width", 2) <= 1 and geom.get("height", 2) <= 1:
            continue
        windows.append({"id": wid, "title": name, "geometry": geom})
    return windows


@mcp.tool()
def focus_window(window_id_or_name: str, maximize: bool = False) -> dict[str, Any]:
    """Focus/activate a window by numeric X11 window ID or substring of its title."""
    target = window_id_or_name.strip()
    if not target:
        raise ValueError("window_id_or_name cannot be empty")
    if target.isdigit():
        wid = target
    else:
        res = _run(["xdotool", "search", "--onlyvisible", "--name", target])
        ids = [line.strip() for line in res.stdout.splitlines() if line.strip()]
        if not ids:
            raise RuntimeError(f"no visible window matching {target!r}")
        wid = ids[-1]
    _xdotool("windowactivate", "--sync", wid)
    if maximize:
        w, h = get_screen_size()
        work_h = max(200, h - PANEL_HEIGHT)
        _xdotool("windowmove", wid, "0", str(PANEL_HEIGHT), "windowsize", wid, str(w), str(work_h))
    title = _run(["xdotool", "getwindowname", wid]).stdout.strip()
    return {"ok": True, "id": wid, "title": title, "maximized": maximize}


@mcp.tool()
def launch_app(command: str) -> dict[str, Any]:
    """Launch a GUI application detached on the virtual desktop (e.g. 'xterm' or 'google-chrome')."""
    argv = shlex.split(command)
    if not argv:
        raise ValueError("command cannot be empty")
    proc = subprocess.Popen(
        argv,
        env=_env(),
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )
    return {"ok": True, "pid": proc.pid, "argv": argv}


@mcp.tool()
def clipboard_get() -> dict[str, Any]:
    """Read the current X11 clipboard text (requires xclip or xsel)."""
    if shutil.which("xclip"):
        res = _run(["xclip", "-selection", "clipboard", "-o"])
        return {"ok": res.returncode == 0, "text": res.stdout}
    if shutil.which("xsel"):
        res = _run(["xsel", "--clipboard", "--output"])
        return {"ok": res.returncode == 0, "text": res.stdout}
    raise RuntimeError("neither xclip nor xsel is installed")


@mcp.tool()
def clipboard_set(text: str) -> dict[str, Any]:
    """Write text to the X11 clipboard (fast alternative to typing long strings)."""
    if shutil.which("xclip"):
        # xclip forks to serve selections; close stdout/stderr pipes cleanly via Popen.
        p = subprocess.Popen(
            ["xclip", "-selection", "clipboard", "-i"],
            stdin=subprocess.PIPE,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
            env=_env(),
        )
        assert p.stdin is not None
        p.stdin.write(text.encode("utf-8"))
        p.stdin.close()
        p.wait(timeout=5)
        return {"ok": p.returncode == 0, "length": len(text)}
    if shutil.which("xsel"):
        res = _run(["xsel", "--clipboard", "--input"], input_text=text)
        return {"ok": res.returncode == 0, "length": len(text)}
    raise RuntimeError("neither xclip nor xsel is installed")


@mcp.tool()
def wait(seconds: float = 1.0) -> dict[str, Any]:
    """Wait for UI transitions or page loads (clamped 0.1..30 seconds)."""
    dur = max(0.1, min(float(seconds), 30.0))
    time.sleep(dur)
    return {"ok": True, "slept": dur}


def main() -> None:
    mcp.run(transport="stdio")


if __name__ == "__main__":
    main()
