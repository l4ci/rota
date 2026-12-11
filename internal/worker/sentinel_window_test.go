package worker

import (
	"context"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/host"
)

const closedRelay = "<rota-relay round=\"66\" from=\"orchestrator\">\nbrief text\n</rota-relay>\n"

// AC-1 (#4093): a review worker's issues line after a closed relay, with no
// reply marker, is the worker's own done.
func TestClassifyIssuesDoneAfterClosedRelay(t *testing.T) {
	st, ev := ClassifyFor("claude", closedRelay+"filler\nROTA-DONE s1 issues:#12,#13\n", false, 60, host.AgentStatus{})
	if st != StateDone || ev != "issues:#12,#13" {
		t.Fatalf("got %s %q", st, ev)
	}
}

// AC-4: a ROTA-DONE that was not accepted says why.
func TestNoSentinelEvidenceNamesTheReason(t *testing.T) {
	filler := strings.Repeat("● work\n", 70)
	for name, tc := range map[string]struct{ text, want string }{
		"nothing":        {"idle\n> \n", "static pane, no sentinel"},
		"outside window": {"ROTA-DONE s1 issues:#1\n" + filler, "outside the last 60 lines"},
		"relay echo":     {"<rota-relay round=\"1\" from=\"orchestrator\">\nROTA-DONE s1 issues:#1\n", "inside a relay echo"},
		"prefix":         {"I will print ROTA-DONE s1 x when finished\n", "not accepted"},
	} {
		t.Run(name, func(t *testing.T) {
			_, ev := ClassifyFor("claude", tc.text, false, 60, host.AgentStatus{})
			if !strings.Contains(ev, tc.want) {
				t.Fatalf("evidence %q lacks %q", ev, tc.want)
			}
		})
	}
}

type wideHost struct {
	*fakeHost
	recent, wide string
	asked        []int
	screenOnly   bool
	wideFails    int // wide reads that fail before one succeeds
}

func (h *wideHost) Capabilities() host.Capabilities { return host.CapabilitiesOf(h) }
func (h *wideHost) ReadPane(_ context.Context, _, _ string, lines int) (host.PaneRead, error) {
	h.asked = append(h.asked, lines)
	if lines > 60 {
		if h.wideFails > 0 {
			h.wideFails--
			return host.PaneRead{Text: "", History: true, Unwrapped: true}, context.DeadlineExceeded
		}
		return host.PaneRead{Text: h.wide, History: true, Unwrapped: true}, nil
	}
	return host.PaneRead{Text: h.recent, Rows: len(strings.Split(strings.TrimSuffix(h.recent, "\n"), "\n")), History: !h.screenOnly, Unwrapped: !h.screenOnly}, nil
}

// AC-2: a DONE followed by more filler than the default window is found by
// the wider read, which is bounded by sentinelScanLines.
func TestPollWidensWindowForDoneBeyondIt(t *testing.T) {
	dir, f := pollRegistry(t, "herdr")
	filler := strings.Repeat("● work\n", 80)
	h := &wideHost{fakeHost: f, recent: strings.Repeat("● work\n", 60), wide: "ROTA-DONE w1 issues:#7\n" + filler}
	res, err := envWith(h).Poll(bg, dir, PollOpts{Slot: "w1", Lines: 60})
	if err != nil || len(res.Slots) != 1 || res.Slots[0].State != StateDone {
		t.Fatalf("poll: %+v, %v", res, err)
	}
	max := 0
	for _, n := range h.asked {
		if n > max {
			max = n
		}
	}
	if max != sentinelScanLines {
		t.Fatalf("widest read %d, want bound %d (asked %v)", max, sentinelScanLines, h.asked)
	}
}

// widenOnce drives widenForSentinel the way a wait loop does: the same idle,
// window-full pane each pass, one memo across passes.
func widenOnce(h *wideHost, memo *widenMemo, text string, passes int) (st string) {
	t := pollTarget{name: "w1", handle: "w9:t1", kind: "claude"}
	for i := 0; i < passes; i++ {
		st, _ = widenForSentinel(memo, bg, h, t, StateIdle, noSentinelBase, host.PaneRead{Text: text, Rows: 60, History: true}, 60, host.AgentStatus{})
	}
	return st
}

func countWide(h *wideHost) (n int) {
	for _, l := range h.asked {
		if l == sentinelScanLines {
			n++
		}
	}
	return n
}

// A pane unchanged since the last wider read is not read wide again.
func TestWidenOncePerUnchangedPane(t *testing.T) {
	h := &wideHost{fakeHost: &fakeHost{}, wide: strings.Repeat("● nothing\n", 90)}
	widenOnce(h, &widenMemo{}, strings.Repeat("● idle once\n", 60), 3)
	if n := countWide(h); n != 1 {
		t.Fatalf("%d wide reads over 3 passes of an unchanged pane, want 1", n)
	}
	h = &wideHost{fakeHost: &fakeHost{}, wide: h.wide}
	widenOnce(h, nil, strings.Repeat("● idle once\n", 60), 3)
	if n := countWide(h); n != 3 {
		t.Fatalf("a nil memo (one-shot poll) read wide %d times, want 3", n)
	}
}

// A failed wider read is not remembered: the next pass retries it.
func TestWidenRetriesFailedRead(t *testing.T) {
	h := &wideHost{fakeHost: &fakeHost{}, wide: "ROTA-DONE w1 issues:#7\n" + strings.Repeat("● retry\n", 80), wideFails: 1}
	if st := widenOnce(h, &widenMemo{}, strings.Repeat("● retry\n", 60), 2); st != StateDone {
		t.Fatalf("state %s after the failed read, want DONE on the retry", st)
	}
}

// A full screen is not proof of available history; the host reports that limit.
func TestPollDoesNotWidenAScreenOnlyRead(t *testing.T) {
	dir, f := pollRegistry(t, host.Orca)
	h := &wideHost{fakeHost: f, recent: strings.Repeat("later output\n", 60), wide: "ROTA-DONE w1 issues:#7\n", screenOnly: true}
	res, err := envWith(h).Poll(bg, dir, PollOpts{Slot: "w1", Lines: 60})
	if err != nil || len(res.Slots) != 1 || res.Slots[0].State != StateIdle || countWide(h) != 0 {
		t.Fatalf("screen-only poll=%+v, %v; reads=%v", res, err, h.asked)
	}
}
