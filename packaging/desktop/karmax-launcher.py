#!/usr/bin/env python3
"""KARMAX searchable app launcher (GTK3).

Type to filter every installed GUI app (parsed from .desktop files), Enter or
click to launch, Escape to close. Single-instance: running it again while open
just closes the existing one via a lock file toggle.
"""

from __future__ import annotations

import os
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import desktop_entries as de  # noqa: E402

import gi  # noqa: E402

gi.require_version("Gtk", "3.0")
gi.require_version("Gdk", "3.0")
from gi.repository import Gdk, Gio, GLib, Gtk  # noqa: E402

PANEL_HEIGHT = int(os.environ.get("KARMAX_PANEL_HEIGHT", "36"))
DISPLAY = os.environ.get("DISPLAY", ":1")

CSS = b"""
window#karmax-launcher { background-color: #1e1e2e; border: 1px solid #45475a; color: #cdd6f4;
    font-family: "DejaVu Sans", "Liberation Sans", sans-serif; font-size: 13px; }
entry { background-color: #181825; color: #ffffff; border: 1px solid #89b4fa; border-radius: 5px;
    padding: 6px 8px; font-size: 15px; }
treeview { background-color: #1e1e2e; color: #cdd6f4; }
treeview:selected { background-color: #2a3a5e; color: #ffffff; }
"""

COL_ICON, COL_MARKUP, COL_INDEX = 0, 1, 2


def screen_size() -> tuple[int, int]:
    try:
        display = Gdk.Display.get_default()
        mon = display.get_primary_monitor() or display.get_monitor(0)
        geo = mon.get_geometry()
        if geo.width > 0 and geo.height > 0:
            return geo.width, geo.height
    except Exception:
        pass
    return 1280, 800


def launch(app: dict) -> None:
    argv = list(app["argv"])
    if not argv:
        return
    env = os.environ.copy()
    env["DISPLAY"] = DISPLAY
    env.setdefault("GSK_RENDERER", "cairo")
    try:
        subprocess.Popen(argv, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL, start_new_session=True)
    except OSError as exc:
        print(f"karmax-launcher: cannot start {argv[0]}: {exc}", file=sys.stderr)


class Launcher(Gtk.Window):
    def __init__(self) -> None:
        super().__init__(type=Gtk.WindowType.TOPLEVEL)
        self.set_name("karmax-launcher")
        self.set_title("KARMAX App Launcher")
        self.set_decorated(False)
        self.set_resizable(False)
        self.set_skip_taskbar_hint(True)
        self.set_keep_above(True)
        self.set_type_hint(Gdk.WindowTypeHint.DIALOG)
        sw, sh = screen_size()
        width, height = min(560, sw - 40), min(520, sh - PANEL_HEIGHT - 40)
        self.set_default_size(width, height)
        self.set_size_request(width, height)
        self.move((sw - width) // 2, PANEL_HEIGHT + 8)

        provider = Gtk.CssProvider()
        provider.load_from_data(CSS)
        Gtk.StyleContext.add_provider_for_screen(Gdk.Screen.get_default(), provider,
                                                 Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)

        self.apps = de.load_entries(locale=(os.environ.get("LANG", "").split(".")[0] or None))
        self.shown: list[dict] = []

        box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6)
        box.set_border_width(8)
        self.add(box)
        self.entry = Gtk.SearchEntry()
        self.entry.set_placeholder_text("Type to search apps…")
        self.entry.connect("changed", lambda _e: self._refilter())
        self.entry.connect("activate", lambda _e: self._launch_selected())
        self.entry.connect("key-press-event", self._on_entry_key)
        box.pack_start(self.entry, False, False, 0)

        self.store = Gtk.ListStore(Gio.Icon, str, int)
        self.view = Gtk.TreeView(model=self.store)
        self.view.set_headers_visible(False)
        self.view.set_activate_on_single_click(True)
        icon_r = Gtk.CellRendererPixbuf()
        icon_r.set_property("stock-size", Gtk.IconSize.LARGE_TOOLBAR)
        col = Gtk.TreeViewColumn()
        col.pack_start(icon_r, False)
        col.add_attribute(icon_r, "gicon", COL_ICON)
        text_r = Gtk.CellRendererText()
        text_r.set_property("ellipsize", 3)  # END
        col.pack_start(text_r, True)
        col.add_attribute(text_r, "markup", COL_MARKUP)
        self.view.append_column(col)
        self.view.connect("row-activated", lambda *_a: self._launch_selected())
        scroll = Gtk.ScrolledWindow()
        scroll.set_policy(Gtk.PolicyType.NEVER, Gtk.PolicyType.AUTOMATIC)
        scroll.add(self.view)
        box.pack_start(scroll, True, True, 0)

        self.connect("key-press-event", self._on_key)
        self.connect("destroy", Gtk.main_quit)
        self._refilter()

    def _refilter(self) -> None:
        self.shown = de.filter_entries(self.apps, self.entry.get_text())
        self.store.clear()
        fallback = Gio.ThemedIcon.new("application-x-executable")
        for i, app in enumerate(self.shown[:200]):
            icon = fallback
            if app["icon"]:
                icon = (Gio.FileIcon.new(Gio.File.new_for_path(app["icon"]))
                        if app["icon"].startswith("/") else Gio.ThemedIcon.new(app["icon"]))
            sub = app["comment"] or de.primary_category(app)
            markup = "<b>%s</b>" % GLib.markup_escape_text(app["name"])
            if sub:
                markup += "\n<small>%s</small>" % GLib.markup_escape_text(sub)
            self.store.append([icon, markup, i])
        if self.shown:
            self.view.set_cursor(Gtk.TreePath.new_first())

    def _move(self, delta: int) -> None:
        n = len(self.store)
        if not n:
            return
        model, it = self.view.get_selection().get_selected()
        idx = model.get_path(it).get_indices()[0] if it else -1
        idx = max(0, min(n - 1, idx + delta))
        self.view.set_cursor(Gtk.TreePath.new_from_indices([idx]))

    def _on_entry_key(self, _w: Gtk.Widget, ev: Gdk.EventKey) -> bool:
        if ev.keyval == Gdk.KEY_Down:
            self._move(1)
            return True
        if ev.keyval == Gdk.KEY_Up:
            self._move(-1)
            return True
        return False

    def _on_key(self, _w: Gtk.Widget, ev: Gdk.EventKey) -> bool:
        if ev.keyval == Gdk.KEY_Escape:
            self.destroy()
            return True
        return False

    def _launch_selected(self) -> None:
        model, it = self.view.get_selection().get_selected()
        if not it:
            return
        launch(self.shown[model[it][COL_INDEX]])
        self.destroy()


def main() -> None:
    lock = Path(os.environ.get("XDG_RUNTIME_DIR", "/tmp")) / f"karmax-launcher-{os.getuid()}.pid"
    try:
        pid = int(lock.read_text().strip())
        os.kill(pid, 0)
        if pid != os.getpid():
            os.kill(pid, 15)  # toggle: second invocation closes the open launcher
            lock.unlink(missing_ok=True)
            return
    except (OSError, ValueError):
        pass
    lock.write_text(str(os.getpid()))
    try:
        win = Launcher()
        win.show_all()
        win.present()
        win.entry.grab_focus()
        Gtk.main()
    finally:
        lock.unlink(missing_ok=True)


if __name__ == "__main__":
    main()
