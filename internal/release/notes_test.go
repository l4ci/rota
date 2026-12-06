package release

import (
	"strings"
	"testing"
)

func TestCommitNotesBangMarksBreaking(t *testing.T) {
	for _, c := range []struct{ subject, body, bucket, line string }{
		{"feat!: drop v1", "", "New", "- drop v1 (`abc1234`)"},
		{"feature(api)!: drop v1", "", "New", "- drop v1 (api) (`abc1234`)"},
		{"fix(api)!: reshape", "", "Fixed", "- reshape (api) (`abc1234`)"},
		{"perf!: reshape", "", "Performance", "- reshape (`abc1234`)"},
		{"refactor!: reshape", "", "Changed", "- reshape (`abc1234`)"},
		{"chore(x)!: reshape", "", "Changed", "- reshape (x) (`abc1234`)"},
		{"style!: reshape", "", "Changed", "- reshape (`abc1234`)"},
		{"docs!: reshape", "", "Documentation", "- reshape (`abc1234`)"},
		{"build(ci)!: reshape", "", "Other", "- build(ci)!: reshape (`abc1234`)"},
		{"test!: reshape", "", "", "- reshape (`abc1234`)"},
		{"test: drop legacy", "BREAKING CHANGE: --legacy removed", "", "- drop legacy (`abc1234`)"},
		{"chore: drop legacy", "BREAKING CHANGE: --legacy removed", "Changed", "- drop legacy (`abc1234`)"},
		{"feat!: both", "BREAKING CHANGE: both", "New", "- both (`abc1234`)"},
	} {
		got := CommitNotes("abc1234\t" + c.subject + "\t" + c.body + "\x1e").Markdown
		want := "## Breaking\n\n" + c.line + "\n\n"
		if c.bucket != "" {
			want += "## " + c.bucket + "\n\n" + c.line + "\n\n"
		}
		want += "## Stats\n\n1 commits.\n"
		if got != want {
			t.Errorf("%q: got %q, want %q", c.subject, got, want)
		}
	}
}

func TestCommitNotesBangElsewhereIsNotBreaking(t *testing.T) {
	for _, subject := range []string{"feat: shout!: loud", "Merge branch 'x'!: y", "test: quiet"} {
		if got := CommitNotes("abc1234\t" + subject + "\t\x1e").Markdown; strings.Contains(got, "## Breaking") {
			t.Errorf("%q: %q", subject, got)
		}
	}
}
