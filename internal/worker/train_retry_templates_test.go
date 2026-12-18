package worker

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/landing"
)

func TestTrainNarrowsPlaywrightAloneAndBisect(t *testing.T) {
	w := trainWorld(t, "check", "b1", "b2", "b3")
	w.setConfig(`{"test":{"full":["check"],"rerunTests":{"playwright":"pw {tests}"}}}`)
	e := w.env(false)
	var calls []string
	e.Shell = func(_ context.Context, dir, cmd string) (string, int) {
		var members []string
		for _, member := range []string{"b1", "b2", "b3"} {
			if _, err := os.Stat(filepath.Join(dir, member+".txt")); err == nil {
				members = append(members, member)
			}
		}
		calls = append(calls, cmd+":"+strings.Join(members, ","))
		if slices.Contains(members, "b2") {
			return "  1) a.ts:12:3 › pays\n  1 failed\n", 1
		}
		return "passed", 0
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1", "b2", "b3"}, Base: "main"})
	if err != nil || res.Verdict != landing.GateVerifyFailed || res.Culprit != "b2" || len(res.Landed) != 0 {
		t.Fatalf("expected b2 blamed without landing: %+v %v", res, err)
	}
	if slices.Contains(calls, "check:b1,b2") || slices.Contains(calls, "check:b2") || !slices.Contains(calls, "pw 'a.ts:12':b1,b2") || !slices.Contains(calls, "pw 'a.ts:12':b2") {
		t.Fatalf("bisect prefix and culprit alone must use Playwright selection without rerunCheck: %q", calls)
	}
}

func TestTrainFlakyNoteNamesRetryScope(t *testing.T) {
	// Diagnosis confirms a narrowed green with a full run before this note.
	note := unreproducedNote("check", "  1) a.ts:12:3 › pays\n  1 failed\n")
	if !strings.Contains(note, "a.ts:12:3 › pays") || !strings.HasSuffix(note, "(full retry)") {
		t.Fatalf("diagnosis note must name JS failures and the full confirmation: %s", note)
	}
}

func TestTrainNarrowRetryNote(t *testing.T) {
	w := trainWorld(t, "check", "b1")
	w.setConfig(`{"test":{"full":["check"],"rerunTests":{"playwright":"pw {tests}"}}}`)
	e := w.env(false)
	var cmds []string
	e.Shell = func(_ context.Context, _, cmd string) (string, int) {
		cmds = append(cmds, cmd)
		if len(cmds) == 1 {
			return "  1) a.ts:12:3 › pays\n  1 failed\n", 1
		}
		return "passed", 0
	}
	res, err := e.Train(bg, w.dir, TrainOpts{Targets: []string{"b1"}, Base: "main"})
	if err != nil || res.Verdict != landing.GatePass || len(res.Landed) != 1 || strings.Join(cmds, "\n") != "check\npw 'a.ts:12'" || !strings.Contains(strings.Join(res.Notes, "\n"), "(narrow retry)") {
		t.Fatalf("train must report the narrow recovery: cmds=%q res=%+v err=%v", cmds, res, err)
	}
}
