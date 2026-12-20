package postgate

import (
	"context"
	"fmt"

	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/rotatree"
)

// CleanupRequest retains ownership before landing drops the registry record.
// Head is the full local topic tip observed before execution. Base and
// MergeCommit are filled only from a matching confirmed landing result.
type CleanupRequest struct {
	Round                                                     int
	Slot, Attempt, Issue, PR, Branch, Head, Base, MergeCommit string
	// LandedOwners contains only the matching confirmed members of this invocation.
	LandedOwners []rotatree.ScratchOwner
}

// CleanupEntry names an actual removal, with measured bytes (zero for refs).
type CleanupEntry struct {
	Kind, Name string
	Bytes      int64
}

// CleanupResult is advisory, shared by manual, watch and automatic landings.
// Scratch removal can extend Removed without changing the execution seam.
type CleanupResult struct {
	Request         CleanupRequest
	Removed         []CleanupEntry
	Holds, Warnings []string
}

func (r CleanupResult) Bytes() int64 {
	var n int64
	for _, e := range r.Removed {
		n += e.Bytes
	}
	return n
}

func (r CleanupResult) Lines() []string {
	var lines []string
	for _, e := range r.Removed {
		lines = append(lines, fmt.Sprintf("landed cleanup: removed %s:%s (%d bytes)", e.Kind, e.Name, e.Bytes))
	}
	for _, h := range r.Holds {
		lines = append(lines, "landed cleanup: held "+r.Request.Branch+": "+h)
	}
	for _, w := range r.Warnings {
		lines = append(lines, "landed cleanup warning: "+w)
	}
	return lines
}

func (e Env) captureCleanup(ctx context.Context, root string, args []string) ([]CleanupRequest, error) {
	if e.CaptureCleanup == nil || e.CleanupLanded == nil {
		return nil, nil
	}
	return e.CaptureCleanup(ctx, root, args)
}

func (e Env) cleanup(ctx context.Context, root string, captured []CleanupRequest, captureErr error, landed []landing.GateResult, warnings []string) ([]CleanupResult, []string) {
	if len(landed) == 0 || e.CleanupLanded == nil {
		return nil, warnings
	}
	if captureErr != nil {
		return nil, append(warnings, "landed cleanup warning: "+captureErr.Error())
	}
	var results []CleanupResult
	var confirmed []CleanupRequest
	for _, g := range landed {
		for _, req := range captured {
			if req.Round <= 0 || req.Issue == "" || req.PR == "" || req.Head == "" || req.Branch == "" || req.Branch != g.Branch || req.PR != g.PR || req.Issue != g.Issue {
				continue
			}
			if g.Base == "" || g.MergeCommit == "" || g.CheckedHead != "" && g.CheckedHead != req.Head {
				continue
			}
			req.Base, req.MergeCommit = g.Base, g.MergeCommit
			confirmed = append(confirmed, req)
		}
	}
	var owners []rotatree.ScratchOwner
	for _, req := range confirmed {
		owners = append(owners, rotatree.ScratchOwner{Round: req.Round, Slot: req.Slot, Attempt: req.Attempt, Issue: req.Issue, Branch: req.Branch, PR: req.PR, Head: req.Head})
	}
	for _, req := range confirmed {
		req.LandedOwners = append([]rotatree.ScratchOwner(nil), owners...)
		r := e.CleanupLanded(context.WithoutCancel(ctx), root, req)
		results = append(results, r)
		warnings = append(warnings, r.Lines()...)
	}
	return results, warnings
}
