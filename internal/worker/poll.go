package worker

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/l4ci/rota/internal/landing"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// Worker slot polling: capture each slot's pane, classify it (pane.go), record
// the verdict and promote an idle slot whose PR is open.

// relayEchoEvidence is the evidence of a done line read while the pending
// relay's echo is not in the pane.
const relayEchoEvidence = "relay sent, its echo is not in the pane yet; the ROTA-DONE shown predates it"

// gateRelayEcho holds a done row busy while the pane cannot show it answers
// the pending relay (#1017). Before the relay's opening line has ever been
// seen, a done in the capture is an earlier turn's. Once it has been seen, a
// capture without it means it scrolled out, so a done in the capture came
// after it. A done event the worker sent after the relay passes: the event, not
// the pane, decides that row.
func gateRelayEcho(t pollTarget, st, ev, text string, lines int) (string, string) {
	if t.relayPending == 0 || st != StateDone || doneEventAfterRelay(t) {
		return st, ev
	}
	if t.relayMarker {
		if doneAfterRelay(t.kind, text, lines, t.relayPending) {
			return st, ev
		}
	} else if t.relaySeen || t.relayObserved {
		return st, ev
	}
	return StateBusy, relayEchoEvidence
}

// sentinelScanLines bounds the wider read taken when the pane text mentions
// ROTA-DONE but the default window did not yield a sentinel (#4093): a DONE
// line followed by more filler than the window holds.
const sentinelScanLines = 2000

// widenMemo remembers, per slot, the window text a successful wider read
// already covered. It is owned by one wait loop and passed to classify, which re-classifies
// the same idle pane every pass; a nil memo (a one-shot poll) remembers nothing.
type widenMemo struct {
	mu   sync.Mutex
	seen map[string][32]byte
}

func (m *widenMemo) covered(key string, sum [32]byte) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	prev, ok := m.seen[key]
	return ok && prev == sum
}

func (m *widenMemo) remember(key string, sum [32]byte) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.seen == nil {
		m.seen = map[string][32]byte{}
	}
	m.seen[key] = sum
}

// widenForSentinel re-reads a pane up to sentinelScanLines when
// the capture fills the window, no sentinel was accepted and the pane changed
// since the last wider read. It keeps the wider classification only when that
// finds a sentinel.
func widenForSentinel(memo *widenMemo, ctx context.Context, h host.Host, t pollTarget, st, ev string, capture host.PaneRead, lines int, native host.AgentStatus) (string, string) {
	if st == StateDone || st == StateBlocked || lines <= 0 || lines >= sentinelScanLines {
		return st, ev
	}
	if !strings.HasPrefix(ev, noSentinelBase) || capture.Rows < lines || !capture.History {
		return st, ev
	}
	// An idle pane that has not changed since the last wider read has nothing
	// new to find: a wait loop re-classifies the same text every pass.
	key, sum := t.name+"\x00"+t.handle, sha256.Sum256([]byte(capture.Text))
	if memo.covered(key, sum) {
		return st, ev
	}
	wide, err := readPane(ctx, h, t, sentinelScanLines)
	if err != nil {
		return st, ev // a failed read is retried on the next pass
	}
	memo.remember(key, sum)
	if !strings.Contains(wide.Text, "ROTA-DONE") {
		return st, ev
	}
	if ws, we := ClassifyFor(t.kind, wide.Text, false, sentinelScanLines, native); ws == StateDone {
		return ws, we
	}
	return st, ev
}

// relayHistoryLines bounds a recovery read when the first poll already missed
// the relay echo. Hosts may retain less (or only the screen); absence of proof
// leaves the relay pending rather than accepting an indistinguishable old done.
const relayHistoryLines = 10000

func (e Env) gateRelayCapture(ctx context.Context, h host.Host, t *pollTarget, st, ev, text string, lines int) (string, string) {
	st, ev = gateRelayEcho(*t, st, ev, text, lines)
	if st != StateBusy || ev != relayEchoEvidence || t.relaySeen || t.relayObserved || lines >= relayHistoryLines {
		return st, ev
	}
	history, err := readPane(ctx, h, *t, relayHistoryLines)
	if err != nil || !doneAfterRelay(t.kind, history.Text, 0, t.relayPending) {
		return st, ev
	}
	// Use the recovered capture's own sentinel and masking rules. Seeing only
	// the marker, an idle host or a delivery acknowledgment is not completion.
	if hs, he := ClassifyFor(t.kind, history.Text, false, 0, host.AgentStatus{}); hs == StateDone {
		t.relayObserved = true
		return hs, he
	}
	return st, ev
}

// doneEventAfterRelay: the slot's standing event is a done or review reply sent after
// the pending relay went out (see doneAfter).
func doneEventAfterRelay(t pollTarget) bool {
	if t.ev != nil && t.ev.Kind == EventReviewReply {
		// A review reply proves the worker accepted this relay too. Keep the
		// stricter doneAfter rule for delivery callers that require worker done.
		reply := *t.ev
		reply.Kind = EventDone
		return doneAfter(&reply, t.relayEvSeq, t.relaySentAt)
	}
	return doneAfter(t.ev, t.relayEvSeq, t.relaySentAt)
}

// relayFallbackWindow is how long an unseen relay holds a slot busy when
// round.stallMinutes is 0 (stall detection off), so a collapsed paste cannot
// hold it until the next dispatch.
const relayFallbackWindow = 30 * time.Minute

// noteRelayEcho records what the captures showed about each pending relay:
// its opening line seen, which is what tells a scrolled-out marker from an
// unrendered one, or the relay given up on after round.stallMinutes without
// the line (a collapsed paste shows none), which would hold the slot busy for
// good. With round.stallMinutes at 0 the window is relayFallbackWindow. It updates the targets it was given, which a wait keeps across passes.
func (e Env) noteRelayEcho(root string, targets []pollTarget, now time.Time) {
	var stall time.Duration
	loaded := false
	for i, t := range targets {
		if t.relayPending == 0 {
			continue
		}
		switch {
		case t.relayObserved && !t.relaySeen:
			observed := false
			if _, err := UpdateSlot(root, t.name, func(s *Slot) {
				if t.sameRelay(s) {
					s.SetRelayMarkerSeen()
					observed = true
				}
			}); err == nil && observed {
				targets[i].relaySeen = true
			}
		case !t.relaySeen:
			if !loaded {
				loaded = true
				if set, err := roundcfg.FromConfig(e.WithDefaults().Config(root)); err == nil {
					stall = time.Duration(set.StallMinutes) * time.Minute
				}
			}
			if stall <= 0 {
				stall = relayFallbackWindow
			}
			if !t.relaySentAt.IsZero() && now.Sub(t.relaySentAt) >= stall {
				cleared := false
				if _, err := UpdateSlot(root, t.name, func(s *Slot) {
					if t.sameRelay(s) {
						s.ClearRelayPending()
						cleared = true
					}
				}); err == nil && cleared {
					targets[i].relayPending = 0
				}
			}
		}
	}
}

// PollRow is one slot's verdict.
type PollRow struct {
	Name, State, Evidence string
}

// missingSentinelNote marks a row promoted to DONE from the forge.
const missingSentinelNote = "no ROTA-DONE sentinel; PR found by branch head"

// promoteIdleWithPR turns an IDLE row with no sentinel into DONE when the open
// PR headed by the slot's own branch exists: the worker opened its PR and
// stopped on a prose summary. A slot with no such PR, or a forge that cannot
// be asked, stays IDLE (stuck), as before. notes names each promoted slot.
func (e Env) promoteIdleWithPR(ctx context.Context, root string, rows []PollRow, pl *prListing) (out []PollRow, notes map[string]string) {
	idle := map[string]PollRow{}
	for _, r := range rows {
		// A done event is recorded before the PR is opened: its row has no PR
		// yet, the same hole as an idle pane that printed no sentinel.
		if (r.State == StateIdle && r.Evidence != staleDoneEvidence) || (r.State == StateDone && r.Evidence == noPREvidence) {
			idle[r.Name] = r
		}
	}
	if len(idle) == 0 {
		return rows, nil
	}
	reg := LoadRegistryTolerant(root) // Wait already read the registry strictly; this only adds notes
	openPRs := e.openPRsByHead(ctx, root, reg, idle, pl)
	for i, r := range rows {
		s := reg.Slot(r.Name)
		if _, ok := idle[r.Name]; !ok || s == nil || s.Branch() == "" || IsOwnPark(s.Branch(), s.Name()) || (s.AwaitingDone() && !e.branchMoved(ctx, root, s)) {
			continue
		}
		if url := openPRs[s.Branch()]; url != "" {
			rows[i] = PollRow{r.Name, StateDone, url}
			if notes == nil {
				notes = map[string]string{}
			}
			notes[r.Name] = missingSentinelNote
		}
	}
	return rows, notes
}

// branchMoved says the slot's branch on origin is past the tip the attempt
// inherited (AttemptBase): the slot pushed work of its own, so the open PR is
// its to report. False when no base was recorded or origin cannot say.
func (e Env) branchMoved(ctx context.Context, root string, s *Slot) bool {
	base := s.AttemptBase()
	if base == "" {
		return false
	}
	remote, err := e.Remote(root)
	if err != nil {
		return false // an invalid git.remote: done and the gate refuse it, a best-effort read says nothing
	}
	out, code := e.runGit(ctx, root, "ls-remote", "--exit-code", remote, "refs/heads/"+s.Branch())
	if code != 0 {
		return false
	}
	tip, _, _ := strings.Cut(strings.TrimSpace(out), "\t")
	return tip != "" && tip != base
}

// PollOpts are the flags of `rota worker poll`.
type PollOpts struct {
	Slot   string
	Settle time.Duration // default 3s
	Lines  int           // default 60
}

// PollResult is the verdict list and whether the registry changed.
type PollResult struct {
	Slots   []PollRow
	Notes   map[string]string // slot -> why its state was not read from a sentinel
	Changed bool
}

// Poll classifies the worker slots through the host and records each slot's
// state in .rota/workers.json, plus the PR URL from `ROTA-DONE <slot> <pr-url>` in
// slot.pr, so the gate merges through the PR instead of falling back to a
// local merge. A slot that newly turns BLOCKED or NEEDS-PERMISSION raises a
// host notification (herdr only).
func (e Env) Poll(ctx context.Context, root string, o PollOpts) (PollResult, error) {
	e = e.WithDefaults()
	if o.Settle < 0 {
		o.Settle = 0
	}
	if o.Lines <= 0 {
		o.Lines = 60
	}
	if err := SoloRefusal(root, "rota round report records a subagent's state"); err != nil {
		return PollResult{}, err
	}
	h := e.NewHost(e.hostKind(root))
	if err := h.Require(); err != nil {
		return PollResult{}, fail(exitcode.ExitUnavailable, err.Error())
	}
	reg, err := LoadRegistry(root)
	if err != nil {
		return PollResult{}, err
	}
	if o.Slot != "" && reg.Slot(o.Slot) == nil {
		return PollResult{}, fail(exitcode.ExitResolution, fmt.Sprintf("slot '%s' is not in the pool", o.Slot))
	}
	var targets []pollTarget
	for _, s := range reg.Slots() {
		if (o.Slot != "" && s.Name() != o.Slot) || s.IsExternal() { // an adopted slot has no pane
			continue
		}
		targets = append(targets, slotTarget(s))
	}
	if len(targets) == 0 {
		return PollResult{}, nil
	}
	before := ChangeCount(root)

	rows, _, _ := e.classify(ctx, h, targets, o.Settle, o.Lines, nil)
	if ctx.Err() != nil {
		return PollResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	listing := &prListing{}
	rows, notes := e.promoteIdleWithPR(ctx, root, rows, listing)
	for i := range targets {
		_, targets[i].promoted = notes[targets[i].name]
	}
	if ctx.Err() != nil {
		return PollResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	byName := map[string]PollRow{}
	for _, r := range rows {
		byName[r.Name] = r
	}
	openPRs := e.openPRsByHead(ctx, root, reg, byName, listing)
	// Complete the forge reads before publishing any part of the poll.
	if ctx.Err() != nil {
		return PollResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	notified := map[string]int{} // slot -> seq of the event whose notification went out
	for i, r := range rows {
		if ctx.Err() != nil {
			return PollResult{}, fail(exitcode.ExitFailed, "interrupted")
		}
		// Notify on the transition only: a poll loop re-reading a stuck slot
		// must not ring every few seconds. A blocked event moves the slot to
		// blocked when it is sent, so its transition is the first poll to read
		// it, once per event.
		t := targets[i]
		fresh := t.evSeq > 0 && r.State == StateBlocked && !t.ev.Notified
		if ((r.State == StateBlocked || r.State == StateNeedsPermission) && t.prev != strings.ToLower(r.State)) || fresh {
			if n := h.Capabilities().Notifier; n != nil {
				n.Notify(ctx, fmt.Sprintf("rota worker %s: %s", r.Name, r.State), r.Evidence)
			}
			if fresh {
				notified[r.Name] = t.evSeq
			}
		}
	}

	if ctx.Err() != nil {
		return PollResult{}, fail(exitcode.ExitFailed, "interrupted")
	}
	e.noteRelayEcho(root, targets, e.Now())
	var rowErr error
	var dones []ledger.Entry
	accepted := map[string]bool{}
	if err := UpdateSlotsDoc(root, func(d *Doc, s *Slot) {
		r, ok := byName[s.Name()]
		if !ok {
			return
		}
		// A dispatch since the snapshot replaced the session this row was
		// read from: its verdict (a killed pane reads dead) is not the slot's.
		if s.PaneHandle() != handleOf(targets, s.Name()) {
			return
		}
		prev := s.State()
		skipped, err := recordRow(s, r, targetOf(targets, r.Name), e.Now(), d.Registry)
		if err != nil && rowErr == nil {
			rowErr = err
		}
		if skipped { // a newer event arrived; the next poll reads against it
			return
		}
		accepted[s.Name()] = true
		if ev := s.Event(); ev != nil && ev.Seq == notified[s.Name()] {
			s.MarkEventNotified()
		}
		// A worker can open its PR and never print the sentinel (or print it
		// without a URL): the slot would stay busy and the gate would not find
		// the PR. The open PR headed by the slot's own branch is the record.
		if s.PR() == "" && s.Branch() != "" && !IsOwnPark(s.Branch(), s.Name()) {
			if url := openPRs[s.Branch()]; url != "" {
				s.SetPR(url)
			}
		}
		if d, ok := paneDone(prev, s, r); ok {
			dones = append(dones, d)
		}
	}); err != nil {
		return PollResult{}, err
	}
	// A rejected observation is stale for callers too, not only for registry
	// writes. Keep its completion and PR evidence out of text/JSON and labels.
	// An absent slot was replaced or removed before UpdateSlots visited it.
	for i, r := range rows {
		if !accepted[r.Name] {
			rows[i] = PollRow{r.Name, StateBusy, "slot changed during poll; poll again"}
			delete(notes, r.Name)
		}
	}
	memo := &landing.RoundMemo{}
	for _, d := range dones {
		LedgerDoneIn(e, memo, ctx, e.Accounts, root, d)
	}
	if rowErr != nil {
		return PollResult{}, rowErr
	}
	e.syncChanged(ctx, h, root, rows, targets)
	return PollResult{Slots: rows, Notes: notes, Changed: ChangeCount(root) != before}, nil
}

// openPRs lists the forge's open PRs. Best effort: ok is false with no origin,
// a local forge, no forge or a failing listing, where nothing is known.
func (e Env) openPRs(ctx context.Context, root string) (prs []tracker.PR, ok bool) {
	f, _, refusal := e.openForge(ctx, root, "", e.GateConfig(root), tracker.ForgeReader)
	if refusal != nil {
		return nil, false
	}
	var err error
	prs, err = f.OpenPRs(ctx)
	return prs, err == nil
}

// OpenPRBases maps each open PR number to its target branch ("" when the forge
// lists none), ok false when the forge cannot say. A caller that drops PRs
// absent from it must keep them all when !ok.
func (e Env) OpenPRBases(ctx context.Context, root string) (open map[int]string, ok bool) {
	prs, ok := e.openPRs(ctx, root)
	if !ok {
		return nil, false
	}
	open = map[int]string{}
	for _, p := range prs {
		open[p.Number] = p.Base
	}
	return open, true
}

// prListing holds one poll pass's open-PR listing so its two readers (the
// idle promotion and the slot PR fill) ask the forge once. The zero value is
// unread; a nil *prListing reads the forge on every use.
type prListing struct {
	prs  []tracker.PR
	ok   bool
	read bool
}

func (e Env) openPRsOnce(ctx context.Context, root string, pl *prListing) ([]tracker.PR, bool) {
	if pl == nil {
		return e.openPRs(ctx, root)
	}
	if !pl.read {
		pl.prs, pl.ok = e.openPRs(ctx, root)
		pl.read = true
	}
	return pl.prs, pl.ok
}

// openPRsByHead maps head branch to PR URL for the open PRs, read only when a
// polled slot records no PR. Best effort: with no forge, no origin or a failing
// listing the poll records what the panes say and nothing more. pl, when set,
// memoises the listing across calls in one pass.
func (e Env) openPRsByHead(ctx context.Context, root string, reg Registry, polled map[string]PollRow, pl *prListing) map[string]string {
	need := false
	for _, s := range reg.Slots() {
		if _, ok := polled[s.Name()]; ok && s.PR() == "" && s.Branch() != "" && !IsOwnPark(s.Branch(), s.Name()) {
			need = true
		}
	}
	if !need {
		return nil
	}
	prs, ok := e.openPRsOnce(ctx, root, pl)
	if !ok {
		return nil
	}
	out := map[string]string{}
	for branch, p := range tracker.BranchPRs(prs) {
		out[branch] = p.URL
	}
	return out
}

// prMerged says whether the forge shows the slot's recorded PR merged. A slot
// with no PR, a project with no origin or a forge that cannot answer is not.
func (e Env) prMerged(ctx context.Context, root string, s *Slot) bool {
	merged, _ := e.prMergedKnown(ctx, root, s)
	return merged
}

// prMergedKnown is prMerged plus whether the forge answered. A lookup that ctx
// cut short (the Wait deadline, an interrupt) or that failed is unknown, not
// "open": a caller that must not act on a guess tells the two apart.
func (e Env) prMergedKnown(ctx context.Context, root string, s *Slot) (merged, known bool) {
	info, known := e.prInfoKnown(ctx, root, s)
	return strings.EqualFold(info.State, "MERGED"), known
}

// prInfoKnown is the forge's view of the slot's recorded PR plus whether the
// forge answered. A slot with no PR or no origin answers with an empty view.
func (e Env) prInfoKnown(ctx context.Context, root string, s *Slot) (info tracker.PRInfo, known bool) {
	n, ok := PRRefNumber(s.PR())
	if !ok {
		return info, true
	}
	f, _, refusal := e.openForge(ctx, root, "", e.GateConfig(root), tracker.ForgeReader)
	if refusal != nil {
		switch refusal.reason {
		case forgeOpenRemote, forgeOpenLocal:
			return info, ctx.Err() == nil
		default:
			return info, false
		}
	}
	var err error
	info, err = f.PRView(ctx, n)
	if err != nil || ctx.Err() != nil {
		return tracker.PRInfo{}, false
	}
	return info, true
}

// seenKey is what `round wait` remembers of a slot it returned: the state and
// its evidence, so a new ROTA-BLOCKED question or limit line is news again.
func seenKey(state, evidence string) string {
	return strings.ToLower(state) + "\t" + evidence
}

// alwaysNews are the states `round wait` returns every time it sees them. The
// orchestrator answers them in the pane at once (a permission prompt) or
// reclaims the slot (dead); an answer typed in the pane re-arms nothing, and
// the generic evidence of a permission prompt cannot tell two prompts apart.
func alwaysNews(state string) bool {
	return state == StateNeedsPermission || state == StateDead
}

// paneMoved: a busy read of the pane itself, not a done held back by the relay
// echo gate.
func paneMoved(r PollRow) bool {
	return r.State == StateBusy && r.Evidence != relayEchoEvidence
}

// answered: the row spends the event it was read against. Movement spends any
// event but a question, which has its own lifetime (questionSpent).
func (t pollTarget) answered(r PollRow) bool {
	if t.ev.IsQuestion() {
		return t.questionSpent(r)
	}
	return t.ev != nil && paneMoved(r)
}

// rearm applies one row to what the slot remembers of the arrival `round wait`
// returned. A row different from `seen` drops it: the slot moved on, so its
// next arrival is news again. A returned done outlives a busy read (#3324): a
// parked slot's pane redraws or reads differently between captures. A new done
// is still news through its key (a relay, an event, another PR) and through
// dispatch and `worker done`, which clear seen themselves.
func rearm(s *Slot, r PollRow, t pollTarget) {
	done := seenKey(StateDone, "")
	// Only the event this row was read against goes, under the same session,
	// never a newer one.
	if cur := s.Event(); t.ev != nil && cur != nil && cur.Seq == t.ev.Seq && s.PaneHandle() == t.handle {
		if t.answered(r) {
			s.ClearEvent()
			if t.evSeq > 0 && t.ev.IsQuestion() && strings.HasPrefix(t.reading, seenKey(StateBlocked, "")) {
				// The asked line outlives its question on screen: not news.
				s.SetSeen(t.reading)
				return
			}
			// A returned done keyed by this event is still the same arrival once
			// the pane reads it without the event.
			if k, ok := strings.CutPrefix(s.Seen(), done); ok {
				if base, _, found := strings.Cut(k, "\t#"); found {
					s.SetSeen(done + base)
				}
			}
		} else if t.rested && cur.IsQuestion() {
			s.MarkQuestionRested(t.reading)
		}
	}
	// Neither a busy read nor a standing question replaces a returned done.
	passing := r.State == StateBusy || t.evSeq > 0 && t.ev.IsQuestion()
	if s.Seen() != rowKey(t, r) && !(passing && strings.HasPrefix(s.Seen(), done)) {
		s.ClearSeen()
	}
}

// recordRow writes one classified row into its slot, the way every writer of
// a pane's state does (Poll, Wait).
func recordRow(s *Slot, r PollRow, t pollTarget, now time.Time, queued Registry) (skipped bool, err error) {
	// A relay sent while the captures were in flight reopens the same session.
	// Neither this row nor its echo observation can answer that newer relay.
	if !t.sameRelay(s) {
		return true, nil
	}
	// The row was read against t's event. One that arrived, went or was replaced
	// since (a `worker send` between the snapshot and this write) makes the row
	// stale: recording it would stamp activeAt past the new event and kill it.
	// The caller reads again.
	if cur := s.Event(); (cur == nil) != (t.ev == nil) || (cur != nil && cur.Seq != t.ev.Seq) {
		return true, nil
	}
	// A state change is the registry's only record of activity that is not a
	// commit or an edit: `round reconcile` reads it as the stall clock. A row an
	// event decided is stamped with the event's own time, so the event is not
	// older than the change it caused.
	at := stamp.Format(now)
	if t.evSeq > 0 {
		// An event whose ts does not parse (decide surfaced it) must not
		// reach activeAt, and a question older than the last activity must not
		// turn it back: keep the poll time.
		if ts, err := stamp.Parse(t.ev.TS); err == nil && !ts.Before(t.lastChange) {
			at = t.ev.TS
		}
	}
	prev := s.State()
	wasPromoted := s.DonePromoted()
	if t.evSeq > 0 {
		s.SetUnsent(false) // the worker's own event proves the brief was submitted
	}
	if err := s.MarkState(r.State, at); err != nil {
		return false, err
	}
	if r.State == StateDone && !strings.EqualFold(prev, "done") {
		s.BaselineReview(now)
	}
	if r.State == StateDone {
		s.SetAwaitingDone(false) // the receiver of a transfer reported for itself
	}
	rearm(s, r, t)
	if ev := s.Event(); r.State == StateDone && ev.IsQuestion() && ev.Reported == reportUnread {
		s.markEvent("reported", r.Evidence)
	}
	// A promoted done stays marked until a real one answers it, so the next
	// poll's real ROTA-DONE (prev already done, no relay pending) still counts.
	s.SetDonePromoted(r.State == StateDone && (t.promoted || wasPromoted && r.Evidence == relayEchoEvidence))
	if r.State == StateDone && r.Evidence != relayEchoEvidence {
		// A real ROTA-DONE (never a row promoted from an open PR) the poll reads past the busy edge, or past a pending
		// relay, is the worker answering what it was sent: the saved Core
		// delivery is spent (#3320). A static done re-read proves nothing new.
		if !t.promoted && (!strings.EqualFold(prev, "done") || t.relayPending > 0 || wasPromoted) {
			s.ClearCoreDelivery()
		}
		if t.relayPending > 0 {
			// A reply past the pending relay's echo proves that even a send
			// which timed out was accepted. Do not leave its unsent mark to
			// block the next reply once relayPending is cleared.
			s.SetUnsent(false)
		}
		s.ClearRelayPending()
	}
	if r.State == StateUnverifiable {
		s.SetReason(r.Evidence)
	}
	// Only a URL-shaped ROTA-DONE argument becomes slot.pr. The contract
	// allows a bare branch name there, and handing a branch to `gh pr
	// merge` fails where the gate's local merge would have worked.
	// A PR a queued record already holds is the previous issue's: the pane's
	// last ROTA-DONE outlives it, and recording it would pair it with this
	// slot's next issue and branch.
	if r.State == StateDone && IsPRURL(r.Evidence) && queued.QueuedPR(r.Evidence) == nil {
		s.SetPR(r.Evidence)
	}
	// A review item reports the issues it filed instead; `round assign` frees
	// the slot on them and closes the item.
	if r.State == StateDone {
		if result := ParseReviewResult(r.Evidence); result.Complete() {
			s.SetReviewResult(result)
		}
		if id, ok := ParseFindingDone(r.Evidence); ok {
			s.SetFinding(id)
		}
	}
	return false, nil
}

// pollTarget is one slot to classify: its name, host handle, the state the
// registry last recorded for it, the state `round wait` last returned for it
// and the turn baseline its last dispatch recorded.
type pollTarget struct {
	name, handle, prev, seen string
	kind                     string // the slot's harness kind, "" for the default
	// relayPending is the number of the relay sent to the slot whose echo no
	// done line has followed yet (0 for none). relays is the length of the
	// slot's relay log.
	relayPending  int
	relaySeen     bool      // its opening line (`<rota-relay n="K" …>`) has been seen in a capture
	relaySentAt   time.Time // when it went out
	relayEvSeq    int       // the slot's event id when it went out; -1 when unrecorded
	relayMarker   bool      // set by classify: the last capture shows the line
	relayObserved bool      // this classify pass saw the line in any capture
	relays        int
	turnSeq       int
	unsent        bool // a task whose brief the host never acknowledged
	// ev is the slot's standing worker event with the stamps Decide weighs it
	// against. evSeq is set by classify to the event's seq when the event, not
	// the pane, decided the row.
	ev         *Event
	lastChange time.Time
	evSeq      int
	// reading is the `seen` key of the pane text itself, before the event and
	// the relay gate had their say. rested and working say what it proves about
	// the turn: at rest, or running. classify sets all three.
	reading         string
	rested, working bool
	// fault: the row is a login or model problem (classifyFor), not the worker's
	// own words, so it says nothing about the turn. classify sets it.
	fault bool
	// promoted: the row's DONE came from the forge (promoteIdleWithPR), not from
	// a ROTA-DONE sentinel or a worker event: it proves nothing about a delivery.
	promoted bool
	// donePromoted: the slot's recorded done is such a promoted one, still
	// waiting for the worker's own done to answer the delivery.
	donePromoted bool
}

func slotTarget(s *Slot) pollTarget {
	return pollTarget{name: s.Name(), kind: s.Kind(), handle: s.PaneHandle(), prev: s.State(), seen: s.Seen(), turnSeq: s.TurnSeq(), unsent: s.Unsent(),
		relayPending: s.RelayPending(), relaySeen: s.RelayMarkerSeen(), relaySentAt: s.RelaySentAt(), relayEvSeq: s.RelayEventSeq(), relays: len(s.Relays()),
		ev: s.Event(), lastChange: parseStamp(s.ActiveAt()), donePromoted: s.DonePromoted()}
}

// sameRelay binds observations to the relay and session they were read for.
// Relay numbers restart in a new session; timestamps and event baselines also
// distinguish a replacement that reused the same number.
func (t pollTarget) sameRelay(s *Slot) bool {
	return t.handle == s.PaneHandle() && t.relayPending == s.RelayPending() &&
		(t.relayPending == 0 || (t.relaySentAt.Equal(s.RelaySentAt()) && t.relayEvSeq == s.RelayEventSeq()))
}

// rowKey is the `seen` key of a row. A row an event decided carries the
// event's seq, so the next event is news even when it reads the same.
func rowKey(t pollTarget, r PollRow) string {
	k := seenKey(r.State, r.Evidence)
	// A done after a relay is news even with the evidence the last one had.
	if r.State == StateDone && t.relays > 0 {
		k += "\tr" + strconv.Itoa(t.relays)
	}
	if t.evSeq > 0 {
		k += "\t#" + strconv.Itoa(t.evSeq)
	}
	return k
}

// eventAfterDispatch: the slot's standing event is not older than the last
// dispatch (activeAt). A worker only sends one after it read its brief, so it
// outranks a stale "brief was not submitted" alarm.
func (t pollTarget) eventAfterDispatch() bool {
	if t.ev == nil || t.ev.TS == "" {
		return false
	}
	spec, _ := EventSpecFor(t.ev.Kind)
	ts, err := stamp.Parse(t.ev.TS)
	return spec.Poll != "" && err == nil && !ts.Before(t.lastChange)
}

// refreshEvents re-reads events and relay baselines for a loop that classifies
// the same sessions again. A relay can arrive between any two wait passes.
func refreshEvents(reg Registry, targets []pollTarget) {
	for i := range targets {
		if s := reg.Slot(targets[i].name); s != nil {
			t, fresh := &targets[i], slotTarget(s)
			t.ev, t.lastChange, t.prev, t.seen, t.unsent = fresh.ev, fresh.lastChange, fresh.prev, fresh.seen, fresh.unsent
			if t.handle == fresh.handle {
				t.relayPending, t.relaySeen, t.relaySentAt, t.relayEvSeq = fresh.relayPending, fresh.relaySeen, fresh.relaySentAt, fresh.relayEvSeq
				t.relays, t.turnSeq, t.donePromoted = fresh.relays, fresh.turnSeq, fresh.donePromoted
			}
		}
		targets[i].relayMarker, targets[i].relayObserved = false, false
		targets[i].evSeq = 0
	}
}

// targetOf is the polled target named name, the zero target when none is.
func targetOf(targets []pollTarget, name string) pollTarget {
	for _, t := range targets {
		if t.name == name {
			return t
		}
	}
	return pollTarget{}
}

// pollPause lets a timeout or signal interrupt both the settle gap and
// the pauses between observations. Callers discard a partial observation.
func (e Env) pollPause(ctx context.Context, d time.Duration) {
	if !e.defaultSleep {
		e.Sleep(d)
		return
	}
	if d <= 0 || ctx.Err() != nil {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// Keep a single capture per slot. The second pass replaces it after
// comparing movement, so a large scrollback need not survive both passes.
type pollSample struct {
	pane                    host.PaneRead
	err                     error
	native                  host.AgentStatus
	finished, unsent, moved bool
}

func independentPanes(targets []pollTarget) bool {
	if len(targets) < 2 {
		return false
	}
	seen := make(map[string]bool, len(targets))
	for _, t := range targets {
		if seen[t.handle] {
			return false
		}
		seen[t.handle] = true
	}
	return true
}

// readPollPhase joins all reads before settling or processing results.
// Only the reader assigned index i writes samples[i].
func readPollPhase(ctx context.Context, n int, parallel bool, read func(int)) {
	if !parallel {
		for i := 0; i < n && ctx.Err() == nil; i++ {
			read(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(n, 4) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				read(i)
			}
		}()
	}
	wg.Wait()
}

// classify reads each target's pane twice, settle apart, and classifies it.
// It touches no file: Poll and Wait record the result.
// First capture for every slot, then settle once, then the second capture, so
// N slots cost one settle interval, not N.
//
// A slot whose host numbers its turns (herdr's completion_seq, #511) and
// reports one finished past the slot's dispatch baseline is read once, with
// no movement check: the agent is at rest by the host's own count, so a pane
// that redraws is not a pulse. The text rules still decide its state. When
// every slot is such a slot, nothing settles and slept is false.
//
// settling reports a slot that is BUSY only because its pane moved while the
// host's own status was not `working` (herdr idle or done, or no native
// status). The host sends no event when such a pane comes to rest, so a
// caller woken by events must re-classify it on its own (#211: herdr's
// scrollback reads differ for a moment after a turn ends).
func (e Env) classify(ctx context.Context, h host.Host, targets []pollTarget, settle time.Duration, lines int, memo *widenMemo) (rows []PollRow, settling, slept bool) {
	caps := h.Capabilities()
	parallel := caps.ParallelPoll && independentPanes(targets)
	samples := make([]pollSample, len(targets))
	readPollPhase(ctx, len(targets), parallel, func(i int) {
		t, s := targets[i], &samples[i]
		// The turn is read before the capture: a capture taken after the
		// host counted the turn finished holds all of its output.
		if tr := caps.TurnReader; tr != nil && t.turnSeq > 0 && ctx.Err() == nil {
			if tn, ok := tr.Turn(ctx, t.name, t.handle); ok && tn.Finished(t.turnSeq) {
				s.finished = true
				s.native = host.AgentStatus{State: tn.Status}
			}
		}
		s.pane, s.err = readPane(ctx, h, t, lines)
	})
	needSettle := false
	for i, t := range targets {
		s := &samples[i]
		targets[i].relayObserved = t.relayObserved || t.relayPending > 0 && relayMarkerVisible(s.pane.Text, lines, t.relayPending)
		s.unsent = t.unsent && t.relayPending == 0 && !t.eventAfterDispatch()
		needSettle = needSettle || !s.finished
	}
	if ctx.Err() != nil {
		return nil, false, false
	}
	if needSettle {
		e.pollPause(ctx, settle)
		slept = true
	}

	readSecond := func(i int) {
		t, s := targets[i], &samples[i]
		if s.finished || s.unsent {
			return
		}
		second, err := readPane(ctx, h, t, lines)
		if ctx.Err() != nil {
			return
		}
		s.native = h.Status(ctx, t.name, t.handle)
		if err != nil {
			s.err = err
		}
		s.moved = s.pane.Text != second.Text
		s.pane = second
	}
	if parallel && needSettle {
		readPollPhase(ctx, len(targets), true, readSecond)
	}
	for i, t := range targets {
		if ctx.Err() != nil {
			return nil, false, slept
		}
		s := &samples[i]
		if s.unsent {
			rows = append(rows, PollRow{t.name, StateBlocked, "dispatch: brief was not submitted; retry the task dispatch"})
			continue
		}
		// push appends the row after the slot's own event had its say.
		push := func(row PollRow) {
			row, used := t.weigh(row)
			if used {
				targets[i].evSeq = t.ev.Seq
			}
			rows = append(rows, row)
		}
		if !parallel {
			// Stateful adapters finish each slot (including any wider reads)
			// before starting the next slot's second capture.
			readSecond(i)
		}
		native := withReadFailure(s.native, s.err)
		st, ev, fault := classifyFor(t.kind, s.pane.Text, s.moved, lines, native)
		t.fault, targets[i].fault = fault, fault
		st, ev = widenForSentinel(memo, ctx, h, t, st, ev, s.pane, lines, native)
		t.relayMarker = t.relayPending > 0 && relayMarkerVisible(s.pane.Text, lines, t.relayPending)
		targets[i].relayMarker = t.relayMarker
		t.relayObserved = t.relayObserved || t.relayMarker
		targets[i].observeTurn(st, ev, s.moved, native.State)
		st, ev = e.gateRelayCapture(ctx, h, &t, st, ev, s.pane.Text, lines)
		targets[i].relayObserved = t.relayObserved
		if !s.finished && st == StateUnknown && ctx.Err() == nil {
			// herdr says why it could not classify the agent; a failing or
			// absent explain leaves the generic evidence as it was.
			if x := h.Capabilities().Explainer; x != nil {
				if why := x.Explain(ctx, t.name, t.handle); why != "" {
					ev += ": herdr explain: " + strutil.Clip(why, 200)
				}
			}
		}
		if st == StateBusy && s.moved && native.State != host.StatusWorking {
			settling = true
		}
		push(PollRow{t.name, st, ev})
	}
	if ctx.Err() != nil {
		return nil, false, slept
	}
	return rows, settling, slept
}

// readPane reads a slot's pane. err says the read failed, which is not the
// same as a pane with no text.
func readPane(ctx context.Context, h host.Host, t pollTarget, lines int) (host.PaneRead, error) {
	if err := ctx.Err(); err != nil {
		return host.PaneRead{}, err
	}
	return h.ReadPane(ctx, t.name, t.handle, lines)
}

// withReadFailure folds a failed pane read into the host's native status. A
// window the host says is gone is proof (`gone`). Any other failed read says
// nothing about the agent, so it yields to what the host itself reports
// (`working`, a `blocked` dialog, `gone`, its own unverifiable) and is only
// pane-unreadable when the host has nothing better.
func withReadFailure(native host.AgentStatus, err error) host.AgentStatus {
	if err == nil {
		return native
	}
	if errors.Is(err, host.ErrPaneGone) {
		return host.AgentStatus{State: host.StatusGone}
	}
	if JudgeLiveness(LivenessEvidence{Native: native}).State != LivenessAlive || native.State == host.StatusWorking || native.State == host.StatusBlocked {
		return native
	}
	return host.AgentStatus{State: host.StatusUnverifiable, Reason: host.ReasonPaneUnreadable}
}

// IsPRURL reports whether s is a PR or MR URL, the shape `worker poll` stores
// in slot.pr.
func IsPRURL(s string) bool {
	_, ok := tracker.ParsePRURL(s)
	return ok
}

// NativeDoneIsStale says the host's native done or idle is an earlier turn's:
// the slot records a dispatch (busy) that no worker event has answered since.
// `round status` reads it so a freshly reassigned slot is not shown done while
// `worker poll` reads it busy (#3311).
func NativeDoneIsStale(s *Slot, native string) bool {
	if s == nil || (native != host.StatusDone && native != host.StatusIdle) || !IsBusy(s.State()) {
		return false
	}
	return !slotTarget(s).eventAfterDispatch()
}
