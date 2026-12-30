package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/worker"
)

func testCommands() *Command {
	return &Command{Name: "test", Summary: "run a config test tier", Subs: []*Command{
		{Name: "run", Fence: fenceAllowed, Summary: "run test.fast, test.full or test.e2e in order, stopping at the first failure", Verb: testRun},
		{Name: "lock", Fence: fenceRefused, Summary: "run a command holding a slot of the machine-wide test lock", Verb: testLock},
		{Name: "flakes", Fence: fenceAllowed, Summary: "rank observed flaky command/test pairs by repeat count", Verb: noFlags(testFlakes)},
		{Name: "ledger", Summary: "the exclusion ledger of known-red tests", Subs: []*Command{
			{Name: "check", Fence: fenceAllowed, Summary: "report expired and malformed entries in .rota/test-ledger.json", Verb: noFlags(testLedgerCheck)},
		}},
	}}
}

// testRun is `rota test run <tier> [--base <ref>]`.
func testRun(fs *flag.FlagSet) RunFunc {
	base := fs.String("base", "", "ref {files} is diffed against (default: the base branch)")
	return func(c *Ctx, args []string) (Result, error) {
		tier, err := oneArg(args, "tier")
		if err != nil {
			return Result{}, err
		}
		switch tier {
		case "fast", "full", "e2e":
		default:
			return Result{}, Usage("unknown tier %q: want fast, full or e2e", tier)
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		gc := c.deps().workerEnv().GateConfig(root)
		if tier == "full" {
			gc.WarnLegacy(c.Stderr)
		}
		cmds := append([]string(nil), gc.Tier(tier)...) // full is the gate's lookup, legacy key included
		if len(cmds) == 0 {
			return Result{}, Resolution("test.%s is empty", tier).WithHint(fmt.Sprintf("set it with: rota config set test.%s '[\"<command>\"]'", tier))
		}
		ctx, stop := c.workerContext()
		defer stop()
		if cmds, err = expandFiles(c, root, *base, proof.ShellLines(cmds)...); err != nil {
			return Result{}, err
		}
		env := workerEnvCtx(c, ctx)
		isolate, err := gc.IsolateEnabled()
		if err != nil {
			return Result{}, Resolution("%v", err)
		}
		environ := os.Environ()
		if isolate {
			// A command may not reach the live round, ssh-agent or the
			// developer's home (#388); the temp root goes with the run.
			tmp, err := os.MkdirTemp("", "rota-test-isolate-")
			if err != nil {
				return Result{}, err
			}
			defer os.RemoveAll(tmp)
			if environ, err = worker.IsolatedEnviron(environ, tmp); err != nil {
				return Result{}, err
			}
		}
		if environ, err = systemTmpEnviron(ctx, c, root, environ); err != nil {
			return Result{}, err
		}
		// The commands run inside the held test lock: mark it so a nested
		// `rota test lock` or `bash test/gate.sh` does not queue behind us (#1844).
		env.Shell = worker.IsolatedShell(append(environ, testLockHeldEnv+"=1"))
		var ran, passed, failed []string
		var lines []string
		logPath := ""
		err = withTestLock(c, ctx, root, gc, "test run", func() error {
			for _, cmd := range cmds {
				// One command per call: RunVerify runs every command it is given,
				// and a tier stops at the first failure.
				res, err := env.RunVerify(ctx, []string{cmd}, root)
				if err != nil {
					return err
				}
				ran = append(ran, cmd)
				if res.OK() {
					passed = append(passed, cmd)
					lines = append(lines, "pass: "+cmd)
					continue
				}
				failed = append(failed, cmd)
				logPath = res.LogPath
				lines = append(lines, "FAIL: "+cmd, "log: "+res.LogPath)
				break
			}
			return nil
		})
		if err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		d.Set("tier", tier)
		d.Set("commands", jsonx.Strings(ran))
		d.Set("verified", jsonx.Strings(passed))
		d.Set("failed", jsonx.Strings(failed))
		if logPath != "" {
			d.Set("logPath", logPath)
		}
		res := Result{Data: d, Text: strings.Join(lines, "\n")}
		if len(failed) > 0 {
			return res, Failed("test.%s failed: %s", tier, failed[0])
		}
		return res, nil
	}
}

// remoteBase prefers <name>/<base> over a local base it is strictly ahead of,
// so a lagging local branch does not pull upstream commits into {files} or the
// review span of a branch with no PR, and work start does not cut a branch without them. It returns base when there is no such remote ref or local is not behind it.
// It stays apart from git.RemoteBase on purpose: that one takes origin/<base>
// whenever it exists, which suits "how far ahead is this branch" counts but
// would widen both with commits the local base already holds.
func remoteBase(ctx context.Context, repo git.Repo, name, base string) string {
	remote := name + "/" + base
	if found, err := repo.Verify(ctx, "refs/remotes/"+remote); err != nil || !found {
		return base
	}
	// Exit 0 when base is an ancestor of remote; equal tips are not "ahead".
	if ahead, err := repo.IsAncestor(ctx, base, remote); err != nil || !ahead {
		return base
	}
	same, err := repo.Run(ctx, "rev-parse", base, remote)
	if err != nil || same.ExitCode != 0 {
		return base
	}
	if shas := strings.Fields(same.Stdout); len(shas) == 2 && shas[0] == shas[1] {
		return base
	}
	return remote
}

// changedFiles lists the files that differ between the merge-base of base and
// HEAD and the working tree (committed and uncommitted changes, plus untracked
// files git does not ignore), minus deleted ones. Paths start at root, where the
// command runs; a file outside it is left out. With no base, a worker slot
// routed to a milestone branch diffs against that branch (resolveBaseFor).
func changedFiles(c *Ctx, root, base string) ([]string, error) {
	ctx := c.Context()
	repo := c.deps().Repo(root)
	if base == "" {
		b, ok, err := resolveBaseFor(c, root)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, Resolution("could not determine base branch for {files}").WithHint("pass --base <ref>")
		}
		// root may be an umbrella's sub-repo, which holds no config of its own.
		name, err := gitRemote(c, rootOrDir(root))
		if err != nil {
			return nil, err
		}
		base = remoteBase(ctx, repo, name, b)
	}
	mb, err := repo.Run(ctx, "merge-base", base, "HEAD")
	if err != nil {
		return nil, gitErr(err)
	}
	if mb.ExitCode != 0 {
		return nil, Resolution("no merge base between %s and HEAD", base)
	}
	out, err := repo.Run(ctx, "diff", "--name-only", "--relative", "-z", "--diff-filter=d", strings.TrimSpace(mb.Stdout))
	if err != nil {
		return nil, gitErr(err)
	}
	if out.ExitCode != 0 {
		return nil, Failed("git diff failed: %s", strings.TrimSpace(out.Stderr))
	}
	untracked, err := repo.Run(ctx, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, gitErr(err)
	}
	if untracked.ExitCode != 0 {
		return nil, Failed("git ls-files failed: %s", strings.TrimSpace(untracked.Stderr))
	}
	var files []string
	seen := map[string]bool{}
	for _, f := range strings.Split(out.Stdout+"\x00"+untracked.Stdout, "\x00") {
		if f != "" && !seen[f] {
			seen[f] = true
			files = append(files, f)
		}
	}
	return files, nil
}

// systemTmpEnviron drops a worker slot's TMPDIR from environ (#3317): see
// worker.SystemTmpEnviron. Outside a rota project environ is unchanged.
func systemTmpEnviron(ctx context.Context, c *Ctx, root string, environ []string) ([]string, error) {
	tr, ok, err := rotatree.TempRootVia(ctx, c.deps().workerEnvFor(ctx).Git, root)
	if err != nil || !ok {
		return environ, err
	}
	return worker.SystemTmpEnviron(environ, tr), nil
}
