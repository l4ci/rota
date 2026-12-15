package cli

import (
	"context"
	"fmt"
	"github.com/l4ci/rota/internal/proc"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestTestAuditUnavailable(t *testing.T) {
	type auditCase struct {
		name, cfg string
		code      int
		errorText string
	}
	cases := []auditCase{{"defaults", "{}", ExitOK, ""}}
	for _, key := range []string{"maxFullGateSeconds", "prsBetweenAudits"} {
		for _, raw := range []string{"0", "1073741824", "1073741825", "-1", `"many"`} {
			code, errorText := ExitOK, ""
			switch raw {
			case "1073741825", "-1", `"many"`:
				code, errorText = ExitUsage, "test.audit."+key+" must be an integer, 0 or more"
			}
			cases = append(cases, auditCase{
				key + "=" + raw, fmt.Sprintf(`{"test":{"audit":{%q:%s}}}`, key, raw), code, errorText,
			})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := tierProject(t, tc.cfg)
			code, out, errout := rotaInWith(t, testDeps(), root, "test-audit", "--check", "--json")
			if code != tc.code {
				t.Fatalf("exit %d, want %d: %s %s", code, tc.code, out, errout)
			}
			if tc.code == ExitOK && !strings.Contains(out, "unavailable") {
				t.Fatalf("missing evidence must stay unavailable: %s", out)
			}
			if tc.errorText != "" && !strings.Contains(errout, tc.errorText) {
				t.Fatalf("error %q must contain %q", errout, tc.errorText)
			}
		})
	}
}

func TestTestAuditListsOnlyAndCheckDoesNotWrite(t *testing.T) {
	root := tierProject(t, `{"test":{"fast":["DO NOT RUN"],"full":["DO NOT RUN"]}}`)
	write(t, filepath.Join(root, "playwright.config.ts"), "export default {}")
	write(t, filepath.Join(root, "node_modules", ".bin", "playwright"), "fake")
	deps := testDeps()
	calls := 0
	deps.Proc = func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		calls++
		if !reflect.DeepEqual(c.Args, []string{"test", "--list", "--reporter=json", "--config", filepath.Join(root, "playwright.config.ts")}) {
			t.Fatalf("not a listing: %+v", c)
		}
		return proc.Result{Stdout: `{"suites":[{"file":"tests/a.spec.ts","specs":[{"title":"a","file":"tests/a.spec.ts","line":1,"tests":[{"projectName":"chromium"},{"projectName":"webkit"}]}]}]}`}, nil
	}
	code, out, errout := rotaInWith(t, deps, root, "test-audit", "--check", "--json")
	if code != 0 || calls != 0 {
		t.Fatalf("check executes commands: %d %d %s %s", code, calls, out, errout)
	}
	checkpoint := filepath.Join(root, ".git", "rota", "test-audit.json")
	if _, err := os.Stat(checkpoint); !os.IsNotExist(err) {
		t.Fatalf("check wrote checkpoint: %v", err)
	}
	code, out, errout = rotaInWith(t, deps, root, "test-audit", "--json")
	if code != 0 || calls != 1 {
		t.Fatalf("audit: %d %d %s %s", code, calls, out, errout)
	}
	d := data(t, out)
	if d["checkpointRecorded"] != true || d["complete"] != true {
		t.Fatalf("complete audit not recorded: %v", d)
	}
	before, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	deps.Proc = func(_ context.Context, c proc.Cmd) (proc.Result, error) {
		return proc.Result{ExitCode: 1, Stderr: "listing broke"}, nil
	}
	code, out, errout = rotaInWith(t, deps, root, "test-audit", "--json")
	if code != 0 || data(t, out)["complete"] != false || data(t, out)["checkpointRecorded"] != false {
		t.Fatalf("failed listing presented as complete: %d %s %s", code, out, errout)
	}
	after, _ := os.ReadFile(checkpoint)
	if string(before) != string(after) {
		t.Fatal("failed listing advanced checkpoint")
	}
}
