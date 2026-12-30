package cli

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/git"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/strutil"
)

// milestoneBranch is the long-lived branch a milestone's work merges into.
func milestoneBranch(id string) string { return ms.Branch(id) }

// milestoneArchiveBranch is where a kept milestone branch goes on archive.
func milestoneArchiveBranch(id string) string { return "archive/milestone/" + id }

// milestoneBranchSteps are the branch operations of one status change: before
// runs ahead of the status write and a failure there leaves the status as it
// was; after runs once the status is written. Either may be nil.
type milestoneBranchSteps struct {
	before, after func() error
}

// planMilestoneBranch plans the branch work of moving id to the status to,
// refusing what must not start (an unanswered keep/delete, a base that does
// not resolve) before anything changes. force lets shipped drop commits that
// the base lacks. A project with no git.remote remote
// (origin when unset), or
// no git repository, has no branch to manage: the plan is empty.
func planMilestoneBranch(c *Ctx, st ms.Store, id, to, choice string, force bool) (milestoneBranchSteps, error) {
	dir, err := gitDir(c)
	if err != nil || dir == "" {
		return milestoneBranchSteps{}, nil
	}
	ctx := c.Context()
	r := c.deps().Repo(dir)
	if in, err := r.IsRepo(ctx); err != nil || !in {
		return milestoneBranchSteps{}, noGitIsNoBranch(err)
	}
	root, err := c.Root()
	if err != nil {
		return milestoneBranchSteps{}, err
	}
	remote, err := config.GitRemote(c.projectConfig(root))
	if err != nil {
		return milestoneBranchSteps{}, Refused("%v", err)
	}
	if ok, err := r.Ok(ctx, "remote", "get-url", remote); err != nil || !ok {
		return milestoneBranchSteps{}, noGitIsNoBranch(err)
	}
	branch := milestoneBranch(id)
	exists := func() (bool, error) {
		res, err := r.Run(ctx, "ls-remote", "--exit-code", "--heads", remote, "refs/heads/"+branch)
		switch {
		case err != nil:
			return false, gitErr(err)
		case res.ExitCode == 0:
			return true, nil
		case res.ExitCode == 2:
			return false, nil
		}
		return false, Unavailable("cannot read %s for %s: %s", remote, branch, strings.TrimSpace(res.Stderr))
	}
	push := func(src, dst string) error {
		res, err := r.Run(ctx, "push", remote, src+":refs/heads/"+dst)
		if err != nil {
			return gitErr(err)
		}
		if res.ExitCode != 0 {
			return Refused("could not push %s to %s: %s", dst, remote, strings.TrimSpace(res.Stderr))
		}
		return nil
	}
	remoteBase := func() (string, error) {
		base, ok, err := resolveBase(ctx, c.deps(), dir)
		if err != nil {
			return "", err
		}
		if !ok {
			return "", Resolution(noBaseMsg)
		}
		return git.RemoteBase(ctx, c.deps().Git, dir, remote, base), nil
	}
	remove := func() error {
		if has, err := exists(); err != nil || !has {
			return err
		}
		res, err := r.Run(ctx, "push", remote, "--delete", branch)
		if err != nil {
			return gitErr(err)
		}
		if res.ExitCode != 0 {
			return Refused("could not delete %s on %s: %s", branch, remote, strings.TrimSpace(res.Stderr))
		}
		return nil
	}
	// fetch updates every remote-tracking ref, and leaves refs, when given, in
	// FETCH_HEAD.
	fetch := func(refs ...string) error {
		res, err := r.Run(ctx, append([]string{"fetch", "-q", remote}, refs...)...)
		if err != nil {
			return gitErr(err)
		}
		if res.ExitCode != 0 {
			return Unavailable("could not fetch %s from %s: %s", branch, remote, strings.TrimSpace(res.Stderr))
		}
		return nil
	}
	fetchBranch := func() error { return fetch("refs/heads/" + branch) }
	// unmerged lists the commits, "<sha> <subject>", that deleting the branch
	// would drop: those the base lacks. The base is fetched first, because the
	// branch is usually merged on the forge.
	unmerged := func() (commits []string, base string, err error) {
		if has, err := exists(); err != nil || !has {
			return nil, "", err
		}
		if err := fetch(); err != nil {
			return nil, "", err
		}
		if base, err = remoteBase(); err != nil {
			return nil, "", err
		}
		if err := fetchBranch(); err != nil {
			return nil, "", err
		}
		res, err := r.Run(ctx, "rev-list", "--oneline", base+"..FETCH_HEAD")
		if err != nil {
			return nil, "", gitErr(err)
		}
		if res.ExitCode != 0 {
			return nil, "", Unavailable("could not compare %s with %s: %s", branch, base, strings.TrimSpace(res.Stderr))
		}
		if out := strings.TrimSpace(res.Stdout); out != "" {
			commits = strings.Split(out, "\n")
		}
		return commits, base, nil
	}

	switch to {
	case "active":
		base, err := remoteBase()
		if err != nil {
			return milestoneBranchSteps{}, err
		}
		return milestoneBranchSteps{before: func() error {
			if has, err := exists(); err != nil || has {
				return err
			}
			return push(base, branch)
		}}, nil
	case "shipped":
		return milestoneBranchSteps{before: func() error {
			commits, base, err := unmerged()
			if err != nil && force {
				c.Warn("cannot tell which commits deleting %s drops: %v", branch, err)
				return nil
			}
			if err != nil || len(commits) == 0 {
				return err
			}
			// Newest first, so the tip that recovers a deleted branch is shown.
			const most = 10
			var shown []string
			for _, line := range commits[:min(most, len(commits))] {
				shown = append(shown, strutil.Sanitize(line, false))
			}
			if more := len(commits) - most; more > 0 {
				shown = append(shown, fmt.Sprintf("and %d more", more))
			}
			what := fmt.Sprintf("%d commit(s) that are not on %s: %s", len(commits), base, strings.Join(shown, "; "))
			if force {
				c.Warn("deleting %s drops %s", branch, what)
				return nil
			}
			return Refused("%s holds %s", branch, what).
				WithHint("merge the branch with /rota-release, or pass --force to ship anyway and drop the commits")
		}, after: remove}, nil
	case "archived":
		has, err := exists()
		if err != nil {
			return milestoneBranchSteps{}, err
		}
		if !has {
			return milestoneBranchSteps{}, nil
		}
		switch choice {
		case "delete":
			return milestoneBranchSteps{after: remove}, nil
		case "keep":
			return milestoneBranchSteps{after: func() error {
				if err := fetchBranch(); err != nil {
					return err
				}
				if err := push("FETCH_HEAD", milestoneArchiveBranch(id)); err != nil {
					return err
				}
				return remove()
			}}, nil
		}
		return milestoneBranchSteps{}, Usage("%s has a branch on %s: pass --branch keep (renames it %s) or --branch delete", id, remote, milestoneArchiveBranch(id))
	case "planned":
		cur, err := storedMilestoneStatus(st, id)
		if err != nil || cur != "active" {
			return milestoneBranchSteps{}, err
		}
		return milestoneBranchSteps{before: func() error {
			commits, base, err := unmerged()
			if err != nil {
				return err
			}
			if n := len(commits); n > 0 {
				return Refused("%s holds commits that are not on %s (%d); merge or drop them before moving %s back to planned", branch, base, n, id)
			}
			return remove()
		}}, nil
	}
	return milestoneBranchSteps{}, nil
}

// storedMilestoneStatus is the stored status of id, "" when the store has none.
func storedMilestoneStatus(st ms.Store, id string) (string, error) {
	list, err := st.List()
	if err != nil {
		return "", err
	}
	for _, e := range list {
		if e.ID == id {
			return e.Status, nil
		}
	}
	return "", nil
}

// untagMilestone drops id from the milestone field of every open item that
// carries it, leaving any other milestone on the item in place.
func untagMilestone(c *Ctx, id string) error {
	root, err := backlogScope(c)
	if err != nil {
		return err
	}
	be, err := openBacklog(c, root, false, "")
	if err != nil {
		return err
	}
	rows, err := backlog.MilestoneRows(be, id)
	if err != nil {
		return err
	}
	for _, r := range rows {
		keep := slices.DeleteFunc(ms.IDs(r.Fields.Get("milestone")), func(m string) bool { return m == id })
		if _, err := be.SetField(r.ID, "milestone", strings.Join(keep, ", ")); err != nil {
			return err
		}
	}
	return nil
}

// noGitIsNoBranch maps a probe error: a missing git binary means no
// repository to manage, like a project outside one; any other error stands.
func noGitIsNoBranch(err error) error {
	if errors.Is(err, git.ErrNoGit) {
		return nil
	}
	return gitErr(err)
}
