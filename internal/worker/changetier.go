package worker

import (
	"context"
	"fmt"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/tracker"
)

// ChangeSources is where a diff's change tier is read from (#2348). The verb,
// review depth, gate and train share the classification policy and Door handling,
// so they agree on the tier and its reason.
type ChangeSources struct {
	// Policy is change.*; PolicyErr is the error of a malformed one.
	Policy    change.Policy
	PolicyErr error
	Git       git.Runner
	Dir       string
	Span      string // base...head
	// PRBody reads the PR description for its Door line; nil when there is no PR.
	PRBody func() (string, error)
	// Door, when set, is the already-read Door line and replaces PRBody (#3927).
	Door func() (bool, error)
}

// DoorLine turns a PR-body reader into the Door fact: the one place a body is
// parsed for "Door: one-way". It memoizes, so the tier and the depth of one
// decision share a single read and parse. nil in, nil out (no PR).
func DoorLine(read func() (string, error)) func() (bool, error) {
	if read == nil {
		return nil
	}
	var done, door bool
	var err error
	return func() (bool, error) {
		if !done {
			done = true
			var body string
			body, err = read()
			door = config.DoorOneWay(body)
		}
		return door, err
	}
}

// ClassifyChange reads the diff and the PR body and puts the change in a tier.
// It fails closed: a malformed policy, a diff it cannot read or a PR body it
// cannot read (other than no forge CLI) gives full with a reason saying so,
// never a cheaper tier and never an error.
func ClassifyChange(ctx context.Context, s ChangeSources) change.Result {
	full := func(lines int, why string) change.Result {
		return change.Result{Tier: change.TierFull, Reason: why, Lines: lines}
	}
	if s.PolicyErr != nil {
		return s.classify(change.Input{Lines: -1})
	}
	files, err := git.DiffFiles(ctx, s.Git, s.Dir, s.Span)
	if err != nil {
		return full(-1, fmt.Sprintf("could not list the files of %s: %v", s.Span, err))
	}
	lines, counted, err := git.ChangedLinesCounted(ctx, s.Git, s.Dir, s.Span)
	if err != nil {
		return full(-1, fmt.Sprintf("could not count the changed lines of %s: %v", s.Span, err))
	}
	if !counted {
		lines = -1 // a binary entry has no line count, so the diff is never small
	}
	return s.classify(change.Input{Files: files, Lines: lines})
}

// classify applies the policy and lazy Door read to one measured diff. The
// review depth supplies its own measurement so both decisions share the facts.
func (s ChangeSources) classify(in change.Input) change.Result {
	if s.PolicyErr != nil {
		return change.Result{Tier: change.TierFull, Lines: -1, Reason: fmt.Sprintf("%v; run rota config check", s.PolicyErr)}
	}
	res := change.Classify(in, s.Policy)
	// Only a Door line can lift a cheaper tier, so a full one skips the read.
	readDoor := s.Door
	if readDoor == nil {
		readDoor = DoorLine(s.PRBody)
	}
	if res.Tier == change.TierFull || readDoor == nil {
		return res
	}
	door, err := readDoor()
	if err != nil && !tracker.IsCLIMissing(err) {
		return change.Result{Tier: change.TierFull, Lines: in.Lines, Reason: fmt.Sprintf("could not read the PR body for its Door line: %v", err)}
	}
	in.Door = door
	return change.Classify(in, s.Policy)
}
