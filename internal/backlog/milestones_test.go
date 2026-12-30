package backlog

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/jsonx"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

func TestSelectNativeMilestone(t *testing.T) {
	for _, c := range []struct {
		name, mid, assigned string
		found               []tracker.Milestone
		want                int // zero means no match
	}{
		{name: "empty", mid: "M05"},
		{name: "word boundaries", mid: "M05", found: []tracker.Milestone{
			{Number: 1, Title: "M050 — another ID", State: "open"},
			{Number: 2, Title: "M05x", State: "open"},
			{Number: 3, Title: "M05_", State: "open"},
			{Number: 4, Title: "M05é", State: "open"},
			{Number: 5, Title: "M05中", State: "open"},
		}},
		{name: "punctuation and whitespace", mid: "M05", found: []tracker.Milestone{
			{Number: 6, Title: "\u2003M05: title\u00a0", State: "open"},
		}, want: 6},
		{name: "bare ID", mid: "M05", found: []tracker.Milestone{
			{Number: 7, Title: "M05", State: "open"},
		}, want: 7},
		{name: "open before closed", mid: "M05", found: []tracker.Milestone{
			{Number: 1, Title: "M05 — closed", State: "closed"},
			{Number: 9, Title: "M05 — first open", State: "open"},
			{Number: 2, Title: "M05 — later open", State: "open"},
		}, want: 9},
		{name: "closed fallback keeps order", mid: "M05", found: []tracker.Milestone{
			{Number: 9, Title: "M05 — first closed", State: "closed"},
			{Number: 2, Title: "M05 — later closed", State: "closed"},
		}, want: 9},
		{name: "non-closed state keeps order", mid: "M05", found: []tracker.Milestone{
			{Number: 9, Title: "M05 — unspecified state"},
			{Number: 2, Title: "M05 — open", State: "open"},
		}, want: 9},
		{name: "assignment wins over open title match", mid: "M05", assigned: "Legacy title", found: []tracker.Milestone{
			{Number: 1, Title: "M05 — open", State: "open"},
			{Number: 2, Title: "Legacy title", State: "closed"},
		}, want: 2},
		{name: "missing assignment falls back", mid: "M05", assigned: "Missing title", found: []tracker.Milestone{
			{Number: 3, Title: "M05 — found", State: "open"},
		}, want: 3},
		{name: "Unicode digits", mid: "M٠٥", found: []tracker.Milestone{
			{Number: 4, Title: "M٠٥ — Unicode", State: "open"},
		}, want: 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := selectNativeMilestone(c.found, c.mid, c.assigned)
			if c.want == 0 {
				if got != nil {
					t.Fatalf("selected %+v, want no match", got)
				}
			} else if got == nil || got.Number != c.want {
				t.Fatalf("selected %+v, want milestone %d", got, c.want)
			}
		})
	}
}

func msIssues(f *trackertest.MS) *Issues {
	return &Issues{Cfg: jsonx.NewObject(), Tracker: f}
}

func TestNextMilestoneIDAndAdd(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{{Number: 1, Title: "M01 — a"}, {Number: 2, Title: "M07 — b"}, {Number: 3, Title: "release 9"}}}
	b := msIssues(f)
	if id, err := b.NextMilestoneID(); err != nil || id != "M08" {
		t.Fatalf("next = %q %v", id, err)
	}
	id, err := b.MilestoneAdd("", "Title", "Sum  mary.", []string{"M01"}, ms.KindDelivery, "2026-10-02")
	if err != nil || id != "M08" {
		t.Fatalf("add = %q %v", id, err)
	}
	if len(f.Issues) != 1 || f.Issues[0].Title != "M08 — Title" || f.Issues[0].Milestone != "M08 — Title" {
		t.Fatalf("issue = %+v", f.Issues)
	}
	if f.Native[len(f.Native)-1].Description != "Sum mary." {
		t.Errorf("native description = %q", f.Native[len(f.Native)-1].Description)
	}
	if want := mustMsStub("M08", "Title", "Sum  mary.", []string{"M01"}, "2026-10-02"); !strings.HasPrefix(f.Issues[0].Body, want) {
		t.Errorf("body does not start with the stub:\n%s", f.Issues[0].Body)
	}
}

// A gap in the numbering and a closed milestone both count toward the next ID.
func TestNextMilestoneIDCountsGapsAndClosed(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	b := msIssues(f)
	if _, err := b.MilestoneAdd("M05", "gap", "", nil, ms.KindDelivery, "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	if id, err := b.NextMilestoneID(); err != nil || id != "M06" {
		t.Fatalf("after M05 (gap below it): %q %v", id, err)
	}
	if _, err := b.MilestoneAdd("M09", "closed holder", "", nil, ms.KindDelivery, "2026-10-02"); err != nil {
		t.Fatal(err)
	}
	closed := "closed"
	if err := f.EditMilestone(nil, f.Native[len(f.Native)-1].Number, tracker.MilestoneEdit{State: &closed}); err != nil {
		t.Fatal(err)
	}
	if got := f.Native[len(f.Native)-1]; got.Title != "M09 — closed holder" || got.State != "closed" {
		t.Fatalf("native = %+v", got)
	}
	id, err := b.MilestoneAdd("", "Tenth", "Skips ahead", nil, ms.KindDelivery, "2026-10-02")
	if err != nil || id != "M10" {
		t.Fatalf("add after gap and closed max = %q %v", id, err)
	}
	if got := f.Native[len(f.Native)-1].Title; got != "M10 — Tenth" {
		t.Errorf("native title = %q", got)
	}
}

func TestMilestoneStatusNeedsMilestoneTracker(t *testing.T) {
	b := &Issues{Cfg: jsonx.NewObject(), Tracker: &trackertest.Fake{}} // a Fake alone has no native milestone calls
	if _, err := b.MilestoneStatus("M01", "active"); err == nil || !strings.Contains(err.Error(), "native milestone") {
		t.Errorf("err = %v", err)
	}
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	if _, err := msIssues(f).MilestoneStatus("M01", "bogus"); err == nil || !strings.Contains(err.Error(), "planned active shipped archived") {
		t.Errorf("bad status: %v", err)
	}
}

func TestDuplicateTrackingIssuesWarn(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(9), Title: "M01 — late", Labels: []string{"milestone-tracker"}, State: "open"},
		{Key: tracker.NumKey(4), Title: "M01 — early", Labels: []string{"milestone-tracker"}, State: "open"},
		{Key: tracker.NumKey(2), Title: "M01 — closed", Labels: []string{"milestone-tracker"}, State: "closed"},
	}}}
	b := msIssues(f)
	var warns []string
	b.Warn = func(s string) { warns = append(warns, s) }
	is, err := b.TrackerIssue("M01")
	if err != nil || is.Num() != 4 {
		t.Fatalf("tracker issue = %+v %v", is, err)
	}
	if want := []string{"3 tracking issues carry M01 (#2, #4, #9); using #4"}; !reflect.DeepEqual(warns, want) {
		t.Errorf("warns = %v", warns)
	}
	if _, err := b.TrackerIssue("M02"); err == nil {
		t.Error("unknown milestone found")
	}
}

func TestSlicePlansAcrossParts(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(3), Title: "M02 — Sharing", Labels: []string{"milestone-tracker"}, State: "open"},
	}}}
	b := msIssues(f)
	b.NoteLimit = "82"
	long := strings.Repeat("line of plan text\n", 12)
	for _, u := range []string{"S10", "S02"} {
		if _, err := b.SlicePut("M02", u, long+u); err != nil {
			t.Fatal(err)
		}
	}
	units, err := b.SliceUnits("M02")
	if err != nil || !reflect.DeepEqual(units, []string{"S02", "S10"}) {
		t.Fatalf("units = %v %v", units, err)
	}
	plans, err := b.SlicePlans("")
	if err != nil || len(plans) != 2 || plans[0].Unit != "S02" || plans[1].Unit != "S10" {
		t.Fatalf("plans = %+v %v", plans, err)
	}
	if plans[0].Text != strings.TrimRight(long+"S02", "\n") {
		t.Errorf("multi-part note not reassembled: %q", plans[0].Text)
	}
	if text, ok, _ := b.SliceGet("M02", "S10"); !ok || text != long+"S10" {
		t.Errorf("SliceGet = %q %v", text, ok)
	}
	if rm, _ := b.SliceRm("M02", "S02"); !rm {
		t.Error("SliceRm of an existing note reported nothing removed")
	}
	if rm, _ := b.SliceRm("M02", "S02"); rm {
		t.Error("second SliceRm reported removal")
	}
	if p, _ := b.SlicePlans("M09"); len(p) != 0 {
		t.Errorf("plans of an unknown milestone: %v", p)
	}
}

// A tracking issue carries slice notes (plan:SNN) and a plain plan note side
// by side; each kind reads, upserts and removes independently.
func TestSliceNotesMixedWithPlainPlan(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(3), Title: "M02 — Sharing", Labels: []string{"milestone-tracker"}, State: "open"},
	}}}
	b := msIssues(f)
	const n = "3"
	if _, ok, err := b.NoteGet(n, "plan:S01"); err != nil || ok {
		t.Fatalf("empty issue: ok=%v err=%v", ok, err)
	}
	if u, err := b.SliceUnits("M02"); err != nil || len(u) != 0 {
		t.Fatalf("units on an empty issue = %v %v", u, err)
	}
	for _, p := range []struct{ kind, text string }{
		{"plan:S01", "slice one\nline two"}, {"plan:S02", "slice two"}, {"plan", "plain plan note"},
	} {
		if ch, err := b.NotePut(n, p.kind, p.text); err != nil || !ch {
			t.Fatalf("put %s = %v %v", p.kind, ch, err)
		}
	}
	if got, ok, _ := b.NoteGet(n, "plan:S01"); !ok || got != "slice one\nline two" {
		t.Errorf("plan:S01 = %q %v", got, ok)
	}
	if got, ok, _ := b.NoteGet(n, "plan"); !ok || got != "plain plan note" {
		t.Errorf("plan = %q %v", got, ok)
	}
	if u, _ := b.SliceUnits("M02"); !reflect.DeepEqual(u, []string{"S01", "S02"}) {
		t.Errorf("units = %v (the plain plan note is not a unit)", u)
	}
	var marks []string
	for _, c := range f.Fake.Issues[0].Comments {
		marks = append(marks, strings.SplitN(c.Body, "\n", 2)[0])
	}
	if want := []string{"<!-- rota:plan:S01 -->", "<!-- rota:plan:S02 -->", "<!-- rota:plan -->"}; !reflect.DeepEqual(marks, want) {
		t.Errorf("markers = %v", marks)
	}
	if ch, err := b.NotePut(n, "plan:S01", "slice one\nline two"); err != nil || ch {
		t.Errorf("idempotent put = %v %v", ch, err)
	}
	if rm, err := b.NoteRm(n, "plan:S01"); err != nil || !rm {
		t.Fatalf("rm = %v %v", rm, err)
	}
	if rm, _ := b.NoteRm(n, "plan:S01"); rm {
		t.Error("second rm reported removal")
	}
	if u, _ := b.SliceUnits("M02"); !reflect.DeepEqual(u, []string{"S02"}) {
		t.Errorf("units after rm = %v", u)
	}
	if got, ok, _ := b.NoteGet(n, "plan"); !ok || got != "plain plan note" {
		t.Errorf("plain plan after slice rm = %q %v", got, ok)
	}
	b.NoteRm(n, "plan:S02")
	b.NoteRm(n, "plan")
	if len(f.Fake.Issues[0].Comments) != 0 {
		t.Errorf("comments left: %+v", f.Fake.Issues[0].Comments)
	}
	if _, err := b.NotePut(n, "plan:x1", "bad"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad slice kind: %v", err)
	}
}

func childFixture() (*trackertest.MS, *Issues) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{{Number: 1, Title: "M01 — a"}, {Number: 2, Title: "M02 — b"}}}
	f.Fake.Milestones = []string{"M01 — a", "M02 — b"}
	b := msIssues(f)
	for _, id := range []string{"M01", "M02"} {
		if _, err := b.MilestoneAdd(id, map[string]string{"M01": "a", "M02": "b"}[id], "sum", nil, ms.KindDelivery, "2026-10-02"); err != nil {
			panic(err)
		}
	}
	return f, b
}

func trackerBody(t *testing.T, b *Issues, mid string) string {
	t.Helper()
	is, err := b.TrackerIssue(mid)
	if err != nil {
		t.Fatal(err)
	}
	return is.Body
}

// AC-1: creating an item in a milestone lists it on the tracking issue.
func TestCreateListsChildOnTrackingIssue(t *testing.T) {
	_, b := childFixture()
	res, err := b.Create(CreateInput{Kind: "features", Title: "New thing", Fields: []Field{{Name: "Milestone", Value: "M01"}}})
	if err != nil {
		t.Fatal(err)
	}
	body := trackerBody(t, b, "M01")
	if want := "- #" + res.ID + " New thing"; !strings.Contains(body, want) {
		t.Fatalf("tracking body lacks %q:\n%s", want, body)
	}
	if strings.Contains(trackerBody(t, b, "M02"), "New thing") {
		t.Error("M02 lists the item")
	}
}

// AC-2: moving or clearing the milestone updates both tracking issues.
func TestSetMilestoneUpdatesBothTrackingIssues(t *testing.T) {
	_, b := childFixture()
	res, err := b.Create(CreateInput{Kind: "features", Title: "Mover", Fields: []Field{{Name: "Milestone", Value: "M01"}}})
	if err != nil {
		t.Fatal(err)
	}
	line := "- #" + res.ID + " Mover"
	if _, err := b.SetField(res.ID, "milestone", "M02"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(trackerBody(t, b, "M01"), line) || !strings.Contains(trackerBody(t, b, "M02"), line) {
		t.Fatalf("after move:\nM01:\n%s\nM02:\n%s", trackerBody(t, b, "M01"), trackerBody(t, b, "M02"))
	}
	if _, err := b.SetField(res.ID, "milestone", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(trackerBody(t, b, "M02"), line) {
		t.Fatalf("after clear M02 still lists it:\n%s", trackerBody(t, b, "M02"))
	}
}

// AC-3: sync regenerates the section and reports the drift.
func TestSyncMilestoneChildrenReportsDrift(t *testing.T) {
	f, b := childFixture()
	f.Fake.Issues = append(f.Fake.Issues,
		tracker.Issue{Key: tracker.NumKey(50), Title: "late", State: "closed", Milestone: "M01 — a"},
		tracker.Issue{Key: tracker.NumKey(51), Title: "other", State: "open", Milestone: "M02 — b"})
	r, err := b.SyncMilestoneChildren("M01")
	if err != nil || !r.Changed || !reflect.DeepEqual(r.Added, []string{"#50"}) || len(r.Removed) != 0 {
		t.Fatalf("first sync = %+v %v", r, err)
	}
	if body := trackerBody(t, b, "M01"); !strings.Contains(body, "- #50 late") || strings.Contains(body, "other") || strings.Contains(body, "- #1 ") {
		t.Fatalf("body:\n%s", body)
	}
	r, err = b.SyncMilestoneChildren("M01")
	if err != nil || r.Changed {
		t.Fatalf("second sync = %+v %v", r, err)
	}
	f.Fake.Issues[len(f.Fake.Issues)-2].Milestone = ""
	r, err = b.SyncMilestoneChildren("M01")
	if err != nil || !r.Changed || !reflect.DeepEqual(r.Removed, []string{"#50"}) {
		t.Fatalf("drift sync = %+v %v", r, err)
	}
}

// AC-4: put keeps the generated section; sync keeps the plan.
func TestMilestonePutKeepsChildrenAndSyncKeepsPlan(t *testing.T) {
	f, b := childFixture()
	f.Fake.Issues = append(f.Fake.Issues, tracker.Issue{Key: tracker.NumKey(50), Title: "kid", State: "open", Milestone: "M01 — a"})
	if _, err := b.SyncMilestoneChildren("M01"); err != nil {
		t.Fatal(err)
	}
	if changed, err := b.MilestonePut("M01", "---\nid: M01\n---\n\n# Rewritten plan"); err != nil || !changed {
		t.Fatalf("put = %v %v", changed, err)
	}
	body := trackerBody(t, b, "M01")
	if !strings.Contains(body, "Rewritten plan") || !strings.Contains(body, "- #50 kid") {
		t.Fatalf("after put:\n%s", body)
	}
	plan, err := b.MilestoneShow("M01")
	if err != nil || strings.Contains(plan, "kid") || strings.Contains(plan, "rota:children") || !strings.HasSuffix(plan, "# Rewritten plan") {
		t.Fatalf("show = %q %v", plan, err)
	}
	f.Fake.Issues[len(f.Fake.Issues)-1].Title = "kid renamed"
	if _, err := b.SyncMilestoneChildren("M01"); err != nil {
		t.Fatal(err)
	}
	if body := trackerBody(t, b, "M01"); !strings.Contains(body, "# Rewritten plan") || !strings.Contains(body, "- #50 kid renamed") {
		t.Fatalf("after sync:\n%s", body)
	}
}

func TestIssuesMilestoneAddRejectsUnknownKind(t *testing.T) {
	fake := &trackertest.MS{Fake: &trackertest.Fake{}}
	b := msIssues(fake)
	if _, err := b.MilestoneAdd("", "Odd", "s", nil, "bogus", "2026-10-02"); err == nil {
		t.Error("unknown kind accepted")
	}
	if len(fake.Issues) != 0 {
		t.Errorf("nothing may be created: %+v", fake.Issues)
	}
}

// A title StubOn refuses must create no native milestone, labels or issue:
// an orphan native milestone would burn the ID.
func TestIssuesMilestoneAddRefusedTitleCreatesNothing(t *testing.T) {
	fake := &trackertest.MS{Fake: &trackertest.Fake{}}
	b := msIssues(fake)
	if _, err := b.MilestoneAdd("", "bad\ntitle", "s", nil, ms.KindDelivery, "2026-10-02"); err == nil {
		t.Fatal("newline title accepted")
	}
	if len(fake.Native) != 0 || len(fake.Issues) != 0 {
		t.Errorf("nothing may be created: native=%+v issues=%+v", fake.Native, fake.Issues)
	}
	if id, err := b.NextMilestoneID(); err != nil || id != "M01" {
		t.Errorf("next id = %q %v, want M01", id, err)
	}
}

// A given ID is finished only over an open milestone of the same title; any
// other holder of the ID is refused by name and nothing is created.
func TestIssuesMilestoneAddGivenIDRefusesOtherHolders(t *testing.T) {
	issue := func(n int, title, state, milestone string) tracker.Issue {
		return tracker.Issue{Key: tracker.NumKey(n), Title: title, State: state, Milestone: milestone, Labels: []string{"milestone-tracker"}}
	}
	open := tracker.Milestone{Number: 1, Title: "M01 — Core", State: "open"}
	for name, c := range map[string]struct {
		native []tracker.Milestone
		issues []tracker.Issue
		want   string
	}{
		"other native title":     {native: []tracker.Milestone{{Number: 1, Title: "M01 — Other", State: "open"}}, want: "M01 — Other"},
		"closed native":          {native: []tracker.Milestone{{Number: 1, Title: "M01 — Core", State: "closed"}}, want: "closed native milestone"},
		"second native":          {native: []tracker.Milestone{open, {Number: 2, Title: "M01 - Core", State: "open"}}, want: "M01 - Core"},
		"other issue title":      {native: []tracker.Milestone{open}, issues: []tracker.Issue{issue(3, "M01 — Other", "open", "M01 — Core")}, want: "#3"},
		"closed issue":           {native: []tracker.Milestone{open}, issues: []tracker.Issue{issue(3, "M01 — Core", "closed", "M01 — Core")}, want: "closed tracking issue #3"},
		"issue without a native": {issues: []tracker.Issue{issue(3, "M01 — Core", "open", "")}, want: "#3"},
		"two issues": {native: []tracker.Milestone{open},
			issues: []tracker.Issue{issue(3, "M01 — Core", "open", "M01 — Core"), issue(4, "M01 — Core", "open", "M01 — Core")}, want: "#4"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &trackertest.MS{Fake: &trackertest.Fake{Issues: c.issues}, Native: c.native}
			_, err := msIssues(f).MilestoneAdd("M01", "Core", "s", nil, ms.KindDelivery, "2026-10-02")
			var ref *RefusedError
			if !errors.As(err, &ref) || !strings.Contains(ref.Msg, c.want) {
				t.Fatalf("err = %v, want a refusal naming %q", err, c.want)
			}
			if len(f.Native) != len(c.native) || len(f.Issues) != len(c.issues) {
				t.Errorf("created something: native=%+v issues=%+v", f.Native, f.Issues)
			}
		})
	}
}

// mustMsStub is ms.StubOn for fixtures with fixed, valid arguments.
func mustMsStub(id, title, summary string, depends []string, today string) string {
	s, err := ms.StubOn(id, title, summary, depends, today)
	if err != nil {
		panic(err)
	}
	return s
}

func TestNativeStateOf(t *testing.T) {
	for status, want := range map[string]string{"shipped": "closed", "archived": "closed", "active": "open", "planned": "open", "": "open"} {
		if got := nativeStateOf(status); got != want {
			t.Errorf("nativeStateOf(%q) = %q, want %q", status, got, want)
		}
	}
}

func TestHighestMilestoneNumber(t *testing.T) {
	found := []tracker.Milestone{{Title: "M01 — a"}, {Title: "M07 — b"}, {Title: "release 9"}, {Title: "M٠٣"}}
	if got := highestMilestoneNumber(found); got != 7 {
		t.Fatalf("highest = %d, want 7", got)
	}
	if got := highestMilestoneNumber(nil); got != 0 {
		t.Fatalf("highest of none = %d, want 0", got)
	}
}

// MilestoneStatus reports changed for any write it makes, not only for a
// status label that moved: here the label already reads active and only the
// native milestone is closed, so the call reopens it and must say so.
func TestMilestoneStatusChangedWhenOnlyNativeWritten(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(3), Title: "M01 — x", Labels: []string{"milestone-tracker", msStatusPrefix + "active"}, State: "open"},
	}}, Native: []tracker.Milestone{{Number: 1, Title: "M01 — x", State: "closed"}}}
	changed, err := msIssues(f).MilestoneStatus("M01", "active")
	if err != nil {
		t.Fatal(err)
	}
	if f.Native[0].State != "open" {
		t.Fatalf("native not reopened: %+v", f.Native)
	}
	if !changed {
		t.Error("changed = false although the native milestone was written")
	}
}

// Nothing to write: label, issue, body and native milestone already agree.
func TestMilestoneStatusUnchangedWhenNothingWritten(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(3), Title: "M01 — x", Labels: []string{"milestone-tracker", msStatusPrefix + "active"}, State: "open"},
	}}, Native: []tracker.Milestone{{Number: 1, Title: "M01 — x", State: "open"}}}
	if changed, err := msIssues(f).MilestoneStatus("M01", "active"); err != nil || changed {
		t.Errorf("changed = %v, %v; want false", changed, err)
	}
}

// SlicePlans keeps no part totals, so a torn slice plan lists from the parts
// present while SliceGet refuses it. That is safe: SlicePlans only feeds the
// plan listing (internal/plan/notes.go List), which reads frontmatter from part
// 1, and no landing or acceptance decision reads a slice plan.
func TestSlicePlansListsTornNoteWhileSliceGetRefuses(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(3), Title: "M02 — Sharing", Labels: []string{"milestone-tracker"}, State: "open",
			Comments: []tracker.Comment{{ID: "1", Author: "maintainer", Body: "<!-- rota:plan:S01 1/2 -->\n---\nunit: S01\n---\nbody\n"}}},
	}}}
	b := msIssues(f)
	plans, err := b.SlicePlans("M02")
	if err != nil || len(plans) != 1 || !strings.Contains(plans[0].Text, "unit: S01") {
		t.Fatalf("SlicePlans of a torn note: %+v %v", plans, err)
	}
	if _, _, err := b.SliceGet("M02", "S01"); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("SliceGet must refuse a torn note, got %v", err)
	}
}
