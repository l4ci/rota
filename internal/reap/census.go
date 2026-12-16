package reap

import (
	"context"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/git"
)

// Count is how many leftovers a class holds and their total size in bytes.
// Size is 0 for a class with no bytes of its own (a prunable checkout).
type Count struct {
	N    int
	Size int64
}

// Census is the read-only tally doctor reports of what a run left behind.
type Census struct {
	LeakedTemp      Count    // systmp candidates reap lists and does not hold
	StaleTmp        Count    // project temp root entries reap lists and does not hold
	Prunable        Count    // .worktrees/ checkouts git marks prunable
	Orphans         Count    // process candidates reap lists and does not hold
	Warnings        []string // what reap warns while listing, so doctor can show it
	CanReapSysTmp   bool     // the systmp count came from a runnable project reap input
	CanEndProcesses bool     // apply can end the listed unheld orphans after re-proving them
}

// CensusInput names where to count. Root "" skips the worktree class and an
// empty TempRoot or SystemTemp skips theirs.
type CensusInput struct {
	Root       string
	SystemTemp string
	// Reap is reap's own input, the one `rota reap` lists with. The tmp class
	// is the candidates `rota reap --kind tmp` lists that are not held, the
	// worktree class the prunable unheld ones of `--kind worktree`, and the
	// orphan class the unheld ones of `--kind process` when it reads processes
	// (Procs). Nil skips all three.
	Reap *Input
	// ProcessUses is the process table reader a live process's use of a dir is
	// proven with. When set it is authoritative and Reap's own is ignored; when
	// nil, Reap's is used (nil there holds every dir).
	ProcessUses func() ([]ProcUse, error)
	Git         git.Runner
}

// TakeCensus counts each class by the rule reap lists it with, from one Find,
// so the classes share one process table read and one walk per entry.
//
// The system temp class is counted also with no project: with no root or no
// git runner, or in a dir that is no git repo, no checkout can hold a dir, so
// the process table alone judges and cleanup is reported unavailable.
func TakeCensus(ctx context.Context, in CensusInput) Census {
	ri := Input{Root: in.Root, Git: in.Git}
	var kinds []string
	if in.Reap != nil {
		ri = *in.Reap
		if ri.TempRoot != "" {
			kinds = append(kinds, KindTmp)
		}
		if in.Root != "" {
			kinds = append(kinds, KindWorktree)
		}
		if ri.Procs != nil {
			kinds = append(kinds, KindProcess)
		}
	}
	ri.SystemTemp = in.SystemTemp
	ri.PrunableOnly = true
	if in.ProcessUses != nil {
		ri.ProcessUses = in.ProcessUses
	}
	bare := in.SystemTemp != "" && (in.Root == "" || ri.Git == nil)
	if in.SystemTemp != "" && !bare {
		kinds = append(kinds, KindSysTmp)
	}

	var c Census
	var res Result
	// No kinds would mean all of them to Find.
	if len(kinds) > 0 {
		var err error
		if res, err = Find(ctx, ri, kinds); err != nil {
			// Find fails only in the git read all classes share, and each class
			// reports that its own way. Any failure but "no repo" stays closed.
			noRepo := strings.Contains(err.Error(), "not a git repository")
			if slices.Contains(kinds, KindSysTmp) {
				if noRepo {
					bare = true
				} else {
					c.Warnings = append(c.Warnings, "system temp dir not checked: "+err.Error())
				}
			}
			if slices.Contains(kinds, KindTmp) {
				c.Warnings = append(c.Warnings, "temp root not checked: "+err.Error())
			}
			// A project dir that is no git repo has no checkouts to count.
			if slices.Contains(kinds, KindWorktree) && !noRepo {
				c.Warnings = append(c.Warnings, "worktrees not checked: "+err.Error())
			}
		} else {
			c.CanReapSysTmp = in.Reap != nil && slices.Contains(kinds, KindSysTmp)
			c.CanEndProcesses = slices.Contains(kinds, KindProcess) && ri.processEndError() == nil
		}
	}
	if bare {
		s := &state{in: ri, live: newOwnership(nil, "", "", nil)}
		cands, _ := findSysTmp(ctx, s)
		res.Candidates = append(res.Candidates, cands...)
		res.Warnings = append(res.Warnings, s.warnings...)
	}
	c.Warnings = append(c.Warnings, res.Warnings...)

	// Count what reap's held rules leave free. Capability flags distinguish
	// cleanup commands that can run from candidates available only for listing.
	for _, cd := range res.Candidates {
		if cd.Held != "" {
			continue
		}
		var n *Count
		switch cd.Kind {
		case KindSysTmp:
			n = &c.LeakedTemp
		case KindTmp:
			n = &c.StaleTmp
		case KindWorktree:
			n = &c.Prunable
		case KindProcess:
			n = &c.Orphans
		default:
			continue
		}
		n.N++
		n.Size += cd.Size
	}
	return c
}
