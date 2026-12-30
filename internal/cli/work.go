package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/cycle"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/shlex"
	"github.com/l4ci/rota/internal/status"
	"github.com/l4ci/rota/internal/worker"
)

// workCommands is the `rota work` group: the bookkeeping around /rota-work.
func workCommands() *Command {
	return &Command{Name: "work", Summary: "cycle bookkeeping for /rota-work", Subs: []*Command{
		{Name: "start", Fence: fenceAllowed, Summary: "guard the tree, create and register the branch, claim the items", Repo: true, Verb: workStart},
	}}
}

// workItem is one target item: its canonical ID, title and claim state.
type workItem struct {
	id, title string
	claim     string // claimed | held | none | dropped
	holder    string // the claim that holds a dropped item
	missing   []string
}

func (w workItem) obj() *jsonx.Object {
	missing := w.missing
	if missing == nil {
		missing = []string{}
	}
	return jsonx.Obj("id", w.id, "claim", w.claim, "ready", len(missing) == 0, "missing", missing)
}

func workStart(fs *flag.FlagSet) RunFunc {
	branchFlag := fs.String("branch", "", "branch name (default rota/<id>-<slug of the title>)")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "work start takes one item ID or a comma-separated list"); err != nil {
			return Result{}, err
		}
		refs := pystr.SplitCSV(args[0])
		if len(refs) == 0 {
			return Result{}, Usage("work start needs an item ID")
		}
		root, err := statusScope(c)
		if err != nil {
			return Result{}, err
		}
		// Refusals first: nothing below runs for a round worker or an umbrella.
		if c.WorkerSlot() != "" {
			return workerRefusal("a round worker (ROTA_SLOT set) starts from its assignment, not from work start",
				"follow the worker steps in /rota-work")
		}
		if repos.Umbrella(root) {
			return blockedRefusal(nil, blockedby.Umbrella,
				"an umbrella project starts a cycle per sub-repo; work start does not cover it",
				"follow the umbrella steps in /rota-work")
		}

		be, err := openBacklog(c, root, false, "")
		if err != nil {
			return backlogFail(err)
		}
		// A cycle's worktree is for that cycle: another one starts in the main
		// checkout, which someone else may be working in, so not from here.
		main := rotatree.StateRoot(root)
		elsewhere := func(ref string) (Result, error) {
			return blockedRefusal(nil, blockedby.Worktree,
				fmt.Sprintf("%s is not the item of this cycle's worktree %s", ref, root),
				"start it in the main checkout: rota -C "+shlex.Quote(main)+" work start "+shlex.Quote(strings.Join(refs, ",")))
		}
		items := make([]*workItem, 0, len(refs))
		for _, ref := range refs {
			it, err := be.Get(ref)
			if main != root && errors.Is(err, backlog.ErrNotFound) {
				return elsewhere(ref) // captured after this branch was cut
			}
			if err != nil {
				return backlogFail(err)
			}
			items = append(items, &workItem{id: it.ID, title: it.Title, claim: "none"})
		}

		dir, err := gitDir(c)
		if err != nil {
			return Result{}, err
		}
		ctx := c.Context()
		r := c.deps().Repo(dir)
		isRepo, err := r.IsRepo(ctx)
		if err != nil {
			return Result{}, gitErr(err)
		}
		if !isRepo {
			return Result{}, Resolution("not a git repository; work start requires git")
		}
		if has, err := r.HasHead(ctx); err != nil {
			return Result{}, gitErr(err)
		} else if !has {
			return Result{}, Failed("no commits yet; make a baseline commit before running /rota-work").
				WithHint(`git add -A && git commit -m "chore: import initial files"`)
		}
		base, ok, err := resolveBaseFor(c, dir)
		if err != nil {
			return Result{}, err
		}
		if !ok {
			return Result{}, Resolution(noBaseMsg)
		}

		// Status paths are relative to the work tree root, so every git call
		// below runs there. The base above is read from dir: a project below
		// the root has its own git.baseBranch.
		top, ok, err := r.Toplevel(ctx)
		if err != nil {
			return Result{}, gitErr(err)
		}
		if !ok {
			return Result{}, Unavailable("git could not name the work tree root of %s", dir)
		}
		r = c.deps().Repo(top)

		cur, err := r.CurrentBranch(ctx)
		if err != nil {
			return Result{}, gitErr(err)
		}
		start := base
		// Whoever stands on a milestone branch stacks on it on purpose.
		stacked := strings.HasPrefix(cur, ms.Branch(""))
		if stacked {
			base, start = cur, cur
		} else if ok, err := r.Verify(ctx, base); err != nil {
			return Result{}, gitErr(err)
		} else if !ok {
			start = "origin/" + base // read from origin/HEAD, with no local branch yet
		}

		// The title only names a new branch: an item that has an open cycle
		// resumes there, and is dropped when this run is about another branch.
		branch, resumed := *branchFlag, false
		for _, it := range items {
			own, err := workOwnBranch(c, r, root, start, be, it.id)
			if err != nil {
				return Result{}, err
			}
			if main != root && (own == "" || own != cur) {
				return elsewhere(it.id)
			}
			if branch == "" {
				branch = own
			}
			if own != "" && own != branch {
				it.claim, it.holder = "dropped", own
			}
			resumed = resumed || (own != "" && own == branch)
		}
		if len(workKept(items)) == 0 {
			it := items[0]
			hint := "leave out --branch to resume it; if that work is abandoned, run: rota status rm " + shlex.Quote(it.holder)
			if be.Capabilities().ClaimWrites {
				hint += "; rota item release " + it.id + " --as " + shlex.Quote(it.holder)
			}
			return blockedRefusal(jsonx.Obj("activeBranch", it.holder), blockedby.Active,
				fmt.Sprintf("%s is already in work on branch %s", it.id, it.holder), hint)
		}
		if branch == "" {
			branch = worker.BranchName("rota", items[0].id, items[0].title)
		}
		if ok, err := r.IsBranchName(ctx, branch); err != nil {
			return Result{}, gitErr(err)
		} else if !ok {
			return Result{}, Usage("%q is not a valid branch name", branch)
		}
		if err := checkClaimID("branch", branch); err != nil {
			return Result{}, err
		}

		entry, registered := status.Find(root, branch, c.Repo)
		fresh := !registered && !resumed
		isolation, worktree := workIsolation(c, root), ""
		addWorktree := !registered && isolation == "worktree"
		if registered {
			isolation = "branch"
			if entry.Worktree != "" {
				isolation, worktree = "worktree", entry.Worktree
			}
		} else if resumed {
			// ship finish dropped the entry when the PR opened; the checkout is still there.
			path, found, err := workCheckout(ctx, r, root, top, branch)
			if err != nil {
				return Result{}, err
			}
			if main != root {
				path = rotatree.CycleWorktreeRoot + "/" + branch // this worktree, as the main checkout names it
			}
			if found {
				isolation, worktree, addWorktree = "branch", path, false
				if path != "" {
					isolation = "worktree"
				}
			}
		} else {
			exists, err := r.BranchExists(ctx, branch)
			if err != nil {
				return Result{}, gitErr(err)
			}
			if exists {
				at := ""
				if path, _, err := workCheckout(ctx, r, root, top, branch); err != nil {
					return Result{}, err
				} else if path != "" {
					at = " --worktree " + shlex.Quote(path)
				}
				return blockedRefusal(nil, blockedby.Exists,
					fmt.Sprintf("branch %s exists but is not registered in status.json", branch),
					"pass --branch <name> for a fresh branch, or run: rota status add "+branch+" --items "+strings.Join(workIDs(items), ",")+at)
			}
		}

		behind := false // the local base is behind start, its remote ref
		var tool, own []string
		artifacts := map[string][]string{}
		if fresh {
			// Where the project lies below the work tree root, "" at the root.
			prefix, _, err := c.deps().Repo(root).Output(ctx, "rev-parse", "--show-prefix")
			if err != nil {
				return Result{}, gitErr(err)
			}
			var user []string
			if tool, own, artifacts, user, err = workClassify(ctx, r, prefix, workIDs(items)); err != nil {
				return Result{}, err
			}
			if len(user) > 0 {
				return Result{Data: jsonx.Obj("dirty", user, "changed", false)},
					Failed("uncommitted changes outside tool-generated siblings and rota's backlog files (%s); stash or commit before running /rota-work", strings.Join(user, ", "))
			}
			if !stacked {
				from, err := workRemoteStart(c, r, root, base, start)
				if err != nil {
					return Result{}, err
				}
				start, behind = from, from != start
			}
			if cur != start {
				stuck, err := workStuck(ctx, r, root, base, start, tool, own, artifacts)
				if err != nil {
					return Result{}, err
				}
				if len(stuck) > 0 {
					advice := "commit or stash them before running /rota-work"
					if cur == base {
						advice = "commit them here, then run: git merge " + start
					} else if slices.ContainsFunc(stuck, func(p string) bool { return slices.Contains(own, p) }) {
						// A commit here alone would leave the captured item off the base.
						advice = "commit them here, then land " + workHere(cur) + " and update " + base + " before running /rota-work"
					}
					return Result{Data: jsonx.Obj("dirty", stuck, "changed", false)},
						Failed("uncommitted changes that cannot move from the current checkout to %s (%s); %s", base, strings.Join(stuck, ", "), advice)
				}
			}
			absent, err := workAbsent(ctx, c.deps().Repo(root), be, start, prefix, own, items)
			if err != nil {
				return Result{}, err
			}
			if len(absent) > 0 {
				hint := "land " + workHere(cur) + " and update " + base + ", then run work start again"
				if cur == base {
					hint = "the item was removed there; to see that backlog here, run: git merge " + start
				}
				return Result{Data: jsonx.Obj("absent", absent, "changed", false)},
					Failed("the backlog on %s does not hold %s, only %s does", start, strings.Join(absent, ", "), workHere(cur)).
						WithHint(hint)
			}
		}

		claimed, err := workClaims(c.projectConfig(root), be, items, branch)
		if err != nil {
			return backlogFail(err)
		}
		itemsOut := func() []any {
			out := make([]any, 0, len(items))
			for _, it := range items {
				out = append(out, it.obj())
			}
			return out
		}
		if be.Capabilities().ClaimWrites && len(workKept(items)) == 0 {
			d := jsonx.Obj("branch", branch, "items", itemsOut())
			held, release := make([]string, len(items)), make([]string, len(items))
			for i, it := range items {
				held[i] = it.id + " by " + it.holder
				// Quoted: anyone who can comment can post a claim.
				release[i] = "rota item release " + it.id + " --as " + shlex.Quote(it.holder)
			}
			return blockedRefusal(d, blockedby.Claimed,
				fmt.Sprintf("every item is claimed by another worker (%s)", strings.Join(held, ", ")),
				"only if that work is finished or abandoned, release the claim: "+strings.Join(release, "; "))
		}
		changed := claimed

		swept, moved := []string{}, ""
		if addWorktree {
			// Recorded relative to the project root, where ship merge resolves it.
			worktree = rotatree.CycleWorktreeRoot + "/" + branch
		}
		if fresh {
			// The sweep belongs on the base: on another cycle's branch it would hide
			// a captured item, and its ID, from every later cycle.
			sweep := len(tool)+len(own)+len(artifacts) > 0
			switch {
			case behind && (sweep || cur == base):
				// One step, which workStuck checked: a file that differs only on the
				// old base does not matter.
				if err := workGit(ctx, r, "checkout", "-q", "--no-track", "-B", base, start); err != nil {
					return Result{}, err
				}
				moved, start = start, base
			case behind:
				// The base moves too, or ship would count what landed as this cycle's
				// work. git refuses while another work tree has it checked out.
				if ok, err := r.Ok(ctx, "branch", "--no-track", "-f", base, start); err != nil {
					return Result{}, gitErr(err)
				} else if ok {
					moved, start = start, base
				}
			case sweep && cur != base:
				if err := workGit(ctx, r, "checkout", "-q", base); err != nil {
					return Result{}, err
				}
				start = base
			}
			if len(tool) > 0 {
				if err := workCommit(ctx, r, tool, "chore: sweep tool-generated siblings"); err != nil {
					return Result{}, err
				}
				swept = append(swept, tool...)
			}
			if len(own) > 0 {
				if err := workCommit(ctx, r, own, "chore: record backlog changes"); err != nil {
					return Result{}, err
				}
				swept = append(swept, own...)
			}
			for _, it := range items {
				if paths := artifacts[it.id]; len(paths) > 0 {
					if err := workCommit(ctx, r, paths, "chore: capture "+it.id+" "+workArtifactNames(paths)); err != nil {
						return Result{}, err
					}
					swept = append(swept, paths...)
				}
			}
		}
		at := []string{branch}
		if fresh {
			at = []string{"--no-track", "-b", branch, start}
		}
		if addWorktree {
			// The path goes before the start point and after the options.
			at = slices.Insert(at, len(at)-1, filepath.Join(root, worktree))
			err = workGit(ctx, r, append([]string{"worktree", "add"}, at...)...)
			changed = true
		} else if worktree == "" && cur != branch {
			err = workGit(ctx, r, append([]string{"checkout", "-q"}, at...)...)
			changed = true
		}
		if err != nil {
			return Result{}, err
		}
		// Only the items this cycle holds: a dropped one would resume here later.
		active := slices.Clone(entry.Items)
		for _, id := range workIDs(workKept(items)) {
			if !workLists(active, id) {
				active = append(active, id)
			}
		}
		if len(active) > len(entry.Items) {
			if _, err := status.Add(root, c.deps().Now(), branch, c.Repo, active, worktree, false); err != nil {
				return backlogFail(err)
			}
			changed = true
		}

		var wt any
		if worktree != "" {
			wt = worktree
		}
		parts := make([]string, 0, len(items))
		for _, it := range items {
			parts = append(parts, it.id+" ("+it.claim+")")
		}
		text := "branch " + branch + "\nitems: " + strings.Join(parts, ", ")
		if moved != "" {
			text += "\n" + base + ": fast-forwarded to " + moved
		}
		if len(swept) > 0 {
			// A swept backlog file may hold text the user typed: name what was committed.
			text += "\ncommitted: " + strings.Join(swept, ", ")
		}
		return Result{
			Data: jsonx.Obj("branch", branch, "base", base, "isolation", isolation, "worktree", wt,
				"items", itemsOut(), "swept", swept, "changed", changed || len(swept) > 0),
			Text: text,
		}, nil
	}
}

func workIDs(items []*workItem) []string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.id
	}
	return ids
}

// workKept is the items this run works on.
func workKept(items []*workItem) []*workItem {
	return slices.DeleteFunc(slices.Clone(items), func(w *workItem) bool { return w.claim == "dropped" })
}

// workLists reports whether ids holds id, in any spelling.
func workLists(ids []string, id string) bool {
	return slices.ContainsFunc(ids, func(s string) bool { return worker.NormID(s) == worker.NormID(id) })
}

// workOwnBranch is the local branch of id's open cycle, "" when it has none: a
// status.json entry that lists it, else the open claim of the current user under a
// branch that is not merged into start. A teammate's claim is not ours, also when
// their branch is checked out here for review. A merged branch is finished work, not one to resume.
func workOwnBranch(c *Ctx, r git.Repo, root, start string, be backlog.Backend, id string) (string, error) {
	ctx := c.Context()
	for _, e := range status.Entries(root) {
		if !workLists(e.Items, id) || (c.Repo != "" && e.Repo != c.Repo) {
			continue
		}
		if ok, err := r.BranchExists(ctx, e.Branch); err != nil {
			return "", gitErr(err)
		} else if ok {
			return e.Branch, nil
		}
	}
	tr, ok := be.(backlog.OwnClaimer)
	if !ok {
		return "", nil
	}
	claim, err := tr.OwnClaim(id)
	if err != nil {
		_, err = backlogFail(err)
		return "", err
	}
	if ok, err := r.IsBranchName(ctx, claim); err != nil || !ok {
		return "", gitErr(err)
	}
	if ok, err := r.BranchExists(ctx, claim); err != nil || !ok {
		return "", gitErr(err)
	}
	remote, err := gitRemote(c, root)
	if err != nil {
		return "", err
	}
	// A PR merged on the forge is on the remote base before the local one.
	for _, base := range []string{start, git.RemoteBase(ctx, c.deps().Git, r.Dir, remote, start)} {
		if merged, err := r.IsAncestor(ctx, claim, base); err != nil {
			return "", gitErr(err)
		} else if merged {
			return "", nil
		}
	}
	return claim, nil
}

// workCheckout finds the work tree that has branch checked out. path is "" for
// the one at top, else relative to root where it lies below root.
func workCheckout(ctx context.Context, r git.Repo, root, top, branch string) (path string, found bool, err error) {
	list, ok, err := r.Output(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false, gitErr(err)
	}
	if !ok {
		return "", false, Unavailable("git worktree list failed in %s", top)
	}
	for _, w := range git.ParseWorktrees(list) {
		if w.Branch != branch || w.Prunable {
			continue
		}
		if filepath.Clean(w.Path) == filepath.Clean(top) {
			return "", true, nil
		}
		// git prints resolved paths, and root may be a symlink.
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return "", false, Unavailable("%v", err)
		}
		if rel, err := filepath.Rel(real, w.Path); err == nil && filepath.IsLocal(rel) {
			return filepath.ToSlash(rel), true, nil
		}
		return w.Path, true, nil
	}
	return "", false, nil
}

// workIsolation is work.isolation: "worktree" or the default "branch".
func workIsolation(c *Ctx, root string) string {
	if v, _ := config.Lookup(c.projectConfig(root), "work.isolation"); v == "worktree" {
		return "worktree"
	}
	return "branch"
}

// workClaims reads each item's readiness and, on a tracker, claims it as
// branch. A claim already held under branch is "held", and claimed again so that
// a reworked item is in progress; one another worker holds is "dropped", with
// its holder. changed is true when a claim or the state was written.
func workClaims(cfg any, be backlog.Backend, items []*workItem, branch string) (changed bool, err error) {
	if !be.Capabilities().ClaimWrites {
		return false, nil
	}
	wf := backlog.Workflow(be)
	tr, _ := backlog.ItemTrackerFor(be)
	inProgress := config.Label(cfg, "inProgress")
	for _, it := range items {
		if it.missing, err = readyReasons(be, it.id); err != nil {
			return changed, err
		}
		if it.claim == "dropped" {
			continue
		}
		var held, moved bool
		if tr != nil {
			if st, err := tr.Status(it.id); err == nil && slices.Contains(st.Claims, branch) {
				held, moved = true, !slices.Contains(strings.Split(st.State, ","), inProgress)
			}
		}
		won, holder, err := wf.Claim(it.id, branch)
		switch {
		case err != nil:
			return changed, err
		case won && held:
			it.claim, changed = "held", changed || moved
		case won:
			it.claim, changed = "claimed", true
		default:
			it.claim, it.holder = "dropped", holder
		}
	}
	return changed, nil
}

// workClassify splits the dirty paths into tool siblings, rota's own backlog
// files, per-item design and plan artifacts, and everything else. r.Dir is the
// work tree root, which the paths are relative to; the project lies at prefix.
func workClassify(ctx context.Context, r git.Repo, prefix string, ids []string) (tool, own []string, artifacts map[string][]string, user []string, err error) {
	artifacts = map[string][]string{}
	_, paths, err := uncommitted(ctx, r)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	if len(paths) == 0 {
		return nil, nil, artifacts, nil, nil
	}
	lsr, err := r.Run(ctx, "ls-files", "-z")
	if err != nil {
		return nil, nil, nil, nil, gitErr(err)
	}
	trackedSet := map[string]bool{}
	for _, p := range strings.Split(lsr.Stdout, "\x00") {
		trackedSet[p] = true
	}
	slices.Sort(paths)
	for _, p := range paths {
		// rota's files are named from the project root, so a path outside it starts with "..".
		rel, err := filepath.Rel(filepath.FromSlash(prefix), filepath.FromSlash(p))
		if err != nil {
			return nil, nil, nil, nil, Unavailable("%v", err)
		}
		rel = filepath.ToSlash(rel)
		switch cycle.Classify(rel, func(q string) bool { return trackedSet[path.Join(prefix, q)] }, ids) {
		case cycle.ToolSibling:
			tool = append(tool, p)
		case cycle.Backlog:
			own = append(own, p)
		case cycle.Artifact:
			id := artifact.ItemFileOwner(rel, ids)
			artifacts[id] = append(artifacts[id], p)
		default:
			user = append(user, p)
		}
	}
	return tool, own, artifacts, user, nil
}

// workRemoteStart fetches base and returns where a new branch starts: the remote
// base when it is strictly ahead, because nothing moves the local base after a PR
// lands on the forge, else start. The fetch is best effort, so it works offline.
func workRemoteStart(c *Ctx, r git.Repo, root, base, start string) (string, error) {
	ctx := c.Context()
	remote, err := gitRemote(c, root)
	if err != nil {
		return "", err
	}
	name := strings.TrimPrefix(base, remote+"/") // git.baseBranch may name the remote ref
	fetched, _ := r.Ok(ctx, "fetch", "-q", remote, "--", "+refs/heads/"+name+":refs/remotes/"+remote+"/"+name)
	ref, ok := git.RemoteRef(ctx, r.Runner, r.Dir, remote, name)
	if !ok {
		return start, nil
	}
	if !fetched {
		c.Warn("could not fetch %s; the new branch may lack what landed there since the last fetch", ref)
	}
	if start != base || base == ref {
		return start, nil
	}
	if ahead := remoteBase(ctx, r, remote, base); ahead != base {
		return ahead, nil
	}
	if held, err := r.IsAncestor(ctx, ref, base); err != nil {
		return "", gitErr(err)
	} else if !held {
		c.Warn("%s and %s have diverged; the new branch starts at %s. To include what landed, run on %s: git merge %s", base, ref, base, base, ref)
	}
	return base, nil
}

// workStuck is the swept paths that cannot move from HEAD to start: the two
// commits hold different versions, start lacks the source a sibling belongs to,
// or none can be committed there, because another work tree has base checked out
// or base is no local branch.
func workStuck(ctx context.Context, r git.Repo, root, base, start string, tool, own []string, artifacts map[string][]string) ([]string, error) {
	swept := slices.Concat(tool, own)
	for _, paths := range artifacts {
		swept = append(swept, paths...)
	}
	if len(swept) == 0 {
		return nil, nil
	}
	if path, _, err := workCheckout(ctx, r, root, r.Dir, base); err != nil || path != "" {
		return swept, err
	}
	// A start other than base is the remote's: base is created or moved there.
	if start == base {
		if ok, err := r.BranchExists(ctx, base); err != nil || !ok {
			return swept, gitErr(err)
		}
	}
	differ, err := git.DiffFiles(ctx, r.Runner, r.Dir, "HEAD.."+start)
	if err != nil {
		return nil, gitErr(err)
	}
	var stuck []string
	for _, p := range swept {
		source := strings.TrimSuffix(p, filepath.Ext(p))
		if slices.Contains(differ, p) {
			stuck = append(stuck, p)
		} else if slices.Contains(tool, p) && slices.Contains(differ, source) {
			if ok, err := r.Verify(ctx, start+":"+source); err != nil {
				return nil, gitErr(err)
			} else if !ok {
				stuck = append(stuck, p)
			}
		}
	}
	return stuck, nil
}

// workHere names the branch cur for a message, also on a detached HEAD.
func workHere(cur string) string {
	if cur == "" {
		return "the current checkout"
	}
	return cur
}

// workAbsent is the kept items that a branch cut from start would not hold,
// counting the swept files own, which are committed there first. Only items in
// files that git tracks can differ between commits. r.Dir is the project root,
// at prefix in the work tree.
func workAbsent(ctx context.Context, r git.Repo, be backlog.Backend, start, prefix string, own []string, items []*workItem) ([]string, error) {
	if be.Capabilities().IssueIDs {
		return nil, nil
	}
	primary := rotatree.Rel(rotatree.BacklogFile)
	if tracked, _, err := r.Output(ctx, "ls-files", "--", primary); err != nil {
		return nil, gitErr(err)
	} else if tracked == "" && !slices.Contains(own, prefix+primary) {
		return nil, nil
	}
	var corpus strings.Builder
	for _, name := range rotatree.DoneSources() {
		var text string
		var err error
		if rel := prefix + rotatree.Rel(name); slices.Contains(own, rel) {
			text, _ = fsio.ReadText(rotatree.File(r.Dir, name))
		} else if text, _, err = r.Output(ctx, "show", start+":"+rel); err != nil {
			return nil, gitErr(err)
		}
		corpus.WriteString(text + "\n")
	}
	var absent []string
	for _, id := range workIDs(workKept(items)) {
		if _, _, ok := backlog.FindOrigin(corpus.String(), id); !ok {
			absent = append(absent, id)
		}
	}
	return absent, nil
}

// workArtifactNames is "design", "plan" or "design and plan" for paths.
func workArtifactNames(paths []string) string {
	var design, plan bool
	for _, p := range paths {
		design = design || strings.Contains(p, "/designs/")
		plan = plan || strings.Contains(p, "/plans/")
	}
	switch {
	case design && plan:
		return "design and plan"
	case plan:
		return "plan"
	}
	return "design"
}

func workCommit(ctx context.Context, r git.Repo, paths []string, msg string) error {
	// git add fails on a path whose deletion is already staged. The commit below
	// takes a deletion by name, staged or not, so only files on disk need the add.
	onDisk := slices.DeleteFunc(slices.Clone(paths), func(p string) bool {
		_, err := os.Lstat(filepath.Join(r.Dir, p))
		return os.IsNotExist(err)
	})
	if len(onDisk) > 0 {
		if err := workGit(ctx, r, append([]string{"add", "--"}, onDisk...)...); err != nil {
			return err
		}
	}
	return workGit(ctx, r, append([]string{"commit", "-q", "-m", msg, "--"}, paths...)...)
}

// workGit runs git and maps a non-zero exit onto the unavailable exit.
func workGit(ctx context.Context, r git.Repo, args ...string) error {
	res, err := r.Run(ctx, args...)
	if err != nil {
		return gitErr(err)
	}
	if res.ExitCode != 0 {
		return Unavailable("git %s failed: %s", args[0], strings.TrimSpace(res.Stderr))
	}
	return nil
}
