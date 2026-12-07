package worker

import (
	"bytes"
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const relayQueuedPR = "https://github.com/o/r/pull/9"

// A slot has moved on, and more than one of its PRs waits in review. An
// explicit target must reach the older PR without lending it to the new task.
func TestDispatchRelayExplicitPRSurvivesReassignment(t *testing.T) {
	w := newWorld(t, "")
	e := w.env(false)
	e.NewHost = envWith(tmuxFake()).NewHost
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetTask("6")
		s.SetBranch("next/6-task")
		s.SetHandle("rota:w1")
		s.Raw().Set("worktree", w.worker)
		d.QueuePR(QueuedPR{Issue: "5", PR: ghURL, From: "w1", Branch: "w1", Base: "main"})
		d.QueuePR(QueuedPR{Issue: "8", PR: relayQueuedPR, From: "w1", Branch: "other/8-task", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache\n"), Relay: true, PR: "7"}); err != nil {
		t.Fatal(err)
	}
	w.setPRBody("Closes #5\n\n## Approvals\n- orchestrator relay round 1\n")
	res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: "7", Base: "main", CheckOnly: true})
	if err != nil || res.Verdict != landing.GateFresh {
		t.Fatalf("explicit PR relay must pass its gate: %+v (%v)", res, err)
	}
	reg := LoadRegistryTolerant(w.dir)
	if len(reg.Slot("w1").Relays()) != 0 || len(reg.QueuedPR(relayQueuedPR).Relays) != 0 {
		t.Fatal("targeted relay leaked to the current issue or another queued PR")
	}
}

func TestDispatchRelayExplicitPRRefusesBeforeChangingState(t *testing.T) {
	for _, state := range []string{"CLOSED", "MERGED", "unlisted", "archived-only"} {
		t.Run(state, func(t *testing.T) {
			w := newWorld(t, "")
			h := tmuxFake()
			e := w.env(false)
			e.NewHost = envWith(h).NewHost
			if err := Update(w.dir, func(d *Doc) {
				s := d.Slot("w1")
				s.SetTask("6")
				s.SetHandle("rota:w1")
				s.Raw().Set("worktree", w.worker)
				if state != "unlisted" && state != "archived-only" {
					d.QueuePR(QueuedPR{Issue: "5", PR: ghURL, From: "w1", Branch: "w1", Base: "main"})
				}
				if state == "archived-only" {
					d.KeepRelays(ghURL, relayLog(1, "earlier relay"))
				}
			}); err != nil {
				t.Fatal(err)
			}
			w.forge("state", state)
			path := filepath.Join(w.dir, ".rota", "workers.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			round := 55
			_, err = e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache"), Relay: true, PR: "7", Round: &round})
			if exitOf(err) != exitcode.ExitRefused {
				t.Fatalf("%s: want exit 4, got %v", state, err)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) || h.sent != "" {
				t.Fatal("refused relay changed registry or sent input")
			}
		})
	}
}

func relayCited(t *testing.T, dir string) string {
	t.Helper()
	tgt, err := LoadRegistryTolerant(dir).GateTarget(relayQueuedPR)
	if err != nil {
		t.Fatal(err)
	}
	return CheckApprovals("## Approvals\n- ok per orchestrator relay round 1\n", tgt.Relays())
}

// A relay to a slot that holds an issue is logged where the gate reads it.
func TestDispatchRelayLoggedForHeldIssue(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	e := envWith(tmuxFake())
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR(relayQueuedPR) }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	if msg := relayCited(t, dir); msg != "" {
		t.Errorf("held slot: %s", msg)
	}
}

// A relay to a parked slot whose PR waits in review lands on the queued record
// the gate resolves the PR to, not on the parked slot.
func TestDispatchRelayLoggedForQueuedPR(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	e := envWith(tmuxFake())
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if err := Update(dir, func(d *Doc) {
		d.QueuePR(QueuedPR{Issue: "12", PR: relayQueuedPR, From: "w1", Branch: "w1/12-x", Base: "main", Round: 1})
		d.Slot("w1").Park(false, "")
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	if msg := relayCited(t, dir); msg != "" {
		t.Errorf("queued PR: %s", msg)
	}
	if n := len(LoadRegistryTolerant(dir).Slot("w1").Relays()); n != 0 {
		t.Errorf("parked slot kept %d relays the gate never reads", n)
	}
}

// A relay with no issue and no queued PR to attach to is refused instead of
// logging a record the gate never reads.
func TestDispatchRelayWithoutTargetFails(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	e := envWith(tmuxFake())
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if err := Update(dir, func(d *Doc) { d.Slot("w1").Park(false, "") }); err != nil {
		t.Fatal(err)
	}
	_, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true})
	if err == nil || !strings.Contains(err.Error(), "no issue or queued PR") {
		t.Fatalf("want explicit refusal, got %v", err)
	}
	if n := len(LoadRegistryTolerant(dir).Slot("w1").Relays()); n != 0 {
		t.Errorf("refused relay was logged (%d)", n)
	}
}

// bug-16: `worker gate <PR>` for a PR the slot never recorded resolved to an
// external target with no relay log, so a cited relay failed provenance. The
// relays of the slot holding the PR's issue are the log.
func TestGateByPRNumberUsesRelaysOfTheSlotThatNeverRecordedIt(t *testing.T) {
	w := newWorld(t, "")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w1:dana/5-x")
	w.forge("head", "dana/5-x")
	w.setPRBody("Closes #5\n\n## Approvals\n- use the cache: orchestrator relay round 2\n")
	relays := `[{"round":2,"ts":"2026-10-02T10:00:00Z","summary":"use the cache"}]`
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"),
		[]byte(`{"slots":[{"name":"w1","branch":"dana/5-x","task":"#5","relays":`+relays+`}]}`), 0o644)
	res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: "7", Base: "main", CheckOnly: true})
	if err != nil || res.Verdict == landing.GateProvenanceFail {
		t.Fatalf("verdict = %q (%v): %+v", res.Verdict, err, res)
	}
}

// A PR on another branch that merely carries the slot's issue number in its
// name (a best-of sibling, another agent's branch) did not get the slot's
// relays: provenance matches on the exact branch only.
func TestGateByPRNumberDoesNotInheritRelaysOfAnotherBranchWithTheSameIssue(t *testing.T) {
	w := newWorld(t, "")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w1:dana/5-x")
	w.forge("head", "dana/5-x")
	w.setPRBody("Closes #5\n\n## Approvals\n- use the cache: orchestrator relay round 2\n")
	relays := `[{"round":2,"ts":"2026-10-02T10:00:00Z","summary":"use the cache"}]`
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"),
		[]byte(`{"slots":[{"name":"w1","branch":"nia/5-y","task":"#5","relays":`+relays+`}]}`), 0o644)
	res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: "7", Base: "main", CheckOnly: true})
	if err != nil || res.Verdict != landing.GateProvenanceFail {
		t.Fatalf("verdict = %q (%v), want %q: %+v", res.Verdict, err, landing.GateProvenanceFail, res)
	}
}

// #3266: a relay sent about a PR stays checkable after the slot takes a new
// task. The task dispatch resets the slot's relay log, so it first keeps the
// log where the gate reads it, by PR.
func TestRelaySurvivesTheSlotsNextTask(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	e := envWith(tmuxFake())
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR(relayQueuedPR) }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "next\n"), Task: "13"}); err != nil {
		t.Fatal(err)
	}
	tgt, err := LoadRegistryTolerant(dir).GateTargetAny(relayQueuedPR)
	if err != nil {
		t.Fatal(err)
	}
	if msg := CheckApprovals("## Approvals\n- ok per orchestrator relay round 1\n", tgt.Relays()); msg != "" {
		t.Errorf("a relay that was sent must stay citable after the next task: %s", msg)
	}
	if msg := CheckApprovals("## Approvals\n- ok per orchestrator relay round 7\n", tgt.Relays()); msg == "" {
		t.Error("a relay round that was never sent must still fail")
	}
	// The next task's own PR cannot cite the previous task's relays.
	const other = "https://github.com/o/r/pull/10"
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) { s.SetPR(other) }); err != nil {
		t.Fatal(err)
	}
	next, err := LoadRegistryTolerant(dir).GateTarget(other)
	if err != nil {
		t.Fatal(err)
	}
	if msg := CheckApprovals("## Approvals\n- ok per orchestrator relay round 1\n", next.Relays()); msg == "" {
		t.Error("the next task's PR inherited the previous task's relays")
	}
}

// A second queue write after a bounce must retain the first queue's relay,
// even when the source slot has already taken another task (#3266).
func TestRequeuedPRKeepsItsRelayAfterReassignment(t *testing.T) {
	w := newWorld(t, ghURL)
	e := envWith(tmuxFake())
	if _, err := UpdateSlot(w.dir, "w1", func(s *Slot) {
		s.SetTask("5")
		s.SetHandle("rota:1")
		s.Raw().Set("base", "main")
		s.Raw().Set("worktree", w.worker)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	rec := QueuedPR{Issue: "5", Branch: "w1", PR: ghURL, Base: "main", From: "w1"}
	if err := Update(w.dir, func(d *Doc) {
		rec.Relays = d.Slot("w1").Relays()
		d.QueuePR(rec)
		d.Slot("w1").Park(false, "")
	}); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, w.worker, "switch", "-q", "main")
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "next\n"), Task: "6"}); err != nil {
		t.Fatal(err)
	}
	if err := Update(w.dir, func(d *Doc) {
		rec.Relays = d.Slot("w1").Relays()
		d.QueuePR(rec)
	}); err != nil {
		t.Fatal(err)
	}
	if msg := CheckApprovals("## Approvals\n- orchestrator relay round 1\n",
		LoadRegistryTolerant(w.dir).QueuedPR(ghURL).Relays); msg != "" {
		t.Fatalf("replacement queue record dropped the saved relay: %s", msg)
	}
	w.setPRBody("Closes #5\n\n## Approvals\n- orchestrator relay round 1\n")
	res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: "7", Base: "main", CheckOnly: true})
	if err != nil || res.Verdict != landing.GateFresh {
		t.Fatalf("requeued PR lost its real relay: %+v (%v)", res, err)
	}
	w.setPRBody("Closes #5\n\n## Approvals\n- orchestrator relay round 99\n")
	res, err = w.env(false).Gate(bg, w.dir, GateOpts{Slot: "7", Base: "main", CheckOnly: true})
	if err != nil || res.Verdict != landing.GateProvenanceFail {
		t.Fatalf("unsent relay round passed: %+v (%v)", res, err)
	}
}

func TestRelayWithoutRecordedPRSurvivesParkingAndReassignment(t *testing.T) {
	testRelaySurvivesParkingAndReassignment(t, "")
}

func TestRelayWithRecordedPRSurvivesParkingAndReassignment(t *testing.T) {
	testRelaySurvivesParkingAndReassignment(t, ghURL)
}

func testRelaySurvivesParkingAndReassignment(t *testing.T, pr string) {
	w := newWorld(t, pr)
	e := envWith(tmuxFake())
	if _, err := UpdateSlot(w.dir, "w1", func(s *Slot) {
		s.SetTask("5")
		s.SetHandle("rota:1")
		s.Raw().Set("base", "main")
		s.Raw().Set("worktree", w.worker)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(w.dir, "w1", func(s *Slot) {
		s.Park(false, "")
		// Assign binds the next issue and branch before dispatch resets relays.
		s.Bind(Binding{Task: "6", ClaimID: "w1@2"})
		s.SetBranch("next/6-task")
	}); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, w.worker, "switch", "-q", "main")
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "next\n"), Task: "6"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ head, issue, round, want string }{
		{"w1", "5", "1", landing.GateFresh},
		{"w1", "5", "99", landing.GateProvenanceFail},
		{"other/5-sibling", "5", "1", landing.GateProvenanceFail},
		{"next/6-task", "6", "1", landing.GateProvenanceFail},
	} {
		t.Run(tc.head+"/"+tc.round, func(t *testing.T) {
			if tc.head != "w1" {
				gittest.Run(t, w.worker, "push", "-q", "origin", "w1:"+tc.head)
			}
			w.forge("head", tc.head)
			w.setPRBody("Closes #" + tc.issue + "\n\n## Approvals\n- orchestrator relay round " + tc.round + "\n")
			ref := "7"
			if tc.head != "w1" {
				ref = "8" // a different PR cannot cite this task's relays
			}
			res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: ref, Base: "main", CheckOnly: true})
			if err != nil || res.Verdict != tc.want {
				t.Fatalf("gate = %+v (%v), want %s", res, err, tc.want)
			}
		})
	}
}

// A PR in neither place stays refused, and the refusal says how to aim a relay.
func TestDispatchRelayUnknownPRRefusalNamesTheWay(t *testing.T) {
	w := newWorld(t, "")
	e := w.env(false)
	e.NewHost = envWith(tmuxFake()).NewHost
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetTask("6")
		s.SetHandle("rota:w1")
		s.Raw().Set("worktree", w.worker)
	}); err != nil {
		t.Fatal(err)
	}
	_, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "x"), Relay: true, PR: "7"})
	if exitOf(err) != exitcode.ExitRefused || !strings.Contains(err.Error(), "without --pr") {
		t.Fatalf("want exit 4 naming how to target the relay, got %v", err)
	}
}

// A PR held by another slot is refused with the command that reaches it.
func TestDispatchRelayPRHeldByOtherSlotNamesDispatch(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 2, Base: "main"})
	e := envWith(tmuxFake())
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateSlot(dir, "w2", func(s *Slot) { s.SetPR(relayQueuedPR) }); err != nil {
		t.Fatal(err)
	}
	_, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "x"), Relay: true, PR: "9"})
	want := "rota worker dispatch w2 --relay --pr 9"
	if exitOf(err) != exitcode.ExitRefused || err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("want exit 4 containing %q, got %v", want, err)
	}
}

// A relay that went out but whose queued PR left the review list before it was
// logged is a refusal with a contract exit code, not a plain error (exit 70, a
// rota bug report) (#4751).
func TestDispatchRelayLostLogTargetExitsWithContractCode(t *testing.T) {
	dir := gittest.Project(t, `{}`)
	goInit(t, dir, InitOpts{Slots: 1, Base: "main"})
	f := tmuxFake()
	e := envWith(f)
	if _, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "task\n"), Task: "12"}); err != nil {
		t.Fatal(err)
	}
	if err := Update(dir, func(d *Doc) {
		d.QueuePR(QueuedPR{Issue: "12", PR: relayQueuedPR, From: "w1", Branch: "w1/12-x", Base: "main", Round: 1})
		d.Slot("w1").Park(false, "")
	}); err != nil {
		t.Fatal(err)
	}
	// the PR merges while the text is in flight
	f.onSend = func() {
		if err := Update(dir, func(d *Doc) { d.DropQueued(func(QueuedPR) bool { return true }) }); err != nil {
			t.Error(err)
		}
	}
	_, err := e.Dispatch(bg, dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use 1\n"), Relay: true})
	var xe *exitcode.Error
	if !errors.As(err, &xe) || xe.Exit != exitcode.ExitResolution || !strings.Contains(xe.Message, "relay sent") {
		t.Fatalf("want exit %d naming the sent relay, got %v", exitcode.ExitResolution, err)
	}
}

// The relay number is per session, not per log: a relay logged on a queued PR
// and one logged on the slot share one pane, so they must not share a number
// (a stale n="1" line and its ROTA-DONE would clear the new relay's pending mark).
func TestDispatchRelayNumbersAreUniqueAcrossLogs(t *testing.T) {
	w := newWorld(t, "")
	e := w.env(false)
	e.NewHost = envWith(tmuxFake()).NewHost
	if err := Update(w.dir, func(d *Doc) {
		s := d.Slot("w1")
		s.SetTask("6")
		s.SetBranch("next/6-task")
		s.SetHandle("rota:w1")
		s.Raw().Set("worktree", w.worker)
		d.QueuePR(QueuedPR{Issue: "5", PR: ghURL, From: "w1", Branch: "w1", Base: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	var got []int
	for _, pr := range []string{"7", "", "7"} {
		if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "use the cache\n"), Relay: true, PR: pr}); err != nil {
			t.Fatal(err)
		}
		got = append(got, LoadRegistryTolerant(w.dir).Slot("w1").RelayPending())
	}
	if got[0] != 1 || got[1] != 2 || got[2] != 3 {
		t.Fatalf("relay numbers in one session = %v, want [1 2 3]", got)
	}
	// A new task starts a new session: numbering restarts.
	if err := Update(w.dir, func(d *Doc) { d.Slot("w1").Dispatch("rota:w1", "9", "", "2026-11-03T10:00:00Z") }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Dispatch(bg, w.dir, DispatchOpts{Slot: "w1", BodyFile: writeBrief(t, "again\n"), Relay: true}); err != nil {
		t.Fatal(err)
	}
	if n := LoadRegistryTolerant(w.dir).Slot("w1").RelayPending(); n != 1 {
		t.Fatalf("first relay of a new session = %d, want 1", n)
	}
}

// #5039: one PR gets one provenance verdict however it is named. The relay was
// logged after the PR was recorded, so it sits in the PR-keyed archive; the
// slot-name gate, the PR-number gate and worker done all read it, and another
// PR still inherits nothing.
func TestCitableRelaysAgreeForSlotNumberAndDone(t *testing.T) {
	const archived = `[{"pr":"` + ghURL + `","relays":[{"round":2,"ts":"2026-10-02T10:00:00Z","summary":"use the cache"}]}]`
	cite := "Closes #5\n\n## Approvals\n- use the cache: orchestrator relay round 2\n## Rulings\nNone\n## Assumptions\nNone\n"
	w := newWorld(t, "")
	gittest.Run(t, w.worker, "push", "-q", "origin", "w1:dana/5-x")
	w.forge("head", "dana/5-x")
	w.setPRBody(cite)
	os.WriteFile(filepath.Join(w.dir, ".rota", "workers.json"),
		[]byte(`{"slots":[{"name":"w1","branch":"dana/5-x","task":"#5","pr":"`+ghURL+`"}],"relayLog":`+archived+`}`), 0o644)
	for _, arg := range []string{"w1", "7"} {
		res, err := w.env(false).Gate(bg, w.dir, GateOpts{Slot: arg, Base: "main", CheckOnly: true})
		if err != nil || res.Verdict == landing.GateProvenanceFail {
			t.Errorf("gate %s: verdict = %q (%v): %s", arg, res.Verdict, err, res.Err)
		}
	}
	reg := LoadRegistryTolerant(w.dir)
	sl := reg.Slot("w1")
	c := citableRelays(bg, reg, GateConfig{}, nil, sl.Relays(), ghURL, "#5", "dana/5-x")
	if msg := c.refusal(cite); msg != "" {
		t.Errorf("done's citation set refuses what the gate accepts: %s", msg)
	}
	other := citableRelays(bg, reg, GateConfig{}, nil, nil, "https://github.com/o/r/pull/10", "#5", "dana/5-y")
	if msg := other.refusal(cite); msg == "" {
		t.Error("another PR or branch of the same issue inherited the archive")
	}
}
