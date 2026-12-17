package hook

import (
	"encoding/json"
	"strings"
	"testing"

	_ "github.com/l4ci/rota/internal/testiso"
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

func TestGuardHomeConfigRoutes(t *testing.T) {
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME"} {
		for _, prefix := range []string{name + "=/x ", "env " + name + "=/x ", "export " + name + "=/x; ", "declare -x " + name + "=/x; ", name + "=/x; ", name + "=/x && ", "cd /x; " + name + "=$PWD; "} {
			for _, command := range []string{"git commit -m x", "git merge topic", "git push origin " + gBranch} {
				line := prefix + command
				t.Run(line, func(t *testing.T) {
					if got := decideQuoted(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
						t.Fatalf("reason = %q, want per-call config refusal", got)
					}
				})
			}
		}
		for _, line := range []string{
			"( " + name + "=/x; git commit -m x )",
			"{ " + name + "=/x; git commit -m x; }",
		} {
			t.Run(line, func(t *testing.T) {
				if got := decideQuoted(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
					t.Fatalf("reason = %q, want per-call config refusal", got)
				}
			})
		}
	}
}

func TestGuardPersistentConfigIncludes(t *testing.T) {
	for _, line := range []string{
		"git config include.path /f",
		"git config --global include.path /f",
		"git config includeIf.gitdir:/x/.path /f",
		"git config --add INCLUDE.path /f",
		"git config set --local includeIf.onbranch:topic.path /f",
		"git config --replace-all include.path /f old",
		"git config -f /config include.path /f",
		"git config include.path /f; git commit -m x",
		"echo /f | xargs git config include.path",
		"git config --unset include.path",
		"git config unset --value /f includeIf.gitdir:/x/.path",
		"git config --unset-all include.path /f",
		"git config --rename-section old include",
		"git config --global --rename-section old includeIf.gitdir:/x/",
		"git config --rename-section old INCLUDE",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decideQuoted(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "git config") || !strings.Contains(got, "include") {
				t.Fatalf("reason = %q, want config include refusal", got)
			}
		})
	}
}

func TestGuardHomeAndIncludePlainCommandsAllowed(t *testing.T) {
	for _, line := range []string{
		"HOME=/x go test ./...",
		"HOME=/x bash test/example.sh",
		"XDG_CONFIG_HOME=/x go test ./...",
		"env HOME=/x go test ./...",
		"export HOME=/x; go test ./...",
		"HOME=/x; go test ./...",
		"XDG_CONFIG_HOME=/x; go test ./...",
		"HOME=$CONFIG_HOME; git status",
		"HOME=/x git status",
		"env XDG_CONFIG_HOME=/x git diff",
		"export HOME=/x; git log -1",
		"export XDG_CONFIG_HOME=/x; git status",
		"export HOME=/x; unset HOME; git commit -m x",
		"export XDG_CONFIG_HOME=/x; unset XDG_CONFIG_HOME; git push origin " + gBranch,
		"HOME=/x go test ./...; git commit -m x",
		"env XDG_CONFIG_HOME=/x git status; git commit -m x",
		"git commit -m x",
		"git -c user.name=x commit -m x",
		"git config user.name x",
		"git config --global color.ui auto",
		"git config user.name include.path",
		"git config set user.name includeIf.example.path",
		"git config --get include.path",
		"git config get includeIf.gitdir:/x/.path",
		"git config include.path",
		"git config --rename-section old new",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decideQuoted(t, line, repoGit("origin", gBranch)); got != "" {
				t.Fatalf("denied %q: %s", line, got)
			}
		})
	}
}

func TestGuardExportedConfigAssignment(t *testing.T) {
	for _, tc := range []struct {
		first, next string
		denied      bool
	}{
		{first: "user.name", next: "core.hooksPath", denied: true},
		{first: "core.hooksPath", next: "user.name"},
	} {
		line := "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=" + tc.first + " GIT_CONFIG_VALUE_0=x; GIT_CONFIG_KEY_0=" + tc.next + "; git commit -m x"
		got := decideQuoted(t, line, repoGit("origin", gBranch))
		if tc.denied && !strings.Contains(got, "core.hooksPath") {
			t.Errorf("reason = %q, want core.hooksPath refusal", got)
		}
		if !tc.denied && got != "" {
			t.Errorf("denied %q: %s", line, got)
		}
	}
}

func TestGuardHomeExportExpansion(t *testing.T) {
	for _, name := range []string{"HOME", "XDG_CONFIG_HOME"} {
		prefix := "export " + name + `="$CONFIG_HOME"; `
		for _, command := range []string{"git status", "go test ./internal/git"} {
			if got := decideQuoted(t, prefix+command, repoGit("origin", gBranch)); got != "" {
				t.Errorf("denied %q: %s", prefix+command, got)
			}
		}
		if got := decideQuoted(t, prefix+"git commit -m x", repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
			t.Errorf("reason = %q, want per-call config refusal", got)
		}
	}
}
