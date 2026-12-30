package initproj

import (
	"encoding/json"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/roundcfg"
)

// fixture is a starting tree: path (relative to the root) to content.
type fixture map[string]string

var fixtures = map[string]fixture{
	"empty": {},
	"vision-heading": {
		".rota/MILESTONES.md": "# Vision\n\nbody line\n# Vision\n",
	},
	"gitignore-no-newline": {
		".gitignore": "node_modules/\n.rota/status.json",
	},
	"gitignore-complete": {
		".gitignore": strings.Join(ignoreLines, "\n") + "\n",
	},
	"gitignore-worktrees-spellings": {
		".gitignore": "/.worktrees\n",
	},
	"gitignore-worktrees-crlf": {
		".gitignore": "dist/\r\n.worktrees/\r\n",
	},
	"initialized": {
		".rota/BACKLOG.md":    "# Backlog\n\n## Bugs\n\n## Features\n\n## Tasks\n\n## Completed\n",
		".rota/KNOWLEDGE.md":  "# Knowledge\n\nmine\n",
		".rota/DECISIONS.md":  "# Decisions\n",
		".rota/MAP.md":        "# Project map\n\nmine\n",
		".rota/MILESTONES.md": "# Milestones\n",
		".rota/counters.json": `{"bugs":1,"features":2,"tasks":3,"milestones":4,"since_refactor":{"features":5,"bugs":6}}` + "\n",
		".rota/status.json":   `{"active":[]}` + "\n",
		".rota/repos.json":    `{"repos":[]}` + "\n",
		".rota/config.json":   `{"work":{"isolation":"worktree"}}` + "\n",
	},
}

func names() []string {
	var n []string
	for k := range fixtures {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

func writeFixture(t *testing.T, dir string, f fixture) {
	t.Helper()
	for p, c := range f {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// readTree is every path under dir (directories as "/"), minus what the
// comparison ignores.
func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return nil
		}
		if d.IsDir() {
			out[rel] = "/"
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestInitMatchesBootstrapGolden pins the tree Init leaves on every fixture,
// recorded in testdata/golden. The record began as the old hv-bootstrap output
// and was re-recorded from Go once Python retired.
func TestInitMatchesBootstrapGolden(t *testing.T) {
	got := map[string]map[string]string{}
	for _, name := range names() {
		dir := t.TempDir()
		writeFixture(t, dir, fixtures[name])
		if _, err := initWith(dir, seededPerm(1)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got[name] = readTree(t, dir)
	}
	golden.Check(t, fixtures, got)
}

func TestInitIsIdempotent(t *testing.T) {
	for _, name := range names() {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFixture(t, dir, fixtures[name])
			if _, err := Init(dir); err != nil {
				t.Fatal(err)
			}
			first := readTree(t, dir)
			res, err := Init(dir)
			if err != nil {
				t.Fatal(err)
			}
			if res.Changed() {
				t.Errorf("second run: %+v", res)
			}
			if !reflect.DeepEqual(first, readTree(t, dir)) {
				t.Error("second run changed the tree")
			}
		})
	}
}

func TestInitCreatedListsTheDiff(t *testing.T) {
	dir := t.TempDir()
	res, err := Init(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".gitignore", ".rota", ".rota/BACKLOG.md", ".rota/bugs", ".rota/map", ".rota/config.json", ".rota/status.json"} {
		if !contains(res.Created, p) {
			t.Errorf("created lacks %s: %v", p, res.Created)
		}
	}
	if contains(res.Created, ".rota/bin") {
		t.Error("init created .rota/bin")
	}
	if !sort.StringsAreSorted(res.Created) || !res.Changed() {
		t.Errorf("created %v changed %v", res.Created, res.Changed())
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// The seed's keys appear in the order config.Keys lists them (G7).
func TestSeedConfigKeepsSchemaOrder(t *testing.T) {
	schema := map[string]int{}
	for i, k := range config.Keys {
		schema[k.Name] = i
	}
	seed := []string{"issues.labels.inProgress", "issues.autoCreateLabel", "round.roster"}
	configSeed := configSeed(pickRoster(seededPerm(1)))
	prevSchema, prevText := -1, -1
	for _, name := range seed {
		i, ok := schema[name]
		at := strings.Index(configSeed, `"`+name[strings.LastIndex(name, ".")+1:]+`"`)
		if !ok || at < 0 {
			t.Fatalf("%s: in schema %v, in seed at %d", name, ok, at)
		}
		if i <= prevSchema || at <= prevText {
			t.Errorf("%s breaks schema order", name)
		}
		prevSchema, prevText = i, at
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(configSeed), &v); err != nil {
		t.Fatal(err)
	}
	for _, k := range config.RemovedKeys {
		if strings.Contains(configSeed, `"`+k[strings.LastIndex(k, ".")+1:]+`"`) {
			t.Errorf("seed holds removed key %s", k)
		}
	}
}

func TestInitRefusesACorruptCounters(t *testing.T) {
	for _, body := range []string{"{not json", "[]"} {
		dir := t.TempDir()
		writeFixture(t, dir, fixture{".rota/counters.json": body})
		_, err := Init(dir)
		if err == nil || !strings.Contains(err.Error(), "counters.json") {
			t.Errorf("%q: %v", body, err)
		}
		if got := readTree(t, dir)[".rota/counters.json"]; got != body {
			t.Errorf("%q: counters rewritten to %q", body, got)
		}
		// nothing else was written: exit 70 leaves the tree as it was
		if tree := readTree(t, dir); len(tree) != 2 {
			t.Errorf("%q: refused init left %v", body, tree)
		}
	}
}

// A blank counters.json reads as empty everywhere else (counter, backlog), so
// init accepts it and leaves it alone.
// rota:tree-scan
func TestInitAcceptsABlankCounters(t *testing.T) {
	for _, body := range []string{"", "  \n"} {
		dir := t.TempDir()
		writeFixture(t, dir, fixture{".rota/counters.json": body})
		if _, err := Init(dir); err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if got := readTree(t, dir)[".rota/counters.json"]; got != body {
			t.Errorf("%q: counters rewritten to %q", body, got)
		}
	}
}

func TestMergeGitignore(t *testing.T) {
	block := strings.Join(ignoreLines, "\n") + "\n"
	const dirs = ".worktrees/\n.claude/worktrees/\n"
	wt := "\n" + worktreesHeader + "\n" + dirs
	const hitsLine = ".rota/**/knowledge-hits.jsonl*"
	withoutHits := strings.Replace(block, hitsLine+"\n", "", 1)
	cases := []struct {
		name, in string
		exists   bool
		want     string
	}{
		{"new", "", false, block + wt},
		{"empty file", "", true, block + wt},
		{"complete", block + dirs, true, block + dirs},
		{"slot worktrees only", block + "\n" + worktreesHeader + "\n.worktrees/\n", true,
			block + "\n" + worktreesHeader + "\n.claude/worktrees/\n.worktrees/\n"},
		{"older block lacks one line", withoutHits + dirs, true,
			strings.Replace(withoutHits, ignoreLines[0]+"\n", ignoreLines[0]+"\n"+hitsLine+"\n", 1) + dirs},
		{"header without managed lines", ignoreLines[0] + "\n" + dirs, true,
			block + dirs},
		{"stray line, no header", ".rota/status.json\n" + dirs, true,
			".rota/status.json\n" + dirs + "\n" + strings.Replace(block, ".rota/status.json\n", "", 1)},
		{"no trailing newline", "a", true, "a\n\n" + block + wt},
	}
	for _, c := range cases {
		got := MergeGitignore(c.in, c.exists)
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// Each migration step alone makes the run changed, though nothing is created.
func TestInitChangedWhenOnlyAMigrationWrote(t *testing.T) {
	seeded := func(t *testing.T) string {
		dir := t.TempDir()
		if _, err := Init(dir); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	for name, mutate := range map[string]func(dir string){
		"gitignore block": func(d string) { os.WriteFile(filepath.Join(d, ".gitignore"), []byte("x\n"), 0o644) },
		"milestones heading": func(d string) {
			os.WriteFile(filepath.Join(d, ".rota", "MILESTONES.md"), []byte("# Vision\n"), 0o644)
		},
	} {
		dir := seeded(t)
		mutate(dir)
		res, err := Init(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Created) != 0 || !res.Changed() {
			t.Errorf("%s: created %v changed %v", name, res.Created, res.Changed())
		}
		if again, _ := Init(dir); again.Changed() {
			t.Errorf("%s: second run changed", name)
		}
	}
}

// Runtime verification evidence stays per-developer after initialization.
func TestInitIgnoresVerificationState(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "main")
	if _, err := Init(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"train-cache.json", "flakes.jsonl"} {
		path := filepath.Join(".rota", name)
		if err := os.WriteFile(filepath.Join(dir, path), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", dir, "check-ignore", "-q", path).CombinedOutput(); err != nil {
			t.Errorf("%s is not gitignored: %v %s", name, err, out)
		}
		out, err := exec.Command("git", "-C", dir, "status", "--porcelain", "--", path).Output()
		if err != nil || len(out) != 0 {
			t.Errorf("%s shows in git status: %s %v", name, out, err)
		}
	}
}

// The hit buffer and the claimed buffer a fold renames it to (#1333) are both
// per-developer: git ignores either, so a fold never dirties the tree.
func TestInitIgnoresClaimedHitBuffer(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "main")
	if _, err := Init(dir); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{".rota/knowledge-hits.jsonl", ".rota/knowledge-hits.jsonl.abc123.folding", ".rota/map/knowledge-hits.jsonl.abc123.folding"} {
		if out, err := exec.Command("git", "-C", dir, "check-ignore", "-q", p).CombinedOutput(); err != nil {
			t.Errorf("%s is not gitignored: %v %s", p, err, out)
		}
	}
}

// Cycle worktrees are ignored; the project's other .claude/ files are not.
func TestInitIgnoresCycleWorktreesOnly(t *testing.T) {
	dir := t.TempDir()
	gittest.Init(t, dir, "main")
	if _, err := Init(dir); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		".claude/worktrees/rota/b01-x/": true,
		".claude/settings.json":         false,
		".claude/agents/reviewer.md":    false,
	} {
		if err := exec.Command("git", "-C", dir, "check-ignore", "-q", p).Run(); (err == nil) != want {
			t.Errorf("%s ignored = %v, want %v", p, err == nil, want)
		}
	}
}

func TestIgnoreLinesCoverCodexAgents(t *testing.T) {
	if missing := MissingIgnoreLines(".rota/status.json\n"); !slices.Contains(missing, ".codex/") {
		t.Fatalf(".codex/ not managed: missing = %v", missing)
	}
}

// rota:tree-scan
func TestRuntimeFileListsMatchManagedIgnores(t *testing.T) {
	for _, path := range []string{"AGENTS.md", "internal/knowledge/skills_block.md", "docs/reference/rota-folder.md", "docs/contributing/contract/init.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		// Pin the regular runtime files; directories and glob descriptions use
		// deliberately different prose in these inventories.
		for _, line := range ignoreLines[1:] {
			if !strings.HasPrefix(line, ".rota/") || strings.ContainsAny(line, "*") || strings.HasSuffix(line, "/") {
				continue
			}
			name := strings.TrimPrefix(line, ".rota/")
			if !strings.Contains(string(b), "`"+line+"`") && !strings.Contains(string(b), "`"+name+"`") {
				t.Errorf("%s omits managed runtime file %s", path, line)
			}
		}
	}
}

// seededPerm is a deterministic random source for pickRoster and initWith.
func seededPerm(seed uint64) func(int) []int {
	return rand.New(rand.NewPCG(seed, seed)).Perm
}

func TestRosterPool(t *testing.T) {
	seen := map[string]bool{}
	for _, n := range rosterPool {
		if len(n) < 3 || len(n) > 4 {
			t.Errorf("%q: want 3-4 letters", n)
		}
		if seen[n] {
			t.Errorf("%q is listed twice", n)
		}
		seen[n] = true
		for _, m := range rosterPool {
			if n != m && strings.HasPrefix(m, n) {
				t.Errorf("%q is a prefix of %q", n, m)
			}
		}
	}
	if len(rosterPool) < rosterSize {
		t.Fatalf("pool of %d cannot fill a roster of %d", len(rosterPool), rosterSize)
	}
	// Every pool name, not only the ones a seed happens to draw, is a valid
	// roster name.
	cfg, err := jsonx.Decode([]byte(configSeed(rosterPool)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := roundcfg.FromConfig(cfg); err != nil {
		t.Fatalf("pool is not a valid roster: %v", err)
	}
}

// The seeded roster is 8 distinct pool names that the round settings accept.
func TestInitSeedsRoundRoster(t *testing.T) {
	dir := t.TempDir()
	if _, err := initWith(dir, seededPerm(7)); err != nil {
		t.Fatal(err)
	}
	raw := readTree(t, dir)[".rota/config.json"]
	cfg, err := jsonx.Decode([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s, err := roundcfg.FromConfig(cfg)
	if err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	if len(s.Roster) != 8 {
		t.Fatalf("roster = %v, want 8 names", s.Roster)
	}
	for _, n := range s.Roster {
		if !slices.Contains(rosterPool, n) {
			t.Errorf("%q is not in the pool", n)
		}
	}
}

// Different random sources give different rosters (the pool is not a fixed list).
func TestPickRosterFollowsTheSource(t *testing.T) {
	a, b := pickRoster(seededPerm(1)), pickRoster(seededPerm(2))
	if slices.Equal(a, b) {
		t.Errorf("seeds 1 and 2 both gave %v", a)
	}
}

// An existing config.json is never touched, so a project without round.roster
// keeps the default roster.
func TestInitLeavesExistingConfigAlone(t *testing.T) {
	dir := t.TempDir()
	const body = `{"work":{"isolation":"worktree"}}` + "\n"
	writeFixture(t, dir, fixture{".rota/config.json": body})
	if _, err := initWith(dir, seededPerm(1)); err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, dir)[".rota/config.json"]; got != body {
		t.Errorf("config.json = %q", got)
	}
}
