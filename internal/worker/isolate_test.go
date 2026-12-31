package worker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/proc"
	_ "github.com/l4ci/rota/internal/testiso" // tests never read the real global config
)

func TestGoCaches(t *testing.T) {
	for _, tc := range []struct {
		name    string
		environ []string
		args    []string
		result  proc.Result
		err     error
		want    []string
	}{
		{
			name:    "explicit values need no go binary",
			environ: []string{"GOCACHE=/caller/cache", "GOMODCACHE=/caller/mod", "GOPATH=/caller/path", "GOENV=off"},
			want:    []string{"GOCACHE=/caller/cache", "GOMODCACHE=/caller/mod", "GOPATH=/caller/path", "GOENV=off"},
		},
		{
			name:    "only missing and empty values are queried",
			environ: []string{"GOCACHE=/caller/cache with spaces", "GOMODCACHE=", "GOPATH=/caller/path", "GOENV=off"},
			args:    []string{"env", "GOMODCACHE"},
			result:  proc.Result{Stdout: "/discovered/mod\n"},
			want:    []string{"GOCACHE=/caller/cache with spaces", "GOMODCACHE=/discovered/mod", "GOPATH=/caller/path", "GOENV=off"},
		},
		{
			name:   "all paths discovered together",
			args:   []string{"env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"},
			result: proc.Result{Stdout: "/cache\n/mod\n/path\n/config/go/env\n"},
			want:   []string{"GOCACHE=/cache", "GOMODCACHE=/mod", "GOPATH=/path", "GOENV=/config/go/env"},
		},
		{
			name:   "empty reported value is omitted",
			args:   []string{"env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"},
			result: proc.Result{Stdout: "/cache\n\n/path\n/config/go/env\n"},
			want:   []string{"GOCACHE=/cache", "GOPATH=/path", "GOENV=/config/go/env"},
		},
		{
			name: "go missing yields no discovered variables",
			args: []string{"env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"},
			err:  exec.ErrNotFound,
		},
		{
			name:   "failed go ignores stdout",
			args:   []string{"env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"},
			result: proc.Result{Stdout: "/cache\n/mod\n/path\n/config/go/env\n", ExitCode: 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := goCaches(tc.environ, func(args []string) (proc.Result, error) {
				calls++
				if !slices.Equal(args, tc.args) {
					t.Errorf("go args = %q, want %q", args, tc.args)
				}
				return tc.result, tc.err
			})
			wantCalls := 1
			if tc.args == nil {
				wantCalls = 0
			}
			if calls != wantCalls {
				t.Errorf("go env calls = %d, want %d", calls, wantCalls)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Go pins = %q, want %q", got, tc.want)
			}
		})
	}
}

// The same caller environment must keep its Go paths and env-file settings
// through both isolation adapters, including a real Go child after HOME moves.
func TestIsolationKeepsGoPaths(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	home, config := filepath.Join(root, "original home"), filepath.Join(root, "original config")
	goEnv := filepath.Join(config, "go", "env")
	if err := os.MkdirAll(filepath.Dir(goEnv), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goEnv, []byte("GOFLAGS=-mod=readonly\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		pins []string
		want []string
	}{
		{
			name: "only build cache supplied",
			pins: []string{"GOCACHE=" + filepath.Join(root, "explicit cache")},
			want: []string{filepath.Join(root, "explicit cache"), filepath.Join(home, "go", "pkg", "mod"), filepath.Join(home, "go"), goEnv, "-mod=readonly"},
		},
		{
			name: "explicit paths and disabled Go env",
			pins: []string{"GOCACHE=" + filepath.Join(root, "explicit cache"), "GOMODCACHE=" + filepath.Join(root, "explicit mod"), "GOPATH=" + filepath.Join(root, "explicit path"), "GOENV=off"},
			want: []string{filepath.Join(root, "explicit cache"), filepath.Join(root, "explicit mod"), filepath.Join(root, "explicit path"), "", ""},
		},
		{
			name: "empty build cache with other paths supplied",
			pins: []string{"GOCACHE=", "GOMODCACHE=" + filepath.Join(root, "explicit mod"), "GOPATH=" + filepath.Join(root, "explicit path"), "GOENV=off"},
			want: []string{filepath.Join(root, "original cache", "go-build"), filepath.Join(root, "explicit mod"), filepath.Join(root, "explicit path"), "", ""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environ := append([]string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + config,
				"XDG_CACHE_HOME=" + filepath.Join(root, "original cache"), "GOTOOLCHAIN=local",
				"pnpm_config_store_dir=" + filepath.Join(root, "unused pnpm store"), // skip unrelated discovery
				"TEST_TELEMETRY_DIR=" + os.DevNull,                                  // no background go child that outlives the test's dirs
			}, tc.pins...)
			args := []string{"env", "GOCACHE", "GOMODCACHE", "GOPATH", "GOENV", "GOFLAGS"}
			want := strings.Join(tc.want, "\n") + "\n"
			probe := func(t *testing.T, cmd *exec.Cmd) {
				t.Helper()
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("Go child: %v\n%s", err, out)
				}
				if string(out) != want {
					t.Errorf("Go paths and flags = %q, want %q", out, want)
				}
			}
			before := exec.Command(goBin, args...)
			before.Env = environ
			probe(t, before)
			t.Run("Go", func(t *testing.T) {
				isolated, err := IsolatedEnviron(environ, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				for _, pin := range tc.pins {
					if _, value, _ := strings.Cut(pin, "="); value != "" && !slices.Contains(isolated, pin) {
						t.Errorf("explicit pin %q missing from isolated environment", pin)
					}
				}
				cmd := exec.Command(goBin, args...)
				cmd.Env = isolated
				probe(t, cmd)
			})
			t.Run("shell", func(t *testing.T) {
				cmd := exec.Command("bash", "-c", `set -euo pipefail
source "$1"
original_goenv=${GOENV:-}
isolate_env "$2"
if [ -n "$original_goenv" ]; then [ "${GOENV:-}" = "$original_goenv" ]; fi
shift 2
exec "$@"`, "parity", "../../test/lib/isolate.sh", t.TempDir(), goBin)
				cmd.Args = append(cmd.Args, args...)
				cmd.Env = environ
				probe(t, cmd)
			})
		})
	}
}

// Failed discovery must never replace explicit pins or invent missing paths.
func TestIsolationWithoutGoDiscovery(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, stub string }{
		{name: "absent"},
		{name: "failed", stub: "printf '/unusable/mod\\n/unusable/path\\n'; exit 1"},
		{name: "short", stub: "printf '/unusable/mod\\n'"},
		{name: "long", stub: "printf '/unusable/mod\\n/unusable/path\\n/extra\\n'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			// These are isolate_env's shell utilities; no Go binary is inherited.
			for _, name := range []string{"dirname", "paste", "grep", "mkdir"} {
				path, err := exec.LookPath(name)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.stub != "" {
				if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\n"+tc.stub+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin) // proc.Run resolves Go in the test process PATH.
			environ := []string{"PATH=" + bin, "GOCACHE=/explicit cache", "GOPATH=", "GOENV=off"}
			isolated, err := IsolatedEnviron(environ, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const probe = `printf '%s\n' "${GOCACHE:-}" "${GOMODCACHE:-}" "${GOPATH:-}" "${GOENV:-}"`
			goCmd := exec.Command(bash, "-c", probe)
			goCmd.Env = isolated
			shellCmd := exec.Command(bash, "-c", `set -euo pipefail; source "$1"; isolate_env "$2"; `+probe,
				"parity", "../../test/lib/isolate.sh", t.TempDir())
			shellCmd.Env = environ
			for _, cmd := range []*exec.Cmd{goCmd, shellCmd} {
				out, err := cmd.CombinedOutput()
				if err != nil || string(out) != "/explicit cache\n\n\noff\n" {
					t.Errorf("isolated Go pins = %q, %v; want explicit cache and GOENV only", out, err)
				}
			}
		})
	}
}

func TestIsolatedEnvironKeepsPnpmStore(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/bin/sh
if [ "$1 $2" != "store path" ]; then exit 1; fi
store=${pnpm_config_store_dir:-${XDG_DATA_HOME:-$HOME/.local/share}/pnpm/store}
case "$store" in */v11) ;; *) store=$store/v11 ;; esac
printf '%s\n' "$store"
`
	if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	// proc.Run looks up executables in the process PATH, before using Environ.
	t.Setenv("PATH", bin)
	in := []string{"PATH=" + bin, "HOME=/caller/home", "XDG_DATA_HOME=/caller/data"}
	out, err := IsolatedEnviron(in, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result, err := proc.Run(context.Background(), proc.Cmd{Name: "pnpm", Args: []string{"store", "path"}, Environ: out})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("isolated pnpm store path: %+v, %v", result, err)
	}
	if got := strings.TrimSpace(result.Stdout); got != "/caller/data/pnpm/store/v11" {
		t.Fatalf("isolated pnpm store = %q, want caller store /caller/data/pnpm/store/v11", got)
	}
	for _, kv := range out {
		key, _, _ := strings.Cut(kv, "=")
		if key == "npm_config_store_dir" || key == "NPM_CONFIG_STORE_DIR" {
			t.Errorf("added npm environment config %q; pnpm discovery must use its own variable", kv)
		}
	}
}

func TestIsolatedEnvironKeepsCallerLegacyPnpmStore(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/bin/sh
store=${npm_config_store_dir:-$HOME/.local/share/pnpm/store}
case "$store" in */v3) ;; *) store=$store/v3 ;; esac
printf '%s\n' "$store"
`
	if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	out, err := IsolatedEnviron([]string{"PATH=" + bin, "HOME=/caller/home", "npm_config_store_dir=/caller/legacy/store"}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	result, err := proc.Run(context.Background(), proc.Cmd{Name: "pnpm", Args: []string{"store", "path"}, Environ: out})
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("isolated legacy pnpm store path: %+v, %v", result, err)
	}
	if got := strings.TrimSpace(result.Stdout); got != "/caller/legacy/store/v3" {
		t.Fatalf("isolated legacy pnpm store = %q, want caller store /caller/legacy/store/v3", got)
	}
}

func TestIsolatedEnvironPreservesPnpmStoreOverrides(t *testing.T) {
	keys := []string{"pnpm_config_store_dir", "PNPM_CONFIG_STORE_DIR", "npm_config_store_dir", "NPM_CONFIG_STORE_DIR"}
	for _, key := range keys {
		for _, value := range []string{"/custom/store with spaces", ""} {
			t.Run(key+"="+value, func(t *testing.T) {
				bin := t.TempDir()
				if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte("#!/bin/sh\nprintf '/discovered/store/v11\\n'\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				t.Setenv("PATH", bin)
				out, err := IsolatedEnviron([]string{"PATH=" + bin, key + "=" + value}, t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				var overrides []string
				for _, kv := range out {
					k, _, _ := strings.Cut(kv, "=")
					for _, candidate := range keys {
						if k == candidate {
							overrides = append(overrides, kv)
						}
					}
				}
				if len(overrides) != 1 || overrides[0] != key+"="+value {
					t.Fatalf("store overrides = %q, want only unchanged %q", overrides, key+"="+value)
				}
			})
		}
	}
}

func TestIsolatedEnvironWithoutPnpmStoreDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name, stub string
	}{
		{name: "absent"},
		{name: "failed", stub: "#!/bin/sh\nprintf '/unusable/store/v11\\n'\nexit 1\n"},
		{name: "empty", stub: "#!/bin/sh\nprintf '\\n'\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := t.TempDir()
			if tc.stub != "" {
				if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(tc.stub), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)
			out, err := IsolatedEnviron([]string{"PATH=" + bin, "KEEP_ME=1"}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, kv := range out {
				k, _, _ := strings.Cut(kv, "=")
				switch k {
				case "pnpm_config_store_dir", "PNPM_CONFIG_STORE_DIR", "npm_config_store_dir", "NPM_CONFIG_STORE_DIR":
					t.Errorf("added store override without successful discovery: %s", kv)
				}
			}
		})
	}
}

// Every host kind's session variables must be absent from a worker sandbox,
// and unrelated ones kept.
func TestIsolatedEnvironDropsEveryHostSession(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	in := []string{"HERDR_PANE_ID=p", "TMUX=/s,1,0", "HC_SESSION=x", "ORCA_PANE=y", "CLAUDE_CONFIG_DIR=/c", "CODEX_HOME=/x", "KEEP_ME=1", "PATH=/bin"}
	out, err := IsolatedEnviron(in, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]bool{}
	for _, kv := range out {
		k, _, _ := strings.Cut(kv, "=")
		kept[k] = true
	}
	for _, k := range []string{"HERDR_PANE_ID", "TMUX", "HC_SESSION", "ORCA_PANE", "CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
		if kept[k] {
			t.Errorf("host variable %s survived isolation", k)
		}
	}
	if !kept["KEEP_ME"] {
		t.Error("isolation dropped an unrelated variable")
	}
}

// IsolatedEnviron and isolate_env (test/lib/isolate.sh) must drop the same
// exact names. CLAUDE_CONFIG_DIR is the one intended difference: test/runner.sh
// pins its own before it calls isolate_env. The names live in
// hostenv.IsolationVars, so the script may unset only what it reads.
// rota:tree-scan
func TestIsolationExactNamesMatchShell(t *testing.T) {
	names := []string{"SSH_AUTH_SOCK", "SSH_AGENT_PID", "ROTA_CONFIG_DIR", "ROTA_CORE_STATE_DIR", "CODEX_HOME", "CLAUDE_CONFIG_DIR", "ROTA_KEEP_ME"}
	env := []string{"PATH=" + os.Getenv("PATH"), "GOCACHE=" + t.TempDir()}
	for _, n := range names {
		env = append(env, n+"=/caller")
	}
	survivors := func(environ []string) []string {
		var kept []string
		for _, kv := range environ {
			if k, _, _ := strings.Cut(kv, "="); slices.Contains(names, k) {
				kept = append(kept, k)
			}
		}
		slices.Sort(kept)
		return kept
	}

	goOut, err := IsolatedEnviron(env, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if got, want := survivors(goOut), []string{"ROTA_KEEP_ME"}; !slices.Equal(got, want) {
		t.Errorf("Go survivors = %v, want %v", got, want)
	}

	script, err := os.ReadFile("../../test/lib/isolate.sh")
	if err != nil {
		t.Fatal(err)
	}
	if literal := regexp.MustCompile(`\bunset[ \t]+[^"$\s]\S*`).FindString(string(script)); literal != "" {
		t.Errorf("isolate.sh names a variable itself (%q); add it to hostenv.IsolationVars", literal)
	}

	cmd := exec.Command("bash", "-c", `set -euo pipefail; source "$1"; isolate_env "$2"; env`, "parity", "../../test/lib/isolate.sh", t.TempDir())
	cmd.Env = env
	shellOut, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("isolate_env: %v\n%s", err, shellOut)
	}
	if got, want := survivors(strings.Split(string(shellOut), "\n")), []string{"CLAUDE_CONFIG_DIR", "ROTA_KEEP_ME"}; !slices.Equal(got, want) {
		t.Errorf("shell survivors = %v, want %v", got, want)
	}
}
