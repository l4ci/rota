package cli

import (
	"bytes"
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/ledger"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/worker"
)

// hostTripwire puts failing herdr, tmux, gh and glab first on PATH for one
// test and clears the host env. This round runs inside herdr and tmux, so a
// test that reached a real one could kill live agents. The test fails if any
// tripwire was hit.
func hostTripwire(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")
	for _, bin := range []string{"herdr", "tmux", "gh", "glab"} {
		script := fmt.Sprintf("#!/bin/sh\necho \"%s $*\" >> '%s'\nexit 99\n", bin, hit)
		if err := os.WriteFile(filepath.Join(dir, bin), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range []string{"TMUX", "TMUX_PANE", "HERDR_ENV", "HERDR_WORKSPACE_ID", "HERDR_PANE_ID", "HERDR_SOCKET_PATH", "ROTA_ACCOUNT_USAGE_DIR"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Cleanup(func() {
		if b, err := os.ReadFile(hit); err == nil {
			t.Errorf("test reached a real host or forge binary:\n%s", b)
		}
	})
}

func workerProject(t *testing.T, cfg string) string {
	t.Helper()
	hostTripwire(t)
	dir := gitRepo(t)
	gittest.Run(t, dir, "branch", "-m", "main")
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".worktrees/\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".rota", "config.json"), []byte(cfg), 0o644)
	gittest.Run(t, dir, "add", ".gitignore")
	gittest.Run(t, dir, "commit", "-q", "-m", "ignore")
	return dir
}

func TestWorkerPoolVerbs(t *testing.T) {
	dir := workerProject(t, `{}`)

	code, _, errOut := rotaIn(t, dir, "worker", "pool", "init", "--json")
	if code != 2 || !strings.Contains(errOut, "--slots must be a positive integer") {
		t.Fatalf("init without --slots: %d %s", code, errOut)
	}
	for _, bad := range []string{"0", "-1", "x", "1.5"} {
		if code, _, _ := rotaIn(t, dir, "worker", "pool", "init", "--slots", bad); code != 2 {
			t.Errorf("--slots %s: exit %d, want 2", bad, code)
		}
	}
	code, out, _ := rotaIn(t, dir, "worker", "pool", "init", "--slots", "2", "--base", "main", "--json")
	d := data(t, out)
	if code != 0 || d["session"] != "rota" || d["base"] != "main" || d["changed"] != true || len(d["slots"].([]any)) != 2 {
		t.Fatalf("init: %d %v", code, d)
	}
	slot := d["slots"].([]any)[0].(map[string]any)
	if _, has := slot["task"]; has {
		t.Errorf("null registry fields must be absent: %v", slot)
	}
	_, out, _ = rotaIn(t, dir, "worker", "pool", "init", "--slots", "2", "--base", "main", "--json")
	if data(t, out)["changed"] != false {
		t.Error("idempotent re-init must report changed=false")
	}
	if code, _, errOut := rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "nope"); code != 3 {
		t.Errorf("unknown base: %d %s", code, errOut)
	}

	code, out, _ = rotaIn(t, dir, "worker", "pool", "list")
	if code != 0 || len(strings.Split(strings.TrimSpace(out), "\n")) != 2 || !strings.HasPrefix(out, "w1\tidle\trota-worker/w1\t") {
		t.Errorf("list text: %d %q", code, out)
	}

	if code, _, _ := rotaIn(t, dir, "worker", "pool", "reap"); code != 2 {
		t.Errorf("reap with nothing: %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "pool", "reap", "w1", "--all"); code != 2 {
		t.Errorf("reap with both: %d", code)
	}
	code, out, _ = rotaIn(t, dir, "worker", "pool", "reap", "w1", "ghost", "--json")
	d = data(t, out)
	if code != 0 || d["changed"] != true || len(d["reaped"].([]any)) != 1 {
		t.Errorf("reap: %d %v", code, d)
	}
	code, out, _ = rotaIn(t, dir, "worker", "pool", "reap", "ghost", "--json")
	if d = data(t, out); code != 0 || d["changed"] != false {
		t.Errorf("reap of an unknown slot is a no-op: %d %v", code, d)
	}
}

func TestWorkerResetVerb(t *testing.T) {
	dir := workerProject(t, `{}`)
	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	wt := filepath.Join(dir, ".worktrees", "w1")

	code, out, _ := rotaIn(t, dir, "worker", "reset", "w1", "--check-only", "--json")
	if d := data(t, out); code != 0 || d["clean"] != true || d["changed"] != false {
		t.Fatalf("check-only on a clean slot: %d %v", code, d)
	}

	os.WriteFile(filepath.Join(wt, "dirty.txt"), []byte("x"), 0o644)
	code, out, errOut := rotaIn(t, dir, "worker", "reset", "w1", "--check-only", "--json")
	d := data(t, out)
	if code != 1 || d["clean"] != false || len(d["dirty"].([]any)) != 1 || !strings.Contains(errOut, "REFUSED w1") {
		t.Fatalf("check-only on a dirty slot: %d %v %s", code, d, errOut)
	}
	code, out, _ = rotaIn(t, dir, "worker", "reset", "w1", "--task", "T1", "--json")
	if d = data(t, out); code != 4 || d["clean"] != false || d["changed"] != false || d["blockedBy"] != "slot holds work" {
		t.Fatalf("reset of a dirty slot: %d %v", code, d)
	}

	os.Remove(filepath.Join(wt, "dirty.txt"))
	code, out, _ = rotaIn(t, dir, "worker", "reset", "w1", "--task", "T1", "--json")
	d = data(t, out)
	if code != 0 || d["branch"] != "rota-worker/w1-t1" || d["base"] != "main" || d["changed"] != true || d["sha"] == "" {
		t.Fatalf("reset: %d %v", code, d)
	}

	if code, _, _ := rotaIn(t, dir, "worker", "reset", "ghost"); code != 3 {
		t.Errorf("unknown slot: %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "reset"); code != 2 {
		t.Errorf("no slot: %d", code)
	}
}

func TestWorkerAccountVerbs(t *testing.T) {
	logins := t.TempDir()
	for _, n := range []string{"a", "b"} {
		os.MkdirAll(filepath.Join(logins, n), 0o755)
		os.WriteFile(filepath.Join(logins, n, ".credentials.json"), []byte(`{"claudeAiOauth":{"accessToken":"t"}}`), 0o600)
	}
	cfg := `{"round":{"accounts":[{"kind":"claude","name":"alpha","dir":"` + filepath.Join(logins, "a") + `"},{"kind":"claude","name":"beta","dir":"` + filepath.Join(logins, "b") + `"},{"kind":"codex","name":"cx","dir":"/h/cx"}]}}`
	dir := workerProject(t, cfg)
	usage := t.TempDir()
	os.WriteFile(filepath.Join(usage, "alpha.json"), []byte(`{"five_hour":{"utilization":90,"resets_at":null},"seven_day":{"utilization":10,"resets_at":null}}`), 0o644)
	os.WriteFile(filepath.Join(usage, "beta.json"), []byte(`{"five_hour":{"utilization":20,"resets_at":null},"seven_day":{"utilization":10,"resets_at":null}}`), 0o644)
	t.Setenv("ROTA_ACCOUNT_USAGE_DIR", usage)

	code, out, _ := rotaIn(t, dir, "worker", "account", "list", "--json")
	d := data(t, out)
	rows := d["accounts"].([]any)
	if code != 0 || len(rows) != 3 || rows[0].(map[string]any)["headroom"] != 10.0 || rows[1].(map[string]any)["verdict"] != "free" {
		t.Fatalf("list: %d %v", code, d)
	}
	if rows[0].(map[string]any)["kind"] != harness.Claude || rows[1].(map[string]any)["kind"] != harness.Claude {
		t.Errorf("list rows do not show the account kind: %v", rows)
	}
	quotaRow := rows[2].(map[string]any)
	quota := quotaRow["quota"].(map[string]any)
	if quotaRow["kind"] != harness.Codex || quotaRow["name"] != "cx" || quotaRow["headroom"] != nil || quota["status"] != "unavailable" || quota["weekly"] != nil || quota["reason"] == "" {
		t.Errorf("configured Codex row must be explicit quota data, independent of meter policy: %v", quotaRow)
	}
	if _, has := rows[0].(map[string]any)["resetsAt"]; has {
		t.Error("null fields must be absent")
	}
	code, out, _ = rotaIn(t, dir, "worker", "account", "list")
	if code != 0 || !strings.Contains(out, "alpha        claude   free      5h=90%   7d=10%") {
		t.Errorf("list text: %q", out)
	}
	// assign would take beta (more headroom): the list says so, on that row only.
	if rows[0].(map[string]any)["picked"] != nil || rows[1].(map[string]any)["picked"] != true {
		t.Errorf("list must mark the account assign picks: %v", rows)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "beta") != strings.Contains(l, "assign picks this") {
			t.Errorf("pick note on the wrong row: %q", l)
		}
	}

	code, out, _ = rotaIn(t, dir, "worker", "account", "pick", "--json")
	if d = data(t, out); code != 0 || d["found"] != true || d["account"] != "beta" {
		t.Errorf("pick: %d %v", code, d)
	}
	code, out, _ = rotaIn(t, dir, "worker", "account", "pick", "--exclude", "beta,alpha", "--json")
	if d = data(t, out); code != 1 || d["found"] != false {
		t.Errorf("pick with nothing left: %d %v", code, d)
	}

	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	code, out, _ = rotaIn(t, dir, "worker", "account", "assign", "w1", "--account", "alpha", "--json")
	if d = data(t, out); code != 0 || d["account"] != "alpha" || d["kind"] != harness.Claude || d["changed"] != true {
		t.Errorf("assign: %d %v", code, d)
	}
	code, out, _ = rotaIn(t, dir, "worker", "account", "assign", "w1", "--account", "alpha", "--json")
	if d = data(t, out); code != 0 || d["changed"] != false {
		t.Errorf("assign again: %d %v", code, d)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "account", "assign", "w1", "--account", "cx"); code != 3 {
		t.Errorf("a codex entry is not a Claude slot account: %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "account", "assign", "w1", "--account", "ghost"); code != 3 {
		t.Errorf("unknown account: %d", code)
	}
}

// ── host verbs, with the host swapped for a fake ────────────────────────────

type cliHost struct {
	spawnOpts host.SpawnOpts
	herdr     bool
	inSession bool
	sendErr   error
	core      bool // keeps delivery receipts, as herdr-core does
	calls     []string
}

func (h *cliHost) Kind() host.Kind {
	if h.herdr {
		return host.Herdr
	}
	return host.Tmux
}

func (h *cliHost) Capabilities() host.Capabilities {
	c := host.CapabilitiesOf(h)
	if h.herdr {
		c.InSessionRule = &host.InSessionRule{Pane: "herdr pane", Env: "HERDR_ENV=1"}
		c.LaunchKindBound = true
	}
	if h.core {
		c.DeliveryReconciler = cliReceipts{}
	}
	return c
}

type cliReceipts struct{}

func (cliReceipts) ConfirmNotSubmitted(context.Context, string, string) error { return nil }

func (h *cliHost) Require() error  { return nil }
func (h *cliHost) InSession() bool { return h.inSession }
func (h *cliHost) Where() string   { return "main" }
func (h *cliHost) Spawn(_ context.Context, o host.SpawnOpts) (string, error) {
	h.calls = append(h.calls, "spawn")
	h.spawnOpts = o
	return "rota:" + o.Slot, nil
}
func (h *cliHost) Send(_ context.Context, slot, handle, file string) error {
	b, _ := os.ReadFile(file)
	h.calls = append(h.calls, "send:"+string(b))
	return h.sendErr
}
func (h *cliHost) ReadPane(context.Context, string, string, int) (host.PaneRead, error) {
	return host.PaneRead{Text: "static\n", History: true, Unwrapped: true}, nil
}
func (h *cliHost) Status(context.Context, string, string) host.AgentStatus { return host.AgentStatus{} }
func (h *cliHost) Kill(context.Context, string, string) error {
	h.calls = append(h.calls, "kill")
	return nil
}

func useHost(d *Deps, h host.Host) {
	d.WorkerEnv = func() worker.Env {
		return worker.Env{NewHost: func(host.Kind) host.Host { return h }, Sleep: func(time.Duration) {}}
	}
}

func TestWorkerDispatchVerb(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	h := &cliHost{inSession: true}
	useHost(deps, h)
	brief := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(brief, []byte("hello\n"), 0o644)

	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1"); code != 2 {
		t.Errorf("no --body-file: %d", code)
	}
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--round", "x"); code != 2 {
		t.Errorf("bad --round: %d", code)
	}
	code, out, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--round", "2", "--json")
	d := data(t, out)
	if code != 0 || d["slot"] != "w1" || d["handle"] != "rota:w1" || d["task"] != "T1" || d["round"] != 2.0 || d["relay"] != false || d["changed"] != true {
		t.Fatalf("dispatch: %d %v", code, d)
	}
	if got := strings.Join(h.calls, ","); got != "kill,spawn,send:<rota-relay round=\"2\" from=\"orchestrator\">\nhello\n</rota-relay>\n" {
		t.Errorf("calls = %q", got)
	}
	code, out, _ = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--json")
	if d = data(t, out); code != 0 || d["relay"] != true {
		t.Errorf("relay: %d %v", code, d)
	}

	// the contract's split: never submitted is retry (6), a dialog is unavailable (5)
	h.sendErr = host.ErrNotSubmitted
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay"); code != 6 {
		t.Errorf("never submitted: %d, want 6", code)
	}
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "ghost", "--body-file", brief); code != 3 {
		t.Errorf("unknown slot: %d", code)
	}
}

// A dialog refusal is exit 5, and its envelope still names what blocked it; a
// Core host keeps its delivery data beside it.
func TestWorkerDispatchDialogEnvelope(t *testing.T) {
	for name, core := range map[string]bool{"tmux": false, "core": true} {
		t.Run(name, func(t *testing.T) {
			deps := testDeps()
			dir := workerProject(t, `{}`)
			rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
			h := &cliHost{inSession: true, core: core}
			useHost(deps, h)
			brief := filepath.Join(t.TempDir(), "b.md")
			os.WriteFile(brief, []byte("hello\n"), 0o644)
			check := func(step string, changed bool, args ...string) {
				t.Helper()
				code, out, errs := rotaInWith(t, deps, dir, append([]string{"worker", "dispatch", "w1", "--body-file", brief, "--json"}, args...)...)
				d := data(t, out)
				if code != 5 || d["blockedBy"] != "dialog" || d["changed"] != changed {
					t.Fatalf("%s: %d %v %s", step, code, d, errs)
				}
				if core && (d["slot"] != "w1" || d["handle"] != "rota:w1" || d["delivery"] != "not-submitted") {
					t.Errorf("%s: delivery data lost: %v", step, d)
				}
			}
			h.sendErr = host.ErrDialogOpen
			check("task", true, "--task", "T1")
			if core {
				// The same brief again only resends the saved delivery: the
				// slot is not killed, respawned or reset.
				before := len(h.calls)
				check("resend", false, "--task", "T1")
				for _, c := range h.calls[before:] {
					if c == "kill" || c == "spawn" {
						t.Errorf("resend replaced the session: %q", h.calls[before:])
					}
				}
			}
			check("relay", true, "--relay")
		})
	}
}

func TestWorkerDispatchBodyFromStdin(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	h := &cliHost{inSession: true}
	useHost(deps, h)
	old, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(old)
	var so, se bytes.Buffer
	code := mainWith(deps, []string{"worker", "dispatch", "w1", "--body-file", "-", "--task", "T1"}, strings.NewReader("from stdin\n"), &so, &se)
	if code != 0 || !strings.HasSuffix(strings.Join(h.calls, ","), "\nfrom stdin\n</rota-relay>\n") {
		t.Errorf("exit %d calls %q err %s", code, h.calls, se.String())
	}
}

func TestWorkerPollVerb(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	useHost(deps, &cliHost{inSession: true})
	code, out, _ := rotaInWith(t, deps, dir, "worker", "poll", "--settle", "0", "--json")
	d := data(t, out)
	rows := d["slots"].([]any)
	if code != 0 || len(rows) != 1 || rows[0].(map[string]any)["state"] != "idle" || d["changed"] != false {
		t.Fatalf("poll: %d %v", code, d)
	}
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "poll", "ghost"); code != 3 {
		t.Errorf("unknown slot: %d", code)
	}
}

func TestWorkerPollAdapter(t *testing.T) {
	dir := workerProject(t, `{}`)
	deps := testDeps()
	deps.WorkerPoll = func(ctx context.Context, root string, opts worker.PollOpts) (worker.PollResult, error) {
		if ctx.Err() != nil || root != dir || opts.Slot != "sam" || opts.Lines != 17 || opts.Settle != 500*time.Millisecond {
			t.Fatalf("poll arguments: root=%q opts=%+v context=%v", root, opts, ctx.Err())
		}
		return worker.PollResult{Slots: []worker.PollRow{{Name: "sam", State: worker.StateBlocked, Evidence: "which?"}}}, nil
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "poll", "sam", "--lines", "17", "--settle", "0.5", "--json")
	if code != 0 {
		t.Fatalf("poll adapter: %d %s", code, errs)
	}
	rows := data(t, out)["slots"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["state"] != "blocked" || rows[0].(map[string]any)["evidence"] != "which?" {
		t.Fatalf("adapter result lost: %v", rows)
	}
	deps.WorkerPoll = func(context.Context, string, worker.PollOpts) (worker.PollResult, error) {
		return worker.PollResult{}, Usage("poll unavailable")
	}
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "poll"); code != 2 {
		t.Errorf("adapter error: exit %d, want 2", code)
	}
}

// Release dependencies must poll the host even if old smoke variables leaked
// into the caller's environment.
func TestWorkerPollIgnoresFixtureEnv(t *testing.T) {
	dir := workerProject(t, `{}`)
	fx := filepath.Join(t.TempDir(), "pane.txt")
	if err := os.WriteFile(fx, []byte("ROTA-BLOCKED w1: fixture only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ROTA_TEST_POLL_FIXTURE", fx)
	t.Setenv("ROTA_TEST_POLL_KIND", harness.Codex)
	t.Setenv("ROTA_TEST_POLL_STATUS", "working")
	deps := testDeps()
	useHost(deps, &cliHost{inSession: true})
	if code, _, errs := rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main"); code != 0 {
		t.Fatalf("pool init: %d %s", code, errs)
	}
	code, out, errs := rotaInWith(t, deps, dir, "worker", "poll", "w1", "--settle", "0", "--json")
	if code != 0 {
		t.Fatalf("poll: %d %s", code, errs)
	}
	rows := data(t, out)["slots"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["state"] != "idle" {
		t.Fatalf("poll must classify the injected host, got %v", rows)
	}
}

func TestWorkerSessionVerbs(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{}`)
	h := &cliHost{}
	useHost(deps, h)
	code, out, _ := rotaInWith(t, deps, dir, "worker", "session", "check", "--json")
	if d := data(t, out); code != 1 || d["inside"] != false {
		t.Errorf("outside: %d %v", code, d)
	}
	h.inSession = true
	code, out, _ = rotaInWith(t, deps, dir, "worker", "session", "check", "--json")
	if d := data(t, out); code != 0 || d["inside"] != true || d["where"] != "main" {
		t.Errorf("inside: %d %v", code, d)
	}
	code, out, _ = rotaInWith(t, deps, dir, "worker", "session", "ensure", "--json")
	if d := data(t, out); code != 0 || d["handedOff"] != false || d["changed"] != false || d["inside"] != true {
		t.Errorf("ensure inside: %d %v", code, d)
	}
}

func TestWorkerGateVerb(t *testing.T) {
	dir := workerProject(t, `{"ship":{"review":"none"},"test":{"full":["test -f feature.txt"]}}`)
	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	wt := filepath.Join(dir, ".worktrees", "w1")
	git := func(d string, args ...string) {
		t.Helper()
		gittest.Run(t, d, args...)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "gate", "w1"); code != 2 {
		t.Errorf("no --base: %d", code)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "gate", "ghost", "--base", "main"); code != 3 {
		t.Errorf("unknown slot: %d", code)
	}
	os.WriteFile(filepath.Join(wt, "feature.txt"), []byte("f"), 0o644)
	git(wt, "add", "feature.txt")
	git(wt, "commit", "-q", "-m", "feature")

	code, out, _ := rotaIn(t, dir, "worker", "gate", "w1", "--base", "main", "--check-only", "--json")
	d := data(t, out)
	if code != 0 || d["verdict"] != "fresh" || d["changed"] != false || d["branch"] != "rota-worker/w1" {
		t.Fatalf("check-only: %d %v", code, d)
	}

	// main moves on a file the slot also added: the merge conflicts, so the slot
	// is stale, a verdict on exit 1 with the answer in data
	os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("m"), 0o644)
	git(dir, "add", "feature.txt")
	git(dir, "commit", "-q", "-m", "main moves")
	code, out, errOut := rotaIn(t, dir, "worker", "gate", "w1", "--base", "main", "--json")
	if d = data(t, out); code != 1 || d["verdict"] != "stale" || d["changed"] != false || !strings.Contains(errOut, "STALE w1") {
		t.Fatalf("stale: %d %v %s", code, d, errOut)
	}
	if code, _, _ := rotaIn(t, dir, "worker", "gate", "w1", "--base", "nope"); code != 3 {
		t.Errorf("unknown base: %d", code)
	}

	git(wt, "merge", "-q", "-X", "ours", "main", "-m", "sync")
	code, out, _ = rotaIn(t, dir, "worker", "gate", "w1", "--base", "main", "--json")
	d = data(t, out)
	if code != 0 || d["verdict"] != "pass" || d["changed"] != true || d["verified"].([]any)[0] != "test -f feature.txt" || d["verifySkipped"] != false || d["sha"] == nil {
		t.Fatalf("pass: %d %v", code, d)
	}
	if _, err := os.Stat(filepath.Join(dir, "feature.txt")); err != nil {
		t.Error("the slot's work is not on main")
	}
	// the merge commit is on main but not on the slot's branch, so it is stale again
	if code, _, _ = rotaIn(t, dir, "worker", "gate", "w1", "--base", "main"); code != 1 {
		t.Errorf("re-gating a merged slot: %d, want 1 (stale)", code)
	}
}

func TestWorkerDispatchRefusalEnvelopeCarriesData(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{"round":{"commands":{"claude":"claude --resume"}}}`)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	useHost(deps, &cliHost{inSession: true})
	brief := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(brief, []byte("x"), 0o644)
	code, out, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--json")
	d := data(t, out)
	if code != 4 || d["blockedBy"] != "resume flag" || d["changed"] != false {
		t.Errorf("%d %s", code, out)
	}
}

func TestWorkerSessionEnsureHerdrOutsideCarriesBlockedBy(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{"round":{"dispatch":"herdr"}}`)
	useHost(deps, &cliHost{herdr: true})
	code, out, _ := rotaInWith(t, deps, dir, "worker", "session", "ensure", "--json")
	d := data(t, out)
	if code != 4 || d["blockedBy"] != "outside herdr" || d["changed"] != false {
		t.Errorf("%d %s", code, out)
	}
}

// useCodex swaps in a host and scripted codex/herdr runners: no real binary is
// reachable. version is codex's `--version` stdout.
// codexHelp is the `codex --help` the fake prints: every default launch flag
// except the one in lacks.
func codexHelp(lacks string) string {
	return strings.ReplaceAll(`Usage: codex [OPTIONS]

Options:
  -m, --model <MODEL>
      --dangerously-bypass-approvals-and-sandbox
      --dangerously-bypass-hook-trust
      --no-daemon
      --no-alt-screen
`, lacks+"\n", "\n")
}

func useCodex(d *Deps, h host.Host, version string, loggedIn bool) {
	useCodexLacking(d, h, version, loggedIn, "")
}

func useCodexLacking(d *Deps, h host.Host, version string, loggedIn bool, lacks string) {
	d.WorkerEnv = func() worker.Env {
		return worker.Env{
			NewHost:  func(host.Kind) host.Host { return h },
			Sleep:    func(time.Duration) {},
			LookPath: func(n string) (string, error) { return "/fake/" + n, nil },
			Run: func(_ context.Context, name string, args, _ []string) (host.Result, error) {
				switch filepath.Base(name) + " " + strings.Join(args, " ") {
				case "codex --version":
					return host.Result{Stdout: version}, nil
				case "codex --help":
					return host.Result{Stdout: codexHelp(lacks)}, nil
				case "codex login status":
					if !loggedIn {
						return host.Result{ExitCode: 1}, nil
					}
				case "herdr integration status":
					return host.Result{Stdout: "codex: current (v8)\n"}, nil
				}
				return host.Result{}, nil
			},
		}
	}
}

func TestWorkerDispatchKindFlag(t *testing.T) {
	deps := testDeps()
	dir := workerProject(t, `{"round":{"dispatch":"herdr"}}`)
	rotaInWith(t, deps, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	brief := filepath.Join(t.TempDir(), "b.md")
	os.WriteFile(brief, []byte("hello\n"), 0o644)

	useCodex(deps, &cliHost{herdr: true, inSession: true}, "codex-cli 0.159.2\n", true)
	if code, _, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--kind", "gemini"); code != 2 {
		t.Errorf("a bad --kind: %d, want 2", code)
	}
	code, out, _ := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T1", "--kind", "codex", "--json")
	if d := data(t, out); code != 0 || d["kind"] != harness.Codex {
		t.Fatalf("codex dispatch: %d %s", code, out)
	}
	code, out, _ = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--relay", "--kind", "codex", "--json")
	if d := data(t, out); code != 0 {
		t.Fatalf("relay: %d %s", code, out)
	} else if _, has := d["kind"]; has {
		t.Errorf("a relay ignores kind and reports none: %s", out)
	}

	// a newer codex passes; a missing launch flag is exit 4 naming it, and
	// the deprecated flag warns and changes nothing
	useCodex(deps, &cliHost{herdr: true, inSession: true}, "codex-cli 0.200.0\n", true)
	code, out, stderr := rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T2", "--kind", "codex", "--json")
	if code != 0 || strings.Contains(stderr, "supported range") {
		t.Errorf("new codex: %d %s %s", code, out, stderr)
	}
	useCodexLacking(deps, &cliHost{herdr: true, inSession: true}, "codex-cli 0.200.0\n", true, "--no-daemon")
	code, out, stderr = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T2", "--kind", "codex", "--accept-codex-version", "--json")
	if d := data(t, out); code != 4 || d["blockedBy"] != "codex flags" || d["changed"] != false || !strings.Contains(stderr, "--no-daemon") || !strings.Contains(stderr, "--accept-codex-version is deprecated") {
		t.Errorf("flag refusal: %d %s %s", code, out, stderr)
	}

	// an unlogged slot is exit 5 with the login hint
	useCodex(deps, &cliHost{herdr: true, inSession: true}, "codex-cli 0.159.2\n", false)
	code, _, stderr = rotaInWith(t, deps, dir, "worker", "dispatch", "w1", "--body-file", brief, "--task", "T3", "--kind", "codex")
	if code != 5 || !strings.Contains(stderr, "codex login") {
		t.Errorf("login: %d %s", code, stderr)
	}
}

// An adopted slot's checkout is not rota's to reset: the refusal names the
// fence (external), not the dirty-slot guard.
func TestWorkerResetRefusesAnAdoptedSlotAsExternal(t *testing.T) {
	dir := workerProject(t, `{}`)
	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	if found, err := worker.UpdateSlot(dir, "w1", func(s *worker.Slot) { s.MarkExternal("5", "") }); err != nil || !found {
		t.Fatalf("mark external: %v %v", found, err)
	}
	code, out, _ := rotaIn(t, dir, "worker", "reset", "w1", "--json")
	if d := data(t, out); code != 4 || d["blockedBy"] != "external" {
		t.Fatalf("reset of an adopted slot: %d %v", code, d)
	}
}

// A pinned Deps.Now stamps the ledger rows a real `worker gate` and `worker
// train` write: it reaches them through Deps.workerEnv, not a hand-built Env.
func TestWorkerGateAndTrainLedgerRowsTakeDepsNow(t *testing.T) {
	const pinned = "2026-10-03T12:00:00Z"
	rowTimes := func(dir string) map[string][]string {
		t.Helper()
		es, err := ledger.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, e := range es {
			out[e.Kind] = append(out[e.Kind], e.TS.UTC().Format(time.RFC3339))
		}
		return out
	}
	setup := func(verify, file string) string {
		dir := workerProject(t, `{"ship":{"review":"none"},"test":{"full":["`+verify+`"]}}`)
		pinDir(t, dir, func(d *Deps) { pinNow(d, pinned) })
		rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
		wt := filepath.Join(dir, ".worktrees", "w1")
		write(t, filepath.Join(wt, file), "f")
		gittest.Run(t, wt, "add", file)
		gittest.Run(t, wt, "commit", "-q", "-m", "work")
		return dir
	}

	t.Run("gate", func(t *testing.T) {
		dir := setup("true", "feature.txt")
		if code, out, _ := rotaIn(t, dir, "--json", "worker", "gate", "w1", "--base", "main"); code != 0 {
			t.Fatalf("gate: %d %s", code, out)
		}
		rows := rowTimes(dir)
		if len(rows[ledger.KindGate]) != 1 || len(rows[ledger.KindMerge]) != 1 {
			t.Fatalf("rows %v", rows)
		}
		for kind, ts := range rows {
			if ts[0] != pinned {
				t.Errorf("%s row ts = %s, want %s", kind, ts[0], pinned)
			}
		}
	})
	t.Run("train", func(t *testing.T) {
		// A failing verify makes the slot the culprit, which only the train's
		// own ledger row records.
		// A failed verify keeps its rota-gate-verify-* log: keep it in the test's tmp.
		t.Setenv("TMPDIR", t.TempDir())
		dir := setup("test ! -f bad.txt", "bad.txt")
		if code, out, _ := rotaIn(t, dir, "--json", "worker", "train", "w1", "--base", "main"); code == 0 {
			t.Fatalf("train should fail its verify: %s", out)
		}
		rows := rowTimes(dir)
		if len(rows[ledger.KindGate]) != 1 || rows[ledger.KindGate][0] != pinned {
			t.Fatalf("train gate row: %v, want one at %s", rows, pinned)
		}
	})
}

// The merge-approval audit line a confirmed `worker gate` writes is stamped
// from Deps.Now, beside the gate's own ledger rows.
func TestMergeApprovalAuditLineTakesDepsNow(t *testing.T) {
	dir := workerProject(t, gateConfig(t, `{"test":{"full":["true"]}}`, "off", map[string]any{"mergeApproval": "all"}))
	pinDir(t, dir, func(d *Deps) { pinNow(d, "2026-10-03T12:00:00Z") })
	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	wt := filepath.Join(dir, ".worktrees", "w1")
	write(t, filepath.Join(wt, "feature.txt"), "f")
	gittest.Run(t, wt, "add", "feature.txt")
	gittest.Run(t, wt, "commit", "-q", "-m", "feature")
	if code, out, _ := rotaIn(t, dir, "--json", "worker", "gate", "w1", "--base", "main", "--confirm", "--confirm-note", "ok"); code != 0 {
		t.Fatalf("gate: %d %s", code, out)
	}
	a := gateAudit(t, dir)
	if len(a) != 1 || a[0]["gate"] != "merge-approval" || a[0]["ts"] != "2026-10-03T12:00:00Z" {
		t.Fatalf("audit %v", a)
	}
}

// #1547: file-mode proof rows live in a gitignored sidecar, so a slot that
// recorded its proof at HEAD still passes the dirty check `round assign` (via
// worker reset) and the other dirty checks make.
func TestFileModeProofDoesNotDirtySlot(t *testing.T) {
	dir := workerProject(t, `{}`)
	os.WriteFile(filepath.Join(dir, ".gitignore"), []byte(".worktrees/\n.rota/**/*.proof\n.rota/**/*.lock\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".rota", "BACKLOG.md"), []byte("# Backlog\n\n## Bugs\n\n- **[B07] [Major] Parser.** Unclear.\n"), 0o644)
	gittest.Run(t, dir, "add", ".gitignore", ".rota/BACKLOG.md")
	gittest.Run(t, dir, "commit", "-q", "-m", "backlog")
	rotaIn(t, dir, "worker", "pool", "init", "--slots", "1", "--base", "main")
	wt := filepath.Join(dir, ".worktrees", "w1")
	if code, out, errOut := rotaIn(t, dir, "worker", "reset", "w1", "--task", "B07", "--json"); code != 0 {
		t.Fatalf("reset: %d %s %s", code, out, errOut)
	}

	if code, out, errOut := rotaIn(t, wt, "proof", "add", "B07", "--check", "true", "--result", "PASS", "--evidence", "ok", "--json"); code != 0 {
		t.Fatalf("proof add: %d %s %s", code, out, errOut)
	}
	if out := gittest.Run(t, wt, "status", "--porcelain"); out != "" {
		t.Fatalf("proof row dirtied the worktree:\n%s", out)
	}
	code, out, errOut := rotaIn(t, dir, "worker", "reset", "w1", "--check-only", "--json")
	if d := data(t, out); code != 0 || d["clean"] != true {
		t.Fatalf("assign's dirty check refused a slot that only recorded proof: %d %v %s", code, d, errOut)
	}
}

func TestWorkerDispatchAssignedCodexRebuildsBrief(t *testing.T) {
	f := newScopeFx(t, "warn", `,"dispatch":"herdr","tiers":{"codex":{"standard":"tier-default","heavy":"gpt-task"}}`)
	f.issues["2"] = strings.Replace(f.issues["2"], `"labels":[]`, `"labels":[{"name":"harness:codex"},{"name":"model:gpt-task"}]`, 1)
	h := &cliHost{herdr: true, inSession: true}
	useCodex(f.deps, h, "codex-cli 0.163.0", true)
	f.deps.Host = func(host.Kind) host.Host { return h }
	settled := filepath.Join(t.TempDir(), "settled.md")
	os.WriteFile(settled, []byte("Keep the legacy callback signature.\n"), 0o600)
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--holder-pid", "4242", "--accept-overlap", "--body-file", settled, "--siblings", "3")
	if code != 0 {
		t.Fatalf("assign: %d %s %s", code, out, errOut)
	}
	assignedBrief := h.calls[len(h.calls)-1]
	branch := worker.LoadRegistryTolerant(f.root).Slot("dana").Branch()
	attempt := worker.LoadRegistryTolerant(f.root).Slot("dana").Attempt()
	notes := filepath.Join(t.TempDir(), "notes.md")
	os.WriteFile(notes, []byte("Recovery note: keep the public callback.\n"), 0o600)
	code, out, errOut = rotaInWith(t, f.deps, f.root, "--json", "worker", "dispatch", "dana", "--task", "2", "--body-file", notes)
	if code != 0 {
		t.Fatalf("recovery: %d %s %s", code, out, errOut)
	}
	payload := h.calls[len(h.calls)-1]
	// The notes land inside the element: the recovery payload is one element.
	original := strings.Split(assignedBrief, "\n</rota-relay>\n--- ROTA-SIG ")[0]
	if strings.Count(payload, "<rota-relay ") != 1 {
		t.Errorf("recovery payload nests elements:\n%s", payload)
	}
	if !strings.HasPrefix(payload, original) {
		t.Errorf("recovery lost assignment context:\n%s", payload)
	}
	for _, want := range []string{"worker-contract.md", "Then read issue 2", "POST /items", "ROTA-DONE dana <pr-url>", "Recovery note: keep the public callback.", attempt} {
		if !strings.Contains(payload, want) {
			t.Errorf("rebuilt brief lacks %q: %s", want, payload)
		}
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("dana")
	if s.Branch() != branch || !strings.Contains(h.spawnOpts.Launch, " --model gpt-task ") {
		t.Errorf("recovery branch/model: branch=%s want=%s launch=%s", s.Branch(), branch, h.spawnOpts.Launch)
	}
}

// A recovery dispatch keeps the assignment, so it keeps the PR, the relays sent
// about it and the review cursor: a comment that arrived during the rework is
// older than a cursor started at the next done.
func TestWorkerDispatchRecoveryKeepsThePRAndItsReviewCursor(t *testing.T) {
	f := newScopeFx(t, "warn", `,"dispatch":"herdr"`)
	h := &cliHost{herdr: true, inSession: true}
	f.deps.Host = func(host.Kind) host.Host { return h }
	if code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--kind", "claude", "--holder-pid", "4242", "--accept-overlap"); code != 0 {
		t.Fatalf("assign: %d %s %s", code, out, errOut)
	}
	const pr, cursor = "https://github.com/o/r/pull/7", "2026-10-08T10:00:00Z#n1"
	if _, err := worker.UpdateSlot(f.root, "dana", func(s *worker.Slot) { s.SetPR(pr); s.SetReviewSeen(cursor) }); err != nil {
		t.Fatal(err)
	}
	notes := filepath.Join(t.TempDir(), "notes.md")
	write(t, notes, "recovery notes")
	if code, out, errOut := rotaInWith(t, f.deps, f.root, "worker", "dispatch", "dana", "--relay", "--body-file", notes); code != 0 {
		t.Fatalf("relay: %d %s %s", code, out, errOut)
	}
	if code, out, errOut := rotaInWith(t, f.deps, f.root, "worker", "dispatch", "dana", "--task", "2", "--body-file", notes); code != 0 {
		t.Fatalf("recovery: %d %s %s", code, out, errOut)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("dana")
	if s.PR() != pr || s.ReviewSeen() != cursor || len(s.Relays()) != 1 {
		t.Errorf("recovery changed the review state: PR %q, cursor %q, %d relays; want %q, %q, 1", s.PR(), s.ReviewSeen(), len(s.Relays()), pr, cursor)
	}
}

func TestRoundAssignCodexUnsentEnvelope(t *testing.T) {
	f := newScopeFx(t, "warn", `,"dispatch":"herdr","tiers":{"codex":{"standard":"gpt-task"}}`)
	h := &cliHost{herdr: true, inSession: true, sendErr: host.ErrNotSubmitted}
	useCodex(f.deps, h, "codex-cli 0.163.0", true)
	f.deps.Host = func(host.Kind) host.Host { return h }
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--kind", "codex", "--holder-pid", "4242", "--accept-overlap")
	if code != 5 {
		t.Fatalf("unsent assign: %d %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["blockedBy"] != "dispatch" || d["slot"] != "dana" || d["failedStage"] != "dispatch" || d["changed"] != true || !strings.Contains(out+errOut, "dana") {
		t.Fatalf("unsent assign must name the dispatch and slot: %s %s", out, errOut)
	}
	if strings.Contains(out, "comment") || !strings.Contains(out, "claim") || !strings.Contains(out, "in-progress") {
		t.Fatalf("unsent assign must report retained marks: %s", out)
	}
}
