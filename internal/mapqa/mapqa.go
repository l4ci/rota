// Package mapqa ports the earlier .rota/map and .rota/qa helpers (hv-map-*, hv-qa-*):
// per-name reads, the managed index blocks and the map size stats.
package mapqa

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
)

// fileName is the identity of a map or QA file: its base name without ".md".
// A map file's `subsystem:` frontmatter does not name it.
func fileName(path string) string { return strings.TrimSuffix(filepath.Base(path), ".md") }

// validName reports whether name can name a file directly under its directory.
func validName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// Query returns the body (without frontmatter) of each named file under dir
// ("map" or "qa", below .rota/), in argument order, separated by a blank line.
// Names with no file are returned in missing; an empty body prints nothing.
func Query(root, dir string, names []string) (text string, missing []string, err error) {
	var b strings.Builder
	first := true
	for _, name := range names {
		if !validName(name) {
			missing = append(missing, name)
			continue
		}
		raw, err := fsio.ReadUserText(rotatree.Doc(root, dir, name))
		if os.IsNotExist(err) {
			missing = append(missing, name)
			continue
		}
		if err != nil {
			return "", nil, err
		}
		_, body := frontmatter.Parse(raw)
		body = strings.TrimRight(body, "\n")
		if body == "" {
			continue
		}
		if !first {
			b.WriteString("\n")
		}
		b.WriteString(body + "\n")
		first = false
	}
	return b.String(), missing, nil
}

// Entry is one parsed .rota/map/*.md or .rota/qa/*.md file.
type Entry struct {
	Name string
	FM   map[string]any
	Body string
	Path string
}

// Entries lists the map files under root that Query can name, sorted by name.
func Entries(root string) ([]Entry, error) {
	return entriesIn(rotatree.File(root, rotatree.MapDir))
}

// entriesIn reads the nameable Markdown files of dir, sorted by name. It is the
// one rule for which files an index lists and in what order.
func entriesIn(dir string) ([]Entry, error) {
	files, err := sourceFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, f := range files {
		raw, err := fsio.ReadUserText(f)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		fm, body := frontmatter.Parse(raw)
		if name := fileName(f); validName(name) {
			out = append(out, Entry{name, fm, body, f})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// sourceFiles lists Markdown files in name order. Missing directories are
// empty; other errors must not publish an incomplete index.
func sourceFiles(dir string) ([]string, error) {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fsio.Unreadable(err)
	}
	var out []string
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".md") {
			out = append(out, filepath.Join(dir, f.Name()))
		}
	}
	return out, nil
}

// CommitDate is the date of the last commit that touched rel, asked of repo;
// ok is false when git fails, the path has no history or the date does not
// parse. It is the one rule for a git-derived staleness date.
func CommitDate(repo git.Repo, rel string) (time.Time, bool) {
	out, ok, err := repo.LastCommitDate(context.Background(), rel)
	if err != nil || !ok {
		return time.Time{}, false
	}
	return pystr.ParseDate(out)
}

// TouchedIn is the effective touch date of e: its `touched:` frontmatter when
// that parses as a date, else the date of the file's last commit in repo (the
// file's path taken relative to root); ok is false when neither gives one.
func (e Entry) TouchedIn(repo git.Repo, root string) (time.Time, bool) {
	if d, ok := pystr.ParseDate(frontmatter.Str(e.FM, "touched")); ok {
		return d, true
	}
	rel, err := filepath.Rel(root, e.Path)
	if err != nil {
		rel = e.Path
	}
	return CommitDate(repo, rel)
}

// MapIndexBlock is the body of the rota-map managed block.
func MapIndexBlock(root string) (string, error) {
	entries, err := Entries(root)
	if err != nil {
		return "", err
	}
	bullets := "- _(no subsystems yet — write `.rota/map/<name>.md` as you discover subsystems)_"
	if len(entries) > 0 {
		lines := make([]string, len(entries))
		for i, e := range entries {
			lines[i] = fmt.Sprintf("- **%s** — %s", e.Name, strutil.FirstNonEmpty(frontmatter.Str(e.FM, "summary"), "(no summary)"))
		}
		bullets = strings.Join(lines, "\n")
	}
	return "## Project Map\n\nSubsystems live in `.rota/MAP.md` (detail in `.rota/map/<name>.md`). Pull with `rota map query <name>`.\n\n" + bullets, nil
}

// QAIndexBlock is the body of the rota-qa managed block.
func QAIndexBlock(root string) (string, error) {
	entries, err := entriesIn(rotatree.File(root, rotatree.QADir))
	if err != nil {
		return "", err
	}
	bullets := "- _(no QA strategy yet — run `/rota-qa first-run` to scaffold)_"
	if len(entries) > 0 {
		lines := make([]string, len(entries))
		for i, e := range entries {
			lines[i] = fmt.Sprintf("- **%s** (%s) — %s", e.Name, strutil.FirstNonEmpty(frontmatter.Str(e.FM, "surface"), "?"), strutil.FirstNonEmpty(frontmatter.Str(e.FM, "summary"), "(no summary)"))
		}
		bullets = strings.Join(lines, "\n")
	}
	return "## Project QA\n\nQA strategies live in `.rota/QA.md` (detail in `.rota/qa/<target>.md`). Pull with `rota qa query <target>`. `/rota-qa run` consumes these; the skill never hardcodes runners.\n\n" + bullets, nil
}

// WriteIndex upserts body as the key block of the project's instructions file.
func WriteIndex(root, key, body string) (string, error) {
	return section.UpsertManaged(root, key, strings.TrimRight(body, "\n"))
}

// Subsystem is one row of Stats.
type Subsystem struct {
	Name        string
	Bytes       int64
	Touched     string
	EntryPoints int
	BrokenRefs  int
	// CommitsBehind is how many commits HEAD is past the file's
	// last_mapped_commit; nil when the file has none or git cannot count.
	CommitsBehind *int
	// CommitsBehindErr is set when git could not run to count them, so a
	// failure is not reported like a rewritten branch (nil CommitsBehind).
	CommitsBehindErr error
}

var entryRe = regexp.MustCompile(`(?m)^- ([^:\s]+):(\d+)\b`)

// Stats measures every map file: size, last touch, and how many of its
// "Entry points" references no longer resolve to a line of a file.
func Stats(repo git.Repo, root string) ([]Subsystem, error) {
	entries, err := Entries(root)
	if err != nil {
		return nil, err
	}
	out := []Subsystem{}
	for _, e := range entries {
		fi, err := os.Stat(e.Path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fsio.Unreadable(err)
		}
		touched := ""
		if d, ok := e.TouchedIn(repo, root); ok {
			touched = stamp.Date(d)
		}
		refs := entryRe.FindAllStringSubmatch(section.Body(e.Body, "Entry points"), -1)
		broken := 0
		for _, r := range refs {
			if refBroken(root, r[1], r[2]) {
				broken++
			}
		}
		n, nerr := commitsBehind(repo, frontmatter.Str(e.FM, "last_mapped_commit"))
		out = append(out, Subsystem{Name: e.Name, Bytes: fi.Size(), Touched: touched, EntryPoints: len(refs), BrokenRefs: broken, CommitsBehind: n, CommitsBehindErr: nerr})
	}
	return out, nil
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

// commitsBehind counts the commits past sha; nil when sha is empty, not a hash
// or not in this history (a rewritten branch), so the subsystem is skipped. A
// git that cannot run is the error, never a nil count.
func commitsBehind(repo git.Repo, sha string) (*int, error) {
	if !shaRe.MatchString(sha) {
		return nil, nil
	}
	n, ok, err := repo.CommitsSince(context.Background(), sha)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &n, nil
}

func refBroken(root, file, line string) bool {
	p := file
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	raw, err := fsio.ReadText(p)
	if err != nil {
		return true
	}
	n, err := strconv.Atoi(line)
	if err != nil {
		return true
	}
	lines := strings.Count(raw, "\n")
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		lines++
	}
	return n < 1 || n > lines
}

// SoftCap reads map.softcap_subsystems from cfg, the loaded project config: the subsystem
// count at which the map nudge fires. A value below 1 or not an integer gives
// the schema default.
func SoftCap(cfg any) int {
	return config.IntOr(cfg, "map.softcap_subsystems", 1, config.MaxInt)
}

// StaleCommits reads map.staleCommits from cfg, the loaded project config: 0 disables the
// staleness warning; a negative or non-integer value gives the schema default.
func StaleCommits(cfg any) int {
	return config.IntOr(cfg, "map.staleCommits", 0, config.MaxInt)
}

// StaleNote is the warning for a subsystem whose map is behind HEAD by n commits.
func StaleNote(name string, n, limit int) string {
	return fmt.Sprintf("map %s is %d commits behind HEAD (map.staleCommits %d); re-run /rota-refactor --map", name, n, limit)
}

// CapNote is the nudge printed when count reaches cap.
func CapNote(count, cap int) string {
	return fmt.Sprintf("project map has %d subsystems (cap %d); consider merging or retiring stale .rota/map/<name>.md entries", count, cap)
}
