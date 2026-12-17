#!/usr/bin/env python3
"""AT-SPI2 accessibility tree dump (needs PyGObject + Atspi typelib).

Used by computer_use_mcp.inspect_ui, in-process or under /usr/bin/python3 when the
MCP venv lacks PyGObject. CLI: atspi_dump.py [max_depth] [max_nodes] -> JSON on stdout.
"""

from __future__ import annotations

import json
import sys
from typing import Any

INTERACTIVE_ROLES = {
    "push button", "toggle button", "check box", "radio button", "menu item", "menu",
    "text", "entry", "password text", "combo box", "link", "page tab", "list item",
    "tree item", "table cell", "slider", "spin button", "check menu item", "radio menu item",
    "terminal", "document frame", "document web", "document text", "frame", "dialog",
}


def collect(max_depth: int = 4, max_nodes: int = 120) -> dict[str, Any]:
    try:
        import gi

        gi.require_version("Atspi", "2.0")
        from gi.repository import Atspi
    except Exception as exc:
        return {"available": False, "reason": f"AT-SPI2 python bindings unavailable: {exc}"}
    try:
        desktop = Atspi.get_desktop(0)
        n_apps = desktop.get_child_count()
    except Exception as exc:
        return {"available": False, "reason": f"AT-SPI2 bus not reachable: {exc}"}

    nodes: list[dict[str, Any]] = []
    truncated = False

    def walk(acc: Any, depth: int, app: str) -> None:
        nonlocal truncated
        if truncated:
            return
        try:
            role = acc.get_role_name()
            name = acc.get_name() or ""
            if role in INTERACTIVE_ROLES and (name or role in {"text", "entry", "terminal"}):
                try:
                    ext = acc.get_component_iface().get_extents(Atspi.CoordType.SCREEN)
                    bounds = {"x": ext.x, "y": ext.y, "width": ext.width, "height": ext.height}
                except Exception:
                    bounds = None
                if bounds is None or (bounds["width"] > 0 and bounds["height"] > 0):
                    if len(nodes) >= max_nodes:
                        truncated = True
                        return
                    nodes.append({"app": app, "role": role, "name": name[:80], "bounds": bounds})
            if depth >= max_depth:
                return
            for i in range(acc.get_child_count()):
                walk(acc.get_child_at_index(i), depth + 1, app)
        except Exception:
            return

    for i in range(n_apps):
        try:
            app = desktop.get_child_at_index(i)
            walk(app, 0, app.get_name() or f"app{i}")
        except Exception:
            continue
    out: dict[str, Any] = {"available": True, "apps": n_apps, "truncated": truncated, "nodes": nodes}
    if not nodes:
        out["note"] = "AT-SPI2 reachable but no accessible UI nodes found (apps may not expose accessibility)"
    return out


if __name__ == "__main__":
    depth = int(sys.argv[1]) if len(sys.argv) > 1 else 4
    count = int(sys.argv[2]) if len(sys.argv) > 2 else 120
    print(json.dumps(collect(depth, count)))
