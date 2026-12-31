package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/roundlease"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/hook"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/postgate"
	roundpkg "github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/usagelimit"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// The A7 verbs (worker pool, reset, account, ...) live in internal/worker;
// this file is their glue. Tests swap Deps.WorkerEnv and Deps.WorkerAccounts for fakes.

// workerContext is cancelled on SIGINT and SIGTERM, so a Ctrl-C reaches the
// git and host calls a verb has in flight instead of leaving them running.
//
// The signal is also remembered (Deps.Signals), so the dispatcher can tell this
// cancellation from an internal one when the verb returns context.Canceled.
func (c *Ctx) workerContext() (context.Context, context.CancelFunc) {
	sg := c.deps().Signals
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	sg.notify(sigs, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case <-sigs:
			sg.mark()
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(sigs); cancel() }
}

// workerEnvCtx is the worker Env bound to ctx.
func workerEnvCtx(c *Ctx, ctx context.Context) worker.Env {
	return c.deps().workerEnvFor(ctx)
}

func workerCommands() *Command {
	return &Command{Name: "worker", Summary: "/rota-work worker slots, hosts and accounts", Subs: []*Command{
		{Name: "pool", Summary: "slot registry, worktrees and branches", Subs: []*Command{
			{Name: "init", Fence: fenceAllowed, Summary: "create the slots' worktrees and register them", Verb: poolInit},
			{Name: "list", Fence: fenceAllowed, Summary: "list the registered slots", Verb: noFlags(runPoolList)},
			{Name: "reap", Fence: fenceAllowed, Summary: "remove slots, their worktrees and branches", Verb: poolReap},
		}},
		{Name: "adopt", Fence: fenceAllowed, Summary: "register a branch or worktree another tool started as a hostless slot", Verb: workerAdopt},
		{Name: "dispatch", Fence: fenceAllowed, Summary: "send a brief into a slot's session", Verb: workerDispatch},
		{Name: "inbox", Fence: fenceAllowed, Summary: "list the slot's durable inbox; --ack marks mail read, --handled/--returned resolve a request", Verb: workerInbox},
		{Name: "reply", Fence: fenceAllowed, Summary: "answer a reviewer on the slot's PR through the tracker", Verb: workerReply},
		{Name: "send", Fence: fenceAllowed, Summary: "record a typed event for the slot: blocked, question or heartbeat", Verb: workerSend},
		{Name: "prompt-check", Fence: fenceAllowed, Summary: "Codex UserPromptSubmit hook: pass only signed or maintainer input", Verb: workerPromptCheck},
		{Name: "poll", Fence: fenceAllowed, Summary: "classify slot states from their panes", Verb: workerPoll},
		{Name: "session", Summary: "attachable host session guarantee", Subs: []*Command{
			{Name: "check", Fence: fenceAllowed, Summary: "inside a managed host session? (exit 1 when outside)", Verb: sessionCheck},
			{Name: "ensure", Fence: fenceAllowed, Summary: "hand the orchestrator off into a host session", Verb: sessionEnsure},
		}},
		{Name: "done", Fence: fenceAllowed, Summary: "refuse a finished slot without a test.fast proof row at HEAD, else mark it done", Verb: workerDone},
		{Name: "verified", Fence: fenceAllowed, ReadOnly: true, Summary: "check whether the clean base tree has a reusable full verification", Verb: workerVerified},
		{Name: "gate", Fence: fenceRefused, Summary: "merge gate for one slot's branch or PR", Verb: workerGate},
		{Name: "train", Fence: fenceRefused, Summary: "verify several PRs merged together once, then land them", Verb: workerTrain, Subs: []*Command{
			{Name: "cancel", Fence: fenceRefused, Summary: "cancel the running train that holds a request id", Verb: workerTrainCancel},
		}},
		{Name: "refs", Fence: fenceRefused, Summary: "renew reference files on an integration branch in one commit, after a look approval", Verb: workerRefs},
		{Name: "reset", Fence: fenceAllowed, Summary: "refuse a slot that holds work, else cut a fresh task branch", Verb: workerReset},
		{Name: "account", Summary: "per-account usage headroom and slot assignment", Subs: []*Command{
			{Name: "list", Fence: fenceAllowed, Summary: "list accounts with their usage verdict", Verb: noFlags(runAccountList)},
			{Name: "pick", Fence: fenceAllowed, Summary: "name the account with the most headroom", Verb: accountPick},
			{Name: "assign", Fence: fenceAllowed, Summary: "put an account's config dir on a slot", Verb: accountAssign},
		}},
	}}
}

func slotList(slots []*jsonx.Object) []any {
	out := make([]any, 0, len(slots))
	for _, s := range slots {
		out = append(out, s)
	}
	return out
}

func slotLine(o *jsonx.Object) string {
	s := worker.AsSlot(o)
	return strings.Join([]string{s.Name(), s.State(), s.Branch(), s.Worktree()}, "\t")
}

func poolInit(fs *flag.FlagSet) RunFunc {
	slots := fs.String("slots", "", "number of slots to create")
	base := fs.String("base", "", "base branch (default: the current branch)")
	session := fs.String("session", "", "host session name (default: rota)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		n, err := strconv.Atoi(*slots)
		if *slots == "" || err != nil || n < 1 || strings.TrimLeft(*slots, "0123456789") != "" {
			return Result{}, Usage("--slots must be a positive integer")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		res, err := workerEnvCtx(c, ctx).PoolInit(ctx, root,
			worker.InitOpts{Slots: n, Base: *base, Session: *session}, c.deps().WorkerAccounts())
		if err != nil {
			return Result{}, err
		}
		for _, w := range res.Warnings {
			c.Warn("%s", w)
		}
		d := jsonx.NewObject()
		d.Set("session", res.Session)
		d.Set("base", res.Base)
		d.Set("slots", slotList(res.Slots))
		d.Set("changed", res.Changed)
		if len(res.Shared) > 0 {
			d.Set("shared", worker.SharedList(res.Shared))
		}
		var lines []string
		for _, s := range res.Slots {
			lines = append(lines, slotLine(s))
		}
		return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
	}
}

func runPoolList(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	root, err := c.Root()
	if err != nil {
		return Result{}, err
	}
	session, round, slots, err := worker.PoolList(root)
	if err != nil {
		return Result{}, err
	}
	d := jsonx.NewObject()
	if session != nil {
		d.Set("session", session)
	}
	if round != nil {
		d.Set("round", round)
	}
	d.Set("slots", slotList(slots))
	var lines []string
	for _, s := range slots {
		lines = append(lines, slotLine(s))
	}
	return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
}

func poolReap(fs *flag.FlagSet) RunFunc {
	all := fs.Bool("all", false, "reap every slot")
	return func(c *Ctx, args []string) (Result, error) {
		if (len(args) == 0) == !*all {
			return Result{}, Usage("reap needs slot names or --all, not both")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		external := map[string]bool{}
		// Tolerant: Reap below (and the CheckRegistry guard) refuse a corrupt registry.
		for _, s := range worker.LoadRegistryTolerant(root).Slots() {
			if s.IsExternal() {
				external[s.Name()] = true
			}
		}
		reaped, err := workerEnvCtx(c, ctx).Reap(root, args, *all)
		if err != nil {
			return Result{}, err
		}
		lines := make([]string, 0, len(reaped))
		for _, r := range reaped {
			if external[r] {
				r += ": external slot released, worktree and branch kept"
			}
			lines = append(lines, r)
		}
		d := jsonx.NewObject()
		list := make([]any, 0, len(reaped))
		for _, r := range reaped {
			list = append(list, r)
		}
		d.Set("reaped", list)
		d.Set("changed", len(reaped) > 0)
		return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
	}
}

func resetData(r worker.ResetResult) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("slot", r.Slot)
	d.Set("clean", r.Clean)
	d.Set("retained", r.Retained)
	if r.Branch != "" {
		d.Set("branch", r.Branch)
	}
	if r.Base != "" {
		d.Set("base", r.Base)
	}
	if r.SHA != "" {
		d.Set("sha", r.SHA)
	}
	if len(r.Dirty) > 0 {
		d.Set("dirty", jsonx.Strings(r.Dirty))
	}
	if len(r.Unmerged) > 0 {
		d.Set("unmerged", jsonx.Strings(r.Unmerged))
	}
	d.Set("changed", r.Changed)
	return d
}

// keepBlockData keeps err's data on an exit the dispatcher would drop it on
// when err carries a worker.BlockData (failWith folds its fields into the
// envelope). It reports whether err carries one.
func keepBlockData(err error) bool {
	var we *exitcode.Error
	if !errors.As(err, &we) {
		return false
	}
	if _, ok := we.Data.(worker.BlockData); !ok {
		return false
	}
	we.KeepData = true
	return true
}

// addResetBlock names what blocked a reset in its failure data.
func addResetBlock(d *jsonx.Object, err *exitcode.Error) {
	if err.Exit == ExitRefused { // exit 4 failure data names what blocked it
		d.Set("blockedBy", blockedby.SlotHoldsWork)
	}
	keepBlockData(err) // a fence names itself, not the dirty-slot guard: failWith folds it over this default
}

func workerReset(fs *flag.FlagSet) RunFunc {
	task := fs.String("task", "", "task id; names the per-task branch")
	check := fs.Bool("check-only", false, "stop after the guard: exit 0 only when the slot holds no work")
	return func(c *Ctx, args []string) (Result, error) {
		slot, err := oneArg(args, "slot")
		if err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		r, err := workerEnvCtx(c, ctx).Reset(root, slot, *task, *check)
		res := Result{Data: resetData(r)}
		if err != nil {
			var we *exitcode.Error
			if errors.As(err, &we) && we.Data != nil {
				addResetBlock(res.Data.(*jsonx.Object), we)
				return res, err
			}
			return Result{}, err
		}
		switch {
		case r.Retained:
			res.Text = fmt.Sprintf("retry: %s keeps its work on %s (same task %s)", slot, r.Branch, *task)
		case r.Changed:
			res.Text = fmt.Sprintf("reset: %s on %s at %s", slot, r.Branch, r.SHA)
		default:
			res.Text = fmt.Sprintf("%s holds no work", slot)
		}
		return res, nil
	}
}

func accountObject(m usagelimit.Meter) *jsonx.Object {
	o := jsonx.NewObject()
	o.Set("kind", config.KindClaude) // the meter reads Anthropic's usage, so only claude entries are listed
	o.Set("name", m.Name)
	o.Set("configDir", m.ConfigDir)
	o.Set("verdict", m.Verdict)
	o.Set("reason", m.Reason)
	for _, f := range []struct {
		key string
		v   *float64
	}{{"fiveHour", m.FiveHour}, {"sevenDay", m.SevenDay}} {
		if f.v != nil {
			o.Set(f.key, *f.v)
		}
	}
	if m.ResetsAt != nil {
		o.Set("resetsAt", stamp.ISO(*m.ResetsAt))
	}
	if m.Headroom != nil {
		o.Set("headroom", *m.Headroom)
	}
	return o
}

func runAccountList(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	root, err := c.Root()
	if err != nil {
		return Result{}, err
	}
	ctx, stop := c.workerContext()
	defer stop()
	rows := c.deps().WorkerAccounts().Meters(ctx, root)
	picked, _ := c.deps().WorkerAccounts().PickFrom(rows, nil)
	list := make([]any, 0, len(rows))
	var lines []string
	for _, m := range rows {
		o := accountObject(m)
		if m.Name == picked {
			o.Set("picked", true)
		}
		list = append(list, o)
		pct := func(v *float64) string {
			if v == nil {
				return "-"
			}
			return fmt.Sprintf("%.0f%%", *v)
		}
		note := m.Reason
		if note == "" && m.ResetsAt != nil {
			note = stamp.ISO(*m.ResetsAt)
		}
		if m.Name == picked {
			note = strings.TrimSpace(note + " <- assign picks this")
		}
		lines = append(lines, fmt.Sprintf("%-12s %-8s %-9s 5h=%-5s 7d=%-5s %s", m.Name, config.KindClaude, m.Verdict, pct(m.FiveHour), pct(m.SevenDay), note))
	}
	for _, snapshot := range c.deps().AccountQuotas().List(ctx, root) {
		quota, err := quotaObject(snapshot)
		if err != nil {
			return Result{}, err
		}
		o := jsonx.NewObject()
		o.Set("kind", snapshot.Kind)
		o.Set("name", snapshot.Name)
		o.Set("configDir", snapshot.Home)
		o.Set("quota", quota)
		list = append(list, o)
		lines = append(lines, fmt.Sprintf("%-12s %-8s %s", snapshot.Name, snapshot.Kind, accountQuotaText(quota)))
	}
	if len(list) == 0 {
		lines = []string{"no accounts configured (slots inherit the ambient CLAUDE_CONFIG_DIR)"}
	}
	d := jsonx.NewObject()
	d.Set("accounts", list)
	return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
}

func accountPick(fs *flag.FlagSet) RunFunc {
	exclude := fs.String("exclude", "", "comma-separated account names to skip")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		var skip []string
		for _, n := range strings.Split(*exclude, ",") {
			if strings.TrimSpace(n) != "" {
				skip = append(skip, n)
			}
		}
		if err := worker.SoloRefusal(root, "every solo subagent runs on the orchestrator's own account"); err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		name, found := c.deps().WorkerAccounts().Pick(ctx, root, skip)
		d := jsonx.NewObject()
		d.Set("found", found)
		if !found {
			if why := c.deps().WorkerAccounts().NoPickReason(ctx, root, skip); why != "" {
				return Result{Data: d}, Failed("%s", why)
			}
			return Result{Data: d}, Failed("every configured account is cooling down, or none is configured")
		}
		d.Set("account", name)
		return Result{Data: d, Text: name}, nil
	}
}

func accountAssign(fs *flag.FlagSet) RunFunc {
	account := fs.String("account", "", "account name (default: the best pick)")
	return func(c *Ctx, args []string) (Result, error) {
		slot, err := oneArg(args, "slot")
		if err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if err := worker.SoloRefusal(root, "every solo subagent runs on the orchestrator's own account"); err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		name, changed, err := c.deps().WorkerAccounts().Assign(ctx, root, slot, *account)
		if err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		d.Set("slot", slot)
		d.Set("account", name)
		d.Set("kind", config.KindClaude) // assign picks among the claude entries of round.accounts
		d.Set("changed", changed)
		return Result{Data: d, Text: fmt.Sprintf("assigned: %s -> %s (%s)", slot, name, config.KindClaude)}, nil
	}
}

// bodyPath resolves a --body-file value: "-" spools stdin to a temp file.
func bodyPath(c *Ctx, path string) (string, func(), error) {
	if path != "-" {
		return path, func() {}, nil
	}
	b, err := readBodyInput(c, "body-file", path, ExitUsage)
	if err != nil {
		return "", nil, err
	}
	return fsio.WriteTemp(c.deps().Getenv("TMPDIR"), "rota-body-*", b)
}

func workerDispatch(fs *flag.FlagSet) RunFunc {
	confirmNotSubmitted := fs.Bool("confirm-not-submitted", false, "after screen inspection confirms nothing was typed: clear the unknown Core delivery without sending")
	confirmDelivered := fs.Bool("confirm-delivered", false, "after screen inspection confirms the worker acted on the message: clear the submitted Core delivery without sending")
	body := fs.String("body-file", "", "brief to send; - reads stdin")
	task := fs.String("task", "", "task id: recreates the slot's session and cuts its branch")
	relay := fs.Bool("relay", false, "inject into the running session as an orchestrator relay")
	pr := fs.String("pr", "", "with --relay: log against this open PR on the round's review list, or the slot's own PR")
	round := fs.String("round", "", "orchestrator round for the signature")
	through := fs.String("review-through", "", "with --relay: RFC 3339 time the relayed review input was read; input dated before it counts as seen")
	boot := fs.Int("boot-timeout", 60, "seconds to wait for the session to boot")
	kind := fs.String("kind", "", "harness kind: "+harness.KindList()+" (default the slot's, else claude)")
	acceptCodex := fs.Bool("accept-codex-version", false, "deprecated and ignored: rota no longer checks the Codex version")
	return func(c *Ctx, args []string) (Result, error) {
		slot, err := oneArg(args, "slot")
		if err != nil {
			return Result{}, err
		}
		if *confirmNotSubmitted || *confirmDelivered {
			confirmation := "confirm-not-submitted"
			if *confirmDelivered {
				confirmation = "confirm-delivered"
			}
			sends := []string{"body-file", "task", "relay", "pr", "round", "review-through", "boot-timeout", "kind", "accept-codex-version"}
			if *confirmDelivered {
				sends = append(sends, "confirm-not-submitted")
			} else {
				sends = append(sends, "confirm-delivered")
			}
			combined := false
			fs.Visit(func(f *flag.Flag) { combined = combined || slices.Contains(sends, f.Name) })
			if combined {
				return Result{}, Usage("--%s must be used alone", confirmation)
			}
			root, err := c.Root()
			if err != nil {
				return Result{}, err
			}
			ctx, stop := c.workerContext()
			defer stop()
			if *confirmDelivered {
				if err := workerEnvCtx(c, ctx).ConfirmCoreDelivered(ctx, root, slot); err != nil {
					return Result{}, err
				}
				return Result{Data: jsonx.Obj("slot", slot, "delivery", "picked-up", "changed", true), Text: fmt.Sprintf("%s: confirmed delivered; send the next relay when ready", slot)}, nil
			}
			if err := workerEnvCtx(c, ctx).ConfirmCoreNotSubmitted(ctx, root, slot); err != nil {
				return Result{}, err
			}
			return Result{Data: jsonx.Obj("slot", slot, "delivery", "not-submitted", "changed", true), Text: fmt.Sprintf("%s: confirmed not submitted; retry the dispatch when ready", slot)}, nil
		}
		if *body == "" {
			return Result{}, Usage("--body-file is required")
		}
		prProvided := false
		fs.Visit(func(f *flag.Flag) { prProvided = prProvided || f.Name == "pr" })
		if prProvided {
			n, err := strconv.Atoi(*pr)
			if !*relay || *task != "" || err != nil || n <= 0 || strings.TrimLeft(*pr, "0123456789") != "" {
				return Result{}, Usage("--pr must be a positive PR number and needs --relay without --task")
			}
		}
		if *acceptCodex {
			c.Warn("--accept-codex-version is deprecated and does nothing: rota no longer checks the Codex version")
		}
		if *kind != "" && !harness.Valid(*kind) {
			return Result{}, Usage("--kind must be one of %s", strings.Join(harness.Kinds(), ", "))
		}
		opts := worker.DispatchOpts{Slot: slot, Task: *task, Relay: *relay, BootTimeout: *boot,
			Kind: *kind, PR: *pr}
		if *round != "" {
			n, err := strconv.Atoi(*round)
			if err != nil || n < 0 || strings.TrimLeft(*round, "0123456789") != "" {
				return Result{}, Usage("--round must be a number")
			}
			opts.Round = &n
		}
		var reviewThrough *time.Time
		if *through != "" {
			if !*relay {
				return Result{}, Usage("--review-through needs --relay")
			}
			t, err := stamp.ParseRFC3339(*through)
			if err != nil {
				return Result{}, Usage("--review-through must be an RFC 3339 time, such as 2026-10-25T08:30:00Z")
			}
			if t.After(c.deps().Now()) {
				return Result{}, Usage("--review-through is in the future: pass the time you read the comments")
			}
			reviewThrough = &t
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		path, cleanup, err := bodyPath(c, *body)
		if err != nil {
			return Result{}, err
		}
		defer cleanup()
		if reviewThrough != nil && opts.PR == "" {
			if s := worker.LoadRegistryTolerant(root).Slot(slot); s != nil && s.PR() == "" {
				if err := recordOpenBranchPR(c, root, s); err != nil {
					return Result{}, err
				}
			}
		}
		opts.BodyFile = path
		if *relay && *task == "" && opts.PR == "" {
			text, err := readBodyText(c, "body-file", path, ExitResolution)
			if err != nil {
				return Result{}, err
			}
			inferred, err := worker.InferRelayPR(worker.LoadRegistryTolerant(root), slot, text)
			if err != nil {
				return Result{}, Refused("%v", err)
			}
			opts.PR = inferred
		}
		ctx, stop := c.workerContext()
		defer stop()
		opts, cleanTask, err := assignedTaskDispatch(c, ctx, root, opts)
		if err != nil {
			var blk *roundpkg.BlockedError
			if errors.As(err, &blk) {
				return roundBlocked(blk)
			}
			return Result{}, err
		}
		defer cleanTask()
		res, err := workerEnvCtx(c, ctx).Dispatch(ctx, root, opts)
		for _, w := range res.Warnings {
			c.Warn("%s", w)
		}
		if err != nil {
			d := jsonx.NewObject()
			if res.Delivery != "" {
				d = jsonx.Obj("slot", res.Slot, "handle", res.Handle, "address", host.HandleAddress(res.Handle), "delivery", res.Delivery)
			}
			if keepBlockData(err) || res.Delivery != "" {
				return Result{Data: d}, err
			}
			return Result{}, err
		}
		if res.Relay {
			override := 0
			if opts.Round != nil {
				override = *opts.Round
			}
			n := workerEnvCtx(c, ctx).SigningRound(ctx, root, override)
			if err := postSupportRelay(c, root, slot, path, n, res.RelayPR); err != nil {
				c.Warn("the relay was sent but not posted on the issue (the main gate cannot see it): %v", err)
			}
			if reviewThrough != nil {
				if err := consumeReviewRelay(c, ctx, root, slot, res.RelayPR, *reviewThrough); err != nil {
					c.Warn("the relay was sent but its review input stays pending, so the watch may report it again: %v", err)
				}
			}
		}
		d := jsonx.NewObject()
		d.Set("slot", res.Slot)
		d.Set("handle", res.Handle)
		if address := host.HandleAddress(res.Handle); address != res.Handle {
			d.Set("address", address)
		}
		if res.Task != "" {
			d.Set("task", res.Task)
		}
		if res.Round != nil {
			d.Set("round", *res.Round)
		}
		d.Set("relay", res.Relay)
		setIf(d, "delivery", res.Delivery)
		if res.Queued {
			d.Set("queued", true)
		}
		setIf(d, "kind", res.Kind)
		d.Set("changed", true)
		verb := "dispatched"
		if res.Delivery == "submitted" {
			verb = "submitted"
		}
		if res.Queued {
			verb = "queued"
		}
		return Result{Data: d, Text: fmt.Sprintf("%s: %s (%s)", verb, res.Slot, host.HandleAddress(res.Handle))}, nil
	}
}

// recordOpenBranchPR records on the slot the open PR its branch heads, the
// repair `round status` offers for pr-unrecorded, so a review relay can carry
// its marker (#5370). No open PR for the branch is the refusal.
func recordOpenBranchPR(c *Ctx, root string, s *worker.Slot) error {
	refuse := Resolution("slot '%s' has no PR whose review input a relay could carry: --review-through needs one", s.Name())
	if s.Branch() == "" {
		return refuse
	}
	ctx, stop := c.workerContext()
	defer stop()
	fg, err := c.deps().forge(ctx, c.projectConfig(root), "", root)
	if err != nil {
		return err
	}
	prs, err := fg.OpenPRs(ctx)
	if err != nil {
		return err
	}
	pr, ok := tracker.BranchPR(prs, s.Branch())
	if !ok {
		return refuse
	}
	_, err = worker.UpdateSlot(root, s.Name(), func(s *worker.Slot) { s.SetPR(pr.URL) })
	return err
}

// consumeReviewRelay moves the slot's review cursor past the review input dated
// before through, what a hand-sent relay carried, as `round review-relay` does
// for its own (#1866). The second `through` falls in is left pending, since a
// forge dates to the second: a repeat report is safe, a lost comment is not. No
// bounce is counted: that stays review-relay's.
func consumeReviewRelay(c *Ctx, ctx context.Context, root, slot, pr string, through time.Time) error {
	reg := worker.LoadRegistryTolerant(root)
	s := reg.Slot(slot)
	if pr != "" {
		q := reg.QueuedPR(pr)
		if q == nil {
			return Refused("relay PR %s is no longer on the review list", pr)
		}
		s = worker.NewSlot(slot, q.Branch, "", q.Base, "")
		s.SetPR(q.PR)
		s.SetReviewSeen(q.ReviewSeen)
	}
	if s == nil || s.PR() == "" {
		return Resolution("slot '%s' has no PR whose review input a relay could carry", slot)
	}
	fg, err := c.deps().forge(ctx, c.projectConfig(root), "", root)
	if err != nil {
		return err
	}
	b, err := worker.PendingReviewBefore(ctx, fg, s, failVerdict(branchVerdicts(c, root, s.Branch())), c.deps().Now(), through.Truncate(time.Second))
	if err != nil || b.Empty() {
		return err
	}
	if pr != "" {
		return worker.Update(root, func(d *worker.Doc) {
			d.SetQueuedReviewSeen(pr, b.Cursor)
		})
	}
	_, err = worker.UpdateSlot(root, slot, func(s *worker.Slot) { s.SetReviewSeen(b.Cursor) })
	return err
}

// workerPromptCheck is the Codex UserPromptSubmit hook of a codex worker (#3).
// It speaks Codex's hook protocol, not rota's envelope: a pass is exit 0 with
// nothing written, a block is exit 2 with the reason on stderr. It fails
// closed: every error, a --json flag included, is exit 2.
func workerPromptCheck(fs *flag.FlagSet) RunFunc {
	keyPath := fs.String("key", "", "file holding the slot's prompt key")
	return func(c *Ctx, args []string) (Result, error) {
		asked := c.JSON
		c.JSON = false // stdout belongs to Codex: no envelope, not even for an error
		if asked {
			return Result{}, Usage("blocked: prompt-check does not take --json: stdout belongs to Codex")
		}
		if len(args) > 0 {
			return Result{}, Usage("blocked: prompt-check takes no arguments")
		}
		if *keyPath == "" {
			return Result{}, Usage("blocked: --key is required")
		}
		key, err := harness.LoadPromptKey(*keyPath)
		if err != nil {
			return Result{}, Usage("blocked: cannot read the prompt key: %v", err)
		}
		var in struct {
			Prompt *string `json:"prompt"`
		}
		input := readInput(c)
		if err := json.Unmarshal(input, &in); err != nil || in.Prompt == nil {
			return Result{}, Usage("blocked: the hook input is not JSON with a prompt field")
		}
		// Codex reports its session id and rollout path in the hook payload.
		if p, err := hook.ParsePayload(input); err == nil {
			if cd, err := c.CommonDir(p.CwdOr(".")); err == nil {
				noteSlotSession(c, cd, p, c.deps().Now())
			}
		}
		if ok, why := harness.CheckPrompt(key, *in.Prompt); !ok {
			return Result{}, Usage("%s", strings.TrimPrefix(why, "rota: "))
		}
		return Result{}, nil
	}
}

func workerPoll(fs *flag.FlagSet) RunFunc {
	settle := fs.Float64("settle", 3, "seconds between the two pane captures")
	lines := fs.Int("lines", 60, "pane lines to classify")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) > 1 {
			return Result{}, Usage("expected at most one slot, got %d arguments", len(args))
		}
		slot := ""
		if len(args) == 1 {
			slot = args[0]
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		res, err := c.deps().WorkerPoll(ctx, root, worker.PollOpts{
			Slot: slot, Settle: secs(*settle), Lines: *lines})
		if err != nil {
			return Result{}, err
		}
		rows := make([]any, 0, len(res.Slots))
		var text []string
		for _, r := range res.Slots {
			o := jsonx.NewObject()
			o.Set("name", r.Name)
			o.Set("state", strings.ToLower(r.State))
			o.Set("evidence", r.Evidence)
			line := fmt.Sprintf("%s\t%s\t%s", r.Name, strings.ToLower(r.State), slotEvidenceText(r.Evidence))
			if n := res.Notes[r.Name]; n != "" {
				o.Set("note", n)
				line += "\t(" + slotEvidenceText(n) + ")"
			}
			rows = append(rows, o)
			text = append(text, line)
		}
		d := jsonx.NewObject()
		d.Set("slots", rows)
		d.Set("changed", res.Changed)
		return Result{Data: d, Text: strings.Join(text, "\n")}, nil
	}
}

func sessionData(st worker.SessionState) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("inside", st.Inside)
	if st.Where != "" {
		d.Set("where", st.Where)
	}
	return d
}

func sessionCheck(fs *flag.FlagSet) RunFunc {
	fs.String("session", "", "tmux session name (unused by check)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if err := worker.SoloRefusal(root, "a solo round has no host session; there is nothing to check"); err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		st := workerEnvCtx(c, ctx).SessionCheck(ctx, root)
		if !st.Inside {
			return Result{Data: sessionData(st), Text: "outside"}, Failed("not inside a managed host session")
		}
		return Result{Data: sessionData(st), Text: "inside " + st.Where}, nil
	}
}

func sessionEnsure(fs *flag.FlagSet) RunFunc {
	session := fs.String("session", "", "tmux session name (default: rota)")
	body := fs.String("body-file", "", "instruction pasted into the operator window; - reads stdin")
	boot := fs.Int("boot-timeout", 60, "seconds to wait for the operator session to boot")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		opts := worker.SessionOpts{Session: *session, BootTimeout: *boot}
		if *body != "" {
			path, cleanup, err := bodyPath(c, *body)
			if err != nil {
				return Result{}, err
			}
			defer cleanup()
			opts.BodyFile = path
		}
		ctx, stop := c.workerContext()
		defer stop()
		st, err := workerEnvCtx(c, ctx).SessionEnsure(ctx, root, opts)
		if err != nil {
			d := jsonx.NewObject()
			if keepBlockData(err) {
				return Result{Data: d}, err
			}
			return Result{}, err
		}
		d := sessionData(st)
		d.Set("handedOff", st.HandedOff)
		if st.HandedOff {
			d.Set("session", st.Session)
		}
		d.Set("changed", st.HandedOff)
		if !st.HandedOff {
			return Result{Data: d, Text: "inside " + st.Where + " — no handoff needed"}, nil
		}
		return Result{Data: d, Text: fmt.Sprintf("handed off to tmux session '%s'\n\n  Attach:   tmux attach -t %s\n  Windows:  operator  — the cycle continues here\n            w1..wN    — workers (created on dispatch)\n\nThis terminal is no longer the orchestrator and can be closed.\nAnswer a worker's question in that worker's window, or in 'operator'.", st.Session, st.Session)}, nil
	}
}

func gateData(r landing.GateResult) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("slot", r.Slot)
	d.Set("verdict", r.Verdict)
	d.Set("base", r.Base)
	if len(r.IntegrationMembers) > 0 {
		d.Set("integrationMembers", jsonx.Strings(r.IntegrationMembers))
	}
	if r.Branch != "" {
		d.Set("branch", r.Branch)
	}
	if r.SHA != "" {
		d.Set("sha", r.SHA)
	}
	if r.PR != "" {
		d.Set("pr", r.PR)
	}
	d.Set("verified", jsonx.Strings(r.Verified))
	d.Set("verifySkipped", r.VerifySkipped)
	// Only a gate that reached the verify has a tier; skipped is always a list.
	if r.Tier != "" {
		d.Set("tier", r.Tier)
		d.Set("tierReason", r.TierReason)
		d.Set("skipped", jsonx.Strings(r.Skipped))
	}
	if len(r.Flaky) > 0 {
		d.Set("flaky", flakyData(r.Flaky))
	}
	d.Set("changed", r.Changed)
	if len(r.Gaps) > 1 {
		d.Set("gaps", gapsData(r.Gaps))
	}
	setLedgerData(d, r.Excluded, r.Expired)
	return d
}

// gapsData is the list of record gaps a refusal found, in check order.
func gapsData(gaps []landing.GateGap) []any {
	out := []any{}
	for _, g := range gaps {
		o := jsonx.NewObject()
		o.Set("blockedBy", g.BlockedBy)
		o.Set("message", g.Msg)
		o.Set("hint", g.Hint)
		out = append(out, o)
	}
	return out
}

// verdictRefusal turns a gate or train verdict that worker classifies as a
// refusal into its exit-4 envelope. The caller has checked the run was refused
// (GateResult.Refused); ref is the approval gate's refusal, when it was one.
func verdictRefusal(verdict string, ref *exitcode.Refusal, err error, msg, hint string, d *jsonx.Object) (Result, error) {
	m := landing.ClassifyVerdict(verdict)
	var res Result
	var rerr error
	switch {
	case m.BlockedBy == landing.BlockedByVerdict:
		res, rerr = recordedFailRefusal(err, d)
	case m.ViaError:
		res, rerr = gateRefusal(ref, err, d)
	case m.BlockedBy == landing.GateNoVerify:
		res, rerr = noVerifyRefusal(msg, hint, d)
	default:
		res, rerr = blockedRefusal(d, m.BlockedBy, msg, hint)
	}
	return res, rerr
}

// recordedFailRefusal turns a recorded-FAIL refusal from the gate or train into the
// exit-4 envelope the ship paths give: d plus blockedBy verdict and the record,
// or just blockedBy verdict when the verdict store could not be read.
func recordedFailRefusal(err error, d *jsonx.Object) (Result, error) {
	var vb *verdict.BlockedError
	if errors.As(err, &vb) {
		return verdictBlocked(vb, d, false)
	}
	// An unreadable store refuses the same way, with no record to report.
	var ee *exitcode.Error
	if errors.As(err, &ee) && ee.Exit == exitcode.ExitRefused {
		return blockedRefusal(d, landing.BlockedByVerdict, ee.Message, ee.Hint)
	}
	return Result{}, err
}

// noVerifyRefusal is the exit-4 envelope for an empty test.full: d plus
// blockedBy no-verify, nothing landed.
func noVerifyRefusal(msg, hint string, d *jsonx.Object) (Result, error) {
	return blockedRefusal(d, landing.GateNoVerify, msg, hint, "key", config.TestFullKey)
}

// gateRunOpts is what one gate run needs: the verb's flags, without the verb.
type gateRunOpts struct {
	NoWait                     bool
	Slot, Base                 string
	CheckOnly, NoVerify, Prune bool
	FinalSlice                 bool
	Confirm                    gate.Confirm
	Approval                   approvalReq
}

// gateRun is one gate run and the bookkeeping that followed it.
type gateRun = postgate.GateRun

// lazyItemBody reads item bodies for the behaviour run (#899, #915). The
// backlog opens on the first item read, once: a gate or train that never
// reaches the behaviour run (or whose item has no Try it section) pays nothing.
func lazyItemBody(c *Ctx, root string) func(issue string) (string, bool, error) {
	open := sync.OnceValues(func() (backlog.Backend, error) { return openBacklog(c, root, false, "") })
	return func(issue string) (string, bool, error) {
		be, err := open()
		if err != nil {
			return "", false, err
		}
		return be.Detail(issue)
	}
}

// prepareGate supplies the CLI approval and input adapters for a domain run.
func prepareGate(c *Ctx, ctx context.Context, root string, o gateRunOpts) (postgate.Env, postgate.Request, error) {
	policy, err := mergePolicy(c)
	if err != nil {
		return postgate.Env{}, postgate.Request{}, err
	}
	opts := postgate.GateOpts{NoWait: o.NoWait, Slot: o.Slot, Base: o.Base, CheckOnly: o.CheckOnly, NoVerify: o.NoVerify, FinalSlice: o.FinalSlice, Prune: o.Prune, Approval: mergeApproval(c, policy, o.Confirm, o.Approval, nil), VerdictRepo: repos.VerdictRepo(c.deps().Git, root, root, c.Repo), CheckReviews: true, ItemBody: lazyItemBody(c, root)}
	return landingEnv(c, ctx, root), postgate.Request{Gate: &opts}, nil
}

func runGate(c *Ctx, root string, o gateRunOpts) gateRun {
	ctx, stop := c.workerContext()
	defer stop()
	env, req, err := prepareGate(c, ctx, root, o)
	if err != nil {
		return gateRun{Err: err}
	}
	run := env.Run(ctx, root, req).Gate
	reportCleanup(c, run.Cleanup)
	reportWarnings(c, run.Warnings)
	return run
}

// refuseDuringAutopilot is the guard of a hand-started landing: a live
// autopilot watch trains reviewed PRs itself, so a manual run races it and ends
// ALREADY-MERGED with nothing landed. The tick calls prepareGate and
// prepareTrain directly, never the verbs, so it never meets this guard.
func refuseDuringAutopilot(c *Ctx, root string, override bool) (Result, error) {
	if override {
		return Result{}, nil
	}
	cd, err := c.CommonDir(root)
	if err != nil {
		return Result{}, nil // no common dir, no marker to read
	}
	m, armed := roundlease.Armed(c.deps().LeaseEnv(), cd)
	if !armed || !m.Autopilot {
		return Result{}, nil
	}
	return blockedRefusal(nil, blockedby.AutopilotArmed,
		fmt.Sprintf("an autopilot watch (pid %d) is armed and lands reviewed PRs itself; a hand-started run races it", m.PID),
		"let it land the PR, or restart as a plain watch (rota round watch without --autopilot); --ignore-autopilot overrides")
}

func workerGate(fs *flag.FlagSet) RunFunc {
	base := fs.String("base", "", "the cycle branch the slot merges into")
	check := fs.Bool("check-only", false, "judge freshness, PR identity and provenance; merge nothing")
	noVerify := fs.Bool("no-verify", false, "merge without running test.full; required when test.full is empty")
	noAssignCheck := fs.Bool("no-assign-check", false, "skip the advisory check for free slots with ready candidates")
	prune := fs.Bool("prune", false, "when an adopted slot's PR merges, also delete its worktree and branch")
	final := fs.Bool("final-slice", false, "this PR is the last slice of a partial-slice issue and may close it")
	ignoreAutopilot := fs.Bool("ignore-autopilot", false, "land by hand although an autopilot watch is armed")
	confirm := approvalFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		slot, err := oneArg(args, "slot")
		if err != nil {
			return Result{}, err
		}
		if *base == "" {
			return Result{}, Usage("--base is required")
		}
		conf, req, err := confirm()
		if err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		if !*check {
			if res, err := refuseDuringAutopilot(c, root, *ignoreAutopilot); err != nil {
				return res, err
			}
		}
		if !*check && !*noAssignCheck {
			warnReadyAssignment(c, root)
		}
		st := c.trackStatus("gate " + slot)
		ok := false
		defer func() { st.Finish(ok) }()
		run := runGate(c, root, gateRunOpts{Slot: slot, Base: *base, CheckOnly: *check, NoVerify: *noVerify, Prune: *prune, FinalSlice: *final, Confirm: conf, Approval: req})
		ok = run.Err == nil && !run.Refused && run.Result.Succeeded()
		r, err := run.Result, run.Err
		for _, n := range r.Notes { // every outcome: a refusal's cause is often a note
			fmt.Fprintln(c.Stderr, n)
		}
		if run.Refused {
			return verdictRefusal(r.Verdict, r.Refusal, err, r.Err, r.Hint, gateData(r))
		}
		if err != nil {
			res, err := gateErrResult(r, err)
			// The receipt wrapper classifies errors before the dispatcher can
			// recognize a signal, so preserve the interrupt's exit code here.
			return res, interrupted(c.deps().Signals, c.Context(), err)
		}
		for _, w := range r.Warnings {
			c.Warn("%s", w)
		}
		res := Result{Data: gateData(r)}
		if !*check {
			if run.BookErr != nil {
				fmt.Fprintln(c.Stderr, "BOUNCE-COUNT "+slot+" — "+run.BookErr.Error())
			}
		}
		if !*check && r.OnBase() && len(r.IntegrationMembers) > 0 { // landed now, or before a retry (#3096)
			parkIntegrationMembers(c, root, r.PR, run.BookErr == nil)
		}
		if r.Succeeded() {
			switch r.Verdict {
			case landing.GateAlreadyMerged:
				res.Text = r.Err
			case landing.GateFresh:
				res.Text = fmt.Sprintf("fresh: %s %s", slot, r.Branch)
			default:
				res.Text = fmt.Sprintf("pass: %s %s -> %s (%s)", slot, r.Branch, r.Base, r.SHA)
				if !*check {
					hintHarvest(c, root, append([]string{r.Issue}, r.IntegrationMembers...))
				}
			}
			return res, nil
		}
		e := Failed("%s", r.Err)
		e.Hint = r.Hint
		return res, e
	}
}

// gateErrResult is a failed gate's answer. A cancelled gate keeps what it
// already knew (changed, verdict) so an interrupt still reports it.
func gateErrResult(r landing.GateResult, err error) (Result, error) {
	if errors.Is(err, context.Canceled) {
		return Result{Data: gateData(r)}, err
	}
	return Result{}, err
}
