package backlog

import (
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/golden"
)

// project is one generated .rota/ tree.
type project struct {
	Root      string   `json:"root"`
	Backlog   string   `json:"backlog"`
	Archive   string   `json:"archive"`
	Detail    string   `json:"detail"` // content for .rota/bugs/B07.md and friends, "" = none
	IDs       []string `json:"ids"`
	NoBacklog bool     `json:"noBacklog"`
}

func (p project) write(t *testing.T) {
	rota := filepath.Join(p.Root, ".rota")
	if err := os.MkdirAll(filepath.Join(rota, "bugs"), 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(name, content string) {
		if err := os.WriteFile(filepath.Join(rota, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !p.NoBacklog {
		put("BACKLOG.md", p.Backlog)
	}
	if p.Archive != "" {
		put("ARCHIVE.md", p.Archive)
	}
	if p.Detail != "" {
		put("bugs/B07.md", p.Detail)
		put("bugs/b07x.md", p.Detail)
	}
}

func genProjects(t *testing.T, n int) []project {
	rng := rand.New(rand.NewSource(11))
	lines := genLines(48, 400)
	ids := []string{"B07", "F12", "T3", "F100", "B7", "B٧", "X1", "B01", "B02", "Z9", "B07 ", "", "b07", "B0"}
	var out []project
	for i := 0; i < n; i++ {
		mk := func(count int) string {
			var b strings.Builder
			b.WriteString("# Backlog\n\n")
			for j := 0; j < count; j++ {
				if rng.Intn(6) == 0 {
					b.WriteString(pick(rng, []string{"## Bugs", "## Features", "## Tasks", "## Completed", ""}))
				} else {
					b.WriteString(lines[rng.Intn(len(lines))])
				}
				b.WriteString("\n")
			}
			s := b.String()
			if i%4 == 0 {
				s = strings.ReplaceAll(s, "\n", "\r\n")
			}
			return s
		}
		p := project{Root: filepath.Join(t.TempDir(), "proj"), Backlog: mk(rng.Intn(25)), IDs: ids}
		if i%3 != 0 {
			p.Archive = mk(rng.Intn(25))
		}
		if i%5 == 0 {
			p.Detail = "# detail\r\nbody\r\n\rlast"
		}
		p.NoBacklog = i%11 == 0
		out = append(out, p)
	}
	return out
}

func TestFileMatchesPython(t *testing.T) {
	projects := genProjects(t, 60)
	for _, p := range projects {
		p.write(t)
	}
	// Roots are fresh temp dirs; the golden records the inputs without them.
	recorded := make([]project, len(projects))
	copy(recorded, projects)
	for i := range recorded {
		recorded[i].Root = ""
	}
	var got []any
	items := 0
	for _, p := range projects {
		f := &File{Root: p.Root}
		r := map[string]any{"corpus": f.Corpus(), "items": []any{}, "detail": []any{}}
		if md, err := f.Markdown(-1); err == nil {
			r["markdown"] = md
		} else if !errors.Is(err, ErrNotFound) {
			t.Fatalf("Markdown: %v", err)
		} else {
			r["markdown"] = nil
		}
		for _, id := range p.IDs {
			it, err := f.Get(id)
			if err != nil {
				if !errors.Is(err, ErrNotFound) {
					t.Fatalf("Get(%q): %v", id, err)
				}
				r["items"] = append(r["items"].([]any), nil)
				continue
			}
			items++
			m := map[string]any{}
			for k, v := range fieldsMap(it.Fields) {
				m[k] = v
			}
			m["reason"], m["note"], m["title"], m["tag"] = it.Reason, it.Note, it.Title, it.Tag
			m["closed"], m["line"] = it.Closed, it.Line
			r["items"] = append(r["items"].([]any), m)
			if it.ID != id || it.Number != 0 || it.URL != "" {
				t.Errorf("Get(%q): ID/Number/URL = %q/%d/%q", id, it.ID, it.Number, it.URL)
			}
		}
		for _, id := range p.IDs {
			text, ok, err := f.Detail(id)
			if err != nil {
				t.Fatal(err)
			}
			if ok {
				r["detail"] = append(r["detail"].([]any), text)
			} else {
				r["detail"] = append(r["detail"].([]any), nil)
			}
		}
		got = append(got, r)
	}
	if items < 100 {
		t.Fatalf("generator found only %d items; the test is too weak", items)
	}
	golden.Check(t, map[string]any{"input": recorded}, got)
	t.Logf("compared %d projects (%d items found) against FileBackend.fields/detail_text/backlog_markdown and load_backlog_corpus", len(projects), items)
}

func TestFileItemShape(t *testing.T) {
	root := t.TempDir()
	p := project{Root: root, Backlog: "## Bugs\n\n- **[B07] [P1] Title. Part two.** body Milestone: M01\n- **[B08] [P2] Open.** x\n\n## Completed\n\n- ~~**[B09] [P3] Gone.** y~~ Done 2026-01-01 [`abc`] (blocked: need X)\n"}
	p.write(t)
	f := &File{Root: root}
	it, err := f.Get("B07")
	if err != nil {
		t.Fatal(err)
	}
	if it.Type != "B" || it.Tag != "P1" || it.Title != "Title. Part two" || it.Closed || it.Fields.Milestone != "M01" {
		t.Fatalf("B07 = %+v", it)
	}
	it, err = f.Get("B09")
	if err != nil || !it.Closed || it.Reason != "blocked" || it.Note != "need X" || it.Tag != "P3" {
		t.Fatalf("B09 = %+v, %v", it, err)
	}
	if _, err := f.Get("B7"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("B7 must not match B07, got %v", err)
	}
	if _, err := (&File{Root: t.TempDir()}).Markdown(0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing BACKLOG.md: %v", err)
	}
}

type counterScenario struct {
	Backlog  string   `json:"backlog"`
	Archive  string   `json:"archive"`
	Counters *string  `json:"counters"` // nil = no file
	Kinds    []string `json:"kinds"`
}

func TestNextIDMatchesPython(t *testing.T) {
	str := func(s string) *string { return &s }
	backlog := "## Bugs\n- **[B07] [P1] a.** x\n- **[B31] b.**\n## Features\n- **[F02] f.**\n"
	scen := []counterScenario{
		{backlog, "", nil, []string{"bugs", "features", "tasks", "milestones", "bugs"}},
		{backlog, "- ~~**[B50] z.**~~ Done 2026-01-01 [`a`]\n", str(`{"bugs": 3}`), []string{"bugs", "bugs", "features"}},
		{backlog, "", str(`{"tasks": 9, "bugs": 40, "features": 1}`), []string{"bugs", "tasks", "milestones", "features"}},
		{backlog, "", str(`{"since_refactor": {"bugs": 2}, "bugs": 5}`), []string{"bugs", "milestones"}},
		{backlog, "", str(`{"bugs": 99}`), []string{"bugs", "bugs"}},
		{backlog, "", str("{\n  \"bugs\": 1,\n  \"x\": [1, 2]\n}\n"), []string{"features", "bugs"}},
		// Unlike Python, an unparseable file is refused and left alone (#4440).
		{backlog, "", str(`not json`), []string{"bugs"}},
		{backlog, "", str(`[1, 2]`), []string{"bugs"}},
		{backlog, "", str(`{"bugs": "7"}`), []string{"bugs"}},
		{backlog, "", str(`{"bugs": null}`), []string{"bugs"}},
		{backlog, "", str(`{"bugs": 2.5}`), []string{"bugs"}},
		{backlog, "", nil, []string{"epics", "bugs"}},
		{"", "", nil, []string{"tasks", "tasks"}},
		{"[B٧٨] x [M12] [M3]", "", nil, []string{"bugs", "milestones"}},
		{"- **[B0001] a.**", "", nil, []string{"bugs"}},
		{"- **[B100] a.**", "", str(`{"bugs": 1}`), []string{"bugs"}},
	}
	var got []any
	ids := 0
	for _, s := range scen {
		root := t.TempDir()
		rota := filepath.Join(root, ".rota")
		os.MkdirAll(rota, 0o755)
		os.WriteFile(filepath.Join(rota, "BACKLOG.md"), []byte(s.Backlog), 0o644)
		if s.Archive != "" {
			os.WriteFile(filepath.Join(rota, "ARCHIVE.md"), []byte(s.Archive), 0o644)
		}
		if s.Counters != nil {
			os.WriteFile(filepath.Join(rota, "counters.json"), []byte(*s.Counters), 0o644)
		}
		f := &File{Root: root}
		var res []any
		for _, k := range s.Kinds {
			id, err := f.NextID(k)
			if err != nil {
				res = append(res, map[string]any{"err": true})
			} else {
				res = append(res, id)
				ids++
			}
		}
		r := map[string]any{"ids": res, "counters": nil}
		if raw, err := os.ReadFile(filepath.Join(rota, "counters.json")); err == nil {
			r["counters"] = string(raw)
		}
		got = append(got, r)
	}
	golden.Check(t, map[string]any{"input": scen}, got)
	t.Logf("compared %d counter scenarios (%d IDs minted), counters.json byte for byte", len(scen), ids)
}

// A fractional counter at or above every ID: Python writes the bumped float
// and then crashes formatting it. rota refuses and leaves the file alone.
func TestNextIDRefusesFractionalCounter(t *testing.T) {
	for _, raw := range []string{`{"bugs": 1e2}`, `{"bugs": 100.5, "x": 1}`} {
		root := t.TempDir()
		rota := filepath.Join(root, ".rota")
		os.MkdirAll(rota, 0o755)
		os.WriteFile(filepath.Join(rota, "BACKLOG.md"), []byte("## Bugs\n- **[B07] a.**\n"), 0o644)
		os.WriteFile(filepath.Join(rota, "counters.json"), []byte(raw), 0o644)
		if id, err := (&File{Root: root}).NextID("bugs"); err == nil {
			t.Fatalf("%s: NextID = %q, want an error", raw, id)
		}
		if got, _ := os.ReadFile(filepath.Join(rota, "counters.json")); string(got) != raw {
			t.Fatalf("%s: counters.json rewritten to %s", raw, got)
		}
	}
}

func ids(items []Item) []string {
	var out []string
	for _, it := range items {
		out = append(out, it.ID)
	}
	return out
}

// Every listed item is what Get returns for its ID, on generated trees.
func TestFileListEqualsGet(t *testing.T) {
	listed := 0
	for i, p := range genProjects(t, 200) {
		p.write(t)
		f := &File{Root: p.Root}
		all, err := f.List(true)
		if p.NoBacklog {
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("project %d: missing BACKLOG.md: %v", i, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		open, err := f.List(false)
		if err != nil {
			t.Fatal(err)
		}
		if len(open) > len(all) || (len(open) > 0 && !sameJSON(open, all[:len(open)])) {
			t.Fatalf("project %d: List(false) is not the prefix of List(true)", i)
		}
		seen := map[string]bool{}
		for j, it := range all {
			want, err := f.Get(it.ID)
			if err != nil {
				t.Fatalf("project %d item %d: Get(%q): %v", i, j, it.ID, err)
			}
			if !reflect.DeepEqual(&all[j], want) {
				t.Fatalf("project %d: List()[%d] = %+v, Get(%q) = %+v", i, j, it, it.ID, *want)
			}
			if seen[it.ID] {
				t.Fatalf("project %d: %q listed twice", i, it.ID)
			}
			seen[it.ID] = true
			listed++
		}
	}
	if listed < 100 {
		t.Fatalf("only %d items listed; the generator is too weak", listed)
	}
}

func TestFileListOrder(t *testing.T) {
	root := t.TempDir()
	p := project{Root: root,
		Backlog: "## Bugs\n\n- **[B02] [P1] Two.** x\n- **[B01] [P2] One.** y\n\n## Features\n\n- **[F05] [Major] Five.** z\n\n## Tasks\n\n- **[T01] Task.** t\n\n" +
			"## Completed\n\n- ~~**[B09] [P3] Nine.** n~~ Done 2026-01-01 [`abc`]\n- ~~**[B02] [P1] Two.** x~~ Done 2026-01-02 [`abd`]\n- ~~**[B08] Eight.**~~ Done 2026-01-03 [`abe`] (dropped: no)\n",
		Archive: "- ~~**[B09] [P3] Nine.** n~~ Done 2026-01-01 [`abc`]\n- ~~**[F01] [Minor] Old.** o~~ Done 2025-01-01 [`old`]\n"}
	p.write(t)
	f := &File{Root: root}
	open, err := f.List(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(open), ","); got != "B01,F05,T01" {
		t.Fatalf("open = %s", got)
	}
	all, _ := f.List(true)
	// B02 has an open bullet and a done line: listed once, as closed. The closed
	// ones follow newest first.
	if got := strings.Join(ids(all), ","); got != "B01,F05,T01,B08,B02,B09,F01" {
		t.Fatalf("all = %s", got)
	}
	if all[3].Reason != "dropped" || all[3].Note != "no" || !all[3].Closed || all[3].ClosedAt != "2026-01-03" {
		t.Fatalf("B08 = %+v", all[3])
	}
}

// #17: completions that share a date list the later line first, and Completed
// is newer than ARCHIVE.md on a tie.
func TestFileListClosedNewestFirst(t *testing.T) {
	root := t.TempDir()
	p := project{Root: root,
		Backlog: "## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n\n" +
			"- ~~**[B01] One.**~~ Done 2026-02-01 [`a`]\n- ~~**[B02] Two.**~~ Done 2026-03-01 [`b`]\n" +
			"- ~~**[B03] Three.**~~ Done 2026-03-01 [`c`]\n- ~~**[B04] Four.**~~ Done 2026-03-01 [`d`]\n",
		Archive: "- ~~**[B05] Five.**~~ Done 2026-03-01 [`e`]\n- ~~**[B06] Six.**~~ Done 2026-04-01 [`f`]\n"}
	p.write(t)
	all, err := (&File{Root: root}).List(true)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ids(all), ","); got != "B06,B04,B03,B02,B05,B01" {
		t.Fatalf("all = %s", got)
	}
}

// A squash merge lands an item's done line on a base that still holds the open
// bullet, and git keeps both without a conflict. The done line decides.
func TestDoneLineClosesAStaleOpenBullet(t *testing.T) {
	const (
		stale = "- **[B03] [P2] Crash.** It exits\n"
		done  = "- ~~**[B03] [P2] Crash.** It exits~~ Done 2026-01-01 [`abc1234`]\n"
		other = "- **[B04] [P2] Slow.** z\n"
	)
	for _, where := range []string{"Completed", "ARCHIVE.md"} {
		setup := func(t *testing.T) *File {
			t.Helper()
			completed, archive := done, "# Archive\n"
			if where == "ARCHIVE.md" {
				completed, archive = "", archive+done
			}
			f, _ := proj(t, map[string]string{
				".rota/BACKLOG.md":  "# TODO\n\n## Bugs\n" + stale + other + "\n## Completed\n" + completed,
				".rota/ARCHIVE.md":  archive,
				".rota/bugs/B03.md": "## Proof\n- ok\n",
			})
			return f
		}
		// one checks what the write left of B03: a single line, done or open.
		one := func(t *testing.T, f *File, want string) {
			t.Helper()
			all := read(t, f, ".rota/BACKLOG.md") + read(t, f, ".rota/ARCHIVE.md")
			if strings.Count(all, "[B03]") != 1 || !strings.Contains(all, want) {
				t.Errorf("want only %q for B03, got:\n%s", want, all)
			}
		}
		t.Run(where, func(t *testing.T) {
			t.Run("reads", func(t *testing.T) {
				f := setup(t)
				rows, err := f.Rows()
				if err != nil || len(rows) != 1 || rows[0].ID != "B04" {
					t.Errorf("Rows = %v, %v, want B04 only", rows, err)
				}
				open, err := f.List(false)
				if err != nil || len(open) != 1 || open[0].ID != "B04" {
					t.Errorf("List(open) = %v, %v, want B04 only", open, err)
				}
				if it, err := f.Get("B03"); err != nil || !it.Closed {
					t.Errorf("Get = %+v, %v, want closed", it, err)
				}
				if IsActive(f.Root, "B03") {
					t.Error("IsActive says a closed item is active")
				}
			})
			t.Run("complete", func(t *testing.T) {
				f := setup(t)
				if changed, err := f.Complete("B03", CompleteInput{Commit: "fff0000", Date: "2026-02-02", Reason: "done"}); err != nil || changed {
					t.Errorf("Complete = %v, %v, want a no-op", changed, err)
				}
				one(t, f, done)
			})
			t.Run("set field", func(t *testing.T) {
				f := setup(t)
				if _, err := f.SetField("B03", "related", "[B04]"); !errors.Is(err, ErrClosed) {
					t.Errorf("SetField on the closed item: %v, want ErrClosed", err)
				}
				if _, err := f.SetField("B04", "related", "[F01]"); err != nil {
					t.Fatal(err)
				}
				one(t, f, done)
			})
			t.Run("reopen", func(t *testing.T) {
				f := setup(t)
				if changed, err := f.Reopen("B03"); err != nil || !changed {
					t.Errorf("Reopen = %v, %v, want a change", changed, err)
				}
				one(t, f, stale)
				if it, err := f.Get("B03"); err != nil || it.Closed {
					t.Errorf("Get after reopen = %+v, %v, want open", it, err)
				}
			})
		})
	}
}

// Two closes of one item left two done lines. Reopen removes both, or the item
// would still read as closed.
func TestReopenRemovesEveryDoneLine(t *testing.T) {
	f, _ := proj(t, map[string]string{
		".rota/BACKLOG.md": "# TODO\n\n## Bugs\n\n## Completed\n- ~~**[B03] Crash.** x~~ Done 2026-01-02 [`b`]\n- ~~**[B03] Crash.** x~~ Done 2026-01-03 [`c`]\n",
		".rota/ARCHIVE.md": "# Archive\n- ~~**[B03] Crash.** x~~ Done 2026-01-01 [`a`]\n",
	})
	if changed, err := f.Reopen("B03"); err != nil || !changed {
		t.Fatalf("Reopen = %v, %v", changed, err)
	}
	if it, err := f.Get("B03"); err != nil || it.Closed {
		t.Errorf("Get = %+v, %v, want open", it, err)
	}
	if rows, err := f.Rows(); err != nil || len(rows) != 1 {
		t.Errorf("Rows = %v, %v, want the reopened item", rows, err)
	}
}

// Two checkouts can give out one ID, so a done line may name another item than
// the open bullet. That bullet is open work: it stays listed and in the file.
func TestDoneLineOfAnotherItemKeepsTheOpenBullet(t *testing.T) {
	const (
		beta  = "- **[B02] [P2] Beta.** open work\n"
		alpha = "- ~~**[B02] [P2] Alpha.** x~~ Done 2026-01-01 [`abc1234`]\n"
	)
	setup := func(t *testing.T) (*File, *[]string) {
		t.Helper()
		f, _ := proj(t, map[string]string{
			".rota/BACKLOG.md":  "# TODO\n\n## Bugs\n" + beta + "\n## Completed\n" + alpha,
			".rota/bugs/B02.md": "## Proof\n- ok\n",
		})
		var warns []string
		f.Warn = func(s string) { warns = append(warns, s) }
		return f, &warns
	}
	t.Run("reads", func(t *testing.T) {
		f, warns := setup(t)
		for range 2 {
			if rows, err := f.Rows(); err != nil || len(rows) != 1 || rows[0].Title != "Beta" {
				t.Errorf("Rows = %v, %v, want Beta", rows, err)
			}
		}
		if it, err := f.Get("B02"); err != nil || it.Closed || it.Title != "Beta" {
			t.Errorf("Get = %+v, %v, want Beta open", it, err)
		}
		if ClosedIDs(read(t, f, ".rota/BACKLOG.md"), "")["B02"] {
			t.Error("ClosedIDs holds B02, which is open")
		}
		if len(*warns) != 1 || !strings.Contains((*warns)[0], "B02") {
			t.Errorf("warnings = %q, want one that names B02", *warns)
		}
	})
	t.Run("another write keeps it", func(t *testing.T) {
		f, _ := setup(t)
		if err := f.Append("Bugs", "- **[B03] [P2] Gamma.** z"); err != nil {
			t.Fatal(err)
		}
		if got := read(t, f, ".rota/BACKLOG.md"); !strings.Contains(got, beta) || !strings.Contains(got, alpha) {
			t.Errorf("the write lost a B02 line:\n%s", got)
		}
	})
	t.Run("complete and reopen touch one item", func(t *testing.T) {
		f, _ := setup(t)
		if changed, err := f.Complete("B02", CompleteInput{Commit: "fff0000", Date: "2026-02-02", Reason: "done"}); err != nil || !changed {
			t.Fatalf("Complete = %v, %v, want Beta closed", changed, err)
		}
		if changed, err := f.Reopen("B02"); err != nil || !changed {
			t.Fatalf("Reopen = %v, %v", changed, err)
		}
		got := read(t, f, ".rota/BACKLOG.md")
		if strings.Count(got, "Alpha") != 1 || strings.Count(got, "Beta") != 1 {
			t.Errorf("want both items kept:\n%s", got)
		}
		if rows, err := f.Rows(); err != nil || len(rows) != 1 {
			t.Errorf("Rows = %v, %v, want the reopened item", rows, err)
		}
	})
}
