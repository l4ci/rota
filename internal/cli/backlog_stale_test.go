package cli

import (
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// Each scope of an umbrella has its own knowledge file: --repo reports that
// sub-repo's, and without it the working directory picks the scope.
func TestBacklogStaleKnowledgeUmbrellaScopes(t *testing.T) {
	root := t.TempDir()
	gittest.Init(t, root, "main")
	web := newRepo(t, root, "web", "main")
	write(t, filepath.Join(root, ".rota", "config.json"), `{}`)
	write(t, filepath.Join(root, ".rota", "repos.json"), `{"repos":[{"name":"web","path":"web"},{"name":"api","path":"api"}]}`)
	newRepo(t, root, "api", "main")
	write(t, filepath.Join(root, ".rota", "KNOWLEDGE.md"), "# K\n\n## Shared\nx\n")
	write(t, filepath.Join(root, ".rota", "knowledge", "web", "KNOWLEDGE.md"), "# Web\n\n## Frontend\ny\n")
	gittest.Run(t, root, "add", ".rota")
	gittest.Run(t, root, "commit", "-q", "-m", "knowledge")

	for _, tc := range []struct {
		name, dir string
		args      []string
		want      []string
	}{
		{"--repo", root, []string{"--repo", "web"}, []string{"Frontend"}},
		{"--repo without a knowledge file", root, []string{"--repo", "api"}, []string{}},
		{"umbrella root", root, nil, []string{"Shared"}},
		{"inside a sub-repo", web, nil, []string{"Frontend"}},
	} {
		d := testDeps()
		pinDay(d, "2999-01-01")
		argv := append([]string{"--json", "-C", tc.dir, "backlog", "stale", "--kind", "knowledge"}, tc.args...)
		code, env, stderr := rotaRunWith(t, d, argv...)
		if code != 0 {
			t.Errorf("%s: exit %d: %v %s", tc.name, code, env, stderr)
			continue
		}
		got := []string{}
		entries, _ := get(dataOf(env), "entries").([]any)
		for _, e := range entries {
			got = append(got, get(e, "name").(string))
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: topics = %v, want %v", tc.name, got, tc.want)
		}
	}
}
