#!/usr/bin/env python3
"""Tests for the desktop stack: .desktop parsing, panel helpers, shell scripts, seeding.

Runs with no X server, GTK or mcp installed. The live Xvfb test is skipped if
Xvfb/xdotool are absent.
"""

import os
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import desktop_entries as de  # noqa: E402
import panel_helpers as ph  # noqa: E402

APP = "[Desktop Entry]\nType=Application\nName={name}\nExec={exec}\nComment={comment}\nCategories={cats}\n{extra}"


def entry(name: str, exec_: str = "x %U", comment: str = "", cats: str = "Utility;", extra: str = "") -> str:
    return APP.format(name=name, exec=exec_, comment=comment, cats=cats, extra=extra)


class DesktopEntriesTest(unittest.TestCase):
    def test_exec_to_argv_handles_quotes_and_codes(self) -> None:
        self.assertEqual(de.exec_to_argv('sh -c "echo hi" %F'), ["sh", "-c", "echo hi"])
        self.assertEqual(de.exec_to_argv("ptyxis --new-window"), ["ptyxis", "--new-window"])

    def test_locale_name(self) -> None:
        text = "[Desktop Entry]\nName=Files\nName[fr]=Fichiers\nExec=f\n"
        self.assertEqual(de.parse_desktop_entry(text, "fr_FR")["name"], "Fichiers")
        self.assertEqual(de.parse_desktop_entry(text, "de_DE")["name"], "Files")

    def test_load_entries_dedupes_filters_and_sorts(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            user, system = Path(tmp, "user"), Path(tmp, "system")
            user.mkdir()
            system.mkdir()
            (system / "b.desktop").write_text(entry("Beta"))
            (system / "a.desktop").write_text(entry("Alpha"))
            (system / "hidden.desktop").write_text(entry("Hidden", extra="NoDisplay=true\n"))
            (user / "a.desktop").write_text(entry("Alpha Override"))  # user wins over system
            (user / "b.desktop").write_text(entry("Beta", extra="Hidden=true\n"))  # user hides system entry
            apps = de.load_entries([user, system])
            self.assertEqual([a["name"] for a in apps], ["Alpha Override"])

    def test_filter_entries_ranks_name_prefix_first(self) -> None:
        apps = [
            {"name": "Text Editor", "exec": "te", "comment": "", "categories": []},
            {"name": "Editor Pro", "exec": "ep", "comment": "", "categories": []},
            {"name": "Calculator", "exec": "calc", "comment": "edit numbers", "categories": []},
        ]
        self.assertEqual([a["name"] for a in de.filter_entries(apps, "edit")],
                         ["Editor Pro", "Text Editor", "Calculator"])
        self.assertEqual(len(de.filter_entries(apps, "")), 3)
        self.assertEqual(de.filter_entries(apps, "zzz"), [])

    def test_application_dirs_prefers_user_dir(self) -> None:
        dirs = de.application_dirs({"HOME": "/home/op", "XDG_DATA_DIRS": "/opt/share"})
        self.assertEqual(dirs[0], Path("/home/op/.local/share/applications"))
        self.assertIn(Path("/opt/share/applications"), dirs)
        self.assertIn(Path("/usr/share/applications"), dirs)


class PanelHelpersTest(unittest.TestCase):
    def test_cpu_percent(self) -> None:
        a = ph.parse_cpu_stat("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 1 1 1 1 1 1 1\n")
        b = ph.parse_cpu_stat("cpu  200 0 200 750 150 0 0 0 0 0\n")
        self.assertEqual(a, (200, 1000))
        self.assertEqual(ph.cpu_percent(a, b), 67)  # 200 busy of 300 jiffies
        self.assertEqual(ph.cpu_percent(None, b), 0)
        self.assertEqual(ph.cpu_percent(b, b), 0)
        with self.assertRaises(ValueError):
            ph.parse_cpu_stat("nothing")

    def test_meminfo(self) -> None:
        used, total = ph.parse_meminfo("MemTotal:  1000 kB\nMemFree: 100 kB\nMemAvailable:  250 kB\n")
        self.assertEqual((used, total), (750, 1000))
        self.assertEqual(ph.format_status(12, used, total), "CPU 12%  RAM 75%")
        self.assertEqual(ph.format_status(0, 0, 0), "CPU 0%  RAM 0%")


class ShellAndInstallTest(unittest.TestCase):
    def test_shell_scripts_pass_bash_n(self) -> None:
        scripts = sorted(HERE.glob("*.sh"))
        self.assertTrue(scripts)
        for sh in scripts:
            res = subprocess.run(["bash", "-n", str(sh)], capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, f"{sh.name}: {res.stderr}")

    def test_python_scripts_compile(self) -> None:
        for py in sorted(HERE.glob("*.py")):
            res = subprocess.run([sys.executable, "-B", "-c",
                                  "import ast,sys; ast.parse(open(sys.argv[1]).read())", str(py)],
                                 capture_output=True, text=True)
            self.assertEqual(res.returncode, 0, f"{py.name}: {res.stderr}")

    def test_install_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            env = {**os.environ, "HOME": home, "KARMAX_DATA_DIR": f"{home}/.karmax"}
            res = subprocess.run([str(HERE / "install.sh"), "--dry-run"], capture_output=True, text=True, env=env)
            self.assertEqual(res.returncode, 0, res.stderr)
            out = res.stdout
            for needle in ("karmax-launcher.py", "karmax-launcher", "desktop_entries.py", "panel_helpers.py",
                           "desktop-seed.sh", "computer_use_mcp.py", "karmax-panel.py"):
                self.assertIn(needle, out)
            self.assertFalse(Path(home, ".karmax").exists(), "dry-run must not create files")
            self.assertFalse(Path(home, "Desktop").exists())

    def test_install_only_step_dry_run(self) -> None:
        with tempfile.TemporaryDirectory() as home:
            env = {**os.environ, "HOME": home}
            res = subprocess.run([str(HERE / "install.sh"), "--dry-run", "--only", "files"],
                                 capture_output=True, text=True, env=env)
            self.assertEqual(res.returncode, 0, res.stderr)
            self.assertIn("Step 6/9", res.stdout)
            self.assertNotIn("Step 1/9", res.stdout)

    def test_install_rejects_unknown_arg(self) -> None:
        res = subprocess.run([str(HERE / "install.sh"), "--bogus"], capture_output=True, text=True)
        self.assertEqual(res.returncode, 2)


class SeedScriptTest(unittest.TestCase):
    def run_seed(self, home: str, bin_dir: str) -> subprocess.CompletedProcess:
        # Hermetic: PATH is only bin_dir, so host GUI apps (e.g. google-chrome) cannot leak in.
        env = {"HOME": home, "PATH": bin_dir}
        return subprocess.run(["/bin/bash", str(HERE / "desktop-seed.sh")], capture_output=True, text=True, env=env)

    def test_seed_creates_dirs_shortcuts_bookmarks_and_is_idempotent(self) -> None:
        with tempfile.TemporaryDirectory() as home, tempfile.TemporaryDirectory() as bin_dir:
            for tool in ("mkdir", "chmod", "cat"):
                real = shutil.which(tool)
                self.assertIsNotNone(real, f"{tool} missing on host")
                os.symlink(real, Path(bin_dir, tool))
            for tool in ("xterm", "mousepad", "thunar"):
                p = Path(bin_dir, tool)
                p.write_text("#!/bin/sh\n")
                p.chmod(0o755)
            res = self.run_seed(home, bin_dir)
            self.assertEqual(res.returncode, 0, res.stderr)
            for d in ("Desktop", "Downloads", "Documents"):
                self.assertTrue(Path(home, d).is_dir())
            self.assertIn("XDG_DESKTOP_DIR", Path(home, ".config/user-dirs.dirs").read_text())
            marks = Path(home, ".config/gtk-3.0/bookmarks").read_text()
            for name in ("Desktop", "Downloads", "Documents", ".karmax"):
                self.assertIn(f"file://{home}/{name}", marks)
            term = Path(home, "Desktop/terminal.desktop")
            self.assertIn("Exec=xterm", term.read_text())
            self.assertTrue(os.access(term, os.X_OK))
            self.assertIn("Exec=mousepad", Path(home, "Desktop/text-editor.desktop").read_text())
            self.assertIn(f"Exec=thunar {home}", Path(home, "Desktop/files.desktop").read_text())
            self.assertFalse(Path(home, "Desktop/google-chrome.desktop").exists())  # chrome absent
            for f in Path(home, "Desktop").glob("*.desktop"):
                self.assertIsNotNone(de.parse_desktop_entry(f.read_text()), f.name)
            # Second run keeps user edits.
            term.write_text(term.read_text() + "# user edit\n")
            Path(home, ".config/gtk-3.0/bookmarks").write_text("custom\n")
            self.assertEqual(self.run_seed(home, bin_dir).returncode, 0)
            self.assertIn("# user edit", term.read_text())
            self.assertEqual(Path(home, ".config/gtk-3.0/bookmarks").read_text(), "custom\n")


def _free_display() -> int:
    for n in range(90, 200):
        if not Path(f"/tmp/.X{n}-lock").exists() and not Path(f"/tmp/.X11-unix/X{n}").exists():
            return n
    raise unittest.SkipTest("no free X display number")


@unittest.skipUnless(shutil.which("Xvfb") and shutil.which("xdotool"), "Xvfb/xdotool not installed")
class XvfbSmokeTest(unittest.TestCase):
    def test_xdotool_sees_virtual_display(self) -> None:
        disp = f":{_free_display()}"
        proc = subprocess.Popen(["Xvfb", disp, "-screen", "0", "1280x800x24", "-ac", "-noreset", "-nolisten", "tcp"],
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            env = {k: v for k, v in os.environ.items() if k != "XAUTHORITY"}
            env["DISPLAY"] = disp
            out = ""
            for _ in range(50):
                res = subprocess.run(["xdotool", "getdisplaygeometry"], capture_output=True, text=True, env=env)
                if res.returncode == 0:
                    out = res.stdout.strip()
                    break
                time.sleep(0.1)
            if not out:
                self.skipTest("Xvfb did not start")
            self.assertEqual(out, "1280 800")
            loc = ""
            for _ in range(10):
                subprocess.run(["xdotool", "mousemove", "--sync", "300", "200"], env=env, check=True)
                loc = subprocess.run(["xdotool", "getmouselocation", "--shell"],
                                     capture_output=True, text=True, env=env).stdout
                if "X=300" in loc and "Y=200" in loc:
                    break
                time.sleep(0.1)
            self.assertIn("X=300", loc)
            self.assertIn("Y=200", loc)
        finally:
            proc.terminate()
            proc.wait(timeout=5)


if __name__ == "__main__":
    unittest.main()
