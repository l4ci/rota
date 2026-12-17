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

// TestGuardHiddenAliasTargets pins the alias and GraphQL routes the #5747
// probe found (#5749): each is denied, and the reads beside them stay allowed.
func TestGuardHiddenAliasTargets(t *testing.T) {
	denied := []string{
		`git config alias.p "$X"`,
		`gh alias set land "$X"`,
		`gh alias set land -`,
		`gh alias set land`,
		`echo x | xargs gh alias set`,
		`echo x | xargs git config alias.p`,
		`find . -exec git config alias.p {} \;`,
		`gh alias import file.yml`,
		`gh alias import -`,
		`git config alias.p '-C . push'`,
		`git config alias.p '!git -C . push origin HEAD:main'`,
		`git config alias.p '!sh -c "git push origin HEAD:main"'`,
		`git config alias.p '!f() { git push origin HEAD:main; }; f'`,
		`gh alias set m 'api -X PUT repos/o/r/pulls/1/merge'`,
		`gh alias set --shell m 'sh -c "gh pr merge 1"'`,
		`gh api graphql -f query='mutation { mergeBranch(input:{base:"main"}) { mergeCommit { oid } } }'`,
		`gh api graphql -f query='mutation { updateRef(input:{refId:"x"}) { clientMutationId } }'`,
		`git config alias.p push unset`,
		`git config alias.p push get`,
		`git config -f unset alias.p push`,
		`gh alias set land 'git push origin HEAD:main' --shell`,
		`gh alias set land 'gh pr merge 1' -s`,
		`gh alias set land --clobber 'git push origin HEAD:main' -s`,
		`gh alias set --shell=true land 'git push origin HEAD:main'`,
		`gh alias set -s=true land 'git push origin HEAD:main'`,
		`gh alias set --shell=false land 'pr merge 1'`,
		`gh alias set land 'git clean -fd' --shell`,
		`git config "$K" push`,
		`echo alias.p push | xargs git config`,
		`echo alias.p | xargs -I{} git config {} push`,
		`find . -exec git config {} push \;`,
		`git config set "$K" push`,
		`git config set --value x "$K" push`,
		`gh alias set -ss land 'git push origin HEAD:main'`,
		`gh alias set -sc land 'git push origin HEAD:main'`,
		`gh alias set -ss land 'sh -c "git push origin HEAD:main"'`,
	}
	for _, line := range denied {
		t.Run("deny "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got == "" {
				t.Fatalf("allowed hidden alias route: %s", line)
			}
		})
	}
	allowed := []string{
		`gh alias list`,
		`git config --get alias.co`,
		`git config alias.co`,
		`git config user.name x`,
		`gh pr view 12`,
		`gh api repos/o/r/pulls/1`,
		`gh api -X GET repos/o/r/pulls/1/files`,
		`gh alias set pv 'pr view'`,
		`git config alias.l 'log --oneline'`,
		`git config alias.co '!git checkout $1'`,
		`git config unset alias.p`,
		`git config --unset alias.p`,
		`git config "$K"`,
		`git config --get "$K"`,
		`git config --file "$F" user.name x`,
		`gh alias set say 'echo push' --shell`,
		`gh alias set say 'echo push' -s`,
	}
	for _, line := range allowed {
		t.Run("allow "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Fatalf("denied harmless alias operation: %s: %s", line, got)
			}
		})
	}
}
