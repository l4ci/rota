package section

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotatree"
)

const doc = "# Title\n\n## One\n\n- a\n- b\n\n## Two  \n\n- c\n\n## Three\n"

func TestFindAndBody(t *testing.T) {
	s, e, ok := Find(doc, "Two")
	if !ok || strings.TrimSpace(doc[s:e]) != "- c" {
		t.Fatalf("Two = %q ok=%v", doc[s:e], ok)
	}
	if Body(doc, "Three") != "" && strings.TrimSpace(Body(doc, "Three")) != "" {
		t.Errorf("Three body = %q", Body(doc, "Three"))
	}
	if _, _, ok := Find(doc, "Missing"); ok {
		t.Error("found a missing section")
	}
	// Names are matched literally, not as patterns.
	if _, _, ok := Find("## a.c\nx\n", "abc"); ok {
		t.Error("name treated as a pattern")
	}
}

func TestTopics(t *testing.T) {
	got := Topics(doc)
	names := []string{}
	for _, tp := range got {
		names = append(names, tp.Name)
	}
	if strings.Join(names, "|") != "One|Two|Three" {
		t.Fatalf("names = %v", names)
	}
	if got[0].Body != "\n\n- a\n- b\n\n" {
		t.Errorf("body = %q", got[0].Body)
	}
}

func TestTopicSpans(t *testing.T) {
	content := "pre\n## A\nx\n##\n## \n##  B \ny\n## C"
	want := []TopicSpan{{"A", 1, 5}, {"B", 5, 7}, {"C", 7, 8}}
	got := TopicSpans(content)
	if len(got) != len(want) {
		t.Fatalf("spans = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("span %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	// same headings, same order as Topics
	tp := Topics(content)
	for i := range tp {
		if tp[i].Name != got[i].Name {
			t.Errorf("topic %d name %q vs span %q", i, tp[i].Name, got[i].Name)
		}
	}
}

func TestReplaceAppendsMissingSection(t *testing.T) {
	got := Replace("## A\nx\n", "B", "\n- y\n")
	if got != "## A\nx\n\n## B\n\n- y\n" {
		t.Errorf("got %q", got)
	}
}

func TestInstructionsFile(t *testing.T) {
	dir := t.TempDir()
	if got := InstructionsFile(dir); filepath.Base(got) != "CLAUDE.md" {
		t.Errorf("no files: %s", got)
	}
	os.WriteFile(filepath.Join(dir, "AGENTS.md"), nil, 0o666)
	if got := InstructionsFile(dir); filepath.Base(got) != "AGENTS.md" {
		t.Errorf("with AGENTS.md: %s", got)
	}
}

func TestUpsertBlockIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "CLAUDE.md")
	block := "<!-- rota-x-start -->\nbody\n<!-- rota-x-end -->"
	steps := []struct{ block, want string }{
		{block, Created},
		{block, Unchanged},
		{"<!-- rota-x-start -->\nnew\n<!-- rota-x-end -->", Updated},
		{"<!-- rota-x-start -->\nnew\n<!-- rota-x-end -->", Unchanged},
	}
	for i, s := range steps {
		got, err := UpsertBlock(filepath.Dir(path), path, "x", s.block)
		if err != nil || got != s.want {
			t.Fatalf("step %d: %q %v, want %q", i, got, err, s.want)
		}
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "<!-- rota-x-start -->\nnew\n<!-- rota-x-end -->\n" {
		t.Errorf("file = %q", raw)
	}
}

func TestUpsertBlockAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("# Project\n\ntext\n"), 0o666)
	got, err := UpsertBlock(filepath.Dir(path), path, "knowledge", "<!-- rota-knowledge-start -->\nA\n<!-- rota-knowledge-end -->")
	if err != nil || got != Appended {
		t.Fatalf("append: %q %v", got, err)
	}
}

// A block hv wrote before the rename (#236) is replaced in place, not
// duplicated by an appended rota block.
func TestUpsertBlockReplacesHvBlockInPlace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("top\n<!-- hv-skills-start -->\nold\n<!-- hv-skills-end -->\nbottom\n"), 0o666)
	got, err := UpsertBlock(filepath.Dir(path), path, "skills", "<!-- rota-skills-start -->\nA\n<!-- rota-skills-end -->")
	if err != nil || got != Updated {
		t.Fatalf("upsert: %q %v", got, err)
	}
	raw, _ := os.ReadFile(path)
	if string(raw) != "top\n<!-- rota-skills-start -->\nA\n<!-- rota-skills-end -->\nbottom\n" {
		t.Errorf("file = %q", raw)
	}
}

func TestUpsertBlockNormalizesCRLF(t *testing.T) {
	path := filepath.Join(t.TempDir(), "AGENTS.md")
	os.WriteFile(path, []byte("# A\r\n\r\ntext\r\n"), 0o666)
	if _, err := UpsertBlock(filepath.Dir(path), path, "x", "<!-- rota-x-start -->\nb\n<!-- rota-x-end -->"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), "\r") {
		t.Errorf("mixed endings: %q", raw)
	}
}

func TestManagedBlockRoundTrip(t *testing.T) {
	root := t.TempDir()
	st, err := UpsertManaged(root, "demo", "## Demo\n\nbody")
	if err != nil || st != Created {
		t.Fatalf("first = %q, %v", st, err)
	}
	b, _ := os.ReadFile(InstructionsFile(root))
	content := string(b)
	m := BlockKeyRe.FindStringSubmatch(content)
	if m == nil || m[1] != "demo" {
		t.Fatalf("BlockKeyRe on %q = %v", content, m)
	}
	if got := BlockRegex("demo", false).FindString(content); got != Wrap("demo", "## Demo\n\nbody") {
		t.Errorf("BlockRegex matched %q", got)
	}
	if g := AnyBlockRe.FindStringSubmatch(content); g == nil || g[1] != "demo" || g[2] != "demo" {
		t.Errorf("AnyBlockRe = %v", g)
	}
	if st, _ := UpsertManaged(root, "demo", "## Demo\n\nbody"); st != Unchanged {
		t.Errorf("identical rewrite = %q", st)
	}
	if st, _ := UpsertManaged(root, "demo", "## Demo\n\nnew"); st != Updated {
		t.Errorf("changed rewrite = %q", st)
	}
}

func TestAppend(t *testing.T) {
	tests := []struct {
		name, content, sect, add, want string
	}{
		{"before next heading", "## A\none\n## B\ntwo\n", "A", "- x\n", "## A\none\n- x\n## B\ntwo\n"},
		{"at EOF adds newline", "## A\none", "A", "- x\n", "## A\none\n- x\n"},
		{"missing section appended", "intro\n\n\n", "New", "- x\n", "intro\n\n## New\n- x\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Append(tc.content, tc.sect, tc.add); got != tc.want {
				t.Errorf("Append = %q, want %q", got, tc.want)
			}
		})
	}
}

// A managed-block write on the user's instructions file follows a symlink and
// keeps the mode (#4438).
// rota:tree-scan
func TestUpsertBlockWritesThroughSymlinkAndKeepsMode(t *testing.T) {
	dir := t.TempDir()
	claude, agents := filepath.Join(dir, "CLAUDE.md"), filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(claude, []byte("# Project\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("CLAUDE.md", agents); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertManaged(dir, "x", "body"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(agents); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("AGENTS.md is no longer a symlink: %v %v", fi.Mode(), err)
	}
	raw, _ := os.ReadFile(claude)
	if !strings.Contains(string(raw), "body") {
		t.Errorf("target not updated: %q", raw)
	}
	if fi, _ := os.Stat(claude); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", fi.Mode().Perm())
	}
}

// A project's instructions link that leaves the project is refused and its
// target left alone: a cloned repository chooses its own links (#4438).
// rota:tree-scan
func TestUpsertBlockRefusesLinkOutOfProject(t *testing.T) {
	dir := t.TempDir()
	target, link := filepath.Join(t.TempDir(), "CLAUDE.md"), filepath.Join(dir, "AGENTS.md")
	if err := os.WriteFile(target, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertManaged(dir, "x", "body"); !errors.Is(err, fsio.ErrLinkRefused) {
		t.Fatalf("err = %v, want fsio.ErrLinkRefused", err)
	}
	if raw, _ := os.ReadFile(target); string(raw) != "mine\n" {
		t.Errorf("target written: %q", raw)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("link replaced: %v", err)
	}
}

// Concurrent writers of different blocks into one instructions file must not
// revert each other (#4687).
// rota:tree-scan
func TestUpsertManagedConcurrentWritersKeepEveryBlock(t *testing.T) {
	root := t.TempDir()
	// A large file widens the window between the read and the write.
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(strings.Repeat("filler line\n", 20000)), 0o644); err != nil {
		t.Fatal(err)
	}
	const writers = 16
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := UpsertManaged(root, fmt.Sprintf("k%d", i), "body"); err != nil {
				t.Error(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	raw, err := os.ReadFile(InstructionsFile(root))
	if err != nil {
		t.Fatal(err)
	}
	for i := range writers {
		if k := fmt.Sprintf("k%d", i); !strings.Contains(string(raw), Wrap(k, "body")) {
			t.Errorf("block %s was lost", k)
		}
	}
}

// The lock must not show up beside the instructions file, nor create a .rota/
// in another directory: a sub-repo's file is locked in the umbrella root
// (#4687).
// rota:tree-scan
func TestUpsertBlockLocksUnderTheProjectRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := UpsertBlock(root, filepath.Join(sub, "AGENTS.md"), "x", Wrap("x", "body")); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		got = append(got, filepath.ToSlash(rel))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{fsio.LockPath(rotatree.Rel(rotatree.InstructionsLock)), "sub/AGENTS.md"}
	if !slices.Equal(got, want) {
		t.Errorf("files = %q, want %q", got, want)
	}
}

func TestFencedHeadingsAreNotTopics(t *testing.T) {
	content := "## Arch\n- a\n```md\n## Example\ntext\n```\n~~~~\n## Tilde\n~~~\n## still fenced\n~~~~\n## After\nz\n"
	var names []string
	for _, tp := range Topics(content) {
		names = append(names, tp.Name)
	}
	if got := strings.Join(names, "|"); got != "Arch|After" {
		t.Errorf("Topics = %q, want Arch|After", got)
	}
	spans := TopicSpans(content)
	if len(spans) != 2 || spans[0].Name != "Arch" || spans[1].Name != "After" {
		t.Errorf("TopicSpans = %+v", spans)
	}
	if _, _, ok := Find(content, "Example"); ok {
		t.Error("Find located a fenced heading")
	}
	s, e, ok := Find(content, "Arch")
	if !ok || strings.Contains(content[s:e], "## After") || !strings.Contains(content[s:e], "## Example") {
		t.Errorf("Find(Arch) body = %q (ok=%v), want it to span the fence and stop at After", content[s:e], ok)
	}
}

func TestBacktickInFenceInfoLeavesHeadingsVisible(t *testing.T) {
	content := "## Before\n```lang`invalid\n## After\nbody\n"
	if got := Topics(content); len(got) != 2 || got[1].Name != "After" {
		t.Fatalf("Topics = %+v, want Before and After", got)
	}
	if got := Body(content, "After"); got != "\nbody\n" {
		t.Fatalf("Body(After) = %q, want newline + body + newline", got)
	}
}

func TestReplaceBodyLayout(t *testing.T) {
	cases := []struct{ name, sec, in, body, want string }{
		{"middle gets trailing blank", "A", "## A\nold\n\n## B\nb\n", "x\ny", "## A\n\nx\ny\n\n## B\nb\n"},
		{"last has no trailing blank", "B", "## A\nold\n\n## B\nb\n\n", "x", "## A\nold\n\n## B\n\nx\n"},
		{"caller newlines are normalised", "A", "## A\nold\n## B\n", "\n\nx\n\n", "## A\n\nx\n\n## B\n"},
		{"heading directly followed by text gets a blank line", "A", "## A\nold\n\n## B\n", "x", "## A\n\nx\n\n## B\n"},
		{"extra blank lines after heading collapse to one", "A", "## A\n\n\n\nold\n\n## B\n", "x", "## A\n\nx\n\n## B\n"},
		{"missing section appended", "B", "## A\na\n", "x", "## A\na\n\n## B\n\nx\n"},
	}
	for _, c := range cases {
		if got := ReplaceBody(c.in, c.sec, c.body); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
