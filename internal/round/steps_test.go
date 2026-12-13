package round

import (
	"errors"
	"reflect"
	"testing"
)

// Seam tests for the assign step list: the plan is made by the
// verb's own planner, the steps are the ones the verb runs, and a failure is
// injected by a step appended after the prefix under test.

func stepNames(steps []step) []string {
	var names []string
	for _, s := range steps {
		names = append(names, s.name)
	}
	return names
}

// assignPlan is the plan and steps of assigning id to agent on the fixture's
// started round.
func (f *moveFx) assignPlan(t *testing.T, id, agent string) []step {
	t.Helper()
	it, err := f.be.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	o := AssignOpts{ID: id, Agent: agent}
	res := &Assigned{ID: it.ID, Type: it.Type}
	run, stop, err := f.env.planAssign(bg, f.root, f.be, o, it, nil, f.set.Tier, "", res)
	if err != nil || stop {
		t.Fatalf("plan: stop=%v err=%v", stop, err)
	}
	steps, _, err := f.env.assignSteps(bg, f.root, f.be, o, it, run, f.env.currentRound(bg, f.root), res)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}

var assignMarkSteps = []string{"queue the slot's PR", "claim", "reserve the slot", "in-progress", "comment",
	"reset the slot onto its branch", "bind the slot", "start the item clock"}

func TestAssignStepsOrder(t *testing.T) {
	f := newMoveFx(t)
	names := stepNames(f.assignPlan(t, "13", "dana"))
	if len(names) <= len(assignMarkSteps) || !reflect.DeepEqual(names[:len(assignMarkSteps)], assignMarkSteps) {
		t.Errorf("marks, then the delivery: %v", names)
	}
}

// A failure after each assign step takes the claim and the state back and
// leaves the slot unbound. The comment, the reset and the item clock have no
// undo: the comment is deduplicated and the rest are overwritten by a retry.
func TestAssignStepFailureCompensates(t *testing.T) {
	boom := errors.New("boom")
	for k := 1; k <= len(assignMarkSteps); k++ {
		name := assignMarkSteps[k-1]
		t.Run(name, func(t *testing.T) {
			f := newMoveFx(t)
			steps := append(f.assignPlan(t, "13", "dana")[:k:k], step{name: "boom", do: func() error { return boom }})
			err := runSteps(steps)
			var se *StageError
			if !errors.As(err, &se) || se.Stage != "boom" || !errors.Is(err, boom) || len(se.Residual) != 0 {
				t.Fatalf("want a clean rollback: %v", err)
			}
			if c := f.be.claims["13"]; c != "" {
				t.Errorf("claim left behind: %q", c)
			}
			if st := f.be.bstates["13"]; st != "" {
				t.Errorf("state left behind: %q", st)
			}
			// The reset step has no undo, so dana may stay on the branch; the binding goes.
			if d := f.slot("dana"); d.Task() != "" || d.ClaimID() != "" {
				t.Errorf("dana still bound: task %q claim %q", d.Task(), d.ClaimID())
			}
		})
	}
}

func TestAssignStepsSkipWhatAResumeAlreadyDid(t *testing.T) {
	f := newMoveFx(t)
	byName := map[string]step{}
	for _, s := range f.assignPlan(t, "12", "ben") { // ben already holds 12
		byName[s.name] = s
	}
	if !byName["comment"].skip() {
		t.Error("a resume posts no second comment")
	}
	if !byName["queue the slot's PR"].skip() {
		t.Error("a slot that holds only this issue queues no PR")
	}
}
