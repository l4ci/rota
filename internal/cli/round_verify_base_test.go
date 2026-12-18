package cli

import (
	"context"
	"encoding/json"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRoundVerifyBaseGreen(t *testing.T) {
	root := workerProject(t, `{"test":{"full":["true"]}}`)
	code, out, stderr := rotaIn(t, root, "round", "verify-base", "--base", "main")
	if code != 0 || !strings.Contains(out, "BASE-CHECK green") {
		t.Fatalf("green base check: exit=%d stdout=%s stderr=%s", code, out, stderr)
	}
}

func TestRoundVerifyBaseOutcomes(t *testing.T) {
	for _, verdict := range []string{"green", "reused", "red", "skipped"} {
		t.Run(verdict, func(t *testing.T) {
			cfg := `{"test":{"full":["base-command"],"baseEvery":5}}`
			if verdict == "skipped" {
				cfg = `{"test":{"full":["base-command"],"fullWhere":"ci"}}`
			}
			root := workerProject(t, cfg)
			sha := gittest.Run(t, root, "rev-parse", "main")
			tree := gittest.Run(t, root, "rev-parse", "main^{tree}")
			if verdict == "reused" {
				if err := worker.RecordVerifiedBase(context.Background(), git.Exec, root, worker.VerifiedBase{Base: "main", Commit: sha, Tree: tree, By: "train", At: time.Now().UTC().Format(time.RFC3339), Commands: []string{"base-command"}}); err != nil {
					t.Fatal(err)
				}
			}
			freeze := seedFreeze(t, root, "main")
			calls := 0
			deps := testDeps()
			deps.WorkerEnv = func() worker.Env {
				return worker.Env{Shell: func(ctx context.Context, dir, cmd string) (string, int) {
					calls++
					if dir == root || (calls <= 2 && gittest.Run(t, dir, "rev-parse", "HEAD") != sha) || cmd != "base-command" {
						t.Fatalf("check must run configured full on base scratch tree: dir=%s cmd=%s", dir, cmd)
					}
					if verdict == "red" {
						return "failed", 1
					}
					return "ok", 0
				}}
			}
			code, out, stderr := rotaInWith(t, deps, root, "--json", "round", "verify-base", "--base", "main")
			wantCode := 0
			if verdict == "red" {
				wantCode = 1
			}
			if code != wantCode {
				t.Fatalf("exit=%d want=%d stdout=%s stderr=%s", code, wantCode, out, stderr)
			}
			d := data(t, out)
			if d["verdict"] != verdict || d["base"] != "main" || d["commit"] != sha || d["count"] != float64(0) || d["due"] != false {
				t.Fatalf("data=%v", d)
			}
			wantCalls := 1
			if verdict == "reused" || verdict == "skipped" {
				wantCalls = 0
			}
			if verdict == "red" {
				if calls < 2 {
					t.Fatalf("red needs full and diagnostic reruns: %d", calls)
				}
			} else if calls != wantCalls {
				t.Fatalf("shell calls=%d want=%d", calls, wantCalls)
			}
			if verdict == "red" {
				var envelope struct{ Error struct{ Hint string } }
				if err := json.Unmarshal([]byte(out), &envelope); err != nil {
					t.Fatal(err)
				}
				for _, hint := range []string{"repair", "rota round verify-base", "rota round freeze --clear --reason <text>"} {
					if !strings.Contains(envelope.Error.Hint, hint) || !strings.Contains(stderr, hint) {
						t.Fatalf("red recovery hint missing %q in JSON/text: %s %s", hint, out, stderr)
					}
				}
			}
			t.Logf("%s command count=%d", verdict, calls)
			rows, err := ledger.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			if verdict == "green" {
				rec, match, _, err := worker.MatchVerifiedBase(context.Background(), git.Exec, root, "main", []string{"base-command"})
				if err != nil || !match || rec.By != "verify-base" || rec.Commit != sha {
					t.Fatalf("record=%+v match=%v err=%v", rec, match, err)
				}
				if len(rows) != 1 || rows[0].Kind != ledger.KindBaseCheck || rows[0].Verdict() != "green" || rows[0].GateSHA() != sha {
					t.Fatalf("rows=%+v", rows)
				}
				f, err := landfreeze.Read(freeze)
				if err != nil || f.Active || f.ClearedSHA != sha {
					t.Fatalf("freeze=%+v err=%v", f, err)
				}
			} else {
				if verdict == "reused" {
					if d["changed"] != true {
						t.Fatalf("reused check cleared freeze but did not report changed: %v", d)
					}
					f, err := landfreeze.Read(freeze)
					if err != nil || f.Active || f.ClearedSHA != sha {
						t.Fatalf("reused check left freeze: %+v %v", f, err)
					}
				}
				wantRows := 0
				if verdict == "red" {
					wantRows = 2
				}
				if len(rows) != wantRows {
					t.Fatalf("unexpected rows=%+v", rows)
				}
				if verdict == "red" {
					if _, match, _, _ := worker.MatchVerifiedBase(context.Background(), git.Exec, root, "main", []string{"base-command"}); match {
						t.Fatal("red check wrote verification")
					}
				}
			}
		})
	}
}

func TestRoundVerifyBaseReusedText(t *testing.T) {
	root := workerProject(t, `{"test":{"full":["true"]}}`)
	if code, out, errOut := rotaIn(t, root, "round", "verify-base", "--base", "main"); code != 0 {
		t.Fatalf("seed %d %s %s", code, out, errOut)
	}
	sha := gittest.Run(t, root, "rev-parse", "main")
	code, out, errOut := rotaIn(t, root, "round", "verify-base", "--base", "main")
	if code != 0 || !strings.Contains(out, "BASE-VERIFIED main — already verified at "+sha[:7]+" by verify-base") {
		t.Fatalf("reused text: %d %s %s", code, out, errOut)
	}
}

func TestRoundVerifyBaseRemoteOnlyBase(t *testing.T) {
	root := workerProject(t, `{"test":{"full":["base-command"]}}`)
	remote := filepath.Join(t.TempDir(), "remote.git")
	gittest.Run(t, root, "clone", "--bare", root, remote)
	gittest.Run(t, root, "remote", "add", "origin", remote)
	gittest.Run(t, root, "checkout", "-qb", "integration/round")
	write(t, filepath.Join(root, "base-only.txt"), "base tree")
	gittest.Run(t, root, "add", "base-only.txt")
	gittest.Run(t, root, "commit", "-qm", "remote base")
	sha := gittest.Run(t, root, "rev-parse", "HEAD")
	gittest.Run(t, root, "push", "-q", "origin", "integration/round")
	gittest.Run(t, root, "checkout", "-q", "main")
	// The integration base exists only on the remote. No local branch may be required.
	gittest.Run(t, root, "update-ref", "-d", "refs/heads/integration/round")
	calls := 0
	deps := testDeps()
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{Shell: func(ctx context.Context, dir, cmd string) (string, int) {
			calls++
			if dir == root || gittest.Run(t, dir, "rev-parse", "HEAD") != sha {
				t.Fatalf("verified wrong base tree: %s", dir)
			}
			return "ok", 0
		}}
	}
	for _, want := range []string{"green", "reused"} {
		code, out, stderr := rotaInWith(t, deps, root, "--json", "round", "verify-base", "--base", "integration/round")
		if code != 0 || data(t, out)["verdict"] != want || data(t, out)["commit"] != sha {
			t.Fatalf("remote-only %s: %d %s %s", want, code, out, stderr)
		}
	}
	if calls != 1 {
		t.Fatalf("green then reused shell calls=%d, want 1", calls)
	}
}

func TestRoundVerifyBaseSetting(t *testing.T) {
	root := workerProject(t, `{}`)
	for _, v := range []string{"5", "0"} {
		if code, out, stderr := rotaIn(t, root, "config", "set", "test.baseEvery", v); code != 0 {
			t.Fatalf("set %s: %d %s %s", v, code, out, stderr)
		}
	}
	for _, v := range []string{"-1", "1.5"} {
		if code, out, stderr := rotaIn(t, root, "config", "set", "test.baseEvery", v); code != 2 {
			t.Fatalf("invalid %s: %d %s %s", v, code, out, stderr)
		}
	}
}

func TestRoundVerifyBaseFlakeText(t *testing.T) {
	root := workerProject(t, `{"test":{"full":["base-command"]}}`)
	sha := gittest.Run(t, root, "rev-parse", "main")
	deps := testDeps()
	calls := 0
	deps.WorkerEnv = func() worker.Env {
		return worker.Env{Shell: func(context.Context, string, string) (string, int) {
			calls++
			if calls == 1 {
				return "--- FAIL: TestFlaky (0.00s)\nFAIL\n", 1
			}
			return "recovered", 0
		}}
	}
	code, out, stderr := rotaInWith(t, deps, root, "round", "verify-base", "--base", "main")
	if code != 0 || !strings.Contains(out, "BASE-CHECK flake — base-command passed on rerun at "+sha[:7]) || calls != 2 {
		t.Fatalf("flake output: exit=%d calls=%d stdout=%s stderr=%s", code, calls, out, stderr)
	}
}

func TestRoundVerifyBaseDueCLI(t *testing.T) {
	for _, verb := range []string{"gate", "train"} {
		t.Run(verb, func(t *testing.T) {
			root := workerProject(t, `{"forge":{"provider":"local"},"ship":{"review":"none"},"test":{"full":["base-full"],"small":["member-small"],"baseEvery":1},"change":{"smallBelow":100,"smallPaths":["*.go"]}}`)
			if code, out, stderr := rotaIn(t, root, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
				t.Fatalf("pool %d %s %s", code, out, stderr)
			}
			wt := filepath.Join(root, ".worktrees", "w1")
			write(t, filepath.Join(wt, "x.go"), "package x")
			gittest.Run(t, wt, "add", "x.go")
			gittest.Run(t, wt, "commit", "-qm", "small")
			if err := ledger.Append(root, ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "")}); err != nil {
				t.Fatal(err)
			}
			before := gittest.Run(t, root, "rev-parse", "main")
			deps := testDeps()
			deps.WorkerEnv = func() worker.Env {
				return worker.Env{Shell: func(_ context.Context, _, cmd string) (string, int) {
					if cmd == "base-full" {
						return "persistent red", 1
					}
					return "ok", 0
				}}
			}
			code, out, stderr := rotaInWith(t, deps, root, "--json", "worker", verb, "w1", "--base", "main", "--no-assign-check")
			if code != 4 || data(t, out)["blockedBy"] != "base-due" || data(t, out)["changed"] != false || gittest.Run(t, root, "rev-parse", "main") != before {
				t.Fatalf("red due CLI %s: %d %s %s", verb, code, out, stderr)
			}
			var envelope struct{ Error struct{ Hint string } }
			if err := json.Unmarshal([]byte(out), &envelope); err != nil {
				t.Fatal(err)
			}
			for _, hint := range []string{"repair", "rota round verify-base", "rota round freeze --clear --reason <text>"} {
				if !strings.Contains(envelope.Error.Hint, hint) || !strings.Contains(stderr, hint) {
					t.Fatalf("due recovery hint missing %q in JSON/text: %s %s", hint, out, stderr)
				}
			}

		})
	}
}

func TestRoundVerifyBaseEmptySkips(t *testing.T) {
	root := workerProject(t, `{"test":{"baseEvery":5}}`)
	code, out, stderr := rotaIn(t, root, "round", "verify-base", "--base", "main")
	if code != 0 || !strings.Contains(out, "BASE-CHECK skipped — test.full empty") {
		t.Fatalf("empty full should skip truthfully: %d %s %s", code, out, stderr)
	}
}
