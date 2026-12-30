package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/stamp"
)

// BaseRecoveryHint names the supported recovery paths for a held base.
const BaseRecoveryHint = "land a verified repair, rerun rota round verify-base, or clear the freeze with rota round freeze --clear --reason <text>"

func acceptedBaseCheck(verdict string) bool {
	return verdict == "green" || verdict == "flake" || verdict == "green-excluded" || verdict == "flake-excluded"
}

// smallSince derives the count from ledger order or the verified commit's
// first-parent history. Registry timestamps have only second precision.
func smallSince(entries []ledger.Entry, anchor baseAnchor) int {
	n := 0
	for i, row := range entries {
		if i < anchor.start || row.Kind != ledger.KindGate || row.Verdict() != "pass" || row.Tier() != string(change.TierSmall) {
			continue
		}
		if anchor.covered[row.MergeCommit()] {
			continue
		}
		n++
	}
	return n
}

type baseAnchor struct {
	At      time.Time // display metadata only; never orders landings
	SHA     string
	start   int             // first ledger row after an anchor found in the log
	covered map[string]bool // known landed commits already covered by an unlogged anchor
}

// firstParentHistory identifies commits on sha's first-parent line, including sha.
func (e Env) firstParentHistory(ctx context.Context, root, sha string) (map[string]bool, error) {
	out, code := e.runGit(ctx, root, "rev-list", "--first-parent", "--end-of-options", sha)
	if code != 0 {
		return nil, fmt.Errorf("cannot read first-parent history of %s", sha)
	}
	history := map[string]bool{}
	for _, commit := range strings.Fields(out) {
		history[commit] = true
	}
	return history, nil
}

func (e Env) baseAnchor(ctx context.Context, root, base string, entries []ledger.Entry) (baseAnchor, error) {
	a, err := e.readBaseAnchor(ctx, root, base, entries)
	if ctx.Err() != nil {
		return baseAnchor{}, ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return baseAnchor{}, err
	}
	if err != nil {
		return e.unanchoredBase(ctx, root, base, entries)
	}
	return a, nil
}

func (e Env) readBaseAnchor(ctx context.Context, root, base string, entries []ledger.Entry) (baseAnchor, error) {
	a := baseAnchor{}
	p, err := verifiedBasePath(ctx, e.Git, root)
	if err != nil {
		return a, err
	}
	records, _, err := fsio.ReadJSON[map[string]VerifiedBase](p)
	if err != nil && !errors.Is(err, fsio.ErrUnreadable) {
		return a, err
	}
	rec := records[base]
	recorded := rec.Base == base && rec.Commit != "" && rec.Tree != "" && rec.By != "" && len(rec.Commands) > 0 && rec.CommandsHash == commandsHash(rec.Commands)
	recAt, atErr := stamp.Parse(rec.At)
	recorded = recorded && atErr == nil
	// Git owns abbreviation resolution; string prefixes cannot distinguish
	// a unique short SHA from an ambiguous one.
	canonical := func(sha string) (string, error) {
		commit, code := e.runGit(ctx, root, "rev-parse", "--verify", "--end-of-options", sha+"^{commit}")
		if code != 0 {
			return "", fmt.Errorf("cannot resolve landing anchor commit %s", sha)
		}
		return commit, nil
	}
	if recorded {
		rec.Commit, err = canonical(rec.Commit)
		if err != nil {
			return a, err
		}
	}
	// Base-check rows share the project's one-count convention. Their append
	// order, rather than their wall-clock stamps, determines the latest check.
	for i, row := range entries {
		if row.Kind == ledger.KindBaseCheck && row.Base() == base && acceptedBaseCheck(row.Verdict()) && row.GateSHA() != "" {
			a = baseAnchor{At: row.TS, SHA: row.GateSHA(), start: i + 1}
		}
	}
	if a.SHA != "" {
		a.SHA, err = canonical(a.SHA)
		if err != nil {
			return a, err
		}
	}
	if recorded {
		useRecord := a.SHA == ""
		if a.SHA != "" && a.SHA != rec.Commit {
			history, err := e.firstParentHistory(ctx, root, rec.Commit)
			if err != nil {
				return a, err
			}
			useRecord = history[a.SHA]
			if !useRecord {
				checked, err := e.firstParentHistory(ctx, root, a.SHA)
				if err != nil {
					return a, err
				}
				if !checked[rec.Commit] {
					return a, fmt.Errorf("verified base and base-check anchors have divergent first-parent histories")
				}
			}
		}
		if useRecord {
			a = baseAnchor{At: recAt, SHA: rec.Commit}
			located := false
			aliases := map[string]string{}
			for i := len(entries) - 1; i >= 0; i-- {
				row := entries[i]
				if row.Kind != ledger.KindGate || row.Verdict() != "pass" || row.MergeCommit() == "" {
					continue
				}
				resolved, resolveErr := canonical(row.MergeCommit())
				// An unavailable historical merge remains conservative evidence
				// for a due check; it must not prevent current recovery.
				if resolveErr != nil {
					continue
				}
				aliases[row.MergeCommit()] = resolved
				if resolved == rec.Commit {
					a.start, located = i+1, true
					break
				}
			}
			if !located {
				// Without an exact ledger position, known ancestor merges are covered.
				// Legacy rows without mergeCommit count conservatively: one redundant
				// check is preferable to silently skipping a required check.
				a.covered, err = e.firstParentHistory(ctx, root, rec.Commit)
				if err != nil {
					return a, err
				}
				for alias, commit := range aliases {
					if a.covered[commit] {
						a.covered[alias] = true
					}
				}
			}
		}
	}
	if a.SHA != "" {
		current, err := e.baseFirstParentHistory(ctx, root, base)
		if err != nil {
			return a, err
		}
		if !current[a.SHA] {
			return a, fmt.Errorf("anchor is outside the base first-parent history")
		}
		return a, nil
	}
	return e.unanchoredBase(ctx, root, base, entries)
}

func (e Env) baseFirstParentHistory(ctx context.Context, root, base string) (map[string]bool, error) {
	ref := base
	if remote, err := e.Remote(root); err == nil {
		if _, code := e.runGit(ctx, root, "rev-parse", "--verify", "--end-of-options", remote+"/"+base+"^{commit}"); code == 0 {
			ref = remote + "/" + base
		}
	}
	return e.firstParentHistory(ctx, root, ref)
}

// Invalid optional evidence loses its optimization, never the recovery path.
func (e Env) unanchoredBase(ctx context.Context, root, base string, entries []ledger.Entry) (baseAnchor, error) {
	history, err := e.baseFirstParentHistory(ctx, root, base)
	if ctx.Err() != nil {
		return baseAnchor{}, ctx.Err()
	}
	if err != nil {
		return baseAnchor{}, nil
	}
	for _, row := range entries {
		if ctx.Err() != nil {
			return baseAnchor{}, ctx.Err()
		}
		if row.Kind == ledger.KindGate && row.Verdict() == "pass" && row.Tier() == string(change.TierSmall) && row.MergeCommit() != "" {
			sha, code := e.runGit(ctx, root, "rev-parse", "--verify", "--end-of-options", row.MergeCommit()+"^1")
			if code == 0 && history[sha] {
				return baseAnchor{SHA: sha}, nil
			}
		}
	}
	if ctx.Err() != nil {
		return baseAnchor{}, ctx.Err()
	}
	return baseAnchor{}, nil
}

// BaseCheckOpts pins the base branch and exact commit to verify.
type BaseCheckOpts struct{ Base, BaseSHA string }

// BaseCheck reports the base verification, and the count before this check.
type BaseCheck struct {
	Verdict, Commit, Culprit, By string
	CulpritCommit                string
	SkipReason                   string
	Excluded                     bool
	Failed                       []string
	Count                        int
	Changed                      bool
}

// VerifyBase resolves the remote base when present and holds the landing lock
// while checking it. BaseCheck itself is shared with callers already holding it.
func (e Env) VerifyBase(ctx context.Context, root string, o BaseCheckOpts) (res BaseCheck, err error) {
	e = e.WithDefaults().withContext(ctx)
	err = e.withLandLock(ctx, root, unscopedLandHolder("verify-base"), func(bool) error {
		ref := o.Base
		remote, err := e.Remote(root)
		if err != nil {
			return err
		}
		exists, err := e.remoteExists(ctx, root, remote)
		if err != nil {
			return err
		}
		if exists {
			if _, code := e.runGit(ctx, root, "fetch", remote, o.Base); code != 0 {
				return fmt.Errorf("cannot fetch base %s", o.Base)
			}
			ref = remote + "/" + o.Base
		}
		sha, code := e.runGit(ctx, root, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
		if code != 0 {
			return fail(exitcode.ExitResolution, "cannot resolve base "+o.Base)
		}
		o.BaseSHA = sha
		res, err = e.BaseCheck(ctx, root, o)
		return err
	})
	return res, err
}

// BaseCheck runs test.full on the pinned base in one scratch worktree. The
// caller holds the land lock. Cancellation never writes verification evidence.
func (e Env) BaseCheck(ctx context.Context, root string, o BaseCheckOpts) (BaseCheck, error) {
	e = e.WithDefaults().withContext(ctx)
	res := BaseCheck{Commit: o.BaseSHA}
	cfg := e.GateConfig(root)
	if config.String(e.Config(root), "test.fullWhere") == WhereCI {
		res.Verdict, res.SkipReason = "skipped", "test.fullWhere ci"
		return res, nil
	}
	if err := cfg.TestsErr(); err != nil {
		return res, err
	}
	if _, err := cfg.Where(); err != nil {
		return res, err
	}
	if len(cfg.Full) == 0 {
		res.Verdict, res.SkipReason = "skipped", "test.full empty"
		return res, nil
	}
	entries, err := ledger.Load(root)
	if err != nil {
		return res, err
	}
	anchor, err := e.baseAnchor(ctx, root, o.Base, entries)
	if err != nil {
		return res, err
	}
	res.Count = smallSince(entries, anchor)
	top, dir, cleanup, err := e.scratchTree(ctx, root, o.BaseSHA, "rota-train-")
	if err != nil {
		return res, err
	}
	defer cleanup()
	rec, match, _, err := MatchVerifiedBase(ctx, e.Git, top, o.Base, cfg.Full)
	if err != nil {
		return res, err
	}
	if match {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		frozen, err := landfreeze.Load(ctx, e.Git, top)
		if err != nil {
			return res, err
		}
		if err := e.clearVerifiedFreeze(ctx, top, o.Base); err != nil {
			return res, err
		}
		res.Changed = frozen.Binds(o.Base) || frozen != nil && frozen.Base == o.Base && frozen.BaseCheckOverride
		res.Verdict, res.By = "reused", rec.By
		return res, nil
	}
	vr, err := e.Verify(ctx, cfg, root, dir)
	if vr.LogPath != "" {
		defer os.Remove(vr.LogPath)
	}
	if err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	res.Failed = vr.Failed
	res.Excluded = len(vr.Excluded) > 0
	if !vr.OK() {
		return e.diagnoseBase(ctx, root, top, dir, o, res, anchor, cfg, vr)
	}
	// Excluded failures are useful evidence, but not a clean full verification.
	if len(vr.Excluded) != 0 {
		if err := e.endBaseOverride(ctx, top, o.Base); err != nil {
			return res, err
		}
		e.Ledger().Note(root, ledger.Entry{Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail(o.Base, "green-excluded", o.BaseSHA, cfg.Full)})
		res.Verdict, res.Excluded, res.Changed = "green", true, true
		return res, nil
	}
	tree, code := e.runGit(ctx, top, "rev-parse", "HEAD^{tree}")
	if code != 0 {
		return res, fmt.Errorf("cannot resolve verified base tree")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if err := RecordVerifiedBase(ctx, e.Git, root, VerifiedBase{Base: o.Base, Commit: o.BaseSHA, Tree: tree, By: VerifiedByBase, At: stamp.Format(e.Now()), Commands: cfg.Full}); err != nil {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		fmt.Fprintln(e.Stderr, verifiedBaseNotSaved(err))
	}
	res.Changed = true
	if err := e.clearVerifiedFreeze(ctx, top, o.Base); err != nil {
		return res, err
	}
	e.Ledger().Note(root, ledger.Entry{Kind: ledger.KindBaseCheck, Detail: ledger.BaseCheckDetail(o.Base, "green", o.BaseSHA, cfg.Full)})
	res.Verdict = "green"
	return res, nil
}

// baseDue derives a threshold decision without maintaining a separate counter.
func (e Env) baseDue(ctx context.Context, root, base string, adding int) (count int, due bool, err error) {
	e = e.WithDefaults()
	every, err := e.GateConfig(root).BaseEvery()
	if err != nil || every == 0 {
		return 0, false, err
	}
	entries, err := ledger.Load(root)
	if err != nil {
		return 0, false, err
	}
	anchor, err := e.baseAnchor(ctx, root, base, entries)
	if err != nil {
		return 0, false, err
	}
	count = smallSince(entries, anchor)
	return count, count+adding > every, nil
}

// checkDueBase is shared by the gate and train, both under the landing lock.
func (e Env) checkDueBase(ctx context.Context, root, base, sha string, adding int) (BaseCheck, []string, error) {
	e = e.WithDefaults().withContext(ctx)
	cfg := e.GateConfig(root)
	every, err := cfg.BaseEvery()
	if err != nil || every == 0 {
		return BaseCheck{}, nil, err
	}
	skip := ""
	if config.String(e.Config(root), "test.fullWhere") == WhereCI {
		skip = "test.fullWhere ci"
	} else {
		if err := cfg.TestsErr(); err != nil {
			return BaseCheck{}, nil, err
		}
		if len(cfg.Full) == 0 {
			skip = "test.full empty"
		}
	}
	if skip != "" {
		return BaseCheck{Verdict: "skipped", SkipReason: skip}, []string{"BASE-DUE skipped — " + skip}, nil
	}

	project, found, err := (git.Repo{Dir: root, Runner: e.Git}).Base(ctx, e.GateConfig(root).BaseBranch)
	if err != nil {
		return BaseCheck{}, nil, err
	}
	if !found || base != project {
		return BaseCheck{}, nil, nil
	}
	frozen, err := landfreeze.Load(ctx, e.Git, root)
	if err != nil {
		return BaseCheck{}, nil, err
	}
	if frozen != nil && !frozen.Active && frozen.Base == base && frozen.BaseCheckOverride {
		return BaseCheck{}, []string{"BASE-DUE skipped — manual landing override"}, nil
	}
	count, due, err := e.baseDue(ctx, root, base, adding)
	if err != nil || !due {
		return BaseCheck{}, nil, err
	}

	entries, err := ledger.Load(root)
	if err != nil {
		return BaseCheck{}, nil, err
	}
	anchor, err := e.baseAnchor(ctx, root, base, entries)
	if err != nil {
		return BaseCheck{}, nil, err
	}
	since := anchor.SHA
	if len(since) > 7 {
		since = since[:7]
	}
	if since == "" {
		since = "no anchor"
	}
	notes := []string{fmt.Sprintf("BASE-DUE %s — %d small-tier landings since %s; running test.full on the base first", base, count, since)}
	checked, err := e.BaseCheck(ctx, root, BaseCheckOpts{Base: base, BaseSHA: sha})
	if err != nil {
		return checked, notes, err
	}
	return checked, append(notes, checked.Line()), nil
}

func (runner gateRun) stepBaseDue(result landing.GateResult, target GateTarget, forged gateForgeResult, refs gateRefsResult, verified string) (struct{}, landing.GateResult, bool, error) {
	g := runner.operation(result, target, forged)
	finish := func(done bool, err error) (struct{}, landing.GateResult, bool, error) {
		return struct{}{}, *g.res, done, err
	}
	if g.o.CheckOnly || skipsGateVerify(g.o) || g.o.HoldsLandLock {
		return finish(false, nil)
	}
	every, err := g.in.cfg.BaseEvery()
	if err != nil {
		return finish(true, err)
	}
	if every == 0 {
		return finish(false, nil)
	}
	// The freeze gate already admitted this target as a designated repair.
	// Its merged tree must run the full tiers; checking the still-broken base
	// first would prevent that repair from ever reaching verification.
	if g.e.repairNeedsFullTiers(g.ctx, g.root, g.o.Base) {
		return finish(false, nil)
	}
	adding := 0
	if tier := g.classify(refs.base + "..." + verified); tier.Tier == change.TierSmall {
		adding = 1
	}
	sha, code := g.git(g.root, "rev-parse", refs.base)
	if code != 0 {
		return finish(g.broke("cannot resolve base for periodic verification"))
	}
	checked, notes, err := g.e.checkDueBase(g.ctx, g.root, g.o.Base, sha, adding)
	g.res.Notes = append(g.res.Notes, notes...)
	if err != nil {
		if g.ctx.Err() != nil {
			return finish(true, g.ctx.Err())
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return finish(true, err)
		}
		g.verdict(landing.GateBaseDue, "BASE-CHECK unavailable — "+err.Error(), BaseRecoveryHint)
		return finish(true, nil)
	}
	if checked.Verdict == "red" {
		g.verdict(landing.GateBaseDue, checked.Line(), BaseRecoveryHint)
		return finish(true, nil)
	}
	return finish(false, nil)
}
