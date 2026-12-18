package worker

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/flakeledger"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/ledger"
)

const baseBrokenOutput = "--- FAIL: TestBroken (0.00s)\nFAIL\texample.com/p\t0.001s\nFAIL\n"

func bisectBaseFixture(t *testing.T, anchored bool) (string, Env, []string) {
	t.Helper()
	root := gittest.NewRepo(t, "main")
	if err := os.MkdirAll(filepath.Join(root, ".git", "rota"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"test":{"full":["full-check"]}}`), 0644); err != nil {
		t.Fatal(err)
	}
	if anchored {
		rec := VerifiedBase{Base: "main", Commit: gittest.Run(t, root, "rev-parse", "HEAD"), Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"full-check"}}
		if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
			t.Fatal(err)
		}
	}
	var commits []string
	for i := 1; i <= 5; i++ {
		branch := fmt.Sprintf("p%d", i)
		gittest.Run(t, root, "checkout", "-qb", branch)
		if err := os.WriteFile(filepath.Join(root, "version"), []byte(strconv.Itoa(i)), 0644); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, root, "add", "version")
		gittest.Run(t, root, "commit", "-qm", "side change")
		gittest.Run(t, root, "checkout", "-q", "main")
		gittest.Run(t, root, "merge", "--no-ff", "-qm", fmt.Sprintf("Merge pull request #%d from topic", 100+i), branch)
		sha := gittest.Run(t, root, "rev-parse", "HEAD")
		commits = append(commits, sha)
		if err := ledger.Append(root, ledger.Entry{TS: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC), Kind: ledger.KindGate, Detail: ledger.GateDetailAt("pass", "small", nil, "", sha)}); err != nil {
			t.Fatal(err)
		}
	}
	e := Env{Config: diskConfig, Git: git.Exec}.WithDefaults()
	e.Shell = func(_ context.Context, dir, command string) (string, int) {
		raw, _ := os.ReadFile(filepath.Join(dir, "version"))
		n, _ := strconv.Atoi(string(raw))
		if n >= 3 {
			return baseBrokenOutput, 1
		}
		return "ok", 0
	}
	return root, e, commits
}

func TestBisectBaseFindsCulprit(t *testing.T) {
	for _, anchored := range []bool{true, false} {
		t.Run(fmt.Sprint(anchored), func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, anchored)
			res, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
			if err != nil || res.Verdict != "red" || res.Culprit != "#103" {
				t.Fatalf("persistent red should identify exactly #103: result=%+v err=%v", res, err)
			}
			frozen, err := landfreeze.Load(bg, git.Exec, root)
			if err != nil || !frozen.Active || len(frozen.PRs) != 1 || frozen.PRs[0] != "#103" || frozen.RepairPR != "" {
				t.Fatalf("culprit belongs in freeze PRs: %+v %v", frozen, err)
			}
			rows, err := ledger.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			escapes, reds := 0, 0
			for _, r := range rows {
				if r.Kind == ledger.KindEscape {
					escapes++
					if r.PR != "#103" || r.GateSHA() != commits[2] {
						t.Fatalf("wrong escape: %+v", r)
					}
				}
				if r.Kind == ledger.KindBaseCheck && r.Verdict() == "red" {
					reds++
					if r.GateSHA() != commits[4] {
						t.Fatalf("wrong checked base: %+v", r)
					}
				}
			}
			if escapes != 1 || reds != 1 {
				t.Fatalf("rows contain escapes=%d red checks=%d, want 1 each", escapes, reds)
			}
		})
	}
}

func TestBisectBaseTipFlake(t *testing.T) {
	for _, named := range []bool{true, false} {
		t.Run(fmt.Sprint(named), func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, true)
			if named {
				if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"test":{"full":["full-check","passing-check"],"rerunTests":{"go":"narrow {packages} -run {tests}"}}}`), 0644); err != nil {
					t.Fatal(err)
				}
			}
			var calls []string
			e.Shell = func(_ context.Context, dir, command string) (string, int) {
				calls = append(calls, command)
				if command == "passing-check" {
					return "passing", 0
				}
				if len(calls) == 1 {
					if named {
						return baseBrokenOutput, 1
					}
					return "generic command failed", 1
				}
				return "recovered", 0
			}
			r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
			if err != nil || r.Verdict != "flake" || r.Culprit != "" {
				t.Fatalf("flake result=%+v err=%v", r, err)
			}
			if named && !slices.Equal(calls, []string{"full-check", "passing-check", "narrow 'example.com/p' -run '^(TestBroken)$'"}) {
				t.Fatalf("retry should narrow only failed command: %q", calls)
			}
			if !named && !slices.Equal(calls, []string{"full-check", "full-check"}) {
				t.Fatalf("generic retry should use original command: %q", calls)
			}
			f, err := landfreeze.Load(bg, git.Exec, root)
			if err != nil || f != nil && f.Active {
				t.Fatalf("flake froze base: %+v %v", f, err)
			}
			flakes, err := flakeledger.Load(root)
			if named {
				if err != nil || len(flakes) != 1 || !slices.Equal(flakes[0].Tests, []string{"TestBroken"}) || flakes[0].RetryScope != "narrow" || !strings.Contains(flakes[0].Retry.Output, "recovered") {
					t.Fatalf("flake ledger=%+v %v", flakes, err)
				}
			} else if !os.IsNotExist(err) || len(flakes) != 0 {
				t.Fatalf("unnamed flake should not write incomplete observation: %+v %v", flakes, err)
			}
			rows, err := ledger.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			a, err := e.baseAnchor(bg, root, "main", rows)
			if err != nil || a.SHA != commits[4] || smallSince(rows, a) != 0 {
				t.Fatalf("flake anchor=%+v count=%d err=%v", a, smallSince(rows, a), err)
			}
			for _, row := range rows {
				if row.Kind == ledger.KindEscape {
					t.Fatal("flake recorded escape")
				}
			}
		})
	}
}

func TestBisectBaseCancellation(t *testing.T) {
	for _, cancelAt := range []int{1, 3} {
		t.Run(strconv.Itoa(cancelAt), func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, true)
			beforeTrees := gittest.Run(t, root, "worktree", "list", "--porcelain")
			beforeRows, err := ledger.Load(root)
			if err != nil {
				t.Fatal(err)
			}
			before, err := e.baseAnchor(bg, root, "main", beforeRows)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(bg)
			defer cancel()
			original := e.Shell
			calls := 0
			e.Shell = func(ctx context.Context, dir, command string) (string, int) {
				calls++
				if calls == cancelAt {
					cancel()
					return "cancelled", 127
				}
				return original(ctx, dir, command)
			}
			r, err := e.BaseCheck(ctx, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
			if !errors.Is(err, context.Canceled) || r.Culprit != "" || r.Verdict != "" {
				t.Fatalf("cancel blamed base: %+v %v", r, err)
			}
			rows, err := ledger.Load(root)
			if err != nil || len(rows) != 5 {
				t.Fatalf("cancel wrote rows: %+v %v", rows, err)
			}
			after, err := e.baseAnchor(bg, root, "main", rows)
			if err != nil || after.SHA != before.SHA || after.start != before.start {
				t.Fatalf("cancel moved anchor: before=%+v after=%+v err=%v", before, after, err)
			}
			frozen, err := landfreeze.Load(bg, git.Exec, root)
			if err != nil || frozen != nil {
				t.Fatalf("cancel froze base: %+v %v", frozen, err)
			}
			if afterTrees := gittest.Run(t, root, "worktree", "list", "--porcelain"); afterTrees != beforeTrees {
				t.Fatalf("cancel left scratch tree: %s", afterTrees)
			}
		})
	}
}

func TestBisectBaseSubjectAndRecovery(t *testing.T) {
	for _, subject := range []string{"Fix broken invariant (#303)", "hand push repair"} {
		t.Run(subject, func(t *testing.T) {
			root, e, commits := bisectBaseFixture(t, true)
			// A red introduced at a new commit is attributable with either subject form.
			gittest.Run(t, root, "commit", "--allow-empty", "-qm", subject)
			tip := gittest.Run(t, root, "rev-parse", "HEAD")
			e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
				if gittest.Run(t, dir, "rev-parse", "HEAD") == tip {
					return "red", 1
				}
				return "ok", 0
			}
			r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: tip})
			want := "#303"
			if subject == "hand push repair" {
				want = tip[:7]
			}
			if err != nil || r.Culprit != want {
				t.Fatalf("subject culprit=%+v want=%s err=%v", r, want, err)
			}
			frozen, err := e.Freeze(bg, root, FreezeOpts{})
			if err != nil || !frozen.Active || frozen.SHA != tip {
				t.Fatalf("frozen=%+v %v", frozen, err)
			}
			decision := landfreeze.Decide(bg, git.Exec, root, landfreeze.Subject{Base: "main", PR: "#999"})
			if decision.Admit {
				t.Fatal("unrelated landing admitted while frozen")
			}
			if _, err := e.Freeze(bg, root, FreezeOpts{Clear: true, Reason: "temporary override"}); err != nil {
				t.Fatal(err)
			}
			forced, err := e.VerifyBase(bg, root, BaseCheckOpts{Base: "main"})
			if err != nil || forced.Verdict != "red" {
				t.Fatalf("on-demand check must ignore manual-clear override: %+v %v", forced, err)
			}
			e.Shell = func(context.Context, string, string) (string, int) { return "repaired", 0 }
			recovered, err := e.VerifyBase(bg, root, BaseCheckOpts{Base: "main"})
			if err != nil || recovered.Verdict != "green" {
				t.Fatalf("green recovery=%+v %v; commits=%v", recovered, err, commits)
			}
			frozen, err = e.Freeze(bg, root, FreezeOpts{})
			if err != nil || frozen.Active {
				t.Fatalf("green verify-base did not clear: %+v %v", frozen, err)
			}
		})
	}
}

func TestBaseCheckExcludedSuccessKeepsCleanRecordAndFreeze(t *testing.T) {
	w := gateLedgerWorld(t, "full-check")
	w.setLedger(ledgerEntry("TestFlaky", futureDay))
	seedSmallLandings(t, w.dir, 5)
	p := filepath.Join(w.dir, ".git", "rota", "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	sha := gittest.Run(t, w.dir, "rev-parse", "main")
	if err := os.WriteFile(p, []byte(`{"active":true,"base":"main","sha":"`+sha+`","prs":["#99"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	e := w.env(false)
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		return "--- FAIL: TestFlaky (0.00s)\nFAIL\n", 1
	}
	r, err := e.BaseCheck(bg, w.dir, BaseCheckOpts{Base: "main", BaseSHA: sha})
	if err != nil || r.Verdict != "green" || !r.Excluded || !r.Changed || r.Culprit != "" || calls != 1 || !strings.Contains(r.Line(), "cadence anchored") {
		t.Fatalf("excluded result invented failure/evidence: %+v calls=%d %v", r, calls, err)
	}
	rows, err := ledger.Load(w.dir)
	if err != nil || len(rows) != 6 {
		t.Fatalf("excluded cadence row missing: %+v %v", rows, err)
	}
	frozen, err := landfreeze.Load(bg, git.Exec, w.dir)
	if err != nil || !frozen.Active {
		t.Fatalf("excluded cleared freeze: %+v %v", frozen, err)
	}
	if _, match, _, err := MatchVerifiedBase(bg, git.Exec, w.dir, "main", []string{"full-check"}); err != nil || match {
		t.Fatalf("excluded recorded clean anchor: match=%v %v", match, err)
	}
}

func TestBisectBaseNarrowPersistentRed(t *testing.T) {
	root, e, commits := bisectBaseFixture(t, true)
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"test":{"full":["full-check"],"rerunTests":{"go":"narrow {packages} -run {tests}"}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	original := e.Shell
	var calls []string
	e.Shell = func(ctx context.Context, dir, cmd string) (string, int) {
		calls = append(calls, cmd)
		return original(ctx, dir, cmd)
	}
	r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	if err != nil || r.Culprit != "#103" || len(calls) < 3 || calls[0] != "full-check" {
		t.Fatalf("narrow diagnosis=%+v calls=%q err=%v", r, calls, err)
	}
	for _, cmd := range calls[1:] {
		if cmd != "narrow 'example.com/p' -run '^(TestBroken)$'" {
			t.Fatalf("bisect did not reuse narrow selection: %q", calls)
		}
	}
}

func TestBisectBaseRetriesEachFailedCommand(t *testing.T) {
	root, e, commits := bisectBaseFixture(t, true)
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"test":{"full":["go-full","generic-full","passing"],"rerunTests":{"go":"narrow {packages} -run {tests}"}}}`), 0644); err != nil {
		t.Fatal(err)
	}
	var calls []string
	generic := 0
	e.Shell = func(_ context.Context, _, cmd string) (string, int) {
		calls = append(calls, cmd)
		switch cmd {
		case "go-full":
			return baseBrokenOutput, 1
		case "generic-full":
			generic++
			if generic == 1 {
				return "generic failure", 1
			}
		}
		return "passed", 0
	}
	r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	want := []string{"go-full", "generic-full", "passing", "narrow 'example.com/p' -run '^(TestBroken)$'", "generic-full"}
	if err != nil || r.Verdict != "flake" || !slices.Equal(calls, want) {
		t.Fatalf("per-command diagnosis=%+v calls=%q err=%v", r, calls, err)
	}
}

func TestPRFromSubject(t *testing.T) {
	for _, tc := range []struct{ subject, want string }{{"Merge pull request #42 from branch", "#42"}, {"Fix test (#302)", "#302"}, {"hand push", ""}, {"Merge pull request #0 from branch", ""}, {"Fix #22 in prose", ""}} {
		if got := prFromSubject(tc.subject); got != tc.want {
			t.Errorf("%q: got %q want %q", tc.subject, got, tc.want)
		}
	}
}

func TestBisectBaseMixedExclusionsAnchorCadence(t *testing.T) {
	w := gateLedgerWorld(t, "unused")
	w.setConfig(`{"test":{"full":["known","new"]}}`)
	w.setLedger(ledgerEntry("TestKnown", futureDay))
	seedSmallLandings(t, w.dir, 5)
	e := w.env(false)
	newRuns := 0
	e.Shell = func(_ context.Context, _, command string) (string, int) {
		if command == "known" {
			return "--- FAIL: TestKnown (0.00s)\nFAIL\n", 1
		}
		newRuns++
		if newRuns == 1 {
			return "--- FAIL: TestNew (0.00s)\nFAIL\n", 1
		}
		return "recovered new failure", 0
	}
	sha := gittest.Run(t, w.dir, "rev-parse", "main")
	r, err := e.BaseCheck(bg, w.dir, BaseCheckOpts{Base: "main", BaseSHA: sha})
	if err != nil || r.Verdict != "flake" || !r.Excluded || r.Culprit != "" || !strings.Contains(r.Line(), "BASE-CHECK flake") || !strings.Contains(r.Line(), "cadence anchored") {
		t.Fatalf("mixed result=%+v %v", r, err)
	}
	rows, err := ledger.Load(w.dir)
	if err != nil || len(rows) != 6 {
		t.Fatalf("mixed exclusions cadence row missing: %+v %v", rows, err)
	}
	flakes, err := flakeledger.Load(w.dir)
	if err != nil || len(flakes) != 1 || !slices.Equal(flakes[0].Tests, []string{"TestNew"}) {
		t.Fatalf("mixed case must record measured new-test flake only: %+v %v", flakes, err)
	}
}

func TestBisectBaseEmptyRangeDoesNotInventCulprit(t *testing.T) {
	root, e, commits := bisectBaseFixture(t, true)
	// Different commands invalidate reuse, but no commit follows this anchor.
	rec := VerifiedBase{Base: "main", Commit: commits[4], Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"older-command"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	if err == nil || !strings.Contains(err.Error(), "culprit undetermined") || r.Culprit != "" {
		t.Fatalf("empty range must not charge observed-bad tip: result=%+v err=%v", r, err)
	}
	rows, loadErr := ledger.Load(root)
	if loadErr != nil || len(rows) != 5 {
		t.Fatalf("empty range wrote diagnosis: %+v %v", rows, loadErr)
	}
	frozen, loadErr := landfreeze.Load(bg, git.Exec, root)
	if loadErr != nil || frozen != nil {
		t.Fatalf("empty range froze base: %+v %v", frozen, loadErr)
	}
}

func TestBisectBaseEmptyRangeAllowsFlake(t *testing.T) {
	root, e, commits := bisectBaseFixture(t, true)
	rec := VerifiedBase{Base: "main", Commit: commits[4], Tree: gittest.Run(t, root, "rev-parse", "HEAD^{tree}"), By: VerifiedByGate, At: "2026-01-01T00:00:00Z", Commands: []string{"older-command"}}
	if err := RecordVerifiedBase(bg, git.Exec, root, rec); err != nil {
		t.Fatal(err)
	}
	calls := 0
	e.Shell = func(context.Context, string, string) (string, int) {
		calls++
		if calls == 1 {
			return baseBrokenOutput, 1
		}
		return "recovered", 0
	}
	r, err := e.BaseCheck(bg, root, BaseCheckOpts{Base: "main", BaseSHA: commits[4]})
	if err != nil || r.Verdict != "flake" || r.Culprit != "" || calls != 2 {
		t.Fatalf("empty range should still detect tip flake: result=%+v calls=%d err=%v", r, calls, err)
	}
}
