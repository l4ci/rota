package backlog

import (
	"errors"
	"strings"
	"testing"
)

func TestFileAcceptancePreflightIsReadOnly(t *testing.T) {
	body := "## Acceptance\n- [ ] AC-1: ready\n"
	f, _ := proj(t, map[string]string{".rota/BACKLOG.md": base, ".rota/bugs/B01.md": body})
	before := read(t, f, ".rota/BACKLOG.md")
	in := CompleteInput{Reason: "done", NoProof: true}
	var refusal *RefusedError
	if err := f.CheckAcceptance("B01", in); !errors.As(err, &refusal) || strings.Contains(refusal.Hint, "plan pass") {
		t.Fatalf("preflight refusal: %v", err)
	}
	in.UnmetReason = "Accepted findings"
	if err := f.CheckAcceptance("B01", in); err != nil {
		t.Fatal(err)
	}
	if read(t, f, ".rota/BACKLOG.md") != before || read(t, f, ".rota/bugs/B01.md") != body {
		t.Fatal("preflight wrote completion data")
	}
}

func TestUmbrellaAcceptancePreflightUsesOwner(t *testing.T) {
	is := typed(1, "task", "Review")
	is.Body = "## Acceptance\n- [ ] AC-1: ready\n"
	u, remotes, _ := newUmbrella(t, `{}`, map[string][]Issue{"web": {is}}, "web")
	var refusal *RefusedError
	if err := u.CheckAcceptance("web:1", CompleteInput{Reason: "done"}); !errors.As(err, &refusal) {
		t.Fatalf("owner acceptance was skipped: %v", err)
	}
	if err := u.CheckAcceptance("web:1", CompleteInput{Reason: "done", UnmetReason: "Accepted findings"}); err != nil {
		t.Fatal(err)
	}
	if remotes["web"].Issues[0].State != "open" || len(remotes["web"].Issues[0].Comments) != 0 {
		t.Fatal("preflight mutated owner issue")
	}
}

func TestCompletionPreflightOrderAndGate(t *testing.T) {
	errAcc := errors.New("acceptance")
	cases := []struct {
		name       string
		in         CompleteInput
		accErr     error
		count      int
		wantProofs int
		wantErr    string
	}{
		{"done without proof refuses", CompleteInput{Reason: "done"}, nil, 0, 1, "no proof recorded"},
		{"done with proof passes", CompleteInput{Reason: "done"}, nil, 1, 1, ""},
		{"no-proof skips the count", CompleteInput{Reason: "done", NoProof: true}, nil, 0, 0, ""},
		{"non-done skips the count", CompleteInput{Reason: "wontfix"}, nil, 0, 0, ""},
		{"acceptance error wins before the count", CompleteInput{Reason: "done"}, errAcc, 0, 0, "acceptance"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			proofs := 0
			rec, err := completionPreflight("42", c.in,
				func() (string, error) { return "RECORD", c.accErr },
				func() (int, []string, error) { proofs++; return c.count, nil, nil })
			if proofs != c.wantProofs {
				t.Fatalf("proof count calls = %d, want %d", proofs, c.wantProofs)
			}
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				return
			}
			if err != nil || rec != "RECORD" {
				t.Fatalf("got (%q, %v), want (RECORD, nil)", rec, err)
			}
		})
	}
}

// An item that is ready under a heading variant is gated under it too.
func TestCompleteRefusesUnmetUnderAcceptedHeading(t *testing.T) {
	in := CompleteInput{Commit: "abc", Reason: "done", NoProof: true}
	for _, head := range []string{"## Acceptance criteria", "### Acceptance"} {
		body := head + "\n- [ ] AC-1: ready\n"
		is := typed(1, "task", "Review")
		is.Body = body
		tr := &fakeTracker{Issues: []Issue{is}}
		b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: tr, CountProof: stubCountProof}
		var refusal *RefusedError
		if _, err := b.Complete("1", in); !errors.As(err, &refusal) || refusal.BlockedBy != "unmet acceptance" || tr.Issues[0].State != "open" {
			t.Errorf("%s: issue close: err=%v state=%s", head, err, tr.Issues[0].State)
		}
		f, _ := proj(t, map[string]string{".rota/BACKLOG.md": base, ".rota/bugs/B01.md": body})
		if err := f.CheckAcceptance("B01", in); !errors.As(err, &refusal) {
			t.Errorf("%s: file close: %v", head, err)
		}
	}
}

// Naming the section by a variant edits the one acceptance section.
func TestSetSectionAcceptanceVariantName(t *testing.T) {
	is := typed(1, "task", "Review")
	is.Body = "## Acceptance\n\n- [ ] AC-1: old\n"
	tr := &fakeTracker{Issues: []Issue{is}}
	b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: tr}
	if _, err := b.SetSection("1", "Acceptance criteria", "- [ ] new"); err != nil {
		t.Fatal(err)
	}
	if got := tr.Issues[0].Body; strings.TrimSpace(got) != "## Acceptance\n\n- [ ] AC-1: new" {
		t.Errorf("body = %q", got)
	}
}

// A name that is the text of another heading edits that section, never the
// criteria the gates read.
func TestSetSectionPrefersTheNamedHeading(t *testing.T) {
	for _, c := range []struct{ body, name, want string }{
		{"## Acceptance\n\n- [ ] kept\n\n## User acceptance\n\nold\n", "User acceptance",
			"## Acceptance\n\n- [ ] kept\n\n## User acceptance\n\n- [ ] new"},
		{"### user  acceptance:\n\nold\n\n## Acceptance\n\n- [ ] AC-1: kept\n", "User acceptance",
			"### user  acceptance:\n\n- [ ] new\n\n## Acceptance\n\n- [ ] AC-1: kept"},
		{"## Acceptance criteria\n\n- [ ] AC-1: kept\n\n## User acceptance\n\nold\n", "User acceptance",
			"## Acceptance criteria\n\n- [ ] AC-1: kept\n\n## User acceptance\n\n- [ ] new"},
		{"## User acceptance\n\nkept\n\n## Acceptance\n\n- [ ] AC-1: old\n", "acceptance",
			"## User acceptance\n\nkept\n\n## Acceptance\n\n- [ ] AC-1: new"},
	} {
		is := typed(1, "task", "Review")
		is.Body = c.body
		tr := &fakeTracker{Issues: []Issue{is}}
		b := &Issues{Cfg: mustDecode(t, `{}`), Tracker: tr}
		if _, err := b.SetSection("1", c.name, "- [ ] new"); err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(tr.Issues[0].Body); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}
