package skills

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/strutil"
)

// Agents and scopes, as the verbs spell them.
const (
	Claude  = "claude"
	Codex   = "codex"
	User    = "user"
	Project = "project"
)

// ManifestName sits at the top of every root.
const ManifestName = ".rota-manifest.json"

// File statuses (the contract's file states).
const (
	Created   = "created"
	Updated   = "updated"
	Unchanged = "unchanged"
	Removed   = "removed"
	Replaced  = "replaced"
	Edited    = blockedby.Edited
	Unmanaged = blockedby.Unmanaged
)

// Install modes, as the manifest records them. A manifest without a mode is full.
const (
	ModeStub = "stub"
	ModeFull = "full"
)

// ErrNoProject: --scope project outside a git work tree.
var ErrNoProject = errors.New("not inside a git work tree")

// Root is one directory skills are installed into.
type Root struct {
	Path  string `json:"root"`
	Agent string `json:"agent"`
	Scope string `json:"scope"`
	// Plugin marks a rota Claude Code plugin install (read only: no manifest).
	Plugin bool `json:"plugin,omitempty"`
}

// ErrNoHome: a user root was asked for but neither HOME nor CLAUDE_CONFIG_DIR
// says where it lives.
var ErrNoHome = errors.New("cannot find the home directory (HOME is unset)")

// ClaudeDir is the Claude Code config directory: $CLAUDE_CONFIG_DIR (read
// through getenv) when set, else <home>/.claude; "" when neither is known.
func ClaudeDir(getenv func(string) string, home string) string {
	if d := getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// InstalledRoots lists the skill roots rota may have installed into, most
// specific first: the project's Claude then Codex roots (when top, the project
// root, is set), then the user's Claude roots (one per claudeDirs entry, the
// same list the install verbs use) and Codex root. A root whose base is
// unknown is left out.
func InstalledRoots(home string, claudeDirs []string, top string) []string {
	var out []string
	for _, c := range []struct{ scope, agent string }{{Project, ""}, {User, Claude}, {User, Codex}} {
		if c.scope == Project && top == "" {
			continue
		}
		rs, err := Roots(c.scope, c.agent, home, claudeDirs, top)
		if err != nil {
			continue
		}
		for _, r := range rs {
			out = append(out, r.Path)
		}
	}
	return out
}

// Roots lists the roots for a scope ("" for both) and agent ("" or "all" for
// both): the one place skill root paths are spelled. The user Claude root is
// <dir>/skills for each of claudeDirs, in order (the current config dir plus
// any account dirs), the user Codex root <home>/.agents/skills, the project
// roots <top>/.claude/skills and <top>/.agents/skills. top is the git
// toplevel, "" outside a work tree: project roots are then skipped for scope
// "" and an error for scope "project". A user root whose base is unknown (no
// claudeDirs for Claude, no home for Codex) is ErrNoHome, unless agent is "all"
// and only the Codex base is unknown: then the Codex root is left out.
func Roots(scope, agent, home string, claudeDirs []string, top string) ([]Root, error) {
	var out []Root
	for _, sc := range []string{User, Project} {
		if scope != "" && scope != sc {
			continue
		}
		if sc == Project && top == "" {
			if scope == Project {
				return nil, ErrNoProject
			}
			continue
		}
		for _, ag := range []struct{ name, dir string }{{Claude, ".claude"}, {Codex, ".agents"}} {
			if agent != "" && agent != "all" && agent != ag.name {
				continue
			}
			// A Codex user root with no known base is skipped while Claude's
			// roots stand, so "all" degrades per agent; status reports it.
			if ag.name == Codex && sc == User && codexSkipped(scope, agent, home, claudeDirs) {
				continue
			}
			var paths []string
			switch {
			case sc == Project:
				paths = []string{filepath.Join(top, ag.dir, "skills")}
			case ag.name == Claude && len(claudeDirs) > 0:
				for _, d := range claudeDirs {
					paths = append(paths, filepath.Join(d, "skills"))
				}
			case ag.name == Codex && home != "":
				paths = []string{filepath.Join(home, ag.dir, "skills")}
			default:
				return nil, ErrNoHome
			}
			for _, p := range paths {
				out = append(out, Root{Path: p, Agent: ag.name, Scope: sc})
			}
		}
	}
	return out, nil
}

// codexSkipped says Roots leaves out the Codex user root for these inputs:
// home is unknown, the agent filter is "" or "all", the scope reaches user
// roots, and Claude's user roots still stand.
func codexSkipped(scope, agent, home string, claudeDirs []string) bool {
	return home == "" && (agent == "" || agent == "all") && (scope == "" || scope == User) && len(claudeDirs) > 0
}

// Unavailable is an agent whose user root Roots left out, and why.
type Unavailable struct {
	Agent  string
	Reason string
}

// UnavailableAgents names the agents Roots leaves out for the same inputs, so
// root verbs can report them; nil when every asked-for agent has its roots.
func UnavailableAgents(scope, agent, home string, claudeDirs []string) []Unavailable {
	if codexSkipped(scope, agent, home, claudeDirs) {
		return []Unavailable{{Agent: Codex, Reason: "HOME unset, so no Codex user root"}}
	}
	return nil
}

// ManifestSchema is the version of the manifest file format.
const ManifestSchema = 1

// Manifest is <root>/.rota-manifest.json: exactly what rota wrote.
type Manifest struct {
	Schema  int               `json:"schema"`
	Version string            `json:"version"`
	Digest  string            `json:"digest"`
	Agent   string            `json:"agent"`
	Files   map[string]string `json:"files"`
	Mode    string            `json:"mode,omitempty"`
}

func manifestPath(root string) string { return filepath.Join(root, ManifestName) }

// ErrCorruptManifest marks a manifest that exists but cannot be trusted: it
// does not parse or records another schema. It is not absence: callers that
// act on what the manifest lists must refuse instead of treating it as empty.
var ErrCorruptManifest = errors.New("skills manifest is corrupt")

// ReadManifest loads a root's manifest. found is false with no error when
// there is none; a manifest that does not parse or records another schema is
// an error wrapping ErrCorruptManifest. Other read failures are returned as is.
// Install tolerates read errors for repair; Update, Uninstall and Status refuse
// them. Missing manifests are not corruption.
func ReadManifest(root string) (m Manifest, found bool, err error) {
	m, found, err = fsio.ReadJSON[Manifest](manifestPath(root))
	if errors.Is(err, fsio.ErrUnreadable) {
		return Manifest{}, false, fmt.Errorf("%w: %v", ErrCorruptManifest, err)
	}
	if err != nil || !found {
		return Manifest{}, false, err
	}
	if m.Schema != ManifestSchema {
		return Manifest{}, false, fmt.Errorf("%w: %s: schema %d, want %d", ErrCorruptManifest, manifestPath(root), m.Schema, ManifestSchema)
	}
	files := map[string]string{}
	for k, h := range m.Files {
		// A key must stay inside the root and start in a rota-* skill directory.
		if filepath.IsLocal(filepath.FromSlash(k)) && strings.HasPrefix(k, "rota-") && strings.Contains(k, "/") {
			files[k] = h
		}
	}
	m.Files = files
	return m, true, nil
}

// unsafe is whether a directory between root and the file p is a symlink, so
// that touching p would reach outside what rota installed.
func unsafe(root, p string) bool {
	// Keep the parent spelling: cleaning it could erase a symlink before "..".
	parent := p[:max(0, strings.LastIndex(p, "/"))]
	link, _ := fsio.SymlinkIn(root, parent)
	return link != ""
}

// readState fills the disk side of st for path p under root: Unsafe first, and
// the file is hashed only when it is safe, so a path under a symlinked
// directory is never read through. unsafeDir forces Unsafe (a skill directory
// the plan will not write through). It is the one owner of the ordering
// classify depends on; install, uninstall and status all go through it.
func readState(root, p string, st pathState, unsafeDir bool) (pathState, error) {
	st.Unsafe = unsafeDir || unsafe(root, p)
	if st.Unsafe {
		return st, nil
	}
	var err error
	st.Have, err = diskHash(filepath.Join(root, filepath.FromSlash(p)))
	return st, err
}

// HasManifest is whether the root was installed by rota.
func HasManifest(root string) bool {
	_, err := os.Stat(manifestPath(root))
	return err == nil
}

func writeManifest(root string, m Manifest) error {
	return fsio.WriteJSONAtomic(manifestPath(root), m)
}

// Options are the knobs of Install, Update and Uninstall.
type Options struct {
	Version   string // the binary's version, recorded in the manifest
	Overwrite bool   // replace edited and unmanaged paths
	Mode      string // ModeStub or ModeFull; "" keeps the recorded mode, or defaults to stub for a fresh root
}

// FileResult is one path and what happened to it.
type FileResult struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// RootResult is what an install or update did to one root.
type RootResult struct {
	Root
	Version string
	Digest  string
	Mode    string
	Files   []FileResult
	// Kept are the paths left alone, BlockedBy the reason: "edited" when any
	// path was edited, else "unmanaged".
	Kept      []string
	BlockedBy string
	Changed   bool
}

// diskHash is the sha256 of a regular file; "" when absent; "?" for anything
// else (a directory, a symlink), which never equals a recorded hash.
func diskHash(p string) (string, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !fi.Mode().IsRegular() {
		return "?", nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return hashBytes(b), nil
}

// Install writes the set into every root, creating them. With no o.Mode each root
// keeps its manifest's mode (full when it records none); a fresh root defaults to
// stub. An explicit o.Mode switches the root to the requested mode.
func (s *Set) Install(roots []Root, o Options) ([]RootResult, error) {
	out := make([]RootResult, 0, len(roots))
	for _, r := range roots {
		res, err := s.installRoot(r, o, o.Mode)
		if err != nil {
			return out, fmt.Errorf("%s: %w", r.Path, err)
		}
		out = append(out, res)
	}
	return out, nil
}

// Update is Install limited to the roots that already have a manifest. With no
// o.Mode each root keeps the mode its manifest records (full when it records none).
// Corrupt roots are refused without writing them; other roots still update.
// The returned error names every refused root alongside successful results.
func (s *Set) Update(roots []Root, o Options) ([]RootResult, error) {
	out := make([]RootResult, 0, len(roots))
	var refused []error
	for _, r := range roots {
		var res RootResult
		var found bool
		err := withLockedManifest(r.Path, false, true, func(m Manifest, installed bool) error {
			found = installed
			mode := o.Mode
			if mode == "" {
				mode = m.EffectiveMode()
			}
			var err error
			res, err = s.installRootLocked(r, o, mode, m, installed)
			return err
		})
		if err != nil {
			err = fmt.Errorf("%s: %w", r.Path, err)
			if !errors.Is(err, ErrCorruptManifest) {
				return out, errors.Join(append(refused, err)...)
			}
			refused = append(refused, err)
			continue
		}
		if found {
			out = append(out, res)
		}
	}
	return out, errors.Join(refused...)
}

// EffectiveMode is the mode a manifest records; one that records none is full.
func (m Manifest) EffectiveMode() string {
	if m.Mode == ModeStub {
		return ModeStub
	}
	return ModeFull
}

// withLockedManifest reads once under the same lock as apply's writes.
// repair treats a failed manifest read as absent (Install's recovery path).
// requireInstalled skips missing roots before locking, and again if an
// Uninstall removed the manifest while this call waited for the lock.
func withLockedManifest(root string, repair, requireInstalled bool, apply func(Manifest, bool) error) error {
	if requireInstalled {
		// Only a truly absent manifest is skipped; an unavailable one is a failure.
		if _, err := os.Stat(manifestPath(root)); errors.Is(err, fs.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
	}
	return fsio.Locked(manifestPath(root), fsio.LockTimeout, func() error {
		m, found, err := ReadManifest(root)
		if err != nil {
			if !repair {
				return err
			}
			m, found = Manifest{}, false
		}
		if requireInstalled && !found {
			return nil
		}
		return apply(m, found)
	})
}

func (full *Set) installRoot(r Root, o Options, mode string) (RootResult, error) {
	var res RootResult
	err := withLockedManifest(r.Path, true, false, func(old Manifest, hadManifest bool) error {
		if mode == "" {
			mode = ModeStub
			if hadManifest {
				mode = old.EffectiveMode()
			}
		}
		var err error
		res, err = full.installRootLocked(r, o, mode, old, hadManifest)
		return err
	})
	return res, err
}

// installRootLocked plans and writes against a manifest read under the root lock.
func (full *Set) installRootLocked(r Root, o Options, mode string, old Manifest, hadManifest bool) (RootResult, error) {
	s := full
	if mode == ModeStub {
		var err error
		if s, err = full.Stubbed(); err != nil {
			return RootResult{}, err
		}
	}
	res := RootResult{Root: r, Version: o.Version, Digest: s.digest, Mode: mode}
	if !hadManifest {
		old = Manifest{Files: map[string]string{}}
	}
	plan, err := s.planRoot(r, o, old)
	if err != nil {
		return res, err
	}
	err = s.applyPlan(r, o, mode, old, hadManifest, plan, &res)
	return res, err
}

// step is one path of an install plan and what to do about it.
type step struct {
	path string
	dec  decision
	st   pathState
}

// rootPlan is what an install will do to a root: the legacy symlinked skill
// directories to replace, then one step per path of the set, then one per path
// the manifest lists that the set no longer has.
type rootPlan struct {
	links []string
	steps []step
}

// planRoot reads the root and decides every path; it writes nothing.
func (s *Set) planRoot(r Root, o Options, old Manifest) (rootPlan, error) {
	var plan rootPlan
	// A skill directory that is a symlink: the legacy `rota init --codex`
	// link holds no user content and is replaced; any other symlink is
	// not ours to write through.
	blocked, replaced := map[string]bool{}, map[string]bool{}
	for _, skill := range s.skills {
		dir := filepath.Join(r.Path, skill)
		fi, err := os.Lstat(dir)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if _, serr := os.Stat(filepath.Join(dir, "SKILL.md")); serr == nil || o.Overwrite {
			plan.links = append(plan.links, skill)
			replaced[skill] = true
			continue
		}
		blocked[skill] = true
	}

	// state reads one path. Under a replaced link the directory is gone by the
	// time the plan runs, so nothing is there.
	state := func(p string, st pathState) (pathState, error) {
		skill := strings.SplitN(p, "/", 2)[0]
		st.Recorded, st.Managed = old.Files[p]
		st.Overwrite = o.Overwrite
		if replaced[skill] {
			return st, nil
		}
		return readState(r.Path, p, st, blocked[skill])
	}

	for _, p := range s.paths {
		st, err := state(p, pathState{Want: hashBytes(s.files[p]), Wanted: true})
		if err != nil {
			return plan, err
		}
		plan.steps = append(plan.steps, step{p, classify(st), st})
	}

	// Manifest paths the new set no longer has.
	var gone []string
	for p := range old.Files {
		if _, ok := s.files[p]; !ok {
			gone = append(gone, p)
		}
	}
	sort.Strings(gone)
	for _, p := range gone {
		st, err := state(p, pathState{})
		if err != nil {
			return plan, err
		}
		plan.steps = append(plan.steps, step{p, classify(st), st})
	}
	return plan, nil
}

// applyPlan carries the plan out and writes the manifest, recording what it
// did in res.
func (s *Set) applyPlan(r Root, o Options, mode string, old Manifest, hadManifest bool, plan rootPlan, res *RootResult) error {
	next := map[string]string{}
	var removed []string
	record := func(p, st string) { res.Files = append(res.Files, FileResult{p, st}) }
	for _, skill := range plan.links {
		if err := os.Remove(filepath.Join(r.Path, skill)); err != nil {
			return err
		}
		record(skill, Replaced)
		res.Changed = true
	}
	for _, sp := range plan.steps {
		p, abs := sp.path, filepath.Join(r.Path, filepath.FromSlash(sp.path))
		switch sp.dec.Action {
		case actCreate, actUpdate, actReplace:
			if sp.st.Have == "?" {
				if err := os.Remove(abs); err != nil {
					return err
				}
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o777); err != nil {
				return err
			}
			if err := fsio.WriteFileAtomic(abs, s.files[p]); err != nil {
				return err
			}
			next[p] = sp.st.Want
			record(p, sp.dec.Status)
			res.Changed = true
		case actAdopt:
			next[p] = sp.st.Want
			record(p, sp.dec.Status)
		case actKeep:
			record(p, sp.dec.Status)
			res.Kept = append(res.Kept, p)
			if res.BlockedBy == "" || sp.dec.Status == Edited {
				res.BlockedBy = sp.dec.Status
			}
			if sp.dec.Retain {
				next[p] = sp.st.Recorded
			}
		case actRemove:
			if err := os.Remove(abs); err != nil {
				return err
			}
			removed = append(removed, p)
			record(p, sp.dec.Status)
			res.Changed = true
		}
	}
	PruneEmpty(r.Path, removed)

	m := Manifest{Schema: ManifestSchema, Version: o.Version, Digest: s.digest, Agent: r.Agent, Files: next, Mode: mode}
	if !hadManifest || !sameManifest(old, m) {
		if err := writeManifest(r.Path, m); err != nil {
			return err
		}
		res.Changed = true
	}
	return nil
}

func sameManifest(a, b Manifest) bool {
	if a.Version != b.Version || a.Digest != b.Digest || a.Agent != b.Agent || a.EffectiveMode() != b.EffectiveMode() || len(a.Files) != len(b.Files) {
		return false
	}
	for p, h := range a.Files {
		if b.Files[p] != h {
			return false
		}
	}
	return true
}

// PruneEmpty removes the directories a removed file left empty, up to root.
func PruneEmpty(root string, removed []string) {
	for _, p := range removed {
		dir := filepath.Dir(filepath.Join(root, filepath.FromSlash(p)))
		for dir != root && strings.HasPrefix(dir, root) {
			if os.Remove(dir) != nil {
				break
			}
			dir = filepath.Dir(dir)
		}
	}
}

// UninstallResult is what an uninstall did to one root.
type UninstallResult struct {
	Root
	Installed bool // the root had a manifest; false roots are skipped
	Removed   []string
	Kept      []string
	Changed   bool
}

// Uninstall removes what the manifest of each root lists and the hash still
// matches (every listed path with Overwrite), then empty directories, then the
// manifest. Edited paths are kept and stay in the manifest. Paths rota did not
// write are never touched.
func Uninstall(roots []Root, o Options) ([]UninstallResult, error) {
	out := make([]UninstallResult, 0, len(roots))
	for _, r := range roots {
		res := UninstallResult{Root: r, Removed: []string{}, Kept: []string{}}
		err := withLockedManifest(r.Path, false, true, func(m Manifest, _ bool) error {
			res.Installed = true
			paths := strutil.SortedKeys(m.Files)
			for _, p := range paths {
				st, err := readState(r.Path, p, pathState{Recorded: m.Files[p], Managed: true, Overwrite: o.Overwrite}, false)
				if err != nil {
					return err
				}
				switch classify(st).Action {
				case actForget:
					delete(m.Files, p)
				case actRemove:
					if err := os.Remove(filepath.Join(r.Path, filepath.FromSlash(p))); err != nil {
						return err
					}
					delete(m.Files, p)
					res.Removed = append(res.Removed, p)
				default:
					res.Kept = append(res.Kept, p)
				}
			}
			PruneEmpty(r.Path, res.Removed)
			res.Changed = len(res.Removed) > 0
			if len(res.Kept) == 0 {
				res.Changed = true
				// Keep the sidecar: removing a held lock lets a newcomer lock
				// another inode before this critical section has finished.
				return os.Remove(manifestPath(r.Path))
			}
			return writeManifest(r.Path, m)
		})
		if err != nil {
			return out, fmt.Errorf("%s: %w", r.Path, err)
		}
		out = append(out, res)
	}
	return out, nil
}

// RootStatus is the state of one root.
type RootStatus struct {
	Root
	Installed bool
	Version   string
	Digest    string
	Current   bool
	Edited    []string
	Missing   []string
	// Unmanaged are wanted paths the manifest does not list and install would
	// keep: a file of someone else's stands where rota's belongs.
	Unmanaged []string
	// Mode is the root's recorded install mode. For a stub root Current is
	// judged against the stub digest and Changed names what differs: skills
	// added, removed or whose stub changed, as "<skill> (<what>)".
	Mode    string
	Changed []string
	// Want is the digest an installed root is judged against: the stub
	// digest for a stub root, the full digest otherwise.
	Want string
}

// Damaged says the root is installed but out of step with the binary: another
// digest, files missing, edited or unmanaged. A stub root's Current already
// judges against the stub digest.
func (r RootStatus) Damaged() bool {
	return !r.Current || len(r.Edited) > 0 || len(r.Missing) > 0 || len(r.Unmanaged) > 0
}

// NeedsUpdate says `rota skills update` has work: some installed root is
// damaged or not a stub install, or nothing is installed yet.
func (r Report) NeedsUpdate() bool {
	installed := 0
	for _, st := range r.Roots {
		if !st.Installed {
			continue
		}
		installed++
		if st.Plugin {
			continue
		}
		if st.Mode != ModeStub || st.Damaged() {
			return true
		}
	}
	return installed == 0
}

// Report is Status: the binary's version and digest, and each root.
type Report struct {
	Version string
	Digest  string
	// StubDigest is the digest stub roots are compared against.
	StubDigest string
	Roots      []RootStatus
	// Warnings are problems reading plugin state that do not fail a root.
	Warnings []string
	// Unavailable are the agents whose user root was left out of roots.
	Unavailable []Unavailable
}

// Status reads the roots; it writes nothing. unavailable is what
// UnavailableAgents said for the inputs roots came from.
func (s *Set) Status(roots []Root, unavailable []Unavailable, version string) (Report, error) {
	rep := Report{Version: version, Digest: s.digest, Unavailable: unavailable}
	stub, stubErr := s.Stubbed()
	if stubErr == nil {
		rep.StubDigest = stub.digest
	}
	for _, r := range roots {
		st := RootStatus{Root: r, Edited: []string{}, Missing: []string{}, Unmanaged: []string{}}
		if r.Plugin {
			s.pluginStatus(&st)
			rep.Roots = append(rep.Roots, st)
			continue
		}
		m, ok, err := ReadManifest(r.Path)
		if err != nil {
			return rep, fmt.Errorf("%s: %w", r.Path, err)
		}
		if ok {
			st.Installed, st.Version, st.Digest, st.Mode = true, m.Version, m.Digest, m.EffectiveMode()
			st.Current, st.Want = m.Digest == s.digest, s.digest
			// want is the set install would write for this root's mode, so
			// Status reads the paths through the plan install runs.
			want := s
			if st.Mode == ModeStub {
				if stubErr != nil {
					return rep, stubErr
				}
				st.Current, st.Want = m.Digest == stub.digest, stub.digest
				st.Changed = stubChanges(m.Files, stub)
				want = stub
			}
			plan, err := want.planRoot(r, Options{}, m)
			if err != nil {
				return rep, err
			}
			for _, sp := range plan.steps {
				switch act := sp.dec.Action; {
				case !sp.st.Managed:
					// A path the manifest never listed matters only when
					// install would leave someone else's file there.
					if act == actKeep {
						st.Unmanaged = append(st.Unmanaged, sp.path)
					}
				case act == actForget || act == actCreate:
					st.Missing = append(st.Missing, sp.path)
				case act == actKeep:
					st.Edited = append(st.Edited, sp.path)
				}
			}
			sort.Strings(st.Edited)
			sort.Strings(st.Missing)
			sort.Strings(st.Unmanaged)
		}
		rep.Roots = append(rep.Roots, st)
	}
	return rep, nil
}

// stubChanges names the skills whose stub differs between what a manifest
// recorded and the stub set now: added, removed, or changed (a SKILL.md stub,
// whose frontmatter or body template moved), or an agent policy added, removed
// or changed. Sorted by skill.
func stubChanges(recorded map[string]string, stub *Set) []string {
	what := map[string]string{}
	for _, p := range stub.paths {
		skill, _, _ := strings.Cut(p, "/")
		have, ok := recorded[p]
		switch {
		case !ok && p == skill+"/SKILL.md":
			what[skill] = "added"
		case !ok && what[skill] == "":
			what[skill] = "agent policy added"
		case ok && have != hashBytes(stub.files[p]) && what[skill] == "":
			// The manifest keeps only a hash per file, so the old frontmatter
			// is gone: name what is known, not a guessed cause (the stub body
			// template moves too).
			what[skill] = "stub changed"
			if p != skill+"/SKILL.md" {
				what[skill] = "agent policy changed"
			}
		}
	}
	for p := range recorded {
		skill, _, _ := strings.Cut(p, "/")
		if _, ok := stub.files[p]; ok {
			continue
		}
		switch {
		case p == skill+"/SKILL.md":
			what[skill] = "removed"
		case what[skill] == "":
			what[skill] = "agent policy removed"
		}
	}
	var out []string
	for skill, w := range what {
		out = append(out, skill+" ("+w+")")
	}
	sort.Strings(out)
	return out
}
