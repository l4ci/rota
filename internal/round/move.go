package round

import (
	"context"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/stamp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/landfreeze"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/pushhook"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// C10 (#76): moving an issue that is already assigned. The tracker changes
// first and the registry second, so a crash between them leaves a
// claim-mismatch that reconcile reports; every step is skipped when already
// done, so a repeated call finishes the rest.

// Slot health, as reclaim reports it.
const (
	HealthDead    = "dead"
	HealthStalled = "stalled"
	HealthHealthy = "healthy"
	HealthIdle    = "idle"
	// HealthUnverifiable: the slot's last poll could not reach the host or read
	// the pane, and the host cannot be asked now. Not dead.
	HealthUnverifiable = worker.LivenessUnverifiable
)

// HumanTarget is the `--to` value that hands an issue to the human.
const HumanTarget = "human"

// wrap maps what a step failed with onto the exit table: a missing item is 3,
// a busy registry lock is 6, git, the host and the tracker (a tracker 404
// included) are 5.
func wrap(err error) error {
	var blk *BlockedError
	if errors.As(err, &blk) {
		return err
	}
	_, out := exitmap.Translate(err, exitmap.Options{Classes: exitmap.BacklogNotFound | exitmap.Lock, Default: exitcode.ExitUnavailable})
	return out
}

// currentRound is worker.CurrentRound over the lease e reads and the registry
// (read tolerantly: the verbs read it strictly themselves).
func (e Env) currentRound(ctx context.Context, root string) int {
	var src worker.RoundSources
	src.Registry, src.HasRegistry = worker.LoadRegistryTolerant(root).Round()
	if l, st, err := e.ReadLease(ctx, root); err == nil {
		src.Lease, src.LeaseState = l, st
	}
	return worker.CurrentRound(src)
}

// holdsLease: this process is the orchestrator the lease names.
func (e Env) holdsLease(ctx context.Context, root string) (bool, error) {
	_, held, err := e.HeldLease(ctx, root)
	return held, err
}

// handoff is the stand-in for D1's note: one comment on the issue, ending with
// a marker C4's answer rule never reads as an answer.
type handoff struct {
	verb, from string
	round      int
	branch     string
	head       string
	salvaged   bool
	reason     string
	note       string
}

func (h handoff) marker() string { return marker.Handoff(h.from, h.round) }

func (h handoff) body() string {
	state := "committed"
	if h.salvaged {
		state += ", salvage commit"
	}
	head := h.head
	if head == "" {
		head = "(none)"
	}
	note := strings.TrimSpace(h.note)
	if note == "" {
		note = "(no note)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "**rota handoff** (%s, from %s)\n\n", h.verb, h.from)
	fmt.Fprintf(&b, "Branch: `%s`\nHead: %s\nState: %s\nReason: %s\n\n", h.branch, head, state, strings.TrimSpace(h.reason))
	fmt.Fprintf(&b, "Done and next:\n%s\n\n%s", note, h.marker())
	return b.String()
}

// post adds the handoff comment unless the same one is already there. Comments
// are posted as kind `feedback`, the kind assign uses for its own notes.
func (h handoff) post(be Board, id string) (commentID string, posted bool, err error) {
	body := h.body()
	if cs, err := be.Comments(id, "feedback"); err == nil {
		for _, c := range cs {
			if strings.TrimSpace(c.Text) == strings.TrimSpace(body) {
				return "", false, nil
			}
		}
	}
	commentID, err = be.AddComment(id, "feedback", body)
	return commentID, err == nil, err
}

var reHandoffBranch = regexp.MustCompile("(?m)^Branch: `([^`]+)`$")

// latestHandoffBranch is the branch named by the newest rota:handoff (or legacy
// hv:handoff) comment of a trusted author on the issue, "" when there is none or
// the name is no branch name. Anyone may comment on a public issue, and the
// name reaches git and a worker's brief.
func (e Env) latestHandoffBranch(ctx context.Context, root string, be Board, id string) string {
	cs, err := be.TrustedComments(id, "feedback")
	if err != nil {
		return ""
	}
	for i := len(cs) - 1; i >= 0; i-- {
		if t := cs[i].Text; marker.HasHandoff(t) {
			if m := reHandoffBranch.FindStringSubmatch(cs[i].Text); m != nil && e.branchName(ctx, root, m[1]) {
				return m[1]
			}
			return ""
		}
	}
	return ""
}

// ---- return -----------------------------------------------------------------

// ReturnOpts are the flags of `rota round return`.
type ReturnOpts struct {
	Slot, Reason string
	Note         string // the text of --note-file
	// InSlot: the caller's working directory is inside the slot's worktree, so
	// the caller is the slot's own worker. Otherwise it must hold the lease.
	InSlot bool
}

// Returned is what Return did.
type Returned struct {
	Slot, Issue, Branch, Head string
	Salvaged, Released        bool
	CommentID                 string
	Changed                   bool
	Warnings                  []string
}

// Return is the worker's verb: it parks the slot (the branch is pushed and the
// worktree switched off it), posts the handoff comment, releases the claim,
// clears the in-progress state and frees the slot. The branch stays and no PR
// is closed.
func (e Env) Return(ctx context.Context, root string, be Board, o ReturnOpts) (res Returned, err error) {
	if strings.TrimSpace(o.Reason) == "" {
		return res, usage("--reason is required")
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	s := reg.Slot(o.Slot)
	if s == nil {
		return res, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s is not in the pool", o.Slot)}
	}
	id := s.HeldID()
	if id == "" {
		return res, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s holds no issue", o.Slot)}
	}
	res.Slot = o.Slot
	if !o.InSlot {
		ok, err := e.holdsLease(ctx, root)
		if err != nil {
			return res, wrap(err)
		}
		if !ok {
			return res, blocked(blockedby.NotYourSlot, "rota round return must run inside slot %s's worktree or hold the round lease", o.Slot)
		}
	}
	tolerate := tolerateMissing(&res.Warnings, id)
	res.Issue = id
	if it, err := be.Get(id); tolerate("lookup", err) != nil {
		return res, wrap(err)
	} else if err == nil {
		res.Issue = it.ID
	}

	rnd := e.currentRound(ctx, root)
	var out released
	err = runSteps(e.giveBackSteps(ctx, slotRelease{
		cause: releaseReturn, root: root, be: be, slot: o.Slot, id: id, verb: "return", round: rnd,
		reason: o.Reason, note: o.Note,
		claimID:  strutil.FirstNonEmpty(s.ClaimID(), marker.ClaimID(o.Slot, rnd)),
		tolerate: tolerate, members: s.Bundle(),
		tolerateOf: func(id string) func(string, error) error { return tolerateMissing(&res.Warnings, id) },
	}, &out))
	res.Branch, res.Head, res.Salvaged = out.Park.Branch, out.Park.Head, out.Park.Salvaged
	res.CommentID, res.Released = out.CommentID, out.Released
	if err != nil {
		return res, err
	}
	res.Changed = true
	return res, nil
}

// ---- reclaim ----------------------------------------------------------------

// SlotHealth is the fresh health of one slot.
type SlotHealth struct {
	Health string
	Issue  string
	// Alive: the host shows a live agent for the slot. Known is false when the
	// host could not be asked, so liveness is unknown and read as alive.
	Alive, Known bool
	Stall        Stall
	// Reason is why an unverifiable slot is: host-unreachable, pane-unreadable
	// or stale-handle.
	Reason string
}

// Health computes a slot's health the way reconcile does, from the host's live
// agents, the slot's activity and its escalations. idle: the slot holds no
// issue. dead: the host agent is gone (a recorded handle with no agent, or
// state dead). stalled: alive and nothing moved for StallMinutes. healthy: the
// rest, including a slot waiting on review or an escalation.
func (e Env) Health(ctx context.Context, root string, s *worker.Slot, now time.Time) SlotHealth {
	h := SlotHealth{Issue: s.HeldID(), Health: HealthIdle}
	if h.Issue == "" {
		return h
	}
	name, wt, tab := s.Name(), s.Worktree(), s.Handle()
	var native host.AgentStatus
	if e.Snapshot != nil {
		if agents, err := e.Snapshot(ctx); err == nil {
			h.Known = true
			if i, _ := e.matchAgent(agents, name, tab, wt); i >= 0 {
				h.Alive, native = true, agents[i].Status
			}
		}
	}
	switch v := e.liveness(s, h.Known, h.Alive, native); v.State {
	case worker.LivenessUnverifiable:
		h.Known = h.Known && !e.caps().RuntimeScopedHandles // list absence proved nothing
		h.Health, h.Reason = HealthUnverifiable, v.Reason
		return h
	case worker.LivenessDead:
		h.Health = HealthDead
		return h
	}
	h.Stall = e.slotStall(ctx, s, native.State, StallInput{
		Worktree: wt, Base: strutil.FirstNonEmpty(s.Base(), e.Base), Remote: e.remoteName(root), Holds: true,
		Alive: h.Alive || !h.Known, Escalated: waitingEscalations(root)[name], ActiveAt: s.LastAlive(), Minutes: e.Round.StallMinutes,
	}, now)
	h.Health = HealthHealthy
	if h.Stall.Stalled {
		h.Health = HealthStalled
	}
	return h
}

// slotStall is the stall verdict shared by status and reclaim. A current done
// report waits on the orchestrator; a finished slot waits on review.
func (e Env) slotStall(ctx context.Context, s *worker.Slot, hostState string, in StallInput, now time.Time) Stall {
	if ev := s.Event(); ev != nil && ev.Kind == worker.EventDone && !evBefore(ev.TS, s.ActiveAt()) {
		return Stall{}
	}
	if slotFinished(&Row{HostState: hostState}, s) {
		return Stall{}
	}
	return e.Stalled(ctx, in, now)
}

func waitingEscalations(root string) map[string]bool {
	waiting := map[string]bool{}
	for _, x := range escalation.Load(root) {
		if escalation.IsOpen(x) && x.Slot != "" {
			waiting[x.Slot] = true
		}
	}
	return waiting
}

// caps is the capabilities of the round's host.
func (e Env) caps() host.Capabilities { return host.CapabilitiesForKind(e.HostName) }

// liveness is the one liveness verdict for a slot: status, reclaim and the
// watch digest all read it. answered: the host listed its agents; listed: one
// of them is the slot's.
func (e Env) liveness(s *worker.Slot, answered, listed bool, native host.AgentStatus) worker.Liveness {
	return worker.JudgeLiveness(worker.LivenessEvidence{
		Caps: e.caps(), State: s.State(), Reason: s.Reason(), Handle: s.Handle(),
		Answered: answered, Listed: listed, Native: native,
	})
}

// absence is the verdict for a slot the snapshot does not list, judged on that
// absence alone: a recorded state is no evidence about the list, so a host
// whose handles are runtime-scoped never reads as dead from it.
func (e Env) absence(s *worker.Slot) worker.Liveness {
	return worker.JudgeLiveness(worker.LivenessEvidence{
		Caps: e.caps(), Handle: s.Handle(), Answered: true,
	})
}

// ReclaimOpts are the flags of `rota round reclaim`.
type ReclaimOpts struct {
	Slot  string
	Force bool
	Note  string
}

// Reclaimed is what Reclaim did.
type Reclaimed struct {
	Slot, Issue, Branch, Head string
	Health                    string
	Salvaged, Released        bool
	Parked                    bool
	Changed                   bool
	Warnings                  []string
}

// unresolvable says whether err is the tracker not knowing the issue: a slot
// whose task was minted in file mode (`B31`) and never mapped has no issue to
// comment on or release a claim from.
func unresolvable(err error) bool { return exitmap.IsNotFound(err) }

// tolerateMissing returns a func that swallows an unresolvable-issue error from
// a tracker step on issue, recording a warning instead, so a slot is never
// stranded busy by an issue the tracker no longer knows. Any other error passes.
func tolerateMissing(warnings *[]string, issue string) func(step string, err error) error {
	return func(step string, err error) error {
		if err == nil || !unresolvable(err) {
			return err
		}
		*warnings = append(*warnings, fmt.Sprintf("%s on %s skipped, the tracker does not resolve it: %v", step, issue, err))
		return nil
	}
}

// Reclaim is the orchestrator's verb for a slot that is dead or stalled: it
// kills a live pane, parks the worktree, posts the handoff comment, releases
// every claim of the slot, clears the issue's state and frees the slot with its
// handle. It does not reassign.
func (e Env) Reclaim(ctx context.Context, root string, be Board, o ReclaimOpts) (res Reclaimed, err error) {
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	s := reg.Slot(o.Slot)
	if s == nil {
		return res, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("slot %s is not in the pool", o.Slot)}
	}
	res.Slot = o.Slot
	if err := fenceExternal(s, "reclaim", "move a worktree"); err != nil {
		return res, err
	}
	if err := e.requireLease(ctx, root); err != nil {
		return res, wrap(err)
	}
	now := e.Now
	h := e.Health(ctx, root, s, now())
	res.Health, res.Issue = h.Health, h.Issue
	if h.Health == HealthIdle {
		return res, nil
	}
	if h.Health == HealthHealthy && !o.Force {
		return res, blocked(blockedby.Healthy, "slot %s is healthy (an agent is working on %s); --force reclaims it anyway", o.Slot, tracker.RefOf(h.Issue))
	}
	if h.Health == HealthUnverifiable && !o.Force {
		return res, blocked(blockedby.Unverifiable, "slot %s is unverifiable (%s): the host cannot say whether its agent lives, which is not proof it died. Inspect its pane, then wait or reclaim with --force", o.Slot, h.Reason)
	}
	reason := "forced"
	switch h.Health {
	case HealthDead:
		reason = "dead"
	case HealthStalled:
		reason = fmt.Sprintf("stalled %d min", int(h.Stall.Idle.Minutes()))
	}
	// Refuse before the kill: the park would refuse a merging or gated worktree
	// only after its session was gone (#4863).
	if err := e.refuseUnsafePark(ctx, root, "reclaim", s); err != nil {
		return res, err
	}
	// A live pane must be gone before its worktree moves under it. A dead
	// slot's agent is gone, but its pane may linger as a bare shell.
	if e.caps().TreeKillClose {
		// Force bypasses the uncertainty refusal, not the process-tree proof.
		// Even a positive exit poll may leave captured descendants alive.
		if err := e.Worker.KillSlot(ctx, root, o.Slot); err != nil {
			return res, wrap(err)
		}
	} else if h.Health == HealthDead {
		e.Worker.SweepSlot(ctx, root, o.Slot)
	} else {
		switch {
		case e.HostName == host.Solo: // a subagent has no pane to close
		case h.Known && !h.Alive: // provably gone
		case !h.Known:
			why := ""
			if h.Health == HealthUnverifiable {
				why = fmt.Sprintf(" (unverifiable: %s)", h.Reason)
			}
			return res, blocked(blockedby.LiveAgent, "the host cannot be asked, so slot %s's agent cannot be proved gone%s; start the host or close its pane", o.Slot, why)
		default:
			if err := e.Worker.KillSlot(ctx, root, o.Slot); err != nil {
				return res, wrap(err)
			}
		}
	}
	rnd := e.currentRound(ctx, root)
	var out released
	err = runSteps(e.giveBackSteps(ctx, slotRelease{
		cause: releaseReclaim, root: root, be: be, slot: o.Slot, id: h.Issue, verb: "reclaim", round: rnd,
		reason: "reclaimed, " + reason, note: o.Note,
		claimID:  s.ClaimID(),
		tolerate: tolerateMissing(&res.Warnings, h.Issue), members: s.Bundle(),
		tolerateOf: func(id string) func(string, error) error { return tolerateMissing(&res.Warnings, id) },
	}, &out))
	res.Branch, res.Head, res.Salvaged, res.Parked = out.Park.Branch, out.Park.Head, out.Park.Salvaged, out.Park.Moved
	res.Released = out.Released
	if err != nil {
		return res, err
	}
	res.Changed = true
	return res, nil
}

// ---- transfer ---------------------------------------------------------------

// TransferOpts are the flags of `rota round transfer`.
type TransferOpts struct {
	Issue, To     string
	Note          string // the text of --note-file
	Decisions     string // decisions already settled, passed verbatim; "" for none
	AcceptOverlap bool
	// Tier and TierReason are the receiver's tier ("" is round.tier); one above
	// the default needs a reason, as in assign. Unused when To is the human.
	Tier, TierReason string
	// Kind and Model override the item's labels, as in assign. Refused when
	// To is the human.
	Kind, Model string
	// Reserve lets a follow-up reserve slot (Reserve) receive the issue: only
	// Continue sets it, for a follow-up a person asked for.
	Reserve bool
	// ReviewSeen is the receiver's review cursor, so the review input it is
	// given is not relayed again; "" keeps the sending slot's or the queued
	// record's, if any.
	ReviewSeen string
	// Review is waiting review input (ReviewRelayText), posted to the receiver's
	// inbox as a REVIEW mail. It is third-party text, so it never goes in
	// Decisions, which the brief shows as settled. "" posts none.
	Review string
	// CapReason says why an item at the bounce cap moves: ledger.CapAmbiguousCriteria
	// (to the human, after the criteria audit) or ledger.CapTier (to a stronger
	// worker) or ledger.CapFresh (to a fresh context at round.freshAt, below
	// the cap). "" is a transfer that is not a cap decision.
	CapReason string
	// ResumeDispatch is the receipt's word that an earlier call of this transfer
	// failed at the dispatch stage: a receiver already bound to the issue resumes
	// whatever state a poll since marked it in.
	ResumeDispatch bool
	// decisionContext is the decision excerpts of an adopted PR's brief, set by
	// `assign --decision-topics` (assignOrphan).
	decisionContext string
}

// Transferred is what Transfer did.
type Transferred struct {
	Issue, From, To, Branch, Head string
	Salvaged                      bool
	ClaimID                       string
	Dispatched, Changed           bool
	Warnings                      []string
	// Host, Brief and Worktree are set under solo (C8) in place of a dispatch.
	Host            host.Kind
	Brief, Worktree string
}

// transferRun is what Transfer settled before it moved anything: who holds the
// issue, the receiver and its resolved worker. The steps fill branch, parked and
// oldClaim as they run.
type transferRun struct {
	placement         *Placement
	it                *backlog.Item
	id, from          string
	toHuman, resuming bool
	queueTo           bool // the receiver holds a PR that can wait in the queue
	sender, receiver  *worker.Slot
	// senderSpent: the sender's saved Core delivery was consumed (read before
	// the park moves its branch), so freeing the sender drops it (#3320).
	senderSpent bool
	rec         *worker.QueuedPR // no slot holds the issue but a queued PR does
	// orphan: rec is not in the registry yet; it was rebuilt from an open PR
	// whose slot or claim is gone (orphan.go). leftover is the gone owner's claims.
	orphan   bool
	leftover []string
	// fromHuman: the issue carries needs-human and nothing holds it. The receiver
	// claims it and the label goes; there is no sender to park or release.
	fromHuman bool
	// detach is the worktree whose checkout of the work branch is given up first:
	// the freed sender's, still on the branch of its queued PR.
	detach string
	// checkoutBase is the queued or handed-off branch's remote ref when a previous transfer
	// checked it out in the receiver but failed before binding the slot.
	checkoutBase string
	// bundleDrop: the issue leaves a bundle for the human. promote also replaces
	// its lead. holder is the slot (or queued record) keeping the remaining work.
	bundleDrop, promote bool
	// bundle is the members that move with the lead to a slot (not to the human).
	bundle           []string
	lead             string
	holder           *worker.Slot
	holderRec        *worker.QueuedPR
	to               *worker.Slot
	kind, kindSource string
	pick             Pick
	decision         string // the item's decision type
	smoke            int    // the smoke section the sender (or a resuming receiver) held
	model, tier      string // model is the applied one
	reason           string
	decisions, brief string
	decisionContext  string
	rnd              int

	branch, oldClaim string
	parked           Parked
	// base and tag route the receiver as assign routes a slot: the milestone
	// branch the issue targets ("" for the slot's own base) and its milestone tag.
	// start is the ref a fresh branch is cut from ("" for the slot's own base).
	base, tag, start string
}

// Transfer is the orchestrator's verb to move an issue from the slot holding it
// to another slot, or to the human. To a slot: the sender is parked, the
// handoff comment posted, the old claim released and a new one taken, the
// pushed branch is checked out in the receiver's worktree and the receiver is
// dispatched. To the human: no claim and nothing dispatched, the needs-human
// label goes on. If the dispatch fails the claim and branch stay with the
// receiver and the same call resumes it.
func (e Env) Transfer(ctx context.Context, root string, be Board, o TransferOpts) (res Transferred, err error) {
	if err := e.roundCfgErr(); err != nil {
		return res, err
	}
	if _, err := e.remote(root); err != nil {
		return res, blocked(blockedby.Fetch, "%v", err)
	}
	defer func() {
		if err == nil && res.Changed {
			if lerr := e.Worker.Ledger().AppendErr(root, ledger.Entry{Kind: ledger.KindTransfer, Issue: res.Issue, Slot: res.To,
				Detail: ledger.TransferDetail(res.From, o.CapReason)}); lerr != nil {
				err = fmt.Errorf("%s is transferred to %s, but the round ledger row was not written: %w", res.Issue, res.To, lerr)
			}
		}
	}()
	run, err := e.planTransfer(ctx, root, be, o, &res)
	if err != nil {
		return res, err
	}
	// The moves run as steps (saga.go). Transfer only goes forward: once the
	// sender is parked and its claim released there is nothing to give back, so
	// no step but a failed dispatch compensates, and a repeated call resumes.
	if run.bundleDrop {
		if err := runSteps(e.transferBundleIssueSteps(ctx, root, be, run, &res)); err != nil {
			return res, err
		}
		res.Changed = true
		return res, nil
	}
	if run.toHuman {
		if err := runSteps(e.transferToHumanSteps(ctx, root, be, o, run, &res)); err != nil {
			return res, err
		}
		res.Changed = true
		return res, nil
	}
	steps, d, err := e.transferToSlotSteps(ctx, root, be, o, run, &res)
	if err != nil {
		return res, wrap(err)
	}
	err = runSteps(steps)
	d.cleanup()
	res.Host, res.Brief, res.Worktree = d.Host, d.BriefText, d.Worktree
	res.Dispatched = res.Dispatched || d.Dispatched
	res.Changed = res.Changed || d.Changed
	return res, err
}

// checkFlags validates the flags that need no board or registry and returns
// whether the issue goes to the human and the tier reason.
func (o TransferOpts) checkFlags(set roundcfg.Settings) (toHuman bool, reason string, err error) {
	toHuman = o.To == HumanTarget
	if o.To == "" || (!toHuman && !slices.Contains(set.Roster, o.To)) {
		return false, "", usage("--to must be %s or a roster slot (%s)", HumanTarget, strings.Join(set.Roster, ", "))
	}
	if toHuman && (o.Kind != "" || o.Model != "") {
		return false, "", usage("--kind and --model require --to <slot>, not --to human")
	}
	if err := CheckWorkerFlags(o.Model, o.Kind); err != nil {
		return false, "", err
	}
	switch {
	case o.CapReason == "":
	case o.CapReason == ledger.CapAmbiguousCriteria && !toHuman:
		return false, "", usage("--cap-reason %s means the criteria need the human: use --to %s", o.CapReason, HumanTarget)
	case o.CapReason == ledger.CapTier && toHuman:
		return false, "", usage("--cap-reason %s moves the item to a stronger worker: use --to <slot>", o.CapReason)
	case o.CapReason == ledger.CapFresh && toHuman:
		return false, "", usage("--cap-reason %s moves the item to a fresh worker: use --to <slot>", o.CapReason)
	case o.CapReason != ledger.CapAmbiguousCriteria && o.CapReason != ledger.CapTier && o.CapReason != ledger.CapFresh:
		return false, "", usage("--cap-reason must be %s, %s or %s", ledger.CapAmbiguousCriteria, ledger.CapTier, ledger.CapFresh)
	}
	reason, err = checkTier(set, o.Tier, o.Tier, o.TierReason, !toHuman)
	return toHuman, reason, err
}

// planTransfer makes every refusal Transfer can make before it moves anything
// and fills res as far as it got. A bundle lead's move refused because the
// receiver is busy names the members and the commands that do the move.
func (e Env) planTransfer(ctx context.Context, root string, be Board, o TransferOpts, res *Transferred) (*transferRun, error) {
	var members []string
	run, err := e.planTransferRun(ctx, root, be, o, res, &members)
	var blk *BlockedError
	if err != nil && len(members) > 0 && errors.As(err, &blk) && blk.By == blockedby.SlotBusy {
		free := ""
		if reg, lerr := worker.LoadRegistry(root); lerr == nil {
			for _, s := range reg.Slots() {
				if s.Name() != o.To && s.HeldID() == "" {
					free = s.Name()
					break
				}
			}
		}
		blk.Msg += bundleMoveHint(o.Issue, o.To, members, free)
	}
	return run, err
}

// bundleMoveHint names a bundle's members and the commands that move it whole.
// Members cannot be re-added to a slot that resumes its lead, so the route is
// never "transfer them out, then assign them again": the whole bundle goes to a
// free slot in one call (free names one, empty when none is idle), or `round
// return` releases the lead and every member and a fresh assign rebuilds it.
func bundleMoveHint(lead, to string, members []string, free string) string {
	refs := make([]string, len(members))
	ids := make([]string, len(members))
	for i, m := range members {
		refs[i] = tracker.RefOf(m)
		ids[i] = worker.NormID(m)
	}
	l := worker.NormID(lead)
	out := fmt.Sprintf("; %s leads a bundle with %s: %s is busy, so the bundle cannot move there yet", tracker.RefOf(lead), strings.Join(refs, ", "), to)
	if free != "" {
		out += fmt.Sprintf("; move the whole bundle to the free slot with `rota round transfer %s --to %s`", l, free)
	} else {
		out += fmt.Sprintf("; no slot is free: once one is, `rota round transfer %s --to <slot>` moves the whole bundle", l)
	}
	return out + fmt.Sprintf(", or release it with `rota round return <slot> --reason <text>` and rebuild it with `rota round assign %s --bundle %s`", l, strings.Join(ids, ","))
}

func (e Env) planTransferRun(ctx context.Context, root string, be Board, o TransferOpts, res *Transferred, members *[]string) (*transferRun, error) {
	set := e.Round
	toHuman, reason, err := o.checkFlags(set)
	if err != nil {
		return nil, err
	}
	if err := e.refuseWhileGateRuns(ctx, root, "transfer"); err != nil {
		return nil, err
	}
	decisions := o.Decisions
	it, err := be.Get(o.Issue)
	if err != nil {
		return nil, wrap(err)
	}
	// A closed issue still holds its slot and claim when it was closed before it
	// was released: handing it to the human frees both, with no label (nothing
	// is left to do) and no reopen.
	if it.Closed && !toHuman {
		return nil, &exitcode.Error{Exit: exitcode.ExitResolution, Message: fmt.Sprintf("%s is closed", o.Issue)}
	}
	if it.Closed {
		res.Warnings = append(res.Warnings, fmt.Sprintf("%s is closed: released its slot and claim without the needs-human label", o.Issue))
	}
	id := it.ID
	res.Issue, res.To = id, o.To
	if err := e.requireLease(ctx, root); err != nil {
		return nil, wrap(err)
	}
	// A site pin refuses the claim as assign refuses it. The human takes any item.
	if why := e.offSite(set.Support, set.Role, set.LegacySupportLabel, *it); why != "" && !toHuman {
		return nil, blocked(blockedby.Site, "%s", why)
	}
	run := &transferRun{it: it, id: id, toHuman: toHuman, reason: reason, decisions: decisions, rnd: e.currentRound(ctx, root)}
	rnd := run.rnd

	// Who holds it. A receiver that already holds it and was never dispatched
	// (idle, its new claim recorded) is a transfer left half done: resume it.
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return nil, err
	}
	// A bundle member leaves only to the human, on its own; it is no slot's task,
	// so it is looked up before "no slot holds".
	if hs, hr := reg.BundleHolder(id, worker.HolderOpts{}); hs != nil || hr != nil {
		if !toHuman {
			return nil, blocked(blockedby.Bundle, "%s is bundled: a member leaves a bundle only to the human (--to %s)", id, HumanTarget)
		}
		if !e.forgeOn(be) {
			return nil, unavailable("handing %s to the human needs the issue tracker (the %s label); this project has none", id, e.NeedsHuman)
		}
		run.bundleDrop, run.holder, run.holderRec = true, hs, hr
		if hs != nil {
			run.lead, run.from = hs.HeldID(), hs.Name()
		} else {
			run.lead, run.from = hr.Issue, hr.From
		}
		res.From = run.from
		return run, nil
	}
	// Two attempts of a best-of:2 issue still holding it: transfer cannot
	// choose one. After a pick, return or reclaim one holder is left.
	if b := reg.BestOf(id); b != nil {
		var holders []string
		// The receiver of a transfer left half done is not a second attempt.
		for _, s := range reg.Holders(id, worker.HolderOpts{Skip: o.To}) {
			holders = append(holders, s.Name())
		}
		for _, q := range reg.PRs() {
			if queuedIssue(q) == worker.NormID(id) {
				holders = append(holders, labels.ReviewPrefix+q.From)
			}
		}
		if len(holders) > 1 {
			return nil, blocked(blockedby.BestOf, "%s is a best-of:2 issue held by %s: transfer cannot choose an attempt; pick, return or reclaim one first", id, strings.Join(holders, " and "))
		}
	}
	for _, s := range reg.Holders(id, worker.HolderOpts{}) {
		if s.Name() == o.To {
			run.receiver = s
		} else if run.sender == nil {
			run.sender = s
		}
	}
	if run.sender != nil {
		run.senderSpent = e.Worker.CoreConsumed(ctx, root, run.sender)
		run.smoke = run.sender.SmokeSection() // freeSlot clears it
	} else if run.receiver != nil {
		run.smoke = run.receiver.SmokeSection() // a resuming receiver already holds it
	}
	sender, receiver := run.sender, run.receiver
	run.resuming = receiver != nil && sender == nil && (worker.IsIdle(receiver.State()) || o.ResumeDispatch) &&
		receiver.ClaimID() == marker.ClaimID(o.To, rnd)
	resuming := run.resuming
	// rec: no slot holds the issue but a queued PR does (its slot moved on, or
	// a transfer from it was left half done).
	// A queued PR the forge shows merged or closed is no longer the issue's PR:
	// a slot must not be bound to it (the human path keeps it as today).
	var stalePR, staleState string
	if sender == nil {
		run.rec = reg.QueuedIssue(id)
		if run.rec != nil && !toHuman {
			if st := e.queuedPRState(ctx, run.rec.PR); st == "merged" || st == "closed" {
				stalePR, staleState, run.rec = run.rec.PR, st, nil
			}
		}
	}
	// To the human, a lead leaves just like a member: the first remaining
	// member takes over without moving the worker or its branch. To a slot the
	// lead takes every member along.
	var bundle []string
	switch {
	case sender != nil:
		bundle = sender.Bundle()
	case run.rec != nil:
		bundle = run.rec.Bundle
	case receiver != nil:
		bundle = receiver.Bundle() // a transfer left half done
	}
	*members = bundle
	if len(bundle) > 0 {
		if toHuman {
			if !e.forgeOn(be) {
				return nil, unavailable("handing %s to the human needs the issue tracker (the %s label); this project has none", id, e.NeedsHuman)
			}
			run.bundleDrop, run.promote, run.lead = true, true, id
			run.holder, run.holderRec = sender, run.rec
			if sender != nil {
				run.from = sender.Name()
			} else {
				run.from = run.rec.From
			}
			res.From = run.from
			return run, nil
		}
		// To a slot the whole bundle moves: the lead's branch and PR carry it.
		run.bundle = bundle
	}
	switch {
	case resuming:
	case receiver != nil && sender == nil:
		return nil, blocked(blockedby.SameSlot, "slot %s already holds %s", o.To, id)
	case sender == nil && run.rec == nil:
		handed, err := e.handedToHuman(ctx, be)
		if err != nil {
			return nil, wrap(err)
		}
		if !toHuman && !handed[it.IssueKey()] {
			pr, err := e.orphanPR(ctx, be, reg, *it)
			if err != nil {
				return nil, wrap(err)
			}
			if pr.Number != 0 {
				if run.rec, run.leftover, err = e.orphanRecord(be, reg, id, o.To, pr, rnd); err != nil {
					return nil, wrap(err)
				}
				run.rec.DecisionContext, run.orphan = o.decisionContext, true
				break
			}
		}
		if toHuman || !handed[it.IssueKey()] {
			msg := fmt.Sprintf("no slot holds %s", id)
			if stalePR != "" {
				msg += fmt.Sprintf(" and no open PR exists: its queued PR %s is %s", stalePR, staleState)
			}
			return nil, &exitcode.Error{Exit: exitcode.ExitResolution, Message: msg}
		}
		run.fromHuman = true
	}
	switch {
	case sender != nil:
		res.From = sender.Name()
	case run.rec != nil:
		res.From = run.rec.From
	case run.fromHuman:
		res.From = HumanTarget
	default:
		res.From = o.To
	}
	run.from = res.From
	// Like assign, admit a worker by repair designation before resolving its
	// base. Human handoffs launch no worker and remain available during recovery.
	if !toHuman {
		var pr string
		switch {
		case sender != nil:
			pr = sender.PR()
		case run.rec != nil:
			pr = run.rec.PR
		case receiver != nil:
			pr = receiver.PR()
		}
		for _, issue := range append([]string{id}, run.bundle...) {
			if d := landfreeze.Decide(ctx, e.Git, root, landfreeze.Subject{AnyBase: true, Issue: issue, PR: pr}); !d.Admit {
				return nil, blocked(blockedby.Freeze, "%s; transfer issue %s", d.Line, issue)
			}
		}
	}
	// The settled answers and decision topics of the original assign carry
	// forward; answers passed to this transfer are added after the recorded ones.
	var recorded string
	switch {
	case sender != nil:
		run.decisionContext, recorded = sender.BriefDecisionContext(), sender.BriefSettledAnswers()
	case run.rec != nil:
		run.decisionContext, recorded = run.rec.DecisionContext, run.rec.SettledAnswers
	case receiver != nil:
		run.decisionContext, recorded = receiver.BriefDecisionContext(), receiver.BriefSettledAnswers()
	}
	if run.decisions == "" {
		run.decisions = recorded
	} else if recorded != "" {
		run.decisions = recorded + "\n\n" + run.decisions
	}
	decisions = run.decisions

	if err := fenceExternal(sender, "transfer", "move a worktree"); err != nil {
		return nil, err
	}
	if sender != nil && e.mergeInProgress(ctx, sender.Worktree()) {
		return nil, blocked(blockedby.MergeInProgress, "slot %s is mid-merge (MERGE_HEAD) in its worktree: wait for the worker to commit or abort it before moving %s", sender.Name(), id)
	}
	if !toHuman {
		if run.queueTo, err = e.receiverCheck(ctx, root, be, reg, set, o.To, resuming, o.Reserve); err != nil {
			return nil, err
		}
		run.to = reg.Slot(o.To)
	} else if !e.forgeOn(be) {
		return nil, unavailable("handing %s to the human needs the issue tracker (the %s label); this project has none", id, e.NeedsHuman)
	}

	if !toHuman && !resuming {
		if err := e.planBranchCheckout(ctx, root, be, run); err != nil {
			return nil, err
		}
	}

	// A transferred worker starts on the default tier (light for research) unless --tier says higher.
	// The shared preflight resolves kind and model as assign does, including
	// flag overrides. Headroom and scope are not asked of a receiver that resumes.
	run.kind, run.tier = harness.Default, researchTier(be, it, o.Tier, strutil.FirstNonEmpty(o.Tier, e.Round.Tier))
	var model string
	if !toHuman {
		pf, err := e.preflight(ctx, root, be, preflightIn{Item: it, Settings: set, Tier: run.tier,
			FlagKind: o.Kind, FlagModel: o.Model,
			Slot: o.To, SlotKind: run.to.Kind(), SlotAccount: run.to.AccountFor(""), Resuming: resuming, NoFallback: true})
		res.Warnings = append(res.Warnings, pf.Warnings...)
		if err != nil {
			return nil, err
		}
		run.kind, run.kindSource, model, run.model, run.placement = pf.Kind, pf.KindSource, pf.Model, pf.AppliedModel, pf.Placement
		run.pick, run.decision = pf.Pick, pf.Decision
	}

	// Checks before anything moves: the brief, the receiver's launch, the
	// overlap, the receiver's guard.
	if !toHuman {
		var briefWarn string
		if run.brief, briefWarn, err = e.briefContract(root, set); err != nil {
			return nil, err
		}
		if briefWarn != "" {
			res.Warnings = append(res.Warnings, briefWarn)
		}
		// The receiver is refused as assign would refuse it, before anything moves.
		warns, err := e.deliveryRefusals(ctx, root, run.kind, o.To, model, run.placement)
		if err != nil {
			return nil, wrap(err)
		}
		res.Warnings = append(res.Warnings, warns...)
		// The receiver's base is read as assign reads it, before anything moves.
		if run.base = integrationBase(root, it); run.base == "" {
			var warn string
			if run.base, warn, err = e.milestoneBase(ctx, root, be, it); err != nil {
				return nil, wrap(err)
			}
			if warn != "" {
				res.Warnings = append(res.Warnings, warn)
			}
		}
		if run.base != "" { // the slot's verbs read the local base branch
			if run.start, err = e.fetchBase(ctx, root, run.base); err != nil {
				return nil, wrap(err)
			}
		}
		run.tag = it.Fields.Get("milestone")
		if !resuming {
			tracked := e.trackedFiles(ctx, root)
			// The bundle never overlaps itself: its members are not other work.
			inFlight := slices.DeleteFunc(e.InFlightItems(ctx, root, be, tracked, set.SharedPaths), func(x InFlight) bool {
				return slices.Contains(run.bundle, worker.NormID(x.Issue))
			})
			r, err := AssessScoped(be, id, tracked, set.SharedPaths, inFlight, o.AcceptOverlap, decisions, set.BlockScopeOverlap)
			if err != nil {
				return nil, wrap(err)
			}
			if ov := overlapCheck(r); ov != nil && !ov.OK {
				blk := blocked(blockedby.Overlap, "%s overlaps work in flight: %s", id, ov.Name+" ("+strings.Join(ov.Detail, "; ")+")")
				blk.Readiness = &r
				return nil, blk
			}
			// A receiver about to be queued holds unmerged work the guard would
			// refuse; parking it clears that.
			if !run.queueTo {
				if _, err := e.Worker.ResetFrom(root, o.To, id, worker.BranchName(o.To, id, it.Title), run.checkoutBase, true); err != nil {
					var we *exitcode.Error
					if errors.As(err, &we) && we.Data != nil { // the reset guard's refusal
						return nil, blocked(blockedby.SlotBusy, "%s", we.Message)
					}
					return nil, wrap(err)
				}
			}
		}
	}
	if resuming {
		run.branch = receiver.Branch()
		res.Branch = run.branch
		res.Head = e.headLine(ctx, receiver.Worktree(), "HEAD")
		res.ClaimID = receiver.ClaimID()
	}
	return run, nil
}

// mergeInProgress reports whether the worktree at wt holds an unfinished merge:
// its worker is resolving a conflict, and parking the slot would cut that off.
func (e Env) mergeInProgress(ctx context.Context, wt string) bool {
	if wt == "" {
		return false
	}
	_, _, code := e.gitOut(ctx, wt, "rev-parse", "-q", "--verify", "MERGE_HEAD")
	return code == 0
}

// transferHeadSteps prepares either transfer: park the sender and post its
// handoff. Claim release follows checkout for a slot destination, so a failed
// checkout leaves the sender holding its claim.
func (e Env) transferHeadSteps(ctx context.Context, root string, be Board, o TransferOpts, run *transferRun, res *Transferred) []step {
	id, from, rnd := run.id, run.from, run.rnd
	tolerate := tolerateMissing(&res.Warnings, id)
	moved := func() bool { return run.resuming || run.fromHuman }
	steps := []step{
		{name: "park the sender", skip: moved, do: func() (err error) {
			run.oldClaim = marker.ClaimID(from, rnd)
			if run.sender != nil {
				if run.parked, err = e.Park(ctx, root, from, "transfer"); err != nil {
					return wrap(err)
				}
				run.oldClaim = strutil.FirstNonEmpty(run.sender.ClaimID(), run.oldClaim)
			} else { // a queued PR: already pushed, nothing to park
				run.parked.Branch = run.rec.Branch
				run.parked.Head = e.queuedHead(ctx, root, run.parked.Branch)
				run.oldClaim = strutil.FirstNonEmpty(run.rec.ClaimID, run.oldClaim)
			}
			res.Branch, res.Head, res.Salvaged = run.parked.Branch, run.parked.Head, run.parked.Salvaged
			run.branch = run.parked.Branch
			return nil
		}},
		{name: "handoff comment", skip: moved, do: func() error {
			p := run.parked
			h := handoff{verb: "transfer", from: from, round: rnd, branch: p.Branch, head: p.Head, salvaged: p.Salvaged,
				reason: "transferred to " + o.To, note: o.Note}
			_, _, err := h.post(be, id)
			return wrap(tolerate("handoff comment", err))
		}},
	}
	// First, so a call that fails later resumes as for any queued PR.
	if run.orphan {
		steps = append([]step{{name: "record the orphaned PR", do: func() error {
			return wrap(worker.Update(root, func(doc *worker.Doc) { doc.QueuePR(*run.rec) }))
		}}}, steps...)
	}
	return steps
}

// transferToHumanSteps gives the issue back, then labels it for the human.
func (e Env) transferToHumanSteps(ctx context.Context, root string, be Board, o TransferOpts, run *transferRun, res *Transferred) []step {
	id, from := run.id, run.from
	return e.giveBackSteps(ctx, slotRelease{
		cause: releaseHuman, root: root, be: be, slot: from, id: id,
		prepare:   e.transferHeadSteps(ctx, root, be, o, run, res),
		claimIDOf: func() string { return run.oldClaim }, leftover: run.leftover,
		skipClaim: func() bool { return run.resuming || run.fromHuman },
		tolerate:  tolerateMissing(&res.Warnings, id),
		afterState: []step{{name: "needs-human label", skip: func() bool { return run.it.Closed }, do: func() error {
			return wrap(e.Forge.AddLabels(ctx, run.it.IssueKey(), []string{e.NeedsHuman}, true))
		}}},
		finish: &step{name: "free the sender", do: func() error {
			if run.sender != nil {
				return wrap(freeSlot(root, from, freeSlotOpts{keepRelays: true, spent: run.senderSpent}, stamp.Format(e.Now())))
			}
			return wrap(worker.RemoveQueuedPR(root, run.rec.PR))
		}},
	}, &released{})
}

// transferBundleIssueSteps gives one bundled issue to the human. Dropping the lead
// promotes the first member. The worker keeps its slot, branch and session;
// nothing is parked or dispatched. Forward only, like the other transfers.
func (e Env) transferBundleIssueSteps(ctx context.Context, root string, be Board, run *transferRun, res *Transferred) []step {
	id, from := run.id, run.from
	tolerate := tolerateMissing(&res.Warnings, id)
	claim := marker.ClaimID(from, run.rnd)
	branch, head := "", ""
	var bundle []string
	if s := run.holder; s != nil {
		bundle = s.Bundle()
		claim = strutil.FirstNonEmpty(s.ClaimID(), claim)
		branch, head = s.Branch(), e.headLine(ctx, s.Worktree(), "HEAD")
	} else {
		bundle = run.holderRec.Bundle
		claim = strutil.FirstNonEmpty(run.holderRec.ClaimID, claim)
		branch = run.holderRec.Branch
		head = e.queuedHead(ctx, root, branch)
	}
	afterState := []step{{name: "needs-human label", skip: func() bool { return run.it.Closed }, do: func() error {
		return wrap(e.Forge.AddLabels(ctx, run.it.IssueKey(), []string{e.NeedsHuman}, true))
	}}}
	if run.promote {
		// Before the promotion: after it, a retry no longer finds the lead here.
		afterState = append(afterState, e.startClockStep(root, bundle[0]))
	}
	return e.giveBackSteps(ctx, slotRelease{
		cause: releaseBundle, root: root, be: be, slot: from, id: id, claimID: claim,
		tolerate: tolerate,
		prepare: []step{
			{name: "handoff comment", do: func() error {
				h := handoff{verb: "transfer", from: from, round: run.rnd, branch: branch, head: head,
					reason: fmt.Sprintf("left the bundle of %s on slot %s: transferred to the human", tracker.RefOf(run.lead), from)}
				if run.promote {
					h.reason = fmt.Sprintf("left the bundle lead on slot %s: transferred to the human; the next member becomes lead", from)
				}
				_, _, err := h.post(be, id)
				return wrap(tolerate("handoff comment", err))
			}},
		},
		afterState: afterState,
		finish: &step{name: "leave the bundle", do: func() error {
			if run.promote {
				return wrap(worker.PromoteBundleLead(root, id))
			}
			return wrap(worker.DropBundleMember(root, id))
		}},
	}, &released{})
}

// transferToSlotSteps is the sequence for a receiver slot: the head, the new
// claim, the sender freed, the branch checked out and the receiver bound, then
// the delivery (its cleanup is the caller's) and the adoption of a queued PR.
func (e Env) transferToSlotSteps(ctx context.Context, root string, be Board, o TransferOpts, run *transferRun, res *Transferred) ([]step, *delivery, error) {
	id, from, rnd := run.id, run.from, run.rnd
	sender, rec, receiver, resuming := run.sender, run.rec, run.receiver, run.resuming
	seen := o.ReviewSeen
	if seen == "" && sender != nil {
		seen = sender.ReviewSeen()
	}
	moved := func() bool { return resuming }
	deliver, err := e.Deliverable(ctx, root, be, run.it)
	if err != nil {
		return nil, nil, err
	}
	var findingStart *int
	if _, ok := be.(backlog.ClaimFindingReader); !ok && !resuming && deliver == DeliverFinding {
		cs, err := be.Comments(id, "")
		if err != nil {
			return nil, nil, fmt.Errorf("read transfer boundary of %s: %w", id, err)
		}
		n := len(cs)
		findingStart = &n
	}
	// Queue eligible completed work first, then acquire the same reservation
	// as Assign before parking the sender or changing the receiver's checkout.
	// A failed move releases only an unbound reservation; a failed dispatch
	// keeps its binding and attempt for the existing resume path.
	var mine ownership
	steps := []step{
		{name: "queue the receiver's PR", skip: func() bool { return !run.queueTo }, do: func() error {
			return wrap(e.queuePR(ctx, root, be, o.To))
		}},
		reserveStep(root, o.To, id, resuming, &mine),
	}
	steps = append(steps, e.transferHeadSteps(ctx, root, be, o, run, res)...)
	// The bundle's members get the lead's handoff comment.
	for _, m := range run.bundle {
		steps = append(steps, step{name: "handoff comment of " + m, skip: moved, do: func() error {
			p := run.parked
			h := handoff{verb: "transfer", from: from, round: rnd, branch: p.Branch, head: p.Head, salvaged: p.Salvaged,
				reason: "transferred to " + o.To + " with the bundle of " + tracker.RefOf(id), note: o.Note}
			_, _, err := h.post(be, m)
			return wrap(tolerateMissing(&res.Warnings, m)("handoff comment", err))
		}})
	}

	// A queued PR is still the issue's PR: the receiver takes it and its relay
	// log over once dispatched (dispatch resets both for a new task), and the
	// record goes. Until then it stays, so a failed dispatch resumes with it.
	adopt := func() error {
		if rec == nil {
			return nil
		}
		_, err := worker.AdoptQueuedPR(root, rec.PR, o.To, o.ReviewSeen)
		return err
	}

	// The receiver resuming its transfer keeps the attempt its brief named.
	attempt, attemptBase := "", ""
	if resuming {
		attempt, attemptBase = receiver.Attempt(), receiver.AttemptBase()
	}
	if attempt == "" {
		attempt = worker.NewAttempt()
	}
	d := &delivery{Slot: o.To, Task: id, Branch: func() string { return run.branch }, Round: rnd, Kind: run.kind, Model: run.model, Placement: run.placement, Wrap: wrap, LogRelay: true,
		Brief: func() string {
			text := e.taskBrief(ctx, root, be, taskBriefSpec{agent: o.To, id: id, branch: run.branch, contract: run.brief,
				decisions: run.decisions, decisionContext: run.decisionContext, bundle: run.bundle, noHandoffNote: true,
				tier: briefFacts{kind: run.kind, tier: run.tier, model: run.model, reason: run.reason, pick: run.pick, decision: run.decision,
					review: deliver == DeliverReview, smoke: run.smoke, attempt: attempt, base: run.base}.tierBrief(e.Round)})
			if rec == nil && e.nothingToContinue(ctx, root, run) {
				text += fmt.Sprintf("\nThis issue was handed to you by %s with no pushed work: %s is a new branch, already checked out in your worktree. If the issue has a rota:handoff comment, read it first.\n", res.From, run.branch)
				return text
			}
			text += fmt.Sprintf("\nThis issue was handed to you by %s. Read its latest rota:handoff comment first (it ends with a `%s` marker), then continue from the pushed work on %s, already checked out in your worktree.\n",
				res.From, marker.Handoff(res.From, rnd), run.branch)
			if rec != nil {
				text += fmt.Sprintf("Its PR %s is already open: push to the branch to update it instead of opening another.\n", rec.PR)
			}
			return text
		}}
	steps = append(steps,
		step{name: "detach the sender's worktree", skip: func() bool { return moved() || run.detach == "" }, do: func() error {
			if _, errOut, code := e.gitOut(ctx, run.detach, "switch", "-q", "--detach"); code != 0 {
				return unavailable("could not detach %s in %s: %s", run.branch, filepath.Base(run.detach), errOut)
			}
			return nil
		}},
		// The check-out runs before the claim moves: a failure here leaves the
		// claim on the sender, so the gate does not refuse claim-lost.
		step{name: "check out the branch", skip: moved, do: func() error {
			if err := e.checkout(ctx, root, run); err != nil {
				return wrap(err)
			}
			res.Branch = run.branch
			return nil
		}})
	steps = e.giveBackSteps(ctx, slotRelease{
		cause: releaseTransfer, root: root, be: be, slot: from, id: id, members: run.bundle,
		prepare: steps, claimIDOf: func() string { return run.oldClaim }, leftover: run.leftover,
		skipClaim:  func() bool { return resuming || run.fromHuman },
		tolerate:   tolerateMissing(&res.Warnings, id),
		tolerateOf: func(id string) func(string, error) error { return tolerateMissing(&res.Warnings, id) },
		afterClaim: func(member string) []step {
			if member == id {
				return []step{{name: "claim", skip: moved, do: func() error {
					claimID := marker.ClaimID(o.To, rnd)
					won, holder, err := be.Claim(id, claimID)
					if err != nil {
						return wrap(err)
					}
					if !won {
						return blocked(blockedby.Claimed, "%s is claimed by %s", id, holder)
					}
					res.ClaimID = claimID
					return nil
				}}}
			}
			return []step{{name: "claim bundle member " + member, skip: moved, do: func() error {
				won, holder, err := be.Claim(member, res.ClaimID)
				if err != nil {
					return wrap(err)
				}
				if !won {
					return blocked(blockedby.Claimed, "bundle member %s is claimed by %s", member, holder)
				}
				return nil
			}}}
		},
		restoreProgress: !moved() && (run.fromHuman || rec != nil && rec.Adopted),
		afterState: []step{{name: "clear needs-human", skip: func() bool { return moved() || !run.fromHuman && !e.carriesNeedsHuman(be, *run.it) }, do: func() error {
			return wrap(e.Forge.RemoveLabels(ctx, run.it.IssueKey(), []string{e.NeedsHuman}))
		}}},
		finish: &step{name: "free the sender", skip: func() bool { return resuming || sender == nil }, do: func() error {
			return wrap(freeSlot(root, from, freeSlotOpts{keepRelays: true, spent: run.senderSpent}, stamp.Format(e.Now())))
		}},
	}, &released{})
	steps = append(steps,
		step{name: "bind the receiver", skip: moved, do: func() error {
			if attemptBase == "" {
				attemptBase = e.branchTip(ctx, root, run.branch)
			}
			mailRound := e.Worker.SigningRound(ctx, root, rnd)
			err := editSlot(root, o.To, func(s *worker.Slot) error {
				s.Bind(worker.Binding{Task: id, ClaimID: res.ClaimID, Kind: run.kind, KindSource: run.kindSource, Tier: run.tier, Model: run.model, TierReason: run.reason, SmokeSection: run.smoke, Attempt: attempt, AttemptBase: attemptBase, Bundle: run.bundle})
				if findingStart != nil {
					s.SetFindingStart(*findingStart)
				}
				s.RouteBase(run.base)
				s.SetRoutedTag(run.tag)
				s.SetBranch(run.branch)
				s.SetBriefContext(run.decisions, nil)
				s.SetBriefDecisionContext(run.decisionContext)
				if o.Review != "" { // with the binding, so a resumed transfer still has it
					s.PostMail(worker.Mail{Round: mailRound, At: stamp.Format(e.Now()), Kind: worker.MailReview, Text: o.Review})
				}
				s.SetReviewSeen(seen)
				s.SetAwaitingDone(true) // the branch's PR is the sender's: only this worker's own done counts
				return nil
			})
			if err == nil {
				res.Changed = true
			}
			return wrap(err)
		}},
		e.startClockStep(root, id))
	// The account, the pointer brief and the hand-off.
	ds, err := d.steps(ctx, e, root)
	if err != nil {
		return nil, d, err
	}
	steps = append(steps, ds...)
	return append(steps, step{name: "adopt the queued PR", do: func() error { return wrap(adopt()) }}), d, nil
}

// queuedPRState is the forge's state of a queued PR ("open", "merged",
// "closed"), "" when there is no forge or it cannot answer.
func (e Env) queuedPRState(ctx context.Context, pr string) string {
	n, ok := worker.PRRefNumber(pr)
	if !ok || e.Forge == nil {
		return ""
	}
	st, err := e.Forge.PRState(ctx, n)
	if err != nil {
		return ""
	}
	return st
}

// queuedHead is the tip of a queued PR's branch: origin's, else the local one.
func (e Env) queuedHead(ctx context.Context, root, branch string) string {
	if remote, err := e.remote(root); err == nil {
		if h := e.headLine(ctx, root, remote+"/"+branch); h != "" {
			return h
		}
	}
	return e.headLine(ctx, root, branch)
}

func overlapCheck(r Readiness) *Check {
	for i := range r.Checks {
		if r.Checks[i].Name == CheckOverlap {
			return &r.Checks[i]
		}
	}
	return nil
}

// branchName says whether name is a branch name as written: not an option, a
// glob or a shorthand such as @{-1}, which git expands to another branch.
func (e Env) branchName(ctx context.Context, root, name string) bool {
	if name == "" || strings.HasPrefix(name, "-") {
		return false
	}
	out, _, code := e.gitOut(ctx, root, "check-ref-format", "--branch", name)
	return code == 0 && out == name
}

// branchTip is the full sha of a work branch's tip, "" when it exists nowhere.
// A new attempt records it as the commits it inherited, which keep their
// earlier attempts' trailers. The branch is fetched first (the sender may have
// pushed since root's last fetch); of origin's and the local tip it takes the
// one that contains the other, origin's when they diverged.
func (e Env) branchTip(ctx context.Context, root, branch string) string {
	if !e.branchName(ctx, root, branch) {
		return ""
	}
	remoteName, rerr := e.remote(root)
	if rerr != nil {
		return ""
	}
	e.gitOut(ctx, root, "fetch", "-q", remoteName, "--", "refs/heads/"+branch+":refs/remotes/"+remoteName+"/"+branch)
	rev := func(ref string) string {
		out, _, code := e.gitOut(ctx, root, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
		if code != 0 {
			return ""
		}
		return strings.TrimSpace(out)
	}
	remote, local := rev(remoteName+"/"+branch), rev(branch)
	if remote == "" {
		return local
	}
	if local != "" {
		// An unreadable local branch loses to the remote, like a diverged one.
		if ahead, err := e.isAncestor(ctx, root, remote, local); err == nil && ahead {
			return local
		}
	}
	return remote
}

func (e Env) headLine(ctx context.Context, wt, ref string) string {
	out, _, code := e.gitOut(ctx, wt, "log", "-1", "--abbrev=7", "--format=%h %s", ref, "--")
	if code != 0 {
		return ""
	}
	return out
}

// nothingToContinue says the receiver's checkout holds no commit its base lacks.
// Read from git, not from the plan: a resumed transfer no longer knows whether
// its branch was cut fresh. Unsure is no: the brief then names the branch as work.
func (e Env) nothingToContinue(ctx context.Context, root string, run *transferRun) bool {
	wt, base := run.to.Worktree(), strutil.FirstNonEmpty(run.base, run.to.ParkBase())
	remote, err := e.remote(root)
	if err != nil {
		return false
	}
	n, _, code := e.gitOut(ctx, wt, "rev-list", "--count", "HEAD", "--not", base, git.RemoteBase(ctx, e.Git, wt, remote, base))
	return code == 0 && n == "0"
}

// handedOffBranch is the pushed branch the issue's latest handoff comment names,
// fetched, "" when there is none to continue: another issue's branch, one a slot
// or queued PR still works on (a bundle that went on without this issue), or one
// the remote no longer has. A local copy with commits the remote lacks refuses:
// the check-out resets it onto the remote's.
func (e Env) handedOffBranch(ctx context.Context, root string, be Board, it *backlog.Item) (string, error) {
	branch := e.latestHandoffBranch(ctx, root, be, it.ID)
	if key, ok := worker.BranchIssue(branch); !ok || key != it.IssueKey() {
		return "", nil
	}
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return "", err
	}
	if slices.ContainsFunc(reg.Slots(), func(s *worker.Slot) bool { return s.Branch() == branch }) ||
		slices.ContainsFunc(reg.PRs(), func(q worker.QueuedPR) bool { return q.Branch == branch }) {
		return "", nil
	}
	remote, err := e.remote(root)
	if err != nil {
		return "", blocked(blockedby.Fetch, "%v", err)
	}
	if has, err := e.remoteHas(ctx, root, remote, branch); err != nil || !has {
		return "", err
	}
	tracking := "refs/remotes/" + remote + "/" + branch
	if _, errOut, code := e.gitOut(ctx, root, "fetch", "-q", remote, "--", "refs/heads/"+branch+":"+tracking); code != 0 {
		return "", blocked(blockedby.Fetch, "could not fetch %s from %s: %s", branch, remote, errOut)
	}
	if _, _, code := e.gitOut(ctx, root, "rev-parse", "--verify", "-q", "refs/heads/"+branch); code == 0 {
		if pushed, err := e.isAncestor(ctx, root, "refs/heads/"+branch, tracking); err != nil || !pushed {
			return "", blocked(blockedby.SlotBusy, "the local %s has commits that %s lacks: push them or delete the local branch, and retry", branch, remote)
		}
	}
	return branch, nil
}

// checkout puts the pushed work branch into the receiver's worktree: after the
// reset guard's clean check, `git switch -C <branch> origin/<branch>`. With no
// work branch to continue (the sender was parked already) it cuts the issue's
// usual branch from the base the issue routes to instead.
func (e Env) checkout(ctx context.Context, root string, run *transferRun) error {
	name, wt := run.to.Name(), run.to.Worktree()
	if run.branch == "" || worker.IsPark(run.branch) || run.branch == run.to.Base() {
		run.branch = worker.BranchName(name, run.id, run.it.Title)
		return e.cutOnRoute(ctx, root, name, run.id, run.branch, run.base, run.tag, run.start)
	}
	branch := run.branch
	if _, err := e.Worker.ResetFrom(root, name, run.id, branch, run.checkoutBase, true); err != nil {
		return err
	}
	if err := pushhook.Install(ctx, e.Git, root, wt); err != nil {
		return err
	}
	if cur, _, _ := e.gitOut(ctx, wt, "symbolic-ref", "--short", "-q", "HEAD"); cur == branch {
		return nil
	}
	remoteName, err := e.remote(root)
	if err != nil {
		return err
	}
	start := remoteName + "/" + branch
	if _, _, code := e.gitOut(ctx, wt, "rev-parse", "--verify", "-q", "refs/remotes/"+start); code != 0 {
		start = branch
	}
	if _, errOut, code := e.gitOut(ctx, wt, "switch", "-q", "-C", branch, start); code != 0 {
		return unavailable("could not check out %s in %s: %s", branch, filepath.Base(wt), errOut)
	}
	return nil
}

// planBranchCheckout refuses, before anything moves, a transfer whose work
// branch is checked out in a worktree the transfer cannot free: git would
// refuse the receiver's check-out after the claim had moved. A branch the sender
// holds parks off with it. A queued PR's branch still on its freed sender's
// worktree is detached there (run.detach). A human-held issue's branch comes from
// its open PR, else from its latest handoff comment.
func (e Env) planBranchCheckout(ctx context.Context, root string, be Board, run *transferRun) error {
	switch {
	case run.sender != nil:
		run.branch = run.sender.Branch()
	case run.rec != nil:
		run.branch = run.rec.Branch
	case run.fromHuman:
		prs, err := e.openPRIssuesExcept(ctx, be, "")
		if err != nil {
			return wrap(err)
		}
		if pr := prs[run.it.IssueKey()]; worker.RoundBranch(pr.Branch) {
			run.branch = pr.Branch
		} else if run.branch, err = e.handedOffBranch(ctx, root, be, run.it); err != nil {
			return wrap(err)
		}
	}
	if run.branch == "" || worker.IsPark(run.branch) || run.branch == run.to.Base() {
		return nil
	}
	// An adopted PR's branch may never have been fetched here (a support one).
	if run.rec != nil && run.rec.Adopted {
		remote, err := e.remote(root)
		if err != nil {
			return blocked(blockedby.Fetch, "%v", err)
		}
		if _, errOut, code := e.gitOut(ctx, root, "fetch", "-q", remote, "--", "refs/heads/"+run.branch+":refs/remotes/"+remote+"/"+run.branch); code != 0 {
			return blocked(blockedby.Fetch, "could not fetch %s from %s: %s", run.branch, remote, errOut)
		}
	}
	same := func(a, b string) bool {
		if a == b {
			return true
		}
		ra, ea := filepath.EvalSymlinks(a)
		rb, eb := filepath.EvalSymlinks(b)
		return ea == nil && eb == nil && ra == rb
	}
	for _, wt := range e.worktreesOn(ctx, root, run.branch) {
		switch {
		case same(wt, run.to.Worktree()):
			if run.rec != nil || run.fromHuman {
				remote, err := e.remote(root)
				if err != nil {
					return blocked(blockedby.Fetch, "%v", err)
				}
				run.checkoutBase = "refs/remotes/" + remote + "/" + run.branch
			} else if run.sender != nil {
				// A half-done transfer: the receiver already has the sender's
				// branch checked out, so its commits are the task's own. The
				// sender's commits may not be pushed, so use the local branch.
				run.checkoutBase = "refs/heads/" + run.branch
			}
		case run.sender != nil && same(wt, run.sender.Worktree()):
		case run.rec != nil && run.rec.From != "" && func() bool {
			s := worker.LoadRegistryTolerant(root).Slot(run.rec.From)
			return s != nil && same(wt, s.Worktree())
		}():
			run.detach = wt
		default:
			return blocked(blockedby.SlotBusy, "%s is checked out in %s, which this transfer cannot free: switch that worktree off it (`git -C %s switch --detach`) and retry", run.branch, wt, wt)
		}
	}
	return nil
}

// worktreesOn lists the worktrees of the repository that have branch checked out.
func (e Env) worktreesOn(ctx context.Context, root, branch string) []string {
	if branch == "" {
		return nil
	}
	out, _, code := e.gitOut(ctx, root, "worktree", "list", "--porcelain")
	if code != 0 {
		return nil
	}
	var found []string
	for _, w := range git.ParseWorktrees(out) {
		if w.Branch == branch {
			found = append(found, w.Path)
		}
	}
	return found
}
