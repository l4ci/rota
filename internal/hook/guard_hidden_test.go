package hook

import (
	"strings"
	"testing"
)

// The git arguments a wrapper, an alias or an expansion supplies are hidden
// from the guard (#5133). Each deny row names what hides them; each keep row
// is an ordinary line that must stay allowed.
func TestGuardHiddenGitArguments(t *testing.T) {
	deny := []struct{ line, names string }{
		// 1: the subcommand and its arguments come from expansions.
		{`git $(echo push --force origin topic)`, "subcommand"},
		{`git $(echo push) $(echo --force) origin topic`, "subcommand"},
		{"git `echo push --force origin topic`", "subcommand"},
		{`git $SUB`, "subcommand"},
		{`git -C /elsewhere $(echo reset --hard)`, "subcommand"},
		{`git $(echo -C /elsewhere) reset --hard`, "subcommand"},
		{`git $(echo -c alias.p=push) p --force origin topic`, "subcommand"},
		{`git $(echo --git-dir=/elsewhere/.git) reset --hard`, "subcommand"},
		{`git push $(echo --force) origin topic`, "push argument"},
		{`git push "$FLAGS" origin topic`, "push argument"},
		{`f(){ git push "$@"; }; f --force origin topic`, "push argument"},
		{`$(echo git) push $(echo --force) origin topic`, "program name"},
		{`$G push "$F" origin topic`, "program name"},
		// 2: a shell script reads its git arguments from positional parameters.
		{`bash -c 'git "$@"' _ push --force origin topic`, "positional"},
		{`bash -c 'git push "$@"' _ --force origin topic`, "positional"},
		{`sh -c 'git push $1 $2 $3' _ --force origin topic`, "positional"},
		{`bash -c 'git push "${@}"' _ --force origin topic`, "positional"},
		{`bash -c 'git $0 --force origin topic' push`, "positional"},
		{`bash -c 'git push $*' _ --force origin topic`, "positional"},
		{`echo push --force origin topic | xargs bash -c 'git "$@"' _`, "positional"},
		{`bash -c '"$@"' _ git push --force origin topic`, "positional"},
		{`echo git push --force origin topic | xargs bash -c '"$@"' _`, "positional"},
		{`bash -c '"$@"' _ $(echo git push --force origin topic)`, "positional"},
		// 3: GNU parallel supplies the arguments.
		{`parallel git ::: push --force origin topic`, "parallel"},
		{`parallel git push --force origin ::: topic`, "parallel"},
		{`parallel git {} --force origin topic ::: push`, "parallel"},
		{`parallel -j2 git push --force origin {} ::: topic`, "parallel"},
		{`parallel 'git push --force origin' ::: topic`, "parallel"},
		{`parallel ::: git ::: push ::: --force ::: origin ::: topic`, "parallel"},
		{`parallel ::: 'git push --force origin topic'`, "parallel"},
		{`echo git push --force origin topic | parallel`, "parallel"},
		{`parallel -I XX git XX --force origin topic ::: push`, "parallel"},
		{`parallel --replace XX git XX --force origin topic ::: push`, "parallel"},
		{`parallel -i XX git XX --force origin topic ::: push`, "parallel"},
		{`parallel --replace $(echo XX) git XX --force origin topic ::: push`, "parallel"},
		{`parallel -i $(echo XX) git XX --force origin topic ::: push`, "parallel"},
		{`parallel --rpl '{x} s/a/b/' git {x} ::: push`, "parallel"},
		{`parallel git $(echo push) --force origin ::: topic`, "parallel"},
		{`parallel env -C /elsewhere git reset --hard ::: x`, "parallel"},
		// 4: find supplies the arguments.
		{`find . -maxdepth 0 -exec git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -execdir git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -ok git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -okdir git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -exec git {} --force origin topic \;`, "find"},
		{`find . -maxdepth 0 -exec git push --force {} +`, "find"},
		{`find . -maxdepth 0 -exec git add {} +`, "find"},
		{`find . -exec env git push --force origin {} \;`, "find"},
		// 5: an alias renames the subcommand.
		{`git -c alias.p=push p --force origin topic`, "alias"},
		{`git -calias.p=push p --force origin topic`, "alias"},
		{`git -c ALIAS.p=push p --force origin topic`, "alias"},
		{`git --config-env alias.p=V p --force origin topic`, "alias"},
		{`git --config-env=alias.p=V p --force origin topic`, "alias"},
		{`GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p GIT_CONFIG_VALUE_0=push git p --force origin topic`, "alias"},
		{`export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=alias.p GIT_CONFIG_VALUE_0=push; git p --force origin topic`, "alias"},
		{`git -c $(echo alias.p=push) p --force origin topic`, "alias"},
		{`git -c "$PAIR" p --force origin topic`, "alias"},
		{`GIT_CONFIG_PARAMETERS="'alias.p'='push'" git p --force origin topic`, "alias"},
		{`git -c include.path=/tmp/aliases p --force origin topic`, "alias"},
		{`git -c includeIf.onbranch:x.path=/tmp/aliases p --force origin topic`, "alias"},
		{`GIT_CONFIG_GLOBAL=/tmp/aliases git p --force origin topic`, "alias"},
		{`GIT_CONFIG_SYSTEM=/tmp/aliases git p --force origin topic`, "alias"},
		{`GIT_CONFIG=/tmp/aliases git p --force origin topic`, "alias"},
	}
	for _, tc := range deny {
		t.Run(tc.line, func(t *testing.T) {
			got := Guard(tc.line, guardEnv())
			if !strings.Contains(got, tc.names) || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want a refusal naming %q that asks for the plain command", tc.line, got, tc.names)
			}
		})
	}
	for _, line := range []string{
		`$X -f bar`,
		`$X -d foo`,
		`$(which python3) -m pytest`,
		`$EDITOR notes.md`,
		`$EDITOR $FILE`,
		`xargs -I{} git diff -- {}`,
		`find . -name '*.go' -exec gofmt -l {} +`,
		`find . -name '*.go' -exec git log -1 -- {} \;`,
		`find . -type f -exec rm {} +`,
		`find . -name '*.orig' -delete`,
		`bash -c 'echo "$1"' _ x`,
		`bash -c 'git status' _ x`,
		`bash -c 'for f in "$@"; do gofmt -l "$f"; done' _ a.go`,
		`git -c user.name=x commit -m m`,
		`git -c color.ui=$(echo never) status`,
		`git -c include.path=/tmp/extra status`,
		`GIT_CONFIG_GLOBAL=/dev/null git commit -m m`,
		`$EDITOR -f "$FILE"`,
		`git $(echo status) --short`,
		`git $SUBCOMMAND --help`,
		`git $(echo reset) --hard`,
		`git $X log --oneline`,
		`git push origin ` + gBranch,
		`git push --force origin ` + gBranch,
		`parallel gzip ::: a b`,
		`parallel -j4 gofmt -l {} ::: a.go b.go`,
		`parallel git log -1 -- {} ::: a.go b.go`,
		`parallel ::: 'make a' 'make b'`,
	} {
		t.Run("keep "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}

// A wrapper's own directory and git variables reach the command it runs.
func TestGuardSupplierKeepsOuterScope(t *testing.T) {
	for _, line := range []string{
		`env -C /elsewhere find . -maxdepth 0 -exec git reset --hard \;`,
		`env -C /elsewhere parallel git reset --hard ::: x`,
		`find . -maxdepth 0 -execdir git reset --hard \;`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got == "" {
				t.Errorf("Guard(%q) allowed, want denied", line)
			}
		})
	}
}
