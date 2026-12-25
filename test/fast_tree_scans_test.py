"""Run the fast tier in a disposable module with the real worker-kind guard."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


class FastTreeScansTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        source = Path(__file__).resolve().parent.parent
        for name in ("test/fast.sh", "test/gofmt.sh",
                     "internal/harness/kindswitch_test.go", "internal/testiso/nested.go",
                     "internal/sourceguard/walk.go"):
            target = self.root / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(source / name, target)
        scanner = source / "test/treescan"
        if scanner.exists():
            shutil.copytree(scanner, self.root / "test/treescan")
        (self.root / "test/treescan").mkdir(exist_ok=True)
        (self.root / "test/treescan/registry.json").write_text(json.dumps({
            "fixtures": {
                "./internal/harness/TestKindGuardFindsEachPlantedShape":
                    "Only scans planted files in t.TempDir().",
                "./internal/harness/TestKindExclusionsStillApply":
                    "The disposable module omits the real exclusion targets.",
                "./test/treescan/TestRegistry":
                    "The disposable module uses a minimal integration registry.",
                "./test/treescan/TestDeclaredScansAndWalkerHelpers":
                    "Only discovers declarations in planted temporary sources."
            }
        }))
        (self.root / "go.mod").write_text("module github.com/l4ci/rota\n\ngo 1.22\n")
        (self.root / "leaf").mkdir()
        (self.root / "leaf/leaf_test.go").write_text("package leaf\n")
        # This fixture exercises real tree scans; the grep runner has its own
        # execution/failure tests below and requires the complete checkout.
        (self.root / "test/grep-gate.sh").write_text("exit 0\n")

    def fast(self, *files, dry=False):
        return subprocess.run(
            ["bash", "test/fast.sh", *files], cwd=self.root, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=120,
            env=dict(os.environ, GOWORK="off", GOPROXY="off",
                     FAST_DRY_RUN="1" if dry else "0"))

    def test_unrelated_change_runs_kind_guard(self):
        # Run the guard on a clean tree before editing a file outside its
        # package. The second invocation must inspect the new source.
        clean = self.fast("leaf/leaf_test.go")
        self.assertEqual(clean.returncode, 0, clean.stdout)
        # This is the kind of test-only comparison that escaped in #2724.
        (self.root / "leaf/leaf_test.go").write_text(
            'package leaf\n\nfunc namesKind(k string) bool { return k == "codex" }\n')
        result = self.fast("leaf/leaf_test.go")
        self.assertNotEqual(result.returncode, 0,
                            "fast tier missed a worker-kind comparison outside harness:\n" + result.stdout)
        self.assertIn("TestNoKindNamedOutsideHarness", result.stdout)
        self.assertIn("leaf/leaf_test.go", result.stdout)

    def test_empty_and_unmapped_changes_still_run_scans(self):
        for files in ((), ("notes/unmapped.txt",)):
            with self.subTest(files=files):
                result = self.fast(*files)
                self.assertEqual(result.returncode, 0, result.stdout)
                self.assertIn("fast: tree-scans", result.stdout)
                self.assertIn("github.com/l4ci/rota/internal/harness", result.stdout)

    def test_new_scan_runs_without_registry_edit_before_package_checks(self):
        (self.root / "leaf/leaf_test.go").write_text('''package leaf

import (
    "github.com/l4ci/rota/internal/sourceguard"
    "testing"
)

func inspectSource() { _ = sourceguard.Walk("..", func(_, _ string) error { return nil }) }
func TestNewSourceGuard(t *testing.T) { inspectSource(); t.Fatal("planted scan ran") }
''')
        result = self.fast("leaf/leaf_test.go")
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertIn("planted scan ran", result.stdout)
        self.assertIn("TestNewSourceGuard", result.stdout)
        self.assertNotIn("fast: go vet", result.stdout)

    def test_scanner_changes_select_the_wiring_test(self):
        for file in ("test/treescan/main.go", "test/treescan/main_test.go",
                     "test/treescan/registry.json", "internal/sourceguard/walk.go"):
            with self.subTest(file=file):
                result = self.fast(file, dry=True)
                self.assertEqual(result.returncode, 0, result.stdout)
                self.assertIn("plan: infra", result.stdout)
                self.assertIn("plan: go ./test/treescan", result.stdout)

    def test_version_guard_ignores_nested_checkouts_and_dist(self):
        source = Path(__file__).resolve().parent.parent
        for package in ("version", "strutil", "pystr", "stamp"):
            target = self.root / "internal" / package
            target.mkdir()
            for file in (source / "internal" / package).glob("*.go"):
                if package == "version" or not file.name.endswith("_test.go"):
                    shutil.copyfile(file, target / file.name)
        nested = self.root / ".claude/worktrees/agent"
        nested.mkdir(parents=True)
        (nested / ".git").write_text("gitdir: elsewhere\n")
        # An obsolete symbol is an assertion failure if either tree leaks.
        for directory in (nested, self.root / "dist"):
            directory.mkdir(exist_ok=True)
            symbol = "github.com/l4ci/rota/" + "obsolete.Version"
            (directory / "build.sh").write_text(
                f"go build -ldflags '-X {symbol}=1'\n")
        result = subprocess.run(
            ["go", "test", "./internal/version", "-run", "^TestLDFlagsSpellingsMatch$", "-count=1"],
            cwd=self.root, text=True, stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT, timeout=120,
            env=dict(os.environ, GOWORK="off", GOPROXY="off"))
        self.assertEqual(result.returncode, 0, result.stdout)


class FastGrepGateTest(unittest.TestCase):
    """Exercise the runner; stub only the Go process and external checks."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        source = Path(__file__).resolve().parent
        (self.root / "test/sections").mkdir(parents=True)
        shutil.copyfile(source / "fast.sh", self.root / "test/fast.sh")
        (self.root / "leaf").mkdir()
        (self.root / "leaf/leaf_test.go").write_text("package leaf\n")
        (self.root / "bin").mkdir()
        fake_go = self.root / "bin/go"
        fake_go.write_text("#!/bin/sh\nexit 0\n")
        fake_go.chmod(0o755)
        (self.root / "test/gofmt.sh").write_text("exit 0\n")
        (self.root / "test/grep-gate.sh").write_text(
            'echo grep-ran\nexit "${GREP_EXIT:-0}"\n')

    def fast(self, *files, grep_exit=0, dry=False):
        return subprocess.run(
            ["bash", "test/fast.sh", *files], cwd=self.root, text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=30,
            env=dict(os.environ, PATH=str(self.root / "bin") + os.pathsep + os.environ["PATH"],
                     GREP_EXIT=str(grep_exit), FAST_DRY_RUN="1" if dry else "0"))

    def test_go_change_executes_grep_and_propagates_failure(self):
        for file in ("leaf/leaf_test.go", "deleted/gone.go", "go.mod", "go.sum"):
            with self.subTest(file=file):
                result = self.fast(file)
                self.assertEqual(result.returncode, 0, result.stdout)
                self.assertIn("grep-ran", result.stdout)
                failed = self.fast(file, grep_exit=23)
                self.assertEqual(failed.returncode, 23, failed.stdout)

    def test_non_go_change_does_not_run_grep(self):
        for files in ((), ("notes/unmapped.txt",)):
            result = self.fast(*files, grep_exit=23)
            self.assertEqual(result.returncode, 0, result.stdout)
            self.assertNotIn("grep-ran", result.stdout)

    def test_dry_run_reports_grep_without_executing_it(self):
        result = self.fast("leaf/leaf_test.go", dry=True, grep_exit=23)
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("plan: grep-gate", result.stdout)
        self.assertNotIn("grep-ran", result.stdout)


if __name__ == "__main__":
    unittest.main()
