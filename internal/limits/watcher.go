package limits

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/usagelimit"
	"strings"
	"sync/atomic"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/worker"
)

const (
	// reopenWindow is how long after a resume a new limit message on the same
	// session counts as the same limit still going (the next cycle), not a
	// new one.
	reopenWindow = 10 * time.Minute
	// failedQuiet is how long a session with a failed entry is left alone, so
	// a pane that stays limited does not raise a new entry every pass.
	failedQuiet = 6 * time.Hour
	// tailLines is how much of a pane's end counts: a limit message that has
	// scrolled far up is history, not the pane's state.
	tailLines = 25
)

// Target is one session the watcher can act on: the orchestrator's pane or a
// slot's.
type Target struct {
	// Session is Orchestrator or the slot name.
	Session      string
	Pane         string
	Orchestrator bool
	// Account is the slot's account, "" when none is configured. For a Codex
	// slot it is the codex entry of round.accounts.
	Account string
	// Kind is the slot's harness kind, "" for Claude.
	Kind string
	// Issue is the issue the slot holds, "" for an idle slot (nothing to
	// lose, so its limit is not handled).
	Issue string
	// Attempt and Handle distinguish assignment and terminal lifetimes even
	// when the standing slot name or held issue is reused.
	Attempt string
	Handle  string
}

// Reading is what the account meter says about one account.
type Reading struct {
	// Known: the meter had data. Without it nothing is claimed.
	Known bool
	// Cooling: a spent window with a reset ahead; ResetsAt is the later one.
	Cooling  bool
	ResetsAt time.Time
	Window   string
}

// Match is pane text that matched a limit phrase. Text is the pane text the
// host read, Line the matched line.
type Match struct {
	Session, Line, Text string
}

// Mover is the part of the round the watcher moves an issue through.
type Mover interface {
	// IdleSlot finds an idle slot of the harness kind on the account.
	IdleSlot(ctx context.Context, kind, account string) (string, bool)
	// Transfer is `rota round transfer <issue> --to <slot>`.
	Transfer(ctx context.Context, issue, to string) error
	// Switch is `rota round switch <slot> --account <account>`: the slot keeps
	// its issue and moves to the account in place.
	Switch(ctx context.Context, slot, account string) error
}

// Deps is everything the loop touches outside its own memory.
type Deps struct {
	Root     string
	Settings Settings
	Now      func() time.Time
	// Ledger records the limited entry in the round ledger; nil records nothing.
	Ledger func(ledger.Entry)
	// Loc is the zone a bare reset time in limit text is read in.
	Loc *time.Location
	// Targets lists the sessions now: the orchestrator's pane and every
	// registered slot that has a session.
	Targets func(ctx context.Context) []Target
	// Capture returns the target's recent pane text.
	Capture func(ctx context.Context, t Target) string
	// OrchestratorData reads the orchestrator's session file.
	OrchestratorData func(now time.Time) Data
	// Meter reads one account's meter (A7). Called only after a text match.
	Meter func(ctx context.Context, account string) Reading
	// PickAccount is `worker account pick --exclude <account>`: the account
	// with the most headroom that is not cooling.
	// For a Codex slot (kind "codex") it picks among the codex entries of round.accounts.
	PickAccount func(ctx context.Context, kind, exclude string) (string, bool)
	// Move is where a limited slot's issue can go; nil means switching is
	// not available and every limit sleeps.
	Move Mover
	// Send submits the prompt to the target's session. An error means it is not
	// known to have arrived, and the entry fails.
	Send func(ctx context.Context, t Target, prompt string) error
	// Escalate posts on the issue thread; returns the escalation id.
	Escalate func(issue tracker.IssueKey, title, body string) (id string, warnings []string, err error)
	// Notify raises the host notification alone.
	Notify func(title, body string)
	// InGap reports the supervisor has no orchestrator child right now (D4);
	// nil means never. In a gap the orchestrator's session file and pane are
	// not read: a limit from the last session must not type a resume prompt
	// at a supervisor with nothing to receive it.
	InGap func() bool
	// Poll: capture every target on every pass. Without it text arrives as
	// Matches (herdr), the first pass alone sweeps the panes, and later ones
	// capture only a pane whose limit line was dismissed.
	Poll bool
	// Tick is the longest wait between passes.
	Tick time.Duration
	// After returns a channel that fires after d; time.After by default.
	After func(d time.Duration) <-chan time.Time
}

// Watcher is the loop. Its methods run on one goroutine.
type Watcher struct {
	Deps
	poll     atomic.Bool
	warnings []string
	failed   int

	loadFailed bool // the last registry read failed, already warned

	// typed holds the entries whose resume prompt was typed but whose resolved
	// status could not be saved, so the prompt is not typed again every pass.
	typed map[string]bool

	// dismissed holds the sessions whose limit line the meter contradicted. The
	// reading may predate the limit and a stopped pane sends no new match, so
	// later passes capture these panes until the line is recorded or gone.
	dismissed map[string]bool
}

// New builds a watcher.
func New(d Deps) *Watcher {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Loc == nil {
		d.Loc = time.Local
	}
	if d.After == nil {
		d.After = time.After
	}
	if d.InGap == nil {
		d.InGap = func() bool { return false }
	}
	if d.Tick <= 0 {
		d.Tick = 5 * time.Second
	}
	w := &Watcher{Deps: d, dismissed: map[string]bool{}}
	w.poll.Store(d.Poll)
	return w
}

// SetPoll switches the capture of every pane on every pass on or off, for a
// feed that died.
func (w *Watcher) SetPoll(on bool) { w.poll.Store(on) }

// Warnings are what went wrong without stopping the loop.
func (w *Watcher) Warnings() []string { return w.warnings }

// Failed is how many entries this watcher marked failed.
func (w *Watcher) Failed() int { return w.failed }

// load reads the list the watcher acts on, strictly. An unreadable registry
// reads as empty for this pass, so nothing is resumed, detected or recorded off
// it, and warns once until it reads again.
func (w *Watcher) load() []Entry {
	list, err := LoadStrict(w.Root)
	switch {
	case err == nil:
		w.loadFailed = false
	case !w.loadFailed:
		w.loadFailed = true
		w.warn("limits registry unreadable, not acting on it: %v", err)
	}
	return list
}

func (w *Watcher) warn(format string, a ...any) {
	w.warnings = append(w.warnings, fmt.Sprintf(format, a...))
}

// Run steps until ctx ends. Text matches arrive on feed (nil for none). A
// signal ends it without touching any entry: a waiting entry stays waiting
// for the next watcher.
func (w *Watcher) Run(ctx context.Context, feed <-chan Match) { w.RunFor(ctx, feed, 0) }

// RunFor is Run that also stops d after its first pass (never, for d 0). The
// clock starts after that pass, so d never cuts it: a short watch on a loaded
// machine still looks at every session once before it stops.
func (w *Watcher) RunFor(ctx context.Context, feed <-chan Match, d time.Duration) {
	sweep := true
	var matches []Match
	for first := true; ; first = false {
		w.Step(ctx, matches, sweep)
		if first && d > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, d)
			defer cancel()
		}
		matches, sweep = nil, w.poll.Load()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case m := <-feed:
			matches = append(matches, m)
			for more := true; more; {
				select {
				case m := <-feed:
					matches = append(matches, m)
				default:
					more = false
				}
			}
		case <-w.After(w.wait(ctx)):
		}
	}
}

// wait is the time to the next pass: a tick, or sooner when an entry is due.
func (w *Watcher) wait(ctx context.Context) time.Duration {
	d := w.Tick
	now := w.Now()
	targets := w.Targets(ctx)
	for _, e := range Waiting(w.load()) {
		if w.typed[e.ID] {
			continue // parked: resumeDue skips it, so it is never due
		}
		if t, found := findTarget(targets, e.Session); found && !sameRecipient(e, t) {
			continue
		}
		if at, ok := e.Resets(); ok {
			if until := at.Add(w.Settings.Margin).Sub(now); until < d {
				d = until
			}
		}
	}
	if d < 10*time.Millisecond {
		d = 10 * time.Millisecond
	}
	return d
}

// Step is one pass: resume what is due, read the orchestrator's data, and
// handle limit text from matches and from capturing panes: every one with
// sweep, else those with a dismissed line.
func (w *Watcher) Step(ctx context.Context, matches []Match, sweep bool) {
	now := w.Now()
	targets := w.Targets(ctx)
	w.resumeDue(ctx, now, targets)
	if ctx.Err() != nil {
		return
	}
	if w.OrchestratorData != nil && !w.InGap() {
		if d := w.OrchestratorData(now); d.Limited && d.ResetsAt.After(now) {
			w.detect(ctx, now, orchestratorTarget(targets), obs{window: d.Window, source: SourceData, resetsAt: d.ResetsAt, hasReset: true})
		}
	}
	for _, m := range matches {
		w.text(ctx, now, targets, m)
	}
	if w.Capture != nil {
		for _, t := range targets {
			if ctx.Err() != nil {
				return
			}
			if !sweep && !w.dismissed[t.Session] {
				continue
			}
			if t.Orchestrator && w.InGap() {
				continue
			}
			if txt := w.Capture(ctx, t); txt != "" {
				w.text(ctx, now, targets, Match{Session: t.Session, Text: txt})
			}
		}
	}
}

func orchestratorTarget(targets []Target) Target {
	for _, t := range targets {
		if t.Orchestrator {
			return t
		}
	}
	return Target{Session: Orchestrator, Orchestrator: true}
}

func findTarget(targets []Target, session string) (Target, bool) {
	for _, t := range targets {
		if t.Session == session {
			return t, true
		}
	}
	return Target{}, false
}

// obs is what was observed about a limit.
type obs struct {
	window   string
	source   string
	resetsAt time.Time
	hasReset bool
	// cooling: the slot's meter says its account is spent.
	cooling bool
	// text is the message, for the note.
	text string
}

// ---- limit text -------------------------------------------------------------

// findLimit looks for a limit message at the end of the pane text, scoped by
// the resume prompt and tailLines: usagelimit.Detect decides what counts. It
// returns the matched line and the text from it on (for the reset time).
func findLimit(kind, text, prompt string) (line, rest string, ok bool) {
	h, ok := usagelimit.Detect(kind, text, usagelimit.Scope{Prompt: prompt, TailLines: tailLines})
	return h.Line, h.Rest, ok
}

// text handles one pane text.
func (w *Watcher) text(ctx context.Context, now time.Time, targets []Target, m Match) {
	t, ok := findTarget(targets, m.Session)
	if !ok {
		return
	}
	delete(w.dismissed, t.Session) // this text is judged afresh
	if !t.Orchestrator && t.Issue == "" {
		return // an idle slot loses nothing
	}
	body := m.Text
	if body == "" {
		body = m.Line
	}
	line, rest, ok := findLimit(t.Kind, body, w.Settings.Prompt)
	if !ok {
		return
	}
	if latest, has := latestFor(w.load(), t); has && latest.Status == StatusWaiting {
		return
	}
	o := obs{source: SourceText, window: WindowUnknown, text: line}
	if t.Orchestrator {
		if w.OrchestratorData != nil && !w.InGap() {
			if d := w.OrchestratorData(now); d.Known && !(d.Limited && d.ResetsAt.After(now)) {
				return // the data says no window is spent
			}
		}
	} else if w.Meter != nil && t.Account != "" && harness.ResolveAccounts(t.Kind).UsageMeter() {
		// The meter reads metered accounts only: a Codex login has no usage
		// numbers, so its limit message alone is the evidence.
		r := w.Meter(ctx, t.Account)
		switch {
		case r.Known && !r.Cooling:
			w.dismissed[t.Session] = true
			return // the meter says the account has headroom; the next pass reads it again (#4987)
		case r.Known && r.Cooling:
			o.cooling, o.source, o.resetsAt, o.hasReset = true, SourceData, r.ResetsAt, !r.ResetsAt.IsZero()
			if r.Window != "" {
				o.window = r.Window
			}
		}
	}
	if !o.hasReset {
		if at, ok := ParseReset(line, now, w.Loc); ok {
			o.resetsAt, o.hasReset = at, true
		} else if at, ok := ParseReset(rest, now, w.Loc); ok {
			o.resetsAt, o.hasReset = at, true
		}
	}
	w.detect(ctx, now, t, o)
}

// sameRecipient decides whether a stored action still belongs to the live
// recipient. Legacy worker rows cannot establish identity. The orchestrator
// retains its existing session-name policy.
func sameRecipient(e Entry, t Target) bool {
	if e.Session != t.Session {
		return false
	}
	if t.Orchestrator && e.Session == Orchestrator {
		return true
	}
	return e.Issue != "" && e.Attempt != "" && e.Handle != "" && e.Pane != "" &&
		e.Issue == t.Issue && e.Attempt == t.Attempt && e.Handle == t.Handle && e.Pane == t.Pane &&
		e.Account == t.Account && e.Kind == t.Kind
}

// latestFor is the newest entry belonging to the current recipient.
func latestFor(list []Entry, t Target) (Entry, bool) {
	for i := len(list) - 1; i >= 0; i-- {
		if sameRecipient(list[i], t) {
			return list[i], true
		}
	}
	return Entry{}, false
}

// ---- detect and decide ------------------------------------------------------

// detect records a limit seen on a session, or advances the one it continues.
func (w *Watcher) detect(ctx context.Context, now time.Time, t Target, o obs) {
	latest, has := latestFor(w.load(), t)
	if has && latest.Status == StatusWaiting {
		return
	}
	if has && latest.Status == StatusFailed {
		if at, err := stamp.Parse(latest.ResolvedAt); err == nil && now.Sub(at) < failedQuiet {
			return
		}
	}
	if !o.hasReset {
		o.resetsAt = now.Add(w.Settings.Fallback)
		o.source = SourceText
	}
	if o.window == "" {
		o.window = WindowUnknown
	}

	e := Entry{Session: t.Session, Window: o.window, Source: o.source, DetectedAt: Time(now),
		ResetsAt: Time(o.resetsAt), Account: t.Account, Kind: t.Kind, Status: StatusWaiting}
	if !t.Orchestrator {
		e.Issue, e.Attempt, e.Handle, e.Pane = t.Issue, t.Attempt, t.Handle, t.Pane
	}
	if !o.hasReset {
		e.Note = fmt.Sprintf("no reset time found; sleeping the fallback %s", w.Settings.Fallback)
	}
	reopened := false
	if has && latest.Status == StatusResumed {
		if at, err := stamp.Parse(latest.ResolvedAt); err == nil && now.Sub(at) <= reopenWindow {
			reopened = true
			if latest.Cycles >= w.Settings.MaxResumes {
				w.fail(&latest, now, fmt.Sprintf("still limited after %d resume(s)", latest.Cycles))
				return
			}
			e.ID, e.Cycles = latest.ID, latest.Cycles
			e.Note = strings.TrimSpace(fmt.Sprintf("limited again after resume %d. %s", latest.Cycles, e.Note))
		}
	}

	slot, acct, attempt := w.decide(ctx, t, &e)
	// The entry is recorded before the move: a crash during the transfer
	// leaves a waiting entry that names where the issue was going.
	if err := w.store(&e, reopened); err != nil {
		w.warn("limits not recorded: %v", err)
		return
	}
	if w.Ledger != nil {
		w.Ledger(ledger.Entry{Kind: ledger.KindLimited, Issue: t.Issue, Slot: t.Session, Account: t.Account,
			Detail: ledger.LimitedDetail(e.ResetsAt, e.Window)})
	}
	if !attempt {
		return
	}
	switch {
	case slot == t.Session:
		if err := w.Move.Switch(ctx, slot, acct); err != nil {
			e.Action, e.To = ActionSleep, ""
			e.Note = strings.TrimSpace(strings.TrimSuffix(e.Note, ".") + fmt.Sprintf("; the in-place switch of %s to account %s failed: %v; sleeping instead.", slot, acct, err))
		} else {
			e.Status, e.ResolvedAt = StatusSwitched, Time(now)
			e.Note = strings.TrimSpace(e.Note + fmt.Sprintf(" switched %s in place to account %s, keeping %s.", slot, acct, t.Issue))
		}
	default:
		if err := w.Move.Transfer(ctx, t.Issue, slot); err != nil {
			e.Action, e.To = ActionSleep, ""
			e.Note = strings.TrimSpace(e.Note + fmt.Sprintf(" transfer of %s to %s failed: %v; sleeping instead.", t.Issue, slot, err))
		} else {
			e.Status, e.ResolvedAt = StatusSwitched, Time(now)
			e.Note = strings.TrimSpace(e.Note + fmt.Sprintf(" moved %s to %s on account %s.", t.Issue, slot, acct))
		}
	}
	if err := Save(w.Root, e); err != nil {
		w.warn("limits not recorded: %v", err)
	}
}

// store appends a new entry, giving it its id, or rewrites a continued one.
func (w *Watcher) store(e *Entry, existing bool) error {
	if existing {
		return Save(w.Root, *e)
	}
	saved, err := Append(w.Root, *e)
	if err == nil {
		*e = saved
	}
	return err
}

// decide chooses sleep or switch. For a switch it fills e.Action and e.To and
// returns the slot and account to move to: an idle slot on that account, else
// the limited slot itself (an in-place switch). Every other outcome is a sleep
// with the reason in the note.
func (w *Watcher) decide(ctx context.Context, t Target, e *Entry) (slot, acct string, attempt bool) {
	e.Action = ActionSleep
	sleep := func(why string) (string, string, bool) {
		e.Note = strings.TrimSpace(e.Note + " " + why)
		return "", "", false
	}
	switch {
	case t.Orchestrator:
		return sleep("The orchestrator never switches; it sleeps until the reset.")
	case w.Settings.Mode != ModeSwitch:
		return sleep("limits.mode is sleep.")
	case t.Issue == "":
		return sleep("The slot holds no issue.")
	case w.PickAccount == nil || w.Move == nil:
		return sleep("Switching is not available here.")
	}
	acct, ok := w.PickAccount(ctx, t.Kind, t.Account)
	if !ok {
		return sleep("No usable account to switch to.")
	}
	slot, ok = w.Move.IdleSlot(ctx, t.Kind, acct)
	if !ok {
		// No slot to move the issue to: the limited slot moves to the account
		// itself, keeping its issue and worktree (rota round switch).
		e.Note = strings.TrimSpace(e.Note + fmt.Sprintf(" No idle slot on account %s.", acct))
		slot = t.Session
	}
	e.Action, e.To = ActionSwitch, slot
	return slot, acct, true
}

// ---- resume -----------------------------------------------------------------

// resumeDue types the resume prompt into every waiting entry whose reset and
// margin have passed. Entries from an earlier watcher are covered too, which is
// the start-up pass.
func (w *Watcher) resumeDue(ctx context.Context, now time.Time, targets []Target) {
	for _, e := range Waiting(w.load()) {
		at, ok := e.Resets()
		if !ok || now.Before(at.Add(w.Settings.Margin)) {
			continue
		}
		if w.typed[e.ID] {
			continue
		}
		t, found := findTarget(targets, e.Session)
		if !found {
			w.fail(&e, now, "the session's pane is gone, so the resume prompt could not be typed")
			continue
		}
		if !sameRecipient(e, t) {
			continue // retain history and account cooling without acting on a replacement
		}
		if w.Send == nil {
			w.warn("no way to type the resume prompt into %s", e.Session)
			continue
		}
		if err := w.Send(ctx, t, w.Settings.Prompt); err != nil {
			w.fail(&e, now, fmt.Sprintf("the resume prompt could not be delivered: %v", err))
			continue
		}
		e.Cycles++
		e.Status, e.ResolvedAt = StatusResumed, Time(now)
		if err := Save(w.Root, e); err != nil {
			w.warn("limits not recorded: %v", err)
			if w.typed == nil {
				w.typed = map[string]bool{}
			}
			w.typed[e.ID] = true
		}
	}
}

// fail marks the entry failed and raises the escalation, or the host
// notification when there is no thread.
func (w *Watcher) fail(e *Entry, now time.Time, why string) {
	w.failed++
	e.Status, e.ResolvedAt = StatusFailed, Time(now)
	if e.Note != "" {
		e.Note += " "
	}
	e.Note += why + "."
	title := fmt.Sprintf("Usage limit not resolved: %s", e.Session)
	body := fmt.Sprintf("The usage-limit watcher gave up on %s (%s): %s.\n\n- Window: %s\n- Detected: %s\n- Reset: %s\n- Resume prompts typed: %d\n- Log: %s (limits %s)\n\n"+
		"Look at the pane, then restart the session or run rota limit watch again.\n",
		e.Session, e.ID, why, e.Window, e.DetectedAt, strutil.FirstNonEmpty(e.ResetsAt, "unknown"), e.Cycles, worker.RegistryPath(w.Root), e.ID)
	id, warns := Raise(Notice{Issue: w.Settings.EscalateIssue, Title: title, Body: body,
		Short: fmt.Sprintf("%s: %s", e.Session, why)}, w.Escalate, w.Notify)
	w.warnings = append(w.warnings, warns...)
	if id != "" {
		e.Note += " Escalation " + id + "."
	}
	if err := Save(w.Root, *e); err != nil {
		w.warn("limits not recorded: %v", err)
	}
}

// ReadingOf maps an account meter to a Reading: a window at or past 100% is
// spent, the seven-day one first.
func ReadingOf(m usagelimit.Meter) Reading {
	r := Reading{Known: m.Verdict != usagelimit.VerdictUnknown, Cooling: m.Verdict == usagelimit.VerdictCooling, Window: WindowUnknown}
	if m.ResetsAt != nil {
		r.ResetsAt = m.ResetsAt.UTC()
	}
	switch {
	case m.SevenDay != nil && *m.SevenDay >= 100:
		r.Window = usagelimit.WindowSevenDay
	case m.FiveHour != nil && *m.FiveHour >= 100:
		r.Window = usagelimit.WindowFiveHour
	}
	return r
}
