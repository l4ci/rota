package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/l4ci/rota/internal/config"
	_ "github.com/l4ci/rota/internal/testiso"
)

// showSource runs `config show <key>` and returns the first entry's value and source.
func showSource(t *testing.T, root, key string) (string, string) {
	t.Helper()
	code, env, errOut := rotaRun(t, "--json", "-C", root, "config", "show", key)
	rows, _ := get(dataOf(env), "entries").([]any)
	if code != 0 || len(rows) != 1 {
		t.Fatalf("show %s: exit %d env=%v stderr=%s", key, code, env, errOut)
	}
	v, _ := get(rows[0], "value").(string)
	s, _ := get(rows[0], "source").(string)
	return v, s
}

func TestConfigUnsetScopes(t *testing.T) {
	isolateGlobal(t)
	cases := []struct {
		name string
		flag []string
		file string // file under .rota the value lands in
		src  string
	}{
		{"project", []string{"--project"}, "config.json", "project"},
		{"local", []string{"--local"}, "config.local.json", "local"},
		{"default scope", nil, "config.json", "project"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := trackerProject(t, "{}\n")
			setArgs := append([]string{"--json", "-C", root, "config", "set"}, tc.flag...)
			if code, env, _ := rotaRun(t, append(setArgs, "qa.gate", "blocking")...); code != 0 {
				t.Fatalf("set: %d %v", code, env)
			}
			if v, s := showSource(t, root, "qa.gate"); v != "blocking" || s != tc.src {
				t.Fatalf("after set: %q from %q", v, s)
			}
			unsetArgs := append([]string{"--json", "-C", root, "config", "unset"}, tc.flag...)
			code, env, errOut := rotaRun(t, append(unsetArgs, "qa.gate")...)
			if code != 0 || get(dataOf(env), "key") != "qa.gate" || get(dataOf(env), "changed") != true {
				t.Fatalf("unset: %d %v %s", code, env, errOut)
			}
			if v, s := showSource(t, root, "qa.gate"); v != "advisory" || s != "default" {
				t.Errorf("after unset: %q from %q, want advisory from default", v, s)
			}
			// A second unset is a no-op, not an error.
			code, env, _ = rotaRun(t, append(unsetArgs, "qa.gate")...)
			if code != 0 || get(dataOf(env), "changed") != false {
				t.Errorf("repeat unset: %d %v", code, env)
			}
			if _, err := os.Stat(filepath.Join(root, ".rota", tc.file)); err != nil {
				t.Errorf("%s: %v", tc.file, err)
			}
		})
	}
}

func TestConfigUnsetGlobal(t *testing.T) {
	gdir := isolateGlobal(t)
	root := trackerProject(t, "{}\n")
	if code, env, _ := rotaRun(t, "--json", "-C", root, "config", "set", "--global", "qa.gate", "blocking"); code != 0 {
		t.Fatalf("set --global: %d %v", code, env)
	}
	if v, s := showSource(t, root, "qa.gate"); v != "blocking" || s != "global" {
		t.Fatalf("after set: %q from %q", v, s)
	}
	code, env, _ := rotaRun(t, "--json", "-C", root, "config", "unset", "--global", "qa.gate")
	if code != 0 || get(dataOf(env), "scope") != "global" || get(dataOf(env), "changed") != true {
		t.Fatalf("unset --global: %d %v", code, env)
	}
	if vals, _ := config.LoadGlobal(gdir); vals["qa.gate"] != nil {
		t.Errorf("global still holds the key: %v", vals)
	}
	if v, s := showSource(t, root, "qa.gate"); v != "advisory" || s != "default" {
		t.Errorf("after unset: %q from %q", v, s)
	}
	code, env, _ = rotaRun(t, "--json", "-C", root, "config", "unset", "--global", "qa.gate")
	if code != 0 || get(dataOf(env), "changed") != false {
		t.Errorf("repeat unset --global: %d %v", code, env)
	}
}

func TestConfigUnsetRefusals(t *testing.T) {
	isolateGlobal(t)
	root := trackerProject(t, "{}\n")
	for name, args := range map[string][]string{
		"unknown key":    {"nope"},
		"malformed key":  {"qa."},
		"no key":         {},
		"two keys":       {"qa.gate", "x"},
		"two layers":     {"--local", "--project", "qa.gate"},
		"global+local":   {"--global", "--local", "qa.gate"},
		"unknown global": {"--global", "nope"},
	} {
		code, _, _ := rotaRun(t, append([]string{"--json", "-C", root, "config", "unset"}, args...)...)
		if code != ExitUsage {
			t.Errorf("%s: exit %d, want %d", name, code, ExitUsage)
		}
	}
}

func TestConfigSetGlobalRefusesRoundRole(t *testing.T) {
	gdir := isolateGlobal(t)
	root := trackerProject(t, "{}\n")
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "set", "--global", "round.role", "support"); code != 2 {
		t.Errorf("--global: exit %d, want 2", code)
	}
	if _, err := os.Stat(config.GlobalPath(gdir)); err == nil {
		t.Error("a refused global write created the global file")
	}
	// A local write stays open.
	if code, _, _ := rotaRun(t, "--json", "-C", root, "config", "set", "--local", "round.role", "support"); code != 0 {
		t.Errorf("--local: exit %d, want 0", code)
	}
}
