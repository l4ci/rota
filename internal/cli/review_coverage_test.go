package cli

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/verdict"
)

// `review depth --json` answers whether the records at head already satisfy
// the review the depth asks for, and what is still missing (#5362): the one
// answer /rota-review Step 7 and queue mode read before skipping a dispatch.
func TestReviewDepthCoverage(t *testing.T) {
	plain, _ := reviewProject(t)
	head := strings.TrimSpace(gittest.Run(t, plain, "rev-parse", "HEAD"))
	cfg := filepath.Join(plain, ".rota", "config.json")
	record := func(kind, v, sha string) { b3Record(t, plain, "feat/x", kind, v, sha) }
	coverage := func() map[string]any {
		t.Helper()
		o := trRun(t, plain, "", "review", "depth", "feat/x", "--json")
		if o.code != 0 {
			t.Fatalf("exit %d: %s %s", o.code, o.stdout, o.stderr)
		}
		d, _ := envelope(t, o.stdout)["data"].(map[string]any)
		c, _ := d["coverage"].(map[string]any)
		if c == nil {
			t.Fatalf("no coverage block: %v", d)
		}
		return c
	}
	strs := func(v any) []string {
		out := []string{}
		for _, s := range v.([]any) {
			out = append(out, s.(string))
		}
		return out
	}

	// Proof-only (no review record): nothing is covered.
	if c := coverage(); c["reuse"] != false || !reflect.DeepEqual(strs(c["core"]), []string{"review-spec", "review-quality"}) {
		t.Errorf("no records: %v", c)
	}
	// Spec-only PASS leaves the standards review.
	record(verdict.ReviewSpec, verdict.Pass, head)
	if c := coverage(); c["reuse"] != false || !reflect.DeepEqual(strs(c["core"]), []string{"review-quality"}) {
		t.Errorf("spec-only: %v", c)
	}
	// A missing lens keeps the reuse shut even with both core records.
	write(t, cfg, `{"review":{"lenses":{"security":{"paths":["a.txt"]}}}}`)
	record(verdict.ReviewQuality, verdict.Pass, head)
	if c := coverage(); c["reuse"] != false || len(strs(c["core"])) != 0 || len(strs(c["lenses"])) != 1 {
		t.Errorf("missing lens: %v", c)
	}
	write(t, cfg, `{}`)
	if c := coverage(); c["reuse"] != true || c["covered"] != true || c["blocking"] != false {
		t.Errorf("complete set: %v", c)
	}
	// A complete set holding a FAIL is covered but blocking: no reuse.
	record(verdict.ReviewQuality, verdict.Fail, head)
	if c := coverage(); c["covered"] != true || c["blocking"] != true || c["reuse"] != false {
		t.Errorf("blocking: %v", c)
	}
}

// Records at another commit are stale: they cover nothing at head.
func TestReviewDepthCoverageStaleRecords(t *testing.T) {
	plain, _ := reviewProject(t)
	b3Record(t, plain, "feat/x", verdict.ReviewSpec, verdict.Pass, "deadbeef")
	b3Record(t, plain, "feat/x", verdict.ReviewQuality, verdict.Pass, "deadbeef")
	o := trRun(t, plain, "", "review", "depth", "feat/x", "--json")
	d, _ := envelope(t, o.stdout)["data"].(map[string]any)
	c, _ := d["coverage"].(map[string]any)
	if c["reuse"] != false || len(c["core"].([]any)) != 2 {
		t.Errorf("stale records must cover nothing: %v", c)
	}
}
