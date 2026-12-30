package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/migrate"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/tracker"
)

// forge is a scripted gh/glab for the tracker verbs. Every test also puts a
// tripwire gh/glab first on PATH, so a call that escaped the fake fails.
type forge struct {
	calls  []string
	dirs   []string
	stdins []string
	answer func(name string, args []string) (string, string, int)
	found  bool
}

func useForge(t *testing.T, f *forge) *Deps {
	t.Helper()
	trip := t.TempDir()
	for _, cli := range []string{"gh", "glab"} {
		script := "#!/bin/sh\necho 'tripwire: real forge CLI reached from a test' >&2\nexit 99\n"
		if err := os.WriteFile(filepath.Join(trip, cli), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", trip+string(os.PathListSeparator)+os.Getenv("PATH"))
	if p, _ := exec.LookPath("gh"); p != filepath.Join(trip, "gh") {
		t.Fatalf("gh resolves to %q, not the tripwire", p)
	}
	f.found = true
	x := func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		f.calls = append(f.calls, cmd.Name+" "+strings.Join(cmd.Args, " "))
		f.dirs = append(f.dirs, cmd.Dir)
		f.stdins = append(f.stdins, string(cmd.Stdin))
		out, errs, code := "", "", 0
		if f.answer != nil {
			out, errs, code = f.answer(cmd.Name, cmd.Args)
		}
		return proc.Result{Stdout: out, Stderr: errs, ExitCode: code}, nil
	}
	look := func(name string) (string, error) {
		if !f.found {
			return "", exec.ErrNotFound
		}
		return "/fake/" + name, nil
	}
	d := testDeps()
	gitSeam := func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		return x(ctx, proc.Cmd{Name: "git", Args: args, Dir: dir})
	}
	d.TrackerOptions = []tracker.Option{tracker.WithExec(x, look), tracker.WithGit(gitSeam), func(c *tracker.CLI) { c.Sleep = func(time.Duration) {} }}
	return d
}

// trProject is a project dir with .rota/config.json holding cfg.
func trProject(t *testing.T, cfg string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

type trOut struct {
	code           int
	stdout, stderr string
}

func trRun(t *testing.T, dir, stdin string, args ...string) trOut {
	t.Helper()
	return trRunWith(t, testDeps(), dir, stdin, args...)
}

// trRunWith is trRun with the given deps.
func trRunWith(t *testing.T, d *Deps, dir, stdin string, args ...string) trOut {
	t.Helper()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	var so, se bytes.Buffer
	code := mainWith(d, args, strings.NewReader(stdin), &so, &se)
	return trOut{code, so.String(), se.String()}
}

func envelope(t *testing.T, s string) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, s)
	}
	return v
}

func TestTrackerCallPassthrough(t *testing.T) {
	f := &forge{answer: func(string, []string) (string, string, int) { return "[1]\nno newline", "note\n", 0 }}
	d := useForge(t, f)
	dir := trProject(t, `{"forge":{"provider":"github"}}`)

	o := trRunWith(t, d, dir, "", "tracker", "call", "--", "issue", "view", "3")
	if o.code != 0 || o.stdout != "[1]\nno newline" || o.stderr != "note\n" {
		t.Fatalf("text mode must pass output through unchanged: %+v", o)
	}
	if f.calls[0] != "gh issue view 3" {
		t.Fatalf("ran %q", f.calls[0])
	}

	o = trRunWith(t, d, dir, "", "tracker", "call", "--json", "--", "issue", "list")
	env := envelope(t, o.stdout)
	data := env["data"].(map[string]any)
	if o.code != 0 || env["ok"] != true || data["provider"] != "github" || data["exitCode"] != 0.0 ||
		data["stdout"] != "[1]\nno newline" || data["stderr"] != "note\n" || o.stderr != "" {
		t.Fatalf("json: %+v", o)
	}
	if f.calls[1] != "gh issue list --limit 1000" {
		t.Fatalf("list limit not injected: %q", f.calls[1])
	}
}

func TestTrackerCallFailures(t *testing.T) {
	dir := trProject(t, `{"forge":{"provider":"github"}}`)
	cases := []struct {
		name   string
		answer func(string, []string) (string, string, int)
		found  bool
		args   []string
		code   int
		has    string
	}{
		{"cli exits non-zero", func(string, []string) (string, string, int) { return "", "boom", 7 }, true,
			[]string{"--", "issue", "view", "9"}, 1, "gh exited 7"},
		{"rate limited", func(string, []string) (string, string, int) { return "", "secondary rate limit", 1 }, true,
			[]string{"--", "issue", "list"}, 6, "secondary rate limit"},
		{"not authenticated", func(string, []string) (string, string, int) { return "", "run gh auth login", 1 }, true,
			[]string{"--", "issue", "list"}, 5, "not authenticated"},
		{"cli missing", nil, false, []string{"--", "issue", "list"}, 5, "gh is not installed"},
		{"no cli args", nil, true, []string{"--"}, 2, "no CLI arguments"},
		{"bad provider", nil, true, []string{"--provider", "bitbucket", "--", "x"}, 2, "--provider"},
	}
	for _, c := range cases {
		f := &forge{answer: c.answer}
		d := useForge(t, f)
		f.found = c.found
		o := trRunWith(t, d, dir, "", append([]string{"tracker", "call"}, c.args...)...)
		if o.code != c.code || !strings.Contains(o.stderr, c.has) {
			t.Errorf("%s: exit %d, stderr %q; want %d with %q", c.name, o.code, o.stderr, c.code, c.has)
		}
	}
	// exit 1 carries the CLI's answer in data.exitCode.
	d := useForge(t, &forge{answer: func(string, []string) (string, string, int) { return "partial", "boom", 7 }})
	o := trRunWith(t, d, dir, "", "tracker", "call", "--json", "--", "issue", "view", "9")
	env := envelope(t, o.stdout)
	data, _ := env["data"].(map[string]any)
	if o.code != 1 || data["exitCode"] != 7.0 || data["stdout"] != "partial" {
		t.Fatalf("exit-1 data: %+v", o)
	}
}

func TestTrackerCallProviderAndRepo(t *testing.T) {
	f := &forge{answer: func(string, []string) (string, string, int) { return "[]", "", 0 }}
	d := useForge(t, f)
	dir := trProject(t, `{"forge":{"provider":"gitlab"}}`)
	sub := filepath.Join(dir, "svc")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".rota", "repos.json"), []byte(`{"repos":[{"name":"svc","path":"svc"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	trRunWith(t, d, dir, "", "tracker", "call", "--", "mr", "list")
	trRunWith(t, d, dir, "", "tracker", "call", "--provider", "github", "--", "pr", "list")
	trRunWith(t, d, dir, "", "tracker", "call", "--repo", "svc", "--", "issue", "view", "1")
	want := []string{"glab mr list --per-page 100", "gh pr list --limit 1000", "glab issue view 1"}
	for i, w := range want {
		if f.calls[i] != w {
			t.Errorf("call %d: %q, want %q", i, f.calls[i], w)
		}
	}
	real, _ := filepath.EvalSymlinks(sub)
	if f.dirs[2] != real {
		t.Errorf("--repo ran in %q, want %q", f.dirs[2], real)
	}
	// stdin reaches the CLI only when an argument takes it.
	trRunWith(t, d, dir, "body text", "tracker", "call", "--", "issue", "create", "-F", "-")
	trRunWith(t, d, dir, "body text", "tracker", "call", "--", "issue", "view", "1")
	if f.stdins[3] != "body text" || f.stdins[4] != "" {
		t.Errorf("stdins %q", f.stdins[3:])
	}
	if o := trRunWith(t, d, dir, "", "tracker", "call", "--repo", "nope", "--", "x"); o.code != 3 {
		t.Errorf("unknown --repo: %+v", o)
	}
}

func TestTrackerSuggestUpstream(t *testing.T) {
	// A confirmed pass is audited under .rota/ (B1), so the project needs one.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	ok := []string{"--confirm", "--confirm-note", "yes, file it"}
	body := filepath.Join(dir, "body.md")
	if err := os.WriteFile(body, []byte("learned this\r\nand that\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	created := func(name string, args []string) (string, string, int) {
		if args[0] == "auth" {
			return "", "", 0
		}
		return "https://github.com/l4ci/rota/issues/123\n", "", 0
	}

	f := &forge{answer: created}
	d := useForge(t, f)
	t.Setenv("ROTA_UPSTREAM_REPO", "")
	o := trRunWith(t, d, dir, "", append([]string{"tracker", "suggest-upstream", "--json", "--title", "A learning", "--body-file", body}, ok...)...)
	env := envelope(t, o.stdout)
	data := env["data"].(map[string]any)
	if o.code != 0 || data["url"] != "https://github.com/l4ci/rota/issues/123" || data["number"] != 123.0 ||
		data["upstreamRepo"] != "l4ci/rota" || data["changed"] != true {
		t.Fatalf("%+v", o)
	}
	if strings.Join(f.calls, "|") != "gh auth status|gh issue create -R l4ci/rota -t A learning -F -" {
		t.Fatalf("calls %q", f.calls)
	}
	// The old helper read the body with $(cat): trailing newlines go, CR stays.
	if f.stdins[1] != "learned this\r\nand that" {
		t.Fatalf("body %q", f.stdins[1])
	}

	// $ROTA_UPSTREAM_REPO, then --upstream-repo, wins over the default; - reads stdin.
	f = &forge{answer: created}
	d = useForge(t, f)
	t.Setenv("ROTA_UPSTREAM_REPO", "env/repo")
	trRunWith(t, d, dir, "from stdin", append([]string{"tracker", "suggest-upstream", "--title", "T", "--body-file", "-"}, ok...)...)
	o = trRunWith(t, d, dir, "x", append([]string{"tracker", "suggest-upstream", "--title", "T", "--body-file", "-", "--upstream-repo", "flag/repo"}, ok...)...)
	if !strings.Contains(f.calls[1], "-R env/repo") || !strings.Contains(f.calls[3], "-R flag/repo") || f.stdins[1] != "from stdin" {
		t.Fatalf("calls %q stdins %q", f.calls, f.stdins)
	}
	if o.stdout != "https://github.com/l4ci/rota/issues/123\n" {
		t.Fatalf("text output %q", o.stdout)
	}

	t.Setenv("ROTA_UPSTREAM_REPO", "")
	for _, c := range []struct {
		name   string
		answer func(string, []string) (string, string, int)
		found  bool
		args   []string
		code   int
		has    string
	}{
		{"no title", created, true, []string{"--body-file", body}, 2, "--title is required"},
		{"no body", created, true, []string{"--title", "T"}, 2, "--body-file is required"},
		{"unreadable body", created, true, []string{"--title", "T", "--body-file", filepath.Join(dir, "nope")}, 2, "--body-file"},
		{"no confirm", created, true, []string{"--title", "T", "--body-file", body}, 4, "manual gate 'public-filing' is not cleared"},
		{"confirm without note", created, true, []string{"--title", "T", "--body-file", body, "--confirm"}, 2, "--confirm-note"},
		{"note without confirm", created, true, []string{"--title", "T", "--body-file", body, "--confirm-note", "yes"}, 2, "--confirm-note"},
		{"gh missing", created, false, []string{"--title", "T", "--body-file", body}, 5, "https://github.com/l4ci/rota/issues/new"},
		{"not authed", func(string, []string) (string, string, int) { return "", "not logged in", 1 }, true,
			[]string{"--title", "T", "--body-file", body}, 5, "https://github.com/l4ci/rota/issues/new"},
		{"create fails", func(_ string, args []string) (string, string, int) {
			if args[0] == "auth" {
				return "", "", 0
			}
			return "", "HTTP 422", 1
		}, true, []string{"--title", "T", "--body-file", body}, 5, "HTTP 422"},
	} {
		f := &forge{answer: c.answer}
		d = useForge(t, f)
		f.found = c.found
		args := c.args
		if c.code == 5 {
			args = append(append([]string{}, args...), ok...)
		}
		o := trRunWith(t, d, dir, "", append([]string{"tracker", "suggest-upstream"}, args...)...)
		if c.code == 4 && len(f.calls) != 0 {
			t.Errorf("%s: gh ran before the gate refused: %q", c.name, f.calls)
		}
		if o.code != c.code || !strings.Contains(o.stderr, c.has) {
			t.Errorf("%s: exit %d, stderr %q; want %d with %q", c.name, o.code, o.stderr, c.code, c.has)
		}
	}
}

// Deps.NewTracker and MigrateTracker build through the same recipe, so a fake
// executor in TrackerOptions reaches both.
func TestDepsTrackersUseTrackerOptions(t *testing.T) {
	var calls int
	x := func(context.Context, proc.Cmd) (proc.Result, error) {
		calls++
		return proc.Result{Stdout: "[]"}, nil
	}
	d := defaultDeps()
	d.TrackerOptions = []tracker.Option{tracker.WithExec(x, func(n string) (string, error) { return "/fake/" + n, nil })}
	cfg, _ := jsonx.Decode([]byte(`{"forge":{"provider": "github"}, "issues":{"source": "github"}}`))
	tr, err := d.NewTracker(context.Background(), t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.List(context.Background(), tracker.ListFilter{}); err != nil || calls == 0 {
		t.Fatalf("NewTracker ignored TrackerOptions: calls=%d err=%v", calls, err)
	}
	calls = 0
	mt, err := d.MigrateTracker(context.Background(), t.TempDir(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mt.List(context.Background(), tracker.ListFilter{}); err != nil || calls == 0 {
		t.Fatalf("MigrateTracker ignored TrackerOptions: calls=%d err=%v", calls, err)
	}
}

// An invalid issues.source is a corrupt config: the tracker verbs exit 70
// rather than quietly reading it as file.
func TestTrackerVerbsInvalidSourceExit70(t *testing.T) {
	root := issuesRepo(t, "https://github.com/o/r.git")
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"issues": {"source": "isssues"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, argv := range [][]string{
		{"tracker", "call", "--", "issue", "list"},
		{"issues", "provider"},
	} {
		code, env, stderr := rotaRun(t, append([]string{"--json", "-C", root}, argv...)...)
		if code != ExitInternal || env["ok"] != false || !strings.Contains(stderr, "invalid issues.source") {
			t.Errorf("%v: code=%d env=%v stderr=%s", argv, code, env, stderr)
		}
	}
}

// MigrateTracker acts on forge.provider and issues.source, so it fails on an
// invalid one instead of defaulting it.
func TestMigrateTrackerInvalidConfig(t *testing.T) {
	d := defaultDeps()
	for _, raw := range []string{`{"issues":{"source":"isssues"}}`, `{"forge":{"provider":"bitbucket"}}`} {
		cfg, _ := jsonx.Decode([]byte(raw))
		if _, err := d.MigrateTracker(context.Background(), t.TempDir(), cfg); !tracker.IsKind(err, tracker.KindInternal) {
			t.Errorf("%s: err = %v, want KindInternal", raw, err)
		}
	}
}

// A coded error wrapped by fmt.Errorf reaches trackerErr unchanged by
// exitmap.Translate, so it is not itself an *Error; its code must survive.
func TestTrackerErrKeepsCodeOfWrappedCodedError(t *testing.T) {
	wrapped := fmt.Errorf("listing labels: %w", Refused("blocked"))
	got := trackerErr(wrapped)
	if got == nil || got.Exit != ExitRefused {
		t.Fatalf("trackerErr(wrapped refused) = %+v, want exit %d", got, ExitRefused)
	}
}

// A failure that is not the tracker's keeps its own exit: the user's
// unreadable file is 5 and a busy lock is 6, never a rota bug (#4837).
func TestTrackerErrClassifiesUnreadableAndLock(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"unreadable":   {fsio.Unreadable(errors.New("/c/connections.json does not parse")), ExitUnavailable},
		"link refused": {fmt.Errorf("writing: %w", fsio.ErrLinkRefused), ExitUnavailable},
		"busy lock":    {fmt.Errorf("moving secrets: %w", fsio.ErrLockTimeout), ExitRetry},
		"unavailable":  {tracker.Unavailable("no gh"), ExitUnavailable},
		"rate limited": {&tracker.Error{Kind: tracker.KindRateLimited, Message: "slow down"}, ExitRetry},
		"not found":    {&tracker.Error{Kind: tracker.KindNotFound, Message: "no issue"}, ExitResolution},
		"internal":     {&tracker.Error{Kind: tracker.KindInternal, Message: "bad dir"}, ExitInternal},
		"unclassified": {errors.New("boom"), ExitInternal},
	} {
		if got := trackerErr(tc.err); got.Exit != tc.want {
			t.Errorf("%s: exit %d, want %d (%s)", name, got.Exit, tc.want, got.Message)
		}
	}
}

// The same through a verb: a corrupt connections file on a Jira project is
// refused naming the file (#4837).
func TestTrackerVerbCorruptConnectionsExits5(t *testing.T) {
	root := issuesRepo(t, "https://github.com/o/r.git")
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"issues":{"source":"jira","connection":"c","jira":{"project":"KEY"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("ROTA_CONFIG_DIR", dir)
	if err := os.WriteFile(connections.Path(dir), []byte("{trunc"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := rotaRun(t, "--json", "-C", root, "labels", "sync")
	if code != ExitUnavailable || !strings.Contains(stderr, connections.Path(dir)) {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
}

// A milestone ID something else holds on the tracker is a refusal, not an
// internal error, and says whether the run had already written.
func TestMigrateIssuesHeldMilestoneIsRefused(t *testing.T) {
	res, err := migrateIssuesFail(&migrate.Result{Changed: true}, &backlog.RefusedError{BlockedBy: "ambiguous", Msg: "M01 is held", Hint: "rename it"})
	var e *Error
	if !errors.As(err, &e) || e.Exit != ExitRefused || e.Hint != "rename it" {
		t.Fatalf("err = %v, want exit %d with the hint", err, ExitRefused)
	}
	if d, _ := res.Data.(*jsonx.Object); d == nil || issueGet(d, "blockedBy") != "ambiguous" || issueGet(d, "changed") != true {
		t.Errorf("data = %v", res.Data)
	}
}

// A migration stopped by a busy connection lock is a retry (#4837).
func TestMigrateIssuesBusyLockIsRetry(t *testing.T) {
	_, err := migrateIssuesFail(&migrate.Result{Total: 2}, &tracker.Error{Kind: tracker.KindBusy, Message: "lock timeout"})
	var e *Error
	if !errors.As(err, &e) || e.Exit != ExitRetry {
		t.Fatalf("err = %v, want exit %d", err, ExitRetry)
	}
}
