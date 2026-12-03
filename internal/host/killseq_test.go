package host

import (
	"strings"
	"testing"
	"time"
)

// The shared sequence closes before it polls, and a failed pre-close query
// refuses even when everything polls gone.
func TestRunKillOrdersCloseBeforeProofAndHonoursUnverifiedBefore(t *testing.T) {
	for _, before := range []bool{false, true} {
		var log []string
		d := &Deps{KillWait: 2, Alive: func(int) bool { return false }, Sleep: func(d time.Duration) {}}
		out, err := runKill(killSteps{
			deps: d, procs: processEvidence{{PID: 7}}, unverifiedBefore: before,
			close: func() error { log = append(log, "close"); return nil },
			gone:  func() presence { log = append(log, "gone"); return presentGone },
		})
		if err != nil || strings.Join(log, ",") != "close,gone" {
			t.Fatalf("before=%v: log=%v err=%v", before, log, err)
		}
		if out.ok == before {
			t.Errorf("before=%v: ok=%v", before, out.ok)
		}
		werr := out.err("w1", "tmux", "window x")
		if before != (werr != nil && strings.Contains(werr.Error(), "could not be verified (window x): tmux query failed before the close")) {
			t.Errorf("before=%v: wording %v", before, werr)
		}
	}
}

// A pid recycled by an unrelated process during the poll must not read as the
// original surviving, whichever backend supplied the evidence: tmux (pid read
// just before the close, start time taken there) and the shared seam itself.
func TestTmuxKillIgnoresPidRecycledDuringPoll(t *testing.T) {
	closed := false
	f := &fake{handler: func(_ string, args []string) Result {
		switch args[0] {
		case "kill-window":
			closed = true
		case "list-windows":
			if !closed {
				return Result{Stdout: "w1 4242\n"}
			}
		}
		return Result{}
	}}
	p := &pidTable{alive: map[int]bool{}, start: map[int]uint64{}, hidden: map[int]bool{}}
	p.set(4242, true, 100)
	d := deps(f, nil, &clock{})
	d.Alive, d.Start = p.isAlive, p.startOf
	// kill-window ends the original; a stranger takes its pid.
	inner := f.handler
	f.handler = func(c string, args []string) Result {
		if args[0] == "kill-window" {
			p.set(4242, true, 200)
		}
		return inner(c, args)
	}
	if err := New(Tmux, d).Kill(bg, "w1", "rota:w1"); err != nil {
		t.Fatalf("recycled pid blocked the kill: %v", err)
	}
}

func TestRunKillPidOnlyEvidenceStillBlocksWhenStartUnreadable(t *testing.T) {
	d := Deps{KillWait: 2, Alive: func(int) bool { return true }, Start: func(int) (uint64, bool) { return 0, false }, Sleep: func(time.Duration) {}}
	out, err := runKill(killSteps{
		deps: &d, procs: observeProcesses(d, []int{7}),
		close: func() error { return nil },
		gone:  func() presence { return presentGone },
	})
	if err != nil || out.ok || len(out.alive) != 1 {
		t.Fatalf("pid-only evidence must stay fail-closed: out=%+v err=%v", out, err)
	}
}
