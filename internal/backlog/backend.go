package backlog

import (
	"context"
	"errors"
	"time"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/repos"

	"github.com/l4ci/rota/internal/config"
	ms "github.com/l4ci/rota/internal/milestone"
)

// Backend is the read side of a backlog, whichever store holds it.
type Backend interface {
	// Workflow is universal: every backend claims and sets state (file mode as
	// no-ops), so callers use it directly and never look it up.
	Workflow
	// Name is "file" or "issues". For display and config only: callers branch on
	// Capabilities, never on the name.
	Name() string
	// Capabilities says what the backend can do, so callers need not ask which
	// backend they hold.
	Capabilities() Capabilities
	// Get returns an item, open or closed/archived. The error wraps
	// ErrNotFound when the reference is unknown.
	Get(ref string) (*Item, error)
	// List returns the backlog's items with canonical IDs (contract rule 11):
	// open items first, in BACKLOG order (Bugs, Features, Tasks; issue mode sorts by
	// number within each type), then, when includeClosed,
	// the closed ones, newest first in every backend by Item.ClosedAt (file: ## Completed
	// and ARCHIVE.md, where a later line is newer on equal dates; issue: closed_at, then
	// number). Each Item is what Get(item.ID) returns. This is how callers enumerate; they
	// must not parse BACKLOG.md.
	List(includeClosed bool) ([]Item, error)
	// Rows lists the open items as the listing views read them, in section
	// order. A missing BACKLOG.md is an error wrapping ErrNotFound. This is how
	// views enumerate; they must not parse Markdown.
	Rows() ([]Row, error)
	// Detail returns the detail file, or the issue body without its fields
	// block. ok is false when there is none.
	Detail(ref string) (text string, ok bool, err error)

	// Create captures one item and returns its ID. Bad input wraps
	// ErrInvalid; a missing BACKLOG.md or section wraps ErrNotFound.
	Create(in CreateInput) (CreateResult, error)
	// SetField sets, replaces or clears one trailing field (milestone,
	// related, repos, subsystem, detail) on an open item. changed is false
	// when the stored value already matched. A closed item is a RefusedError
	// wrapping ErrClosed. Field names ignore case; values collapse whitespace
	// and strip control and format characters.
	// Invalid field names or milestone formats wrap ErrInvalid before item lookup;
	// non-empty milestones take valid, existing IDs. File mode accepts a comma
	// list; issue mode takes one ID. Detail pointers are file-only.
	SetField(ref, field, value string) (changed bool, err error)
	// Complete closes an item with a reason. changed is false when it is
	// already completed. A `done` close without proof is a RefusedError
	// wrapping ErrProofMissing.
	Complete(ref string, in CompleteInput) (changed bool, err error)
	// Reopen restores a completed item to its section. changed is false when
	// it is already active.
	Reopen(ref string) (changed bool, err error)
	// Ready lists what an item lacks to be startable; empty means ready.
	Ready(ref string) (reasons []string, err error)
	// Comments lists the item's comments, oldest first; kind "" lists all.
	Comments(ref, kind string) ([]Comment, error)
	// TrustedComments is Comments by the authors whose word counts (NoteTrust);
	// file mode's are the project's own files, so all of them.
	TrustedComments(ref, kind string) ([]Comment, error)
	// AddComment appends a comment. id is the tracker's comment ID, "" in
	// file mode.
	AddComment(ref, kind, text string) (id string, err error)
}

// Capabilities are the differences between backends that callers act on. Each
// field answers one question a caller asks, so none doubles for another.
type Capabilities struct {
	// IssueIDs: IDs are canonical issue numbers, Item.Number is set, and
	// "#N" in related lists spells another item. False: items are BACKLOG.md
	// bullets keyed by "B07", with Number 0 and the bullet in Item.Line.
	IssueIDs bool
	// ClaimWrites: Claim and Release write to the tracker (a claim comment),
	// so a successful claim changed state. False: they are no-ops.
	ClaimWrites bool
	// Forge: items carry tracker labels and open PRs a round can read. A round
	// still needs a configured forge client on top.
	Forge bool
	// Umbrella: items span several sub-repos, each Row names its owner.
	Umbrella bool
}

// issuesCapabilities is the single-repo issues backend; the umbrella adds
// Umbrella and the file backend has the zero Capabilities.
var issuesCapabilities = Capabilities{IssueIDs: true, ClaimWrites: true, Forge: true}

// ItemTrackerFor is be's ItemTracker: the one gate for callers that degrade
// without status and notes (no error, unlike ItemTrackerOf).
func ItemTrackerFor(be Backend) (ItemTracker, bool) {
	it, ok := be.(ItemTracker)
	return it, ok
}

// MilestoneStorer is a backend that owns a milestone store: the file backend
// and both issue backends.
type MilestoneStorer interface{ MilestoneStore() ms.Store }

// MilestoneStoreOf is be's milestone store; ok is false for a backend (or nil)
// that has none. No capability gates it: every real backend has a store.
func MilestoneStoreOf(be Backend) (ms.Store, bool) {
	s, ok := be.(MilestoneStorer)
	if !ok {
		return nil, false
	}
	return s.MilestoneStore(), true
}

// CapabilitiesFor is what Open's backend will report, from the loaded config
// alone, so a verb can refuse a mode before it builds a tracker. An umbrella
// adds Umbrella on top; the root decides that, not the config.
func CapabilitiesFor(cfg any) (Capabilities, error) {
	src, err := config.IssueSource(cfg)
	if err != nil {
		return Capabilities{}, err
	}
	return CapabilitiesForSource(src), nil
}

// CapabilitiesForSource is CapabilitiesFor for a caller that holds the
// resolved issues.source string; "" is the file source.
func CapabilitiesForSource(source string) Capabilities {
	if source == config.SourceFile || source == "" {
		return Capabilities{}
	}
	return issuesCapabilities
}

// ItemTrackerOf is ItemTrackerFor for the verbs that refuse without it. File mode has none: the
// error is the issue-only refusal (exit 4, backend) for the verb named by what,
// with hint saying where file mode keeps that state.
func ItemTrackerOf(be Backend, what, hint string) (ItemTracker, error) {
	it, ok := ItemTrackerFor(be)
	if !ok {
		return nil, fileIssueOnly(what, hint)
	}
	return it, nil
}

// RefactorCounter is the since-refactor counter the file backend keeps in
// BACKLOG.md; the issue backends count from the tracker instead.
type RefactorCounter interface {
	RefactorAge() (features, bugs any, err error)
	RefactorReset() (changed bool, err error)
}

// RefactorOf resolves the backend's counter; ok is false when it has none.
func RefactorOf(be Backend) (RefactorCounter, bool) {
	rc, ok := be.(RefactorCounter)
	return rc, ok
}

// FileOps are the verbs only the file backend has. Callers reach them with
// `ops, ok := be.(backlog.FileOps)`; issue and umbrella backends do not satisfy it.
type FileOps interface {
	NextID(kind string) (string, error)
	Append(sec, line string) error
	Remove(ids []string, scrubArchive, apply bool) (RmResult, error)
	Drift(targets []Target) ([]DriftItem, []SymbolDrift, error)
	BackfillSince(head string) (stamped int, err error)
	Archive(days int, today time.Time) (moved int, err error)
	// SyncMilestones regenerates every milestone file's Items section and
	// lists the milestone IDs whose section had drifted.
	SyncMilestones() ([]string, error)
}

// SubRepoScoped is implemented by the umbrella backend: SubRepo is the
// sub-repo its items resolve in (--repo, else the working directory's), "" when none.
type SubRepoScoped interface {
	SubRepo() string
}

// Options configure Open.
type Options struct {
	// Git resolves the working directory; nil uses git.Exec.
	Git git.Runner
	// Scope narrows an umbrella's reads and bare references to one sub-repo.
	Scope string
	// Cwd is the working directory; an umbrella derives its CwdRepo from it.
	Cwd string
	// NewTracker builds the tracker for the project root (issues) or one
	// sub-repo directory (umbrella). It is not called in file mode.
	NewTracker func(ctx context.Context, dir string) (Tracker, error)
	// NewForge builds the forge of the same directory, for a tracker without
	// pull requests of its own. It is called when a verb first needs a PR.
	NewForge func(ctx context.Context, dir string) (PRForge, error)
	// CountProof counts the proof rows in an item's text. The row format
	// belongs to the proof package, which imports backlog, so the caller
	// injects it; a backend without it refuses to complete an item as done.
	CountProof func(text string) int
	// LookupProof reads the latest result for a mark; injected to avoid a proof/backlog cycle.
	LookupProof func(text, sha, check string) (string, bool)
	// NoteLimit is the ROTA_NOTE_LIMIT value; see Issues.NoteLimit.
	NoteLimit string
	// Today is the day clock of the file backend's dated rows and of milestone
	// created dates; nil is time.Now.
	Today func() time.Time
	// Warn receives the backend's notices (post-write failures, duplicate
	// tracking issues); nil drops them.
	Warn func(string)
}

// Open returns the backend selected by issues.source in cfg, the loaded
// config, for the project rooted at root (the directory holding .rota/):
// the file backend, the issues backend, or, when .rota/repos.json registers
// sub-repos under issue mode, the umbrella. ctx, scope and cwd are set on the
// result.
func Open(ctx context.Context, root string, cfg any, opts Options) (Backend, error) {
	caps, err := CapabilitiesFor(cfg)
	if err != nil {
		return nil, err
	}
	if !caps.IssueIDs {
		return &File{Root: root, CountProof: opts.CountProof, Today: opts.Today, Warn: opts.Warn}, nil
	}
	if opts.NewTracker == nil {
		return nil, errors.New("issues.source needs a tracker")
	}
	if repos.Umbrella(root) {
		u := NewUmbrella(root, cfg, func(dir string) (Tracker, error) { return opts.NewTracker(ctx, dir) })
		if opts.NewForge != nil {
			u.NewForge = func(dir string) (PRForge, error) { return opts.NewForge(ctx, dir) }
		}
		u.Ctx = ctx
		u.CountProof = opts.CountProof
		u.LookupProof = opts.LookupProof
		u.NoteLimit = opts.NoteLimit
		u.Today = opts.Today
		u.Warn = opts.Warn
		u.Scope = opts.Scope
		if opts.Cwd != "" {
			u.CwdRepo = CwdSubRepo(opts.Git, opts.Cwd, u.Repos)
		}
		return u, nil
	}
	tr, err := opts.NewTracker(ctx, root)
	if err != nil {
		return nil, err
	}
	b := &Issues{Cfg: cfg, Tracker: tr, Ctx: ctx, CountProof: opts.CountProof, LookupProof: opts.LookupProof, NoteLimit: opts.NoteLimit, Today: opts.Today, Warn: opts.Warn}
	if opts.NewForge != nil {
		b.NewForge = func() (PRForge, error) { return opts.NewForge(ctx, root) }
	}
	return b, nil
}

var (
	_ Backend       = (*File)(nil)
	_ Backend       = (*Issues)(nil)
	_ FileOps       = (*File)(nil)
	_ SubRepoScoped = (*Umbrella)(nil)
)
