package artifact_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/design"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/tracker"
)

// documentTracker serializes individual network calls, never a multipart write.
// The barrier pauses A after its first edit; B can then finish before A's tail
// unless the document store holds its shared mutation lock.
type documentTracker struct {
	*trackertest.Fake
	mu             sync.Mutex
	paused, resume chan struct{}
	once           sync.Once
	pauseDelete    bool
}

func (f *documentTracker) Comments(ctx context.Context, key tracker.IssueKey) ([]tracker.Comment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Fake.Comments(ctx, key)
}
func (f *documentTracker) List(ctx context.Context, fl tracker.ListFilter) ([]tracker.Issue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Fake.List(ctx, fl)
}
func (f *documentTracker) AddComment(ctx context.Context, key tracker.IssueKey, body string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Fake.AddComment(ctx, key, body)
}
func (f *documentTracker) DeleteComment(ctx context.Context, key tracker.IssueKey, id string) error {
	f.mu.Lock()
	err := f.Fake.DeleteComment(ctx, key, id)
	f.mu.Unlock()
	if f.pauseDelete {
		f.once.Do(func() { close(f.paused); <-f.resume })
	}
	return err
}

func createDocument(s documentStore, key, text string) error {
	if d, ok := s.(design.Store); ok {
		return d.Create(key, text)
	}
	p := s.(plan.Store)
	r, err := p.Resolve(key)
	if err != nil {
		return err
	}
	_, err = p.Create(r, func(string) string { return text })
	return err
}

func TestDocumentStoresCreationDuringMultipartRemoval(t *testing.T) {
	for _, kind := range []string{"design", "item", "slice"} {
		t.Run(kind, func(t *testing.T) {
			a, b, key, alias, f := documentStores(t, kind)
			if err := createDocument(a, key, strings.Repeat("x", 100)); err != nil {
				t.Fatal(err)
			}
			f.paused, f.resume, f.pauseDelete = make(chan struct{}), make(chan struct{}), true
			aDone, bDone := make(chan struct{}), make(chan struct{})
			var aErr, bErr error
			go func() { defer close(aDone); aErr = a.Remove(key) }()
			waitDocument(t, f.paused)
			go func() { defer close(bDone); bErr = createDocument(b, alias, strings.Repeat("B", 100)) }()
			select {
			case <-bDone:
			case <-time.After(200 * time.Millisecond):
			}
			close(f.resume)
			waitDocument(t, aDone)
			waitDocument(t, bDone)
			if aErr != nil || bErr != nil {
				t.Fatalf("remove/create: %v, %v", aErr, bErr)
			}
			if got, err := a.Read(key); err != nil || got != strings.Repeat("B", 100)+"\n" {
				t.Fatalf("recreated document: %q, %v", got, err)
			}
		})
	}
}

func TestDocumentStoresConcurrentSliceAllocation(t *testing.T) {
	a, b, _, _, _ := documentStores(t, "slice")
	var wg sync.WaitGroup
	keys := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := []documentStore{a, b}[i%2].(plan.Store)
			key, err := p.Create(plan.Ref{Milestone: "M01", Slice: true}, func(unit string) string { return strings.Repeat(unit+" ", 40) })
			if err != nil {
				t.Error(err)
				return
			}
			keys <- key
		}(i)
	}
	wg.Wait()
	close(keys)
	seen := map[string]bool{}
	for key := range keys {
		if seen[key] {
			t.Errorf("duplicate allocated unit: %s", key)
		}
		seen[key] = true
		if _, err := a.Read(key); err != nil {
			t.Errorf("allocated plan %s: %v", key, err)
		}
	}
	if len(seen) != 8 {
		t.Fatalf("distinct slice plans: %d, want 8", len(seen))
	}
}
func (f *documentTracker) EditComment(ctx context.Context, key tracker.IssueKey, id, body string) error {
	f.mu.Lock()
	err := f.Fake.EditComment(ctx, key, id, body)
	f.mu.Unlock()
	if strings.Contains(body, "AAAA") && f.paused != nil {
		f.once.Do(func() { close(f.paused); <-f.resume })
	}
	return err
}

type documentStore interface {
	Read(string) (string, error)
	Replace(string, string) (bool, error)
	Remove(string) error
}

func documentStores(t *testing.T, kind string) (documentStore, documentStore, string, string, *documentTracker) {
	t.Helper()
	f := &documentTracker{Fake: &trackertest.Fake{Issues: []tracker.Issue{
		{Key: tracker.NumKey(42), Title: "M01 — Plans", Labels: []string{"milestone-tracker"}, State: "open"},
	}}}
	lockDir := t.TempDir() // the git-common state dir shared by both stores
	open := func() (artifact.Notes, error) { return &backlog.Issues{Tracker: f, NoteLimit: "80"}, nil }
	if kind == "design" {
		return design.NewNotes(artifact.NoteLocks{Dir: lockDir}, open), design.NewNotes(artifact.NoteLocks{Dir: lockDir}, open), "42", "#42", f
	}
	makePlan := func() plan.Store {
		return plan.NewNotes(artifact.NoteLocks{Dir: lockDir}, func(string) (artifact.Notes, error) { return open() },
			func() (plan.SliceStore, error) { return &backlog.Issues{Tracker: f, NoteLimit: "80"}, nil }, nil)
	}
	if kind == "slice" {
		return makePlan(), makePlan(), "M01-S01", "M01-S01", f
	}
	return makePlan(), makePlan(), "M01-B42", "#42", f
}

func waitDocument(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("document operation did not reach its barrier")
	}
}

func TestDocumentStoresConcurrentMultipartReplacement(t *testing.T) {
	for _, kind := range []string{"design", "item", "slice"} {
		t.Run(kind, func(t *testing.T) {
			a, b, key, alias, f := documentStores(t, kind)
			be := &backlog.Issues{Tracker: f, NoteLimit: "80"}
			noteKind := map[string]string{"design": "design", "item": "plan", "slice": "plan:S01"}[kind]
			if _, err := be.NotePut("42", noteKind, strings.Repeat("x", 100)); err != nil {
				t.Fatal(err)
			}
			f.paused, f.resume = make(chan struct{}), make(chan struct{})
			aDone, bDone := make(chan struct{}), make(chan struct{})
			var aErr, bErr error
			go func() { defer close(aDone); _, aErr = a.Replace(key, strings.Repeat("A", 100)) }()
			waitDocument(t, f.paused)
			go func() { defer close(bDone); _, bErr = b.Replace(alias, strings.Repeat("B", 100)) }()
			// If B is excluded it finishes after A. If it can enter, force its
			// entire write between A's two parts to reproduce silent corruption.
			select {
			case <-bDone:
			case <-time.After(200 * time.Millisecond):
			}
			close(f.resume)
			waitDocument(t, aDone)
			waitDocument(t, bDone)
			if aErr != nil || bErr != nil {
				t.Fatalf("replace errors: %v, %v", aErr, bErr)
			}
			got, err := a.Read(key)
			if err != nil {
				t.Fatal(err)
			}
			got = strings.TrimSuffix(got, "\n")
			if got != strings.Repeat("A", 100) && got != strings.Repeat("B", 100) {
				t.Fatalf("mixed document: A=%d B=%d bytes=%d", strings.Count(got, "A"), strings.Count(got, "B"), len(got))
			}
			t.Logf("complete document: A=%d B=%d bytes=%d", strings.Count(got, "A"), strings.Count(got, "B"), len(got))
		})
	}
}

func TestDocumentStoresRemoveDuringMultipartReplacement(t *testing.T) {
	for _, kind := range []string{"design", "item", "slice"} {
		t.Run(kind, func(t *testing.T) {
			a, b, key, alias, f := documentStores(t, kind)
			be := &backlog.Issues{Tracker: f, NoteLimit: "80"}
			noteKind := map[string]string{"design": "design", "item": "plan", "slice": "plan:S01"}[kind]
			if _, err := be.NotePut("42", noteKind, strings.Repeat("x", 100)); err != nil {
				t.Fatal(err)
			}
			f.paused, f.resume = make(chan struct{}), make(chan struct{})
			aDone, bDone := make(chan struct{}), make(chan struct{})
			var aErr, bErr error
			go func() { defer close(aDone); _, aErr = a.Replace(key, strings.Repeat("A", 100)) }()
			waitDocument(t, f.paused)
			go func() { defer close(bDone); bErr = b.Remove(alias) }()
			select {
			case <-bDone:
			case <-time.After(200 * time.Millisecond):
			}
			close(f.resume)
			waitDocument(t, aDone)
			waitDocument(t, bDone)
			if aErr != nil || bErr != nil {
				t.Fatalf("mutation errors: %v, %v", aErr, bErr)
			}
			if _, err := a.Read(key); err == nil {
				t.Fatal("removed document survived")
			}
		})
	}
}

// Store callbacks use the same alias identity as replacement and see the
// complete prior writer, rather than a partially edited multipart note.
func TestDocumentStoreUpdateDuringMultipartReplacement(t *testing.T) {
	a, b, key, _, f := documentStores(t, "design")
	be := &backlog.Issues{Tracker: f, NoteLimit: "80"}
	if _, err := be.NotePut("42", "design", strings.Repeat("x", 100)); err != nil {
		t.Fatal(err)
	}
	f.paused, f.resume = make(chan struct{}), make(chan struct{})
	aDone, bDone := make(chan struct{}), make(chan struct{})
	var aErr, bErr error
	go func() { defer close(aDone); _, aErr = a.Replace(key, strings.Repeat("A", 100)) }()
	waitDocument(t, f.paused)
	go func() {
		defer close(bDone)
		_, bErr = b.(design.Store).Update("F42", func(old string) (string, error) { return old + " amended", nil })
	}()
	select {
	case <-bDone:
	case <-time.After(200 * time.Millisecond):
	}
	close(f.resume)
	waitDocument(t, aDone)
	waitDocument(t, bDone)
	if aErr != nil || bErr != nil {
		t.Fatalf("mutation errors: %v, %v", aErr, bErr)
	}
	if got, err := a.Read(key); err != nil || got != strings.Repeat("A", 100)+" amended\n" {
		t.Fatalf("amended document: %q, %v", got, err)
	}
}

func TestDocumentStoreConcurrentCreationAndUpdates(t *testing.T) {
	a, b, key, _, _ := documentStores(t, "design")
	var wg sync.WaitGroup
	results := make(chan error, 6)
	for i, alias := range []string{"42", "#42", "F42", "42", "#42", "F42"} {
		wg.Add(1)
		go func(i int, alias string) {
			defer wg.Done()
			results <- a.(design.Store).Create(alias, strings.Repeat("seed ", 25))
		}(i, alias)
	}
	wg.Wait()
	close(results)
	ok, refused := 0, 0
	for err := range results {
		var e *exitcode.Error
		switch {
		case err == nil:
			ok++
		case errors.As(err, &e) && e.Exit == 4:
			refused++
		default:
			t.Fatal(err)
		}
	}
	if ok != 1 || refused != 5 {
		t.Fatalf("created=%d refused=%d", ok, refused)
	}
	for i, alias := range []string{"42", "#42", "F42", "42", "#42", "F42"} {
		wg.Add(1)
		go func(i int, alias string) {
			defer wg.Done()
			_, err := b.(design.Store).Update(alias, func(old string) (string, error) { return old + fmt.Sprintf("edit %d\n", i), nil })
			if err != nil {
				t.Error(err)
			}
		}(i, alias)
	}
	wg.Wait()
	got, err := a.Read(key)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if !strings.Contains(got, fmt.Sprintf("edit %d", i)) {
			t.Errorf("lost edit %d: %s", i, got)
		}
	}
}
