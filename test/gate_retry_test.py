"""Run the real gate with disposable, controlled checks (never the full suite)."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

import gate_sandbox


class GateRetryTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.repo = self.root / "repo"
        (self.repo / "test/sections").mkdir(parents=True)
        gate_sandbox.install_gate(self.repo)
        (self.repo / "test/sections/01_stub.sh").touch()
        (self.repo / "go.mod").write_text("module github.com/l4ci/rota\n")
        (self.repo / "test/runner.sh").write_text(
            'exec python3 "$CONTROL/check.py" smoke-shard1 "$@"\n')
        self.control = self.root / "control"
        self.control.mkdir()
        (self.control / "check.py").write_text('''
import json, os, pathlib, sys, time
root = pathlib.Path(os.environ["CONTROL"])
name = sys.argv[1]
if name == "go" and sys.argv[2] == "env":
    # isolate_env discovers missing paths before the gate starts any checks.
    for key in sys.argv[3:]:
        print(root / key)
    raise SystemExit(0)
if name == "go" and sys.argv[2] == "vet":
    name = "vet"
elif name == "go" and sys.argv[2] == "list":
    if os.environ.get("GO_LIST_FAIL"):
        raise SystemExit("controlled package discovery failure")
    print("github.com/l4ci/rota/internal/worker\\ngithub.com/l4ci/rota/internal/round\\ngithub.com/l4ci/rota/internal/cli\\ngithub.com/l4ci/rota/internal/example")
    raise SystemExit(0)
elif name == "go":
    package = sys.argv[-1].removeprefix("./").removeprefix("github.com/l4ci/rota/")
    name = "go:" + package if package in ("internal/worker", "internal/round", "internal/cli") else "go:internal/example"
count = root / (name.replace("/", "_") + ".count")
n = int(count.read_text()) + 1 if count.exists() else 1
count.write_text(str(n))
with (root / "calls").open("a") as f:
    f.write(json.dumps(dict(name=name, n=n, cwd=os.getcwd(), ppid=os.getppid(), args=sys.argv[2:], sections=os.environ.get("SECTION_LIST"))) + "\\n")
active = root / (name.replace("/", "_") + ".active")
if n > 1 and list(root.glob("*.active")):
    raise SystemExit("retry overlapped initial checks")
active.touch()
if name.startswith("go:") and os.environ.get("GO_START_BARRIER"):
    (root / (name.replace("/", "_") + ".started")).touch()
    expected = {"go:internal_worker.started", "go:internal_round.started", "go:internal_cli.started", "go:internal_example.started"}
    deadline = time.monotonic() + 2
    while not expected <= {p.name for p in root.glob("*.started")} and time.monotonic() < deadline:
        time.sleep(0.01)
    if not expected <= {p.name for p in root.glob("*.started")}:
        active.unlink()
        raise SystemExit("big packages did not start alongside remaining packages")
# Keep a later initial check alive after the failing check exits, so the
# isolation assertion cannot pass merely because every stub finished quickly.
slow = (name == "smoke-shard1" and os.environ.get("FAIL_CHECK") == "go:internal/example") or (name == "go:internal/example" and os.environ.get("FAIL_CHECK") == "smoke-shard1")
time.sleep(0.4 if n == 1 and slow else 0.04)
active.unlink()
mode = os.environ.get("FAIL_CHECK", "")
failed = name == mode and (n == 1 or os.environ.get("FAIL_TWICE") == "1")
if failed and os.environ.get("DIRTY_ON_FAIL") == "1":
    pathlib.Path("go.mod").write_text("module changed\\n")
if name.startswith("go:"):
    pkg = "github.com/l4ci/rota/" + name.removeprefix("go:")
    if failed and "-json" in sys.argv and os.environ.get("GO_FAIL_PACKAGES"):
        for i in range(1, int(os.environ["GO_FAIL_PACKAGES"]) + 1):
            package = pkg + str(i)
            print(json.dumps(dict(Action="output", Package=package, Output="--- FAIL: TestUnderLoad (0s)\\nFAIL\\n")))
            print(json.dumps(dict(Action="fail", Package=package)))
        raise SystemExit(1)
    if failed and os.environ.get("GO_TIMEOUT") == "1":
        print(json.dumps(dict(Action="output", Package=pkg, Output="panic: test timed out after 30m")))
    if failed and os.environ.get("GO_INFRA"):
        print(json.dumps(dict(Action="output", Package=pkg, Output=os.environ["GO_INFRA"])))
    output = "--- FAIL: TestUnderLoad (0s)\\nFAIL\\t" + pkg + "\\n" if failed else "ok " + pkg + "\\n"
    if "-json" in sys.argv:
        print(json.dumps(dict(Action="output", Package=pkg, Output=output)))
        print(json.dumps(dict(Action="fail" if failed else "pass", Package=pkg)))
    else:
        print(output, end="")
elif name.startswith("smoke-"):
    if failed:
        if os.environ.get("SMOKE_NO_ASSERT") != "1":
            print("  \\033[31mFAIL\\033[0m controlled smoke-shard1")
        if os.environ.get("SMOKE_NO_SUMMARY") != "1":
            print("Smoke assertions failed.")
        if os.environ.get("FAIL_SECTION"):
            print("smoke: failed section: " + os.environ["FAIL_SECTION"])
        if os.environ.get("SMOKE_INFRA"):
            print(os.environ["SMOKE_INFRA"])
    elif os.environ.get("OMIT_SUMMARY") != "1":
        print("All smoke tests passed.")
else:
    print("controlled " + name)
raise SystemExit(int(os.environ.get("FAIL_EXIT", "1")) if failed else 0)
''')
        for name in ("doclint", "grep-gate", "gofmt", "py-tests"):
            (self.repo / "test" / (name + ".sh")).write_text(
                'exec python3 "$CONTROL/check.py" ' + name.replace("grep-gate", "grepgate").replace("py-tests", "pytests") + '\n')
        (self.repo / "test/validate-skills.py").write_text(
            'import os, runpy, sys\nsys.argv = ["check", "validate"]\n'
            'runpy.run_path(os.environ["CONTROL"] + "/check.py", run_name="__main__")\n')
        bindir = self.root / "bin"
        bindir.mkdir()
        go = bindir / "go"
        go.write_text('#!/bin/sh\nexec python3 "$CONTROL/check.py" go "$@"\n')
        go.chmod(0o755)
        self.env = dict(os.environ, PATH=str(bindir) + os.pathsep + os.environ["PATH"],
                        CONTROL=str(self.control), GOCACHE=str(self.root / "cache"),
                        ROTA_TEST_LOCK_HELD="1", ROTA_GATE_LOCK=str(self.root / "gate.lock"),
                        ROTA_GATE_LOGS=str(self.root / "logs"))
        subprocess.run(["git", "init", "-q", str(self.repo)], check=True)
        subprocess.run(["git", "-C", str(self.repo), "add", "--", "test", "go.mod", "internal"], check=True)
        subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=test", "-c",
                        "user.email=test@example.com", "commit", "-qm", "seed"], check=True)

    def run_gate(self, check, twice=False, smoke_only=False, section=""):
        command = ["bash", "test/gate.sh", "--shards", "1"]
        if smoke_only:
            command.append("--smoke-only")
        result = subprocess.run(command,
                                cwd=self.repo, env=dict(self.env, FAIL_CHECK=check,
                                FAIL_TWICE=str(int(twice)), FAIL_SECTION=section), text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)
        calls = [json.loads(line) for line in (self.control / "calls").read_text().splitlines()]
        return result, calls

    def run_real_section(self, section):
        gate_sandbox.install_runner(self.repo)
        (self.repo / "test/sections/01_stub.sh").write_text(section)
        return subprocess.run(["bash", "test/runner.sh"], cwd=self.repo,
                              env=dict(self.env, ROTA_BIN="/bin/true", CODEX_HOME="",
                                       TMPDIR=str(self.root), ROTA_SMOKE_DIAGNOSTICS=str(self.root / "diagnostics"),
                                       SECTION_LIST="test/sections/01_stub.sh"),
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)

    def test_gate_leaves_no_python_bytecode(self):
        (self.repo / "test/bytecode_probe.py").write_text("loaded = True\n")
        check = self.control / "check.py"
        check.write_text(f"import sys\nsys.path.insert(0, {str(self.repo / 'test')!r})\n"
                         "import bytecode_probe\n" + check.read_text())
        self.env.pop("PYTHONDONTWRITEBYTECODE", None)
        self.env.pop("PYTHONPYCACHEPREFIX", None)
        result, calls = self.run_gate("")
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertTrue(calls, "gate ran no checks")
        self.assertEqual(list(self.repo.rglob("*.pyc")), [])

    def test_section_list_runs_only_those_sections(self):
        # #3992: SECTION_LIST=<sections> bash test/gate.sh is the one-check
        # re-run a train runs: no Go, vet or lint check, one smoke run.
        result = subprocess.run(["bash", "test/gate.sh"], cwd=self.repo,
                                env=dict(self.env, FAIL_CHECK="", SECTION_LIST="test/sections/01_stub.sh"),
                                text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)
        calls = [json.loads(line) for line in (self.control / "calls").read_text().splitlines()]
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertEqual([c["name"] for c in calls], ["smoke-shard1"], calls)
        self.assertEqual(calls[0]["sections"], "test/sections/01_stub.sh")

    def test_section_list_failure_is_not_retried_and_names_the_section(self):
        result = subprocess.run(["bash", "test/gate.sh"], cwd=self.repo,
                                env=dict(self.env, FAIL_CHECK="smoke-shard1", FAIL_TWICE="1",
                                         SECTION_LIST="test/sections/01_stub.sh",
                                         FAIL_SECTION="test/sections/01_stub.sh"),
                                text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)
        calls = [json.loads(line) for line in (self.control / "calls").read_text().splitlines()]
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(len(calls), 1, calls)
        self.assertIn("FAILED-CHECK test/sections/01_stub.sh", result.stdout)

    def test_red_shard_names_its_failed_sections_after_the_retry_line(self):
        result, calls = self.run_gate("smoke-shard1", twice=True, section="test/sections/01_stub.sh")
        self.assertEqual(result.returncode, 1, result.stdout)
        lines = result.stdout.splitlines()
        failed = lines.index("FAIL smoke-shard1 (exit 1)")
        self.assertEqual(lines[failed + 1], "RETRIED-CHECK smoke-shard1")
        self.assertEqual(lines[failed + 2], "FAILED-CHECK test/sections/01_stub.sh")

    def test_real_runner_names_the_failed_section(self):
        result = self.run_real_section('fail "controlled smoke assertion"\n')
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("smoke: failed section: test/sections/01_stub.sh", result.stdout)

    def test_big_go_packages_start_alongside_remaining_packages(self):
        self.env["GO_START_BARRIER"] = "1"
        result, calls = self.run_gate("")
        self.assertEqual(result.returncode, 0, result.stdout)
        go_calls = [c for c in calls if c["name"].startswith("go:")]
        self.assertEqual({c["name"] for c in go_calls}, {
            "go:internal/worker", "go:internal/round", "go:internal/cli", "go:internal/example"})
        self.assertEqual(len(go_calls), 4, calls)
        # stop_checks uses pkill -P on this parent; every Go test process
        # must be its direct child, including the remaining-packages process.
        self.assertEqual(len({c["ppid"] for c in go_calls}), 1, go_calls)
        selected = []
        for call in go_calls:
            args = call["args"]
            self.assertIn("-race", args)
            self.assertEqual(args[args.index("-timeout") + 1], "30m")
            selected.extend(arg for arg in args if arg.startswith(("./", "github.com/")))
        self.assertCountEqual(selected, [
            "./internal/worker", "./internal/round", "./internal/cli",
            "github.com/l4ci/rota/internal/example"])

    def test_dedicated_go_failure_names_package_and_stays_red(self):
        result, calls = self.run_gate("go:internal/worker", twice=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("FAIL go:internal/worker isolated retry", result.stdout)
        self.assertIn("FAIL\tgithub.com/l4ci/rota/internal/worker", result.stdout)
        self.assertEqual(len([c for c in calls if c["name"] == "go:internal/worker"]), 2)

    def test_go_discovery_failure_stays_red(self):
        self.env["GO_LIST_FAIL"] = "1"
        result, calls = self.run_gate("")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("controlled package discovery failure", result.stdout)
        self.assertNotIn("FLAKY", result.stdout)

    def test_real_runner_reports_assertion_summary_after_guards(self):
        result = self.run_real_section('fail "controlled smoke assertion"\n')
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("controlled smoke assertion", result.stdout)
        self.assertIn("Smoke assertions failed.", result.stdout)

    def test_real_runner_infrastructure_has_no_assertion_summary(self):
        for section in (
            'false\n',
            'printf leak > "$REPO/AGENTS.md"\nfail "controlled smoke assertion"\n',
            'gh forbidden >/dev/null 2>&1 || true\nfail "controlled smoke assertion"\n',
        ):
            with self.subTest(section=section):
                (self.repo / "AGENTS.md").unlink(missing_ok=True)
                result = self.run_real_section(section)
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertNotIn("Smoke assertions failed.", result.stdout)

    def test_smoke_infrastructure_markers_stay_red(self):
        for marker in (
            "smoke-shard1 died without a summary line: exit 1",
            "error: checkout changed during smoke: fixture; possible test leak",
            "error: the run changed the worktrees of fixture",
            "error: a section called a real forge or host CLI (poison gh/herdr)",
            "mktemp: failed to create directory: No space left on device (ENOSPC)",
            "error: 151 temp entries left under fixture (limit 150); a section or helper is leaking",
        ):
            with self.subTest(marker=marker):
                for path in self.control.glob("*.count"):
                    path.unlink()
                (self.control / "calls").unlink(missing_ok=True)
                self.env["SMOKE_INFRA"] = marker
                result, calls = self.run_gate("smoke-shard1")
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertEqual(max(c["n"] for c in calls), 1, calls)
                self.assertNotIn("ROTA-FLAKY ", result.stdout)

    def test_shared_infrastructure_marker_stays_red(self):
        markers = self.repo / "internal/flakeledger/infrastructure-markers.txt"
        with markers.open("a") as stream:
            stream.write("zz-shared-only-marker\n")
        # Commit the fixture edit so the clean-tree guard cannot mask a retry.
        subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=test", "-c",
                        "user.email=test@example.com", "commit", "-qam", "add marker"], check=True)
        samples = {"^panic:": "panic: boom", r"\bkilled\b": "worker killed", "signal:": "signal: killed"}
        for marker in markers.read_text().splitlines():
            sample = samples.get(marker) or marker.replace("\\", "")
            for check, variable in (("go:internal/example", "GO_INFRA"),
                                    ("smoke-shard1", "SMOKE_INFRA")):
                with self.subTest(marker=marker, check=check):
                    for path in self.control.glob("*.count"):
                        path.unlink()
                    (self.control / "calls").unlink(missing_ok=True)
                    self.env[variable] = sample
                    result, calls = self.run_gate(check)
                    self.assertEqual(result.returncode, 1, result.stdout)
                    self.assertEqual(max(c["n"] for c in calls), 1, calls)
                    self.assertNotIn("ROTA-FLAKY ", result.stdout)
                    self.env.pop(variable)

    def test_smoke_failure_requires_assertion_and_summary(self):
        for missing in ("SMOKE_NO_ASSERT", "SMOKE_NO_SUMMARY"):
            with self.subTest(missing=missing):
                for path in self.control.glob("*.count"):
                    path.unlink()
                (self.control / "calls").unlink(missing_ok=True)
                self.env.pop("SMOKE_NO_ASSERT", None)
                self.env.pop("SMOKE_NO_SUMMARY", None)
                self.env[missing] = "1"
                result, calls = self.run_gate("smoke-shard1")
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertEqual(max(c["n"] for c in calls), 1, calls)
                self.assertNotIn("ROTA-FLAKY ", result.stdout)

    def test_persistent_go_failure_keeps_human_test_names(self):
        result, calls = self.run_gate("go:internal/example", twice=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        log = (self.root / "logs/gotest.log").read_text()
        self.assertRegex(log, r"(?m)^--- FAIL: TestUnderLoad ")
        self.assertNotIn('"Action":', log)
        self.assertRegex(result.stdout, r"(?m)^\s*--- FAIL: TestUnderLoad ")
        self.assertNotIn("ROTA-FLAKY ", result.stdout)

    def test_smoke_only_ci_failures_are_not_retried(self):
        # Exercise path discovery even when the parent gate exported its paths.
        for key in ("GOMODCACHE", "GOPATH", "GOENV"):
            self.env.pop(key, None)
        result, calls = self.run_gate("smoke-shard1", smoke_only=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual([c["name"] for c in calls], ["smoke-shard1"], calls)
        self.assertNotIn("ROTA-FLAKY ", result.stdout)

    def test_broad_go_failure_is_not_retried(self):
        self.env["GO_FAIL_PACKAGES"] = "4"
        result, calls = self.run_gate("go:internal/example")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("ROTA-FLAKY ", result.stdout)
        self.assertIn("limit 3", result.stdout)

    def test_three_go_packages_can_each_retry_once(self):
        self.env["GO_FAIL_PACKAGES"] = "3"
        result, calls = self.run_gate("go:internal/example")
        self.assertEqual(result.returncode, 0, result.stdout)
        go_calls = [c for c in calls if c["name"] == "go:internal/example"]
        self.assertEqual(len(go_calls), 4, calls)
        self.assertEqual(len({c["args"][-1] for c in go_calls[1:]}), 3, calls)

    def test_round_scratch_attribution_and_user_logs(self):
        owner = dict(round=1, slot="ben", attempt="a", issue="12",
                     branch="ben/12", pr="https://github.com/o/r/pull/12", head="a" * 40)
        self.env["ROTA_SCRATCH_OWNERS"] = json.dumps([owner])
        self.env["TMPDIR"] = str(self.root)
        result, calls = self.run_gate("go:internal/example", twice=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertFalse((self.root / "logs/.rota-scratch.json").exists())
        self.env.pop("ROTA_GATE_LOGS")
        result, calls = self.run_gate("go:internal/example", twice=True)
        self.assertEqual(result.returncode, 1, result.stdout)
        logs = list(self.root.glob("rota-gate-logs-*"))
        self.assertEqual(len(logs), 1)
        record = json.loads((logs[0] / ".rota-scratch.json").read_text())
        self.assertEqual(record["owners"], [owner])
        self.assertEqual(record["path"], str(logs[0]))

    def test_round_scratch_failed_record_leaves_no_marker(self):
        owner = dict(round=1, slot="ben", attempt="a", issue="12",
                     branch="ben/12", pr="https://github.com/o/r/pull/12", head="a" * 40)
        logs = self.root.resolve() / "rota-gate-logs-full"
        logs.mkdir(mode=0o700)
        full_disk = ("import json, runpy, sys\n"
                     "def fail(value, stream):\n"
                     "    stream.write('{')\n"
                     "    raise OSError(28, 'No space left on device')\n"
                     "json.dump = fail\n"
                     "sys.argv = sys.argv[1:]\n"
                     "runpy.run_path(sys.argv[0], run_name='__main__')\n")
        result = subprocess.run(
            [sys.executable, "-c", full_disk, str(self.repo / "test/lib/scratch-owner.py"), str(logs)],
            env=dict(self.env, ROTA_SCRATCH_OWNERS=json.dumps([owner])), text=True,
            stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("scratch attribution", result.stdout)
        self.assertFalse((logs / ".rota-scratch.json").exists())

    def test_round_scratch_warns_on_missing_identity(self):
        self.env.pop("ROTA_GATE_LOGS")
        self.env["TMPDIR"] = str(self.root)
        self.env["ROTA_SCRATCH_OWNERS"] = "[]"
        result = subprocess.run(["bash", "test/gate.sh", "--shards", "1"],
                                cwd=self.repo, env=self.env, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=20)
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertIn("scratch attribution", result.stdout)
        self.assertIn("warning: scratch ownership unavailable", result.stdout)
        self.assertTrue((self.control / "calls").exists())

    def test_green_recovery_removes_automatic_log_directory(self):
        self.env.pop("ROTA_GATE_LOGS")
        self.env["TMPDIR"] = str(self.root)
        result, calls = self.run_gate("smoke-shard1")
        self.assertEqual(result.returncode, 0, result.stdout)
        path = Path(result.stdout.split("logs in ", 1)[1].splitlines()[0])
        self.assertFalse(path.exists(), result.stdout)

    def test_go_timeout_is_not_retried(self):
        self.env["GO_TIMEOUT"] = "1"
        result, calls = self.run_gate("go:internal/example")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("FLAKY", result.stdout)

    def test_go_infrastructure_failure_is_not_retried(self):
        self.env["GO_INFRA"] = "fork/exec compiler: resource temporarily unavailable"
        result, calls = self.run_gate("go:internal/example")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("FLAKY", result.stdout)

    def test_smoke_infrastructure_exit_is_not_retried(self):
        self.env["FAIL_EXIT"] = "2"
        result, calls = self.run_gate("smoke-shard1")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("FLAKY", result.stdout)

    def test_recovery_reports_both_run_outcomes_for_the_ledger(self):
        result, calls = self.run_gate("smoke-shard1")
        self.assertEqual(result.returncode, 0, result.stdout)
        records = [json.loads(line.removeprefix("ROTA-FLAKY "))
                   for line in result.stdout.splitlines() if line.startswith("ROTA-FLAKY ")]
        self.assertEqual(len(records), 1, result.stdout)
        record = records[0]
        self.assertEqual(record["check"], "smoke-shard1")
        self.assertEqual((record["firstExit"], record["retryExit"]), (1, 0))
        self.assertGreater(record.get("retrySeconds", 0), 0, record)
        self.assertIn("FAIL", record["firstOutput"])
        self.assertIn("Smoke assertions failed.", record["firstOutput"])
        self.assertIn("All smoke tests passed.", record["retryOutput"])

    def test_emitter_output_matches_the_shared_golden_record(self):
        # internal/worker/gate_subchecks_test.go parses this same file, so a
        # format change on either side of the Python/Go seam fails a test.
        source = Path(__file__).resolve().parent
        logs = self.root / "golden"
        logs.mkdir()
        (logs / "first").write_text("--- FAIL: TestUnderLoad (0s)\nFAIL\n")
        (logs / "retry").write_text("ok  \texample/pkg\t0.01s\n")
        (logs / "seconds").write_text("0.125\n")
        result = subprocess.run(
            ["python3", str(source / "gate-flake.py"), "go:internal/example",
             str(logs / "first"), str(logs / "retry"), str(logs / "seconds")],
            capture_output=True, text=True, check=True)
        self.assertEqual(result.stdout, (source / "fixtures/rota-flaky.golden").read_text())

    def test_incomplete_smoke_success_is_not_retried(self):
        self.env["OMIT_SUMMARY"] = "1"
        result, calls = self.run_gate("")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("FLAKY", result.stdout)
        failures = [line for line in result.stdout.splitlines() if line.startswith("FAIL smoke-shard1")]
        self.assertEqual(len(failures), 1, result.stdout)

    def test_changed_tree_is_not_retried(self):
        self.env["DIRTY_ON_FAIL"] = "1"
        result, calls = self.run_gate("smoke-shard1")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertEqual(max(c["n"] for c in calls), 1, calls)
        self.assertNotIn("FLAKY", result.stdout)

    def test_persistent_failures_stay_red_after_exactly_two_runs(self):
        for check in ("go:internal/example", "smoke-shard1"):
            with self.subTest(check=check):
                # Each gate invocation owns an independent set of counters.
                for path in self.control.glob("*.count"):
                    path.unlink()
                (self.control / "calls").unlink(missing_ok=True)
                result, calls = self.run_gate(check, twice=True)
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertEqual(max(c["n"] for c in calls if c["name"] == check), 2)
                self.assertNotIn("FLAKY", result.stdout)

    def test_gate_runs_the_validator_only_through_doclint(self):
        # doclint's first check runs the validator; a standalone launch (the
        # stub in setUp records it) would run it a second time (#4736).
        result, calls = self.run_gate("")
        self.assertEqual(result.returncode, 0, result.stdout)
        names = [c["name"] for c in calls]
        self.assertEqual(names.count("doclint"), 1, names)
        self.assertEqual(names.count("validate"), 0, names)

    def test_deterministic_checks_are_never_retried(self):
        for check in ("gofmt", "vet", "doclint", "pytests", "grepgate"):
            with self.subTest(check=check):
                for path in self.control.glob("*.count"):
                    path.unlink()
                (self.control / "calls").unlink(missing_ok=True)
                result, calls = self.run_gate(check)
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertEqual(max(c["n"] for c in calls), 1, calls)
                self.assertNotIn("FLAKY", result.stdout)

    def test_flaky_go_retries_only_the_failed_package_without_cache(self):
        result, calls = self.run_gate("go:internal/example")
        self.assertEqual(result.returncode, 0, result.stdout)
        retries = [c for c in calls if c["n"] > 1]
        self.assertEqual(len(retries), 1, calls)
        self.assertEqual(retries[0]["args"][-1], "github.com/l4ci/rota/internal/example")
        self.assertIn("-count=1", retries[0]["args"])
        self.assertIn("FLAKY go:internal/example", result.stdout)
        records = [json.loads(line.removeprefix("ROTA-FLAKY "))
                   for line in result.stdout.splitlines() if line.startswith("ROTA-FLAKY ")]
        self.assertEqual(len(records), 1, result.stdout)
        self.assertEqual(records[0]["check"], "go:internal/example")
        self.assertIn("TestUnderLoad", records[0]["firstOutput"])
        self.assertIn("ok github.com/l4ci/rota/internal/example", records[0]["retryOutput"])

    def test_partition_deals_every_section_once_heaviest_first(self):
        for name, weight in (("01_a.sh", 1), ("02_b.sh", 9), ("03_c.sh", 1)):
            (self.repo / "test/sections" / name).touch()
        (self.repo / "test/shard-weights.txt").write_text("# weights\n02_b.sh 9\n")
        logs = self.root / "parts"
        logs.mkdir()
        out = subprocess.run(["python3", str(self.repo / "test/gate-partition.py"),
                              str(self.repo), "2", "0", str(logs)],
                             capture_output=True, text=True, check=True)
        self.assertEqual(out.stdout.strip(), "2")
        shards = [(logs / f"shard{i}.list").read_text().split() for i in (1, 2)]
        self.assertEqual(sorted(sum(shards, [])), sorted(
            f"test/sections/{n}" for n in ("01_a.sh", "01_stub.sh", "02_b.sh", "03_c.sh")))
        self.assertEqual(shards[0], ["test/sections/02_b.sh"])

    def test_flaky_smoke_retries_once_after_all_initial_checks(self):
        result, calls = self.run_gate("smoke-shard1")
        self.assertEqual(result.returncode, 0, result.stdout)
        counts = {c["name"]: c["n"] for c in calls}
        self.assertEqual(counts["smoke-shard1"], 2, calls)
        self.assertTrue(all(n == 1 for name, n in counts.items() if name != "smoke-shard1"), calls)
        self.assertIn("FLAKY", result.stdout)
        self.assertTrue(all(c["cwd"] == str(self.repo) for c in calls))


class RealGateInputsTest(unittest.TestCase):
    """Files the gate reads as they are in this checkout (#4476)."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.tmp = Path(scratch.name)

    def test_real_shard_weights_partition(self):
        result = subprocess.run(["python3", str(gate_sandbox.SOURCE / "test/gate-partition.py"),
                                 str(gate_sandbox.SOURCE), "4", "0", str(self.tmp)],
                                capture_output=True, text=True)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_smoke_wrapper_hands_over_to_the_runner(self):
        shutil.copy(gate_sandbox.SOURCE / "test/smoke.sh", self.tmp / "smoke.sh")
        (self.tmp / "runner.sh").write_text('echo "runner $*"\nexit 7\n')
        result = subprocess.run(["bash", str(self.tmp / "smoke.sh"), "a", "b"],
                                capture_output=True, text=True)
        self.assertEqual((result.returncode, result.stdout), (7, "runner a b\n"), result.stderr)


if __name__ == "__main__":
    unittest.main()
