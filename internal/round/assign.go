package round

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/marker"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/skills"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/version"
	"github.com/l4ci/rota/internal/worker"
)

// Board is the backlog an assignment reads and marks. Every backend claims and
// sets state (backlog.Backend embeds backlog.Workflow), so any backend is one.
type Board = backlog.Backend

// statusOf reads an item's status through the backend's ItemTracker. A backend
// without one (file mode) answers with the issue-only refusal, which the
// callers already treat as "no claims to read".
func statusOf(be backlog.Backend, ref string) (*backlog.Status, error) {
	it, err := backlog.ItemTrackerOf(be, "item show", backlog.FileShowHint)
	if err != nil {
		return nil, err
	}
	return it.Status(ref)
}

// forgeOn says whether a round can read labels and PRs for be's items: the
// backend must carry them and a forge client must be configured.
func (e Env) forgeOn(be backlog.Backend) bool {
	return e.Forge != nil && be.Capabilities().Forge
}

// BlockedError is an assignment refused before anything was marked or sent.
type BlockedError struct {
	By        string
	Msg       string
	Readiness *Readiness
	// Batch and Open are set for blockedby.Batch: round.batch and the items open.
	Batch, Open int
}

func (e *BlockedError) Error() string { return e.Msg }

// AssignOpts are the flags of `rota round assign`, with the config read.
type AssignOpts struct {
	ReclaimStale string // exact stale holder approved by the maintainer
	// TakeOver is --take-over on main: after the maintainer's yes, assign
	// releases the support machine's claims and removes its pin in the claim step.
	TakeOver       bool
	ID             string
	Agent          string
	SettledAnswers string   // settled answers, verbatim; "" for none
	DecisionTopics []string // DECISIONS.md topics to include in full
	Siblings       []string
	CheckOnly      bool
	AcceptOverlap  bool
	// AcceptOpenPR lets a deliberate redo through unless another agent owns the PR head.
	AcceptOpenPR bool
	// AcceptCrossMilestone lets the maintainer assign an issue that depends on another active milestone.
	AcceptCrossMilestone bool
	// AcceptNeedsHuman is the orchestrator's override of the holds that wait on
	// a person or on another PR: needs-human, needs-info and a deferred
	// finding's open source PR. It does not release on-hold.
	AcceptNeedsHuman bool
	// AcceptBatch lets one assignment through a full round.batch.
	AcceptBatch bool
	// Bundle is --bundle: the member issues handed to the slot beside ID, the
	// lead. One branch and one PR close them all.
	Bundle []string
	// Tier, TierReason and Kind are C9: "" means round.tier, no reason, and
	// the slot's recorded kind, else claude.
	Tier, TierReason, Kind string
	// Model is --model: it beats the item's model: label and the tier map.
	Model string
}

// Assigned is what Assign did.
type Assigned struct {
	ID, Type, Agent, Branch string
	Readiness
	Account    string
	Dispatched bool
	// Host, Brief and Worktree are set under solo (C8) in place of a dispatch:
	// the brief to launch the subagent with, and its absolute working directory.
	Host            host.Kind
	Brief, Worktree string
	// Shared is what round.sharedDirs did for the slot on a task dispatch.
	Shared  []worker.SharedDir
	Changed bool
	// Kind, Tier and Model are what the worker starts with; Model is "" when a
	// custom round.commands.claude has no {model} placeholder.
	Kind, Tier, Model, TierReason string
	// KindSource is where Kind came from: --kind, harness label,
	// the first round.harnesses entry, slot or default.
	KindSource string
	// Pick is what the item's labels (or file fields) ask for.
	Pick Pick
	// Placement is the account and harness the worker was put on, with the
	// headroom behind the pick; nil when the project has no pool to balance.
	Placement *Placement
	// SmokeSection is the smoke section number reserved for the worker, 0 for none.
	SmokeSection int
	Warnings     []string
	// Bundle is the member issues the slot holds beside ID, in the order given;
	// Members is each one's readiness.
	Bundle  []string
	Members []Readiness
	// BestOf holds both attempts of a best-of:2 issue; the other fields are
	// the first attempt's.
	BestOf []Assigned
}

// Ready is the lead's readiness and every member's: a bundle is ready as a unit.
func (a Assigned) Ready() bool {
	for _, m := range a.Members {
		if !m.Ready() {
			return false
		}
	}
	return a.Readiness.Ready()
}

// skillInstalls is where rota may have installed skills for the user: HOME and
// every Claude config dir the install verbs write to (worker.SkillClaudeDirs).
type skillInstalls struct {
	home       string
	claudeDirs []string
}

// skillInstalls resolves the installs for the project at root.
func (e Env) skillInstalls(root string) skillInstalls {
	home, dirs, _ := worker.SkillClaudeDirs(e.getenv(), e.Home, e.Config(root))
	return skillInstalls{home, dirs}
}

// briefContract resolves the standing contract path and its warning, or the
// refusal shared by assign, transfer and task-brief recovery.
func (e Env) briefContract(root string, set roundcfg.Settings) (string, string, error) {
	cache := skills.CacheDir(e.getenv())
	path, warning, ok := resolveBrief(root, set, e.skillInstalls(root), cache)
	if !ok {
		return "", "", blocked(blockedby.BriefMissing, "%s", briefMissingMsg(set, cache))
	}
	return path, warning, nil
}

// resolveBrief chooses round.brief, then the checkout copy, installed roots
// and the cache. A missing round.brief under the cache root falls back with a
// warning naming the stale value and the path used; elsewhere it stays a miss.
func resolveBrief(root string, set roundcfg.Settings, inst skillInstalls, cache string) (string, string, bool) {
	configured := ""
	if set.Brief != "" {
		configured = set.Brief
		if !filepath.IsAbs(configured) {
			configured = filepath.Join(root, configured)
		}
		if fi, err := os.Stat(configured); err == nil && !fi.IsDir() {
			return configured, "", true
		}
	} else {
		for _, c := range []string{skills.CheckoutBrief(root), skills.InstalledBrief(inst.home, inst.claudeDirs, root)} {
			if c != "" {
				return c, "", true
			}
		}
	}
	if set.Brief == "" || inCache(configured, cache) {
		if c := skills.ExtractedBrief(version.Get().Version, cache); c != "" {
			if set.Brief == "" {
				return c, "", true
			}
			return c, fmt.Sprintf("round.brief %s is missing (a stale skills cache path); using %s", set.Brief, c), true
		}
	}
	return "", "", false
}

// inCache reports whether p lies under the skills cache root.
func inCache(p, cache string) bool {
	if p == "" || cache == "" {
		return false
	}
	rel, ok := fsio.RelUnderRoot(cache, p)
	return ok && rel != "." // The contract must be a descendant, not the cache root.
}

// briefMissingMsg is the refusal text when no contract was found: it names a
// configured round.brief and the skills cache root to point it into.
func briefMissingMsg(set roundcfg.Settings, cache string) string {
	msg := "the worker contract was not found"
	if set.Brief != "" {
		msg += fmt.Sprintf("; round.brief is %q", set.Brief)
	}
	if cache != "" {
		msg += fmt.Sprintf("; the current skills cache is %s", cache)
	}
	return msg + "; set round.brief to an existing file or unset it"
}

// OpenItems is openItems over the registry on disk, for a caller that holds no
// assignment of its own (the autopilot tick).
func OpenItems(root string, be Board) int {
	return openItems(be, worker.LoadRegistryTolerant(root), "")
}

// heldOf is the items one slot or queued PR holds: the lead, then its bundle
// members, normalised, with no empty id. The one place that says a member is held.
func heldOf(lead string, bundle []string) []string {
	var out []string
	for _, id := range append([]string{lead}, bundle...) {
		if id = worker.NormID(id); id != "" {
			out = append(out, id)
		}
	}
	return out
}

// registryHeld is every item the registry holds, in slot then queue order:
// each slot's lead and bundle members, and each queued PR's.
func registryHeld(reg worker.Registry) []string {
	var out []string
	for _, s := range reg.Slots() {
		out = append(out, heldOf(s.HeldID(), s.Bundle())...)
	}
	for _, q := range reg.PRs() {
		out = append(out, heldOf(queuedIssue(q), q.Bundle)...)
	}
	return out
}

// openItems counts the items other than except that the roster still holds:
// each is assigned (a bundle's members with its lead), or queued as a PR, and
// neither closed (merged) nor handed away (parking and a hand-off to the human
// release the slot). A best-of:2 issue counts once.
func openItems(be Board, reg worker.Registry, except string) int {
	seen := map[string]bool{worker.NormID(except): true}
	n := 0
	for _, id := range registryHeld(reg) {
		if seen[id] {
			continue
		}
		seen[id] = true
		if it, err := be.Get(id); err == nil && it.Closed {
			continue
		}
		n++
	}
	return n
}

func blocked(by, format string, a ...any) *BlockedError {
	return &BlockedError{By: by, Msg: fmt.Sprintf(format, a...)}
}

// refuseWhileGateRuns refuses (blockedBy gate-running) a verb that switches a
// slot worktree's branch while a gate or train holds the land lock for that
// slot. The gate verifies in its own scratch tree, so only the slots it gates
// (worker.LandGate) are at risk: their branch and post-landing bookkeeping
// belong to it. With no slots given, or a landing that cannot be scoped to
// slots, every slot counts as touched.
func (e Env) refuseWhileGateRuns(ctx context.Context, root, verb string, slots ...string) error {
	return e.refuseGate(ctx, root, verb, false, slots...)
}

// refuseGate is refuseWhileGateRuns; unreadableOnly refuses just an unscoped
// landing, for an assign whose PR moves to the review list first.
func (e Env) refuseGate(ctx context.Context, root, verb string, unreadableOnly bool, slots ...string) error {
	g, err := e.Worker.LandGate(ctx, root)
	if err != nil || !g.Held {
		return err
	}
	if len(slots) > 0 && !g.All && (unreadableOnly || !slices.ContainsFunc(slots, func(s string) bool { return g.Slots[s] })) {
		return nil
	}
	forHolder := ""
	if g.Holder != "" {
		forHolder = " for " + g.Holder
	}
	return blocked(landing.GateRunning, "a gate or train holds the land lock%s and %s would switch a worktree's branch under it: nothing was changed, safe to retry once it exits", forHolder, verb)
}

// gateBlocksSlot says whether a running gate or train blocks assigning to a
// slot, as refuseWhileGateRuns decides it for an assign: nil when no gate holds
// the land lock. Without a forge, or with an unscoped landing, every slot is
// blocked (fail closed).
func (e Env) gateBlocksSlot(ctx context.Context, root string, forge bool) (func(string) bool, error) {
	g, err := e.Worker.LandGate(ctx, root)
	if err != nil || !g.Held {
		return nil, err
	}
	return func(s string) bool { return !forge || g.All || g.Slots[s] }, nil
}

func usage(format string, a ...any) error {
	return &exitcode.Error{Exit: exitcode.ExitUsage, Message: fmt.Sprintf(format, a...)}
}

// checkAgent refuses an --agent that is not on the roster.
func (o AssignOpts) checkAgent(roster []string) error {
	if o.Agent != "" && !slices.Contains(roster, o.Agent) {
		return usage("--agent %s is not in round.roster (%s)", o.Agent, strings.Join(roster, ", "))
	}
	return nil
}

// requireLease refuses unless this process holds the round's lease.
func (e Env) requireLease(ctx context.Context, root string) error {
	_, held, err := e.HeldLease(ctx, root)
	if err != nil {
		return err
	}
	if !held {
		return blocked(blockedby.NoRound, "this process holds no round lease: run rota round start first")
	}
	return nil
}

// Assign checks an item's readiness and, unless CheckOnly, marks it taken and
// hands it to a slot: claim, in-progress state, reset onto
// `<agent>/<issue>-<slug>`, account, dispatch. Each step is skipped when
// already done, so repeating the call resumes it. A failure before dispatch
// undoes the claim and state; a failure at or after dispatch keeps them,
// because the pane may already hold the brief. An issue labelled best-of:2
// goes to two slots at once (assignBestOf).
func (e Env) Assign(ctx context.Context, root string, be Board, o AssignOpts) (res Assigned, err error) {
	if err := e.roundCfgErr(); err != nil {
		return res, err
	}
	if _, err := e.remote(root); err != nil {
		return res, blocked(blockedby.Fetch, "%v", err)
	}
	// AnyBase: the item's base is resolved after the claim, so assign admits by
	// repair designation alone (landfreeze.Decide).
	if d := landfreeze.Decide(ctx, e.Git, root, landfreeze.Subject{AnyBase: true, Issue: o.ID}); !d.Admit {
		return res, blocked(blockedby.Freeze, "%s", d.Line)
	}
	for _, id := range o.Bundle {
		if d := landfreeze.Decide(ctx, e.Git, root, landfreeze.Subject{AnyBase: true, Issue: id}); !d.Admit {
			return res, blocked(blockedby.Freeze, "%s; unrelated bundle member %s", d.Line, id)
		}
	}
	it, err := be.Get(o.ID)
	if err != nil {
		return res, readStage("read-issue", err)
	}
	if it.Closed {
		// A refusal, not a missing item: the tick skips a refused item and
		// goes on, where a plain error ends its assign step (#5709).
		return res, blocked(blockedby.ClosedItem, "%s is closed", o.ID)
	}
	if res, done, err := e.assignOrphan(ctx, root, be, o, it); done || err != nil {
		return res, err
	}
	bestOf, err := BestOfOf(be.Capabilities(), *it)
	if err != nil {
		return Assigned{ID: it.ID, Type: it.Type}, err
	}
	if bestOf {
		if len(o.Bundle) > 0 {
			return Assigned{ID: it.ID, Type: it.Type}, blocked(blockedby.Bundle, "%s is labelled %s and cannot lead a bundle", it.ID, BestOfLabel)
		}
		return e.assignBestOf(ctx, root, be, o, it)
	}
	return e.assignOne(ctx, root, be, o, it, nil)
}

// assignRun is what assignOne settled before it marked anything: the slot, the
// resolved worker and the brief. assignSteps turns it into the marks.
type assignRun struct {
	id, agent, branch string
	resuming, queue   bool
	openPR            bool   // an open PR already heads the issue: the slot awaits its own done
	openPRBranch      string // that PR's head branch, "" for none
	kind, kindSource  string
	model, tier       string
	reason            string
	pick              Pick
	decision          string // the item's decision type
	decisions, brief  string
	decisionContext   string
	bo                *bestOfRun
	slot              *worker.Slot
	members           []*backlog.Item // the bundle's, none for one issue
	from              string          // the start point the branch is cut from; "" for the slot's base
	base              string          // the milestone branch the issue targets; "" for the round base
	tag               string          // the issue's milestone tag when it was routed
	placement         *Placement      // where the worker goes; nil with no pool
}

// researchTier is the tier a slot starts on: a research item is reading and
// writing one comment, so it starts on the light tier unless --tier (flagTier)
// says otherwise. Assign and Transfer share it.
func researchTier(be Board, it *backlog.Item, flagTier, tier string) string {
	if dec, _ := DecisionOf(be.Capabilities(), *it); dec == DecisionResearch && flagTier == "" {
		return "light"
	}
	return tier
}

// assignOne is one slot's assignment of it; bo is set for an attempt of a
// best-of:2 issue, and a preflight bo stops it once nothing would refuse. It
// checks the flags, plans the assignment (every refusal comes before a mark)
// and runs the planned steps.
func (e Env) assignOne(ctx context.Context, root string, be Board, o AssignOpts, it *backlog.Item, bo *bestOfRun) (res Assigned, err error) {
	res.ID, res.Type = it.ID, it.Type
	tier, reason, err := o.checkFlags(e.Round)
	if err != nil {
		return res, err
	}
	tier = researchTier(be, it, o.Tier, tier)
	run, stop, err := e.planAssign(ctx, root, be, o, it, bo, tier, reason, &res)
	if err != nil || stop {
		return res, readStage("plan", err)
	}
	// The marks and the dispatch run as compensating steps (saga.go): a
	// failure before dispatch undoes the claim and state; the dispatch itself
	// keeps them, because the pane may already hold the brief.
	rnd := e.currentRound(ctx, root)
	steps, d, err := e.assignSteps(ctx, root, be, o, it, run, rnd, &res)
	if err != nil {
		return res, err
	}
	err = runSteps(steps)
	d.cleanup()
	res.Account, res.Host, res.Brief, res.Worktree, res.Shared = d.Account, d.Host, d.BriefText, d.Worktree, d.Shared
	res.Dispatched = res.Dispatched || d.Dispatched
	res.Changed = res.Changed || d.Changed
	var se *StageError
	var dispatchErr *exitcode.Error
	// A dispatch that fails leaves the assignment resumable: the same command
	// picks up the pending claim and receipt instead of starting a second one.
	if errors.As(err, &se) && se.Stage == "dispatch" && errors.As(err, &dispatchErr) && dispatchErr.Hint == "" {
		dispatchErr.Hint = fmt.Sprintf("the assignment is kept: re-run `rota round assign %s --agent %s` to resume it", run.id, run.agent)
	}
	if errors.As(err, &se) && se.Stage == "dispatch" && errors.As(err, &dispatchErr) && dispatchErr.Exit == exitcode.ExitRetry {
		res.Changed = true
		err = &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: dispatchErr.Message, Hint: dispatchErr.Hint,
			Data: worker.BlockData{BlockedBy: blockedby.Dispatch, Changed: true}, Cause: err}
	}
	if err == nil {
		if lerr := e.recordAssign(ctx, root, run, res); lerr != nil {
			return res, fmt.Errorf("%s is assigned to %s, but the round ledger row was not written: %w", run.id, run.agent, lerr)
		}
	}
	return res, err
}

// recordAssign writes the one ledger row a delivered assignment gets. The slot
// says whether it is still owed: a resumed call may deliver a brief an earlier
// call failed to, or repeat one that was delivered and recorded.
func (e Env) recordAssign(ctx context.Context, root string, run assignRun, res Assigned) error {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return err
	}
	slot := reg.Slot(run.agent)
	if slot == nil || !slot.AssignRowOwed() {
		return nil
	}
	account := res.Account
	if run.resuming { // a resume places nothing: the slot keeps the account of the first call
		account = slot.AccountFor(run.kind)
	}
	if err := e.Worker.Ledger().AppendErr(root, ledger.Entry{Kind: ledger.KindAssign, Issue: run.id, Slot: run.agent, Account: account, Harness: run.kind,
		Detail: ledger.AssignDetail(run.placement.headroomOr(worker.LedgerHeadroom(ctx, e.Worker.Accounts(), root, run.kind, account)), strings.Join(res.Bundle, ","), run.placement.verdict())}); err != nil {
		return err
	}
	return editSlot(root, run.agent, func(s *worker.Slot) error { s.SetAssignRowOwed(false); return nil })
}

// checkFlags validates the flags that need no board or registry and returns the
// tier the worker starts on and its reason.
func (o AssignOpts) checkFlags(set roundcfg.Settings) (tier, reason string, err error) {
	if err := o.checkAgent(set.Roster); err != nil {
		return "", "", err
	}
	if _, err := o.bundleIDs(); err != nil {
		return "", "", err
	}
	if err := CheckWorkerFlags(o.Model, o.Kind); err != nil {
		return "", "", err
	}
	if o.TakeOver && set.Support == "" {
		return "", "", blocked(blockedby.Config, "--take-over takes work back from the support machine, but round.support is empty")
	}
	if o.TakeOver && set.Role == roundcfg.RoleSupport {
		return "", "", blocked(blockedby.Role, "--take-over runs on main: the support machine hands work back with rota round support return")
	}
	tier = o.Tier
	if tier == "" {
		tier = set.Tier
	}
	reason, err = checkTier(set, o.Tier, tier, o.TierReason, true)
	return tier, reason, err
}

// planAssign makes every refusal assign can make before it marks anything and
// fills res as far as it got. stop reports a plan that ends without marks: a
// readiness check (--check-only) or a best-of preflight. Each phase lives in
// its own function (assign_phases.go) and returns its refusals.
func (e Env) planAssign(ctx context.Context, root string, be Board, o AssignOpts, it *backlog.Item, bo *bestOfRun, tier, reason string, res *Assigned) (run assignRun, stop bool, err error) {
	set := e.Round
	id := it.ID

	// 1-2. The lease, the slot and how it takes the issue.
	pl, err := e.placeSlot(ctx, root, be, o, it, res)
	if err != nil {
		return run, false, err
	}
	reg, slot, resuming, queue := pl.reg, pl.slot, pl.resuming, pl.queue
	agent := slot.Name()

	// 3. The bundle.
	res.Branch = worker.BranchName(agent, id, it.Title)
	members, err := e.bundleMembers(be, o, it, slot, resuming, reg)
	if err != nil {
		return run, false, err
	}
	for _, m := range members {
		if why := e.offSite(set.Support, set.Role, set.LegacySupportLabel, *m); why != "" && !(o.TakeOver && e.supportPinnedOnly(*m)) {
			return run, false, blocked(blockedby.Site, "bundle member %s", why)
		}
		res.Bundle = append(res.Bundle, worker.NormID(m.ID))
	}

	// Kind, tier, model, headroom and scope (C9): the shared preflight.
	pf, err := e.preflight(ctx, root, be, preflightIn{Item: it, Settings: set, Tier: tier,
		FlagKind: o.Kind, FlagModel: o.Model, Slot: agent, SlotKind: slot.Kind(), SlotAccount: slot.AccountFor(""), Fixed: bo, Resuming: resuming})
	res.Pick = pf.Pick
	if pf.Kind != "" {
		res.Kind, res.KindSource, res.Tier, res.TierReason = pf.Kind, pf.KindSource, tier, reason
		res.Model = pf.AppliedModel
		res.Placement = pf.Placement
		res.Warnings = append(res.Warnings, pf.Warnings...)
	}
	if err != nil {
		return run, false, err
	}

	open, err := e.checkClaims(ctx, root, be, o, agent, it, members, reg, bo, resuming)
	if err != nil {
		return run, false, err
	}
	hasOpenPR := open.Number != 0

	// 4. Readiness.
	r, memberReadiness, err := e.readinessFor(ctx, root, be, o, it, members, resuming, hasOpenPR)
	res.Readiness, res.Members = r, memberReadiness
	if err != nil {
		return run, false, err
	}
	if o.CheckOnly {
		return run, true, nil
	}
	if blk := readinessRefusal(r, memberReadiness); blk != nil {
		blk.Msg += e.overrideHint(*blk.Readiness)
		return run, false, blk
	}

	// round.batch: a slot resuming its own issue adds nothing to the open count.
	if n := set.Batch; n > 0 && !o.AcceptBatch && !resuming {
		if open := openItems(be, reg, id); open >= n {
			blk := blocked(blockedby.Batch, "%d items are open and round.batch is %d", open, n)
			blk.Batch, blk.Open = n, open
			return run, false, blk
		}
	}

	// A worker that cannot start is refused before anything is marked.
	warns, err := e.deliveryRefusals(ctx, root, pf.Kind, agent, pf.Model, pf.Placement)
	if err != nil {
		return run, false, err
	}
	res.Warnings = append(res.Warnings, warns...)

	// 5. The brief exists before anything is marked.
	brief, briefWarn, err := e.briefContract(root, set)
	if err != nil {
		return run, false, err
	}
	if briefWarn != "" {
		res.Warnings = append(res.Warnings, briefWarn)
	}
	decisionContext := slot.BriefDecisionContext()
	if !resuming || len(o.DecisionTopics) > 0 {
		if decisionContext, err = decisionBriefContext(root, o.DecisionTopics); err != nil {
			return run, false, err
		}
	}
	if bo != nil && bo.preflight {
		return run, true, nil
	}

	// 6. Where the branch starts.
	from, msBase, warns, err := e.startPointFor(ctx, root, be, it, slot, res.Branch, resuming)
	res.Warnings = append(res.Warnings, warns...)
	if err != nil {
		return run, false, err
	}
	if !resuming { // a resumed slot keeps the branch it has
		if err := e.absentRefusal(ctx, root, be, slot, from, append([]string{id}, res.Bundle...)); err != nil {
			return run, false, err
		}
	}

	res.SmokeSection, err = e.reserveSmokeSection(ctx, root, be, reg, set.SmokeDir, set.Roster, id, agent)
	if err != nil {
		return run, false, err
	}
	return assignRun{id: id, agent: agent, branch: res.Branch, resuming: resuming, queue: queue,
		kind: pf.Kind, kindSource: pf.KindSource, model: pf.Model, tier: tier, reason: reason,
		pick: pf.Pick, decision: pf.Decision, decisions: o.SettledAnswers, brief: brief, decisionContext: decisionContext, bo: bo, slot: slot, members: members, from: from, base: msBase, tag: it.Fields.Get("milestone"), placement: pf.Placement, openPR: hasOpenPR, openPRBranch: open.Branch}, false, nil
}

// notReadyBy is the blockedBy of a failed readiness: overlap when only the
// overlap check failed, else not ready.
func notReadyBy(r Readiness) string {
	overlapFailed := false
	for _, check := range r.Checks {
		if check.OK {
			continue
		}
		if check.Name != CheckOverlap {
			return blockedby.NotReady
		}
		overlapFailed = true
	}
	if overlapFailed {
		return blockedby.Overlap
	}
	return blockedby.NotReady
}

// bundleIDs is the --bundle members, normalized. A member that repeats or is
// the lead is a usage error.
func (o AssignOpts) bundleIDs() ([]string, error) {
	lead := worker.NormID(o.ID)
	var out []string
	for _, m := range o.Bundle {
		m = worker.NormID(m)
		if m == "" {
			continue
		}
		if m == lead || slices.Contains(out, m) {
			return nil, usage("--bundle names %s twice: each member once, and not the lead", tracker.RefOf(m))
		}
		out = append(out, m)
	}
	return out, nil
}

// bundleText is a bundle as "(+a, +b)", "no bundle" for none.
func bundleText(ids []string) string {
	if len(ids) == 0 {
		return "no bundle"
	}
	return "bundle (+" + strings.Join(ids, ", +") + ")"
}

// bundleMembers settles the members of an assignment before anything is marked
// and refuses (blockedby.Bundle, blockedby.Claimed) a bundle that cannot be built: too
// many members, a member that is closed, best-of:2, a pending decision or held by another slot or
// queued PR. A slot resuming its lead keeps its recorded bundle and refuses a
// different one. None for a single issue.
func (e Env) bundleMembers(be Board, o AssignOpts, lead *backlog.Item, slot *worker.Slot, resuming bool, reg worker.Registry) ([]*backlog.Item, error) {
	ids, err := o.bundleIDs()
	if err != nil {
		return nil, err
	}
	if resuming {
		rec := slot.Bundle()
		if len(ids) == 0 {
			ids = rec
		} else if !sameSet(ids, rec) {
			return nil, blocked(blockedby.Bundle, "slot %s already holds %s with %s; a member leaves only by `rota round transfer <member> --to human`", slot.Name(), lead.ID, bundleText(rec))
		}
	} else if n := e.Round.BundleMax; n > 0 && len(ids) > n {
		return nil, blocked(blockedby.Bundle, "%d members is more than round.bundleMax %d", len(ids), n)
	}
	var out []*backlog.Item
	for _, id := range ids {
		m, err := be.Get(id)
		if err != nil {
			return nil, fmt.Errorf("bundle member %s: %w", id, err)
		}
		if m.Closed {
			// A member closed since the bundle was assigned has left it.
			if resuming {
				continue
			}
			return nil, blocked(blockedby.Bundle, "bundle member %s is closed", m.ID)
		}
		if bestOf, err := BestOfOf(be.Capabilities(), *m); err != nil {
			return nil, err
		} else if bestOf {
			return nil, blocked(blockedby.Bundle, "bundle member %s is labelled %s and cannot be bundled", m.ID, BestOfLabel)
		}
		if dec, err := DecisionOf(be.Capabilities(), *m); err != nil {
			return nil, err
		} else if dec != "" {
			return nil, blocked(blockedby.HumanDecision, "bundle member %s carries decision:%s and cannot be bundled: a decision item is not built by a worker", m.ID, dec)
		}
		opts := worker.HolderOpts{Lead: true}
		if resuming {
			opts.Skip = slot.Name()
		}
		if hs, hq := reg.BundleHolder(id, opts); hs != nil || hq != nil {
			who := "the queued PR of "
			if hs != nil {
				who = "slot " + hs.Name()
			} else {
				who += hq.From
			}
			return nil, blocked(blockedby.Claimed, "bundle member %s is already held by %s", m.ID, who)
		}
		out = append(out, m)
	}
	return out, nil
}

// sameSet reports whether a and b hold the same ids, in any order.
func sameSet(a, b []string) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(x string) bool { return !slices.Contains(b, x) })
}

// assignSteps is the assignment as steps for runSteps, with the delivery that
// carries the dispatch (its cleanup is the caller's). res.Branch, Model and
// SmokeSection are the plan's, and the steps fill res.Changed.
func (e Env) assignSteps(ctx context.Context, root string, be Board, o AssignOpts, it *backlog.Item, run assignRun, rnd int, res *Assigned) ([]step, *delivery, error) {
	id, agent, slot, bo := run.id, run.agent, run.slot, run.bo
	resuming := run.resuming
	claimID := marker.ClaimID(agent, rnd)
	if c := slot.ClaimID(); resuming && c != "" {
		// The claim the earlier attempt wrote, whatever round it was in.
		claimID = c
	}
	// The holder resuming its own issue keeps its attempt: the brief already in
	// its pane names it. Any other assignment is a new attempt.
	attempt, attemptBase := "", ""
	if resuming {
		attempt, attemptBase = slot.Attempt(), slot.AttemptBase()
	} else {
		// Work already on the branch (a handed-back issue) is an earlier attempt's.
		// Read before the slot is reset onto the branch, which cuts a missing one
		// from the base.
		attemptBase = e.branchTip(ctx, root, res.Branch)
		if pb := run.openPRBranch; pb != "" && pb != res.Branch {
			// A redo of an open PR on another branch (--accept-open-pr): the
			// commits it had at assign time are the earlier attempt's.
			if tip := e.branchTip(ctx, root, pb); tip != "" {
				attemptBase = tip
			}
		}
		if hb := e.latestHandoffBranch(ctx, root, be, id); hb != "" {
			// The brief sends the worker to the handed-back branch: its commits
			// reach the new branch with the earlier attempt's trailers.
			attemptBase = e.branchTip(ctx, root, hb)
		}
	}
	minted := attempt == ""
	if minted {
		attempt = worker.NewAttempt()
	}
	var findingStart *int
	if _, ok := be.(backlog.ClaimFindingReader); !ok && !resuming && run.decision == DecisionResearch {
		cs, err := be.Comments(id, "")
		if err != nil {
			return nil, nil, fmt.Errorf("read assignment boundary of %s: %w", id, err)
		}
		n := len(cs)
		findingStart = &n
	}
	holders := 1
	if bo != nil {
		holders = 2
	}
	var reclaim func() error
	if o.ReclaimStale != "" || o.TakeOver {
		reclaim = func() error {
			if o.ReclaimStale != "" {
				if err := e.checkStaleClaim(ctx, root, be, it.IssueKey(), o.ReclaimStale); err != nil {
					return err
				}
				if err := e.reclaimLeavesRoom(ctx, root, be, it.IssueKey(), o.ReclaimStale, claimID, o.TakeOver); err != nil {
					return err
				}
				if _, err := be.Release(id, o.ReclaimStale); err != nil {
					return err
				}
			}
			if o.TakeOver {
				return e.releaseSupportClaims(be, id, claimID)
			}
			return nil
		}
	}
	var mine ownership
	steps := []step{
		{name: "queue the slot's PR", skip: func() bool { return !run.queue }, do: func() error {
			return wrap(e.queuePR(ctx, root, be, agent))
		}},
		claimStep(be, id, claimID, holders, resuming, &mine, func() error {
			// Only a binding this assign made: a slot another assign filled first
			// (reserveStep refused us) keeps its worker.
			if !resuming && !mine.reserved {
				return nil
			}
			return editSlot(root, agent, func(s *worker.Slot) error {
				if worker.NormID(s.Task()) == worker.NormID(id) {
					s.Unbind()
				}
				return nil
			})
		}, reclaim),
		reserveStep(root, agent, id, resuming, &mine),
		stateStep(root, be, id, agent, resuming, &res.Changed),
	}
	afterClaim := 3
	supportPull := e.Round.Role == roundcfg.RoleSupport && e.Round.Support != ""
	if supportPull {
		steps = slices.Insert(steps, afterClaim, e.supportPinStep(ctx, be, it))
		afterClaim++
	}
	if o.TakeOver {
		steps = slices.Insert(steps, afterClaim, e.takeOverPinStep(ctx, be, it))
		afterClaim++
	}
	if o.AcceptNeedsHuman { // after the in-progress mark at afterClaim
		steps = slices.Insert(steps, afterClaim+1, e.clearNeedsHumanStep(ctx, be, append([]*backlog.Item{it}, run.members...)))
	}

	// A bundle's members are claimed and marked like the lead, each with its own
	// undo; a resume finds them done.
	for _, m := range run.members {
		var memberReclaim func() error
		if o.TakeOver {
			memberReclaim = func() error { return e.releaseSupportClaims(be, m.ID, claimID) }
		}
		claim := claimStep(be, m.ID, claimID, 1, resuming, &mine, func() error { return nil }, memberReclaim)
		claim.name, claim.skip = "claim "+m.ID, func() bool { return resuming }
		state := stateStep(root, be, m.ID, agent, resuming, new(bool))
		state.name = "in-progress " + m.ID
		steps = append(steps, claim)
		if o.TakeOver {
			steps = append(steps, e.takeOverPinStep(ctx, be, m))
		}
		if supportPull {
			steps = append(steps, e.supportPinStep(ctx, be, m))
		}
		steps = append(steps, state)
	}
	steps = append(steps, []step{
		// 7. The slot onto its issue branch.
		{name: "reset the slot onto its branch", do: func() error {
			if err := e.cutOnRoute(ctx, root, agent, id, res.Branch, run.base, run.tag, run.from); err != nil {
				var we *exitcode.Error
				if errors.As(err, &we) && we.Exit == exitcode.ExitRefused {
					return blocked(blockedby.SlotBusy, "%s", we.Message)
				}
				return err
			}
			return nil
		}},
		{name: "bind the slot", do: func() error {
			if err := editSlot(root, agent, func(s *worker.Slot) error {
				s.Bind(worker.Binding{Task: id, ClaimID: claimID, Kind: run.kind, KindSource: run.kindSource, Tier: run.tier, Model: res.Model, TierReason: run.reason, SmokeSection: res.SmokeSection, Attempt: attempt, AttemptBase: attemptBase, Bundle: res.Bundle})
				if findingStart != nil {
					s.SetFindingStart(*findingStart)
				}
				s.SetBriefContext(run.decisions, o.Siblings)
				s.SetBriefDecisionContext(run.decisionContext)
				s.SetAwaitingDone(run.openPR)
				if minted {
					s.SetAssignRowOwed(true)
				}
				return nil
			}); err != nil {
				return err
			}
			if bo == nil {
				// Assigned singly: a best-of record left from an earlier run
				// would have the gate refuse this issue's PR.
				return worker.ClearBestOf(root, id)
			}
			return nil
		}},
		e.startClockStep(root, id),
	}...)
	// What the item delivers decides the brief; a failed mint lookup stops here.
	deliver, err := e.Deliverable(ctx, root, be, it)
	if err != nil {
		return nil, nil, err
	}
	set := e.Round
	d := &delivery{Slot: agent, Task: id, Branch: func() string { return res.Branch }, Kind: run.kind, Model: res.Model, Placement: run.placement, Round: rnd,
		Brief: func() string {
			return e.taskBrief(ctx, root, be, taskBriefSpec{agent: agent, id: id, branch: res.Branch, contract: run.brief,
				decisions: run.decisions, decisionContext: run.decisionContext, siblings: o.Siblings, bundle: res.Bundle,
				tier: briefFacts{kind: run.kind, tier: run.tier, model: res.Model, reason: run.reason, pick: run.pick, decision: run.decision,
					review: deliver == DeliverReview, smoke: res.SmokeSection, attempt: attempt, base: run.base,
					sibling: bo.otherSlot(), siblingBranch: bo.otherBranch()}.tierBrief(set)})
		}}
	// 8-9. The account, the pointer brief and the hand-off.
	ds, err := d.steps(ctx, e, root)
	if err != nil {
		return nil, d, err
	}
	return append(steps, ds...), d, nil
}

// reserveStep takes the slot after planning: assignment calls it after the
// claim, transfer before moving work. The plan read outside the registry lock,
// so another caller may have filled the slot since. The compare-and-set
// refuses the later writer before it can overwrite the first one's binding.
func reserveStep(root, agent, id string, resuming bool, mine *ownership) step {
	return step{name: "reserve the slot", skip: func() bool { return resuming }, do: func() error {
		held, ok, err := worker.ReserveSlot(root, agent, id)
		if err != nil {
			return err
		}
		mine.reserved = ok
		// A claim id is <agent>@<round>, so an assign that lost the slot to one for
		// the same issue "won" the same idempotent claim: it is the winner's.
		mine.sameIssue = !ok && worker.NormID(held) == worker.NormID(id)
		if !ok {
			return blocked(blockedby.SlotBusy, "slot %s was filled by another caller: it holds %s", agent, held)
		}
		return nil
	}, undo: func() error { return worker.ReleaseReserved(root, agent, id) }}
}

// ownership is what one assign call knows it made, shared by its claim and
// reserve steps so a rollback gives back only that and not a concurrent
// assign's.
type ownership struct {
	reserved  bool // this call took the slot
	sameIssue bool // the slot was lost to another assign of the same issue
}

// claimStep takes the issue's claim, among the first holders open claims (two
// for an attempt of a best-of:2 issue); its undo gives the claim back and
// clears the slot's binding. A lost claim is a refusal and leaves nothing to
// undo.
func claimStep(be Board, id, claimID string, holders int, resuming bool, mine *ownership, unbind func() error, reclaim func() error) step {
	// posted is false when the claim was already open before this call: a claim
	// is idempotent per id, so winning it then proves nothing about ownership and
	// the undo must not release a live claim of another attempt. A resumed call
	// owns what the first one left.
	posted := true
	return step{name: "claim", do: func() error {
		if st, err := statusOf(be, id); err == nil && st != nil && !resuming {
			posted = !slices.Contains(openClaimsOf(st), claimID)
		}
		// Reclaim before claiming: shared claims may still have a free holder slot,
		// so winning a new claim does not prove the approved stale one was released.
		if reclaim != nil {
			if err := reclaim(); err != nil {
				return err
			}
		}
		var (
			won    bool
			holder string
			err    error
		)
		sc, shared := be.(backlog.SharedClaimer)
		switch {
		case holders <= 1:
			won, holder, err = be.Claim(id, claimID)
		case !shared:
			return fmt.Errorf("this backlog cannot hold %d claims on %s", holders, id)
		default:
			won, holder, err = sc.ClaimShared(id, claimID, holders)
		}
		if err != nil {
			return err
		}

		if !won {
			return blocked(blockedby.Claimed, "%s is claimed by %s", id, holder)
		}
		return nil
	}, undo: func() error {
		var errs []error
		if posted && !mine.sameIssue {
			if _, err := be.Release(id, claimID); err != nil {
				errs = append(errs, fmt.Errorf("claim %s not released: %w", claimID, err))
			}
		}
		if err := unbind(); err != nil {
			errs = append(errs, fmt.Errorf("slot not unbound: %w", err))
		}
		return errors.Join(errs...)
	}}
}

// stateStep marks the issue in-progress and records in changed whether that
// moved anything; its undo clears the state again, unless another claim (the
// sibling attempt of a best-of:2 issue) still holds the issue.
func stateStep(root string, be Board, id, slot string, resuming bool, changed *bool) step {
	return step{name: "in-progress", do: func() error {
		c, err := be.SetState(id, "in-progress")
		if err != nil {
			// The write may have landed partly (a label added, the old one
			// not removed): clear it, since a failed step is not undone.
			if _, cerr := be.SetState(id, "none"); cerr != nil {
				return fmt.Errorf("%w (and clearing the state failed: %v)", err, cerr)
			}
			return err
		}
		*changed = c || !resuming
		return nil
	}, undo: func() error {
		*changed = false
		_, err := clearState(root, be, id, slot)
		return err
	}}
}

// clearNeedsHumanStep takes the needs-human label off the issues
// --accept-needs-human assigned over it: the claim taken, a slot holds them and
// the label would leave them waiting on the human (#4528). Its undo puts back
// the labels it removed.
func (e Env) clearNeedsHumanStep(ctx context.Context, be Board, items []*backlog.Item) step {
	var cleared []tracker.IssueKey
	return step{name: "clear needs-human", do: func() error {
		for _, it := range items {
			if !e.carriesNeedsHuman(be, *it) {
				continue
			}
			if err := e.Forge.RemoveLabels(ctx, it.IssueKey(), []string{e.NeedsHuman}); err != nil {
				return err
			}
			cleared = append(cleared, it.IssueKey())
		}
		return nil
	}, undo: func() error {
		var errs []error
		for _, key := range cleared {
			if err := e.Forge.AddLabels(ctx, key, []string{e.NeedsHuman}, true); err != nil {
				errs = append(errs, fmt.Errorf("%s label not restored on %s: %w", e.NeedsHuman, key.Ref(), err))
			}
		}
		cleared = nil
		return errors.Join(errs...)
	}}
}

// clearState resets the issue's state, unless it is an attempt of a best-of:2
// issue whose sibling slot still holds an open claim: the sibling is still
// working. A plain issue is always reset. A Status error counts as no claim.
func clearState(root string, be Board, id, slot string) (bool, error) {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return false, err
	}
	if b := reg.BestOf(id); b != nil {
		if sib := b.Sibling(slot); sib != nil {
			if st, err := statusOf(be, id); err == nil && st != nil {
				for _, c := range openClaimsOf(st) {
					if marker.ClaimHeldBy(c, sib.Slot) {
						return false, nil
					}
				}
			}
		}
	}
	return be.SetState(id, "none")
}

func failedChecks(r Readiness) string {
	var out []string
	for _, c := range r.Checks {
		if !c.OK {
			out = append(out, c.String())
		}
	}
	return strings.Join(out, ", ")
}

// assignMarker identifies legacy assignment feedback for old backends.
const assignMarker = "In progress: agent"

// verdict says whether the slot kept its account or moved.
func (p *Placement) verdict() string {
	switch {
	case p == nil:
		return ""
	case p.Kept:
		return "kept"
	case p.Fresh:
		return "placed"
	}
	return "moved"
}

// headroomOr is the placement's headroom, else the meter reading of the
// account the worker runs under.
func (p *Placement) headroomOr(h *float64) *float64 {
	if p != nil && p.Headroom != nil {
		return p.Headroom
	}
	return h
}

// checkTier validates the --tier flag and returns the trimmed --tier-reason.
// effective is the tier the worker starts on (the flag or its default); when
// needReason is set, a tier above the default tier must say why.
func checkTier(set roundcfg.Settings, flag, effective, reasonFlag string, needReason bool) (string, error) {
	if flag != "" && !roundcfg.ValidTier(flag) {
		return "", usage("--tier must be one of %s", strings.Join(roundcfg.Tiers, ", "))
	}
	reason := strings.TrimSpace(reasonFlag)
	if needReason && roundcfg.TierRank(effective) > roundcfg.TierRank(set.Tier) && reason == "" {
		return "", usage("--tier %s is above the default tier %s: say why with --tier-reason", effective, set.Tier)
	}
	return reason, nil
}
