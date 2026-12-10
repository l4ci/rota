package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/jsonx"
)

// Runtime config reads stay in internal/config and cli/deps.go; every
// verb and leaf package takes it from Deps.Config (a loaded value or a loader
// func), so a test can swap in an in-memory config.
// rota:tree-scan
func TestConfigLoadsStayOnDeps(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
			// The standalone reference generator has no invocation Deps. Its explicit
			// --config input uses the canonical loader; runtime consumers stay guarded.
			if strings.HasPrefix(rel, "internal/config/") || rel == "internal/cli/deps.go" || rel == "internal/labels/genref/main.go" {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, line := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(strings.TrimSpace(line), "//") {
					continue
				}
				if strings.Contains(line, "config.Load(") {
					t.Errorf("%s calls config.Load; take the config from Deps.Config: %s", rel, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// `ship strategy` runs against an in-memory config: the project has no
// .rota/config.json, so only the swapped Deps.Config can name the strategy.
func TestShipStrategyReadsInMemoryConfig(t *testing.T) {
	root := trackerProject(t, "")
	if _, err := os.Stat(filepath.Join(root, ".rota", "config.json")); err == nil {
		t.Fatal("fixture wrote a config.json")
	}
	d := originDeps("git@github.com:o/r.git")
	d.Config = func(string) any {
		cfg, err := jsonx.Decode([]byte(`{"issues":{"source":"file"},"work":{"mergeStrategy":"direct"}}`))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	code, env, stderr := rotaRunWith(t, d, "--json", "-C", root, "ship", "strategy")
	if code != 0 {
		t.Fatalf("exit %d: %v %s", code, env, stderr)
	}
	if got := get(dataOf(env), "strategy"); got != "direct" {
		t.Errorf("strategy = %q, want direct from the in-memory config: %v", got, env)
	}
}

// diskConfig reads the .rota/config.json a test wrote, as the real Deps.Config does.
func diskConfig(root string) any { return config.Load(cfgdir.OSEnv(), root) }

// The production Deps hands every worker Env the disk config loader, so a
// worker verb reads .rota/config.json in production as it does in tests.
func TestProductionWorkerEnvReadsDiskConfig(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(`{"git":{"remote":"from-disk"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	env := defaultDeps().workerEnv().WithDefaults()
	if got, err := config.GitRemote(env.Config(root)); err != nil || got != "from-disk" {
		t.Fatalf("worker Env git.remote = %q, %v; want from-disk read from .rota/config.json", got, err)
	}
}

// The WorkerEnv and EscalationEnv hook defaults carry Config themselves, so a
// direct caller of the hook cannot get a nil one.
func TestHookDefaultsCarryConfig(t *testing.T) {
	d := defaultDeps()
	if d.WorkerEnv().Config == nil {
		t.Error("WorkerEnv() default has no Config")
	}
	if d.EscalationEnv().Config == nil {
		t.Error("EscalationEnv() default has no Config")
	}
}
