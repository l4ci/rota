package hook

import (
	"encoding/json"
	"strings"
	"testing"
)

// decideQuoted is decide for a line that holds double quotes.
func decideQuoted(t *testing.T, line string, git GitFunc) string {
	t.Helper()
	q, _ := json.Marshal(line)
	p := mustPayload(t, []byte(`{"tool_name":"Bash","tool_input":{"command":`+string(q)+`},"cwd":"`+gWork+`"}`))
	return DecideGuard(GuardRequest{Payload: p, Slot: "dana", DefaultCwd: gWork, Git: git})
}

// A config file named by the environment can set core.hooksPath or remap a
// push, so a push under one is denied whatever its refspec (#5729).
func TestGuardPushUnderConfigFileDenies(t *testing.T) {
	for _, v := range []string{"GIT_CONFIG", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM"} {
		line := v + "=/f git push origin HEAD:topic"
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
}

// Three routes load a config file or set core.hooksPath on a subcommand that
// runs hooks, each named by its own case (#5729).
func TestGuardHookRunningCommandConfigRoutes(t *testing.T) {
	for _, tc := range []struct{ route, line string }{
		{"GIT_CONFIG_PARAMETERS core.hooksPath", `GIT_CONFIG_PARAMETERS="'core.hooksPath'='x'" git commit -m x`},
		{"GIT_CONFIG_PARAMETERS include.path", `GIT_CONFIG_PARAMETERS="'include.path'='/f'" git commit -m x`},
		{"GIT_CONFIG_PARAMETERS includeIf", `GIT_CONFIG_PARAMETERS="'includeIf.onbranch:x.path'='/f'" git commit -m x`},
		{"GIT_CONFIG_PARAMETERS hidden value", `GIT_CONFIG_PARAMETERS="$X" git commit -m x`},
		{"GIT_CONFIG_PARAMETERS substituted value", `GIT_CONFIG_PARAMETERS="$(echo x)" git commit -m x`},
		{"-c include.path", "git -c include.path=/f commit -m x"},
		{"-c includeIf", "git -c includeIf.onbranch:x.path=/f commit -m x"},
		{"GIT_CONFIG_GLOBAL file", "GIT_CONFIG_GLOBAL=/f git commit -m x"},
		{"GIT_CONFIG file", "GIT_CONFIG=/f git commit -m x"},
		{"GIT_CONFIG_SYSTEM file", "GIT_CONFIG_SYSTEM=/f git commit -m x"},
		{"file on merge", "GIT_CONFIG_GLOBAL=/f git merge topic"},
		{"exported file on push", "export GIT_CONFIG_GLOBAL=/dev/null; git push origin HEAD:topic"},
		{"include on push", "git -c include.path=/f push origin HEAD:topic"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			if got := decideQuoted(t, tc.line, repoGit("origin", gBranch)); got == "" {
				t.Errorf("allowed: %s", tc.line)
			}
		})
	}
}

func TestGuardHookRunningCommandPlainConfigAllowed(t *testing.T) {
	for _, line := range []string{
		"git -c user.name=x commit -m x",
		"git commit -m x",
		"GIT_CONFIG_PARAMETERS=\"'user.name'='x'\" git commit -m x",
		"GIT_CONFIG_GLOBAL=/f git status", // runs no hook: out of scope
	} {
		t.Run(line, func(t *testing.T) {
			if got := decideQuoted(t, line, repoGit("origin", gBranch)); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
}
