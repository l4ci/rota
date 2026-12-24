package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/roundtick"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

// The autopilot watch lands in a process of its own (#5946), so it can exit to
// report a finished worker while the landing goes on. roundtick/landing.go
// owns the rules; this file starts, finds and stops that process.

// landingVerb is the internal entry point of the landing process. It is no
// verb of the tree: only the watch starts it, with the id of a plan it stored.
const landingVerb = "__landing"

func landingTree() *Command {
	return &Command{Name: "rota", Subs: []*Command{
		{Name: landingVerb, Fence: fenceAllowed, Summary: "internal: run a landing the autopilot watch planned", Verb: runLanding},
	}}
}

func runLanding(fs *flag.FlagSet) RunFunc {
	base := fs.String("base", "", "the watch's --base")
	return holderPIDFlag(fs, "the watch's --holder-pid", func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("want one landing id")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		set, err := c.deps().roundSettings(root, roundConfigRequired)
		if err != nil {
			return Result{}, err
		}
		cd, err := c.CommonDir(root)
		if err != nil {
			return Result{}, Resolution("%v", err)
		}
		// SIGTERM cancels the running gate or train, which ends cleanly and
		// says so in its result.
		ctx, stop := c.workerContext()
		defer stop()
		c.ctx = ctx
		return Result{}, roundtick.RunLanding(ctx, landingPass(c, root, cd, *base, set), args[0])
	})
}

// spawnLanding starts `rota __landing <id>`, detached from the watch.
func spawnLanding(root, commonDir, id, base string, holderPID int) (int, error) {
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	args := []string{landingVerb, id}
	if base != "" {
		args = append(args, "--base", base)
	}
	if holderPID != 0 {
		args = append(args, "--holder-pid", strconv.Itoa(holderPID))
	}
	return proc.StartDetached(proc.Cmd{Name: self, Args: args, Dir: root}, roundtick.LandingLog(commonDir, id))
}

// landings is the store of the round's background landing. background lets a
// tick start one; without it a tick lands by itself but still sees one.
func landings(c *Ctx, root, commonDir, base string, background bool) *roundtick.Landings {
	d := c.deps()
	lease := d.LeaseEnv()
	l := &roundtick.Landings{
		CommonDir: commonDir, Now: d.Now, Identity: lease.Identity, Running: lease.Running,
		Stop: func(pid int, start uint64) error { return d.EndProcess(pid, start, syscall.SIGTERM) },
		Round: func() (int, error) {
			cur, _, err := lease.Read(commonDir)
			return cur.Round, err
		},
		Busy: func(ctx context.Context) string {
			we := workerEnvCtx(c, ctx)
			if held, err := we.LandLockHeld(ctx, root); err != nil || !held {
				return "" // unreadable: the gate takes the lock itself and says why not
			}
			return strutil.FirstNonEmpty(we.LandLockHolder(ctx, root), "another landing")
		},
	}
	if background && d.SpawnLanding != nil {
		pid := c.holderPID
		l.Spawn = func(id string) (int, error) { return d.SpawnLanding(root, commonDir, id, base, pid) }
	}
	return l
}

// landingPass is a pass that runs or reports a landing. It needs no lease and
// no backlog: the plan is made, and a stopped round still reports its outcome.
func landingPass(c *Ctx, root, commonDir, base string, set roundcfg.Settings) roundtick.Pass {
	renv := c.withHolder(c.deps().RoundEnv(c.Context(), root, RoundOpts{Worker: workerEnvCtx(c, c.Context())}))
	return roundtick.Pass{
		CommonDir: commonDir,
		Config:    roundtick.Config{Settings: set, Base: renv.Base, BaseOverride: base},
		Landings:  landings(c, root, commonDir, base, false),
		World: func(st roundtick.State, observe bool) roundtick.World {
			return &tickWorld{c: c, root: root, set: set, renv: renv, state: st, commonDir: commonDir, round: st.Round, observe: observe}
		},
	}
}

// watchedLanding is the roundwatch.Landing of the round.
type watchedLanding struct {
	c                     *Ctx
	root, commonDir, base string
	set                   roundcfg.Settings
}

func (w watchedLanding) store() *roundtick.Landings {
	return landings(w.c, w.root, w.commonDir, w.base, false)
}

func (w watchedLanding) Running() bool {
	_, running, err := w.store().Current()
	return err == nil && running
}

func (w watchedLanding) Cancel() {
	if err := w.store().Cancel(); err != nil {
		w.c.Warn("the running landing was not stopped: %v", err)
	}
}

func (w watchedLanding) Settle() roundtick.Result {
	c := *w.c
	c.ctx = context.WithoutCancel(w.c.Context()) // an interrupted watch still reports
	r, err := roundtick.SettleLanding(landingPass(&c, w.root, w.commonDir, w.base, w.set))
	w.c.warnings = c.warnings
	if err != nil {
		w.c.Warn("the landing's outcome was not fully recorded: %v", err)
	}
	return r
}

// awaitLanding waits until no landing process runs, for a wind-down. The note
// names a landing whose outcome no tick has reported.
func awaitLanding(ctx context.Context, c *Ctx, root, commonDir string) (string, error) {
	store := landings(c, root, commonDir, "", false)
	told := false
	for {
		rec, running, err := store.Current()
		switch {
		case err != nil:
			return "", err
		case rec == nil:
			return "", nil
		case !running:
			return "the landing of " + strings.Join(landingNames(rec), " ") + " is not reported yet (" + landingOutcome(rec) + "); the next autopilot tick reports it", nil
		}
		if !told {
			told = true
			c.Warn("waiting for the landing of %s, started %s", strings.Join(landingNames(rec), " "), rec.StartedAt)
		}
		select {
		case <-ctx.Done():
			return "", Unavailable("interrupted while the landing of %s runs; it goes on", strings.Join(landingNames(rec), " "))
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// landingOutcome is one word or reason per target of a landing that ended.
func landingOutcome(l *roundtick.Landing) string {
	var out []string
	for _, m := range l.Results {
		what := strutil.FirstNonEmpty(m.Held, m.Verdict, m.Detail, "not landed")
		switch {
		case m.Landed:
			what = "merged"
		case m.AlreadyMerged:
			what = "already merged"
		}
		out = append(out, m.Target+": "+what)
	}
	for _, t := range l.Lost() {
		out = append(out, t.Target+": "+roundtick.LostWhy)
	}
	return strings.Join(out, "; ")
}

// landingStatus adds the background landing to `round status`.
func landingStatus(c *Ctx, root string, d *jsonx.Object) []string {
	cd, err := c.CommonDir(root)
	if err != nil {
		return nil
	}
	rec, running, err := landings(c, root, cd, "", false).Current()
	if err != nil {
		c.Warn("%v", err)
		return nil
	}
	if rec == nil {
		return nil
	}
	o := landingData(rec)
	d.Set("landing", o)
	names := strings.Join(landingNames(rec), " ")
	if running {
		o.Set("state", "running")
		return []string{fmt.Sprintf("landing\trunning\t%s\tsince %s", names, rec.StartedAt)}
	}
	o.Set("state", "unreported")
	o.Set("outcome", landingOutcome(rec))
	return []string{fmt.Sprintf("landing\tunreported\t%s\t%s; the next autopilot tick reports it", names, landingOutcome(rec))}
}

func landingData(l *roundtick.Landing) *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("targets", jsonx.Strings(landingNames(l)))
	o.Set("startedAt", l.StartedAt)
	return o
}

func landingNames(l *roundtick.Landing) []string {
	var out []string
	for _, t := range l.Targets() {
		out = append(out, t.Target)
	}
	return out
}

// notLanding drops the PRs a background landing holds: advice to land them
// would start a second landing. The land lock says the same once the owner has
// taken it.
func notLanding(c *Ctx, root string, waiting []waitingPR) []waitingPR {
	cd, err := c.CommonDir(root)
	if err != nil || len(waiting) == 0 {
		return waiting
	}
	rec, running, err := landings(c, root, cd, "", false).Current()
	if err != nil || !running {
		return waiting
	}
	return slices.DeleteFunc(slices.Clone(waiting), func(w waitingPR) bool {
		n, ok := worker.PRRefNumber(w.PR)
		return ok && slices.ContainsFunc(rec.Targets(), func(t roundtick.LandingTarget) bool {
			m, isPR := worker.PRRefNumber(t.PR)
			return isPR && m == n
		})
	})
}
