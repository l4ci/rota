package backlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gittest"
)

// proj builds a throwaway project: a git repo with one "refactor:" commit and
// one other, and the given .rota/ files (path relative to the project).
func proj(t *testing.T, files map[string]string) (*File, string) {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "main")
	refactor := gittest.Commit(t, root, "refactor(core)!: tidy", "a.txt", "a")
	gittest.Commit(t, root, "feat: thing", "b.txt", "b")
	for rel, c := range files {
		c = strings.ReplaceAll(c, "{refactor}", refactor)
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &File{Root: root, CountProof: stubCountProof}, refactor
}

func read(t *testing.T, f *File, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.Root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const base = `# TODO

## Bugs
- **[B01] [P1] First.** x Detail: ` + "`.rota/bugs/B01.md`" + ` Related: [F01]
- **[B02] [P2] Second.** y Related: [B01], [F01], [T01]

## Features
- **[F01] [Major] Feat.** z Related: [B01]

## Tasks
- **[T01] Task.** w

## Completed
- ~~**[B08] [P2] Done.** b~~ Done 2026-01-01 [` + "`abc1234`" + `]
`

func rotaFiles(extra map[string]string) map[string]string {
	m := map[string]string{".rota/BACKLOG.md": base, ".rota/counters.json": "{\n  \"bugs\": 2\n}\n"}
	for _, id := range []string{"M01", "M02", "M03"} {
		m[".rota/milestones/"+id+".md"] = mustMsStub(id, "Title "+id, "s", nil, "2026-01-02")
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestAppend(t *testing.T) {
	cases := []struct {
		name, section, line, want string
		err                       error
	}{
		{"stamps Since", "## Tasks", "- **[T02] Two.** x", "- **[T02] Two.** x Since: ", nil},
		{"keeps Since", "Tasks", "- **[T02] Two.** x Since: abc", "- **[T02] Two.** x Since: abc\n", nil},
		{"non-bullet verbatim", "Bugs", "plain text", "plain text\n", nil},
		{"missing section", "## Nope", "- x", "", ErrNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, _ := proj(t, rotaFiles(nil))
			err := f.Append(c.section, c.line)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if c.err == nil && !strings.Contains(read(t, f, ".rota/BACKLOG.md"), c.want) {
				t.Errorf("BACKLOG.md lacks %q:\n%s", c.want, read(t, f, ".rota/BACKLOG.md"))
			}
		})
	}
	t.Run("blank line kept before the next section", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if err := f.Append("Bugs", "- **[B03] [P3] New.** n Since: x"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(read(t, f, ".rota/BACKLOG.md"), "Since: x\n\n## Features") {
			t.Errorf("layout:\n%s", read(t, f, ".rota/BACKLOG.md"))
		}
	})
	t.Run("no backlog", func(t *testing.T) {
		f, _ := proj(t, nil)
		if err := f.Append("Bugs", "- x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAppendGolden(t *testing.T) {
	f, _ := proj(t, rotaFiles(nil))
	head, ok, _ := f.git().ShortHead(context.Background())
	if !ok || head == "" {
		t.Fatal("no HEAD in the fixture repo")
	}
	if err := f.Append("## Bugs", "- **[B09] [P2] New.** d."); err != nil {
		t.Fatal(err)
	}
	if err := f.Append("Tasks", "- **[T09] t.** d. Since: zzz9999"); err != nil {
		t.Fatal(err)
	}
	got := read(t, f, ".rota/BACKLOG.md")
	for _, want := range []string{
		"- **[B09] [P2] New.** d. Since: " + head + "\n",
		"- **[T09] t.** d. Since: zzz9999\n", // an existing Since is kept, not restamped
		// the new bug lands right after the last bug, before the blank line and "## Features"
		"- **[B02] [P2] Second.** y Related: [B01], [F01], [T01]\n- **[B09] [P2] New.** d. Since: " + head + "\n\n## Features",
		"- **[T01] Task.** w\n- **[T09] t.** d. Since: zzz9999\n\n## Completed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("BACKLOG.md lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Since: zzz9999 Since:") || strings.Count(got, "[T09]") != 1 {
		t.Errorf("existing Since restamped:\n%s", got)
	}
	before := read(t, f, ".rota/BACKLOG.md")
	err := f.Append("## Nope", "- **[B10] x**")
	if !errors.Is(err, ErrNotFound) || err.Error() != "section '## Nope' not found" {
		t.Fatalf("err = %v", err)
	}
	if read(t, f, ".rota/BACKLOG.md") != before {
		t.Error("a refused append changed BACKLOG.md")
	}
}

func TestCreate(t *testing.T) {
	t.Run("bullet, counter and detail", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		res, err := f.Create(CreateInput{Kind: "bugs", Title: "  Crash   on save ", Tag: "P1", Desc: " It dies. ",
			Fields: []Field{{"Milestone", "M01"}, {"Related", "[B01]"}, {"Milestone", "M02"}},
			Body:   []byte("# {ID}\nsee {ID}\n"), HasBody: true})
		if err != nil {
			t.Fatal(err)
		}
		if res.ID != "B09" || res.Type != "B" || res.Detail != ".rota/bugs/B09.md" {
			t.Fatalf("res = %+v", res)
		}
		bl := read(t, f, ".rota/BACKLOG.md")
		head := "- **[B09] [P1] Crash on save.** It dies. Detail: `.rota/bugs/B09.md` Milestone: M02 Related: [B01] Since: "
		if !strings.Contains(bl, head) {
			t.Errorf("bullet missing:\n%s", bl)
		}
		if got := read(t, f, ".rota/bugs/B09.md"); got != "# B09\nsee B09\n" {
			t.Errorf("detail = %q", got)
		}
		if !strings.Contains(read(t, f, ".rota/counters.json"), `"bugs": 9`) {
			t.Errorf("counter: %s", read(t, f, ".rota/counters.json"))
		}
	})
	t.Run("punctuation kept", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if _, err := f.Create(CreateInput{Kind: "tasks", Title: "Really?"}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(read(t, f, ".rota/BACKLOG.md"), "- **[T02] Really?**") {
			t.Error(read(t, f, ".rota/BACKLOG.md"))
		}
	})
	bad := []struct {
		name string
		in   CreateInput
	}{
		{"kind", CreateInput{Kind: "epics", Title: "x"}},
		{"blank title", CreateInput{Kind: "bugs", Title: " \t "}},
		{"bug tag", CreateInput{Kind: "bugs", Title: "x", Tag: "Major"}},
		{"task tag", CreateInput{Kind: "tasks", Title: "x", Tag: "P1"}},
		{"field name", CreateInput{Kind: "bugs", Title: "x", Fields: []Field{{"Detail", "x"}}}},
		{"blank field", CreateInput{Kind: "bugs", Title: "x", Fields: []Field{{"Repos", " "}}}},
	}
	for _, c := range bad {
		t.Run("invalid "+c.name, func(t *testing.T) {
			f, _ := proj(t, rotaFiles(nil))
			before := read(t, f, ".rota/BACKLOG.md")
			if _, err := f.Create(c.in); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v", err)
			}
			if read(t, f, ".rota/BACKLOG.md") != before || !strings.Contains(read(t, f, ".rota/counters.json"), `"bugs": 2`) {
				t.Error("input errors must not write")
			}
		})
	}
	t.Run("missing section still burns the ID", func(t *testing.T) {
		f, _ := proj(t, map[string]string{".rota/BACKLOG.md": "# TODO\n\n## Bugs\n", ".rota/counters.json": "{}\n"})
		if _, err := f.Create(CreateInput{Kind: "tasks", Title: "Fix the thing"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(read(t, f, ".rota/counters.json"), `"tasks": 1`) {
			t.Error(read(t, f, ".rota/counters.json"))
		}
	})
	t.Run("missing BACKLOG.md leaves the counter alone", func(t *testing.T) {
		f, _ := proj(t, map[string]string{".rota/counters.json": "{}\n"})
		if _, err := f.Create(CreateInput{Kind: "tasks", Title: "Fix the thing"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
		if read(t, f, ".rota/counters.json") != "{}\n" {
			t.Error("counter written")
		}
	})
}

func TestMilestoneMustExist(t *testing.T) {
	t.Run("create names the id and the list verb", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		before := read(t, f, ".rota/BACKLOG.md")
		_, err := f.Create(CreateInput{Kind: "bugs", Title: "t", Fields: []Field{{"Milestone", "M99"}}})
		if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "M99") || !strings.Contains(err.Error(), "rota milestone list") {
			t.Fatalf("err = %v", err)
		}
		if read(t, f, ".rota/BACKLOG.md") != before {
			t.Error("a rejected create changed BACKLOG.md")
		}
	})
	t.Run("set names the id and the list verb", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		_, err := f.SetField("T01", "milestone", "M99")
		if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "M99") || !strings.Contains(err.Error(), "rota milestone list") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a comma list is checked id by id", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if _, err := f.SetField("T01", "milestone", "M01, M02"); err != nil {
			t.Fatal(err)
		}
		if _, err := f.SetField("T01", "milestone", "M01, M99"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no milestones directory reports unknown milestone", func(t *testing.T) {
		files := rotaFiles(nil)
		for _, id := range []string{"M01", "M02", "M03"} {
			delete(files, ".rota/milestones/"+id+".md")
		}
		f, _ := proj(t, files)
		_, err := f.SetField("T01", "milestone", "M01")
		if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "unknown milestone M01") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("clearing needs no milestone", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if _, err := f.SetField("T01", "milestone", ""); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSetField(t *testing.T) {
	cases := []struct {
		name, id, field, value string
		changed                bool
		want                   string // substring of the new BACKLOG.md
		err                    error
	}{
		{"add", "T01", "milestone", "M03", true, "- **[T01] Task.** w Milestone: M03", nil},
		{"same value", "B01", "related", "[F01]", false, "", nil},
		{"replace", "B02", "related", "[F01]", true, "y Related: [F01]\n", nil},
		{"clear", "B02", "related", "", true, "y\n", nil},
		{"closed", "B08", "milestone", "M01", false, "", ErrClosed},
		{"unknown", "B99", "milestone", "M01", false, "", ErrNotFound},
		{"unsettable", "B01", "since", "x", false, "", ErrInvalid},
		{"detail missing", "T01", "detail", ".rota/tasks/none.md", false, "", ErrNotFound},
		{"detail backticks only", "T01", "detail", "``", false, "", ErrInvalid},
		{"detail ok", "T01", "detail", "`.rota/bugs/B01.md`", true, "w Detail: `.rota/bugs/B01.md`", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, _ := proj(t, rotaFiles(map[string]string{".rota/bugs/B01.md": "d"}))
			changed, err := f.SetField(c.id, c.field, c.value)
			if !errors.Is(err, c.err) {
				t.Fatalf("err = %v, want %v", err, c.err)
			}
			if changed != c.changed {
				t.Errorf("changed = %v", changed)
			}
			if c.want != "" && !strings.Contains(read(t, f, ".rota/BACKLOG.md"), c.want) {
				t.Errorf("want %q in:\n%s", c.want, read(t, f, ".rota/BACKLOG.md"))
			}
			if c.err == nil && !c.changed && read(t, f, ".rota/BACKLOG.md") != base {
				t.Error("a no-op must leave the file alone")
			}
		})
	}
	t.Run("closed item is a refusal with a blocker", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		_, err := f.SetField("B08", "milestone", "M01")
		var r *RefusedError
		if !errors.As(err, &r) || r.BlockedBy != "closed item" {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("archived item is closed", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(map[string]string{".rota/ARCHIVE.md": "- ~~**[B05] x.** y~~ Done 2026-01-01 [`abc`]\n"}))
		if _, err := f.SetField("B05", "milestone", "M01"); !errors.Is(err, ErrClosed) {
			t.Fatalf("err = %v", err)
		}
	})
}

func counters(t *testing.T, f *File) string { return read(t, f, ".rota/counters.json") }

func TestComplete(t *testing.T) {
	t.Run("moves the bullet and bumps the counter", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(map[string]string{".rota/bugs/B01.md": "## Proof\n- ok\n"}))
		changed, err := f.Complete("B01", CompleteInput{Commit: "abc", Date: "2026-10-02", Reason: "done"})
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		bl := read(t, f, ".rota/BACKLOG.md")
		if strings.Contains(bl, "- **[B01]") || !strings.Contains(bl, "~~ Done 2026-10-02 [`abc`]\n") {
			t.Errorf("BACKLOG.md:\n%s", bl)
		}
		if !strings.Contains(counters(t, f), `"bugs": 1`) || !strings.Contains(counters(t, f), `"since_refactor"`) {
			t.Errorf("counters:\n%s", counters(t, f))
		}
	})
	t.Run("refactor commit and tasks do not count", func(t *testing.T) {
		f, refactor := proj(t, rotaFiles(nil))
		if _, err := f.Complete("B01", CompleteInput{Commit: refactor, Date: "d", Reason: "done", NoProof: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := f.Complete("T01", CompleteInput{Commit: "HEAD", Date: "d", Reason: "done", NoProof: true}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(counters(t, f), "since_refactor") {
			t.Errorf("counters:\n%s", counters(t, f))
		}
	})
	t.Run("proof gate", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		_, err := f.Complete("B01", CompleteInput{Commit: "abc", Date: "d", Reason: "done"})
		var r *RefusedError
		if !errors.Is(err, ErrProofMissing) || !errors.As(err, &r) || r.BlockedBy != "proof missing" {
			t.Fatalf("err = %v", err)
		}
		if read(t, f, ".rota/BACKLOG.md") != base {
			t.Error("a refusal must not write")
		}
		if _, err := f.Complete("B01", CompleteInput{Commit: "abc", Date: "d", Reason: "dropped"}); err != nil {
			t.Errorf("dropped needs no proof: %v", err)
		}
	})
	t.Run("a file backend without a proof counter refuses done", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(map[string]string{".rota/bugs/B01.md": "## Proof\n- ok\n"}))
		f.CountProof = nil
		if _, err := f.Complete("B01", CompleteInput{Commit: "abc", Date: "d", Reason: "done"}); err == nil {
			t.Fatal("want an error, not a silent pass")
		}
	})
	t.Run("already completed is a no-op", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		changed, err := f.Complete("B08", CompleteInput{Commit: "abc", Date: "d", Reason: "done"})
		if err != nil || changed || read(t, f, ".rota/BACKLOG.md") != base {
			t.Errorf("changed=%v err=%v", changed, err)
		}
	})
	t.Run("archived is a no-op", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(map[string]string{".rota/ARCHIVE.md": "- ~~**[B05] x.** y~~ Done 2026-01-01 [`abc`]\n"}))
		changed, err := f.Complete("B05", CompleteInput{Commit: "abc", Date: "d", Reason: "done"})
		if err != nil || changed {
			t.Errorf("changed=%v err=%v", changed, err)
		}
	})
	t.Run("unknown", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if _, err := f.Complete("B99", CompleteInput{Reason: "done"}); !errors.Is(err, ErrNotFound) {
			t.Fatalf("err = %v", err)
		}
	})
	// the blocked reason and note on the done line: TestBlockedCompletion.
	t.Run("creates the Completed section", func(t *testing.T) {
		f, _ := proj(t, map[string]string{".rota/BACKLOG.md": "# TODO\n\n## Bugs\n- **[B01] [P1] x.** y\n"})
		if _, err := f.Complete("B01", CompleteInput{Commit: "abc", Date: "d", Reason: "dropped"}); err != nil {
			t.Fatal(err)
		}
		if got := read(t, f, ".rota/BACKLOG.md"); !strings.HasSuffix(got, "## Bugs\n\n## Completed\n\n- ~~**[B01] [P1] x.** y~~ Done d [`abc`] (dropped)\n") {
			t.Errorf("got %q", got)
		}
	})
}

func TestReopen(t *testing.T) {
	t.Run("round trip", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		changed, err := f.Reopen("B08")
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		bl := read(t, f, ".rota/BACKLOG.md")
		if !strings.Contains(bl, "- **[B02] [P2] Second.** y Related: [B01], [F01], [T01]\n- **[B08] [P2] Done.** b\n\n## Features") {
			t.Errorf("BACKLOG.md:\n%s", bl)
		}
		if changed, err := f.Reopen("B08"); err != nil || changed {
			t.Errorf("second reopen: changed=%v err=%v", changed, err)
		}
	})
	t.Run("complete then reopen restores since_refactor", func(t *testing.T) {
		for _, tc := range []struct{ name, commit string }{
			{"resolvable", "HEAD"},
			{"unresolvable", "deadbee"},
			{"refactor", "{refactor}"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f, refactor := proj(t, rotaFiles(map[string]string{
					".rota/bugs/B01.md":   "## Proof\n- ok\n",
					".rota/counters.json": "{\n  \"since_refactor\": {\n    \"features\": 0,\n    \"bugs\": 3\n  }\n}\n",
				}))
				commit := strings.ReplaceAll(tc.commit, "{refactor}", refactor)
				if _, err := f.Complete("B01", CompleteInput{Commit: commit, Date: "2026-10-02", Reason: "done"}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.Reopen("B01"); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(counters(t, f), `"bugs": 3`) {
					t.Errorf("close then reopen must leave since_refactor.bugs at 3:\n%s", counters(t, f))
				}
			})
		}
	})
	t.Run("a task reopen leaves the counter alone", func(t *testing.T) {
		f, _ := proj(t, map[string]string{
			".rota/BACKLOG.md":    "# TODO\n\n## Tasks\n\n## Completed\n- ~~**[T01] x.** y~~ Done 2026-01-01 [`HEAD`]\n",
			".rota/counters.json": "{\n  \"since_refactor\": {\n    \"features\": 0,\n    \"bugs\": 1\n  }\n}\n",
		})
		if _, err := f.Reopen("T01"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(counters(t, f), `"bugs": 1`) {
			t.Errorf("counters:\n%s", counters(t, f))
		}
	})
	t.Run("from the archive", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(map[string]string{".rota/ARCHIVE.md": "# Archive\n- ~~**[F05] [Minor] Old.** o~~ Done 2026-01-01 [`abc`]\n- ~~**[F06] x.** o~~ Done 2026-01-01 [`abc`]\n"}))
		if changed, err := f.Reopen("F05"); err != nil || !changed {
			t.Fatalf("changed=%v err=%v", changed, err)
		}
		if got := read(t, f, ".rota/ARCHIVE.md"); strings.Contains(got, "F05") || !strings.Contains(got, "F06") {
			t.Errorf("archive:\n%s", got)
		}
		if !strings.Contains(read(t, f, ".rota/BACKLOG.md"), "- **[F05] [Minor] Old.** o\n") {
			t.Error(read(t, f, ".rota/BACKLOG.md"))
		}
	})
	t.Run("errors", func(t *testing.T) {
		f, _ := proj(t, rotaFiles(nil))
		if _, err := f.Reopen("B99"); !errors.Is(err, ErrNotFound) {
			t.Errorf("unknown: %v", err)
		}
		g, _ := proj(t, nil)
		if _, err := g.Reopen("B01"); !errors.Is(err, ErrNotFound) {
			t.Errorf("no backlog: %v", err)
		}
		h, _ := proj(t, map[string]string{".rota/BACKLOG.md": "# T\n\n## Completed\n- ~~**[S01] x.** y~~ Done 2026-01-01 [`a`]\n"})
		if _, err := h.Reopen("S01"); !errors.Is(err, ErrInvalid) {
			t.Errorf("S prefix: %v", err)
		}
	})
	t.Run("creates a missing section before Completed", func(t *testing.T) {
		f, _ := proj(t, map[string]string{".rota/BACKLOG.md": "# T\n\n## Bugs\n\n## Completed\n- ~~**[T01] t.** y~~ Done 2026-01-01 [`a`]\n"})
		if _, err := f.Reopen("T01"); err != nil {
			t.Fatal(err)
		}
		if got := read(t, f, ".rota/BACKLOG.md"); got != "# T\n\n## Bugs\n\n## Tasks\n- **[T01] t.** y\n\n## Completed\n" {
			t.Errorf("got %q", got)
		}
	})
}

func TestCommentKindsHasFinding(t *testing.T) {
	if !validCommentKind("finding") {
		t.Errorf("finding is a comment kind: %v", CommentKinds)
	}
}

// Harness: and Model: both end the value before them; a Detail that only
// mentions the words does not change any field.
func TestPickFieldsDelimitValues(t *testing.T) {
	f := ParseFields("- **[B01] T.** x Related: [F01] Model: opus")
	if f.Related != "[F01]" {
		t.Errorf("Model: must end Related, got %q", f.Related)
	}
	f = ParseFields("- **[B01] T.** x Related: [F01] Harness: codex")
	if f.Related != "[F01]" {
		t.Errorf("Harness: must end Related, got %q", f.Related)
	}
	f = ParseFields("- **[B01] T.** x Detail: `notes on Harness and Model handling` Related: [F01]")
	if f.Detail != "`notes on Harness and Model handling`" || f.Related != "[F01]" {
		t.Errorf("words without a colon change nothing: %+v", f)
	}
}

// byHash accepts the done lines that carry hash.
func byHash(hash string) func(id, h string) (bool, error) {
	return func(_, h string) (bool, error) { return h == hash, nil }
}

func TestIsActiveAndCycleIDs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rota")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "## Active\n\n- **[B01]** open\n\n## Completed\n\n- ~~**[B02]** shown~~ Done 2026-01-01 [`abc1234`]\n"
	if err := os.WriteFile(filepath.Join(dir, "BACKLOG.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}
	if !IsActive(root, "B01") || IsActive(root, "B02") || IsActive(root, "B09") || IsActive(t.TempDir(), "B01") {
		t.Error("IsActive misjudged")
	}
	if err := os.WriteFile(filepath.Join(dir, "ARCHIVE.md"), []byte("- ~~**[B03]** old~~ Done 2026-01-01 [`abc1234`]\n- ~~**[B04]** other~~ Done 2026-01-01 [`ffff000`]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := CycleIDs(root, byHash("abc1234")); err != nil || len(got) != 2 || got[0] != "B02" || got[1] != "B03" {
		t.Errorf("CycleIDs %v", got)
	}
}

// A done source that exists but cannot be read is an error, never "no ids":
// ship undo acts on the answer. A missing one still holds none.
func TestCycleIDsUnreadableSource(t *testing.T) {
	for _, name := range []string{"BACKLOG.md", "ARCHIVE.md"} {
		root := t.TempDir()
		dir := filepath.Join(root, ".rota")
		if err := os.MkdirAll(filepath.Join(dir, name), 0o755); err != nil { // a directory fails the read with EISDIR
			t.Fatal(err)
		}
		if _, err := CycleIDs(root, byHash("abc1234")); !errors.Is(err, fsio.ErrUnreadable) {
			t.Errorf("%s: err = %v, want a read error", name, err)
		}
	}
	if got, err := CycleIDs(t.TempDir(), byHash("abc1234")); err != nil || len(got) != 0 {
		t.Errorf("missing files: %v, %v", got, err)
	}
}

// A detail write that fails after the bullet was appended keeps the id: the
// item exists, so a retry must not file a second one.
func TestCreateKeepsIDWhenDetailWriteFails(t *testing.T) {
	f, _ := proj(t, rotaFiles(nil))
	if err := os.WriteFile(filepath.Join(f.Root, ".rota", "bugs"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := f.Create(CreateInput{Kind: "bugs", Title: "Crash on save", Body: []byte("# {ID}\n"), HasBody: true})
	if err == nil {
		t.Fatal("want the detail write to fail")
	}
	if res.ID != "B09" || res.Type != "B" || res.Detail != "" {
		t.Fatalf("res = %+v, want id B09 and no detail", res)
	}
	if !strings.Contains(read(t, f, ".rota/BACKLOG.md"), "[B09]") {
		t.Error("bullet not appended")
	}
}
