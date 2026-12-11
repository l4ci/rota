"""Standalone test entry points must leave imported source modules untouched."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


SOURCE = Path(__file__).resolve().parent.parent


class PythonBytecodeTest(unittest.TestCase):
    def test_standalone_entry_points_leave_no_bytecode(self):
        for entry in ("doclint", "fast", "py-tests", "videos-drift"):
            with self.subTest(entry=entry), tempfile.TemporaryDirectory() as scratch:
                root = Path(scratch)
                test = root / "test"
                test.mkdir()
                shutil.copyfile(SOURCE / "test" / (entry + ".sh"), test / (entry + ".sh"))
                (test / "bytecode_probe.py").write_text("loaded = True\n")
                probe = "import bytecode_probe\nprint('probe imported')\n"
                expected = 0
                files = []
                if entry == "doclint":
                    # Stop after the first real doclint Python invocation. Its
                    # expected failure avoids needing the entire docs fixture.
                    (test / "lib.sh").write_text('fail() { echo "$1"; exit 1; }\n')
                    (test / "validate-skills.py").write_text(probe + "raise SystemExit(1)\n")
                    expected = 1
                elif entry == "fast":
                    # Only the tree-scan Go command is stubbed. Let the real
                    # fast runner select and invoke its docs check.
                    bindir = root / "bin"
                    bindir.mkdir()
                    go = bindir / "go"
                    go.write_text("#!/bin/sh\nexit 0\n")
                    go.chmod(0o755)
                    (test / "sections").mkdir()
                    (test / "doclint.sh").write_text('python3 "$(dirname "$0")/probe.py"\n')
                    (test / "probe.py").write_text(probe)
                    files = ["docs/example.md"]
                elif entry == "py-tests":
                    (test / "py-tests.txt").write_text("probe_test.py\n")
                    (test / "probe_test.py").write_text(probe)
                else:
                    # The video drift check can also run outside doclint.
                    (test / "lib.sh").write_text('fail() { echo "$1"; exit 1; }\n')
                    (test / "fixtures/videos").mkdir(parents=True)
                    (test / "fixtures/videos/00-fixture.md").touch()
                    scripts = root / "scripts"
                    scripts.mkdir()
                    shutil.copyfile(test / "bytecode_probe.py", scripts / "bytecode_probe.py")
                    (scripts / "videos.py").write_text(probe + "raise SystemExit(1)\n")
                    expected = 1
                env = dict(os.environ, ROTA_BIN="/bin/true", FAST_DRY_RUN="0",
                           TMPDIR=scratch, PATH=str(root / "bin") + os.pathsep + os.environ["PATH"])
                env.pop("PYTHONDONTWRITEBYTECODE", None)
                env.pop("PYTHONPYCACHEPREFIX", None)
                env.pop("REPO", None)
                result = subprocess.run(["bash", str(test / (entry + ".sh")), *files],
                                        cwd=root, env=env, text=True, stdout=subprocess.PIPE,
                                        stderr=subprocess.STDOUT, timeout=20)
                self.assertEqual(result.returncode, expected, result.stdout)
                self.assertIn("probe imported", result.stdout)
                self.assertEqual(list(root.rglob("*.pyc")), [])


if __name__ == "__main__":
    unittest.main()
