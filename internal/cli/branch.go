package cli

import (
	"path/filepath"
)

// branchTarget is what a branch-reading verb (review scope, review brief,
// ship body) works on.
type branchTarget struct {
	Dir    string // the checkout git runs in: the --repo sub-repo, else the cwd
	Branch string // the named branch, else the current one
	Base   string // the resolved base branch
	// CorpusRoot holds the .rota/ whose BACKLOG.md and ARCHIVE.md item IDs are
	// looked up in: the umbrella resolved from the cwd before any --repo
	// (hv-resolve-umbrella), else the physical cwd, as the old helpers did.
	CorpusRoot string
}

// remoteOnlyArg rewrites a bare branch argument that exists only on the configured remote
// (an integration branch is never checked out locally) to <remote>/<branch>,
// while splitRemote preserves the bare name for identity and verdict keys.
func remoteOnlyArg(c *Ctx, args []string) ([]string, error) {
	if len(args) != 1 || args[0] == "" {
		return args, nil
	}
	dir, err := gitDir(c)
	if err != nil || dir == "" {
		return args, nil
	}
	remote, err := gitRemoteHere(c)
	if err != nil {
		return nil, err
	}
	r := c.deps().Repo(dir)
	if local, err := r.Verify(c.Context(), args[0]+"^{commit}"); err != nil || local {
		return args, nil
	}
	if found, err := r.Verify(c.Context(), "refs/remotes/"+remote+"/"+args[0]); err == nil && found {
		return []string{remote + "/" + args[0]}, nil
	}
	return args, nil
}

// resolveBranch resolves a branch-reading verb's optional <branch> argument:
// exit 2 at an umbrella root without --repo, 3 when HEAD is detached and no
// branch is named, when no base branch resolves, or when the branch does
// not exist. Comparing the branch with the base is left to the verb, whose
// message differs.
func resolveBranch(c *Ctx, args []string) (branchTarget, error) {
	return resolveBranchBase(c, args, "")
}

// resolveBranchBase preserves an explicit base even when no default resolves.
func resolveBranchBase(c *Ctx, args []string, explicitBase string) (branchTarget, error) {
	if len(args) > 1 {
		return branchTarget{}, Usage("unexpected argument %q", args[1])
	}
	args, err := remoteOnlyArg(c, args)
	if err != nil {
		return branchTarget{}, err
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return branchTarget{}, err
	}
	t := branchTarget{CorpusRoot: cwd}
	if real, err := filepath.EvalSymlinks(cwd); err == nil {
		t.CorpusRoot = real
	}
	if root, err := findRoot(cwd, true); err == nil {
		t.CorpusRoot = root
	}
	if t.Dir, err = gitDir(c); err != nil {
		return branchTarget{}, err
	}
	if t.Dir == "" {
		t.Dir = cwd
	}
	ctx := c.Context()
	r := c.deps().Repo(t.Dir)
	if len(args) == 1 && args[0] != "" {
		t.Branch = args[0]
	} else {
		if t.Branch, err = r.CurrentBranch(ctx); err != nil {
			return branchTarget{}, gitErr(err)
		}
		if t.Branch == "" {
			return branchTarget{}, Resolution("no branch given and HEAD is not on a branch")
		}
	}
	base, ok := explicitBase, explicitBase != ""
	if !ok {
		base, ok, err = resolveBaseFor(c, t.Dir)
	}
	if err != nil {
		return branchTarget{}, err
	}
	if !ok {
		return branchTarget{}, Resolution(noBaseMsg)
	}
	t.Base = base
	found, err := r.Verify(ctx, t.Branch+"^{commit}")
	if err != nil {
		return branchTarget{}, gitErr(err)
	}
	if !found {
		return branchTarget{}, Resolution("branch '%s' not found", t.Branch)
	}
	return t, nil
}
