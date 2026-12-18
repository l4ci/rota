package cli

import (
	"flag"
	"fmt"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

func roundVerifyBase(fs *flag.FlagSet) RunFunc {
	baseFlag := fs.String("base", "", "base branch (default git.baseBranch, else the conventional base)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		cfg := c.deps().Config(root)
		base := *baseFlag
		if base == "" {
			base = config.String(cfg, "git.baseBranch")
		}
		if base == "" {
			resolved, found, err := c.deps().Repo(root).Base(ctx, "")
			if err != nil {
				return Result{}, err
			}
			base = resolved
			if !found {
				base = "main"
			}
		}
		every, err := config.Int(cfg, "test.baseEvery", 0, config.MaxInt)
		if err != nil {
			return Result{}, err
		}
		r, err := workerEnvCtx(c, ctx).VerifyBase(ctx, root, worker.BaseCheckOpts{Base: base})
		d := jsonx.Obj("verdict", r.Verdict, "base", base, "commit", r.Commit, "count", r.Count, "due", every > 0 && r.Count >= every, "changed", r.Changed)
		if r.Culprit != "" {
			d.Set("culprit", r.Culprit)
			d.Set("culpritCommit", r.CulpritCommit)
		}
		if r.Excluded {
			d.Set("excluded", true)
		}
		if err != nil {
			return Result{Data: d}, err
		}
		text := r.Line()
		switch r.Verdict {
		case "reused":
			text = fmt.Sprintf("BASE-VERIFIED %s — already verified at %s by %s", base, strutil.ShortSHA(r.Commit), r.By)
		case "skipped":
			text = "BASE-CHECK skipped — test.fullWhere ci"

		}
		res := Result{Data: d, Text: text}
		if r.Verdict == "red" {
			return res, &Error{Exit: ExitFailed, Message: "base verification failed"}
		}
		return res, nil
	}
}
