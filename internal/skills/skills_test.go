package skills

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
)

func fakeFS(extra map[string]string) fstest.MapFS {
	m := fstest.MapFS{
		"rota-a/SKILL.md":       {Data: []byte("# a\nsee [x](../references/x.md) and `references/y.md`\n")},
		"rota-a/extra.md":       {Data: []byte("also references/z.md\n")},
		"rota-b/SKILL.md":       {Data: []byte("# b\nnothing cited, README.md is not a reference here\n")},
		"references/x.md":       {Data: []byte("x cites [w](w.md) and `v.md` and ../references/y.md and gone.md\n")},
		"references/y.md":       {Data: []byte("y\n")},
		"references/z.md":       {Data: []byte("z\n")},
		"references/w.md":       {Data: []byte("w\n")},
		"references/v.md":       {Data: []byte("v cites x.md\n")},
		"references/unused.md":  {Data: []byte("unused\n")},
		"references/README.md":  {Data: []byte("readme\n")},
		"notaskill/SKILL.md":    {Data: []byte("ignored\n")},
		"rota-nofile/other.md":  {Data: []byte("no SKILL.md, skipped\n")},
		"references/sub/not.md": {Data: []byte("dir, skipped\n")},
	}
	for p, c := range extra {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	return m
}

func loadFake(t *testing.T, extra map[string]string) *Set {
	t.Helper()
	s, err := Load(fakeFS(extra))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestLayoutClosure(t *testing.T) {
	s := loadFake(t, nil)
	want := []string{
		"rota-a/SKILL.md", "rota-a/extra.md",
		"rota-a/references/v.md", "rota-a/references/w.md", "rota-a/references/x.md", "rota-a/references/y.md", "rota-a/references/z.md",
		"rota-b/SKILL.md",
	}
	sort.Strings(want)
	if got := s.Paths(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("paths\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := strings.Join(s.Skills(), ","); got != "rota-a,rota-b" {
		t.Errorf("skills %s", got)
	}
}

func TestDigestStable(t *testing.T) {
	a, b := loadFake(t, nil), loadFake(t, nil)
	if a.Digest() == "" || a.Digest() != b.Digest() {
		t.Errorf("digest unstable: %s vs %s", a.Digest(), b.Digest())
	}
	if c := loadFake(t, map[string]string{"references/y.md": "changed\n"}); c.Digest() == a.Digest() {
		t.Error("a changed reference must change the digest")
	}
	if c := loadFake(t, map[string]string{"references/unused.md": "changed\n"}); c.Digest() != a.Digest() {
		t.Error("an uninstalled reference must not change the digest")
	}
}

var citeRe = regexp.MustCompile(`references/([A-Za-z0-9][A-Za-z0-9._-]*\.md)`)

// Every references/<name>.md an installed file cites resolves inside its skill.
// rota:tree-scan
func TestEmbeddedInstallResolvesEveryReference(t *testing.T) {
	shared := embeddedRefs(t)
	s, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	roots, err := Roots(User, "all", home, []string{filepath.Join(home, ".claude")}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	for _, r := range roots {
		for _, problem := range installedReferenceProblems(t, s, r.Path, shared) {
			t.Error(problem)
		}
	}
}

// rota:tree-scan
func TestInstalledReferenceAssertion(t *testing.T) {
	shared := embeddedRefs(t)
	for _, omit := range []bool{false, true} {
		t.Run(fmt.Sprintf("omit=%t", omit), func(t *testing.T) {
			s, err := Load(fstest.MapFS{
				"rota-fixture/SKILL.md":               {Data: []byte("See references/authoring-conventions.md and references/example-only.md.\n")},
				"references/authoring-conventions.md": {Data: []byte("A real shared reference name.\n")},
			})
			if err != nil {
				t.Fatal(err)
			}
			if omit {
				delete(s.files, "rota-fixture/references/authoring-conventions.md")
				s.paths = []string{"rota-fixture/SKILL.md"}
			}
			roots := oneRoot(t)
			if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
				t.Fatal(err)
			}
			got := installedReferenceProblems(t, s, roots[0].Path, shared)
			var want []string
			if omit {
				want = []string{"rota-fixture/SKILL.md cites references/authoring-conventions.md, missing from rota-fixture"}
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("installed reference problems = %q, want %q", got, want)
			}
		})
	}
}

// Both the embedded installation and the omission fixture use this assertion.
func installedReferenceProblems(t *testing.T, s *Set, root string, shared map[string]bool) []string {
	t.Helper()
	var problems []string
	n := 0
	for _, p := range s.Paths() {
		skill := strings.SplitN(p, "/", 2)[0]
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		if want, _ := s.File(p); string(b) != string(want) {
			problems = append(problems, fmt.Sprintf("%s: installed bytes differ from embedded", p))
		}
		for _, m := range citeRe.FindAllStringSubmatch(string(b), -1) {
			// Only names that exist as shared references count; prose such as
			// "a references/x.md" example would not.
			if _, ok := s.File(skill + "/references/" + m[1]); !ok {
				if shared[m[1]] {
					problems = append(problems, fmt.Sprintf("%s cites references/%s, missing from %s", p, m[1], skill))
				}
			}
			n++
		}
	}
	if n == 0 {
		problems = append(problems, fmt.Sprintf("%s: no reference citation found, the check proves nothing", root))
	}
	return problems
}

func embeddedRefs(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	entries, err := os.ReadDir("../../skills/references")
	if err != nil {
		t.Fatalf("read shared reference inventory: %v", err)
	}
	for _, e := range entries {
		out[e.Name()] = true
	}
	return out
}

func status(t *testing.T, rs []RootResult, path string) string {
	t.Helper()
	for _, f := range rs[0].Files {
		if f.Path == path {
			return f.Status
		}
	}
	t.Fatalf("no result for %s in %v", path, rs[0].Files)
	return ""
}

func oneRoot(t *testing.T) []Root {
	t.Helper()
	rs, err := Roots(User, Claude, "", []string{filepath.Join(t.TempDir(), ".claude")}, "")
	if err != nil {
		t.Fatal(err)
	}
	return rs
}

func TestInstallIdempotentAndManifest(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	res, err := s.Install(roots, Options{Mode: ModeFull, Version: "5.0.0"})
	if err != nil || !res[0].Changed || res[0].BlockedBy != "" {
		t.Fatalf("%+v %v", res, err)
	}
	if st := status(t, res, "rota-a/SKILL.md"); st != Created {
		t.Errorf("first install: %s", st)
	}
	m, ok, _ := ReadManifest(roots[0].Path)
	if !ok || m.Schema != ManifestSchema || m.Version != "5.0.0" || m.Digest != s.Digest() || m.Agent != Claude || len(m.Files) != len(s.Paths()) {
		t.Errorf("manifest %+v", m)
	}
	res, err = s.Install(roots, Options{Mode: ModeFull, Version: "5.0.0"})
	if err != nil || res[0].Changed {
		t.Fatalf("second install changed: %+v %v", res, err)
	}
	if st := status(t, res, "rota-a/SKILL.md"); st != Unchanged {
		t.Errorf("second install: %s", st)
	}
}

func TestEditedAndUnmanagedKeptUnlessOverwrite(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(root, "rota-a", "SKILL.md")
	os.WriteFile(edited, []byte("mine\n"), 0o644)
	os.Remove(filepath.Join(root, "rota-b", "SKILL.md"))
	// Unmanaged: a file on disk that the manifest never listed.
	m, _, _ := ReadManifest(root)
	delete(m.Files, "rota-a/extra.md")
	writeManifest(root, m)
	os.WriteFile(filepath.Join(root, "rota-a", "extra.md"), []byte("theirs\n"), 0o644)

	res, err := s.Install(roots, Options{Mode: ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	r := res[0]
	if r.BlockedBy != Edited || len(r.Kept) != 2 {
		t.Fatalf("blocked %q kept %v", r.BlockedBy, r.Kept)
	}
	if status(t, res, "rota-a/SKILL.md") != Edited || status(t, res, "rota-a/extra.md") != Unmanaged || status(t, res, "rota-b/SKILL.md") != Created {
		t.Errorf("states %v", r.Files)
	}
	if b, _ := os.ReadFile(edited); string(b) != "mine\n" {
		t.Error("edited file was overwritten")
	}
	// The next run still sees it as edited.
	if res, _ = s.Install(roots, Options{Mode: ModeFull}); status(t, res, "rota-a/SKILL.md") != Edited {
		t.Error("edited not sticky")
	}

	res, err = s.Install(roots, Options{Mode: ModeFull, Overwrite: true})
	if err != nil || len(res[0].Kept) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if status(t, res, "rota-a/SKILL.md") != Replaced || status(t, res, "rota-a/extra.md") != Replaced {
		t.Errorf("states %v", res[0].Files)
	}
	want, _ := s.File("rota-a/SKILL.md")
	if b, _ := os.ReadFile(edited); string(b) != string(want) {
		t.Error("--overwrite did not restore the file")
	}
}

func TestLegacySymlinkReplaced(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	target := filepath.Join(t.TempDir(), "checkout", "rota-a")
	os.MkdirAll(target, 0o755)
	os.WriteFile(filepath.Join(target, "SKILL.md"), []byte("legacy\n"), 0o644)
	os.MkdirAll(root, 0o755)
	os.Symlink(target, filepath.Join(root, "rota-a"))
	res, err := s.Install(roots, Options{Mode: ModeFull})
	if err != nil || res[0].BlockedBy != "" {
		t.Fatalf("%+v %v", res[0], err)
	}
	if status(t, res, "rota-a") != Replaced || status(t, res, "rota-a/SKILL.md") != Created {
		t.Errorf("%v", res[0].Files)
	}
	if fi, _ := os.Lstat(filepath.Join(root, "rota-a")); fi.Mode()&os.ModeSymlink != 0 {
		t.Error("symlink still there")
	}
	if b, _ := os.ReadFile(filepath.Join(target, "SKILL.md")); string(b) != "legacy\n" {
		t.Error("wrote through the symlink")
	}
}

func TestForeignSymlinkNotWrittenThrough(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	target := t.TempDir() // a directory without SKILL.md
	os.MkdirAll(root, 0o755)
	os.Symlink(target, filepath.Join(root, "rota-b"))
	res, _ := s.Install(roots, Options{Mode: ModeFull})
	if res[0].BlockedBy != Unmanaged || status(t, res, "rota-b/SKILL.md") != Unmanaged {
		t.Errorf("%+v", res[0])
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Error("wrote through the symlink")
	}
}

func TestUpdateRefreshesOnlyInstalledRoots(t *testing.T) {
	s := loadFake(t, nil)
	home := t.TempDir()
	roots, _ := Roots(User, "all", home, []string{filepath.Join(home, ".claude")}, "")
	if res, err := s.Update(roots, Options{Mode: ModeFull}); err != nil || len(res) != 0 {
		t.Fatalf("update with nothing installed: %v %v", res, err)
	}
	if _, err := os.Stat(roots[0].Path); err == nil {
		t.Error("update created a root")
	}
	if _, err := s.Install(roots[:1], Options{Mode: ModeFull, Version: "1"}); err != nil {
		t.Fatal(err)
	}
	s2 := loadFake(t, map[string]string{"references/y.md": "newer\n"})
	res, err := s2.Update(roots, Options{Mode: ModeFull, Version: "2"})
	if err != nil || len(res) != 1 || res[0].Agent != Claude {
		t.Fatalf("%+v %v", res, err)
	}
	if status(t, res, "rota-a/references/y.md") != Updated {
		t.Errorf("%v", res[0].Files)
	}
	if HasManifest(roots[1].Path) {
		t.Error("update created the codex root")
	}
	if m, _, _ := ReadManifest(roots[0].Path); m.Version != "2" || m.Digest != s2.Digest() {
		t.Errorf("manifest %+v", m)
	}
}

func TestUpdateRemovesDroppedFiles(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	s.Install(roots, Options{Mode: ModeFull})
	// The new set drops rota-b and the z and w references; the user edited w.
	fsys := fakeFS(nil)
	delete(fsys, "rota-b/SKILL.md")
	delete(fsys, "references/z.md")
	delete(fsys, "references/w.md")
	next, err := Load(fsys)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "rota-a", "references", "w.md"), []byte("mine\n"), 0o644)
	res, err := next.Install(roots, Options{Mode: ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	if status(t, res, "rota-b/SKILL.md") != Removed || status(t, res, "rota-a/references/z.md") != Removed {
		t.Errorf("%v", res[0].Files)
	}
	if status(t, res, "rota-a/references/w.md") != Edited {
		t.Errorf("edited drop: %v", res[0].Files)
	}
	if _, err := os.Stat(filepath.Join(root, "rota-b")); err == nil {
		t.Error("empty skill directory left behind")
	}
	if _, err := os.Stat(filepath.Join(root, "rota-a", "references", "w.md")); err != nil {
		t.Error("edited file removed")
	}
}

func TestUninstall(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	s.Install(roots, Options{Mode: ModeFull})
	os.WriteFile(filepath.Join(root, "rota-a", "SKILL.md"), []byte("mine\n"), 0o644)
	os.WriteFile(filepath.Join(root, "rota-a", "stranger.md"), []byte("not ours\n"), 0o644)
	res, err := Uninstall(roots, Options{Mode: ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	r := res[0]
	if !r.Installed || len(r.Kept) != 1 || r.Kept[0] != "rota-a/SKILL.md" || len(r.Removed) != len(s.Paths())-1 {
		t.Fatalf("%+v", r)
	}
	m, ok, _ := ReadManifest(root)
	if !ok || len(m.Files) != 1 {
		t.Errorf("manifest should keep only the edited path: %+v", m)
	}
	for _, p := range []string{"rota-a/SKILL.md", "rota-a/stranger.md"} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Errorf("%s removed", p)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "rota-b")); err == nil {
		t.Error("empty skill directory left behind")
	}
	// With --overwrite the edited file goes; the stranger never does.
	res, _ = Uninstall(roots, Options{Mode: ModeFull, Overwrite: true})
	if len(res[0].Kept) != 0 || HasManifest(root) {
		t.Errorf("%+v", res[0])
	}
	if _, err := os.Stat(filepath.Join(root, "rota-a", "stranger.md")); err != nil {
		t.Error("unmanaged file removed")
	}
	if _, err := os.Stat(filepath.Join(root, "rota-a", "SKILL.md")); err == nil {
		t.Error("edited file survived --overwrite")
	}
	// A root without a manifest is skipped.
	if res, _ = Uninstall(oneRoot(t), Options{Mode: ModeFull}); res[0].Installed {
		t.Error("uninstall found a manifest in an empty root")
	}
}

func TestStatusDevBuildComparesByDigest(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	rep, _ := s.Status(roots, nil, "")
	if rep.Roots[0].Installed || rep.Roots[0].Current {
		t.Errorf("%+v", rep.Roots[0])
	}
	s.Install(roots, Options{Mode: ModeFull, Version: ""})
	rep, _ = s.Status(roots, nil, "")
	if !rep.Roots[0].Installed || !rep.Roots[0].Current || rep.Digest != s.Digest() {
		t.Errorf("%+v", rep)
	}
	s2 := loadFake(t, map[string]string{"references/y.md": "newer\n"})
	rep, _ = s2.Status(roots, nil, "")
	if rep.Roots[0].Current {
		t.Error("a different digest must not be current, version empty or not")
	}
	os.WriteFile(filepath.Join(roots[0].Path, "rota-a", "SKILL.md"), []byte("mine\n"), 0o644)
	os.Remove(filepath.Join(roots[0].Path, "rota-b", "SKILL.md"))
	rep, _ = s.Status(roots, nil, "")
	if got := rep.Roots[0]; len(got.Edited) != 1 || got.Edited[0] != "rota-a/SKILL.md" || len(got.Missing) != 1 || got.Missing[0] != "rota-b/SKILL.md" {
		t.Errorf("%+v", got)
	}
}

// HOME unset with Claude dirs known: Roots drops the Codex user root and
// Status reports it unavailable; asking for Claude alone reports nothing.
func TestStatusHomeUnsetReportsCodexUnavailable(t *testing.T) {
	s := loadFake(t, nil)
	dirs := []string{filepath.Join(t.TempDir(), ".claude")}
	for _, c := range []struct {
		scope, agent string
		want         []Unavailable
	}{
		{"", "", []Unavailable{{Agent: Codex, Reason: "HOME unset, so no Codex user root"}}},
		{User, "all", []Unavailable{{Agent: Codex, Reason: "HOME unset, so no Codex user root"}}},
		{User, Claude, nil},
	} {
		roots, err := Roots(c.scope, c.agent, "", dirs, "")
		if err != nil {
			t.Fatalf("%q/%q: %v", c.scope, c.agent, err)
		}
		rep, err := s.Status(roots, UnavailableAgents(c.scope, c.agent, "", dirs), "")
		if err != nil {
			t.Fatalf("%q/%q: %v", c.scope, c.agent, err)
		}
		for _, r := range rep.Roots {
			if r.Agent == Codex {
				t.Errorf("%q/%q: Codex root %s listed with HOME unset", c.scope, c.agent, r.Path)
			}
		}
		if !reflect.DeepEqual(rep.Unavailable, c.want) {
			t.Errorf("%q/%q: unavailable %v, want %v", c.scope, c.agent, rep.Unavailable, c.want)
		}
	}
	// With HOME known nothing is unavailable.
	if u := UnavailableAgents("", "", "/h", dirs); u != nil {
		t.Errorf("home set: %v", u)
	}
}

func TestRoots(t *testing.T) {
	rs, err := Roots("", "", "/h", []string{"/h/.claude"}, "/p")
	if err != nil || len(rs) != 4 {
		t.Fatalf("%v %v", rs, err)
	}
	want := []string{"/h/.claude/skills", "/h/.agents/skills", "/p/.claude/skills", "/p/.agents/skills"}
	for i, r := range rs {
		if r.Path != want[i] {
			t.Errorf("%d: %s, want %s", i, r.Path, want[i])
		}
	}
	if rs, _ = Roots("", "codex", "/h", []string{"/h/.claude"}, ""); len(rs) != 1 || rs[0].Scope != User || rs[0].Agent != Codex {
		t.Errorf("%v", rs)
	}
	if _, err = Roots(Project, "all", "/h", []string{"/h/.claude"}, ""); err != ErrNoProject {
		t.Errorf("err %v", err)
	}
	// CLAUDE_CONFIG_DIR moves only the Claude root.
	rs, _ = Roots(User, "all", "/h", []string{"/cfg"}, "")
	if len(rs) != 2 || rs[0].Path != "/cfg/skills" || rs[1].Path != "/h/.agents/skills" {
		t.Errorf("%v", rs)
	}
	// Account dirs each get a Claude root, in order, ahead of the Codex root.
	rs, _ = Roots(User, "all", "/h", []string{"/cfg", "/acct"}, "")
	if len(rs) != 3 || rs[0].Path != "/cfg/skills" || rs[1].Path != "/acct/skills" || rs[2].Path != "/h/.agents/skills" {
		t.Errorf("account dirs: %v", rs)
	}
	if _, err = Roots(User, "all", "", nil, ""); err != ErrNoHome {
		t.Errorf("no home: %v", err)
	}
	if _, err = Roots("", "claude", "", nil, "/p"); err != ErrNoHome {
		t.Errorf("no home, both scopes: %v", err)
	}
	// Codex base unknown but Claude base known: "all" keeps the Claude roots,
	// "codex" alone still needs its base.
	if rs, err = Roots(User, "all", "", []string{"/cfg"}, ""); err != nil || len(rs) != 1 || rs[0].Path != "/cfg/skills" || rs[0].Agent != Claude {
		t.Errorf("all without codex base: %v %v", rs, err)
	}
	if _, err = Roots(User, "codex", "", []string{"/cfg"}, ""); err != ErrNoHome {
		t.Errorf("codex without base: %v", err)
	}
	if rs, err = Roots(User, "claude", "", []string{"/cfg"}, ""); err != nil || len(rs) != 1 {
		t.Errorf("claude root needs no HOME when CLAUDE_CONFIG_DIR is set: %v %v", rs, err)
	}
}

// A manifest key that climbs out of the root must never reach a file outside it.
func TestManifestTraversalIgnored(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	root := roots[0].Path
	s.Install(roots, Options{Mode: ModeFull})
	outside := filepath.Join(filepath.Dir(root), "victim.txt")
	os.WriteFile(outside, []byte("keep\n"), 0o644)
	m, _, _ := ReadManifest(root)
	h := hashBytes([]byte("keep\n"))
	for _, k := range []string{"../victim.txt", "rota-a/../../victim.txt", "/etc/passwd", "other/x.md", "rota-a"} {
		m.Files[k] = h
	}
	writeManifest(root, m)
	if got, _, _ := ReadManifest(root); len(got.Files) != len(s.Paths()) {
		t.Errorf("unsafe keys survived: %d files", len(got.Files))
	}
	if _, err := s.Install(roots, Options{Mode: ModeFull, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if rep, _ := s.Status(roots, nil, ""); len(rep.Roots[0].Edited)+len(rep.Roots[0].Missing) != 0 {
		t.Errorf("%+v", rep.Roots[0])
	}
	if _, err := Uninstall(roots, Options{Mode: ModeFull, Overwrite: true}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep\n" {
		t.Errorf("a file outside the root was touched: %v %q", err, b)
	}
}

// A symlinked directory between the root and a managed file is never followed.
func TestSymlinkedParentNotFollowed(t *testing.T) {
	names := []string{"x.md", "y.md", "w.md", "v.md", "z.md"}
	setup := func() (*Set, []Root, string) {
		s := loadFake(t, nil)
		roots := oneRoot(t)
		s.Install(roots, Options{Mode: ModeFull})
		target := t.TempDir()
		for _, f := range names {
			os.WriteFile(filepath.Join(target, f), []byte("outside\n"), 0o644)
		}
		refs := filepath.Join(roots[0].Path, "rota-a", "references")
		os.RemoveAll(refs)
		os.Symlink(target, refs)
		return s, roots, target
	}
	untouched := func(target string) {
		t.Helper()
		for _, f := range names {
			if b, err := os.ReadFile(filepath.Join(target, f)); err != nil || string(b) != "outside\n" {
				t.Errorf("%s outside the root was touched: %v %q", f, err, b)
			}
		}
	}

	s, roots, target := setup()
	res, err := s.Install(roots, Options{Mode: ModeFull, Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if status(t, res, "rota-a/references/x.md") != Unmanaged {
		t.Errorf("%v", res[0].Files)
	}
	untouched(target)

	s, roots, target = setup()
	if rep, _ := s.Status(roots, nil, ""); len(rep.Roots[0].Edited) == 0 {
		t.Error("status should flag the symlinked paths")
	}
	res2, err := Uninstall(roots, Options{Mode: ModeFull, Overwrite: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res2[0].Kept) == 0 {
		t.Error("uninstall should keep the symlinked paths")
	}
	untouched(target)
}

func TestUninstallPreservesLockSidecar(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	s.Install(roots, Options{Mode: ModeFull})
	Uninstall(roots, Options{Mode: ModeFull})
	if _, err := os.Stat(filepath.Join(roots[0].Path, ManifestName+".lock")); err != nil {
		t.Errorf("stable lock sidecar removed: %v", err)
	}
}

// A skill's agents/openai.yaml (Codex invocation policy, #677) ships with the
// skill to every root, beside the SKILL.md whose frontmatter carries the Claude flag.
func TestAgentsYamlShips(t *testing.T) {
	s := loadFake(t, map[string]string{
		"rota-a/agents/openai.yaml":      "policy:\n  allow_implicit_invocation: false\n",
		"rota-a/agents/notes.txt":        "not yaml, skipped\n",
		"rota-b/agents/nested/deep.yaml": "nested, skipped\n",
	})
	if _, ok := s.File("rota-a/agents/openai.yaml"); !ok {
		t.Fatalf("agents/openai.yaml missing from set: %v", s.Paths())
	}
	for _, p := range s.Paths() {
		if strings.HasSuffix(p, "notes.txt") || strings.HasSuffix(p, "deep.yaml") {
			t.Errorf("unexpected %s in set", p)
		}
	}
	home := t.TempDir()
	roots, err := Roots(User, "all", home, []string{filepath.Join(home, ".claude")}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	for _, r := range roots {
		b, err := os.ReadFile(filepath.Join(r.Path, "rota-a", "agents", "openai.yaml"))
		if err != nil || !strings.Contains(string(b), "allow_implicit_invocation: false") {
			t.Errorf("%s: agents/openai.yaml not installed: %v", r.Path, err)
		}
	}
}

func modeRoot(t *testing.T) []Root {
	return []Root{{Path: t.TempDir(), Agent: Codex, Scope: User}}
}

func skillText(t *testing.T, r Root, p string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.Path, p))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func isStub(text string) bool { return strings.Contains(text, "rota skills get") }

func TestInstallDefaultsToStub(t *testing.T) {
	s := loadFake(t, map[string]string{"rota-a/SKILL.md": "---\nname: rota-a\n---\n# a\nsee [x](../references/x.md)\n", "rota-b/SKILL.md": "---\nname: rota-b\n---\n# b\n"})
	stub, full := modeRoot(t), modeRoot(t)
	if _, err := s.Install(stub, Options{}); err != nil {
		t.Fatal(err)
	}
	if txt := skillText(t, stub[0], "rota-a/SKILL.md"); !isStub(txt) {
		t.Errorf("default install wrote full text: %q", txt)
	}
	if m, _, _ := ReadManifest(stub[0].Path); m.Mode != ModeStub {
		t.Errorf("manifest mode %q, want stub", m.Mode)
	}
	if _, err := os.Stat(filepath.Join(stub[0].Path, "rota-a", "extra.md")); err == nil {
		t.Error("stub install kept a sibling file")
	}
	if _, err := s.Install(full, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	if txt := skillText(t, full[0], "rota-a/SKILL.md"); isStub(txt) {
		t.Errorf("full install wrote a stub: %q", txt)
	}
	if m, _, _ := ReadManifest(full[0].Path); m.Mode != ModeFull {
		t.Errorf("manifest mode %q, want full", m.Mode)
	}
}

func TestInstallKeepsRecordedMode(t *testing.T) {
	s := stubSet(t, "# a\n", "# b\n", nil)
	full, stub, legacy, fresh := modeRoot(t)[0], modeRoot(t)[0], modeRoot(t)[0], modeRoot(t)[0]
	for _, r := range []Root{full, legacy} {
		if _, err := s.Install([]Root{r}, Options{Mode: ModeFull}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Install([]Root{stub}, Options{Mode: ModeStub}); err != nil {
		t.Fatal(err)
	}
	m, _, err := ReadManifest(legacy.Path)
	if err != nil {
		t.Fatal(err)
	}
	m.Mode = ""
	if err := writeManifest(legacy.Path, m); err != nil {
		t.Fatal(err)
	}

	res, err := s.Install([]Root{full, stub, legacy, fresh}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 4 {
		t.Fatalf("got %d roots, want 4", len(res))
	}
	for i, want := range []string{ModeFull, ModeStub, ModeFull, ModeStub} {
		r := res[i]
		m, found, err := ReadManifest(r.Root.Path)
		wantManifest := []string{ModeFull, ModeStub, "", ModeStub}[i]
		if err != nil || !found || m.Mode != wantManifest || r.Mode != want {
			t.Errorf("root %d: result mode %q, manifest %+v, found %v, error %v; want mode %q, manifest mode %q", i, r.Mode, m, found, err, want, wantManifest)
		}
		if got := isStub(skillText(t, r.Root, "rota-a/SKILL.md")); got != (want == ModeStub) {
			t.Errorf("root %d: stub text %v, want mode %q", i, got, want)
		}
		if want == ModeFull {
			if got := skillText(t, r.Root, "rota-a/extra.md"); got != "also references/z.md\n" {
				t.Errorf("root %d: full sibling %q", i, got)
			}
		}
	}
}

func TestUpdateKeepsRecordedMode(t *testing.T) {
	s := loadFake(t, map[string]string{"rota-a/SKILL.md": "---\nname: rota-a\n---\n# a\n", "rota-b/SKILL.md": "---\nname: rota-b\n---\n# b\n"})
	stub, full := modeRoot(t)[0], modeRoot(t)[0]
	s.Install([]Root{stub}, Options{Mode: ModeStub})
	s.Install([]Root{full}, Options{Mode: ModeFull})
	if _, err := s.Update([]Root{stub, full}, Options{}); err != nil {
		t.Fatal(err)
	}
	if !isStub(skillText(t, stub, "rota-a/SKILL.md")) || isStub(skillText(t, full, "rota-a/SKILL.md")) {
		t.Error("update changed a root's mode")
	}
	for r, want := range map[Root]string{stub: ModeStub, full: ModeFull} {
		if m, _, _ := ReadManifest(r.Path); m.Mode != want {
			t.Errorf("%s: manifest mode %q, want %q", r.Path, m.Mode, want)
		}
	}
	if _, err := s.Update([]Root{full}, Options{Mode: ModeStub}); err != nil {
		t.Fatal(err)
	}
	if m, _, _ := ReadManifest(full.Path); m.Mode != ModeStub || !isStub(skillText(t, full, "rota-a/SKILL.md")) {
		t.Errorf("explicit mode did not switch the root: %+v", m)
	}
}

func TestLegacyManifestIsFull(t *testing.T) {
	s := loadFake(t, map[string]string{"rota-a/SKILL.md": "---\nname: rota-a\n---\n# a\n", "rota-b/SKILL.md": "---\nname: rota-b\n---\n# b\n"})
	r := modeRoot(t)[0]
	s.Install([]Root{r}, Options{Mode: ModeFull})
	b, _ := os.ReadFile(filepath.Join(r.Path, ManifestName))
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil || raw["mode"] != "full" {
		t.Fatalf("test setup: %s %v", b, err)
	}
	delete(raw, "mode")
	legacy, _ := json.Marshal(raw)
	os.WriteFile(filepath.Join(r.Path, ManifestName), legacy, 0o644)
	if m, ok, _ := ReadManifest(r.Path); !ok || m.Mode != "" {
		t.Fatalf("legacy manifest: %+v %v", m, ok)
	}
	if _, err := s.Update([]Root{r}, Options{}); err != nil {
		t.Fatal(err)
	}
	if isStub(skillText(t, r, "rota-a/SKILL.md")) {
		t.Error("update converted a legacy (full) root to stub")
	}
}

const fm = "---\nname: %s\ndescription: %s\n---\n"

func stubSet(t *testing.T, a, b string, extra map[string]string) *Set {
	t.Helper()
	m := map[string]string{
		"rota-a/SKILL.md": fmt.Sprintf(fm, "rota-a", "A.") + a,
		"rota-b/SKILL.md": fmt.Sprintf(fm, "rota-b", "B.") + b,
	}
	for k, v := range extra {
		m[k] = v
	}
	return loadFake(t, m)
}

func stubRootStatus(t *testing.T, old, now *Set) RootStatus {
	t.Helper()
	r := modeRoot(t)
	if _, err := old.Install(r, Options{Mode: ModeStub}); err != nil {
		t.Fatal(err)
	}
	rep, err := now.Status(r, nil, "v2")
	if err != nil {
		t.Fatal(err)
	}
	return rep.Roots[0]
}

func TestStubRootCurrentAfterBodyOnlyChange(t *testing.T) {
	old := stubSet(t, "# a\n", "# b\n", nil)
	now := stubSet(t, "# a rewritten\nmore text\n", "# b2\n", map[string]string{"references/y.md": "changed\n"})
	if old.Digest() == now.Digest() {
		t.Fatal("test setup: full digests must differ")
	}
	st := stubRootStatus(t, old, now)
	if !st.Current || len(st.Changed) != 0 || st.Mode != ModeStub {
		t.Errorf("stub root reported stale after a body-only change: %+v", st)
	}
	if stub, err := now.Stubbed(); err != nil || st.Want != stub.Digest() {
		t.Errorf("stub root wants %q, want the stub digest (%v)", st.Want, err)
	}
	// A full root is stale after the same change.
	r := modeRoot(t)
	old.Install(r, Options{Mode: ModeFull})
	if rep, _ := now.Status(r, nil, "v2"); rep.Roots[0].Current || rep.Roots[0].Want != now.Digest() {
		t.Errorf("full root after a body change: %+v", rep.Roots[0])
	}
}

func TestStubRootStaleNamesSkillOnFrontmatterChange(t *testing.T) {
	old := stubSet(t, "# a\n", "# b\n", nil)
	changed := stubSet(t, "# a\n", "# b\n", map[string]string{"rota-a/SKILL.md": fmt.Sprintf(fm, "rota-a", "A, with new triggers.") + "# a\n"})
	st := stubRootStatus(t, old, changed)
	if st.Current || len(st.Changed) != 1 || !strings.HasPrefix(st.Changed[0], "rota-a") {
		t.Errorf("frontmatter change: %+v", st)
	}
	if !strings.Contains(st.Changed[0], "stub changed") {
		t.Errorf("label %q should say stub changed, not guess frontmatter", st.Changed[0])
	}
	added := stubSet(t, "# a\n", "# b\n", map[string]string{"rota-c/SKILL.md": fmt.Sprintf(fm, "rota-c", "C.") + "# c\n"})
	st = stubRootStatus(t, old, added)
	if st.Current || len(st.Changed) != 1 || !strings.HasPrefix(st.Changed[0], "rota-c") || !strings.Contains(st.Changed[0], "added") {
		t.Errorf("added skill: %+v", st)
	}
	st = stubRootStatus(t, added, old)
	if st.Current || len(st.Changed) != 1 || !strings.HasPrefix(st.Changed[0], "rota-c") || !strings.Contains(st.Changed[0], "removed") {
		t.Errorf("removed skill: %+v", st)
	}
}

func TestStubChangesPolicyAndTemplateLabels(t *testing.T) {
	now := stubSet(t, "# a\n", "# b\n", map[string]string{"rota-a/agents/openai.yaml": "v2\n"})
	rec := map[string]string{}
	for _, p := range []string{"rota-a/SKILL.md", "rota-b/SKILL.md"} {
		rec[p] = hashBytes([]byte("old stub template"))
	}
	rec["rota-a/agents/openai.yaml"] = hashBytes([]byte("v1\n"))
	got := stubChanges(rec, mustStub(t, now))
	want := []string{"rota-a (stub changed)", "rota-b (stub changed)"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %v, want %v", got, want)
	}
	rec["rota-a/SKILL.md"] = hashBytes(mustStub(t, now).files["rota-a/SKILL.md"])
	got = stubChanges(rec, mustStub(t, now))
	if len(got) != 2 || got[0] != "rota-a (agent policy changed)" {
		t.Errorf("policy-only change: %v", got)
	}
}

// An agent policy added to or dropped from a skill must be named too: with
// the SKILL.md stub untouched the change list used to come back empty.
func TestStubChangesNamesAddedAndRemovedPolicy(t *testing.T) {
	now := mustStub(t, stubSet(t, "# a\n", "# b\n", map[string]string{"rota-a/agents/openai.yaml": "v1\n"}))
	rec := map[string]string{}
	for _, p := range []string{"rota-a/SKILL.md", "rota-b/SKILL.md"} {
		rec[p] = hashBytes(now.files[p])
	}
	got := stubChanges(rec, now)
	if want := "rota-a (agent policy added)"; strings.Join(got, "|") != want {
		t.Errorf("added policy: got %v, want [%s]", got, want)
	}
	rec["rota-a/agents/openai.yaml"] = hashBytes(now.files["rota-a/agents/openai.yaml"])
	rec["rota-b/agents/openai.yaml"] = hashBytes([]byte("old\n"))
	got = stubChanges(rec, now)
	if want := "rota-b (agent policy removed)"; strings.Join(got, "|") != want {
		t.Errorf("removed policy: got %v, want [%s]", got, want)
	}
}

func mustStub(t *testing.T, s *Set) *Set {
	t.Helper()
	st, err := s.Stubbed()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// Queue routing must leave the feedback handoff consumed by rota-work, while
// the verdict verb remains responsible for rendering the findings.
func TestReviewQueueKeepsFeedbackHandoff(t *testing.T) {
	s, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	b, ok := s.File("rota-review/queue-mode.md")
	if !ok {
		t.Fatal("queue mode not installed")
	}
	_, route, ok := strings.Cut(string(b), "**`request-changes`**")
	if !ok {
		t.Fatal("queue missing changes-requested route")
	}
	route, _, _ = strings.Cut(route, "5. **Return.")
	for _, want := range []string{"rota item comment add <ID> --kind feedback --body-file", "marked report", "rota item state <ID> --to changes-requested"} {
		if !strings.Contains(route, want) {
			t.Errorf("request-changes loses author handoff %q: %s", want, route)
		}
	}
}

// Status reads a path through a symlinked directory the way uninstall does:
// unsafe is checked before the file is hashed, so an unreadable path under a
// link (here a link loop, whose Lstat fails with ELOOP) is Edited, not an error.
func TestStatusMatchesUninstallOverUnreadableLink(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	refs := filepath.Join(roots[0].Path, "rota-a", "references")
	os.RemoveAll(refs)
	if err := os.Symlink("references", refs); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Status(roots, nil, "")
	if err != nil {
		t.Fatalf("status errored where uninstall keeps the path: %v", err)
	}
	got := rep.Roots[0].Edited
	res, err := Uninstall(roots, Options{Mode: ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, p := range res[0].Kept {
		kept[p] = true
	}
	for _, p := range got {
		if !kept[p] {
			t.Errorf("status says %s is edited but uninstall does not keep it", p)
		}
	}
	if len(got) == 0 {
		t.Error("status should flag the paths under the link as edited")
	}
}

// A file whose bytes equal the shipped bytes but not the recorded hash (a hand
// copy, or an update interrupted before the manifest write) is adopted by
// install, so Status must not call it Edited.
func TestStatusAndInstallAgreeOnAdoptedBytes(t *testing.T) {
	s := loadFake(t, nil)
	roots := oneRoot(t)
	if _, err := s.Install(roots, Options{Mode: ModeFull}); err != nil {
		t.Fatal(err)
	}
	m, _, _ := ReadManifest(roots[0].Path)
	m.Files["rota-a/SKILL.md"] = hashBytes([]byte("older\n"))
	if err := writeManifest(roots[0].Path, m); err != nil {
		t.Fatal(err)
	}
	rep, err := s.Status(roots, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := rep.Roots[0].Edited; len(got) != 0 {
		t.Errorf("status reports adopted bytes as edited: %v", got)
	}
	res, err := s.Install(roots, Options{Mode: ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	if got := status(t, res, "rota-a/SKILL.md"); got != Unchanged {
		t.Errorf("install status = %q, want %q", got, Unchanged)
	}
}

// A user file standing where a skill belongs is kept by install and left out of
// the manifest, so Status has to ask about wanted paths the manifest never
// listed (#4457).
func TestStatusReportsUnmanagedWantedPaths(t *testing.T) {
	for _, mode := range []string{ModeFull, ModeStub} {
		t.Run(mode, func(t *testing.T) {
			s := loadFake(t, map[string]string{"rota-a/SKILL.md": "---\nname: rota-a\n---\n# a\n", "rota-b/SKILL.md": "---\nname: rota-b\n---\n# b\n"})
			roots := oneRoot(t)
			mine := filepath.Join(roots[0].Path, "rota-a", "SKILL.md")
			os.MkdirAll(filepath.Dir(mine), 0o755)
			os.WriteFile(mine, []byte("mine\n"), 0o644)
			res, err := s.Install(roots, Options{Mode: mode})
			if err != nil || res[0].BlockedBy != Unmanaged {
				t.Fatalf("install: %+v %v", res, err)
			}
			rep, err := s.Status(roots, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			st := rep.Roots[0]
			if !slices.Equal(st.Unmanaged, []string{"rota-a/SKILL.md"}) || len(st.Edited)+len(st.Missing) != 0 {
				t.Errorf("unmanaged %v edited %v missing %v", st.Unmanaged, st.Edited, st.Missing)
			}
			if !st.Damaged() || !rep.NeedsUpdate() {
				t.Error("a shadowed skill must not read as healthy")
			}
		})
	}
}
