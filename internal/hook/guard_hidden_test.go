package hook

import (
	"fmt"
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
	reasons := map[string][4]string{
		"parameter":            {"git subcommand", "command positions", "command positions", "command positions"},
		"substitution":         {"git subcommand", "command positions", "command positions", "command positions"},
		"backtick":             {"git subcommand", "command positions", "command positions", "command positions"},
		"stdin":                {"xargs", "xargs", "xargs", "xargs"},
		"xargs replacement":    {"xargs", "xargs", "xargs", "xargs"},
		"parallel replacement": {"parallel", "parallel", "parallel", "parallel"},
		"find replacement":     {"find -exec", "find -exec", "find -exec", "find -exec"},
		"shell parameters":     {"positional parameters", "positional parameters", "positional parameters", "positional parameters"},
		"hidden program":       {"guarded git call", "guarded merge call", "guarded merge call", "guarded merge call"},
		"literal unsafe":       {"force-push", "workers never merge", "workers never merge", "workers never merge"},
	}
	for _, form := range forms {
		for index, program := range programs {
			t.Run(form.name+"/"+program.name, func(t *testing.T) {
				line := form.line(program.prefix, program.operation, program.tail, program.safe)
				got := Guard(line, guardEnv())
				want := reasons[form.name][index]
				if form.deny && (want == "" || !strings.Contains(got, want)) {
					t.Fatalf("Guard(%q) = %q, want refusal naming %q", line, got, want)
				}
				if !form.deny && got != "" {
					t.Fatalf("Guard(%q) = %q, want allow", line, got)
				}
			})
		}
	}
}

func TestGuardHiddenForgeAPI(t *testing.T) {
	for _, prefix := range []string{"gh", "glab", "rota tracker call --"} {
		for _, tc := range []struct{ args, reason string }{
			{`api "$ENDPOINT" -X PUT`, "command positions built by expansions"},
			{`api repos/o/r/pulls/12/merge -X "$METHOD"`, "api $METHOD repos/o/r/pulls/12/merge"},
			{`api graphql -f "$FIELD"`, "command positions built by expansions"},
			{`api graphql -f "query=query { node(id: $(printf 1)) { id } }"`, "command positions built by expansions"},
			{`api graphql -fquery=$(printf x)`, "api graphql query query= is not a literal"},
		} {
			line := prefix + " " + tc.args
			t.Run(line, func(t *testing.T) {
				if got := Guard(line, guardEnv()); !strings.Contains(got, tc.reason) {
					t.Fatalf("Guard(%q) = %q, want refusal naming %q", line, got, tc.reason)
				}
			})
		}
		for _, tc := range []struct{ line, reason string }{
			{"xargs " + prefix + " api repos/o/r/pulls/12/merge", "arguments supplied by xargs"},
			{"find . -exec " + prefix + ` api {} \;`, "arguments supplied by find -exec"},
		} {
			t.Run(tc.line, func(t *testing.T) {
				if got := Guard(tc.line, guardEnv()); !strings.Contains(got, tc.reason) {
					t.Fatalf("Guard(%q) = %q, want refusal naming %q", tc.line, got, tc.reason)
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

func TestGuardTrackerCallHiddenPrefix(t *testing.T) {
	const uncertain = "guard cannot read the rota tracker call verb built by expansions; run the command plainly"
	const merge = "workers never merge: gh pr merge is the orchestrator's seat"
	for _, tc := range []struct{ line, reason string }{
		{`rota tracker call -- pr merge 1`, merge},
		{`rota -"$F" tracker call -- pr merge 1`, uncertain},
		{`rota --repo="$R" tracker call -- pr merge 1`, uncertain},
		{`env --unset X rota tracker call -- pr merge 1`, merge},
		{`env --unset X rota -"$F" tracker call -- pr merge 1`, uncertain},
		{`env --unset X rota --repo="$R" tracker call -- pr merge 1`, uncertain},
		{`find . -exec rota tracker call -- pr merge 1 \;`, merge},
		{`find . -exec rota -"$F" tracker call -- pr merge 1 \;`, uncertain},
		{`find . -exec rota --repo="$R" tracker call -- pr merge 1 \;`, uncertain},
		{`rota tracker call -- pr view 1`, ""},
		{`env --unset X rota tracker call -- pr view 1`, ""},
		{`find . -exec rota tracker call -- pr view 1 \;`, ""},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
}

func TestGuardForgeSpecificReasonsWin(t *testing.T) {
	for _, tc := range []struct{ line, reason string }{
		{`rota tracker call -- api -H "$H" graphql -f query='mutation{mergeRequestAccept(...)}'`, "workers never merge: glab api graphql mergeRequestAccept is the orchestrator's seat"},
		{`rota tracker call -- api "$E" -f query='mutation{mergeRequestAccept}'`, "workers never merge: glab api graphql mergeRequestAccept is the orchestrator's seat"},
		{`find . -exec rota tracker call -- api graphql -f query='mutation{mergeRequestAccept(x:{})}' {} \;`, "workers never merge: glab api graphql mergeRequestAccept is the orchestrator's seat"},
		{`gh api graphql -f x=$(a) -f query=@q.graphql`, "guard could not parse: gh api graphql query query=@q.graphql is not a literal; run the command plainly"},
		{`rota tracker call -- api graphql -f x=$(a) -f query=$Q`, "guard could not parse: gh api graphql query query=$Q is not a literal; run the command plainly"},
		{`rota "$V" call -- pr merge 1`, "guard cannot read the rota tracker call verb built by expansions; run the command plainly"},
		{`rota $(echo tracker) call -- mr merge 1`, "guard cannot read the rota tracker call verb built by expansions; run the command plainly"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
}

func TestGuardForgeReadOnlyHiddenEndpoint(t *testing.T) {
	for _, prefix := range []string{"gh", "glab", "rota tracker call --"} {
		for _, args := range []string{
			`api "repos/{owner}/{repo}/issues/$N/comments" --paginate`,
			`api "repos/o/r/issues/$N"`,
			`api -X GET "repos/o/r/issues/$N"`,
			`api --method=GET "repos/o/r/issues/$N"`,
			`api -X HEAD "repos/o/r/issues/$N"`,
			`api "repos/o/r/issues/$N" -H "Accept: application/json"`,
		} {
			line := prefix + " " + args
			t.Run(line, func(t *testing.T) {
				if got := Guard(line, guardEnv()); got != "" {
					t.Fatalf("Guard(%q) = %q, want allow for a read-only API call", line, got)
				}
			})
		}
	}
}

func TestGuardForgeAdditionalChangedResults(t *testing.T) {
	for _, tc := range []struct{ line, reason string }{
		{`xargs gh api user`, "guard cannot read the gh arguments supplied by xargs; run the command plainly"},
		{`echo x | xargs gh api user`, "guard cannot read the gh arguments supplied by xargs; run the command plainly"},
		{`gh $SUB list`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`gh "$@"`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`rota tracker call -R "$R" -- mr merge 1`, "guard cannot read the rota tracker call command positions built by expansions; run the command plainly"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
}

func TestGuardForgeHiddenWordBeforeEndpoint(t *testing.T) {
	for _, tc := range []struct{ line, reason string }{
		{`gh api "$M" repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`gh api $(printf -- '-XPUT') repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`glab api "$E" projects/1/merge_requests/1/merge`, "guard cannot read the glab command positions built by expansions; run the command plainly"},
		{`rota tracker call -- api "$E" repos/o/r/pulls/12/merge`, "guard cannot read the rota tracker call command positions built by expansions; run the command plainly"},
		{`find . -exec gh api "repos/o/r/issues/$N/comments" \;`, ""},
		{`find . -exec gh api "repos/o/r/issues/$N/comments" \; -name '*.go'`, ""},
		{`gh api '' repos/o/r/pulls/12/merge -XPUT`, "workers never merge: gh api PUT repos/o/r/pulls/12/merge is the orchestrator's seat"},
		// `-name mergePullRequest` belongs to find, not to the exec'd gh call, which ends at `\;`.
		{`find . -exec gh api user \; -name mergePullRequest`, ""},
		{`find . -exec gh api graphql -f query=mergePullRequest \;`, "workers never merge: gh api graphql mergePullRequest is the orchestrator's seat"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
}

func TestGuardForgeHiddenOptionValues(t *testing.T) {
	for _, tc := range []struct{ line, reason string }{
		{`gh api -H $H repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`gh api -q $Q repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`glab api -H $H projects/1/merge_requests/1/merge`, "guard cannot read the glab command positions built by expansions; run the command plainly"},
		{`rota tracker call -- api -H $H repos/o/r/pulls/12/merge`, "guard cannot read the rota tracker call command positions built by expansions; run the command plainly"},
		{`gh api -H $H "$E"`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`glab api --header "$H" projects/1/merge_trains/merge_requests/2`, "guard cannot read the glab command positions built by expansions; run the command plainly"},
		{`glab api --header "$H" projects/1/merge_trains`, "guard cannot read the glab command positions built by expansions; run the command plainly"},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
	for _, tc := range []struct{ prefix, reason string }{
		{"gh", "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{"glab", "guard cannot read the glab command positions built by expansions; run the command plainly"},
		{"rota tracker call --", "guard cannot read the rota tracker call command positions built by expansions; run the command plainly"},
	} {
		line := tc.prefix + ` api "repos/o/r/issues/$N" -H "$HEADER"`
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", line, got, tc.reason)
			}
		})
	}
	for _, option := range []string{"-H", "--header", "-q", "--jq", "-t", "--template", "-R", "--repo", "--hostname", "--cache", "--output", "--placeholder"} {
		for _, tc := range []struct{ line, reason string }{
			{"gh api " + option + ` "$VALUE" repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
			{`gh api "$E" ` + option + ` "$VALUE"`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
			{`gh api repos/o/r/pulls ` + option + ` "$VALUE"`, ""},
			{`gh api "$E" ` + option + ` fixed`, ""},
		} {
			t.Run(tc.line, func(t *testing.T) {
				if got := Guard(tc.line, guardEnv()); got != tc.reason {
					t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
				}
			})
		}
	}
}

func TestGuardForgePreviewOptionValue(t *testing.T) {
	for _, option := range []string{"-p", "--preview"} {
		for _, tc := range []struct{ line, reason string }{
			{`gh api "$E" ` + option + ` corsair`, ""},
			{"gh api " + option + ` corsair "$E"`, ""},
			{`gh api repos/o/r/pulls ` + option + ` "$PREVIEW"`, ""},
			{"gh api " + option + ` "$PREVIEW" repos/o/r/pulls/12/merge`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
			{`gh api "$E" ` + option + ` "$PREVIEW"`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
			// The option takes the next word as its value, so here it swallows the
			// only endpoint and gh runs no merge call: the removed second reading denied it.
			{"gh api " + option + ` repos/o/r/pulls/12/merge -XPUT`, ""},
			// With a value taken, the merge PUT is the real call and is the first refusal.
			{"gh api " + option + ` corsair repos/o/r/pulls/12/merge -XPUT graphql -f query=@q.graphql`, "workers never merge: gh api PUT repos/o/r/pulls/12/merge is the orchestrator's seat"},
		} {
			t.Run(tc.line, func(t *testing.T) {
				if got := Guard(tc.line, guardEnv()); got != tc.reason {
					t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
				}
			})
		}
	}
}

// A hidden word anywhere in an api call is refused when the endpoint names a
// merge path (#5322), whatever option carries it. A readable non-merge
// endpoint keeps its behaviour.
func TestGuardForgeHiddenWordAtMergeEndpoint(t *testing.T) {
	const gh = `guard cannot read "%s" in a gh api call that can reach a merge path; run the command plainly`
	const glab = `guard cannot read "%s" in a glab api call that can reach a merge path; run the command plainly`
	for _, tc := range []struct{ line, reason string }{
		{`gh api -X GET repos/o/r/pulls/12/merge --input "$F"`, fmt.Sprintf(gh, `$F`)},
		{`gh api -X GET repos/o/r/pulls/12/merge -f "a=$V"`, fmt.Sprintf(gh, `a=$V`)},
		{`gh api -X GET repos/o/r/pulls/12/merge -F a=$V`, fmt.Sprintf(gh, `a=$V`)},
		{`gh api -X GET repos/o/r/pulls/12/merge --field=a=$V`, fmt.Sprintf(gh, `--field=a=$V`)},
		{`glab api -X GET projects/1/merge_trains/merge_requests/2 --input "$F"`, fmt.Sprintf(glab, `$F`)},
		{`glab api -X GET projects/1/merge_requests/1/merge -F "a=$V"`, fmt.Sprintf(glab, `a=$V`)},
		// Already refused by the position check, which keeps its reason.
		{`gh api repos/o/r/pulls/12/merge --some-flag "$V"`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		// A write method to a merge endpoint keeps the merge reason, hidden words or not.
		{`gh api --input "$F" repos/o/r/pulls/12/merge`, "workers never merge: gh api POST repos/o/r/pulls/12/merge is the orchestrator's seat"},
		{`gh api -X PUT repos/o/r/pulls/12/merge -f "a=$V"`, "workers never merge: gh api PUT repos/o/r/pulls/12/merge is the orchestrator's seat"},
		{`glab api -X PUT projects/1/merge_requests/1/merge -F "a=$V"`, "workers never merge: glab api PUT projects/1/merge_requests/1/merge is the orchestrator's seat"},
		// A hidden merge endpoint or query string is itself a hidden word.
		{`gh api "repos/o/r/pulls/$N/merge"`, fmt.Sprintf(gh, `repos/o/r/pulls/$N/merge`)},
		{`gh api "repos/o/r/pulls/12/merge?x=$V"`, fmt.Sprintf(gh, `repos/o/r/pulls/12/merge?x=$V`)},
		// The rota tracker call forms judge the same.
		{`rota tracker call -- api -X GET repos/o/r/pulls/12/merge --input "$F"`, fmt.Sprintf(gh, `$F`)},
		{`rota tracker call -- api -X GET projects/1/merge_trains/merge_requests/2 -F "a=$V"`, fmt.Sprintf(gh, `a=$V`)}, // tracker call tries gh first
		{`rota tracker call -- api -X PUT repos/o/r/pulls/12/merge -f "a=$V"`, "workers never merge: gh api PUT repos/o/r/pulls/12/merge is the orchestrator's seat"},
		// An unquoted expansion is word-split, so it may add a merge path or a method.
		{`gh api repos/o/r/pulls/$N`, `guard cannot read unquoted "repos/o/r/pulls/$N" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`glab api projects/1/issues/$N`, `guard cannot read unquoted "projects/1/issues/$N" in a glab api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`rota tracker call -- api repos/o/r/pulls/$N`, `guard cannot read unquoted "repos/o/r/pulls/$N" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`gh api -X GET repos/o/r/issues/5 $ARGS`, "guard cannot read the gh command positions built by expansions; run the command plainly"}, // already refused
		{`gh api repos/o/r/pulls/12/mer{ge,ge} -X PUT`, `guard cannot read unquoted "repos/o/r/pulls/12/mer{ge,ge}" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`gh api repos/o/r/pulls/12/merge -X{GET,PUT}`, "workers never merge: gh api {GET,PUT} repos/o/r/pulls/12/merge is the orchestrator's seat"},
		{`gh api repos/o/r/pulls/12/mer{ge," "}`, `guard cannot read unquoted "repos/o/r/pulls/12/mer{ge, }" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`gh api repos/o/r/pulls/12/mer{g{e,x},ge}`, `guard cannot read unquoted "repos/o/r/pulls/12/mer{g{e,x},ge}" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`gh api repos/o/r/pulls/12/mer{ge,"a\"b c"}`, `guard cannot read unquoted "repos/o/r/pulls/12/mer{ge,a\"b c}" in a gh api call: word splitting or brace expansion can add a merge path or option; quote it`},
		{`gh api repos/o/r/pulls/12/mer{ge,$'a\\'b c'}`, "guard could not parse: shlex: cannot read ANSI-C quoting with backslashes; run the command plainly"},
		// A query string, a placeholder or a quoted brace stays one word.
		{`gh api repos/{owner}/{repo}/pulls`, ""},
		{`gh api "repos/o/r/issues?state=open"`, ""},
		{`gh api repos/o/r/issues?state=open`, ""},
		{`gh api 'repos/o/r/issues/{a,b}'`, ""},
		// A quoted expansion stays one word.
		{`gh api "repos/o/r/pulls/$N"`, ""},
		// A readable endpoint that names no merge path keeps today's behaviour.
		{`gh api repos/o/r/issues/5 --input "$F"`, ""},
		{`gh api -X GET repos/o/r/issues/5 -f "a=$V"`, ""},
		{`glab api projects/1/issues -F "a=$V"`, ""},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
}

// A brace group or a pathname glob in a forge command, subcommand or api
// word is rewritten by the shell before the CLI runs, so the guard would
// judge text that never reaches it (#5351). The refusal names the word.
func TestGuardForgeBraceAndGlobWords(t *testing.T) {
	for _, tc := range []struct{ line, word string }{
		{`gh {api,-XPUT,repos/o/r/pulls/12/merge}`, `{api,-XPUT,repos/o/r/pulls/12/merge}`},
		{`gh pr mer{ge,} 12`, `mer{ge,}`},
		{`gh pr {merge,12}`, `{merge,12}`},
		{`glab mr {merge,5}`, `{merge,5}`},
		{`glab mr mer{ge,} 5`, `mer{ge,}`},
		{`rota tracker call -- {api,-XPUT,repos/o/r/pulls/12/merge}`, `{api,-XPUT,repos/o/r/pulls/12/merge}`},
		{`rota tracker call -- pr {merge,12}`, `{merge,12}`},
		{`gh api -X PUT repos/o/r/pulls/12/mer?e`, `repos/o/r/pulls/12/mer?e`},
		{`gh api -X PUT repos/o/r/pulls/12/mer*`, `repos/o/r/pulls/12/mer*`},
		{`gh api -X PUT repos/o/r/pulls/12/mer[g]e`, `repos/o/r/pulls/12/mer[g]e`},
		{`glab api -X PUT projects/1/merge_requests/2/mer?e`, `projects/1/merge_requests/2/mer?e`},
		{`gh api -X PUT repos/o/r/pulls/1?=/merge`, `repos/o/r/pulls/1?=/merge`},
		{`gh -R {o/r,pr} merge 12`, `{o/r,pr}`},
		{`gh --repo {o/r,pr} merge 12`, `{o/r,pr}`},
		{`glab -R {o/r,mr} merge 5`, `{o/r,mr}`},
		{`rota --repo x tracker {call,--} pr merge 12`, `{call,--}`},
		{`rota -C d {tracker,call} -- pr merge 12`, `{tracker,call}`},
		{`rota --repo x --cwd y {tracker,call} -- pr merge 12`, `{tracker,call}`},
		{`strace -f {gh,pr,merge,12,-m,-b"{"}`, `{gh,pr,merge,12,-m,-b{}`},
		{`strace -f {gh,pr,merge,12,-m,-b"}"}`, `{gh,pr,merge,12,-m,-b}}`},
		{`strace -f {gh,pr,merge,12,-m,-b\}}`, `{gh,pr,merge,12,-m,-b}}`},
		{`strace -f {gh,pr,merge,12,-m,-b'{'}`, `{gh,pr,merge,12,-m,-b{}`},
		{`foo {gh,pr,"{"} merge 12`, `{gh,pr,{}`},
		{`foo {a,"b,c"}{x,y"}"} pr merge 12`, `{a,b,c}{x,y}}`},
		{`strace {g..g}h pr merge 12`, `{g..g}h`},
		{`rota tr{a..a}cker call -- pr merge 12`, `tr{a..a}cker`},
		{`touch f{a..c}.txt`, `f{a..c}.txt`},
		{`strace ?? pr merge 12`, `??`},
		{`strace * pr merge 12`, `*`},
		{`rota ??????? call -- pr merge 12`, `???????`},
		{`foo *?? pr merge 12`, `*??`},
		{`strace {gh,pr} merge 12`, `{gh,pr}`},
		{`strace -f {gh,pr,merge,12}`, `{gh,pr,merge,12}`},
		{`flock l {gh,pr} merge 12`, `{gh,pr}`},
		{`chroot / {gh,pr} merge 12`, `{gh,pr}`},
		{`watch {gh,pr} merge 12`, `{gh,pr}`},
		{`unbuffer {gh,pr} merge 12`, `{gh,pr}`},
		{`ltrace {gh,api} -XPUT repos/o/r/pulls/12/merge`, `{gh,api}`},
		{`foo {gh,pr} merge 12`, `{gh,pr}`},
		{`foo /usr/bin/{gh,x} pr merge 12`, `/usr/bin/{gh,x}`},
		{`foo {a,{gh,b}} pr merge 12`, `{a,{gh,b}}`},
		{`foo g? pr merge 12`, `g?`},
		{`foo g{g..i} pr merge 12`, `g{g..i}`},
		{`foo {f..h}{h,x} pr merge 12`, `{f..h}{h,x}`},
		{`foo [!x]h pr merge 12`, `[!x]h`},
		{`foo [[:lower:]]h pr merge 12`, `[[:lower:]]h`},
		{`foo gl[a]b pr merge 12`, `gl[a]b`},
		{`foo /usr/bin/g* pr merge 12`, `/usr/bin/g*`},
		{`foo r?ta tracker call -- pr merge 12`, `r?ta`},
		{`{gh,pr} merge 12`, `{gh,pr}`},
		{`{gh,api} -XPUT repos/o/r/pulls/12/merge`, `{gh,api}`},
		{`{gh,pr,merge,12}`, `{gh,pr,merge,12}`},
		{`{glab,mr,merge,5}`, `{glab,mr,merge,5}`},
		{`{rota,tracker} call -- pr merge 12`, `{rota,tracker}`},
		{`rota tracker {call,--} pr merge 12`, `{call,--}`},
		{`rota {tracker,call} -- pr merge 12`, `{tracker,call}`},
		{`env {gh,pr} merge 12`, `{gh,pr}`},
		{`FOO=1 {gh,pr,merge,12}`, `{gh,pr,merge,12}`},
		{`sudo {gh,pr} merge 12`, `{gh,pr}`},
		{`gh pr mer[g' ']e 12`, `mer[g ]e`},
		{`gh pr mer[g]e 12`, `mer[g]e`},
		{`gh pr mer?e 12`, `mer?e`},
		{`glab mr m*e 5`, `m*e`},
		{`gh pr merg* 12`, `merg*`},
		{`rota tracker call -- api -X PUT repos/o/r/pulls/12/mer?e`, `repos/o/r/pulls/12/mer?e`},
		{`{gh,echo} pr merge 12`, `{gh,echo}`},
		{`g[h] pr mer?e 12`, `g[h]`},
		{`/usr/bin/g? api -X PUT repos/o/r/pulls/12/merge`, `/usr/bin/g?`},
		// Through the wrappers the guard already unwraps.
		{`env gh {api,-XPUT,repos/o/r/pulls/12/merge}`, `{api,-XPUT,repos/o/r/pulls/12/merge}`},
		{`command gh pr {merge,12}`, `{merge,12}`},
		{`sudo gh pr mer{ge,} 12`, `mer{ge,}`},
		{`bash -c 'gh pr {merge,12}'`, `{merge,12}`},
		{`sh -c "glab mr {merge,5}"`, `{merge,5}`},
		{`xargs gh pr {merge,12}`, `{merge,12}`},
		{`parallel gh pr mer?e ::: 12`, `mer?e`},
		{`env {gh,echo} pr merge 12`, `{gh,echo}`},
	} {
		t.Run(tc.line, func(t *testing.T) {
			got := Guard(tc.line, guardEnv())
			if got == "" || !strings.Contains(got, fmt.Sprintf("%q", tc.word)) {
				t.Fatalf("Guard(%q) = %q, want a refusal naming %q", tc.line, got, tc.word)
			}
		})
	}
	for _, tc := range []struct{ line, reason string }{
		{`gh pr $A{,x} 12`, "guard cannot read the gh command positions built by expansions; run the command plainly"},
		{`gh api graphql -f query=@q?.graphql`, "guard could not parse: gh api graphql query query=@q?.graphql is not a literal; run the command plainly"},
	} {
		t.Run("keeps "+tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); got != tc.reason {
				t.Fatalf("Guard(%q) = %q, want %q", tc.line, got, tc.reason)
			}
		})
	}
	for _, line := range []string{
		`gh api "repos/{owner}/{repo}/pulls"`,
		`gh api repos/{owner}/{repo}/pulls`,
		`gh api repos/o/r/issues?state=open`,
		`gh api repos/o/r/pulls --jq '.[] | select(.a)'`,
		`gh pr "mer{ge,}" 12`,
		`gh pr 'mer?e' 12`,
		`gh issue list --label 'a*'`,
		`gh pr view 12`,
		`gh browse *.go`,
		`git log --format="%{x}"`,
		`git show HEAD@{1}`,
		`mkdir d/{a,b}`,
		`cp f{,.bak}`,
		`mkdir d{1..3}`,
		`ls file[0-9].txt`,
		`rm -f *.tmp`,
		`ls ??`,
		`rm -f ??`,
		`env ls *`,
		`sudo rm -rf build/*`,
		`git ls-files *`,
		`rota knowledge query foo*`,
		`rota worker done {a,b}`,
		`go test ./internal/{hook,shlex}/...`,
		`ls *.go`,
		`echo $? $* $@`,
	} {
		t.Run("allow "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Fatalf("Guard(%q) = %q, want it allowed", line, got)
			}
		})
	}
}
