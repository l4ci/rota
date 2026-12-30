package migrate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

const migBacklog = `# TODO

## Bugs
- **[B01] [P1] First bug.** Something broke. Related: [F01], [B08] Milestone: M01 Since: abc1234
- **[B02] [P2] Second bug.** Other. Repos: web

## Features
- **[F01] [Major] Feature.** Body. Detail: ` + "`.rota/features/F01.md`" + ` Related: [B01]

## Tasks
- **[T01] Task.** Do it.

## Completed
- ~~**[B08] [P2] Done.** x~~ Done 2026-01-01 [` + "`abc`" + `]
`

func migProject(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	put := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(".rota/BACKLOG.md", migBacklog)
	put(".rota/features/F01.md", "# F01\n\nbody text\n\n## Proof\n- ok\n\n## Log\nlog\n")
	put(".rota/designs/T01.md", "design of [B01] and F01\n")
	put(".rota/milestones/M01.md", "---\nid: M01\ntitle: Core\nstatus: active\ndepends: []\n---\n\n# M01 — Core\n\n## Goal\n\nBuild it.\n\nSee B01.\n")
	put(".rota/plans/M01-S01.md", "slice [B01] and T1\n")
	for rel, text := range files {
		put(rel, text)
	}
	return root
}

func newMig(t *testing.T, root string, apply bool, f *trackertest.MS) (Options, *[]string, *[]time.Duration) {
	t.Helper()
	var warns []string
	var sleeps []time.Duration
	return Options{Root: root, Apply: apply, Limit: -1, Cfg: jsonx.NewObject(),
		Tracker: func() (Tracker, error) {
			if f == nil {
				t.Fatal("the tracker was built")
			}
			return f, nil
		},
		Sleep: func(d time.Duration) { sleeps = append(sleeps, d) },
		Warn:  func(s string) { warns = append(warns, s) },
		Today: func() string { return "2026-10-02" }}, &warns, &sleeps
}

func TestMigratePreviewTouchesNothing(t *testing.T) {
	root := migProject(t, nil)
	o, warns, _ := newMig(t, root, false, nil)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, op := range res.Ops {
		got = append(got, op.Action+": "+op.Text)
	}
	want := []string{
		"create-milestone: M01 (active)",
		"set: milestone M01 status active",
		`create-issue: B01 → bug "First bug" [type:bug, p1] milestone M01 (Related not migrated: B08)`,
		`create-issue: B02 → bug "Second bug" [type:bug, p2]`,
		`create-issue: F01 → feature "Feature" [type:feature, size:Major]`,
		`create-issue: T01 → task "Task" [type:task]`,
		"rewrite: Related on B01: F01 → #?",
		"rewrite: body of F01: F01",
		"note: proof on F01",
		"rewrite: Related on F01: B01 → #?",
		"note: design on T01",
		"set: plan body of milestone M01",
		"note: plan:S01 on M01",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ops:\n%q\nwant\n%q", got, want)
	}
	if res.Total != 4 || res.Migrated != 0 || res.Changed {
		t.Errorf("total %d migrated %d changed %v", res.Total, res.Migrated, res.Changed)
	}
	if _, err := os.Stat(filepath.Join(root, ".rota", "issue-map.json")); err == nil {
		t.Error("a preview wrote the map")
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md")); string(b) != migBacklog {
		t.Error("a preview changed BACKLOG.md")
	}
	if len(*warns) != 0 {
		t.Errorf("warnings %q", *warns)
	}
	if !strings.Contains(strings.Join(res.Lines, "\n"), "would-be map:") {
		t.Error("no would-be map")
	}
}

func TestMigrateRefusesUnreadableSources(t *testing.T) {
	for _, rel := range []string{
		"features/F01.md", "features/F01.proof", "designs/T01.md",
		"plans/M01-F01.md", "milestones/M01.md", "plans/M01-S01.md",
		"plans", "milestones", "milestone-plans",
	} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/apply=%v", rel, apply), func(t *testing.T) {
				root := migProject(t, nil)
				source := rel
				if rel == "milestone-plans" {
					// With no items, milestone planning owns the plans listing.
					source = "plans"
					if err := os.WriteFile(filepath.Join(root, ".rota", "BACKLOG.md"), []byte("# TODO\n"), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				path := filepath.Join(root, ".rota", source)
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(rel, ".md") || strings.HasSuffix(rel, ".proof") {
					if err := os.Mkdir(path, 0o755); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path, []byte("not a directory"), 0o644); err != nil {
					t.Fatal(err)
				}
				before := migrationTree(t, root)
				f := &trackertest.MS{Fake: &trackertest.Fake{}}
				o, _, _ := newMig(t, root, apply, f)
				built := false
				o.Tracker = func() (Tracker, error) { built = true; return f, nil }
				res, err := Run(o)
				if !errors.Is(err, fsio.ErrUnreadable) || !strings.Contains(err.Error(), path) {
					t.Errorf("Run = %+v, %v; want unreadable refusal naming %s", res, err, path)
				}
				if built || len(f.Calls) != 0 || len(f.Issues) != 0 || len(f.Native) != 0 {
					t.Errorf("planning failure reached tracker: built=%v, %+v", built, f)
				}
				if after := migrationTree(t, root); !reflect.DeepEqual(before, after) {
					t.Errorf("planning failure changed local state: before=%v after=%v", before, after)
				}
			})
		}
	}
}

func migrationTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			out[path] = "directory"
			return nil
		}
		b, err := os.ReadFile(path)
		out[path] = "file:" + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigrateOptionalArtifacts(t *testing.T) {
	for _, blank := range []bool{false, true} {
		for _, apply := range []bool{false, true} {
			t.Run(fmt.Sprintf("blank=%v/apply=%v", blank, apply), func(t *testing.T) {
				root := migProject(t, nil)
				for _, rel := range []string{"features", "designs", "plans", "milestones"} {
					if err := os.RemoveAll(filepath.Join(root, ".rota", rel)); err != nil {
						t.Fatal(err)
					}
				}
				if blank {
					for _, rel := range []string{"features/F01.md", "features/F01.proof", "designs/T01.md", "plans/M01-F01.md", "milestones/M01.md"} {
						path := filepath.Join(root, ".rota", rel)
						if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, []byte(" \r\n\t"), 0o644); err != nil {
							t.Fatal(err)
						}
					}
				}
				f := &trackertest.MS{Fake: &trackertest.Fake{}}
				o, _, _ := newMig(t, root, apply, f)
				res, err := Run(o)
				if err != nil {
					t.Fatal(err)
				}
				for _, op := range res.Ops {
					if op.Action == "note" || op.Action == "create-milestone" {
						t.Errorf("empty artifacts produced op: %+v", op)
					}
				}
				if res.Total != 4 || (apply && (!res.Done || len(f.Issues) != 4)) {
					t.Errorf("optional artifacts prevented migration: %+v", res)
				}
			})
		}
	}
}

func TestMigrateApplyAndNoop(t *testing.T) {
	root := migProject(t, map[string]string{
		".rota/plans/M00-F01.md":   "first item plan",
		".rota/plans/M02-F01.md":   "later item plan",
		".rota/plans/M01-S٠٢.md":   "Unicode slice plan",
		".rota/plans/M01-Sword.md": "invalid slice plan",
		".rota/plans/Mbad-B01.md":  "invalid milestone plan",
	})
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, warns, _ := newMig(t, root, true, f)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Done || !res.Changed || res.Migrated != 4 {
		t.Errorf("done %v changed %v migrated %d", res.Done, res.Changed, res.Migrated)
	}
	// tracking issue first (#1), then B01..T01 (#2..#5)
	if len(f.Issues) != 5 || f.Issues[0].Title != "M01 — Core" || f.Issues[1].Milestone != "M01 — Core" {
		t.Fatalf("issues %+v", f.Issues)
	}
	if got := f.Issues[1].Body; !strings.Contains(got, "Related: [F4]") || !strings.Contains(got, "Since: abc1234") || !strings.Contains(got, "Related before migration (not migrated): B08") {
		t.Errorf("B01 body %q", got)
	}
	if len(f.Issues[3].Comments) != 2 || !strings.HasPrefix(f.Issues[3].Comments[0].Body, "<!-- rota:proof -->") {
		t.Errorf("F01 comments %+v", f.Issues[3].Comments)
	}
	if got := f.Issues[3].Comments[1].Body; !strings.Contains(got, "first item plan") || strings.Contains(got, "later item plan") {
		t.Errorf("item plan selection: %q", got)
	}
	if len(f.Issues[0].Comments) != 2 || !strings.Contains(f.Issues[0].Comments[1].Body, "Unicode slice plan") {
		t.Errorf("milestone slice plans: %+v", f.Issues[0].Comments)
	}
	if len(f.Issues[1].Comments) != 0 {
		t.Errorf("invalid item plan migrated: %+v", f.Issues[1].Comments)
	}
	if got := f.Issues[4].Comments[0].Body; !strings.Contains(got, "[B2]") && !strings.Contains(got, "F4") {
		t.Errorf("design not rewritten: %q", got)
	}
	if !slices.Contains(f.Issues[0].Labels, "status:active") {
		t.Errorf("milestone labels %v", f.Issues[0].Labels)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md")); !strings.HasPrefix(string(b), "> Frozen: this backlog moved to the issue tracker on 2026-10-02") {
		t.Errorf("not frozen: %q", b)
	}
	if len(*warns) != 0 {
		t.Errorf("warnings %q", *warns)
	}
	// a finished migration makes no tracker call and writes nothing
	calls := len(f.Calls)
	res, err = Run(o)
	if err != nil || res.Changed || len(f.Calls) != calls {
		t.Errorf("rerun: %v changed %v, %d new calls", err, res.Changed, len(f.Calls)-calls)
	}
	for _, op := range res.Ops {
		if op.Action != "skip" {
			t.Errorf("rerun recorded %v", op)
		}
	}
	if len(res.Ops) == 0 || len(res.Lines) != len(res.Ops)+1 {
		t.Errorf("rerun: %d ops, lines %q; want skips plus the Next line", len(res.Ops), res.Lines)
	}
}

// An open bullet beside its own done line is finished work, not an item to move.
func TestMigrateSkipsClosedItems(t *testing.T) {
	root := migProject(t, map[string]string{
		".rota/BACKLOG.md": "# TODO\n\n## Bugs\n- **[B01] [P1] One.** x\n- **[B02] [P1] Two.** x\n- **[B03] [P1] Three.** x\n\n## Completed\n- ~~**[B01] [P1] One.** x~~ Done 2026-01-01 [`abc1234`]\n",
		".rota/ARCHIVE.md": "# Archive\n- ~~**[B02] [P1] Two.** x~~ Done 2026-01-01 [`abc1234`]\n",
	})
	o, _, _ := newMig(t, root, false, nil)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 {
		t.Errorf("Total = %d, want B03 only", res.Total)
	}
}

func TestMigratePace(t *testing.T) {
	root := migProject(t, nil)
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, sleeps := newMig(t, root, true, f)
	setPace(t, 250*time.Millisecond)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	// the pause comes before every write but the first
	writes := 0
	for _, op := range res.Ops {
		if op.Action != "skip" {
			writes++
		}
	}
	if len(*sleeps) != writes-1 || len(*sleeps) == 0 {
		t.Fatalf("%d pauses for %d writes", len(*sleeps), writes)
	}
	for _, d := range *sleeps {
		if d != 250*time.Millisecond {
			t.Fatalf("pause %v", d)
		}
	}
	// no pace, no pause; a preview never pauses
	setPace(t, 0*time.Millisecond)
	root = migProject(t, nil)
	o, _, sleeps = newMig(t, root, true, &trackertest.MS{Fake: &trackertest.Fake{}})
	if _, err := Run(o); err != nil || len(*sleeps) != 0 {
		t.Errorf("pace 0: %v, %d pauses", err, len(*sleeps))
	}
	setPace(t, 250*time.Millisecond)
	o, _, sleeps = newMig(t, migProject(t, nil), false, nil)
	if _, err := Run(o); err != nil || len(*sleeps) != 0 {
		t.Errorf("preview paused %d times", len(*sleeps))
	}
}

func migCfg(t *testing.T, s string) any {
	t.Helper()
	v, err := jsonx.Decode([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestMigrateLimitResumes(t *testing.T) {
	root := migProject(t, nil)
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, root, true, f)
	o.Limit = 2
	res, err := Run(o)
	if err != nil || res.Done || res.Migrated != 2 {
		t.Fatalf("first run: %v done %v migrated %d", err, res.Done, res.Migrated)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md")); string(b) != migBacklog {
		t.Error("froze before every item existed")
	}
	if last := res.Lines[len(res.Lines)-1]; !strings.HasPrefix(last, "2 items remaining;") {
		t.Errorf("last line %q", last)
	}
	for _, c := range f.Calls {
		if c.Method == "add_comment" || c.Method == "edit" && false {
			t.Errorf("notes written before every item existed: %+v", c)
		}
	}
	o.Limit = -1
	res, err = Run(o)
	if err != nil || !res.Done || res.Migrated != 4 {
		t.Fatalf("second run: %v done %v migrated %d", err, res.Done, res.Migrated)
	}
	if len(f.Issues) != 5 {
		t.Errorf("%d issues; a resume must not duplicate", len(f.Issues))
	}
}

func TestMigrateTrackerStopsKeepProgress(t *testing.T) {
	root := migProject(t, nil)
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, root, true, f)
	// the notes fail after every item exists
	f.Fake.Fail = map[string]error{"add_comment": &tracker.Error{Kind: tracker.KindRateLimited, Code: 4, Message: "slow down"}}
	res, err := Run(o)
	var te *tracker.Error
	if !errors.As(err, &te) || te.Kind != tracker.KindRateLimited {
		t.Fatalf("err %v", err)
	}
	if res.Migrated != 4 || res.Done {
		t.Errorf("migrated %d done %v", res.Migrated, res.Done)
	}
	if got := strings.Join(res.Lines, "\n"); !strings.Contains(got, "rate limited: 4 of 4 items migrated") || !strings.Contains(got, "re-run to continue") {
		t.Errorf("lines %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".rota", "BACKLOG.md")); string(b) != migBacklog {
		t.Error("froze after a failure")
	}
	// resume finishes
	f.Fake.Fail = nil
	res, err = Run(o)
	if err != nil || !res.Done {
		t.Fatalf("resume: %v done %v", err, res != nil && res.Done)
	}
	// a plain failure stops with the other message
	root = migProject(t, nil)
	f = &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ = newMig(t, root, true, f)
	f.Fake.Fail = map[string]error{"create": errors.New("not a tracker error")}
	if _, err = Run(o); err == nil || errors.As(err, &te) {
		t.Errorf("non-tracker error: %v", err)
	}
	f.Fake.Fail = map[string]error{"create": &tracker.Error{Kind: tracker.KindFailed, Code: 1, Message: "boom"}}
	res, err = Run(o)
	if !errors.As(err, &te) || !strings.Contains(strings.Join(res.Lines, "\n"), "stopped on a tracker error") {
		t.Errorf("tracker failure: %v %q", err, res.Lines)
	}
}

// A run that stopped between the native milestone and its map entry finishes on
// the re-run with one native milestone and one tracking issue.
func TestMigrateResumesHalfCreatedMilestone(t *testing.T) {
	for name, c := range map[string]struct{ stop, clear func(*trackertest.MS) }{
		"tracking issue not created": {
			func(f *trackertest.MS) {
				f.Fake.Fail = map[string]error{"create": &tracker.Error{Kind: tracker.KindRateLimited, Code: 4, Message: "slow down"}}
			},
			func(f *trackertest.MS) { f.Fake.Fail = nil },
		},
		"tracking issue not read back": {
			func(f *trackertest.MS) { f.Lag = true },
			(*trackertest.MS).Settle,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &trackertest.MS{Fake: &trackertest.Fake{}}
			o, _, _ := newMig(t, migProject(t, nil), true, f)
			c.stop(f)
			if _, err := Run(o); err == nil || len(f.Native) != 1 {
				t.Fatalf("first run: err %v, native %+v; want a stop after the native milestone", err, f.Native)
			}
			c.clear(f)
			res, err := Run(o)
			if err != nil || !res.Done {
				t.Fatalf("re-run: %v", err)
			}
			if len(f.Native) != 1 || len(f.Issues) != 5 { // tracking issue plus 4 items
				t.Errorf("native %+v and %d issues, want one M01 and 5 issues", f.Native, len(f.Issues))
			}
		})
	}
}

func TestMigrateRefusals(t *testing.T) {
	o, _, _ := newMig(t, t.TempDir(), true, nil)
	if _, err := Run(o); !errors.Is(err, ErrNothingToMigrate) {
		t.Errorf("no backlog: %v", err)
	}
	root := migProject(t, map[string]string{".rota/repos.json": `{"repos": [{"name": "web", "path": "web"}]}`})
	o, _, _ = newMig(t, root, true, nil)
	if _, err := Run(o); !errors.Is(err, ErrUmbrellaMigrate) {
		t.Errorf("umbrella: %v", err)
	}
	root = migProject(t, map[string]string{".rota/issue-map.json": "[]"})
	o, _, _ = newMig(t, root, true, nil)
	if _, err := Run(o); !errors.Is(err, ErrBadMap) {
		t.Errorf("array map: %v", err)
	}
}

// A map that does not parse is refused by name and left as it is, for a
// preview and an apply alike.
func TestMigrateRefusesUnparseableMap(t *testing.T) {
	const corrupt = "<<<<<<< HEAD\n{oops"
	for _, apply := range []bool{false, true} {
		root := migProject(t, map[string]string{".rota/issue-map.json": corrupt})
		o, _, _ := newMig(t, root, apply, nil)
		_, err := Run(o)
		if !errors.Is(err, fsio.ErrUnreadable) || !strings.Contains(err.Error(), "issue-map.json") {
			t.Errorf("apply=%v: want ErrUnreadable naming issue-map.json, got %v", apply, err)
		}
		got, _ := os.ReadFile(filepath.Join(root, ".rota/issue-map.json"))
		if string(got) != corrupt {
			t.Errorf("apply=%v: map rewritten: %q", apply, got)
		}
	}
}

func TestMigrateWarnings(t *testing.T) {
	root := migProject(t, map[string]string{".rota/BACKLOG.md": "# TODO\n\n## Bugs\n- **[B01] [P9] Odd tag.** a Milestone: M07\n- **[B02] [P1] Fine.** b Milestone: M09\n"})
	f := &trackertest.MS{Fake: &trackertest.Fake{Milestones: []string{"M09 — Shipped"}}}
	o, warns, _ := newMig(t, root, true, f)
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"B01: tag [P9] is not valid for bugs; dropped",
		"B01: milestone M07 is not on the tracker (shipped/archived milestones are not migrated); Milestone field dropped",
	}
	if !reflect.DeepEqual(*warns, want) {
		t.Errorf("warnings %q", *warns)
	}
	if f.Issues[2].Milestone != "M09 — Shipped" {
		t.Errorf("M09 not attached: %+v", f.Issues)
	}
}

func TestTokenMatches(t *testing.T) {
	cases := map[string][]string{
		"[B01] and F2, T3.":              {"B01", "F2", "T3"},
		"xB01 B01x B011 B01.md /B01 -F2": {"B011"},
		"B1 B1 (T9)":                     {"B1", "B1", "T9"},
		"M01 B":                          nil,
		"éB1 _B1 1B1":                    nil,
		"B١٢ end":                        {"B١٢"},
		"B01.mdx":                        nil,
		"B01.md":                         nil,
		"B01.m":                          {"B01"},
	}
	for in, want := range cases {
		var got []string
		for _, m := range tokenMatches(in) {
			got = append(got, m.id)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestScanImported(t *testing.T) {
	root := t.TempDir()
	put := func(rel, text string) {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(".rota/BACKLOG.md", "# T\n\n## Bugs\n- **[B01] [P1] A.** GH: #5 GL:#6 Repos: web, api Related: [F01]\n- **[B02] [P1] B.** GH:   #7\n\n## Completed\n- ~~**[B03] [P1] C.** GH: #8~~ Done 2026-01-01 [`a`]\n")
	put(".rota/ARCHIVE.md", "## Old\n- ~~**[B01] [P1] A.** GH: #5 Repos: web Related: [F01]~~ Done 2026-01-01 [`a`]\n- ~~**[F05] [Minor] D.** GL: #9~~ Done 2026-01-01 [`a`]\n")
	put(".rota/bugs/B02.md", "GH: #7\nGH: #70\n")
	got := backlog.ScanImported(root, "")
	want := []backlog.Imported{
		{Provider: "github", Repo: "web", Issue: 5, ItemID: "B01", Status: "open"}, {Provider: "github", Repo: "api", Issue: 5, ItemID: "B01", Status: "open"},
		{Provider: "gitlab", Repo: "web", Issue: 6, ItemID: "B01", Status: "open"}, {Provider: "gitlab", Repo: "api", Issue: 6, ItemID: "B01", Status: "open"},
		{Provider: "github", Repo: "", Issue: 7, ItemID: "B02", Status: "open"},
		{Provider: "gitlab", Repo: "", Issue: 9, ItemID: "F05", Status: "archived"},
		{Provider: "github", Repo: "", Issue: 70, ItemID: "B02", Status: "open"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("entries\n%+v\nwant\n%+v", got, want)
	}
	if got := backlog.ScanImported(root, "api"); len(got) != 2 || got[0].Issue != 5 {
		t.Errorf("for-repo: %+v", got)
	}
	if got := backlog.ScanImported(t.TempDir(), ""); len(got) != 0 {
		t.Errorf("empty project: %+v", got)
	}
}

const adoptBacklog = `# TODO

## Bugs
- **[B01] [P1] New bug.** Fresh. Related: [T01]

## Tasks
- **[T01] backlog.Imported task.** From the tracker. GH: #1 Related: [B01] Since: abc1234
`

func TestMigrateAdoptsTrackerImports(t *testing.T) {
	files := map[string]string{".rota/BACKLOG.md": adoptBacklog, ".rota/designs/T01.md": "design of B01\n"}
	// preview: adopt, not create; the would-be map points at the issue
	root := migProject(t, files)
	o, _, _ := newMig(t, root, false, nil)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, op := range res.Ops {
		got = append(got, op.Action+": "+op.Text)
	}
	for _, w := range []string{`adopt: T01 → #1 "backlog.Imported task" [type:task]`, `create-issue: B01 → bug "New bug" [type:bug, p1]`} {
		if !slices.Contains(got, w) {
			t.Errorf("preview ops %q lack %q", got, w)
		}
	}
	if e, _ := res.Map.Get("T01"); e == nil {
		t.Error("no map entry for T01")
	} else if n, _ := e.(*jsonx.Object).Get("number"); fmt.Sprint(n) != "1" {
		t.Errorf("would-be number %v", n)
	}

	// apply: no second issue for T01, labels added, design and Related still run
	root = migProject(t, files)
	f := &trackertest.MS{Fake: &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(1), State: "open", Title: "backlog.Imported task", Body: "orig", URL: "u1"}}}}
	o, _, _ = newMig(t, root, true, f)
	res, err = Run(o)
	if err != nil || !res.Done || res.Migrated != 2 {
		t.Fatalf("apply: %v done %v migrated %d", err, res != nil && res.Done, res.Migrated)
	}
	if len(f.Issues) != 3 { // adopted #1, the milestone tracker M01, the new bug
		t.Fatalf("%d issues: %+v", len(f.Issues), f.Issues)
	}
	adopted := f.Issues[0]
	if !slices.Contains(adopted.Labels, "type:task") || !strings.HasPrefix(adopted.Body, "orig") || adopted.Title != "backlog.Imported task" {
		t.Errorf("adopted issue %+v", adopted)
	}
	if len(adopted.Comments) != 1 || !strings.Contains(adopted.Comments[0].Body, "design") {
		t.Errorf("design note %+v", adopted.Comments)
	}
	if !strings.Contains(adopted.Body, "Related: ") {
		t.Errorf("Related not set on the adopted issue: %q", adopted.Body)
	}
	if e, _ := res.Map.Get("T01"); e == nil {
		t.Fatal("no map entry")
	} else if id, _ := e.(*jsonx.Object).Get("id"); id != "T1" {
		t.Errorf("map id %v", id)
	}
	// a re-run adopts nothing twice
	calls := len(f.Calls)
	if res, err = Run(o); err != nil || res.Changed || len(f.Calls) != calls {
		t.Errorf("rerun: %v changed %v, %d new calls", err, res.Changed, len(f.Calls)-calls)
	}
}

// A slot and a queued PR that still hold file-mode IDs when the migration
// finishes are rewritten to the issue numbers (#27).
func TestMigrateRemapsRegistryIDs(t *testing.T) {
	root := migProject(t, map[string]string{".rota/workers.json": `{"slots":[` +
		`{"name":"ben","task":"B01","claimId":"ben@1","state":"busy"},` +
		`{"name":"dana","task":null,"state":"idle"}],` +
		`"prs":[{"issue":"#F01","pr":"#9"}]}`})
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, root, true, f)
	res, err := Run(o)
	if err != nil || !res.Done {
		t.Fatalf("%v %+v", err, res)
	}
	reg := worker.LoadRegistryTolerant(root)
	if got := reg.Slot("ben").Task(); got != "2" {
		t.Errorf("task %q", got)
	}
	if got := reg.Slot("ben").ClaimID(); got != "ben@1" {
		t.Errorf("claimId %q", got)
	}
	if got := reg.PRs()[0].Issue; got != "4" {
		t.Errorf("queued issue %q", got)
	}
	// rerunning leaves the rewritten IDs alone
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	if got := worker.LoadRegistryTolerant(root).Slot("ben").Task(); got != "2" {
		t.Errorf("rerun task %q", got)
	}
}

// A preview must announce what the apply will do: the same Ops on one fixture.
// The ID a Related rewrite points at is the one thing a preview cannot know
// ("#?" before, the new ID after), so that target is masked on both sides.
func TestMigratePreviewAndApplyPlanTheSameOps(t *testing.T) {
	numRe := regexp.MustCompile(`(→ )(?:#\?|#?[A-Z]?\d+)$`)
	ops := func(apply bool) []string {
		root := migProject(t, nil)
		var f *trackertest.MS
		if apply {
			f = &trackertest.MS{Fake: &trackertest.Fake{}}
		}
		o, _, _ := newMig(t, root, apply, f)
		res, err := Run(o)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, op := range res.Ops {
			got = append(got, op.Action+": "+numRe.ReplaceAllString(op.Text, "${1}N"))
		}
		return got
	}
	preview, applied := ops(false), ops(true)
	if len(preview) == 0 {
		t.Fatal("the fixture planned no ops")
	}
	if !reflect.DeepEqual(preview, applied) {
		t.Errorf("preview ops:\n%q\napply ops:\n%q", preview, applied)
	}
}

// Every worktree shares the main checkout's proof sidecar, so a migration run
// in a linked worktree reads it there.
func TestMigrateReadsSharedProofFromALinkedWorktree(t *testing.T) {
	root := migProject(t, nil)
	gittest.Run(t, root, "init", "-q", "-b", "main")
	gittest.Run(t, root, "add", ".")
	gittest.Run(t, root, "commit", "-q", "-m", "i")
	wt := filepath.Join(t.TempDir(), "wt")
	gittest.Run(t, root, "worktree", "add", "-q", "-b", "w", wt)
	if err := os.WriteFile(backlog.ProofPath(root, "F01"), []byte("# F01\n\n## Proof\n\n- sidecar row\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, wt, true, f)
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	if c := f.Issues[3].Comments; len(c) != 1 || !strings.Contains(c[0].Body, "sidecar row") {
		t.Fatalf("proof notes = %+v, want the shared sidecar's row", c)
	}
}

// Proof sidecars win over legacy inline rows; without one, inline proof
// migrates as a note and leaves the detail body.
func TestMigrateProofSources(t *testing.T) {
	for _, sidecar := range []bool{false, true} {
		t.Run(fmt.Sprintf("sidecar=%v", sidecar), func(t *testing.T) {
			files := map[string]string{}
			want := "- ok"
			if sidecar {
				files[".rota/features/F01.proof"] = "# F01\r\n\r\n## Proof\r\n\r\n- sidecar row\r"
				want = "sidecar row"
			}
			root := migProject(t, files)
			f := &trackertest.MS{Fake: &trackertest.Fake{}}
			o, _, _ := newMig(t, root, true, f)
			if _, err := Run(o); err != nil {
				t.Fatal(err)
			}
			feature := f.Issues[3]
			if len(feature.Comments) != 1 || !strings.Contains(feature.Comments[0].Body, want) {
				t.Fatalf("proof notes = %+v, want %q", feature.Comments, want)
			}
			proof := feature.Comments[0].Body
			if strings.Contains(proof, "\r") || (sidecar && strings.Contains(proof, "- ok")) {
				t.Errorf("unexpected proof text: %q", proof)
			}
			if strings.Contains(feature.Body, "## Proof") || !strings.Contains(feature.Body, "body text") {
				t.Errorf("detail body = %q", feature.Body)
			}
		})
	}
}

// setPace sets the bulk pace for the test and restores it after.
func setPace(t *testing.T, d time.Duration) {
	t.Helper()
	old := BulkPace
	BulkPace = d
	t.Cleanup(func() { BulkPace = old })
}

// An interrupted migration resumes without redoing a step the map records:
// the interrupted run plus its resume write exactly what one clean run does.
func TestMigrateResumeSkipsCompletedSteps(t *testing.T) {
	count := func(f *trackertest.MS) map[string]int {
		n := map[string]int{}
		for _, c := range f.Calls {
			n[c.Method]++
		}
		return n
	}
	clean := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, migProject(t, nil), true, clean)
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	want := count(clean)

	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ = newMig(t, migProject(t, nil), true, f)
	// the tracker starts refusing notes once one has landed, so the
	// interrupted run holds finished and unfinished steps alike
	setPace(t, time.Millisecond)
	o.Sleep = func(time.Duration) {
		if count(f)["add_comment"] > 0 {
			f.Fake.Fail = map[string]error{"add_comment": &tracker.Error{Kind: tracker.KindRateLimited, Code: 4, Message: "slow down"}}
		}
	}
	if _, err := Run(o); err == nil {
		t.Fatal("the interrupted run succeeded")
	}
	if count(f)["add_comment"] < 2 {
		t.Fatal("the interrupted run did not get past its first note")
	}
	f.Fake.Fail = nil
	o.Sleep = func(time.Duration) {}
	if res, err := Run(o); err != nil || !res.Done {
		t.Fatalf("resume: %v", err)
	}
	got := count(f)
	// the interrupted run's one refused note read the thread and failed to write
	got["add_comment"]--
	got["comments"]--
	for _, m := range []string{"create", "add_labels", "remove_labels", "edit", "add_comment", "comments"} {
		if got[m] != want[m] {
			t.Errorf("%s ran %d times across the interrupted run and its resume, a clean run runs it %d", m, got[m], want[m])
		}
	}
}

// Every op renders one report line, in order, and the lines between are the
// non-op ones; the ops are not re-parsed from the text.
func TestMigrateLinesRenderFromOps(t *testing.T) {
	root := migProject(t, nil)
	o, _, _ := newMig(t, root, false, nil)
	res, err := Run(o)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, op := range res.Ops {
		want = append(want, strings.ReplaceAll(op.Action, "-", " ")+" "+op.Text)
	}
	var got []string
	for _, l := range res.Lines {
		if len(got) < len(want) && l == want[len(got)] {
			got = append(got, l)
		}
	}
	if !slices.Equal(got, want) || len(want) == 0 {
		t.Errorf("ops %q are not rendered in order in lines %q", want, res.Lines)
	}
}

// A failing read after a successful create must not lose the new key: the re-run
// skips the item instead of filing it again.
func TestMigrateRecordsKeyBeforeFurtherRead(t *testing.T) {
	root := migProject(t, nil)
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, root, true, f)
	f.Fake.Fail = map[string]error{"get": errors.New("read boom")}
	if _, err := Run(o); err == nil {
		t.Fatal("want the read failure")
	}
	f.Fake.Fail = nil
	res, err := Run(o)
	if err != nil || !res.Done {
		t.Fatalf("re-run: %v", err)
	}
	if got := len(f.Fake.Issues); got != 5 { // tracking issue plus 4 items
		t.Fatalf("%d issues after the re-run, want 5 (no duplicate)", got)
	}
}

const dependsBacklog = `# TODO

## Bugs
- **[B1] [P1] First.** One.
- **[B2] [P1] Second.** Two, after B1.
- **[B3] [P1] Third.** Three. Related: [B8]

## Completed
- ~~**[B8] [P2] Done.** x~~ Done 2026-01-01 [` + "`abc`" + `]
`

// The IDs have one digit, so old and new ones overlap. The issue IDs restart at the tracker's numbers, so a file-mode ID left in a
// body names another issue. `## Depends on` takes #N: readiness reads no
// one-digit "B3" there.
func TestMigrateRewritesItemBodies(t *testing.T) {
	files := map[string]string{
		".rota/BACKLOG.md": dependsBacklog,
		".rota/bugs/B3.md": "# B3\n\nUnlike B2, not B99. Item {ID}.\n\n## Acceptance\n\n- [ ] works\n\n" +
			"## Depends on\n\n- B2\n- B8\n- [B8], [B1] (see .rota/bugs/B1.md)\n",
	}
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, migProject(t, files), true, f)
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	// M01 is #1, so B1, B2 and B3 are #2, #3 and #4
	got := f.Issues[3].Body
	sec, _ := itembody.Section(got, itembody.DependsHeadRe)
	if want := "- #3\n- [#2] (see .rota/bugs/#2.md)"; !strings.HasPrefix(strings.TrimSpace(sec), want) {
		t.Errorf("Depends on = %q, want %q", sec, want)
	}
	if strings.Contains(sec, "B") {
		t.Errorf("an old ID is still in Depends on: %q", sec)
	}
	for _, w := range []string{"# B4\n", "Unlike B3, not B99. Item B4.", "Related before migration (not migrated): B8",
		"Depends on before migration (not migrated): B8", "AC-1"} {
		if !strings.Contains(got, w) {
			t.Errorf("body lacks %q: %q", w, got)
		}
	}
	if got := f.Issues[2].Body; !strings.Contains(got, "Two, after B2.") {
		t.Errorf("description not rewritten: %q", got)
	}

	// A map with no body step, as a release before the step left it: after the
	// freeze the issue is the source, so an edit made there stays.
	mapPath := filepath.Join(o.Root, ".rota", "issue-map.json")
	b, err := os.ReadFile(mapPath)
	if err != nil {
		t.Fatal(err)
	}
	stripped := regexp.MustCompile(`(?m)^\s*"body",?\n`).ReplaceAll(b, nil)
	if err := os.WriteFile(mapPath, stripped, 0o644); err != nil {
		t.Fatal(err)
	}
	f.Issues[3].Body = "edited on the tracker"
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	if f.Issues[3].Body != "edited on the tracker" {
		t.Errorf("a finished migration rewrote an issue body: %q", f.Issues[3].Body)
	}
	f.Issues[3].Body = got
	// Before the freeze, a body write that landed without its step on record
	// runs again and must not map the new IDs a second time.
	if err := os.WriteFile(filepath.Join(o.Root, ".rota", "BACKLOG.md"), []byte(dependsBacklog), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mapPath, stripped, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	if f.Issues[3].Body != got {
		t.Errorf("a second body write mapped the IDs again: %q, want %q", f.Issues[3].Body, got)
	}
}

// An issue closed between two runs refuses body edits; the migration still
// finishes. An item added to a frozen backlog gets its IDs rewritten.
func TestMigrateRewriteBodyClosedAndLateItems(t *testing.T) {
	root := migProject(t, map[string]string{".rota/BACKLOG.md": dependsBacklog})
	f := &trackertest.MS{Fake: &trackertest.Fake{}}
	o, _, _ := newMig(t, root, true, f)
	o.Limit = 2
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	f.Issues[2].State = "closed" // B2, whose description names B1
	o.Limit = -1
	if res, err := Run(o); err != nil || !res.Done {
		t.Fatalf("a closed issue stopped the run: %v", err)
	}
	path := filepath.Join(root, ".rota", "BACKLOG.md")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	late := strings.Replace(string(b), "\n## Completed", "- **[B04] [P1] Late.** After B1.\n\n## Completed", 1)
	if err := os.WriteFile(path, []byte(late), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(o); err != nil {
		t.Fatal(err)
	}
	if got := f.Issues[4].Body; !strings.Contains(got, "After B2.") {
		t.Errorf("late item body = %q", got)
	}
}
