package cli

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/cycle"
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
		root, err := backlogScope(c)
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
		items := make([]*workItem, 0, len(refs))
		for _, ref := range refs {
			it, err := be.Get(ref)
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

		branch := *branchFlag
		if branch == "" {
			branch = worker.BranchName("rota", items[0].id, items[0].title)
		}
		if res, err := r.Run(ctx, "check-ref-format", "--branch", branch); err != nil {
			return Result{}, gitErr(err)
		} else if res.ExitCode != 0 {
			return Result{}, Usage("%q is not a valid branch name", branch)
		}
		if err := checkClaimID("branch", branch); err != nil {
			return Result{}, err
		}

		entry, registered := status.Find(root, branch, c.Repo)
		isolation, worktree := workIsolation(c, root), ""
		if registered {
			isolation = "branch"
			if entry.Worktree != "" {
				isolation, worktree = "worktree", entry.Worktree
			}
		} else {
			exists, err := r.BranchExists(ctx, branch)
			if err != nil {
				return Result{}, gitErr(err)
			}
			if exists {
				return blockedRefusal(nil, blockedby.Exists,
					fmt.Sprintf("branch %s exists but is not registered in status.json", branch),
					"pass --branch <name> for a fresh branch, or run: rota status add "+branch+" --items "+strings.Join(workIDs(items), ","))
			}
		}

		var tool, own []string
		artifacts := map[string][]string{}
		cur, err := r.CurrentBranch(ctx)
		if err != nil {
			return Result{}, gitErr(err)
		}
		start := base
		if !registered {
			// Whoever stands on a milestone branch stacks on it on purpose.
			if strings.HasPrefix(cur, ms.Branch("")) {
				base, start = cur, cur
			} else if ok, err := r.Verify(ctx, base); err != nil {
				return Result{}, gitErr(err)
			} else if !ok {
				start = "origin/" + base // read from origin/HEAD, with no local branch yet
			}
			var user []string
			if tool, own, artifacts, user, err = workClassify(ctx, r, workIDs(items)); err != nil {
				return Result{}, err
			}
			if len(user) > 0 {
				return Result{Data: jsonx.Obj("dirty", user, "changed", false)},
					Failed("uncommitted changes outside tool-generated siblings and rota's backlog files (%s); stash or commit before running /rota-work", strings.Join(user, ", "))
			}
			if cur != base {
				stuck, err := workStuck(ctx, r, start, tool, own, artifacts)
				if err != nil {
					return Result{}, err
				}
				if len(stuck) > 0 {
					return Result{Data: jsonx.Obj("dirty", stuck, "changed", false)},
						Failed("uncommitted changes that cannot move from the current checkout to %s (%s); commit or stash them before running /rota-work", base, strings.Join(stuck, ", "))
				}
			}
		}

		claimed, err := workClaims(be, items, branch)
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
		if be.Capabilities().ClaimWrites && !slices.ContainsFunc(items, func(w *workItem) bool { return w.claim != "dropped" }) {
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

		swept := []string{}
		if registered {
			if worktree == "" && cur != branch {
				if err := workGit(ctx, r, "checkout", "-q", branch); err != nil {
					return Result{}, err
				}
				changed = true
			}
		} else {
			// The sweep belongs on the base: on another cycle's branch it would hide
			// a captured item, and its ID, from every later cycle.
			if cur != base && len(tool)+len(own)+len(artifacts) > 0 {
				if err := workGit(ctx, r, "checkout", "-q", base); err != nil {
					return Result{}, err
				}
				start = "HEAD" // with the sweep, also when the base is no local branch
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
			if isolation == "worktree" {
				// Recorded relative to the project root, where ship merge resolves it.
				worktree = rotatree.CycleWorktreeRoot + "/" + branch
				if err := workGit(ctx, r, "branch", "--no-track", branch, start); err != nil {
					return Result{}, err
				}
				if err := workGit(ctx, r, "worktree", "add", filepath.Join(root, worktree), branch); err != nil {
					return Result{}, err
				}
			} else if err := workGit(ctx, r, "checkout", "-q", "--no-track", "-b", branch, start); err != nil {
				return Result{}, err
			}
			if _, err := status.Add(root, c.deps().Now(), branch, c.Repo, workIDs(items), worktree, false); err != nil {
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

// workIsolation is work.isolation: "worktree" or the default "branch".
func workIsolation(c *Ctx, root string) string {
	if v, _ := config.Lookup(c.projectConfig(root), "work.isolation"); v == "worktree" {
		return "worktree"
	}
	return "branch"
}

// workClaims reads each item's readiness and, on a tracker, claims it as
// branch. A claim already held under branch is "held" (no write); one another
// worker holds is "dropped", with its holder. changed is true when a claim was written.
func workClaims(be backlog.Backend, items []*workItem, branch string) (changed bool, err error) {
	if !be.Capabilities().ClaimWrites {
		return false, nil
	}
	wf := backlog.Workflow(be)
	tr, _ := backlog.ItemTrackerFor(be)
	for _, it := range items {
		if it.missing, err = readyReasons(be, it.id); err != nil {
			return changed, err
		}
		if tr != nil {
			if st, err := tr.Status(it.id); err == nil && slices.Contains(st.Claims, branch) {
				it.claim = "held"
				continue
			}
		}
		won, holder, err := wf.Claim(it.id, branch)
		switch {
		case err != nil:
			return changed, err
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
// work tree root.
func workClassify(ctx context.Context, r git.Repo, ids []string) (tool, own []string, artifacts map[string][]string, user []string, err error) {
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
		switch cycle.Classify(p, func(q string) bool { return trackedSet[q] }, ids) {
		case cycle.ToolSibling:
			tool = append(tool, p)
		case cycle.Backlog:
			own = append(own, p)
		case cycle.Artifact:
			id := artifact.ItemFileOwner(p, ids)
			artifacts[id] = append(artifacts[id], p)
		default:
			user = append(user, p)
		}
	}
	return tool, own, artifacts, user, nil
}

// workStuck is the swept paths that cannot move from HEAD to start: the two
// commits hold different versions, or start lacks the source a sibling belongs to.
func workStuck(ctx context.Context, r git.Repo, start string, tool, own []string, artifacts map[string][]string) ([]string, error) {
	swept := slices.Concat(tool, own)
	for _, paths := range artifacts {
		swept = append(swept, paths...)
	}
	if len(swept) == 0 {
		return nil, nil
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
