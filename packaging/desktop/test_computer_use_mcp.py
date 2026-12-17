#!/usr/bin/env python3
"""Unit tests for KARMAX computer_use_mcp helpers (no X server required)."""

import sys
import types
import unittest
from pathlib import Path

# Stub mcp/PIL if running in minimal test environments without the desktop venv.
if "mcp" not in sys.modules:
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

if "PIL" not in sys.modules:
    pil_mod = types.ModuleType("PIL")
    pil_mod.Image = object  # type: ignore[attr-defined]
    pil_mod.ImageDraw = object  # type: ignore[attr-defined]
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


if __name__ == "__main__":
    unittest.main()
