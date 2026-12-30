package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/shlex"
)

const orcaEmptyReady = "OpenAI Codex\nmodel: gpt-5.3-codex high\n› "

// Existing proof-rule fixtures use OS files; injected lifecycles exercise
// decoding through the Host API instead.
func decodeOrca(s string) (orcaHandle, error) {
	return (&orca{d: Deps{FS: OSFileSystem{}}}).decodeOrca(s)
}

func orcaWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if e := os.Mkdir(filepath.Join(dir, ".git"), 0700); e != nil {
		t.Fatal(e)
	}
	return dir
}

// This fake models the CLI boundary, with real files for persistent evidence.
// Neither Alive nor Tree consults or kills processes on the test machine.
type orcaFake struct {
	cwd, title, branch, gitBranch, pidDir string
	fs                                    FileSystem
	screens                               []string
	after, readReply, receipt, status     string
	list                                  *[]orcaTerminal
	reads, sends, calls                   int
	sent, command                         string
	readFails, closed, closeFails, exited bool
	alive                                 map[int]bool
}

func newOrcaFake(t *testing.T) *orcaFake {
	return newOrcaFakeAt(orcaWorktree(t))
}
func newOrcaFakeAt(cwd string) *orcaFake {
	return &orcaFake{fs: OSFileSystem{}, cwd: cwd, title: "r:ben", branch: "ben/2203-orca", gitBranch: "ben/2203-orca", screens: []string{orcaEmptyReady}, receipt: `{"stages":["input_accepted","turn_started"],"provider":"codex","observation":"supported"}`, status: `{"running":true}`, alive: map[int]bool{123: true}}
}
func (f *orcaFake) deps() Deps {
	return Deps{FS: f.fs, Getenv: func(string) string { return "" }, Sleep: func(time.Duration) {}, KillWait: 1, Alive: func(p int) bool { return f.alive[p] }, Start: func(p int) (uint64, bool) { return uint64(p), f.alive[p] }, Tree: func(p int) []int {
		if f.alive[p] {
			return []int{p, 456}
		}
		return []int{p}
	}, LookPath: func(string) (string, error) { return "/fake/orca", nil }, Run: f.run, Git: gitFrom(f.run)}
}

// gitFrom is run as a git.Runner: the call a fake Runner answers for "git".
func gitFrom(run proc.Runner) git.Runner {
	return func(ctx context.Context, dir string, args ...string) (git.Result, error) {
		return run(ctx, proc.Cmd{Name: "git", Args: append([]string{"-C", dir}, args...)})
	}
}

// withGit routes d's git calls through its fake Run.
func withGit(d Deps) Deps {
	d.Git = gitFrom(d.Run)
	return d
}
func (f *orcaFake) run(_ context.Context, cmd proc.Cmd) (Result, error) {
	f.calls++
	if cmd.Name == "git" {
		return Result{Stdout: f.gitBranch + "\n"}, nil
	}
	if cmd.Name != "orca" {
		return Result{ExitCode: 1}, nil
	}
	if cmd.Args[0] == "status" {
		return Result{Stdout: f.status}, nil
	}
	switch cmd.Args[1] {
	case "create":
		dir := f.pidDir
		if dir == "" {
			dir = filepath.Join(f.cwd, ".git", "rota-orca")
		}
		files := f.fs.Glob(dir, "agent-*.pid")
		for _, file := range files {
			if err := f.fs.WriteFile(file, []byte("123\n"), 0600); err != nil {
				return Result{}, err
			}
		}
		for i, v := range cmd.Args {
			if v == "--command" {
				f.command = cmd.Args[i+1]
			}
		}
		return Result{Stdout: `{"handle":"t1","title":"r:ben"}`}, nil
	case "read":
		f.reads++
		if f.readFails {
			return Result{ExitCode: 1}, nil
		}
		if f.readReply != "" {
			return Result{Stdout: f.readReply}, nil
		}
		screen := f.screens[min(f.reads-1, len(f.screens)-1)]
		if f.sends > 0 && f.after != "" {
			screen = f.after
		}
		b, _ := json.Marshal(map[string]string{"screen": screen})
		return Result{Stdout: string(b)}, nil
	case "send":
		f.sends++
		for i, v := range cmd.Args {
			if v == "--text" {
				f.sent = cmd.Args[i+1]
			}
		}
		return Result{Stdout: f.receipt}, nil
	case "list":
		ts := []orcaTerminal{{ID: "t1", Title: f.title, Cwd: f.cwd, Branch: f.branch, Exited: f.exited}}
		if f.closed {
			ts = []orcaTerminal{}
		}
		if f.list != nil {
			ts = *f.list
		}
		b, _ := json.Marshal(map[string]any{"terminals": ts})
		return Result{Stdout: string(b)}, nil
	case "close":
		if f.closeFails {
			return Result{ExitCode: 1, Stderr: "close failed"}, nil
		}
		f.closed = true
		f.alive[123] = false
		return Result{Stdout: `{}`}, nil
	}
	return Result{ExitCode: 1, Stderr: "unsupported fixture operation"}, nil
}
func (f *orcaFake) handle(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(f.cwd, ".git", "rota-orca")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	pid := filepath.Join(dir, "agent-test.pid")
	if e := os.WriteFile(pid, []byte("123\n"), 0600); e != nil {
		t.Fatal(e)
	}
	h := encodeOrca(orcaHandle{ID: "t1", Title: "r:ben", Cwd: f.cwd, PIDFile: pid, Branch: "ben/2203-orca"})
	if e := os.WriteFile(pid+".json", []byte(h), 0600); e != nil {
		t.Fatal(e)
	}
	return h
}

func TestOrcaKillReportsPostCloseQueryFailure(t *testing.T) {
	for _, survivor := range []bool{false, true} {
		t.Run(fmt.Sprintf("survivor=%v", survivor), func(t *testing.T) {
			f := newOrcaFake(t)
			f.alive[456] = survivor
			deps := f.deps()
			queryFails := true
			deps.Run = func(ctx context.Context, cmd proc.Cmd) (Result, error) {
				if f.closed && queryFails && cmd.Name == "orca" && len(cmd.Args) > 1 && cmd.Args[1] == "list" {
					return Result{ExitCode: 1, Stderr: "app stopped"}, nil
				}
				return f.run(ctx, cmd)
			}
			host := New(Orca, deps)
			h, err := host.Spawn(context.Background(), SpawnOpts{Session: "r", Slot: "ben", Cwd: f.cwd, Launch: "codex", BootTimeout: 4})
			if err != nil {
				t.Fatal(err)
			}
			meta, err := decodeOrca(h)
			if err != nil {
				t.Fatal(err)
			}
			if survivor {
				// Keep the diagnostic for a living process with legacy evidence.
				if err := os.WriteFile(meta.PIDFile+".tree", []byte("[123,456]"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = host.Kill(context.Background(), "ben", h)
			if !f.closed {
				t.Fatal("failure occurred before the close")
			}
			if err == nil || !strings.Contains(err.Error(), "could not be verified") || !strings.Contains(err.Error(), "query failed after the close") {
				t.Fatalf("post-close query error must report an unverified close: %v", err)
			}
			if survivor && !strings.Contains(err.Error(), "no recorded start time (legacy or unreadable at observation): 456") {
				t.Fatalf("lost unknown-start diagnostic: %v", err)
			}
			for _, path := range []string{meta.PIDFile + ".json", meta.PIDFile + ".tree"} {
				if _, err := os.Stat(path); err != nil {
					t.Fatalf("unverified close lost evidence: %v", err)
				}
			}
			queryFails, f.alive[456] = false, false
			if err := host.Kill(context.Background(), "ben", h); err != nil {
				t.Fatalf("verified retry failed: %v", err)
			}
			if _, err := os.Stat(meta.PIDFile + ".json"); !os.IsNotExist(err) {
				t.Fatalf("proven close retained ownership file: %v", err)
			}
		})
	}
}

func orcaBrief(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "brief")
	if e := os.WriteFile(p, []byte(text), 0600); e != nil {
		t.Fatal(e)
	}
	return p
}
func TestOrcaStaleNativeHandleIsNeverReplacedByTitle(t *testing.T) {
	f := newOrcaFake(t)
	h := f.handle(t)
	f.readFails = true
	ts := []orcaTerminal{{ID: "different", Title: "r:ben", Cwd: f.cwd, Branch: f.branch}}
	f.list = &ts
	host := New(Orca, f.deps())
	if _, e := host.ReadPane(context.Background(), "ben", h, 2); e == nil || errors.Is(e, ErrPaneGone) {
		t.Fatalf("stale handle inferred gone: %v", e)
	}
	if e := host.Send(context.Background(), "ben", h, orcaBrief(t, "work")); e == nil || f.sends != 0 {
		t.Fatalf("stale send: %v sends=%d", e, f.sends)
	}
	if e := host.Kill(context.Background(), "ben", h); e == nil || f.closed {
		t.Fatalf("replacement was closed: %v closed=%v", e, f.closed)
	}
}
func TestOrcaOptionalViewsPreserveHandleAfterRestart(t *testing.T) {
	f := newOrcaFake(t)
	h := f.handle(t)
	f.title = "title changed by shell"
	host := New(Orca, f.deps())
	c := host.Capabilities()
	if c.TabLister == nil || c.TabOpener == nil || c.PaneHost == nil || c.Snapshotter == nil {
		t.Fatalf("missing capabilities: %+v", c)
	}
	agents, e := c.Snapshotter.Snapshot(context.Background())
	if e != nil || len(agents) != 1 || agents[0].Handle() != h {
		t.Fatalf("snapshot=%+v %v", agents, e)
	}
	tabs, e := c.TabLister.Tabs(context.Background())
	if e != nil || len(tabs) != 1 || tabs[0].Agentless {
		t.Fatalf("unknown proof became agentless: %+v %v", tabs, e)
	}
	meta, _ := decodeOrca(h)
	os.WriteFile(meta.PIDFile+".tree", []byte("[123]"), 0600)
	f.exited = true
	f.alive[123] = false
	tabs, e = c.TabLister.Tabs(context.Background())
	if e != nil || !tabs[0].Agentless {
		t.Fatalf("explicit exit plus tree: %+v %v", tabs, e)
	}
}
func TestOrcaEmptyKillAndRelayAfterBannerScrolls(t *testing.T) {
	f := newOrcaFake(t)
	h := f.handle(t)
	host := New(Orca, f.deps())
	if e := host.Kill(context.Background(), "ben", ""); e != nil || f.calls != 0 {
		t.Fatalf("empty kill: %v calls=%d", e, f.calls)
	}
	meta, _ := decodeOrca(h)
	os.WriteFile(meta.PIDFile+".ready", []byte("ready"), 0600)
	f.screens = []string{"Finished previous task.\n› "}
	if e := host.Send(context.Background(), "ben", h, orcaBrief(t, "relay")); e != nil {
		t.Fatal(e)
	}
}
func TestOrcaSendPreInputFailures(t *testing.T) {
	for _, name := range []string{"oversize", "bad handle", "missing branch", "initial read", "draft check read", "input not ready"} {
		t.Run(name, func(t *testing.T) {
			f := newOrcaFake(t)
			handle, text, wantText := f.handle(t), "do work", ""
			d := f.deps()
			switch name {
			case "oversize":
				text = strings.Repeat("ö", 61441)
				wantText = "Orca brief is 122882 UTF-8 bytes; limit is 122880 bytes; shorten the brief before resending"
			case "bad handle":
				handle = "invalid"
			case "missing branch":
				meta, err := decodeOrca(handle)
				if err != nil {
					t.Fatal(err)
				}
				meta.Branch = ""
				handle = encodeOrca(meta)
			case "initial read":
				f.readFails = true
			case "draft check read":
				d.Run = func(ctx context.Context, cmd proc.Cmd) (Result, error) {
					if len(cmd.Args) > 1 && cmd.Args[1] == "read" && f.reads > 0 {
						return Result{}, fmt.Errorf("read failed")
					}
					return f.run(ctx, cmd)
				}
			case "input not ready":
				f.screens = []string{"Booting the agent…"}
				wantText = "orca input is not ready; wait for the agent prompt in the Orca terminal, then retry"
			}
			err := New(Orca, d).Send(context.Background(), "ben", handle, orcaBrief(t, text))
			if !errors.Is(err, ErrNotSubmitted) || errors.Is(err, ErrMaybeSubmitted) {
				t.Fatalf("Send = %v, want not submitted", err)
			}
			if wantText != "" && err.Error() != wantText {
				t.Fatalf("Send message = %q, want %q", err, wantText)
			}
			if f.sends != 0 {
				t.Fatalf("refused send typed input: %d sends", f.sends)
			}
			if name == "oversize" && f.calls != 0 {
				t.Fatalf("oversize brief called the host: %d calls", f.calls)
			}
		})
	}
}

func TestOrcaGuardsAndFallback(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, reply string
		want                       error
		sent                       int
	}{
		{"human draft", orcaEmptyReady + " human draft", "", "{}", ErrDraftOnPrompt, 0},
		{"dialog", "Do you trust the contents of this directory?\n› 1. Yes, continue", "", "{}", ErrDialogOpen, 0},
		{"draft only", orcaEmptyReady, "model: gpt-5.3-codex\n› do work", "{}", ErrNotSubmitted, 1},
		{"submitted echo", orcaEmptyReady, "do work\nresult follows\n› ", "{}", ErrNotSubmitted, 1},
		{"busy evidence", orcaEmptyReady, "Working… esc to interrupt\n› ", "{}", nil, 1},
		{"malformed receipt", orcaEmptyReady, "", `not-json`, fmt.Errorf("malformed"), 1},
		{"unchanged", orcaEmptyReady, orcaEmptyReady, "{}", ErrNotSubmitted, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newOrcaFake(t)
			f.screens = []string{tc.before}
			f.after = tc.after
			f.receipt = tc.reply
			e := New(Orca, f.deps()).Send(context.Background(), "ben", f.handle(t), orcaBrief(t, "do work"))
			if tc.want == nil {
				if e != nil {
					t.Fatal(e)
				}
			} else if tc.name == "malformed receipt" {
				if !errors.Is(e, ErrMaybeSubmitted) {
					t.Fatalf("malformed reply = %v, want ErrMaybeSubmitted", e)
				}
			} else if !errors.Is(e, tc.want) {
				t.Fatalf("got %v want %v", e, tc.want)
			}
			if f.sends != tc.sent {
				t.Fatalf("sent %d times want %d", f.sends, tc.sent)
			}
		})
	}
}
func TestOrcaFailClosedMalformedAndMissingProof(t *testing.T) {
	for _, reply := range []string{"bad", `{}`, `{"screen":42}`, `{"screen":null}`} {
		t.Run(reply, func(t *testing.T) {
			f := newOrcaFake(t)
			f.readReply = reply
			_, e := New(Orca, f.deps()).ReadPane(context.Background(), "ben", f.handle(t), 2)
			if e == nil || errors.Is(e, ErrPaneGone) {
				t.Fatalf("malformed read: %v", e)
			}
		})
	}
	f := newOrcaFake(t)
	h := f.handle(t)
	meta, _ := decodeOrca(h)
	os.Remove(meta.PIDFile)
	if e := New(Orca, f.deps()).Kill(context.Background(), "ben", h); e == nil || f.calls != 0 {
		t.Fatalf("missing PID: %v calls=%d", e, f.calls)
	}
}
func TestOrcaRequireAndMarker(t *testing.T) {
	f := newOrcaFake(t)
	d := f.deps()
	d.Getenv = func(k string) string {
		if k == "ORCA_TERMINAL_HANDLE" {
			return "native-here"
		}
		return ""
	}
	h := New(Orca, d)
	if e := h.Require(); e != nil {
		t.Fatal(e)
	}
	calls := f.calls
	if !h.InSession() || h.Where() != "native-here" || f.calls != calls {
		t.Fatal("marker probed external current")
	}
	for _, raw := range []string{`{}`, `{"running":false}`, `{"running":"true"}`, `broken`} {
		f.status = raw
		if e := New(Orca, f.deps()).Require(); e == nil {
			t.Fatalf("unsupported status passed: %s", raw)
		}
	}
}
func TestOrcaCreateUncertaintyRetainsCleanupHandle(t *testing.T) {
	for _, reply := range []Result{{Stdout: `{"unexpected":"terminal metadata"}`}, {ExitCode: 1, Stderr: "connection dropped after create"}} {
		t.Run(reply.Stdout+reply.Stderr, func(t *testing.T) {
			f := newOrcaFake(t)
			d := f.deps()
			d.Run = func(ctx context.Context, cmd proc.Cmd) (Result, error) {
				return reply, nil
			}
			h, e := New(Orca, d).Spawn(context.Background(), SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 2})
			if e == nil || h == "" {
				t.Fatalf("uncertain create lost identity: %q %v", h, e)
			}
			meta, e := decodeOrca(h)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = os.Stat(meta.PIDFile + ".json"); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestOrcaStartupRequiresInputNotBanner(t *testing.T) {
	for _, screen := range []string{"user@host $", "Claude Code v2.1.309\nLoading...", "model: loading\n› Ask Codex to do anything", "Do you trust the contents of this directory?\n› 1. Yes, continue"} {
		f := newOrcaFake(t)
		f.screens = []string{screen}
		h, e := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 4})
		if e == nil || h == "" || f.sends != 0 {
			t.Fatalf("unready screen %q: %q %v", screen, h, e)
		}
	}
}
func TestOrcaRejectsUnapprovedEnvWithoutLeakingValue(t *testing.T) {
	f := newOrcaFake(t)
	_, e := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Cwd: f.cwd, Env: []string{"API_KEY=private-value"}})
	if e == nil || strings.Contains(e.Error(), "private-value") || f.calls != 0 {
		t.Fatalf("unsafe refusal: %v calls=%d", e, f.calls)
	}
}
func TestOrcaDialogAppearingDuringGuardRefusesSend(t *testing.T) {
	f := newOrcaFake(t)
	f.screens = []string{orcaEmptyReady, "Do you trust the contents of this directory?\n› 1. Yes, continue\n  2. No, quit"}
	e := New(Orca, f.deps()).Send(context.Background(), "ben", f.handle(t), orcaBrief(t, "do work"))
	if !errors.Is(e, ErrDialogOpen) || f.sends != 0 {
		t.Fatalf("late dialog: %v sends=%d", e, f.sends)
	}
}
func TestOrcaCloseFailureNeverProvesGone(t *testing.T) {
	f := newOrcaFake(t)
	h := New(Orca, f.deps())
	handle, err := h.Spawn(context.Background(), SpawnOpts{Session: "r", Slot: "ben", Cwd: f.cwd, Launch: "codex", BootTimeout: 4})
	if err != nil {
		t.Fatal(err)
	}
	f.closeFails = true
	if err := h.Kill(context.Background(), "ben", handle); err == nil || !strings.Contains(err.Error(), "close failed") {
		t.Fatalf("failed close was not preserved: %v", err)
	}
}

// A pane still holding the tail of a previous brief is rota's own leftover,
// not a human draft: Orca accepts it like herdr and tmux do (#3948).
func TestOrcaSendAcceptsLeftoverBriefOnPrompt(t *testing.T) {
	f := newOrcaFake(t)
	f.screens = []string{orcaEmptyReady + "do work"}
	f.after = "Working… esc to interrupt\n› "
	f.receipt = "{}"
	e := New(Orca, f.deps()).Send(context.Background(), "ben", f.handle(t), orcaBrief(t, "do work"))
	if errors.Is(e, ErrDraftOnPrompt) {
		t.Fatalf("leftover brief read as a human draft: %v", e)
	}
	if e != nil {
		t.Fatal(e)
	}
	if f.sends != 1 {
		t.Fatalf("sent %d times want 1", f.sends)
	}
}

// An Orca terminal that exits during boot is reported as the gone pane at the
// first poll, not as a 60s input timeout that hides the cause.
func TestOrcaSpawnFailsFastWhenPaneGone(t *testing.T) {
	f := newOrcaFake(t)
	f.readReply = `{"exited":true}`
	_, err := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 60})
	if !errors.Is(err, ErrPaneGone) {
		t.Fatalf("err = %v, want ErrPaneGone", err)
	}
	if f.reads != 1 {
		t.Errorf("reads = %d, want 1 (fail within one poll)", f.reads)
	}
}

// identityFS records how identity files reach disk, and can fail the atomic write.
type identityFS struct {
	OSFileSystem
	plain, atomic []string
	modes         []os.FileMode
	failAtomic    bool
}

func (f *identityFS) WriteFile(p string, b []byte, m os.FileMode) error {
	f.plain = append(f.plain, p)
	return f.OSFileSystem.WriteFile(p, b, m)
}
func (f *identityFS) WriteFileAtomicMode(p string, b []byte, m os.FileMode) error {
	if f.failAtomic {
		return errors.New("injected atomic write failure")
	}
	f.atomic = append(f.atomic, p)
	f.modes = append(f.modes, m)
	return f.OSFileSystem.WriteFileAtomicMode(p, b, m)
}

func TestOrcaIdentityFilesWriteAtomicallyAtMode0600(t *testing.T) {
	f := newOrcaFake(t)
	fs := &identityFS{}
	f.fs = fs
	h, e := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 2})
	if h == "" {
		t.Fatalf("no handle: %v", e)
	}
	meta, e := decodeOrca(h)
	if e != nil {
		t.Fatal(e)
	}
	id := meta.PIDFile + ".json"
	for _, p := range fs.plain {
		if p == id {
			t.Fatalf("identity file written non-atomically: %s", p)
		}
	}
	n := 0
	for i, p := range fs.atomic {
		if p == id {
			n++
			if fs.modes[i] != 0600 {
				t.Fatalf("identity mode %v, want 0600", fs.modes[i])
			}
		}
	}
	if n != 2 {
		t.Fatalf("atomic identity writes = %d, want 2 (pending, final)", n)
	}
	if st, e := os.Stat(id); e != nil || st.Mode().Perm() != 0600 {
		t.Fatalf("identity file: %v %v", st, e)
	}
}

// rota:tree-scan
func TestOrcaFailedIdentityWriteLeavesNoTornFile(t *testing.T) {
	f := newOrcaFake(t)
	fs := &identityFS{failAtomic: true}
	f.fs = fs
	_, e := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Slot: "ben", Session: "r", Cwd: f.cwd, Launch: "codex", BootTimeout: 2})
	if e == nil {
		t.Fatalf("failed identity write went on: err=%v", e)
	}
	left, _ := filepath.Glob(filepath.Join(f.cwd, ".git", "rota-orca", "*"))
	for _, p := range left {
		if strings.HasSuffix(p, ".json") {
			t.Fatalf("torn identity file left: %s", p)
		}
	}
}

// Orca opens a terminal only at a worktree's top, so the launch itself moves to
// a project below it. The handle keeps the top, where its evidence lives.
func TestOrcaSpawnNestedProject(t *testing.T) {
	f := newOrcaFake(t)
	app := filepath.Join(f.cwd, "it's app")
	handle, err := New(Orca, f.deps()).Spawn(context.Background(), SpawnOpts{Session: "r", Slot: "ben", Cwd: app, Worktree: f.cwd, Launch: "codex", Env: []string{"ROTA_SLOT=ben"}, BootTimeout: 10})
	if err != nil {
		t.Fatal(err)
	}
	words, err := shlex.Split(f.command)
	if err != nil || len(words) != 3 {
		t.Fatalf("command %q: %v", f.command, err)
	}
	if want := "; cd " + shlex.QuoteAlways(app) + " && ROTA_SLOT='ben' exec codex"; !strings.HasSuffix(words[2], want) {
		t.Errorf("launch %q, want it to end in %q", words[2], want)
	}
	if agents, err := New(Orca, f.deps()).Capabilities().Snapshotter.Snapshot(context.Background()); err != nil || len(agents) != 1 || agents[0].Handle() != handle {
		t.Errorf("the slot's handle is lost from the snapshot: %+v %v", agents, err)
	}
}
