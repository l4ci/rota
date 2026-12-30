package round

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/knowledge"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/shlex"
	"github.com/l4ci/rota/internal/worker"
)

// Wind-down verdicts and slot outcomes.
const (
	VerdictClean        = "clean"
	VerdictVerifyFailed = "verify-failed"
	VerdictHoldsWork    = "holds-work"

	OutcomeParked    = "parked"
	OutcomeRetained  = "retained"
	OutcomeUnchanged = "unchanged"
	// OutcomeReleased: an adopted slot whose PR merged, unregistered.
	OutcomeReleased = "released"
	// OutcomeOpen: an adopted slot whose work is not merged yet.
	OutcomeOpen = "open"
)

// StopVerifyFailed is the autopilot stop reason a red wind-down verify leaves
// behind: only a wind-down that verifies green clears it.
const StopVerifyFailed = "verify-failed"

// AutopilotStop is the autopilot's stop state for one round, held next to the
// round lease. WindDown owns the protocol; the implementation only stores it.
type AutopilotStop interface {
	// Load returns the stop state stored for the round (zero when none).
	Load(commonDir string, round int) (stopped bool, reason string, err error)
	// Set stops or resumes the round's autopilot, recording the reason.
	Set(commonDir string, round int, stopped bool, reason string) error
	// Clear removes the state of a finished round.
	Clear(commonDir string) error
}

// WindDownOpts are the flags of `rota round wind-down`.
type WindDownOpts struct {
	NoVerify bool
	Reverify bool
	// Prune also removes the worktree and branch of a released adopted slot.
	Prune    bool
	Settings roundcfg.Settings
	// BoardErr says why the claim side of a tracker backlog did not open. A nil
	// Board without it is file mode, which has no claims.
	BoardErr error
}

// SlotOutcome is one slot's part of the summary.
type SlotOutcome struct {
	Name, Outcome, Issue, PR string
	Merged                   *bool
	Dirty, Unmerged          []string
}

// WoundDown is what WindDown did.
type WoundDown struct {
	Round         int
	Base, Verdict string
	Slots         []SlotOutcome
	Verified      []string
	VerifySkipped bool
	VerifyReused  *worker.VerifiedBase
	Drift         *int              // nil when the final status read failed
	Lease         *roundlease.Lease // present unless the lease was released
	Retained      bool              // some slot still holds work
	Changed       bool
	Warnings      []string
	VerifyLog     string
	// StopErr joins every autopilot stop-state write that failed: a red verify
	// may then have left the autopilot running.
	StopErr error
}

// Over reports whether the round is finished: the base verified green and no
// slot holds work, so the lease is released. A failed verify or a retained slot
// keeps the round, and everything scoped to it, alive for a retry.
func (r WoundDown) Over() bool { return r.Verdict != VerdictVerifyFailed && !r.Retained }

// WindDown re-verifies the base, parks every roster slot on park/<agent> and
// releases the lease. The order is the point: a failed verify keeps the lease,
// so the repo is never freed while the base is red, and a slot that holds work
// is reported and left alone, never discarded. Parking happens either way.
func (e Env) WindDown(ctx context.Context, root string, be Board, o WindDownOpts) (res WoundDown, err error) {
	cd, err := e.commonDir(ctx, root)
	if err != nil {
		return res, err
	}
	lease, _, held, err := e.Lease.Holds(cd, e.HolderPID, e.getenv())
	if err != nil {
		return res, err
	}
	if held {
		// Tolerant: the strict read below refuses an unreadable registry before
		// anything is parked, after the warnings and the verify have reported.
		e = e.onRoundBase(recordedBase(worker.LoadRegistryTolerant(root), lease))
	}
	res.Base = e.Base
	// Refuse before parking anything: the merge evidence below reads Status.
	if err := e.roundCfgErr(); err != nil {
		return res, err
	}
	if !held {
		return res, &exitcode.Error{Exit: exitcode.ExitResolution, Message: "this process holds no round lease: nothing to wind down", Hint: "run it from the orchestrator that ran rota round start"}
	}
	res.Round = lease.Round
	// An autopilot watch must not assign or merge while the base is being
	// re-verified: stop it first, and settle its state once the outcome is known.
	settle, err := e.stopAutopilot(cd, &res, &err)
	if err != nil {
		return res, err
	}
	defer settle()

	// A landing process outlives the watch that started it. The stop keeps it
	// from starting another merge; the one it runs must land before the base is
	// verified and the slots are parked.
	if e.AwaitLanding != nil {
		note, err := e.AwaitLanding(ctx, cd)
		if err != nil {
			return res, err
		}
		if note != "" {
			res.Warnings = append(res.Warnings, note)
		}
	}

	// What each slot held, before parking clears it.
	before := map[string]SlotOutcome{}
	seen := false // the status read, so an absent external row proves a merge
	if rep, err := e.Status(ctx, root); err == nil {
		for _, r := range rep.Rows {
			so := SlotOutcome{Name: r.Name, Issue: r.Issue, PR: r.PR}
			switch r.PRState {
			case "merged":
				t := true
				so.Merged = &t
			case "open", "closed":
				f := false
				so.Merged = &f
			}
			before[r.Name] = so
		}
		res.Warnings = append(res.Warnings, rep.Warnings...)
		seen = true
	} else {
		res.Warnings = append(res.Warnings, fmt.Sprintf("status before parking: %v", err))
	}

	// Buffered knowledge hits are gitignored, so the tree check cannot see
	// them: name the command that folds each scope's buffer into its tracked
	// sidecar (the fold verb takes one scope at a time).
	if cmds, sidecars := pendingHitFolds(root); len(cmds) > 0 {
		res.Warnings = append(res.Warnings, "knowledge hits are buffered and not yet in the tracked sidecar: run `"+strings.Join(cmds, "`, `")+"`, then commit "+shlex.Join(sidecars)+" (never while a gate runs)")
	}
	if scopes := orphanedHitScopes(root); len(scopes) > 0 {
		res.Warnings = append(res.Warnings, "knowledge hits cannot be folded because these scopes are not registered: "+strings.Join(scopes, ", ")+"; register each repo again or delete its scope directory")
	}

	// Parking drops a slot's claim id, so with a tracker that cannot release it
	// refuse first: the registry is the only record a retry has.
	if o.BoardErr != nil {
		if err := refuseHeldClaims(root, o.Settings.Roster, o.BoardErr); err != nil {
			return res, err
		}
		res.Warnings = append(res.Warnings, fmt.Sprintf("the tracker did not open and no slot holds a claim: %v", o.BoardErr))
	}

	// 1. Re-verify the base in the project root.
	if !o.NoVerify {
		gc := e.Worker.GateConfig(root)
		if !gc.HasVerifyCommands() {
			res.VerifySkipped = true
			res.Warnings = append(res.Warnings, "NO-VERIFY: test.full is empty; the base was NOT checked by a command")
		} else {
			if err := e.requireBase(ctx, root); err != nil {
				return res, err
			}
			var rec worker.VerifiedBase
			match := false
			if !o.Reverify {
				var err error
				rec, match, _, err = worker.MatchVerifiedBase(ctx, e.Git, root, e.Base, gc.Full)
				if err != nil {
					return res, err
				}
			}
			if match {
				res.VerifyReused = &rec
				res.Verified = rec.Commands
				res.Warnings = append(res.Warnings, fmt.Sprintf("VERIFY-REUSED %s — %s verified by %s (%s) at %s", e.Base, rec.Commit, rec.By, rec.Target, rec.At))
			} else {
				vr, err := e.Worker.Verify(ctx, gc, root, root)
				if err != nil {
					return res, err
				}
				if vr.LogPath != "" {
					os.Remove(vr.LogPath)
				}
				for _, c := range vr.Failed {
					res.Warnings = append(res.Warnings, "verify FAILED: "+c)
				}
				if !vr.OK() {
					res.Verdict = VerdictVerifyFailed
				}
				res.Verified = vr.Verified
				res.VerifyLog = strutil.TailLines(vr.Log, 20)
			}
		}
	} else {
		res.VerifySkipped = true
	}

	// 2. Park every registered roster slot.
	w := e.Worker
	want := map[string]bool{}
	for _, n := range o.Settings.Roster {
		want[n] = true
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	for _, s := range reg.Slots() {
		name := s.Name()
		if !want[name] {
			continue
		}
		so := before[name]
		so.Name = name
		park := worker.ParkBranch(name)
		wasParked := s.Branch() == park && s.Task() == ""
		claim := s.ClaimID()
		issue := s.HeldID()
		kind := s.Kind()
		members := s.Bundle() // read before the park unbinds them
		if !wasParked {
			so.Issue = strutil.FirstNonEmpty(so.Issue, issue)
		} else {
			so.Issue = ""
		}
		// End the session before the checkout moves under it, but only for a
		// slot that will park: a slot holding work keeps its session.
		handle := s.Handle()
		sessionKept := false
		if handle != "" {
			if _, cerr := w.ResetTo(root, name, "", park, true); cerr == nil {
				if kerr := w.KillSlot(ctx, root, name); kerr != nil {
					sessionKept = true
					res.Warnings = append(res.Warnings, fmt.Sprintf("SESSION-KEPT %s: session still running (%v)", name, kerr))
				}
			}
		}
		rr, rerr := w.ResetTo(root, name, "", park, false)
		var we *exitcode.Error
		switch {
		case errors.As(rerr, &we) && we.Exit == exitcode.ExitRefused:
			so.Outcome, so.Dirty, so.Unmerged = OutcomeRetained, rr.Dirty, rr.Unmerged
			res.Retained = true
		case rerr != nil:
			return res, rerr
		default:
			so.Outcome = OutcomeParked
			if wasParked {
				so.Outcome = OutcomeUnchanged
			} else {
				res.Changed = true
			}
			// A parked slot has no pane: a handle left behind reads as a
			// dead-tab to reconcile once the tab closes (as reclaim does).
			// A session that could not be killed keeps its handle.
			if err := runSteps(e.giveBackSteps(ctx, slotRelease{
				cause: releaseWindDown, root: root, be: be, slot: name, id: issue,
				members: members, claimID: claim,
				tolerate:   tolerateMissing(&res.Warnings, issue),
				tolerateOf: func(id string) func(string, error) error { return tolerateMissing(&res.Warnings, id) },
				finish: &step{name: "free the slot", do: func() error {
					return freeSlot(root, name, freeSlotOpts{clearHandle: !sessionKept}, stamp.Format(e.Now()))
				}},
			}, &released{})); err != nil {
				return res, err
			}
			if !wasParked {
				pe := ledger.Entry{Kind: ledger.KindPark, Round: res.Round, Issue: so.Issue, Slot: name, PR: so.PR,
					Detail: ledger.ParkDetail(so.Merged)}
				pe.Harness = kind
				e.noteParkRow(ctx, root, pe, func(m string) { res.Warnings = append(res.Warnings, m) })
			}
		}
		res.Slots = append(res.Slots, so)
	}

	// Adopted slots are not parked: one whose PR merged (status reads its PR as merged)
	// is unregistered with its checkout kept, any other stays registered.
	reg, err = worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	for _, s := range reg.Slots() {
		if !s.IsExternal() {
			continue
		}
		name := s.Name()
		so := before[name]
		so.Name, so.Outcome = name, OutcomeOpen
		if m := before[name].Merged; m != nil && *m && seen {
			if err := w.ReleaseExternal(root, name, o.Prune); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("release %s: %v", name, err))
			}
			so.Outcome = OutcomeReleased
			so.Issue = strutil.FirstNonEmpty(so.Issue, s.HeldID())
			t := true
			so.Merged = &t
			res.Changed = true
		}
		res.Slots = append(res.Slots, so)
	}

	if rep, err := e.Status(ctx, root); err == nil {
		drift := len(rep.Findings)
		res.Drift = &drift
	} else {
		res.Warnings = append(res.Warnings, fmt.Sprintf("status after parking: %v; drift is unknown", err))
	}

	// 3. Release the lease only when the base is green and every slot is parked.
	if res.Over() {
		res.Verdict = VerdictClean
		if _, err := e.Lease.Release(cd, e.Lease.Discover(e.HolderPID, e.getenv())); err != nil {
			return res, err
		}
		// The round is over, so its host goes with the lease: the worker verbs
		// read round.dispatch again.
		if err := worker.Update(root, func(doc *worker.Doc) { doc.ClearHost(); doc.ClearRelayLog() }); err != nil {
			return res, err
		}
		res.Changed = true
		return res, nil
	}
	if res.Verdict == "" {
		res.Verdict = VerdictHoldsWork
	}
	l := lease
	res.Lease = &l
	return res, nil
}

// refuseHeldClaims refuses when a slot wind-down would park or unregister
// still records a claim.
func refuseHeldClaims(root string, roster []string, cause error) error {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return err
	}
	var held []string
	for _, s := range reg.Slots() {
		if s.ClaimID() != "" && (s.IsExternal() || slices.Contains(roster, s.Name())) {
			held = append(held, s.Name()+" ("+s.ClaimID()+")")
		}
	}
	if len(held) == 0 {
		return nil
	}
	return &exitcode.Error{Exit: exitcode.ExitUnavailable, Cause: cause,
		Message: fmt.Sprintf("the tracker did not open, so these claims cannot be released: %s: %v", strings.Join(held, ", "), cause),
		Hint:    "nothing was parked and the lease is kept: fix the tracker config (rota doctor), then run rota round wind-down again"}
}

// stopAutopilot stops the round's autopilot for the verify and returns a
// deferred settle on the caller (WindDown's named results): a failed verify
// keeps it stopped whatever else went wrong; a call that did not verify (an
// error, or --no-verify with work held) restores what it found; a green verify
// with work still held resumes it; a finished round clears the state. Write
// failures land in res.StopErr and Warnings, never silently.
func (e Env) stopAutopilot(cd string, res *WoundDown, errp *error) (settle func(), err error) {
	if e.Stop == nil {
		return func() {}, nil
	}
	rnd := res.Round
	priorStopped, priorReason, err := e.Stop.Load(cd, rnd)
	if err != nil {
		return nil, err
	}
	fail := func(err error) {
		if err != nil {
			res.StopErr = errors.Join(res.StopErr, err)
			res.Warnings = append(res.Warnings, "autopilot stop state not written: "+err.Error())
		}
	}
	fail(e.Stop.Set(cd, rnd, true, ""))
	return func() {
		switch {
		case res.Verdict == VerdictVerifyFailed:
			fail(e.Stop.Set(cd, rnd, true, StopVerifyFailed))
		case *errp != nil || (res.VerifySkipped && !res.Over()):
			fail(e.Stop.Set(cd, rnd, priorStopped, priorReason))
		case !res.Over():
			fail(e.Stop.Set(cd, rnd, false, ""))
		default:
			fail(e.Stop.Clear(cd))
		}
	}, nil
}

// requireBase refuses unless the project root is on the base with no tracked
// changes: the verify must read the base, not a half-edited tree.
func (e Env) requireBase(ctx context.Context, root string) error {
	res, err := e.Git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD")
	cur, code := res.Stdout, res.ExitCode
	if err != nil || code != 0 {
		return &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: "git rev-parse failed in " + root}
	}
	if strings.TrimSpace(cur) != e.Base {
		return &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("the project root is on %s, not the base %s", strings.TrimSpace(cur), e.Base),
			Hint: "wind-down verifies the base: check it out in the project root first"}
	}
	res, err = e.Git(ctx, root, "status", "--porcelain", "--untracked-files=no")
	out, code := res.Stdout, res.ExitCode
	if err != nil || code != 0 {
		return &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: "git status failed in " + root}
	}
	if strings.TrimSpace(out) != "" {
		if paths := tierSidecarPaths(root, out); len(paths) > 0 {
			return &exitcode.Error{Exit: exitcode.ExitResolution, Message: "the only uncommitted change is folded knowledge-hit bookkeeping (knowledge-tier.json)",
				Hint: "commit it: git add " + shlex.Join(paths) + " && git commit -m 'Fold knowledge hits'"}
		}
		return &exitcode.Error{Exit: exitcode.ExitResolution, Message: "the project root has uncommitted changes to tracked files", Hint: "commit or stash them: wind-down verifies the base as it is"}
	}
	return nil
}

// knowledgeTierPaths uses knowledge's registry-based scope resolution for both
// wind-down hints, rather than imposing another rule on sub-repo names.
func knowledgeTierPaths(root string) map[string]string {
	s := knowledge.Store{Root: root, Repos: repos.Paths(root)}
	paths := map[string]string{}
	for _, name := range append([]string{""}, strutil.SortedKeys(s.Repos)...) {
		if path, err := s.TierPath(name); err == nil {
			paths[name] = path
		}
	}
	return paths
}

// tierSidecarPaths returns the paths of a `git status --porcelain` listing
// when every one is a knowledge-tier.json sidecar (bookkeeping `rota knowledge
// tier fold` wrote, which one commit settles), else nil. The hint names these
// paths, so it works in a single-repo project and an umbrella alike.
func tierSidecarPaths(root, porcelain string) []string {
	allowed := map[string]bool{}
	for _, path := range knowledgeTierPaths(root) {
		rel, err := filepath.Rel(root, path)
		if err == nil {
			allowed[filepath.ToSlash(rel)] = true
		}
	}
	var paths []string
	for _, l := range strings.Split(strings.TrimRight(porcelain, "\n"), "\n") {
		if len(l) < 4 {
			return nil
		}
		path := l[3:]
		if strings.HasPrefix(path, `"`) {
			var err error
			path, err = strconv.Unquote(path)
			if err != nil {
				return nil
			}
		}
		if !allowed[path] {
			return nil
		}
		paths = append(paths, path)
	}
	return paths
}

// pendingHitFolds returns one `rota knowledge tier fold` command per scope
// under root's .rota whose knowledge-hits.jsonl holds buffered hits: the bare
// verb for the root scope, --repo <name> for an umbrella sub-repo. The second
// result is the sidecar each fold writes, root-relative, in the same order.
func pendingHitFolds(root string) (cmds, sidecars []string) {
	nonEmpty := func(f string) bool {
		fi, err := os.Stat(f)
		return err == nil && fi.Size() > 0
	}
	paths := knowledgeTierPaths(root)
	for _, name := range strutil.SortedKeys(paths) {
		path := paths[name]
		if nonEmpty(filepath.Join(filepath.Dir(path), rotatree.KnowledgeHits)) {
			cmd := "rota knowledge tier fold"
			if name != "" {
				cmd = "rota --repo " + shlex.Quote(name) + " knowledge tier fold"
			}
			cmds = append(cmds, cmd)
			rel, _ := filepath.Rel(root, path)
			sidecars = append(sidecars, filepath.ToSlash(rel))
		}
	}
	return cmds, sidecars
}

// orphanedHitScopes names unregistered scope directories that still hold hits.
// Count non-blank buffer lines without interpreting the hit format, so malformed
// records also stay visible. This inspection never folds or deletes anything.
func orphanedHitScopes(root string) []string {
	known := knowledgeTierPaths(root)
	var scopes []string
	for _, dir := range fsio.GlobDir(rotatree.File(root, rotatree.KnowledgeDir), "*") {
		name := filepath.Base(dir)
		if _, ok := known[name]; ok || !fsio.IsDir(dir) {
			continue
		}
		count := 0
		_, err := fsio.ReadLines(filepath.Join(dir, rotatree.KnowledgeHits), fsio.Strict, func([]byte) error {
			count++
			return nil
		})
		path := shlex.Quote(rotatree.Rel(rotatree.KnowledgeDir, name))
		switch {
		case os.IsNotExist(err):
			continue
		case err != nil:
			scopes = append(scopes, fmt.Sprintf("%s (hit count unavailable: %v)", path, err))
		case count > 0:
			scopes = append(scopes, fmt.Sprintf("%s (%d buffered hit(s))", path, count))
		}
	}
	return scopes
}
