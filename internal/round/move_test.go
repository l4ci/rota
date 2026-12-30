package round

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// killHost records the panes it was asked to kill.
type killHost struct {
	*hostFake
	killed *[]string
}

// SweepShells records the worktrees whose leftover shell panes were swept.
func (k *killHost) SweepShells(_ context.Context, cwd string) (int, error) {
	k.hostFake.swept = append(k.hostFake.swept, cwd)
	return 1, nil
}

func (k *killHost) Kill(_ context.Context, slot, _ string) error {
	*k.killed = append(*k.killed, slot)
	return nil
}

type moveFx struct {
	root, origin string
	env          Env
	ws           worker.Env // what env.Worker was built from; change it with wire
	be           *fakeRemote
	host         *hostFake
	killed       []string
	forge        *fakeRemote
	set          roundcfg.Settings
	now          time.Time
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	res, err := git.Exec(bg, dir, args...)
	if err != nil || res.ExitCode != 0 {
		t.Fatalf("git %v in %s: %v %s", args, dir, err, res.Stderr)
	}
	return strings.TrimSpace(res.Stdout)
}

// newMoveFx is a started round (ben and dana, pid 100 holds the lease) with a
// bare origin, issue 12 assigned to ben and a commit on ben's branch.
func newMoveFx(t *testing.T) *moveFx { return newMoveFxN(t, 2) }

// newMoveFxN is newMoveFx with n roster slots.
func newMoveFxN(t *testing.T, n int) *moveFx {
	t.Helper()
	f := &moveFx{now: time.Now(), host: &hostFake{}, forge: &fakeRemote{comments: map[string][]string{}}}
	f.be = f.forge
	f.root = newRepo(t, nil)
	f.forge.msRoot = f.root
	milestoneDoc(t, f.root, "M01", "active")
	for p, c := range map[string]string{"skills/references/worker-contract.md": "contract", "internal/cli/round.go": "x"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Run(t, f.root, "add", "internal", "skills")
	gittest.Run(t, f.root, "commit", "-q", "-m", "files")
	f.origin = filepath.Join(t.TempDir(), "origin.git")
	gittest.Run(t, f.root, "init", "-q", "--bare", f.origin)
	gittest.Quiet(t, f.origin)
	gittest.Run(t, f.root, "remote", "add", "origin", f.origin)
	gittest.Run(t, f.root, "push", "-q", "origin", "main")
	milestoneDoc(t, f.root, "M01", "active")

	f.env = (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100), Round: roundcfg.Settings{StallMinutes: 30}, Forge: f.forge.asForge()}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	f.env.Label, f.env.NeedsHuman, f.env.NeedsReview, f.env.SupportLabel = configLabels()
	f.ws = worker.Env{Config: diskConfig, Git: git.Exec, Getenv: noEnv, Now: func() time.Time { return f.now }, Sleep: func(time.Duration) {},
		NewHost: func(host.Kind) host.Host { return &killHost{hostFake: f.host, killed: &f.killed} }}
	f.env = f.env.WithWorkerEnv(f.ws)

	fb := f.be
	fb.add("12", "Add the round assign verb now please", "M01", false, "## Acceptance\n- [ ] works\n\nedits internal/cli/round.go")
	fb.add("13", "Second issue", "M01", false, "## Acceptance\n- [ ] ok\n\nedits internal/other.go")
	fb.add("14", "Third issue", "M01", false, "## Acceptance\n- [ ] ok\n\nalso edits internal/cli/round.go")
	for _, it := range fb.items {
		n, _ := strconv.Atoi(it.ID)
		it.Number = n
	}
	f.set, _ = roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), os.TempDir()))
	f.env.Round, f.env.HolderPID = f.set, 100

	so := startOpts(roundcfg.ScopeMilestone)
	so.DefaultNum = n
	if _, err := f.env.Start(bg, f.root, so); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("12", "ben"); err != nil {
		t.Fatal(err)
	}
	f.commit(t, "ben", "ben-work.txt")
	f.killed = nil // the assignment's own dispatch closed ben's old session
	return f
}

func (f *moveFx) wt(slot string) string { return filepath.Join(f.root, ".worktrees", slot) }

func (f *moveFx) commit(t *testing.T, slot, file string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.wt(slot), file), []byte(slot), 0o644); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, f.wt(slot), "add", file)
	gittest.Run(t, f.wt(slot), "commit", "-q", "-m", "work on "+file)
}

func (f *moveFx) assign(id, agent string) (Assigned, error) {
	return f.env.Assign(bg, f.root, f.be, AssignOpts{ID: id, Agent: agent})
}

func (f *moveFx) ret(slot, reason string, mod func(*ReturnOpts)) (Returned, error) {
	o := ReturnOpts{Slot: slot, Reason: reason, InSlot: true}
	if mod != nil {
		mod(&o)
	}
	return f.env.Return(bg, f.root, f.be, o)
}

func (f *moveFx) transfer(id, to string, mod func(*TransferOpts)) (Transferred, error) {
	o := TransferOpts{Issue: id, To: to}
	if mod != nil {
		mod(&o)
	}
	return f.env.Transfer(bg, f.root, f.be, o)
}

func (f *moveFx) reclaim(slot string, mod func(*ReclaimOpts)) (Reclaimed, error) {
	o := ReclaimOpts{Slot: slot}
	if mod != nil {
		mod(&o)
	}
	return f.env.Reclaim(bg, f.root, f.be, o)
}

// reclaimAs runs the reclaim as another process than the lease holder.
func (f *moveFx) reclaimAs(pid int, slot string) (Reclaimed, error) {
	return f.env.holder(pid).Reclaim(bg, f.root, f.be, ReclaimOpts{Slot: slot})
}

// agents makes the host show a live agent in each named slot.
func (f *moveFx) agents(slots ...string) {
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		out := []host.Agent{}
		for _, s := range slots {
			out = append(out, host.Agent{Tab: "w1:" + s, Name: s, Cwd: f.wt(s), Status: host.AgentStatus{State: "working"}})
		}
		return out, nil
	}
}

func (f *moveFx) slot(name string) *worker.Slot {
	return worker.LoadRegistryTolerant(f.root).Slot(name)
}

func (f *moveFx) remoteHas(t *testing.T, branch string) bool {
	t.Helper()
	return gitIn(t, f.root, "ls-remote", "--heads", "origin", branch) != ""
}

func hasKind(l []string, k string) bool {
	for _, v := range l {
		if v == k {
			return true
		}
	}
	return false
}

func exitOf(err error) int {
	var we *exitcode.Error
	if errors.As(err, &we) {
		return we.Exit
	}
	return -1
}

// ---- Park -------------------------------------------------------------------

func TestParkSalvagesDirtyPathsByNameAndPushes(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	os.WriteFile(filepath.Join(f.wt("ben"), "ben-work.txt"), []byte("edited"), 0o644)
	os.WriteFile(filepath.Join(f.wt("ben"), "new.txt"), []byte("new"), 0o644)
	os.WriteFile(filepath.Join(f.root, "elsewhere.txt"), []byte("not the slot's"), 0o644)

	p, err := f.env.Park(bg, f.root, "ben", "return")
	if err != nil {
		t.Fatal(err)
	}
	if !p.Salvaged || !p.Moved || p.Branch != branch {
		t.Fatalf("%+v", p)
	}
	if got := gitIn(t, f.root, "log", "-1", "--format=%s", branch); got != "wip: parked from ben (rota round return)" {
		t.Errorf("salvage subject %q", got)
	}
	if files := gitIn(t, f.root, "show", "--name-only", "--format=", branch); !strings.Contains(files, "new.txt") || !strings.Contains(files, "ben-work.txt") || strings.Contains(files, "elsewhere") {
		t.Errorf("salvage must stage the slot's dirty paths by name: %q", files)
	}
	if !f.remoteHas(t, branch) {
		t.Error("the work branch must be on origin")
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != "park/ben" {
		t.Errorf("worktree must sit on park/ben, not %q", cur)
	}
	if dirty := gitIn(t, f.wt("ben"), "status", "--porcelain"); dirty != "" {
		t.Errorf("a parked worktree is clean: %q", dirty)
	}
	// Repeating after the switch only pushes again.
	if p2, err := f.env.Park(bg, f.root, "ben", "return"); err != nil || p2.Salvaged || p2.Moved || p2.Branch != branch {
		t.Fatalf("repeat: %v %+v", err, p2)
	}
}

func TestParkFailedPushLeavesTheSlotAsFound(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	os.WriteFile(filepath.Join(f.wt("ben"), "dirty.txt"), []byte("wip"), 0o644)
	head := gitIn(t, f.wt("ben"), "rev-parse", "HEAD")
	gittest.Run(t, f.root, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))

	_, err := f.env.Park(bg, f.root, "ben", "return")
	if exitOf(err) != exitcode.ExitUnavailable {
		t.Fatalf("a failed push is exit 5: %v", err)
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Errorf("slot must stay on %s, not %s", branch, cur)
	}
	if got := gitIn(t, f.wt("ben"), "rev-parse", "HEAD"); got != head {
		t.Errorf("the salvage commit must be taken back: HEAD %s want %s", got, head)
	}
	if st := gitIn(t, f.wt("ben"), "status", "--porcelain"); !strings.Contains(st, "dirty.txt") {
		t.Errorf("the dirty file must still be there: %q", st)
	}
}

func TestParkRejectedSalvageCommitLeavesTheSlotAsFound(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	hook := filepath.Join(f.root, ".git", "hooks")
	os.MkdirAll(hook, 0o755)
	os.WriteFile(filepath.Join(hook, "pre-commit"), []byte("#!/bin/sh\necho no >&2\nexit 1\n"), 0o755)
	os.WriteFile(filepath.Join(f.wt("ben"), "dirty.txt"), []byte("wip"), 0o644)

	_, err := f.env.Park(bg, f.root, "ben", "return")
	if exitOf(err) != exitcode.ExitUnavailable {
		t.Fatalf("a rejected commit is exit 5: %v", err)
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Errorf("slot must stay on %s, not %s", branch, cur)
	}
	if st := gitIn(t, f.wt("ben"), "status", "--porcelain"); st != "?? dirty.txt" {
		t.Errorf("the file must be back to untracked: %q", st)
	}
	if f.remoteHas(t, branch) {
		t.Error("nothing is pushed when the commit is rejected")
	}
}

// ---- Stalled ----------------------------------------------------------------

func TestStalledThreshold(t *testing.T) {
	f := newMoveFx(t)
	wt := f.wt("dana") // clean and parked: activeAt is the only signal
	t0 := time.Date(2026, 10, 3, 12, 0, 0, 0, time.UTC)
	in := StallInput{Worktree: wt, Base: "main", Holds: true, Alive: true, ActiveAt: t0.Format(time.RFC3339), Minutes: 30}
	for _, c := range []struct {
		name string
		now  time.Duration
		mod  func(*StallInput)
		want bool
	}{
		{"below", 29*time.Minute + 59*time.Second, nil, false},
		{"at", 30 * time.Minute, nil, true},
		{"above", 31 * time.Minute, nil, true},
		{"off", 3 * time.Hour, func(i *StallInput) { i.Minutes = 0 }, false},
		{"escalation pending", 3 * time.Hour, func(i *StallInput) { i.Escalated = true }, false},
		{"dead is not stalled", 3 * time.Hour, func(i *StallInput) { i.Alive = false }, false},
		{"no issue", 3 * time.Hour, func(i *StallInput) { i.Holds = false }, false},
		{"no signal at all", 3 * time.Hour, func(i *StallInput) { i.ActiveAt = "" }, false},
	} {
		x := in
		if c.mod != nil {
			c.mod(&x)
		}
		if got := f.env.Stalled(bg, x, t0.Add(c.now)); got.Stalled != c.want {
			t.Errorf("%s: stalled=%v want %v (%+v)", c.name, got.Stalled, c.want, got)
		}
	}
	if st := f.env.Stalled(bg, in, t0.Add(40*time.Minute)); st.Signal != "state change" || int(st.Idle.Minutes()) != 40 {
		t.Errorf("signal and idle time: %+v", st)
	}
}

func TestStalledReadsCommitsAndUncommittedEdits(t *testing.T) {
	f := newMoveFx(t) // ben has a commit past the base, made just now
	wt := f.wt("ben")
	tip, _ := strconv.ParseInt(gitIn(t, wt, "log", "-1", "--format=%ct"), 10, 64)
	committed := time.Unix(tip, 0)
	old := committed.Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	in := StallInput{Worktree: wt, Base: "main", Holds: true, Alive: true, ActiveAt: old, Minutes: 30}

	if st := f.env.Stalled(bg, in, committed.Add(31*time.Minute)); !st.Stalled || st.Signal != "commit" {
		t.Errorf("an old activeAt is outranked by the commit: %+v", st)
	}
	if st := f.env.Stalled(bg, in, committed.Add(10*time.Minute)); st.Stalled {
		t.Errorf("a recent commit is progress: %+v", st)
	}
	// An uncommitted edit keeps a worker that does not commit from being stalled.
	edit := filepath.Join(wt, "scratch.txt")
	os.WriteFile(edit, []byte("x"), 0o644)
	mtime := committed.Add(25 * time.Minute)
	os.Chtimes(edit, mtime, mtime)
	if st := f.env.Stalled(bg, in, committed.Add(31*time.Minute)); st.Stalled || st.Signal != "uncommitted edit" {
		t.Errorf("an edit 6 min ago is progress: %+v", st)
	}
	if st := f.env.Stalled(bg, in, mtime.Add(31*time.Minute)); !st.Stalled || st.Signal != "uncommitted edit" {
		t.Errorf("then it stalls on the edit: %+v", st)
	}
}

// ---- reconcile --------------------------------------------------------------

func TestReconcileReportsStalledNeverRepairsIt(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("handle", "w1:ben")
		s.Set("activeAt", f.now.Add(-45*time.Minute).UTC().Format(time.RFC3339))
	})
	// The commit ben made is older than the clock the test sets: move the clock.
	f.now = f.now.Add(2 * time.Hour)
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	got := kinds(append(out.Drift, out.Repaired...))
	if !hasKind(got["ben"], StalledSlot) || hasKind(got["ben"], DeadTab) {
		t.Fatalf("ben should be stalled: %v", got)
	}
	for _, r := range out.Repaired {
		if r.Kind == StalledSlot {
			t.Error("stalled is never repaired")
		}
	}
	if s := f.slot("ben"); s.Task() != "12" || s.ClaimID() != "ben@1" {
		t.Errorf("apply must leave the slot alone: %v", s)
	}
}

func TestReconcileHeartbeatingSlotIsNotStalled(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("handle", "w1:ben")
		s.Set("activeAt", f.now.Add(-45*time.Minute).UTC().Format(time.RFC3339))
	})
	f.now = f.now.Add(2 * time.Hour)
	if _, err := f.env.ReportSlot(bg, f.root, ReportOpts{Slot: "ben", Event: worker.EventHeartbeat}); err != nil {
		t.Fatal(err)
	}
	out, err := f.env.Reconcile(bg, f.root, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(append(out.Drift, out.Repaired...)); hasKind(got["ben"], StalledSlot) {
		t.Errorf("a heartbeating slot is alive: %v", got)
	}
	if st := f.slot("ben").State(); st == "idle" || st == "done" {
		t.Errorf("a heartbeat moved the state to %s", st)
	}
}

func TestReconcileDeadIsNotStalled(t *testing.T) {
	f := newMoveFx(t)
	f.agents() // the host runs nothing
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	f.now = f.now.Add(5 * time.Hour)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	got := kinds(rep.Findings)["ben"]
	if !hasKind(got, DeadTab) || hasKind(got, StalledSlot) {
		t.Errorf("a slot with no live agent is dead-tab, not stalled: %v", got)
	}
}

func TestReconcileEscalationPendingIsNotStalled(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	escalation.Section.Update(f.root, func([]escalation.Entry) []escalation.Entry {
		return []escalation.Entry{{ID: "e1", Kind: "issue", Number: 12, Slot: "ben", Status: "pending"}}
	})
	f.now = f.now.Add(5 * time.Hour)
	rep, _ := f.env.Status(bg, f.root)
	if hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Errorf("a slot waiting on an escalation is never stalled: %+v", rep.Findings)
	}
	// Without the escalation it is stalled, and 0 turns the check off.
	escalation.Section.Update(f.root, func([]escalation.Entry) []escalation.Entry { return nil })
	if rep, _ := f.env.Status(bg, f.root); !hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Fatalf("control: stalled once the escalation is gone: %+v", rep.Findings)
	}
	f.env.Round.StallMinutes = 0
	if rep, _ := f.env.Status(bg, f.root); hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Errorf("stallMinutes 0 is off: %v", rep.Findings)
	}
}

func TestClaimMismatchOnADesyncedFixture(t *testing.T) {
	f := newMoveFx(t)
	f.env.Board = f.be
	f.forge.labels = map[int][]string{12: {"in-progress"}, 13: {"in-progress"}}
	f.forge.labelled = nil

	// In step: nothing to report.
	rep, _ := f.env.Status(bg, f.root)
	for _, fd := range rep.Findings {
		if fd.Kind == ClaimMismatch {
			t.Fatalf("a slot in step with the tracker has no mismatch: %+v", fd)
		}
	}

	// The tracker lost the claim (a human released it): the registry side is
	// repaired, the tracker is never touched.
	attempt := f.slot("ben").Attempt()
	delete(f.be.claims, "12")
	rep, _ = f.env.Status(bg, f.root)
	var found *Finding
	for i, fd := range rep.Findings {
		if fd.Kind == ClaimMismatch {
			found = &rep.Findings[i]
		}
	}
	if found == nil || found.Slot != "ben" || found.Repair == "" {
		t.Fatalf("gone claim: %+v", rep.Findings)
	}
	out, err := f.env.Reconcile(bg, f.root, true)
	if err != nil {
		t.Fatal(err)
	}
	repaired := false
	for _, r := range out.Repaired {
		repaired = repaired || r.Kind == ClaimMismatch
	}
	if !repaired {
		t.Fatalf("apply should re-post the claim: %+v", out)
	}
	if s := f.slot("ben"); s.ClaimID() != "ben@1" || s.Task() != "12" || s.Attempt() != attempt {
		t.Errorf("claimId, task and attempt kept: %v", s)
	}
	if f.be.claims["12"] != "ben@1" {
		t.Errorf("the slot still holds the issue, so its claim is posted again: %v", f.be.claims)
	}

	// Another holder: reported, not repaired (ambiguous).
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("claimId", "ben@1") })
	f.be.claims["12"] = "dana@1"
	out, _ = f.env.Reconcile(bg, f.root, true)
	for _, r := range out.Repaired {
		if r.Kind == ClaimMismatch {
			t.Errorf("an ambiguous mismatch is not repaired: %+v", r)
		}
	}
	if s := f.slot("ben"); s.ClaimID() != "ben@1" {
		t.Errorf("the registry must be left alone: %v", s)
	}
	drifted := false
	for _, d := range out.Drift {
		drifted = drifted || (d.Kind == ClaimMismatch && d.Slot == "ben")
	}
	if !drifted {
		t.Errorf("still reported: %+v", out.Drift)
	}

	// A claim naming a slot that does not hold the issue.
	delete(f.be.claims, "12")
	f.be.claims["13"] = "dana@1"
	rep, _ = f.env.Status(bg, f.root)
	orphan := false
	for _, fd := range rep.Findings {
		orphan = orphan || (fd.Kind == ClaimMismatch && fd.Slot == "dana" && fd.Issue == "13")
	}
	if !orphan {
		t.Errorf("an open claim naming a slot that does not hold the issue: %+v", rep.Findings)
	}
}

// ---- return -----------------------------------------------------------------

func TestReturnParksCommentsReleasesAndFreesTheSlot(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	os.WriteFile(filepath.Join(f.wt("ben"), "half.txt"), []byte("wip"), 0o644)

	res, err := f.ret("ben", "premise is wrong", func(o *ReturnOpts) { o.Note = "tried A, B is next" })
	if err != nil {
		t.Fatal(err)
	}
	if res.Issue != "12" || res.Branch != branch || !res.Salvaged || !res.Released || res.CommentID == "" || !res.Changed || res.Head == "" {
		t.Fatalf("%+v", res)
	}
	if !f.remoteHas(t, branch) {
		t.Error("the branch stays, on origin")
	}
	if f.be.claims["12"] != "" || f.be.bstates["12"] != "" {
		t.Errorf("claim and in-progress must be gone: %v %v", f.be.claims, f.be.bstates)
	}
	last := f.be.comments["12"][len(f.be.comments["12"])-1]
	for _, want := range []string{"**rota handoff** (return, from ben)", "Branch: `" + branch + "`", "Head: ", "State: committed, salvage commit", "Reason: premise is wrong", "Done and next:\ntried A, B is next", "<!-- rota:handoff ben@1 -->"} {
		if !strings.Contains(last, want) {
			t.Errorf("handoff lacks %q:\n%s", want, last)
		}
	}
	if !strings.HasSuffix(last, "<!-- rota:handoff ben@1 -->") {
		t.Errorf("the marker ends the comment:\n%s", last)
	}
	s := f.slot("ben")
	if s.Task() != "" || s.ClaimID() != "" || s.State() != "idle" || s.Branch() != "park/ben" || s.PR() != "" {
		t.Errorf("slot: %v", s)
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != "park/ben" {
		t.Errorf("worktree on %s", cur)
	}
}

// A transferred PR must keep its provenance after the sender takes new work.
func TestTransferKeepsRelayProvenanceAfterSenderReuse(t *testing.T) {
	for _, to := range []string{HumanTarget, "dana"} {
		t.Run(to, func(t *testing.T) {
			f := newMoveFx(t)
			if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) {
				s.SetPR("https://github.com/o/r/pull/77")
				relay := jsonx.NewObject()
				relay.Set("round", 3)
				relay.Set("summary", "go ahead")
				s.AppendRelay(relay)
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.transfer("12", to, nil); err != nil {
				t.Fatal(err)
			}
			if got := len(worker.LoadRegistryTolerant(f.root).LoggedRelays("77")); got != 1 {
				t.Fatalf("transferred PR needs archived provenance immediately: got %d relays, want 1", got)
			}
			if _, err := f.assign("13", "ben"); err != nil {
				t.Fatal(err)
			}
			reg, err := worker.LoadRegistry(f.root)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(reg.LoggedRelays("77")); got != 1 {
				t.Fatalf("transferred PR lost its archived provenance after sender reuse: got %d relays, want 1", got)
			}
			if msg := worker.CheckApprovals("## Approvals\n- orchestrator relay round 3\n", reg.LoggedRelays("77")); msg != "" {
				t.Errorf("sent relay must stay citable: %s", msg)
			}
		})
	}
}

// A returned slot's PR keeps its relay log for the gate, but holds nothing:
// the issue stays a candidate and assigns again (#1853).
func TestReturnKeepsTheRelayLogWithoutHoldingTheIssue(t *testing.T) {
	f := newMoveFx(t)
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("pr", "https://github.com/o/r/pull/77")
		s.Set("relays", []any{map[string]any{"round": 3, "summary": "go ahead"}})
	})
	if _, err := f.ret("ben", "parked", nil); err != nil {
		t.Fatal(err)
	}
	reg, err := worker.LoadRegistry(f.root)
	if err != nil {
		t.Fatal(err)
	}
	tg, err := reg.GateTargetAny("77")
	if err != nil {
		t.Fatal(err)
	}
	if msg := worker.CheckApprovals("## Approvals\n- orchestrator relay round 3\n", tg.Relays()); msg != "" {
		t.Errorf("a relay that was sent must stay citable after return: %s", msg)
	}
	if msg := worker.CheckApprovals("## Approvals\n- orchestrator relay round 9\n", tg.Relays()); msg == "" {
		t.Error("a relay round that was never sent must still fail")
	}
	if q := reg.QueuedPR("#77"); q != nil {
		t.Errorf("a returned PR must not be queued for review: %+v", q)
	}
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, c := range cands {
		listed = listed || c.ID == "12"
	}
	if !listed {
		t.Fatalf("a returned issue is a candidate again: %v", ids(cands))
	}
	if res, err := f.assign("12", "dana"); err != nil || !res.Dispatched {
		t.Fatalf("assign after return: %v %+v", err, res)
	}
}

func TestReturnThenAssignPicksTheItemUpAgain(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	if _, err := f.ret("ben", "wrong premise", nil); err != nil {
		t.Fatal(err)
	}
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, c := range cands {
		listed = listed || c.ID == "12"
	}
	if !listed {
		t.Fatalf("a returned issue is a candidate again: %v", ids(cands))
	}
	res, err := f.assign("12", "dana")
	if err != nil || !res.Dispatched || f.be.claims["12"] != "dana@1" || f.be.bstates["12"] != "in-progress" {
		t.Fatalf("assign after return: %v %+v %v", err, res, f.be.claims)
	}
	if !strings.Contains(f.host.sent, "rota:handoff") || !strings.Contains(f.host.sent, branch) {
		t.Errorf("the brief must name the handoff and the pushed branch:\n%s", f.host.sent)
	}
}

func TestReturnRefusals(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.ret("ben", "  ", nil); exitOf(err) != exitcode.ExitUsage {
		t.Errorf("empty reason is usage: %v", err)
	}
	if _, err := f.ret("zed", "x", nil); exitOf(err) != exitcode.ExitResolution {
		t.Errorf("unknown slot: %v", err)
	}
	if _, err := f.ret("dana", "x", nil); exitOf(err) != exitcode.ExitResolution {
		t.Errorf("a slot holding no issue: %v", err)
	}
	f.env.HolderPID = 999
	_, err := f.ret("ben", "x", func(o *ReturnOpts) { o.InSlot = false })
	if blockedBy(t, err) != blockedby.NotYourSlot {
		t.Errorf("neither the slot's worker nor the lease holder: %v", err)
	}
	if f.be.claims["12"] != "ben@1" {
		t.Error("a refusal changes nothing")
	}
	// The orchestrator may return too.
	f.env.HolderPID = 100
	if _, err := f.ret("ben", "x", func(o *ReturnOpts) { o.InSlot = false }); err != nil {
		t.Errorf("the lease holder: %v", err)
	}
}

func TestReturnRepeatsAfterAFailureAndDoesNotCommentTwice(t *testing.T) {
	f := newMoveFx(t)
	f.be.failState = errors.New("tracker down")
	if _, err := f.ret("ben", "stuck", nil); exitOf(err) != exitcode.ExitUnavailable {
		t.Fatalf("a tracker failure is exit 5: %v", err)
	}
	if s := f.slot("ben"); s.Task() != "12" {
		t.Fatalf("a failed return leaves the registry as found: %v", s)
	}
	if _, err := f.ret("ben", "stuck", nil); err != nil {
		t.Fatalf("the repeat finishes the rest: %v", err)
	}
	n := 0
	for _, c := range f.be.comments["12"] {
		if strings.Contains(c, "rota:handoff") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("one handoff comment, got %d", n)
	}
	if f.slot("ben") == nil || f.slot("ben").Task() != "" {
		t.Error("slot freed")
	}
}

func TestReturnFailedPushLeavesEverythingAsFound(t *testing.T) {
	f := newMoveFx(t)
	gittest.Run(t, f.root, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	if _, err := f.ret("ben", "x", nil); exitOf(err) != exitcode.ExitUnavailable {
		t.Fatalf("%v", err)
	}
	if f.be.claims["12"] != "ben@1" || len(f.be.comments["12"]) != 0 {
		t.Errorf("the tracker is untouched: %v %v", f.be.claims, f.be.comments)
	}
	if s := f.slot("ben"); s.Task() != "12" {
		t.Errorf("slot as found: %v", s)
	}
}

// ---- transfer ---------------------------------------------------------------

func TestTransferToASlotChecksOutTheExistingBranch(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	f.host.sent = ""
	res, err := f.transfer("12", "dana", func(o *TransferOpts) { o.Note = "carry on from the parser" })
	if err != nil {
		t.Fatal(err)
	}
	if res.From != "ben" || res.To != "dana" || res.Branch != branch || res.ClaimID != "dana@1" || !res.Dispatched || !res.Changed {
		t.Fatalf("%+v", res)
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Errorf("dana must have the existing branch checked out, not %q", cur)
	}
	if _, err := os.Stat(filepath.Join(f.wt("dana"), "ben-work.txt")); err != nil {
		t.Errorf("the receiver starts from the pushed work: %v", err)
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != "park/ben" {
		t.Errorf("the sender is parked, on %s", cur)
	}
	if f.be.claims["12"] != "dana@1" || f.be.bstates["12"] != "in-progress" {
		t.Errorf("claim moves, in-progress stays: %v %v", f.be.claims, f.be.bstates)
	}
	d, b := f.slot("dana"), f.slot("ben")
	if d.Task() != "12" || d.Branch() != branch || d.ClaimID() != "dana@1" || d.State() != "busy" {
		t.Errorf("receiver: %v", d)
	}
	if b.Task() != "" || b.ClaimID() != "" || b.State() != "idle" {
		t.Errorf("sender: %v", b)
	}
	for _, want := range []string{"You are dana", "handed to you by ben", "rota:handoff ben@1", branch} {
		if !strings.Contains(f.host.sent, want) {
			t.Errorf("brief lacks %q:\n%s", want, f.host.sent)
		}
	}
	last := f.be.comments["12"][len(f.be.comments["12"])-1]
	if !strings.Contains(last, "(transfer, from ben)") || !strings.Contains(last, "carry on from the parser") {
		t.Errorf("handoff: %s", last)
	}
}

// The receiver of a transfer inherits the old head's PR: it reads busy until
// its own worker reports done, so poll does not promote it on that head (#2074).
func TestTransferMarksTheReceiverAwaitingItsOwnDone(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if v, _ := f.slot("dana").Raw().Get("awaitingDone"); v != true {
		t.Errorf("dana must await its own done: %v", f.slot("dana"))
	}
	if v, _ := f.slot("ben").Raw().Get("awaitingDone"); v == true {
		t.Errorf("the sender is not marked: %v", f.slot("ben"))
	}
}

func TestTransferRefusals(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", "", nil); exitOf(err) != exitcode.ExitUsage {
		t.Errorf("empty --to: %v", err)
	}
	if _, err := f.transfer("12", "zed", nil); exitOf(err) != exitcode.ExitUsage {
		t.Errorf("--to outside the roster: %v", err)
	}
	if _, err := f.transfer("99", "dana", nil); exitOf(err) != exitcode.ExitResolution {
		t.Errorf("unknown issue: %v", err)
	}
	if _, err := f.transfer("13", "dana", nil); exitOf(err) != exitcode.ExitResolution {
		t.Errorf("no slot holds 13: %v", err)
	}
	f.env.HolderPID = 999
	if _, err := f.transfer("12", "dana", nil); blockedBy(t, err) != blockedby.NoRound {
		t.Errorf("no lease: %v", err)
	}
	f.env.HolderPID = 100
	if _, err := f.transfer("12", "ben", nil); blockedBy(t, err) != blockedby.SameSlot {
		t.Errorf("same slot: %v", err)
	}
	f.env.Round.Brief = filepath.Join(f.root, "nope.md")
	if _, err := f.transfer("12", "dana", nil); blockedBy(t, err) != blockedby.BriefMissing {
		t.Errorf("brief: %v", err)
	}
	f.env.Round = f.set
	if _, err := f.assign("13", "dana"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.transfer("12", "dana", nil); blockedBy(t, err) != blockedby.SlotBusy {
		t.Errorf("dana holds 13: %v", err)
	}
	if f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" {
		t.Error("a refusal changes nothing")
	}
}

func TestTransferOverlapIsCheckedForTheReceiverAgainstOtherSlots(t *testing.T) {
	f := newMoveFx(t)
	o := startOpts(roundcfg.ScopeMilestone)
	o.Slots = 3
	if _, err := f.env.Start(bg, f.root, o); err != nil {
		t.Fatal(err)
	}
	// Moving 12 to nia: ben (the sender) is no rival, and dana's 13 touches other.go.
	if _, err := f.assign("13", "dana"); err != nil {
		t.Fatal(err)
	}
	// dana's real changes count: she edits the file 12 names.
	f.commit(t, "dana", "internal/cli/round.go")
	_, err := f.transfer("12", "nia", nil)
	if by := blockedBy(t, err); by != blockedby.Overlap {
		t.Fatalf("12 now overlaps dana's work: %v", err)
	}
	var blk *BlockedError
	errors.As(err, &blk)
	if blk.Readiness == nil || len(blk.Readiness.Overlaps) != 1 || blk.Readiness.Overlaps[0].Slot != "dana" {
		t.Errorf("the overlap names the other slot, not the sender: %+v", blk.Readiness)
	}
	if f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" {
		t.Error("an overlap refusal changes nothing")
	}
	res, err := f.transfer("12", "nia", func(o *TransferOpts) { o.AcceptOverlap = true })
	if err != nil || !res.Dispatched || f.be.claims["12"] != "nia@1" {
		t.Fatalf("--accept-overlap skips only that check: %v %+v", err, res)
	}
}

func TestTransferDispatchFailureKeepsTheMoveAndResumes(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return &failingHost{hostFake: f.host} } })
	res, err := f.transfer("12", "dana", nil)
	if err == nil || res.Dispatched || !res.Changed || res.ClaimID != "dana@1" {
		t.Fatalf("the move is reported though the dispatch failed: %v %+v", err, res)
	}
	if f.be.claims["12"] != "dana@1" || f.slot("dana").Task() != "12" || f.slot("dana").Branch() != branch {
		t.Fatalf("claim and branch stay with the receiver: %v %v", f.be.claims, f.slot("dana"))
	}
	if st := f.slot("dana").State(); st != "idle" {
		t.Errorf("slot state after a failed dispatch: %q", st)
	}
	attempt := f.slot("dana").Attempt()
	if attempt == "" {
		t.Fatal("failed dispatch must retain its attempt")
	}
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host { return &killHost{hostFake: f.host, killed: &f.killed} }
	})
	res, err = f.transfer("12", "dana", nil)
	if err != nil || !res.Dispatched {
		t.Fatalf("the same call resumes: %v %+v", err, res)
	}
	n := 0
	for _, c := range f.be.comments["12"] {
		if strings.Contains(c, "rota:handoff") {
			n++
		}
	}
	if n != 1 || f.be.claims["12"] != "dana@1" {
		t.Errorf("a resume posts and claims nothing new: %d %v", n, f.be.claims)
	}
	if got := f.slot("dana").Attempt(); got != attempt {
		t.Errorf("resume replaced attempt %s with %s", attempt, got)
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch {
		t.Errorf("dana on %s", cur)
	}
}

// A watch poll between the failed dispatch and the replay turns the receiver's
// idle mark into blocked ("brief was not submitted"). The receipt's replay says
// the stage was dispatch, so the half-done transfer resumes instead of refusing
// "slot already holds" (#3293).
func TestTransferReplayAfterDispatchFailureResumesBlockedReceiver(t *testing.T) {
	f := newMoveFx(t)
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return &failingHost{hostFake: f.host} } })
	if _, err := f.transfer("12", "dana", nil); err == nil {
		t.Fatal("the dispatch fails")
	}
	if err := editSlot(f.root, "dana", func(s *worker.Slot) error { return s.MarkState("blocked", "") }); err != nil {
		t.Fatal(err)
	}
	// Without the receipt's word the blocked holder is a worker waiting on an answer.
	if _, err := f.transfer("12", "dana", nil); blockedBy(t, err) != blockedby.SameSlot {
		t.Fatalf("a plain call still refuses: %v", err)
	}
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host { return &killHost{hostFake: f.host, killed: &f.killed} }
	})
	res, err := f.transfer("12", "dana", func(o *TransferOpts) { o.ResumeDispatch = true })
	if err != nil || !res.Dispatched {
		t.Fatalf("the replay resumes at dispatch: %v %+v", err, res)
	}
	if f.be.claims["12"] != "dana@1" {
		t.Errorf("a resume claims nothing new: %v", f.be.claims)
	}
}

// The replay's word covers only the receipt's own issue: a receiver holding
// another one still refuses.
func TestTransferReplayRefusesWhenReceiverHoldsAnotherIssue(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.assign("13", "dana"); err != nil {
		t.Fatal(err)
	}
	_, err := f.transfer("12", "dana", func(o *TransferOpts) { o.ResumeDispatch = true })
	if err == nil {
		t.Fatal("dana holds 13: the replay must refuse")
	}
	if f.be.claims["12"] != "ben@1" || f.slot("dana").Task() != "13" {
		t.Errorf("a refusal changes nothing: %v %v", f.be.claims, f.slot("dana").Task())
	}
}

func TestTransferToHumanLabelsAndDispatchesNothing(t *testing.T) {
	f := newMoveFx(t)
	f.host.sent = ""
	spawned := len(f.host.spawned)
	res, err := f.transfer("12", HumanTarget, func(o *TransferOpts) { o.Note = "needs a product call" })
	if err != nil {
		t.Fatal(err)
	}
	if res.To != HumanTarget || res.Dispatched || res.ClaimID != "" || !res.Changed {
		t.Fatalf("%+v", res)
	}
	if f.be.claims["12"] != "" || f.be.bstates["12"] != "" {
		t.Errorf("no claim and no in-progress: %v %v", f.be.claims, f.be.bstates)
	}
	if got := f.forge.labels[12]; len(got) != 1 || got[0] != "needs-human" {
		t.Errorf("labels %v", got)
	}
	if f.host.sent != "" || len(f.host.spawned) != spawned {
		t.Error("nothing is dispatched")
	}
	if s := f.slot("ben"); s.Task() != "" || s.State() != "idle" {
		t.Errorf("sender freed: %v", s)
	}
	if cur := gitIn(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); cur != "park/ben" {
		t.Errorf("sender parked, on %s", cur)
	}
	cands, _ := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	for _, c := range cands {
		if c.ID == "12" {
			t.Fatal("candidates must skip a needs-human issue")
		}
	}
	f.forge.labels[12] = nil // the human clears the label
	cands, _ = f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	back := false
	for _, c := range cands {
		back = back || c.ID == "12"
	}
	if !back {
		t.Errorf("clearing the label puts it back in the set: %v", ids(cands))
	}
}

// ---- reclaim ----------------------------------------------------------------

func TestReclaimDeadSlotParksReleasesAndClearsTheHandle(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	f.agents() // the host has no agent for ben's recorded tab
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben"); s.Set("portBase", 20000); s.Set("portBlock", 100) })
	os.WriteFile(filepath.Join(f.wt("ben"), "half.txt"), []byte("wip"), 0o644)

	res, err := f.reclaim("ben", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Health != HealthDead || res.Issue != "12" || res.Branch != branch || !res.Salvaged || !res.Released || !res.Parked || !res.Changed {
		t.Fatalf("%+v", res)
	}
	if len(f.killed) != 0 {
		t.Errorf("a dead slot has nothing to kill: %v", f.killed)
	}
	if f.be.claims["12"] != "" || f.be.bstates["12"] != "" || !f.remoteHas(t, branch) {
		t.Errorf("released, state cleared, branch pushed: %v %v", f.be.claims, f.be.bstates)
	}
	s := f.slot("ben")
	if s.Task() != "" || s.Handle() != "" || s.State() != "idle" || s.ClaimID() != "" || s.PortBase() != 0 || s.PortBlock() != 0 {
		t.Errorf("slot: %v", s)
	}
	last := f.be.comments["12"][len(f.be.comments["12"])-1]
	if !strings.Contains(last, "Reason: reclaimed, dead") || !strings.Contains(last, "(reclaim, from ben)") {
		t.Errorf("handoff: %s", last)
	}
	// Reclaim does not reassign: the issue is assignable, nothing was dispatched.
	if _, err := f.assign("12", "dana"); err != nil {
		t.Errorf("the issue must be assignable afterwards: %v", err)
	}
}

func TestReclaimRefusesAHealthySlotWithoutForceAndKillsAfterForce(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	if _, err := f.reclaim("ben", nil); blockedBy(t, err) != blockedby.Healthy {
		t.Fatalf("a healthy slot: %v", err)
	}
	if f.be.claims["12"] != "ben@1" || len(f.killed) != 0 {
		t.Error("a refusal changes nothing and kills nothing")
	}
	res, err := f.reclaim("ben", func(o *ReclaimOpts) { o.Force = true })
	if err != nil || res.Health != HealthHealthy || !res.Changed {
		t.Fatalf("--force: %v %+v", err, res)
	}
	if len(f.killed) != 1 || f.killed[0] != "ben" {
		t.Errorf("a live pane is killed first: %v", f.killed)
	}
	if last := f.be.comments["12"][len(f.be.comments["12"])-1]; !strings.Contains(last, "Reason: reclaimed, forced") {
		t.Errorf("reason: %s", last)
	}
}

func TestReclaimStalledSlotKillsThePaneFirst(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	f.now = f.now.Add(40 * time.Minute) // ben's commit and dispatch are 40 min old
	res, err := f.reclaim("ben", nil)
	if err != nil || res.Health != HealthStalled || len(f.killed) != 1 {
		t.Fatalf("%v %+v %v", err, res, f.killed)
	}
	// The clock moved 40 min past the fixture; ben's commit came a moment after it.
	if last := f.be.comments["12"][len(f.be.comments["12"])-1]; !strings.Contains(last, "Reason: reclaimed, stalled 39 min") && !strings.Contains(last, "Reason: reclaimed, stalled 40 min") {
		t.Errorf("reason: %s", last)
	}
}

func TestReclaimIdleSlotIsANoOp(t *testing.T) {
	f := newMoveFx(t)
	res, err := f.reclaim("dana", nil)
	if err != nil || res.Health != HealthIdle || res.Changed || res.Issue != "" {
		t.Fatalf("%v %+v", err, res)
	}
	if len(f.be.comments["12"]) != 0 || f.be.claims["12"] != "ben@1" {
		t.Error("nothing is touched")
	}
}

func TestReclaimRefusals(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.reclaim("zed", nil); exitOf(err) != exitcode.ExitResolution {
		t.Errorf("unknown slot: %v", err)
	}
	if _, err := f.reclaimAs(999, "ben"); blockedBy(t, err) != blockedby.NoRound {
		t.Errorf("no lease: %v", err)
	}
	// No host to ask: a forced reclaim cannot prove the pane gone.
	f.env.Snapshot = nil
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	if _, err := f.reclaim("ben", func(o *ReclaimOpts) { o.Force = true }); blockedBy(t, err) != blockedby.LiveAgent {
		t.Errorf("live agent: %v", err)
	}
	if f.be.claims["12"] != "ben@1" || len(f.killed) != 0 {
		t.Error("a refusal changes nothing")
	}
	// A slot the registry marks dead needs no host.
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("state", "dead") })
	if res, err := f.reclaim("ben", nil); err != nil || res.Health != HealthDead {
		t.Errorf("dead without a host: %v %+v", err, res)
	}
}

func TestReclaimReleasesEveryClaimOfTheSlotEvenWhenTheRegistryLostIt(t *testing.T) {
	f := newMoveFx(t)
	f.agents()
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben"); s.Delete("claimId") })
	res, err := f.reclaim("ben", nil)
	if err != nil || !res.Released {
		t.Fatalf("%v %+v", err, res)
	}
	if f.be.claims["12"] != "" {
		t.Errorf("claims by ben@… are swept: %v", f.be.claims)
	}
}

// A slot left on a file-mode ID by a mid-round `migrate issues` has no issue
// to comment on or release: reclaim warns and still frees the slot (#27).
func TestReclaimFreesASlotWhoseIssueNoLongerResolves(t *testing.T) {
	f := newMoveFx(t)
	f.agents()
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben"); s.Set("task", "B31") })
	f.be.gone = map[string]bool{"B31": true}
	res, err := f.reclaim("ben", nil)
	if err != nil {
		t.Fatalf("reclaim must not fail on an unresolvable issue: %v", err)
	}
	if !res.Changed || len(res.Warnings) != 3 || !strings.Contains(res.Warnings[0], "B31") {
		t.Fatalf("%+v", res)
	}
	s := f.slot("ben")
	if s.Task() != "" || s.State() != "idle" || s.ClaimID() != "" {
		t.Errorf("slot not freed: %v", s)
	}
	if _, err := f.assign("12", "ben"); err != nil {
		t.Errorf("the slot must take work again: %v", err)
	}
}

// Return and transfer free the slot the same way when the tracker no longer
// resolves the issue's comments, claims and state (#27).
func TestReturnFreesASlotWhoseIssueNoLongerResolves(t *testing.T) {
	f := newMoveFx(t)
	f.be.gone = map[string]bool{"12": true}
	res, err := f.ret("ben", "gone", nil)
	if err != nil {
		t.Fatalf("return must not fail on an unresolvable issue: %v", err)
	}
	if !res.Changed || len(res.Warnings) != 3 {
		t.Fatalf("%+v", res)
	}
	if s := f.slot("ben"); s.Task() != "" || s.State() != "idle" {
		t.Errorf("slot not freed: %v", s)
	}
}

func TestTransferToHumanFreesASenderWhoseIssueNoLongerResolves(t *testing.T) {
	f := newMoveFx(t)
	f.be.gone = map[string]bool{"12": true}
	res, err := f.transfer("12", HumanTarget, nil)
	if err != nil {
		t.Fatalf("transfer must not fail on an unresolvable issue: %v", err)
	}
	if !res.Changed || len(res.Warnings) != 3 {
		t.Fatalf("%+v", res)
	}
	if s := f.slot("ben"); s.Task() != "" || s.State() != "idle" {
		t.Errorf("sender not freed: %v", s)
	}
}

// A handoff comment hv posted before the rename (#236) still names the branch
// the next worker continues from.
func TestLatestHandoffBranchReadsLegacyMarker(t *testing.T) {
	b := &fakeRemote{comments: map[string][]string{
		"#5": {"**hv handoff** (return, from ben)\nBranch: `ben/5-x`\n\n<!-- hv:handoff ben@1 -->"},
	}}
	if got := (Env{Git: git.Exec}).latestHandoffBranch(bg, t.TempDir(), b, "#5"); got != "ben/5-x" {
		t.Errorf("branch %q", got)
	}
}

// Without a support machine, only open scope filters outside claims. Other
// scopes still list those issues and leave the refusal to assignment.
func TestOpenScopeSkipsItemsTakenOutsideTheRound(t *testing.T) {
	f := newMoveFx(t)
	f.forge.labels = map[int][]string{12: {"in-progress"}, 13: {"in-progress"}}
	f.be.claims["14"] = "kit@9"
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeOpen})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) != 0 {
		t.Fatalf("labelled 13 and claimed 14 are taken outside the round: %v", ids(cands))
	}
	if cands, _ = f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone}); len(cands) != 2 {
		t.Errorf("milestone scope is unchanged: %v", ids(cands))
	}
	f.forge.labels[13] = nil
	delete(f.be.claims, "14")
	cands, _ = f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeOpen})
	if got := ids(cands); len(got) != 2 {
		t.Errorf("released items are offered again: %v", got)
	}
}

// #207: a dead slot has no agent to kill, but its pane may linger as a bare
// shell in another tab; reclaim sweeps it by worktree.
func TestReclaimDeadSlotSweepsItsLeftoverShellPane(t *testing.T) {
	f := newMoveFx(t)
	f.agents()
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
	f.host.swept = nil // the fixture's own assign swept once already
	if _, err := f.reclaim("ben", nil); err != nil {
		t.Fatal(err)
	}
	if len(f.host.swept) != 1 || f.host.swept[0] != f.wt("ben") {
		t.Errorf("swept = %v, want [%s]", f.host.swept, f.wt("ben"))
	}
}

func TestTransferTierBindsTheReceiverAndNeedsAReason(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.Models = map[string]map[string]string{"claude": {"light": "haiku", "standard": "sonnet", "heavy": "opus"}}
	f.env.Round.Tier = "standard"
	if _, err := f.transfer("12", "dana", func(o *TransferOpts) { o.Tier = "heavy" }); err == nil || !strings.Contains(err.Error(), "--tier-reason") {
		t.Fatalf("a tier above the default needs a reason, got %v", err)
	}
	if _, err := f.transfer("12", "dana", func(o *TransferOpts) { o.Tier = "huge" }); err == nil || !strings.Contains(err.Error(), "--tier must be") {
		t.Fatalf("unknown tier: %v", err)
	}
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", func(o *TransferOpts) { o.Tier = "heavy"; o.TierReason = "bounced 3 times" }); err != nil {
		t.Fatal(err)
	}
	if d := f.slot("dana"); d.Tier() != "heavy" || d.Model() != "opus" || d.TierReason() != "bounced 3 times" {
		t.Errorf("receiver tier: %s %s %s", d.Tier(), d.Model(), d.TierReason())
	}
	if !strings.Contains(f.host.sent, "Your tier is heavy (opus), above the default standard: bounced 3 times") {
		t.Errorf("brief lacks the tier:\n%s", f.host.sent)
	}
}

func TestTransferBriefCarriesTheTDDLine(t *testing.T) {
	const line = "work.tdd is on: for a behavior change, show a failing test first."
	for _, tdd := range []bool{true, false} {
		f := newMoveFx(t)
		f.env.Round.TDD = tdd
		f.host.sent = ""
		if _, err := f.transfer("12", "dana", nil); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(f.host.sent, line); got != tdd {
			t.Errorf("TDD=%v: brief carries the line = %v:\n%s", tdd, got, f.host.sent)
		}
	}
}

// Transfer applies the preflight Assign does: a launch line that cannot start a
// worker is refused before the sender is parked or the claim moves.
func TestTransferPreflightRefusesBeforeMoving(t *testing.T) {
	f := newMoveFx(t)
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "config.json"), []byte(`{"round":{"commands":{"claude":"claude \"oops"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	branch := f.slot("ben").Branch()
	_, err := f.transfer("12", "dana", nil)
	var we *exitcode.Error
	if !errors.As(err, &we) || we.Exit != exitcode.ExitUsage || !strings.Contains(we.Message, "cannot be parsed") {
		t.Fatalf("want the preflight refusal, got %v", err)
	}
	if f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" || f.slot("ben").Branch() != branch || f.slot("dana").Task() != "" {
		t.Errorf("a refusal moves nothing: %v ben=%v dana=%v", f.be.claims, f.slot("ben"), f.slot("dana"))
	}
	for _, c := range f.be.comments["12"] {
		if strings.Contains(c, "rota:handoff") {
			t.Errorf("and posts no handoff: %v", c)
		}
	}
}

// labelKillHost records the labels cleared on a host that can label.
type labelKillHost struct {
	*killHost
	titles *[]string
}

func (l labelKillHost) Label(_ context.Context, slot, _, title string) {
	*l.titles = append(*l.titles, slot+"="+title)
}
func (l labelKillHost) LabelWorkspace(context.Context, string) {}

func TestParkClearsTheLabelWhenTheWorktreeMoves(t *testing.T) {
	f := newMoveFx(t)
	var titles []string
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host {
			return labelKillHost{&killHost{hostFake: f.host, killed: &f.killed}, &titles}
		}
	})
	p, err := f.env.Park(bg, f.root, "ben", "return")
	if err != nil || !p.Moved {
		t.Fatalf("%+v %v", p, err)
	}
	if len(titles) != 1 || titles[0] != "ben=" {
		t.Errorf("titles = %q", titles)
	}
	titles = nil
	if p, err = f.env.Park(bg, f.root, "ben", "return"); err != nil || p.Moved || len(titles) != 0 {
		t.Errorf("a repeat must not clear again: %+v %v %q", p, err, titles)
	}
}

func TestReclaimRefusesAnExternalSlot(t *testing.T) {
	f := newMoveFx(t)
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("kind", "external"); s.Set("state", "dead") })
	branch := f.slot("ben").Branch()
	_, err := f.reclaim("ben", func(o *ReclaimOpts) { o.Force = true })
	if blockedBy(t, err) != "external" {
		t.Fatalf("want exit 4 external: %v", err)
	}
	if got := gittest.Run(t, f.slot("ben").Worktree(), "symbolic-ref", "--short", "HEAD"); got != branch {
		t.Errorf("worktree moved to %s", got)
	}
	if f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" {
		t.Error("a refusal changes nothing")
	}
}

func TestTransferRefusesAnExternalSlot(t *testing.T) {
	f := newMoveFx(t)
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("kind", "external") })
	branch := f.slot("ben").Branch()
	_, err := f.transfer("12", "dana", nil)
	if blockedBy(t, err) != "external" {
		t.Fatalf("sender: want exit 4 external: %v", err)
	}
	if got := gittest.Run(t, f.slot("ben").Worktree(), "symbolic-ref", "--short", "HEAD"); got != branch {
		t.Errorf("worktree moved to %s", got)
	}
	// An external receiver is refused too.
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("kind", "") })
	rawSlot(f.root, "dana", func(s *jsonx.Object) { s.Set("kind", "external") })
	if _, err := f.transfer("12", "dana", nil); blockedBy(t, err) != "external" {
		t.Fatalf("receiver: want exit 4 external: %v", err)
	}
	if f.be.claims["12"] != "ben@1" || f.slot("ben").Task() != "12" {
		t.Error("a refusal changes nothing")
	}
}

func TestParkRefusesAnExternalSlot(t *testing.T) {
	f := newMoveFx(t)
	rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("kind", "external") })
	branch := f.slot("ben").Branch()
	_, err := f.env.Park(bg, f.root, "ben", "return")
	wantBlocked(t, err, "external")
	if got := gittest.Run(t, f.wt("ben"), "symbolic-ref", "--short", "HEAD"); got != branch {
		t.Errorf("worktree moved to %s", got)
	}
}

// A HEAD that cannot be read is not "no branch": Park must fail so the caller
// does not free the slot on a guess (#579).
func TestParkFailsWhenHEADCannotBeRead(t *testing.T) {
	f := newMoveFx(t)
	git := f.env.Git
	f.env.Git = func(ctx context.Context, dir string, args ...string) (proc.Result, error) {
		if len(args) > 0 && args[0] == "symbolic-ref" {
			return proc.Result{ExitCode: 128, Stderr: "fatal: unable to read"}, nil
		}
		return git(ctx, dir, args...)
	}
	_, err := f.env.Park(bg, f.root, "ben", "return")
	if exitOf(err) != exitcode.ExitUnavailable || !strings.Contains(err.Error(), "could not read HEAD") {
		t.Fatalf("want exit 5 naming HEAD: %v", err)
	}
}

// ---- the shared release-slot sequence ----------------------------------------

// Return and Reclaim run one sequence (giveBackSteps). A failure mid-sequence
// compensates: the claim and the in-progress state come back, and the registry
// (which binds the issue until the last step) agrees with the tracker.
func TestReleaseSlotFailureCompensatesForBothVerbs(t *testing.T) {
	verbs := map[string]func(f *moveFx) error{
		"return": func(f *moveFx) error { _, err := f.ret("ben", "stuck", nil); return err },
		"reclaim": func(f *moveFx) error {
			f.agents()
			rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben") })
			_, err := f.reclaim("ben", nil)
			return err
		},
	}
	for name, run := range verbs {
		t.Run(name+" state reset fails", func(t *testing.T) {
			f := newMoveFx(t)
			f.be.failState = errors.New("tracker down")
			if err := run(f); exitOf(err) != exitcode.ExitUnavailable {
				t.Fatalf("a tracker failure is exit 5: %v", err)
			}
			if f.be.claims["12"] != "ben@1" || f.be.bstates["12"] != "in-progress" || f.slot("ben").Task() != "12" {
				t.Errorf("claim, state and registry must agree: %v %v %v", f.be.claims, f.be.bstates, f.slot("ben"))
			}
		})
		t.Run(name+" freeing the slot fails", func(t *testing.T) {
			f := newMoveFx(t)
			r := slotRelease{cause: releaseReason(name), root: f.root, be: f.be, slot: "ben", id: "12", verb: name, round: 1, reason: "x",
				claimID: "ben@1", tolerate: tolerateMissing(new([]string), "12")}
			steps := f.env.giveBackSteps(bg, r, &released{})
			last := len(steps) - 1 // the failure lands where freeing the slot would
			steps[last] = step{name: "boom", do: func() error { return errors.New("boom") }}
			if err := runSteps(steps); err == nil || strings.Contains(err.Error(), "rollback incomplete") {
				t.Fatalf("the failure rolls back cleanly: %v", err)
			}
			if f.be.claims["12"] != "ben@1" || f.be.bstates["12"] != "in-progress" || f.slot("ben").Task() != "12" {
				t.Errorf("claim, state and registry must agree: %v %v %v", f.be.claims, f.be.bstates, f.slot("ben"))
			}
		})
	}
}

// The two deliberate differences: only Reclaim sweeps claims the registry lost,
// and only Reclaim drops the handle and the port block (its worker is gone).
func TestReturnAndReclaimDifferOnPortBlockAndClaimSweepOnPurpose(t *testing.T) {
	prep := func(f *moveFx) {
		rawSlot(f.root, "ben", func(s *jsonx.Object) { s.Set("handle", "w1:ben"); s.Set("portBase", 20000); s.Set("portBlock", 100) })
		f.be.more = map[string][]string{"12": {"ben@9"}} // a stray claim the registry does not know
	}
	f := newMoveFx(t)
	prep(f)
	if _, err := f.ret("ben", "x", nil); err != nil {
		t.Fatal(err)
	}
	if s := f.slot("ben"); s.Handle() != "w1:ben" || s.PortBase() != 20000 || s.PortBlock() != 100 {
		t.Errorf("return keeps the handle and the port block: %v", s)
	}
	if len(f.be.held("12")) != 1 {
		t.Errorf("return releases only the recorded claim: %v", f.be.held("12"))
	}

	f = newMoveFx(t)
	prep(f)
	f.agents()
	if _, err := f.reclaim("ben", nil); err != nil {
		t.Fatal(err)
	}
	if s := f.slot("ben"); s.Handle() != "" || s.PortBase() != 0 || s.PortBlock() != 0 {
		t.Errorf("reclaim drops the handle and the port block: %v", s)
	}
	if len(f.be.held("12")) != 0 {
		t.Errorf("reclaim sweeps every claim of the slot: %v", f.be.held("12"))
	}
}

func (k *killHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(k) }

func (l labelKillHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(l) }

func TestTransferCapReasonIsValidatedAndLedgered(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", "dana", func(o *TransferOpts) { o.CapReason = "ambiguous-criteria" }); err == nil || !strings.Contains(err.Error(), "--to human") {
		t.Fatalf("ambiguous-criteria to a slot: %v", err)
	}
	if _, err := f.transfer("12", HumanTarget, func(o *TransferOpts) { o.CapReason = "tier" }); err == nil || !strings.Contains(err.Error(), "--to <slot>") {
		t.Fatalf("tier to the human: %v", err)
	}
	if _, err := f.transfer("12", HumanTarget, func(o *TransferOpts) { o.CapReason = "weak" }); err == nil || !strings.Contains(err.Error(), "--cap-reason must be") {
		t.Fatalf("unknown reason: %v", err)
	}
	es, _ := ledger.Load(f.root)
	for _, e := range es {
		if e.Kind == ledger.KindTransfer {
			t.Fatalf("a refused transfer writes no row: %+v", e)
		}
	}
	if _, err := f.transfer("12", HumanTarget, func(o *TransferOpts) { o.Note = "audit"; o.CapReason = "ambiguous-criteria" }); err != nil {
		t.Fatal(err)
	}
	es, _ = ledger.Load(f.root)
	var got string
	for _, e := range es {
		if e.Kind == ledger.KindTransfer {
			got = e.CapReason()
		}
	}
	if got != "ambiguous-criteria" {
		t.Errorf("capReason = %q, want ambiguous-criteria; rows %+v", got, es)
	}
}

func TestTransferTierCapReasonLandsInTheLedgerForASlot(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round.Models = map[string]map[string]string{"claude": {"light": "haiku", "standard": "sonnet", "heavy": "opus"}}
	f.env.Round.Tier = "standard"
	if _, err := f.transfer("12", "dana", func(o *TransferOpts) { o.Tier = "heavy"; o.TierReason = "bounced 3 times"; o.CapReason = "tier" }); err != nil {
		t.Fatal(err)
	}
	es, _ := ledger.Load(f.root)
	var got string
	for _, e := range es {
		if e.Kind == ledger.KindTransfer {
			got = e.CapReason()
		}
	}
	if got != "tier" {
		t.Errorf("capReason = %q, want tier; rows %+v", got, es)
	}
}

// Transfer reads the round settings and the lease holder from the Env alone:
// the opts carry intent only, so a caller cannot fill one half and forget the other.
func TestTransferTakesSettingsAndHolderFromEnv(t *testing.T) {
	f := newMoveFx(t)
	f.env.Round, f.env.HolderPID = f.set, 100
	res, err := f.env.Transfer(bg, f.root, f.be, TransferOpts{Issue: "12", To: "dana"})
	if err != nil {
		t.Fatalf("transfer with only the env populated: %v", err)
	}
	if res.To != "dana" {
		t.Errorf("moved to %q, want dana", res.To)
	}
	f.env.HolderPID = 999
	if _, err := f.env.Transfer(bg, f.root, f.be, TransferOpts{Issue: "12", To: "ben"}); blockedBy(t, err) != blockedby.NoRound {
		t.Errorf("a holder pid that holds no lease must refuse: %v", err)
	}
}

// A round.* key that failed to load refuses Transfer as a usage error before
// any slot, claim or branch moves.
func TestTransferRefusesOnRoundErr(t *testing.T) {
	f := newMoveFx(t)
	f.env.RoundErr = errors.New(`round.stallMinutes must be an integer (got "soon")`)
	_, err := f.env.Transfer(bg, f.root, f.be, TransferOpts{Issue: "12", To: "dana"})
	if exitOf(err) != exitcode.ExitUsage {
		t.Fatalf("exit %d for %v, want usage", exitOf(err), err)
	}
	if got := worker.LoadRegistryTolerant(f.root).Slot("ben").Task(); got != "12" {
		t.Errorf("ben holds %q after the refusal, want 12 untouched", got)
	}
}

func TestTransferBriefCarriesThePreflightLine(t *testing.T) {
	f := newMoveFx(t)
	f.host.sent = ""
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Pre-flight before `rota worker done`:", "base and on your branch", "--outcome partial", "not run: merge-only by rule"} {
		if !strings.Contains(f.host.sent, want) {
			t.Errorf("brief lacks %q:\n%s", want, f.host.sent)
		}
	}
}

// #2058: a slot whose latest event is a done report is waiting on the
// orchestrator; it is not stalled however long the review takes.
func TestReconcileDoneEventIsNotStalled(t *testing.T) {
	f := newMoveFx(t)
	f.agents("ben")
	at := f.now.Add(-45 * time.Minute).UTC().Format(time.RFC3339)
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("handle", "w1:ben")
		s.Set("activeAt", at)
	})
	f.now = f.now.Add(2 * time.Hour)
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetEvent(worker.EventDone, "done", at) }); err != nil {
		t.Fatal(err)
	}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Errorf("a slot that reported done is not stalled: %+v", rep.Findings)
	}
}

// A done slot is waiting on review, not stalled: its PR is open and nothing
// moves until the orchestrator reviews it (#3309).
func TestReconcileDoneSlotAwaitingReviewIsNotStalled(t *testing.T) {
	f := newMoveFx(t)
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		return []host.Agent{{Tab: "w1:ben", Name: "ben", Cwd: f.wt("ben"), Status: host.AgentStatus{State: "done"}}}, nil
	}
	rawSlot(f.root, "ben", func(s *jsonx.Object) {
		s.Set("handle", "w1:ben")
		s.Set("state", "done")
		s.Set("activeAt", f.now.Add(-45*time.Minute).UTC().Format(time.RFC3339))
	})
	f.now = f.now.Add(2 * time.Hour)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if hasKind(kinds(rep.Findings)["ben"], StalledSlot) {
		t.Errorf("a done slot is waiting on review, not stalled: %+v", rep.Findings)
	}
}
