package rota_test

import (
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	rota "github.com/l4ci/rota"
	"github.com/l4ci/rota/internal/skills"
)

// The supported skill-file layout is owned by skills.SupportedFile. The binary
// (embed.go + Load) selects files by it directly; the validator and the Codex
// builder ask `rota skills layout`, which is backed by the same rule. These
// fixtures cross that one seam with a good and a bad tree and check that every
// packaging path ships or rejects the same files.

// rotaBin builds the binary once through scripts/rota-bin.sh; the validator
// and the Codex builder take it through ROTA_BIN instead of each building their own.
var rotaBin = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "layout-rota-")
	if err != nil {
		return "", err
	}
	layoutCleanup = append(layoutCleanup, dir)
	cmd := exec.Command("bash", "scripts/rota-bin.sh", dir)
	cmd.Env = append(os.Environ(), "ROTA_BIN=")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("rota-bin.sh: %v", err)
	}
	return strings.TrimSpace(string(out)), nil
})

var layoutCleanup []string

func TestMain(m *testing.M) {
	code := m.Run()
	for _, d := range layoutCleanup {
		os.RemoveAll(d)
	}
	os.Exit(code)
}

func rotaEnv(t *testing.T) []string {
	t.Helper()
	bin, err := rotaBin()
	if err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), "ROTA_BIN="+bin)
}

func put(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// layoutFixture is a one-skill source tree: SKILL.md citing a shared reference
// and a flat sibling, an agents/ policy, and the references symlink.
func layoutFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	put(t, root, "skills/rota-a/SKILL.md", "---\nname: rota-a\n---\nRead [topic](topic.md) and [shared](references/shared.md).\n")
	put(t, root, "skills/rota-a/topic.md", "topic\n")
	put(t, root, "skills/rota-a/agents/openai.yaml", "policy:\n  allow_implicit_invocation: true\n")
	put(t, root, "skills/references/shared.md", "shared\n")
	if err := os.Symlink("../references", filepath.Join(root, "skills/rota-a/references")); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("scripts/codex-plugin.sh")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "scripts/codex-plugin.sh", string(src))
	helper, err := os.ReadFile("scripts/rota-bin.sh")
	if err != nil {
		t.Fatal(err)
	}
	put(t, root, "scripts/rota-bin.sh", string(helper))
	if err := os.Chmod(filepath.Join(root, "scripts/rota-bin.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	put(t, root, "plugins/rota/.codex-plugin/plugin.json", "{}\n")
	return root
}

// buildCodexTree runs scripts/codex-plugin.sh from root into a fresh temp dir
// and returns that dir with the script's output and error.
func buildCodexTree(t *testing.T, root string, env []string) (string, []byte, error) {
	t.Helper()
	dst := t.TempDir()
	cmd := exec.Command("bash", filepath.Join(root, "scripts/codex-plugin.sh"), dst)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return dst, out, err
}

// codexFiles lists the files under base as sorted slash paths. Codex drops
// symlinks when it caches a plugin (#676), so each one fails the test.
func codexFiles(t *testing.T, base string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(base, p)
		if d.Type()&fs.ModeSymlink != 0 {
			t.Errorf("%s is a symlink in the Codex tree: Codex drops it when it caches the plugin", rel)
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	return files
}

// layoutVerdicts runs every packaging path over a source tree and returns what
// each shipped (sorted "<skill>/<path>" lists) or the error text of a rejection.
type layoutVerdicts struct {
	binary    []string
	codex     []string
	validator string // stderr, empty when accepted
	codexErr  string
}

func runLayout(t *testing.T, root string) layoutVerdicts {
	t.Helper()
	var v layoutVerdicts
	skillsFS := os.DirFS(filepath.Join(root, "skills"))
	set, err := skills.Load(skillsFS)
	if err != nil {
		t.Fatal(err)
	}
	v.binary = set.Paths()

	env := rotaEnv(t)
	cmd := exec.Command("python3", "test/validate-skills.py", "--layout", filepath.Join(root, "skills"))
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		v.validator = string(out)
	}

	dst, out, err := buildCodexTree(t, root, env)
	if err != nil {
		v.codexErr = string(out)
		return v
	}
	v.codex = codexFiles(t, filepath.Join(dst, "plugins/rota/skills"))
	return v
}

// rota:tree-scan
func TestSkillLayoutSupportedContentShips(t *testing.T) {
	v := runLayout(t, layoutFixture(t))
	if v.validator != "" || v.codexErr != "" {
		t.Fatalf("supported layout rejected: validator %q codex %q", v.validator, v.codexErr)
	}
	want := "rota-a/SKILL.md rota-a/agents/openai.yaml rota-a/references/shared.md rota-a/topic.md"
	if got := strings.Join(v.binary, " "); got != want {
		t.Errorf("binary ships %s, want %s", got, want)
	}
	if got := strings.Join(v.codex, " "); got != want {
		t.Errorf("Codex tree ships %s, want %s (the shared reference arrives as a real file)", got, want)
	}
}

// rota:tree-scan
func TestSkillLayoutNestedContentRejected(t *testing.T) {
	root := layoutFixture(t)
	put(t, root, "skills/rota-a/topic.md", "see [deep](sub/deep.md)\n")
	put(t, root, "skills/rota-a/sub/deep.md", "deep\n")
	v := runLayout(t, root)
	const nested = "rota-a/sub/deep.md"
	if !strings.Contains(v.validator, "skills/rota-a/sub/deep.md: unsupported skill content") {
		t.Errorf("validator did not name the nested file: %q", v.validator)
	}
	if !strings.Contains(v.codexErr, "unsupported skill content skills/rota-a/sub/deep.md") {
		t.Errorf("Codex builder accepted nested content: %q", v.codexErr)
	}
	for _, p := range v.binary {
		if p == nested {
			t.Errorf("binary ships %s: the layout owner and Load disagree", p)
		}
	}
}

// A symlinked skill folder is followed by the Codex builder's glob but not by
// a directory walk, so it would ship files from outside skills/. The owner
// rejects the link itself.
// rota:tree-scan
func TestSkillLayoutSymlinkedSkillRejected(t *testing.T) {
	root := layoutFixture(t)
	put(t, root, "ext/notes.txt", "outside\n")
	put(t, root, "ext/sub/deep.md", "deep\n")
	if err := os.Symlink("../ext", filepath.Join(root, "skills/rota-b")); err != nil {
		t.Fatal(err)
	}
	v := runLayout(t, root)
	if !strings.Contains(v.validator, "skills/rota-b: unsupported skill content") {
		t.Errorf("validator accepted a symlinked skill folder: %q", v.validator)
	}
	if v.codexErr == "" {
		t.Errorf("Codex builder shipped a symlinked skill folder: %v", v.codex)
	}
}

// The real tree: nothing the owner rejects, and every file it accepts reaches
// the embedded FS (embed.go's patterns) and the Codex build.
// rota:tree-scan
func TestSkillLayoutRealTree(t *testing.T) {
	skillsFS := os.DirFS("skills")
	dst, b, err := buildCodexTree(t, ".", rotaEnv(t))
	if err != nil {
		t.Fatalf("codex-plugin.sh rejected the real tree: %v\n%s", err, b)
	}
	n := 0
	fs.WalkDir(skillsFS, ".", func(p string, d fs.DirEntry, err error) error {
		skill, rel, ok := strings.Cut(p, "/")
		if err != nil || d.IsDir() || !ok || !strings.HasPrefix(skill, "rota-") || !skills.SupportedFile(rel) {
			return nil
		}
		n++
		if _, err := fs.Stat(rota.FS, "skills/"+p); err != nil {
			t.Errorf("%s is supported but not embedded: %v", p, err)
		}
		if _, err := os.Stat(filepath.Join(dst, "plugins/rota/skills", filepath.FromSlash(p))); err != nil {
			t.Errorf("%s is supported but missing from the Codex tree: %v", p, err)
		}
		return nil
	})
	if n == 0 {
		t.Fatal("no supported skill files found, the check proves nothing")
	}
}

// The Codex build and Load agree on what each skill ships: the built tree holds
// exactly Load's files, so a reference no skill reaches stays out of the bundle.
// rota:tree-scan
func TestCodexTreeMatchesLoadClosure(t *testing.T) {
	root := layoutFixture(t)
	put(t, root, "skills/references/unused.md", "no skill cites this\n")
	v := runLayout(t, root)
	if v.codexErr != "" {
		t.Fatalf("codex build: %s", v.codexErr)
	}
	if got, want := strings.Join(v.codex, " "), strings.Join(v.binary, " "); got != want {
		t.Errorf("Codex tree ships %s, Load ships %s", got, want)
	}
	for _, p := range v.codex {
		if strings.HasSuffix(p, "unused.md") {
			t.Errorf("Codex tree ships uncited reference %s", p)
		}
	}
	real := runLayout(t, ".")
	if got, want := strings.Join(real.codex, " "), strings.Join(real.binary, " "); got != want {
		t.Errorf("real tree: Codex and Load differ: %v", symDiff(real.codex, real.binary))
	}
}

// scripts/codex-plugin.sh builds the Codex tree at release time (release.yml
// publishes it to the codex branch); this builds it into a temp dir and checks
// what Codex would install: no symlinks, every skill references/ link resolves.
// rota:tree-scan
func TestCodexPluginTree(t *testing.T) {
	out, b, err := buildCodexTree(t, ".", rotaEnv(t))
	if err != nil {
		t.Fatalf("codex-plugin.sh: %v\n%s", err, b)
	}
	root := filepath.Join(out, "plugins", "rota")
	got := map[string]bool{}
	for _, rel := range codexFiles(t, root) {
		got[rel] = true
	}
	if !got[".codex-plugin/plugin.json"] {
		t.Error("manifest missing from the built tree")
	}
	// Every references/ link a skill file makes resolves in the built copy.
	for rel := range got {
		if !strings.HasSuffix(rel, ".md") || strings.Contains(rel, "/references/") {
			continue
		}
		b, _ := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		for _, ref := range skills.Links(b) {
			if !strings.HasPrefix(ref, "references/") {
				continue
			}
			if !got[path.Join(path.Dir(rel), ref)] {
				t.Errorf("%s links %s, absent from the Codex tree", rel, ref)
			}
		}
	}
	if got["skills/rota-install/SKILL.md"] {
		t.Error("rota-install is Claude-only (CLAUDE_PLUGIN_ROOT); keep it out of the Codex tree")
	}
}

// symDiff names the paths in exactly one of two sorted lists.
func symDiff(a, b []string) []string {
	in := func(l []string) map[string]bool {
		m := map[string]bool{}
		for _, p := range l {
			m[p] = true
		}
		return m
	}
	ma, mb := in(a), in(b)
	var d []string
	for p := range ma {
		if !mb[p] {
			d = append(d, "+codex:"+p)
		}
	}
	for p := range mb {
		if !ma[p] {
			d = append(d, "+load:"+p)
		}
	}
	sort.Strings(d)
	return d
}

// A rota binary whose `skills files` fails must fail the build, not publish a
// bundle holding only the manifest.
// rota:tree-scan
func TestCodexPluginFailingListingFails(t *testing.T) {
	root := layoutFixture(t)
	stub := filepath.Join(t.TempDir(), "rota")
	put(t, filepath.Dir(stub), "rota", "#!/bin/sh\n[ \"$2\" = files ] && exit 1\nexit 0\n")
	if err := os.Chmod(stub, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", filepath.Join(root, "scripts/codex-plugin.sh"), t.TempDir())
	cmd.Env = append(rotaEnv(t), "ROTA_BIN="+stub)
	if b, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("script exited 0 with a failing listing: %s", b)
	}
}

// A symlinked skill file is refused, not followed to a file outside skills/.
// rota:tree-scan
func TestSkillLayoutSymlinkedFileRejected(t *testing.T) {
	root := layoutFixture(t)
	put(t, root, "outside.md", "secret\n")
	if err := os.Symlink("../../outside.md", filepath.Join(root, "skills/rota-a/leak.md")); err != nil {
		t.Fatal(err)
	}
	v := runLayout(t, root)
	if !strings.Contains(v.validator, "skills/rota-a/leak.md: unsupported skill content") {
		t.Errorf("validator accepted a symlinked file: %q", v.validator)
	}
	if v.codexErr == "" {
		t.Errorf("Codex builder shipped a symlinked file: %v", v.codex)
	}
}

// scripts/rota-bin.sh is the one place that resolves the binary: ROTA_BIN wins
// untouched, else it builds ./cmd/rota into the directory the caller names.
// rota:tree-scan
func TestRotaBinHelper(t *testing.T) {
	t.Run("ROTA_BIN wins", func(t *testing.T) {
		cmd := exec.Command("bash", "scripts/rota-bin.sh", t.TempDir())
		cmd.Env = append(os.Environ(), "ROTA_BIN=/nonexistent/rota")
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); err != nil || got != "/nonexistent/rota" {
			t.Errorf("got %q, %v; want ROTA_BIN echoed without building", got, err)
		}
	})
	t.Run("builds into the given dir", func(t *testing.T) {
		dir := t.TempDir()
		cmd := exec.Command("bash", "scripts/rota-bin.sh", dir)
		cmd.Env = append(os.Environ(), "ROTA_BIN=")
		out, err := cmd.Output()
		want := filepath.Join(dir, "rota")
		if got := strings.TrimSpace(string(out)); err != nil || got != want {
			t.Fatalf("got %q, %v; want %q", got, err, want)
		}
		if _, err := os.Stat(want); err != nil {
			t.Errorf("binary not built: %v", err)
		}
	})
}
