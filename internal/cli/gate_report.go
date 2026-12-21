package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	gateaudit "github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// gateReportTransport delivers a report prepared by the domain lifecycle.
func gateReportTransport(c *Ctx) func(context.Context, string, postgate.Report) error {
	return func(ctx context.Context, root string, r postgate.Report) error {
		// Bind before target resolution builds context-capturing trackers.
		cc := *c
		cc.ctx = ctx
		t := verdictBranch{root: root, branch: r.Gate.Branch, ref: r.Ref, dir: root}
		var items []verdict.ItemVerdict
		if r.Gate.Issue != "" {
			items = append(items, verdict.ItemVerdict{ID: r.Gate.Issue})
		}
		return resolveReportTargets(&cc, t, r.Gate.PR, items).post(&cc, r.Body)
	}
}

func landingEnv(c *Ctx, ctx context.Context, root string) postgate.Env {
	env := workerEnvCtx(c, ctx).Landing(releaseLandedSlice(c))
	env.Report = gateReportTransport(c)
	env.CaptureCleanup = captureLandedCleanup(c)
	env.CleanupLanded = applyLandedCleanup(c)
	return env
}

// releaseLandedSlice gives up slot's claim on an issue whose PR landed while
// the issue stayed open for later slices (#3629): the issue carries
// partial-slice and is not closed. Any other issue, and a claim another slot
// holds, is left alone. The backlog opens on first use.
func releaseLandedSlice(c *Ctx) func(root, issue, slot string) error {
	return func(root, issue, slot string) error {
		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return err
		}
		it, err := be.Get(issue)
		if err != nil || it.Closed || !it.HasLabel(labels.PartialSlice) {
			return nil
		}
		tr, ok := backlog.ItemTrackerFor(be)
		if !ok {
			return nil
		}
		st, err := tr.Status(issue)
		if err != nil {
			return err
		}
		for _, claim := range st.Claims {
			if strings.HasPrefix(claim, slot+"@") {
				if _, err := be.Release(issue, claim); err != nil {
					return err
				}
				// The slot still holds the issue until it parks: without this
				// reconcile would re-post the claim it just lost.
				_, err = worker.UpdateSlot(root, slot, func(s *worker.Slot) {
					if s.ClaimID() == claim {
						s.SetClaimID("")
					}
				})
				return err
			}
		}
		return nil
	}
}

func reportCleanup(c *Ctx, results []postgate.CleanupResult) {
	for _, result := range results {
		for _, line := range result.Removals() {
			fmt.Fprintln(c.Stderr, line)
		}
	}
}

func reportWarnings(c *Ctx, warnings []string) {
	for _, w := range warnings {
		c.Warn("%s", w)
	}
}

// Capture only registry-backed round targets, including queued PRs whose slot
// has moved on. A branch spelling alone never proves ownership.
func captureLandedCleanup(c *Ctx) func(context.Context, string, []string) ([]postgate.CleanupRequest, error) {
	return func(ctx context.Context, root string, args []string) ([]postgate.CleanupRequest, error) {
		root = c.deps().reapRoot(ctx, root)
		n := workerEnvCtx(c, ctx).LedgerRound(root)
		if n <= 0 {
			return nil, nil
		}
		targets, err := worker.ResolveGateTargets(root, args)
		if err != nil {
			return nil, err
		}
		var requests []postgate.CleanupRequest
		seen := map[string]bool{}
		for _, arg := range args {
			t, ok := targets[arg]
			if !ok || t.External || t.Issue == "" || t.PR == "" || t.Branch == "" || seen[t.PR] {
				continue
			}
			seen[t.PR] = true
			repo := c.deps().Repo(root)
			r, err := repo.Run(ctx, "rev-parse", "--verify", "refs/heads/"+t.Branch)
			var localHead string
			if err == nil && r.ExitCode == 0 {
				localHead = strings.TrimSpace(r.Stdout)
			}
			req := postgate.CleanupRequest{Round: n, Slot: t.Name, Attempt: t.Attempt,
				Issue: t.Issue, PR: t.PR, Branch: t.Branch, LocalHead: localHead}
			// A queued PR can outlive its worker's assignment. Only its original
			// slot and attempt can identify the scratch it left behind.
			if t.Queued {
				if t.Round != n {
					continue
				}
				req.Slot, req.Attempt = t.OwnerSlot, t.OwnerAttempt
			}
			if req.Slot == "" || req.Attempt == "" {
				// Reconstructed and legacy PR entries need not have an
				// originating attempt. Leave those to an explicit reap.
				continue
			}
			requests = append(requests, req)
		}
		return requests, nil
	}
}

func applyLandedCleanup(c *Ctx) func(context.Context, string, postgate.CleanupRequest) postgate.CleanupResult {
	return func(ctx context.Context, root string, req postgate.CleanupRequest) postgate.CleanupResult {
		root = c.deps().reapRoot(ctx, root)
		result := postgate.CleanupResult{Request: req}
		if err := worker.CheckRegistry(root); err != nil {
			result.Warnings = append(result.Warnings, err.Error())
		} else {
			in, warns, err := c.deps().reapInput(ctx, root, nil)
			if err != nil {
				result.Warnings = append(result.Warnings, err.Error())
			} else {
				result = reap.CleanupLanded(ctx, in, req)
				scratch := reap.CleanupLandedScratch(ctx, in, req)
				result.Removed = append(result.Removed, scratch.Removed...)
				result.Holds = append(result.Holds, scratch.Holds...)
				result.Warnings = append(result.Warnings, scratch.Warnings...)
				result.Warnings = append(result.Warnings, warns...)
			}
		}
		note := fmt.Sprintf("round=%d issue=%s pr=%s removed=%d bytes=%d", req.Round, req.Issue, req.PR, len(result.Removed), result.Bytes())
		for _, line := range result.Lines() {
			note += "\n" + line
		}
		if err := gateaudit.AppendAudit(root, gateaudit.Record{TS: c.deps().Now(), Gate: gateaudit.AuditOutcome, Verb: "landed-cleanup", Target: req.Branch, Note: note}); err != nil {
			result.Warnings = append(result.Warnings, "audit: "+err.Error())
		}
		return result
	}
}
