package ledger

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
)

var t0 = time.Date(2026, 10, 8, 9, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func hr(v float64) *jsonx.Object { return detail("headroom", v) }

func row(t *testing.T, s Summary, issue, slot string) IssueRow {
	t.Helper()
	for _, r := range s.Issues {
		if r.Issue == issue && r.Slot == slot {
			return r
		}
	}
	t.Fatalf("no row %s/%s in %+v", issue, slot, s.Issues)
	return IssueRow{}
}

func TestQuotaBurn(t *testing.T) {
	point := func(v float64) *float64 { return &v }
	for _, tc := range []struct {
		name                 string
		start, current, want *float64
	}{
		{name: "headroom fell", start: point(80), current: point(60), want: point(20)},
		{name: "unchanged", start: point(60), current: point(60), want: point(0)},
		{name: "window reset", start: point(30), current: point(60)},
		{name: "missing start", current: point(60)},
		{name: "missing current", start: point(80)},
		{name: "both missing"},
		{name: "no headroom left", start: point(80), current: point(0), want: point(80)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := QuotaBurn(tc.start, tc.current)
			if tc.want == nil {
				if got != nil {
					t.Fatalf("burn = %v, want unknown", *got)
				}
				return
			}
			if got == nil {
				t.Fatalf("burn is unknown, want %v", *tc.want)
			}
			if *got != *tc.want {
				t.Errorf("burn = %v, want %v", *got, *tc.want)
			}
		})
	}
}

func TestSummaryRowAndTotals(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 2, Issue: "12", Slot: "ben", Account: "work", Harness: "claude", Detail: hr(80)},
		{TS: at(1), Kind: KindAssign, Round: 2, Issue: "13", Slot: "dana", Account: "work", Harness: "claude", Detail: hr(78)},
		{TS: at(5), Kind: KindBounce, Round: 2, Issue: "12"},
		{TS: at(30), Kind: KindDone, Round: 2, Issue: "12", Slot: "ben", Account: "work", PR: "https://h/o/r/pull/7", Detail: hr(50)},
		{TS: at(31), Kind: KindGate, Round: 2, Issue: "12", Slot: "ben", PR: "https://h/o/r/pull/7", Detail: detail("verdict", "pass")},
		{TS: at(31), Kind: KindMerge, Round: 2, Issue: "12", Slot: "ben", PR: "https://h/o/r/pull/7"},
		{TS: at(40), Kind: KindAssign, Round: 1, Issue: "99", Slot: "kit"}, // another round
	}
	s := Fold(es, nil, 2)
	if s.Round != 2 || len(s.Issues) != 2 {
		t.Fatalf("%+v", s)
	}
	r := row(t, s, "12", "ben")
	if r.Bounces != 1 || r.Gate != "pass" || !r.Merged || r.Outcome != OutcomeMerged || r.PR != "https://h/o/r/pull/7" {
		t.Errorf("row = %+v", r)
	}
	if r.WallSeconds == nil || *r.WallSeconds != 30*60 {
		t.Errorf("wall = %v", r.WallSeconds)
	}
	if r.QuotaShare == nil || *r.QuotaShare != 30 {
		t.Errorf("quota share = %v, want 30", r.QuotaShare)
	}
	open := row(t, s, "13", "dana")
	if open.Merged || open.DoneAt != nil || open.WallSeconds != nil || open.QuotaShare != nil {
		t.Errorf("open row = %+v", open)
	}
	if len(s.Slots) != 2 || len(s.Accounts) != 1 {
		t.Fatalf("slots %+v accounts %+v", s.Slots, s.Accounts)
	}
	a := s.Accounts[0]
	if a.Name != "work" || a.Issues != 2 || a.Merged != 1 || a.Bounces != 1 || a.QuotaShare == nil || *a.QuotaShare != 30 || a.WallSeconds != 30*60 {
		t.Errorf("account = %+v", a)
	}
}

func TestSummaryQuotaUnknownIsNeverZero(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "5", Slot: "ben", Harness: "codex"},
		{TS: at(9), Kind: KindDone, Round: 1, Issue: "5", Slot: "ben"},
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "6", Slot: "dana", Account: "a", Detail: hr(40)},
		{TS: at(9), Kind: KindDone, Round: 1, Issue: "6", Slot: "dana"}, // no end reading
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "7", Slot: "kit", Account: "a", Detail: hr(40)},
		{TS: at(9), Kind: KindDone, Round: 1, Issue: "7", Slot: "kit", Detail: hr(70)}, // window reset: not a spend
	}
	s := Fold(es, nil, 1)
	for _, k := range [][2]string{{"5", "ben"}, {"6", "dana"}, {"7", "kit"}} {
		if r := row(t, s, k[0], k[1]); r.QuotaShare != nil {
			t.Errorf("%v: quota share %v, want unknown", k, *r.QuotaShare)
		}
	}
	if !strings.Contains(s.Text(), "n/a") || strings.Contains(s.Text(), "0%") {
		t.Errorf("text must say n/a and never 0:\n%s", s.Text())
	}
	for _, a := range s.Accounts {
		if a.QuotaShare != nil {
			t.Errorf("account %s share %v", a.Name, *a.QuotaShare)
		}
	}
}

func TestSummaryNoLease(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 0, Issue: "3", Slot: "ben", Harness: "claude"},
		{TS: at(4), Kind: KindDone, Round: 0, Issue: "3", Slot: "ben"},
	}
	s := Fold(es, nil, 0)
	if s.Round != 0 || len(s.Issues) != 1 || s.Issues[0].DoneAt == nil {
		t.Fatalf("%+v", s)
	}
	if !strings.HasPrefix(s.Text(), "Round 0") && !strings.Contains(s.Text(), "no round") {
		t.Errorf("heading: %s", s.Text())
	}
}

func TestSummaryBestOf(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "ben", Account: "a"},
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "dana", Account: "b"},
		{TS: at(20), Kind: KindDone, Round: 1, Issue: "12", Slot: "ben", PR: "#7"},
		{TS: at(22), Kind: KindDone, Round: 1, Issue: "12", Slot: "dana", PR: "#8"},
		{TS: at(25), Kind: KindPick, Round: 1, Issue: "12", Slot: "ben", PR: "#7", Detail: detail("loser", "dana")},
		{TS: at(26), Kind: KindGate, Round: 1, Issue: "12", Slot: "ben", PR: "#7", Detail: detail("verdict", "pass")},
		{TS: at(26), Kind: KindMerge, Round: 1, Issue: "12", Slot: "ben", PR: "#7"},
	}
	s := Fold(es, nil, 1)
	if len(s.Issues) != 2 {
		t.Fatalf("want two attempt rows: %+v", s.Issues)
	}
	if w, l := row(t, s, "12", "ben"), row(t, s, "12", "dana"); w.Outcome != OutcomeMerged || l.Outcome != OutcomeClosed || l.Merged {
		t.Errorf("winner %+v loser %+v", w, l)
	}
}

func TestSummaryExternalPR(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindGate, Round: 1, PR: "https://h/o/r/pull/31", Detail: detail("verdict", "pass")},
		{TS: at(0), Kind: KindMerge, Round: 1, PR: "https://h/o/r/pull/31"},
	}
	s := Fold(es, nil, 1)
	if len(s.Issues) != 1 {
		t.Fatalf("%+v", s.Issues)
	}
	if r := s.Issues[0]; r.Slot != "" || r.Issue != "" || r.PR != "https://h/o/r/pull/31" || !r.Merged || r.Gate != "pass" {
		t.Errorf("row = %+v", r)
	}
}

func TestSummaryGateMatchesRowByPRNumber(t *testing.T) {
	for _, tc := range []struct{ name, row, gate string }{
		{"#N matches a URL", "https://h/o/r/pull/7", "#7"},
		{"URL matches #N", "#7", "https://h/o/r/pull/7"},
		{"!N matches a merge request URL", "https://h/o/r/-/merge_requests/7", "!7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			es := []Entry{
				{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "ben"},
				{TS: at(9), Kind: KindDone, Round: 1, Issue: "12", Slot: "ben", PR: tc.row},
				{TS: at(10), Kind: KindGate, Round: 1, PR: tc.gate, Detail: detail("verdict", "stale")}, // queued gate: no slot
			}
			s := Fold(es, nil, 1)
			if len(s.Issues) != 1 || s.Issues[0].Gate != "stale" {
				t.Fatalf("%+v", s.Issues)
			}
		})
	}
}

func TestSummaryTransferMovesTheRow(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "ben", Account: "a", Harness: "claude"},
		{TS: at(10), Kind: KindTransfer, Round: 1, Issue: "12", Slot: "dana", Detail: detail("from", "ben")},
	}
	s := Fold(es, nil, 1)
	if len(s.Issues) != 2 {
		t.Fatalf("%+v", s.Issues)
	}
	if b, d := row(t, s, "12", "ben"), row(t, s, "12", "dana"); b.Outcome != OutcomeTransferred || d.AssignedAt == nil || !d.AssignedAt.Equal(at(10)) {
		t.Errorf("ben %+v dana %+v", b, d)
	}
}

func TestSummaryAudit(t *testing.T) {
	au := func(ts time.Time, target string) gate.Record {
		return gate.Record{TS: ts, Gate: "merge-approval", Verb: "gate", Target: target, Note: "ok"}
	}
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "ben"},
		{TS: at(30), Kind: KindMerge, Round: 1, Issue: "12", Slot: "ben", PR: "#7"},
	}
	s := Fold(es, []gate.Record{au(at(-60), "#3"), au(at(20), "#7"), au(at(10), "#7"), au(at(90), "#9")}, 1)
	if len(s.Audit) != 2 || s.Audit[0].Target != "#7" || !s.Audit[0].TS.Before(s.Audit[1].TS) {
		t.Fatalf("audit = %+v (only the round's window, by target then time)", s.Audit)
	}
	if !strings.Contains(s.Text(), "Gate audit") {
		t.Errorf("text lacks the Gate audit heading:\n%s", s.Text())
	}
}

func TestSummaryObjectShape(t *testing.T) {
	s := Fold([]Entry{{TS: at(0), Kind: KindAssign, Round: 1, Issue: "12", Slot: "ben", Account: "a", Harness: "claude", Detail: hr(70)}}, nil, 1)
	o := s.Object()
	for _, k := range []string{"round", "issues", "slots", "accounts", "audit"} {
		if _, ok := o.Get(k); !ok {
			t.Errorf("missing %q", k)
		}
	}
	b, err := jsonx.MarshalCompact(o)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"quotaShare": null`) {
		t.Errorf("unknown quota share must be null: %s", b)
	}
}

// An adopt entry names the issue and slot it took over, so it opens that
// issue's row rather than an empty one; the merge that follows folds into it.
func TestSummaryAdoptOpensTheIssueRowNotAnEmptyOne(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAdopt, Round: 1, Issue: "12", Slot: "ext-1", PR: "https://h/o/r/pull/7", Detail: detail("branch", "codex/12-thing")},
		{TS: at(5), Kind: KindMerge, Round: 1, Issue: "12", Slot: "ext-1", PR: "https://h/o/r/pull/7"},
	}
	s := Fold(es, nil, 1)
	if len(s.Issues) != 1 {
		t.Fatalf("want one row, got %+v", s.Issues)
	}
	if r := row(t, s, "12", "ext-1"); !r.Merged || r.PR != "https://h/o/r/pull/7" {
		t.Errorf("row = %+v", r)
	}
}

// A train member that passed its own step carries no verdict: it must not keep
// the stale an earlier gate recorded.
func TestSummaryTrainMemberDropsAnEarlierGateVerdict(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 2, Issue: "12", Slot: "ben"},
		{TS: at(1), Kind: KindGate, Round: 2, Issue: "12", Slot: "ben", Detail: detail("verdict", "stale")},
		{TS: at(2), Kind: KindGate, Round: 2, Issue: "12", Slot: "ben", Detail: detail("verdict", "", "train", true, "culprit", "dana")},
	}
	if g := row(t, Fold(es, nil, 2), "12", "ben").Gate; g != "" {
		t.Errorf("gate = %q, want none for a member the train accepted", g)
	}
}

// A bounce with no slot and no row to fold into has no owner: it must not mint
// a row that totals() renders as a "-" line in Slots and Accounts.
func TestSummaryOwnerlessBounceMakesNoDashTotal(t *testing.T) {
	es := []Entry{{TS: at(5), Kind: KindBounce, Round: 2, Issue: "12"}}
	s := Fold(es, nil, 2)
	if len(s.Issues) != 0 {
		t.Errorf("issue rows %+v, want none", s.Issues)
	}
	for _, tot := range append(append([]Total{}, s.Slots...), s.Accounts...) {
		t.Errorf("unexpected total %+v", tot)
	}
}

// Filing an issue is not an assignment: with a row of its own, the create took
// the slotless merge of a queued PR from the slot that did the work.
func TestSummaryCreateIsNoAssignment(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindCreate, Round: 2, Issue: "12", Detail: CreateDetail("a title", "gh")},
		{TS: at(5), Kind: KindAssign, Round: 2, Issue: "12", Slot: "ben", Account: "a", Harness: "claude"},
		{TS: at(30), Kind: KindMerge, Round: 2, Issue: "12", PR: "#7"}, // queued PR: no slot
		{TS: at(31), Kind: KindCreate, Round: 2, Issue: "13", Detail: CreateDetail("a follow-up", "gh")},
	}
	s := Fold(es, nil, 2)
	if len(s.Issues) != 1 {
		t.Errorf("want one row, the assignment, got %+v", s.Issues)
	}
	if r := row(t, s, "12", "ben"); !r.Merged || r.Outcome != OutcomeMerged || r.PR != "#7" {
		t.Errorf("ben row = %+v, want merged", r)
	}
	if len(s.Slots) != 1 || s.Slots[0].Name != "ben" || s.Slots[0].Merged != 1 {
		t.Errorf("slot totals = %+v, want ben with one merge", s.Slots)
	}
}

// The assign and done readings of a switched slot come from two accounts'
// meters, so their difference is no spend of either.
func TestSummarySwitchMovesTheRowToTheNewAccount(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 2, Issue: "12", Slot: "ben", Account: "a", Harness: "claude", Detail: hr(80)},
		{TS: at(10), Kind: KindSwitch, Round: 2, Issue: "12", Slot: "ben", Account: "b", Harness: "codex", Detail: SwitchDetail("a", "claude", "")},
		{TS: at(30), Kind: KindDone, Round: 2, Issue: "12", Slot: "ben", Account: "b", Harness: "codex", Detail: hr(60)},
	}
	s := Fold(es, nil, 2)
	r := row(t, s, "12", "ben")
	if r.Account != "b" || r.Harness != harness.Codex {
		t.Errorf("row runs on %s/%s, want b/codex", r.Account, r.Harness)
	}
	if r.QuotaShare != nil {
		t.Errorf("quota share = %v, want unknown: the readings are from two meters", *r.QuotaShare)
	}
	if len(s.Issues) != 1 || len(s.Accounts) != 1 || s.Accounts[0].Name != "b" || s.Accounts[0].QuotaShare != nil {
		t.Errorf("issues %+v accounts %+v, want one row on b", s.Issues, s.Accounts)
	}
}

// Every Kind constant has a rule in foldRules. The constants are read from the
// source, so one the table forgot is still seen.
func TestEveryKindHasAFoldRule(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "ledger.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if !strings.HasPrefix(n.Name, "Kind") {
					continue
				}
				seen++
				kind, err := strconv.Unquote(vs.Values[i].(*ast.BasicLit).Value)
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := foldRules[kind]; !ok {
					t.Errorf("%s (%q) has no rule in foldRules: say whether Fold skips it or gives it a row", n.Name, kind)
				}
			}
		}
	}
	if seen != len(foldRules) {
		t.Errorf("ledger.go declares %d Kind constants, foldRules has %d rules", seen, len(foldRules))
	}
}

func TestSummaryCountsFreshTransfers(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindTransfer, Round: 2, Issue: "12", Slot: "dana", Detail: detail("from", "ben", "capReason", CapFresh)},
		{TS: at(1), Kind: KindTransfer, Round: 2, Issue: "13", Slot: "dana", Detail: detail("from", "ben", "capReason", CapFresh)},
	}
	s := Fold(es, nil, 2)
	if s.CapReasons.Fresh != 2 {
		t.Errorf("cap reasons = %+v", s.CapReasons)
	}
	if !strings.Contains(s.Text(), "2 fresh") {
		t.Errorf("text lacks the count:\n%s", s.Text())
	}
	v, _ := s.Object().Get("capReasons")
	cr, _ := v.(*jsonx.Object)
	if n, _ := cr.Get("fresh"); n != 2 {
		t.Errorf("capReasons.fresh = %v", n)
	}
}

func TestSummaryCountsCapReasons(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindTransfer, Round: 2, Issue: "12", Slot: "human", Detail: detail("from", "ben", "capReason", CapAmbiguousCriteria)},
		{TS: at(1), Kind: KindTransfer, Round: 2, Issue: "13", Slot: "dana", Detail: detail("from", "ben", "capReason", CapTier)},
		{TS: at(2), Kind: KindTransfer, Round: 2, Issue: "14", Slot: "kit", Detail: detail("from", "ben")},
		{TS: at(3), Kind: KindTransfer, Round: 1, Issue: "15", Slot: "kit", Detail: detail("capReason", CapTier)},
	}
	s := Fold(es, nil, 2)
	if s.CapReasons != (CapReasons{AmbiguousCriteria: 1, Tier: 1}) {
		t.Errorf("cap reasons = %+v", s.CapReasons)
	}
	if !strings.Contains(s.Text(), "Bounce cap: 1 ambiguous-criteria, 1 tier") {
		t.Errorf("text lacks the count:\n%s", s.Text())
	}
	if c := capCounts(t, s); c != [2]int{1, 1} {
		t.Errorf("capReasons = %v, want [1 1]", c)
	}
	plain := Fold(es[2:3], nil, 2)
	if strings.Contains(plain.Text(), "Bounce cap") {
		t.Errorf("a round with no cap transfer must not print the line:\n%s", plain.Text())
	}
	if c := capCounts(t, plain); c != [2]int{0, 0} {
		t.Errorf("zero capReasons must still be present: %v", c)
	}
}

// capCounts reads the capReasons object of the --json shape: ambiguous-criteria, tier.
func capCounts(t *testing.T, s Summary) [2]int {
	t.Helper()
	v, _ := s.Object().Get("capReasons")
	cr, ok := v.(*jsonx.Object)
	if !ok {
		t.Fatalf("capReasons = %#v", v)
	}
	a, _ := cr.Get("ambiguous-criteria")
	b, _ := cr.Get("tier")
	x, okx := jsonx.Int(a)
	y, oky := jsonx.Int(b)
	if !okx || !oky {
		t.Fatalf("capReasons values = %v %v", a, b)
	}
	return [2]int{x, y}
}

// AC-3 (#1060): the summary lists each slot's wait between done and its next
// assign; a re-done after a bounce does not restart it, an open done is no row.
func TestSummaryIdleBetweenDoneAndNextAssign(t *testing.T) {
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 2, Issue: "1", Slot: "ben"},
		{TS: at(10), Kind: KindDone, Round: 2, Issue: "1", Slot: "ben", PR: "https://h/o/r/pull/7"},
		{TS: at(20), Kind: KindDone, Round: 2, Issue: "1", Slot: "ben", PR: "https://h/o/r/pull/7"},
		{TS: at(27), Kind: KindAssign, Round: 2, Issue: "2", Slot: "ben"},
		{TS: at(30), Kind: KindDone, Round: 2, Issue: "2", Slot: "ben"}, // no next assign yet
		{TS: at(5), Kind: KindAssign, Round: 2, Issue: "3", Slot: "dana"},
	}
	s := Fold(es, nil, 2)
	if len(s.Idle) != 1 || s.Idle[0].Slot != "ben" || s.Idle[0].IdleSeconds != 17*60 {
		t.Fatalf("idle = %+v, want one ben row of 17 min", s.Idle)
	}
	if txt := s.Text(); !strings.Contains(txt, "Idle between done and next assign") || !strings.Contains(txt, "17 min") {
		t.Errorf("text lacks the idle table:\n%s", txt)
	}
	if idle, _ := s.Object().Get("idle"); len(idle.([]any)) != 1 {
		t.Errorf("json idle = %v", idle)
	}
	if txt := Fold(es[:2], nil, 2).Text(); strings.Contains(txt, "Idle between") {
		t.Errorf("no assign after done, yet:\n%s", txt)
	}
}

// An item handed from one slot to another, whose PR then merges on the second,
// leaves no unmerged ghost row on the first (#3312). The first row was gated
// under its own slot before the hand-over and is not re-gated afterwards.
func TestSummaryTransferThenMergeSupersedesTheFirstRow(t *testing.T) {
	cases := map[string][]Entry{
		"transfer": {
			{TS: at(0), Kind: KindAssign, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297"},
			{TS: at(1), Kind: KindDone, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297"},
			{TS: at(2), Kind: KindGate, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297", Detail: detail("verdict", "review-missing")},
			{TS: at(3), Kind: KindTransfer, Round: 1, Issue: "#3165", Slot: "ben", Detail: detail("from", "kit")},
			{TS: at(4), Kind: KindDone, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297"}, // late done lands after the hand-over
			{TS: at(5), Kind: KindMerge, Round: 1, Issue: "#3165", Slot: "ben", PR: "#3297"},
		},
		"reassign without a transfer event": {
			{TS: at(0), Kind: KindAssign, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297"},
			{TS: at(1), Kind: KindDone, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297"},
			{TS: at(2), Kind: KindGate, Round: 1, Issue: "#3165", Slot: "kit", PR: "#3297", Detail: detail("verdict", "review-missing")},
			{TS: at(3), Kind: KindAssign, Round: 1, Issue: "#3165", Slot: "ben"},
			{TS: at(5), Kind: KindMerge, Round: 1, Issue: "#3165", Slot: "ben"},
		},
	}
	for name, es := range cases {
		t.Run(name, func(t *testing.T) {
			s := Fold(es, nil, 1)
			kit, ben := row(t, s, "#3165", "kit"), row(t, s, "#3165", "ben")
			if kit.Merged || kit.Outcome != OutcomeTransferred || gateOutcome(kit) != "transferred" {
				t.Errorf("kit row %+v: want transferred, not MERGED no", kit)
			}
			if kit.Gate != "" {
				t.Errorf("kit gate %q, want none: the gate never ran on the PR from that slot", kit.Gate)
			}
			if !ben.Merged {
				t.Errorf("ben row %+v: want merged", ben)
			}
			for _, tot := range s.Slots {
				if tot.Name == "kit" && tot.Merged != 0 || tot.Name == "ben" && tot.Merged != 1 {
					t.Errorf("slot totals %+v: the merge counts once, on ben", s.Slots)
				}
			}
		})
	}
}

// #5605: the idle median averages the middle pair of an even count, as the
// lead-time median does.
func TestSummaryIdleMedianAveragesEvenCount(t *testing.T) {
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	es := []Entry{
		{TS: sec(0), Kind: KindAssign, Round: 2, Issue: "1", Slot: "ben"},
		{TS: sec(10), Kind: KindDone, Round: 2, Issue: "1", Slot: "ben"},
		{TS: sec(70), Kind: KindAssign, Round: 2, Issue: "2", Slot: "ben"}, // idle 60 s
		{TS: sec(80), Kind: KindDone, Round: 2, Issue: "2", Slot: "ben"},
		{TS: sec(680), Kind: KindAssign, Round: 2, Issue: "3", Slot: "ben"}, // idle 600 s
	}
	if txt := Fold(es, nil, 2).Text(); !strings.Contains(txt, "(median 6 min)") {
		t.Errorf("idle 60 s and 600 s want median 330 s = 6 min:\n%s", txt)
	}
}

// #5605: a PR merged on the forge and freed by noteMergedPark has a merged park
// row and no merge row; the park row's time is its merge time.
func TestSummaryParkMergedRowGivesLeadTime(t *testing.T) {
	merged := true
	es := []Entry{
		{TS: at(0), Kind: KindAssign, Round: 2, Issue: "1", Slot: "ben", PR: "https://h/o/r/pull/7"},
		{TS: at(10), Kind: KindDone, Round: 2, Issue: "1", Slot: "ben", PR: "https://h/o/r/pull/7"},
		{TS: at(30), Kind: KindPark, Round: 2, Issue: "1", Slot: "ben", PR: "https://h/o/r/pull/7", Detail: ParkDetail(&merged)},
	}
	m := Fold(es, nil, 2).Metrics
	if m.AssignToMerged.Unavailable != "" || m.AssignToMerged.MedianSeconds == nil || *m.AssignToMerged.MedianSeconds != 30*60 {
		t.Errorf("assign-to-merged = %+v, want median 1800 s", m.AssignToMerged)
	}
	if m.DoneToMerged.Unavailable != "" || m.DoneToMerged.MedianSeconds == nil || *m.DoneToMerged.MedianSeconds != 20*60 {
		t.Errorf("done-to-merged = %+v, want median 1200 s", m.DoneToMerged)
	}
}

// #5605: a done stamped before its assign (clock skew) has no wall time: it is
// neither in the totals nor printed as a negative duration.
func TestSummaryNegativeWallTimeIsDropped(t *testing.T) {
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	es := []Entry{
		{TS: sec(5), Kind: KindAssign, Round: 2, Issue: "1", Slot: "ben"},
		{TS: sec(0), Kind: KindDone, Round: 2, Issue: "1", Slot: "ben"},
	}
	s := Fold(es, nil, 2)
	if s.Issues[0].WallSeconds != nil {
		t.Errorf("WallSeconds = %d, want nil", *s.Issues[0].WallSeconds)
	}
	for _, sl := range s.Slots {
		if sl.WallSeconds != 0 {
			t.Errorf("slot %s wall = %d, want 0", sl.Name, sl.WallSeconds)
		}
	}
	if txt := s.Text(); strings.Contains(txt, "-5s") {
		t.Errorf("text prints a negative duration:\n%s", txt)
	}
}

func TestFoldCountsEscapes(t *testing.T) {
	entries := []Entry{
		{TS: at(0), Round: 7, Kind: KindAssign, Issue: "1", Slot: "nia", PR: "#7"},
		{TS: at(10), Round: 7, Kind: KindDone, Issue: "1", Slot: "nia", PR: "#7"},
		{TS: at(-10), Round: 7, Kind: KindEscape, PR: "#7", Detail: EscapeDetail("bad-a", []string{"full"})},
		{TS: at(40), Round: 7, Kind: KindEscape, PR: "#8", Detail: EscapeDetail("bad-b", []string{"full"})},
		{TS: at(50), Round: 7, Kind: KindBaseCheck, Detail: BaseCheckDetail("main", "flake", "tip", nil)},
		{TS: at(60), Round: 8, Kind: KindEscape, PR: "#9", Detail: EscapeDetail("other", nil)},
	}
	s := Fold(entries, []gate.Record{{TS: at(-1)}, {TS: at(11)}}, 7)
	got, _ := s.Object().Get("escapes")
	if got != 2 || !strings.Contains(s.Text(), "Escapes: 2") || len(s.Issues) != 1 || len(s.Slots) != 1 || len(s.Audit) != 0 {
		t.Fatalf("escapes=%v issues=%+v slots=%+v audit=%+v text=%s", got, s.Issues, s.Slots, s.Audit, s.Text())
	}
}

func TestFoldCountsDistinctEscapeCulprits(t *testing.T) {
	sha := strings.Repeat("a", 40)
	entries := []Entry{{TS: at(0), Round: 7, Kind: KindAssign, Issue: "1", Slot: "nia"}, {TS: at(10), Round: 7, Kind: KindDone, Issue: "1", Slot: "nia"}}
	for i, pr := range []string{"#7", "7", "https://github.com/o/r/pull/7", "#8", "aaaaaaa", sha, ""} {
		entries = append(entries, Entry{TS: at(20 + i), Round: 7, Kind: KindEscape, PR: pr, Detail: EscapeDetail(sha, nil)})
	}
	s := Fold(entries, []gate.Record{{TS: at(11)}}, 7)
	if s.Escapes != 3 || len(s.Issues) != 1 || len(s.Slots) != 1 || len(s.Audit) != 0 {
		t.Fatalf("duplicate culprit rows inflated summary: %+v", s)
	}
}
