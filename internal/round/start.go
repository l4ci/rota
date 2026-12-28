package round

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"

	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

// StartOpts are the flags of `rota round start`, with the config already read.
type StartOpts struct {
	Scope      string
	Items      []string // the slate, for scope slate
	Slots      int      // 0 means the recorded count on a renewed lease, else DefaultNum
	Base       string
	Settings   roundcfg.Settings
	DefaultNum int // round.slots: a new round's slots when Slots is 0
	// Dispatch is round.dispatch and LookPath the PATH probe; together with
	// the env's Getenv they resolve the round's host (C8). A nil LookPath is exec.LookPath.
	Dispatch string
	LookPath func(string) (string, error)
}

// Started is what Start did.
type Started struct {
	Round      int
	Scope      string
	Base       string
	Slots      []*jsonx.Object
	Slate      []string
	Host       host.Kind // the round's host: herdr, tmux or solo
	Lease      roundlease.Lease
	LeaseState roundlease.State
	Reclaimed  roundlease.Lease // the stale lease replaced, zero when none
	Outcome    roundlease.Outcome
	Changed    bool
	Warnings   []string
}

// Start takes the lease, provisions the roster slots and records the scope.
// It starts no agent and does not touch the backlog. The caller computes
// candidates and drift afterwards.
func (e Env) Start(ctx context.Context, root string, o StartOpts) (Started, error) {
	var res Started
	set := o.Settings
	// An empty Scope means --scope was not given. Items alone make a slate; a
	// round that is not yet known to renew is checked before it takes the lease.
	scope := o.Scope
	if scope == "" && len(o.Items) > 0 {
		scope = roundcfg.ScopeSlate
	}
	checkScope := func(scope string) error {
		if scope == roundcfg.ScopeSlate && len(o.Items) == 0 {
			return &exitcode.Error{Exit: exitcode.ExitUsage, Message: "scope slate needs --items <ID>[,<ID>…]"}
		}
		if scope != roundcfg.ScopeSlate && len(o.Items) > 0 {
			return &exitcode.Error{Exit: exitcode.ExitUsage, Message: "--items only applies to scope slate"}
		}
		return nil
	}
	recScope, recSlate := SlateOf(root)
	if scope != "" {
		if err := checkScope(scope); err != nil {
			return res, err
		}
	} else if recScope == "" {
		// Nothing recorded and no flags: only the round.scope default can apply, so
		// it is the one value checked before the lease.
		if err := checkScope(set.Scope); err != nil {
			return res, err
		}
	}
	base := o.Base
	if base == "" {
		if err := e.baseCfgErr(); err != nil {
			return res, err
		}
		base = e.Base
	}
	res.Base = base

	cd, err := e.commonDir(ctx, root)
	if err != nil {
		return res, err
	}
	le := e.Lease
	holder := le.Discover(e.HolderPID, e.getenv())
	reg, err := worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	prev, _ := reg.Round()
	// A renewed start without --slots keeps the recorded count, capped at the
	// roster as Members caps it, so a resume never resizes a live round (#5977).
	// Settled before Acquire: a refused count must leave the lease alone.
	n := o.Slots
	if n <= 0 {
		n = o.DefaultNum
		cur, _, held, err := le.Holds(cd, e.HolderPID, e.getenv())
		if rec := reg.SlotCount(); err == nil && held && cur.Round > 0 && rec > 0 {
			n = min(rec, len(set.Roster))
			if n < rec {
				res.Warnings = append(res.Warnings, fmt.Sprintf("the round recorded %d slots but round.roster names %d agents: using %d", rec, len(set.Roster), n))
			}
		}
	}
	if n <= 0 || n > len(set.Roster) {
		return res, &exitcode.Error{Exit: exitcode.ExitUsage,
			Message: fmt.Sprintf("%d slots asked for but round.roster names %d agents; extend round.roster, or lower --slots or round.slots", n, len(set.Roster))}
	}
	l, out, stale, err := le.Acquire(cd, root, holder, prev+1)
	if err != nil {
		if held, ok := err.(*roundlease.HeldError); ok {
			return res, &exitcode.Error{Exit: exitcode.ExitRefused, Message: held.Error(), Data: held}
		}
		return res, &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: err.Error()}
	}
	res.Lease, res.Outcome, res.LeaseState = l, out, roundlease.Live
	if holder.Unverified {
		res.Warnings = append(res.Warnings, fmt.Sprintf("could not read the process ancestry: the lease is bound to pid %d, likely a shell that exits with this command, so later round verbs may refuse it; set %s or pass --holder-pid", holder.PID, roundlease.HolderPIDEnv))
	}
	if out == roundlease.Reclaimed {
		res.Reclaimed = stale
		who := "an unreadable lease file"
		if stale.PID > 0 {
			who = fmt.Sprintf("pid %d", stale.PID)
		}
		res.Warnings = append(res.Warnings, "reclaimed stale lease held by "+who)
	}

	// A new round ages the ledger out; a renewed one has nothing new to age.
	if out != roundlease.Renewed {
		if _, err := ledger.Trim(root, l.Round, set.LedgerKeep); err != nil {
			res.Warnings = append(res.Warnings, "round ledger not trimmed: "+err.Error())
		}
	}

	// A renewed start without --scope or --items honours the recorded scope; a
	// new round does not inherit a stale one. resolveScope owns the order.
	honoured := ""
	if scope == "" && out == roundlease.Renewed {
		honoured = recScope
	}
	fromRecorded := scope == "" && honoured != ""
	scope = resolveScope(scope, honoured, set.Scope)
	var slate []string
	if fromRecorded {
		slate = recSlate
	} else {
		if err := checkScope(scope); err != nil {
			return res, err
		}
		slate = normaliseSlate(o.Items)
	}
	res.Scope = scope

	pool, err := e.Worker.PoolInit(ctx, root, worker.InitOpts{
		// The follow-up reserve is provisioned with the active slots (#2580).
		Base: base, Session: "rota", Names: set.Roster[:min(n+max(set.FollowupReserve, 0), len(set.Roster))], BranchPrefix: worker.ParkPrefix,
	}, nil)
	if err != nil {
		return res, err
	}
	res.Changed = pool.Changed || out != roundlease.Renewed
	res.Warnings = append(res.Warnings, pool.Warnings...)

	if err := worker.Update(root, func(doc *worker.Doc) {
		if out != roundlease.Renewed { // taken, reclaimed or numbered
			doc.SetRound(l.Round)
			// The layout belongs to one round. The CLI pane is kept: `rota
			// orchestrate` records it just before the orchestrator runs this.
			doc.SetLayout("")
		}
		// The host is chosen once per round: a restarted start keeps it, a new
		// round (a newly taken lease) resolves again.
		if rec := doc.Host(); rec != "" && out == roundlease.Renewed {
			res.Host = rec
		} else {
			res.Host = host.Resolve("", host.KindOf(o.Dispatch), e.getenv(), o.LookPath)
			doc.SetHost(res.Host)
		}
		doc.SetScope(scope)
		doc.SetSlotCount(n)
		if scope == roundcfg.ScopeSlate {
			doc.SetSlate(slate)
		} else {
			doc.ClearSlate()
		}
	}); err != nil {
		return res, err
	}
	res.Round, res.Slate = l.Round, slate
	// The round's slots are the first n roster names, then those past n that
	// still hold work, marked draining (#1097). Other registered roster slots
	// stay parked outside the round; slots from `pool init` stay out.
	reg, err = worker.LoadRegistry(root)
	if err != nil {
		return res, err
	}
	active, draining := Members(reg, set)
	for _, name := range active {
		if s := reg.Slot(name); s != nil {
			res.Slots = append(res.Slots, worker.SlotData(s))
		}
	}
	for _, name := range draining {
		d := worker.SlotData(reg.Slot(name))
		d.Set("draining", true)
		res.Slots = append(res.Slots, d)
	}
	return res, nil
}

// SlateOf is the recorded slate and scope of the round, "" and nil when none.
func SlateOf(root string) (scope string, slate []string) {
	reg := worker.LoadRegistryTolerant(root) // a display and slate-guard read; round start reads the registry strictly
	return reg.Scope(), reg.Slate()
}

func normaliseSlate(items []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, it := range items {
		it = worker.NormID(it)
		if it != "" && !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	return out
}
