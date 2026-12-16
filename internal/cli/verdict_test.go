package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/verdict"
)

// verdictRepo is a git repo on feat/x with a main base branch and .rota/.
func verdictRepo(t *testing.T) string {
	t.Helper()
	dir := gitRepo(t)
	gittest.Run(t, dir, "branch", "main")
	return dir
}

func writeBody(t *testing.T, dir, text string) string {
	t.Helper()
	p := filepath.Join(dir, "body.json")
	if err := os.WriteFile(p, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestVerdictAddHelpBodySchema(t *testing.T) {
	code, out, errs := rotaIn(t, t.TempDir(), "verdict", "add", "--help")
	if code != 0 {
		t.Fatalf("help: exit %d: %s", code, errs)
	}
	for _, rule := range []string{
		"bare JSON object", "no Markdown fences", "unknown fields",
		"PASS, CONCERNS, FAIL or INFRA-FAIL", "must match --verdict",
		"blocker, major, minor or info", "integer >= 1 or omitted",
		"All top-level fields are optional", "severity and title are required",
		"id and verdict are required", "title is required",
		"blocker/major default to true", "minor/info default to false",
	} {
		if !strings.Contains(out, rule) {
			t.Errorf("help missing body rule %q", rule)
		}
	}
	start := strings.Index(out, "\n{")
	if start < 0 {
		t.Fatalf("help has no copyable JSON example: %s", out)
	}
	var example map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(out[start:]))
	if err := dec.Decode(&example); err != nil {
		t.Fatalf("help example: %v", err)
	}
	raw, err := json.Marshal(example)
	if err != nil {
		t.Fatal(err)
	}
	b, err := verdict.ParseBody(string(raw))
	if err != nil {
		t.Fatalf("help example is not accepted: %v", err)
	}
	if b.Verdict != "PASS" || b.Summary == "" || len(b.Findings) != 1 || len(b.Items) != 1 || len(b.Declined) != 1 {
		t.Fatalf("help example omits body fields: %s", raw)
	}
	f := b.Findings[0]
	if f.Severity != "minor" || f.Title == "" || f.File == "" || f.Line != 1 || f.Detail == "" || f.Fix == "" || f.Patch == "" || f.Blocking == nil || *f.Blocking {
		t.Fatalf("help example omits finding fields: %+v", f)
	}
	if b.Items[0].ID == "" || b.Items[0].Verdict != "PASS" || b.Declined[0].Title == "" || b.Declined[0].File == "" || b.Declined[0].Line != 1 || b.Declined[0].Detail == "" {
		t.Fatalf("help example omits item or declined fields: %s", raw)
	}
}

// A spec verdict recorded after a quality FAIL at the same commit reports the
// pair, as the quality call does in the other order.
func TestVerdictAddExplainsCombinedSpecAfterQuality(t *testing.T) {
	dir := verdictRepo(t)
	if code, _, errs := rotaIn(t, dir, "verdict", "add", "--kind", "review-quality", "--verdict", "FAIL"); code != 0 {
		t.Fatalf("quality: exit %d: %s", code, errs)
	}
	code, out, errs := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--json")
	if code != 0 {
		t.Fatalf("spec: exit %d: %s", code, errs)
	}
	d := data(t, out)
	want := "recorded review-spec PASS; combined with review-quality FAIL at the same commit: worse verdict wins"
	if d["verdict"] != "PASS" || d["combined"] != "FAIL" || d["combinedWhy"] != want || d["next"] != "report" {
		t.Fatalf("spec after quality: %v", d)
	}
}

func TestVerdictAddExplainsCombined(t *testing.T) {
	for _, tc := range []struct {
		name, spec, quality, combined string
		stale                         bool
	}{
		{"spec concerns", "CONCERNS", "PASS", "CONCERNS", false},
		{"spec failure", "FAIL", "PASS", "FAIL", false},
		{"equal verdicts", "PASS", "PASS", "PASS", false},
		{"quality concerns", "PASS", "CONCERNS", "CONCERNS", false},
		{"stale spec", "CONCERNS", "PASS", "PASS", true},
		{"minor finding alone", "", "PASS", "PASS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := verdictRepo(t)
			if tc.spec != "" {
				code, _, errs := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", tc.spec)
				if code != 0 {
					t.Fatalf("spec: exit %d: %s", code, errs)
				}
			}
			if tc.stale {
				gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "new head")
			}
			body := writeBody(t, dir, `{"findings":[{"severity":"minor","title":"nit"}]}`)
			args := []string{"verdict", "add", "--kind", "review-quality", "--verdict", tc.quality, "--body-file", body}
			code, out, errs := rotaIn(t, dir, append(args, "--json")...)
			if code != 0 {
				t.Fatalf("quality: exit %d: %s", code, errs)
			}
			d := data(t, out)
			if d["verdict"] != tc.quality || d["combined"] != tc.combined {
				t.Fatalf("submitted verdict must be preserved: %v", d)
			}
			wantNote := ""
			if tc.combined != tc.quality {
				wantNote = "recorded review-quality " + tc.quality + "; combined with review-spec " + tc.spec + " at the same commit: worse verdict wins"
				if d["combinedWhy"] != wantNote {
					t.Errorf("combinedWhy = %v, want %q", d["combinedWhy"], wantNote)
				}
			} else if _, ok := d["combinedWhy"]; ok {
				t.Errorf("unchanged verdict has a combination explanation: %v", d)
			}
			code, out, errs = rotaIn(t, dir, args...)
			wantText := tc.combined
			if wantNote != "" {
				wantText += " (" + wantNote + ")"
			}
			if code != 0 || !strings.HasPrefix(out, wantText) || !strings.HasSuffix(strings.TrimSpace(out), " -> report") {
				t.Errorf("text: exit %d, %q, stderr %q; want prefix %q and report route", code, out, errs, wantText)
			}
			if wantNote == "" && strings.Contains(out, "combined with review-spec") {
				t.Errorf("unchanged text has a combination explanation: %q", out)
			}
			_, out, _ = rotaIn(t, dir, "verdict", "show", "--json")
			for _, record := range data(t, out)["records"].([]any) {
				r := record.(map[string]any)
				if r["kind"] == "review-quality" && (r["verdict"] != tc.quality || r["combined"] != tc.combined) {
					t.Errorf("stored quality verdict changed: %v", r)
				}
			}
		})
	}
}

func TestVerdictAddValidates(t *testing.T) {
	dir := verdictRepo(t)
	bad := writeBody(t, dir, `{"findings": [{"severity": "huge", "title": "t"}]}`)
	cases := []struct {
		name string
		args []string
		want int
	}{
		{"no kind", []string{"--verdict", "PASS"}, 2},
		{"unknown kind", []string{"--kind", "lint", "--verdict", "PASS"}, 2},
		{"debug kind", []string{"--kind", "debug-fix", "--verdict", "PASS"}, 2},
		{"no verdict", []string{"--kind", "qa"}, 2},
		{"wrong verdict for kind", []string{"--kind", "review-spec", "--verdict", "INFRA-FAIL"}, 2},
		{"lowercase", []string{"--kind", "qa", "--verdict", "pass"}, 2},
		{"bad body", []string{"--kind", "qa", "--verdict", "FAIL", "--body-file", bad}, 2},
		{"missing body file", []string{"--kind", "qa", "--verdict", "FAIL", "--body-file", filepath.Join(dir, "nope")}, 2},
		{"body verdict differs", []string{"--kind", "review-quality", "--verdict", "FAIL", "--body-file", writeBody(t, t.TempDir(), `{"verdict": "PASS"}`)}, 2},
		{"unknown branch", []string{"nope", "--kind", "qa", "--verdict", "FAIL"}, 3},
	}
	for _, c := range cases {
		code, _, _ := rotaIn(t, dir, append([]string{"verdict", "add"}, c.args...)...)
		if code != c.want {
			t.Errorf("%s: exit %d, want %d", c.name, code, c.want)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".rota", "verdicts.json")); err == nil {
		t.Error("a rejected verdict wrote the store")
	}
}

func TestVerdictReviewFlow(t *testing.T) {
	dir := verdictRepo(t)
	body := writeBody(t, dir, `{"summary": "s", "findings": [{"severity": "major", "title": "naming", "file": "a.go", "line": 4}]}`)
	code, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "CONCERNS", "--json")
	if d := data(t, out); code != 0 || d["next"] != "quality" || d["branch"] != "feat/x" || d["changed"] != true {
		t.Fatalf("spec: %d %v", code, d)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "add", "--kind", "review-quality", "--verdict", "PASS", "--body-file", body, "--json")
	d := data(t, out)
	if code != 0 || d["combined"] != "CONCERNS" || d["next"] != "report" || d["summary"] != "s" {
		t.Fatalf("quality: %d %v", code, d)
	}
	if f := d["findings"].([]any)[0].(map[string]any); f["line"] != float64(4) || f["file"] != "a.go" {
		t.Errorf("findings: %v", f)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "route", "--for", "ship-review", "--json")
	if d := data(t, out); code != 0 || d["verdict"] != "CONCERNS" || d["next"] != "ask" || d["stale"] != false || d["kind"] != "review-quality" {
		t.Fatalf("route: %d %v", code, d)
	}
	// The retired loop level routes like off: ask, never address.
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"autonomy": {"level": "loop"}}`), 0o666); err != nil {
		t.Fatal(err)
	}
	if _, out, _ = rotaIn(t, dir, "verdict", "route", "--for", "ship-review", "--json"); data(t, out)["next"] != "ask" {
		t.Errorf("loop route: %v", data(t, out))
	}
	// A new commit makes the verdict stale without changing the route.
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "more")
	_, out, _ = rotaIn(t, dir, "verdict", "route", "--for", "ship-review", "--json")
	if d := data(t, out); d["stale"] != true || d["next"] != "ask" {
		t.Errorf("stale route: %v", d)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "--json")
	if d := data(t, out); len(d["records"].([]any)) != 2 || d["head"] == "" {
		t.Errorf("show: %v", d)
	}
}

// A light review records review-spec alone: that record is the branch's
// combined verdict, in `verdict add` and in `verdict show`.
func TestVerdictSpecOnlyIsCombined(t *testing.T) {
	dir := verdictRepo(t)
	_, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "CONCERNS", "--json")
	if d := data(t, out); d["combined"] != "CONCERNS" {
		t.Errorf("add: %v", d)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "--json")
	recs := data(t, out)["records"].([]any)
	if len(recs) != 1 || recs[0].(map[string]any)["combined"] != "CONCERNS" {
		t.Errorf("show: %v", recs)
	}
}

func TestVerdictAddBehaviourTranscript(t *testing.T) {
	dir := verdictRepo(t)
	code, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", "behaviour", "--verdict", "FAIL", "--transcript", ".rota/qa-runs/behaviour/x.txt", "--json")
	if d := data(t, out); code != 0 || d["kind"] != "behaviour" || d["transcript"] != ".rota/qa-runs/behaviour/x.txt" {
		t.Fatalf("behaviour: %d %v", code, d)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "--json")
	if d := data(t, out); d["records"].([]any)[0].(map[string]any)["transcript"] != ".rota/qa-runs/behaviour/x.txt" {
		t.Errorf("show: %v", d)
	}
	if code, _, _ := rotaIn(t, dir, "verdict", "add", "--kind", "behaviour", "--verdict", "CONCERNS"); code != 2 {
		t.Errorf("behaviour CONCERNS: exit %d", code)
	}
	code, _, errs := rotaIn(t, dir, "verdict", "add", "--kind", "qa", "--verdict", "PASS", "--transcript", "t.txt")
	if code != 2 || !strings.Contains(errs, "--transcript") {
		t.Errorf("transcript on qa: exit %d %q", code, errs)
	}
}

func TestVerdictRouteMissingAndUsage(t *testing.T) {
	dir := verdictRepo(t)
	if code, _, _ := rotaIn(t, dir, "verdict", "route", "--for", "ship-qa"); code != 3 {
		t.Errorf("no verdict: exit %d, want 3", code)
	}
	if code, _, _ := rotaIn(t, dir, "verdict", "route"); code != 2 {
		t.Errorf("no --for: exit %d, want 2", code)
	}
	if code, _, _ := rotaIn(t, dir, "verdict", "route", "--for", "ship"); code != 2 {
		t.Errorf("unknown --for: exit %d, want 2", code)
	}
	code, out, _ := rotaIn(t, dir, "verdict", "show", "--json")
	if d := data(t, out); code != 0 || len(d["records"].([]any)) != 0 {
		t.Errorf("empty show: %d %v", code, d)
	}
	// A verdict on another branch is not this branch's.
	gittest.Run(t, dir, "branch", "other")
	rotaIn(t, dir, "verdict", "add", "other", "--kind", "qa", "--verdict", "FAIL")
	if code, _, _ := rotaIn(t, dir, "verdict", "route", "--for", "ship-qa"); code != 3 {
		t.Errorf("other branch's verdict was read: exit %d", code)
	}
	if _, out, _ := rotaIn(t, dir, "verdict", "route", "other", "--for", "ship-qa", "--json"); data(t, out)["next"] != "surface" {
		t.Errorf("advisory qa route: %v", data(t, out))
	}
}

func TestDebugVerdictIronLaw(t *testing.T) {
	dir := verdictRepo(t)
	if code, _, _ := rotaIn(t, dir, "debug", "verdict", "B07", "--verdict", "CONCERNS"); code != 2 {
		t.Errorf("CONCERNS: exit %d, want 2", code)
	}
	if code, _, _ := rotaIn(t, dir, "debug", "verdict", "B07"); code != 2 {
		t.Errorf("no verdict: exit %d, want 2", code)
	}
	if code, _, _ := rotaIn(t, dir, "debug", "verdict", " ", "--verdict", "FAIL"); code != 2 {
		t.Errorf("blank id: exit %d, want 2", code)
	}
	rotaIn(t, dir, "debug", "counter", "init", "B07")
	rotaIn(t, dir, "debug", "counter", "record-attempt", "--hypothesis", "h1", "--commit", "abc")
	want := []string{"hypothesize", "hypothesize", "halt"}
	for i, next := range want {
		code, out, _ := rotaIn(t, dir, "debug", "verdict", "B07", "--verdict", "FAIL", "--json")
		d := data(t, out)
		if code != 0 || d["next"] != next || d["failedFixes"] != float64(i+1) || d["bugId"] != "B07" || d["kind"] != "debug-fix" {
			t.Fatalf("fail %d: %d %v", i+1, code, d)
		}
		// Only the first call had a pending counter attempt to close.
		if _, has := d["attempt"]; has != (i == 0) {
			t.Errorf("fail %d: attempt present=%v", i+1, has)
		}
	}
	_, out, _ := rotaIn(t, dir, "debug", "counter", "show", "--json")
	if d := data(t, out); d["failedFixes"] != float64(1) {
		t.Errorf("counter not closed: %v", d)
	}
	// At 3 failed fixes the Iron Law refuses a 4th attempt until a reset (B3).
	if code, _, _ := rotaIn(t, dir, "debug", "counter", "record-attempt", "--hypothesis", "h2", "--commit", "def"); code != 4 {
		t.Fatalf("4th attempt: exit %d, want 4", code)
	}
	rotaIn(t, dir, "debug", "reset", "B07", "--reason", "new angle", "--confirm", "--confirm-note", "yes")
	rotaIn(t, dir, "debug", "counter", "record-attempt", "--hypothesis", "h2", "--commit", "def")
	code, out, _ := rotaIn(t, dir, "debug", "verdict", "B07", "--verdict", "PASS", "--json")
	if d := data(t, out); code != 0 || d["next"] != "complete" || d["attempt"] != float64(2) || d["failedFixes"] != float64(0) {
		t.Fatalf("pass: %d %v", code, d)
	}
}

// pushedVerdictRepo is verdictRepo with an origin that already holds feat/x.
func pushedVerdictRepo(t *testing.T) string {
	t.Helper()
	dir := verdictRepo(t)
	origin := filepath.Join(t.TempDir(), "origin.git")
	gittest.Run(t, dir, "init", "-q", "--bare", origin)
	gittest.Run(t, dir, "remote", "add", "origin", origin)
	gittest.Run(t, dir, "push", "-q", "origin", "feat/x")
	gittest.Run(t, dir, "fetch", "-q", "origin")
	return dir
}

func headSha(t *testing.T, dir, ref string) string {
	t.Helper()
	return gittest.Run(t, dir, "rev-parse", ref)
}

func TestVerdictAddStripsRemotePrefix(t *testing.T) {
	dir := pushedVerdictRepo(t)
	if code, out, errs := rotaIn(t, dir, "verdict", "add", "origin/feat/x", "--kind", "qa", "--verdict", "PASS", "--json"); code != 0 {
		t.Fatalf("add origin/feat/x: %d %s %s", code, out, errs)
	}
	_, out, _ := rotaIn(t, dir, "verdict", "show", "feat/x", "--json")
	if d := data(t, out); d["branch"] != "feat/x" || len(d["records"].([]any)) != 1 {
		t.Errorf("bare key holds no record: %v", d)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "origin/feat/x", "--json")
	if d := data(t, out); len(d["records"].([]any)) != 1 {
		t.Errorf("origin/feat/x reads another key: %v", d)
	}
}

// A binding refusal must leave the store untouched; an explicit reviewed SHA
// must reach the persisted record through the CLI adapter.
func TestVerdictAddHeadBindingIntegration(t *testing.T) {
	dir := pushedVerdictRepo(t)
	reviewed := headSha(t, dir, "origin/feat/x")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "unpushed")
	args := []string{"verdict", "add", "--kind", "qa", "--verdict", "PASS", "--json"}
	if code, _, _ := rotaIn(t, dir, args...); code != 4 {
		t.Errorf("local ahead of origin, no --sha: exit %d, want 4", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".rota", "verdicts.json")); err == nil {
		t.Error("a refused verdict wrote the store")
	}
	code, out, _ := rotaIn(t, dir, append(args, "--sha", reviewed)...)
	if d := data(t, out); code != 0 || !strings.HasPrefix(reviewed, d["sha"].(string)) {
		t.Errorf("--sha at origin head: %d %v", code, d)
	}
}

func TestVerdictHeadErrorTranslation(t *testing.T) {
	cases := []struct {
		name          string
		err           error
		code          int
		message, hint string
	}{
		{"refused", &verdict.HeadError{Message: "stale", Hint: "fetch"}, 4, "stale", "fetch"},
		{"missing commit", &verdict.HeadError{Message: "unknown", NotFound: true}, 3, "unknown", ""},
		{"git stderr", &git.ExitError{Args: "rev-parse feat/x", ExitCode: 128, Stderr: " unknown revision\n"}, 5, "git rev-parse failed: unknown revision", ""},
		{"git exit only", &git.ExitError{Args: "rev-parse feat/x", ExitCode: 128}, 5, "git rev-parse failed: exit 128", ""},
		{"git unavailable", git.ErrNoGit, 5, "git is not installed", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *Error
			if err := verdictHeadError(tc.err); !errors.As(err, &got) || got.Exit != tc.code || got.Message != tc.message || got.Hint != tc.hint {
				t.Fatalf("got %#v; want exit %d, message %q, hint %q", err, tc.code, tc.message, tc.hint)
			}
		})
	}
	if err := verdictHeadError(nil); err != nil {
		t.Fatalf("success became %v", err)
	}
}

// A local branch literally named origin/feat/x wins over the remote split:
// its verdicts live under their own key, not feat/x's.
func TestVerdictAddLocalBranchNamedLikeRemoteStaysWhole(t *testing.T) {
	dir := pushedVerdictRepo(t)
	gittest.Run(t, dir, "branch", "origin/feat/x", "feat/x")
	if code, out, errs := rotaIn(t, dir, "verdict", "add", "origin/feat/x", "--kind", "qa", "--verdict", "PASS", "--json"); code != 0 {
		t.Fatalf("add origin/feat/x: %d %s %s", code, out, errs)
	}
	_, out, _ := rotaIn(t, dir, "verdict", "show", "origin/feat/x", "--json")
	if d := data(t, out); d["branch"] != "origin/feat/x" || len(d["records"].([]any)) != 1 {
		t.Errorf("local branch split at the remote: %v", d)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "feat/x", "--json")
	if d := data(t, out); len(d["records"].([]any)) != 0 {
		t.Errorf("origin/feat/x leaked into feat/x: %v", d)
	}
}

// AC-1: a verdict recorded while the branch's depth needs more says which
// verdict is still missing at head, so the orchestrator records it before gating.
func TestVerdictAddNamesMissingVerdictOfRaisedDepth(t *testing.T) {
	dir := verdictRepo(t)
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(`{"ship":{"review":{"default":"full"}}}`), 0o666); err != nil {
		t.Fatal(err)
	}
	code, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-quality", "--verdict", "PASS", "--json")
	d := data(t, out)
	note, _ := d["depthNote"].(string)
	if code != 0 || !strings.Contains(note, "light -> full") || !strings.Contains(note, "review-spec") {
		t.Fatalf("depthNote %q (exit %d), want light -> full naming review-spec", note, code)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--json")
	if d := data(t, out); code != 0 || d["depthNote"] != nil {
		t.Errorf("complete set still noted: %v", d["depthNote"])
	}
}

// A review-cross verdict (#1612) records the reviewer's harness and model, and
// verdict show prints them; review-cross refuses a record without both.
func TestVerdictAddCrossHarness(t *testing.T) {
	dir := verdictRepo(t)
	for _, args := range [][]string{
		{"--kind", "review-cross", "--verdict", "PASS"},
		{"--kind", "review-cross", "--verdict", "PASS", "--harness", "codex"},
		{"--kind", "review-cross", "--verdict", "PASS", "--model", "gpt-5"},
		{"--kind", "review-cross", "--verdict", "PASS", "--harness", "gemini", "--model", "g"},
	} {
		if code, _, _ := rotaIn(t, dir, append([]string{"verdict", "add"}, args...)...); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
	}
	code, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-cross", "--verdict", "CONCERNS", "--harness", "codex", "--model", "gpt-5.5", "--json")
	if d := data(t, out); code != 0 || d["kind"] != "review-cross" || d["harness"] != harness.Codex || d["model"] != "gpt-5.5" || d["next"] != "report" {
		t.Fatalf("add: %d %v", code, d)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--harness", "claude", "--model", "opus")
	if code != 0 {
		t.Fatalf("spec with harness: %d %s", code, out)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "show")
	if code != 0 || !strings.Contains(out, "review-cross CONCERNS @ ") || !strings.Contains(out, "(codex gpt-5.5)") || !strings.Contains(out, "(claude opus)") {
		t.Fatalf("show: %d %q", code, out)
	}
	code, out, _ = rotaIn(t, dir, "verdict", "show", "--json")
	recs := data(t, out)["records"].([]any)
	var cross map[string]any
	for _, r := range recs {
		if m := r.(map[string]any); m["kind"] == "review-cross" {
			cross = m
		}
	}
	if code != 0 || cross == nil || cross["harness"] != harness.Codex || cross["model"] != "gpt-5.5" {
		t.Fatalf("show --json: %d %v", code, recs)
	}
}

// A review-cross FAIL is relayed like a review FAIL (#1612): its findings
// reach the bounce reason and the relay text names the reviewer.
func TestRelayCarriesACrossFail(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".rota"), 0o777)
	pass := verdict.Record{Kind: verdict.ReviewQuality, Verdict: verdict.Pass, Sha: "abc1234", RecordedAt: "2026-10-22T10:00:00Z", Findings: []verdict.Finding{}}
	cross := verdict.Record{Kind: verdict.ReviewCross, Verdict: verdict.Fail, Sha: "abc1234", RecordedAt: "2026-10-22T10:05:00Z", Harness: "codex", Model: "gpt-5.5",
		Findings: []verdict.Finding{{Severity: "major", Title: "exit code changed", File: "a.go", Line: 3}}}
	for _, r := range []verdict.Record{pass, cross} {
		if _, err := verdict.AddBranch(root, "nia/6-x", r); err != nil {
			t.Fatal(err)
		}
	}
	if got := openFindings(verdict.Load(root).Branches["nia/6-x"]); len(got) != 1 || got[0] != "[major] exit code changed (a.go:3)" {
		t.Errorf("open findings: %v", got)
	}
	v := failVerdict(verdict.Load(root).Branches["nia/6-x"])
	if v == nil || !strings.Contains(v.Text, "review-cross FAIL at abc1234 (codex gpt-5.5)") || !strings.Contains(v.Text, "exit code changed") {
		t.Fatalf("relay: %+v", v)
	}
}

// A lens verdict (#2064) is recorded by kind with PASS/CONCERNS/FAIL and listed
// by verdict show; a lens FAIL is relayed like a review FAIL.
func TestVerdictAddLens(t *testing.T) {
	dir := verdictRepo(t)
	for _, kind := range []string{"review-security", "review-perf", "review-ux"} {
		code, out, _ := rotaIn(t, dir, "verdict", "add", "--kind", kind, "--verdict", "CONCERNS", "--json")
		if d := data(t, out); code != 0 || d["kind"] != kind || d["next"] != "report" {
			t.Fatalf("%s add: %d %v", kind, code, d)
		}
	}
	if code, _, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-ux", "--verdict", "INFRA-FAIL"); code != 2 {
		t.Errorf("a lens refuses INFRA-FAIL: exit %d, want 2", code)
	}
	code, out, _ := rotaIn(t, dir, "verdict", "show")
	if code != 0 {
		t.Fatalf("show: %d %q", code, out)
	}
	for _, kind := range []string{"review-security", "review-perf", "review-ux"} {
		if !strings.Contains(out, kind+" CONCERNS @ ") {
			t.Errorf("show lacks %s: %q", kind, out)
		}
	}
}

func TestRelayCarriesALensFail(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".rota"), 0o777)
	sec := verdict.Record{Kind: verdict.ReviewSecurity, Verdict: verdict.Fail, Sha: "abc1234", RecordedAt: "2026-10-22T10:05:00Z",
		Findings: []verdict.Finding{{Severity: "major", Title: "argument injection", File: "run.go", Line: 9}}}
	ux := verdict.Record{Kind: verdict.ReviewUX, Verdict: verdict.Pass, Sha: "abc1234", RecordedAt: "2026-10-22T10:06:00Z", Findings: []verdict.Finding{}}
	for _, r := range []verdict.Record{sec, ux} {
		if _, err := verdict.AddBranch(root, "nia/6-x", r); err != nil {
			t.Fatal(err)
		}
	}
	if got := openFindings(verdict.Load(root).Branches["nia/6-x"]); len(got) != 1 || got[0] != "[major] argument injection (run.go:9)" {
		t.Errorf("open findings: %v", got)
	}
	if v := failVerdict(verdict.Load(root).Branches["nia/6-x"]); v == nil || !strings.Contains(v.Text, "review-security FAIL at abc1234") {
		t.Fatalf("relay: %+v", v)
	}
}

func TestVerdictAddRefusesCorruptStore(t *testing.T) {
	dir := verdictRepo(t)
	store := filepath.Join(dir, ".rota", "verdicts.json")
	if err := os.WriteFile(store, []byte("not json"), 0o666); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaIn(t, dir, "verdict", "add", "--kind", "qa", "--verdict", "PASS")
	if code != 4 {
		t.Errorf("exit %d, want 4: %s %s", code, out, errOut)
	}
	all := out + errOut
	if !strings.Contains(all, "verdicts.json") || !strings.Contains(all, "move it aside") || strings.Contains(all, "bug in rota") {
		t.Errorf("output lacks path or repair hint: %s", all)
	}
	if raw, _ := os.ReadFile(store); string(raw) != "not json" {
		t.Errorf("store rewritten: %q", raw)
	}
}

// A malformed reviewer block is re-asked in the same session once; the second
// malformed block is refused, and a valid one in between resets the count.
func TestVerdictAddReasksMalformedBlockOnce(t *testing.T) {
	dir := verdictRepo(t)
	bad := writeBody(t, t.TempDir(), `{"findings": [{"severity": "huge", "title": "t"}]}`)
	add := func(body string) (int, string) {
		code, _, se := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "FAIL", "--body-file", body)
		return code, se
	}
	code, se := add(bad)
	if code != 2 || !strings.Contains(se, "same session") {
		t.Fatalf("first malformed block: exit %d, want 2 with a same-session re-ask hint\n%s", code, se)
	}
	code, se = add(bad)
	if code != 4 || !strings.Contains(se, "already re-asked") {
		t.Fatalf("second malformed block: exit %d, want 4 refusing a further re-ask\n%s", code, se)
	}
	// A different kind has its own count.
	if code, _, se := rotaIn(t, dir, "verdict", "add", "--kind", "review-quality", "--verdict", "FAIL", "--body-file", bad); code != 2 {
		t.Errorf("other kind: exit %d, want a fresh re-ask (2)\n%s", code, se)
	}
	// A valid block records and clears the count.
	good := writeBody(t, t.TempDir(), `{"verdict": "FAIL"}`)
	if code, _ := add(good); code != 0 {
		t.Fatalf("valid block: exit %d, want 0", code)
	}
	if code, se := add(bad); code != 2 {
		t.Errorf("malformed after a valid record: exit %d, want a fresh re-ask (2)\n%s", code, se)
	}
}

// An orchestrator fixing its own body file moves from one error to the next:
// that is progress, not a repeated re-ask, so the second error is not refused
// and the fixed body records at the same head.
func TestVerdictAddSelfFixAcrossDifferentErrors(t *testing.T) {
	dir := verdictRepo(t)
	add := func(body string) (int, string) {
		code, _, se := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "FAIL", "--body-file", writeBody(t, t.TempDir(), body))
		return code, se
	}
	code, se := add(`{"findings": [{"severity": "major", "title": "t", "line": 0}]}`)
	if code != 2 || !strings.Contains(se, "line must be 1 or more") || !strings.Contains(se, "fix the field named above") {
		t.Fatalf("first error: exit %d, want 2 naming the field and the self-fix path\n%s", code, se)
	}
	code, se = add(`{"findings": [{"severity": "huge", "title": "t"}]}`)
	if code != 2 || strings.Contains(se, "stop re-asking") {
		t.Fatalf("different second error: exit %d, want 2 without a stop hint\n%s", code, se)
	}
	if code, se := add(`{"findings": [{"severity": "major", "title": "t", "line": 3}]}`); code != 0 {
		t.Fatalf("fixed body: exit %d, want 0\n%s", code, se)
	}
}

// The refusal ends one reviewer session's re-ask: a reviewer dispatched after it
// gets its own. QA and cross-harness have no session to re-ask, so exit 2 stays.
func TestVerdictAddReaskIsPerSessionAndReviewerOnly(t *testing.T) {
	dir := verdictRepo(t)
	bad := writeBody(t, t.TempDir(), `{"findings": [{"severity": "huge", "title": "t"}]}`)
	add := func(kind string, extra ...string) int {
		args := append([]string{"verdict", "add", "--kind", kind, "--verdict", "FAIL", "--body-file", bad}, extra...)
		code, _, _ := rotaIn(t, dir, args...)
		return code
	}
	for i, want := range []int{2, 4, 2, 4} {
		if got := add("review-spec"); got != want {
			t.Fatalf("review-spec malformed #%d: exit %d, want %d (a refusal resets the count)", i+1, got, want)
		}
	}
	for i := 0; i < 3; i++ {
		if got := add("qa"); got != 2 {
			t.Fatalf("qa malformed #%d: exit %d, want 2 (never counted)", i+1, got)
		}
		if got := add("review-cross", "--harness", "codex", "--model", "m"); got != 2 {
			t.Fatalf("review-cross malformed #%d: exit %d, want 2 (never counted)", i+1, got)
		}
	}
}

// A pushed-only integration branch is usable by every review verb that reads a
// revision, and verdicts retain their bare key and missing-depth note.
func TestReviewAndVerdictResolveRemoteOnlyBranch(t *testing.T) {
	t.Setenv("ROTA_SLOT", "")
	dir := pushedVerdictRepo(t)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"forge":{"provider":"local"},"ship":{"review":{"default":"full"}}}`)
	write(t, filepath.Join(dir, "feature.txt"), "feature\n")
	gittest.Run(t, dir, "add", "feature.txt")
	gittest.Run(t, dir, "commit", "-qm", "Feature")
	gittest.Run(t, dir, "push", "-q", "origin", "main", "feat/x:refs/heads/integration/r1-ui")
	gittest.Run(t, dir, "fetch", "-q", "origin")
	tip := headSha(t, dir, "origin/integration/r1-ui")
	for _, verb := range []string{"scope", "brief", "depth", "scaffolding", "package", "prepare"} {
		t.Run(verb, func(t *testing.T) {
			code, out, errs := rotaIn(t, dir, "review", verb, "integration/r1-ui", "--json")
			if code != 0 {
				t.Fatalf("remote-only %s: %d %s %s", verb, code, out, errs)
			}
			d := data(t, out)
			switch verb {
			case "scope", "brief":
				if d["commitCount"] != float64(1) {
					t.Errorf("%s must see the remote commit: %v", verb, d)
				}
			case "depth":
				if d["depth"] != "full" || d["changedLines"] != float64(1) {
					t.Errorf("remote depth: %v", d)
				}
			case "package":
				body, err := os.ReadFile(d["path"].(string))
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(body), "feature.txt") {
					t.Errorf("package lost the remote diff: %s", body)
				}
			case "prepare":
				path := d["path"].(string)
				if d["head"] != tip {
					t.Errorf("prepared head: %v, want %s", d["head"], tip)
				}
				if body, err := os.ReadFile(filepath.Join(path, "feature.txt")); err != nil || string(body) != "feature\n" {
					t.Errorf("prepared tree: %q %v", body, err)
				}
				if code, out, errs := rotaIn(t, dir, "review", "cleanup", path); code != 0 {
					t.Fatalf("cleanup: %d %s %s", code, out, errs)
				}
			}
		})
	}
	code, out, errs := rotaIn(t, dir, "verdict", "add", "integration/r1-ui", "--kind", "review-spec", "--verdict", "PASS", "--sha", tip, "--json")
	if code != 0 {
		t.Fatalf("add remote-only branch: %d %s %s", code, out, errs)
	}
	if note, _ := data(t, out)["depthNote"].(string); !strings.Contains(note, "review-quality") {
		t.Errorf("remote-only depthNote: %q", note)
	}
	_, out, _ = rotaIn(t, dir, "verdict", "show", "integration/r1-ui", "--json")
	if d := data(t, out); d["branch"] != "integration/r1-ui" || len(d["records"].([]any)) != 1 {
		t.Errorf("bare verdict key: %v", d)
	}
	if code, _, _ := rotaIn(t, dir, "verdict", "add", "integration/r1-nope", "--kind", "look", "--verdict", "PASS"); code != 3 {
		t.Errorf("branch nowhere: exit %d, want 3", code)
	}
	for _, verb := range []string{"scope", "brief", "depth", "package"} {
		if code, out, errs := rotaIn(t, dir, "review", verb, "origin/main"); code != 1 {
			t.Errorf("%s base refusal: %d %s %s", verb, code, out, errs)
		}
	}
	gittest.Run(t, dir, "branch", "integration/r1-ui", "main")
	if code, out, errs := rotaIn(t, dir, "review", "scope", "integration/r1-ui", "--json"); code != 0 || data(t, out)["commitCount"] != float64(0) {
		t.Errorf("local branch must win: %d %s %s", code, out, errs)
	}
}

// verdict route reads the project config through the invocation memo: the
// verdict lookup and the routing reuse the preflight load (#3503).
func TestVerdictRouteLoadsConfigOnce(t *testing.T) {
	dir := verdictRepo(t)
	if code, _, _ := rotaIn(t, dir, "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--json"); code != 0 {
		t.Fatalf("add: %d", code)
	}
	calls := 0
	pinDir(t, dir, func(d *Deps) {
		inner := d.Config
		d.Config = func(root string) any { calls++; return inner(root) }
	})
	if code, _, _ := rotaIn(t, dir, "verdict", "route", "--for", "ship-review", "--json"); code != 0 {
		t.Fatalf("route: %d", code)
	}
	// Preflight and configuredBase (masking lookup, kept) each read once;
	// backendMode and route share the preflight memo and add none.
	if calls != 2 {
		t.Errorf("Config called %d times, want 2", calls)
	}
}
