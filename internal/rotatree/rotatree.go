// Package rotatree is the one place that knows the in-tree .rota/ layout of a
// project: the directory name and the names of the files and directories
// under it, including the project temp root <main checkout>/.rota/tmp (its
// path, the enclosing-root walk and the ownership check live in temproot.go).
// Packages ask it for a path instead of joining ".rota" themselves. The
// per-checkout runtime state under the git common dir is rotastate's.
package rotatree

import (
	"path"
	"path/filepath"

	"github.com/l4ci/rota/internal/fsio"
)

// WorktreeRoot is where slot worktrees live under a project root: inside the
// project and gitignored, so herdr groups the workspaces under the project.
const WorktreeRoot = ".worktrees"

// CycleWorktreeRoot is where `rota work start` puts a cycle's worktree under
// work.isolation worktree, one per branch; gitignored like WorktreeRoot.
const CycleWorktreeRoot = ".claude/worktrees"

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

// ConfigLocal is the per-developer config overlay.
func ConfigLocal(root string) string { return File(root, ConfigLocalFile) }

// Workers is the worker slot registry.
func Workers(root string) string { return File(root, WorkersFile) }

// Repos is the umbrella's sub-repo registry.
func Repos(root string) string { return File(root, ReposFile) }

// Status is the status.json runtime file.
func Status(root string) string { return File(root, StatusFile) }

// Verdicts is the review verdict store.
func Verdicts(root string) string { return File(root, VerdictsFile) }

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
