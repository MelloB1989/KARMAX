#!/usr/bin/env python3
"""Unit tests for KARMAX computer_use_mcp helpers (no X server required)."""

import sys
import types
import unittest
from unittest import mock
from pathlib import Path

# Stub mcp/PIL only when the real packages are missing (e.g. no desktop venv).
try:
    import mcp.types  # noqa: F401
except ImportError:
    mcp_mod = types.ModuleType("mcp")
    server_mod = types.ModuleType("mcp.server")
    mcpserver_mod = types.ModuleType("mcp.server.mcpserver")
    types_mod = types.ModuleType("mcp.types")

    class _FakeMCPServer:
        def __init__(self, _name: str) -> None:
            pass

        def tool(self):
            return lambda fn: fn

        def run(self, **_kwargs):
            pass

    mcpserver_mod.MCPServer = _FakeMCPServer  # type: ignore[attr-defined]
    types_mod.ImageContent = dict  # type: ignore[attr-defined]
    types_mod.TextContent = dict  # type: ignore[attr-defined]
    sys.modules["mcp"] = mcp_mod
    sys.modules["mcp.server"] = server_mod
    sys.modules["mcp.server.mcpserver"] = mcpserver_mod
    sys.modules["mcp.types"] = types_mod

try:
    from PIL import Image as _PILImage  # noqa: F401

    HAVE_PIL = True
except ImportError:
    HAVE_PIL = False
    pil_mod = types.ModuleType("PIL")
    for _n in ("Image", "ImageDraw", "ImageFont"):
        setattr(pil_mod, _n, object)
    sys.modules["PIL"] = pil_mod

sys.path.insert(0, str(Path(__file__).resolve().parent))
import computer_use_mcp as cu  # noqa: E402


class ComputerUseHelpersTest(unittest.TestCase):
    def test_normalize_key_combo_aliases(self) -> None:
        self.assertEqual(cu.normalize_key_combo("Enter"), "Return")
        self.assertEqual(cu.normalize_key_combo("Ctrl+L"), "ctrl+l")
        self.assertEqual(cu.normalize_key_combo("ctrl+shift+T"), "ctrl+shift+T")
        self.assertEqual(cu.normalize_key_combo("Alt+Tab"), "alt+Tab")
        self.assertEqual(cu.normalize_key_combo("Cmd+C"), "Super_L+c")
        self.assertEqual(cu.normalize_key_combo("PageDown"), "Page_Down")
        self.assertEqual(cu.normalize_key_combo("ArrowUp"), "Up")
        self.assertEqual(cu.normalize_key_combo("f5"), "F5")
        self.assertEqual(cu.normalize_key_combo("Escape Escape"), "Escape Escape")

    def test_normalize_key_combo_rejects_empty(self) -> None:
        with self.assertRaises(ValueError):
            cu.normalize_key_combo("   ")

    def test_clamp_coord(self) -> None:
        self.assertEqual(cu.clamp_coord(-10, 9999, 1280, 800), (0, 799))
        self.assertEqual(cu.clamp_coord(640, 400, 1280, 800), (640, 400))

    def test_parse_region(self) -> None:
        self.assertIsNone(cu.parse_region(None, 1280, 800))
        self.assertEqual(cu.parse_region([100, 50, 300, 200], 1280, 800), (100, 50, 400, 250))
        self.assertEqual(cu.parse_region([-20, 750, 500, 500], 1280, 800), (0, 750, 480, 800))
        with self.assertRaises(ValueError):
            cu.parse_region([0, 0, 0, 100], 1280, 800)
        with self.assertRaises(ValueError):
            cu.parse_region([0, 0, 100], 1280, 800)

    def test_compute_tile_geometry(self) -> None:
        t = cu.compute_tile_geometry
        self.assertEqual(t("left", 1280, 800, 36), (0, 36, 640, 764))
        self.assertEqual(t("right", 1280, 800, 36), (640, 36, 640, 764))
        self.assertEqual(t("full", 1280, 800, 36), (0, 36, 1280, 764))
        self.assertEqual(t("center", 1280, 800, 36), (192, 112, 896, 611))
        self.assertEqual(t(" LEFT ", 1281, 800, 36), (0, 36, 640, 764))
        self.assertEqual(t("right", 1281, 800, 0), (640, 0, 641, 800))  # odd width keeps full coverage
        with self.assertRaises(ValueError):
            t("diagonal", 1280, 800, 36)

    def test_tile_geometry_stays_below_panel_and_on_screen(self) -> None:
        for layout in ("left", "right", "full", "center"):
            x, y, w, h = cu.compute_tile_geometry(layout, 1280, 800, 36)
            self.assertGreaterEqual(y, 36)
            self.assertLessEqual(x + w, 1280)
            self.assertLessEqual(y + h, 800)

    def test_strip_field_codes(self) -> None:
        self.assertEqual(cu.strip_field_codes("gedit %U"), "gedit")
        self.assertEqual(cu.strip_field_codes("nautilus --new-window %U"), "nautilus --new-window")
        self.assertEqual(cu.strip_field_codes("viewer %f %F %i %c %k"), "viewer")
        self.assertEqual(cu.strip_field_codes("echo 100%%"), "echo 100%")

    def test_parse_desktop_entry(self) -> None:
        text = (
            "[Desktop Entry]\nType=Application\nName=Text Editor\nName[de]=Texteditor\n"
            "Comment=Edit text\nExec=gnome-text-editor %U\nIcon=text-editor\n"
            "Categories=GNOME;GTK;Utility;TextEditor;\n"
            "[Desktop Action new]\nName=New\nExec=other\n"
        )
        app = cu.parse_desktop_entry(text)
        assert app is not None
        self.assertEqual(app["name"], "Text Editor")
        self.assertEqual(app["exec"], "gnome-text-editor")
        self.assertEqual(app["argv"], ["gnome-text-editor"])
        self.assertEqual(app["comment"], "Edit text")
        self.assertEqual(app["categories"], ["GNOME", "GTK", "Utility", "TextEditor"])

    def test_parse_desktop_entry_filters_hidden(self) -> None:
        base = "[Desktop Entry]\nType=Application\nName=X\nExec=x\n"
        self.assertIsNotNone(cu.parse_desktop_entry(base))
        self.assertIsNone(cu.parse_desktop_entry(base + "NoDisplay=true\n"))
        self.assertIsNone(cu.parse_desktop_entry(base + "Hidden=true\n"))
        self.assertIsNone(cu.parse_desktop_entry(base.replace("Application", "Link")))
        self.assertIsNone(cu.parse_desktop_entry("[Desktop Entry]\nType=Application\nName=NoExec\n"))
        self.assertIsNone(cu.parse_desktop_entry("garbage"))

    def test_paste_shortcut_selection(self) -> None:
        self.assertEqual(cu.paste_shortcut(False), "ctrl+v")
        self.assertEqual(cu.paste_shortcut(True), "ctrl+shift+v")

    def test_paste_text_uses_clipboard_then_shortcut(self) -> None:
        with mock.patch.object(cu, "clipboard_set") as cs, mock.patch.object(cu, "_xdotool") as xd, \
                mock.patch.object(cu.time, "sleep"):
            res = cu.paste_text("héllo\nwörld", terminal=True)
        cs.assert_called_once_with("héllo\nwörld")
        xd.assert_called_once_with("key", "--clearmodifiers", "ctrl+shift+v")
        self.assertEqual(res["shortcut"], "ctrl+shift+v")
        with mock.patch.object(cu, "clipboard_set"), mock.patch.object(cu, "_xdotool") as xd, \
                mock.patch.object(cu.time, "sleep"):
            cu.paste_text("x")
        xd.assert_called_once_with("key", "--clearmodifiers", "ctrl+v")

    def test_split_type_chunks_handles_newlines_and_long_text(self) -> None:
        self.assertEqual(cu.split_type_chunks("a\nb"), [("text", "a"), ("key", "Return"), ("text", "b")])
        self.assertEqual(cu.split_type_chunks("a\r\nb\tc"),
                         [("text", "a"), ("key", "Return"), ("text", "b"), ("key", "Tab"), ("text", "c")])
        self.assertEqual(cu.split_type_chunks("hello"), [("text", "hello")])
        chunks = cu.split_type_chunks("x" * 1000, size=400)
        self.assertEqual([len(p) for _, p in chunks], [400, 400, 200])
        self.assertEqual(cu.split_type_chunks(""), [])

    def test_type_text_single_line_ascii_is_one_xdotool_type(self) -> None:
        with mock.patch.object(cu, "_xdotool") as xd:
            cu.type_text("hello world")
        self.assertEqual(xd.call_count, 1)
        self.assertEqual(xd.call_args.args[:2], ("type", "--clearmodifiers"))

    def test_tile_window_calls_xdotool_with_geometry(self) -> None:
        with mock.patch.object(cu, "get_screen_size", return_value=(1280, 800)), \
                mock.patch.object(cu, "_xdotool") as xd, mock.patch.object(cu, "_unmaximize"):
            res = cu.tile_window("123", "left")
        self.assertEqual(res["geometry"], {"x": 0, "y": 36, "width": 640, "height": 764})
        xd.assert_called_once_with("windowactivate", "--sync", "123", "windowmove", "123", "0", "36",
                                   "windowsize", "123", "640", "764")

    def test_resolve_window(self) -> None:
        self.assertEqual(cu.resolve_window(" 42 "), "42")
        with self.assertRaises(ValueError):
            cu.resolve_window("  ")

    def test_inspect_ui_uses_system_python_when_gi_missing(self) -> None:
        payload = '{"available": true, "apps": 1, "truncated": false, "nodes": []}'
        done = types.SimpleNamespace(returncode=0, stdout=payload, stderr="")
        with mock.patch.dict(sys.modules, {"gi": None}), \
                mock.patch.object(cu.os.path, "exists", return_value=True), \
                mock.patch.object(cu.subprocess, "run", return_value=done) as run:
            res = cu.inspect_ui(3, 50)
        self.assertIs(res["available"], True)
        argv = run.call_args.args[0]
        self.assertEqual(argv[0], "/usr/bin/python3")
        self.assertTrue(argv[1].endswith("atspi_dump.py"))
        self.assertEqual(argv[2:], ["3", "50"])
        self.assertIn("DISPLAY", run.call_args.kwargs["env"])
        self.assertIn("XAUTHORITY", run.call_args.kwargs["env"])

    def test_inspect_ui_falls_back_when_helper_fails(self) -> None:
        bad = types.SimpleNamespace(returncode=1, stdout="", stderr="boom")
        with mock.patch.dict(sys.modules, {"gi": None}), \
                mock.patch.object(cu.os.path, "exists", return_value=True), \
                mock.patch.object(cu.subprocess, "run", return_value=bad):
            res = cu.inspect_ui()
        self.assertIs(res["available"], False)
        self.assertIn("boom", res["reason"])
        with mock.patch.dict(sys.modules, {"gi": None}), mock.patch.object(cu.os.path, "exists", return_value=False):
            self.assertIs(cu.inspect_ui()["available"], False)

    def test_list_apps_filters(self) -> None:
        apps = [
            {"name": "Files", "exec": "nautilus", "comment": "Browse", "categories": ["System"], "id": "a.desktop"},
            {"name": "Editor", "exec": "mousepad", "comment": "Text", "categories": ["Utility"], "id": "b.desktop"},
        ]
        with mock.patch.object(cu._de, "load_entries", return_value=apps):
            self.assertEqual([a["name"] for a in cu.list_apps("edit")], ["Editor"])
            self.assertEqual(len(cu.list_apps()), 2)


@unittest.skipUnless(HAVE_PIL, "Pillow not installed")
class GridOverlayTest(unittest.TestCase):
    def test_grid_draws_lines_and_labels_without_changing_size(self) -> None:
        from PIL import Image

        img = Image.new("RGB", (400, 300), (0, 0, 0))
        out = cu.draw_grid(img)
        self.assertEqual(out.size, (400, 300))
        self.assertEqual(out.mode, "RGB")
        # Grid line at x=100 / y=100 is tinted (semi-transparent magenta over black).
        r, g, b = out.getpixel((100, 150))
        self.assertGreater(r, 20)
        self.assertGreater(b, 20)
        self.assertLess(g, 5)
        self.assertGreater(out.getpixel((200, 100))[0], 20)
        # Off-grid pixel is untouched.
        self.assertEqual(out.getpixel((150, 150)), (0, 0, 0))
        # Labels paint bright yellow text near the top edge and left edge.
        top = [out.getpixel((x, y)) for x in range(100, 140) for y in range(0, 16)]
        self.assertTrue(any(p[0] > 200 and p[1] > 200 and p[2] < 80 for p in top))
        left = [out.getpixel((x, y)) for x in range(0, 40) for y in range(100, 120)]
        self.assertTrue(any(p[0] > 200 and p[1] > 200 and p[2] < 80 for p in left))
        # Source image is not mutated.
        self.assertEqual(img.getpixel((100, 150)), (0, 0, 0))


if __name__ == "__main__":
    unittest.main()
