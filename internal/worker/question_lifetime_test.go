package worker

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/stamp"
)

const (
	askedLine = "ROTA-BLOCKED w1: Which next?\n"
	newPRURL  = "https://github.com/o/r/pull/8"
)

var (
	resting = host.AgentStatus{State: host.StatusIdle}
	working = host.AgentStatus{State: host.StatusWorking}
)

// questionFx is a slot whose question a wait has already returned.
type questionFx struct {
	t   *testing.T
	dir string
	h   *waitHost
	e   Env
}

func deliveredQuestion(t *testing.T, before func(*Slot)) questionFx {
	t.Helper()
	f := questionFx{t: t, dir: waitProject(t, 1, map[string]string{"w1": "w9:t1"}), h: newWaitHost("tmux")}
	f.e = envWith(f.h)
	f.h.set("w1", "running rota worker send\n", working)
	if _, err := UpdateSlot(f.dir, "w1", func(s *Slot) {
		if before != nil {
			before(s)
		}
		s.SetEvent(EventQuestion, "Which next?", stamp.Format(f.e.Now()))
		s.MarkState("blocked", stamp.Format(f.e.Now()))
	}); err != nil {
		t.Fatal(err)
	}
	if res := f.wait(); res.State != StateBlocked || res.Evidence != "Which next?" {
		t.Fatalf("delivery: %+v", res)
	}
	return f
}

func (f questionFx) wait() WaitResult {
	f.t.Helper()
	res, err := f.e.Wait(bg, f.dir, WaitOpts{Timeout: 40 * time.Millisecond, RememberPrompts: true})
	if err != nil {
		f.t.Fatal(err)
	}
	return res
}

// reads shows the pane to a re-armed watch, which must stay quiet.
func (f questionFx) reads(text string, native host.AgentStatus) {
	f.t.Helper()
	f.h.set("w1", text, native)
	if res := f.wait(); !res.TimedOut {
		f.t.Fatalf("pane %q woke the watch: %+v", text, res)
	}
}

func (f questionFx) slot() *Slot { return LoadRegistryTolerant(f.dir).Slot("w1") }

// An answer typed into the pane retires the question once work that began
// after the sending turn's rest is seen, so whatever the pane shows next is
// news. The asked line stays on screen in the second case, as in a real pane.
func TestAnswerTypedInPaneFreesLaterPaneReports(t *testing.T) {
	for _, rest := range []struct{ name, text, state, evidence string }{
		{"done", "ROTA-DONE w1 " + newPRURL + "\n", StateDone, newPRURL},
		{"blocked", "ROTA-BLOCKED w1: another?\n", StateBlocked, "another?"},
		{"idle", "all finished\n", StateIdle, noSentinelBase},
	} {
		for name, busy := range map[string]string{"scrolled": "working on it\n", "asked line visible": askedLine + "> use A\nworking on it\n"} {
			t.Run(rest.name+"/"+name, func(t *testing.T) {
				f := deliveredQuestion(t, nil)
				f.reads(askedLine, resting)
				f.reads(busy, working)
				if HasQuestion(f.slot()) {
					t.Fatal("work after the rest did not retire the question")
				}
				f.h.set("w1", rest.text, resting)
				if res := f.wait(); res.State != rest.state || res.Evidence != rest.evidence {
					t.Fatalf("later %s report hidden: %+v", rest.name, res)
				}
				if rest.state == StateDone && f.slot().PR() != newPRURL {
					t.Fatalf("PR not recorded: %q", f.slot().PR())
				}
			})
		}
	}
}

// The turn that sent the question is not an answer to it, and neither its rest
// nor a pane that only redraws is news.
func TestSendingTurnKeepsQuestion(t *testing.T) {
	for _, rest := range []string{askedLine, "", "ROTA-BLOCKED w1: Which next, A or B?\n"} {
		f := deliveredQuestion(t, nil)
		f.reads("still finishing\n", working)
		f.reads("still finishing more\n", working)
		f.reads(rest, resting)
		f.reads(rest, resting)
		if !HasQuestion(f.slot()) {
			t.Fatalf("rest %q: the sending turn retired its own question", rest)
		}
	}
}

// With no watch armed the busy read can be missed; a sentinel that is not the
// one the sending turn rested on still proves a new turn.
func TestNewSentinelIsNewsWithoutABusyRead(t *testing.T) {
	for _, tc := range []struct{ text, state, evidence string }{
		{"ROTA-DONE w1 " + newPRURL + "\n", StateDone, newPRURL},
		{"ROTA-BLOCKED w1: another?\n", StateBlocked, "another?"},
	} {
		f := deliveredQuestion(t, nil)
		f.reads(askedLine, resting)
		f.h.set("w1", tc.text, resting)
		if res := f.wait(); res.State != tc.state || res.Evidence != tc.evidence {
			t.Fatalf("%q hidden behind the question: %+v", tc.text, res)
		}
		if HasQuestion(f.slot()) {
			t.Fatalf("%q did not retire the question", tc.text)
		}
	}
}

// A done from before the question is scrollback, not a completion: one the slot
// recorded with its PR, or one a watch had returned.
func TestOldDoneDoesNotRetireQuestion(t *testing.T) {
	const old = "https://github.com/o/r/pull/7"
	for evidence, before := range map[string]func(*Slot){
		old:          func(s *Slot) { s.SetPR(old); s.MarkState("done", "") },
		"issues:#41": func(s *Slot) { s.MarkState("done", ""); s.SetSeen(seenKey(StateDone, "issues:#41")) },
	} {
		f := deliveredQuestion(t, before)
		for range 3 {
			f.reads("ROTA-DONE w1 "+evidence+"\n", resting)
		}
		if !HasQuestion(f.slot()) {
			t.Fatalf("old ROTA-DONE %s retired the question", evidence)
		}
	}
}

// A question no watch has returned outlives every pane read: activity before
// its delivery cannot lose it.
func TestActivityKeepsUndeliveredQuestion(t *testing.T) {
	dir := waitProject(t, 1, map[string]string{"w1": "w9:t1"})
	h := newWaitHost("tmux")
	e := envWith(h)
	if _, err := UpdateSlot(dir, "w1", func(s *Slot) {
		s.SetEvent(EventQuestion, "Which next?", stamp.Format(e.Now()))
		s.MarkState("blocked", "")
	}); err != nil {
		t.Fatal(err)
	}
	for _, native := range []host.AgentStatus{resting, working} {
		h.set("w1", "", native)
		if _, err := e.Poll(bg, dir, PollOpts{Slot: "w1"}); err != nil {
			t.Fatal(err)
		}
	}
	if res, err := e.Wait(bg, dir, WaitOpts{Timeout: 40 * time.Millisecond}); err != nil || res.Evidence != "Which next?" {
		t.Fatalf("undelivered question lost: %+v %v", res, err)
	}
}

// A limit or a prompt has the pane's own cursor: once per arrival, and its end
// does not bring the question back.
func TestPaneStateIsReturnedOnceBesideQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, text, state string
		native            host.AgentStatus
	}{
		{"limited", "You've hit your limit\nAdd funds to continue\n", StateLimited, resting},
		{"permission", "Do you want to proceed?", StateNeedsPermission, host.AgentStatus{State: host.StatusBlocked}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := deliveredQuestion(t, nil)
			f.h.set("w1", tc.text, tc.native)
			if res := f.wait(); res.State != tc.state {
				t.Fatalf("first: %+v", res)
			}
			for range 3 {
				f.reads(tc.text, tc.native)
			}
			f.reads(askedLine, resting)
			if !HasQuestion(f.slot()) {
				t.Fatal("the question is gone")
			}
		})
	}
}

func (f questionFx) keepsQuestion() {
	f.t.Helper()
	if s := f.slot(); !HasQuestion(s) || s.Event().Body != "Which next?" {
		f.t.Fatalf("the question is gone: %+v", s.Event())
	}
}

func (f questionFx) poll() PollRow {
	f.t.Helper()
	res, err := f.e.Poll(bg, f.dir, PollOpts{Slot: "w1"})
	if err != nil || len(res.Slots) != 1 {
		f.t.Fatalf("poll: %+v %v", res, err)
	}
	return res.Slots[0]
}

// A login or model problem is the provider's text, not the question's: it is
// returned once with its own reason, and proves nothing about the turn.
func TestProviderFaultIsReportedBesideQuestion(t *testing.T) {
	for _, tc := range []struct{ name, kind, text, reason string }{
		{"logged out", harness.Claude, "Login expired · Please run /login\n", "slot is logged out"},
		{"refused model", harness.OpenCode, opencodePane(t, "invalid-model"), "model opencode-go/qwen3.6-plus was refused"},
	} {
		for _, rested := range []bool{false, true} {
			for _, native := range []host.AgentStatus{{}, resting, working} {
				t.Run(fmt.Sprintf("%s/rested=%v/native=%s", tc.name, rested, native.State), func(t *testing.T) {
					f := deliveredQuestion(t, func(s *Slot) { s.Raw().Set("kind", tc.kind) })
					if rested {
						f.reads(askedLine, resting)
					}
					before := f.slot().Event().Rested
					f.h.set("w1", tc.text, native)
					if row := f.poll(); row.State != StateBlocked || !strings.HasPrefix(row.Evidence, tc.reason) {
						t.Fatalf("poll hides the fault: %+v", row)
					}
					if res := f.wait(); res.State != StateBlocked || !strings.HasPrefix(res.Evidence, tc.reason) {
						t.Fatalf("wait hides the fault: %+v", res)
					}
					for range 3 {
						f.reads(tc.text, native)
					}
					if row := f.poll(); !strings.HasPrefix(row.Evidence, tc.reason) {
						t.Fatalf("later poll hides the fault: %+v", row)
					}
					f.reads(tc.text, native)
					// Status is the third reader that can record a rest.
					if err := MarkQuestionRest(f.dir, f.slot(), tc.text, host.StatusIdle); err != nil {
						t.Fatal(err)
					}
					f.keepsQuestion()
					if got := f.slot().Event().Rested; got != before {
						t.Fatalf("the fault counted as the asking turn's rest: %q", got)
					}
					f.reads(askedLine, resting)
					f.keepsQuestion()
				})
			}
		}
	}
}

// reported is a slot without a PR whose done a poll recorded before it asked.
func reported(evidence string) func(*Slot) {
	return func(s *Slot) {
		s.MarkState("done", "")
		s.SetReviewResult(ParseReviewResult(evidence))
		if id, ok := ParseFindingDone(evidence); ok {
			s.SetFinding(id)
		}
	}
}

// A done without a PR is as old as one with: only a different one is news.
func TestOldDoneWithoutPRDoesNotRetireQuestion(t *testing.T) {
	for _, old := range []string{"issues:#41", "issues: 41, #42", "issues:none", "finding:c_41", "finding: c_41"} {
		t.Run(old, func(t *testing.T) {
			f := deliveredQuestion(t, reported(old))
			for range 3 {
				f.reads("ROTA-DONE w1 "+old+"\n", resting)
			}
			f.keepsQuestion()
			f.h.set("w1", "ROTA-DONE w1 "+old+"\nROTA-DONE w1 issues:#43\n", resting)
			if res := f.wait(); res.State != StateDone || res.Evidence != "issues:#43" {
				t.Fatalf("a done printed after the question is hidden: %+v", res)
			}
			if HasQuestion(f.slot()) {
				t.Fatal("a done printed after the question did not retire it")
			}
		})
	}
}

// The slot is blocked, not done, when it asks again.
func TestOldDoneDoesNotRetireSecondQuestion(t *testing.T) {
	f := deliveredQuestion(t, func(s *Slot) {
		reported("issues:#41")(s)
		s.SetEvent(EventQuestion, "First?", "")
		s.MarkState("blocked", "")
	})
	for range 2 {
		f.reads("ROTA-DONE w1 issues:#41\n", resting)
	}
	f.keepsQuestion()
}

// The first question holds what was reported before the turn; a second one that
// replaces it before any read keeps that.
func TestSecondQuestionKeepsUnreadDoneBaseline(t *testing.T) {
	f := deliveredQuestion(t, func(s *Slot) {
		s.SetEvent(EventDone, "", "")
		s.MarkState("done", "")
		s.SetEvent(EventQuestion, "First?", "")
		s.MarkState("blocked", "")
	})
	f.h.set("w1", "ROTA-DONE w1 issues:#41\n", resting)
	if res := f.wait(); res.State != StateDone || res.Evidence != "issues:#41" {
		t.Fatalf("unread report: %+v", res)
	}
	f.keepsQuestion()
}

// `worker done` records no issues. When nothing read the ROTA-DONE before the
// question, the first read reports it, and it still is not an answer.
func TestUnreadDoneBeforeQuestionIsReportedAndKeepsIt(t *testing.T) {
	f := deliveredQuestion(t, func(s *Slot) {
		s.SetEvent(EventDone, "", "")
		s.MarkState("done", "")
	})
	f.h.set("w1", "ROTA-DONE w1 issues:#41\n", resting)
	if res := f.wait(); res.State != StateDone || res.Evidence != "issues:#41" {
		t.Fatalf("unread report: %+v", res)
	}
	if got := f.slot().Issues(); len(got) != 1 || got[0] != "#41" {
		t.Fatalf("issues not recorded: %v", got)
	}
	for range 3 {
		f.reads("ROTA-DONE w1 issues:#41\n", resting)
	}
	f.keepsQuestion()
	f.h.set("w1", "ROTA-DONE w1 issues:#42\n", resting)
	if res := f.wait(); res.State != StateDone || res.Evidence != "issues:#42" || HasQuestion(f.slot()) {
		t.Fatalf("a later done: %+v, question %v", res, HasQuestion(f.slot()))
	}
}
