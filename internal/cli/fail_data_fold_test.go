package cli

import (
	"bytes"
	"flag"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/worker"
)

// failEnvelope runs a one-verb tree whose verb returns res and err, and
// returns the exit code and the decoded --json envelope data.
func failEnvelope(t *testing.T, res Result, err error) (int, map[string]any) {
	t.Helper()
	leaf := &Command{Name: "boom", Fence: fenceAllowed, Verb: func(*flag.FlagSet) RunFunc {
		return func(*Ctx, []string) (Result, error) { return res, err }
	}}
	root := &Command{Name: "rota", Subs: []*Command{leaf}}
	var out, errb bytes.Buffer
	code := run(root, testDeps(), []string{"--json", "boom"}, strings.NewReader(""), &out, &errb)
	return code, data(t, out.String())
}

// Every refusal that carries BlockData names its blocker in the envelope,
// whatever the verb copied into Result.Data (the reset guard copied nothing).
func TestFailWithFoldsBlockDataIntoEnvelope(t *testing.T) {
	for name, tc := range map[string]struct {
		res         Result
		bd          worker.BlockData
		wantBlocked string
		wantChanged bool
	}{
		"no result data": {Result{}, worker.BlockData{BlockedBy: blockedby.ResetGuard, Changed: true}, blockedby.ResetGuard, true},
		"verb data kept": {Result{Data: jsonx.Obj("slot", "dana", "changed", false)}, worker.BlockData{BlockedBy: blockedby.ResetGuard}, blockedby.ResetGuard, false},
		// The verb changed state around the step that refused (assign kept its claim,
		// a review relay posted its escalation): BlockData.Changed must not undo that.
		"verb changed true kept":  {Result{Data: jsonx.Obj("changed", true)}, worker.BlockData{BlockedBy: blockedby.ResetGuard}, blockedby.ResetGuard, true},
		"block changed true kept": {Result{Data: jsonx.Obj("changed", false)}, worker.BlockData{BlockedBy: blockedby.Dispatch, Changed: true}, blockedby.Dispatch, true},
		"max bounces escalation":  {Result{Data: jsonx.Obj("escalated", true, "changed", true)}, worker.BlockData{BlockedBy: blockedby.MaxBounces}, blockedby.MaxBounces, true},
	} {
		code, d := failEnvelope(t, tc.res, &Error{Exit: ExitRefused, Message: "slot holds work", Data: tc.bd})
		if code != ExitRefused {
			t.Fatalf("%s: exit %d, want 4", name, code)
		}
		if d["blockedBy"] != tc.wantBlocked || d["changed"] != tc.wantChanged {
			t.Errorf("%s: data %v, want blockedBy %q changed %v", name, d, tc.wantBlocked, tc.wantChanged)
		}
	}
	_, d := failEnvelope(t, Result{Data: jsonx.Obj("slot", "dana")}, &Error{Exit: ExitRefused, Message: "x", Data: worker.BlockData{BlockedBy: blockedby.Dispatch}})
	if d["slot"] != "dana" {
		t.Errorf("verb field slot lost: %v", d)
	}
}

// Exit 5 keeps the folded data when the error sets KeepData (dropping it
// without KeepData is covered by TestExit5DataWithoutKeepDataIsCaught).
func TestFailWithExit5KeepsBlockDataWithKeepData(t *testing.T) {
	bd := worker.BlockData{BlockedBy: blockedby.Host}
	if _, d := failEnvelope(t, Result{}, &Error{Exit: ExitUnavailable, Message: "x", Data: bd, KeepData: true}); d["blockedBy"] != blockedby.Host {
		t.Errorf("exit 5 with KeepData lost blockedBy: %v", d)
	}
}

// A verb that returns no data still reports the data its error carries (the
// tracker refusals set it on Error.Data); a verb's own data wins.
func TestFailWithFallsBackToErrorDataOnlyWhenVerbHasNone(t *testing.T) {
	carried := jsonx.Obj("blockedBy", "forge")
	if _, d := failEnvelope(t, Result{}, &Error{Exit: ExitRefused, Message: "x", Data: carried}); d["blockedBy"] != "forge" {
		t.Errorf("error data not reported: %v", d)
	}
	if _, d := failEnvelope(t, Result{Data: jsonx.Obj("own", true)}, &Error{Exit: ExitRefused, Message: "x", Data: carried}); d["own"] != true || d["blockedBy"] != nil {
		t.Errorf("verb data must win: %v", d)
	}
}
