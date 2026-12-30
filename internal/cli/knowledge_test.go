package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/golden"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/knowledge"
)

func TestKnowledgeScopeUsesCallerGit(t *testing.T) {
	root := knProject(t, true)
	deps := testDeps()
	deps.Git = func(context.Context, string, ...string) (git.Result, error) {
		return git.Result{Stdout: filepath.Join(root, "web", ".git")}, nil
	}
	code, env, stderr := rotaRunWith(t, deps, "--json", "-C", root, "knowledge", "query", "Architecture")
	if code != 0 || !strings.Contains(get(env, "data", "text").(string), "Web rule") {
		t.Fatalf("caller git should select web knowledge: exit=%d text=%v stderr=%s", code, get(env, "data", "text"), stderr)
	}
}

// The parity tests run a rota verb on a fixture and compare its output and the
// resulting .rota/ tree delta with a golden: what the retired bin/ helper
// produced for the same case (testdata/golden, via knFrozen).

const knFixtureKnowledge = `# Knowledge

## Architecture

- **Alpha rule** — Keep modules small. <!-- 2026-01-01 -->
- **Beta rule** — Prefer files. <!-- 2026-01-02 -->
- **Old rule** — Retired. <!-- 2026-01-03 -->

## Build

- **Gamma tip** — Run the gate. <!-- 2026-02-01 -->

## Glossary

- **Term** — a definition
`

const knFixtureTier = `{
  "version": 1,
  "entries": {
    "Architecture::Alpha rule": {
      "tier": "confirmed",
      "hits": 4,
      "lastSeen": "2026-03-01"
    },
    "Architecture::Beta rule": {
      "tier": "provisional",
      "hits": 1,
      "lastSeen": "2026-03-02"
    },
    "Architecture::Old rule": {
      "tier": "deprecated",
      "hits": 0,
      "lastSeen": "2026-03-03"
    }
  }
}
`

func knWrite(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
}

// knProject writes a fixture project; umbrella adds two registered sub-repos.
func knProject(t *testing.T, umbrella bool) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	knWrite(t, filepath.Join(dir, ".rota", "KNOWLEDGE.md"), knFixtureKnowledge)
	knWrite(t, filepath.Join(dir, ".rota", "knowledge-tier.json"), knFixtureTier)
	if umbrella {
		for _, n := range []string{"web", "api"} {
			if err := os.MkdirAll(filepath.Join(dir, n), 0o777); err != nil {
				t.Fatal(err)
			}
		}
		knWrite(t, filepath.Join(dir, ".rota", "repos.json"), `{
  "repos": [
    {
      "name": "web",
      "path": "web"
    },
    {
      "name": "api",
      "path": "api"
    }
  ]
}
`)
		knWrite(t, filepath.Join(dir, ".rota", "knowledge", "web", "KNOWLEDGE.md"), "# Web\n\n## Architecture\n\n- **Web rule** — Own the UI. <!-- 2026-04-01 -->\n\n## Glossary\n\n- **Page** — a view\n")
	}
	return dir
}

type knOut struct {
	stdout, stderr string
	rc             int
}

// knNew runs rota in dir.
func knNew(t *testing.T, dir, stdin string, args ...string) knOut {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	var so, se bytes.Buffer
	rc := mainWith(testDeps(), args, strings.NewReader(stdin), &so, &se)
	return knOut{so.String(), se.String(), rc}
}

// knTree reads every regular file under dir/.rota, plus the instructions files
// of the project root and of the fixture sub-repos, into a path → content map.
func knTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	root := filepath.Join(dir, ".rota")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[rel] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"", "web", "api"} {
		for _, f := range []string{"AGENTS.md", "CLAUDE.md"} {
			if b, err := os.ReadFile(filepath.Join(dir, sub, f)); err == nil {
				out[filepath.Join("..", sub, f)] = string(b)
			}
		}
	}
	return out
}

// knFrozenOut is what a retired bin/ helper produced for one call, frozen in
// testdata/golden: its streams, exit code and the .rota/ tree delta it left.
type knFrozenOut struct {
	Stdout  string            `json:"stdout"`
	Stderr  string            `json:"stderr"`
	RC      int               `json:"rc"`
	Changed map[string]string `json:"changed"` // path -> content, files added or rewritten
	Removed []string          `json:"removed"`
}

var knLoggedAt = regexp.MustCompile(`"loggedAt": "[^"]*"`)
var migTS = regexp.MustCompile(`migrate-backup/\d{8}T\d{6}`)

// knDelta is the change between two knTree snapshots. Backup directory
// timestamps and loggedAt stamps are normalised, they differ per run.
func knDelta(before, after map[string]string) (changed map[string]string, removed []string) {
	changed, removed = map[string]string{}, []string{}
	for k, v := range after {
		if old, ok := before[k]; !ok || old != v {
			changed[migTS.ReplaceAllString(k, "migrate-backup/TS")] = knLoggedAt.ReplaceAllString(v, `"loggedAt": "TS"`)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			removed = append(removed, migTS.ReplaceAllString(k, "migrate-backup/TS"))
		}
	}
	sort.Strings(removed)
	return changed, removed
}

// knFrozenInputs names one case: the rota argv, its stdin and a digest of the
// fixture tree it starts from, so a changed case fails against the golden.
func knFrozenInputs(before map[string]string, stdin string, args []string) map[string]any {
	norm := map[string]string{}
	for k, v := range before {
		norm[k] = knLoggedAt.ReplaceAllString(v, `"loggedAt": "TS"`)
	}
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return map[string]any{"argv": args, "stdin": stdin, "fixture": hex.EncodeToString(sum[:])}
}

// knFrozen runs rota in dir like knNew, checks what it did (streams, exit code
// and tree delta) against the golden recorded from the retired helper and
// returns it. Call it once per recorded case, in order.
func knFrozen(t *testing.T, dir, stdin string, args ...string) knFrozenOut {
	return knFrozenView(t, dir, stdin, nil, args...)
}

// knFrozenView is knFrozen for a case where rota deliberately differs from the
// helper: view rewrites a copy of rota's result into the helper's terms before
// the golden check, and the caller asserts the real difference itself.
func knFrozenView(t *testing.T, dir, stdin string, view func(*knFrozenOut), args ...string) knFrozenOut {
	t.Helper()
	before := knTree(t, dir)
	inputs := knFrozenInputs(before, stdin, args)
	n := knNew(t, dir, stdin, args...)
	got := knFrozenOut{Stdout: n.stdout, Stderr: n.stderr, RC: n.rc}
	got.Changed, got.Removed = knDelta(before, knTree(t, dir))
	checked := got
	checked.Stdout = strings.ReplaceAll(checked.Stdout, dir, "<dir>")
	checked.Stderr = strings.ReplaceAll(checked.Stderr, dir, "<dir>")
	if view != nil {
		view(&checked)
	}
	golden.Check(t, inputs, checked)
	return got
}

// knOldRC maps rota's exit code to the helper's recorded one for the golden check.
func knOldRC(rc int) func(*knFrozenOut) {
	return func(o *knFrozenOut) { o.RC = rc }
}

// knStep is one parity case: the rota call whose result is compared with the
// frozen helper call on the same fixture.
type knStep struct {
	name     string
	newArgs  []string
	stdin    string
	umbrella bool
	wantRC   int // rota exit code
	oldRC    int // the helper's exit code, frozen in the golden
}

func TestKnowledgeWritesMatchGolden(t *testing.T) {
	steps := []knStep{
		{name: "add new bullet",
			newArgs: []string{"knowledge", "add", "--topic", "Build", "--title", "Delta tip", "--date", "2026-05-05", "--body-file", "-"},
			stdin:   "Use the shim.\n"},
		{name: "add duplicate title is a no-op",
			newArgs: []string{"knowledge", "add", "--topic", "Architecture", "--title", "alpha RULE", "--body-file", "-"},
			stdin:   "x"},
		{name: "add to sub-repo scope", umbrella: true,
			newArgs: []string{"knowledge", "add", "--repo", "web", "--topic", "Architecture", "--title", "Web two", "--date", "2026-05-06", "--body-file", "-"},
			stdin:   "More UI."},
		{name: "add under missing topic",
			newArgs: []string{"knowledge", "add", "--topic", "Nope", "--title", "t", "--body-file", "-"},
			stdin:   "b", oldRC: 1, wantRC: 3},
		{name: "amend",
			newArgs: []string{"knowledge", "amend", "--topic", "Architecture", "--fragment", "Beta", "--mode", "append", "--body-file", "-"},
			stdin:   "(see #12)\n"},
		{name: "amend in sub-repo", umbrella: true,
			newArgs: []string{"knowledge", "amend", "--repo", "web", "--topic", "Architecture", "--fragment", "Web rule", "--mode", "append", "--body-file", "-"},
			stdin:   "extra"},
		{name: "amend finds nothing",
			newArgs: []string{"knowledge", "amend", "--topic", "Architecture", "--fragment", "zzz", "--mode", "append", "--body-file", "-"},
			stdin:   "q", oldRC: 1, wantRC: 3},
		{name: "rename whole topic",
			newArgs: []string{"knowledge", "rename-topic", "--from", "Architecture", "--to", "Design"}},
		{name: "rename onto existing topic",
			newArgs: []string{"knowledge", "rename-topic", "--from", "Architecture", "--to", "Build"}, oldRC: 1, wantRC: 4},
		{name: "move one bullet",
			newArgs: []string{"knowledge", "rename-topic", "--from", "Architecture", "--to", "Build", "--title", "Beta rule"}},
		{name: "move one bullet backwards",
			newArgs: []string{"knowledge", "rename-topic", "--from", "Build", "--to", "Architecture", "--title", "Gamma tip"}},
		{name: "tier set",
			newArgs: []string{"knowledge", "tier", "set", "--topic", "Architecture", "--title", "Beta rule", "--tier", "confirmed"}},
		{name: "tier set untracked",
			newArgs: []string{"knowledge", "tier", "set", "--topic", "Build", "--title", "Gamma tip", "--tier", "deprecated"}},
		{name: "hit increments",
			newArgs: []string{"knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule"}},
		{name: "hit creates untracked",
			newArgs: []string{"knowledge", "hit", "--topic", "Build", "--title", "Gamma tip"}},
		{name: "contradiction add",
			newArgs: []string{"knowledge", "contradiction", "add", "--topic", "Architecture", "--title", "Beta rule", "--text", "no, use dirs"}},
		{name: "contradiction clear",
			newArgs: []string{"knowledge", "contradiction", "clear"}},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			got := knFrozenView(t, knProject(t, s.umbrella), s.stdin, knOldRC(s.oldRC), s.newArgs...)
			if got.RC != s.wantRC {
				t.Fatalf("rota rc = %d, want %d; stderr: %s", got.RC, s.wantRC, got.Stderr)
			}
		})
	}
}

// TestKnowledgeSequence chains calls so state accumulates, including
// auto-promotion at the hit threshold. Hits buffer and `tier fold` writes the
// sidecar (#1290), so the retired helper's golden no longer applies.
func TestKnowledgeSequence(t *testing.T) {
	dir := knProject(t, false)
	for i := 0; i < 3; i++ {
		knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	}
	knNew(t, dir, "", "knowledge", "tier", "fold")
	if tier := knTree(t, dir)["knowledge-tier.json"]; !strings.Contains(tier, `"tier": "confirmed"`) {
		t.Fatalf("Beta rule not promoted:\n%s", tier)
	}

	// A pending contradiction blocks promotion.
	knNew(t, dir, "", "knowledge", "contradiction", "add", "--topic", "Build", "--title", "Gamma tip", "--text", "c")
	for i := 0; i < 4; i++ {
		knNew(t, dir, "", "knowledge", "hit", "--topic", "Build", "--title", "Gamma tip")
	}
	knNew(t, dir, "", "knowledge", "tier", "fold")
	if e, found, err := (knowledge.Store{Root: dir}).TierGet(knowledge.Umbrella, "Build", "Gamma tip"); err != nil || !found || e.Tier != knowledge.Provisional || e.Hits != 4 {
		t.Errorf("promotion was not blocked: %+v found=%v err=%v", e, found, err)
	}
}

func TestKnowledgeQueryMatchGolden(t *testing.T) {
	cases := []struct {
		name     string
		umbrella bool
		newArgs  []string
	}{
		{"topics in document order", false, []string{"knowledge", "query", "Build", "Architecture"}},
		{"case-insensitive", false, []string{"knowledge", "query", "architecture"}},
		{"include deprecated", false, []string{"knowledge", "query", "--include-deprecated", "Architecture"}},
		{"tier filter", false, []string{"knowledge", "query", "--tier", "confirmed", "Architecture"}},
		{"unmatched topic", false, []string{"knowledge", "query", "Architecture", "Nope"}},
		{"sub-repo hybrid", true, []string{"knowledge", "query", "--repo", "web", "Architecture", "Build"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := knFrozen(t, knProject(t, c.umbrella), "", c.newArgs...); got.RC != 0 {
				t.Errorf("rc = %d: %s", got.RC, got.Stderr)
			}
		})
	}
}

func TestKnowledgeStats(t *testing.T) {
	dir := knProject(t, false)
	n := knNew(t, dir, "", "knowledge", "stats", "--json")
	for _, want := range []string{`"name": "Architecture", "bullets": 3`, `"name": "Glossary"`} {
		if !strings.Contains(n.stdout, want) {
			t.Errorf("stats missing %s: %s", want, n.stdout)
		}
	}
}

func TestKnowledgeTierReads(t *testing.T) {
	dir := knProject(t, false)
	n := knNew(t, dir, "", "knowledge", "tier", "list", "--tier", "confirmed", "--json")
	if !strings.Contains(n.stdout, `"title": "Alpha rule"`) || strings.Contains(n.stdout, "Beta") {
		t.Errorf("list: %s", n.stdout)
	}
	g := knNew(t, dir, "", "knowledge", "tier", "get", "--topic", "Architecture", "--title", "Alpha rule", "--json")
	if !strings.Contains(g.stdout, `"tier": "confirmed", "hits": 4, "lastSeen": "2026-03-01"`) {
		t.Errorf("get: %s", g.stdout)
	}
}

func TestKnowledgeContractErrors(t *testing.T) {
	dir := knProject(t, false)
	cases := []struct {
		name string
		args []string
		rc   int
	}{
		{"query with no topic", []string{"knowledge", "query"}, 2},
		{"query bad tier", []string{"knowledge", "query", "--tier", "x", "Build"}, 2},
		{"add missing flag", []string{"knowledge", "add", "--topic", "Build", "--body-file", "-"}, 2},
		{"amend bad mode", []string{"knowledge", "amend", "--topic", "Build", "--fragment", "G", "--mode", "replace", "--body-file", "-"}, 2},
		{"tier set bad tier", []string{"knowledge", "tier", "set", "--topic", "Build", "--title", "t", "--tier", "bogus"}, 2},
		{"repo outside umbrella", []string{"knowledge", "query", "--repo", "web", "Build"}, 3},
		{"contradiction has miss", []string{"knowledge", "contradiction", "has", "--topic", "Build", "--title", "t"}, 1},
		{"stats rejects --repo", []string{"knowledge", "stats", "--repo", "web"}, 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := knNew(t, dir, "x", c.args...); got.rc != c.rc {
				t.Errorf("rc = %d, want %d; stderr: %s", got.rc, c.rc, got.stderr)
			}
		})
	}
}

func TestKnowledgeHitJSON(t *testing.T) {
	dir := knProject(t, false)
	var last knOut
	for i := 0; i < 2; i++ {
		last = knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule", "--json")
	}
	want := `{"ok": true, "data": {"topic": "Architecture", "title": "Beta rule", "hits": 3, "tier": "confirmed", "promoted": true, "promotionBlocked": false, "changed": true}}`
	if strings.TrimSpace(last.stdout) != want {
		t.Errorf("got  %s\nwant %s", last.stdout, want)
	}
	g := knNew(t, dir, "", "knowledge", "hit", "--topic", "Glossary", "--title", "Term", "--json")
	if !strings.Contains(g.stdout, `"hits": 0, "tier": "provisional", "promoted": false, "promotionBlocked": false, "changed": false`) {
		t.Errorf("glossary hit: %s", g.stdout)
	}
}

// A CRLF KNOWLEDGE.md is read as LF and rewritten as pure LF, like the old
// helpers (Python's read_text normalizes line endings).
func TestKnowledgeCRLFMatchGolden(t *testing.T) {
	crlf := strings.ReplaceAll(knFixtureKnowledge, "\n", "\r\n")
	steps := []struct {
		name    string
		newArgs []string
		stdin   string
	}{
		{"add", []string{"knowledge", "add", "--topic", "Build", "--title", "Delta", "--date", "2026-05-05", "--body-file", "-"}, "b"},
		{"amend", []string{"knowledge", "amend", "--topic", "Architecture", "--fragment", "Beta", "--mode", "append", "--body-file", "-"}, "more"},
		{"rename-topic", []string{"knowledge", "rename-topic", "--from", "Architecture", "--to", "Build", "--title", "Beta rule"}, ""},
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			dir := knProject(t, false)
			knWrite(t, filepath.Join(dir, ".rota", "KNOWLEDGE.md"), crlf)
			if got := knFrozen(t, dir, s.stdin, s.newArgs...); got.RC != 0 {
				t.Fatalf("rc = %d: %s", got.RC, got.Stderr)
			}
			if strings.Contains(knTree(t, dir)["KNOWLEDGE.md"], "\r") {
				t.Error("CR survived the rewrite")
			}
		})
	}
}

func TestKnowledgeAmendRejectsEmptyBody(t *testing.T) {
	dir := knProject(t, false)
	before := knTree(t, dir)["KNOWLEDGE.md"]
	for _, body := range []string{"", "\n", "  \n\n"} {
		n := knNew(t, dir, body, "knowledge", "amend", "--topic", "Architecture", "--fragment", "Beta", "--mode", "append", "--body-file", "-")
		if n.rc != 2 {
			t.Errorf("body %q: rc=%d", body, n.rc)
		}
	}
	if knTree(t, dir)["KNOWLEDGE.md"] != before {
		t.Error("file changed")
	}
	ok := knNew(t, dir, "x", "knowledge", "amend", "--topic", "Architecture", "--fragment", "Beta", "--mode", "append", "--body-file", "-", "--json")
	if !strings.Contains(ok.stdout, `"changed": true`) {
		t.Errorf("%s", ok.stdout)
	}
}

// A deferred candidate must outlive the resolved ones: `clear --topic --title`
// drops that pair only, and the other entries stay listed.
func TestKnowledgeContradictionClearOnePair(t *testing.T) {
	dir := knProject(t, false)
	for _, title := range []string{"Alpha rule", "Beta rule"} {
		knNew(t, dir, "", "knowledge", "contradiction", "add", "--topic", "Architecture", "--title", title, "--text", "c")
	}
	got := knNew(t, dir, "", "knowledge", "contradiction", "clear", "--topic", "Architecture", "--title", "Alpha rule", "--json")
	if got.rc != 0 || !strings.Contains(got.stdout, `"cleared": 1`) {
		t.Fatalf("clear one: rc %d, stdout %s, stderr %s", got.rc, got.stdout, got.stderr)
	}
	list := knNew(t, dir, "", "knowledge", "contradiction", "list").stdout
	if strings.Contains(list, "Alpha rule") || !strings.Contains(list, "Beta rule") {
		t.Errorf("list after clearing Alpha only = %q, want Beta rule alone", list)
	}
	if got := knNew(t, dir, "", "knowledge", "contradiction", "clear", "--topic", "Architecture"); got.rc != 2 {
		t.Errorf("--topic without --title: rc %d, want 2", got.rc)
	}
	knNew(t, dir, "", "knowledge", "contradiction", "clear")
	if list := knNew(t, dir, "", "knowledge", "contradiction", "list").stdout; strings.TrimSpace(list) != "" {
		t.Errorf("bare clear left %q", list)
	}
}

func TestKnowledgeTierFoldReports(t *testing.T) {
	dir := knProject(t, false)
	if got := knNew(t, dir, "", "knowledge", "tier", "fold"); got.rc != 0 || !strings.Contains(got.stdout, "no buffered hits") {
		t.Fatalf("empty fold = %+v", got)
	}
	knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	hp := filepath.Join(dir, ".rota", "knowledge-hits.jsonl")
	f, err := os.OpenFile(hp, os.O_APPEND|os.O_WRONLY, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("{\"topic\":\"Arch\n")
	f.Close()
	got := knNew(t, dir, "", "knowledge", "tier", "fold")
	if got.rc != 0 || !strings.Contains(got.stdout, "folded 2 hit(s) into the sidecar: commit .rota/knowledge-tier.json") || !strings.Contains(got.stdout, "skipped 1 malformed buffer line(s)") {
		t.Fatalf("fold = %+v", got)
	}
	if _, err := os.Stat(hp); !os.IsNotExist(err) {
		t.Errorf("buffer not emptied: %v", err)
	}
	knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	js := knNew(t, dir, "", "--json", "knowledge", "tier", "fold")
	if !strings.Contains(js.stdout, `"hits": 1`) || !strings.Contains(js.stdout, `"changed": true`) || !strings.Contains(js.stdout, `"skipped": 0`) {
		t.Fatalf("json fold = %+v", js)
	}
}

// The fold output names the sidecar to commit, repo-relative, so the next
// step is a concrete command rather than "commit it".
func TestKnowledgeTierFoldNamesSidecar(t *testing.T) {
	dir := knProject(t, false)
	knNew(t, dir, "", "knowledge", "hit", "--topic", "Architecture", "--title", "Beta rule")
	got := knNew(t, dir, "", "knowledge", "tier", "fold")
	if !strings.Contains(got.stdout, "commit .rota/knowledge-tier.json") {
		t.Fatalf("fold output = %q, want the sidecar path to commit", got.stdout)
	}
}

// --repo umbrella names the shared root file from anywhere in the umbrella; it
// is the only way to reach it from inside a sub-repo.
func TestKnowledgeRepoUmbrella(t *testing.T) {
	for _, cwd := range []string{"", "web"} {
		t.Run("in "+cwd, func(t *testing.T) {
			root := knProject(t, true)
			deps := testDeps()
			if cwd != "" {
				deps.Git = func(context.Context, string, ...string) (git.Result, error) {
					return git.Result{Stdout: filepath.Join(root, cwd, ".git")}, nil
				}
			}
			run := func(want int, argv ...string) *jsonx.Object {
				t.Helper()
				return runOKWith(t, deps, filepath.Join(root, cwd), want, argv...)
			}
			before := knTree(t, root)
			run(0, "knowledge", "add", "--topic", "Build", "--title", "Shared tip", "--body-file", bodyFile(t, "Everywhere.\n"), "--repo", "umbrella")
			run(0, "glossary", "write", "Shared", "--def", "a term", "--repo", "umbrella")
			if d := run(0, "knowledge", "query", "Architecture", "--repo", "umbrella"); strings.Contains(get(d, "text").(string), "Web rule") {
				t.Errorf("umbrella query reads web's file: %v", d)
			}
			run(0, "block", "knowledge", "--repo", "umbrella")
			after := knTree(t, root)
			if s := after["KNOWLEDGE.md"]; !strings.Contains(s, "Shared tip") || !strings.Contains(s, "**Shared**") {
				t.Errorf("root KNOWLEDGE.md:\n%s", s)
			}
			web := filepath.Join("knowledge", "web", "KNOWLEDGE.md")
			if after[web] != before[web] {
				t.Errorf("web's file changed:\n%s", after[web])
			}
			for f := range after {
				if strings.HasPrefix(f, filepath.Join("..", "web")) {
					t.Errorf("block wrote the sub-repo's %s", f)
				}
			}
			// The word is a knowledge scope, not a sub-repo.
			run(ExitResolution, "knowledge", "query", "Architecture", "--repo", "nope")
			run(ExitResolution, "backlog", "list", "--repo", "umbrella")
			run(ExitUsage, "block", "decisions", "--repo", "umbrella")
			run(ExitUsage, "decisions", "query", "Architecture", "--repo", "umbrella")
		})
	}
	// Outside an umbrella it is exit 3 like any name, ahead of the verb's own checks.
	single := knProject(t, false)
	runOKWith(t, testDeps(), single, ExitResolution, "knowledge", "query", "Build", "--repo", "umbrella")
	runOKWith(t, testDeps(), single, ExitResolution, "knowledge", "add", "--repo", "umbrella")
}
