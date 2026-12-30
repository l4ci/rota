package initproj

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/pathglob"
	"github.com/l4ci/rota/internal/rotatree"
)

const (
	// RotaHeader begins the managed rota ignore block, including migrated blocks.
	RotaHeader      = "# ── rota ──"
	umbrellaHeader  = "# ── rota umbrella ──"
	worktreesHeader = "# Worker worktrees (rota worker pool, parallel rounds)"
)

func rel(parts ...string) string { return rotatree.Rel(parts...) }
func relDir(name string) string  { return rotatree.Rel(name) + "/" }

// ignoreLines is the managed block: most of .rota/ travels with the repo, so only
// machine-specific or regenerated paths are ignored. The header is first.
var ignoreLines = []string{
	RotaHeader,
	rel(rotatree.StatusFile),
	rel(rotatree.ReposFile),
	rel(rotatree.ConfigLocalFile),
	relDir(rotatree.HandoffDir),
	relDir(rotatree.DebugDir),
	relDir(rotatree.ReviewDir),
	relDir(rotatree.QARunsDir),
	relDir(rotatree.TmpDir),
	rel(rotatree.VerdictsFile),
	rel(rotatree.GateAuditFile),
	rel(rotatree.LedgerFile),
	rel(rotatree.FlakesFile),
	rel(rotatree.BugReportsFile),
	rel(rotatree.TrainCacheFile),
	rel(rotatree.WorkersFile),
	rel(rotatree.ReceiptsFile),
	rel("**", rotatree.KnowledgeHits+"*"),
	rel("**", "*.lock"),
	rel("**", "*.proof"),
	".codex/",
}

// IgnoredRuntimePath reports whether a repository-relative path matches the
// managed runtime patterns under .rota/, using the same list init writes.
func IgnoredRuntimePath(file string) bool {
	for _, pattern := range ignoreLines[1:] {
		if !strings.HasPrefix(pattern, rotatree.RelPrefix) {
			continue
		}
		if strings.HasSuffix(pattern, "/") {
			if strings.HasPrefix(file, pattern) {
				return true
			}
		} else if pathglob.Match(pattern, file) {
			return true
		}
	}
	return false
}

// worktreeLines keep nested checkouts out of git: slot and cycle worktrees.
var worktreeLines = []string{rotatree.WorktreeRoot + "/", rotatree.CycleWorktreeRoot + "/"}

// entryKey is the line-matching rule: CR dropped (CRLF files), and every
// spelling git treats as one of the worktree directories folded into one.
func entryKey(line string) string {
	line = strings.TrimRight(line, "\r")
	if dir := strings.Trim(line, "/") + "/"; slices.Contains(worktreeLines, dir) {
		return dir
	}
	return line
}

// mergeIgnore is the one .gitignore merge: it adds the wanted lines the text
// lacks (exists false: no file yet). Missing lines go directly under the first
// header line when the text has one, else a header block is appended. Existing
// lines are never rewritten; new ones use the file's line ends.
func mergeIgnore(text string, exists bool, header string, wanted []string) string {
	have := map[string]bool{}
	lines := strings.Split(text, "\n")
	for _, l := range lines {
		have[entryKey(l)] = true
	}
	var missing []string
	for _, w := range wanted {
		if !have[entryKey(w)] {
			missing = append(missing, w)
		}
	}
	if len(missing) == 0 {
		return text
	}
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	for i, l := range lines {
		if strings.TrimRight(l, "\r") == header {
			ins := append([]string{}, lines[:i+1]...)
			for _, m := range missing {
				ins = append(ins, m+strings.TrimSuffix(eol, "\n"))
			}
			return strings.Join(append(ins, lines[i+1:]...), "\n")
		}
	}
	if !exists {
		text = ""
	}
	var b strings.Builder
	b.WriteString(text)
	if text != "" {
		if !strings.HasSuffix(text, "\n") {
			b.WriteString(eol)
		}
		if last := strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r"); !strings.HasSuffix(last, "\n") && last != "" {
			b.WriteString(eol)
		}
	}
	b.WriteString(header + eol + strings.Join(missing, eol) + eol)
	return b.String()
}

// MergeGitignore is the project init's .gitignore handling: the managed block,
// then the worktree directories under their own header.
func MergeGitignore(cur string, exists bool) string {
	out := mergeIgnore(cur, exists, RotaHeader, ignoreLines[1:])
	return mergeIgnore(out, true, worktreesHeader, worktreeLines)
}

// MissingIgnoreLines are the managed ignore lines (the header aside) that the
// .gitignore text lacks.
func MissingIgnoreLines(text string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(text, "\n") {
		have[entryKey(l)] = true
	}
	var missing []string
	for _, l := range ignoreLines[1:] {
		if !have[entryKey(l)] {
			missing = append(missing, l)
		}
	}
	return missing
}

// mergeIgnoreFile is the one read-merge-write of a .gitignore, shared by project
// and umbrella init. A missing file is created; any other read error refuses with
// ErrSeed before anything is written. It reports whether it wrote.
func mergeIgnoreFile(path string, merge func(text string, exists bool) string) (bool, error) {
	raw, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, seedErr("%v", err)
	}
	next := merge(string(raw), exists)
	if exists && next == string(raw) {
		return false, nil
	}
	if err := fsio.WriteFileAtomic(path, []byte(next)); err != nil {
		return false, seedErr("%v", err)
	}
	return true, nil
}
