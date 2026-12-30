// Package rotatree is the one place that knows the in-tree .rota/ layout of a
// project: the directory name and the names of the files and directories
// under it, including the project temp root <main checkout>/.rota/tmp (its
// path, the enclosing-root walk and the ownership check live in temproot.go).
// Packages ask it for a path instead of joining ".rota" themselves. The
// per-checkout runtime state under the git common dir is rotastate's.
package rotatree

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotastate"
)

// WorktreeRoot is where slot worktrees live under a project root: inside the
// project and gitignored, so herdr groups the workspaces under the project.
const WorktreeRoot = ".worktrees"

// CycleWorktreeRoot is where `rota work start` puts a cycle's worktree under
// work.isolation worktree, one per branch; gitignored like WorktreeRoot.
const CycleWorktreeRoot = ".claude/worktrees"

// legacySlotRoot is where slot worktrees lived before WorktreeRoot; a pool may
// still hold some there.
const legacySlotRoot = CycleWorktreeRoot + "/rota-worker"

// DirName is the state directory at a project root.
const DirName = ".rota"

// Names of the files and directories under .rota/.
const (
	ConfigFile      = "config.json"
	ConfigLocalFile = "config.local.json"
	WorkersFile     = "workers.json"
	ReposFile       = "repos.json"
	StatusFile      = "status.json"
	VerdictsFile    = "verdicts.json"
	TrainCacheFile  = "train-cache.json"
	ReceiptsFile    = "receipts.json"
	CountersFile    = "counters.json"
	IssueMapFile    = "issue-map.json"
	PromptsFile     = "prompts.json"
	TestLedgerFile  = "test-ledger.json"
	BacklogFile     = "BACKLOG.md"
	ArchiveFile     = "ARCHIVE.md"
	MapFile         = "MAP.md"
	KnowledgeFile   = "KNOWLEDGE.md"
	DecisionsFile   = "DECISIONS.md"
	MilestonesFile  = "MILESTONES.md"
	KnowledgeHits   = "knowledge-hits.jsonl"
	GateAuditFile   = "gate-audit.jsonl"
	KnowledgeTier   = "knowledge-tier.json"
	LedgerFile      = "ledger.jsonl"
	FlakesFile      = "flakes.jsonl"
	BugReportsFile  = "bugreports.jsonl"
	// InstructionsLock is the path fsio.Locked takes to serialize managed-block
	// writes to the project instructions files. Only its lock sidecar exists.
	InstructionsLock = "instructions"

	ArchiveDir    = "archive"
	DesignsDir    = "designs"
	PlansDir      = "plans"
	SpikesDir     = "spikes"
	MilestonesDir = "milestones"
	MapDir        = "map"
	QADir         = "qa"
	KnowledgeDir  = "knowledge"
	DebugDir      = "debug"
	QARunsDir     = "qa-runs"
	HandoffDir    = "handoff"
	ReviewDir     = "review"
	// TmpDir is the project temp root (#2499): rota's own scratch workspaces,
	// gate logs and agent scratch files. Gitignored; nothing in it is source.
	TmpDir = "tmp"
)

// RelPrefix starts a repo-relative slash path under .rota/; concatenate it
// with a name constant where a constant is needed, else use Rel.
const RelPrefix = DirName + "/"

// Dir is the .rota directory of the project at root.
func Dir(root string) string { return filepath.Join(root, DirName) }

// File joins parts under the project's .rota directory.
func File(root string, parts ...string) string {
	return filepath.Join(append([]string{root, DirName}, parts...)...)
}

// Rel is the repo-relative, slash-separated path of parts under .rota/, the
// form git, ignore files and user-facing labels use.
func Rel(parts ...string) string { return path.Join(append([]string{DirName}, parts...)...) }

// Config is the tracked config.json.
func Config(root string) string { return File(root, ConfigFile) }

// ConfigLocal is the per-developer config overlay. It is gitignored, so a
// linked worktree never has its own: every worktree shares the main checkout's.
func ConfigLocal(root string) string { return File(MainRoot(root), ConfigLocalFile) }

// MainRoot is where a gitignored file that every worktree shares lives: the
// project at root as the main checkout holds it when root lies in a linked
// worktree, else root itself, also when the main checkout has no .rota/ there
// or both are one directory. It reads git's pointer files, since a path lookup
// runs no git.
func MainRoot(root string) string {
	dir, _, main, ok := linkedWorktree(root)
	if !ok {
		return root
	}
	// A project below the repository top keeps its place in the main checkout.
	sub, err := filepath.Rel(dir, root)
	if there := filepath.Join(main, sub); err == nil && Exists(there) && !sameDir(Dir(root), Dir(there)) {
		return there
	}
	return root
}

// linkedWorktree is the linked worktree that root lies in: its top directory,
// its git dir and the main checkout. ok is false when root lies in none.
func linkedWorktree(root string) (top, gitDir, main string, ok bool) {
	Ascend(root, func(dir string) bool {
		raw, err := os.ReadFile(filepath.Join(dir, ".git"))
		if errors.Is(err, fs.ErrNotExist) {
			return false
		}
		// Only a linked worktree's git dir has a commondir file; a submodule's
		// has none, and a main checkout's .git is no file.
		pointer, isFile := strings.CutPrefix(string(raw), "gitdir: ")
		if err != nil || !isFile {
			return true
		}
		top, gitDir = dir, pointerPath(dir, pointer)
		if common, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
			main, ok = rotastate.MainCheckout(pointerPath(gitDir, string(common)))
		}
		return true
	})
	return top, gitDir, main, ok
}

// StateRoot is the project whose work streams root shows and changes: its
// status.json and its handoff notes. A cycle's worktree is a second view of the
// main checkout's project. Any other worktree keeps its own state: a round slot
// must neither show nor change the streams of the orchestrator's checkout, and
// Claude Code's own worktrees beside the cycles belong to another session.
func StateRoot(root string) string {
	main := MainRoot(root)
	real, err := filepath.EvalSymlinks(root) // git's pointer files hold resolved paths
	if main == root || err != nil {
		return root
	}
	top, gitDir, _, _ := linkedWorktree(real)
	rel, err := filepath.Rel(main, top)
	branch, below := strings.CutPrefix(filepath.ToSlash(rel), CycleWorktreeRoot+"/")
	if err != nil || !below || strings.HasPrefix(CycleWorktreeRoot+"/"+branch, legacySlotRoot+"/") || worktreeBranch(gitDir) != branch {
		return root
	}
	return main
}

// worktreeBranch is the branch checked out in the worktree of gitDir, also while
// a rebase has detached its HEAD; "" when there is none. A cycle's worktree is
// the one whose path below CycleWorktreeRoot is its branch.
func worktreeBranch(gitDir string) string {
	for _, name := range []string{"HEAD", "rebase-merge/head-name", "rebase-apply/head-name"} {
		raw, _ := os.ReadFile(filepath.Join(gitDir, name))
		if b, ok := strings.CutPrefix(strings.TrimPrefix(strings.TrimSpace(string(raw)), "ref: "), "refs/heads/"); ok {
			return b
		}
	}
	return ""
}

// sameDir reports whether a and b are one directory, as with a symlinked .rota/.
func sameDir(a, b string) bool {
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// pointerPath is the path a git pointer file in dir holds, relative or absolute.
func pointerPath(dir, text string) string {
	p := strings.TrimRight(text, "\r\n")
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

// Workers is the worker slot registry.
func Workers(root string) string { return File(root, WorkersFile) }

// Repos is the umbrella's sub-repo registry.
func Repos(root string) string { return File(root, ReposFile) }

// Status is the status.json runtime file.
func Status(root string) string { return File(StateRoot(root), StatusFile) }

// Verdicts is the review verdict store. Every worktree shares it: a FAIL
// recorded in one must block a merge run from the main checkout.
func Verdicts(root string) string { return File(MainRoot(root), VerdictsFile) }

// TrainCache is the merge train verdict cache (gitignored).
func TrainCache(root string) string { return File(root, TrainCacheFile) }

// TestLedger is the tracked exclusion ledger of known-red tests.
func TestLedger(root string) string { return File(root, TestLedgerFile) }

// DoneSources lists the files that hold item IDs, primary first: the text an
// ID counter or a done-line scan reads.
func DoneSources() []string { return []string{BacklogFile, ArchiveFile} }

// Backlog is BACKLOG.md.
func Backlog(root string) string { return File(root, BacklogFile) }

// Decisions is the umbrella DECISIONS.md.
func Decisions(root string) string { return File(root, DecisionsFile) }

// Milestones is the MILESTONES.md overview.
func Milestones(root string) string { return File(root, MilestonesFile) }

// IssueMap is the backlog-ID to issue-number map.
func IssueMap(root string) string { return File(root, IssueMapFile) }

// Prompts is the team prompt-override store (internal/prompts).
func Prompts(root string) string { return File(root, PromptsFile) }

// Doc is the markdown file name under a directory such as PlansDir.
func Doc(root, dir, name string) string { return File(root, dir, name+".md") }

// Exists reports whether root has a .rota directory.
func Exists(root string) bool { return fsio.IsDir(Dir(root)) }
