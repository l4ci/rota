package milestone

import (
	"errors"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/pystr"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func exitOf(err error) int {
	var ae *exitcode.Error
	if errors.As(err, &ae) {
		return ae.Exit
	}
	return 0
}

const testDay = "2026-03-04"

// add mints a delivery milestone through the store seam; deps is a comma list.
func add(root, title, summary, deps, today string) (string, error) {
	day, err := time.Parse("2006-01-02", today)
	if err != nil {
		return "", err
	}
	return FileStore{Root: root, Today: func() time.Time { return day }}.Add(title, summary, pystr.SplitCSV(deps), KindDelivery)
}

// setStat moves a milestone through FileStore.SetStatus, then regenerates the
// overview as the CLI does.
func setStat(root, id, status string) (bool, error) {
	changed, err := FileStore{Root: root}.SetStatus(id, status)
	if err != nil {
		return false, err
	}
	_, err = Index(root)
	return changed, err
}

var created = regexp.MustCompile(`(?m)^created: \d{4}-\d{2}-\d{2}$`)

func read(t *testing.T, p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// project copies testdata/fixture (a seeded MILESTONES.md and CLAUDE.md).
func project(t *testing.T) string {
	root := t.TempDir()
	fix := filepath.Join("testdata", "fixture")
	err := filepath.Walk(fix, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(fix, p)
		if fi.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0o777)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(root, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func snap(t *testing.T, root, stage string) {
	t.Helper()
	for _, f := range []struct{ file, name string }{{"CLAUDE.md", "CLAUDE.md"}, {".rota/MILESTONES.md", "MILESTONES.md"}} {
		if got := read(t, filepath.Join(root, f.file)); got != golden.Read(t, stage+"."+f.name) {
			t.Errorf("%s %s differs from golden:\n%s", stage, f.name, got)
		}
	}
}

// The scenario is the one the goldens were recorded on; every file must stay
// byte-identical to the retired vision helpers apart from intentional
// changes, including the shipped summary. Goldens change only by reviewed edit.
func TestMatchesOldHelpers(t *testing.T) {
	root := project(t)
	if changed, err := Index(root); err != nil || !changed {
		t.Fatalf("index: %v %v", changed, err)
	}
	snap(t, root, "s0")
	for i, a := range []struct{ title, summary, deps, id string }{
		{"First: thing & é", "Summary line.", "", "M01"},
		{"Second", "Needs the first.", "M01", "M02"},
		{"Third", "Needs both.", "M01, M02", "M03"},
	} {
		id, err := add(root, a.title, a.summary, a.deps, testDay)
		if err != nil || id != a.id {
			t.Fatalf("add %d: %q %v", i, id, err)
		}
	}
	Index(root)
	snap(t, root, "s1")
	for _, st := range []struct{ id, to string }{{"M01", "shipped"}, {"M02", "active"}, {"M03", "active"}} {
		if _, err := setStat(root, st.id, st.to); err != nil {
			t.Fatal(err)
		}
	}
	snap(t, root, "s2")
	for _, id := range []string{"M01", "M02", "M03"} {
		if got := created.ReplaceAllString(read(t, filepath.Join(root, ".rota/milestones", id+".md")), "created: DATE"); got != golden.Read(t, id+".md") {
			t.Errorf("%s differs from golden:\n%s", id, got)
		}
	}
	list, err := List(root)
	if err != nil || len(list) != 3 {
		t.Fatalf("list: %v %v", list, err)
	}
	want := []Entry{{"M01", "First: thing & é", "shipped", []string{}, true}, {"M02", "Second", "active", []string{"M01"}, true}, {"M03", "Third", "active", []string{"M01", "M02"}, false}}
	if !reflect.DeepEqual(list, want) {
		t.Errorf("list = %+v", list)
	}
	if ids, _ := Active(root); !reflect.DeepEqual(ids, strings.Fields(golden.Read(t, "active.txt"))) {
		t.Errorf("active = %v", ids)
	}
	setStat(root, "M02", "shipped")
	setStat(root, "M03", "archived")
	snap(t, root, "s3")
}

func TestStatusAndIndexChanged(t *testing.T) {
	root := project(t)
	add(root, "A", "a", "", testDay)
	if changed, err := setStat(root, "M01", "active"); err != nil || !changed {
		t.Fatalf("first status: %v %v", changed, err)
	}
	if changed, err := setStat(root, "M01", "active"); err != nil || changed {
		t.Errorf("repeat status: changed=%v %v", changed, err)
	}
	if changed, _ := Index(root); changed {
		t.Error("index of an up-to-date tree reported changed")
	}
	// Drift in MILESTONES.md heals.
	p := filepath.Join(root, ".rota/MILESTONES.md")
	os.WriteFile(p, []byte(strings.Replace(read(t, p), "**Status:** active", "**Status:** planned", 1)), 0o644)
	if changed, _ := Index(root); !changed {
		t.Error("index did not report healing drift")
	}
	if !strings.Contains(read(t, p), "**Status:** active") {
		t.Error("status line not healed")
	}
}

func TestExits(t *testing.T) {
	root := project(t)
	add(root, "A", "a", "", testDay)
	for _, id := range []string{"m01", "M1", "X01", "../x"} {
		if _, err := Show(root, id); exitOf(err) != 2 {
			t.Errorf("Show(%q) = %v", id, err)
		}
		if _, err := setStat(root, id, "active"); exitOf(err) != 2 {
			t.Errorf("SetStatus(%q) = %v", id, err)
		}
	}
	if _, err := setStat(root, "M01", "done"); exitOf(err) != 2 {
		t.Errorf("bad status: %v", err)
	}
	if _, err := Show(root, "M09"); exitOf(err) != 3 {
		t.Errorf("show missing: %v", err)
	}
	if _, err := setStat(root, "M09", "active"); exitOf(err) != 3 {
		t.Errorf("status missing: %v", err)
	}
	if _, err := Put(root, "M09", "---\nid: M09\n---\n"); exitOf(err) != 3 {
		t.Errorf("put missing: %v", err)
	}
	for _, text := range []string{"no frontmatter", "---\nid: M02\n---\n", "---\ntitle: x\n---\n"} {
		if _, err := Put(root, "M01", text); exitOf(err) != 4 {
			t.Errorf("Put(%q) = %v, want exit 4", text, err)
		}
	}
	if changed, err := Put(root, "M01", "---\r\nid: M01\r\nstatus: planned\r\n---\r\nbody\r\n"); err != nil || !changed {
		t.Fatalf("put crlf: %v %v", changed, err)
	}
	if changed, _ := Put(root, "M01", "---\r\nid: M01\r\nstatus: planned\r\n---\r\nbody\r\n"); changed {
		t.Error("identical put reported changed")
	}
	// Status on a file without a status field is a bug in the file: exit 70.
	os.WriteFile(filepath.Join(root, ".rota/milestones/M01.md"), []byte("---\nid: M01\n---\n"), 0o644)
	if _, err := setStat(root, "M01", "active"); exitOf(err) != 70 {
		t.Errorf("no status field: %v", err)
	}
}

func TestListStringDependsAndDefaults(t *testing.T) {
	root := project(t)
	dir := filepath.Join(root, ".rota/milestones")
	os.MkdirAll(dir, 0o777)
	os.WriteFile(filepath.Join(dir, "M05.md"), []byte("---\ntitle: T\ndepends: M01, M03\n---\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "M06.md"), []byte("# no frontmatter\n"), 0o644)
	list, _ := List(root)
	if len(list) != 1 || list[0].ID != "M05" || list[0].Status != "planned" || !reflect.DeepEqual(list[0].Depends, []string{"M01", "M03"}) || list[0].Ready {
		t.Fatalf("list = %+v", list)
	}
}

func TestAddWithoutOverviewAndConcurrent(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, ".rota"), 0o777)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids := map[string]bool{}
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := add(root, "T", "s", "", testDay)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			ids[id] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(ids) != 6 {
		t.Fatalf("ids = %v", ids)
	}
	if n := strings.Count(read(t, filepath.Join(root, ".rota/MILESTONES.md")), "### M0"); n != 6 {
		t.Errorf("%d overview entries, want 6", n)
	}
}

func TestFileStoreRoundTrip(t *testing.T) {
	root := t.TempDir()
	var st Store = FileStore{Root: root}
	if st.OnTracker() {
		t.Fatal("file store reports OnTracker")
	}
	id, err := st.Add("Title", "Summary.", []string{"M09"}, KindDelivery)
	if err != nil || id != "M01" {
		t.Fatalf("add = %q %v", id, err)
	}
	if changed, err := st.SetStatus(id, "active"); err != nil || !changed {
		t.Fatalf("set status = %v %v", changed, err)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 || !reflect.DeepEqual(ActiveIDs(list), []string{id}) || list[0].Ready {
		t.Fatalf("list = %+v %v", list, err)
	}
	text, err := st.Show(id)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := st.Put(id, text); err != nil || changed {
		t.Fatalf("put same text = %v %v", changed, err)
	}
	if _, err := st.Put(id, "no frontmatter"); exitOf(err) != exitcode.ExitRefused {
		t.Fatalf("put without id: %v", err)
	}
	if _, err := Reindex(root, st); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, filepath.Join(root, ".rota", "MILESTONES.md")), "- M01 — Title") {
		t.Error("Reindex did not list the active milestone")
	}
}

// rota:tree-scan
func TestFileStoreAddRefusesExistingMilestone(t *testing.T) {
	for _, tc := range []struct {
		name, counter string
	}{
		{"missing counter", ""},
		{"missing milestones key", `{"bugs":3}`},
		{"lagging milestones value", `{"milestones":0}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := project(t)
			var st Store = FileStore{Root: root}
			id, err := st.Add("Original", "Keep this milestone.", nil, KindDelivery)
			if err != nil || id != "M01" {
				t.Fatalf("first add = %q %v", id, err)
			}
			detail := filepath.Join(root, ".rota/milestones/M01.md")
			overview := filepath.Join(root, ".rota/MILESTONES.md")
			original := read(t, detail)
			index := read(t, overview)
			counter := filepath.Join(root, ".rota/counters.json")
			if tc.counter == "" {
				err = os.Remove(counter)
			} else {
				err = os.WriteFile(counter, []byte(tc.counter), 0o644)
			}
			if err != nil {
				t.Fatal(err)
			}

			id, err = st.Add("Replacement", "Must not overwrite.", nil, KindDecision)
			if exitOf(err) != exitcode.ExitRefused || !strings.Contains(err.Error(), ".rota/milestones/M01.md already exists") {
				t.Errorf("second add = %q %v, want collision refusal", id, err)
			}
			if got := read(t, detail); got != original {
				t.Error("existing milestone changed")
			}
			if got := read(t, overview); got != index {
				t.Error("overview changed after refused creation")
			}
		})
	}
}

// TestIDGrammarUnicodeDigits pins the one grammar every package consumes:
// digits are \p{Nd}, so Arabic-Indic digits count like ASCII ones.
func TestIDGrammarUnicodeDigits(t *testing.T) {
	cases := []struct {
		in      string
		valid   bool
		leading string
		ids     []string
	}{
		{"M01", true, "M01", []string{"M01"}},
		{"M١٢", true, "M١٢", []string{"M١٢"}},
		{"M1", false, "M1", []string{"M1"}},
		{"M", false, "", nil},
		{"Mx1", false, "", nil},
		{"M01 and M٣", false, "M01", []string{"M01", "M٣"}},
	}
	for _, c := range cases {
		if got := ValidID(c.in); got != c.valid {
			t.Errorf("ValidID(%q) = %v, want %v", c.in, got, c.valid)
		}
		if got := LeadingID(c.in); got != c.leading {
			t.Errorf("LeadingID(%q) = %q, want %q", c.in, got, c.leading)
		}
		if got := IDs(c.in); !reflect.DeepEqual(got, c.ids) {
			t.Errorf("IDs(%q) = %v, want %v", c.in, got, c.ids)
		}
	}
}

// Optional plan sections (Not yet specified, Out of scope) are free-form body
// text: Put validates frontmatter only.
func TestPutAcceptsOptionalPlanSections(t *testing.T) {
	root := t.TempDir()
	if _, err := add(root, "First", "Summary line.", "", testDay); err != nil {
		t.Fatal(err)
	}
	text := "---\nid: M01\nstatus: planned\n---\n\n## Goal\n\ng\n\n## Not yet specified\n\n- sync engine\n\n## Out of scope\n\n- SSO: ruled out, no demand\n"
	if changed, err := Put(root, "M01", text); err != nil || !changed {
		t.Fatalf("put with optional sections: %v %v", changed, err)
	}
	got, err := Show(root, "M01")
	if err != nil || !strings.Contains(got, "## Not yet specified") || !strings.Contains(got, "## Out of scope") {
		t.Errorf("sections not kept: %v\n%s", err, got)
	}
}

const issueIntro = "Project milestones are tracker milestones, each with a tracking issue (`rota milestone show MNN`). `.rota/MILESTONES.md` is the index."

func TestIndexFromIssueModeVisionBlock(t *testing.T) {
	shippedHistory := "# Milestones\n\nvision\n\n## Milestones\n\n### M01 — Old\n\n**Status:** shipped · **Depends:** —\n"
	cases := []struct {
		name     string
		items    []Entry
		overview string
		want     []string
		notWant  []string
	}{
		{"empty tracker", nil, "", []string{issueIntro, "_(no milestones yet — run `/rota-vision` to brainstorm)_"}, []string{"live in `.rota/MILESTONES.md`"}},
		{"planned only", []Entry{{ID: "M02", Title: "P", Status: "planned"}}, "", []string{issueIntro, "_(no active milestones — 1 planned; set one active with `/rota-vision`)_"}, []string{"live in `.rota/MILESTONES.md`"}},
		{"active", []Entry{{ID: "M02", Title: "A", Status: "active"}}, "", []string{"Active milestones live in `.rota/MILESTONES.md` (detail in the tracking issues (`rota milestone show MNN`))."}, []string{issueIntro}},
		{"file-era shipped, empty tracker", nil, shippedHistory, []string{issueIntro, "_(no active milestones — all shipped or archived; run `/rota-vision` to plan more)_"}, []string{"no milestones yet"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := project(t)
			if c.overview != "" {
				if err := os.WriteFile(filepath.Join(root, ".rota/MILESTONES.md"), []byte(c.overview), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := IndexFrom(root, c.items, true); err != nil {
				t.Fatal(err)
			}
			got := read(t, filepath.Join(root, "CLAUDE.md"))
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("block lacks %q:\n%s", w, got)
				}
			}
			for _, w := range c.notWant {
				if strings.Contains(got, w) {
					t.Errorf("block has %q:\n%s", w, got)
				}
			}
		})
	}
}

// TestFileStoreStampsTheInjectedDay: the created date is the store's clock, not
// the wall clock.
func TestFileStoreStampsTheInjectedDay(t *testing.T) {
	root := t.TempDir()
	day := func() time.Time { return time.Date(2031, 7, 9, 23, 59, 0, 0, time.UTC) }
	id, err := FileStore{Root: root, Today: day}.Add("T", "s", nil, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(root, ".rota/milestones", id+".md")); !strings.Contains(got, "\ncreated: 2031-07-09\n") {
		t.Fatalf("created date not stamped from the clock:\n%s", got)
	}
}

func TestFileStoreAddRejectsUnknownKind(t *testing.T) {
	root := t.TempDir()
	if _, err := (FileStore{Root: root}).Add("T", "s", nil, "bogus"); err == nil {
		t.Fatal("unknown kind accepted")
	}
	if entries, _ := os.ReadDir(filepath.Join(root, ".rota", "milestones")); len(entries) != 0 {
		t.Errorf("nothing may be written: %v", entries)
	}
}

func TestMarkReady(t *testing.T) {
	for _, tc := range []struct {
		name    string
		entries []Entry
		want    []bool
	}{
		{"no dependencies", []Entry{{ID: "M01", Status: "planned"}}, []bool{true}},
		{"shipped dependency", []Entry{{ID: "M01", Status: "shipped"}, {ID: "M02", Status: "planned", Depends: []string{"M01"}}}, []bool{true, true}},
		{"active dependency", []Entry{{ID: "M01", Status: "active"}, {ID: "M02", Status: "planned", Depends: []string{"M01"}}}, []bool{true, false}},
		{"archived dependency", []Entry{{ID: "M01", Status: "archived"}, {ID: "M02", Status: "planned", Depends: []string{"M01"}}}, []bool{true, false}},
		{"unknown dependency", []Entry{{ID: "M02", Status: "planned", Depends: []string{"M09"}}}, []bool{false}},
		{"one of two unshipped", []Entry{{ID: "M01", Status: "shipped"}, {ID: "M02", Status: "planned"}, {ID: "M03", Status: "planned", Depends: []string{"M01", "M02"}}}, []bool{true, true, false}},
		{"stale flag is recomputed", []Entry{{ID: "M02", Status: "planned", Depends: []string{"M01"}, Ready: true}}, []bool{false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			MarkReady(tc.entries)
			for i, e := range tc.entries {
				if e.Ready != tc.want[i] {
					t.Errorf("%s: Ready = %v, want %v", e.ID, e.Ready, tc.want[i])
				}
			}
		})
	}
}

// TestShippedSummaryUsesStoreClosedItems: closed items come from the store's
// ClosedItems reader only; a hand-written Items section is never read.
func TestShippedSummaryUsesStoreClosedItems(t *testing.T) {
	root := project(t)
	add(root, "A", "a", "", testDay)
	p := filepath.Join(root, ".rota/milestones/M01.md")
	os.WriteFile(p, []byte(strings.Replace(read(t, p), "## Items", "## Items\n\n- B1: stale (done)\n", 1)), 0o644)
	st := FileStore{Root: root, ClosedItems: func(string) ([]string, error) {
		return []string{"- B2: real (done)"}, nil
	}}
	if _, err := st.SetStatus("M01", "shipped"); err != nil {
		t.Fatal(err)
	}
	got := read(t, p)
	if !strings.Contains(got, "- B2: real (done)") || strings.Contains(got, "### Closed items\n\n- B1") {
		t.Errorf("shipped summary:\n%s", got)
	}
	add(root, "B", "b", "", testDay)
	os.WriteFile(filepath.Join(root, ".rota/milestones/M02.md"), []byte(strings.Replace(read(t, filepath.Join(root, ".rota/milestones/M02.md")), "## Items", "## Items\n\n- B1: stale (done)\n", 1)), 0o644)
	if _, err := (FileStore{Root: root}).SetStatus("M02", "shipped"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(root, ".rota/milestones/M02.md")); strings.Contains(got, "### Closed items\n\n- B1") {
		t.Errorf("nil ClosedItems read the Items section:\n%s", got)
	}
}

func TestStubOnThroughFrontMatterWriter(t *testing.T) {
	got, err := StubOn("M01", "Fog: the #1 risk", "s", []string{"M00"}, "2026-01-01")
	if err != nil {
		t.Fatal(err)
	}
	fm, _, _ := frontmatter.Parse(got)
	if frontmatter.Str(fm, "title") != "Fog: the #1 risk" || !reflect.DeepEqual(fm["depends"], []string{"M00"}) {
		t.Errorf("did not round-trip: %#v", fm)
	}
	if _, err := StubOn("M01", "x\nstatus: shipped", "s", nil, "2026-01-01"); err == nil {
		t.Error("newline title accepted")
	}
	root := t.TempDir()
	if _, err := addFile(root, "x\nstatus: shipped", "s", nil, KindDelivery, "2026-01-01"); err == nil {
		t.Fatal("addFile accepted a newline title")
	}
	if id, err := addFile(root, "ok", "s", nil, KindDelivery, "2026-01-01"); err != nil || id != "M01" {
		t.Errorf("refused title burned an ID: %q %v", id, err)
	}
}

// Update hands fn the text read under the file's lock, which is still held
// while fn runs, and refuses what Put refuses.
// rota:tree-scan
func TestFileStoreUpdate(t *testing.T) {
	root := project(t)
	st := FileStore{Root: root}
	id, err := st.Add("Title", "Summary.", nil, KindDelivery)
	if err != nil {
		t.Fatal(err)
	}
	p := detailPath(root, id)
	changed, err := st.Update(id, func(old string) (string, error) {
		if old != read(t, p) {
			t.Errorf("fn got other text than the file:\n%s", old)
		}
		if lerr := fsio.Locked(p, 0, func() error { return nil }); lerr == nil {
			t.Error("fn runs without the milestone lock")
		}
		return old + "More.\n", nil
	})
	if err != nil || !changed || !strings.HasSuffix(read(t, p), "More.\n") {
		t.Fatalf("update = %v %v", changed, err)
	}
	before := read(t, p)
	if changed, err := st.Update(id, func(old string) (string, error) { return old, nil }); err != nil || changed {
		t.Errorf("unchanged = %v %v", changed, err)
	}
	if _, err := st.Update(id, func(string) (string, error) { return "no frontmatter", nil }); exitOf(err) != exitcode.ExitRefused {
		t.Errorf("text without id: %v", err)
	}
	if got := read(t, p); got != before {
		t.Errorf("a refused update wrote:\n%s", got)
	}
	keep := func(old string) (string, error) { return old, nil }
	if _, err := st.Update("nope", keep); exitOf(err) != exitcode.ExitUsage {
		t.Errorf("bad id: %v", err)
	}
	_, err = st.Update("M99", keep)
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != exitcode.ExitResolution || !strings.Contains(ee.Hint, "rota milestone add") {
		t.Errorf("missing file: %v", err)
	}
}
