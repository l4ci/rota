package worker

import "testing"

func TestBranchName(t *testing.T) {
	for _, c := range []struct{ agent, id, title, want string }{
		{"ben", "59", "C3: rota round start / assign / wind-down with autonomy levels", "ben/59-c3-rota-round-start-assign"},
		{"dana", "B07", "Fix it!", "dana/b07-fix-it"},
		{"ben", "#12", "Add a thing", "ben/12-add-a-thing"},
		{"ben", "0012", "Add a thing", "ben/0012-add-a-thing"},
		{"kit", "1", "", "kit/1"},
		{"kit", "2", "Supercalifragilisticexpialidocious-averyveryverylongwordhere", "kit/2-supercalifragilisticexpialidocious-avery"},
		{"ben", "PROJ-123", "Widen issue identifiers to tracker keys", "ben/PROJ-123-widen-issue-identifiers-to-tracker"},
	} {
		if got := BranchName(c.agent, c.id, c.title); got != c.want {
			t.Errorf("%q: %q want %q", c.title, got, c.want)
		}
	}
}

// The writer and the parser are one grammar: what BranchName writes, the
// readers get the same normalized ID back from, for numeric IDs, tracker keys,
// file IDs and truncated slugs. File IDs are held items, not tracker keys.
func TestBranchNameRoundTrips(t *testing.T) {
	long := "Supercalifragilisticexpialidocious averyveryverylongwordhere and then some more words"
	for _, c := range []struct{ id, title, want, key string }{
		{"12", "Add a thing", "12", "12"},
		{"#12", "Add a thing", "12", "12"},
		{"#12", "", "12", "12"},
		{"1037", long, "1037", "1037"},
		{"PROJ-123", "Widen issue identifiers to tracker keys", "PROJ-123", "PROJ-123"},
		{"PROJ-9", long, "PROJ-9", "PROJ-9"},
		{"ABC_D-7", "Underscore project key", "ABC_D-7", "ABC_D-7"},
		{"b07", "Add a thing", "B07", ""},
		{"B07", "", "B07", ""},
		{"F12", long, "F12", ""},
		{"T123", "Add a thing", "T123", ""},
	} {
		br := BranchName("ben", c.id, c.title)
		if !RoundBranch(br) {
			t.Errorf("%q: not a round branch", br)
		}
		if got := IssueFromBranch(br); got != c.want {
			t.Errorf("%q: IssueFromBranch = %q, want %q", br, got, c.want)
		}
		if got := HeldID("", br, "ben"); got != c.want {
			t.Errorf("%q: HeldID = %q, want %q", br, got, c.want)
		}
		if k, ok := BranchIssue(br); ok != (c.key != "") || string(k) != c.key {
			t.Errorf("%q: BranchIssue = %q, %v, want %q", br, k, ok, c.key)
		}
	}
	// A lower-case slug that merely looks like a key is not an issue.
	for _, br := range []string{"dana/add-12-things", "ben/b07abc", "a/b/b07-fix", "ben/x07-fix", "ben/m01-b07-fix"} {
		if RoundBranch(br) {
			t.Errorf("%q: not an item branch", br)
		}
	}
}

// Every reader of a branch's leading issue (review depth, review scope, the
// follow-up guard, verdict reports) asks BranchIssue, so this table is their
// whole grammar.
func TestBranchIssue(t *testing.T) {
	for branch, want := range map[string]string{
		// numbers
		"kit/12-fix": "12", "rota/2349-move-ship": "2349",
		// tracker keys
		"kit/PROJ-12-fix": "PROJ-12", "ben/ABC_D-7-underscore": "ABC_D-7",
		// no slug
		"kit/12": "12", "kit/PROJ-12": "PROJ-12",
		// no leading issue
		"main": "", "feat/x": "", "park/nia": "", "kit/0-x": "", "kit/12abc": "",
		"kit/PROJ-12abc": "", "kit/proj-12-fix": "", "dana/add-12-things": "",
		"12-fix": "", "a/b/12-fix": "", "release/1.2": "",
	} {
		got, ok := BranchIssue(branch)
		if string(got) != want || ok != (want != "") {
			t.Errorf("BranchIssue(%q) = %q, %v, want %q", branch, got, ok, want)
		}
	}
}

// `rota work start` cuts its default branch with the `rota` agent prefix; the
// round readers must get the issue back from it for numbers and tracker keys.
// File-mode ids (B07, M01-B07) are not issues to BranchIssue, whose grammar is
// numbers and upper-case keys, so they read back as no issue.
func TestBranchNameWorkStartRoundTrips(t *testing.T) {
	for _, c := range []struct{ id, want string }{
		{"12", "12"}, {"2349", "2349"}, {"PROJ-123", "PROJ-123"}, {"ABC_D-7", "ABC_D-7"},
		{"B07", ""}, {"M01-B07", ""},
	} {
		br := BranchName("rota", c.id, "Fix: the (weird) title!!")
		got, ok := BranchIssue(br)
		if string(got) != c.want || ok != (c.want != "") {
			t.Errorf("BranchIssue(%q) = %q, %v, want %q", br, got, ok, c.want)
		}
	}
}
