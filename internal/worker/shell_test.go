package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/proc"
)

// Fake only the process boundary: the default Env.Shell adapters must retain
// the process result and pass the command's execution policy through to it.
func TestShellProcessResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		res  proc.Result
		err  error
		out  string
		code int
	}{
		{"exit", proc.Result{Stdout: "failed\n", ExitCode: 23}, nil, "failed\n", 23},
		{"cancel", proc.Result{Stdout: "before"}, context.Canceled, "before\n[timed out: context canceled]\n", 124},
		{"deadline", proc.Result{Stdout: "before\n"}, fmt.Errorf("wrapped: %w", context.DeadlineExceeded), "before\n[timed out: wrapped: context deadline exceeded]\n", 124},
		{"empty cancel", proc.Result{}, context.Canceled, "[timed out: context canceled]\n", 124},
		{"start failure", proc.Result{}, errors.New("cannot start sh"), "cannot start sh", 127},
		{"truncated", proc.Result{Stdout: "head\n", Truncated: true, ExitCode: 7}, nil, "head\n[output truncated at 4 MiB]\n", 7},
		{"truncated cancel", proc.Result{Stdout: "head", Truncated: true}, context.Canceled, "head\n[output truncated at 4 MiB]\n[timed out: context canceled]\n", 124},
	} {
		for _, replace := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/replace=%t", tc.name, replace), func(t *testing.T) {
				ctx := context.Background()
				calls := 0
				e := Env{Config: NoConfig, Proc: func(gotCtx context.Context, c proc.Cmd) (proc.Result, error) {
					calls++
					if gotCtx != ctx || c.Name != "sh" || !reflect.DeepEqual(c.Args, []string{"-c", "command"}) || c.Dir != "/work" {
						t.Fatalf("process received wrong context or command: %+v", c)
					}
					if c.Timeout != proc.NoTimeout || !c.Combined || !c.Group || c.Kill == nil || c.MaxOutput != 4194304 {
						t.Fatalf("shell execution policy = %+v", c)
					}
					if (c.Environ != nil) != replace || len(c.Environ) != 0 {
						t.Fatalf("nil environment policy: got %#v, replace=%t", c.Environ, replace)
					}
					return tc.res, tc.err
				}}.WithDefaults()
				var out string
				var code int
				if replace {
					out, code = e.ShellEnv(ctx, "/work", "command", nil)
				} else {
					out, code = e.Shell(ctx, "/work", "command")
				}
				if calls != 1 || out != tc.out || code != tc.code {
					t.Fatalf("shell = %q, %d (%d processes); want %q, %d", out, code, calls, tc.out, tc.code)
				}
			})
		}
	}
}

// Exercise the public adapters against real processes as well: nil must inherit
// for Shell and IsolatedShell, but replace for ShellEnv, including an empty env.
func TestShellEnvironmentAndExit(t *testing.T) {
	t.Setenv("ROTA_SHELL_TEST_VALUE", "caller")
	e := Env{Config: NoConfig}.WithDefaults()
	for _, tc := range []struct {
		name string
		run  func(context.Context, string, string) (string, int)
		want string
	}{
		{"Shell", e.Shell, "caller"},
		{"ShellEnv nil", func(ctx context.Context, dir, cmd string) (string, int) { return e.ShellEnv(ctx, dir, cmd, nil) }, "unset"},
		{"ShellEnv empty", func(ctx context.Context, dir, cmd string) (string, int) { return e.ShellEnv(ctx, dir, cmd, []string{}) }, "unset"},
		{"ShellEnv pinned", func(ctx context.Context, dir, cmd string) (string, int) {
			return e.ShellEnv(ctx, dir, cmd, []string{"ROTA_SHELL_TEST_VALUE=pinned"})
		}, "pinned"},
		{"IsolatedShell nil", IsolatedShell(nil), "caller"},
		{"IsolatedShell empty", IsolatedShell([]string{}), "unset"},
		{"IsolatedShell pinned", IsolatedShell([]string{"ROTA_SHELL_TEST_VALUE=pinned"}), "pinned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out, code := tc.run(context.Background(), dir, `printf '%s\n' "${ROTA_SHELL_TEST_VALUE-unset}"; printf 'stderr\n' >&2; pwd; exit 23`)
			if want := tc.want + "\nstderr\n" + dir + "\n"; out != want || code != 23 {
				t.Fatalf("shell = %q, %d; want %q, 23", out, code, want)
			}
		})
	}
}

func TestShellCapsOutput(t *testing.T) {
	e := Env{Config: NoConfig}.WithDefaults()
	for name, run := range map[string]func(context.Context, string, string) (string, int){
		"Shell":         e.Shell,
		"ShellEnv":      func(ctx context.Context, dir, cmd string) (string, int) { return e.ShellEnv(ctx, dir, cmd, nil) },
		"IsolatedShell": IsolatedShell([]string{}),
	} {
		t.Run(name, func(t *testing.T) {
			for _, size := range []int{4194304, 5000000} {
				out, code := run(context.Background(), t.TempDir(), fmt.Sprintf(`head -c %d /dev/zero | tr '\0' x`, size))
				want := strings.Repeat("x", 4194304)
				if size > 4194304 {
					want += "\n[output truncated at 4 MiB]\n"
				}
				t.Logf("%s size=%d: retained payload=%d, total=%d, exit=%d", name, size, strings.Count(out, "x"), len(out), code)
				if code != 0 || out != want {
					t.Fatalf("%d-byte command: exit %d, output %d bytes; want exit 0, %d bytes", size, code, len(out), len(want))
				}
			}
			out, code := run(context.Background(), t.TempDir(), "echo hi")
			if code != 0 || out != "hi\n" {
				t.Fatalf("short output changed: %q, %d", out, code)
			}
		})
	}
}

// A gate or test-run command keeps the output written before its deadline.
func TestShellTimeoutKeepsOutput(t *testing.T) {
	e := Env{Config: NoConfig}.WithDefaults()
	for name, run := range map[string]func(context.Context, string, string) (string, int){
		"Shell": e.Shell,
		"ShellEnv": func(ctx context.Context, dir, command string) (string, int) {
			return e.ShellEnv(ctx, dir, command, nil)
		},
		"IsolatedShell": IsolatedShell([]string{}),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(bg, 300*time.Millisecond)
			defer cancel()
			const command = "echo before; sleep 5"
			res, err := (Env{Config: NoConfig, Shell: run}).RunVerify(ctx, []string{command}, t.TempDir())
			if res.LogPath != "" {
				t.Cleanup(func() { _ = os.Remove(res.LogPath) })
			}
			const want = "before\n[timed out: context deadline exceeded]\n"
			if err != nil || res.OK() || res.FailedOutput(command) != want || res.Log != "== "+command+"\n"+want {
				t.Fatalf("verification = %+v, %v; want failed run retaining partial output", res, err)
			}
			if data, err := os.ReadFile(res.LogPath); err != nil || string(data) != res.Log {
				t.Fatalf("saved log = %q, %v; want %q", data, err, res.Log)
			}
		})
	}
}
