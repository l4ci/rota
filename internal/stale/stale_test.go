package stale

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/git"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/mapqa"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
)

func date(t *testing.T, s string) time.Time {
	t.Helper()
	d, ok := pystr.ParseDate(s)
	if !ok {
		t.Fatalf("bad date %q", s)
	}
	return d
}

func TestFindReportTodoAgeBoundary(t *testing.T) {
	src := fakeSource{items: []backlog.Item{
		{ID: "old", Fields: backlog.Fields{Captured: "2026-09-02"}},
		{ID: "today", Fields: backlog.Fields{Captured: "2026-10-02"}},
		{ID: "future", Fields: backlog.Fields{Captured: "2026-11-01"}},
	}}
	for _, tc := range []struct {
		days int
		want []string
	}{
		{31, []string{}},
		{30, []string{"old 2026-09-02"}},
		{0, []string{"old 2026-09-02", "today 2026-10-02"}},
		{-30, []string{"old 2026-09-02", "today 2026-10-02", "future 2026-11-01"}},
	} {
		root := t.TempDir()
		got, err := FindReport(git.Repo{Dir: root}, root, "todo", tc.days, date(t, "2026-10-02"), "", src)
		if err != nil || !reflect.DeepEqual(names(got.Entries), tc.want) || got.SkippedUndated != 0 {
			t.Errorf("days %d: report = %+v, err = %v, want %v", tc.days, got, err, tc.want)
		}
	}
}

func TestFindReportTodoSaturatedFutureAge(t *testing.T) {
	src := fakeSource{items: []backlog.Item{
		{ID: "future", Fields: backlog.Fields{Captured: "2999-01-01"}},
	}}
	for _, tc := range []struct {
		days int
		want []string
	}{
		{-106752, []string{"future 2999-01-01"}},
		{-106751, []string{}},
	} {
		got, err := FindReport(git.Repo{}, t.TempDir(), "todo", tc.days, date(t, "2026-10-02"), "", src)
		if err != nil || !reflect.DeepEqual(names(got.Entries), tc.want) {
			t.Errorf("days %d: report = %+v, err = %v, want %v", tc.days, got, err, tc.want)
		}
	}
}

func TestFindReportAcceptsRepo(t *testing.T) {
	root := project(t, map[string]string{
		".rota/map/example.md": "---\nsubsystem: example\n---\nbody\n",
		".rota/KNOWLEDGE.md":   "# K\n\n## Alpha\nx\n",
	})
	const sha = "0123456789012345678901234567890123456789"
	blame := sha + " 1 1 4\nauthor A\ncommitter-time 1577923200\ncommitter-tz +0000\n\t# K\n" +
		sha + " 2 2\n\t\n" + sha + " 3 3\n\t## Alpha\n" + sha + " 4 4\n\tx\n"
	var calls []string
	repo := git.Repo{Dir: root, Runner: func(_ context.Context, dir string, args ...string) (git.Result, error) {
		if dir != root {
			t.Errorf("git runner dir = %q, want %q", dir, root)
		}
		calls = append(calls, strings.Join(args, " "))
		if slices.Contains(args, "blame") {
			return git.Result{Stdout: blame}, nil
		}
		return git.Result{Stdout: "2020-01-02\n"}, nil
	}}
	today := date(t, "2026-11-18")
	mapReport, err := FindReport(repo, root, "map", 90, today, "", nil)
	if err != nil || !reflect.DeepEqual(names(mapReport.Entries), []string{"example 2020-01-02"}) {
		t.Fatalf("map report = %+v, err = %v", mapReport, err)
	}
	knowledgeReport, err := FindReport(repo, root, "knowledge", 90, today, knowledgeIn(root), nil)
	if err != nil || !reflect.DeepEqual(names(knowledgeReport.Entries), []string{"Alpha 2020-01-02"}) {
		t.Fatalf("knowledge report = %+v, err = %v", knowledgeReport, err)
	}
	if len(calls) != 2 || !strings.Contains(calls[0], "log -1") || !strings.Contains(calls[1], "blame --porcelain") {
		t.Errorf("repo runner calls = %v", calls)
	}
}

// knowledgeIn is the umbrella knowledge file of the project at root.
func knowledgeIn(root string) string { return rotatree.File(root, rotatree.KnowledgeFile) }

// project is a git repo with the given .rota files committed.
func project(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	gittest.Init(t, root, "main")
	os.WriteFile(filepath.Join(root, "x"), []byte("x"), 0o644)
	for p, c := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	gittest.Run(t, root, "add", "-A")
	gittest.Run(t, root, "commit", "-q", "-m", "init")
	return root
}

func names(es []Entry) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, e.Name+" "+e.Date)
	}
	return out
}

type fakeSource struct {
	items []backlog.Item
	err   error
}

func (f fakeSource) List(bool) ([]backlog.Item, error) { return f.items, f.err }

// A non-file backend: ids are issue numbers, the root holds no BACKLOG.md.
func TestFindTodoReadsThroughTheSuppliedSource(t *testing.T) {
	item := func(id, captured string) backlog.Item {
		return backlog.Item{ID: id, Fields: backlog.Fields{Captured: captured}}
	}
	src := fakeSource{items: []backlog.Item{
		item("12", "2026-01-01"), item("13", "2026-09-15"), item("14", ""),
		item("15", "not-a-date"), item("16", "20260101"),
	}}
	root := t.TempDir()
	got, err := FindReport(git.Repo{Dir: root}, root, "todo", 90, date(t, "2026-10-02"), "", src)
	if err != nil || got.SkippedUndated != 2 || !reflect.DeepEqual(names(got.Entries), []string{"12 2026-01-01", "16 2026-01-01"}) {
		t.Errorf("todo = %+v %v", got, err)
	}
	if _, err := FindReport(git.Repo{}, t.TempDir(), "todo", 90, date(t, "2026-10-02"), "", fakeSource{err: errors.New("boom")}); err == nil {
		t.Error("source error swallowed")
	}
	if got, err := FindReport(git.Repo{}, t.TempDir(), "todo", 90, date(t, "2026-10-02"), "", fakeSource{err: backlog.ErrNotFound}); got.Entries != nil || err != nil {
		t.Errorf("not found = %v %v", got, err)
	}
}

func TestFindKnowledgeUsesTheFileCommitDate(t *testing.T) {
	root := project(t, map[string]string{".rota/KNOWLEDGE.md": "# K\n\n## Alpha\nx\n\n## Beta, gamma\ny\n\n## Delta  \nz\n"})
	far := date(t, "2999-01-01")
	got, err := FindReport(git.Repo{Dir: root}, root, "knowledge", 90, far, knowledgeIn(root), nil)
	if err != nil || len(got.Entries) != 3 || got.Entries[0].Name != "Alpha" || got.Entries[1].Name != "Beta, gamma" || got.Entries[2].Name != "Delta" {
		t.Fatalf("knowledge = %v %v", names(got.Entries), err)
	}
	if _, ok := pystr.ParseDate(got.Entries[0].Date); !ok {
		t.Errorf("date = %q", got.Entries[0].Date)
	}
	if got, _ := FindReport(git.Repo{Dir: root}, root, "knowledge", 90, time.Now(), knowledgeIn(root), nil); got.Entries != nil {
		t.Errorf("a file committed today is stale: %v", names(got.Entries))
	}
	root = t.TempDir()
	if got, _ := FindReport(git.Repo{Dir: root}, root, "knowledge", 0, far, knowledgeIn(root), nil); got.Entries != nil {
		t.Errorf("missing file: %v", got)
	}
}

func TestFindMap(t *testing.T) {
	fm := func(sub, touched string) string {
		s := "---\nsubsystem: " + sub + "\n"
		if touched != "" {
			s += "touched: " + touched + "\n"
		}
		return s + "---\nbody\n"
	}
	root := project(t, map[string]string{
		".rota/map/auth.md": fm("auth", "2026-01-01"), ".rota/map/cache.md": fm("cache", "2026-09-30"),
		".rota/map/billing.md": fm("billing", ""), ".rota/map/nosub.md": "---\ntitle: x\n---\n", ".rota/map/plain.md": "no frontmatter\n",
		".rota/map/zeta.md": fm("aaa", "2025-12-31"), ".rota/map/bad.md": fm("baddate", "soon"),
	})
	got, err := FindReport(git.Repo{Dir: root}, root, "map", 90, date(t, "2026-10-02"), "", nil)
	if err != nil || got.SkippedUndated != 0 {
		t.Fatalf("map = %+v, err = %v", got, err)
	}
	// Named and sorted by file name; files with no usable touched date are dated by git (today): fresh.
	if !reflect.DeepEqual(names(got.Entries), []string{"auth 2026-01-01", "zeta 2025-12-31"}) {
		t.Errorf("map = %v", names(got.Entries))
	}
	got, _ = FindReport(git.Repo{Dir: root}, root, "map", 90, date(t, "2999-01-01"), "", nil)
	var all []string
	for _, e := range got.Entries {
		all = append(all, e.Name)
	}
	if !reflect.DeepEqual(all, []string{"auth", "bad", "billing", "cache", "nosub", "plain", "zeta"}) {
		t.Errorf("map far future = %v", names(got.Entries))
	}
	root = t.TempDir()
	if got, _ := FindReport(git.Repo{Dir: root}, root, "map", 0, date(t, "2999-01-01"), "", nil); got.Entries != nil {
		t.Errorf("missing dir: %v", got)
	}
}

func TestFindUntrackedMapFileIsNeverStale(t *testing.T) {
	root := project(t, nil)
	os.MkdirAll(filepath.Join(root, ".rota", "map"), 0o755)
	os.WriteFile(filepath.Join(root, ".rota", "map", "a.md"), []byte("---\nsubsystem: a\n---\n"), 0o644)
	if got, _ := FindReport(git.Repo{Dir: root}, root, "map", 0, date(t, "2999-01-01"), "", nil); got.Entries != nil {
		t.Errorf("untracked file listed: %v", names(got.Entries))
	}
}

func TestFindUnknownKind(t *testing.T) {
	root := t.TempDir()
	if _, err := FindReport(git.Repo{Dir: root}, root, "plans", 1, time.Now(), "", nil); !errors.Is(err, ErrKind) || !strings.Contains(err.Error(), "plans") {
		t.Errorf("err = %v", err)
	}
}

// Stats (map views) and FindReport date a map file with an unparseable touched alike.
func TestFindMapAgreesWithMapStatsOnUnparseableTouched(t *testing.T) {
	root := project(t, map[string]string{".rota/map/g.md": "---\nsubsystem: g\ntouched: yesterday\n---\nbody\n"})
	st, err := mapqa.Stats(git.Repo{Dir: root}, root)
	if err != nil {
		t.Fatal(err)
	}
	got, err := FindReport(git.Repo{Dir: root}, root, "map", 0, date(t, "2999-01-01"), "", nil)
	if err != nil || len(st) != 1 || len(got.Entries) != 1 || st[0].Touched == "" || got.Entries[0].Date != st[0].Touched {
		t.Errorf("FindReport = %v (%v), Stats = %+v", got, err, st)
	}
}

// Only a missing knowledge file gives no entries; an unreadable one is an error.
func TestFindKnowledgeReadErrors(t *testing.T) {
	root := project(t, nil)
	got, err := FindReport(git.Repo{Dir: root}, root, "knowledge", 0, date(t, "2999-01-01"), knowledgeIn(root), nil)
	if err != nil || len(got.Entries) != 0 {
		t.Errorf("missing file: %v, %v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".rota", "KNOWLEDGE.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FindReport(git.Repo{Dir: root}, root, "knowledge", 0, date(t, "2999-01-01"), knowledgeIn(root), nil); err == nil {
		t.Error("unreadable KNOWLEDGE.md gave no error")
	}
}

// A blame that fails to run is an error, not "no stale topics"; a knowledge
// file git cannot blame (untracked, non-zero exit) gives no entries.
func TestFindKnowledgeBlameOutcomes(t *testing.T) {
	root := project(t, map[string]string{".rota/KNOWLEDGE.md": "# K\n\n## Alpha\nx\n"})
	far := date(t, "2999-01-01")
	boom := errors.New("boom")
	failing := git.Repo{Dir: root, Runner: func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{}, boom
	}}
	if got, err := FindReport(failing, root, "knowledge", 0, far, knowledgeIn(root), nil); !errors.Is(err, boom) || got.Entries != nil {
		t.Errorf("blame error: report = %+v, err = %v", got, err)
	}

	root = project(t, nil)
	os.MkdirAll(filepath.Join(root, ".rota"), 0o755)
	os.WriteFile(filepath.Join(root, ".rota", "KNOWLEDGE.md"), []byte("# K\n\n## Alpha\nx\n"), 0o644)
	if got, err := FindReport(git.Repo{Dir: root}, root, "knowledge", 0, far, knowledgeIn(root), nil); err != nil || got.Entries != nil {
		t.Errorf("untracked file: report = %+v, err = %v", got, err)
	}
}

// A topic untouched past the window is stale even when a sibling changed
// recently, and a topic edited recently is not stale.
func TestFindKnowledgeDatesEachTopicByItsOwnHistory(t *testing.T) {
	root := t.TempDir()
	gittest.Init(t, root, "main")
	dated := func(day string) gittest.Runner {
		env := append(slices.Clone(gittest.Identity), os.Environ()...)
		env = append(env, "GIT_AUTHOR_DATE="+day+"T12:00:00Z", "GIT_COMMITTER_DATE="+day+"T12:00:00Z",
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		return gittest.Runner{Env: env}
	}
	knowledge := filepath.Join(root, ".rota", "KNOWLEDGE.md")
	os.MkdirAll(filepath.Dir(knowledge), 0o755)
	os.WriteFile(knowledge, []byte("# K\n\n## Alpha\nold\n\n## Beta\nold\n"), 0o644)
	dated("2020-01-02").Run(t, root, "add", "-A")
	dated("2020-01-02").Run(t, root, "commit", "-q", "-m", "old")
	os.WriteFile(knowledge, []byte("# K\n\n## Alpha\nold\n\n## Beta\nnew\n"), 0o644)
	dated("2026-11-10").Run(t, root, "add", "-A")
	dated("2026-11-10").Run(t, root, "commit", "-q", "-m", "touch beta")

	got, err := FindReport(git.Repo{Dir: root}, root, "knowledge", 90, date(t, "2026-11-18"), knowledgeIn(root), nil)
	if want := []string{"Alpha 2020-01-02"}; err != nil || !reflect.DeepEqual(names(got.Entries), want) {
		t.Errorf("knowledge = %v %v, want %v", names(got.Entries), err, want)
	}
}
