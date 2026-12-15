package doctor

import (
	"context"
	"errors"
	"fmt"
	_ "github.com/l4ci/rota/internal/testiso"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/repoconfig"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/stalebin"
	"github.com/l4ci/rota/internal/tracker"
)

func TestTestLockRosterTable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		slots, roster int
		status, hint  string
	}{
		{"no project", 0, 0, "", ""},
		{"missing round", 1, 0, Pass, ""},
		{"single slot", 1, 1, Pass, ""},
		{"two slots serialized", 1, 2, Warn, "rota config set --global test.slots <n>"},
		{"five slots serialized", 1, 5, Warn, "rota config set --global test.slots <n>"},
		{"width two", 2, 5, Pass, ""},
		{"width three", 3, 2, Pass, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{}
			rep := Run(context.Background(), Input{
				Exec: f.exec, Look: f.look,
				TestSlots: tc.slots, RoundRosterSize: tc.roster,
				SmokeShards: 4, SmokeShardsSource: "default for 8 cores",
			})
			c := statusOf(rep, "test")
			if c.Status != tc.status || c.Hint != tc.hint {
				t.Fatalf("test check = %+v; want status %q, hint %q", c, tc.status, tc.hint)
			}
			if tc.status == "" {
				if c.Name != "" {
					t.Errorf("unexpected test check: %+v", c)
				}
				return
			}
			want := fmt.Sprintf("test lock width %d; smoke shards 4 (default for 8 cores)", tc.slots)
			if !strings.Contains(c.Detail, want) {
				t.Errorf("detail = %q, want %q", c.Detail, want)
			}
			if tc.status == Warn && !strings.Contains(c.Detail, fmt.Sprintf("round roster has %d slots", tc.roster)) {
				t.Errorf("warning does not explain roster size: %q", c.Detail)
			}
		})
	}
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// fake answers by "<tool> <args>" prefix; a tool missing from have is not on PATH.
// Result keeps the tests short.
type Result = proc.Result

type fake struct {
	have  map[string]bool
	reply map[string]Result // key: tool + " " + joined args
	envs  []string          // CLAUDE_CONFIG_DIR values seen by herdr integration status
}

func (f *fake) look(name string) (string, bool) { return "/fake/" + name, f.have[name] }

func (f *fake) exec(_ context.Context, c proc.Cmd) (Result, error) {
	tool := filepath.Base(c.Name)
	for _, e := range c.Env {
		if v, ok := strings.CutPrefix(e, "CLAUDE_CONFIG_DIR="); ok {
			f.envs = append(f.envs, v)
		}
	}
	if r, ok := f.reply[tool+" "+strings.Join(c.Args, " ")]; ok {
		return r, nil
	}
	return Result{ExitCode: 1}, nil
}

func statusOf(r Report, name string) Check {
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	return Check{}
}

func TestRunTable(t *testing.T) {
	home := t.TempDir()
	good := filepath.Join(home, "good")
	os.MkdirAll(good, 0o755)
	os.WriteFile(filepath.Join(good, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"t"}}`), 0o600)
	notoken := filepath.Join(home, "notoken")
	os.MkdirAll(notoken, 0o755)
	os.WriteFile(filepath.Join(notoken, ".credentials.json"), []byte("{}"), 0o600)
	nocred := filepath.Join(home, "nocred")
	os.MkdirAll(nocred, 0o755)
	cur, miss := fixture(t, "integration_status_current.txt"), fixture(t, "integration_status_missing.txt")

	all := map[string]bool{"git": true, "jq": true, "herdr": true, "tmux": true, "gh": true, "glab": true}
	base := map[string]Result{
		"git check-ignore -q .worktrees/x": {},
		"git remote get-url origin":        {Stdout: "git@github.com:a/b.git\n"},
		"gh auth status":                   {},
		"glab auth status":                 {},
		"herdr --version":                  {Stdout: "herdr 0.9.3\n"},
		"herdr integration status":         {Stdout: cur},
	}
	with := func(over map[string]Result) map[string]Result {
		m := map[string]Result{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range over {
			m[k] = v
		}
		return m
	}
	noRemote := map[string]Result{"git remote get-url origin": {ExitCode: 2}}
	without := func(names ...string) map[string]bool {
		m := map[string]bool{}
		for k := range all {
			m[k] = true
		}
		for _, n := range names {
			delete(m, n)
		}
		return m
	}
	herdrIn := Input{Dispatch: "herdr", RoundHost: host.Herdr, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}}
	inHerdr := Input{Dispatch: "subagent", RoundHost: host.Herdr, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}}

	for _, tc := range []struct {
		name   string
		in     Input
		have   map[string]bool
		reply  map[string]Result
		check  string
		status string
		detail string // substring
		hint   string // substring
	}{
		{"git ok", Input{}, all, with(nil), "git", Pass, "gitignored", ""},
		{"git missing", Input{}, without("git"), with(nil), "git", Fail, "not found", "install git"},
		{"jq ok", Input{}, all, with(nil), "jq", Pass, "on PATH", ""},
		{"jq missing", Input{}, without("jq"), with(nil), "jq", Fail, "jq not found", "install jq"},
		{"worktrees not ignored", Input{}, all, with(map[string]Result{"git check-ignore -q .worktrees/x": {ExitCode: 1}}), "git", Fail, "not gitignored", "rota init"},
		{"not a repo", Input{}, all, with(map[string]Result{"git check-ignore -q .worktrees/x": {ExitCode: 128}}), "git", Fail, "not inside", "git init"},

		{"host subagent skips", Input{}, all, with(nil), "host", Skip, "subagent", ""},
		{"host herdr ok", herdrIn, all, with(nil), "host", Pass, "herdr 0.9.3", ""},
		{"host herdr 0.8", herdrIn, all, with(map[string]Result{"herdr --version": {Stdout: "herdr 0.8.2"}}), "host", Fail, "herdr 0.8.2, need 0.9.x", "0.9.x"},
		{"host herdr 0.10", herdrIn, all, with(map[string]Result{"herdr --version": {Stdout: "herdr 0.10.0"}}), "host", Fail, "need 0.9.x", ""},
		{"host herdr garbage", herdrIn, all, with(map[string]Result{"herdr --version": {Stdout: "??"}}), "host", Fail, "unreadable", ""},
		{"host herdr missing", herdrIn, without("herdr"), with(nil), "host", Fail, "not found", ""},
		{"host tmux ok", Input{Dispatch: "tmux", RoundHost: host.Tmux}, all, with(nil), "host", Pass, "tmux", ""},
		{"host tmux missing", Input{Dispatch: "tmux", RoundHost: host.Tmux}, without("tmux"), with(nil), "host", Fail, "tmux not found", "install tmux"},

		{"host detects herdr in a pane", inHerdr, all, with(nil), "host", Pass, "herdr 0.9.3", ""},
		{"host detects herdr when dispatch is unset", Input{RoundHost: host.Herdr}, all, with(nil), "host", Pass, "herdr 0.9.3", ""},
		{"host reads the recorded round host with no pane env", Input{Dispatch: "subagent", RoundHost: host.Herdr}, all, with(nil), "host", Pass, "herdr 0.9.3", ""},
		{"host recorded solo beats a tmux pane", Input{Dispatch: "tmux", RegistrySolo: true, RoundHost: host.Solo}, all, with(nil), "host", Skip, "solo", ""},

		{"tracker github ok", Input{}, all, with(nil), "tracker", Pass, "gh authenticated", ""},
		{"tracker gh unauthenticated", Input{}, all, with(map[string]Result{"gh auth status": {ExitCode: 1}}), "tracker", Fail, "not authenticated", "gh auth login"},
		{"tracker gh missing", Input{}, without("gh"), with(nil), "tracker", Fail, "gh not found", ""},
		{"tracker gitlab", Input{}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "https://gitlab.com/a/b"}}), "tracker", Pass, "glab", ""},
		{"tracker no remote", Input{}, all, with(map[string]Result{"git remote get-url origin": {ExitCode: 2}}), "tracker", Skip, "no origin", ""},
		{"tracker config fallback", Input{Tracker: tracker.Settings{Provider: "gitlab"}}, all, with(map[string]Result{"git remote get-url origin": {ExitCode: 2}}), "tracker", Pass, "glab", ""},

		{"tracker unknown host assumes github", Input{}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "https://git.example.com/a/b"}}), "tracker", Pass, "gh authenticated (forge github (assumed: origin https://git.example.com/a/b names no forge))", ""},

		// the tracker line reports the forge and the issue source (#797)
		{"tracker github origin, file issues", Input{Tracker: tracker.Settings{Source: "file"}}, all, with(nil), "tracker", Pass, "gh authenticated (forge github (from origin), issues file)", ""},
		{"tracker no remote is local", Input{Tracker: tracker.Settings{Source: "file"}}, all, with(noRemote), "tracker", Skip, "forge local (no origin remote), issues file", ""},
		{"tracker no remote and github source fails", Input{Tracker: tracker.Settings{Source: "github"}}, all, with(noRemote), "tracker", Fail, "issues.source is github but the forge is local", "forge.provider github"},
		{"tracker gitlab origin and github source fails", Input{Tracker: tracker.Settings{Source: "github"}}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "https://gitlab.com/a/b"}}), "tracker", Fail, "issues.source is github but the forge is gitlab", "issues.source gitlab"},
		{"tracker matching github source", Input{Tracker: tracker.Settings{Source: "github"}}, all, with(nil), "tracker", Pass, "forge github (from origin), issues github", ""},
		{"tracker matching gitlab source", Input{Tracker: tracker.Settings{Source: "gitlab"}}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "git@gitlab.example.org:a/b.git"}}), "tracker", Pass, "issues gitlab", ""},
		{"tracker explicit provider beats a silent origin", Input{Tracker: tracker.Settings{Source: "github", Provider: "github"}}, all, with(noRemote), "tracker", Pass, "forge github (forge.provider), issues github", ""},
		{"tracker explicit local", Input{Tracker: tracker.Settings{Source: "file", Provider: "local"}}, all, with(nil), "tracker", Skip, "forge local (forge.provider)", ""},
		{"tracker jira issues on a github forge", Input{Tracker: tracker.Settings{Source: "jira", JiraProject: "PROJ", Connection: "work"}}, all, with(nil), "tracker", Pass, "forge github (from origin), issues jira", ""},
		{"tracker linear issues on a github forge", Input{Tracker: tracker.Settings{Source: "linear", LinearTeam: "ENG", Connection: "work"}}, all, with(nil), "tracker", Pass, "forge github (from origin), issues linear", ""},
		{"tracker itsaplan issues on a github forge", Input{Tracker: tracker.Settings{Source: "itsaplan", ItsaplanProject: "MKT", Connection: "plan"}}, all, with(nil), "tracker", Pass, "forge github (from origin), issues itsaplan", ""},
		{"tracker unknown host and gitlab source fails", Input{Tracker: tracker.Settings{Source: "gitlab"}}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "https://git.example.com/a/b"}}), "tracker", Fail, "the forge is github: forge github (assumed: origin", "forge.provider gitlab"},
		{"tracker forge source needs no match", Input{Tracker: tracker.Settings{Source: "forge"}}, all, with(map[string]Result{"git remote get-url origin": {Stdout: "https://gitlab.com/a/b"}}), "tracker", Pass, "issues forge", ""},
		{"tracker legacy keys are named", Input{Tracker: tracker.Settings{Source: "issues"}}, all, with(nil), "tracker", Pass, "rota migrate source", ""},
		{"tracker invalid config fails", Input{SourceProblem: "invalid issues.source 'svn'"}, all, with(nil), "tracker", Fail, "invalid issues.source", "rota config set"},
		{"tracker outside a project says the forge", Input{}, all, with(noRemote), "tracker", Skip, "forge local", ""},

		{"accounts none", Input{}, all, with(nil), "accounts", Skip, "no accounts", ""},
		{"accounts ok", Input{Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}}, all, with(nil), "accounts", Pass, "1 accounts", ""},
		{"accounts tilde", Input{Home: home, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: "~/good"}}}, all, with(nil), "accounts", Pass, "", ""},
		{"accounts no dir", Input{Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: filepath.Join(home, "gone")}}}, all, with(nil), "accounts", Fail, "does not exist", "claude /login"},
		{"accounts no creds", Input{Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: nocred}}}, all, with(nil), "accounts", Fail, "no credentials file", "CLAUDE_CONFIG_DIR="},
		{"accounts no access token", Input{Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: notoken}}}, all, with(nil), "accounts", Fail, "no access token", "CLAUDE_CONFIG_DIR="},
		{"accounts no configDir", Input{Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: ""}}}, all, with(nil), "accounts", Fail, "no dir", "round.accounts"},

		{"hook ok", herdrIn, all, with(nil), "hook", Pass, "a: current", ""},
		{"hook not installed", herdrIn, all, with(map[string]Result{"herdr integration status": {Stdout: miss}}), "hook", Fail, "a: not installed", "herdr integration install claude"},
		{"hook status errors", herdrIn, all, with(map[string]Result{"herdr integration status": {ExitCode: 1}}), "hook", Fail, "status failed", "herdr integration install claude"},
		{"hook runs for a detected herdr pane", inHerdr, all, with(nil), "hook", Pass, "a: current", ""},
		{"hook skips for detected tmux", Input{Dispatch: "subagent", RoundHost: host.Tmux, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}}, all, with(nil), "hook", Skip, "not herdr", ""},
		{"hook skips off herdr", Input{Dispatch: "tmux", Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}}, all, with(nil), "hook", Skip, "not herdr", ""},
		{"hook skips without accounts", Input{Dispatch: "herdr", RoundHost: host.Herdr}, all, with(nil), "hook", Skip, "no accounts", ""},
		{"hook skips an account without a dir", Input{Dispatch: "herdr", RoundHost: host.Herdr, Accounts: []config.Account{{Kind: config.KindClaude, Name: "nodir"}}}, all, with(nil), "hook", Skip, "has a dir", ""},
		{"hook leaves a dirless account out of the probe", Input{Dispatch: "herdr", RoundHost: host.Herdr, Accounts: []config.Account{{Kind: config.KindClaude, Name: "nodir"}, {Kind: config.KindClaude, Name: "a", Dir: good}}}, all, with(nil), "hook", Pass, "a: current", ""},
		{"hook skips without herdr", herdrIn, without("herdr"), with(nil), "hook", Skip, "see host", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{have: tc.have, reply: tc.reply}
			in := tc.in
			in.Exec, in.Look = f.exec, f.look
			c := statusOf(Run(context.Background(), in), tc.check)
			if c.Status != tc.status {
				t.Fatalf("status %q, want %q (%+v)", c.Status, tc.status, c)
			}
			if !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("detail %q lacks %q", c.Detail, tc.detail)
			}
			if tc.status == Fail && c.Hint == "" {
				t.Error("a fail carries a hint")
			}
			if !strings.Contains(c.Hint, tc.hint) {
				t.Errorf("hint %q lacks %q", c.Hint, tc.hint)
			}
		})
	}
}

func TestHookRunsPerAccountWithItsConfigDir(t *testing.T) {
	d := t.TempDir()
	f := &fake{have: map[string]bool{"herdr": true}, reply: map[string]Result{
		"herdr integration status": {Stdout: fixture(t, "integration_status_current.txt")},
	}}
	in := Input{Dispatch: "herdr", RoundHost: host.Herdr, Home: d, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: "~/one"}, {Kind: config.KindClaude, Name: "b", Dir: "/two"}}, Exec: f.exec, Look: f.look}
	c := statusOf(Run(context.Background(), in), "hook")
	if c.Status != Pass {
		t.Fatalf("%+v", c)
	}
	want := []string{filepath.Join(d, "one"), "/two"}
	if strings.Join(f.envs, "|") != strings.Join(want, "|") {
		t.Errorf("config dirs %v, want %v", f.envs, want)
	}
}

func TestAccountsWarnsWhenTheOrchestratorDirIsNotListed(t *testing.T) {
	home := t.TempDir()
	good := filepath.Join(home, "good")
	if err := os.MkdirAll(good, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(good, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"t"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{}
	in := Input{Home: home, OrchestratorConfigDir: "/orch", Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: good}}, Exec: f.exec, Look: f.look}
	c := statusOf(Run(context.Background(), in), "accounts")
	if c.Status != Warn || !strings.Contains(c.Detail, "/orch") {
		t.Fatalf("%+v", c)
	}
	in.Accounts = nil
	if c := statusOf(Run(context.Background(), in), "accounts"); c.Status != Skip {
		t.Fatalf("%+v", c)
	}
}

func TestAccountsFailsForABrokenAccountBesideTheOrchestratorDirMismatch(t *testing.T) {
	home := t.TempDir()
	f := &fake{}
	in := Input{Home: home, OrchestratorConfigDir: "/orch", Accounts: []config.Account{{Kind: config.KindClaude, Name: "broken", Dir: filepath.Join(home, "gone")}}, Exec: f.exec, Look: f.look}
	c := statusOf(Run(context.Background(), in), "accounts")
	if c.Status != Fail || !strings.Contains(c.Detail, "broken: dir ") || !strings.Contains(c.Detail, "does not exist") {
		t.Fatalf("want a failure naming the account: %+v", c)
	}
	if !strings.Contains(c.Detail, "CLAUDE_CONFIG_DIR=/orch, which is not in round.accounts") {
		t.Errorf("detail %q lacks the mismatch", c.Detail)
	}
	if !strings.Contains(c.Hint, "claude /login") {
		t.Errorf("hint %q lacks the account fix", c.Hint)
	}
}

func TestOrderAndOK(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look})
	var names []string
	for _, c := range r.Checks {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "git,jq,host,tracker,accounts,hook,statusline,stop-hook,guard-hook,switch,skills,codex,opencode" {
		t.Errorf("order %s", got)
	}
	if r.OK() {
		t.Error("git is missing, so the report is not OK")
	}
	if !(Report{Checks: []Check{{Status: Pass}, {Status: Skip}}}).OK() {
		t.Error("pass and skip are OK")
	}
}

func TestDiskCheck(t *testing.T) {
	const gib = 1 << 30
	left := []string{"3 leaked temp dirs under /tmp (1.2 GiB)"}
	for _, tc := range []struct {
		name   string
		in     Input
		status string // "" = no disk line
		detail string
		hint   string
	}{
		{"low free space warns", Input{Disk: &Disk{Path: "/tmp", Free: 3 * gib, Total: 75 * gib}, MinFreeDiskPercent: 10, ScanLeftovers: func() ([]string, []string) { return left, nil }}, Warn, "3.0 GiB free (4.0%), under the 10% threshold", "3 leaked temp dirs"},
		{"share just under the threshold does not round up to it", Input{Disk: &Disk{Path: "/tmp", Free: 46, Total: 1000}, MinFreeDiskPercent: 5}, Warn, "(4.6%), under the 5% threshold", "doctor.minFreeDiskPercent"},
		{"low space with nothing to reclaim still warns", Input{Disk: &Disk{Path: "/tmp", Free: 3 * gib, Total: 75 * gib}, MinFreeDiskPercent: 10}, Warn, "/tmp has", "doctor.minFreeDiskPercent"},
		{"enough space is silent", Input{Disk: &Disk{Path: "/tmp", Free: 30 * gib, Total: 75 * gib}, MinFreeDiskPercent: 10, ScanLeftovers: func() ([]string, []string) { t.Error("leftovers scanned with enough space"); return left, nil }}, "", "", ""},
		{"threshold 0 turns it off", Input{Disk: &Disk{Path: "/tmp", Free: 1, Total: 75 * gib}}, "", "", ""},
		{"unreadable disk is silent", Input{MinFreeDiskPercent: 10}, "", "", ""},
	} {
		in := tc.in
		f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
		in.Exec, in.Look = f.exec, f.look
		var got *Check
		rep := Run(context.Background(), in)
		for i := range rep.Checks {
			if rep.Checks[i].Name == "disk" {
				got = &rep.Checks[i]
			}
		}
		if tc.status == "" {
			if got != nil {
				t.Errorf("%s: unexpected disk check %+v", tc.name, *got)
			}
			continue
		}
		if got == nil || got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) || !strings.Contains(got.Hint, tc.hint) {
			t.Errorf("%s: got %+v", tc.name, got)
		}
	}
	if !(Report{Checks: []Check{{Status: Warn}}}).OK() {
		t.Error("a warning does not fail the report")
	}
}

func TestSkillsCheck(t *testing.T) {
	const bin = "aaaaaaaaaaaaaaaa"
	root := func(mod func(*skills.RootStatus)) skills.RootStatus {
		r := skills.RootStatus{Root: skills.Root{Path: "/h/.claude/skills", Agent: "claude", Scope: "user"},
			Installed: true, Version: "5.0.0", Digest: bin, Current: true}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	plugin := func(mod func(*skills.RootStatus)) skills.RootStatus {
		return root(func(r *skills.RootStatus) {
			r.Path, r.Version, r.Plugin = "/h/.claude/plugins/cache/rota/rota/5.0.0/skills", "5.0.0", true
			if mod != nil {
				mod(r)
			}
		})
	}
	const pluginHint = "run /rota:rota-install in Claude Code (binary to the plugin's version) or claude plugin update rota@rota"
	rep := func(roots ...skills.RootStatus) *skills.Report {
		return &skills.Report{Version: "5.0.0", Digest: bin, Roots: roots}
	}
	f := &fake{have: map[string]bool{}}
	for _, tc := range []struct {
		name   string
		in     *skills.Report
		status string
		detail string // substring
		hint   string
	}{
		{"nothing read", nil, Skip, "rota skills install", ""},
		{"not installed", rep(root(func(r *skills.RootStatus) { r.Installed = false })), Skip, "rota skills install", ""},
		{"current", rep(root(nil)), Pass, "match rota 5.0.0", ""},
		{"mismatch", rep(root(func(r *skills.RootStatus) { r.Version, r.Digest, r.Current = "4.5.0", "bbbb", false })), Fail, "skills 4.5.0, rota 5.0.0", "run: rota skills update"},
		{"dev build mismatch", func() *skills.Report {
			r := rep(root(func(r *skills.RootStatus) { r.Version, r.Digest, r.Current = "", "bbbbbbbbbbbbbbbbbbbb", false }))
			r.Version = ""
			return r
		}(), Fail, "skills bbbbbbbbbbbb, rota aaaaaaaaaaaa", "run: rota skills update"},
		{"stub current after a body-only release", rep(root(func(r *skills.RootStatus) { r.Mode, r.Version = "stub", "4.9.0" })), Pass, "match rota 5.0.0", ""},
		{"stub stale names the skill", rep(root(func(r *skills.RootStatus) {
			r.Mode, r.Current, r.Changed = "stub", false, []string{"rota-new (added)", "rota-work (stub changed)"}
		})), Fail, "changed: rota-new (added), rota-work (stub changed)", "run: rota skills update"},
		{"edited", rep(root(func(r *skills.RootStatus) { r.Edited = []string{"rota-work/SKILL.md"} })), Fail, "1 edited (rota-work/SKILL.md)", "run: rota skills update --overwrite"},
		{"unmanaged", rep(root(func(r *skills.RootStatus) { r.Unmanaged = []string{"rota-work/SKILL.md"} })), Fail, "1 unmanaged (rota-work/SKILL.md)", "move the unmanaged files aside, then run: rota skills update"},
		{"missing", rep(root(func(r *skills.RootStatus) { r.Missing = []string{"rota-work/SKILL.md", "rota-ship/SKILL.md"} })), Fail, "2 missing", "run: rota skills update"},
		{"second root only", rep(root(func(r *skills.RootStatus) { r.Installed = false }), root(func(r *skills.RootStatus) { r.Path = "/h/.agents/skills" })), Pass, "1 roots", ""},
		{"plugin current", rep(plugin(nil)), Pass, "1 roots match rota 5.0.0", ""},
		{"plugin stale", rep(plugin(func(r *skills.RootStatus) { r.Digest, r.Current = "bbbb", false })), Fail, "rota/5.0.0/skills (plugin)", pluginHint},
		{"plugin missing", rep(plugin(func(r *skills.RootStatus) { r.Missing = []string{"rota-work/SKILL.md"} })), Fail, "(plugin): 1 missing", pluginHint},
		{"plugin and manifest stale", rep(root(func(r *skills.RootStatus) { r.Current = false }), plugin(func(r *skills.RootStatus) { r.Current = false })), Fail, "(plugin)", "run: rota skills update; " + pluginHint},
	} {
		c := statusOf(Run(context.Background(), Input{Skills: tc.in, Exec: f.exec, Look: f.look}), "skills")
		if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || (tc.hint != "" && c.Hint != tc.hint) {
			t.Errorf("%s: %+v, want %s %q hint %q", tc.name, c, tc.status, tc.detail, tc.hint)
		}
		if tc.status == Fail && c.Hint == "" {
			t.Errorf("%s: a fail needs a hint", tc.name)
		}
	}
}

func TestSkillsCheckPluginExtras(t *testing.T) {
	const bin = "aaaaaaaaaaaaaaaa"
	f := &fake{have: map[string]bool{}}
	manifest := skills.RootStatus{Root: skills.Root{Path: "/h/.claude/skills", Agent: "claude", Scope: "user"}, Installed: true, Version: "5.0.0", Digest: bin, Current: true}
	plugin := skills.RootStatus{Root: skills.Root{Path: "/p/skills", Agent: "claude", Scope: "user", Plugin: true}}
	run := func(rep *skills.Report) Check {
		return statusOf(Run(context.Background(), Input{Skills: rep, Exec: f.exec, Look: f.look}), "skills")
	}
	warns := []string{"read /p/installed_plugins.json: permission denied"}
	if c := run(&skills.Report{Version: "5.0.0", Digest: bin, Roots: []skills.RootStatus{manifest}, Warnings: warns}); c.Status != Warn || !strings.Contains(c.Detail, "permission denied") || !strings.Contains(c.Detail, "1 roots match") || c.Hint == "" {
		t.Errorf("warning beside a passing root: %+v", c)
	}
	stale := manifest
	stale.Current, stale.Digest = false, "bbbb"
	if c := run(&skills.Report{Version: "5.0.0", Digest: bin, Roots: []skills.RootStatus{stale}, Warnings: warns}); c.Status != Fail || !strings.Contains(c.Detail, "permission denied") || c.Hint != "run: rota skills update" {
		t.Errorf("warning beside a failing root: %+v", c)
	}
	if c := run(&skills.Report{Version: "5.0.0", Digest: bin, Roots: []skills.RootStatus{plugin}}); c.Status != Skip || !strings.Contains(c.Detail, "claude plugin update rota@rota") || strings.Contains(c.Detail, "rota skills install") {
		t.Errorf("plugin recorded, dir missing: %+v", c)
	}
	if c := run(&skills.Report{Version: "5.0.0", Digest: bin, Roots: []skills.RootStatus{{Root: skills.Root{Path: "/h/.claude/skills"}}}}); c.Status != Skip || !strings.Contains(c.Detail, "rota skills install") {
		t.Errorf("nothing recorded: %+v", c)
	}
}

func TestCodexCheckResolvedHost(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dispatch string
		host     host.Kind
		home     Home
		status   string
		detail   string
		hint     string
	}{
		{"detected herdr requires integration", "subagent", host.Herdr, Home{"ben", "/h/ben"}, Fail,
			"ben: herdr integration not current", "CODEX_HOME=/h/ben herdr integration install codex"},
		{"unset dispatch detects herdr", "", host.Herdr, Home{"ben", "/h/ben"}, Fail,
			"ben: herdr integration not current", "CODEX_HOME=/h/ben herdr integration install codex"},
		{"recorded tmux skips integration", "herdr", host.Tmux, Home{"ben", "/h/ben"}, Pass,
			"homes checked: ben", ""},
		{"recorded herdr requires integration", "tmux", host.Herdr, Home{"ben", "/h/ben"}, Fail,
			"ben: herdr integration not current", "CODEX_HOME=/h/ben herdr integration install codex"},
		{"default home integration remains advisory", "subagent", host.Herdr, Home{}, Pass,
			"default home: herdr integration not current (run `herdr integration install codex` before a Codex worker)", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &codexFake{fake: fake{
				have: map[string]bool{"codex": true, "herdr": true},
				reply: map[string]Result{
					"codex --version":          {Stdout: "codex-cli 0.159.2\n"},
					"codex login status":       {},
					"herdr integration status": {Stdout: "codex: not installed (/x)\n"},
				},
			}}
			in := Input{Dispatch: tc.dispatch, RoundHost: tc.host, Kinds: codexIn([]Home{tc.home}, false), Exec: f.exec, Look: f.look}
			c := statusOf(Run(context.Background(), in), "codex")
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || c.Hint != tc.hint {
				t.Fatalf("%+v, want %s %q hint %q", c, tc.status, tc.detail, tc.hint)
			}
		})
	}
}

func TestCodexCheckHerdrMissing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		host   host.Kind
		home   Home
		status string
		detail string
		hint   string
	}{
		{"herdr host, no binary, named home", host.Herdr, Home{"ben", "/h/ben"}, Fail,
			"herdr not on PATH", "install herdr (see host)"},
		{"herdr host, no binary, default home stays advisory", host.Herdr, Home{}, Pass,
			"herdr not on PATH", ""},
		{"tmux host needs no herdr", host.Tmux, Home{"ben", "/h/ben"}, Pass,
			"homes checked: ben", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &codexFake{fake: fake{
				have: map[string]bool{"codex": true},
				reply: map[string]Result{
					"codex --version":    {Stdout: "codex-cli 0.159.2\n"},
					"codex login status": {},
				},
			}}
			in := Input{RoundHost: tc.host, Kinds: codexIn([]Home{tc.home}, false), Exec: f.exec, Look: f.look}
			c := statusOf(Run(context.Background(), in), "codex")
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || c.Hint != tc.hint {
				t.Fatalf("%+v, want %s %q hint %q", c, tc.status, tc.detail, tc.hint)
			}
		})
	}
}

func TestCodexCheck(t *testing.T) {
	// the claude fixtures carry a codex line of their own, so build these here
	codexCur := "claude: current (v10)\ncodex: current (v8) (/x)\n"
	homes := []Home{{"ben", "/h/ben"}, {"dana", "/h/dana"}}
	ver := Result{Stdout: "codex-cli 0.159.2\n"}
	for _, tc := range []struct {
		name   string
		have   []string
		host   host.Kind
		homes  []Home
		reply  map[string]Result
		status string
		detail string // substring
		hint   string
	}{
		{"skip: no codex, default home", nil, "herdr", []Home{{}}, nil, Skip, "no codex account in round.accounts", ""},
		{"pass: codex alone", []string{"codex"}, "", nil, map[string]Result{"codex --version": ver}, Pass, "codex 0.159.2; round.tiers.codex unset (optional)", ""},
		{"pass: default home logged in", []string{"codex", "herdr"}, "herdr", []Home{{}},
			map[string]Result{"codex --version": ver, "codex login status": {}, "herdr integration status": {Stdout: codexCur}},
			Pass, "homes checked: default home", ""},
		{"pass with a note: default home not logged in", []string{"codex"}, "", []Home{{}},
			map[string]Result{"codex --version": ver, "codex login status": {ExitCode: 1}},
			Pass, "default home: not logged in (run `codex login` before a Codex worker)", ""},
		{"fail: accounts but no codex", nil, "herdr", homes, nil, Fail, "codex not found on PATH", harness.CodexInstallHint},
		{"pass: version not in the output", []string{"codex"}, "", nil, map[string]Result{"codex --version": {Stdout: "hello"}}, Pass, "codex; round.tiers.codex unset", ""},
		{"fail: version command fails", []string{"codex"}, "", nil, map[string]Result{"codex --version": {ExitCode: 3, Stdout: "codex-cli 0.159.2"}}, Fail, "not runnable", harness.CodexInstallHint},
		{"pass: a newer codex", []string{"codex"}, "", nil, map[string]Result{"codex --version": {Stdout: "codex-cli 0.160.1"}}, Pass, "codex 0.160.1", ""},
		{"pass: logged in, herdr integration current", []string{"codex", "herdr"}, "herdr", homes,
			map[string]Result{"codex --version": ver, "codex login status": {}, "herdr integration status": {Stdout: codexCur}},
			Pass, "homes checked: ben, dana; round.tiers.codex unset (optional)", ""},
		{"fail: not logged in", []string{"codex", "herdr"}, "herdr", homes,
			map[string]Result{"codex --version": ver, "codex login status": {ExitCode: 1}, "herdr integration status": {Stdout: codexCur}},
			Fail, "ben: not logged in", "CODEX_HOME=/h/ben codex login"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			have := map[string]bool{}
			for _, n := range tc.have {
				have[n] = true
			}
			f := &codexFake{fake: fake{have: have, reply: tc.reply}}
			c := statusOf(Run(context.Background(), Input{RoundHost: tc.host, Kinds: codexIn(tc.homes, false), Exec: f.exec, Look: f.look}), "codex")
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) || c.Hint != tc.hint {
				t.Errorf("%+v, want %s %q hint %q", c, tc.status, tc.detail, tc.hint)
			}
			if tc.status == Fail && c.Hint == "" {
				t.Error("every fail has a hint")
			}
		})
	}
}

// A set codex tier map drops the "optional" note (#68).
func TestCodexCheckTiersSet(t *testing.T) {
	f := &codexFake{fake: fake{have: map[string]bool{"codex": true}, reply: map[string]Result{"codex --version": {Stdout: "codex-cli 0.159.2\n"}}}}
	c := statusOf(Run(context.Background(), Input{Kinds: codexIn([]Home{{}}, true), Exec: f.exec, Look: f.look}), "codex")
	if c.Status != Pass || strings.Contains(c.Detail, "round.tiers.codex") {
		t.Errorf("%+v", c)
	}
}

// With no tier set, the note names the models a worker starts with: the
// shipped defaults, or Codex's own default once all three are emptied (#1602).
func TestCodexCheckUnsetTiersNamesEffectiveModels(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models []string
		want   string
		not    string
	}{
		{"shipped defaults", []string{"light=gpt-6-luna", "standard=gpt-6.1-sol", "heavy=gpt-6-astra"}, "workers use light=gpt-6-luna, standard=gpt-6.1-sol, heavy=gpt-6-astra", "default model"},
		{"emptied", nil, "workers use Codex's default model", "gpt-6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &codexFake{fake: fake{have: map[string]bool{"codex": true}, reply: map[string]Result{"codex --version": {Stdout: "codex-cli 0.159.2\n"}}}}
			in := codexIn([]Home{{}}, false)
			k := in[harness.Codex]
			k.Models = tc.models
			in[harness.Codex] = k
			c := statusOf(Run(context.Background(), Input{Kinds: in, Exec: f.exec, Look: f.look}), "codex")
			if c.Status != Pass || !strings.Contains(c.Detail, tc.want) || strings.Contains(c.Detail, tc.not) {
				t.Errorf("%+v", c)
			}
		})
	}
}

// codexFake records the CODEX_HOME each call ran with.
type codexFake struct {
	fake
	homes []string
}

func (f *codexFake) exec(ctx context.Context, c proc.Cmd) (Result, error) {
	h := "-"
	for _, e := range c.Env {
		if v, ok := strings.CutPrefix(e, "CODEX_HOME="); ok {
			h = v
		}
	}
	f.homes = append(f.homes, filepath.Base(c.Name)+" "+strings.Join(c.Args, " ")+" @ "+h)
	return f.fake.exec(ctx, c)
}

// The version runs under the first account's home, and every configured
// account gets its own login call.
func TestCodexCheckUsesAccountHomes(t *testing.T) {
	f := &codexFake{fake: fake{
		have:  map[string]bool{"codex": true},
		reply: map[string]Result{"codex --version": {Stdout: "codex-cli 0.159.2"}, "codex login status": {}},
	}}
	homes := []Home{{"ben", "/h/ben"}, {"dana", "/h/dana"}}
	if c := statusOf(Run(context.Background(), Input{Kinds: codexIn(homes, false), Exec: f.exec, Look: f.look}), "codex"); c.Status != Pass {
		t.Fatalf("%+v", c)
	}
	want := "codex --version @ /h/ben|codex login status @ /h/ben|codex login status @ /h/dana"
	if got := strings.Join(f.homes, "|"); got != want {
		t.Errorf("calls %s, want %s", got, want)
	}
}

// orchFixture writes settings files under a project root and two config dirs.
type orchFixture struct {
	root, a, b string
}

func newOrch(t *testing.T) orchFixture {
	t.Helper()
	base := t.TempDir()
	return orchFixture{root: filepath.Join(base, "proj"), a: filepath.Join(base, "a"), b: filepath.Join(base, "b")}
}

func (o orchFixture) write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (o orchFixture) check(t *testing.T, have map[string]bool, name string) Check {
	t.Helper()
	f := &fake{have: have, reply: map[string]Result{}}
	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o.root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: o.b}}})
	return statusOf(r, name)
}

func TestOrchestratorChecksSkipOutsideProject(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look})
	for _, n := range []string{"statusline", "stop-hook"} {
		if c := statusOf(r, n); c.Status != Skip {
			t.Errorf("%s: %+v", n, c)
		}
	}
}

func TestStatuslineCheck(t *testing.T) {
	o := newOrch(t)
	if c := o.check(t, nil, "statusline"); c.Status != Skip {
		t.Fatalf("no settings file: %+v", c)
	}
	// Plain installed in the project, nothing user-level: both accounts see it.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"statusLine":{"type":"command","command":"rota statusline dump"}}`)
	if c := o.check(t, nil, "statusline"); c.Status != Pass {
		t.Fatalf("current: %+v", c)
	}
	// Wrapped counts as running the dump.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"statusLine":{"command":"rota statusline dump --then 'x'","rotaWrapped":"x"}}`)
	if c := o.check(t, nil, "statusline"); c.Status != Pass {
		t.Fatalf("wrapped: %+v", c)
	}
	// Hooks installed (so opted in) but no statusline dump: account a has its own
	// plain line, b has none. A partial install fails.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`)
	o.write(t, filepath.Join(o.a, "settings.json"), `{"statusLine":{"command":"~/bin/line.sh"}}`)
	c := o.check(t, nil, "statusline")
	if c.Status != Fail || c.Hint != "rota hook install --wrap-statusline" || !strings.Contains(c.Detail, o.a) || !strings.Contains(c.Detail, o.b+": no statusLine") {
		t.Fatalf("missing: %+v", c)
	}
	// Text that only mentions the dump, or names a longer subcommand, is not the dump.
	for _, cmd := range []string{"echo 'rota statusline dump'", "rota statusline dumpling"} {
		o.write(t, filepath.Join(o.root, ".claude", "settings.json"), `{"statusLine":{"command":`+strconv.Quote(cmd)+`}}`)
		if c := o.check(t, nil, "statusline"); c.Status != Fail || !strings.Contains(c.Detail, "does not run rota statusline dump") {
			t.Fatalf("%q: %+v", cmd, c)
		}
	}
	// A project-local entry outranks both user files.
	o.write(t, filepath.Join(o.root, ".claude", "settings.json"), `{"statusLine":{"command":"rota statusline dump"}}`)
	if c := o.check(t, nil, "statusline"); c.Status != Pass {
		t.Fatalf("project outranks user: %+v", c)
	}
	// An unparseable file fails and says which.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{nope`)
	if c := o.check(t, nil, "statusline"); c.Status != Fail || !strings.Contains(c.Detail, "settings.local.json") {
		t.Fatalf("broken: %+v", c)
	}
}

func TestStopHookCheck(t *testing.T) {
	o := newOrch(t)
	// Nothing installed is not a fault: the hooks are opt-in.
	c := o.check(t, map[string]bool{"rota": true}, "stop-hook")
	if c.Status != Skip || !strings.Contains(c.Detail, "opt-in") || !strings.Contains(c.Detail, "rota hook install") {
		t.Fatalf("not installed: %+v", c)
	}
	// Only Stop installed.
	o.write(t, filepath.Join(o.root, ".claude", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`)
	if c := o.check(t, map[string]bool{"rota": true}, "stop-hook"); c.Status != Fail || !strings.Contains(c.Detail, "SessionStart") || strings.Contains(c.Detail, "Stop and") {
		t.Fatalf("half: %+v", c)
	}
	// Both, spread over two scopes, resolving.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"rota hook session-start # rota-hook"}]}]}}`)
	if c := o.check(t, map[string]bool{"rota": true}, "stop-hook"); c.Status != Pass {
		t.Fatalf("current: %+v", c)
	}
	// Command that does not resolve.
	if c := o.check(t, nil, "stop-hook"); c.Status != Fail || !strings.Contains(c.Detail, "rota, which is not found") {
		t.Fatalf("unresolved: %+v", c)
	}
	// A user's own unmarked Stop hook is not ours.
	o2 := newOrch(t)
	o2.write(t, filepath.Join(o2.root, ".claude", "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop"}]}]}}`)
	if c := o2.check(t, map[string]bool{"rota": true}, "stop-hook"); c.Status != Skip {
		t.Fatalf("unmarked: %+v", c)
	}
}

// #5530: the Stop and guard hooks are judged per account, as statusline is.
// A hook in only one account's settings fails and names the other; switch
// fails too, since a usage switch would move work to the account without it.
func TestHookChecksPerAccount(t *testing.T) {
	have := map[string]bool{"rota": true}
	both := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"rota hook session-start # rota-hook"}]}],"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"rota hook guard # rota-hook"}]}]}}`
	o := newOrch(t)
	o.write(t, filepath.Join(o.a, "settings.json"), both)
	f := &fake{have: have, reply: map[string]Result{}}
	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o.root, SwitchOnUsage: true, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: o.b}}})
	for _, n := range []string{"stop-hook", "guard-hook", "switch"} {
		c := statusOf(r, n)
		if c.Status != Fail || !strings.Contains(c.Detail, "account b") || strings.Contains(c.Detail, "account a") {
			t.Errorf("%s: %+v", n, c)
		}
	}
	// Both accounts carrying the hooks passes.
	o.write(t, filepath.Join(o.b, "settings.json"), both)
	r = Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o.root, SwitchOnUsage: true, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: o.b}}})
	for _, n := range []string{"stop-hook", "guard-hook", "switch"} {
		if c := statusOf(r, n); c.Status != Pass {
			t.Errorf("both %s: %+v", n, c)
		}
	}
}

func TestGuardHookCheck(t *testing.T) {
	guard := `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"rota hook guard # rota-hook"}]}]}}`
	have := map[string]bool{"rota": true}
	o := newOrch(t)
	if c := o.check(t, have, "guard-hook"); c.Status != Skip || !strings.Contains(c.Detail, "opt-in") {
		t.Fatalf("not installed: %+v", c)
	}
	// Opted in through the Stop hook, but no guard (an install from before #702).
	o.write(t, filepath.Join(o.a, "settings.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`)
	if c := o.check(t, have, "guard-hook"); c.Status != Fail || !strings.Contains(c.Hint, "rota hook install --scope") {
		t.Fatalf("missing: %+v", c)
	}
	// An unreadable worker scope remains a diagnostic, not guard evidence.
	o.write(t, filepath.Join(o.b, "settings.json"), `{nope`)
	if c := o.check(t, have, "guard-hook"); c.Status != Fail || !strings.Contains(c.Detail, "cannot read "+filepath.Join(o.b, "settings.json")) {
		t.Fatalf("unreadable: %+v", c)
	}
	// Project-local alone does not reach a worker worktree.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), guard)
	if c := o.check(t, have, "guard-hook"); c.Status != Fail || !strings.Contains(c.Detail, "project-local") {
		t.Fatalf("local only: %+v", c)
	}
	// Project scope counts.
	o.write(t, filepath.Join(o.root, ".claude", "settings.json"), guard)
	if c := o.check(t, have, "guard-hook"); c.Status != Pass {
		t.Fatalf("project: %+v", c)
	}
	if c := o.check(t, nil, "guard-hook"); c.Status != Fail || !strings.Contains(c.Detail, "not found") {
		t.Fatalf("unresolved: %+v", c)
	}
	// User scope counts too.
	o2 := newOrch(t)
	o2.write(t, filepath.Join(o2.a, "settings.json"), guard)
	o2.write(t, filepath.Join(o2.b, "settings.json"), guard)
	if c := o2.check(t, have, "guard-hook"); c.Status != Pass {
		t.Fatalf("user: %+v", c)
	}
	// Codex workers are not guarded: warn.
	f := &fake{have: have, reply: map[string]Result{}}
	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o2.root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o2.a}, {Kind: config.KindClaude, Name: "b", Dir: o2.b}}, Kinds: codexIn([]Home{{}}, true)})
	if c := statusOf(r, "guard-hook"); c.Status != Warn || !strings.Contains(c.Detail, "Codex") {
		t.Fatalf("codex: %+v", c)
	}
	// #5218: Codex in use with no round.tiers.codex (the tier map is optional)
	// still warns, whether the binary is on PATH or only accounts exist.
	for name, tc := range map[string]struct {
		have  map[string]bool
		homes []Home
	}{
		"binary on PATH": {map[string]bool{"rota": true, "codex": true}, []Home{{}}},
		"account only":   {have, []Home{{Slot: "cx", Dir: o2.a}}},
	} {
		f := &fake{have: tc.have, reply: map[string]Result{}}
		r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o2.root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o2.a}, {Kind: config.KindClaude, Name: "b", Dir: o2.b}}, Kinds: codexIn(tc.homes, false)})
		if c := statusOf(r, "guard-hook"); c.Status != Warn || !strings.Contains(c.Detail, "Codex") {
			t.Fatalf("codex without tiers (%s): %+v", name, c)
		}
	}
	// No Codex binary, no account, no tiers: the kind is not in use, so pass.
	f = &fake{have: have, reply: map[string]Result{}}
	r = Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o2.root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o2.a}, {Kind: config.KindClaude, Name: "b", Dir: o2.b}}, Kinds: codexIn([]Home{{}}, false)})
	if c := statusOf(r, "guard-hook"); c.Status != Pass {
		t.Fatalf("codex unused: %+v", c)
	}
}

// A user's own statusline, with no rota entry anywhere, is not an install to
// check: both checks skip and say how to opt in. An unreadable settings file
// is named in the skip, since nothing could be ruled in or out there.
func TestOrchestratorChecksSkipUntilOptedIn(t *testing.T) {
	o := newOrch(t)
	o.write(t, filepath.Join(o.a, "settings.json"), `{"statusLine":{"command":"~/bin/line.sh"}}`)
	for _, n := range []string{"statusline", "stop-hook"} {
		if c := o.check(t, map[string]bool{"rota": true}, n); c.Status != Skip || !strings.Contains(c.Detail, "rota hook install") {
			t.Errorf("%s: %+v", n, c)
		}
	}
	o.write(t, filepath.Join(o.b, "settings.json"), `{nope`)
	if c := o.check(t, map[string]bool{"rota": true}, "stop-hook"); c.Status != Skip || !strings.Contains(c.Detail, "cannot read") {
		t.Errorf("unreadable: %+v", c)
	}
	// One marked entry anywhere opts in, and then the missing half fails.
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}]}}`)
	if c := o.check(t, map[string]bool{"rota": true}, "stop-hook"); c.Status != Fail {
		t.Errorf("opted in: %+v", c)
	}
}

func TestSwitchCheck(t *testing.T) {
	o := newOrch(t)
	run := func(on bool, accts []config.Account, have map[string]bool) Check {
		f := &fake{have: have, reply: map[string]Result{}}
		r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ProjectRoot: o.root, SwitchOnUsage: on, Accounts: accts})
		return statusOf(r, "switch")
	}
	two := []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: o.b}}
	if c := run(false, nil, nil); c.Status != Skip {
		t.Fatalf("off: %+v", c)
	}
	if c := run(true, one(two), map[string]bool{"rota": true}); c.Status != Fail || c.Hint != "add a second account to round.accounts" {
		t.Fatalf("one account: %+v", c)
	}
	if c := run(true, []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: ""}}, nil); c.Status != Fail {
		t.Fatalf("no configDir does not count: %+v", c)
	}
	if c := run(true, two, map[string]bool{"rota": true}); c.Status != Fail || c.Hint != "rota hook install" {
		t.Fatalf("no hooks: %+v", c)
	}
	o.write(t, filepath.Join(o.root, ".claude", "settings.local.json"), `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook"}]}],"SessionStart":[{"hooks":[{"type":"command","command":"rota hook session-start # rota-hook"}]}]}}`)
	if c := run(true, two, map[string]bool{"rota": true}); c.Status != Pass {
		t.Fatalf("ready: %+v", c)
	}
}

func one(a []config.Account) []config.Account { return a[:1] }

func TestBinaryCheck(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	find := func(in Input) *Check {
		in.Exec, in.Look = f.exec, f.look
		rep := Run(context.Background(), in)
		for i := range rep.Checks {
			if rep.Checks[i].Name == "binary" {
				return &rep.Checks[i]
			}
		}
		return nil
	}
	if c := find(Input{}); c != nil {
		t.Errorf("no finding must add no line: %+v", c)
	}
	c := find(Input{StaleBinary: &stalebin.Finding{Commit: "aaaaaaa", Head: "bbbbbbb", Behind: 2, Rebuild: "go build ./cmd/rota"}})
	if c == nil || c.Status != Warn || !strings.Contains(c.Detail, "aaaaaaa") || !strings.Contains(c.Hint, "go build ./cmd/rota") {
		t.Errorf("binary check = %+v", c)
	}
}

func TestAgentsCheck(t *testing.T) {
	find := func(in Input) Check {
		in.Look = func(string) (string, bool) { return "", false }
		return statusOf(Run(context.Background(), in), "agents")
	}
	if c := find(Input{}); c.Name != "" {
		t.Fatalf("no problems adds no line: %+v", c)
	}
	c := find(Input{AgentProblems: []string{".claude/agents/rota-explorer.md: missing"}})
	if c.Status != Warn || !strings.Contains(c.Detail, "rota-explorer.md: missing") || !strings.Contains(c.Hint, "rota agents write") {
		t.Fatalf("%+v", c)
	}
}

func TestGitignoreCheck(t *testing.T) {
	find := func(in Input) Check {
		in.Look = func(string) (string, bool) { return "", false }
		for _, c := range Run(context.Background(), in).Checks {
			if c.Name == "gitignore" {
				return c
			}
		}
		return Check{}
	}
	gi := func(s string) Input { return Input{Gitignore: &s} }
	if c := find(gi(initproj.MergeGitignore("", false))); c.Name != "" {
		t.Fatalf("a complete .gitignore adds no line: %+v", c)
	}
	if c := find(Input{}); c.Name != "" {
		t.Fatalf("no .gitignore at all is not drift: %+v", c)
	}
	c := find(gi(".rota/status.json\n"))
	if c.Status != Warn || !strings.Contains(c.Detail, "knowledge-hits.jsonl") || !strings.Contains(c.Hint, "rota init") {
		t.Fatalf("%+v", c)
	}
}

func TestDiskLeftoversScanOnlyWhenLow(t *testing.T) {
	const gib = 1 << 30
	scans := 0
	in := Input{MinFreeDiskPercent: 10, ScanLeftovers: func() ([]string, []string) { scans++; return []string{"x"}, nil }}
	in.Look = func(string) (string, bool) { return "", false }
	in.Disk = &Disk{Path: "/tmp", Free: 30 * gib, Total: 75 * gib}
	Run(context.Background(), in)
	if scans != 0 {
		t.Fatalf("scanned %d times with enough space", scans)
	}
	in.Disk = &Disk{Path: "/tmp", Free: 3 * gib, Total: 75 * gib}
	Run(context.Background(), in)
	if scans != 1 {
		t.Fatalf("scanned %d times on a low disk, want 1", scans)
	}
}

func TestConfigDirsFallBackToTheDefaultDir(t *testing.T) {
	root := t.TempDir()
	acct, def := filepath.Join(root, "acct"), filepath.Join(root, "default")
	for _, tc := range []struct {
		name string
		in   Input
		want []string
	}{
		{"accounts win", Input{Accounts: []config.Account{{Name: "a", Dir: acct}, {Name: "b"}}, DefaultConfigDir: def}, []string{acct}},
		{"no account dir falls back", Input{Accounts: []config.Account{{Name: "b"}}, DefaultConfigDir: def}, []string{def}},
		{"no accounts falls back", Input{DefaultConfigDir: def}, []string{def}},
		{"nothing known", Input{}, nil},
	} {
		d := &runner{in: tc.in, ctx: context.Background()}
		if got := d.configDirs(); !slices.Equal(got, tc.want) {
			t.Errorf("%s: configDirs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// procTable is a recorded process table: its listeners (ok false when no
// scanner works) and the working directory of each pid.
type procTable struct {
	pidlive.Source
	ls  []pidlive.Listener
	ok  bool
	cwd map[int]string
}

func (p procTable) Listeners(context.Context) ([]pidlive.Listener, bool) { return p.ls, p.ok }
func (p procTable) Cwd(pid int) string                                   { return p.cwd[pid] }

func portsInput(p procTable) Input {
	return Input{
		Slots: []SlotBlock{{Name: "w1", Worktree: "/p/.worktrees/w1", Base: 20000, Size: 100}, {Name: "w2", Worktree: "/p/.worktrees/w2", Base: 20100, Size: 100}},
		Procs: p,
		Exec:  (&fake{}).exec, Look: (&fake{}).look,
	}
}

var portListeners = []pidlive.Listener{{Port: 20042, PID: 77}, {Port: 20150, PID: 78}, {Port: 22, PID: 5}}

func TestPortsWarnsOnForeignListenerInASlotBlock(t *testing.T) {
	// pid 77 runs in w1's own worktree; pid 78 sits in w2's block but lives in w1's worktree.
	in := portsInput(procTable{ls: portListeners, ok: true, cwd: map[int]string{77: "/p/.worktrees/w1/web", 78: "/p/.worktrees/w1"}})
	c := statusOf(Run(context.Background(), in), "ports")
	if c.Status != Warn || !strings.Contains(c.Detail, "20150") || !strings.Contains(c.Detail, "w2") || strings.Contains(c.Detail, "20042") {
		t.Errorf("ports = %+v, want one warn naming 20150 in w2 only", c)
	}
}

func TestPortsQuietWhenListenersBelongToTheirSlot(t *testing.T) {
	in := portsInput(procTable{ls: portListeners, ok: true, cwd: map[int]string{77: "/p/.worktrees/w1", 78: "/p/.worktrees/w2/x"}})
	if c := statusOf(Run(context.Background(), in), "ports"); c.Name != "" {
		t.Errorf("ports line = %+v, want none", c)
	}
}

func TestPortsTreatsUnknownOwnerAsForeign(t *testing.T) {
	in := portsInput(procTable{ls: []pidlive.Listener{{Port: 20003}}, ok: true})
	c := statusOf(Run(context.Background(), in), "ports")
	if c.Status != Warn || !strings.Contains(c.Detail, "20003") || !strings.Contains(c.Detail, "unknown process") {
		t.Errorf("ports = %+v, want a warn naming 20003 and an unknown process", c)
	}
}

func TestPortsReportsWhenNoScannerWorks(t *testing.T) {
	in := portsInput(procTable{})
	in2 := portsInput(procTable{})
	in2.Procs = nil
	for name, in := range map[string]Input{"scan fails": in, "no process source": in2} {
		c := statusOf(Run(context.Background(), in), "ports")
		if c.Status != Warn || !strings.Contains(c.Detail, "not checked") || !strings.Contains(c.Hint, "retry rota doctor") {
			t.Errorf("%s: ports = %+v, want a warn with a retry hint saying blocks were not checked", name, c)
		}
	}
}

func TestPortsUsesEachSlotsOwnBlockWidth(t *testing.T) {
	in := portsInput(procTable{ls: portListeners, ok: true, cwd: map[int]string{77: "/p/.worktrees/w1", 78: "/p/.worktrees/w1"}})
	in.Slots[1].Size = 10 // w2 holds 20100-20109: 20150 is outside it
	if c := statusOf(Run(context.Background(), in), "ports"); c.Name != "" {
		t.Errorf("ports line = %+v, want none", c)
	}
}

// codexIn is the doctor input of a project that configures Codex.
func codexIn(homes []Home, tiers bool) map[string]KindInput {
	return map[string]KindInput{harness.Codex: {AccountsKey: "round.accounts", Homes: homes, Tiers: tiers}}
}

// A hook command with a slash resolves through Input.Look alone, after ~ is
// expanded; no file exists on disk.
func TestHookCommandWithSlashResolvesThroughLook(t *testing.T) {
	o := newOrch(t)
	home := t.TempDir()
	o.write(t, filepath.Join(o.root, ".claude", "settings.json"), `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"~/bin/rota hook guard # rota-hook"}]}]}}`)
	run := func(have map[string]bool) Check {
		f := &fake{have: have, reply: map[string]Result{}}
		look := func(name string) (string, bool) { p, _ := f.look(name); return p, have[name] }
		r := Run(context.Background(), Input{Exec: f.exec, Look: look, Home: home, ProjectRoot: o.root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: o.a}, {Kind: config.KindClaude, Name: "b", Dir: o.b}}})
		return statusOf(r, "guard-hook")
	}
	if c := run(map[string]bool{filepath.Join(home, "bin/rota"): true}); c.Status != Pass {
		t.Fatalf("found: %+v", c)
	}
	if c := run(nil); c.Status != Fail || !strings.Contains(c.Detail, "~/bin/rota, which is not found") {
		t.Fatalf("missing: %+v", c)
	}
}

func TestConfigDirCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		in     Input
		status string
		detail string
	}{
		{"override", Input{ConfigDir: "/p/rota", ConfigDirSource: "override"}, Pass, "/p/rota (ROTA_CONFIG_DIR override)"},
		{"xdg", Input{ConfigDir: "/x/rota", ConfigDirSource: "xdg"}, Pass, "from XDG_CONFIG_HOME"},
		{"default", Input{ConfigDir: "/h/.config/rota", ConfigDirSource: "default"}, Pass, "default ~/.config/rota"},
		{"relative override warns", Input{ConfigDir: "/x/rota", ConfigDirSource: "xdg", ConfigDirWarning: "ROTA_CONFIG_DIR=r is not an absolute path, ignored"}, Warn, "not an absolute path"},
		{"unresolved adds no line", Input{}, "", ""},
	} {
		in := tc.in
		f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
		in.Exec, in.Look = f.exec, f.look
		var got *Check
		rep := Run(context.Background(), in)
		for i := range rep.Checks {
			if rep.Checks[i].Name == "config dir" {
				got = &rep.Checks[i]
			}
		}
		if tc.status == "" {
			if got != nil {
				t.Errorf("%s: unexpected line %+v", tc.name, got)
			}
			continue
		}
		if got == nil || got.Status != tc.status || !strings.Contains(got.Detail, tc.detail) {
			t.Errorf("%s: got %+v", tc.name, got)
		}
	}
}

func TestAccountsKeychainThroughInjectedRunner(t *testing.T) {
	dir := t.TempDir()
	var asked []string
	in := Input{Home: t.TempDir(), Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: dir}},
		Credentials: harness.Credentials{GOOS: "darwin", Run: func(_ context.Context, c proc.Cmd) (proc.Result, error) {
			asked = append(asked, c.Name)
			return proc.Result{Stdout: `{"claudeAiOauth":{"accessToken":"kc"}}`}, nil
		}}}
	r := &runner{in: in, ctx: context.Background()}
	if c := r.accounts(); c.Status != Pass || len(asked) != 1 || asked[0] != "security" {
		t.Errorf("accounts = %+v, runner calls %v, want a pass through security", c, asked)
	}
	in.Credentials.Run = func(context.Context, proc.Cmd) (proc.Result, error) { return proc.Result{ExitCode: 44}, nil }
	r = &runner{in: in, ctx: context.Background()}
	if c := r.accounts(); c.Status != Fail || !strings.Contains(c.Detail, "Keychain") {
		t.Errorf("accounts = %+v, want a fail naming the Keychain", c)
	}
}

func TestStaleMilestoneFilesWarn(t *testing.T) {
	f := &fake{}
	find := func(in Input) Check {
		in.Exec, in.Look = f.exec, f.look
		for _, c := range Run(context.Background(), in).Checks {
			if c.Name == "milestones" {
				return c
			}
		}
		return Check{}
	}
	if c := find(Input{}); c.Name != "" {
		t.Fatalf("no stale files adds no line: %+v", c)
	}
	c := find(Input{StaleMilestoneFiles: []string{"M01.md", "M07.md"}})
	if c.Status != Warn || !strings.Contains(c.Detail, "M01.md, M07.md") || !strings.Contains(c.Hint, "rota migrate milestone-files --apply") {
		t.Fatalf("%+v", c)
	}
}

// A configDir that is neither absolute nor ~-prefixed fails, naming the rule
// (#1777), instead of being looked up under the current directory.
func TestAccountsFailsOnARelativeConfigDir(t *testing.T) {
	f := &fake{}
	in := Input{Home: t.TempDir(), Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: ".claude-a"}}, Exec: f.exec, Look: f.look}
	c := statusOf(Run(context.Background(), in), "accounts")
	if c.Status != Fail || !strings.Contains(c.Detail, "dir must be absolute or start with ~") || !strings.Contains(c.Detail, "a:") {
		t.Fatalf("%+v", c)
	}
}

func TestExternalKnowledgeCheck(t *testing.T) {
	ok := ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasRemote: true, HasPolicy: true}
	for _, tc := range []struct {
		name   string
		in     ExternalKnowledge
		status string
		detail string
	}{
		{"unset", ExternalKnowledge{}, Skip, "not set"},
		{"missing", ExternalKnowledge{Path: "/kb"}, Fail, "does not exist"},
		{"not git", ExternalKnowledge{Path: "/kb", Exists: true}, Fail, "not a git repository"},
		{"no remote", ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasPolicy: true}, Fail, "no git remote"},
		{"no policy", ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasRemote: true}, Warn, "default to push"},
		{"ok", ok, Pass, "/kb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
			r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: tc.in})
			c := statusOf(r, "external knowledge")
			if tc.status == Skip {
				// Run leaves the unset line out; the check itself says skip.
				if c.Name != "" {
					t.Fatalf("an unset key adds no line, got %+v", c)
				}
				c = (&runner{in: Input{ExternalKnowledge: tc.in}}).externalKnowledge()
			}
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Fatalf("check = %+v", c)
			}
			if (tc.status == Fail || tc.status == Warn) && c.Hint == "" {
				t.Fatal("a finding needs a hint")
			}
		})
	}
}

func TestExternalKnowledgeSizeWarns(t *testing.T) {
	base := ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasRemote: true, HasPolicy: true}
	over := base
	over.Over = []string{"Godot (29 bullets > 25, 9904 bytes > 8192)", "index has 61 topics (limit 60)"}
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}

	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: over})
	c := statusOf(r, "external knowledge size")
	if c.Status != Warn || !strings.Contains(c.Detail, "Godot (29 bullets > 25, 9904 bytes > 8192)") || !strings.Contains(c.Detail, "index has 61 topics") {
		t.Fatalf("check = %+v", c)
	}
	if !strings.Contains(c.Hint, "/rota-learn --external-review drafts a split; rota knowledge split --external applies it") {
		t.Fatalf("hint = %q", c.Hint)
	}

	r = Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: base})
	if c := statusOf(r, "external knowledge size"); c.Name != "" {
		t.Fatalf("nothing over adds no line, got %+v", c)
	}
}

func TestExternalKnowledgeStrayWarns(t *testing.T) {
	base := ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasRemote: true, HasPolicy: true}
	stray := base
	stray.Stray = []string{"topics/godot.md"}
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}

	r := Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: stray})
	c := statusOf(r, "external knowledge layout")
	if c.Status != Warn || !strings.Contains(c.Detail, "topics/godot.md") || !strings.Contains(c.Hint, "rota knowledge split --external") {
		t.Fatalf("check = %+v", c)
	}
	r = Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: base})
	if c := statusOf(r, "external knowledge layout"); c.Name != "" {
		t.Fatalf("no stray file adds no line, got %+v", c)
	}
}

func TestExternalKnowledgeMalformedIndexWarns(t *testing.T) {
	k := ExternalKnowledge{Path: "/kb", Exists: true, IsGit: true, HasRemote: true, HasPolicy: true, Malformed: []string{"README.md: - [X](topics/*.md)"}}
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	c := statusOf(Run(context.Background(), Input{Exec: f.exec, Look: f.look, ExternalKnowledge: k}), "external knowledge index")
	if c.Status != Warn || !strings.Contains(c.Detail, "topics/*.md") {
		t.Fatalf("check = %+v", c)
	}
}

func TestDiskLow(t *testing.T) {
	for _, tc := range []struct {
		name string
		d    *Disk
		min  int
		want bool
	}{
		{"under the threshold", &Disk{Free: 9, Total: 100}, 10, true},
		{"exactly at the threshold is fine", &Disk{Free: 10, Total: 100}, 10, false},
		{"over the threshold", &Disk{Free: 11, Total: 100}, 10, false},
		{"threshold 0 is off", &Disk{Free: 0, Total: 100}, 0, false},
		{"unknown size is not low", &Disk{Free: 0, Total: 0}, 10, false},
		{"unreadable disk is not low", nil, 10, false},
	} {
		if got := tc.d.Low(tc.min); got != tc.want {
			t.Errorf("%s: Low(%d) = %v, want %v", tc.name, tc.min, got, tc.want)
		}
	}
}

func TestHookSettingsReadOncePerRun(t *testing.T) {
	root := t.TempDir()
	cfg := filepath.Join(root, "acct")
	d := &runner{in: Input{ProjectRoot: root, Accounts: []config.Account{{Kind: config.KindClaude, Name: "a", Dir: cfg}}}, ctx: context.Background()}
	first := d.hooks()
	d.statusline()
	d.stopHook()
	d.guardHook()
	d.optIn()
	if d.hooks() != first {
		t.Fatal("settings view was rebuilt during the run")
	}
}

func TestRepoConfigCheck(t *testing.T) {
	for _, tc := range []struct {
		name string
		dr   *repoconfig.Drift
		warn bool
	}{
		{"drift warns naming the keys", &repoconfig.Drift{HasBaseline: true, Added: []string{"core.hookspath"}, Changed: []string{"user.name"}}, true},
		{"no baseline lists existing risky keys", &repoconfig.Drift{Risky: []string{"core.hookspath", "user.name"}}, true},
		{"unchanged baseline is silent", &repoconfig.Drift{HasBaseline: true}, false},
		{"no drift data is silent", nil, false},
	} {
		f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
		rep := Run(context.Background(), Input{RepoConfig: tc.dr, Exec: f.exec, Look: f.look})
		var got *Check
		for i := range rep.Checks {
			if rep.Checks[i].Name == "repo config" {
				got = &rep.Checks[i]
			}
		}
		if !tc.warn {
			if got != nil {
				t.Errorf("%s: unexpected %+v", tc.name, *got)
			}
			continue
		}
		want := "added: core.hookspath"
		if !tc.dr.HasBaseline {
			want = "no baseline: core.hookspath"
		}
		if got == nil || got.Status != Warn || !strings.Contains(got.Detail, want) {
			t.Errorf("%s: got %+v", tc.name, got)
		}
	}
}

// A slot worktree reached through a symlink still owns its processes: the
// containment resolves symlinks (worker.PathContains).
func TestPortsContainmentResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real", "w1")
	if err := os.MkdirAll(filepath.Join(real, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(root, "real"), link); err != nil {
		t.Fatal(err)
	}
	in := portsInput(procTable{ls: []pidlive.Listener{{Port: 20042, PID: 77}}, ok: true, cwd: map[int]string{77: filepath.Join(real, "web")}})
	in.Slots = []SlotBlock{{Name: "w1", Worktree: filepath.Join(link, "w1"), Base: 20000, Size: 100}}
	if c := statusOf(Run(context.Background(), in), "ports"); c.Name != "" {
		t.Errorf("ports line = %+v, want none: the cwd is inside the symlinked worktree", c)
	}
}

// The check must stay in the registered table, not only exist as a method.
func TestRunReportsTrainFill(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	rep := Run(context.Background(), Input{Exec: f.exec, Look: f.look, TrainMax: 3})
	if c := statusOf(rep, "train fill"); c.Status != Warn {
		t.Errorf("train fill = %+v, want warn", c)
	}
	rep = Run(context.Background(), Input{Exec: f.exec, Look: f.look, TrainMax: 3, TrainFillMinutes: 20})
	if c := statusOf(rep, "train fill"); c.Name != "" {
		t.Errorf("train fill = %+v, want no line", c)
	}
}

// A repo config that could not be checked warns instead of staying silent.
func TestRepoConfigCheckErrorWarns(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	rep := Run(context.Background(), Input{RepoConfigErr: errors.New("git exploded"), Exec: f.exec, Look: f.look})
	for _, ch := range rep.Checks {
		if ch.Name == "repo config" {
			if ch.Status != Warn || !strings.Contains(ch.Detail, "git exploded") {
				t.Fatalf("got %+v", ch)
			}
			return
		}
	}
	t.Fatal("no repo config check for a failed Check")
}

// A corrupt workers registry fails doctor, as reap refuses it; a readable or
// absent one adds no row.
func TestRegistryCheck(t *testing.T) {
	f := &fake{have: map[string]bool{}, reply: map[string]Result{}}
	rep := Run(context.Background(), Input{RegistryErr: errors.New("workers.json: invalid character"), Exec: f.exec, Look: f.look})
	c := statusOf(rep, "registry")
	if c.Status != Fail || !strings.Contains(c.Detail, "invalid character") || c.Hint == "" {
		t.Fatalf("registry = %+v, want a fail with the error and a hint", c)
	}
	if rep.OK() {
		t.Error("report OK with a corrupt registry")
	}
	if c := statusOf(Run(context.Background(), Input{Exec: f.exec, Look: f.look}), "registry"); c.Name != "" {
		t.Errorf("registry = %+v, want no line for a readable registry", c)
	}
}
