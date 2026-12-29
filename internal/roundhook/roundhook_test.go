package roundhook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

func testEnv(now *time.Time, alive map[int]bool) roundlease.Env {
	return roundlease.Env{
		Host:      "h",
		Alive:     func(pid int) bool { return alive[pid] },
		StartTime: func(int) (uint64, bool) { return 0, false },
		Now:       func() time.Time { return *now },
	}
}

// fakeEnv is a worker.Env whose registry is the given JSON text and whose git
// says it is outside any repo: the seam under test, with nothing on disk.
func fakeEnv(registry string) worker.Env {
	return worker.Env{Config: worker.NoConfig,
		Registry: func(string) worker.Registry { return worker.ParseRegistry(registry) },
		Git:      func(context.Context, string, ...string) (git.Result, error) { return git.Result{}, nil },
	}
}

const noRoot = "/nonexistent/rota-root"

// prompt is Prompt over an in-memory round with no maintainer wait line.
func prompt(t *testing.T, we worker.Env, round int, armed bool) (string, bool) {
	t.Helper()
	cd := t.TempDir()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	env := testEnv(&now, map[int]bool{10: true})
	if armed {
		release, err := roundlease.Arm(env, cd, 10, time.Minute, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
	}
	return Prompt(we, env, PromptIn{Root: noRoot, CommonDir: cd, Round: round})
}

func TestPromptSlotVisibility(t *testing.T) {
	for _, tc := range []struct {
		state  string
		active bool
	}{
		{"busy", true},
		{"", true}, // unrecorded is not proof that a worker is idle
		{"idle", false},
		{"IDLE", false},
		{"IdLe", false},
	} {
		t.Run(fmt.Sprintf("state=%q", tc.state), func(t *testing.T) {
			we := fakeEnv(fmt.Sprintf(`{"slots":[{"name":"ben","state":"idle"},{"name":"dana","state":%q,"task":"31"}]}`, tc.state))
			d, speak := prompt(t, we, 2, false)
			if speak != tc.active || strings.Contains(d, "dana") != tc.active || strings.Contains(d, "#31") != tc.active || strings.Contains(d, "ben") {
				t.Errorf("speak=%v slot visibility: %q", speak, d)
			}
			if tc.active && (!strings.Contains(d, "round 2") || !strings.HasSuffix(d, "NO WATCH ARMED: run `rota round watch` in the background now.")) {
				t.Errorf("round/watch status: %q", d)
			}
		})
	}
	we := fakeEnv(`{"slots":[{"name":"ben","state":"done","pr":"https://x/pull/7"}]}`)
	if d, _ := prompt(t, we, 0, true); !strings.Contains(d, "needs you") || !strings.HasSuffix(d, "Watch armed.") {
		t.Fatalf("digest %q", d)
	}
}

func TestExitDigest(t *testing.T) {
	if got, want := ExitDigest(fakeEnv(""), noRoot, 0), "rota round: no active slots. Watch exiting; re-arm `rota round watch`."; got != want {
		t.Errorf("empty round exit digest = %q, want %q", got, want)
	}
	we := fakeEnv(`{"slots":[{"name":"ben","state":"idle"},{"name":"dana","state":"done","task":"31","pr":"https://x/pull/7"}],"escalations":[{"id":"E1","status":"pending"}]}`)
	want := "rota round 2: dana done #31 https://x/pull/7 (needs you); 1 escalation(s) pending. Watch exiting; re-arm `rota round watch`."
	if got := ExitDigest(we, noRoot, 2); got != want {
		t.Errorf("active round exit digest = %q, want %q", got, want)
	}
}

// The prompt hook's silence rule, across its one entry point.
func TestPrompt(t *testing.T) {
	const busy = `{"slots":[{"name":"dana","state":"busy"}]}`
	const solo = `{"host":"solo","slots":[{"name":"dana","state":"busy"}]}`
	const nag = "NO WATCH ARMED"
	for _, tc := range []struct {
		name, registry, wait string
		frozen, speak, ask   bool
	}{
		{name: "missing registry"},
		{name: "corrupt registry", registry: `{`},
		{name: "solo and quiet", registry: solo},
		{name: "watch needed", registry: busy, speak: true, ask: true},
		{name: "frozen on solo", registry: solo, frozen: true, speak: true},
		{name: "frozen with nothing to watch", frozen: true, speak: true},
		{name: "busy and frozen", registry: busy, frozen: true, speak: true, ask: true},
		{name: "wait line on solo", registry: solo, wait: "1 waits on you", speak: true},
		{name: "wait line with nothing to watch", wait: "1 waits on you", speak: true},
		{name: "wait line joins a watch digest", registry: busy, wait: "2 wait on you", speak: true, ask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			we, root, reads := promptEnv(t, tc.registry, tc.frozen)
			now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
			line, speak := Prompt(we, testEnv(&now, nil), PromptIn{Root: root, CommonDir: t.TempDir(),
				DefaultHeartbeat: time.Minute, WaitLine: func(time.Duration) string { return tc.wait }})
			if speak != tc.speak || (line != "") != tc.speak {
				t.Fatalf("speak=%v line=%q", speak, line)
			}
			if strings.Contains(line, nag) != tc.ask || strings.Contains(line, "FROZEN") != (tc.frozen && tc.speak) {
				t.Errorf("line=%q", line)
			}
			if tc.wait != "" && !strings.HasSuffix(line, " "+tc.wait+".") {
				t.Errorf("wait suffix: %q", line)
			}
			if reads.registry != 1 || reads.git != 1 {
				t.Errorf("registry reads=%d, freeze git runs=%d, want 1 each", reads.registry, reads.git)
			}
		})
	}
}

func TestPromptUnreadableFreezeSpeaks(t *testing.T) {
	we, root, _ := promptEnv(t, "", true)
	if err := os.WriteFile(rotastate.File(filepath.Join(root, ".git"), "freeze.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Time{}
	line, speak := Prompt(we, testEnv(&now, nil), PromptIn{Root: root, CommonDir: t.TempDir()})
	if !speak || !strings.Contains(line, "landing freeze unreadable") {
		t.Fatalf("speak=%v line=%q", speak, line)
	}
}

// An inactive record and a directory outside any repo are no freeze.
func TestPromptNoFreeze(t *testing.T) {
	inactive, root, _ := promptEnv(t, "", false)
	rec := &landfreeze.Record{Base: "main", SHA: strings.Repeat("a", 40)}
	if err := landfreeze.Save(rotastate.File(filepath.Join(root, ".git"), "freeze.json"), rec); err != nil {
		t.Fatal(err)
	}
	outside := fakeEnv("")
	outside.Git = func(context.Context, string, ...string) (git.Result, error) { return git.Result{ExitCode: 128}, nil }
	for name, we := range map[string]worker.Env{"inactive": inactive, "outside a repo": outside} {
		if line, speak := prompt(t, we, 0, false); speak {
			t.Errorf("%s: spoke %q", name, line)
		}
	}
}

// The wait line's freshness window is the armed watch's heartbeat, else the default.
func TestPromptWaitInterval(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heartbeat time.Duration
		arm       bool
		want      time.Duration
	}{
		{name: "unarmed", want: time.Hour},
		{name: "armed", arm: true, heartbeat: time.Minute, want: time.Minute},
		{name: "armed without heartbeat", arm: true, want: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cd := t.TempDir()
			now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
			env := testEnv(&now, map[int]bool{10: true})
			if tc.arm {
				release, err := roundlease.Arm(env, cd, 10, tc.heartbeat, false)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
			}
			var got time.Duration
			line, speak := Prompt(fakeEnv(`{"slots":[{"name":"dana","state":"busy"}]}`), env, PromptIn{Root: noRoot, CommonDir: cd,
				DefaultHeartbeat: time.Hour, WaitLine: func(d time.Duration) string { got = d; return "" }})
			if got != tc.want || !speak || strings.HasSuffix(line, "Watch armed.") != tc.arm {
				t.Errorf("interval=%v want %v, line=%q", got, tc.want, line)
			}
		})
	}
}

type readCount struct{ registry, git int }

// promptEnv counts the registry reads and git runs of one prompt over a temp
// common dir, with an active freeze record in it when frozen.
func promptEnv(t *testing.T, registry string, frozen bool) (worker.Env, string, *readCount) {
	t.Helper()
	root := t.TempDir()
	common := filepath.Join(root, ".git")
	p := rotastate.File(common, "freeze.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if frozen {
		rec := &landfreeze.Record{Active: true, Base: "main", SHA: strings.Repeat("a", 40)}
		if err := landfreeze.Save(p, rec); err != nil {
			t.Fatal(err)
		}
	}
	n := &readCount{}
	return worker.Env{Config: worker.NoConfig,
		Registry: func(string) worker.Registry { n.registry++; return worker.ParseRegistry(registry) },
		Git: func(context.Context, string, ...string) (git.Result, error) {
			n.git++
			return git.Result{Stdout: common + "\n"}, nil
		},
	}, root, n
}

func TestStopBlock(t *testing.T) {
	for _, tc := range []struct {
		name, registry      string
		armed, alive, block bool
		attention           string
	}{
		{name: "missing registry"},
		{name: "idle", registry: `{"slots":[{"name":"ben","state":"idle"}]}`},
		{name: "busy unarmed", registry: `{"slots":[{"name":"ben","state":"busy"}]}`, block: true},
		{name: "already waiting", registry: `{"slots":[{"name":"ben","state":"done"}]}`, block: true, attention: "Waiting on you already: ben done."},
		{name: "live watch", registry: `{"slots":[{"name":"ben","state":"busy"}]}`, armed: true, alive: true},
		{name: "dead watch", registry: `{"slots":[{"name":"ben","state":"busy"}]}`, armed: true, block: true},
		{name: "solo", registry: `{"host":"solo","slots":[{"name":"ben","state":"busy"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cd := t.TempDir()
			now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
			alive := map[int]bool{10: true}
			env := testEnv(&now, alive)
			if tc.armed {
				release, err := roundlease.Arm(env, cd, 10, time.Minute, false)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				alive[10] = tc.alive
			}
			reason, block := StopBlock(fakeEnv(tc.registry), env, noRoot, cd)
			if block != tc.block {
				t.Fatalf("block=%v, reason=%q", block, reason)
			}
			if block {
				if !strings.Contains(reason, "Start `rota round watch` as a background command now") || !strings.Contains(reason, tc.attention) {
					t.Fatalf("reason=%q", reason)
				}
			} else if reason != "" {
				t.Fatalf("passing hook returned reason %q", reason)
			}
		})
	}
}

func TestDigestShowsWhyASlotIsUnverifiable(t *testing.T) {
	we := fakeEnv(`{"slots":[{"name":"ben","state":"unverifiable","reason":"host-unreachable","task":"31"}]}`)
	if got, _ := prompt(t, we, 1, true); !strings.Contains(got, "ben unverifiable:host-unreachable #31") {
		t.Errorf("digest = %q", got)
	}
}

// #1843: a done slot whose PR merged is not news for the orchestrator.
func TestMergedDoneSlotNeedsNoWake(t *testing.T) {
	we := fakeEnv(`{"slots":[{"name":"dana","state":"done","pr":"https://x/pull/225","prMerged":true}]}`)
	if d, _ := prompt(t, we, 1, true); strings.Contains(d, "needs you") {
		t.Fatalf("digest %q", d)
	}
	if attn := viewOf(we.Registry(noRoot)).waiting(); len(attn) != 0 {
		t.Fatalf("attn %v", attn)
	}
}

func TestMergedPRDoesNotHideBlockedQuestion(t *testing.T) {
	we := fakeEnv(`{"slots":[{"name":"ben","state":"busy","prMerged":true,"event":{"kind":"question","seq":1,"body":"Which next?","ts":"2026-12-29T04:00:00Z"}}]}`)
	if d, _ := prompt(t, we, 94, true); !strings.Contains(d, "needs you") {
		t.Fatalf("digest hid blocked question: %s", d)
	}
	if attn := viewOf(we.Registry(noRoot)).waiting(); len(attn) != 1 {
		t.Fatalf("Stop hook omitted question: %v", attn)
	}
}

func TestMergedPRHealthKeepsExistingWakePolicy(t *testing.T) {
	for _, state := range []string{"dead", "limited", "needs-permission"} {
		we := fakeEnv(`{"slots":[{"name":"ben","state":"` + state + `","prMerged":true}]}`)
		if got := viewOf(we.Registry(noRoot)).waiting(); len(got) != 0 {
			t.Fatalf("merged %s unexpectedly wakes: %v", state, got)
		}
	}
}
