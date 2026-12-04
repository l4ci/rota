package cli

import (
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/worker"
)

// workerVerified checks local evidence only: neither a forge read nor a test run.
func workerVerified(fs *flag.FlagSet) RunFunc {
	baseFlag := fs.String("base", "", "base branch (default git.baseBranch, else the conventional base)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx := c.Context()
		deps := c.deps()
		cfg := deps.Config(root)
		configured, _ := config.Lookup(cfg, "git.baseBranch")
		baseCfg, _ := configured.(string)
		if *baseFlag != "" {
			baseCfg = *baseFlag
		}
		base, found, err := deps.Repo(root).Base(ctx, baseCfg)
		if err != nil {
			return Result{}, err
		}
		if !found && baseCfg == "" {
			base = "main"
		} // wind-down's conventional fallback
		d := jsonx.Obj("verified", false, "base", base)
		miss := func(reason string) (Result, error) {
			d.Set("reason", reason)
			e := Resolution("base verification unavailable: %s", reason)
			e.KeepData = true
			return Result{Data: d, Text: reason}, e
		}
		if !found && baseCfg != "" {
			return miss("base-unresolved")
		}
		branch, err := deps.Repo(root).CurrentBranch(ctx)
		if err != nil {
			return Result{}, err
		}
		if branch != base {
			return miss("base-not-checked-out")
		}
		status, err := deps.Git(ctx, root, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return Result{}, err
		}
		if status.ExitCode != 0 {
			return Result{}, Unavailable("git status: %s", strings.TrimSpace(status.Stderr))
		}
		if strings.TrimSpace(status.Stdout) != "" {
			return miss("dirty-base")
		}
		gateCfg := workerEnvCtx(c, ctx).GateConfig(root)
		if err := gateCfg.TestsErr(); err != nil {
			return Result{}, err
		}
		rec, ok, reason, err := worker.MatchVerifiedBase(ctx, deps.Git, root, base, gateCfg.Full)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return miss(reason)
		}
		d.Set("verified", true)
		d.Set("commit", rec.Commit)
		d.Set("tree", rec.Tree)
		d.Set("by", rec.By)
		d.Set("target", rec.Target)
		d.Set("at", rec.At)
		d.Set("commands", rec.Commands)
		return Result{Data: d, Text: fmt.Sprintf("verified\t%s\ncommit\t%s\ntree\t%s\nby\t%s\ntarget\t%s\nat\t%s\ncommands\n%s", base, rec.Commit, rec.Tree, rec.By, rec.Target, rec.At, strings.Join(rec.Commands, "\n"))}, nil
	}
}
