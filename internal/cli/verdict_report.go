package cli

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// reportTargets is resolved at posting time: a verdict may precede its PR.
// A PR is the sole destination. Only confirmed absence or a local forge
// permits linked-item delivery, independently of the backlog backend.
type reportTargets struct {
	be      backlog.Backend
	forge   tracker.Forge
	pr      int
	ids     []string
	pending []error
}

func resolveReportTargets(c *Ctx, t verdictBranch, prRef string, bodies []verdict.ItemVerdict) reportTargets {
	var dst reportTargets
	cfg := c.projectConfig(t.root)
	f, err := c.deps().forge(c.Context(), cfg, "", t.dir)
	if err != nil {
		if !errors.Is(err, tracker.ErrLocalForge) {
			dst.pending = append(dst.pending, err)
			return dst
		}
	} else {
		if prRef != "" {
			var ok bool
			dst.pr, ok = worker.PRRefNumber(prRef)
			if !ok {
				dst.pending = append(dst.pending, fmt.Errorf("invalid PR reference %q", prRef))
				return dst
			}
			if _, err := f.PRView(c.Context(), dst.pr); err != nil {
				dst.pending = append(dst.pending, err)
				return dst
			}
		} else {
			prs, err := f.OpenPRs(c.Context())
			if err != nil {
				dst.pending = append(dst.pending, err)
				return dst
			}
			if pr, ok := tracker.BranchPR(prs, t.branch); ok {
				dst.pr = pr.Number
			}
		}
		if dst.pr > 0 {
			dst.forge = f
			return dst
		}
	}
	source, _ := config.IssueSource(cfg)
	keySource := tracker.IsOwnSource(source)
	add := func(id string) {
		if key, ok := tracker.ParseKey(id); ok {
			id = key.String()
		}
		if id != "" && !slices.Contains(dst.ids, id) {
			dst.ids = append(dst.ids, id)
		}
	}
	issue, err := c.issueBackend(t.root)
	if err != nil {
		dst.pending = append(dst.pending, err)
		return dst
	}
	for _, it := range bodies {
		add(it.ID)
	}
	if issue {
		if key, ok := worker.BranchIssue(t.branch); ok {
			add(key.String())
		}
		// A key tracker also closes by a key anywhere in the branch, in any
		// case, and with a local forge no later read finds it.
		if keySource {
			for _, key := range tracker.NamedKeys(tracker.ClosingSource{Branch: t.branch}) {
				add(key.String())
			}
		}
	}
	// Match the existing review scope: file item IDs and issue closing references
	// come from commit bodies, including the branch's leading issue in issue mode.
	if bt, err := resolveBranch(c, []string{t.ref}); err == nil {
		if log, err := reviewGit(c.Context(), c.deps(), t.dir, "log", "--format=%B", bt.Base+".."+t.ref); err == nil {
			if issue {
				for _, id := range backlog.FindIssueRefs(log) {
					add(id)
				}
			} else {
				for _, id := range backlog.FindItemIDs(log, itemid.ItemLetters) {
					add(id)
				}
			}
		} else {
			dst.pending = append(dst.pending, err)
		}
	} else {
		dst.pending = append(dst.pending, err)
	}
	if len(dst.ids) == 0 {
		dst.pending = append(dst.pending, errors.New("no linked item found"))
	} else {
		dst.be, err = openBacklog(c, t.root, false, "")
		if err != nil {
			dst.pending = append(dst.pending, err)
		}
	}
	return dst
}

func (dst reportTargets) post(c *Ctx, markdown string) error {
	if err := errors.Join(dst.pending...); err != nil {
		return err
	}
	if dst.forge != nil && dst.pr > 0 {
		if err := tracker.PostReport(c.Context(), dst.forge, dst.pr, markdown); err != nil {
			return fmt.Errorf("PR %d: %w", dst.pr, err)
		}
		return nil
	}
	var errs []error
	if dst.be != nil {
		for _, id := range dst.ids {
			if err := backlog.PostReport(dst.be, id, markdown); err != nil {
				errs = append(errs, fmt.Errorf("item %s: %w", id, err))
			}
		}
	}
	return errors.Join(errs...)
}

// Only existing cited evidence enters the artifact list. The Body schema stays
// unchanged: producers put commands and paths in summary/findings as before.
var qaArtifactRE = regexp.MustCompile(`\.rota/qa-runs/[^\s\x60"'<>\)\],;]+`)

func verdictArtifacts(root string, r verdict.Record) []string {
	text := r.Summary + " " + r.Transcript
	for _, f := range r.Findings {
		text += " " + f.File + " " + f.Detail
	}
	var paths []string
	for _, path := range qaArtifactRE.FindAllString(text, -1) {
		path = strings.TrimRight(path, ".:")
		clean := filepath.Clean(path)
		if !strings.HasPrefix(filepath.ToSlash(clean), rotatree.RelPrefix+rotatree.QARunsDir+"/") {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, clean)); err == nil && !slices.Contains(paths, path) {
			paths = append(paths, path)
		}
	}
	return paths
}

func postVerdictReport(c *Ctx, t verdictBranch, r verdict.Record) error {
	return postVerdictReportTo(c, t, r, "")
}

func postVerdictReportTo(c *Ctx, t verdictBranch, r verdict.Record, prRef string) error {
	return resolveReportTargets(c, t, prRef, r.Items).post(c, verdict.RenderReport(r, verdictArtifacts(t.root, r)))
}

func setReportStatus(d *jsonx.Object, err error) {
	d.Set("report", "posted")
	if err != nil {
		d.Set("report", "pending")
		d.Set("reportReason", err.Error())
	}
}

// A known PR ref lets ship deliver pre-PR verdicts without a discovery race.
func postLatestVerdictReports(c *Ctx, t verdictBranch, prRef string) ([]any, error) {
	list := verdict.Load(t.root).Branches[t.key]
	reports := []any{}
	var errs []error
	for _, r := range verdict.DeliveryBranchRecords(list) {
		err := postVerdictReportTo(c, t, r, prRef)
		row := jsonx.NewObject()
		if r.Joint != "" {
			row.Set("kind", verdict.ReviewCombined)
		} else {
			row.Set("kind", r.Kind)
		}
		row.Set("sha", r.Sha)
		setReportStatus(row, err)
		reports = append(reports, row)
		if err != nil {
			errs = append(errs, err)
		}
	}
	return reports, errors.Join(errs...)
}

func verdictPost(c *Ctx, args []string) (Result, error) {
	t, err := resolveVerdictBranch(c, args)
	if err != nil {
		return Result{}, err
	}
	reports, postErr := postLatestVerdictReports(c, t, "")
	d := jsonx.NewObject()
	d.Set("branch", t.branch)
	d.Set("reports", reports)
	d.Set("changed", len(reports) > 0)
	setReportStatus(d, postErr)
	return Result{Data: d, Text: fmt.Sprintf("%d report(s) retried for %s", len(reports), t.branch)}, nil
}
