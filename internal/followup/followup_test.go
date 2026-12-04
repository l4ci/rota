package followup

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/verdict"
)

func followUpIssues() (*backlog.Issues, *trackertest.Fake) {
	tr := &trackertest.Fake{}
	return &backlog.Issues{Cfg: jsonx.NewObject(), Tracker: tr, CountProof: func(string) int { return 0 }}, tr
}

func minors(titles ...string) []verdict.Finding {
	var fs []verdict.Finding
	for _, ti := range titles {
		fs = append(fs, verdict.Finding{Severity: "minor", Title: ti, File: ti + ".go"})
	}
	return fs
}

// The tracker path files, then appends to, the PR's one item.
func TestFileFollowUpsOnIssueBackend(t *testing.T) {
	be, tr := followUpIssues()
	root := t.TempDir() // one root, so both calls take the same per-PR lock file
	id, added, err := FileFollowUps(be, root, minors("one"), "#77", "review-quality", "FAIL")
	if err != nil || id == "" || added != 1 {
		t.Fatalf("first: %q %d %v", id, added, err)
	}
	id2, added, err := FileFollowUps(be, root, minors("one", "two"), "77", "review-quality", "FAIL") // `77` is `#77`
	if err != nil || id2 != id || added != 1 {
		t.Fatalf("second: %q %d %v, want %q and 1 new line", id2, added, err, id)
	}
	if len(tr.Issues) != 1 {
		t.Fatalf("%d issues, want 1", len(tr.Issues))
	}
	body := tr.Issues[0].Body
	if strings.Count(body, "- [ ] AC-") != 2 || !strings.Contains(body, "### two") || !strings.Contains(body, "Related: #77") {
		t.Errorf("body after append:\n%s", body)
	}
}

// The item body is the shape round's deferredDependency (via verdict.IsDeferredFinding) and the gate read:
// a Problem block per finding, the finding's fix (else the neutral line) as its criterion.
func TestFollowUpBodyShape(t *testing.T) {
	fs := []verdict.Finding{
		{Severity: "minor", Title: "nit", File: "a.go", Line: 4, Detail: "why", Fix: "rename it"},
		{Severity: "major", Title: "bare"},
	}
	be, tr := followUpIssues()
	if _, added, err := FileFollowUps(be, t.TempDir(), fs, "#9", "review-spec", "FAIL"); err != nil || added != 2 {
		t.Fatalf("%d %v", added, err)
	}
	body := tr.Issues[0].Body
	if !verdict.IsDeferredFinding(body) {
		t.Error("filed body is not recognized as a deferred finding")
	}
	for _, want := range []string{
		"### nit\n\nwhy\n\nWhere: `a.go:4`\n\nDeferred minor finding from the review-spec FAIL verdict on #9.",
		"- [ ] AC-1: rename it\n", "- [ ] AC-2: " + neutralAC + "\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %q:\n%s", want, body)
		}
	}
	// A bare finding (no File) has no Where line and dedups on its title alone.
	bare := body[strings.Index(body, "### bare"):]
	if strings.Contains(bare, "Where:") {
		t.Errorf("bare finding has a Where line:\n%s", bare)
	}
	if _, added, err := FileFollowUps(be, t.TempDir(), fs[1:], "#9", "review-spec", "FAIL"); err != nil || added != 0 {
		t.Errorf("refiled bare finding: added %d, %v, want 0", added, err)
	}
}

// A deferred finding's ready diff rides into the filed item, fenced after the
// deferred line, so the work is an apply rather than a rewrite.
func TestFollowUpCarriesPatch(t *testing.T) {
	patch := "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"
	fs := []verdict.Finding{{Severity: "minor", Title: "typo", File: "a.go", Fix: "fix it", Patch: patch}}
	be, tr := followUpIssues()
	if _, added, err := FileFollowUps(be, t.TempDir(), fs, "#9", "review-spec", "FAIL"); err != nil || added != 1 {
		t.Fatalf("%d %v", added, err)
	}
	body := tr.Issues[0].Body
	want := "Deferred minor finding from the review-spec FAIL verdict on #9.\n\nPatch:\n\n```diff\n" + patch + "```\n"
	if !strings.Contains(body, want) {
		t.Errorf("body lacks the fenced patch %q:\n%s", want, body)
	}
	if !strings.Contains(body, "- [ ] AC-1: fix it\n") {
		t.Errorf("criterion lost:\n%s", body)
	}
}

// Dedup keys on title+file: the same title in another file is a new finding.
func TestFileFollowUpsDedupSameTitleDifferentFile(t *testing.T) {
	be, tr := followUpIssues()
	root := t.TempDir()
	a := verdict.Finding{Severity: "minor", Title: "nit", File: "a.go"}
	b := verdict.Finding{Severity: "minor", Title: "nit", File: "b.go"}
	id, added, err := FileFollowUps(be, root, []verdict.Finding{a}, "#5", "review-quality", "FAIL")
	if err != nil || added != 1 {
		t.Fatalf("first: %q %d %v", id, added, err)
	}
	id2, added, err := FileFollowUps(be, root, []verdict.Finding{a, b}, "#5", "review-quality", "FAIL")
	if err != nil || id2 != id || added != 1 {
		t.Fatalf("second: %q %d %v, want %q and 1 new line", id2, added, err, id)
	}
	body := tr.Issues[0].Body
	if strings.Count(body, "### nit") != 2 || !strings.Contains(body, "`a.go`") || !strings.Contains(body, "`b.go`") {
		t.Errorf("body lacks both files:\n%s", body)
	}
}

// Related references match by PR identity through the filing seam.
func TestFileFollowUpsRelatedRefs(t *testing.T) {
	for _, tc := range []struct {
		related, pr string
		wantAppend  bool
	}{
		{"#77", "77", true}, {"77", "#77", true}, {"B1, #77", "https://github.com/o/r/pull/77", true},
		{"#771", "#77", false}, {"#7", "#77", false},
	} {
		t.Run(tc.related+"/"+tc.pr, func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			id, _, err := FileFollowUps(be, root, minors("one"), "#77", "review-quality", "FAIL")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := be.SetField(id, "related", tc.related); err != nil {
				t.Fatal(err)
			}
			next, added, err := FileFollowUps(be, root, minors("two"), tc.pr, "review-quality", "FAIL")
			if err != nil || added != 1 {
				t.Fatalf("filing: %q %d %v", next, added, err)
			}
			if got := next == id; got != tc.wantAppend {
				t.Errorf("appended = %v, want %v", got, tc.wantAppend)
			}
			wantItems := 2
			if tc.wantAppend {
				wantItems = 1
			}
			if len(tr.Issues) != wantItems {
				t.Errorf("%d issues, want %d", len(tr.Issues), wantItems)
			}
		})
	}
}

// Verdicts recorded together for one PR still end in one item holding every finding.
func TestFileFollowUpsConcurrent(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, c := range map[string]string{"BACKLOG.md": "# TODO\n\n## Tasks\n\n## Completed\n", "counters.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(dir, ".rota", f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	be := &backlog.File{Root: dir}
	var wg sync.WaitGroup
	names := []string{"alpha", "beta", "gamma", "delta"}
	for _, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := FileFollowUps(be, dir, minors(n), "#77", "review-quality", "FAIL"); err != nil {
				t.Errorf("%s: %v", n, err)
			}
		}()
	}
	wg.Wait()
	items, err := be.List(true)
	if err != nil || len(items) != 1 {
		t.Fatalf("%d items, %v; want 1", len(items), err)
	}
	text, _, _ := be.Detail(items[0].ID)
	for _, n := range names {
		if !strings.Contains(text, "### "+n) {
			t.Errorf("item lacks %s:\n%s", n, text)
		}
	}
}

// commentingBackend posts one comment on an item right after a caller read its
// detail, which is where a concurrent worker's comment can land.
type commentingBackend struct {
	*backlog.File
	t     *testing.T
	reads int
	at    int
}

func (c *commentingBackend) Detail(ref string) (string, bool, error) {
	text, ok, err := c.File.Detail(ref)
	if c.reads++; c.reads == c.at {
		if _, cerr := c.File.AddComment(ref, "finding", "from the worker"); cerr != nil {
			c.t.Error(cerr)
		}
	}
	return text, ok, err
}

// A comment written around a follow-up append survives it, and so does the append,
// whichever of the append's reads it lands after.
func TestFileFollowUpsKeepsAConcurrentComment(t *testing.T) {
	for _, at := range []int{1, 2} {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
			t.Fatal(err)
		}
		for f, c := range map[string]string{"BACKLOG.md": "# TODO\n\n## Tasks\n\n## Completed\n", "counters.json": "{}\n"} {
			if err := os.WriteFile(filepath.Join(dir, ".rota", f), []byte(c), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		file := &backlog.File{Root: dir}
		id, _, err := FileFollowUps(file, dir, minors("one"), "#77", "review-quality", "FAIL")
		if err != nil {
			t.Fatal(err)
		}
		be := &commentingBackend{File: file, t: t, at: at}
		if _, added, err := FileFollowUps(be, dir, minors("two"), "#77", "review-quality", "FAIL"); err != nil || added != 1 {
			t.Fatalf("append: %d %v", added, err)
		}
		if be.reads < at {
			continue // the append reads under the lock, not through Detail
		}
		text, _, _ := file.Detail(id)
		for _, want := range []string{"### two", "from the worker"} {
			if !strings.Contains(text, want) {
				t.Errorf("comment after read %d: item lacks %q:\n%s", at, want, text)
			}
		}
	}
}
