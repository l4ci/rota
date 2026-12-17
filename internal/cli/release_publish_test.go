package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

func TestReleasePublishNotesInProjectTemp(t *testing.T) {
	for _, tc := range []struct {
		name, provider, binary, operation, titleFlag, draftFlag, view string
	}{
		{name: "gitlab create", provider: "gitlab", binary: "glab", operation: "create", titleFlag: "--name"},
		{name: "github create", provider: "github", binary: "gh", operation: "create", titleFlag: "--title", draftFlag: "--draft"},
		{name: "github edit", provider: "github", binary: "gh", operation: "edit", titleFlag: "--title", draftFlag: "--draft=false", view: `{"isDraft":true,"assets":` + releaseAllAssets + `}`},
	} {
		for _, checkout := range []string{"main", "worktree"} {
			for _, outcome := range []string{"success", "failure"} {
				t.Run(tc.name+"/"+checkout+"/"+outcome, func(t *testing.T) {
					work := newRepo(t, t.TempDir(), "proj", "main")
					write(t, filepath.Join(work, ".rota", "config.json"), `{"forge":{"provider":"`+tc.provider+`"}}`)
					gittest.Run(t, work, "add", ".rota/config.json")
					gittest.Run(t, work, "commit", "-qm", "project config")
					remote := filepath.Join(t.TempDir(), "origin.git")
					gittest.Run(t, work, "init", "-q", "--bare", remote)
					gittest.Run(t, work, "remote", "add", "origin", remote)
					gittest.Run(t, work, "tag", "v1.0.0")
					gittest.Run(t, work, "push", "-q", "origin", "v1.0.0")
					dir := work
					if checkout == "worktree" {
						dir = filepath.Join(t.TempDir(), "slot")
						gittest.Run(t, work, "worktree", "add", "-q", dir, "-b", "slot")
					}
					wantRoot, err := filepath.EvalSymlinks(work)
					if err != nil {
						t.Fatal(err)
					}
					wantRoot = filepath.Join(wantRoot, ".rota", "tmp")
					var notesPath string
					f := &forge{answer: func(name string, args []string) (string, string, int) {
						if len(args) > 1 && args[1] == "view" {
							if tc.view != "" {
								return tc.view, "", 0
							}
							return "", "release not found", 1
						}
						for i, arg := range args {
							if arg == "--notes-file" {
								notesPath = args[i+1]
							}
						}
						wantArgs := []string{"release", tc.operation, "v1.0.0", tc.titleFlag, "T", "--notes-file", notesPath}
						if tc.draftFlag != "" {
							wantArgs = append(wantArgs, tc.draftFlag)
						}
						if name != tc.binary || !reflect.DeepEqual(args, wantArgs) {
							t.Errorf("publish command: %s %q, want %s %q", name, args, tc.binary, wantArgs)
						}
						b, err := os.ReadFile(notesPath)
						if err != nil || string(b) != "## Fixed\n- x\n" {
							t.Errorf("notes while CLI runs = %q, %v", b, err)
						}
						if outcome == "failure" {
							return "", "publish failed", 1
						}
						return "https://example.test/releases/v1.0.0\n", "", 0
					}}
					deps := useForge(t, f)
					temp := t.TempDir()
					deps.Getenv = func(key string) string {
						if key == "TMPDIR" {
							return temp
						}
						return os.Getenv(key)
					}
					deps.TempDir = func() string { return temp }
					args := []string{"release", "publish", "1.0.0", "--title", "T", "--body-file", "-"}
					if tc.draftFlag == "--draft" {
						args = append(args, "--draft")
					}
					o := trRunWith(t, deps, dir, "## Fixed\n- x\n", append(args, gateYes...)...)
					wantCode := 0
					if outcome == "failure" {
						wantCode = 5
					}
					if o.code != wantCode {
						t.Fatalf("publish: %+v, want exit %d", o, wantCode)
					}
					if filepath.Dir(notesPath) != wantRoot {
						t.Errorf("notes path %q is outside project temp root %q", notesPath, wantRoot)
					}
					if _, err := os.Stat(notesPath); !os.IsNotExist(err) {
						t.Errorf("notes survived publish: %v", err)
					}
				})
			}
		}
	}
}
