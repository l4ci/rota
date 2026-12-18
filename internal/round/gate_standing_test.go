package round

import (
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/strutil"
)

func gateRow(slot, pr, verdict, sha string) ledger.Entry {
	return ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Slot: slot, PR: pr, Detail: ledger.GateDetailAt(verdict, "", nil, sha)}
}

func TestStandingOf(t *testing.T) {
	rows := []ledger.Entry{
		gateRow("w3", "#9", landing.GateVerifyFailed, "ac84e06aaaaaaa"),
		{TS: time.Now(), Kind: ledger.KindGate, Slot: "w3", PR: "#9", Detail: ledger.TrainMemberDetail("", "")}, // no head: skipped
		gateRow("w4", "#10", landing.GatePass, "bbbbbbbb"),
	}
	st := StandingOf(rows, "w3", "https://github.com/o/r/pull/9", "445a77e000000")
	if !st.Failed || !st.Newer() || st.Stale() || st.Verdict != landing.GateVerifyFailed {
		t.Fatalf("new head after a failed gate: %+v", st)
	}
	st = StandingOf(rows, "w3", "#9", "ac84e06aaaaaaa")
	if !st.Failed || st.Newer() || !st.Stale() {
		t.Fatalf("same head after a failed gate: %+v", st)
	}
	if st := StandingOf(rows, "w3", "#11", "ac84e06aaaaaaa"); st.Verdict != "" {
		t.Fatalf("another PR on the slot is not this verdict: %+v", st)
	}
	if st := StandingOf(rows, "w4", "#10", "bbbbbbbb"); st.Failed || st.Stale() {
		t.Fatalf("a pass is not a failure: %+v", st)
	}
}

func TestLastGateFailed(t *testing.T) {
	if _, failed := LastGateFailed([]ledger.Entry{gateRow("w3", "#9", landing.GateVerifyFailed, "a")}); !failed {
		t.Fatal("verify-failed must read as failed")
	}
	rows := []ledger.Entry{gateRow("w3", "#9", landing.GateVerifyFailed, "a"), gateRow("w3", "#9", landing.GatePass, "b")}
	if _, failed := LastGateFailed(rows); failed {
		t.Fatal("a later pass clears the failure")
	}
	for _, v := range []string{landing.GateFresh, landing.GateFreeze} {
		if _, failed := LastGateFailed([]ledger.Entry{gateRow("w3", "#9", v, "a")}); failed {
			t.Fatalf("%s is no failure", v)
		}
		if st := StandingOf([]ledger.Entry{gateRow("w3", "#9", v, "a")}, "w3", "#9", "a"); st.Stale() {
			t.Fatalf("%s must not mark the row gate-failed", v)
		}
	}
	if _, failed := LastGateFailed([]ledger.Entry{gateRow("w3", "#9", landing.GateApprovalRequired, "a")}); failed {
		t.Fatal("approval-required is a wait, not a failure")
	}
}

// AC-3: the status row of a slot whose PR the last gate refused, at an
// unchanged head, no longer reads as plain done.
func TestStatusMarksAFailedGateAtTheSameHead(t *testing.T) {
	root := newRepo(t, map[string]string{"w3": "w3/9-x"}, "w3")
	head := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "w3/9-x"))
	e := env(nil, nil)
	writeRegistry(t, root, slot(root, "w3", "w3/9-x", func(o *jsonx.Object) { o.Set("task", "9"); o.Set("pr", "https://github.com/o/r/pull/9") }))
	if err := ledger.Append(root, gateRow("w3", "#9", landing.GateVerifyFailed, head)); err != nil {
		t.Fatal(err)
	}
	row := func() Row {
		rep, err := e.Status(bg, root)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rep.Rows {
			if r.Name == "w3" {
				return r
			}
		}
		t.Fatal("no w3 row")
		return Row{}
	}
	if got := row().GateFailed; got != strutil.ShortSHA(head) {
		t.Fatalf("GateFailed = %q, want %q", got, strutil.ShortSHA(head))
	}
	// A new push moves the head past the verdict: the mark goes.
	wt := root + "/.worktrees/w3"
	gittest.Run(t, wt, "commit", "-q", "--allow-empty", "-m", "fix")
	if got := row().GateFailed; got != "" {
		t.Fatalf("GateFailed after a new head = %q, want none", got)
	}
}

// TestSamePRReadsEveryFormPRRefNumberReads pins round's match to the one PR-ref
// grammar: the same table decides URLs (with /diffs or a trailing /), !N, #N,
// leading zeros and 0. An empty side matches anything.
func TestSamePRReadsEveryFormPRRefNumberReads(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://gitlab.com/g/p/-/merge_requests/9/diffs", "#9", true},
		{"https://github.com/o/r/pull/9/", "#9", true},
		{"!9", "#9", true},
		{"#09", "#9", true},
		{"#9", "#10", false},
		{"https://gitlab.com/g/p/-/merge_requests/9/diffs", "#10", false},
		{"0", "0", false},
		{"diffs", "diffs", false},
		{"", "#9", true},
		{"#9", "", true},
		{"", "", true},
	}
	for _, c := range cases {
		if got := samePR(c.a, c.b); got != c.want {
			t.Errorf("samePR(%q, %q) = %v, want %v", c.a, c.b, got, c.want)
		}
	}
}
