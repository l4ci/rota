package hook

import (
	"strings"
	"testing"
)

func TestGuardPushHookBypasses(t *testing.T) {
	for _, line := range []string{
		"git push --no-verify origin HEAD",
		"git -c core.hooksPath=/dev/null push origin HEAD",
		"git -c CORE.HOOKSPATH=/dev/null push origin HEAD",
		"git config --worktree core.hooksPath /dev/null",
		"git config --unset core.hooksPath",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got == "" {
				t.Fatalf("allowed hook bypass: %s", line)
			}
		})
	}
}

func TestGuardPushHookReadConfig(t *testing.T) {
	for _, line := range []string{"git config --get core.hooksPath", "git config get core.hooksPath", "git config --list", "git push origin HEAD", "git commit --no-verify -m checkpoint"} {
		if got := Guard(line, guardEnv()); got != "" {
			t.Fatalf("denied %s: %s", line, got)
		}
	}
}

// The env and hidden-key routes deny with the same reason as -c core.hooksPath.
func TestGuardHooksPathRoutes(t *testing.T) {
	want := Guard("git -c core.hooksPath=/dev/null push origin HEAD:topic", guardEnv())
	if want == "" {
		t.Fatal("-c form allowed")
	}
	for _, line := range []string{
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null git push origin HEAD:topic",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=CORE.HOOKSPATH GIT_CONFIG_VALUE_0=/dev/null git commit -m x",
		`git -c "$K"=x push origin HEAD:topic`,
		`git -c "$K"=x commit -m x`,
		// Loss markers carry no position, so a substitution anywhere in the
		// pair (even the value) is read as possibly the key.
		`git -c color.ui=$(echo never) status`,
		`git -c core.hooksPath$(echo =)y=z commit -m x`,
		`git -c $(echo core.hooksPath)=x commit -m x`,
		`git -c core.$(echo hooksPath)=x commit -m x`,
		"git -c `echo core.hooksPath`=x commit -m x",
		`git -c core.hooksP$(echo ath)=x commit -m x`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.$(echo hooksPath) git commit -m x`,
		`git --config-env="$K"=V commit -m x`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="$K" GIT_CONFIG_VALUE_0=x git commit -m x`,
		`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="$K" GIT_CONFIG_VALUE_0=x git push origin HEAD:topic`,
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if got == "" {
				t.Fatalf("allowed: %s", line)
			}
			if !strings.Contains(got, "overrides core.hooksPath and disables worker hooks") {
				t.Fatalf("reason = %q, want the core.hooksPath reason (-c form: %q)", got, want)
			}
		})
	}
}
