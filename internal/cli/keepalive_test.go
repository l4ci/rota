package cli

import (
	"fmt"
	"github.com/l4ci/rota/internal/keepstate"
	"github.com/l4ci/rota/internal/limits"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/roundlease"
)

// kaProject is a git project; runs pass --backoff 0 (the default wait is 5s).
func kaProject(t *testing.T, cfg string) string {
	t.Helper()
	dir := gitRepo(t)
	if cfg == "" {
		cfg = `{"git":{"baseBranch":"feat/x"},"orchestrator":{}}`
	}
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644)
	return dir
}

func kaHandoff(dir string) string {
	return hook.ResolveHandoff(orchestratorFacts(defaultDeps(), dir, config.Load(cfgdir.OSEnv(), dir)))
}

// kaChild is a shell child that counts its starts, records its arguments and
// writes a handoff on its first start and consumes it on the next, as the
// SessionStart hook does.
func kaChild(t *testing.T, dir string) []string {
	t.Helper()
	script := `n=$(cat "$1/count" 2>/dev/null || echo 0); n=$((n+1)); echo $n > "$1/count"
echo "$*" >> "$1/args"; echo "$ROTA_ROUND_HOLDER_PID" > "$1/holder"
if [ "$n" = 1 ]; then mkdir -p "$(dirname "$2")"; echo "<!-- rota-handoff: orchestrator -->" > "$2"; else rm -f "$2"; fi`
	return []string{"sh", "-c", script, "sh", t.TempDir(), kaHandoff(dir)}
}

func TestKeepaliveRunUsageErrors(t *testing.T) {
	dir := kaProject(t, "")
	for _, argv := range [][]string{
		{"keepalive", "run"},
		{"keepalive", "run", "claude"},
		{"keepalive", "run", "--"},
		{"keepalive", "run", "x", "--", "claude"},
		{"keepalive", "run", "--breaker", "0", "--", "true"},
		{"keepalive", "run", "--max-restarts", "-1", "--", "true"},
		{"keepalive", "run", "--backoff", "abc", "--", "true"},
		{"keepalive", "run", "--prompt", "", "--", "true"},
	} {
		if code, _, _ := rotaIn(t, dir, argv...); code != 2 {
			t.Errorf("%v: exit %d, want 2", argv, code)
		}
	}
	if code, _, _ := rotaIn(t, t.TempDir(), "keepalive", "run", "--", "true"); code != 3 {
		t.Errorf("outside a project: exit %d, want 3", code)
	}
	if code, _, _ := rotaIn(t, t.TempDir(), "keepalive", "status"); code != 3 {
		t.Errorf("status outside a project: exit %d, want 3", code)
	}
}

func TestKeepaliveRunAccountEnvironment(t *testing.T) {
	for _, switching := range []bool{false, true} {
		for _, override := range []bool{false, true} {
			t.Run(fmt.Sprintf("switch=%v/override=%v", switching, override), func(t *testing.T) {
				ambient, explicit := t.TempDir(), t.TempDir()
				t.Setenv("CLAUDE_CONFIG_DIR", ambient)
				dir := kaProject(t, fmt.Sprintf(`{"git":{"baseBranch":"feat/x"},"orchestrator":{"switchOnUsage":%t},"round":{"accounts":[{"kind":"claude","name":"ambient","dir":%q},{"kind":"claude","name":"explicit","dir":%q}]}}`, switching, ambient, explicit))
				seen := filepath.Join(t.TempDir(), "account")
				argv := []string{"keepalive", "run", "--no-limits", "--backoff", "0"}
				wantDir, wantAccount := ambient, "ambient"
				if override {
					argv = append(argv, "--config-dir", explicit)
					wantDir, wantAccount = explicit, "explicit"
				}
				argv = append(argv, "--", "sh", "-c", `printf '%s' "$CLAUDE_CONFIG_DIR" > "$1"`, "sh", seen)
				if code, out, errOut := rotaIn(t, dir, argv...); code != 0 {
					t.Fatalf("exit %d: %s %s", code, out, errOut)
				}
				if got, err := os.ReadFile(seen); err != nil || string(got) != wantDir {
					t.Fatalf("child account = %q, %v; want %q", got, err, wantDir)
				}
				if switching {
					cd, err := rotastatetest.CommonDir(dir)
					if err != nil {
						t.Fatal(err)
					}
					st, found, err := keepstate.ReadState(keepstate.StatePath(cd))
					if err != nil || !found || st.Account != wantAccount {
						t.Fatalf("usage switch account = %q, found=%v, err=%v; want %q", st.Account, found, err, wantAccount)
					}
				}
			})
		}
	}
}

func TestKeepaliveRunRestartsOnFreshHandoff(t *testing.T) {
	dir := kaProject(t, "")
	child := kaChild(t, dir)
	deps := testDeps()
	deps.PID = func() int { return 4242 }
	deps.HolderPID = func() int { return 9000 } // the lease ancestor is not the supervisor
	le := roundlease.Env{Host: "test", Now: deps.Now,
		Alive:     func(pid int) bool { return pid == 4242 },
		StartTime: func(pid int) (uint64, bool) { return 99, pid == 4242 },
	}
	deps.LeaseEnv = func() roundlease.Env { return le }
	code, out, errOut := rotaInWith(t, deps, dir, append([]string{"keepalive", "run", "--backoff", "0", "--prompt", "go on", "--json", "--"}, child...)...)
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["stopReason"] != "no-handoff" || d["restarts"] != float64(1) || d["changed"] != true {
		t.Fatalf("data %v", d)
	}
	if n, _ := os.ReadFile(filepath.Join(child[4], "count")); strings.TrimSpace(string(n)) != "2" {
		t.Errorf("starts: %q", n)
	}
	args, _ := os.ReadFile(filepath.Join(child[4], "args"))
	lines := strings.Split(strings.TrimSpace(string(args)), "\n")
	if len(lines) != 2 || strings.HasSuffix(lines[0], "go on") || !strings.HasSuffix(lines[1], "go on") {
		t.Errorf("the prompt goes last, on the restart only: %q", lines)
	}
	if h, _ := os.ReadFile(filepath.Join(child[4], "holder")); strings.TrimSpace(string(h)) != "4242" {
		t.Errorf("child must see ROTA_ROUND_HOLDER_PID: %q", h)
	}
	cd, _ := rotastatetest.CommonDir(dir)
	if _, st, _ := le.Read(cd); st != roundlease.None {
		t.Errorf("lease must be released: %v", st)
	}
	code, out, _ = rotaIn(t, dir, "keepalive", "status", "--json")
	sd := data(t, out)
	ks, _ := sd["keepalive"].(map[string]any)
	if code != 0 || sd["running"] != false || ks["status"] != "stopped" || ks["stopReason"] != "no-handoff" {
		t.Errorf("status after: %v", sd)
	}
	if l := sd["lease"].(map[string]any); l["state"] != "none" || l["holderPid"] != nil {
		t.Errorf("lease: %v", l)
	}
}

func TestKeepaliveRunBreakerExitsOneWithoutEscalateIssue(t *testing.T) {
	dir := kaProject(t, `{"git":{"baseBranch":"feat/x"}}`)
	h := kaHandoff(dir)
	os.MkdirAll(filepath.Dir(h), 0o755)
	os.WriteFile(h, []byte("x"), 0o644)
	code, out, errOut := rotaIn(t, dir, "keepalive", "run", "--backoff", "0", "--breaker", "2", "--json", "--", "true")
	if code != 1 {
		t.Fatalf("exit %d: %s", code, out)
	}
	d := data(t, out)
	if d["stopReason"] != "breaker" || d["restarts"] != float64(1) || d["noProgress"] != float64(2) || d["escalation"] != nil {
		t.Fatalf("data %v", d)
	}
	if !strings.Contains(out, "escalateIssue is unset") || !strings.Contains(errOut, "escalateIssue is unset") {
		t.Errorf("the warning is missing: %s | %s", out, errOut)
	}
}

func TestKeepaliveRunRefusedWhileLeaseHeldAndCommandMissing(t *testing.T) {
	dir := kaProject(t, "")
	cd, _ := rotastatetest.CommonDir(dir)
	env := roundlease.DefaultEnv()
	// pid 1 is alive and never us.
	if _, _, _, err := env.Acquire(cd, dir, roundlease.Holder{PID: 1, Start: mustStart(env, 1)}, 3); err != nil {
		t.Fatal(err)
	}
	code, out, _ := rotaIn(t, dir, "keepalive", "run", "--json", "--", "true")
	d := data(t, out)
	if code != 4 || d["blockedBy"] != "lease held" || d["changed"] != false {
		t.Fatalf("exit %d data %v", code, d)
	}
	_, out, _ = rotaIn(t, dir, "keepalive", "status", "--json")
	if l := data(t, out)["lease"].(map[string]any); l["state"] != "live" || l["holderPid"] != float64(1) || l["round"] != float64(3) {
		t.Errorf("status lease: %v", l)
	}
	os.Remove(roundlease.Path(cd))
	if code, _, _ := rotaIn(t, dir, "keepalive", "run", "--", "/nonexistent/claude"); code != 5 {
		t.Errorf("a command that cannot run: exit %d, want 5", code)
	}
	if _, st, _ := env.Read(cd); st != roundlease.None {
		t.Errorf("a failed start must not leave the lease: %v", st)
	}
}

func mustStart(e roundlease.Env, pid int) uint64 { s, _ := e.StartTime(pid); return s }

func TestKeepaliveRunsTheLimitsLoopUnlessTold(t *testing.T) {
	for _, noLimits := range []bool{false, true} {
		dir := kaProject(t, "")
		cd, _ := rotastatetest.CommonDir(dir)
		out := filepath.Join(t.TempDir(), "seen")
		// the child waits for the loop's record to appear, or gives up
		script := `i=0; while [ ! -e "$1" ] && [ $i -lt 50 ]; do sleep 0.1; i=$((i+1)); done; if [ -e "$1" ]; then echo yes > "$2"; else echo no > "$2"; fi`
		argv := []string{"keepalive", "run", "--backoff", "0", "--json"}
		if noLimits {
			argv = append(argv, "--no-limits")
		}
		argv = append(argv, "--", "sh", "-c", script, "sh", limits.WatchPath(cd), out)
		if code, o, e := rotaIn(t, dir, argv...); code != 0 {
			t.Fatalf("exit %d: %s %s", code, o, e)
		}
		b, _ := os.ReadFile(out)
		want := "yes"
		if noLimits {
			want = "no"
		}
		if strings.TrimSpace(string(b)) != want {
			t.Errorf("--no-limits=%v: the watcher record was %q, want %q", noLimits, b, want)
		}
		if _, found := limits.ReadWatching(cd); found {
			t.Errorf("--no-limits=%v: the record must be gone after the run", noLimits)
		}
	}
	dir := kaProject(t, `{"git":{"baseBranch":"feat/x"},"limits":{"resumePrompt":""}}`)
	if code, _, _ := rotaIn(t, dir, "keepalive", "run", "--", "true"); code != 5 {
		t.Errorf("a bad limits key must exit 5, got %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "keepalive", "run", "--no-limits", "--", "true"); code != 0 {
		t.Errorf("--no-limits must not read the limits keys, got %d", code)
	}
}

// A bad hand-edited value is the user's to fix: exit 5 with the key and the
// command that repairs it, and no rota mistake (#4838).
func TestBadHandEditedKeysExit5(t *testing.T) {
	for _, tc := range []struct {
		key, cfg string
		argv     []string
	}{
		{"limits.resumePrompt", `{"limits":{"resumePrompt":""}}`, []string{"limit", "watch"}},
		{"limits.resumePrompt", `{"limits":{"resumePrompt":""}}`, []string{"keepalive", "run", "--", "true"}},
		{"orchestrator.escalateIssue", `{"orchestrator":{"escalateIssue":-3}}`, []string{"limit", "watch"}},
		{"orchestrator.escalateIssue", `{"orchestrator":{"escalateIssue":"nope"}}`, []string{"keepalive", "run", "--", "true"}},
		{"orchestrator.restartPrompt", `{"orchestrator":{"restartPrompt":""}}`, []string{"keepalive", "run", "--", "true"}},
		{"limits.mode", `{"limits":{"mode":"wait"}}`, []string{"limit", "watch"}},
		{"limits.mode", `{"limits":{"mode":"wait"}}`, []string{"keepalive", "run", "--", "true"}},
	} {
		dir := kaProject(t, tc.cfg)
		code, _, stderr := rotaIn(t, dir, tc.argv...)
		if code != ExitUnavailable || !strings.Contains(stderr, "rota config set "+tc.key+" ") {
			t.Errorf("%s %v: code=%d stderr=%s", tc.cfg, tc.argv, code, stderr)
		}
	}
}

// Policy of `keepalive status`: a keepalive.json that does not parse refuses
// with the file named; it never reads as "not running".
func TestKeepaliveStatusRefusesCorruptState(t *testing.T) {
	dir := kaProject(t, "")
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(keepstate.StatePath(cd)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keepstate.StatePath(cd), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaIn(t, dir, "keepalive", "status")
	if code != ExitUnavailable || !strings.Contains(out+errOut, keepstate.FileName) {
		t.Fatalf("exit %d, want %d naming %s: %q %q", code, ExitUnavailable, keepstate.FileName, out, errOut)
	}
}

// A running state whose pid is dead reads "stopped" in the text as in the JSON.
func TestKeepaliveStatusTextForDeadPid(t *testing.T) {
	dir := kaProject(t, "")
	cd, err := rotastatetest.CommonDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := keepstate.WriteState(keepstate.StatePath(cd), keepstate.State{PID: 999999999, Status: keepstate.StatusRunning}); err != nil {
		t.Fatal(err)
	}
	code, out, _ := rotaIn(t, dir, "keepalive", "status")
	if code != 0 || strings.Contains(out, "keepalive: running") || !strings.Contains(out, "keepalive: stale") {
		t.Errorf("exit %d text %q", code, out)
	}
}
