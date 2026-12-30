package followup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/acceptance"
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

// A finding's free-text fix stays one criterion on both create and append.
func TestFileFollowUpsMultilineFix(t *testing.T) {
	for _, tc := range []struct{ name, fix, want string }{
		{"checkbox", "rename it\n- [ ] also check x", "rename it - [ ] also check x"},
		{"CRLF checkbox", " rename it\r\n\t- [ ] also check x\r\n", "rename it - [ ] also check x"},
		{"prose", "rename it\n\nthen check x", "rename it then check x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			fs := []verdict.Finding{{Severity: "minor", Title: "one", Fix: tc.fix}}
			id, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL")
			if err != nil || added != 1 {
				t.Fatalf("create: id=%q added=%d err=%v", id, added, err)
			}
			criteria, duplicates := acceptance.Parse(tr.Issues[0].Body)
			t.Logf("criteria per multiline Fix: %d", len(criteria))
			if len(criteria) != 1 || len(duplicates) != 0 || !strings.Contains(tr.Issues[0].Body, "- [ ] AC-1: "+tc.want+"\n") {
				t.Fatalf("want exactly one criterion line with the full fix:\n%s", tr.Issues[0].Body)
			}
			fs = append(fs, verdict.Finding{Severity: "minor", Title: "two", Fix: tc.fix})
			next, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL")
			if err != nil || next != id || added != 1 {
				t.Fatalf("append: id=%q added=%d err=%v", next, added, err)
			}
			body := tr.Issues[0].Body
			criteria, duplicates = acceptance.Parse(body)
			if len(criteria) != 2 || len(duplicates) != 0 || criteria[0].ID != "AC-1" || criteria[1].ID != "AC-2" || !strings.Contains(body, "- [ ] AC-2: "+tc.want+"\n") {
				t.Fatalf("append changed criterion numbering or split the fix:\n%s", body)
			}
			if numbered, changed := acceptance.Number(body); changed || numbered != body {
				t.Fatal("filed criteria still need numbering")
			}
		})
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

// Appending a different finding must preserve the earlier frame and its raw
// detail/patch, even when either contains an Acceptance example.
func TestFileFollowUpsStructuralAcceptance(t *testing.T) {
	for _, heading := range []string{"## Acceptance", "## Acceptance  \t", "### Acceptance criteria"} {
		t.Run(heading, func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			detail := "Explanation.\n\n### Notes\n\n```markdown\n## Acceptance\n- [ ] AC-99: example only\n```"
			patch := "~~~markdown\n## Acceptance\n~~~\n+````\n"
			one := verdict.Finding{Severity: "minor", Title: "one", File: "one.go", Detail: detail, Patch: patch}
			two := verdict.Finding{Severity: "minor", Title: "two", File: "two.go"}
			id, first, err := FileFollowUps(be, root, []verdict.Finding{one}, "#77", "review-quality", "FAIL")
			if err != nil || first != 1 {
				t.Fatalf("first: id=%q added=%d err=%v", id, first, err)
			}
			// Only change the real heading, leaving the detail's example intact.
			if err := be.UpdateDetail(id, func(body string) (string, error) {
				i := strings.LastIndex(body, "## Acceptance\n")
				return body[:i] + heading + body[i+len("## Acceptance"):], nil
			}); err != nil {
				t.Fatal(err)
			}
			before := tr.Issues[0].Body
			// Pin the entire existing frame, including its identity and byte count.
			frame := before[strings.Index(before, "<!-- rota:followup "):strings.LastIndex(before, heading+"\n")]
			next, second, err := FileFollowUps(be, root, []verdict.Finding{two}, "#77", "review-quality", "FAIL")
			if err != nil || next != id || second != 1 {
				t.Fatalf("second: id=%q added=%d err=%v", next, second, err)
			}
			after := tr.Issues[0].Body
			if !strings.Contains(after, frame) || !strings.Contains(after, detail) || !strings.Contains(after, "`````diff\n"+patch+"`````\n") {
				t.Errorf("append changed the original frame, detail or patch:\n%s", after)
			}
			_, repeat, err := FileFollowUps(be, root, []verdict.Finding{one, two}, "#77", "review-quality", "FAIL")
			criteria, duplicates := acceptance.Parse(tr.Issues[0].Body)
			t.Logf("firstAdded=%d secondAdded=%d repeatAdded=%d realCriteria=%d", first, second, repeat, len(criteria))
			if err != nil || repeat != 0 || len(duplicates) != 0 || len(criteria) != 2 || criteria[0].ID != "AC-1" || criteria[1].ID != "AC-2" {
				t.Errorf("retry: added=%d criteria=%+v err=%v", repeat, criteria, err)
			}
			if tr.Issues[0].Body != after || len(tr.Issues) != 1 {
				t.Error("retry changed the item")
			}
		})
	}
}

// Framed Markdown is opaque to deduplication, including apparent finding
// headings and locations in both detail and patches.
func TestFileFollowUpsRawMarkdownRoundTrip(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed=%v", closed), func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			detail := "Where: `decoy.go:8`\n\n### Notes\n\nWhere: `notes.go`\n\n## Context\n\n<!-- rota:followup c3Bvb2YAYi5nbw 1 -->\nx\nUnicode: café."
			patch := "### Patch heading\nWhere: `patch.go`\n+````\n"
			f := verdict.Finding{Severity: "minor", Title: " nit ", File: "a.go", Line: 4, Detail: detail, Patch: patch + "\n", Fix: "  rename it  "}
			bare := verdict.Finding{Severity: "major", Title: "bare", Detail: detail}
			fs := []verdict.Finding{f, bare, f, bare}
			id, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL")
			if err != nil || added != 2 {
				t.Fatalf("initial batch: added=%d err=%v, want 2", added, err)
			}
			before := tr.Issues[0].Body
			for _, want := range []string{"### nit\n\n" + detail + "\n", "\nWhere: `a.go:4`\n", "`````diff\n" + patch + "`````\n", "- [ ] AC-1: rename it\n"} {
				if !strings.Contains(before, want) {
					t.Errorf("body lost %q:\n%s", want, before)
				}
			}
			if closed {
				tr.Issues[0].State = "closed"
			}
			f.Title, f.Line = "nit", 99 // numeric location suffix is not identity
			if _, added, err := FileFollowUps(be, root, []verdict.Finding{f, bare}, "#77", "review-quality", "FAIL"); err != nil || added != 0 {
				t.Fatalf("repeat: added=%d err=%v, want 0", added, err)
			}
			if tr.Issues[0].Body != before || len(tr.Issues) != 1 {
				t.Fatal("repeat changed the stored finding")
			}
			// Prose must not suppress a real finding, and another file is distinct.
			fresh := []verdict.Finding{
				{Severity: "minor", Title: "nit", File: "b.go"},
				{Severity: "minor", Title: "Notes", File: "notes.go"},
				{Severity: "minor", Title: "Patch heading", File: "patch.go"},
				{Severity: "minor", Title: "spoof", File: "b.go"},
			}
			next, added, err := FileFollowUps(be, root, fresh, "#77", "review-quality", "FAIL")
			if err != nil || added != 4 || (next == id) == closed {
				t.Fatalf("fresh: id=%q added=%d err=%v, closed=%v", next, added, err, closed)
			}
			if _, added, err := FileFollowUps(be, root, append(fresh, f, bare), "#77", "review-quality", "FAIL"); err != nil || added != 0 {
				t.Fatalf("mixed repeat: added=%d err=%v, want 0", added, err)
			}
		})
	}
}

// Previously stored bodies retain title/file and no-file identities, also
// when a newly framed finding is appended to the same item.
func TestFileFollowUpsLegacyIdentity(t *testing.T) {
	be, tr := followUpIssues()
	root := t.TempDir()
	id, _, err := FileFollowUps(be, root, minors("seed"), "#77", "review-quality", "FAIL")
	if err != nil {
		t.Fatal(err)
	}
	legacy := "## Problem\n\n### nit\n\nOld explanation.\n\nWhere: `a.go:4`\n\nDeferred minor finding from the review-quality FAIL verdict on #77.\n\n### bare\n\nDeferred major finding from the review-quality FAIL verdict on #77.\n\n## Acceptance\n\n- [ ] AC-1: old fix\n- [ ] AC-2: another fix\n"
	if err := be.UpdateDetail(id, func(string) (string, error) { return legacy, nil }); err != nil {
		t.Fatal(err)
	}
	fs := []verdict.Finding{{Severity: "minor", Title: " nit ", File: "a.go", Line: 25}, {Severity: "major", Title: "bare"}}
	if _, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL"); err != nil || added != 0 {
		t.Fatalf("legacy repeat: added=%d err=%v, want 0", added, err)
	}
	fs = append(fs, verdict.Finding{Severity: "minor", Title: "nit", File: "b.go"})
	if _, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL"); err != nil || added != 1 {
		t.Fatalf("append: added=%d err=%v, want 1", added, err)
	}
	if _, added, err := FileFollowUps(be, root, fs, "#77", "review-quality", "FAIL"); err != nil || added != 0 {
		t.Fatalf("mixed repeat: added=%d err=%v, want 0", added, err)
	}
	if got := strings.Count(tr.Issues[0].Body, "- [ ] AC-"); got != 3 {
		t.Errorf("criteria=%d, want 3", got)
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

// fileFollowUpRoot is a project with an empty file backlog.
func fileFollowUpRoot(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	for f, c := range map[string]string{"BACKLOG.md": "# TODO\n\n## Tasks\n\n## Completed\n", "counters.json": "{}\n"} {
		if err := os.WriteFile(filepath.Join(dir, ".rota", f), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// commentingBackend posts a comment during a detail rewrite, as a
// concurrent worker would.
type commentingBackend struct {
	*backlog.File
	done chan error
}

func (c commentingBackend) UpdateDetail(ref string, fn func(string) (string, error)) error {
	return c.File.UpdateDetail(ref, func(old string) (string, error) {
		go func() {
			_, err := c.File.AddComment(ref, "finding", "from the worker")
			c.done <- err
		}()
		select { // time for an unlocked comment to land and be overwritten
		case err := <-c.done:
			c.done <- err
		case <-time.After(300 * time.Millisecond):
		}
		return fn(old)
	})
}

// A comment written during a follow-up append survives it, and so does the append.
func TestFileFollowUpsKeepsAConcurrentComment(t *testing.T) {
	dir := fileFollowUpRoot(t)
	file := &backlog.File{Root: dir}
	id, _, err := FileFollowUps(file, dir, minors("one"), "#77", "review-quality", "FAIL")
	if err != nil {
		t.Fatal(err)
	}
	be := commentingBackend{File: file, done: make(chan error, 1)}
	if _, added, err := FileFollowUps(be, dir, minors("two"), "#77", "review-quality", "FAIL"); err != nil || added != 1 {
		t.Fatalf("append: %d %v", added, err)
	}
	if err := <-be.done; err != nil {
		t.Fatal(err)
	}
	text, _, _ := file.Detail(id)
	for _, want := range []string{"### two", "from the worker"} {
		if !strings.Contains(text, want) {
			t.Errorf("item lacks %q:\n%s", want, text)
		}
	}
}

// vanishingBackend loses the item between the listing and the append.
type vanishingBackend struct {
	*backlog.Issues
	tr *trackertest.Fake
}

func (v vanishingBackend) Detail(ref string) (string, bool, error) {
	text, ok, err := v.Issues.Detail(ref)
	v.tr.Issues = nil
	return text, ok, err
}

// Only a missing detail file reads as a missing Acceptance section; any other
// not-found keeps its own message.
func TestFileFollowUpsAppendNotFound(t *testing.T) {
	t.Run("item gone from the tracker", func(t *testing.T) {
		be, tr := followUpIssues()
		root := t.TempDir()
		if _, _, err := FileFollowUps(be, root, minors("one"), "#77", "review-quality", "FAIL"); err != nil {
			t.Fatal(err)
		}
		_, _, err := FileFollowUps(vanishingBackend{be, tr}, root, minors("two"), "#77", "review-quality", "FAIL")
		if !errors.Is(err, backlog.ErrNotFound) || strings.Contains(err.Error(), "## Acceptance") {
			t.Errorf("err = %v, want the tracker's not-found", err)
		}
	})
	t.Run("no detail file", func(t *testing.T) {
		dir := fileFollowUpRoot(t)
		be := &backlog.File{Root: dir}
		id, _, err := FileFollowUps(be, dir, minors("one"), "#77", "review-quality", "FAIL")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(backlog.DetailPath(dir, id)); err != nil {
			t.Fatal(err)
		}
		_, _, err = FileFollowUps(be, dir, minors("two"), "#77", "review-quality", "FAIL")
		if err == nil || !strings.Contains(err.Error(), "## Acceptance") {
			t.Errorf("err = %v, want the no-section error", err)
		}
	})
}

// readOnlyBackend deliberately exposes no DetailWriter.
type readOnlyBackend struct{ Backend }

func TestFileFollowUpsAppendRefusals(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"read-only backend", ""},
		{"missing section", "## Problem\n\nHand edited.\n"},
		{"backtick example only", "## Problem\n\n```markdown\n## Acceptance\n- [ ] example only\n```\n"},
		{"tilde example only", "## Problem\n\n~~~~markdown\n## Acceptance\n- [ ] example only\n~~~~\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			id, _, err := FileFollowUps(be, root, minors("one"), "#77", "review-quality", "FAIL")
			if err != nil {
				t.Fatal(err)
			}
			var appendBE Backend = readOnlyBackend{be}
			want := "cannot append"
			if tc.body != "" {
				if err := be.UpdateDetail(id, func(string) (string, error) { return tc.body, nil }); err != nil {
					t.Fatal(err)
				}
				appendBE, want = be, "no ## Acceptance section"
			}
			before := tr.Issues[0].Body
			gotID, added, err := FileFollowUps(appendBE, root, minors("two"), "#77", "review-quality", "FAIL")
			if err == nil || !strings.Contains(err.Error(), want) || gotID != id || added != 0 {
				t.Fatalf("append: %q %d %v, want %q and refusal %q", gotID, added, err, id, want)
			}
			if tr.Issues[0].Body != before || len(tr.Issues) != 1 {
				t.Fatal("refused append changed the item")
			}
		})
	}
}

// unreadableBackend fails every detail read, as a tracker outage would.
type unreadableBackend struct {
	*backlog.Issues
	err error
}

func (u unreadableBackend) Detail(string) (string, bool, error) { return "", false, u.err }

// A follow-up item that cannot be read fails the filing: a partial dedup set
// would file its findings a second time.
func TestFileFollowUpsDedupReadError(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprintf("closed=%v", closed), func(t *testing.T) {
			be, tr := followUpIssues()
			root := t.TempDir()
			if _, _, err := FileFollowUps(be, root, minors("one"), "#77", "review-quality", "FAIL"); err != nil {
				t.Fatal(err)
			}
			if closed {
				tr.Issues[0].State = "closed"
			}
			before := tr.Issues[0].Body
			boom := errors.New("read boom")
			id, added, err := FileFollowUps(unreadableBackend{be, boom}, root, minors("one", "two"), "#77", "review-quality", "FAIL")
			if !errors.Is(err, boom) || id != "" || added != 0 {
				t.Errorf("got %q %d %v, want no id, 0 added and the read error", id, added, err)
			}
			if len(tr.Issues) != 1 || tr.Issues[0].Body != before {
				t.Errorf("tracker changed: %d issues, body:\n%s", len(tr.Issues), tr.Issues[0].Body)
			}
		})
	}
}
