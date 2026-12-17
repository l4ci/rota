package hook

import "testing"

func TestGuardPersistentLandingAliases(t *testing.T) {
	for _, line := range []string{
		`gh alias set land "pr merge"; gh land 12`,
		`gh alias set land 'pr merge'`,
		`gh alias set --clobber land 'pr merge --squash'`,
		`gh alias set --shell land 'gh pr merge "$1"'`,
		`git config alias.land "push origin HEAD:main"; git land`,
		`git config --global alias.p push`,
		`git config set --local alias.p 'push origin HEAD:main'`,
		`git config --add ALIAS.p '!git push origin HEAD:main'`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got == "" {
				t.Fatalf("allowed persistent landing alias: %s", line)
			}
		})
	}
	for _, line := range []string{
		`gh alias set pv 'pr view'`,
		`gh alias set push 'pr view'`,
		`gh alias list`,
		`gh alias delete land`,
		`gh alias set --shell say 'echo push'`,
		`git config alias.st status`,
		`git config alias.msg '!echo push'`,
		`git config --get alias.land`,
		`git config get alias.land`,
		`git config --unset alias.land`,
		`git config --unset-all alias.land push`,
		`git config unset alias.land`,
		`git config unset --value push alias.land`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Fatalf("denied harmless alias operation: %s: %s", line, got)
			}
		})
	}
}
