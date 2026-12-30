package backlog

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/acceptance"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/tracker"
)

// pushFake is the fake tracker plus the forge's push-access answer.
type pushFake struct {
	*fakeTracker
	push map[string]bool
}

func (p *pushFake) CanPush(_ context.Context, login string) (bool, error) {
	return p.push[login], nil
}

const trustAC = "## Acceptance\n- [ ] AC-1: works\n"

func proofNote(author, rows string) tracker.Comment {
	return tracker.Comment{ID: "9", Author: author, Body: "<!-- rota:proof -->\n## Proof\n" + rows}
}

func trustIssues(t *testing.T, comments ...tracker.Comment) *Issues {
	t.Helper()
	tr := &fakeTracker{Issues: []Issue{{Key: tracker.NumKey(1), Title: "T", State: "open", Body: trustAC, Comments: comments}}}
	return &Issues{Cfg: mustDecode(t, `{}`), Tracker: &pushFake{tr, map[string]bool{"maintainer": true}}, CountProof: stubCountProof}
}

func TestCompleteIgnoresProofFromUntrustedAuthor(t *testing.T) {
	b := trustIssues(t, proofNote("mallory", "- tests · PASS · ok\n"))
	_, err := b.Complete("1", CompleteInput{Commit: "abc", Reason: "done", UnmetReason: "n/a"})
	var ref *RefusedError
	if !errors.As(err, &ref) || !errors.Is(err, ErrProofMissing) {
		t.Fatalf("want proof refusal, got %v", err)
	}
	if !strings.Contains(ref.Msg, "mallory") {
		t.Fatalf("refusal must name the author: %q", ref.Msg)
	}
}

func TestCompleteCountsProofFromTrustedAuthors(t *testing.T) {
	for _, author := range []string{"fake-user", "maintainer"} {
		b := trustIssues(t, proofNote(author, "- tests · PASS · ok\n"))
		if ok, err := b.Complete("1", CompleteInput{Commit: "abc", Reason: "done", UnmetReason: "n/a"}); !ok || err != nil {
			t.Fatalf("%s: %v %v", author, ok, err)
		}
	}
}

func TestUnmetAcceptanceIgnoresUntrustedNotes(t *testing.T) {
	sha := "abc1234"
	lookup := proof.Lookup
	mark := tracker.Comment{ID: "3", Author: "mallory", Body: "<!-- rota:acceptance -->\n" + acceptance.RenderMarks([]acceptance.Mark{{ID: "AC-1", Date: "2026-12-06", Sha: sha, Check: "tests", Text: "works"}})}
	proof := proofNote("mallory", "- 2026-12-06 · tests · PASS · "+sha+" · ok\n")
	b := trustIssues(t, mark, proof)
	is, _, _ := b.require("1")
	comments, _ := b.Tracker.Comments(context.Background(), is.Key)
	unmet, ignored, err := UnmetAcceptance("1", is.Body, comments, lookup, nil, NoteTrustOf(context.Background(), b.Tracker))
	if err != nil || len(unmet) != 1 || len(ignored) != 1 || ignored[0] != "mallory" {
		t.Fatalf("unmet %v ignored %v err %v", unmet, ignored, err)
	}
	mark.Author, proof.Author = "maintainer", "fake-user"
	unmet, ignored, err = UnmetAcceptance("1", is.Body, []tracker.Comment{mark, proof}, lookup, nil, NoteTrustOf(context.Background(), b.Tracker))
	if err != nil || len(unmet) != 0 || len(ignored) != 0 {
		t.Fatalf("trusted notes must count: unmet %v ignored %v err %v", unmet, ignored, err)
	}
}

func TestNoteGetTrustedLeavesNoteGetWhole(t *testing.T) {
	b := trustIssues(t, proofNote("mallory", "- a · PASS · x\n"))
	if text, ok, ignored, _ := b.NoteGetTrusted("1", "proof"); ok || text != "" || len(ignored) != 1 {
		t.Fatalf("trusted read: %q %v %v", text, ok, ignored)
	}
	if text, ok, _ := b.NoteGet("1", "proof"); !ok || !strings.Contains(text, "a · PASS") {
		t.Fatalf("NoteGet must stay whole for writes: %q %v", text, ok)
	}
}

// A write to a counted note rewrites only the trusted parts: an untrusted
// part is left as it is and its rows never move into a part we wrote.
func TestNotePutLeavesUntrustedPartAlone(t *testing.T) {
	b := trustIssues(t, proofNote("mallory", "- a · PASS · x\n"))
	if _, err := b.NotePut("1", "proof", "## Proof\n- mine · PASS · y\n"); err != nil {
		t.Fatal(err)
	}
	tr := b.Tracker.(*pushFake)
	var mallory, mine int
	for _, c := range tr.Issues[0].Comments {
		switch {
		case c.Author == "mallory" && strings.Contains(c.Body, "a · PASS") && !strings.Contains(c.Body, "mine"):
			mallory++
		case c.Author != "mallory" && strings.Contains(c.Body, "mine") && !strings.Contains(c.Body, "a · PASS"):
			mine++
		}
	}
	if len(tr.Issues[0].Comments) != 2 || mallory != 1 || mine != 1 {
		t.Fatalf("comments: %+v", tr.Issues[0].Comments)
	}
}

// A note whose header says it has n parts but whose parts are not 1..n is
// torn: a read and a write both refuse it, so a short note is never taken for
// the whole one and written back.
func TestNoteWithMissingPartIsRefused(t *testing.T) {
	part := func(id string, hdr string, body string) tracker.Comment {
		return tracker.Comment{ID: id, Author: "maintainer", Body: "<!-- rota:design " + hdr + " -->\n" + body}
	}
	for name, comments := range map[string][]tracker.Comment{
		"part 2 of 3 missing": {part("1", "1/3", "one\n"), part("3", "3/3", "three\n")},
		"last part missing":   {part("1", "1/2", "one\n")},
		"duplicate part":      {part("1", "1/2", "one\n"), part("2", "1/2", "uno\n")},
	} {
		t.Run(name, func(t *testing.T) {
			b := trustIssues(t, comments...)
			if text, ok, err := b.NoteGet("1", "design"); err == nil {
				t.Errorf("NoteGet read a torn note as %q (found %v)", text, ok)
			}
			if _, err := b.NotePut("1", "design", "rewritten\n"); err == nil {
				t.Errorf("NotePut rewrote a torn note")
			}
		})
	}
	whole := trustIssues(t, part("1", "1/2", "one\n"), part("2", "2/2", "two\n"))
	if text, ok, err := whole.NoteGet("1", "design"); err != nil || !ok || text != "one\ntwo" {
		t.Errorf("whole note: %q %v %v", text, ok, err)
	}
}

func twoPartNote(author, idBase string) []tracker.Comment {
	a, _ := strconv.Atoi(idBase)
	return []tracker.Comment{
		{ID: strconv.Itoa(a), Author: author, Body: "<!-- rota:proof 1/2 -->\n## Proof\n- a · PASS · ok\n"},
		{ID: strconv.Itoa(a + 1), Author: author, Body: "<!-- rota:proof 2/2 -->\n- b · PASS · ok\n"},
	}
}

func TestTwoTrustedAuthorsWithCompleteMultiPartNotesAreNotIncomplete(t *testing.T) {
	comments := append(twoPartNote("fake-user", "10"), twoPartNote("maintainer", "20")...)
	b := trustIssues(t, comments...)
	if _, ok, _, err := b.NoteGetTrusted("1", "proof"); err != nil || !ok {
		t.Fatalf("each author's note is complete: ok %v err %v", ok, err)
	}
}

func TestTornNoteRefusalSaysRetryBeforeRemove(t *testing.T) {
	b := trustIssues(t, twoPartNote("fake-user", "10")[:1]...)
	_, _, _, err := b.NoteGetTrusted("1", "proof")
	var ref *RefusedError
	if !errors.As(err, &ref) {
		t.Fatalf("want refusal, got %v", err)
	}
	retry, rm := strings.Index(ref.Msg, "retry"), strings.Index(ref.Msg, "rota item note rm")
	if retry < 0 || rm < 0 || retry > rm || !strings.Contains(ref.Msg, "still") {
		t.Fatalf("retry must come before rm and rm only after a failed retry: %q", ref.Msg)
	}
}

// item show reads the acceptance note through NoteGetTrusted: the same torn
// fixture the gate and the snapshot refuse (see note_snapshot_test.go).
func TestNoteGetTrustedRefusesTornAcceptance(t *testing.T) {
	b := trustIssues(t, tornAcceptance("maintainer")...)
	if _, _, _, err := b.NoteGetTrusted("1", "acceptance"); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("want incomplete refusal, got %v", err)
	}
}

// Trusted rewrites must keep author-local sequences whole, even when the new
// chunk count differs and one sequence belongs entirely to another author.
func TestTrustedNoteRewrite(t *testing.T) {
	for _, kind := range []string{"proof", "acceptance"} {
		for _, mixed := range []bool{false, true} {
			t.Run(kind+"/mixed="+strconv.FormatBool(mixed), func(t *testing.T) {
				textFor := func(author string) string {
					if kind == "proof" {
						return "## Proof\n- 2026-12-11 · " + author + " · PASS · abc1234 · first\n- 2026-12-11 · " + author + "-second · PASS · abc1234 · second"
					}
					return acceptance.RenderMarks([]acceptance.Mark{{ID: "AC-1", Date: "2026-12-11", Sha: "abc1234", Check: author, Text: "works"}})
				}
				var comments []tracker.Comment
				add := func(author string, base int) {
					text := textFor(author)
					// Split inside a row: no whitespace may be inserted between parts.
					cut := len(text) / 2
					for i, chunk := range []string{text[:cut], text[cut:]} {
						comments = append(comments, tracker.Comment{ID: strconv.Itoa(base + i), Author: author, Body: marker.NoteHeader(kind, i+1, 2) + chunk})
					}
				}
				add("maintainer", 20)
				if mixed {
					add("fake-user", 10)
				}
				outsider := tracker.Comment{ID: "99", Author: "mallory", Body: marker.NoteHeader(kind, 1, 1) + "untrusted content"}
				comments = append(comments, outsider)
				b := trustIssues(t, comments...)
				b.NoteLimit = "80"
				tr := b.Tracker.(*pushFake)
				check := func(want string) {
					t.Helper()
					got, ok, ignored, err := b.NoteGetTrusted("1", kind)
					if err != nil || !ok || got != want || !slices.Equal(ignored, []string{"mallory"}) {
						t.Fatalf("trusted read: got %q want %q ok %v ignored %v error %v", got, want, ok, ignored, err)
					}
					snap := b.noteSnapshot(tr.Issues[0])
					n := snap.read(kind)
					if n.err != nil || n.text != want {
						t.Fatalf("snapshot: text %q error %v", n.text, n.err)
					}
					if kind == "proof" {
						wantRows := 2
						if mixed {
							wantRows = 4
						}
						if strings.Contains(want, "additional") {
							wantRows++
						}
						if count := proof.CountRows(got); count != wantRows {
							t.Fatalf("proof.CountRows = %d, want %d: %q", count, wantRows, got)
						}
						if count, _, err := snap.proofCount(proof.CountRows); err != nil || count != wantRows {
							t.Fatalf("snapshot count %d want %d error %v", count, wantRows, err)
						}
					}
					found := false
					for _, c := range tr.Issues[0].Comments {
						if c.ID == outsider.ID {
							found = true
							if c != outsider {
								t.Fatalf("untrusted comment changed: %+v", c)
							}
						}
					}
					if !found {
						t.Fatal("untrusted comment deleted")
					}
				}
				text := "- AC-1 · 2026-12-11 · abc1234 · maintainer · works"
				if mixed {
					text = "- AC-1 · 2026-12-11 · abc1234 · fake-user · works\n" + text
				}
				if kind == "proof" {
					text = "- 2026-12-11 · maintainer · PASS · abc1234 · first\n- 2026-12-11 · maintainer-second · PASS · abc1234 · second"
					if mixed {
						text = "- 2026-12-11 · fake-user · PASS · abc1234 · first\n- 2026-12-11 · fake-user-second · PASS · abc1234 · second\n" + text
					}
					text = "## Proof\n" + text
				}
				check(text)
				before := slices.Clone(tr.Issues[0].Comments)
				if changed, err := b.NotePut("1", kind, text); changed || err != nil {
					t.Fatalf("unchanged save: changed %v error %v", changed, err)
				}
				if !slices.Equal(before, tr.Issues[0].Comments) {
					t.Fatal("unchanged save mutated comments")
				}
				check(text)
				addition := "\n- AC-2 · 2026-12-11 · abc1234 · tests · additional"
				if kind == "proof" {
					addition = "\n- 2026-12-11 · additional · PASS · abc1234 · new row"
				}
				want := text + addition
				if changed, err := b.NotePut("1", kind, want); !changed || err != nil {
					t.Fatalf("changed save: changed %v error %v", changed, err)
				}
				check(want)
				if changed, err := b.NotePut("1", kind, want); changed || err != nil {
					t.Fatalf("second unchanged save: changed %v error %v", changed, err)
				}
			})
		}
	}
}

type unknownNoteOwner struct{ *pushFake }

func (*unknownNoteOwner) AuthenticatedUser(context.Context) (string, error) {
	return "", errors.New("owner unavailable")
}

func TestTrustedNoteRewriteNeedsOwner(t *testing.T) {
	b := trustIssues(t, twoPartNote("fake-user", "10")...)
	tr := &unknownNoteOwner{b.Tracker.(*pushFake)}
	b.Tracker = tr
	before := slices.Clone(tr.Issues[0].Comments)
	changed, err := b.NotePut("1", "proof", "## Proof\n- more")
	if err == nil || changed || !slices.Equal(before, tr.Issues[0].Comments) {
		t.Fatalf("unknown author could split an existing sequence: changed=%v err=%v", changed, err)
	}
}

// The current user and authors with push access count; a stranger, and an
// author whose access cannot be read, do not.
func TestTrustedCommentsLeavesOutUntrustedAuthors(t *testing.T) {
	note := func(id, author string) tracker.Comment {
		return tracker.Comment{ID: id, Author: author, Body: marker.CommentHeader("feedback") + "text"}
	}
	b := trustIssues(t, note("1", "fake-user"), note("2", "maintainer"), note("3", "mallory"), note("4", ""))
	rows, err := b.TrustedComments("1", "feedback")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	if !slices.Equal(ids, []string{"1", "2"}) {
		t.Errorf("trusted comments = %v, want 1 and 2", ids)
	}
	if all, _ := b.Comments("1", "feedback"); len(all) != 4 {
		t.Errorf("Comments must stay whole: %d", len(all))
	}
}
