package postgate

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
)

// A train that refused one member names the targets that would carry that
// member's commits onto the base if they landed without it.
func TestRunTrainNamesTargetsBuiltOnTheCulprit(t *testing.T) {
	dir := gittest.NewRepo(t, "main")
	branch := func(name, from string) {
		gittest.Run(t, dir, "checkout", "-q", "-b", name, from)
		gittest.Commit(t, dir, name, name+".txt", name)
	}
	branch("under", "main")
	branch("refused", "under")
	branch("stacked", "refused")
	gittest.Run(t, dir, "branch", "twin", "refused")
	branch("apart", "main")
	// The refused branch moved on after "stacked" was cut from it.
	gittest.Run(t, dir, "checkout", "-q", "refused")
	gittest.Commit(t, dir, "more", "more.txt", "more")
	gittest.Run(t, dir, "branch", "same", "refused")
	// A merged branch leaves shared commits that the base already holds.
	branch("old", "main")
	gittest.Run(t, dir, "checkout", "-q", "main")
	gittest.Run(t, dir, "merge", "-q", "--no-ff", "--no-edit", "old")
	branch("late", "main")
	gittest.Run(t, dir, "checkout", "-q", "refused")
	gittest.Run(t, dir, "merge", "-q", "--no-edit", "main")

	names := []string{"under", "refused", "stacked", "twin", "same", "apart", "late", "gone", "unrecorded"}
	targets := map[string]GateTarget{}
	for _, n := range names {
		targets[n] = GateTarget{Branch: n}
	}
	targets["unrecorded"] = GateTarget{}
	run := func(culprit string, landed []string, runErr error) []string {
		e := Env{Book: &fakeBook{targets: targets}, Runner: fakeRunner{train: func(context.Context, TrainOpts) (TrainResult, error) {
			return TrainResult{Base: "main", Verdict: landing.GateVerdictBlocked, Culprit: culprit, Landed: landed}, runErr
		}}}
		return e.Run(context.Background(), dir, Request{Train: &TrainOpts{Targets: names, Base: "main"}}).Train.BuiltOnCulprit
	}
	// "under", "twin" and "same" lie below the refused tip: git cannot tell what
	// the branch was built on from an older copy of it, so all count as under it.
	if got, want := run("refused", nil, errors.New("held")), []string{"stacked", "gone", "unrecorded"}; !reflect.DeepEqual(got, want) {
		t.Errorf("built on the refused branch: %v, want %v", got, want)
	}
	if got, want := run("same", nil, nil), []string{"refused", "stacked", "gone", "unrecorded"}; !reflect.DeepEqual(got, want) {
		t.Errorf("built on its twin: %v, want %v", got, want)
	}
	if got := run("refused", []string{"apart"}, nil); got != nil {
		t.Errorf("a train that landed members asks nothing: %v", got)
	}
}
