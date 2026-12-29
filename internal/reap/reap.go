// Package reap is the logic behind `rota reap`: it finds what a round left
// behind that nothing live owns (processes, worktrees, branches, tabs) and,
// on request, removes the part that is provably safe to remove.
//
// The rules are fixed by the verb contract and are all fail-closed:
//
//   - The live set is the round's status rows plus the host's agents matched
//     by cwd, never the registry alone: workers started by hand are host
//     agents that were never registered.
//   - A running agent is never killed. A tab candidate needs proof
//     that no agent is under it; what a host cannot prove it does not list.
//   - A candidate holding work is listed with Held and never deleted.
//   - A tmp candidate (a direct child of the project temp root, never its
//     .gitignore) is held while its newest file is under an hour old, a
//     checkout or host agent works at or under it, a live process of the user
//     has its cwd, executable, an open or mapped file, HOME or TMPDIR there, or the
//     process table cannot be fully read.
//   - Registered slots, park/* worktrees and branches, the base branch and
//     any branch checked out in a worktree are never candidates.
//   - A process candidate is proven from the process table and rota-owned
//     paths, never from its name (process.go); a name only shields. It is
//     signalled by explicit pid and start time, never as a process group.
//
// Nothing here reaches os/exec: git and the host are injected, so tests need
// no real git, herdr or tmux.
package reap

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/skills"
)

// Candidate kinds.
const (
	KindWorktree = "worktree"
	KindBranch   = "branch"
	KindTab      = "tab"
	KindLease    = "lease"
	// KindSkillCache is an extracted skill tree of another rota version.
	KindSkillCache = "skillcache"
	// KindTmp is an entry under the project temp root (<main checkout>/.rota/tmp).
	KindTmp = "tmp"
	// KindSysTmp is a smoke, gate or review dir a run leaked in the system temp dir.
	KindSysTmp = "systmp"
	// KindProcess is a process left running in a rota-owned path after its
	// parent died (#5462).
	KindProcess = "process"
)

// Kinds lists every kind, in the order of finders: the order candidates are
// found and removed.
var Kinds = func() []string {
	kinds := make([]string, len(finders))
	for i, f := range finders {
		kinds[i] = f.kind
	}
	return kinds
}()

// Candidate is something to reap. Held, when set, says why it must not be.
type Candidate struct {
	ID     string // "<kind>:<name>"
	Kind   string
	Name   string
	Path   string
	Reason string
	Held   string
	// Prunable marks a worktree candidate git lists as prunable (its
	// directory is gone); doctor counts those through Find.
	Prunable bool
	// Size is the bytes under a tmp or systmp candidate, 0 for other kinds.
	Size int64
	// PID and Start identify a process candidate (its start time as the
	// process table reads it); 0 for other kinds.
	PID   int
	Start uint64
}

// Failure is one deletion that did not happen.
type Failure struct{ ID, Error string }

// HostOps is what reap asks of the host beyond the agent snapshot. A real
// herdr offers tabs only; a host with no tab support is a nil HostOps.
type HostOps interface {
	Tabs(ctx context.Context) ([]host.Tab, error)
	CloseTab(ctx context.Context, id string) error
}

// LeaseOps is the round lease as internal/round exposes it: round.Env
// satisfies it. A nil LeaseOps finds no lease.
type LeaseOps interface {
	ReadLease(ctx context.Context, root string) (roundlease.Lease, roundlease.State, error)
	ClearStaleLease(ctx context.Context, root string) (roundlease.Lease, bool, error)
}

// Input is everything Find and Apply need from the outside.
type Input struct {
	// ApplyProcesses permits Apply to end process candidates. The CLI sets
	// it only when process is explicitly named in --kind; otherwise those
	// candidates stay listed and Apply returns the command that ends them.
	ApplyProcesses bool
	// PrunableOnly narrows worktree discovery to Git's prunable entries.
	PrunableOnly bool
	Root         string // project root
	Base         string // the branch work merges into
	Remote       string // git.remote: the remote whose <Remote>/<Base> counts as merged; "" reads origin
	Git          git.Runner
	// Report is the round's status (internal/round), the source of the live
	// set: its rows say which checkouts have a slot or a matched agent, and
	// its Unavailable list says whether the host could be read, and its Agents
	// are the host snapshot it was built from.
	Report *round.Report
	// Refresh re-reads the report at apply time, so an agent that went live
	// after Find is seen. Apply fails closed when it errors; nil keeps Report.
	Refresh func(context.Context) (*round.Report, error)
	Host    HostOps
	Lease   LeaseOps
	// Adopted names the branches `rota worker adopt` took over. A merged
	// branch is offered for deletion only when it is one of these or leads with
	// an issue number under a roster agent (`<agent>/<n>-<slug>`, the shape a round cuts).
	Adopted map[string]bool
	// Roster is round.roster: the agent names a round cuts branches for. A
	// `<agent>/<n>-<slug>` branch is round-made only under one of them.
	Roster []string
	// SkillCache is the directory `rota skills get` extracts one tree per
	// binary version into, and SkillCacheKeep the running version's directory
	// name inside it. Other version trees are held while the repo's round
	// lease may be live. Empty SkillCache finds none.
	SkillCache     string
	SkillCacheKeep string
	// InstalledVersions reads the versions of the installed rota binaries,
	// whose trees are never listed: the running binary may be another build.
	// Nil or an error holds every other tree. It is read afresh before each
	// removal.
	InstalledVersions func(context.Context) ([]string, error)
	// TempRoot is the project temp root; each direct child but .gitignore is a
	// candidate. Empty finds none.
	TempRoot string
	// SystemTemp is the OS temp dir; its leaked rota-smoke./rota-gate-/
	// rota-review- children are the systmp candidates. Empty finds none.
	SystemTemp string
	// ProcessUses lists the paths each live process uses (pidlive.ReadPathUses). Nil
	// or an error holds every tmp candidate: nothing can prove no process uses
	// it. Find reads it once; Apply reads it once more after the listing and
	// shares that read across removals within applyUsesMaxAge, re-reading for
	// an entry written since the read.
	ProcessUses func() ([]ProcUse, error)
	// CheapProcessUses says a ProcessUses read is cheap (/proc), so Apply reads
	// afresh before each removal: opening an old entry read-only leaves its
	// mtime alone, so only a fresh read sees the new use (#4594). Unset (lsof on
	// macOS), the shared read stands for applyUsesMaxAge and a process that
	// opens an old entry inside that window can lose it: the accepted race.
	CheapProcessUses bool
	// Procs answers for any process, also one the path table leaves out: the
	// parent's name, the ancestry walk and the descendant tree. Nil lists no
	// process candidate.
	Procs pidlive.Source
	// Self is the running rota's pid, never a candidate nor any of its
	// ancestors; 0 is os.Getpid().
	Self int
	// Signal sends sig to pid only while it is the process started at start,
	// answering syscall.ESRCH otherwise (pidlive.Signal); sig 0 asks whether it
	// still runs. Nil ends no process.
	Signal func(pid int, start uint64, sig syscall.Signal) error
	// Progress is told each slow step before Find or Apply takes it, and every
	// applyProgressEvery removals of Apply. Nil says nothing.
	Progress func(step string)
}

// applyProgressEvery is how many removals Apply makes between progress lines,
// so a long run on a large temp root shows it is alive. A var only for tests.
var applyProgressEvery = 100

// LeftoverAge is how long something a run left behind (a temp dir, a skill
// extraction) must sit untouched before reap offers it and doctor calls it
// leaked: a younger one may belong to a run still going.
const LeftoverAge = time.Hour

// ReviewWorkspacePrefix names the dirs `rota review prepare` makes in the system temp dir.
const ReviewWorkspacePrefix = rotatree.ReviewPrefix

// SmokePrefix and GatePrefix are the system temp dir prefixes test/runner.sh
// and test/gate.sh create; a test pins the scripts to them.
const (
	SmokePrefix = "rota-smoke."
	GatePrefix  = "rota-gate-tmp."
)

// Result is what Find and Apply report. Warnings are for the caller to print.
type Result struct {
	Candidates []Candidate
	Reaped     []string
	Failed     []Failure
	Warnings   []string
}

// checkout is one entry of `git worktree list`.
type checkout struct {
	path, branch, head   string
	prunable             string // git's reason, when isPrunable
	isPrunable, isLocked bool
}

type state struct {
	in         Input
	root       string
	hostOK     bool
	checkouts  []checkout
	hostUnits  map[string]bool   // units the terminal host servers run in, read once per scan
	checkedOut map[string]bool   // branches checked out in any worktree
	checkedAt  map[string]string // the path of that worktree
	live       *ownership
	warnings   []string
	// table is the shared read of the process table (sharedUses, removeUses);
	// nil until read.
	table *usesRead
	// installed is the one read of the installed binaries' versions.
	installedOnce sync.Once
	installed     []string
	installedErr  error
	// procEnded is how Apply's one pass over the process candidates ended
	// each, by ID (endProcesses).
	procEnded map[string]error
}

// A finder names the kind it discovers so Find can select sources before
// invoking them, and carries the remover that re-proves and removes one of
// that kind's candidates, so a kind's safety proof sits in one entry.
type finder struct {
	kind   string
	find   func(ctx context.Context, s *state) ([]Candidate, error)
	remove func(ctx context.Context, s *state, c Candidate) error
}

// finders is in removal order. Processes come first, so an orphan is ended
// before the worktree, tmp and systmp removals run in the directories it uses.
var finders = []finder{
	{KindProcess, findProcesses, removeProcess},
	{KindWorktree, findWorktrees, removeWorktree},
	{KindBranch, findBranches, removeBranch},
	{KindTab, findTabs, removeTab},
	{KindLease, findLeases, removeLease},
	{KindSkillCache, findSkillCache, removeSkillCache},
	{KindTmp, findTmp, removeTmp},
	{KindSysTmp, findSysTmp, removeSysTmp},
}

// findLeases lists the round lease when its holder is gone. A live, foreign
// or absent lease is never a candidate, and a lease is never Held: stale means
// nothing owns it.
func findLeases(ctx context.Context, s *state) ([]Candidate, error) {
	if s.in.Lease == nil {
		return nil, nil
	}
	l, st, err := s.in.Lease.ReadLease(ctx, s.in.Root)
	if err != nil {
		s.warn("round lease unavailable: %v; lease candidate skipped", err)
		return nil, nil
	}
	if st != roundlease.Stale {
		return nil, nil
	}
	who := "an unreadable lease file"
	if l.PID > 0 {
		who = fmt.Sprintf("pid %d (round %d, started %s)", l.PID, l.Round, l.StartedAt)
	}
	return []Candidate{{ID: KindLease + ":round", Kind: KindLease, Name: "round", Reason: "the round lease is held by " + who + ", which is gone"}}, nil
}

// skillTree reports whether name is a version tree that is not the running
// one: a directory directly under the cache whose name is not a temp extract.
func (s *state) skillTree(name string) bool {
	return name != "" && name != s.in.SkillCacheKeep && !strings.HasPrefix(name, ".") && filepath.Base(name) == name
}

// orphanExtract reports whether name is a `.extract-*` temp dir directly under
// the cache that nothing has touched for LeftoverAge, so its extraction died.
// A younger one may still be running and is left alone.
func (s *state) orphanExtract(name string) bool {
	if !strings.HasPrefix(name, skills.ExtractPrefix) || filepath.Base(name) != name {
		return false
	}
	fi, err := os.Lstat(filepath.Join(s.in.SkillCache, name))
	if err != nil || !fi.IsDir() {
		return false
	}
	return time.Since(fi.ModTime()) > LeftoverAge
}

// installedSkillCache says whether an installed binary uses the tree called
// name, and, when that cannot be told, why the tree is held.
func installedSkillCache(name string, versions []string, err error) (used bool, held string) {
	if err != nil {
		return false, "cannot tell which trees installed rota binaries use: " + err.Error()
	}
	return slices.ContainsFunc(versions, func(v string) bool { return skills.CacheOfVersion(name, v) }), ""
}

// installedVersions reads the installed binaries' versions once per state: a
// Find or an Apply. Apply builds a fresh state, so the read is still afresh
// against Find's, and its removals share one read instead of one per tree.
func (s *state) installedVersions(ctx context.Context) ([]string, error) {
	s.installedOnce.Do(func() {
		if s.in.InstalledVersions == nil {
			s.installedErr = fmt.Errorf("no reader for installed versions")
			return
		}
		s.installed, s.installedErr = s.in.InstalledVersions(ctx)
	})
	return s.installed, s.installedErr
}

// findSkillCache lists the extracted skill trees of other rota versions and
// the orphaned `.extract-*` dirs of killed extractions. The running version's
// tree is never listed, nor is an installed binary's, nor a younger dot
// directory (an extraction still running).
func findSkillCache(ctx context.Context, s *state) ([]Candidate, error) {
	if s.in.SkillCache == "" {
		return nil, nil
	}
	ents, err := os.ReadDir(s.in.SkillCache)
	if err != nil {
		if !os.IsNotExist(err) {
			s.warn("skills cache unreadable: %v; skill cache candidates skipped", err)
		}
		return nil, nil
	}
	var out []Candidate
	var lease string // heldSkillCache, read once for the whole tree
	leaseRead := false
	for _, e := range ents {
		switch {
		case e.IsDir() && s.skillTree(e.Name()):
			versions, err := s.installedVersions(ctx)
			used, held := installedSkillCache(e.Name(), versions, err)
			if used {
				continue
			}
			if !leaseRead {
				lease, leaseRead = s.heldSkillCache(ctx), true
			}
			if lease != "" {
				held = strings.Join(slices.DeleteFunc([]string{held, lease}, func(h string) bool { return h == "" }), "; ")
			}
			out = append(out, Candidate{ID: KindSkillCache + ":" + e.Name(), Kind: KindSkillCache, Name: e.Name(), Path: filepath.Join(s.in.SkillCache, e.Name()), Reason: "extracted skills of another rota version", Held: held})
		case s.orphanExtract(e.Name()):
			out = append(out, Candidate{ID: KindSkillCache + ":" + e.Name(), Kind: KindSkillCache, Name: e.Name(), Path: filepath.Join(s.in.SkillCache, e.Name()), Reason: "temp extract left by a killed `rota skills get`"})
		}
	}
	return out, nil
}

// heldSkillCache keeps absolute paths in a running round's briefs and loaded
// skills valid across a binary upgrade. The lease cannot tell which version
// the round loaded, so every other version is held. Nil Lease means no lease.
func (s *state) heldSkillCache(ctx context.Context) string {
	if s.in.Lease == nil {
		return ""
	}
	_, st, err := s.in.Lease.ReadLease(ctx, s.in.Root)
	if err != nil {
		return "round lease unavailable: " + err.Error()
	}
	if st == roundlease.None || st == roundlease.Stale {
		return ""
	}
	return "round lease may still reference extracted skills (" + string(st) + ")"
}

// Find lists the candidates of the wanted kinds (all when kinds is empty).
// It fails only when git does.
func Find(ctx context.Context, in Input, kinds []string) (Result, error) {
	s, err := newState(ctx, in)
	if err != nil {
		return Result{}, err
	}
	want := map[string]bool{}
	for _, k := range kinds {
		want[k] = true
	}
	var res Result
	for _, f := range finders {
		if len(want) != 0 && !want[f.kind] {
			continue
		}
		cs, err := f.find(ctx, s)
		if err != nil {
			return Result{}, err
		}
		res.Candidates = append(res.Candidates, cs...)
	}
	res.Warnings = s.warnings
	return res, nil
}

func newState(ctx context.Context, in Input) (*state, error) {
	s := &state{in: in, root: in.Root, checkedOut: map[string]bool{}, checkedAt: map[string]string{}}
	if real, err := filepath.EvalSymlinks(in.Root); err == nil {
		s.root = real
	}
	s.hostOK = in.hostAvailable()
	res, err := in.Git(ctx, s.root, "worktree", "list", "--porcelain")
	out, errOut, code := res.Stdout, res.Stderr, res.ExitCode
	if err != nil || code != 0 {
		return nil, &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: "git worktree list failed: " + strings.TrimSpace(errOut)}
	}
	for _, w := range git.ParseWorktrees(out) {
		c := checkout{path: filepath.Clean(w.Path), branch: w.Branch, head: w.Head, isLocked: w.Locked, isPrunable: w.Prunable, prunable: w.PrunableReason}
		s.checkouts = append(s.checkouts, c)
		if c.branch != "" {
			s.checkedOut[c.branch] = true
			s.checkedAt[c.branch] = c.path
		}
	}
	s.live = newOwnership(in.Report, in.Base, s.wtDir(), s.checkouts)
	return s, nil
}

func (in Input) hostAvailable() bool {
	// A nil report proves no live set, so it counts as an unreadable host.
	if in.Report == nil {
		return false
	}
	for _, u := range in.Report.Unavailable {
		if u == round.SourceHost {
			return false
		}
	}
	return true
}

func (s *state) warn(format string, a ...any) {
	s.warnings = append(s.warnings, fmt.Sprintf(format, a...))
}

func (s *state) wtDir() string { return filepath.Join(s.root, worker.WorktreeRoot) }

// scratchCheckout reports whether the checkout at path is a direct child of
// root's .worktrees/ directory, the only place reap lists checkouts from.
func scratchCheckout(root, path string) bool {
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	return filepath.Dir(filepath.Clean(path)) == filepath.Join(root, worker.WorktreeRoot)
}

// git is the probing convention: exit 0 and 1 both succeed (the exit code is
// the answer, as for merge-base --is-ancestor), and only exit >1 with stderr,
// or a run error, is an error. Use gitErr for a command that changes state.
func (s *state) git(ctx context.Context, dir string, args ...string) (string, int, error) {
	res, err := s.in.Git(ctx, dir, args...)
	out, errOut, code := res.Stdout, res.Stderr, res.ExitCode
	if err != nil {
		return "", 0, err
	}
	if code != 0 && strings.TrimSpace(errOut) != "" && code > 1 {
		return out, code, fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(errOut))
	}
	return out, code, nil
}

// refs are what a branch must be reachable from to count as merged: the base
// and, when it exists, origin/base. Either keeps the commits.
func (s *state) refs(ctx context.Context) []string {
	refs := []string{s.in.Base}
	if ref, ok := git.RemoteRef(ctx, s.in.Git, s.root, strutil.FirstNonEmpty(s.in.Remote, "origin"), s.in.Base); ok {
		refs = append(refs, ref)
	}
	return refs
}

// heldUnmerged returns "" when rev is proven merged, else why it is held.
// Anything git cannot answer is held.
func (s *state) heldUnmerged(ctx context.Context, dir, rev string) string {
	if s.in.Base == "" {
		return "no base branch to prove merged against"
	}
	for _, ref := range s.refs(ctx) {
		merged, err := git.IsAncestorWith(func(args ...string) (int, error) {
			_, code, err := s.git(ctx, dir, args...)
			return code, err
		}, rev, ref)
		if err != nil {
			return "cannot prove " + rev + " is merged: " + err.Error()
		}
		if merged {
			return ""
		}
	}
	out, code, err := s.git(ctx, dir, "rev-list", "--count", s.in.Base+".."+rev)
	if n, convErr := strconv.Atoi(strings.TrimSpace(out)); err == nil && code == 0 && convErr == nil {
		return fmt.Sprintf("%d commit(s) not on %s", n, s.in.Base)
	}
	return "commits not on " + s.in.Base
}

func (s *state) checkoutAt(path string) *checkout {
	for i := range s.checkouts {
		if s.checkouts[i].path == filepath.Clean(path) {
			return &s.checkouts[i]
		}
	}
	return nil
}

// heldWorktree reads current work-retention facts for discovery and removal.
// A prunable checkout has no working directory to inspect. On a branch the
// branch keeps its commits; detached, the HEAD git still reports may be their
// only reference, so it must be proven merged.
func (s *state) heldWorktree(ctx context.Context, c *checkout) string {
	if c.isPrunable {
		if c.branch != "" {
			return ""
		}
		return s.heldUnmerged(ctx, s.root, c.head)
	}
	st, code, err := s.git(ctx, c.path, "status", "--porcelain", "--ignored", "--untracked-files=all", "-z")
	if err != nil || code != 0 {
		return "git status failed"
	}
	var ignored []string
	for _, entry := range strings.Split(st, "\x00") {
		if entry == "" {
			continue
		}
		if !strings.HasPrefix(entry, "!! ") {
			return "uncommitted changes"
		}
		if file := entry[3:]; !initproj.IgnoredRuntimePath(file) {
			ignored = append(ignored, file)
		}
	}
	if hit, err := worker.NodeModulesPointer(s.root, c.path); err != nil {
		return "could not verify node_modules pointers: " + err.Error()
	} else if hit != "" {
		return worker.NodeModulesRefusal(c.path, hit)
	}
	if len(ignored) > 0 {
		reason := "ignored files (" + strconv.Quote(ignored[0])
		if len(ignored) > 1 {
			reason += fmt.Sprintf(", +%d more", len(ignored)-1)
		}
		return reason + ")"
	}
	return s.heldUnmerged(ctx, c.path, "HEAD")
}

func findWorktrees(ctx context.Context, s *state) ([]Candidate, error) {
	if !s.hostOK {
		s.warn("host unavailable: no agent can be matched by cwd, so no .worktrees/ checkout is listed")
		return nil, nil
	}
	var out []Candidate
	for i := range s.checkouts {
		c := &s.checkouts[i]
		if (s.in.PrunableOnly && !c.isPrunable) || !scratchCheckout(s.root, c.path) || s.live.Worktree(c) {
			continue
		}
		name := filepath.Base(c.path)
		cand := Candidate{ID: KindWorktree + ":" + name, Kind: KindWorktree, Name: name, Path: c.path}
		cand.Held = s.heldWorktree(ctx, c)
		cand.Prunable = c.isPrunable
		if c.isPrunable {
			cand.Reason = "git marks the checkout prunable: " + c.prunable
		} else {
			cand.Reason = "no live owner"
		}
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func findBranches(ctx context.Context, s *state) ([]Candidate, error) {
	list, _, err := s.git(ctx, s.root, "for-each-ref", "--format=%(refname:short)", "refs/heads/")
	if err != nil {
		return nil, &exitcode.Error{Exit: exitcode.ExitUnavailable, Message: err.Error()}
	}
	var out []Candidate
	for _, b := range strings.Fields(list) {
		if s.live.Branch(b) || !s.owned(b) {
			continue
		}
		if s.checkedOut[b] {
			// A released adopted slot keeps its checkout, which another tool
			// may keep outside .worktrees/ (where no worktree is listed). A
			// merged branch there is shown, held until the checkout goes.
			if at := s.checkedAt[b]; filepath.Dir(at) != s.wtDir() && at != s.root && s.heldUnmerged(ctx, s.root, b) == "" {
				out = append(out, Candidate{ID: KindBranch + ":" + b, Kind: KindBranch, Name: b,
					Reason: "merged into " + s.in.Base + ", held by a worktree outside .worktrees/",
					Held:   "checked out at " + at + "; remove that worktree first"})
			}
			continue
		}
		cand := Candidate{ID: KindBranch + ":" + b, Kind: KindBranch, Name: b, Reason: "checked out nowhere"}
		if h := s.heldUnmerged(ctx, s.root, b); h != "" {
			cand.Held = h
		} else {
			cand.Reason = "merged into " + s.in.Base + " and checked out nowhere"
		}
		out = append(out, cand)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// owned: whether a round or an adoption made branch b. A round cuts
// `<agent>/<n>-<slug>`; an adopted branch may be named anything, so the adopt
// record decides. An `issue-N` token in some other name is not enough.
func (s *state) owned(b string) bool {
	if s.in.Adopted[b] {
		return true
	}
	agent, _, _ := strings.Cut(b, "/")
	return worker.RoundBranch(b) && slices.Contains(s.in.Roster, agent)
}

// hostCandidates guards the tab kind: it needs a readable host.
func (s *state) hostCandidates() bool {
	if !s.hostOK {
		s.warn("host unavailable: tab candidates skipped")
		return false
	}
	return s.in.Host != nil
}

func findTabs(ctx context.Context, s *state) ([]Candidate, error) {
	if !s.hostCandidates() {
		return nil, nil
	}
	tabs, err := s.in.Host.Tabs(ctx)
	if err != nil {
		s.warn("tabs unavailable: %v; tab candidates skipped", err)
		return nil, nil
	}
	var out []Candidate
	for _, t := range tabs {
		if !s.live.Tab(t) {
			out = append(out, Candidate{ID: KindTab + ":" + t.ID, Kind: KindTab, Name: t.ID, Path: t.Cwds[0], Reason: "no agent runs in the tab"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// Apply removes every candidate without Held, leaving processes listed only
// unless Input.ApplyProcesses is set. A removal that fails is a
// Failure and the rest still run. Each removal re-proves its own safety
// first: a worktree or tab is re-checked against the live set so an
// agent that appeared since Find is never disturbed. Worktree retention is
// checked again, and git also refuses a dirty or locked worktree on its own.
// kinds selects which later kinds may be discovered again after a holder is
// removed; when omitted, only kinds present in cands are selected.
func Apply(ctx context.Context, in Input, cands []Candidate, kinds ...string) Result {
	var res Result
	if !in.ApplyProcesses {
		var selected []Candidate
		for _, c := range cands {
			if c.Kind != KindProcess {
				selected = append(selected, c)
			}
		}
		if len(selected) != len(cands) {
			res.Warnings = append(res.Warnings, "process candidates listed only; run rota reap --apply --kind process to end them")
		}
		cands = selected
	}
	var s *state
	var err error
	if in.Refresh != nil {
		// Agent liveness comes from the Report; re-read it so an agent that
		// appeared since Find is seen. An unreadable report proves nothing.
		var rep *round.Report
		if rep, err = in.Refresh(ctx); err == nil {
			in.Report = rep
		} else {
			err = fmt.Errorf("live set unreadable at apply time: %w", err)
		}
	}
	if err == nil {
		s, err = newState(ctx, in)
	}
	if err != nil {
		for _, c := range cands {
			if c.Held == "" {
				res.Failed = append(res.Failed, Failure{c.ID, err.Error()})
			}
		}
		return res
	}
	free := 0
	var procs []Candidate
	for _, c := range cands {
		if c.Held == "" {
			free++
			if c.Kind == KindProcess {
				procs = append(procs, c)
			}
		}
	}
	// The processes end in one pass, so N orphans wait out one grace period,
	// not N.
	if len(procs) > 0 {
		s.procEnded = s.endProcesses(procs)
	}
	for _, c := range cands {
		if c.Held != "" {
			continue
		}
		if err := s.remove(ctx, c); err != nil {
			res.Failed = append(res.Failed, Failure{c.ID, err.Error()})
		} else {
			res.Reaped = append(res.Reaped, c.ID)
			if n := len(res.Reaped); n%applyProgressEvery == 0 {
				s.progress(fmt.Sprintf("removed %d of %d candidates", n, free))
			}
		}
	}
	res.Warnings = append(res.Warnings, s.warnings...)
	recheckFreed(ctx, in, cands, kinds, &res)
	return res
}

// recheckFreed discovers what successful earlier removals released, without
// retrying failed removals or widening the caller's kind selection. Held is
// decided by Find again; the removers still re-prove every safety rule.
func recheckFreed(ctx context.Context, in Input, cands []Candidate, kinds []string, res *Result) {
	if len(kinds) == 0 {
		for _, c := range cands {
			kinds = append(kinds, c.Kind)
		}
	}
	freed := map[string]bool{}
	for _, id := range res.Reaped {
		kind, _, _ := strings.Cut(id, ":")
		switch kind {
		case KindProcess:
			freed[KindTmp], freed[KindSysTmp] = true, true
		case KindWorktree:
			freed[KindBranch], freed[KindTmp], freed[KindSysTmp] = true, true, true
		}
	}
	var later []string
	for _, kind := range Kinds {
		if freed[kind] && slices.Contains(kinds, kind) {
			later = append(later, kind)
		}
	}
	if len(later) == 0 {
		return
	}
	found, err := Find(ctx, in, later)
	if err != nil {
		res.Failed = append(res.Failed, Failure{"rediscovery", err.Error()})
		return
	}
	res.Warnings = append(res.Warnings, found.Warnings...)
	attempted := map[string]bool{}
	for _, c := range cands {
		if c.Held == "" {
			attempted[c.ID] = true
		}
	}
	found.Candidates = slices.DeleteFunc(found.Candidates, func(c Candidate) bool { return attempted[c.ID] })
	applied := Apply(ctx, in, found.Candidates)
	res.Reaped = append(res.Reaped, applied.Reaped...)
	res.Failed = append(res.Failed, applied.Failed...)
	res.Warnings = append(res.Warnings, applied.Warnings...)
}

// remove dispatches to the kind's registered remover.
func (s *state) remove(ctx context.Context, c Candidate) error {
	for _, f := range finders {
		if f.kind == c.Kind {
			return f.remove(ctx, s, c)
		}
	}
	return fmt.Errorf("unknown kind %s", c.Kind)
}

// removeWorktree re-proves ownership and work retention; git also refuses a
// dirty or locked checkout (no --force).
func removeWorktree(ctx context.Context, s *state, c Candidate) error {
	if !s.hostOK {
		return fmt.Errorf("host unavailable; %s left alone", c.Name)
	}
	co := s.checkoutAt(c.Path)
	if co == nil || filepath.Dir(co.path) != s.wtDir() {
		return fmt.Errorf("%s is not a .worktrees/ checkout", c.Path)
	}
	if s.in.PrunableOnly && !co.isPrunable {
		return fmt.Errorf("%s is no longer prunable; left alone", c.Name)
	}
	if s.live.Worktree(co) {
		return fmt.Errorf("%s has a live owner or is protected; left alone", c.Name)
	}
	if h := s.heldWorktree(ctx, co); h != "" {
		return fmt.Errorf("%s is held: %s; left alone", c.Name, h)
	}
	res, err := s.in.Git(ctx, s.root, "worktree", "remove", c.Path)
	errOut, code := res.Stderr, res.ExitCode
	return gitErr(errOut, code, err)
}

func removeBranch(ctx context.Context, s *state, c Candidate) error {
	if !s.owned(c.Name) {
		return fmt.Errorf("%s is not a round or adopted branch; left alone", c.Name)
	}
	if s.checkedOut[c.Name] || s.live.Branch(c.Name) {
		return fmt.Errorf("%s is checked out or protected", c.Name)
	}
	if h := s.heldUnmerged(ctx, s.root, c.Name); h != "" {
		return fmt.Errorf("no longer provably merged: %s", h)
	}
	res, err := s.in.Git(ctx, s.root, "branch", "-D", c.Name)
	errOut, code := res.Stderr, res.ExitCode
	return gitErr(errOut, code, err)
}

func removeTab(ctx context.Context, s *state, c Candidate) error {
	if !s.hostOK {
		return fmt.Errorf("host unavailable; %s left open", c.Name)
	}
	if s.in.Host == nil {
		return fmt.Errorf("no host")
	}
	tabs, err := s.in.Host.Tabs(ctx)
	if err != nil {
		return err
	}
	for _, t := range tabs {
		if t.ID == c.Name {
			if s.live.Tab(t) {
				return fmt.Errorf("an agent may be running in %s; left open", c.Name)
			}
			return s.in.Host.CloseTab(ctx, c.Name)
		}
	}
	return fmt.Errorf("tab %s is gone", c.Name)
}

func removeSkillCache(ctx context.Context, s *state, c Candidate) error {
	if s.in.SkillCache == "" || !(s.skillTree(c.Name) || s.orphanExtract(c.Name)) {
		return fmt.Errorf("%s is not a removable skills cache tree", c.Name)
	}
	if s.skillTree(c.Name) {
		if held := s.heldSkillCache(ctx); held != "" {
			return fmt.Errorf("%s is held: %s; left alone", c.Name, held)
		}
		versions, err := s.installedVersions(ctx)
		if used, held := installedSkillCache(c.Name, versions, err); used {
			return fmt.Errorf("an installed rota uses %s; left alone", c.Name)
		} else if held != "" {
			return fmt.Errorf("%s is held: %s; left alone", c.Name, held)
		}
	}
	return os.RemoveAll(filepath.Join(s.in.SkillCache, c.Name))
}

func removeLease(ctx context.Context, s *state, c Candidate) error {
	if s.in.Lease == nil {
		return fmt.Errorf("no lease access")
	}
	// ClearStaleLease re-proves staleness under the lease lock.
	_, cleared, err := s.in.Lease.ClearStaleLease(ctx, s.in.Root)
	if err == nil && !cleared {
		return fmt.Errorf("the lease is no longer stale; left alone")
	}
	return err
}

// gitErr is the mutation convention: any nonzero exit fails, carrying stderr.
// Use state.git for a probe whose exit code is an answer.
func gitErr(errOut string, code int, err error) error {
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}
