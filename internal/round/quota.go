package round

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/limits"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/usagelimit"
	"github.com/l4ci/rota/internal/worker"
)

// Cap is how many roster slots the round may fill right now. It is the roster
// size until every account a worker could run under is cooling down; then it is
// the slots already holding an issue, so nothing new starts until a reset.
type Cap struct {
	Roster, Effective int
	// Reason says why Effective is below Roster; empty otherwise.
	Reason string
	// ResumesAt is the earliest reset among the cooling accounts, zero when
	// the cap is not reduced.
	ResumesAt time.Time
}

// Reduced reports whether the cap is below the roster size.
func (c Cap) Reduced() bool { return c.Effective < c.Roster }

// pool is one account pool: the resets of its cooling accounts and whether
// every configured account is cooling (an unconfigured pool is never closed).
type pool struct {
	resets []time.Time
	closed bool
}

// meterPool reads a metered kind's accounts through their usage meters.
// Accounts whose usage cannot be read count as free.
func (e Env) meterPool(ctx context.Context, root string) pool {
	var p pool
	if e.Worker.Accounts() == nil {
		return p
	}
	meters := e.Worker.Accounts().Meters(ctx, root)
	for _, m := range meters {
		if m.Verdict == usagelimit.VerdictCooling && m.ResetsAt != nil {
			p.resets = append(p.resets, *m.ResetsAt)
		}
	}
	p.closed = len(meters) > 0 && len(p.resets) == len(meters)
	return p
}

// loggedPool reads the accounts of a kind with no usage meter through the
// limits the watcher logged.
func (e Env) loggedPool(root string, h harness.Accounts) (p pool) {
	logins := harness.AccountsFor(e.Worker.Config(root), h.Kind(), "").Entries
	cooling := limits.Cooling(limits.Load(root), h.Kind(), e.now())
	for _, l := range logins {
		if at, ok := cooling[l.Name]; ok {
			p.resets = append(p.resets, at)
		}
	}
	p.closed = len(logins) > 0 && len(p.resets) == len(logins)
	return p
}

// poolOf is the pool of a kind.
func (e Env) poolOf(ctx context.Context, root string, h harness.Accounts) pool {
	if h.UsageMeter() {
		return e.meterPool(ctx, root)
	}
	return e.loggedPool(root, h)
}

// poolKey is the config key of the kind's accounts.
func (e Env) poolKey(root string, h harness.Accounts) string {
	return harness.AccountsFor(e.Worker.Config(root), h.Kind(), "").Key
}

// QuotaCap reads the account headroom behind the roster. The cap drops to the
// slots already holding an issue when no pool a worker could run under has
// headroom. A pool counts when its kind is one the round may use
// (allowedKinds: round.harnesses, else every kind with a round.accounts entry,
// else claude). When allowedKinds is empty (every round.harnesses kind has only
// review.accounts logins) no worker can be placed: the cap drops to the held
// slots with a reason naming round.accounts, as the placement refusal does.
func (e Env) QuotaCap(ctx context.Context, root string, set roundcfg.Settings) Cap {
	reg := worker.LoadRegistryTolerant(root) // no error return: a cap is advisory, the assign verb reads the registry strictly
	active, _ := Members(reg, set)
	c := Cap{Roster: len(active), Effective: len(active)}
	held := func() int {
		n := 0
		for _, name := range active {
			if s := reg.Slot(name); s != nil && !SlotIdle(s) {
				n++
			}
		}
		return n
	}
	allowed := allowedKinds(e.Worker.Config(root), set)
	if len(allowed) == 0 {
		c.Effective = held()
		c.Reason = "no worker account: every harness in round.harnesses has only review.accounts logins; add one to round.accounts or list another harness"
		return c
	}
	var open bool
	var resets []time.Time
	var pools []string
	for _, k := range harness.Kinds() {
		h := harness.ResolveAccounts(k)
		if !slices.Contains(allowed, k) {
			continue
		}
		p := e.poolOf(ctx, root, h)
		key := e.poolKey(root, h)
		if !p.closed {
			open = true
		}
		resets, pools = append(resets, p.resets...), append(pools, key)
	}
	if open || len(pools) == 0 {
		return c
	}
	c.ResumesAt = earliest(resets)
	c.Reason = coolingWhy(strings.Join(pools, " and "), c.ResumesAt)
	c.Effective = held()
	return c
}

// coolingWhy is the reason text: which accounts, and when the first resets.
func coolingWhy(pool string, resumes time.Time) string {
	return fmt.Sprintf("every %s account is cooling down; slots fill again at %s", pool, stamp.Display(resumes))
}

func earliest(ts []time.Time) time.Time {
	out := ts[0]
	for _, t := range ts[1:] {
		if t.Before(out) {
			out = t
		}
	}
	return out
}
