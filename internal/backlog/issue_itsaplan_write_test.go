package backlog

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/connections"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/tracker/itsaplantest"
)

// `item create`, `item show` and `item complete` against an It's a Plan
// project: the fields block lives in the rota custom field, done moves the
// issue to the completed column, reopen back to an unstarted one.
func TestItsaplanCreateCompleteRoundTrip(t *testing.T) {
	s := itsaplantest.New(t, itsaplantest.Options{})
	it := tracker.NewItsaplan(connections.Connection{Name: "plan", Kind: connections.KindItsaplan, Site: s.URL}, s.Key(), "MKT")
	b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: it, CountProof: stubCountProof}

	res, err := b.Create(CreateInput{Kind: "tasks", Title: "Widen the seam", Desc: "details\n\n## Acceptance\n- [ ] works\n", Fields: []Field{{Name: "Related", Value: "#5"}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.Field("MKT-1"), "rota:fields") {
		t.Errorf("no fields block in the rota field: %q (id %s)", s.Field("MKT-1"), res.ID)
	}
	item, err := b.Get("MKT-1")
	if err != nil || item.Title != "Widen the seam" {
		t.Fatalf("%+v %v", item, err)
	}
	if changed, err := b.Complete("MKT-1", CompleteInput{Reason: "done", Commit: "abc1234", Date: "2026-10-20", NoProof: true}); err != nil || !changed {
		t.Fatalf("complete: %v %v", changed, err)
	}
	if got := s.Column("MKT-1"); got != 4 {
		t.Errorf("done moved the issue to column %d, want the completed one", got)
	}
	if changed, err := b.Reopen("MKT-1"); err != nil || !changed || s.Column("MKT-1") != 2 {
		t.Errorf("reopen: %v %v column %d", changed, err, s.Column("MKT-1"))
	}
}

// An edited part keeps its old display name. New parts carry the same
// account ID but the current display name, which another account can share.
func TestTrustedNoteRewriteAfterDisplayNameChange(t *testing.T) {
	s := itsaplantest.New(t, itsaplantest.Options{})
	it := tracker.NewItsaplan(connections.Connection{Name: "plan", Kind: connections.KindItsaplan, Site: s.URL}, s.Key(), "MKT")
	b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: it, NoteLimit: "80"}
	key := s.Add(itsaplantest.Issue{Title: "Proof"})
	s.AddHumanComment(key, "<!-- rota:proof -->\n## Proof\nold", "user-1", "Old Name")
	s.AddHumanComment(key, "<!-- rota:proof -->\n## Proof\nother", "user-2", "Rota")
	want := "## Proof\n- 2026-12-19 · tests · PASS · abc1234 · " + strings.Repeat("extra detail ", 10) + "done"
	if changed, err := b.NotePut(key, "proof", want); err != nil || !changed {
		t.Fatalf("changed %v error %v", changed, err)
	}
	got, ok, ignored, err := b.NoteGetTrusted(key, "proof")
	if err != nil || !ok || got != want || len(ignored) != 1 || ignored[0] != "Rota" {
		t.Fatalf("got %q ok %v ignored %v error %v", got, ok, ignored, err)
	}
	note := b.noteSnapshot(Issue{Key: tracker.IssueKey(key)}).read("proof")
	if note.err != nil || note.text != want {
		t.Fatalf("completion snapshot got %q error %v", note.text, note.err)
	}
}
