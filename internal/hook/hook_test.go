package hook

import (
	"encoding/json"
	"github.com/l4ci/rota/internal/keepstate"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
)

var t0 = time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)

func pf(f float64) *float64 { return &f }

func payload(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestContextPct(t *testing.T) {
	cases := []struct {
		name, in string
		want     *float64
	}{
		{"used_percentage wins", `{"context_window":{"used_percentage":42.5,"context_window_size":1000,"current_usage":{"input_tokens":900}}}`, pf(42.5)},
		{"derived", `{"context_window":{"context_window_size":200000,"current_usage":{"input_tokens":100000,"cache_creation_input_tokens":20000,"cache_read_input_tokens":30000}}}`, pf(75)},
		{"null used_percentage falls back", `{"context_window":{"used_percentage":null,"context_window_size":1000,"current_usage":{"input_tokens":500}}}`, pf(50)},
		{"null current_usage", `{"context_window":{"context_window_size":1000,"current_usage":null}}`, nil},
		{"no size", `{"context_window":{"current_usage":{"input_tokens":5}}}`, nil},
		{"no window", `{}`, nil},
	}
	for _, c := range cases {
		got := ContextPct(payload(t, c.in))
		if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}

func TestDumpKeepsCountersAndSweeps(t *testing.T) {
	cd := t.TempDir()
	in := `{"session_id":"s1","cwd":"/w","context_window":{"used_percentage":10},"rate_limits":{"five_hour":{"used_percentage":3}}}`
	if err := Dump(cd, mustPayload(t, []byte(in)), t0); err != nil {
		t.Fatal(err)
	}
	p, _ := StatePath(cd, "s1")
	st, found, err := ReadState(p)
	if err != nil || !found || st.UpdatedAt != "2026-10-03T12:00:00Z" || *st.ContextPct != 10 || !strings.Contains(string(st.RateLimits), "five_hour") {
		t.Fatalf("state: %+v %v %v", st, found, err)
	}
	// Stop hook counters survive the next refresh.
	UpdateState(p, func(s State, _ bool) State {
		s.OrchestratorHandoff.HandoffBlocks, s.OrchestratorHandoff.HandoffFailed = 2, true
		s.GuardHandoff = HandoffState{HandoffBlocks: 1, BlockedAt: "2026-10-03T11:59:59Z"}
		return s
	})
	if err := Dump(cd, mustPayload(t, []byte(`{"session_id":"s1","context_window":{"used_percentage":20}}`)), t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	st, _, _ = ReadState(p)
	if st.OrchestratorHandoff.HandoffBlocks != 2 || !st.OrchestratorHandoff.HandoffFailed || st.GuardHandoff != (HandoffState{HandoffBlocks: 1, BlockedAt: "2026-10-03T11:59:59Z"}) || *st.ContextPct != 20 || st.RateLimits != nil {
		t.Fatalf("counters lost or stale fields kept: %+v", st)
	}
	// A session whose file went untouched past StateTTL is swept by another
	// session's dump; a fresh one stays.
	dir := filepath.Join(cd, "rota", "session")
	Dump(cd, mustPayload(t, []byte(`{"session_id":"old"}`)), t0)
	old := filepath.Join(dir, "old.json")
	os.WriteFile(old+".lock", nil, 0o644)
	stale := t0.Add(-48 * time.Hour)
	os.Chtimes(old, stale, stale)
	Dump(cd, mustPayload(t, []byte(`{"session_id":"s2"}`)), t0.Add(sweepEvery+time.Minute))
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old state should be swept: %v", err)
	}
	if _, err := os.Stat(old + ".lock"); !os.IsNotExist(err) {
		t.Fatalf("old session lock sidecar should be swept: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("fresh state swept: %v", err)
	}
}

// The sweep ranks files by mtime and never decodes them: a garbage file with a
// fresh mtime survives, and a stale updatedAt inside a fresh file is ignored.
func TestSweepUsesMtimeNotContent(t *testing.T) {
	cd := t.TempDir()
	dir := filepath.Join(cd, "rota", "session")
	os.MkdirAll(dir, 0o777)
	fresh := filepath.Join(dir, "fresh.json")
	os.WriteFile(fresh, []byte(`{"sessionId":"fresh","updatedAt":"2000-01-01T00:00:00Z"}`), 0o644)
	os.Chtimes(fresh, t0, t0)
	junk := filepath.Join(dir, "junk.json")
	os.WriteFile(junk, []byte("not json"), 0o644)
	os.Chtimes(junk, t0, t0)
	if err := Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), t0); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{fresh, junk} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("%s swept by content, not mtime: %v", f, err)
		}
	}
}

// A sweep that ran recently is not repeated, so a normal refresh only stats.
func TestSweepRunsWhenDue(t *testing.T) {
	cd := t.TempDir()
	dir := filepath.Join(cd, "rota", "session")
	Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), t0)
	old := filepath.Join(dir, "old.json")
	os.WriteFile(old, []byte("{}"), 0o644)
	stale := t0.Add(-48 * time.Hour)
	os.Chtimes(old, stale, stale)
	Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), t0.Add(time.Minute))
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("sweep ran before it was due: %v", err)
	}
	Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), t0.Add(sweepEvery+time.Minute))
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("due sweep did not remove stale file: %v", err)
	}
}

func TestDumpRejectsBadInput(t *testing.T) {
	cd := t.TempDir()
	for _, in := range []string{`{}`, `{"session_id":"../x"}`, `{"session_id":"a/b"}`} {
		if err := Dump(cd, mustPayload(t, []byte(in)), t0); err == nil {
			t.Errorf("%q should fail", in)
		}
	}
	if _, err := os.Stat(filepath.Join(cd, "rota")); err == nil {
		t.Error("a rejected payload must write nothing")
	}
}

func TestNoteEligible(t *testing.T) {
	for _, c := range []struct {
		name string
		n    Note
		want bool
	}{
		{"missing file", Note{}, false},
		{"marked", Note{Handoff: keepstate.Handoff{Exists: true}, Body: HandoffMarker + "\n# r\n"}, true},
		{"unmarked", Note{Handoff: keepstate.Handoff{Exists: true}, Body: "# worker note\n"}, false},
		{"marker not first line", Note{Handoff: keepstate.Handoff{Exists: true}, Body: "x\n" + HandoffMarker}, false},
	} {
		if got := c.n.Eligible(); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestShouldInject(t *testing.T) {
	ho := keepstate.Handoff{Exists: true, ModTime: t0.Add(-time.Minute)}
	max := 15 * time.Minute
	for _, c := range []struct {
		name       string
		source     string
		orch, free bool
		ho         keepstate.Handoff
		body       string
		want       bool
	}{
		{"orchestrator startup", "startup", true, false, ho, HandoffMarker, true},
		{"orchestrator clear", "clear", true, false, ho, HandoffMarker, true},
		{"orchestrator, unmarked", "startup", true, false, ho, "x", false},
		{"resume keeps", "resume", true, false, ho, HandoffMarker, false},
		{"compact keeps", "compact", true, false, ho, HandoffMarker, false},
		{"other holder", "startup", false, false, ho, HandoffMarker, false},
		{"no lease, marked, fresh", "startup", false, true, ho, HandoffMarker + "\n", true},
		{"no lease, marked, old", "startup", false, true, keepstate.Handoff{Exists: true, ModTime: t0.Add(-time.Hour)}, HandoffMarker, false},
	} {
		if got := ShouldInject(c.source, c.orch, c.free, Note{Handoff: c.ho, Body: c.body}, max, t0); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

const original = `{
  "model": "opus",
  "statusLine": {
    "type": "command",
    "command": "~/bin/my line.sh 'x'",
    "padding": 0
  },
  "hooks": {
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "notify-done"
          }
        ]
      }
    ]
  }
}
`

func parse(t *testing.T, s string) *jsonx.Object {
	t.Helper()
	v, err := jsonx.Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*jsonx.Object)
}

func dump(t *testing.T, o *jsonx.Object) string {
	t.Helper()
	b, err := jsonx.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func TestInstallBlocksWithoutWrap(t *testing.T) {
	o := parse(t, original)
	out, err := Install(InstallIn{Scope: ScopeProjectLocal, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: o}})
	if err != nil || !out.Blocked || out.Changed {
		t.Fatalf("%+v %v", out, err)
	}
	if dump(t, o) != original {
		t.Error("a blocked install must not touch the settings")
	}
}

func TestWrapRoundTripIsByteExact(t *testing.T) {
	o := parse(t, original)
	files := map[Scope]*jsonx.Object{ScopeProjectLocal: o}
	out, err := Install(InstallIn{Scope: ScopeProjectLocal, Wrap: true, Files: files})
	if err != nil || out.Blocked || !out.Changed || out.Statusline != SLWrapped {
		t.Fatalf("%+v %v", out, err)
	}
	got := dump(t, o)
	for _, want := range []string{
		`rota statusline dump --then '~/bin/my line.sh '\\''x'\\'''`,
		`"rotaWrapped": "~/bin/my line.sh 'x'"`,
		`rota hook stop # rota-hook`, `rota hook session-start # rota-hook`, `^(startup|clear)$`, `notify-done`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	// Re-run: nothing changes.
	again := parse(t, got)
	out, _ = Install(InstallIn{Scope: ScopeProjectLocal, Wrap: true, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: again}})
	if out.Changed || out.Statusline != SLKept || dump(t, again) != got {
		t.Fatalf("rerun: %+v", out)
	}
	// Uninstall restores the original file exactly.
	rm := Uninstall(again)
	if dump(t, again) != original {
		t.Errorf("not restored:\n%s", dump(t, again))
	}
	if len(rm) != 5 {
		t.Errorf("removed %v", rm)
	}
	if rm2 := Uninstall(again); len(rm2) != 0 {
		t.Errorf("second uninstall removed %v", rm2)
	}
}

// The user put another command into the entry rota wrapped: it is theirs again,
// and uninstall must not trade it for the command saved at wrap time.
func TestUninstallKeepsAStatuslineChangedAfterTheWrap(t *testing.T) {
	for name, scopes := range map[string][2]Scope{
		"own entry":    {ScopeProjectLocal, ScopeProjectLocal},
		"shadow entry": {ScopeProjectLocal, ScopeUser},
	} {
		t.Run(name, func(t *testing.T) {
			local := jsonx.NewObject()
			files := map[Scope]*jsonx.Object{ScopeProjectLocal: local}
			files[scopes[1]] = parse(t, original)
			local = files[ScopeProjectLocal]
			if out, err := Install(InstallIn{Scope: scopes[0], Wrap: true, Files: files}); err != nil || out.Statusline != SLWrapped {
				t.Fatalf("%+v %v", out, err)
			}
			entry, _, _ := StatusLine(local)
			entry.(*jsonx.Object).Set("command", "new.sh")
			if rm := Uninstall(local); len(rm) == 0 {
				t.Error("the caller writes the file only when something was removed")
			}
			if _, cmd, _ := StatusLine(local); cmd != "new.sh" {
				t.Errorf("command = %q, want new.sh", cmd)
			}
			if got := dump(t, local); strings.Contains(got, WrappedKey) {
				t.Errorf("rota's keys left:\n%s", got)
			}
		})
	}
}

// A shadow entry the user changed and then wrapped again saves a command of its
// own scope, so uninstall restores it instead of deleting the entry.
func TestRewrapOfAChangedShadowEntryRestoresItsCommand(t *testing.T) {
	local := jsonx.NewObject()
	in := InstallIn{Scope: ScopeProjectLocal, Wrap: true, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: local, ScopeUser: parse(t, original)}}
	if _, err := Install(in); err != nil {
		t.Fatal(err)
	}
	entry, _, _ := StatusLine(local)
	entry.(*jsonx.Object).Set("command", "new.sh")
	if out, err := Install(in); err != nil || out.Statusline != SLWrapped {
		t.Fatalf("%+v %v", out, err)
	}
	Uninstall(local)
	if _, cmd, _ := StatusLine(local); cmd != "new.sh" {
		t.Errorf("command = %q, want new.sh", cmd)
	}
}

func TestInstallFreshAndUninstall(t *testing.T) {
	o := jsonx.NewObject()
	out, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}})
	if err != nil || out.Statusline != SLInstalled || !out.Changed || out.Blocked {
		t.Fatalf("%+v %v", out, err)
	}
	if e := MarkedEvents(o); len(e) != 4 {
		t.Errorf("events %v", e)
	}
	Uninstall(o)
	if dump(t, o) != "{}\n" {
		t.Errorf("left %s", dump(t, o))
	}
}

func TestInstallGuardEntry(t *testing.T) {
	o := jsonx.NewObject()
	if _, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); err != nil {
		t.Fatal(err)
	}
	got := dump(t, o)
	if !strings.Contains(got, `"PreToolUse"`) || !strings.Contains(got, `"matcher": "Bash|Edit|Write"`) || !strings.Contains(got, GuardCommand) {
		t.Errorf("guard entry missing:\n%s", got)
	}
	if MarkedEvents(o)[EventGuard] != GuardCommand {
		t.Errorf("MarkedEvents: %v", MarkedEvents(o))
	}
	if out, _ := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); out.Changed {
		t.Error("second install changed the file")
	}
	legacy := parse(t, `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"rota hook guard # rota-hook"}]}]}}`)
	if out, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: legacy}}); err != nil || !out.Changed {
		t.Fatalf("upgrade: %+v %v", out, err)
	}
	if got := dump(t, legacy); !strings.Contains(got, `"matcher": "Bash|Edit|Write"`) || strings.Count(got, GuardCommand) != 1 {
		t.Fatalf("upgrade failed or stacked hooks: %s", got)
	}
	// A user's own PreToolUse hook is kept through install and uninstall.
	own := parse(t, `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"mine.sh"}]}]}}`)
	Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: own}})
	Uninstall(own)
	if !strings.Contains(dump(t, own), "mine.sh") || strings.Contains(dump(t, own), Marker) {
		t.Errorf("uninstall:\n%s", dump(t, own))
	}
}

func TestInstallKeepsPathQualifiedHookCommand(t *testing.T) {
	in := `{"hooks":{` +
		`"Stop":[{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook"}]}],` +
		`"PreToolUse":[{"matcher":"Bash|Edit|Write","hooks":[{"type":"command","command":"/home/u/bin/rota hook guard # rota-hook"}]}],` +
		`"UserPromptSubmit":[{"hooks":[{"type":"command","command":"rota hook old # rota-hook"}]}]}}`
	o := parse(t, in)
	if _, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); err != nil {
		t.Fatal(err)
	}
	got := dump(t, o)
	for _, want := range []string{"/home/u/bin/rota hook stop # rota-hook", "/home/u/bin/rota hook guard # rota-hook"} {
		if strings.Count(got, want) != 1 {
			t.Errorf("path-qualified command %q not kept once in\n%s", want, got)
		}
	}
	if strings.Contains(got, `"rota hook stop`) || strings.Contains(got, `"rota hook guard`) {
		t.Errorf("bare form replaced the path form:\n%s", got)
	}
	// A stale entry with another subcommand is still fixed to the canonical form.
	if !strings.Contains(got, `"`+PromptCommand+`"`) || strings.Contains(got, "hook old") {
		t.Errorf("stale entry not fixed:\n%s", got)
	}
	if out, _ := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); out.Changed {
		t.Error("second install changed the file")
	}
	Uninstall(o)
	if strings.Contains(dump(t, o), Marker) {
		t.Errorf("uninstall left owned entries:\n%s", dump(t, o))
	}
}

func TestInstallNormalizesOwnedHooks(t *testing.T) {
	for _, tc := range []struct {
		name, groups, want string
	}{
		{
			name:   "same group keeps current path",
			groups: `[{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9},{"type":"command","command":"/retired/bin/rota hook stop # rota-hook"}]}]`,
			want:   `[{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9}]}]`,
		},
		{
			name:   "separate groups prefers later current path",
			groups: `[{"hooks":[{"type":"command","command":"/retired/bin/rota hook old # rota-hook"}]},{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9}]}]`,
			want:   `[{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9}]}]`,
		},
		{
			name:   "same group prefers later current path",
			groups: `[{"hooks":[{"type":"command","command":"rota hook old # rota-hook"},{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9}]}]`,
			want:   `[{"hooks":[{"type":"command","command":"/home/u/bin/rota hook stop # rota-hook","timeout":9}]}]`,
		},
		{
			name:   "repairs first when all entries are stale",
			groups: `[{"hooks":[{"type":"command","command":"/retired/bin/rota hook old # rota-hook","timeout":9},{"type":"command","command":"rota hook old # rota-hook"}]}]`,
			want:   `[{"hooks":[{"type":"command","command":"rota hook stop # rota-hook","timeout":9}]}]`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := jsonx.NewObject()
			in := InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}
			if _, err := Install(in); err != nil {
				t.Fatal(err)
			}
			// Seed the other managed settings so Changed measures this repair alone.
			hooks := getAny(o, "hooks").(*jsonx.Object)
			fixture := parse(t, `{"Stop":`+tc.groups+`}`)
			hooks.Set("Stop", getAny(fixture, "Stop"))
			out, err := Install(in)
			if err != nil || !out.Changed {
				t.Errorf("repair: %+v %v", out, err)
			}
			stop := jsonx.NewObject()
			stop.Set("Stop", getAny(hooks, "Stop"))
			got := dump(t, stop)
			t.Logf("owned Stop entries after repair: %d", strings.Count(got, Marker))
			if want := dump(t, parse(t, `{"Stop":`+tc.want+`}`)); got != want {
				t.Errorf("configured hooks after repair:\n%s\nwant:\n%s", got, want)
			}
			installed := dump(t, o)
			if out, err := Install(in); err != nil || out.Changed || dump(t, o) != installed {
				t.Errorf("reinstall: %+v %v\n%s", out, err, dump(t, o))
			}
			Uninstall(o)
			if got := dump(t, o); got != "{}\n" {
				t.Errorf("uninstall left settings:\n%s", got)
			}
		})
	}
}

func TestInstallSharedGroupKeepsForeignMatcher(t *testing.T) {
	for _, tc := range []struct{ name, sibling, group string }{
		{name: "single owned entry"},
		{name: "same group duplicate", sibling: `,{"type":"command","command":"/retired/bin/rota hook guard # rota-hook"}`},
		{name: "separate group duplicate", group: `,{"matcher":"Other","hooks":[{"type":"command","command":"rota hook old # rota-hook"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			foreign := `{"type":"command","command":"mine.sh","timeout":7}`
			owned := `{"type":"command","command":"/home/u/bin/rota hook guard # rota-hook","timeout":9}`
			in := `{"env":{"KEEP":"yes"},"hooks":{"Other":["untouched"],"PreToolUse":["junk",{"hooks":null},{"matcher":"Bash","note":"keep","hooks":[` + owned + tc.sibling + `,` + foreign + `,null]}` + tc.group + `]}}`
			o := parse(t, in)
			files := map[Scope]*jsonx.Object{ScopeProject: o}
			if out, err := Install(InstallIn{Scope: ScopeProject, Files: files}); err != nil || !out.Changed {
				t.Fatalf("%+v %v", out, err)
			}
			guard := jsonx.NewObject()
			guard.Set("PreToolUse", getAny(getAny(o, "hooks").(*jsonx.Object), "PreToolUse"))
			want := parse(t, `{"PreToolUse":["junk",{"hooks":null},{"matcher":"Bash","note":"keep","hooks":[`+foreign+`,null]},{"matcher":"Bash|Edit|Write","hooks":[`+owned+`]}]}`)
			got := dump(t, guard)
			t.Logf("owned PreToolUse entries after repair: %d", strings.Count(got, Marker))
			if got != dump(t, want) {
				t.Errorf("configured hooks after repair:\n%s\nwant:\n%s", got, dump(t, want))
			}
			installed := dump(t, o)
			if out, err := Install(InstallIn{Scope: ScopeProject, Files: files}); err != nil || out.Changed || dump(t, o) != installed {
				t.Errorf("reinstall: %+v %v\n%s", out, err, dump(t, o))
			}
			Uninstall(o)
			want = parse(t, `{"env":{"KEEP":"yes"},"hooks":{"Other":["untouched"],"PreToolUse":["junk",{"hooks":null},{"matcher":"Bash","note":"keep","hooks":[`+foreign+`,null]}]}}`)
			if got := dump(t, o); got != dump(t, want) {
				t.Errorf("uninstall:\n%s\nwant:\n%s", got, dump(t, want))
			}
		})
	}
}

func TestWrapUserStatuslineFromProjectLocalShadows(t *testing.T) {
	user := parse(t, original)
	local := jsonx.NewObject()
	files := map[Scope]*jsonx.Object{ScopeProjectLocal: local, ScopeUser: user}
	out, _ := Install(InstallIn{Scope: ScopeProjectLocal, Wrap: true, Files: files})
	if out.Statusline != SLWrapped || dump(t, user) != original {
		t.Fatalf("%+v; user touched", out)
	}
	got := dump(t, local)
	if !strings.Contains(got, `"rotaWrappedFrom": "user"`) || !strings.Contains(got, `"padding": 0`) {
		t.Errorf("shadow entry:\n%s", got)
	}
	Uninstall(local)
	if dump(t, local) != "{}\n" {
		t.Errorf("shadow not removed:\n%s", dump(t, local))
	}
}

func TestLookalikeStatuslineIsNotOurs(t *testing.T) {
	for _, cmd := range []string{"rota statusline dumpling", "echo 'rota statusline dump'", "rota statusline dump2 --then x"} {
		src := `{"statusLine":{"type":"command","command":` + strconv.Quote(cmd) + `}}`
		o := parse(t, src)
		out, err := Install(InstallIn{Scope: ScopeProjectLocal, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: o}})
		if err != nil || !out.Blocked || out.Statusline == SLKept {
			t.Errorf("%q: install treated a lookalike as its own: %+v %v", cmd, out, err)
		}
		if rm := Uninstall(parse(t, src)); len(rm) != 0 {
			t.Errorf("%q: uninstall removed unrelated command: %v", cmd, rm)
		}
	}
}

func TestInstallPresentWhenHigherScopeWins(t *testing.T) {
	local := parse(t, original)
	user := jsonx.NewObject()
	files := map[Scope]*jsonx.Object{ScopeProjectLocal: local, ScopeUser: user}
	out, _ := Install(InstallIn{Scope: ScopeUser, Files: files})
	if out.Blocked || out.Statusline != SLPresent || !out.Changed {
		t.Fatalf("%+v", out)
	}
	if _, _, ok := StatusLine(user); ok {
		t.Error("must not write a shadowed statusline")
	}
	// Lower-ranked existing statusline would be shadowed: blocked.
	user2 := parse(t, original)
	out, _ = Install(InstallIn{Scope: ScopeProjectLocal, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: jsonx.NewObject(), ScopeUser: user2}})
	if !out.Blocked {
		t.Fatalf("%+v", out)
	}
}

func TestWrapLeavesShadowedStatusline(t *testing.T) {
	higher := `{"statusLine":{"type":"command","command":"./foo.sh"}}`
	for _, c := range []struct{ name, target string }{
		{"wrap from a lower scope", `{}`},
		{"target has its own statusline", original},
	} {
		t.Run(c.name, func(t *testing.T) {
			local, user := parse(t, higher), parse(t, c.target)
			before := dump(t, user)
			own, _, _ := StatusLine(user)
			var ownBefore string
			if o, ok := own.(*jsonx.Object); ok {
				ownBefore = dump(t, o)
			}
			out, err := Install(InstallIn{Scope: ScopeUser, Wrap: true, Files: map[Scope]*jsonx.Object{ScopeProjectLocal: local, ScopeUser: user}})
			if err != nil || out.Blocked || out.Statusline != SLPresent || !out.Changed {
				t.Fatalf("%+v %v", out, err)
			}
			after, _, ok := StatusLine(user)
			if ok != (ownBefore != "") || (ok && dump(t, after.(*jsonx.Object)) != ownBefore) {
				t.Errorf("shadowed statusline written:\n%s\nwas\n%s", dump(t, user), before)
			}
			if len(MarkedEvents(user)) != 4 {
				t.Errorf("hooks missing:\n%s", dump(t, user))
			}
			if dump(t, local) != dump(t, parse(t, higher)) {
				t.Error("higher scope touched")
			}
		})
	}
}

func TestInstallRefusesNonArrayHooks(t *testing.T) {
	o := parse(t, `{"hooks":{"Stop":"nope"}}`)
	if _, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); err == nil {
		t.Error("should refuse")
	}
}

func TestLoadSettings(t *testing.T) {
	cfg := func(s string) any { v, _ := jsonx.Decode([]byte(s)); return v }
	s, err := LoadSettings(cfg(`{}`))
	if err != nil || s != (Settings{Threshold: 75, StateMaxAge: 120, HandoffMaxAge: 900, HandoffMaxBlks: 2, ContextGuard: "block"}) {
		t.Fatalf("%+v %v", s, err)
	}
	// A bad usageThreshold matters only once switchOnUsage is on.
	if s, err := LoadSettings(cfg(`{"orchestrator":{"usageThreshold":0}}`)); err != nil || s.Threshold != 75 {
		t.Errorf("usageThreshold 0 with switching off: %+v %v", s, err)
	}
	if s, err := LoadSettings(cfg(`{"orchestrator":{"switchOnUsage":true}}`)); err != nil || !s.SwitchOnUsage || s.UsageThreshold != 90 {
		t.Errorf("switching on: %+v %v", s, err)
	}
	for _, value := range []string{`"off"`, `"block"`, `"invalid"`, `false`} {
		c := cfg(`{"orchestrator":{"contextGuard":` + value + `}}`)
		_, err := LoadSettings(c)
		valid := value == `"off"` || value == `"block"`
		if (err == nil) != valid {
			t.Errorf("contextGuard=%s: err=%v", value, err)
		}
		if _, err := LoadContextSettings(c); err != nil {
			t.Errorf("orchestrator contextGuard must not disable the solo guard: %v", err)
		}
	}
}

func TestReadOrchestratorNote(t *testing.T) {
	write := func(t *testing.T, body string) string {
		p := filepath.Join(t.TempDir(), "orch.md")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t.Run("missing", func(t *testing.T) {
		n, w := ReadOrchestratorNote(filepath.Join(t.TempDir(), "none.md"), true)
		if n != nil || w != "" {
			t.Fatalf("got %v %q", n, w)
		}
	})
	t.Run("ineligible is left alone", func(t *testing.T) {
		p := write(t, "# worker note\n")
		if n, w := ReadOrchestratorNote(p, true); n != nil || w != "" {
			t.Fatalf("got %v %q", n, w)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("ineligible note moved: %v", err)
		}
	})
	t.Run("marked, no consume", func(t *testing.T) {
		p := write(t, HandoffMarker+"\n\n## Round 7\nbody\n")
		n, w := ReadOrchestratorNote(p, false)
		if w != "" || n == nil || n.Heading != "Round 7" || n.Consumed || n.ConsumeFailed {
			t.Fatalf("got %+v %q", n, w)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("note moved without consume: %v", err)
		}
	})
	t.Run("marked, consume archives once", func(t *testing.T) {
		p := write(t, HandoffMarker+"\n# Round 7\n")
		n, w := ReadOrchestratorNote(p, true)
		if w != "" || n == nil || !n.Consumed {
			t.Fatalf("got %+v %q", n, w)
		}
		if _, err := os.Stat(p + ".consumed"); err != nil {
			t.Fatalf("no archive: %v", err)
		}
		if n2, _ := ReadOrchestratorNote(p, true); n2 != nil {
			t.Fatal("second read found a note")
		}
	})
	t.Run("archive failure warns", func(t *testing.T) {
		p := write(t, HandoffMarker+"\n")
		if err := os.Mkdir(p+".consumed", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p+".consumed", "x"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		n, w := ReadOrchestratorNote(p, true)
		if n == nil || !n.ConsumeFailed || w == "" {
			t.Fatalf("got %+v %q", n, w)
		}
	})
}

func TestSweepSessionSidecars(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fresh, held bool
	}{
		{name: "expired"},
		{name: "held", held: true},
		{name: "fresh", fresh: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cd := t.TempDir()
			if err := Dump(cd, mustPayload(t, []byte(`{"session_id":"old"}`)), t0); err != nil {
				t.Fatal(err)
			}
			path, _ := StatePath(cd, "old")
			mtime := t0.Add(-48 * time.Hour)
			if tc.fresh {
				mtime = t0
			}
			if err := os.Chtimes(path, mtime, mtime); err != nil {
				t.Fatal(err)
			}
			var release func()
			if tc.held {
				var ok bool
				var err error
				release, ok, err = fsio.TryLock(fsio.LockPath(path))
				if err != nil || !ok {
					t.Fatalf("hold session lock: %v %v", ok, err)
				}
				t.Cleanup(release)
			}
			now := t0.Add(sweepEvery + time.Minute)
			if err := Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), now); err != nil {
				t.Fatal(err)
			}
			wantGone := !tc.fresh && !tc.held
			for _, p := range []string{path, fsio.LockPath(path)} {
				if _, err := os.Stat(p); os.IsNotExist(err) != wantGone || (err != nil && !os.IsNotExist(err)) {
					t.Errorf("%s: want removed=%v, stat=%v", p, wantGone, err)
				}
			}
			if release != nil {
				release()
				if err := Dump(cd, mustPayload(t, []byte(`{"session_id":"cur"}`)), now.Add(sweepEvery+time.Minute)); err != nil {
					t.Fatal(err)
				}
				for _, p := range []string{path, fsio.LockPath(path)} {
					if _, err := os.Stat(p); !os.IsNotExist(err) {
						t.Errorf("released expired session not swept: %s: %v", p, err)
					}
				}
			}
		})
	}
}

func TestIsOursOwnership(t *testing.T) {
	cases := []struct {
		kind EntryKind
		cmd  string
		want bool
	}{
		{StatusLineEntry, "rota statusline dump", true},
		{StatusLineEntry, "rota statusline dump --then 'x'", true},
		{StatusLineEntry, "rota statusline dumpling", false},
		{StatusLineEntry, "echo 'rota statusline dump'", false},
		{HookEntry, "rota hook stop # rota-hook", true},
		{HookEntry, "~/bin/rota hook guard # rota-hook", true},
		{HookEntry, "other-tool --note '# rota-hook'", false},
		{HookEntry, "echo hi # rota-hook", false},
		{HookEntry, "rota hook stop # rota-hook-extra", false},
		{HookEntry, "mine.sh", false},
	}
	for _, c := range cases {
		if got := IsOurs(c.kind, c.cmd); got != c.want {
			t.Errorf("IsOurs(%d, %q) = %v, want %v", c.kind, c.cmd, got, c.want)
		}
	}
}

func TestUninstallKeepsForeignHookQuotingMarker(t *testing.T) {
	o := parse(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"other --note '# rota-hook'"}]}]}}`)
	if got := Uninstall(o); len(got) != 0 {
		t.Fatalf("removed foreign hook: %v", got)
	}
}

// TestMalformedHookShapes runs one table of malformed hook groups through
// read, install and uninstall: each shape sits beside a marked hook, is never
// reported, never counted as installed and never touched.
func TestMalformedHookShapes(t *testing.T) {
	marked := `{"type":"command","command":"rota hook stop # rota-hook"}`
	for name, junk := range map[string]string{
		"null hooks":             `{"hooks":null}`,
		"non-object group":       `"junk"`,
		"non-array hooks":        `{"hooks":"junk"}`,
		"non-object inner entry": `{"hooks":["junk",7]}`,
		"empty inner list":       `{"hooks":[]}`,
	} {
		src := `{"hooks":{"Stop":[` + junk + `,{"hooks":[` + marked + `]}]}}`
		t.Run(name, func(t *testing.T) {
			if _, ok := MarkedEvents(parse(t, src))["Stop"]; !ok {
				t.Error("read: marked Stop hook not reported")
			}
			o := parse(t, src)
			if _, err := Install(InstallIn{Scope: ScopeProject, Files: map[Scope]*jsonx.Object{ScopeProject: o}}); err != nil {
				t.Fatalf("install: %v", err)
			}
			stop, _ := getAny(getAny(o, hooksKey).(*jsonx.Object), "Stop").([]any)
			if len(stop) != 2 {
				t.Errorf("install: want the two groups kept, got %d:\n%s", len(stop), dump(t, o))
			}
			u := parse(t, src)
			if rm := Uninstall(u); len(rm) != 1 || rm[0] != "Stop" {
				t.Errorf("uninstall removed %v", rm)
			}
			stop, _ = getAny(getAny(u, hooksKey).(*jsonx.Object), "Stop").([]any)
			if len(stop) != 1 {
				t.Errorf("uninstall: want only the malformed group left, got %d:\n%s", len(stop), dump(t, u))
			}
		})
	}
}
