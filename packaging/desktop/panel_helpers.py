#!/usr/bin/env python3
"""Pure helpers shared by the KARMAX panel and the computer-use MCP server.

No GTK / X11 / PIL imports, so they are unit-testable anywhere.
"""

from __future__ import annotations

LAYOUTS = ("left", "right", "full", "center")


def compute_tile_geometry(layout: str, screen_w: int, screen_h: int, panel_h: int = 36) -> tuple[int, int, int, int]:
    """Return (x, y, width, height) of the work area for a tiling layout.

    The work area is the screen minus the top panel strip. Layouts: left half,
    right half, full work area, and centered (~70% x 80% of the work area).
    """
    name = (layout or "").strip().lower()
    if name not in LAYOUTS:
        raise ValueError(f"layout must be one of: {', '.join(LAYOUTS)}")
    screen_w, screen_h = int(screen_w), int(screen_h)
    top = max(0, min(int(panel_h), screen_h - 1))
    work_h = max(1, screen_h - top)
    half = screen_w // 2
    if name == "left":
        return (0, top, half, work_h)
    if name == "right":
        return (half, top, screen_w - half, work_h)
    if name == "full":
        return (0, top, screen_w, work_h)
    w, h = screen_w * 7 // 10, work_h * 8 // 10
    return ((screen_w - w) // 2, top + (work_h - h) // 2, w, h)


def parse_cpu_stat(text: str) -> tuple[int, int]:
    """Return (busy_jiffies, total_jiffies) from the aggregate 'cpu' line of /proc/stat."""
    for line in text.splitlines():
        if line.startswith("cpu "):
            vals = [int(v) for v in line.split()[1:]]
            vals += [0] * (8 - len(vals))
            idle = vals[3] + vals[4]  # idle + iowait
            total = sum(vals[:8])  # guest time is already inside user/nice
            return total - idle, total
    raise ValueError("no aggregate cpu line")


def cpu_percent(prev: tuple[int, int] | None, cur: tuple[int, int]) -> int:
    """CPU utilisation percent between two parse_cpu_stat() samples."""
    if prev is None:
        return 0
    dt = cur[1] - prev[1]
    if dt <= 0:
        return 0
    return max(0, min(100, round(100 * (cur[0] - prev[0]) / dt)))


def parse_meminfo(text: str) -> tuple[int, int]:
    """Return (used_kib, total_kib) from /proc/meminfo, using MemAvailable."""
    info: dict[str, int] = {}
    for line in text.splitlines():
        key, _, rest = line.partition(":")
        parts = rest.split()
        if parts and parts[0].isdigit():
            info[key] = int(parts[0])
    total = info.get("MemTotal", 0)
    avail = info.get("MemAvailable", info.get("MemFree", 0))
    return max(0, total - avail), total


def format_status(cpu_pct: int, used_kib: int, total_kib: int) -> str:
    pct = round(100 * used_kib / total_kib) if total_kib else 0
    return f"CPU {cpu_pct}%  RAM {pct}%"
