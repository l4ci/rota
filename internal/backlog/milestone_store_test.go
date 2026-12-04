package backlog

import (
	"errors"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/frontmatter"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

// Issues and Umbrella both hand out a ms.Store; the return types assert it.
var (
	_ func(*Issues) ms.Store   = (*Issues).MilestoneStore
	_ func(*Umbrella) ms.Store = (*Umbrella).MilestoneStore
)

func TestTrackerStoreRoundTrip(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{}}
	st := msIssues(f).MilestoneStore()
	if !st.OnTracker() {
		t.Fatal("tracker store reports OnTracker false")
	}
	id, err := st.Add("Title", "Summary.", []string{"M01"}, "delivery")
	if err != nil || id != "M01" {
		t.Fatalf("add = %q %v", id, err)
	}
	if changed, err := st.SetStatus(id, "active"); err != nil || !changed {
		t.Fatalf("set status = %v %v", changed, err)
	}
	if changed, err := st.SetStatus(id, "active"); err != nil || changed {
		t.Fatalf("repeat set status = %v %v", changed, err)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 || list[0].Status != "active" || ms.ActiveIDs(list)[0] != id {
		t.Fatalf("list = %+v %v", list, err)
	}
	text, err := st.Show(id)
	if err != nil || text[len(text)-1] != '\n' {
		t.Fatalf("show = %q %v", text, err)
	}
	if _, err := st.Put(id, "no frontmatter"); !errors.Is(err, ErrMilestoneText) {
		t.Fatalf("put without id: %v", err)
	}
	if changed, err := st.Put(id, text); err != nil || changed {
		t.Fatalf("put same text = %v %v", changed, err)
	}
}

// callsOf counts the recorded tracker calls named method.
func callsOf(f *trackertest.MS, method string) int {
	n := 0
	for _, c := range f.Calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

// Put and SetStatus take the changed result from the adapter write: neither
// reads the milestone back, so each looks the tracking issue up once.
func TestTrackerStoreWritesMakeNoReadBack(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{}}
	st := msIssues(f).MilestoneStore()
	id, err := st.Add("Title", "Summary.", nil, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	text, err := st.Show(id)
	if err != nil {
		t.Fatal(err)
	}

	f.Calls = nil
	if changed, err := st.Put(id, text+"\nMore.\n"); err != nil || !changed {
		t.Fatalf("put new text = %v %v", changed, err)
	}
	if n := callsOf(f, "list"); n != 1 {
		t.Errorf("put listed %d times, want 1: %+v", n, f.Calls)
	}

	f.Calls = nil
	if changed, err := st.SetStatus(id, "active"); err != nil || !changed {
		t.Fatalf("set status = %v %v", changed, err)
	}
	if n := callsOf(f, "list"); n != 1 {
		t.Errorf("set status listed %d times, want 1: %+v", n, f.Calls)
	}
}

// Update hands fn the text the store holds when it writes, keeps the child list
// and follows the depends field like Put, and writes nothing for an unchanged
// text, an fn error or a text without the id.
func TestTrackerStoreUpdate(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{}}
	st := msIssues(f).MilestoneStore()
	id, err := st.Add("Title", "Summary.", nil, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	stale, err := st.Show(id)
	if err != nil {
		t.Fatal(err)
	}
	// Another writer lands after that read.
	text, fields, order := ParseFieldsBlock(f.Issues[0].Body)
	text, _, _ = ms.SplitChildren(text)
	f.Issues[0].Body = RenderFieldsBlock(ms.JoinChildren(strings.TrimRight(text, "\n")+"\n\nLater.\n", ms.RenderChildren([]ms.ChildRef{{Ref: "#7", Title: "kid"}})), order, fields)

	changed, err := st.Update(id, func(old string) (string, error) {
		if old == stale || !strings.Contains(old, "Later.") || strings.Contains(old, "- #7") {
			t.Errorf("fn got:\n%s", old)
		}
		old, _ = frontmatter.UpdateField(old, "depends", "[M07]")
		return old + "\nMine.\n", nil
	})
	if err != nil || !changed {
		t.Fatalf("update = %v %v", changed, err)
	}
	body := f.Issues[0].Body
	for _, want := range []string{"Later.", "Mine.", "- #7 kid", "M07"} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	_, fields, _ = ParseFieldsBlock(body)
	if fields["Depends"] != "M07" {
		t.Errorf("Depends = %q", fields["Depends"])
	}

	f.Calls = nil
	if changed, err := st.Update(id, func(old string) (string, error) { return old, nil }); err != nil || changed {
		t.Errorf("unchanged = %v %v", changed, err)
	}
	boom := errors.New("boom")
	if _, err := st.Update(id, func(string) (string, error) { return "", boom }); !errors.Is(err, boom) {
		t.Errorf("fn error = %v", err)
	}
	if _, err := st.Update(id, func(string) (string, error) { return "no frontmatter", nil }); !errors.Is(err, ErrMilestoneText) {
		t.Errorf("text without id = %v", err)
	}
	if n := callsOf(f, "edit"); n != 0 {
		t.Errorf("%d edits, want none", n)
	}
}
