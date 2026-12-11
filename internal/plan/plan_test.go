package plan

import (
	"errors"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/rotatree"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// testDay pins the clock the stubs are dated by.
func testDay() time.Time { return time.Date(2031, 4, 5, 9, 0, 0, 0, time.UTC) }

func TestAddStampsInjectedClock(t *testing.T) {
	root := t.TempDir()
	if _, _, err := Add(root, Files(root), AddOpts{Key: "M01-B07", Title: "t"}, testDay); err != nil {
		t.Fatal(err)
	}
	got, _ := Show(Files(root), "M01-B07")
	if !strings.Contains(got, "created: 2031-04-05\n") {
		t.Errorf("not dated by the injected clock:\n%s", got)
	}
}

func exitOf(err error) int {
	var ae *exitcode.Error
	if errors.As(err, &ae) {
		return ae.Exit
	}
	return 0
}

var created = regexp.MustCompile(`(?m)^created: \d{4}-\d{2}-\d{2}$`)

// project is the scenario the goldens were recorded on: repos web, api, web-docs.
func project(t *testing.T) string {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	os.MkdirAll(filepath.Join(root, ".rota", "designs"), 0o777)
	for _, d := range []string{"web", "api", "web-docs"} {
		os.MkdirAll(filepath.Join(root, d), 0o777)
	}
	os.WriteFile(filepath.Join(root, ".rota", "repos.json"),
		[]byte(`{"repos": [{"name": "web", "path": "web"}, {"name": "api", "path": "api"}, {"name": "web-docs", "path": "web-docs"}]}`), 0o644)
	return root
}

// The plan files must stay byte-identical to what the retired plan-add helper
// wrote (testdata/golden, frozen, changed only by reviewed edit), dates masked.
func TestAddMatchesOldHelper(t *testing.T) {
	root := project(t)
	os.WriteFile(filepath.Join(root, ".rota/designs/B07.md"), []byte("---\nid: B07\n---\n"), 0o644)
	steps := []struct {
		o        AddOpts
		key, knd string
	}{
		{AddOpts{Milestone: "M01", Slice: true, Title: "First slice"}, "M01-S01", "slice"},
		{AddOpts{Milestone: "M01", Slice: true, Title: "Second slice"}, "M01-S02", "slice"},
		{AddOpts{Key: "M01-B07", Title: "Item plan"}, "M01-B07", "item"},
		{AddOpts{Key: "M02-S05", Title: "Repos and design", Design: "B07", Repos: "web, api"}, "M02-S05", "slice"},
		{AddOpts{Milestone: "M02", Slice: true, Title: "After S05"}, "M02-S06", "slice"},
	}
	for _, s := range steps {
		key, kind, err := Add(root, Files(root), s.o, testDay)
		if err != nil || key != s.key || kind != s.knd {
			t.Fatalf("Add(%+v) = %q %q %v", s.o, key, kind, err)
		}
		got, _ := Show(Files(root), key)
		if g := created.ReplaceAllString(string(got), "created: DATE"); g != golden.Read(t, key+".md") {
			t.Errorf("%s differs from golden:\n%s", key, g)
		}
	}
}

func TestAddArgumentExits(t *testing.T) {
	root := project(t)
	cases := []struct {
		name string
		o    AddOpts
		exit int
	}{
		{"no title", AddOpts{Key: "M01-B07"}, 2},
		{"bad key", AddOpts{Key: "M1-B07", Title: "t"}, 2},
		{"bad unit", AddOpts{Key: "M01-X07", Title: "t"}, 2},
		{"one-digit unit", AddOpts{Key: "M01-B7", Title: "t"}, 2},
		{"key and slice", AddOpts{Key: "M01-B07", Slice: true, Milestone: "M01", Title: "t"}, 2},
		{"key and milestone", AddOpts{Key: "M01-B07", Milestone: "M01", Title: "t"}, 2},
		{"slice without milestone", AddOpts{Slice: true, Title: "t"}, 2},
		{"nothing", AddOpts{Title: "t"}, 2},
		{"bad milestone", AddOpts{Milestone: "X", Slice: true, Title: "t"}, 2},
		{"bad design id", AddOpts{Key: "M01-B07", Title: "t", Design: "S01"}, 2},
		{"empty repos", AddOpts{Key: "M01-B07", Title: "t", Repos: " , "}, 2},
		{"design missing", AddOpts{Key: "M01-B07", Title: "t", Design: "B99"}, 3},
		{"repos unregistered", AddOpts{Key: "M01-B07", Title: "t", Repos: "web,ghost"}, 3},
	}
	for _, c := range cases {
		if _, _, err := Add(root, Files(root), c.o, testDay); exitOf(err) != c.exit {
			t.Errorf("%s: %v, want exit %d", c.name, err, c.exit)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".rota/plans")); err == nil {
		t.Error("a failed add created .rota/plans")
	}
	Add(root, Files(root), AddOpts{Key: "M01-B07", Title: "t"}, testDay)
	if _, _, err := Add(root, Files(root), AddOpts{Key: "M01-B07", Title: "t"}, testDay); exitOf(err) != 4 {
		t.Errorf("duplicate: %v", err)
	}
}

func TestSliceMintingIgnoresOtherMilestonesAndItems(t *testing.T) {
	root := project(t)
	Add(root, Files(root), AddOpts{Key: "M01-S09", Title: "t"}, testDay)
	Add(root, Files(root), AddOpts{Key: "M02-S30", Title: "t"}, testDay)
	Add(root, Files(root), AddOpts{Key: "M01-B50", Title: "t"}, testDay)
	key, _, _ := Add(root, Files(root), AddOpts{Milestone: "M01", Slice: true, Title: "t"}, testDay)
	if key != "M01-S10" {
		t.Fatalf("key = %s", key)
	}
}

func TestSliceMintingConcurrent(t *testing.T) {
	root := project(t)
	var mu sync.Mutex
	keys := map[string]bool{}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key, _, err := Add(root, Files(root), AddOpts{Milestone: "M01", Slice: true, Title: "t"}, testDay)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			keys[key] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(keys) != 8 {
		t.Fatalf("minted %d distinct keys, want 8: %v", len(keys), keys)
	}
}

func TestAddConcurrentExplicitKey(t *testing.T) {
	root := project(t)
	var ok, refused atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			switch _, _, err := Add(root, Files(root), AddOpts{Key: "M01-B07", Title: "t"}, testDay); {
			case err == nil:
				ok.Add(1)
			case exitOf(err) == 4:
				refused.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || refused.Load() != 7 {
		t.Fatalf("ok=%d refused=%d", ok.Load(), refused.Load())
	}
}

func TestListShowPutRm(t *testing.T) {
	root := project(t)
	Add(root, Files(root), AddOpts{Milestone: "M01", Slice: true, Title: "One"}, testDay)
	Add(root, Files(root), AddOpts{Key: "M02-B07", Title: "Two", Repos: "web,api"}, testDay)
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M01-S99"), []byte("# no frontmatter\n"), 0o644)
	all, _ := List(Files(root), "")
	if len(all) != 2 || all[0].Key != "M01-S01" || all[0].UnitKind != "slice" || !reflect.DeepEqual(all[0].Repos, []string{}) ||
		all[1].Key != "M02-B07" || all[1].UnitKind != "item" || !reflect.DeepEqual(all[1].Repos, []string{"web", "api"}) {
		t.Fatalf("list = %+v", all)
	}
	if one, _ := List(Files(root), "M02"); len(one) != 1 || one[0].Key != "M02-B07" {
		t.Fatalf("filtered = %+v", one)
	}
	for _, k := range []string{"M1-B07", "M01-b07", "M01-X1", "B07"} {
		if _, err := Show(Files(root), k); exitOf(err) != 2 {
			t.Errorf("Show(%q) = %v, want exit 2", k, err)
		}
	}
	if _, err := Show(Files(root), "M09-B01"); exitOf(err) != 3 {
		t.Errorf("show missing: %v", err)
	}
	if changed, err := Put(Files(root), "M01-S01", "x\r\n"); err != nil || !changed {
		t.Fatalf("put: %v %v", changed, err)
	}
	if changed, _ := Put(Files(root), "M01-S01", "x\r\n"); changed {
		t.Error("identical put reported changed")
	}
	if _, err := Put(Files(root), "M09-B01", "x"); exitOf(err) != 3 {
		t.Errorf("put missing: %v", err)
	}
	if err := Rm(Files(root), "M01-S01"); err != nil {
		t.Fatal(err)
	}
	if err := Rm(Files(root), "M01-S01"); exitOf(err) != 3 {
		t.Errorf("second rm: %v", err)
	}
}

func TestValidateDocsMatchesOldHelper(t *testing.T) {
	root := project(t)
	os.MkdirAll(filepath.Join(root, ".rota/plans"), 0o777)
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M03-B01"), []byte(golden.Read(t, "validate-docs.plan.md")), 0o644)
	ms, text, err := ValidateDocs(root, "M03-B01")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.ReplaceAll(text, root, "ROOT"); got != golden.Read(t, "validate-docs.out") {
		t.Errorf("text differs from golden:\n%s", got)
	}
	if len(ms) != 9 || ms[0].TargetRepo != "web" || ms[0].Suggestion == "" || ms[2].Issue != "sub-repo 'ghost' is not registered in .rota/repos.json" {
		t.Errorf("mismatches = %+v", ms)
	}
	// Doc homes present: clean, empty text.
	for _, d := range []string{"web/docs", "api/docs"} {
		os.MkdirAll(filepath.Join(root, d), 0o777)
	}
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M03-B02"), []byte("---\nkey: M03-B02\nrepo: web\n---\n## Tasks\n- Files: docs/x.md, src/y.go\n"), 0o644)
	if ms, text, err := ValidateDocs(root, "M03-B02"); err != nil || len(ms) != 0 || text != "" {
		t.Errorf("clean plan: %v %q %v", ms, text, err)
	}
}

func TestValidateDocsExits(t *testing.T) {
	root := project(t)
	os.MkdirAll(filepath.Join(root, ".rota/plans"), 0o777)
	if _, _, err := ValidateDocs(root, "M01-B01"); exitOf(err) != 3 {
		t.Errorf("missing: %v", err)
	}
	if _, _, err := ValidateDocs(root, "nope"); exitOf(err) != 2 {
		t.Errorf("malformed: %v", err)
	}
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M01-B01"), []byte("no frontmatter\n"), 0o644)
	if _, _, err := ValidateDocs(root, "M01-B01"); exitOf(err) != 70 {
		t.Errorf("no frontmatter: %v", err)
	}
}

func TestValidateDocsCustomSegmentAndCRLF(t *testing.T) {
	root := project(t)
	os.MkdirAll(filepath.Join(root, ".rota/plans"), 0o777)
	os.WriteFile(filepath.Join(root, ".rota/config.json"), []byte(`{"docs": {"path": "/handbook/"}}`), 0o644)
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M01-B01"), []byte("---\r\nkey: M01-B01\r\n---\r\n## Tasks\r\n- Files: handbook/a.md, docs/b.md\r\n"), 0o644)
	ms, _, err := ValidateDocs(root, "M01-B01")
	if err != nil || len(ms) != 1 || ms[0].Path != "handbook/a.md" {
		t.Fatalf("got %+v %v", ms, err)
	}
}

func TestValidateDocsStarMarkers(t *testing.T) {
	root := project(t)
	os.MkdirAll(filepath.Join(root, ".rota/plans"), 0o777)
	os.WriteFile(rotatree.Doc(root, rotatree.PlansDir, "M01-B01"), []byte("---\nkey: M01-B01\n---\n## Tasks\n* **T1** x\n  * Files: docs/a.md\n  * Files:\n    * docs/b.md\n"), 0o644)
	ms, _, err := ValidateDocs(root, "M01-B01")
	if err != nil || len(ms) != 2 {
		t.Fatalf("got %+v %v", ms, err)
	}
}

func TestRenameCheck(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	gittest.Init(t, dir, "main")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("oldname here\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "sub"), 0o777)
	os.WriteFile(filepath.Join(dir, "sub/b.txt"), []byte("oldname too\n"), 0o644)
	gittest.Run(t, dir, "add", "a.txt", "sub/b.txt")
	if got := RenameCheck(dir, "oldname", nil); !reflect.DeepEqual(got, []string{"a.txt", "sub/b.txt"}) {
		t.Errorf("all = %v", got)
	}
	if got := RenameCheck(dir, "oldname", []string{"sub"}); !reflect.DeepEqual(got, []string{"sub/b.txt"}) {
		t.Errorf("scoped = %v", got)
	}
	if got := RenameCheck(dir, "nomatch", nil); got == nil || len(got) != 0 {
		t.Errorf("no match = %#v", got)
	}
	if got := RenameCheck(t.TempDir(), "x", nil); got == nil || len(got) != 0 {
		t.Errorf("non-git = %#v", got)
	}
}

// An explicit slice key and a minted one can name the same file; one lock
// guards both, so exactly one plan is created per key and none is overwritten.
func TestExplicitAndMintedSliceRace(t *testing.T) {
	for round := 0; round < 20; round++ {
		root := project(t)
		Add(root, Files(root), AddOpts{Key: "M01-S01", Title: "seed"}, testDay) // so minting targets S02
		var wg sync.WaitGroup
		var okExplicit, okMint atomic.Int32
		var mintedKey atomic.Value
		wg.Add(2)
		go func() {
			defer wg.Done()
			if _, _, err := Add(root, Files(root), AddOpts{Key: "M01-S02", Title: "explicit"}, testDay); err == nil {
				okExplicit.Add(1)
			} else if exitOf(err) != 4 {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			key, _, err := Add(root, Files(root), AddOpts{Milestone: "M01", Slice: true, Title: "minted"}, testDay)
			if err != nil {
				t.Error(err)
				return
			}
			okMint.Add(1)
			mintedKey.Store(key)
		}()
		wg.Wait()
		// Minting always succeeds; if it took S02 the explicit add must have been refused,
		// otherwise it took S03 and both plans exist.
		files, _ := filepath.Glob(filepath.Join(root, ".rota/plans/M01-S*.md"))
		want := 2 + int(okExplicit.Load())
		if okMint.Load() != 1 || len(files) != want {
			t.Fatalf("round %d: explicit ok=%d mint=%v files=%v", round, okExplicit.Load(), mintedKey.Load(), files)
		}
		if got, _ := Show(Files(root), "M01-S02"); okExplicit.Load() == 1 &&
			!strings.Contains(string(got), "title: explicit") && mintedKey.Load() == "M01-S02" {
			t.Fatalf("round %d: minted plan overwrote the explicit one", round)
		}
	}
}

// fileItems is a file backlog in a temp dir: BACKLOG.md (none when md is "")
// and the files under .rota/ by relative path.
func fileItems(t *testing.T, md string, files map[string]string) *backlog.File {
	t.Helper()
	root := t.TempDir()
	if md != "" {
		files = maps.Clone(files)
		if files == nil {
			files = map[string]string{}
		}
		files["BACKLOG.md"] = md
	}
	for rel, text := range files {
		p := filepath.Join(root, ".rota", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &backlog.File{Root: root}
}

// Uncertain runs on the proof fixture (../proof/testdata/fixture) and must
// agree with the retired uncertain helper: the .rc and .txt goldens are its exit code and stdout.
func TestUncertainMatchesOldHelper(t *testing.T) {
	src := filepath.Join("..", "proof", "testdata", "fixture")
	md, err := os.ReadFile(filepath.Join(src, "BACKLOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, rel := range []string{"features/F13.md", "tasks/T03.md"} {
		b, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			t.Fatal(err)
		}
		files[rel] = string(b)
	}
	// The recorded run did uncertain after its proof adds, so B07 has the detail file they created.
	files["bugs/B07.md"] = "# B07: Parser drops `foo`\n\n> Related TODO entry: `[B07]` in `.rota/BACKLOG.md`\n\n## Proof\n\n- 2026-01-02 · unit  tests · PASS · abc1234 · go test ./... ok\n"
	be := fileItems(t, string(md), files)
	gold := filepath.Join("..", "proof", "testdata", "golden")
	for _, id := range []string{"B07", "B08", "B09", "F12", "F13", "T03"} {
		rc, _ := os.ReadFile(filepath.Join(gold, "uncertain-"+id+".rc"))
		txt, _ := os.ReadFile(filepath.Join(gold, "uncertain-"+id+".txt"))
		typ, reasons, err := uncertain(be, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		wantUncertain := strings.TrimSpace(string(rc)) == "0"
		if (len(reasons) > 0) != wantUncertain || typ != id[:1] {
			t.Errorf("%s: reasons %v, old rc %s", id, reasons, rc)
		}
		if got := strings.Join(reasons, "\n"); strings.TrimRight(string(txt), "\n") != got {
			t.Errorf("%s: reasons %q, old stdout %q", id, got, txt)
		}
	}
	_, _, err = uncertain(be, "B99")
	if exitOf(err) != 3 || !strings.Contains(err.Error(), "item B99 not found in BACKLOG.md") {
		t.Errorf("missing item: %v", err)
	}
	_, _, err = uncertain(fileItems(t, "", nil), "B07")
	if exitOf(err) != 3 || !strings.Contains(err.Error(), ".rota/BACKLOG.md not found") {
		t.Errorf("missing BACKLOG.md: %v", err)
	}
}

// Only a bullet that the file backend takes for an item, open and under an
// open section, is read.
func TestUncertainRefusesWhatIsNoOpenItem(t *testing.T) {
	be := fileItems(t, "## Bugs\n\n- **[B01] [P1] Top.** x\n  - **[B02] [Major] Nested.** unclear? TBD?\n\n"+
		"## Parked\n\n- **[B03] [Major] Elsewhere.** unclear? TBD?\n\n"+
		"## Completed\n\n- ~~**[B04] [Major] Old.**~~ Done 2026-01-01 `abc1234`\n", nil)
	for _, id := range []string{"B02", "B03", "B04"} {
		_, _, err := uncertain(be, id)
		if exitOf(err) != 3 || !strings.Contains(err.Error(), "item "+id+" not found in BACKLOG.md") {
			t.Errorf("%s: %v", id, err)
		}
	}
	if typ, r, err := uncertain(be, "B01"); err != nil || typ != "B" || len(r) != 0 {
		t.Errorf("B01: %q %v %v", typ, r, err)
	}
}

// closedItem is a backend with one closed item, as the issue backend returns it.
type closedItem struct{ backlog.Backend }

func (closedItem) Get(string) (*backlog.Item, error) {
	return &backlog.Item{ID: "12", Type: "F", Tag: "Major", Closed: true}, nil
}

func TestUncertainRefusesClosedItem(t *testing.T) {
	_, _, err := uncertain(closedItem{}, "F12")
	if exitOf(err) != 3 || !strings.Contains(err.Error(), "item 12 is not open") {
		t.Errorf("closed: %v", err)
	}
}

// uncertain is Uncertain over be.
func uncertain(be backlog.Backend, id string) (string, []string, error) {
	_, typ, reasons, err := Uncertain(NewItems(func() (backlog.Backend, error) { return be, nil }), id)
	return typ, reasons, err
}

func asErr(err error, ae **exitcode.Error) bool { return errors.As(err, ae) }

// A plan stub carries a `## Relies on` section so /rota-plan lists the
// KNOWLEDGE and DECISIONS entries the plan depends on and /rota-review can
// check the diff against them.
func TestStubHasReliesOnHeading(t *testing.T) {
	root := project(t)
	for _, o := range []AddOpts{
		{Key: "M01-B07", Title: "Item plan"},
		{Milestone: "M01", Slice: true, Title: "Slice plan"},
	} {
		key, _, err := Add(root, Files(root), o, testDay)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := Show(Files(root), key)
		if n := strings.Count(string(got), "\n## Relies on\n"); n != 1 {
			t.Errorf("%s has %d `## Relies on` headings, want 1:\n%s", key, n, got)
		}
	}
}

func TestAddTitleThroughFrontMatterWriter(t *testing.T) {
	root := t.TempDir()
	if _, _, err := Add(root, Files(root), AddOpts{Key: "M01-B07", Title: "Fix: the #1 thing"}, testDay); err != nil {
		t.Fatal(err)
	}
	got, _ := Show(Files(root), "M01-B07")
	if fm, _, _ := frontmatter.Parse(got); frontmatter.Str(fm, "title") != "Fix: the #1 thing" || frontmatter.Str(fm, "status") != "planned" {
		t.Errorf("title did not round-trip: %#v", fm)
	}
	_, _, err := Add(root, Files(root), AddOpts{Key: "M01-B08", Title: "x\nstatus: done"}, testDay)
	if exitOf(err) != exitcode.ExitUsage {
		t.Fatalf("newline title: %v", err)
	}
	if _, serr := Show(Files(root), "M01-B08"); serr == nil {
		t.Error("a refused title still created the plan")
	}
}
