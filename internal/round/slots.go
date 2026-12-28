package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/usagelimit"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/worker"
)

// Slot selection has one owner. A roster slot takes the next issue in this
// order: the slot already holding it (resume), an idle slot, then a slot whose
// PR can be queued. Assign, best-of, the architecture and quota counts and the
// limit watcher all read it from here.

// SlotIdle says whether a roster slot can take an issue now: it holds nothing
// and is not busy (a live session is working in its pane). An adopted
// (external) slot has no session to dispatch into, so Transfer and assign
// refuse it; it is never idle.
func SlotIdle(s *worker.Slot) bool {
	return s != nil && s.HeldID() == "" && !worker.IsBusy(s.State()) && !s.IsExternal()
}

// SlotAccount is the harness kind ("codex", or "" for Claude) and the account
// a slot last ran under.
func SlotAccount(s *worker.Slot) (kind, account string) {
	if h := harness.ResolveAccounts(s.Kind()); !h.UsageMeter() {
		kind = h.Kind()
	}
	return kind, s.AccountFor("")
}

// SlotLoginProblem says why a slot's account cannot start a session: its
// config dir has no usable Claude login (Env.Login). "" when it
// has one, and for a slot with no config dir or on a harness without a usage
// meter (codex), which this check does not cover.
func (e Env) SlotLoginProblem(s *worker.Slot) string {
	if s == nil || s.ConfigDir() == "" || !harness.ResolveAccounts(s.Kind()).UsageMeter() {
		return ""
	}
	home, _ := e.Home()
	return e.Login.Problem(usagelimit.ExpandConfigDirIn(s.ConfigDir(), home))
}

// loginHint names the two commands that repair a slot whose account has no login.
func loginHint(s *worker.Slot) string {
	return "rota worker account assign " + s.Name() + " <account> moves it to another account, or CLAUDE_CONFIG_DIR=" + s.ConfigDir() + " claude /login logs this one in again"
}

// Members splits round.roster into the round's slots. Active is the first n
// names, where n is the count `round start` recorded (--slots, else
// round.slots), capped at the roster: only they take new work. Draining is
// the roster slots past n that still hold work (HoldsWork): they stay in the
// round, take nothing new, and leave it once their work lands or moves.
// Other registered slots past n are parked outside the round (#1097 D3).
// It reads, never writes: only start persists the count.
func Members(reg worker.Registry, set roundcfg.Settings) (active, draining []string) {
	n := reg.SlotCount()
	if n <= 0 {
		n = set.Slots
	}
	if n <= 0 || n > len(set.Roster) {
		n = len(set.Roster)
	}
	for _, name := range set.Roster[n:] {
		if s := reg.Slot(name); s != nil && HoldsWork(reg, s) {
			draining = append(draining, name)
		}
	}
	return set.Roster[:n], draining
}

// HoldsWork says whether a slot still has work in the round: an item, a
// claim, or a PR queued for review from it.
func HoldsWork(reg worker.Registry, s *worker.Slot) bool {
	if s.HeldID() != "" || s.ClaimID() != "" {
		return true
	}
	for _, q := range reg.PRs() {
		if q.From == s.Name() {
			return true
		}
	}
	return false
}

// Reserve is the follow-up reserve (round.followupReserve, #2580): the roster
// names right after the active ones, at most that many and never past the
// roster. Only a follow-up a person asked for may take one (Transfer with
// Reserve); backlog work never does. A reserve slot holding a follow-up is a
// draining slot like any past the slot count: in use while it holds work, free
// once that lands or moves, so the reserve keeps no state of its own.
func Reserve(reg worker.Registry, set roundcfg.Settings) []string {
	active, _ := Members(reg, set)
	n := len(active)
	end := min(n+max(set.FollowupReserve, 0), len(set.Roster))
	return slices.Clone(set.Roster[n:end])
}

// CountIdle is how many roster slots are idle.
func CountIdle(reg worker.Registry, roster []string) int {
	n := 0
	for _, name := range roster {
		if SlotIdle(reg.Slot(name)) {
			n++
		}
	}
	return n
}

// IdleSlot is the first idle roster slot on the given harness kind and
// account, which is the receiver the limit watcher moves a limited slot's
// issue to. Transfer accepts every slot it returns.
func IdleSlot(reg worker.Registry, roster []string, kind, account string) (string, bool) {
	for _, name := range roster {
		s := reg.Slot(name)
		if !SlotIdle(s) {
			continue
		}
		if k, a := SlotAccount(s); k == kind && a == account {
			return name, true
		}
	}
	return "", false
}

// pickSlots chooses up to n roster slots for the issue held (a normalised ID):
// the pre-chosen slots first, then holders of the issue (resume, any roster
// slot, a draining one included), then the round's active slots that are
// idle or whose PR can be queued: only they take new work (Members). A slot
// is never listed twice. A new-work slot whose account has no login
// (Env.SlotLoginProblem) is not picked: skipped names each with its problem, for
// the caller's warning.
func (e Env) pickSlots(ctx context.Context, root string, reg worker.Registry, set roundcfg.Settings, held string, n int, pre ...*worker.Slot) (out []*worker.Slot, skipped, unresolved []string) {
	roster := set.Roster
	active, _ := Members(reg, set)
	// An unresolved Core delivery refuses the slot's next relay (#3321): a slot
	// that would take new work, a pre-chosen one included, is skipped unless its
	// worker demonstrably consumed it (#3320). A holder of this very issue is
	// exempt: resuming re-sends its own brief, which coreRetry retries instead of
	// refusing, and skipping it would hand its issue to a second slot.
	deliveryOK := func(s *worker.Slot) bool {
		if held != "" && s.HeldID() == held || !s.CoreDeliveryUnresolved() || e.Worker.CoreConsumed(ctx, root, s) {
			return true
		}
		entry := fmt.Sprintf("%s (Core delivery %s)", s.Name(), s.CoreDeliveryState())
		if !slices.Contains(unresolved, entry) {
			unresolved = append(unresolved, entry)
		}
		return false
	}
	add := func(s *worker.Slot) {
		if s != nil && deliveryOK(s) && len(out) < n && !slices.ContainsFunc(out, func(p *worker.Slot) bool { return p.Name() == s.Name() }) {
			out = append(out, s)
		}
	}
	for _, s := range pre {
		add(s)
	}
	for _, name := range roster {
		if s := reg.Slot(name); held != "" && s != nil && s.HeldID() == held {
			add(s)
		}
	}
	usable := func(s *worker.Slot) bool {
		// With placement on, the slot's old account is not the one it will run
		// under: the pick checks the new one.
		if why := e.SlotLoginProblem(s); why != "" && !(e.placesAccounts(root) && !s.Holds(held)) {
			skipped = append(skipped, fmt.Sprintf("%s (%s in %s)", s.Name(), why, s.ConfigDir()))
			return false
		}
		return true
	}
	for _, name := range active {
		if s := reg.Slot(name); SlotIdle(s) && len(out) < n && usable(s) {
			add(s)
		}
	}
	for _, name := range active {
		if len(out) == n {
			break
		}
		if s := reg.Slot(name); s != nil {
			if ok, _ := e.parkable(ctx, root, nil, s); ok && usable(s) {
				add(s)
			}
		}
	}
	return out, skipped, unresolved
}

// FreeSlot previews the slot a new assignment would select, without
// parking or dispatching it. Advice uses the same active-slot, login and clean
// worktree checks as assign rather than treating every done slot as free. Like
// assign it needs the project root and an env with account picking on, or the
// login check judges a slot by an account it will not run under.
// warnings name the slots skipped for an unresolved Core delivery.
func (e Env) FreeSlot(ctx context.Context, root string, reg worker.Registry, set roundcfg.Settings) (name string, ok bool, warnings []string) {
	slots, _, unresolved := e.pickSlots(ctx, root, reg, set, "", 1)
	if len(unresolved) > 0 {
		warnings = []string{"skipped slots with an unresolved delivery: " + strings.Join(unresolved, "; ")}
	}
	if len(slots) == 0 {
		return "", false, warnings
	}
	return slots[0].Name(), true, warnings
}

// checkActive refuses new work for a roster slot past the round's slot count:
// it drains, or is parked outside the round. resuming is a slot taking back
// the issue it already holds, which is not new work.
func checkActive(reg worker.Registry, set roundcfg.Settings, name string, resuming, reserve bool) error {
	active, draining := Members(reg, set)
	if resuming || slices.Contains(active, name) || reserve && slices.Contains(Reserve(reg, set), name) {
		return nil
	}
	why := "is parked outside the round"
	if slices.Contains(draining, name) {
		why = "is draining: it finishes the work it holds"
	}
	return blocked(blockedby.Draining, "slot %s %s and takes no new work; the round uses its first %d roster slots (rota round start --slots <n> changes that)", name, why, len(active))
}

// IdleSlotInRound is IdleSlot over the round's active slots: a slot draining
// past the slot count takes no moved issue (#1097).
func IdleSlotInRound(reg worker.Registry, set roundcfg.Settings, kind, account string) (string, bool) {
	active, _ := Members(reg, set)
	return IdleSlot(reg, active, kind, account)
}
