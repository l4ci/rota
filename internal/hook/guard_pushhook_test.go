package hook

import "testing"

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
