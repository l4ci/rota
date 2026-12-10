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
		{`parallel -j2 git push --force origin {} ::: topic`, "parallel"},
		{`parallel 'git push --force origin' ::: topic`, "parallel"},
		{`parallel ::: git ::: push ::: --force ::: origin ::: topic`, "parallel"},
		{`parallel ::: 'git push --force origin topic'`, "parallel"},
		{`echo git push --force origin topic | parallel`, "parallel"},
		{`parallel -I XX git XX --force origin topic ::: push`, "parallel"},
		{`parallel -i $(echo XX) git XX --force origin topic ::: push`, "parallel"},
		{`parallel --rpl '{x} s/a/b/' git {x} ::: push`, "parallel"},
		{`parallel git $(echo push) --force origin ::: topic`, "parallel"},
		{`parallel env -C /elsewhere git reset --hard ::: x`, "parallel"},
		// 4: find supplies the arguments.
		{`find . -maxdepth 0 -exec git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -execdir git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -ok git push --force origin {} \;`, "find"},
		{`find . -maxdepth 0 -okdir git push --force origin {} \;`, "find"},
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

// Every hidden form crosses the public Guard seam for every program rule.
// A safe literal operation remains safe when only its data arguments are hidden.
func TestGuardHiddenCommandForms(t *testing.T) {
	programs := []struct{ name, prefix, operation, tail, safe string }{
		{"git", "git", "push", "--force origin topic", "git status"},
		{"gh", "gh pr", "merge", "12", "gh pr view"},
		{"glab", "glab mr", "merge", "12", "glab mr view"},
		{"tracker", "rota tracker call -- pr", "merge", "12", "rota tracker call -- pr view"},
	}
	forms := []struct {
		name string
		line func(prefix, operation, tail, safe string) string
		deny bool
	}{
		{"parameter", func(p, op, tail, safe string) string { return p + ` "$ACT" ` + tail }, true},
		{"substitution", func(p, op, tail, safe string) string { return p + ` $(printf ` + op + `) ` + tail }, true},
		{"backtick", func(p, op, tail, safe string) string { return p + " `printf " + op + "` " + tail }, true},
		{"stdin", func(p, op, tail, safe string) string { return "echo " + op + " | xargs " + p }, true},
		{"xargs replacement", func(p, op, tail, safe string) string { return "xargs -I ACT " + p + " ACT " + tail }, true},
		{"parallel replacement", func(p, op, tail, safe string) string { return "parallel " + p + " {} " + tail + " ::: " + op }, true},
		{"find replacement", func(p, op, tail, safe string) string { return "find . -exec " + p + " {} " + tail + ` \;` }, true},
		{"shell parameters", func(p, op, tail, safe string) string { return "bash -c '" + p + ` "$@"' _ ` + op + " " + tail }, true},
		{"hidden program", func(p, op, tail, safe string) string {
			_, rest, _ := strings.Cut(p, " ")
			return "$PROGRAM " + rest + " " + op + " " + tail
		}, true},
		{"literal unsafe", func(p, op, tail, safe string) string { return p + " " + op + " " + tail }, true},
		{"literal safe", func(p, op, tail, safe string) string { return safe }, false},
		{"safe data", func(p, op, tail, safe string) string { return safe + ` "$FILE"` }, false},
		{"safe stdin", func(p, op, tail, safe string) string { return "xargs " + safe }, false},
		{"safe replacement", func(p, op, tail, safe string) string { return "find . -exec " + safe + ` -- {} \;` }, false},
	}
	for _, form := range forms {
		for _, program := range programs {
			t.Run(form.name+"/"+program.name, func(t *testing.T) {
				line := form.line(program.prefix, program.operation, program.tail, program.safe)
				got := Guard(line, guardEnv())
				if (got != "") != form.deny {
					t.Fatalf("Guard(%q) = %q, want deny=%v", line, got, form.deny)
				}
			})
		}
	}
}

func TestGuardHiddenForgeAPI(t *testing.T) {
	for _, prefix := range []string{"gh", "glab", "rota tracker call --"} {
		for _, args := range []string{
			`api "$ENDPOINT" -X PUT`,
			`api repos/o/r/pulls/12/merge -X "$METHOD"`,
			`api graphql -f "$FIELD"`,
			`api graphql -f "query=query { node(id: $(printf 1)) { id } }"`,
			`api graphql -fquery=$(printf x)`,
		} {
			line := prefix + " " + args
			t.Run(line, func(t *testing.T) {
				if got := Guard(line, guardEnv()); got == "" {
					t.Fatalf("Guard(%q) allowed an unreadable API position", line)
				}
			})
		}
		for _, line := range []string{
			"xargs " + prefix + " api repos/o/r/pulls/12/merge",
			"find . -exec " + prefix + ` api {} \;`,
		} {
			t.Run(line, func(t *testing.T) {
				if got := Guard(line, guardEnv()); got == "" {
					t.Fatalf("Guard(%q) allowed supplier-built API arguments", line)
				}
			})
		}
	}
	for _, line := range []string{
		`gh -R "$REPO" pr view 12`,
		`gh api repos/o/r -H "$HEADER"`,
		`gh api graphql -f 'query=query($id: ID!){node(id:$id){id}}' -F id=x`,
		`rota tracker call -- pr view "$NUMBER"`,
		`rota item comment add 12 --body "$BODY"`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Fatalf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}
