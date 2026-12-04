package backlog

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/backlog/trackertest"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

// storeBE is a Backend whose milestone store is st; only that is exercised.
type storeBE struct {
	Backend
	st ms.Store
}

func (b storeBE) MilestoneStore() ms.Store { return b.st }

func decisionItem(milestone string) *Item {
	it := &Item{ID: "12"}
	it.Fields.Milestone = milestone
	return it
}

func TestCompleteAppendsDecision(t *testing.T) {
	stores := map[string]func(t *testing.T) (ms.Store, string){
		"file": func(t *testing.T) (ms.Store, string) {
			st := ms.FileStore{Root: t.TempDir()}
			id, err := st.Add("Fog", "Find out.", nil, "delivery")
			if err != nil {
				t.Fatal(err)
			}
			return st, id
		},
		"issues": func(t *testing.T) (ms.Store, string) {
			f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{}}
			st := msIssues(f).MilestoneStore()
			id, err := st.Add("Fog", "Find out.", nil, "delivery")
			if err != nil {
				t.Fatal(err)
			}
			return st, id
		},
	}
	for name, mk := range stores {
		t.Run(name, func(t *testing.T) {
			st, mid := mk(t)
			be := storeBE{st: st}
			got, err := LogDecision(be, decisionItem(mid), "#12", "use X")
			if err != nil || got != mid {
				t.Fatalf("%q %v", got, err)
			}
			text, _ := st.Show(mid)
			if !strings.Contains(text, "## Decisions\n\n- #12: use X\n") {
				t.Fatalf("decision line missing:\n%s", text)
			}
			if _, err := LogDecision(be, decisionItem(mid), "#12", "use X"); err != nil {
				t.Fatal(err)
			}
			again, _ := st.Show(mid)
			if again != text {
				t.Errorf("a repeat must not add a second line:\n%s", again)
			}
		})
	}
}

func TestLogDecisionSkipsWithoutMilestoneOrStore(t *testing.T) {
	st := ms.FileStore{Root: t.TempDir()}
	if got, err := LogDecision(storeBE{st: st}, decisionItem(""), "#12", "g"); err != nil || got != "" {
		t.Errorf("no milestone: %q %v", got, err)
	}
	if got, err := LogDecision(struct{ Backend }{}, decisionItem("M01"), "#12", "g"); err != nil || got != "" {
		t.Errorf("no store: %q %v", got, err)
	}
}

func TestLogDecisionKeepsConcurrentLines(t *testing.T) {
	st := ms.FileStore{Root: t.TempDir()}
	mid, err := st.Add("Fog", "Find out.", nil, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	const n = 20
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := LogDecision(storeBE{st: st}, decisionItem(mid), fmt.Sprintf("#%d", i), "gist")
			errs <- err
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	text, err := st.Show(mid)
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if line := fmt.Sprintf("- #%d: gist\n", i); !strings.Contains(text, line) {
			t.Errorf("line %q lost", line)
		}
	}
}

// The line is appended to the body read for the write: a decision is one read of
// the tracking issue and one edit, with no earlier copy carried between them.
func TestLogDecisionEditsTheBodyItReadForTheWrite(t *testing.T) {
	f := &trackertest.MS{Fake: &trackertest.Fake{}, Native: []tracker.Milestone{}}
	st := msIssues(f).MilestoneStore()
	mid, err := st.Add("Fog", "Find out.", nil, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	f.Calls = nil
	if _, err := LogDecision(storeBE{st: st}, decisionItem(mid), "#12", "use X"); err != nil {
		t.Fatal(err)
	}
	if lists, edits := callsOf(f, "list"), callsOf(f, "edit"); lists != 1 || edits != 1 {
		t.Errorf("lists = %d, edits = %d, want 1 and 1: %+v", lists, edits, f.Calls)
	}
}
