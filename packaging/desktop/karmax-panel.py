#!/usr/bin/env python3
"""KARMAX Computer-Use Desktop Panel (GTK3 EWMH dock).

A lightweight, high-contrast, zero-animation top bar tuned for Claude Code
computer use and human noVNC sessions:
  - Reserves the top 36px via _NET_WM_STRUT_PARTIAL so maximized windows never
    occlude or get occluded by the taskbar.
  - Explicit icon + text app buttons (Chrome, Terminal, Files, Editor, Apps)
    so vision models never have to guess unlabeled icons.
  - Live open-window switcher showing every application window and active state.
  - Right-click window menu (Focus/Tile/Maximize/Minimize/Close), compact tiling
    buttons (Left/Right/Max/Desktop), CPU/RAM indicator and a readable clock.
"""

from __future__ import annotations

import os
import re
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path
from typing import Any

import gi

gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, GLib, Gtk  # noqa: E402

sys.path.insert(0, str(Path(__file__).resolve().parent))
import panel_helpers as ph  # noqa: E402

PANEL_TITLE = "KARMAX Desktop Panel"
PANEL_HEIGHT = int(os.environ.get("KARMAX_PANEL_HEIGHT", "36"))
DISPLAY = os.environ.get("DISPLAY", ":1")

CSS = b"""
window#karmax-panel {
    background-color: #181825;
    border-bottom: 1px solid #313244;
    color: #cdd6f4;
    font-family: "DejaVu Sans", "Liberation Sans", sans-serif;
    font-size: 12px;
}
button.launcher {
    background-image: none;
    background-color: #24273a;
    color: #cdd6f4;
    border: 1px solid #363a4f;
    border-radius: 5px;
    padding: 2px 9px;
    min-height: 24px;
    font-weight: 600;
}
button.launcher:hover {
    background-color: #363a4f;
    border-color: #89b4fa;
}
button.win-btn {
    background-image: none;
    background-color: #1e1e2e;
    color: #bac2de;
    border: 1px solid #313244;
    border-radius: 5px;
    padding: 2px 10px;
    min-height: 24px;
}
button.win-btn:hover {
    background-color: #313244;
    color: #cdd6f4;
}
button.win-btn.active {
    background-color: #2a3a5e;
    color: #ffffff;
    border: 1px solid #89b4fa;
    font-weight: 700;
}
button.util-btn {
    background-image: none;
    background-color: #24273a;
    color: #a6adc8;
    border: 1px solid #313244;
    border-radius: 5px;
    padding: 2px 8px;
    min-height: 24px;
}
button.util-btn:hover {
    background-color: #363a4f;
    color: #cdd6f4;
}
label.sysstat {
    color: #a6adc8;
    padding: 0 6px;
    font-family: "DejaVu Sans Mono", monospace;
    font-size: 11px;
}
label.clock {
    color: #cdd6f4;
    font-weight: 600;
    padding: 0 8px;
}
separator.panel-sep {
    background-color: #313244;
    min-width: 1px;
    margin: 5px 4px;
}
menu {
    background-color: #1e1e2e;
    color: #cdd6f4;
    border: 1px solid #45475a;
}
menuitem {
    padding: 6px 14px;
}
menuitem:hover {
    background-color: #313244;
    color: #ffffff;
}
"""


def _app_env() -> dict[str, str]:
    env = os.environ.copy()
    env["DISPLAY"] = DISPLAY
    env.setdefault("GSK_RENDERER", "cairo")
    env.setdefault("NO_AT_BRIDGE", "1")
    return env


def _first_cmd(*candidates: list[str]) -> list[str] | None:
    for argv in candidates:
        if argv and shutil.which(argv[0]):
            return argv
    return None


def _spawn(argv: list[str] | None) -> None:
    if not argv:
        return
    subprocess.Popen(
        argv,
        env=_app_env(),
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
        start_new_session=True,
    )


def _run(argv: list[str], timeout: float = 2.0) -> str:
    try:
        res = subprocess.run(
            argv,
            env=_app_env(),
            capture_output=True,
            text=True,
            timeout=timeout,
            check=False,
        )
        return res.stdout.strip() if res.returncode == 0 else ""
    except Exception:
        return ""


def _list_client_windows() -> tuple[str | None, list[dict[str, str]]]:
    """Return (active_wid_dec, [{id, title, wm_class}, ...]) via EWMH _NET_CLIENT_LIST."""
    active_raw = _run(["xprop", "-root", "_NET_ACTIVE_WINDOW"])
    active_wid: str | None = None
    m = re.search(r"0x([0-9a-fA-F]+)", active_raw)
    if m:
        val = int(m.group(1), 16)
        if val > 0:
            active_wid = str(val)

    list_raw = _run(["xprop", "-root", "_NET_CLIENT_LIST"])
    hex_ids = re.findall(r"0x[0-9a-fA-F]+", list_raw)
    windows: list[dict[str, str]] = []
    for hid in hex_ids:
        dec = str(int(hid, 16))
        if dec == "0":
            continue
        props = _run(["xprop", "-id", hid, "_NET_WM_WINDOW_TYPE", "_NET_WM_NAME", "WM_NAME", "WM_CLASS"])
        if "_NET_WM_WINDOW_TYPE_DOCK" in props or "_NET_WM_WINDOW_TYPE_DESKTOP" in props:
            continue
        title = ""
        for pat in (r'_NET_WM_NAME\([^)]+\)\s*=\s*"(.*)"', r'WM_NAME\([^)]+\)\s*=\s*"(.*)"'):
            tm = re.search(pat, props)
            if tm:
                title = tm.group(1)
                break
        if title == PANEL_TITLE or title == "metacity":
            continue
        if not title:
            title = _run(["xdotool", "getwindowname", dec]) or "Window"
        cm = re.search(r'WM_CLASS\([^)]+\)\s*=\s*(.*)', props)
        wm_class = cm.group(1) if cm else ""
        windows.append({"id": dec, "title": title, "wm_class": wm_class})
    return active_wid, windows


def _screen_geometry() -> tuple[int, int]:
    """Primary monitor size via Gdk.Display (no deprecated Gdk.Screen sizes), fallback 1280x800."""
    try:
        display = Gdk.Display.get_default()
        mon = display.get_primary_monitor() or display.get_monitor(0)
        geo = mon.get_geometry()
        if geo.width > 0 and geo.height > 0:
            return geo.width, geo.height
    except Exception:
        pass
    return 1280, 800


def _read_proc(path: str) -> str:
    try:
        with open(path, encoding="utf-8") as fh:
            return fh.read()
    except OSError:
        return ""


def _tile_window(wid: str, layout: str) -> None:
    w, h = _screen_geometry()
    x, y, tw, th = ph.compute_tile_geometry(layout, w, h, PANEL_HEIGHT)
    # Un-maximize first so the WM honours the new geometry.
    if shutil.which("wmctrl"):
        _run(["wmctrl", "-ir", hex(int(wid)), "-b", "remove,maximized_vert,maximized_horz"])
    _run(["xdotool", "windowmove", wid, str(x), str(y), "windowsize", wid, str(tw), str(th)])


def _active_window() -> str | None:
    wid = _run(["xdotool", "getactivewindow"])
    return wid if wid.isdigit() else None


def _minimize_window(wid: str) -> None:
    _run(["xdotool", "windowminimize", wid])


def _close_window(wid: str) -> None:
    """Ask politely (WM_DELETE_WINDOW) via wmctrl or xdotool windowquit."""
    if shutil.which("wmctrl"):
        _run(["wmctrl", "-ic", hex(int(wid))])
    else:
        _run(["xdotool", "windowquit", wid])


def _focus_or_spawn(class_pattern: str, spawn_argv: list[str] | None) -> None:
    _, wins = _list_client_windows()
    pat = re.compile(class_pattern, re.IGNORECASE)
    for w in reversed(wins):
        if pat.search(w["wm_class"]) or pat.search(w["title"]):
            _run(["xdotool", "windowactivate", w["id"]])
            return
    _spawn(spawn_argv)


class KarmaxPanel(Gtk.Window):
    def __init__(self) -> None:
        super().__init__(type=Gtk.WindowType.TOPLEVEL)
        self.set_name("karmax-panel")
        self.set_title(PANEL_TITLE)
        self.set_decorated(False)
        self.set_resizable(False)
        self.set_skip_taskbar_hint(True)
        self.set_skip_pager_hint(True)
        self.set_accept_focus(False)
        self.set_type_hint(Gdk.WindowTypeHint.DOCK)
        self.set_keep_above(True)
        self.stick()

        screen = Gdk.Screen.get_default()
        self.screen_w, self.screen_h = _screen_geometry()
        self.set_default_size(self.screen_w, PANEL_HEIGHT)
        self.set_size_request(self.screen_w, PANEL_HEIGHT)
        self.move(0, 0)

        provider = Gtk.CssProvider()
        provider.load_from_data(CSS)
        Gtk.StyleContext.add_provider_for_screen(
            screen, provider, Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION
        )

        root = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=6)
        root.set_border_width(4)
        self.add(root)

        # Left: explicit labeled app buttons.
        left = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=5)
        root.pack_start(left, False, False, 2)

        self._add_launcher(left, "web-browser", "Chrome", self._open_chrome)
        self._add_launcher(left, "utilities-terminal", "Terminal", self._open_terminal)
        self._add_launcher(left, "system-file-manager", "Files", self._open_files)
        self._add_launcher(left, "accessories-text-editor", "Editor", self._open_editor)

        apps_btn = Gtk.Button()
        apps_btn.get_style_context().add_class("launcher")
        apps_box = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=4)
        apps_box.pack_start(Gtk.Image.new_from_icon_name("view-app-grid-symbolic", Gtk.IconSize.MENU), False, False, 0)
        apps_box.pack_start(Gtk.Label(label="Apps"), False, False, 0)
        apps_btn.add(apps_box)
        apps_btn.connect("clicked", self._open_launcher)
        left.pack_start(apps_btn, False, False, 0)

        sep1 = Gtk.Separator(orientation=Gtk.Orientation.VERTICAL)
        sep1.get_style_context().add_class("panel-sep")
        root.pack_start(sep1, False, False, 2)

        # Center: live open-windows taskbar.
        self.win_box = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=4)
        root.pack_start(self.win_box, True, True, 0)

        # Right: tiling buttons, CPU/RAM indicator, readable clock.
        right = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=4)
        root.pack_end(right, False, False, 2)

        for label, tip, cb in (
            ("Left", "Tile active window to the left half", lambda _b: self._tile_active("left")),
            ("Right", "Tile active window to the right half", lambda _b: self._tile_active("right")),
            ("Max", "Maximize active window to the work area", lambda _b: self._tile_active("full")),
            ("Desktop", "Show desktop / restore all windows", self._toggle_desktop),
        ):
            btn = Gtk.Button(label=label)
            btn.get_style_context().add_class("util-btn")
            btn.set_tooltip_text(tip)
            btn.connect("clicked", cb)
            right.pack_start(btn, False, False, 0)

        self.stat_lbl = Gtk.Label()
        self.stat_lbl.get_style_context().add_class("sysstat")
        right.pack_start(self.stat_lbl, False, False, 0)

        self.clock_lbl = Gtk.Label()
        self.clock_lbl.get_style_context().add_class("clock")
        right.pack_start(self.clock_lbl, False, False, 2)

        self._cpu_prev: tuple[int, int] | None = None
        self._desktop_hidden: list[str] = []
        self._last_sig: tuple[Any, ...] = ()
        self._last_active_wid: str | None = None
        self.connect("realize", self._on_realize)
        self.connect("destroy", Gtk.main_quit)

        self._update_clock()
        self._update_stats()
        self._refresh_windows()
        GLib.timeout_add_seconds(1, self._tick)

    def _add_launcher(self, parent: Gtk.Box, icon_name: str, label: str, cb: Any) -> None:
        btn = Gtk.Button()
        btn.get_style_context().add_class("launcher")
        box = Gtk.Box(orientation=Gtk.Orientation.HORIZONTAL, spacing=5)
        box.pack_start(Gtk.Image.new_from_icon_name(icon_name, Gtk.IconSize.MENU), False, False, 0)
        box.pack_start(Gtk.Label(label=label), False, False, 0)
        btn.add(box)
        btn.connect("clicked", cb)
        parent.pack_start(btn, False, False, 0)

    def _on_realize(self, _widget: Gtk.Widget) -> None:
        gdk_win = self.get_window()
        if not gdk_win:
            return
        xid = str(gdk_win.get_xid())
        strut_partial = f"0, 0, {PANEL_HEIGHT}, 0, 0, 0, 0, 0, 0, {self.screen_w - 1}, 0, 0"
        strut = f"0, 0, {PANEL_HEIGHT}, 0"
        _run(["xprop", "-id", xid, "-f", "_NET_WM_STRUT_PARTIAL", "32c", "-set", "_NET_WM_STRUT_PARTIAL", strut_partial])
        _run(["xprop", "-id", xid, "-f", "_NET_WM_STRUT", "32c", "-set", "_NET_WM_STRUT", strut])

    def _open_chrome(self, _btn: Gtk.Widget) -> None:
        cmd = _first_cmd(["karmax", "browser", "start"], ["google-chrome"], ["chromium"])
        _focus_or_spawn(r"google-chrome|chromium", cmd)

    def _open_terminal(self, _btn: Gtk.Widget) -> None:
        cmd = _first_cmd(["ptyxis", "--new-window"], ["xfce4-terminal"], ["gnome-terminal"], ["xterm"])
        _spawn(cmd)

    def _open_files(self, _btn: Gtk.Widget) -> None:
        cmd = _first_cmd(["nautilus", os.path.expanduser("~")], ["thunar", os.path.expanduser("~")], ["pcmanfm"])
        _focus_or_spawn(r"nautilus|thunar|pcmanfm|org\.gnome\.Nautilus", cmd)

    def _open_editor(self, _btn: Gtk.Widget) -> None:
        cmd = _first_cmd(["gnome-text-editor"], ["gedit"], ["mousepad"])
        _focus_or_spawn(r"TextEditor|gnome-text-editor|gedit|mousepad", cmd)

    def _open_launcher(self, _btn: Gtk.Widget) -> None:
        here = Path(__file__).resolve().parent
        cmd = _first_cmd(["karmax-launcher"], [sys.executable, str(here / "karmax-launcher.py")])
        _spawn(cmd)

    def _target_window(self) -> str | None:
        return _active_window() or self._last_active_wid

    def _tile_active(self, layout: str) -> None:
        wid = self._target_window()
        if wid:
            _tile_window(wid, layout)

    def _toggle_desktop(self, _btn: Gtk.Widget) -> None:
        """Minimize every window; press again to restore exactly those windows."""
        if self._desktop_hidden:
            for wid in self._desktop_hidden:
                _run(["xdotool", "windowactivate", wid])
            self._desktop_hidden = []
            return
        _, wins = _list_client_windows()
        self._desktop_hidden = [w["id"] for w in wins]
        for wid in self._desktop_hidden:
            _minimize_window(wid)

    def _window_menu(self, wid: str, event: Gdk.EventButton) -> None:
        menu = Gtk.Menu()
        actions = (
            ("Focus", lambda: _run(["xdotool", "windowactivate", wid])),
            ("Tile Left", lambda: _tile_window(wid, "left")),
            ("Tile Right", lambda: _tile_window(wid, "right")),
            ("Maximize", lambda: _tile_window(wid, "full")),
            ("Minimize", lambda: _minimize_window(wid)),
            ("Close", lambda: _close_window(wid)),
        )
        for label, fn in actions:
            item = Gtk.MenuItem(label=label)
            item.connect("activate", lambda _w, f=fn: f())
            menu.append(item)
        menu.show_all()
        menu.popup_at_pointer(event)

    def _on_tab_press(self, _btn: Gtk.Widget, event: Gdk.EventButton, wid: str) -> bool:
        if event.button == 3:
            self._window_menu(wid, event)
            return True
        return False

    def _update_stats(self) -> None:
        try:
            cur = ph.parse_cpu_stat(_read_proc("/proc/stat"))
            used, total = ph.parse_meminfo(_read_proc("/proc/meminfo"))
        except ValueError:
            self.stat_lbl.set_text("")
            return
        pct = ph.cpu_percent(self._cpu_prev, cur)
        self._cpu_prev = cur
        self.stat_lbl.set_text(ph.format_status(pct, used, total))

    def _update_clock(self) -> None:
        self.clock_lbl.set_text(time.strftime("%a %d %b  %H:%M"))

    def _refresh_windows(self) -> None:
        active_wid, wins = _list_client_windows()
        if active_wid:
            self._last_active_wid = active_wid
        sig = (active_wid, tuple((w["id"], w["title"]) for w in wins))
        if sig == self._last_sig:
            return
        self._last_sig = sig

        for child in self.win_box.get_children():
            self.win_box.remove(child)

        for w in wins[:6]:
            title = w["title"]
            if len(title) > 16:
                title = title[:15] + "…"
            btn = Gtk.Button(label=title)
            ctx = btn.get_style_context()
            ctx.add_class("win-btn")
            if w["id"] == active_wid:
                ctx.add_class("active")
            btn.set_tooltip_text(w["title"])
            btn.connect("clicked", lambda _b, wid=w["id"]: _run(["xdotool", "windowactivate", wid]))
            btn.connect("button-press-event", self._on_tab_press, w["id"])
            self.win_box.pack_start(btn, False, False, 0)
        self.win_box.show_all()

    def _tick(self) -> bool:
        self._update_clock()
        self._update_stats()
        self._refresh_windows()
        return True


def main() -> None:
    signal.signal(signal.SIGINT, signal.SIG_DFL)
    signal.signal(signal.SIGTERM, signal.SIG_DFL)
    panel = KarmaxPanel()
    panel.show_all()
    Gtk.main()


if __name__ == "__main__":
    main()
