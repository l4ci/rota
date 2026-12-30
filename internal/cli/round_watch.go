package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/escalation"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundhook"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// roundWatch is `rota round watch`: `round wait` for a session that must stay
// free. It is meant to run in the background, one at a time; the harness wakes
// the orchestrator when it exits, and the orchestrator re-arms it.
func roundWatch(fs *flag.FlagSet) RunFunc {
	heartbeat := fs.Float64("heartbeat", roundwatch.DefaultHeartbeat.Seconds(), "seconds after which the watch returns even if nothing changed")
	poll := fs.Float64("poll", 30, "seconds between registry checks")
	forgePoll := fs.Float64("forge-poll", 120, "seconds between forge checks (escalation answers, PR states); 0 never asks the forge")
	settle := fs.Float64("settle", 5, "seconds between the two pane captures of one classification")
	lines := fs.Int("lines", 60, "pane lines to classify")
	autopilot := fs.Bool("autopilot", false, "run a round tick on every wake and wake the orchestrator only for something new (needs autonomy.level auto)")
	base := fs.String("base", "", "with --autopilot: the cycle branch PRs merge into (default each PR's recorded base)")
	return holderPIDFlag(fs, "with --autopilot: orchestrator pid for the lease, when its ancestry cannot be read", func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *heartbeat <= 0 || *poll <= 0 {
			return Result{}, Usage("--heartbeat and --poll must be positive")
		}
		if *forgePoll < 0 || *settle < 0 {
			return Result{}, Usage("--forge-poll and --settle must not be negative")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if worker.IsSolo(root) {
			return Result{}, &Error{Exit: ExitUnavailable, Message: "a solo round has no panes to watch",
				Hint: "solo workers report through rota round report; call rota round wait"}
		}
		set, err := c.deps().roundSettings(root, roundConfigUsage)
		if err != nil {
			return Result{}, err
		}
		if *autopilot && !set.Autopilot {
			return Result{}, Refused("the autopilot runs only under autonomy.level auto").WithHint("rota config set autonomy.level auto")
		}
		cd, err := c.CommonDir(root)
		if err != nil {
			return Result{}, Resolution("%v", err)
		}
		lenv := c.deps().LeaseEnv()
		release, err := roundlease.Arm(lenv, cd, c.deps().PID(), secs(*heartbeat), *autopilot)
		if err != nil {
			var ae *roundlease.ArmedError
			if errors.As(err, &ae) {
				return Result{}, Refused("%s", ae.Error()).WithHint("one watch is enough: leave it running")
			}
			return Result{}, err
		}
		defer release()

		ctx, stop := c.workerContext()
		defer stop()
		ts := c.trackStatus("round watch")
		ok := false
		defer func() { ts.Finish(ok) }()
		warned := &watchWarned{}
		wenv := workerEnvCtx(c, ctx)
		env := roundwatch.Env{
			Now: c.deps().Now,
			Sleep: func(ctx context.Context, d time.Duration) {
				select {
				case <-ctx.Done():
				case <-time.After(d):
				}
			},
			Wait: func(ctx context.Context, d time.Duration) (*roundwatch.SlotNews, error) {
				// The timeout covers one whole classification (its settle gap),
				// or a wait that ends mid-capture would never see a slot.
				res, err := wenv.Wait(ctx, root, watchWaitOpts(d, secs(*settle), *lines, unverifiableAfter(c, root)))
				var we *exitcode.Error
				if errors.As(err, &we) && we.Exit == exitcode.ExitResolution {
					return nil, roundwatch.ErrNothingToWatch
				}
				if err != nil {
					return nil, err
				}
				if res.TimedOut {
					return nil, nil
				}
				return &roundwatch.SlotNews{Slot: res.Slot, State: strings.ToLower(res.State), Evidence: res.Evidence, Source: res.Source}, nil
			},
			Questions: func() (*roundwatch.SlotNews, []string, error) {
				news, typed, err := worker.TakeQuestion(root, nil)
				if news == nil {
					return nil, typed, err
				}
				return &roundwatch.SlotNews{Slot: news.Slot, State: strings.ToLower(news.State), Evidence: news.Evidence, Source: news.Source}, typed, err
			},
			OnHeartbeat: func() { _ = worker.ClearPromptSeen(root) },
			Local:       func() roundwatch.Snapshot { return roundwatch.LocalSnapshot(wenv, root) },
			Forge:       func(ctx context.Context) roundwatch.Snapshot { return watchForge(ctx, c, root, warned) },
		}
		st := roundwatch.NewSeenStore(cd)
		env.Seen, env.Mark = st.Seen, st.Mark
		opts := roundwatch.Opts{Heartbeat: secs(*heartbeat), Poll: secs(*poll), ForgeEvery: secs(*forgePoll)}
		if !*autopilot {
			res, err := roundwatch.Run(ctx, env, opts)
			if err != nil {
				return Result{}, err
			}
			ok = ctx.Err() == nil
			return watchResult(c, root, cd, "", lenv, res, nil, ""), nil
		}
		res, err := autopilotWatch(c, ctx, env, opts, set, root, cd, lenv, *base, c.holderPID, secs(*poll))
		ok = err == nil && ctx.Err() == nil
		return res, err
	})
}

// watchWaitOpts is one wait of the watch. The timeout covers a whole
// classification (its settle gap), or a wait that ends mid-capture would never
// see a slot. RememberPrompts keeps a re-armed watch from exiting at once for a
// permission prompt it already returned (#3088).
func watchWaitOpts(d, settle time.Duration, lines int, unverifiable time.Duration) worker.WaitOpts {
	return worker.WaitOpts{Timeout: d + settle + 2*time.Second, Settle: settle, Lines: lines, UnverifiableAfter: unverifiable, RememberPrompts: true}
}

func secs(f float64) time.Duration { return time.Duration(f * float64(time.Second)) }

// watchWarned is the warn-once state of one watch loop: which conditions it
// has already reported, so a poll that sees the same outage again stays quiet.
type watchWarned struct {
	// reviewSkipNoted is set once the watch has said its review poll is
	// skipped (the round config does not load).
	reviewSkipNoted bool
	// mergedMarkNoted is set once the watch has warned that it could not
	// write the merged-PR mark to the registry.
	mergedMarkNoted bool
	// maintainerWarnings is the last forge pass's warning set. Recovered
	// warnings may be reported again if they recur, unchanged outages do not spam.
	maintainerWarnings map[string]bool
}

// watchForge asks the forge what the registry cannot know: it records answered
// escalations (as `round escalate check` does), reads each slot's PR state
// from `round status` and looks for review input on each done slot's PR (under
// round.reviewLoop auto it relays that input to the worker instead). A forge that cannot be reached leaves the entries out,
// which reads as no change.
func watchForge(ctx context.Context, c *Ctx, root string, w *watchWarned) roundwatch.Snapshot {
	out := roundwatch.Snapshot{}
	c.deps().freshReads()
	env := c.deps().escalationEnv()
	if res, err := escalation.Check(ctx, env, root, nil); err == nil {
		for _, r := range res.Reports {
			out[roundwatch.EscalationStatusKey(r.Entry.ID)] = r.Status
		}
	}
	renv := roundEnv(c, ctx, root)
	// The real combined forge exposes the issue backend. A custom round
	// environment may supply only round.Forge (and its own Board); do not
	// bypass that boundary by constructing a different tracker behind it.
	if _, ok := renv.Forge.(tracker.IssueTracker); ok {
		renv = withBoard(c, root, renv)
	}
	merged := map[string]bool{}
	if rep, err := renv.Status(ctx, root); err == nil { // a bad round.* key is noted once by the config load below
		for _, r := range rep.Rows {
			if r.PR != "" && r.PRState != "" {
				out[roundwatch.PRStateKey(r.Name)] = r.PRState
				merged[r.Name] = r.PRState == "merged"
			}
		}
		if err := round.MarkMergedDone(root, merged); err != nil && !w.mergedMarkNoted {
			w.mergedMarkNoted = true
			c.Warn("merged-PR mark skipped: registry write failed: %v", err)
		}
		_, warnings := refreshMaintainerSnapshot(ctx, c, root, renv)
		nextWarnings := map[string]bool{}
		for _, warning := range warnings {
			if !w.maintainerWarnings[warning] && !nextWarnings[warning] {
				c.Warn("%s", warning)
			}
			nextWarnings[warning] = true
		}
		w.maintainerWarnings = nextWarnings
	}
	set, err := c.deps().roundSettings(root, roundConfigUsage)
	if err != nil {
		if !w.reviewSkipNoted {
			w.reviewSkipNoted = true
			c.Warn("review poll skipped: round config does not load: %v", err)
		}
		return out
	}
	// Tolerant: the watch poll cannot refuse; a corrupt registry reads as no slots.
	for _, s := range worker.LoadRegistryTolerant(root).Slots() {
		if s.PR() == "" || !worker.IsDone(s.State()) {
			continue
		}
		if o := reviewStep(c, root, set, s.Name()); o.Pending {
			out[roundwatch.ReviewKey(s.Name())] = roundwatch.ReviewValue(o.Detail, o.Batch)
		}
	}
	for k, v := range supportSnapshot(ctx, renv, root) {
		out[k] = v
	}
	return out
}

func watchResult(c *Ctx, root, cd, baseOverride string, lenv roundlease.Env, res roundwatch.Result, tick *roundtick.Result, stopped string) Result {
	// Both gate cues share one snapshot; a read failure is not an empty ledger.
	entries, ledgerErr := ledger.Load(root)
	if ledgerErr != nil {
		c.Warn("gate cues skipped: ledger could not be read: %v", ledgerErr)
	}
	roundNumber := 0
	if l, _, err := lenv.Read(cd); err == nil {
		roundNumber = l.Round
	}
	d := jsonx.NewObject()
	d.Set("reason", res.Reason)
	d.Set("waited", res.Waited.Seconds())
	d.Set("round", roundNumber)
	var text []string
	if n := res.Slot; n != nil {
		d.Set("slot", n.Slot)
		d.Set("state", n.State)
		d.Set("evidence", n.Evidence)
		d.Set("source", n.Source)
		text = append(text, fmt.Sprintf("slot\t%s\t%s\t%s", n.Slot, n.State, slotEvidenceText(n.Evidence)))
		if ledgerErr == nil {
			if note := slotGateNote(c, root, n, entries); note != "" {
				d.Set("gateNote", note)
				text = append(text, "gate\t"+note)
			}
		}
	}
	changes := make([]any, 0, len(res.Changes))
	for _, ch := range res.Changes {
		o := jsonx.NewObject()
		o.Set("key", ch.Key.String())
		o.Set("from", ch.From)
		o.Set("to", ch.To)
		if id, kind, to, ok := roundwatch.SupportChange(ch); ok {
			o.Set("issue", id)
			o.Set("kind", kind)
			changes = append(changes, o)
			text = append(text, fmt.Sprintf("support: %s %s %s", id, kind, to))
			continue
		}
		changes = append(changes, o)
		if ch.Key == roundwatch.GateKey && ch.To == "" && ledgerErr == nil {
			text = append(text, gateReleasedText(entries, ch.From))
			continue
		}
		text = append(text, fmt.Sprintf("change\t%s\t%s -> %s", ch.Key.String(), dash(ch.From), dash(ch.To)))
	}
	d.Set("changes", changes)
	digest := roundhook.ExitDigest(workerEnvCtx(c, c.Context()), root, roundNumber)
	d.Set("digest", digest)
	if tick != nil {
		// Status and explicit ticks keep the full drift list. The watch
		// reports a missing PR once, then again only when it becomes news.
		visible := *tick
		visible.NeedsYou = nil
		for _, it := range tick.NeedsYou {
			if it.Kind == "drift" && strings.HasPrefix(it.Target, round.BranchNoPR+" ") && !slices.Contains(tick.New, it) {
				continue
			}
			visible.NeedsYou = append(visible.NeedsYou, it)
		}
		d.Set("autopilot", tickData(visible))
		if res.Reason == roundwatch.ReasonHeartbeat {
			visible.Holding = tick.FillStatus
		}
		if l := tickLines(visible); l != "nothing to do" {
			text = append(text, l)
		}
	}
	if n := res.Slot; n != nil && tick == nil { // a running autopilot assigns by itself
		if an := assignNudgeFor(c, root, n.Slot); an != nil {
			d.Set("assignNudge", an.data())
			text = append(text, an.Text())
		}
	}
	text = addWatchTrainNudge(c, root, cd, baseOverride, d, text)
	if stopped != "" {
		d.Set("autopilotStopped", stopped)
		text = append(text, "autopilot\tstopped\t"+stopped)
	}
	f, stale, serr := staleBinaryOncePerRound(c, cd, roundNumber)
	if stale {
		d.Set("staleBinary", staleData(f))
		text = append(text, "warning\t"+f.Detail()+"; rebuild: "+f.Rebuild)
	}
	if serr != nil {
		d.Set("staleBinaryError", serr.Error())
		text = append(text, "warning\tstale-binary check: "+serr.Error())
	}
	if len(text) == 0 || res.Reason == roundwatch.ReasonHeartbeat {
		text = append(text, res.Reason+"\t"+digest)
	}
	return Result{Data: d, Text: strings.Join(text, "\n")}
}

// errRosterChanged ends a running autopilot whose armed roster no longer
// matches the config: a tick would assign to a slot the maintainer retired.
var errRosterChanged = errors.New("config-changed: round.roster differs from the value this watch armed with; re-arm `rota round watch --autopilot`")

// rosterChanged reads the config afresh and returns errRosterChanged when
// round.roster differs from the armed settings. Only the roster is watched
// (#4010); a config that no longer loads keeps the armed settings.
func rosterChanged(c *Ctx, root string, armed roundcfg.Settings) error {
	c.deps().freshReads()
	cur, err := c.deps().roundSettings(root, roundConfigUsage)
	if err != nil || slices.Equal(cur.Roster, armed.Roster) {
		return nil
	}
	return errRosterChanged
}

// autopilotWatch is `round watch --autopilot`: the loop and its wake rule live
// in roundwatch.RunAutopilot; this passes the tick and renders the result. The
// watch is the autopilot's heartbeat, so a round running it still has its
// watch armed.
func autopilotWatch(c *Ctx, ctx context.Context, env roundwatch.Env, opts roundwatch.Opts, set roundcfg.Settings, root, cd string, lenv roundlease.Env, base string, pid int, poll time.Duration) (Result, error) {
	c.ctx = ctx
	res, err := roundwatch.RunAutopilot(ctx, env, opts, roundwatch.AutopilotOpts{
		Tick: func() (roundtick.Result, error) {
			if err := rosterChanged(c, root, set); err != nil {
				return roundtick.Result{}, err
			}
			return runTick(c, root, set, base, pid, false, true)
		},
		TrainFill: set.TrainFill.Enabled(),
		Poll:      poll,
		Landing:   watchedLanding{c: c, root: root, commonDir: cd, base: base, set: set},
	})
	if err != nil {
		return Result{}, err
	}
	note := ""
	switch {
	case res.Reason == roundwatch.ReasonStopped && errors.Is(res.StopErr, roundtick.ErrStopped):
		note = res.StopErr.Error()
	case res.Reason == roundwatch.ReasonStopped:
		note = "no round lease: the round wound down or the lease was lost"
	case errors.Is(res.TickErr, errRosterChanged):
		note = res.TickErr.Error()
	case res.TickErr != nil:
		note = "tick failed: " + res.TickErr.Error()
	}
	if res.Reason == roundwatch.ReasonStopped && res.TickErr != nil {
		note += "; worker questions unread: " + res.TickErr.Error()
	}
	return watchResult(c, root, cd, base, lenv, res.Result, res.Tick, note), nil
}

// gateReleasedText is the watch line for a released land lock. A lock that a
// failed gate released is no cue to assign: the PR bounced and the slot still
// holds the work.
func gateReleasedText(entries []ledger.Entry, from string) string {
	en, failed := round.LastGateFailed(entries)
	if !failed {
		return fmt.Sprintf("gate cleared (was %s): start any due reviewed landing in background first, then assign", from)
	}
	what := strutil.FirstNonEmpty(en.Slot, "a PR")
	if en.PR != "" {
		what += " " + en.PR
	}
	at := ""
	if sha := en.GateSHA(); sha != "" {
		at = " at " + strutil.ShortSHA(sha)
	}
	return fmt.Sprintf("gate failed (was %s): %s %s%s; the PR is bounced and nothing landed, do not assign yet", from, what, en.Verdict(), at)
}

// slotGateNote says, for a slot reporting done, how its head stands against the
// last gate verdict on record: newer than it (a re-report after a bounce or a
// failed gate: review the delta), or still the failed head. "" when the slot has
// no PR, no verdict, or its verdict is not a failure.
func slotGateNote(c *Ctx, root string, n *roundwatch.SlotNews, entries []ledger.Entry) string {
	if !worker.IsDone(n.State) {
		return ""
	}
	s := worker.LoadRegistryTolerant(root).Slot(n.Slot)
	if s == nil || s.PR() == "" || s.Branch() == "" {
		return ""
	}
	return slotGateText(n.Slot, s.PR(), roundEnv(c, c.Context(), root).Standing(c.Context(), root, entries, n.Slot, s.PR(), s.Branch()))
}

func slotGateText(slot, pr string, st round.GateStanding) string {
	switch {
	case st.Newer():
		return fmt.Sprintf("%s done %s @%s: head is newer than the last gate verdict on record (%s at %s): review the delta", slot, pr, strutil.ShortSHA(st.Head), st.Verdict, strutil.ShortSHA(st.SHA))
	case st.Stale():
		return fmt.Sprintf("%s done %s @%s: the last gate failed (%s) at this head and nothing was pushed since: no new work to review", slot, pr, strutil.ShortSHA(st.Head), st.Verdict)
	}
	return ""
}
