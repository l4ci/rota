package backlog

import "testing"

// Each writer's distinct layout is part of the file format.
func TestFileSectionInsertLayouts(t *testing.T) {
	const active = "- **[T01] Task.** text"
	const done = "- ~~**[T01] Task.** text~~ Done 2026-01-01 [`abc`] (dropped)"
	for _, tc := range []struct {
		name, operation, backlog, archive, want string
	}{
		{"append keeps prose and blank tail", "append", "# T\n\n## Tasks\n\nNothing yet.\n\n## Completed\n", "", "# T\n\n## Tasks\n\nNothing yet.\n" + active + " Since: fixed\n\n## Completed\n"},
		{"complete existing section has no blank tail", "complete", "## Tasks\n" + active + "\n\n## Completed\n\nOld entries.\n\n## Notes\nkeep\n", "", "## Tasks\n\n## Completed\n\nOld entries.\n" + done + "\n## Notes\nkeep\n"},
		{"complete creates at EOF", "complete", "## Tasks\n" + active + "\n", "", "## Tasks\n\n## Completed\n\n" + done + "\n"},
		{"reopen replaces prose", "reopen", "## Tasks\n\nNothing yet.\n\n## Completed\n" + done + "\n", "", "## Tasks\n\n" + active + "\n\n## Completed\n"},
		{"reopen keeps existing bullets", "reopen", "## Tasks\n- **[T02] Other.** text\n\n## Completed\n" + done + "\n", "", "## Tasks\n- **[T02] Other.** text\n" + active + "\n\n## Completed\n"},
		{"reopen creates before Completed", "reopen", "# T\n\n## Completed\n" + done + "\n", "", "# T\n\n## Tasks\n" + active + "\n\n## Completed\n"},
		{"reopen creates at EOF without Completed", "reopen", "# T\n", done + "\n", "# T\n\n## Tasks\n" + active + "\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := proj(t, map[string]string{".rota/BACKLOG.md": tc.backlog, ".rota/ARCHIVE.md": tc.archive})
			var err error
			switch tc.operation {
			case "append":
				err = f.Append("Tasks", active+" Since: fixed")
			case "complete":
				_, err = f.Complete("T01", CompleteInput{Commit: "abc", Date: "2026-01-01", Reason: "dropped"})
			case "reopen":
				_, err = f.Reopen("T01")
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := read(t, f, ".rota/BACKLOG.md"); got != tc.want {
				t.Fatalf("BACKLOG.md = %q, want %q", got, tc.want)
			}
		})
	}
}
