package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotastate"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/worker"
)

// gitRemote is the git remote the project's PR branches live on: git.remote,
// origin when unset. The one reader for the cli sites that compare with or
// resolve a remote-tracking ref (config.GitRemote owns the rule).
func gitRemote(c *Ctx, root string) (string, error) {
	remote, err := config.GitRemote(c.projectConfig(root))
	if err != nil {
		return "", Refused("%v", err)
	}
	return remote, nil
}

// gitRemoteHere is gitRemote for the project holding the cwd; outside a rota
// project nothing sets git.remote, so it is origin.
func gitRemoteHere(c *Ctx) (string, error) {
	root, err := c.Root()
	if err != nil {
		return "origin", nil
	}
	return gitRemote(c, root)
}

// gitCommands is the `rota git` group (#52).
func gitCommands() *Command {
	return &Command{Name: "git", Summary: "base branch, guards, branches and worktree paths", Subs: []*Command{
		{Name: "base", Fence: fenceAllowed, Summary: "print the resolved base branch", Repo: true, Verb: noFlags(gitBase)},
		{Name: "guard", Summary: "refuse unsafe git states", Subs: []*Command{
			{Name: "clean", Fence: fenceAllowed, Summary: "fail when the working tree is dirty", Repo: true, Verb: gitGuardClean},
			{Name: "feature-branch", Fence: fenceAllowed, Summary: "fail on the base branch or a detached HEAD", Repo: true, Verb: noFlags(gitGuardFeature)},
		}},
		{Name: "branch", Fence: fenceAllowed, Summary: "create one branch in several sub-repos, or in none", Verb: gitBranch},
		{Name: "worktree-path", Fence: fenceAllowed, Summary: "print the umbrella worktree path of a sub-repo branch", Repo: true, Verb: noFlags(gitWorktreePath)},
		{Name: "tmp-dir", Fence: fenceAllowed, Summary: "print the project temp root (.rota/tmp of the main checkout), created on first use", Repo: true, Verb: noFlags(gitTmpDir)},
	}}
}

// gitErr maps a failure to run git onto the exit table.
func gitErr(err error) error {
	if errors.Is(err, git.ErrNoGit) {
		return Unavailable("git is not installed")
	}
	return err
}

// diffErr maps an error from a git diff helper: a non-zero exit is
// Unavailable with git's stderr (as reviewGit reports it), a missing git is
// gitErr's.
func diffErr(err error) error {
	var ee *git.ExitError
	if errors.As(err, &ee) {
		msg := strings.TrimSpace(ee.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit %d", ee.ExitCode)
		}
		return Unavailable("git diff failed: %s", msg)
	}
	return gitErr(err)
}

// gitDir is where a scoped git verb runs: the --repo sub-repo, else the
// working directory, which must not be an umbrella root (exit 2).
func gitDir(c *Ctx) (string, error) {
	dir, err := c.RepoPath()
	if err != nil || dir != "" {
		return dir, err
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return "", err
	}
	if rotatree.AtUmbrellaRoot(cwd, func() bool { return len(repos.Rels(cwd)) > 0 }) {
		return "", Usage("%s from the umbrella root has no git context; pass --repo <name>", c.Path)
	}
	return cwd, nil
}

// workDir is where the code is for a verb whose state lives at root: the
// checkout, a Layout B worktree included, of the registered sub-repo the working
// directory is in, else --repo's sub-repo, else root itself. repo names the
// sub-repo and is "" for root, so in an umbrella "" means no code was named.
func workDir(c *Ctx, root string) (dir, repo string, err error) {
	if !repos.Umbrella(root) {
		return root, "", nil
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return "", "", err
	}
	// --repo naming the sub-repo we are in keeps this checkout: a worktree is on
	// another branch than the main checkout --repo stands for elsewhere.
	if r, lerr := repos.Lookup(c.deps().Git, cwd, repos.Load(root)); lerr == nil && (c.Repo == "" || c.Repo == r.Name) {
		top, ok, err := c.deps().Repo(cwd).Toplevel(c.Context())
		if err != nil {
			return "", "", gitErr(err)
		}
		if ok {
			return top, r.Name, nil
		}
	}
	if c.Repo != "" {
		dir, err = c.RepoPath()
		return dir, c.Repo, err
	}
	return root, "", nil
}

// configuredBase is git.baseBranch of the project that holds dir, or ""
// when there is none or a stray sub-repo .rota/ masks it (hv-base-branch).
func configuredBase(d *Deps, dir string) string {
	root, err := findRoot(dir, true)
	if err != nil {
		return ""
	}
	return baseBranchOf(d.Config(root))
}

// baseBranchOf is the one read of the git.baseBranch key from a config snapshot:
// the value as set, "" when unset. Callers that hold a snapshot already (the
// hooks) use it instead of reading the key again.
func baseBranchOf(cfg any) string {
	return config.StringIfSet(cfg, "git.baseBranch")
}

// noBaseMsg is the one "nothing resolved" message for every verb that needs a base.
const noBaseMsg = "could not determine base branch (tried git.baseBranch, main, master, trunk, origin/HEAD)"

func resolveBase(ctx context.Context, d *Deps, dir string) (string, bool, error) {
	configured := configuredBase(d, dir)
	base, ok, err := d.Repo(dir).Base(ctx, configured)
	if err == nil && !ok && configured != "" {
		return "", false, Resolution("git.baseBranch %q does not resolve to a branch", configured).
			WithHint("fix or unset git.baseBranch in .rota/config.json")
	}
	return base, ok, gitErr(err)
}

// resolveBaseFor is resolveBase for a verb that runs in c: a worker slot
// (ROTA_SLOT) the round routed to a milestone branch has that branch as its
// base, so the PR it opens, the diff it reviews and `git base` agree with the
// brief. Every other caller gets resolveBase.
func resolveBaseFor(c *Ctx, dir string) (string, bool, error) {
	b, err := slotMilestoneBase(c)
	if err != nil {
		return "", false, err
	}
	if b != "" {
		return b, true, nil
	}
	return resolveBase(c.Context(), c.deps(), dir)
}

// slotMilestoneBase is the milestone branch the calling worker slot is routed
// to, "" when there is none (not a slot, no project root, or on the round
// base). An unreadable registry is an error: answering "" would silently put a
// routed slot on the project base.
func slotMilestoneBase(c *Ctx) (string, error) {
	slot := c.WorkerSlot()
	if slot == "" {
		return "", nil
	}
	root, err := c.Root()
	if err != nil {
		return "", nil
	}
	_, base, err := resolveSlotBase(c, root, "", slot)
	return base, err
}

// resolveSlotBase finds the slot's registry and routed milestone base. Hooks
// supply their resolved project and common dir so payload cwd stays authoritative;
// other callers can leave commonDir empty. Registry errors remain strict here:
// probes may ignore them, while return and registry commands propagate them.
func resolveSlotBase(c *Ctx, root, commonDir, slot string) (string, string, error) {
	poolRoot, s, err := findSlot(c, root, commonDir, slot)
	if s != nil && s.HomeBase() != "" {
		return poolRoot, s.Base(), err
	}
	return poolRoot, "", err
}

// findSlot loads the registry holding slot, looking in the project root and
// then in the main checkout when root is a worker worktree. It returns the
// registry's root and the slot, nil when none holds it.
func findSlot(c *Ctx, root, commonDir, slot string) (string, *worker.Slot, error) {
	if root == "" {
		return root, nil, nil
	}
	poolRoot := root
	for {
		reg, err := worker.LoadRegistry(poolRoot)
		if err != nil {
			return root, nil, err
		}
		if s := reg.Slot(slot); s != nil {
			return poolRoot, s, nil
		}
		if poolRoot != root {
			return root, nil, nil
		}
		if commonDir == "" {
			commonDir, _ = c.CommonDir(root)
		}
		main, ok := rotastate.MainCheckout(commonDir)
		if !ok || main == root {
			return root, nil, nil
		}
		poolRoot = main
	}
}

func gitBase(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	dir, err := gitDir(c)
	if err != nil {
		return Result{}, err
	}
	base, ok, err := resolveBaseFor(c, dir)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		return Result{}, Resolution(noBaseMsg)
	}
	return Result{Data: jsonx.Obj("base", base), Text: base}, nil
}

// uncommitted reads the root of r's work tree and its uncommitted paths relative
// to that root, each untracked file by name. It leaves out the repository's own
// untracked linked worktrees: a project whose .gitignore predates the worktree
// line shows each open cycle's worktree, and that is not a user change.
func uncommitted(ctx context.Context, r git.Repo, statusArgs ...string) (top string, paths []string, err error) {
	top, ok, err := r.Toplevel(ctx)
	if err != nil {
		return "", nil, gitErr(err)
	}
	if !ok {
		return "", nil, Unavailable("git could not name the work tree root of %s", r.Dir)
	}
	res, err := r.Run(ctx, append([]string{"status", "--porcelain", "-z", "-uall"}, statusArgs...)...)
	if err != nil {
		return "", nil, gitErr(err)
	}
	if res.ExitCode != 0 {
		return "", nil, Unavailable("git status failed: %s", strings.TrimSpace(res.Stderr))
	}
	paths = git.StatusPaths(res.Stdout)
	if len(paths) == 0 {
		return top, nil, nil
	}
	wts, err := r.Run(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return "", nil, gitErr(err)
	}
	if wts.ExitCode != 0 {
		return "", nil, Unavailable("git worktree list failed: %s", strings.TrimSpace(wts.Stderr))
	}
	linked := map[string]bool{}
	for _, w := range git.ParseWorktrees(wts.Stdout) {
		linked[filepath.Clean(w.Path)] = true
	}
	// Only an untracked directory ends in "/": a worktree in the index is a change.
	return top, slices.DeleteFunc(paths, func(p string) bool {
		return strings.HasSuffix(p, "/") && linked[filepath.Join(top, p)]
	}), nil
}

// guardDirty is Repo.Dirty by the rule of uncommitted. Dirty answers first, so
// a user's status.showUntrackedFiles still counts.
func guardDirty(ctx context.Context, r git.Repo) (dirty, ok bool, err error) {
	if dirty, ok, err = r.Dirty(ctx); !dirty {
		return false, ok, err
	}
	_, paths, err := uncommitted(ctx, r)
	return len(paths) > 0, err == nil, err
}

func gitGuardClean(fs *flag.FlagSet) RunFunc {
	context_ := fs.String("context", "this command", "what the check guards, for the message")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) > 0 {
			return Result{}, Usage("unexpected argument %q; the context goes in --context", args[0])
		}
		ctx := c.Context()
		what := *context_
		dir, err := c.RepoPath()
		if err != nil {
			return Result{}, err
		}
		if dir == "" {
			if dir, err = c.deps().Getwd(); err != nil {
				return Result{}, err
			}
		}
		r := c.deps().Repo(dir)
		isRepo, err := r.IsRepo(ctx)
		if err != nil {
			return Result{}, gitErr(err)
		}
		if isRepo {
			dirty, _, err := guardDirty(ctx, r)
			if err != nil {
				return Result{}, gitErr(err)
			}
			if !dirty {
				return Result{Data: jsonx.Obj("clean", true, "greenfield", false, "dirtyRepos", []string{}), Text: "clean"}, nil
			}
			head, err := r.HasHead(ctx)
			if err != nil {
				return Result{}, gitErr(err)
			}
			res := Result{Data: jsonx.Obj("clean", false, "greenfield", !head, "dirtyRepos", []string{})}
			if !head {
				return res, Failed("uncommitted changes on a fresh repo (no commits yet); make a baseline commit before running %s", what).
					WithHint(`git add -A && git commit -m "chore: import initial files"`)
			}
			return res, Failed("uncommitted changes; stash (`git stash`) or commit before running %s", what)
		}
		// Not a repo: an umbrella root walks its sub-repos.
		if !rotatree.AtUmbrellaRoot(dir, func() bool { return len(repos.Rels(dir)) > 0 }) {
			return Result{}, Resolution("not a git repository; %s requires git", what)
		}
		var dirty []string
		_, list, err := c.RepoList()
		if err != nil {
			return Result{}, err
		}
		for _, repo := range list {
			d, ok, err := guardDirty(ctx, c.deps().Repo(repo.Path))
			switch {
			case err != nil && errors.Is(err, git.ErrNoGit):
				return Result{}, gitErr(err)
			case err != nil || !ok:
				dirty = append(dirty, repo.Name+" (not a git repo at "+repo.Rel+")")
			case d:
				dirty = append(dirty, repo.Name)
			}
		}
		if len(dirty) == 0 {
			return Result{Data: jsonx.Obj("clean", true, "greenfield", false, "dirtyRepos", []string{}), Text: "clean"}, nil
		}
		return Result{Data: jsonx.Obj("clean", false, "greenfield", false, "dirtyRepos", dirty)},
			Failed("uncommitted changes in sub-repo(s) %s; stash or commit before running %s", strings.Join(dirty, ", "), what)
	}
}

func gitGuardFeature(c *Ctx, args []string) (Result, error) {
	if len(args) > 1 {
		return Result{}, Usage("unexpected argument %q", args[1])
	}
	dir, err := gitDir(c)
	if err != nil {
		return Result{}, err
	}
	ctx := c.Context()
	branch := ""
	if len(args) == 1 {
		branch = args[0]
	}
	if branch == "" {
		if branch, err = c.deps().Repo(dir).CurrentBranch(ctx); err != nil {
			return Result{}, gitErr(err)
		}
	}
	if branch == "" || branch == "HEAD" {
		return Result{Data: jsonx.Obj("feature", false, "reason", "detached")},
			Failed("could not determine the current branch (detached HEAD?)")
	}
	projectBase, _, err := resolveBase(ctx, c.deps(), dir)
	if err != nil {
		return Result{}, err
	}
	base, ok, err := resolveBaseFor(c, dir)
	if err != nil {
		return Result{}, err
	}
	if !ok {
		// No base resolves: the conventional names still count as one.
		switch branch {
		case "main", "master", "trunk":
			return Result{Data: jsonx.Obj("feature", false, "branch", branch, "reason", "base")},
				Failed("refusing to operate on '%s' (no base configured but the branch name matches a conventional base); check out a feature branch first", branch)
		}
		return Result{Data: jsonx.Obj("feature", true, "branch", branch), Text: branch}, nil
	}
	if branch == base || branch == projectBase {
		return Result{Data: jsonx.Obj("feature", false, "branch", branch, "base", base, "reason", "base")},
			Failed("refusing to operate on '%s' (project base branch); check out a feature branch first", branch)
	}
	return Result{Data: jsonx.Obj("feature", true, "branch", branch, "base", base), Text: branch}, nil
}

func gitBranch(fs *flag.FlagSet) RunFunc {
	reposFlag := fs.String("repos", "", "comma-separated sub-repo names (no spaces)")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 || args[0] == "" {
			return Result{}, Usage("usage: rota git branch <name> --repos <a,b,...>")
		}
		branch := args[0]
		if *reposFlag == "" {
			return Result{}, Usage("--repos is required")
		}
		names := strings.Split(*reposFlag, ",")
		for _, n := range names {
			if n == "" || strings.TrimSpace(n) != n {
				return Result{}, Usage("--repos %q: names are comma-separated with no spaces or empty entries", *reposFlag)
			}
		}
		_, repos, err := c.Repos()
		if err != nil {
			return Result{}, err
		}
		var missing []string
		for _, n := range names {
			if _, ok := repos[n]; !ok {
				missing = append(missing, n)
			}
		}
		if len(missing) > 0 {
			return Result{}, Resolution("unregistered sub-repo(s): %s", strings.Join(missing, ", "))
		}
		ctx := c.Context()
		var taken []string
		for _, n := range names {
			exists, err := c.deps().Repo(repos[n]).BranchExists(ctx, branch)
			if err != nil {
				return Result{}, gitErr(err)
			}
			if exists {
				taken = append(taken, n)
			}
		}
		if len(taken) > 0 {
			return Result{Data: jsonx.Obj("branch", branch, "repos", names, "changed", false)},
				Refused("branch '%s' already exists in: %s", branch, strings.Join(taken, ", "))
		}
		var created []string
		// partial names the repos that already got the branch: exit 5
		// carries no data, so a part-done run says so in its message.
		partial := func() string {
			if len(created) == 0 {
				return "; created nowhere"
			}
			return "; already created in: " + strings.Join(created, ", ")
		}
		for _, n := range names {
			msg, ok, err := c.deps().Repo(repos[n]).CreateBranch(ctx, branch)
			if err != nil {
				if errors.Is(err, git.ErrNoGit) {
					return Result{}, Unavailable("git is not installed%s", partial())
				}
				return Result{}, fmt.Errorf("creating '%s' in %s: %w%s", branch, n, err, partial())
			}
			if !ok {
				return Result{}, Unavailable("failed to create '%s' in %s: %s%s", branch, n, msg, partial())
			}
			created = append(created, n)
		}
		return Result{Data: jsonx.Obj("branch", branch, "repos", names, "changed", true),
			Text: "created " + branch + " in " + strings.Join(names, ", ")}, nil
	}
}

func gitWorktreePath(c *Ctx, args []string) (Result, error) {
	if len(args) != 1 || args[0] == "" {
		return Result{}, Usage("usage: rota git worktree-path --repo <name> <branch>")
	}
	if c.Repo == "" {
		return Result{}, Usage("--repo is required")
	}
	if _, err := c.RepoPath(); err != nil {
		return Result{}, err
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return Result{}, err
	}
	root, err := findRoot(cwd, true)
	if err != nil {
		return Result{}, Resolution("cannot resolve the umbrella: %v", err)
	}
	p := git.WorktreePath(root, c.Repo, args[0])
	return Result{Data: jsonx.Obj("path", p), Text: p}, nil
}

// gitTmpDir prints the project temp root for the working directory (or
// --repo): <main checkout>/.rota/tmp, the same from every worktree, created on
// first use. Outside a rota project it is the system temp dir and project is
// false, so a skill's `mktemp "$(rota git tmp-dir)/..."` works anywhere.
func gitTmpDir(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	dir, err := gitDir(c)
	if err != nil {
		return Result{}, err
	}
	root, project, err := c.tempRootFor(dir)
	if err != nil {
		return Result{}, Unavailable("resolve the temp root: %v", err)
	}
	return Result{Data: jsonx.Obj("path", root, "project", project), Text: root}, nil
}
