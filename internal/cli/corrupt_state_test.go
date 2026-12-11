package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// conflicted is what a bad merge leaves behind.
const conflicted = "<<<<<<< ours\n{\"bugs\": 4}\n=======\n{\"bugs\": 5}\n>>>>>>> theirs\n"

func putFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// wantRefused checks exit 5, an error naming file and an untouched file.
func wantRefused(t *testing.T, verb []string, code int, output, path, file string) {
	t.Helper()
	if code != ExitUnavailable || !strings.Contains(output, file) {
		t.Errorf("%v: exit %d, want %d naming %s: %s", verb, code, ExitUnavailable, file, output)
	}
	if b, _ := os.ReadFile(path); string(b) != conflicted {
		t.Errorf("%v: %s was overwritten: %q", verb, file, b)
	}
}

// A verb that would write an unparseable counters.json refuses and leaves it
// as it is (#4440).
// rota:tree-scan
func TestCorruptCountersAreNotOverwritten(t *testing.T) {
	for _, argv := range [][]string{
		{"id", "next", "--kind", "bugs"},
		{"item", "create", "--kind", "bugs", "--title", "New bug"},
		{"milestone", "add", "--title", "Next", "--summary", "S."},
		{"item", "complete", "B01", "--commit", "abc1234", "--no-proof"},
		{"item", "reopen", "B02"},
		{"refactor", "reset"},
	} {
		root := gittest.TempDir(t)
		gittest.Init(t, root, "main")
		gittest.Run(t, root, "commit", "-q", "--allow-empty", "-m", "fix: x")
		head := strings.TrimSpace(gittest.Run(t, root, "rev-parse", "--short", "HEAD"))
		path := filepath.Join(root, ".rota", "counters.json")
		putFile(t, path, conflicted)
		backlogPath := filepath.Join(root, ".rota", "BACKLOG.md")
		backlogText := "# TODO\n\n## Bugs\n- **[B01] [P1] First.** x\n\n## Completed\n" +
			"- ~~**[B02] [P1] Second.**~~ Done 2026-01-01 [`" + head + "`]\n"
		putFile(t, backlogPath, backlogText)
		code, env, stderr := rotaRun(t, append([]string{"--json", "-C", root}, argv...)...)
		wantRefused(t, argv, code, stderr+fmt.Sprint(env), path, "counters.json")
		if b, _ := os.ReadFile(backlogPath); string(b) != backlogText {
			t.Errorf("%v: the item moved although the verb refused:\n%s", argv, b)
		}
	}
}

// Nothing to lose: a missing or blank counters.json starts from the defaults.
func TestMissingOrBlankCountersStartFromDefaults(t *testing.T) {
	for name, content := range map[string]*string{"missing": nil, "blank": new(string)} {
		root := trackerProject(t, "")
		path := filepath.Join(root, ".rota", "counters.json")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if content != nil {
			putFile(t, path, *content)
		}
		for _, argv := range [][]string{{"id", "next", "--kind", "bugs"}, {"refactor", "reset"}} {
			if code, _, stderr := rotaRun(t, append([]string{"--json", "-C", root}, argv...)...); code != 0 {
				t.Errorf("%s %v: exit %d: %s", name, argv, code, stderr)
			}
		}
		if b, _ := os.ReadFile(path); !strings.Contains(string(b), `"bugs": 2`) {
			t.Errorf("%s: counters.json = %s", name, b)
		}
	}
}

// A debug session that does not parse keeps its attempts: no counter verb
// rewrites it (#4440).
func TestCorruptDebugSessionIsNotOverwritten(t *testing.T) {
	for _, argv := range [][]string{
		{"debug", "counter", "record-attempt", "--hypothesis", "h", "--commit", "abc"},
		{"debug", "counter", "fail"},
		{"debug", "counter", "pass"},
	} {
		dir := gitRepo(t)
		path := filepath.Join(dir, ".rota", "debug", "feat-x.json")
		putFile(t, path, conflicted)
		code, out, stderr := rotaIn(t, dir, append(argv, "--json")...)
		wantRefused(t, argv, code, out+stderr, path, "feat-x.json")
	}
}
