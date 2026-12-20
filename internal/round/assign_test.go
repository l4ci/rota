package round

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotastatetest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// hostFake is a tmux host that accepts everything.
type hostFake struct {
	spawned []string
	launch  string
	sent    string
	sents   []string // every brief sent, in order
	// name is the host's name; "" is tmux.
	name  host.Kind
	env   []string // the Env of the last spawn
	swept []string // worktrees whose shell panes were swept
	// sendErr, when set, is what Send returns after recording the brief.
	sendErr error
	capture string
	status  string
}

func (h *hostFake) Kind() host.Kind {
	if h.name != "" {
		return h.name
	}
	return host.Tmux
}

func (h *hostFake) Capabilities() host.Capabilities { return host.CapabilitiesOf(h) }
func (h *hostFake) Require() error                  { return nil }
func (h *hostFake) InSession() bool                 { return true }
func (h *hostFake) Where() string                   { return "main" }
func (h *hostFake) Spawn(_ context.Context, o host.SpawnOpts) (string, error) {
	h.spawned = append(h.spawned, o.Slot+" "+o.Cwd)
	h.launch = o.Launch
	h.env = o.Env
	return "w1:t1", nil
}
func (h *hostFake) Send(_ context.Context, slot, handle, file string) error {
	b, _ := os.ReadFile(file)
	h.sent = string(b)
	h.sents = append(h.sents, h.sent)
	return h.sendErr
}
func (h *hostFake) ReadPane(context.Context, string, string, int) (host.PaneRead, error) {
	return host.PaneRead{Text: h.capture, History: true, Unwrapped: true}, nil
}
func (h *hostFake) Status(context.Context, string, string) host.AgentStatus {
	return host.AgentStatus{State: h.status}
}
func (h *hostFake) Kill(context.Context, string, string) error { return nil }

// configLabels is the label fields of an Env a test builds by hand: the config
// defaults, as defaultRoundEnv loads them, in Label, NeedsHuman, NeedsReview,
// SupportLabel order.
func configLabels() (label, needsHuman, needsReview, support string) {
	return config.Label(nil, "inProgress"), config.Label(nil, "needsHuman"), config.Label(nil, "needsReview"), "machine:mac"
}

type assignFixture struct {
	root string
	env  Env
	be   *fakeRemote
	host *hostFake
	set  roundcfg.Settings
	ws   worker.Env // what env.Worker was built from; change it with wire
}

// wire changes a seam of the worker the fixture's env runs against by building
// a new Worker from the changed worker.Env, never by reaching into the old one.
func (f *assignFixture) wire(mod func(*worker.Env)) {
	mod(&f.ws)
	f.env = f.env.WithWorkerEnv(f.ws)
}

func newAssignFixture(t *testing.T) *assignFixture {
	t.Helper()
	root := newRepo(t, nil)
	milestoneDoc(t, root, "M01", "active")
	if err := os.MkdirAll(filepath.Join(root, "skills", "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "references", "worker-contract.md"), []byte("contract"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := &hostFake{}
	f := &assignFixture{root: root, host: h}
	f.env = (Env{Git: git.Exec, Base: "main", Lease: fakeLease("h", 100)}).WithWorkerEnv(worker.Env{Getenv: noEnv, Config: diskConfig})
	f.env.Label, f.env.NeedsHuman, f.env.NeedsReview, f.env.SupportLabel = configLabels()
	f.ws = worker.Env{Config: diskConfig, Git: git.Exec, NewHost: func(host.Kind) host.Host { return h },
		Sleep: func(time.Duration) {}, Now: time.Now, Getenv: noEnv}
	f.env = f.env.WithWorkerEnv(f.ws)
	fb := &fakeRemote{msRoot: root}
	fb.add("12", "Add the round assign verb now please", "M01", false, "## Acceptance\n- [ ] works\n\nedits internal/cli/round.go")
	fb.add("13", "Second issue", "M01", false, "## Acceptance\n- [ ] ok\n\nalso edits internal/cli/round.go")
	fb.add("14", "No criteria", "M01", false, "")
	fb.ready = map[string][]string{"14": {"no acceptance criteria in the issue body", "no design or plan note"}}
	f.be = fb
	f.set, _ = roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), os.TempDir()))
	f.env.Round, f.env.HolderPID = f.set, 100
	if _, err := f.env.Start(bg, root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *assignFixture) assign(id, agent string, mod func(*AssignOpts)) (Assigned, error) {
	o := AssignOpts{ID: id, Agent: agent}
	if mod != nil {
		mod(&o)
	}
	return f.env.Assign(bg, f.root, f.be, o)
}

func blockedBy(t *testing.T, err error) string {
	t.Helper()
	var b *BlockedError
	if !errors.As(err, &b) {
		t.Fatalf("want a BlockedError, got %v", err)
	}
	return b.By
}

func TestAssignMarksResetsAndDispatches(t *testing.T) {
	f := newAssignFixture(t)
	wt := filepath.Join(f.root, ".worktrees", "ben")
	gitIn(t, wt, "config", "--worktree", "--unset", "core.hooksPath")
	res, err := f.assign("12", "", func(o *AssignOpts) {
		o.Siblings = []string{"13"}
		o.SettledAnswers = "m: use the lease"
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent != "ben" || res.Branch != "ben/12-add-the-round-assign-verb" || !res.Dispatched || !res.Ready() {
		t.Fatalf("%+v", res)
	}
	if f.be.claims["12"] != "ben@1" || f.be.bstates["12"] != "in-progress" || len(f.be.notes) != 0 {
		t.Errorf("claim, state and comment: %+v %+v %v", f.be.claims, f.be.bstates, f.be.notes)
	}
	hooks := gitIn(t, wt, "config", "--worktree", "--get", "core.hooksPath")
	if _, err := os.Stat(filepath.Join(hooks, "pre-push")); err != nil {
		t.Fatalf("assign did not restore worker hook: %v", err)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.Task() != "12" || s.ClaimID() != "ben@1" || s.Branch() != res.Branch || s.State() != "busy" {
		t.Errorf("slot: %v", s)
	}
	gres, _ := git.Exec(bg, filepath.Join(f.root, ".worktrees", "ben"), "symbolic-ref", "--short", "HEAD")
	out := gres.Stdout
	if strings.TrimSpace(out) != res.Branch {
		t.Errorf("worktree must sit on the issue branch, not %q", out)
	}
	for _, want := range []string{"<rota-relay round=\"1\" from=\"orchestrator\">", "\n</rota-relay>", "You are ben", "contract", "issue 12", "Dispute the ticket", "ben/12-", "Sibling issues running now: 13", "Settled answers (verbatim; cite them under ## Approvals as `settled in brief: <what>`, never as an orchestrator relay):\n\nm: use the lease"} {
		if !strings.Contains(f.host.sent, want) {
			t.Errorf("brief lacks %q:\n%s", want, f.host.sent)
		}
	}
}

func TestAssignRefusals(t *testing.T) {
	f := newAssignFixture(t)

	_, err := f.assign("14", "ben", nil)
	if by := blockedBy(t, err); by != blockedby.NotReady || !strings.Contains(err.Error(), "criteria") {
		t.Errorf("no criteria: %v", err)
	}
	if len(f.be.claims) != 0 || len(f.be.bstates) != 0 || len(f.host.spawned) != 0 {
		t.Fatalf("a refused assign must touch nothing: %+v %+v %v", f.be.claims, f.be.bstates, f.host.spawned)
	}

	f.env.Round.Roster = []string{"zed"}
	if _, err := f.assign("12", "ben", nil); err == nil {
		t.Error("an agent outside the roster must be refused")
	}
	f.env.Round = f.set
	var we *exitcode.Error
	if _, err := f.assign("12", "zed", nil); !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
		t.Errorf("--agent outside the roster is usage: %v", err)
	}

	f.env.HolderPID = 999
	if _, err := f.assign("12", "ben", nil); blockedBy(t, err) != blockedby.NoRound {
		t.Errorf("a process without the lease: %v", err)
	}
	f.env.HolderPID = 100

	f.be.claimedBy = "dana@1"
	if _, err := f.assign("12", "ben", nil); blockedBy(t, err) != blockedby.Claimed || !strings.Contains(err.Error(), "dana@1") {
		t.Errorf("claimed elsewhere: %v", err)
	}
	f.be.claimedBy = ""

	f.env.Round.Brief = filepath.Join(f.root, "nope.md")
	if _, err := f.assign("12", "ben", nil); blockedBy(t, err) != blockedby.BriefMissing {
		t.Errorf("missing brief: %v", err)
	}
	f.env.Round = f.set
	if len(f.be.claims) != 0 || len(f.be.bstates) != 0 {
		t.Fatalf("brief check comes before any marking: %+v", f.be.claims)
	}
}

// A gate or train holding the land lock refuses assign (and transfer, below):
// switching a slot worktree's branch would trip the gate's checkout guard.
func holdLandLock(t *testing.T, root string, fn func()) {
	t.Helper()
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := fsio.Locked(rotastate.File(cd, "land"), 0, func() error { fn(); return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestAssignRefusedWhileGateHoldsLandLock(t *testing.T) {
	f := newAssignFixture(t)
	holdLandLock(t, f.root, func() {
		_, err := f.assign("12", "ben", nil)
		if by := blockedBy(t, err); by != landing.GateRunning || !strings.Contains(err.Error(), "exits") {
			t.Errorf("lock held: %v", err)
		}
		if len(f.be.claims) != 0 || len(f.be.bstates) != 0 || len(f.host.spawned) != 0 {
			t.Errorf("a refused assign must touch nothing: %+v %+v %v", f.be.claims, f.be.bstates, f.host.spawned)
		}
	})
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatalf("lock released: %v", err)
	}
}

func TestAssignOverlapAndAcceptOverlap(t *testing.T) {
	f := newAssignFixture(t)
	// A tracked file both issues name.
	os.MkdirAll(filepath.Join(f.root, "internal", "cli"), 0o755)
	os.WriteFile(filepath.Join(f.root, "internal", "cli", "round.go"), []byte("x"), 0o644)
	gittest.Run(t, f.root, "add", "internal/cli/round.go")
	gittest.Run(t, f.root, "commit", "-q", "-m", "round.go")
	// ben re-provisioned off the new main so both slots see it.
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	_, err := f.assign("13", "dana", nil)
	if by := blockedBy(t, err); by != blockedby.Overlap {
		t.Fatalf("13 overlaps 12: %v", err)
	}
	var b *BlockedError
	errors.As(err, &b)
	if len(b.Readiness.Overlaps) != 1 || b.Readiness.Overlaps[0].Slot != "ben" {
		t.Errorf("overlap must name the holder: %+v", b.Readiness.Overlaps)
	}
	res, err := f.assign("13", "dana", func(o *AssignOpts) { o.AcceptOverlap = true })
	if err != nil || !res.Dispatched || len(res.Overlaps) != 1 {
		t.Fatalf("accepted overlap still assigns and stays listed: %v %+v", err, res)
	}
}

// round.scopeOverlap reaches Assign: a scope-only clash warns by default and
// fails like a path clash under block; --accept-overlap skips it.
func TestAssignScopeOverlapBlock(t *testing.T) {
	f := newAssignFixture(t)
	f.be.add("30", "Holder", "M01", false, "## Acceptance\n- [ ] x\n\n## Touches\n- POST /items\n")
	f.be.add("31", "Candidate", "M01", false, "## Acceptance\n- [ ] x\n\n## Touches\n- post /items\n")
	if _, err := f.assign("30", "ben", nil); err != nil {
		t.Fatal(err)
	}
	res, err := f.assign("31", "dana", func(o *AssignOpts) { o.CheckOnly = true })
	if err != nil || !res.Ready() || len(res.Overlaps) != 1 {
		t.Fatalf("warn lists the clash and stays ready: %v %+v", err, res)
	}
	f.env.Round.BlockScopeOverlap = true
	_, err = f.assign("31", "dana", nil)
	if by := blockedBy(t, err); by != blockedby.Overlap {
		t.Fatalf("block mode refuses a scope-only clash: %v", err)
	}
	var b *BlockedError
	errors.As(err, &b)
	if len(b.Readiness.Overlaps) != 1 || len(b.Readiness.Overlaps[0].Scopes) != 1 || len(b.Readiness.Overlaps[0].Paths) != 0 {
		t.Errorf("scope-only overlap: %+v", b.Readiness.Overlaps)
	}
	res, err = f.assign("31", "dana", func(o *AssignOpts) { o.AcceptOverlap = true })
	if err != nil || !res.Dispatched {
		t.Fatalf("--accept-overlap skips the scope clash: %v %+v", err, res)
	}
}

func TestAssignSlotBusyAndFreeSlot(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("13", "ben", nil); blockedBy(t, err) != blockedby.SlotBusy {
		t.Errorf("ben holds 12: %v", err)
	}
	// No --agent: the next idle roster slot, in roster order.
	res, err := f.assign("13", "", func(o *AssignOpts) { o.AcceptOverlap = true })
	if err != nil || res.Agent != "dana" {
		t.Fatalf("first idle slot is dana: %v %+v", err, res)
	}
	f.be.add("15", "Third", "M01", false, "## Acceptance\n- [ ] x")
	if _, err := f.assign("15", "", nil); blockedBy(t, err) != blockedby.NoFreeSlot {
		t.Errorf("both slots busy: %v", err)
	} else if _, err := f.assign("15", "", nil); strings.Contains(err.Error(), "not provisioned") {
		t.Errorf("an all-busy round is not unprovisioned: %v", err)
	}
}

// A reaped roster slot is gone, not busy: the refusal says so and names pool init.
func TestAssignNoFreeSlotNamesUnprovisionedRosterSlots(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.ws.Reap(f.root, []string{"ben", "dana"}, false); err != nil {
		t.Fatal(err)
	}
	_, err := f.assign("12", "", nil)
	if blockedBy(t, err) != blockedby.NoFreeSlot {
		t.Fatalf("want no free slot: %v", err)
	}
	for _, want := range []string{"not provisioned", "ben, dana", "rota round start"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
	for _, bad := range []string{"busy", "<base>", "pool init"} {
		if strings.Contains(err.Error(), bad) {
			t.Errorf("message contains %q: %v", bad, err)
		}
	}
}

// With one active slot reaped and the other busy, both facts are stated.
func TestAssignNoFreeSlotMixesUnprovisionedAndBusy(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ws.Reap(f.root, []string{"dana"}, false); err != nil {
		t.Fatal(err)
	}
	_, err := f.assign("13", "", func(o *AssignOpts) { o.AcceptOverlap = true })
	if blockedBy(t, err) != blockedby.NoFreeSlot {
		t.Fatalf("want no free slot: %v", err)
	}
	for _, want := range []string{"not provisioned", "dana", "the other slots are busy"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message lacks %q: %v", want, err)
		}
	}
}

// A second assign whose plan saw the slot idle, run after a first one filled
// it, is refused instead of overwriting the first's binding (#2070).
func TestAssignRacingOnOneSlotRefusesTheLaterWriter(t *testing.T) {
	f := newAssignFixture(t)
	fb := f.be
	fired := false
	var first Assigned
	var firstErr error
	fb.onReady = func(ref string) {
		if ref != "13" || fired {
			return
		}
		fired = true
		first, firstErr = f.assign("12", "ben", nil)
	}
	later, err := f.assign("13", "ben", func(o *AssignOpts) { o.AcceptOverlap = true })
	if !fired || firstErr != nil || !first.Dispatched {
		t.Fatalf("first assign: fired=%v dispatched=%v err=%v", fired, first.Dispatched, firstErr)
	}
	winners := 1
	if err == nil {
		winners++
	}
	claims := len(fb.held("12")) + len(fb.held("13"))
	f.env.Board, f.env.Forge = fb, fb.asForge()
	fb.labels = map[int][]string{}
	for id, state := range fb.bstates {
		if state == "in-progress" {
			n, _ := strconv.Atoi(id)
			fb.labels[n] = []string{f.env.Label}
		}
	}
	f.env.HostName = host.Tmux
	f.env.Snapshot = func(context.Context) ([]host.Agent, error) {
		var agents []host.Agent
		for _, spawn := range f.host.spawned {
			name, cwd, _ := strings.Cut(spawn, " ")
			agents = append(agents, host.Agent{Name: name, Cwd: cwd, Tab: "w1:t1"})
		}
		return agents, nil
	}
	out, reconcileErr := f.env.Reconcile(bg, f.root, false)
	if reconcileErr != nil {
		t.Fatal(reconcileErr)
	}
	if len(out.Report.Unavailable) != 0 {
		t.Fatalf("reconcile sources unavailable: %v", out.Report.Unavailable)
	}
	bad := map[string]int{ClaimMismatch: 0, LabelOrphan: 0, UnclaimedTab: 0}
	for _, finding := range out.Drift {
		if _, ok := bad[finding.Kind]; ok {
			bad[finding.Kind]++
		}
	}
	t.Logf("race measurements: successful assigns=%d open claims=%d claim-mismatch=%d label-orphan=%d unclaimed-tab=%d", winners, claims, bad[ClaimMismatch], bad[LabelOrphan], bad[UnclaimedTab])
	if winners != 1 || claims != 1 || len(f.host.spawned) != 1 || later.Dispatched {
		t.Errorf("want one winner, claim and live agent: winners=%d claims=%d agents=%d later dispatched=%v", winners, claims, len(f.host.spawned), later.Dispatched)
	}
	for kind, count := range bad {
		if count != 0 {
			t.Errorf("reconcile reports %d %s findings: %+v", count, kind, out.Drift)
		}
	}
	if blockedBy(t, err) != blockedby.SlotBusy {
		t.Fatalf("the later writer must be refused as slot-busy: %v", err)
	}
	reg := worker.LoadRegistryTolerant(f.root)
	if got := reg.Slot("ben").HeldID(); got != "12" {
		t.Errorf("ben holds %q, want 12", got)
	}
	if h := fb.held("13"); len(h) != 0 {
		t.Errorf("the refused assign left claims on 13: %v", h)
	}
}

func TestAssignRollbackNonNormalizedItemID(t *testing.T) {
	for _, id := range []string{"#12", "b07"} {
		t.Run(id, func(t *testing.T) {
			f := newAssignFixture(t)
			key := strings.ToUpper(strings.TrimPrefix(id, "#"))
			f.be.add(key, "Rollback reservation", "M01", false, "## Acceptance\n- [ ] works")
			f.be.items[key].ID = id
			boom := errors.New("label write failed")
			f.be.failState = boom
			if _, err := f.assign(key, "ben", nil); !errors.Is(err, boom) {
				t.Fatalf("want label write failure, got %v", err)
			}
			if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.HeldID() != "" || s.ClaimID() != "" {
				t.Errorf("failed assign left slot reserved: task=%q claim=%q", s.Task(), s.ClaimID())
			}
			if len(f.be.claims) != 0 {
				t.Errorf("failed assign left claims: %v", f.be.claims)
			}
		})
	}
}

func TestReleaseReservedNonNormalizedTaskID(t *testing.T) {
	for _, id := range []string{"#12", "b07"} {
		t.Run(id, func(t *testing.T) {
			f := newAssignFixture(t)
			if held, ok, err := worker.ReserveSlot(f.root, "ben", id); err != nil || !ok {
				t.Fatalf("reserve: held=%q ok=%v err=%v", held, ok, err)
			}
			if err := worker.ReleaseReserved(f.root, "ben", id); err != nil {
				t.Fatal(err)
			}
			if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.HeldID() != "" {
				t.Errorf("released reservation still holds %q", s.HeldID())
			}
		})
	}
}

func TestAssignBatchCap(t *testing.T) {
	f := newAssignFixture(t)
	f.be.add("15", "Third", "M01", false, "## Acceptance\n- [ ] x")
	f.env.Round.Batch = 1
	batch := func(o *AssignOpts) { o.AcceptOverlap = true }
	if _, err := f.assign("12", "ben", batch); err != nil {
		t.Fatalf("under the cap: %v", err)
	}
	_, err := f.assign("13", "dana", batch)
	if by := blockedBy(t, err); by != blockedby.Batch {
		t.Fatalf("one open of batch 1 refuses the next: %v", err)
	}
	var b *BlockedError
	errors.As(err, &b)
	if b.Batch != 1 || b.Open != 1 {
		t.Errorf("data: batch %d open %d", b.Batch, b.Open)
	}
	if _, err := f.assign("13", "dana", func(o *AssignOpts) { batch(o); o.AcceptBatch = true }); err != nil {
		t.Fatalf("--accept-batch overrides one call: %v", err)
	}
	// Unset is no limit.
	f.env.Round = f.set
	if _, err := f.assign("15", "", func(o *AssignOpts) { o.AcceptOverlap = true }); blockedBy(t, err) == blockedby.Batch {
		t.Errorf("batch 0 never refuses: %v", err)
	}
}

func TestAssignBatchNeverRefusesAResume(t *testing.T) {
	f := newAssignFixture(t)
	f.env.Round.Batch = 1
	batch := func(o *AssignOpts) { o.AcceptOverlap = true }
	if _, err := f.assign("12", "ben", batch); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("13", "dana", func(o *AssignOpts) { batch(o); o.AcceptBatch = true }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("13", "dana", batch); err != nil {
		t.Fatalf("repeating an assignment the slot already holds is a resume: %v", err)
	}
	// --check-only reports readiness at the cap, and an unknown slot stays exit 3.
	if res, err := f.assign("13", "dana", func(o *AssignOpts) { batch(o); o.CheckOnly = true }); err != nil || !res.Ready() {
		t.Fatalf("check-only is not a batch refusal: %v %+v", err, res)
	}
	if _, err := f.assign("13", "nobody", batch); err == nil || errors.As(err, new(*BlockedError)) {
		t.Fatalf("an unknown slot is not a batch refusal: %v", err)
	}
}

func TestAssignBatchIgnoresLandedItems(t *testing.T) {
	f := newAssignFixture(t)
	f.env.Round.Batch = 1
	batch := func(o *AssignOpts) { o.AcceptOverlap = true }
	if _, err := f.assign("12", "ben", batch); err != nil {
		t.Fatal(err)
	}
	f.be.items["12"].Closed = true // merged
	if _, err := f.assign("13", "dana", batch); err != nil {
		t.Fatalf("a closed item no longer counts: %v", err)
	}
}

func TestAssignCheckOnlyWritesNothing(t *testing.T) {
	f := newAssignFixture(t)
	res, err := f.assign("12", "", func(o *AssignOpts) { o.CheckOnly = true })
	if err != nil || !res.Ready() || res.Dispatched {
		t.Fatalf("%v %+v", err, res)
	}
	res, err = f.assign("14", "", func(o *AssignOpts) { o.CheckOnly = true })
	if err != nil || res.Ready() {
		t.Fatalf("not ready is an answer, not an error: %v %+v", err, res)
	}
	if len(f.be.claims) != 0 || len(f.be.bstates) != 0 || len(f.be.notes) != 0 || f.host.sent != "" {
		t.Fatal("--check-only must write nothing")
	}
}

func TestAssignResumesWithoutDuplicatingTheComment(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	claim := f.be.claims["12"]
	if _, err := f.be.AddComment("12", "finding", "answer"); err != nil {
		t.Fatal(err)
	}
	res, err := f.assign("12", "", nil) // no --agent: finds the slot already holding it
	if err != nil || res.Agent != "ben" || !res.Dispatched {
		t.Fatalf("resume: %v %+v", err, res)
	}
	if len(f.be.notes) != 1 || f.be.notes[0] != "12: answer" {
		t.Errorf("a resumed assign must not comment twice: %v", f.be.notes)
	}
	if f.be.claims["12"] != claim {
		t.Fatal("resume replaced the original claim")
	}
	if fresh, err := findingForSlot(f.be, "12", worker.LoadRegistryTolerant(f.root).Slot("ben")); err != nil || !fresh {
		t.Fatalf("resume lost finding freshness: %v %v", fresh, err)
	}
}

func TestAssignDispatchFailureKeepsTheMarks(t *testing.T) {
	f := newAssignFixture(t)
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return &failingHost{hostFake: f.host} } })
	_, err := f.assign("12", "ben", nil)
	if err == nil {
		t.Fatal("dispatch failure must surface")
	}
	if f.be.claims["12"] == "" || f.be.bstates["12"] != "in-progress" {
		t.Errorf("a failure at dispatch keeps claim and state: %+v %+v", f.be.claims, f.be.bstates)
	}
}

// The retry of a failed dispatch resumes the claim the failed attempt wrote,
// even when the registry round moved on in between (the claim id carries it).
func TestAssignRetryAfterDispatchFailureResumesItsOwnClaim(t *testing.T) {
	f := newAssignFixture(t)
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return &failingHost{hostFake: f.host} } })
	if _, err := f.assign("12", "ben", nil); err == nil {
		t.Fatal("dispatch failure must surface")
	}
	first := f.be.claims["12"]
	if err := worker.Update(f.root, func(d *worker.Doc) { d.SetRound(7) }); err != nil {
		t.Fatal(err)
	}
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return f.host } })
	res, err := f.assign("12", "ben", nil)
	if err != nil || !res.Dispatched {
		t.Fatalf("retry must resume its own claim: %v %+v", err, res)
	}
	if got := f.be.claims["12"]; got != first || len(f.be.more["12"]) != 0 {
		t.Errorf("claim after retry %q (more %v), want the first %q alone", got, f.be.more["12"], first)
	}
}

// A failed dispatch leaves the slot idle on both paths (transfer's twin asserts
// the same), so the repeated call knows nothing was delivered.
func TestAssignDispatchFailureMarksTheSlotIdle(t *testing.T) {
	f := newAssignFixture(t)
	f.wire(func(w *worker.Env) { w.NewHost = func(host.Kind) host.Host { return &failingHost{hostFake: f.host} } })
	if _, err := f.assign("12", "ben", nil); err == nil {
		t.Fatal("dispatch failure must surface")
	}
	if st := worker.LoadRegistryTolerant(f.root).Slot("ben").State(); st != "idle" {
		t.Errorf("slot state after a failed dispatch: %q", st)
	}
}

type failingHost struct{ *hostFake }

func (f *failingHost) Send(context.Context, string, string, string) error {
	return errors.New("pane refused input")
}

func TestAssignUndoesWhenNothingWasSent(t *testing.T) {
	f := newAssignFixture(t)
	// Dirty worktree: the reset guard refuses before any dispatch.
	wt := filepath.Join(f.root, ".worktrees", "ben")
	os.WriteFile(filepath.Join(wt, "scratch.txt"), []byte("wip"), 0o644)
	_, err := f.assign("12", "ben", nil)
	if blockedBy(t, err) != blockedby.SlotBusy {
		t.Fatalf("a slot holding work is busy: %v", err)
	}
	if len(f.be.claims) != 0 || len(f.be.bstates) != 0 {
		t.Errorf("a failure before dispatch undoes claim and state: %+v %+v", f.be.claims, f.be.bstates)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() != "" || s.ClaimID() != "" {
		t.Errorf("and the slot: %v", s)
	}
}

func (f *assignFixture) config(t *testing.T, cfg string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.root, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := roundcfg.FromConfig(config.Load(cfgdir.OSEnv(), f.root))
	if err != nil {
		t.Fatal(err)
	}
	f.set, f.env.Round = set, set
	// The round recorded its host at start, before this config; the registry
	// wins, so a config that names a host re-records it, as a new round would.
	if dv, _ := config.Lookup(config.Load(cfgdir.OSEnv(), f.root), "round.dispatch"); dv == "herdr" || dv == "tmux" {
		d := dv.(string)
		if err := worker.Update(f.root, func(doc *worker.Doc) { doc.SetHost(host.KindOf(d)) }); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAssignDefaultTierStartsTheWorkerOnItsModel(t *testing.T) {
	f := newAssignFixture(t)
	res, err := f.assign("12", "ben", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != harness.Claude || res.Tier != "standard" || res.Model != "sonnet" || res.TierReason != "" {
		t.Fatalf("%+v", res)
	}
	if !strings.Contains(f.host.launch, "--model sonnet") {
		t.Errorf("the worker must launch on the standard model: %q", f.host.launch)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.Tier() != "standard" || s.Model() != "sonnet" || s.Kind() != harness.Claude {
		t.Errorf("slot fields: %v", s)
	}
	for _, want := range []string{"Your tier is standard (sonnet).", "claude): light = haiku, standard = sonnet, heavy = opus", "Worker tier: standard (sonnet)"} {
		if !strings.Contains(f.host.sent, want) {
			t.Errorf("brief lacks %q:\n%s", want, f.host.sent)
		}
	}
	rep, _ := f.env.Status(bg, f.root)
	for _, r := range rep.Rows {
		if r.Name == "ben" && (r.Tier != "standard" || r.Model != "sonnet" || r.Kind != harness.Claude) {
			t.Errorf("round status must show the tier: %+v", r)
		}
	}
}

func TestAssignStandardTierFollowsModelsWorker(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"tiers":{"claude":{"standard":"haiku-ish"}}}}`)
	res, err := f.assign("12", "ben", nil)
	if err != nil || res.Model != "haiku-ish" || !strings.Contains(f.host.launch, "--model haiku-ish") {
		t.Fatalf("one knob governs the standard model: %v %+v %q", err, res, f.host.launch)
	}
	g := newAssignFixture(t)
	g.config(t, `{"round":{"tiers":{"claude":{"standard":"explicit"}}}}`)
	if res, err := g.assign("12", "ben", nil); err != nil || res.Model != "explicit" {
		t.Fatalf("an explicit tier value wins: %v %+v", err, res)
	}
}

func TestAssignAboveDefaultNeedsAReasonAndRecordsIt(t *testing.T) {
	f := newAssignFixture(t)
	var we *exitcode.Error
	if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.Tier = "heavy" }); !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
		t.Fatalf("heavy above standard needs a reason: %v", err)
	}
	if len(f.be.claims) != 0 {
		t.Fatal("a usage error must mark nothing")
	}
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Tier = "heavy"; o.TierReason = "touches the lease protocol" })
	if err != nil || res.Tier != "heavy" || res.Model != "opus" || res.TierReason != "touches the lease protocol" {
		t.Fatalf("%v %+v", err, res)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.TierReason() != "touches the lease protocol" || !strings.Contains(f.host.launch, "--model opus") {
		t.Errorf("reason recorded and model applied: %v %q", s, f.host.launch)
	}
	if !strings.Contains(f.host.sent, "above the default standard: touches the lease protocol") || !strings.Contains(f.host.sent, "Worker tier: heavy (opus)") {
		t.Errorf("brief:\n%s", f.host.sent)
	}
}

func TestAssignBelowDefaultNeedsNoReason(t *testing.T) {
	f := newAssignFixture(t)
	if res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Tier = "light" }); err != nil || res.Model != "haiku" {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestAssignRejectsUnknownTier(t *testing.T) {
	f := newAssignFixture(t)
	var we *exitcode.Error
	if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.Tier = "ultra" }); !errors.As(err, &we) || we.Exit != exitcode.ExitUsage {
		t.Errorf("tier: %v", err)
	}
}

// codexRig stands in for codex and herdr: every call is logged, the version
// and login are scripted, and nothing real is reachable.
type codexRig struct {
	calls    []string
	version  string // `codex --version` stdout
	loggedIn bool
	noCodex  bool
	noFlag   string // a launch flag `codex --help` leaves out
	// badHomes are CODEX_HOME values whose `codex login status` fails, whatever loggedIn says.
	badHomes []string
}

// codexHelp is the `codex --help` the rig prints: every default launch flag.
const codexHelp = `Usage: codex [OPTIONS]

Options:
  -m, --model <MODEL>
      --dangerously-bypass-approvals-and-sandbox
      --dangerously-bypass-hook-trust
      --no-daemon
      --no-alt-screen
`

func (c *codexRig) install(f *assignFixture) {
	f.wire(func(w *worker.Env) {
		w.LookPath = func(n string) (string, error) {
			if n == harness.Codex && c.noCodex {
				return "", errors.New("not found")
			}
			return "/fake/" + n, nil
		}
	})
	f.wire(func(w *worker.Env) {
		w.Run = func(_ context.Context, name string, args, env []string) (host.Result, error) {
			c.calls = append(c.calls, strings.TrimPrefix(name, "/fake/")+" "+strings.Join(args, " ")+" | "+strings.Join(env, " "))
			switch strings.TrimPrefix(name, "/fake/") + " " + strings.Join(args, " ") {
			case "codex --version":
				return host.Result{Stdout: c.version}, nil
			case "codex --help":
				return host.Result{Stdout: strings.ReplaceAll(codexHelp, c.noFlag+"\n", "\n")}, nil
			case "codex login status":
				for _, bad := range c.badHomes {
					if slices.Contains(env, "CODEX_HOME="+bad) {
						return host.Result{Stderr: "Not logged in", ExitCode: 1}, nil
					}
				}
				if c.loggedIn {
					return host.Result{}, nil
				}
				return host.Result{Stderr: "Not logged in", ExitCode: 1}, nil
			case "herdr integration status":
				return host.Result{Stdout: "codex: not installed (/x)\n"}, nil
			}
			return host.Result{}, nil
		}
	})
}

const codexCfg = `{"round":{"dispatch":"herdr","tiers":{"codex":{"light":"c-l","standard":"c-s","heavy":"c-h"}}}}`

func TestAssignCodexResolvesAndStarts(t *testing.T) {
	f := newAssignFixture(t)
	codex := func(o *AssignOpts) { o.Kind = "codex" }
	f.config(t, codexCfg)
	rig := &codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}
	rig.install(f)
	f.host.name = "herdr"
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex"; o.CheckOnly = true })
	if err != nil || res.Kind != harness.Codex || res.Model != "c-s" || len(rig.calls) != 0 {
		t.Fatalf("check-only resolves the codex model and runs nothing: %v %+v %v", err, res, rig.calls)
	}
	res, err = f.assign("12", "ben", codex)
	if err != nil || !res.Dispatched || res.Kind != harness.Codex || res.Model != "c-s" {
		t.Fatalf("%v %+v", err, res)
	}
	if !strings.HasPrefix(f.host.launch, "codex -c 'projects={") || !strings.Contains(f.host.launch, "check_for_update_on_startup=false -c features.hooks=true ") || !strings.Contains(f.host.launch, " --model c-s ") || strings.Contains(f.host.launch, "{model}") {
		t.Errorf("launch = %q", f.host.launch)
	}
	for _, e := range f.host.env {
		if strings.HasPrefix(e, "CODEX_HOME=") || strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") {
			t.Errorf("the default home sets no account env: %q", e)
		}
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Kind() != harness.Codex {
		t.Errorf("the kind is recorded: %v", s)
	}
	// A slot's recorded kind is the default.
	g := newAssignFixture(t)
	g.config(t, codexCfg)
	gr := &codexRig{version: "codex-cli 0.159.2\n"} // not logged in
	gr.install(g)
	worker.UpdateSlot(g.root, "ben", func(s *worker.Slot) { s.Raw().Set("kind", "codex") })
	var we *exitcode.Error
	if _, err := g.assign("12", "ben", nil); !errors.As(err, &we) || we.Exit != exitcode.ExitUnavailable || !strings.Contains(we.Hint, "codex login") {
		t.Fatalf("the recorded kind is the default, and an unlogged slot is exit 5: %v", err)
	}
}

// the first round.harnesses entry is the project default: it beats a slot's stale kind,
// loses to --kind, and is what autopilot (which passes no kind) gets.
func TestAssignProjectWorkerKind(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"dispatch":"herdr","harnesses":["codex"],"tiers":{"codex":{"light":"c-l","standard":"c-s","heavy":"c-h"}}}}`)
	(&codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}).install(f)
	worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.Raw().Set("kind", "claude") })
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.CheckOnly = true })
	if err != nil || res.Kind != harness.Codex || res.KindSource != KindFromHarnesses || res.Model != "c-s" {
		t.Fatalf("the project default beats the slot's stale kind: %v %+v", err, res)
	}
	res, err = f.assign("12", "ben", func(o *AssignOpts) { o.CheckOnly = true; o.Kind = "claude" })
	if err != nil || res.Kind != harness.Claude || res.KindSource != KindFromFlag {
		t.Fatalf("--kind beats the project default: %v %+v", err, res)
	}
}

// An all-empty codex tier map is no model, not a refusal (#68): the default
// command drops --model and Codex picks its own. A custom round.commands.codex
// holding {model} has nothing to fill in, so it is refused before the claim.
// The unset map is no longer empty: it ships defaults (#953).
func TestAssignCodexWithoutTierMap(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"dispatch":"herdr","tiers":{"codex":{"light":"","standard":"","heavy":""}}}}`)
	rig := &codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}
	rig.install(f)
	f.host.name = "herdr"
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" })
	if err != nil || !res.Dispatched || res.Model != "" {
		t.Fatalf("an unset codex map dispatches with no model: %v %+v", err, res)
	}
	if !strings.HasPrefix(f.host.launch, "codex -c 'projects={") || !strings.Contains(f.host.launch, "hooks.UserPromptSubmit=") || !strings.Contains(f.host.launch, " --dangerously-bypass-approvals-and-sandbox ") || strings.Contains(f.host.launch, "--model") {
		t.Errorf("launch = %q", f.host.launch)
	}

	g := newAssignFixture(t)
	g.config(t, `{"round":{"dispatch":"herdr","commands":{"codex":"codex -m {model}"},"tiers":{"codex":{"light":"","standard":"","heavy":""}}}}`)
	gr := &codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}
	gr.install(g)
	g.host.name = "herdr"
	if _, err := g.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" }); blockedBy(t, err) != blockedby.NoTierMap {
		t.Fatalf("a custom {model} command with no map is refused: %v", err)
	}
	if len(gr.calls) != 0 || g.host.launch != "" {
		t.Errorf("the refusal runs nothing: %v %q", gr.calls, g.host.launch)
	}
}

// Every codex refusal happens before anything is marked, claimed or spawned.
func TestAssignCodexPreflightRefusesBeforeMarking(t *testing.T) {
	cases := map[string]struct {
		rig  codexRig
		cfg  string
		exit int
		by   string
		hint string
	}{
		"no codex":      {rig: codexRig{noCodex: true}, exit: exitcode.ExitUnavailable},
		"flag missing":  {rig: codexRig{version: "codex-cli 0.160.1\n", noFlag: "--no-daemon", loggedIn: true}, by: blockedby.CodexFlags},
		"not logged in": {rig: codexRig{version: "codex-cli 0.159.2\n"}, exit: exitcode.ExitUnavailable, hint: "codex login"},
		"tmux":          {rig: codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}, cfg: `{"round":{"tiers":{"codex":{"light":"a","standard":"b","heavy":"c"}}}}`, exit: exitcode.ExitUnavailable},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			if c.cfg == "" {
				c.cfg = codexCfg
			}
			f.config(t, c.cfg)
			c.rig.install(f)
			_, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" })
			var we *exitcode.Error
			switch {
			case c.by != "":
				if blockedBy(t, err) != c.by {
					t.Fatalf("%v", err)
				}
			case !errors.As(err, &we) || we.Exit != c.exit || !strings.Contains(we.Hint, c.hint):
				t.Fatalf("want exit %d hint %q, got %v", c.exit, c.hint, err)
			}
			if len(f.be.claims) != 0 || len(f.be.bstates) != 0 || len(f.be.notes) != 0 || len(f.host.spawned) != 0 {
				t.Fatalf("nothing is marked before the refusal: %+v %+v %v", f.be.claims, f.be.bstates, f.host.spawned)
			}
			if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Task() != "" || s.Kind() != "" {
				t.Errorf("the slot stays untouched: %v", s)
			}
		})
	}
}

// Codex 0.160.1 was refused by the old version range; its flags are all there,
// so it assigns without a flag and without a warning.
func TestAssignCodexNewVersionPasses(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, codexCfg)
	rig := &codexRig{version: "codex-cli 0.160.1\n", loggedIn: true}
	rig.install(f)
	f.host.name = "herdr"
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" })
	if err != nil || !res.Dispatched || len(res.Warnings) != 0 {
		t.Fatalf("%v %+v", err, res)
	}
}

// round.accounts and its meter are Anthropic's: a codex slot never picks one.
func TestAssignCodexSkipsAccounts(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"/nowhere"}],"tiers":{"codex":{"light":"a","standard":"b","heavy":"c"}}}}`)
	(&codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}).install(f)
	f.host.name = "herdr"
	fetched := 0
	f.env = f.env.WithAccounts(&worker.Accounts{Env: worker.Env{Config: worker.NoConfig}, Read: func(context.Context, harness.QuotaReporter, harness.QuotaRequest, harness.QuotaOptions) harness.QuotaSnapshot {
		fetched++
		return unreadable
	}})
	res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" })
	if err != nil || !res.Dispatched || res.Account != "" || slices.ContainsFunc(f.host.env, func(e string) bool { return strings.HasPrefix(e, "CLAUDE_CONFIG_DIR=") }) || fetched != 0 {
		t.Fatalf("%v %+v env=%q meter calls=%d", err, res, f.host.env, fetched)
	}
}

func TestAssignCustomWorkerCommandModelPlaceholder(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, `{"round":{"commands":{"claude":"mywrap --dangerously-skip-permissions"}}}`)
	res, err := f.assign("12", "ben", nil)
	if err != nil || res.Model != "" || res.Tier != "standard" || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "{model}") {
		t.Fatalf("a command without the placeholder warns and records the tier: %v %+v", err, res)
	}
	if strings.Contains(f.host.launch, "sonnet") || f.host.launch != "mywrap --dangerously-skip-permissions" {
		t.Errorf("the command runs as written: %q", f.host.launch)
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("ben"); s.Tier() != "standard" || s.Model() != "" {
		t.Errorf("tier recorded, model left out: %v", s)
	}

	g := newAssignFixture(t)
	g.config(t, `{"round":{"commands":{"claude":"mywrap --m {model} --dangerously-skip-permissions"}}}`)
	res, err = g.assign("12", "ben", func(o *AssignOpts) { o.Tier = "light" })
	if err != nil || res.Model != "haiku" || len(res.Warnings) != 0 || g.host.launch != "mywrap --m haiku --dangerously-skip-permissions" {
		t.Fatalf("placeholder filled: %v %+v %q", err, res, g.host.launch)
	}
}

func TestWindDownClearsTheTierFields(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.Tier = "heavy"; o.TierReason = "x" }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.windDown(nil); err != nil {
		t.Fatal(err)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	for _, k := range []string{"kind", "tier", "model", "tierReason"} {
		if jsonx.Str(s.Raw(), k) != "" {
			t.Errorf("%s must be cleared on park: %v", k, s)
		}
	}
}

// openPRFixture: issues 12 and 13 carry numbers, and the forge lists open PRs.
func openPRFixture(t *testing.T, prs ...tracker.PR) *assignFixture {
	t.Helper()
	f := newAssignFixture(t)
	for _, id := range []string{"12", "13", "14"} {
		n, _ := strconv.Atoi(id)
		f.be.items[id].Number = n
	}
	f.env.Forge = (&fakeRemote{prs: prs}).asForge()
	return f
}

func TestCandidatesMarkIssuesWithAnOpenPR(t *testing.T) {
	f := openPRFixture(t,
		tracker.PR{Number: 104, Branch: "ben/12-add-the-round-assign"},
		tracker.PR{Number: 109, Branch: "kit/99-other", Body: "Closes #13"},
		tracker.PR{Number: 95, Branch: "dana/12-duplicate"})
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"12": 95, "13": 109, "14": 0}
	for _, c := range cands {
		if c.OpenPR != want[c.ID] {
			t.Errorf("%s: open PR %d, want %d", c.ID, c.OpenPR, want[c.ID])
		}
		if (c.OpenPR != 0) && c.Ready() {
			t.Errorf("%s has an open PR and must not read ready", c.ID)
		}
	}
}

func TestAssignRefusesAnIssueWithAnOpenPR(t *testing.T) {
	f := openPRFixture(t, tracker.PR{Number: 104, Branch: "ben/12-add-the-round-assign"})
	_, err := f.assign("12", "dana", nil)
	if by := blockedBy(t, err); by != blockedby.OpenPR || !strings.Contains(err.Error(), "#104") {
		t.Fatalf("open PR must refuse and name it: %v", err)
	}
	if len(f.be.claims) != 0 || f.host.sent != "" {
		t.Fatal("a refusal must write nothing")
	}
	if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.AcceptOpenPR = true }); err != nil {
		t.Fatalf("--accept-open-pr is a deliberate redo: %v", err)
	}
}

func TestAssignAcceptOpenPRRefusesAnotherAgentsBranch(t *testing.T) {
	f := openPRFixture(t, tracker.PR{Number: 104, Branch: "ben/12-add-the-round-assign"})
	beforeBranches := gittest.Run(t, f.root, "branch", "--list")
	beforeRegistry, err := os.ReadFile(worker.RegistryPath(f.root))
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.assign("12", "dana", func(o *AssignOpts) { o.AcceptOpenPR = true })
	if by := blockedBy(t, err); by != blockedby.OpenPR {
		t.Fatalf("want open PR refusal, got %v", err)
	}
	for _, want := range []string{"#104", "ben/12-add-the-round-assign", "round transfer 12 --to dana"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal must name %q: %v", want, err)
		}
	}
	if len(f.be.claims) != 0 || len(f.be.notes) != 0 || len(f.be.bstates) != 0 || f.host.sent != "" {
		t.Fatal("refusal must not claim, mark, comment or dispatch")
	}
	if s := worker.LoadRegistryTolerant(f.root).Slot("dana"); s.Task() != "" || s.ClaimID() != "" || s.Branch() != "park/dana" || s.AwaitingDone() {
		t.Fatalf("refusal changed slot: %v", s)
	}
	if got := gittest.Run(t, f.root, "branch", "--list"); got != beforeBranches {
		t.Fatalf("refusal changed branches:\nbefore: %s\nafter: %s", beforeBranches, got)
	}
	if got, err := os.ReadFile(worker.RegistryPath(f.root)); err != nil || string(got) != string(beforeRegistry) {
		t.Fatalf("refusal changed registry: %s (read error: %v)", got, err)
	}
}

func TestAssignAcceptOpenPRMatchedOnlyByBody(t *testing.T) {
	f := openPRFixture(t, tracker.PR{Number: 104, Branch: "feature/round-assign", Body: "Closes #12"})
	res, err := f.assign("12", "dana", func(o *AssignOpts) { o.AcceptOpenPR = true })
	if err != nil {
		t.Fatal(err)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("dana")
	if s.Task() != "12" || s.Branch() != res.Branch || !s.AwaitingDone() || !res.Dispatched {
		t.Fatalf("body-only match must still bind, await done and dispatch: %+v, %v", res, s)
	}
}

// An accepted redo of an open PR is not "done" until its own worker says so (#2074).
func TestAssignAcceptOpenPRMarksTheSlotAwaitingDone(t *testing.T) {
	f := openPRFixture(t, tracker.PR{Number: 104, Branch: "ben/12-add-the-round-assign"})
	if _, err := f.assign("12", "ben", func(o *AssignOpts) { o.AcceptOpenPR = true }); err != nil {
		t.Fatal(err)
	}
	if !worker.LoadRegistryTolerant(f.root).Slot("ben").AwaitingDone() {
		t.Errorf("an open PR heads the branch")
	}
	if _, err := f.assign("13", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if worker.LoadRegistryTolerant(f.root).Slot("dana").AwaitingDone() {
		t.Errorf("no open PR, nothing to wait for")
	}
}

func TestAssignResumingASlotIgnoresItsOwnOpenPR(t *testing.T) {
	f := openPRFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	f.env.Forge = (&fakeRemote{prs: []tracker.PR{{Number: 104, Branch: "ben/12-add-the-round-assign"}}}).asForge()
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatalf("the slot that holds the issue owns that PR: %v", err)
	}
}

func TestOpenPRsAreListedOncePerCandidatesRun(t *testing.T) {
	f := openPRFixture(t)
	cf := &fakeRemote{}
	f.env.Forge = cf.asForge()
	if _, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone}); err != nil {
		t.Fatal(err)
	}
	if cf.openPRCalls != 1 {
		t.Errorf("OpenPRs called %d times, want 1", cf.openPRCalls)
	}
}

// labelled gives issue id the labels, as the tracker would return them.
func (f *assignFixture) labelled(id string, labels ...string) { f.be.items[id].Labels = labels }

func TestAssignHarnessAndModelLabels(t *testing.T) {
	setup := func(t *testing.T) (*assignFixture, *codexRig) {
		f := newAssignFixture(t)
		f.config(t, codexCfg)
		rig := &codexRig{version: "codex-cli 0.159.2\n", loggedIn: true}
		rig.install(f)
		f.host.name = "herdr"
		return f, rig
	}
	t.Run("harness label starts codex with no --kind", func(t *testing.T) {
		f, _ := setup(t)
		f.labelled("12", "harness:codex")
		res, err := f.assign("12", "ben", nil)
		if err != nil || res.Kind != harness.Codex || res.Model != "c-s" || !strings.Contains(f.host.launch, "--dangerously-bypass-approvals-and-sandbox") {
			t.Fatalf("%v %+v launch=%q", err, res, f.host.launch)
		}
	})
	t.Run("model label wins over the tier map and keeps the tier", func(t *testing.T) {
		f, _ := setup(t)
		f.labelled("12", "harness:codex", "model:gpt-5.5-codex")
		f.env.Round.Models[harness.Codex]["heavy"] = "gpt-5.5-codex" // a model must be named by a tier of its harness
		res, err := f.assign("12", "ben", nil)
		if err != nil || res.Model != "gpt-5.5-codex" || res.Tier != "standard" || !strings.Contains(f.host.launch, " --model gpt-5.5-codex ") {
			t.Fatalf("%v %+v launch=%q", err, res, f.host.launch)
		}
	})
	t.Run("flags beat labels", func(t *testing.T) {
		f, _ := setup(t)
		f.labelled("12", "harness:claude", "model:label-model")
		f.env.Round.Models[harness.Codex]["heavy"] = "flag-model"
		res, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex"; o.Model = "flag-model" })
		if err != nil || res.Kind != harness.Codex || res.Model != "flag-model" {
			t.Fatalf("%v %+v", err, res)
		}
	})
	t.Run("label beats the slot kind", func(t *testing.T) {
		f, _ := setup(t)
		worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.Raw().Set("kind", "codex") })
		f.labelled("12", "harness:claude")
		res, err := f.assign("12", "ben", nil)
		if err != nil || res.Kind != harness.Claude {
			t.Fatalf("%v %+v", err, res)
		}
	})
	t.Run("no labels, no flags: unchanged", func(t *testing.T) {
		f := newAssignFixture(t)
		res, err := f.assign("12", "ben", nil)
		if err != nil || res.Kind != harness.Claude || res.Model != "sonnet" || res.Pick != (Pick{}) {
			t.Fatalf("%v %+v", err, res)
		}
	})
	t.Run("the brief names the pick", func(t *testing.T) {
		got := pointerBrief("ben", "#9", "ben/9-x", "/c.md", nil, "", "", "", "", "", "", nil, tierBrief{Kind: "codex", Tier: "standard", Pick: "harness:codex"})
		if !strings.Contains(got, "The issue asks for harness:codex") {
			t.Errorf("brief = %s", got)
		}
	})
}

func TestAssignRefusesBadHarnessAndModelLabels(t *testing.T) {
	for name, c := range map[string]struct {
		labels []string
		by     string
		cfg    string
		mod    func(*AssignOpts)
		named  string
	}{
		"unknown harness": {labels: []string{"harness:gemini"}, by: blockedby.HarnessLabel, named: "harness:gemini"},
		"two harness":     {labels: []string{"harness:claude", "harness:codex"}, by: blockedby.HarnessLabel, named: "harness:codex"},
		"two model":       {labels: []string{"model:a", "model:b"}, by: blockedby.ModelLabel, named: "model:b"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAssignFixture(t)
			if c.cfg != "" {
				f.config(t, c.cfg)
			}
			f.labelled("12", c.labels...)
			_, err := f.assign("12", "ben", c.mod)
			var b *BlockedError
			if !errors.As(err, &b) || b.By != c.by || !strings.Contains(b.Msg, c.named) {
				t.Fatalf("want blockedBy %q naming %q, got %v", c.by, c.named, err)
			}
			if f.host.launch != "" || len(f.be.claims) != 0 {
				t.Errorf("a refusal marks and launches nothing: %q %v", f.host.launch, f.be.claims)
			}
		})
	}
}

func TestCandidatesShowThePick(t *testing.T) {
	f := newAssignFixture(t)
	f.labelled("12", "harness:codex", "model:m")
	f.labelled("13", "harness:gemini")
	f.env.Board = f.be
	cands, err := f.env.Candidates(bg, f.root, f.be, CandidateOpts{Scope: roundcfg.ScopeMilestone})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Candidate{}
	for _, c := range cands {
		got[c.ID] = c
	}
	if p := got["12"].Pick; p.Harness != harness.Codex || p.Model != "m" {
		t.Errorf("12: %+v", p)
	}
	if c := got["13"]; c.PickErr == "" || c.Ready() {
		t.Errorf("13: a bad label is shown and not ready: %+v", c)
	}
}

// The account step follows AccountPicking, not Worker.Accounts: a meter reader
// alone never picks, and WithAccounts turns the step on.
func TestAssignAccountStepFollowsAccountPicking(t *testing.T) {
	for _, tc := range []struct {
		name     string
		picking  bool
		wantAcct string
	}{{"meter reader only skips the step", false, ""}, {"WithAccounts picks", true, "a"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssignFixture(t)
			f.config(t, `{"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"/nowhere"}]}}`)
			f.host.name = "herdr"
			acc := &worker.Accounts{Env: worker.Env{Config: diskConfig}, Read: func(context.Context, harness.QuotaReporter, harness.QuotaRequest, harness.QuotaOptions) harness.QuotaSnapshot {
				return unreadable
			}, Login: harness.Credentials{GOOS: "darwin", Run: func(context.Context, proc.Cmd) (proc.Result, error) {
				return proc.Result{Stdout: `{"claudeAiOauth":{"accessToken":"t"}}`}, nil
			}}}
			if tc.picking {
				f.env = f.env.WithAccounts(acc)
			} else {
				f.env.Worker = f.env.Worker.WithAccounts(acc)
			}
			res, err := f.assign("12", "ben", nil)
			if err != nil || !res.Dispatched || res.Account != tc.wantAcct {
				t.Fatalf("%v %+v: want account %q", err, res, tc.wantAcct)
			}
		})
	}
}

// trustingForge is a Forge whose issue side says who wrote the issue (#899).
type trustingForge struct {
	Forge
	a       tracker.Authorship
	err     error
	readers map[string]bool
}

func (f trustingForge) IssueAuthorship(context.Context, tracker.IssueKey) (tracker.Authorship, error) {
	return f.a, f.err
}
func (f trustingForge) CanPush(_ context.Context, l string) (bool, error) { return !f.readers[l], nil }

// tryItRoot is a root whose config names the issue source.
func tryItRoot(t *testing.T, source string) string {
	t.Helper()
	root := t.TempDir()
	cfg := `{"issues":{"source":"` + source + `"}}`
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestAssignBriefWithholdsUntrustedTryIt(t *testing.T) {
	f := newAssignFixture(t)
	body := "## Acceptance\n- [ ] works\n\n## Try it\n- echo hi\n"
	f.be.details["12"] = body
	cfg := filepath.Join(f.root, ".rota", "config.json")
	if err := os.WriteFile(cfg, []byte(`{"issues":{"source":"github"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.env.Forge = trustingForge{Forge: f.be.asForge(), a: tracker.Authorship{Author: "mallory", Body: body}, readers: map[string]bool{"mallory": true}}
	res, err := f.assign("12", "ben", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.host.sent, "withheld from this brief (author mallory of #12") || strings.Contains(f.host.sent, "echo hi") {
		t.Errorf("brief:\n%s (%+v)", f.host.sent, res)
	}
}

func TestAssignMintsAnAttemptIntoSlotAndBrief(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	first := worker.LoadRegistryTolerant(f.root).Slot("ben").Attempt()
	if len(first) != 8 {
		t.Fatalf("slot attempt = %q, want an 8-char id", first)
	}
	if !strings.Contains(f.host.sent, "--attempt "+first) {
		t.Errorf("the brief must hand the worker its attempt id:\n%s", f.host.sent)
	}
	// The same slot assigned again for the same issue is the same holder.
	if _, err := f.assign("12", "", nil); err != nil {
		t.Fatal(err)
	}
	if got := worker.LoadRegistryTolerant(f.root).Slot("ben").Attempt(); got != first {
		t.Errorf("a resumed assign keeps the attempt: %q want %q", got, first)
	}
}

func TestAssignAfterReclaimMintsANewAttempt(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	old := worker.LoadRegistryTolerant(f.root).Slot("ben").Attempt()
	if err := worker.Update(f.root, func(d *worker.Doc) { d.Slot("ben").Park(false, "") }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if got := worker.LoadRegistryTolerant(f.root).Slot("ben").Attempt(); got == "" || got == old {
		t.Errorf("a fresh assignment needs a fresh attempt: %q (old %q)", got, old)
	}
}

func noLoginFixture(t *testing.T) *assignFixture {
	t.Helper()
	f := newAssignFixture(t)
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetAccountFor("", "work", t.TempDir()) }); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAssignSkipsSlotWhoseAccountHasNoLogin(t *testing.T) {
	f := noLoginFixture(t)
	res, err := f.assign("12", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Agent == "ben" {
		t.Errorf("assigned %s, whose account has no login", res.Agent)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "ben") || !strings.Contains(res.Warnings[0], "no login") {
		t.Errorf("warnings = %v, want one naming ben", res.Warnings)
	}
}

func TestAssignExplicitSlotWithoutLoginRefusesWithHint(t *testing.T) {
	f := noLoginFixture(t)
	_, err := f.assign("12", "ben", nil)
	if blockedBy(t, err) != blockedby.NoLogin {
		t.Fatalf("err = %v, want %s", err, blockedby.NoLogin)
	}
	for _, want := range []string{"rota worker account assign", "claude /login", "CLAUDE_CONFIG_DIR="} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q lacks %q", err, want)
		}
	}
}

func TestAssignResumingHolderWithoutLoginRefuses(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetAccountFor("", "work", t.TempDir()) }); err != nil {
		t.Fatal(err)
	}
	_, err := f.assign("12", "", nil)
	if blockedBy(t, err) != blockedby.NoLogin {
		t.Fatalf("err = %v, want %s", err, blockedby.NoLogin)
	}
}

func TestAssignRefusesWhenEveryFreeSlotHasNoLogin(t *testing.T) {
	f := newAssignFixture(t)
	for _, name := range []string{"ben", "dana"} {
		if _, err := worker.UpdateSlot(f.root, name, func(s *worker.Slot) { s.SetAccountFor("", "work", t.TempDir()) }); err != nil {
			t.Fatal(err)
		}
	}
	res, err := f.assign("12", "", nil)
	if blockedBy(t, err) != blockedby.NoLogin {
		t.Fatalf("err = %v, want %s", err, blockedby.NoLogin)
	}
	if !strings.Contains(err.Error(), "every free roster slot") || !strings.Contains(err.Error(), "ben") || !strings.Contains(err.Error(), "dana") {
		t.Errorf("message %q should name the refusal and both slots", err)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "no login") {
		t.Errorf("warnings = %v, want the skipped-slots warning", res.Warnings)
	}
}

// With account placement on, the slot's old account does not decide: the
// preview names the slot assign takes (#4320).
func TestFreeSlotNamesTheSlotAssignTakesUnderPlacement(t *testing.T) {
	f := limitedFixture(t, map[string]int{"a": 10, "b": 20})
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetAccountFor("", "work", t.TempDir()) }); err != nil {
		t.Fatal(err)
	}
	name, ok, _ := f.env.FreeSlot(bg, f.root, worker.LoadRegistryTolerant(f.root), f.set)
	res, err := f.assign("12", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ok || res.Agent != "ben" || name != res.Agent {
		t.Errorf("FreeSlot = %q %v, assign took %q; want ben from both", name, ok, res.Agent)
	}
}

func TestStatusMarksSlotWhoseAccountHasNoLogin(t *testing.T) {
	f := noLoginFixture(t)
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]string{}
	for _, r := range rep.Rows {
		marked[r.Name] = r.NoLogin
	}
	if marked["ben"] != "no credentials file" || marked["dana"] != "" {
		t.Errorf("NoLogin by slot = %v, want only ben marked", marked)
	}
}

// A draining slot takes nothing new, so status does not read its credentials (#1337).
func TestStatusSkipsLoginCheckForDrainingSlot(t *testing.T) {
	f := newAssignFixture(t)
	o := startOpts(roundcfg.ScopeMilestone)
	o.Slots = 3
	if _, err := f.env.Start(bg, f.root, o); err != nil {
		t.Fatal(err)
	}
	holdTask(t, f.root, "nia", "41")
	if _, err := f.env.Start(bg, f.root, startOpts(roundcfg.ScopeMilestone)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"nia", "dana"} {
		if _, err := worker.UpdateSlot(f.root, name, func(s *worker.Slot) { s.SetAccountFor("", "work", t.TempDir()) }); err != nil {
			t.Fatal(err)
		}
	}
	f.env.Round = roundcfg.Settings{Roster: fiveRoster, Slots: 2}
	rep, err := f.env.Status(bg, f.root)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]string{}
	for _, r := range rep.Rows {
		marked[r.Name] = r.NoLogin
	}
	if marked["dana"] == "" || marked["nia"] != "" {
		t.Errorf("NoLogin by slot = %v, want dana marked and draining nia not checked", marked)
	}
}

// unreadable is a reading that failed: the account's meter is unknown.
var unreadable = harness.QuotaSnapshot{Status: "unavailable", Reason: "fake: unreadable"}

// windowOf is one available window of mins minutes at used percent.
func windowOf(mins int, used float64, resets *time.Time) harness.QuotaWindow {
	return harness.QuotaWindow{DurationMins: &mins, UsedPercent: &used, ResetsAt: resets, Status: "available"}
}

// fiveHourOf is a Claude reading with only its 5-hour window, resetting at resets.
func fiveHourOf(used float64, resets *time.Time) harness.QuotaSnapshot {
	return harness.QuotaSnapshot{Status: "available", Windows: []harness.QuotaWindow{windowOf(300, used, resets)}}
}

// usageFor is a Claude reading whose weekly window sits at pct and resets at resets.
func usageFor(pct int, resets time.Time) harness.QuotaSnapshot {
	return harness.QuotaSnapshot{Status: "available", Windows: []harness.QuotaWindow{windowOf(300, 1, nil), windowOf(10080, float64(pct), &resets)}}
}

// limitedFixture is an assign fixture whose round.accounts a and b read their
// usage from pct (account name to weekly utilization).
func limitedFixture(t *testing.T, pct map[string]int) *assignFixture {
	t.Helper()
	f := newAssignFixture(t)
	f.config(t, `{"round":{"dispatch":"herdr","accounts":[{"name":"a","configDir":"/nowhere/a"},{"name":"b","configDir":"/nowhere/b"}]}}`)
	f.host.name = "herdr"
	reset := time.Now().Add(24 * time.Hour)
	f.env = f.env.WithAccounts(&worker.Accounts{Env: worker.Env{Config: diskConfig}, Read: func(_ context.Context, _ harness.QuotaReporter, req harness.QuotaRequest, _ harness.QuotaOptions) harness.QuotaSnapshot {
		return usageFor(pct[req.Name], reset)
	}, Login: harness.Credentials{GOOS: "darwin", Run: func(context.Context, proc.Cmd) (proc.Result, error) {
		return proc.Result{Stdout: `{"claudeAiOauth":{"accessToken":"t"}}`}, nil
	}}})
	return f
}

func TestAssignSkipsALimitedAccount(t *testing.T) {
	f := limitedFixture(t, map[string]int{"a": 100, "b": 37})
	res, err := f.assign("12", "ben", nil)
	if err != nil || !res.Dispatched || res.Account != "b" {
		t.Fatalf("%v %+v: want account b", err, res)
	}
}

func TestAssignRefusesQuotaNamingEveryExhaustedAccount(t *testing.T) {
	f := limitedFixture(t, map[string]int{"a": 100, "b": 100})
	_, err := f.assign("12", "ben", nil)
	if got := blockedBy(t, err); got != blockedby.Quota {
		t.Fatalf("blockedBy %q, want %q (%v)", got, blockedby.Quota, err)
	}
	for _, name := range []string{"a", "b"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("refusal %q does not name account %s", err, name)
		}
	}
	if len(f.host.spawned) != 0 {
		t.Errorf("dispatched into an exhausted account: %v", f.host.spawned)
	}
}

func TestAssignCodexUnsentDispatchIsBlocked(t *testing.T) {
	f := newAssignFixture(t)
	f.config(t, codexCfg)
	(&codexRig{loggedIn: true}).install(f)
	f.host.name, f.host.sendErr = host.Herdr, host.ErrNotSubmitted
	_, err := f.assign("12", "ben", func(o *AssignOpts) { o.Kind = "codex" })
	var we *exitcode.Error
	bd, ok := exitcode.DataOf[worker.BlockData](err)
	if !errors.As(err, &we) || we.Exit != exitcode.ExitUnavailable || !ok || bd.BlockedBy != "dispatch" || !strings.Contains(err.Error(), "ben") {
		t.Fatalf("unsent assignment must exit 5 blockedBy dispatch naming ben: %v (%+v)", err, bd)
	}
	se := stageOf(t, err)
	if se.Stage != "dispatch" || !slices.Contains(se.Residual, "claim") || slices.Contains(se.Residual, "comment") || !slices.Contains(se.Residual, "in-progress") {
		t.Fatalf("retained marks must be reported: %+v", se)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if !s.Unsent() || s.State() != "idle" {
		t.Fatalf("unsent assignment: %+v", s.Raw())
	}
	// Even an old done sentinel must not promote an unsent task.
	f.host.capture = "ROTA-DONE ben https://github.com/o/r/pull/1\n"
	rows, err := f.ws.Poll(bg, f.root, worker.PollOpts{Slot: "ben"})
	if err != nil || len(rows.Slots) == 0 || rows.Slots[0].State != worker.StateBlocked || !strings.Contains(rows.Slots[0].Evidence, "not submitted") {
		t.Fatalf("poll unsent assignment: %+v, %v", rows, err)
	}
}

// A round.* key that failed to load refuses Assign as a usage error before the
// item is claimed or a slot touched.
func TestAssignRefusesOnRoundErr(t *testing.T) {
	f := newAssignFixture(t)
	f.env.RoundErr = errors.New(`round.stallMinutes must be an integer (got "soon")`)
	_, err := f.assign("12", "ben", nil)
	if exitOf(err) != exitcode.ExitUsage {
		t.Fatalf("exit %d for %v, want usage", exitOf(err), err)
	}
	if got := worker.LoadRegistryTolerant(f.root).Slot("ben").Task(); got != "" {
		t.Errorf("ben holds %q after the refusal, want none", got)
	}
}

// Two assigns racing for the same slot and issue (a hand assign and an
// autopilot tick) post the same claim id, so the later writer's claim step
// "wins" the idempotent claim. Its rollback must leave the first assign's
// claim, claimId and attempt alone (#2227).
func TestAssignRacingOnOneSlotAndIssueKeepsTheWinnersClaim(t *testing.T) {
	f := newAssignFixture(t)
	fired := false
	var first Assigned
	var firstErr error
	var attempt string
	f.be.onReady = func(ref string) {
		if ref != "12" || fired {
			return
		}
		fired = true
		first, firstErr = f.assign("12", "ben", nil)
		attempt = worker.LoadRegistryTolerant(f.root).Slot("ben").Attempt()
	}
	_, err := f.assign("12", "ben", nil)
	if !fired || firstErr != nil || !first.Dispatched {
		t.Fatalf("first assign: fired=%v dispatched=%v err=%v", fired, first.Dispatched, firstErr)
	}
	if blockedBy(t, err) != blockedby.SlotBusy {
		t.Fatalf("the later writer is refused as slot-busy: %v", err)
	}
	s := worker.LoadRegistryTolerant(f.root).Slot("ben")
	if s.HeldID() != "12" || s.ClaimID() == "" || attempt == "" || s.Attempt() != attempt {
		t.Errorf("winner's slot lost its binding: task=%q claim=%q attempt=%q want attempt %q", s.HeldID(), s.ClaimID(), s.Attempt(), attempt)
	}
	if held := f.be.held("12"); len(held) != 1 || held[0] != s.ClaimID() {
		t.Errorf("winner's claim must stay open: held=%v slot claim=%q", held, s.ClaimID())
	}
	if err := worker.FenceAttempt(s, attempt); err != nil {
		t.Errorf("the winner's worker done must not see a stale attempt: %v", err)
	}
}

// #2639: a gate holding the land lock for a PR no slot carries leaves a slot
// assignable; one held for this slot still refuses it.
func TestAssignWhileGateHoldsAnotherSlot(t *testing.T) {
	f := newAssignFixture(t)
	cd, err := rotastatetest.CommonDir(f.root)
	if err != nil {
		t.Fatal(err)
	}
	holder := rotastate.File(cd, "land") + worker.LandHolderSuffix
	if err := os.MkdirAll(filepath.Dir(holder), 0o755); err != nil {
		t.Fatal(err)
	}
	holdLandLock(t, f.root, func() {
		if err := os.WriteFile(holder, worker.EncodeLandHolder(f.root, "ben"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := f.assign("12", "ben", nil)
		if by := blockedBy(t, err); by != landing.GateRunning {
			t.Errorf("lock held for ben: %v", err)
		}
		if err := os.WriteFile(holder, worker.EncodeLandHolder(f.root, "#999"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := f.assign("12", "ben", nil); err != nil {
			t.Errorf("lock held for #999: assign to ben = %v, want it to run", err)
		}
	})
}

// #4246: without --agent the picker skips a slot the running gate holds while
// an ungated free slot exists. Every free slot gated, or an empty holder,
// still refuses; an explicit --agent on a gated slot still refuses.
func TestAssignPickSkipsGatedSlot(t *testing.T) {
	for _, tc := range []struct {
		name   string
		holder func(roster []string) string
		agent  string
		gated  bool   // want a gate-running refusal
		not    string // "" or a slot the pick must not be
	}{
		{"first slot gated", func(r []string) string { return r[0] }, "", false, "first"},
		{"every slot gated", func(r []string) string { return strings.Join(r, ",") }, "", true, ""},
		{"empty holder", func([]string) string { return "" }, "", true, ""},
		{"explicit gated agent", func(r []string) string { return r[0] }, "first", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssignFixture(t)
			roster := f.set.Roster
			if len(roster) < 2 {
				t.Skip("needs two roster slots")
			}
			cd, err := rotastatetest.CommonDir(f.root)
			if err != nil {
				t.Fatal(err)
			}
			holder := rotastate.File(cd, "land") + worker.LandHolderSuffix
			if err := os.MkdirAll(filepath.Dir(holder), 0o755); err != nil {
				t.Fatal(err)
			}
			agent := tc.agent
			if agent == "first" {
				agent = roster[0]
			}
			holdLandLock(t, f.root, func() {
				if err := os.WriteFile(holder, worker.EncodeLandHolder(f.root, strings.Split(tc.holder(roster), ",")...), 0o644); err != nil {
					t.Fatal(err)
				}
				res, err := f.assign("12", agent, nil)
				if tc.gated {
					if by := blockedBy(t, err); by != landing.GateRunning {
						t.Errorf("want gate-running, got %v", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("assign = %v, want it to pick an ungated slot", err)
				}
				if res.Agent == roster[0] {
					t.Errorf("picked gated slot %s", res.Agent)
				}
			})
		})
	}
}

// #2745: a PR queued in review from a slot that now holds another branch does
// not gate that slot; a slot still holding the queued branch stays gated, and an
// unresolvable holder gates every slot.
func TestAssignQueuedOriginMovedOnWhileGateHolds(t *testing.T) {
	for _, tc := range []struct {
		name, holder string
		sameBranch   bool
		gated        bool
	}{
		{"moved on", "#484", false, false},
		{"still on the queued branch", "#484", true, true},
		{"empty holder", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAssignFixture(t)
			cd, err := rotastatetest.CommonDir(f.root)
			if err != nil {
				t.Fatal(err)
			}
			holder := rotastate.File(cd, "land") + worker.LandHolderSuffix
			if err := os.MkdirAll(filepath.Dir(holder), 0o755); err != nil {
				t.Fatal(err)
			}
			branch := "ben/99-old"
			if tc.sameBranch {
				branch = worker.LoadRegistryTolerant(f.root).Slot("ben").Branch()
			}
			if err := worker.Update(f.root, func(d *worker.Doc) {
				d.QueuePR(worker.QueuedPR{Issue: "99", PR: "#484", From: "ben", Branch: branch})
			}); err != nil {
				t.Fatal(err)
			}
			holdLandLock(t, f.root, func() {
				if err := os.WriteFile(holder, worker.EncodeLandHolder(f.root, tc.holder), 0o644); err != nil {
					t.Fatal(err)
				}
				_, err := f.assign("12", "ben", nil)
				if tc.gated {
					if by := blockedBy(t, err); by != landing.GateRunning {
						t.Errorf("want gate-running, got %v", err)
					} else if tc.holder != "" && !strings.Contains(err.Error(), tc.holder) {
						t.Errorf("refusal should name the guarded %s: %v", tc.holder, err)
					}
				} else if err != nil {
					t.Errorf("assign = %v, want it to run", err)
				}
			})
		})
	}
}

func saveCoreDelivery(t *testing.T, root, slot, state string) {
	t.Helper()
	if err := rawSlot(root, slot, func(s *jsonx.Object) {
		d := jsonx.NewObject()
		d.Set("state", state)
		s.Set("coreDelivery", d)
	}); err != nil {
		t.Fatal(err)
	}
}

// #3321 AC-1, AC-3: a slot with an unresolved Core delivery is skipped, with a
// warning naming the slot and the state; FreeSlot skips it the same way.
func TestAssignSkipsSlotWithUnresolvedCoreDelivery(t *testing.T) {
	for _, state := range []string{"prepared", "unknown", "submitted"} {
		t.Run(state, func(t *testing.T) {
			f := newAssignFixture(t)
			saveCoreDelivery(t, f.root, "ben", state)
			reg := worker.LoadRegistryTolerant(f.root)
			name, ok, warns := f.env.FreeSlot(bg, f.root, reg, f.set)
			if !ok || name == "ben" {
				t.Errorf("FreeSlot = %q, %v; must skip ben", name, ok)
			}
			if len(warns) != 1 || !strings.Contains(warns[0], "ben") || !strings.Contains(warns[0], state) {
				t.Errorf("FreeSlot warnings = %v, want one naming ben and %s", warns, state)
			}
			res, err := f.assign("12", "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.Agent == "ben" {
				t.Errorf("assigned ben, whose Core delivery is %s", state)
			}
			if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "ben") || !strings.Contains(res.Warnings[0], state) {
				t.Errorf("warnings = %v, want one naming ben and %s", res.Warnings, state)
			}
		})
	}
}

// #3321 AC-2, AC-3: with every free slot skipped, assign refuses before any
// claim, branch, reservation or dispatch.
func TestAssignRefusesBeforeSideEffectsWhenEverySlotHasUnresolvedDelivery(t *testing.T) {
	f := newAssignFixture(t)
	for _, name := range []string{"ben", "dana"} {
		saveCoreDelivery(t, f.root, name, "submitted")
	}
	res, err := f.assign("12", "", nil)
	if blockedBy(t, err) != blockedby.NoFreeSlot || !strings.Contains(err.Error(), "unresolved Core delivery") || !strings.Contains(err.Error(), "ben") || !strings.Contains(err.Error(), "rota round assign 12 --agent <slot>") || strings.Contains(err.Error(), "--confirm-not-submitted") {
		t.Fatalf("err = %v, want %s naming the delivery and slot", err, blockedby.NoFreeSlot)
	}
	if len(res.Warnings) == 0 || !strings.Contains(res.Warnings[0], "submitted") {
		t.Errorf("warnings = %v, want the skipped-slot warning", res.Warnings)
	}
	if len(f.be.claims) != 0 || len(f.be.bstates) != 0 || len(f.be.notes) != 0 || len(f.host.spawned) != 0 || len(f.host.sents) != 0 {
		t.Fatalf("a refused assign must touch nothing: %+v %+v %v %v %v", f.be.claims, f.be.bstates, f.be.notes, f.host.spawned, f.host.sents)
	}
	branches, gerr := git.Exec(bg, f.root, "branch", "--list", "ben/*", "dana/*")
	if gerr != nil || branches.ExitCode != 0 {
		t.Fatalf("listing branches: %v %+v", gerr, branches)
	}
	if strings.TrimSpace(branches.Stdout) != "" {
		t.Errorf("a refused assign created branches: %q", branches.Stdout)
	}
	if _, serr := os.Stat(filepath.Join(f.root, ".rota", "receipts.json")); !os.IsNotExist(serr) {
		t.Errorf("a refused assign wrote a receipt: %v", serr)
	}
	if reg := worker.LoadRegistryTolerant(f.root); reg.Slot("ben").Task() != "" || reg.Slot("dana").Task() != "" {
		t.Error("a refused assign marked a slot")
	}
}

// A delivery whose worker reported done after it is not skipped: the evidence
// frees the slot (#3320), and the pick takes it.
func TestAssignDoesNotSkipSlotWhoseDeliveryWasConsumed(t *testing.T) {
	f := newAssignFixture(t)
	saveCoreDelivery(t, f.root, "ben", "submitted")
	if err := rawSlot(f.root, "ben", func(s *jsonx.Object) {
		d, _ := s.Get("coreDelivery")
		d.(*jsonx.Object).Set("at", "2026-01-01T00:00:00Z")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := worker.UpdateSlot(f.root, "ben", func(s *worker.Slot) { s.SetEvent(worker.EventDone, "", "2026-02-01T00:00:00Z") }); err != nil {
		t.Fatal(err)
	}
	name, ok, warns := f.env.FreeSlot(bg, f.root, worker.LoadRegistryTolerant(f.root), f.set)
	if !ok || name != "ben" || len(warns) != 0 {
		t.Errorf("FreeSlot = %q %v %v; want ben with no warning", name, ok, warns)
	}
}

// The holder of the issue is resumed, never skipped for its own delivery.
func TestAssignResumingHolderWithDeliveryIsNotSkipped(t *testing.T) {
	f := newAssignFixture(t)
	if _, err := f.assign("12", "ben", nil); err != nil {
		t.Fatal(err)
	}
	saveCoreDelivery(t, f.root, "ben", "submitted")
	picked, _, unresolved := f.env.pickSlots(bg, f.root, worker.LoadRegistryTolerant(f.root), f.set, "12", 1)
	if len(picked) != 1 || picked[0].Name() != "ben" || len(unresolved) != 0 {
		t.Errorf("picked %v, unresolved %v; the holder must resume", picked, unresolved)
	}
}

// A pre-chosen slot is held to the same filter as an idle one.
func TestPickSkipsPreChosenSlotWithUnresolvedDelivery(t *testing.T) {
	f := newAssignFixture(t)
	saveCoreDelivery(t, f.root, "dana", "unknown")
	reg := worker.LoadRegistryTolerant(f.root)
	picked, _, unresolved := f.env.pickSlots(bg, f.root, reg, f.set, "13", 1, reg.Slot("dana"))
	if len(picked) != 1 || picked[0].Name() == "dana" || len(unresolved) != 1 || !strings.Contains(unresolved[0], "dana (Core delivery unknown)") {
		t.Errorf("picked %v, unresolved %v", picked, unresolved)
	}
}

// holdGate holds the land lock as a gate for holder while fn runs.
func holdGate(t *testing.T, root, holder string, fn func()) {
	t.Helper()
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	path := rotastate.File(cd, "land") + worker.LandHolderSuffix
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	holdLandLock(t, root, func() {
		if err := os.WriteFile(path, worker.EncodeLandHolder(root, strings.Split(holder, ",")...), 0o644); err != nil {
			t.Fatal(err)
		}
		fn()
	})
}

// A dispatch refused at stage dispatch (a dialog on a fresh pane) names the
// plain re-run in its hint, and that re-run resumes the same claim.
func TestAssignDispatchRefusalHintsAtPlainRerun(t *testing.T) {
	f := newAssignFixture(t)
	f.host.sendErr = host.ErrDialogOpen
	_, err := f.assign("12", "ben", nil)
	var we *exitcode.Error
	if !errors.As(err, &we) || stageOf(t, err).Stage != "dispatch" {
		t.Fatalf("want a dispatch-stage refusal: %v", err)
	}
	if want := "rota round assign 12 --agent ben"; !strings.Contains(we.Hint, want) {
		t.Fatalf("hint %q must name %q", we.Hint, want)
	}
	first := f.be.claims["12"]
	f.host.sendErr = nil
	res, err := f.assign("12", "ben", nil)
	if err != nil || !res.Dispatched {
		t.Fatalf("plain re-run must resume: %v %+v", err, res)
	}
	if got := f.be.claims["12"]; got != first || len(f.be.more["12"]) != 0 {
		t.Errorf("claim after re-run %q (more %v), want %q alone", got, f.be.more["12"], first)
	}
}

// corruptingHost fails the send and leaves the registry unreadable, so the
// idle mark the failed dispatch writes next cannot land.
type corruptingHost struct {
	*hostFake
	root string
}

func (c *corruptingHost) Send(context.Context, string, string, string) error {
	os.WriteFile(worker.RegistryPath(c.root), []byte(`{"slots": [{"name": "ben"`), 0o644)
	return errors.New("pane refused input")
}

// A registry write that fails after a failed dispatch leaves the slot busy
// with no pane: the error must reach the caller, not vanish.
func TestAssignReportsAFailedIdleMarkAfterADispatchFailure(t *testing.T) {
	f := newAssignFixture(t)
	f.wire(func(w *worker.Env) {
		w.NewHost = func(host.Kind) host.Host { return &corruptingHost{hostFake: f.host, root: f.root} }
	})
	_, err := f.assign("12", "ben", nil)
	var xe *exitcode.Error
	if !errors.As(err, &xe) || !strings.Contains(xe.Hint, "mark slot ben idle failed") {
		t.Fatalf("the failed idle mark must surface with the dispatch error: %v", err)
	}
}
