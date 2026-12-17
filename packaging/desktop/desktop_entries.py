#!/usr/bin/env python3
"""Pure-Python freedesktop `.desktop` parsing helpers (no GTK, no X11).

Shared by karmax-launcher.py (GTK3 app launcher) and computer_use_mcp.py
(`list_apps`), so both see exactly the same set of installed GUI apps.
"""

from __future__ import annotations

import os
import re
import shlex
from pathlib import Path
from typing import Iterable

FIELD_CODE_RE = re.compile(r"%[a-zA-Z%]")


def application_dirs(env: dict[str, str] | None = None) -> list[Path]:
    """Standard application dirs, user dir first so user entries override system ones."""
    env = os.environ if env is None else env
    home = Path(env.get("HOME", "~")).expanduser()
    data_home = Path(env.get("XDG_DATA_HOME") or home / ".local/share")
    data_dirs = (env.get("XDG_DATA_DIRS") or "/usr/local/share:/usr/share").split(":")
    dirs = [data_home / "applications"]
    dirs += [Path(d) / "applications" for d in data_dirs if d]
    for extra in (Path("/usr/share/applications"), Path("/usr/local/share/applications")):
        if extra not in dirs:
            dirs.append(extra)
    return dirs


def strip_field_codes(exec_line: str) -> str:
    """Remove Exec field codes (%u %U %f %F %i %c %k ...) and unescape '%%'."""
    out = re.sub(r"%%", "\0", exec_line)
    out = FIELD_CODE_RE.sub("", out)
    out = out.replace("\0", "%")
    return re.sub(r"\s+", " ", out).strip()


def exec_to_argv(exec_line: str) -> list[str]:
    """Convert an Exec= value into an argv list with field codes removed."""
    cleaned = strip_field_codes(exec_line)
    try:
        return shlex.split(cleaned)
    except ValueError:
        return cleaned.split()


def _localized(group: dict[str, str], key: str, locale: str | None) -> str:
    if locale:
        for loc in (locale, locale.split("_")[0]):
            val = group.get(f"{key}[{loc}]")
            if val:
                return val
    return group.get(key, "")


def parse_desktop_entry(text: str, locale: str | None = None) -> dict | None:
    """Parse the [Desktop Entry] group of a .desktop file.

    Returns None for entries that must not be shown: non-Application types,
    NoDisplay=true, Hidden=true, or missing Name/Exec.
    """
    group: dict[str, str] = {}
    in_entry = False
    for raw in text.splitlines():
        line = raw.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("["):
            if in_entry:
                break  # only the main group matters
            in_entry = line == "[Desktop Entry]"
            continue
        if in_entry and "=" in line:
            k, v = line.split("=", 1)
            group[k.strip()] = v.strip()
    if not group:
        return None
    if group.get("Type", "Application") != "Application":
        return None
    if group.get("NoDisplay", "").lower() == "true" or group.get("Hidden", "").lower() == "true":
        return None
    name = _localized(group, "Name", locale)
    exec_line = group.get("Exec", "")
    if not name or not exec_line:
        return None
    categories = [c for c in group.get("Categories", "").split(";") if c]
    return {
        "name": name,
        "exec": strip_field_codes(exec_line),
        "argv": exec_to_argv(exec_line),
        "comment": _localized(group, "Comment", locale),
        "icon": group.get("Icon", ""),
        "categories": categories,
        "terminal": group.get("Terminal", "").lower() == "true",
    }


def load_entries(dirs: Iterable[Path] | None = None, locale: str | None = None) -> list[dict]:
    """Load every visible application, de-duplicated by desktop-file id, sorted by name."""
    seen: set[str] = set()
    apps: list[dict] = []
    for d in dirs if dirs is not None else application_dirs():
        if not d.is_dir():
            continue
        for path in sorted(d.rglob("*.desktop")):
            desktop_id = str(path.relative_to(d)).replace("/", "-")
            if desktop_id in seen:
                continue
            seen.add(desktop_id)  # a user NoDisplay override also hides the system entry
            try:
                entry = parse_desktop_entry(path.read_text(encoding="utf-8", errors="replace"), locale)
            except OSError:
                continue
            if entry:
                entry["id"] = desktop_id
                entry["path"] = str(path)
                apps.append(entry)
    apps.sort(key=lambda a: a["name"].lower())
    return apps


def filter_entries(apps: list[dict], query: str) -> list[dict]:
    """Case-insensitive match on name, comment, categories, exec; name matches rank first."""
    terms = query.lower().split()
    if not terms:
        return list(apps)
    scored: list[tuple[int, dict]] = []
    for app in apps:
        name = app["name"].lower()
        hay = " ".join([name, app.get("comment", "").lower(), " ".join(app.get("categories", [])).lower(), app.get("exec", "").lower()])
        if all(t in hay for t in terms):
            rank = 0 if name.startswith(terms[0]) else 1 if all(t in name for t in terms) else 2
            scored.append((rank, app))
    scored.sort(key=lambda p: (p[0], p[1]["name"].lower()))
    return [a for _, a in scored]


def primary_category(app: dict) -> str:
    skip = {"GTK", "GNOME", "Qt", "KDE", "X-GNOME-Utilities"}
    for c in app.get("categories", []):
        if c not in skip:
            return c
    return ""
