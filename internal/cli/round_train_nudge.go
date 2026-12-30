package cli

import (
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/strutil"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// waitingPR is a PR that waits for a merge: a done slot's PR or one parked in
// the review queue. The readiness fields come from roundtick.ReadinessOf,
// the one rule the tick and the nudge share.
type waitingPR struct {
	PR, Base   string
	Slot       string // the slot that holds the PR, or the queued record's origin slot
	Branch     string
	Reviewed   bool
	ReadySince time.Time
	Immediate  bool
	ReadErr    string // why the readiness inputs failed to read; Reviewed is false then
	// BaseMoved is set when the forge shows the PR on another base than Base:
	// the tick sends it to its own gate, so the nudge does too.
	BaseMoved bool
}

// trainNudge is a base whose reviewed PRs are due for landing: a train, or a
// lone gate when the configured fill deadline expires.
type trainNudge struct {
	Base       string
	PRs        []string
	Assign     *assignNudge
	Reason     string
	Wait       string
	ReadyCount int
	// Branches maps a PR number to its branch, for the preview cache key.
	Branches map[string]string
	// Conflicts and Blocked come from the `worker train --plan` preview: the
	// reviewed pairs that conflict and the PRs left out of Landable because of
	// them. Empty when the preview was skipped or found none.
	Conflicts []landing.TrainConflict
	Blocked   []landing.TrainBlocked
}

// Command is the train to run, the PR numbers as `rota worker train` takes them.
func (n trainNudge) Command() string {
	base := n.Base
	if base == "" {
		base = "<base>"
	}
	if len(n.PRs) == 1 {
		return fmt.Sprintf("rota worker gate %s --base %s", n.PRs[0], base)
	}
	return fmt.Sprintf("rota worker train %s --base %s", strings.Join(n.PRs, " "), base)
}

// Text is the nudge `round wait` and `round watch` print: one conflict line per
// clashing pair first, then the train line.
func (n trainNudge) Text() string {
	var out []string
	for _, c := range n.Conflicts {
		out = append(out, n.conflictLine(c))
	}
	return strings.Join(append(out, n.trainLine()), "\n")
}

// conflictLine warns of two reviewed PRs that conflict before a train is
// started, with the way out: land the first, then bring its base into the other.
func (n trainNudge) conflictLine(c landing.TrainConflict) string {
	first, second := c.A, c.B
	if slices.Contains(n.PRs, second) && !slices.Contains(n.PRs, first) {
		first, second = second, first
	}
	paths := ""
	if len(c.Paths) > 0 {
		paths = " on " + strings.Join(git.DisplayPaths(c.Paths), ", ")
	}
	return fmt.Sprintf("nudge\ttrain-conflict\t#%s conflicts with #%s%s; left out of the train\tland #%s first, then merge %s into #%s's branch or route the conflict to its worker",
		first, second, paths, first, dash(n.Base), second)
}

func (n trainNudge) trainLine() string {
	command := n.Command()
	if n.Assign != nil {
		if n.Assign.BeforeLanding {
			command = n.Assign.First() + "; then " + command
		} else {
			command += " (in background); " + n.Assign.WhileRunning()
		}
	}
	reason := ""
	if n.Reason != "" {
		reason = "; " + n.Reason
		if n.Wait != "" {
			reason += "; " + n.Wait
		}
	}
	if n.Reason != "" {
		count, noun, verb := fmt.Sprint(len(n.PRs)), "ready PRs", "wait"
		if len(n.PRs) == 1 {
			noun, verb = "ready PR", "waits"
		}
		if n.ReadyCount > len(n.PRs) {
			count = fmt.Sprintf("%d of %d", len(n.PRs), n.ReadyCount)
			noun = "ready PRs"
		}
		return fmt.Sprintf("nudge\ttrain\t%s %s %s on %s (%s)%s%s\t%s", count, noun, verb, dash(n.Base), strings.Join(prHashes(n.PRs), " "), reason, n.blockedNote(), command)
	}
	return fmt.Sprintf("nudge\ttrain\t%d reviewed PRs wait on %s (%s)%s\t%s",
		len(n.PRs), dash(n.Base), strings.Join(prHashes(n.PRs), " "), n.blockedNote(), command)
}

// blockedNote lists the order-blocked PRs and the landable PRs each conflicts with.
func (n trainNudge) blockedNote() string {
	var parts []string
	for _, b := range n.Blocked {
		parts = append(parts, fmt.Sprintf("#%s (conflicts with %s)", b.Target, strings.Join(prHashes(b.By), " ")))
	}
	if len(parts) == 0 {
		return ""
	}
	return "; order-blocked: " + strings.Join(parts, ", ")
}

// withPlan narrows a nudge to the largest conflict-free landable set of a train
// preview and records the pairs and PRs it left out. A preview that finds no
// conflict leaves the nudge as it was.
func (n trainNudge) withPlan(p *landing.TrainPlan) trainNudge {
	if p == nil || len(p.Landable) == 0 || len(p.Conflicts) == 0 {
		return n
	}
	n.PRs = p.Landable
	n.Conflicts, n.Blocked = p.Conflicts, p.Blocked
	return n
}

// planTrainNudge runs the `worker train --plan` preview quietly: it maps
// conflicts with git merge-tree, runs no tests and pushes nothing.
func planTrainNudge(c *Ctx, root, base string, prs []string) (*landing.TrainPlan, error) {
	quiet := *c
	quiet.Stderr = io.Discard
	run := runTrain(&quiet, root, trainRunOpts{Targets: prs, Base: base, Plan: true})
	if run.Err != nil {
		return nil, run.Err
	}
	return run.Result.Plan, nil
}

// trainPlanMemo remembers a preview per base and head SHAs for the life of the
// process, so a watch re-evaluating an unchanged queue never re-plans. A failed
// preview is remembered too: retrying it on every tick would repeat the fetch.
var trainPlanMemo = struct {
	sync.Mutex
	m map[string]trainPlanMemoEntry
}{m: map[string]trainPlanMemoEntry{}}

type trainPlanMemoEntry struct {
	plan *landing.TrainPlan
	err  error
}

// trainPlanKey names the queue by root, base, the base tip and each PR's local
// branch head. Local refs only, so it costs a few rev-parse calls.
func trainPlanKey(c *Ctx, root string, n trainNudge) string {
	rev := func(ref string) string {
		r, err := c.deps().Git(c.Context(), root, "rev-parse", "--verify", "-q", ref)
		if err != nil || r.ExitCode != 0 {
			return "?"
		}
		return strings.TrimSpace(r.Stdout)
	}
	remote, err := gitRemote(c, root)
	if err != nil {
		remote = "origin" // a key only: a bad git.remote must not fail the nudge
	}
	parts := []string{root, n.Base, rev(n.Base), rev(remote + "/" + n.Base)}
	for _, pr := range n.PRs {
		parts = append(parts, pr+"="+rev(n.Branches[pr]))
	}
	return strings.Join(parts, "|")
}

// planNudges applies the train preview to each nudge naming two or more PRs.
// The preview is read-only (a check-only gate per member: forge lookup and
// `git fetch`, then git merge-tree; no worktree, lock or .rota write). Advice
// only: no hook, or a preview that fails (base not checked out, forge
// unreachable), keeps the unplanned nudge.
func planNudges(c *Ctx, root string, ns []trainNudge) []trainNudge {
	plan := c.deps().TrainPlan
	if plan == nil {
		return ns
	}
	for i, n := range ns {
		if n.Base == "" || len(n.PRs) < 2 {
			continue
		}
		key := trainPlanKey(c, root, n)
		trainPlanMemo.Lock()
		e, hit := trainPlanMemo.m[key]
		trainPlanMemo.Unlock()
		if !hit {
			e.plan, e.err = plan(c, root, n.Base, n.PRs)
			// The preview fetched, so heads may have moved: remember it under
			// the state it left behind as well, which the next tick will read.
			post := trainPlanKey(c, root, n)
			trainPlanMemo.Lock()
			trainPlanMemo.m[key], trainPlanMemo.m[post] = e, e
			trainPlanMemo.Unlock()
		}
		if e.err == nil {
			ns[i] = n.withPlan(e.plan)
		}
	}
	return ns
}

// readyTrainNudges is the nudges due now. baseOverride is the caller's --base,
// "" for a verb that has none.
func readyTrainNudges(c *Ctx, root, baseOverride string) []trainNudge {
	// An invalid train key is refused as the tick refuses it; an unrelated
	// invalid round key must not hide legacy nudges, so read only these keys.
	fill, err := roundcfg.TrainFillFromConfig(c.projectConfig(root))
	if err != nil {
		return nil
	}
	waiting := waitingPRs(c, root, baseOverride)
	ns := trainNudgesWithFill(waiting, fill, c.deps().Now())
	if len(ns) == 0 {
		return nil
	}
	if left := notLanding(c, root, waiting); len(left) < len(waiting) {
		waiting = left
		ns = trainNudgesWithFill(waiting, fill, c.deps().Now())
	}
	// The land lock only filters advice. Check it after computing readiness
	// so an empty result never contends with an actual gate.
	gate, _ := c.deps().workerEnv().LandGate(c.Context(), root)
	ns = planNudges(c, root, gatedNudgesDropped(ns, waiting, gate))
	if len(ns) > 0 {
		n := freeSlotAssignment(c, root)
		for i := range ns {
			ns[i].Assign = n
		}
	}
	return ns
}

// gatedNudgesDropped drops a nudge whose PRs a running gate or train all
// holds: a nudge to land them says nothing new. A nudge with one PR outside
// the gate stays, as does everything under a holder that names no slot or PR
// (All): the nudge is advice.
func gatedNudgesDropped(ns []trainNudge, waiting []waitingPR, gate worker.LandGate) []trainNudge {
	if !gate.Held || gate.All || len(gate.Slots) == 0 {
		return ns
	}
	slotOf := map[string]string{}
	for _, w := range waiting {
		if n, ok := worker.PRRefNumber(w.PR); ok {
			slotOf[fmt.Sprint(n)] = w.Slot
		}
	}
	var out []trainNudge
	for _, n := range ns {
		inside := len(n.PRs) > 0
		for _, pr := range n.PRs {
			if !gate.Slots[slotOf[pr]] {
				inside = false
			}
		}
		if !inside {
			out = append(out, n)
		}
	}
	return out
}

// trainHoldingLines reads current progress without consuming changed-only
// notices or running a tick. Status can show elapsed time while watch sleeps.
func trainHoldingLines(c *Ctx, root string) []string {
	fill, err := roundcfg.TrainFillFromConfig(c.projectConfig(root))
	if err != nil || !fill.Enabled() {
		return nil
	}
	now := c.deps().Now()
	var lines []string
	for _, g := range fill.Group(fillPRs(waitingPRs(c, root, ""))) {
		if d := fill.Decide(g.Base, g.Fill, 0, now); d.Holding != "" {
			lines = append(lines, d.Holding)
		}
	}
	return lines
}

func prHashes(prs []string) []string {
	out := make([]string, len(prs))
	for i, p := range prs {
		out[i] = "#" + p
	}
	return out
}

// trainNudgesWithFill groups reviewed PRs by base and proposes due groups from
// the shared roundcfg decision. The zero policy preserves the legacy nudge at
// two reviewed PRs.
func trainNudgesWithFill(waiting []waitingPR, fill roundcfg.TrainFill, now time.Time) []trainNudge {
	branches := map[string]string{}
	moved := map[string]bool{}
	for _, w := range waiting {
		if n, ok := worker.PRRefNumber(w.PR); ok {
			branches[fmt.Sprint(n)] = w.Branch
			moved[fmt.Sprint(n)] = w.BaseMoved && !w.Immediate
		}
	}
	var out []trainNudge
	for _, g := range fill.Group(fillPRs(waiting)) {
		// A bypass PR goes to an individual gate, as the tick sends it.
		for _, id := range g.Bypass {
			reason := "review disabled; ready time unavailable, land now"
			if moved[id] {
				reason = "base moved on the forge; land now"
			}
			out = append(out, trainNudge{Base: g.Base, PRs: []string{id}, Reason: reason, Wait: fill.Wait(time.Time{}, now), ReadyCount: 1, Branches: branches})
		}
		cs := g.Fill
		sort.Slice(cs, func(i, j int) bool {
			return len(cs[i].ID) < len(cs[j].ID) || len(cs[i].ID) == len(cs[j].ID) && cs[i].ID < cs[j].ID
		})
		d := fill.Decide(g.Base, cs, 0, now)
		if len(d.Land) > 0 {
			out = append(out, trainNudge{Base: g.Base, PRs: d.Land, Reason: d.Reason, Wait: d.Wait, ReadyCount: d.Count, Branches: branches})
		}
	}
	return out
}

// fillPRs is the reviewed waiting PRs, one per PR number, as the shared fill
// grouping takes them: the tick feeds the same shape. A PR the forge no longer
// lists as open is dropped by openOnly before this, which also flags BaseMoved;
// Immediate and BaseMoved bypass here as they do in the tick.
func fillPRs(waiting []waitingPR) []roundcfg.FillPR {
	var out []roundcfg.FillPR
	seen := map[int]bool{}
	for _, w := range waiting {
		n, ok := worker.PRRefNumber(w.PR)
		if !w.Reviewed || !ok || seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, roundcfg.FillPR{ID: fmt.Sprint(n), Base: w.Base, Ready: w.ReadySince, Bypass: w.Immediate || w.BaseMoved})
	}
	return out
}

// waitingPRs reads the registry for the PRs that wait for a merge. Tolerant: a
// nudge is advice, so an unreadable registry or branch reads as nothing waiting.
func waitingPRs(c *Ctx, root, baseOverride string) []waitingPR {
	reg := worker.LoadRegistryTolerant(root)
	state := roundtick.State{}
	if round, ok := reg.Round(); ok {
		if cd, ok := c.CommonDirOK(root); ok {
			var err error
			state, err = roundtick.LoadState(cd, round)
			if err != nil {
				c.Warn("%v", err)
				return nil
			}
		}
	}
	out, err := waitingPRsWithState(c, root, state, baseOverride)
	if err != nil {
		c.Warn("%v", err)
	}
	return out
}

// waitingPRsWithState lists the waiting PRs with their readiness. A PR whose
// readiness inputs failed to read is listed not ready, and the error comes
// back with it for the caller to report. baseOverride replaces each row's Base
// with the one it lands on; readiness still reads the recorded base.
func waitingPRsWithState(c *Ctx, root string, state roundtick.State, baseOverride string) ([]waitingPR, error) {
	reg := worker.LoadRegistryTolerant(root)
	cfg := c.projectConfig(root)
	reads := roundtick.ReadReadiness(cfg, func() (worker.BounceStore, error) { return c.deps().workerEnv().BounceStore(root) })
	var readErrs []error
	vc := shipVerdict(c, root, root)
	defBase := ""
	// prBody reads a waiting PR's body, once per PR per pass, so the Door line
	// raises the depth here as it does at the gate. A local forge or a missing
	// CLI means no Door; any other failure is an error, which leaves the PR not
	// ready (reviewOff needs a clean resolve).
	type bodyRead struct {
		body string
		err  error
	}
	bodies := map[int]bodyRead{}
	prBody := func(pr string) func() (string, error) {
		n, ok := worker.PRRefNumber(pr)
		if !ok {
			return nil
		}
		return func() (string, error) {
			if r, seen := bodies[n]; seen {
				return r.body, r.err
			}
			var r bodyRead
			f, err := c.deps().forge(c.Context(), cfg, "", root)
			switch {
			case errors.Is(err, tracker.ErrLocalForge) || tracker.IsCLIMissing(err):
			case err != nil:
				r.err = err
			default:
				var info tracker.PRInfo
				info, r.err = f.PRView(c.Context(), n)
				r.body = info.Body
			}
			bodies[n] = r
			return r.body, r.err
		}
	}
	// resolveDepth is shared by readiness without a recorded review and the
	// stale-cross relaxation. Failed reads never switch either requirement off.
	resolveDepth := func(branch, pr, base string) func() (worker.ReviewDepth, error) {
		return sync.OnceValues(func() (worker.ReviewDepth, error) {
			if base == "" {
				if defBase == "" {
					defBase = defaultBase(c, root)
				}
				base = defBase
			}
			remote, err := gitRemote(c, root)
			if err != nil {
				return worker.ReviewDepth{}, err
			}
			// The gate's span: a local base that lags would add other PRs' files.
			base = git.RemoteBase(c.Context(), c.deps().Git, root, remote, base)
			inputs, err := worker.BuildReviewInputs(c.Context(), worker.ReviewInputOptions{
				Config: worker.ParseGateConfig(cfg), Root: root, Dir: root, Branch: branch,
				Span: base + "..." + branch, Git: c.deps().Git, TargetPRBody: prBody(pr),
				Issues: func() (worker.ReviewIssues, error) {
					return c.deps().issuesOrNone(c.Context(), cfg, root, cachedReads)
				},
			})
			if err != nil {
				return worker.ReviewDepth{}, err
			}
			return inputs.Resolve(c.Context())
		})
	}
	reviewed := func(branch, issue, target, pr, base string, doneAt time.Time) (roundtick.Readiness, string) {
		if branch == "" {
			return roundtick.Readiness{}, ""
		}
		r, err := c.deps().Git(c.Context(), root, "rev-parse", "--verify", "-q", branch)
		if err != nil || r.ExitCode != 0 {
			return roundtick.Readiness{}, ""
		}
		head := strings.TrimSpace(r.Stdout)
		rd, err := reads.Of(roundtick.ReadinessPR{
			Head: head, PR: pr, Target: target, Issue: issue, State: state, DoneAt: doneAt,
			Records: vc.Store.Branch(vc.Repo, branch), Depth: resolveDepth(branch, pr, base),
		})
		if err != nil {
			readErrs = append(readErrs, fmt.Errorf("PR %s held: %w", pr, err))
			return rd, strutil.FirstLine(err.Error())
		}
		return rd, ""
	}
	var out []waitingPR
	for _, s := range reg.Slots() {
		if s.PR() != "" && worker.IsDone(s.State()) {
			at, _ := stamp.Parse(s.ActiveAt())
			if event := s.Event(); event != nil && (event.Kind == "done" || event.Kind == "review-reply") {
				if doneAt, err := stamp.Parse(event.TS); err == nil {
					at = doneAt
				}
			}
			rd, readErr := reviewed(s.Branch(), s.HeldID(), s.Name(), s.PR(), s.Base(), at)
			out = append(out, waitingPR{PR: s.PR(), Slot: s.Name(), Branch: s.Branch(), Base: s.Base(), Reviewed: rd.Ready, ReadySince: rd.Since, Immediate: rd.Immediate, ReadErr: readErr})
		}
	}
	for _, q := range reg.PRs() {
		if q.PR != "" {
			rd, readErr := reviewed(q.Branch, q.Issue, q.From, q.PR, q.Base, time.Time{})
			out = append(out, waitingPR{PR: q.PR, Slot: q.From, Branch: q.Branch, Base: q.Base, Reviewed: rd.Ready, ReadySince: rd.Since, Immediate: rd.Immediate, ReadErr: readErr})
		}
	}
	if defBase == "" && baseOverride == "" && slices.ContainsFunc(out, func(w waitingPR) bool { return w.Base == "" }) {
		defBase = defaultBase(c, root)
	}
	out = landingBases(out, baseOverride, defBase)
	return openOnly(c, root, out), errors.Join(readErrs...)
}

// openOnly drops the PRs the forge no longer lists as open: gate and train
// merge a PR without clearing its registry row at once. It also flags BaseMoved
// on a PR the forge shows on another base than the one it lands on, by the
// tick's test (roundtick.BaseMoved). With no known base nothing moved. A forge that cannot answer (or a PR
// number that does not parse) keeps the row, since the nudge is advice and a
// stale name beats a missing one.
func openOnly(c *Ctx, root string, waiting []waitingPR) []waitingPR {
	if len(waiting) == 0 {
		return waiting
	}
	open, ok := c.deps().workerEnv().OpenPRBases(c.Context(), root)
	if !ok {
		return waiting
	}
	var out []waitingPR
	for _, w := range waiting {
		if n, parsed := worker.PRRefNumber(w.PR); parsed {
			forgeBase, listed := open[n]
			if !listed {
				continue
			}
			w.BaseMoved = w.Base != "" && roundtick.BaseMoved(forgeBase, w.Base)
		}
		out = append(out, w)
	}
	return out
}

// defaultBase is the base a PR with no recorded base merges into, "" when it
// cannot be resolved. Tolerant like the rest of the nudge. resolveBase already
// tries git.baseBranch first, so "" means no base is knowable at all; empty-base
// PRs then stay in their own group, apart from PRs with an explicit base, and
// the nudge may under-report a train. Advice only, so that degrade is accepted.
func defaultBase(c *Ctx, root string) string {
	base, ok, err := resolveBase(c.Context(), c.deps(), root)
	if err != nil || !ok {
		return ""
	}
	return base
}

// landingBases names on each PR the base it lands on, so a done slot (empty
// base) and a queued PR (explicit base) on the same branch group together.
func landingBases(waiting []waitingPR, override, def string) []waitingPR {
	for i := range waiting {
		waiting[i].Base = roundtick.LandingBase(override, waiting[i].Base, def)
	}
	return waiting
}

// trainNudgeData is the nudges as the `trainNudge` JSON array, nil when none.
func trainNudgeData(ns []trainNudge) []any {
	if len(ns) == 0 {
		return nil
	}
	rows := make([]any, 0, len(ns))
	for _, n := range ns {
		o := jsonx.NewObject()
		o.Set("base", n.Base)
		o.Set("prs", jsonx.Strings(n.PRs))
		o.Set("command", n.Command())
		setIf(o, "reason", n.Reason)
		o.Set("conflicts", trainConflictsData(n.Conflicts))
		o.Set("orderBlocked", trainBlockedData(n.Blocked))
		if n.Assign != nil {
			a := n.Assign.data()
			a.Set("command", n.Assign.Command()+" --agent "+n.Assign.Slot)
			key := "assignWhileRunning"
			if n.Assign.BeforeLanding {
				key = "assignFirst"
			}
			o.Set(key, a)
		}
		rows = append(rows, o)
	}
	return rows
}

// trainNudgeLines is the nudges as text lines.
func trainNudgeLines(ns []trainNudge) []string {
	var out []string
	for _, n := range ns {
		out = append(out, strings.Split(n.Text(), "\n")...)
	}
	return out
}

// addTrainNudge sets the `trainNudge` array on d and returns text with the
// nudge lines appended, when reviewed PRs on one base are due. Shared
// by `round watch` and `round tick` (`round wait` builds its own): a tick that merged nothing
// still leaves the nudge, since PRs the autopilot held or has not reached wait.
func addTrainNudge(c *Ctx, root, baseOverride string, d *jsonx.Object, text []string) []string {
	nudges := readyTrainNudges(c, root, baseOverride)
	rows := trainNudgeData(nudges)
	if rows == nil {
		return text
	}
	d.Set("trainNudge", rows)
	return append(text, trainNudgeLines(nudges)...)
}

// nudgeSeenFile records the train nudge the watch last reported.
const nudgeSeenFile = "round-watch-nudge.json"

// nudgeSignature names a nudge set and the gate state it was read under: the
// base and PRs of every nudge, and the land lock's holder.
func nudgeSignature(ns []trainNudge, gate worker.LandGate) string {
	var parts []string
	for _, n := range ns {
		parts = append(parts, n.Base+":"+strings.Join(n.PRs, ","))
	}
	sort.Strings(parts)
	state := "free"
	if gate.Held {
		state = "held:" + gate.Holder
	}
	return strings.Join(parts, ";") + "|" + state
}

// addWatchTrainNudge is addTrainNudge for `round watch`: a re-armed watch
// reports a nudge once per waiting PR set and gate state, then stays quiet
// until either moves. An empty set clears the record, so a PR that waits again
// is news.
func addWatchTrainNudge(c *Ctx, root, cd, baseOverride string, d *jsonx.Object, text []string) []string {
	nudges := readyTrainNudges(c, root, baseOverride)
	path := rotastate.File(cd, nudgeSeenFile)
	if len(nudges) == 0 {
		_ = os.Remove(path)
		return text
	}
	gate, _ := c.deps().workerEnv().LandGate(c.Context(), root)
	sig := nudgeSignature(nudges, gate)
	if prev, err := os.ReadFile(path); err == nil && string(prev) == sig {
		return text
	}
	// A failed write only repeats a nudge.
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = fsio.WriteFileAtomic(path, []byte(sig))
	}
	d.Set("trainNudge", trainNudgeData(nudges))
	return append(text, trainNudgeLines(nudges)...)
}
