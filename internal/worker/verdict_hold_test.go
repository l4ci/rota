package worker

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/verdict"
)

func TestGateConcernsHoldSurvivesVerdictOptOut(t *testing.T) {
	w := newWorld(t, ghURL)
	if _, err := verdict.AddBranch(w.dir, "w1", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: "abc1234", Hold: true}); err != nil {
		t.Fatal(err)
	}
	res, err := w.gate(false, GateOpts{CheckOnly: true, NoVerdict: true})
	var blocked *verdict.BlockedError
	if !errors.As(err, &blocked) || !blocked.Stale || !strings.Contains(err.Error(), "rota verdict add w1 --release-hold") || res.Verdict != landing.GateVerdictBlocked || w.onMain("work.txt") {
		t.Fatalf("explicit hold must survive a train's verdict opt-out: %+v %v", res, err)
	}
}

func TestTrainConcernsHoldRecordedDuringVerify(t *testing.T) {
	markers := t.TempDir()
	started, release := filepath.Join(markers, "started"), filepath.Join(markers, "release")
	w := trainWorld(t, fmt.Sprintf("touch %s; while [ ! -f %s ]; do sleep 0.02; done", started, release), "b1", "b2")
	head := gittest.Run(t, w.dir, "rev-parse", "b2")
	type answer struct {
		result landing.TrainResult
		err    error
	}
	finished := make(chan answer, 1)
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })
	go func() { r, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}}); finished <- answer{r, err} }()
	waitFile(t, started, 30*time.Second)
	if _, err := verdict.AddBranch(w.dir, "b2", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head, Hold: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-finished:
		var blocked *verdict.BlockedError
		if !errors.As(got.err, &blocked) || !strings.Contains(got.err.Error(), "hold") || !w.onMain("b1.txt") || w.onMain("b2.txt") {
			t.Fatalf("late hold: %+v %v; b1=%v b2=%v", got.result, got.err, w.onMain("b1.txt"), w.onMain("b2.txt"))
		}
		if r := got.result; r.Verdict != landing.GateVerdictBlocked || r.Culprit != "b2" || !r.Refused(got.err) || !slices.Equal(r.Landed, []string{"b1"}) {
			t.Errorf("late hold must refuse with its verdict and culprit: %+v", r)
		}
		rows, err := ledger.Load(w.dir)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rows, func(e ledger.Entry) bool {
			return e.Kind == ledger.KindTrain && e.Verdict() == landing.GateVerdictBlocked
		}) {
			t.Errorf("no train row: %+v", rows)
		}
		if !slices.ContainsFunc(rows, func(e ledger.Entry) bool {
			return e.Kind == ledger.KindGate && e.Slot == "b2" && e.Verdict() == landing.GateVerdictBlocked
		}) {
			t.Errorf("no gate row for the held member: %+v", rows)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("train did not finish after verify was released")
	}
}

func TestTrainConcernsHoldBeforePlanning(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	head := gittest.Run(t, w.dir, "rev-parse", "b2")
	if _, err := verdict.AddBranch(w.dir, "b2", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head, Hold: true}); err != nil {
		t.Fatal(err)
	}
	r, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err == nil || !strings.Contains(err.Error(), "hold") || r.Verdict != landing.GateVerdictBlocked || w.onMain("b1.txt") || w.onMain("b2.txt") {
		t.Fatalf("held plan: %+v %v", r, err)
	}
}

func TestTrainConcernsWithoutHoldStillLands(t *testing.T) {
	w := trainWorld(t, "true", "b1", "b2")
	head := gittest.Run(t, w.dir, "rev-parse", "b2")
	if _, err := verdict.AddBranch(w.dir, "b2", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: head}); err != nil {
		t.Fatal(err)
	}
	r, err := w.train(TrainOpts{Targets: []string{"b1", "b2"}})
	if err != nil || r.Verdict != landing.GatePass || !w.onMain("b1.txt") || !w.onMain("b2.txt") {
		t.Fatalf("plain CONCERNS: %+v %v", r, err)
	}
}

func TestReviewProbeHeldHeadIsStale(t *testing.T) {
	w := newWorld(t, ghURL)
	if _, err := verdict.AddBranch(w.dir, "w1", verdict.Record{Kind: verdict.ReviewSpec, Verdict: verdict.Concerns, Sha: "abc1234", Hold: true}); err != nil {
		t.Fatal(err)
	}
	r, err := w.gate(false, GateOpts{ReviewsOnly: true})
	var blocked *verdict.BlockedError
	if !errors.As(err, &blocked) || !blocked.Hold || !blocked.Stale || r.Verdict != landing.GateVerdictBlocked {
		t.Fatalf("held probe: %+v %v", r, err)
	}
}
