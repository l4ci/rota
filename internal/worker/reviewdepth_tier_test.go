package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/reviewpolicy"
	"github.com/l4ci/rota/internal/tracker"
)

// tierRepo is a repo whose branch feat changes only the given files.
func tierRepo(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	gittest.Init(t, dir, "main")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
	gittest.Run(t, dir, "checkout", "-q", "-b", "feat")
	for _, f := range files {
		p := filepath.Join(dir, f)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		body := []byte("x\n")
		if strings.HasSuffix(f, ".bin") {
			body = []byte{0, 1, 2, 0} // numstat shows a binary file as dashes
		}
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
		gittest.Run(t, dir, "add", f)
	}
	gittest.Run(t, dir, "commit", "-q", "-m", "change")
	return dir
}

// AC-6, AC-7: the change tier sets the review depth. A docs-only diff is none
// and never lifted by scope drift; small caps at light; a label, a Door line
// or a risky path keeps the policy's depth.
func TestResolveReviewDepthTier(t *testing.T) {
	docs := change.Policy{DocsPaths: testDocsPaths}
	full, _ := config.ParseReviewPolicy("full")
	light, _ := config.ParseReviewPolicy("light")
	labelled, _ := config.ParseReviewPolicy(nil)
	labelled.Labels = map[string]config.ReviewDepth{"risk:high": config.DepthFull, "review:light": config.DepthLight}
	withPaths, _ := config.ParseReviewPolicy(nil)
	withPaths.Paths = map[string]config.ReviewDepth{"docs/sec/**": config.DepthFull}
	drift := fakeIssueGet{is: tracker.Issue{Body: "## Files\n\n- other.go\n"}}
	cases := []struct {
		name   string
		files  []string
		policy config.ReviewPolicy
		change change.Policy
		pr     string
		labels []string
		depth  config.ReviewDepth
		signal string
		why    string
	}{
		{"docs under full and drift", []string{"README.md", "docs/a.md"}, full, docs, "", nil, config.DepthNone, reviewpolicy.SignalTier, "docs-only change (tier docs)"},
		{"docs with a one-way door", []string{"README.md"}, light, docs, "Door: one-way.", nil, config.DepthFull, reviewpolicy.SignalDoor, "Door: one-way"},
		{"docs with a risky path", []string{"docs/a.md"}, full, change.Policy{DocsPaths: testDocsPaths, RiskyPaths: []string{"docs/**"}}, "", nil, config.DepthFull, reviewpolicy.SignalDefault, "default depth"},
		{"docs with a full label", []string{"README.md"}, labelled, docs, "", []string{"risk:high"}, config.DepthFull, reviewpolicy.SignalLabel, "risk:high"},
		{"docs with a light label", []string{"README.md"}, labelled, docs, "", []string{"review:light"}, config.DepthLight, reviewpolicy.SignalLabel, "review:light"},
		{"small with drift", []string{"x.go"}, full, change.Policy{DocsPaths: testDocsPaths, SmallBelow: 100, SmallPaths: []string{"**"}}, "", nil, config.DepthLight, reviewpolicy.SignalTier, "small change (tier small)"},
		{"docs under light, default policy", []string{"docs/a.md"}, light, docs, "", nil, config.DepthNone, reviewpolicy.SignalTier, "tier docs"},
		{"docs with a paths rule", []string{"docs/sec/a.md"}, withPaths, docs, "", nil, config.DepthFull, reviewpolicy.SignalPath, "docs/sec/**"},
		{"small with a binary file", []string{"x.go", "lib.bin"}, full, change.Policy{DocsPaths: testDocsPaths, SmallBelow: 100, SmallPaths: []string{"**"}}, "", nil, config.DepthFull, reviewpolicy.SignalDefault, "default depth"},
		{"risky path under light", []string{"internal/x.go"}, light, change.Policy{DocsPaths: testDocsPaths, RiskyPaths: []string{"internal/**"}}, "", nil, config.DepthFull, reviewpolicy.SignalRisky, "change.riskyPaths"},
		{"risky path with no other tier config", []string{"internal/x.go"}, light, change.Policy{RiskyPaths: []string{"internal/**"}}, "", nil, config.DepthFull, reviewpolicy.SignalRisky, "change.riskyPaths"},
		{"tiers off", []string{"README.md"}, light, change.Policy{}, "", nil, config.DepthFull, reviewpolicy.SignalScopeDrift, "README.md"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := tierRepo(t, c.files...)
			src := ReviewSources{Policy: c.policy, Change: c.change, Git: git.Exec, Dir: dir, Span: "main...feat",
				Labels: c.labels, Issue: tracker.NumKey(5), Issues: drift}
			if c.pr != "" {
				src.PRBody = func() (string, error) { return c.pr, nil }
			}
			got, err := ResolveReviewDepth(context.Background(), src)
			if err != nil {
				t.Fatal(err)
			}
			if got.Depth != c.depth || got.Signal != c.signal || !strings.Contains(got.Why, c.why) {
				t.Fatalf("depth = %s, %s (%s), want %s, %s (%s)", got.Depth, got.Signal, got.Why, c.depth, c.signal, c.why)
			}
		})
	}
	// a label of none stays final, as for a Door line
	dir0 := tierRepo(t, "internal/x.go")
	none, _ := config.ParseReviewPolicy(nil)
	none.Labels = map[string]config.ReviewDepth{"review:none": config.DepthNone}
	got0, err := ResolveReviewDepth(context.Background(), ReviewSources{Policy: none, Change: change.Policy{RiskyPaths: []string{"internal/**"}}, Git: git.Exec, Dir: dir0, Span: "main...feat", Labels: []string{"review:none"}})
	if err != nil || got0.Depth != config.DepthNone {
		t.Fatalf("review:none with a risky path: %s %v", got0.Depth, err)
	}
	// a malformed change policy never makes a depth cheaper
	dir := tierRepo(t, "README.md")
	got, err := ResolveReviewDepth(context.Background(), ReviewSources{Policy: full, ChangeErr: os.ErrInvalid, Change: docs, Git: git.Exec, Dir: dir, Span: "main...feat"})
	if err != nil || got.Depth != config.DepthFull || got.Tier.Tier != change.TierFull {
		t.Fatalf("bad change policy: %+v %v", got, err)
	}
}

// testDocsPaths mirrors the change.docsPaths default in internal/config/keys.go.
var testDocsPaths = []string{"*.md", "docs/**", "**/*.png", "**/*.jpg", "**/*.jpeg", "**/*.gif", "**/*.svg", "**/*.webp"}

func TestReviewDiffReadOnce(t *testing.T) {
	for _, tc := range []struct {
		name, numstat, files string
		lines                int
		tier                 change.Tier
		depth                config.ReviewDepth
	}{
		{"small", "2\t1\tx.go\n", "x.go\x00", 3, change.TierSmall, config.DepthLight},
		{"docs", "2\t1\tREADME.md\n", "README.md\x00", 3, change.TierDocs, config.DepthNone},
		{"binary", "-\t-\tlib.bin\n2\t1\tx.go\n", "lib.bin\x00x.go\x00", -1, change.TierFull, config.DepthFull},
		{"rename from risky path", "0\t1\tprotected/x.go\n1\t0\tx.go\n", "protected/x.go\x00x.go\x00", 2, change.TierFull, config.DepthFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			counts, files := 0, 0
			run := func(_ context.Context, _ string, args ...string) (git.Result, error) {
				if len(args) < 2 || args[0] != "diff" || !slices.Contains(args, "--no-renames") {
					t.Fatalf("unexpected git args: %v", args)
				}
				switch args[1] {
				case "--numstat":
					counts++
					if counts == 1 {
						return git.Result{Stdout: tc.numstat}, nil
					}
					return git.Result{Stdout: "500\t500\tother.go\n"}, nil
				case "--name-only":
					files++
					if files == 1 {
						return git.Result{Stdout: tc.files}, nil
					}
					return git.Result{Stdout: "other.go\x00"}, nil
				default:
					t.Fatalf("unexpected git args: %v", args)
					return git.Result{}, nil
				}
			}
			src := ReviewSources{
				Policy: config.ReviewPolicy{Default: config.DepthFull}, Git: run, Span: "base...head",
				Change: change.Policy{DocsPaths: testDocsPaths, SmallBelow: 50, SmallPaths: []string{"**"}, RiskyPaths: []string{"protected/**"}},
			}
			got, err := ResolveReviewDepth(context.Background(), src)
			if err != nil {
				t.Fatal(err)
			}
			if got.Changed != tc.lines || got.Tier.Lines != tc.lines || got.Tier.Tier != tc.tier || got.Depth != tc.depth {
				t.Errorf("depth=%s changed=%d tier=%+v; want depth=%s, lines=%d, tier=%s", got.Depth, got.Changed, got.Tier, tc.depth, tc.lines, tc.tier)
			}
			if counts != 1 || files != 1 {
				t.Errorf("diff reads: counts=%d files=%d, want 1 each", counts, files)
			}
			if strings.HasPrefix(tc.name, "rename") && !got.Tier.Risky {
				t.Errorf("rename tier = %+v; want old protected path to decide the tier", got.Tier)
			}
			// A later decision measures again rather than caching the first diff.
			got, err = ResolveReviewDepth(context.Background(), src)
			if err != nil || got.Changed != 1000 || got.Tier.Lines != 1000 || got.Tier.Tier != change.TierFull || counts != 2 || files != 2 {
				t.Errorf("next decision = %+v, %v; reads counts=%d files=%d; want fresh full diff with 1000 lines and 2 reads each", got, err, counts, files)
			}
		})
	}
	for _, fact := range []string{"--numstat", "--name-only"} {
		t.Run("failed "+fact, func(t *testing.T) {
			readErr := errors.New("diff unavailable")
			run := func(_ context.Context, _ string, args ...string) (git.Result, error) {
				if args[1] == fact {
					return git.Result{}, readErr
				}
				if args[1] == "--numstat" {
					return git.Result{Stdout: "1\t0\tx.go\n"}, nil
				}
				return git.Result{Stdout: "x.go\x00"}, nil
			}
			policy := change.Policy{SmallBelow: 50, SmallPaths: []string{"**"}}
			_, err := ResolveReviewDepth(context.Background(), ReviewSources{Git: run, Span: "base...head", Change: policy})
			var de *ReviewDepthError
			wantMsg := "could not diff base...head to pick the review depth"
			if fact == "--name-only" {
				wantMsg = "could not list the files of base...head to pick the review depth"
			}
			if !errors.As(err, &de) || de.Stage != "diff" || !errors.Is(err, readErr) || err.Error() != wantMsg {
				t.Errorf("review diff failure = %v; want diff error %q", err, wantMsg)
			}
			got := ClassifyChange(context.Background(), ChangeSources{Git: run, Span: "base...head", Policy: policy})
			if got.Tier != change.TierFull || got.Lines != -1 || !strings.Contains(got.Reason, readErr.Error()) {
				t.Errorf("standalone diff failure = %+v; want full with unknown lines and read failure", got)
			}
		})
	}
}

func TestReviewDiffDoorFailures(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lines     string
		policy    config.ReviewPolicy
		reads     int
		wantError bool
	}{
		{"full tier skips Door", "100", config.ReviewPolicy{Default: config.DepthFull}, 0, false},
		{"small tier fails closed", "1", config.ReviewPolicy{Default: config.DepthFull}, 1, false},
		{"light policy needs Door", "1", config.ReviewPolicy{Default: config.DepthLight}, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			bodyErr := errors.New("body unavailable")
			src := ReviewSources{
				Policy: tc.policy, Change: change.Policy{SmallBelow: 50, SmallPaths: []string{"**"}}, Span: "base...head",
				Git: func(_ context.Context, _ string, args ...string) (git.Result, error) {
					if args[1] == "--numstat" {
						return git.Result{Stdout: tc.lines + "\t0\tx.go\n"}, nil
					}
					return git.Result{Stdout: "x.go\x00"}, nil
				},
				PRBody: func() (string, error) { reads++; return "", bodyErr },
			}
			got, err := ResolveReviewDepth(context.Background(), src)
			if tc.wantError {
				var de *ReviewDepthError
				if !errors.As(err, &de) || de.Stage != "pr" || !errors.Is(err, bodyErr) || err.Error() != "could not read the PR body for its Door line to pick the review depth: body unavailable" {
					t.Errorf("Door failure = %v; want PR read error", err)
				}
			} else if err != nil || got.Depth != config.DepthFull || got.Tier.Tier != change.TierFull {
				t.Errorf("Door failure = %+v, %v; want full", got, err)
			}
			if reads != tc.reads {
				t.Errorf("PR body reads = %d, want %d", reads, tc.reads)
			}
		})
	}
	got := ClassifyChange(context.Background(), ChangeSources{PolicyErr: os.ErrInvalid,
		Git: func(context.Context, string, ...string) (git.Result, error) {
			t.Fatal("malformed policy must skip diff reads")
			return git.Result{}, nil
		},
		PRBody: func() (string, error) { t.Fatal("malformed policy must skip Door read"); return "", nil },
	})
	if got.Tier != change.TierFull || got.Lines != -1 || got.Reason != "invalid argument; run rota config check" {
		t.Errorf("malformed policy = %+v; want full with config check reason", got)
	}
}

func TestBinaryDiffSizeConsumers(t *testing.T) {
	for _, tc := range []struct {
		name, numstat, files string
		lines                int
		footprintLines       int
		depth                config.ReviewDepth
		tier                 change.Tier
	}{
		{"binary only", "-\t-\tlogo.png\n", "logo.png\x00", -1, 0, config.DepthFull, change.TierFull},
		{"binary and text", "-\t-\tlogo.png\n2\t1\tmain.go\n", "logo.png\x00main.go\x00", -1, 3, config.DepthFull, change.TierFull},
		{"text only", "2\t1\tmain.go\n", "main.go\x00", 3, 3, config.DepthLight, change.TierSmall},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := func(_ context.Context, _ string, args ...string) (git.Result, error) {
				switch {
				case len(args) > 1 && args[0] == "diff" && args[1] == "--numstat":
					return git.Result{Stdout: tc.numstat}, nil
				case len(args) > 1 && args[0] == "diff" && args[1] == "--name-only":
					return git.Result{Stdout: tc.files}, nil
				default:
					t.Fatalf("unexpected git args: %v", args)
					return git.Result{}, nil
				}
			}
			policy := change.Policy{SmallBelow: 50, SmallPaths: []string{"**"}}
			tier := ClassifyChange(context.Background(), ChangeSources{Policy: policy, Git: run, Span: "base...head"})
			if tier.Tier != tc.tier || tier.Lines != tc.lines {
				t.Errorf("change tier = %+v, want %s with %d lines", tier, tc.tier, tc.lines)
			}
			train := &trainRun{ctx: context.Background(), e: Env{Git: run}}
			foots, err := train.trainFootprints("", "base", []landing.TrainMember{{Branch: "head"}}, func(m landing.TrainMember) string { return m.Branch })
			if err != nil {
				t.Fatal(err)
			}
			if len(foots) != 1 || foots[0].lines != tc.footprintLines {
				t.Errorf("train footprints = %+v, want one with %d countable lines", foots, tc.footprintLines)
			}
			for _, tiersOn := range []bool{false, true} {
				src := ReviewSources{Policy: config.ReviewPolicy{Default: config.DepthFull, LightBelow: 50}, Git: run, Span: "base...head"}
				if tiersOn {
					src.Change = policy
				}
				depth, err := ResolveReviewDepth(context.Background(), src)
				if err != nil {
					t.Fatal(err)
				}
				if depth.Depth != tc.depth || depth.Changed != tc.lines {
					t.Errorf("tiers on=%v: review depth = %s with %d lines (%s), want %s with %d lines", tiersOn, depth.Depth, depth.Changed, depth.Why, tc.depth, tc.lines)
				}
			}
		})
	}
}

// #3927: a one-way Door line raises the depth with tiers on (the tier and the
// policy share the fact) and with tiers off, and the PR body is read once.
func TestResolveReviewDepthDoorOnce(t *testing.T) {
	light, _ := config.ParseReviewPolicy("light")
	for name, chg := range map[string]change.Policy{
		"tiers on":  {DocsPaths: testDocsPaths},
		"tiers off": {},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			src := ReviewSources{Policy: light, Change: chg, Git: git.Exec, Dir: tierRepo(t, "README.md"), Span: "main...feat",
				PRBody: func() (string, error) { reads++; return "Door: one-way. Blast radius: x.", nil }}
			got, err := ResolveReviewDepth(context.Background(), src)
			if err != nil {
				t.Fatal(err)
			}
			if got.Depth != config.DepthFull || got.Signal != reviewpolicy.SignalDoor {
				t.Fatalf("depth = %s, %s", got.Depth, got.Signal)
			}
			if reads != 1 {
				t.Fatalf("PR body read %d times, want 1", reads)
			}
		})
	}
}
