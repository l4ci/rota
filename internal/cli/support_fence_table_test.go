package cli

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/roundcfg"
)

func TestSupportFencedVerbsRefuseOnSupport(t *testing.T) {
	root := supportProject(t)
	tree := Tree()
	for _, v := range VerbPaths(tree) {
		path := "rota " + v
		if fenceAt(tree, path) != roundcfg.FenceRefused {
			continue
		}
		t.Run(path, func(t *testing.T) {
			code, env, _ := rotaRun(t, append([]string{"--json", "-C", root}, strings.Fields(path)[1:]...)...)
			if code != ExitRefused {
				t.Fatalf("exit %d, want %d: %v", code, ExitRefused, env)
			}
			if got := envObj(env, "data")["blockedBy"]; got != "role" {
				t.Errorf("blockedBy = %v", got)
			}
		})
	}
}

func TestSupportAllowedVerbsPassTheFence(t *testing.T) {
	// File mode, so no verb reaches for a forge CLI; the fence reads only the role.
	root := trackerProject(t, "")
	writeLocalConfig(t, root, `{"round":{"role":"support"}}`+"\n")
	// A sample: many allowed verbs launch agents, sleep or install into the
	// harness. Each verb declares its own fence class on its Command.
	for _, path := range []string{"rota knowledge query", "rota knowledge topics", "rota config show", "rota round status", "rota ship strategy", "rota release version"} {
		t.Run(path, func(t *testing.T) {
			_, env, _ := rotaRun(t, append([]string{"--json", "-C", root}, strings.Fields(path)[1:]...)...)
			if got := envObj(env, "data")["blockedBy"]; got == "role" {
				t.Errorf("%s hit the support fence", path)
			}
		})
	}
}
