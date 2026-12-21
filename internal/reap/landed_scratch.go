package reap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"

	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

// CleanupLandedScratch is intentionally separate from branch cleanup: a squash
// landing can retire disposable scratch while the unmerged topic stays held.
// The age exception applies only to explicit, confirmed ownership.
// Ordinary reap retains its minimum age, and no worktree is ever removed here.
func CleanupLandedScratch(ctx context.Context, in Input, req postgate.CleanupRequest) postgate.CleanupResult {
	out := postgate.CleanupResult{Request: req}
	self := rotatree.ScratchOwner{Round: req.Round, Slot: req.Slot, Attempt: req.Attempt, Issue: req.Issue, Branch: req.Branch, PR: req.PR, Head: req.Head}
	if !self.Valid() || self.PR == "" || self.Head == "" || req.Base == "" || req.MergeCommit == "" {
		return out
	}
	owners := req.LandedOwners
	if len(owners) == 0 {
		owners = []rotatree.ScratchOwner{self}
	}
	seen := map[rotatree.ScratchOwner]bool{}
	for _, o := range owners {
		if !o.Valid() || o.PR == "" || o.Head == "" || seen[o] {
			out.Holds = append(out.Holds, "ambiguous confirmed scratch owners")
			return out
		}
		seen[o] = true
	}
	if !seen[self] {
		out.Holds = append(out.Holds, "scratch owner not confirmed")
		return out
	}
	if in.TempRoot == "" {
		return out
	}
	if err := scratchRoot(in.TempRoot); err != nil {
		out.Warnings = append(out.Warnings, err.Error())
		return out
	}
	paths, err := scratchPaths(in.TempRoot, self.Slot)
	if err != nil {
		out.Warnings = append(out.Warnings, err.Error())
		return out
	}
	for _, path := range paths {
		rec, before, marker, err := readScratch(in.TempRoot, path, self, owners)
		if os.IsNotExist(err) {
			continue
		} // legacy/unmarked directories carry no authority
		if err != nil {
			out.Holds = append(out.Holds, path+": "+err.Error())
			continue
		}
		relevant, complete := scratchMatches(rec, self, owners)
		if !relevant {
			continue
		}
		hold := func(why string) { out.Holds = append(out.Holds, path+": "+why) }
		if !complete {
			hold("not every scratch owner has a matching confirmed landing")
			continue
		}
		if in.Refresh == nil {
			hold("fresh live set unavailable")
			continue
		}
		rep, err := in.Refresh(ctx)
		if err != nil {
			hold("live set unreadable: " + err.Error())
			continue
		}
		if rec.Kind == "worker" && slotMayUseScratch(in.Root, rep, self) {
			hold("worker session may still use its TMPDIR")
			continue
		}
		fresh := in
		fresh.Report = rep
		s, err := newState(ctx, fresh)
		if err != nil {
			hold(err.Error())
			continue
		}
		if !s.hostOK {
			hold("host unavailable")
			continue
		}
		if in.ProcessUses == nil {
			hold("process ownership unavailable")
			continue
		}
		// Always read afresh, even on hosts where ordinary reap shares a costly read.
		uses, usesErr := in.ProcessUses()
		if why := s.heldTmpOwners(path, uses, usesErr); why != "" {
			hold(why)
			continue
		}
		// The process read can be slow; re-read host and checkout protections
		// after it, then verify the exact same filesystem evidence.
		rep, err = in.Refresh(ctx)
		if err != nil {
			hold("live set unreadable before removal: " + err.Error())
			continue
		}
		if rec.Kind == "worker" && slotMayUseScratch(in.Root, rep, self) {
			hold("worker session may still use its TMPDIR")
			continue
		}
		fresh.Report = rep
		s, err = newState(ctx, fresh)
		if err != nil {
			hold(err.Error())
			continue
		}
		if !s.hostOK {
			hold("host unavailable before removal")
			continue
		}
		if why := s.heldTmpOwners(path, uses, usesErr); why != "" {
			hold(why)
			continue
		}
		// A reader can open a file without changing its metadata during the
		// host refresh. Process inspection itself can be slow, so keep the
		// checkout and filesystem identity checks after it.
		uses, usesErr = in.ProcessUses()
		s, err = newState(ctx, fresh)
		if err != nil {
			hold(err.Error())
			continue
		}
		if why := s.heldTmpOwners(path, uses, usesErr); why != "" {
			hold(why)
			continue
		}
		afterRec, after, afterMarker, err := readScratch(in.TempRoot, path, self, owners)
		if err != nil || !reflect.DeepEqual(rec, afterRec) || !bytes.Equal(marker, afterMarker) || !sameScratch(before, after) {
			hold("scratch ownership or files changed before removal")
			continue
		}
		var size int64
		for _, fi := range after {
			if fi.Mode().IsRegular() {
				size += fi.Size()
			}
		}
		if err := os.RemoveAll(path); err != nil {
			out.Warnings = append(out.Warnings, "could not remove "+path+": "+err.Error())
			continue
		}
		out.Removed = append(out.Removed, postgate.CleanupEntry{Kind: KindTmp, Name: path, Bytes: size})
	}
	return out
}

// A slot can acquire its next issue before dispatch kills the old session.
// lsof cannot prove which TMPDIR a surviving worker inherited, even when
// the host reports it as unclaimed after its slot was parked.
func slotMayUseScratch(root string, rep *round.Report, owner rotatree.ScratchOwner) bool {
	if rep == nil {
		return true
	}
	worktree := filepath.Join(root, worker.WorktreeRoot, owner.Slot)
	for _, row := range rep.Rows {
		if row.Name != owner.Slot || !row.Registered {
			continue
		}
		if row.Branch == owner.Branch || row.Issue == owner.Issue || row.Agent != "" || row.Tab != "" || row.Branch == "" {
			return true
		}
		if row.Worktree != "" {
			worktree = row.Worktree
		}
	}
	for _, agent := range rep.Agents {
		if agent.Name == owner.Slot || (agent.Cwd != "" && worker.PathContains(physical(worktree), physical(agent.Cwd))) {
			return true
		}
	}
	return false
}

func scratchPrivate(path string, directory bool) (os.FileInfo, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() || fi.Mode()&os.ModeSymlink != 0 || fi.IsDir() != directory || fi.Mode().Perm()&0077 != 0 || (!directory && (!fi.Mode().IsRegular() || st.Nlink != 1)) {
		return nil, fmt.Errorf("not a private owned scratch path: %s", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || !filepath.IsAbs(path) || filepath.Clean(path) != path || real != path {
		return nil, fmt.Errorf("noncanonical scratch path: %s", path)
	}
	return fi, nil
}

func scratchRoot(root string) error {
	if _, err := scratchPrivate(root, true); err != nil {
		return err
	}
	// Older shell-created ignore files can be 0644 inside a 0700 root.
	// This public self-ignore line is not the private assignment record.
	marker := filepath.Join(root, rotatree.IgnoreFile)
	fi, err := os.Lstat(marker)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Getuid() || !fi.Mode().IsRegular() || fi.Mode().Perm()&0022 != 0 || st.Nlink != 1 {
		return fmt.Errorf("unsafe temp-root marker: %s", marker)
	}
	if !rotatree.Owned(root) {
		return fmt.Errorf("scratch root ownership unavailable: %s", root)
	}
	return nil
}

// Only designated direct allocations are examined. No arbitrary marker path or
// recursive scan can turn a handmade sibling, slot root or worktree into a target.
func scratchPaths(root, slot string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		n := e.Name()
		if managedScratchName(n, "review") || managedScratchName(n, "gate") {
			paths = append(paths, filepath.Join(root, n))
		}
	}
	if !tmpName(slot) {
		return paths, nil
	}
	parent := filepath.Join(root, "slots", slot)
	if _, err := os.Lstat(parent); os.IsNotExist(err) {
		return paths, nil
	}
	for _, p := range []string{filepath.Join(root, "slots"), parent} {
		if _, err := scratchPrivate(p, true); err != nil {
			return nil, err
		}
	}
	entries, err = os.ReadDir(parent)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if managedScratchName(e.Name(), "worker") {
			paths = append(paths, filepath.Join(parent, e.Name()))
		}
	}
	return paths, nil
}

func managedScratchName(name, kind string) bool {
	var prefixes []string
	switch kind {
	case "worker":
		prefixes = []string{"rota-item-"}
	case "review":
		prefixes = []string{ReviewWorkspacePrefix}
	case "gate":
		prefixes = []string{"rota-gate-bin-", "rota-gate-logs-"}
	}
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) && len(name) > len(p) {
			return true
		}
	}
	return false
}

func readScratch(root, path string, self rotatree.ScratchOwner, owners []rotatree.ScratchOwner) (rec rotatree.ScratchRecord, files map[string]os.FileInfo, marker []byte, err error) {
	if err = scratchRoot(root); err != nil {
		return
	}
	if _, err = scratchPrivate(path, true); err != nil {
		return
	}
	m := filepath.Join(path, rotatree.ScratchMarker)
	expected, e := scratchPrivate(m, false)
	if e != nil {
		err = e
		return
	}
	f, e := os.OpenFile(m, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		err = e
		return
	}
	defer f.Close()
	opened, e := f.Stat()
	if e != nil || !os.SameFile(expected, opened) || !opened.Mode().IsRegular() {
		err = fmt.Errorf("scratch marker changed during open")
		return
	}
	marker, err = io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return
	}
	if len(marker) > 65536 {
		err = fmt.Errorf("oversized scratch marker")
		return
	}
	// The token pass rejects duplicate keys, including duplicates in owners.
	if err = uniqueJSON(json.NewDecoder(bytes.NewReader(marker))); err != nil {
		return
	}
	dec := json.NewDecoder(bytes.NewReader(marker))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&rec); err != nil {
		return
	}
	var trailing any
	if dec.Decode(&trailing) != io.EOF {
		err = fmt.Errorf("trailing scratch evidence")
		return
	}
	if rec.Version != 1 || rec.Path != path || len(rec.Owners) == 0 || !managedScratchName(filepath.Base(path), rec.Kind) {
		err = fmt.Errorf("invalid scratch ownership record")
		return
	}
	if rec.Kind == "worker" {
		if len(rec.Owners) != 1 || !tmpName(rec.Owners[0].Slot) || filepath.Dir(path) != filepath.Join(root, "slots", rec.Owners[0].Slot) {
			err = fmt.Errorf("invalid worker scratch location")
			return
		}
		for _, p := range []string{filepath.Join(root, "slots"), filepath.Dir(path)} {
			if _, err = scratchPrivate(p, true); err != nil {
				return
			}
		}
	} else if filepath.Dir(path) != root {
		err = fmt.Errorf("scratch is not a direct allocation")
		return
	}
	seen := map[rotatree.ScratchOwner]bool{}
	for _, o := range rec.Owners {
		if !o.Valid() || !tmpName(o.Slot) || seen[o] || (rec.Kind != "worker" && (o.PR == "" || o.Head == "")) || ((o.PR == "") != (o.Head == "")) {
			err = fmt.Errorf("incomplete or ambiguous scratch owner")
			return
		}
		seen[o] = true
	}
	// A round can retain many large trees. Never walk another item's files.
	if relevant, complete := scratchMatches(rec, self, owners); !relevant || !complete {
		return
	}
	files = map[string]os.FileInfo{}
	// Include all owned ancestors in the identity comparison, not just entries
	// being removed, so a replaced root or slot parent also closes the proof.
	for p := filepath.Dir(path); ; p = filepath.Dir(p) {
		fi, e := scratchPrivate(p, true)
		if e != nil {
			err = e
			return
		}
		files[p] = fi
		if p == root {
			break
		}
	}

	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		fi, e := d.Info()
		if e != nil {
			return e
		}
		// Review exports contain tracked symlinks. WalkDir, DirEntry.Info
		// and RemoveAll inspect or unlink the link without traversing it.
		// Ownership paths and the marker itself still reject all symlinks.
		if !fi.IsDir() && !fi.Mode().IsRegular() && fi.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("unsupported scratch entry: %s", p)
		}
		files[p] = fi
		return nil
	})
	return
}

func sameScratch(a, b map[string]os.FileInfo) bool {
	if len(a) != len(b) {
		return false
	}
	for p, x := range a {
		y, ok := b[p]
		if !ok || !os.SameFile(x, y) || x.Size() != y.Size() || x.Mode() != y.Mode() || !x.ModTime().Equal(y.ModTime()) {
			return false
		}
	}
	return true
}

func scratchMatches(rec rotatree.ScratchRecord, self rotatree.ScratchOwner, landed []rotatree.ScratchOwner) (relevant, complete bool) {
	complete = true
	for _, o := range rec.Owners {
		match := func(l rotatree.ScratchOwner) bool {
			return o.Round == l.Round && o.Slot == l.Slot && o.Attempt == l.Attempt && o.Issue == l.Issue && o.Branch == l.Branch && (o.PR == "" && o.Head == "" || o.PR == l.PR && o.Head == l.Head)
		}
		if match(self) {
			relevant = true
		}
		matches := 0
		for _, l := range landed {
			if match(l) {
				matches++
			}
		}
		if matches != 1 {
			complete = false
		}
	}
	return
}

func uniqueJSON(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			s, ok := key.(string)
			// encoding/json also accepts case-insensitive field names.
			s = strings.ToLower(s)
			if !ok || seen[s] {
				return fmt.Errorf("duplicate or invalid scratch evidence key")
			}
			seen[s] = true
			if err := uniqueJSON(dec); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := uniqueJSON(dec); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("invalid scratch JSON")
	}
	_, err = dec.Token()
	return err
}
