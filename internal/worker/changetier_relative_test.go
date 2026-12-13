package worker

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/change"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/gittest"
)

func TestChangePathsIgnoreRelativeDiffConfig(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	dir := tierRepo(t, "code.go", "docs/guide.md")
	ctx := context.Background()
	want := []string{"code.go", "docs/guide.md"}
	for _, relative := range []string{"true", "false"} {
		gittest.Run(t, dir, "config", "diff.relative", relative)
		for _, cwd := range []string{dir, filepath.Join(dir, "docs")} {
			t.Run("relative="+relative+"/"+filepath.Base(cwd), func(t *testing.T) {
				for name, list := range map[string]func(context.Context, git.Runner, string, string) ([]string, error){
					"ChangedPaths": git.ChangedPaths,
					"DiffFiles":    git.DiffFiles,
				} {
					got, err := list(ctx, git.Exec, cwd, "main...feat")
					if err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("%s = %q, %v; want %q", name, got, err, want)
					}
				}
				got := ClassifyChange(ctx, ChangeSources{
					Policy: change.Policy{DocsPaths: []string{"*.md", "docs/**"}},
					Git:    git.Exec, Dir: cwd, Span: "main...feat",
				})
				if got.Tier != change.TierFull || !reflect.DeepEqual(got.Files, []string{"code.go"}) {
					t.Errorf("classification = %+v; want full with code.go deciding", got)
				}
			})
		}
	}
}
