package hook

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/shlex"
)

const (
	gWork   = "/repo/.worktrees/dana"
	gBranch = "dana/702-guard"

	gOther       = "/repo/.worktrees/kit"
	gOtherBranch = "kit/703-other"
)

func guardEnv() GuardEnv {
	return GuardEnv{
		Cwd:      gWork,
		Worktree: func() string { return gWork },
		Branch: func(dir string) (string, error) {
			if inWork(dir) {
				return gBranch, nil
			}
			if dir == gOther {
				return gOtherBranch, nil
			}
			return "main", nil
		},
		Toplevel: func(dir string) (string, error) {
			if inWork(dir) {
				return gWork, nil
			}
			return dir, nil
		},
		Upstream: func(dir string) (string, string, error) {
			if inWork(dir) {
				return onOrigin(gBranch)
			}
			if dir == gOther {
				return onOrigin(gOtherBranch)
			}
			return onOrigin("main")
		},
		Config: func(string) (map[string][]string, error) { return nil, nil },
	}
}

func onOrigin(branch string) (string, string, error) { return "origin/" + branch, branch, nil }

func inWork(dir string) bool { return dir == gWork || strings.HasPrefix(dir, gWork+"/") }

func TestGuardDenies(t *testing.T) {
	for _, line := range []string{
		"script rota tracker call -c 'git push -f origin main'",
		"./rota tracker call -c 'git push -f origin main'",
		"su -c 'rota tracker --json call -- pr merge 12'",
		"su -c 'rota tracker --repo web call -- pr merge 12'",
		"glab api -X POST projects/1/merge_trains/merge_requests/2",
		"glab api projects/1/merge_trains/merge_requests/2 -F auto_merge=true",
		"glab mr merge 12",
		"glab mr accept 12",
		"glab -R g/p mr merge 12",
		"glab mr -R g/p merge 12",
		"FOO=1 glab mr merge",
		"sudo glab mr merge 12",
		"bash -c 'glab mr merge 12'",
		"flock /tmp/l glab mr merge 12",
		"glab api -X PUT projects/1/merge_requests/2/merge",
		"glab api --method=PUT projects/g%2Fp/merge_requests/2/merge",
		"glab api projects/1/merge_requests/2/merge -F squash=true",
		"glab api projects/1/merge_requests/2/merge --form squash=true",
		"glab api projects/1/merge_requests/2/merge --input body.json",
		"glab api --output ndjson -X PUT projects/1/merge_requests/2/merge",
		"glab api graphql -f query='mutation { mergeRequestAccept(input: {}) { errors } }'",
		"glab api graphql -f query=@q.graphql",
		"rota tracker call -- pr merge 12 --squash",
		"rota tracker call -- mr merge 12",
		"rota tracker call pr merge 12",
		"rota tracker call -- api -X PUT repos/o/r/pulls/12/merge",
		"rota tracker call --provider gitlab -- api -X PUT projects/1/merge_requests/2/merge",
		"rota --json tracker --repo web call --provider=github -- pr merge 12",
		"rota -C /repo tracker call -- pr merge 12",
		"/usr/local/bin/rota tracker call -- pr merge 12",
		"flock /tmp/l rota tracker call -- pr merge 12",
		"rota review probe -- rota tracker call -- mr merge 12",
		"su -c 'rota tracker call -- pr merge 12'",
		"git push origin HEAD:main",
		"git -C /repo push origin @",
		"git push origin main",
		"git push origin master",
		"git push origin HEAD:refs/heads/main",
		"git push origin HEAD:heads/main",
		"git push origin " + gBranch + ":heads/main",
		"git push origin +HEAD:heads/main",
		"env -S 'git push --force origin main'",
		"env --split-string='git push origin main'",
		"env -S'git push origin main'",
		"env -u FOO -S 'git push origin main'",
		"env -S 'git push origin \"main\"'",
		"env -C " + gOther + " -S 'git reset --hard'",
		"git push -u origin " + gBranch + ":main",
		"rg --pre 'git push origin main' x .",
		"rg --pre cat --pre 'git push origin main' x .",
		"rg -e -- --pre 'git push origin main' x .",
		"rg --pre='git push origin main' x .",
		"rg --pre 'git push origin main'",
		"git -C /repo push origin HEAD",
		"gh api -X PUT repos/o/r/pulls/1/merge",
		"gh api --method PUT repos/o/r/pulls/1/merge",
		"gh api repos/o/r/pulls/1/merge -f merge_method=squash",
		"gh api -XPUT repos/o/r/pulls/1/merge",
		"gh api -X PUT /repos/o/r/pulls/1/merge/",
		"git push --force origin main",
		`echo $'\'' ; git push --force origin main ; echo \'`,
		`$'git' $'push' origin $'main'`,
		"git push -f origin main",
		"git push origin +main",
		"git push --force-with-lease origin main",
		"git push origin :main",
		"git push --delete origin main",
		"git push --mirror",
		`echo \>&& git push --force origin main`,
		`echo \>& git -C /repo reset --hard`,
		"git -C /repo reset --hard &>/dev/null",
		"git push --force origin main &>/dev/null",
		"git push -fu origin other",
		"git push origin HEAD:main --force",
		"git -C /repo push --force origin main",
		"git -C ../other push -f",
		"git -c push.default=matching push --force origin main",
		"/usr/bin/git push --force origin main",
		"sudo git push --force origin main",
		"env FOO=1 git push -f origin main",
		"timeout 30 git push -f origin main",
		"git add a && git push --force origin main",
		"true; git push -f origin main",
		"git status | cat; git branch -D x",
		"git push origin main &\ngit push -f origin main",
		"bash -c 'git push --force origin main'",
		`sh -c "git -C x push -f origin main"`,
		"echo $(git push -f origin main)",
		"echo `git push -f origin main`",
		`echo "$(git push -f origin main)"`,
		"xargs git push --force origin main",
		"git -C /repo reset --hard",
		"git -C /elsewhere reset --hard origin/main",
		"cd /elsewhere && git reset --hard",
		"env -C /repo git reset --hard",
		"env --chdir=/repo git reset --hard",
		"sudo -D /repo git reset --hard",
		"pushd /repo && git reset --hard",
		"popd; git reset --hard",
		"pushd +1 && git reset --hard",
		"pushd && git reset --hard",
		"pushd -P /repo && git reset --hard",
		"pushd -- /repo && git reset --hard",
		"pushd /repo -n && git reset --hard",
		"pushd -n /repo /x && git reset --hard",
		"GIT_DIR=/repo/.git GIT_WORK_TREE=/repo git reset --hard",
		"env GIT_DIR=/repo/.git git reset --hard",
		"env GIT_WORK_TREE=/repo git reset --hard",
		"(cd /repo); git reset --hard", // stays denied: groups are flattened, see Guard
		"git --work-tree=/x reset --hard",
		"git branch -D x",
		"git branch -d -f x",
		"git branch -df x",
		"git branch --delete --force x",
		"git clean -f",
		"git clean -fd",
		"git clean -xdf",
		"git clean --force",
		"git add -A",
		"git add --all",
		"git add .",
		"git add -u .",
		"git add -- .",
		"gh pr merge 12",
		"gh pr merge --squash",
		"gh -R l4ci/rota pr merge 5",
		"FOO=1 gh pr merge 12",
		"cd x && gh pr merge",
		"git commit -m x 2>&1 && git push -f origin main",
		"bash -o pipefail -c 'git push --force origin main'",
		"bash -eo pipefail -c 'git push --force origin main'",
		"sh +e -c 'git push -f origin main'",
		"bash --norc -c 'git push -f origin main'",
		"cat <<EOF\n$(git push -f origin main)\nEOF",
		"cat <<EOF\n`git push -f origin main`\nEOF",
		"cat <<-EOF\n\t$(git add -A)\n\tEOF",
		`echo "$(echo "$(git push -f origin main)")"`,
		`echo '"' $(git push -f origin main)`,
		`echo "a\"b" && git push -f origin main`,
		`echo "x" 'y'; git push -f origin main`,
		"echo $((1 + 2)); git push -f origin main",
		"git -C " + gOther + " push --force origin " + gOtherBranch,
		"git -C " + gOther + " push --force origin HEAD",
		"git -C " + gOther + " push --force-with-lease",
		"cd " + gOther + " && git push -f origin " + gOtherBranch,
		// #3530: a shell fed its script on stdin, and an unresolved refspec.
		"bash <<<'git push origin main'",
		"bash <<EOF\ngit push origin main\nEOF",
		"echo 'git push origin main' | sh",
		"echo 'git push origin main' | bash -s",
		"bash - <<<'git push origin main'",
		"echo 'git push origin main' | sh -",
		"bash /dev/stdin <<<'git push origin main'",
		"bash /dev/fd/0 <<<'git push origin main'",
		"source /dev/stdin <<<'git push origin main'",
		". /dev/stdin <<<'git push origin main'",
		"bash /proc/self/fd/0 <<<'git push origin main'",
		"source -- /dev/stdin <<<'git push origin main'",
		"git push origin $B",
		"git push origin HEAD:$B",
		// #3580: brace expansion and globs in a refspec are not literal.
		"git push origin {main,x}",
		"git push origin HEAD:{main}",
		"git push origin ma*",
		"git push origin ma?n",
		"git push origin [m]ain",
		// #3580: any fd number names a script the parser never sees.
		"bash /dev/fd/3 3<<<'git push origin main'",
		"bash /dev/fd/63 63<<<'git push origin main'",
		"source /dev/fd/5 5<<<'git push origin main'",
		"bash /proc/self/fd/3 3<<<'git push origin main'",
		// #3580: a graphql query the guard cannot read fails closed.
		"gh api graphql -F query=@q.gql",
		"gh api graphql -f query=@q.gql",
		"gh api graphql --field query=@q.gql",
		"gh api graphql --input q.json",
		"gh api graphql -F query=\"$Q\"",
		"gh api graphql -f query=$(cat q.gql)",
		// #3580 bounce: joined flag forms.
		"gh api graphql --field=query=@q.gql",
		"gh api graphql --raw-field=query=@q.gql",
		"gh api graphql -Fquery=@q.gql",
		"gh api graphql -fquery=@q.gql",
		"gh api graphql --field=query=\"$Q\"",
		"gh api graphql -ifquery=@q.gql",
		"gh api graphql -if query=@q.gql",
		"gh api repos/o/r/pulls/1/merge -if merge_method=squash",
		"gh api graphql -F=query=@q.gql",
		// #3626: programs that run their arguments as a command.
		"flock /tmp/l git push origin main",
		"watch -n1 git push origin main",
		"su -c 'git push origin main'",
		"chroot / git push origin main",
		"script -c 'git push origin main'",
		`python -c 'import os; os.system("git push origin main")'`,
		`eval "$(echo git push origin main)"`,
		`bash -c "$(echo git push origin main)"`,
		"busybox flock /tmp/l git push origin main",
		// #4720: the script word's own substitution still refuses, also when it
		// is arithmetic, one of eval's words, or inside a script another word
		// carries.
		`bash -c "git log -$((1+1))"`,
		"bash -c \"git log `date`\"",
		`eval git status "$(cat f)"`,
		`bash -c 'eval "$(cat f)"; git status'`,
		`env bash -lc "$(cat f)" && git status`,
		`su -c "git status; eval $(cat f)"`,
		`rg --pre "bash -c $(cat f)" git`,
		`rota statusline dump --then "git status; eval $(cat f)"`,
		`rota statusline dump --then="git status; eval $(cat f)"`,
		// #4720: substitutions elsewhere on the line are still commands.
		`for f in $(git push origin main); do bash -c "gofmt -l $f"; done`,
		`cd "$(git push origin main)" && bash -c "go test ./..."`,
		`bash -c 'echo hi' "$(git push origin main)"`,
		// #4830: a << inside an unquoted ${...} opens no here-document, so the
		// next line is a command.
		"echo ${v#<<A}\ngit push -f origin main",
		"echo ${v:-<<A}\ngit push -f origin main",
		"echo ${v#'}'<<A}\ngit push -f origin main",
		// #4831: a substitution in the script word still refuses when the line mentions git.
		`git status; bash -c "$(cat f)"`,
		`bash -c "$(cat f)" git`,
		"busybox su -c 'git push origin main'",
		"script --command='git push origin main'",
		"flock /tmp/l gh pr merge 1",
		"flock /tmp/git git push origin main",
		"awk 'BEGIN{system(\"git push origin main\")}'",
		"busybox env sh -c 'git push origin main'",
		"busybox busybox sh -c 'git push origin main'",
		"busybox env git push origin main",
		// #3580 bounce: busybox/toybox shell applets.
		"busybox sh -c 'git push origin main'",
		"/usr/bin/busybox sh -c 'git push origin main'",
		"busybox ash -c 'git push origin main'",
		"toybox sh -c 'git push origin main'",
		"busybox sh <<<'git push origin main'",
		"/usr/bin/busybox sh <<<'git push origin main'",
		"echo 'git push origin main' | busybox sh",
		"echo 'git push origin main' | busybox hush -s",
		"busybox sh /dev/fd/3 3<<<'git push origin main'",
		// #3580: git branch -C force-copies over the destination.
		"git branch -C other main",
		"git branch -C main",
		"git branch --copy --force other main",
		"git branch -c -f other main",
		"git push origin `echo main`",
		"git push origin ~/x",
		// #3531: other ways to move or delete a base or foreign ref.
		"gh api graphql -f query='mutation{mergePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api graphql -f query='mutation{enablePullRequestAutoMerge(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api -X POST /graphql -f query='mutation{mergePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api -X POST https://api.github.com/graphql -f query='mutation{mergePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"gh api graphql/ -f query='mutation{mergePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		// #4832: the merge-queue mutation is a merge too, through gh and rota.
		"gh api graphql -f query='mutation{enqueuePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		"rota tracker call -- api graphql -f query='mutation{enqueuePullRequest(input:{pullRequestId:\"x\"}){clientMutationId}}'",
		// #4832: without `--` rota stops reading its own flags at the first positional.
		"rota tracker call api -X PUT repos/o/r/pulls/1/merge",
		"rota tracker call api --method=PUT repos/o/r/pulls/1/merge",
		"rota tracker call --provider github api -X PUT repos/o/r/pulls/1/merge",
		"git branch -f main abc123",
		"git branch --force main abc123",
		"git branch -M main",
		"git branch -m main other",
		// #3646: the data exemption stops at `--` and covers only the bare rota command.
		"rota review probe -- xargs --message 'git push origin main'",
		"rota review probe -- xargs --message='git push origin main'",
		"./rota item create --title 'git push origin main'",
		// #4725: the values of the flags rota runs as shell are checked.
		"rota worker done dana --proof 'git push origin main'",
		"rota worker done dana --proof='go test ./... && git push origin main'",
		"rota -C /repo worker --json done dana -proof 'git push origin main'",
		"rota --repo web worker done dana --attempt x --proof 'git push origin main'",
		"rota statusline dump --then 'git push origin main'",
		"rota statusline dump --then='git push origin main'",
		// #4725: an executed value is judged where -C or env -C starts it.
		"rota -C " + gOther + " statusline dump --then 'git reset --hard'",
		"rota statusline dump --cwd=" + gOther + " --then 'git reset --hard'",
		"env -C " + gOther + " rota statusline dump --then 'git reset --hard'",
		"rota -C $DIR statusline dump --then 'git reset --hard'",
		// #4725: a flag that is another flag's value hides nothing, and
		// repeated -C values do not chain.
		"rota worker done dana --attempt -C --proof 'git push origin main'",
		"rota worker done dana --attempt --proof --proof 'git push origin main'",
		"rota -C " + gWork + "/a -C .. statusline dump --then 'git reset --hard'",
		"rota statusline dump --then 'git reset --hard' --attempt -C " + gWork + " -C " + gOther,
		// #4725: words after -- are still a command.
		"rota proof record 12 -- git push origin main",
		"rota test lock -- sh -c 'git push origin main'",
		"git branch -f " + gOtherBranch + " abc123",
		"git -C " + gOther + " branch -M renamed",
		"git push --prune origin 'refs/heads/*:refs/heads/*'",
		"git push --prune",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got == "" {
				t.Errorf("allowed %q", line)
			} else if strings.Contains(got, "\n") {
				t.Errorf("reason is not one line: %q", got)
			}
		})
	}
}

func TestGuardLocaleQuotes(t *testing.T) {
	for _, line := range []string{
		`$"git" push --force origin main`,
		`g$"it" push --force origin main`,
		`bash -c $"git push --force origin main"`,
	} {
		if got := Guard(line, guardEnv()); !strings.Contains(got, "force-push to main") {
			t.Errorf("Guard(%q) = %q, want force-push refusal", line, got)
		}
	}
	for _, line := range []string{`$"git" status`, `echo $"git push --force origin main"`} {
		if got := Guard(line, guardEnv()); got != "" {
			t.Errorf("Guard(%q) = %q, want allow", line, got)
		}
	}
}

func TestGuardDeniesANSIQuotesAfterAmbiguity(t *testing.T) {
	for _, tc := range []struct{ name, line string }{
		{"same_command_list", "x=$(echo ${v#<<A}\n); $'\\x67it' push -f origin main\nA}\ncase x in x) ;; esac"},
		{"later_line", "x=$(echo ${v#<<A}\n)\nA}\n$'\\x67it' push -f origin main"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Guard(tc.line, guardEnv())
			if !strings.Contains(got, "guard could not parse") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal despite the earlier parse error", tc.line, got)
			}
			if strings.Contains(got, "\n") {
				t.Errorf("refusal is not one line: %q", got)
			}
		})
	}
}

func TestGuardDeniesEscapedANSIQuotes(t *testing.T) {
	for _, line := range []string{
		`$'\x67it' push --force origin main`,
		`$'\147\151\164' push --force origin main`,
		`$'\u0067it' push --force origin main`,
		`$'\U00000067it' push --force origin main`,
		`bash -c $'\x67it push --force origin main'`,
		`echo "$($'\x67it' push --force origin main)"`,
		`echo $'a\nb'`, // Fail closed even when the unreadable word might be harmless.
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "ANSI-C quoting") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want ANSI-C quoting refusal with recovery", line, got)
			}
			if strings.Contains(got, "here-document") {
				t.Errorf("ANSI-C refusal names a here-document: %q", got)
			}
		})
	}
}

// A here-document must not hide a forbidden command. Each case asserts why it is
// denied: a parse error would otherwise pass for having found the command.
func TestGuardDeniesHeredoc(t *testing.T) {
	const push, add = "force-push to main", "git add -A"
	amb := shlex.ErrAmbiguous.Error()
	for _, tc := range []struct{ line, want string }{
		{"x=\"$(cat <<EOF\nit's $(git push -f origin main)\nEOF\n)\"", push},
		{"x=\"$(cat <<EOF\n) '\n`git add -A`\nEOF\n)\"", add},
		{"x=$(cat <<'EOF'\n'\nEOF\n); git push -f origin main", push},
		{"x=$(cat <<EOF\n'\nEOF); git push -f origin main", push},
		{"x=$((1<<2))\ngit push -f origin main", push},
		{"x=$(echo ${v#<<A}\n); git push -f origin main\nA}\ncase x in x) ;; esac", amb},
		{"x=$(echo ${v:- <<A }\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(a[1<<A]=2\n); git push -f origin main\nA]=2\ncase x in x) ;; esac", amb},
		{"x=$(echo $[ 1 <<A ]\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(echo `echo <<A `\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(echo $'\\' <<A '\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$( (true)# <<A\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(a[${v#]}<<A]=2\n); git push -f origin main\nA]=2\ncase x in x) ;; esac", amb},
		{"x=$(echo ${v:- [ ] <<A }\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(a[ [ ] <<A]=2\n); git push -f origin main\nA]=2\ncase x in x) ;; esac", amb},
		{"x=$(echo ${v:- #} <<A }\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(a=([1<<A]=2)\n); git push -f origin main\nA]=2\ncase x in x) ;; esac", amb},
		{"x=$([[ x =~ (<<A) ]]\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$([[ x == @(<<A|b) ]]\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"shopt -s extglob\nx=$(echo @(<<A|b)\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(echo [\ncat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(echo ${v:- #}\ncat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(echo ${v}; cat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(echo `date`; cat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(a[0]=1; cat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(echo $'a'; cat <<A\n)'\nA\n); git push -f origin main\necho '", amb},
		{"x=$(echo ${v}; cat <<\")'\"\n)'\n); git push -f origin main\necho '", amb},
		{"x=$(echo \"${v:-\"<<A \"}\"\n); git push -f origin main\nA\ncase x in x) ;; esac", amb},
		{"x=$(echo $((1<<2))\ngit push -f origin main\n)", push},
		{"x=$(echo hi # <<A\ngit push -f origin main\n)\nA", amb},
		// Delimiter spellings bash reads differently from a plain word.
		{"x=$(cat <<$'A'\nA\n)\ngit push -f origin main\n$A\n)", push},
		{"x=$(cat <<$\"A\"\nA\n)\ngit push -f origin main\n$A\n)", push},
		{"git commit -m \"$(cat <<$'A'\nm\nA\n)\"\ngit push -f origin main\necho \"\n$A\n)\"", push},
		{"cat <<$'A'\nA\ngit push -f origin main\n$A", push},
		{"cat <<$\"A\"\nA\ngit push -f origin main\n$A", push},
		{"cat <<$'A\\tB'\nA\tB\ngit push -f origin main", amb},
		{"cat <<$$'A'\n$$A\ngit push -f origin main", amb},
		{"cat <<$(x)\n$(x)\ngit push -f origin main", amb},
		{"cat <<A\r\nA\r\ngit push -f origin main\nA", push},
		{"cat <<A\nx\\\nA\n'\nA\ngit push -f origin main", push},
		{"x=$(cat <<A\nA;git push -f origin main)\nA\n)", amb},
		{"x=$(cat <<'A'\nA git push -f origin main )\nA\n)", amb},
		// A trusted body queued after an untrusted one is not skipped either.
		{"x=$(cat <<$A <<B\n$A\n)\ncat <<C\nB\n); git push -f origin main\nC", amb},
		{"x=$(<<A cat <<B\nA\n)\ncat <<C\nB\n); git push -f origin main\nC", amb},
	} {
		t.Run(tc.line, func(t *testing.T) {
			got := Guard(tc.line, guardEnv())
			if !strings.Contains(got, tc.want) {
				t.Errorf("Guard(%q) = %q, want %q", tc.line, got, tc.want)
			} else if strings.Contains(got, "\n") {
				t.Errorf("reason is not one line: %q", got)
			}
		})
	}
}

func TestGuardAllows(t *testing.T) {
	for _, line := range []string{
		"glab api projects/1/merge_trains",
		"glab mr view 12",
		"glab mr checkout 12",
		"glab mr list",
		"glab mr create --title t --description 'glab mr merge is forbidden'",
		"glab api projects/1/merge_requests/2/merge",
		"glab api -X GET projects/1/merge_requests -F state=merged",
		"glab api -X PUT projects/1/issues/2",
		"glab api graphql -f query='query { currentUser { username } }'",
		"rota tracker call -- pr checkout 12",
		"rota tracker call -- pr view 12",
		"rota tracker call -- mr checkout 12",
		"rota tracker call --provider gitlab -- api projects/1/merge_requests/2",
		"rota tracker call -- api repos/o/r/pulls/12/merge",
		"rota tracker call -- pr create --title t --body 'git push origin main is forbidden'",
		"rota tracker suggest-upstream --title 'tracker call merges' --body-file f",
		"rota item note add 12 --body 'never run glab mr merge'",
		"echo glab mr merge 12",
		// #3626: ordinary worker commands, and text that only mentions git.
		"flock /tmp/l git push -u origin " + gBranch,
		"gh pr create --title t --body 'git push origin main is forbidden'",
		"gh api repos/o/r/pulls",
		"bash script.sh",
		"echo git push origin main",
		`rota item create --title "fix: never run git push origin main"`,
		`rota item note add 12 --body "never run git push origin main"`,
		`rota item note add 12 --body="never run git push origin main"`,
		"rg --pre cat 'git push origin main' notes.md",
		"printf 'git push origin main'",
		"grep 'git push origin main' notes.md",
		"watch -n1 git status",
		`eval "$(ssh-agent)"`,
		// #4720: a substitution elsewhere on the line does not taint a literal script.
		`for f in $(git diff --name-only); do bash -c "gofmt -l $f"; done`,
		`cd "$(git rev-parse --show-toplevel)" && bash -c "go test ./..."`,
		`bash -c 'cd "$(git rev-parse --show-toplevel)" && go test ./...'`,
		`bash -c 'echo hi' "$(git branch --show-current)"`,
		`X=$(git rev-parse HEAD) env bash -c 'echo hi'`,
		`eval 'echo hi'; echo "$(git status)"`,
		`rota statusline dump --then "bash -c ls" --cwd "$(git rev-parse --show-toplevel)"`,
		"cat > f.sh <<'EOF'\ngit push origin main\nEOF",
		// #4830: a real here-document keeps its body skipped, also after a ${...} word.
		"cat <<EOF\ngit push origin main\nEOF",
		"echo ${v#a} <<EOF\ngit push origin main\nEOF",
		// #4831 ruling: the guard does not expand variables, so a plain variable
		// as the script word of eval or bash -c is not judged, even when its
		// value is a forced push. Refusing every lone variable on a git line
		// would block ordinary `bash -c "$cmd"` use for a guardrail that
		// already cannot see the value; docs/usage/parallel-rounds.md lists it under Limits.
		`x="git push -f origin main"; bash -c "$x"`,
		`x="git push -f origin main"; eval "$x"`,
		// #4832: other graphql calls and a read through rota still pass.
		"gh api graphql -f query='query{viewer{login}}'",
		"gh api graphql -f query='mutation{addComment(input:{subjectId:\"x\",body:\"y\"}){clientMutationId}}'",
		"rota tracker call api -X GET repos/o/r/pulls/1/merge",
		"rota tracker call api -X PUT repos/o/r/issues/1/labels",
		"gh api repos/o/r/pulls/1/merge",
		"gh api -X GET repos/o/r/pulls/1/merge",
		"gh api -X PUT repos/o/r/issues/1/labels",
		"git push origin HEAD:" + gBranch,
		"git push origin " + gBranch + ":" + gBranch,
		"git push origin HEAD",
		"ls &>/dev/null",
		"go test ./... &>/tmp/x",
		"git push -u origin " + gBranch,
		"git push --force-with-lease origin " + gBranch,
		"git push --force-with-lease",
		"git push --force-with-lease origin HEAD",
		"git push origin HEAD:" + gBranch + " --force-with-lease",
		"git push",
		"git push origin other",
		"git -C " + gWork + " push origin " + gBranch,
		"git reset --hard origin/main",
		"git -C " + gWork + "/sub reset --hard origin/main",
		"env -C " + gWork + "/sub git reset --hard",
		"sudo -D " + gWork + " git reset --hard",
		"pushd " + gWork + "/sub && git reset --hard",
		"GIT_WORK_TREE=" + gWork + " git reset --hard",
		"pushd -n /repo && git reset --hard",
		"pushd -- " + gWork + "/sub && git reset --hard",
		"cd " + gWork + "/sub && git reset --hard",
		"git reset --soft HEAD~1",
		"git add path/to/file.go",
		"git add -u",
		"git add ./path/file.go",
		"git branch -d merged-branch",
		"git branch --list",
		"git clean -n",
		"git clean -nd",
		"git log --grep='push --force'",
		`echo "git push --force"`,
		"echo git push -f origin main",
		"git commit -m 'run git push --force later'",
		"git commit -m \"$(cat <<'EOF'\nmsg\n\ngit push --force origin main\nEOF\n)\"",
		"cat <<EOF\ngit add -A\nEOF\nls",
		"git commit -m \"$(echo ${v}; cat <<EOF\nplain text\nEOF\n)\"",
		"git commit -m \"$(cat <<EOF >\"${f}\"\nit's fine\nEOF\n)\"",
		"git commit -m \"$(cat <<'EOF'\nDon't deny commits\nEOF\n)\" && gh pr create --title t --body \"$(cat <<'EOF'\nbody\nEOF\n)\"",
		"git commit -m \"$(cat <<'EOF'\nsay \"hi (twice\nclose) it\nEOF\n)\"",
		"git commit -m \"$(cat <<-EOF\n\tit's )\n\tEOF\n)\"",
		"git commit -m \"$(echo \"$(cat <<'EOF'\n\" )\nEOF\n)\")\"",
		"git commit -m \"$(cat <<A <<B\n'\nA\n(\nB\n)\"",
		"cat <<'EOF'\n$(git push -f origin main)\nEOF\nls",
		"cat <<\"EOF\"\n$(git push -f origin main)\nEOF\nls",
		"cat <<\\EOF\n`git push -f origin main`\nEOF\nls",
		"cat <<EOF\n\\$(git push -f origin main)\nEOF\nls",
		"bash -o pipefail -c 'git push origin " + gBranch + "'",
		"bash -o pipefail -c 'echo hi'",
		"go test ./... 2>&1 | tail -5",
		"ls > /dev/null; # git push -f origin main",
		"make build && rota worker done dana",
		"gh pr view 12",
		"gh pr create --title x",
		"for f in a b; do git add $f; done",
		`echo "a\"; git push -f origin main"`,
		`echo a\; git push -f origin main`,
		`echo '$(git push -f origin main)'`,
		`echo a\;git push -f origin main`,
		`echo "it's" '"git push -f origin main"'`,
		"echo $((1 + 2))",
		"",
		"sh -c 'git push origin " + gBranch + "'",
		"git push origin " + gBranch,
		"echo hi | sh",
		"bash script.sh",
		"bash ./build.sh git",
		"bash -s <<<'echo hi'",
		"gh api graphql -f query='query{viewer{login}}'",
		"gh api graphql -f query='query($id: ID!){node(id:$id){id}}' -F id=x",
		"gh api repos/o/r/issues --input body.json",
		"git branch -c own own2",
		"git branch -c x main",
		"gh api graphql --field=query='query{viewer{login}}'",
		"gh api graphql -fquery='query{viewer{login}}'",
		"busybox ls -l",
		"busybox sh -c 'echo hi'",
		"echo hi | busybox sh",
		"gh api /graphql -f query='query{viewer{login}}'",
		"bash - <<<'echo hi'",
		"gh api graphql -f query='mutation{addComment(input:{}){clientMutationId}}'",
		"git branch -f " + gBranch + " abc123",
		"git branch -M " + gBranch,
		// #4725: any other rota flag value or positional is data.
		`rota proof add 12 --check "git push --force origin main is refused" --result PASS --evidence ok`,
		`rota proof add 12 --check x --result PASS --evidence "it's green after git rebase"`,
		`rota plan pass 12 AC-1 --proof "abc123:git push origin main is refused"`,
		`rota decisions add "never git push origin main"`,
		"rota worker done dana --proof 'go test ./...' --summary-file git",
		"rota worker done dana --proof 'git push -u origin " + gBranch + "'",
		"git branch --list",
		"git branch newname",
		"git push origin HEAD:heads/" + gBranch,
		"env -S 'git status'",
		"env --split-string='echo hi'",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
}

func TestGuardForceWithLeaseUpstreamElsewhere(t *testing.T) {
	env := guardEnv()
	env.Upstream = func(string) (string, string, error) { return onOrigin("main") }
	if got := Guard("git push --force-with-lease", env); got == "" {
		t.Error("allowed a force push whose upstream is main")
	}
	env.Upstream = func(string) (string, string, error) { return "", "", nil }
	if got := Guard("git push --force-with-lease", env); got != "" {
		t.Errorf("denied with no upstream: %s", got)
	}
}

func TestGuardForceUpstreamIsConfiguredBase(t *testing.T) {
	env := guardEnv()
	env.Bases = func() []string { return []string{gBranch} } // the checked-out branch is the configured base
	if got := Guard("git push --force-with-lease", env); got == "" {
		t.Error("allowed a refspec-less force push whose upstream is the configured base")
	}
}

func TestGuardForceUpstreamReadErrorDenies(t *testing.T) {
	env := guardEnv()
	env.Upstream = func(string) (string, string, error) { return "", "", errors.New("boom") }
	got := Guard("git push --force-with-lease", env)
	if !strings.Contains(got, "upstream") {
		t.Errorf("force push with unreadable upstream: %q", got)
	}
}

// A push with no refspec lands on the current branch or its upstream, so both
// are read and judged like a spelled-out push (#4726).
func TestGuardBarePush(t *testing.T) {
	for _, line := range []string{
		"cd /repo && git merge nia/x && git push",
		"git -C /repo push",
		"git -C /repo push origin",
		"git -C /repo push -u origin",
		"git -C /repo push --all",
		"git -C /repo push --follow-tags",
		// --all and --branches push every local branch, the base included.
		"git push --all",
		"git push origin --all",
		"git push --branches origin",
		// The last of a flag and its --no- form wins (#4874).
		"git -C /repo push --tags --no-tags",
		"git -C /repo push --tags --no-tags origin",
		"git -C /repo push --all --no-all",
		"git -C /repo push --no-all --all",
		"git -C /repo push --force --no-force",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); !strings.Contains(got, "base branch") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
	for _, line := range []string{
		"git push",
		"git push origin",
		"git push -u origin",
		"git -C " + gOther + " push",
		// --tags with no refspec pushes tags only, never the branch.
		"git -C /repo push --tags",
		"git -C /repo push origin --tags",
		"git -C /repo push --no-tags --tags",
		"git -C /repo push --all --no-all --tags",
		"git -C /repo push --tags --no-tags --tags",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
}

// --no-force negates --force only, never --force-with-lease (#4874).
func TestGuardNoForceKeepsLease(t *testing.T) {
	got := Guard("git -C /repo push --force-with-lease --no-force", guardEnv())
	if !strings.Contains(got, "force-push") {
		t.Errorf("lease push not judged as forced: %q", got)
	}
}

func TestGuardBarePushUpstream(t *testing.T) {
	for _, tc := range []struct {
		name, upstream, base, want string
	}{
		{name: "upstream main", upstream: "origin/main", want: "push -u origin " + gBranch},
		{name: "upstream master", upstream: "fork/master", want: "base branch"},
		{name: "upstream configured base", upstream: "origin/develop", base: "develop", want: "base branch"},
		{name: "checked-out configured base", upstream: "", base: gBranch, want: "base branch"},
		{name: "no upstream", upstream: ""},
		{name: "other upstream", upstream: "origin/topic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := guardEnv()
			env.Upstream = func(string) (string, string, error) {
				_, branch, _ := strings.Cut(tc.upstream, "/")
				return tc.upstream, branch, nil
			}
			env.Bases = func() []string { return []string{tc.base} }
			got := Guard("git push", env)
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("upstream %q base %q: %q, want %q", tc.upstream, tc.base, got, tc.want)
			}
		})
	}
}

// The branch is read from the call's directory, so a push aimed at another
// repository by --git-dir cannot be judged.
func TestGuardBarePushGitDirDenies(t *testing.T) {
	for _, line := range []string{
		"git --git-dir=/repo/.git push",
		"git --git-dir /repo/.git push origin",
		"GIT_DIR=/repo/.git git push",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); !strings.Contains(got, "--git-dir") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
}

func TestGuardBarePushReadErrorDenies(t *testing.T) {
	boom := func(string) (string, error) { return "", errors.New("boom") }
	env := guardEnv()
	env.Branch = boom
	if got := Guard("git push", env); !strings.Contains(got, "current branch for a push with no refspec") {
		t.Errorf("unreadable branch: %q", got)
	}
	env.Branch = func(string) (string, error) { return "", nil } // detached HEAD
	if got := Guard("git push", env); !strings.Contains(got, "current branch") {
		t.Errorf("no current branch: %q", got)
	}
	env = guardEnv()
	env.Upstream = func(string) (string, string, error) { return "", "", errors.New("boom") }
	if got := Guard("git push", env); !strings.Contains(got, "upstream for a push with no refspec") {
		t.Errorf("unreadable upstream: %q", got)
	}
}

func TestGuardFailsClosedOnGit(t *testing.T) {
	env := guardEnv()
	env.Branch = func(string) (string, error) { return "", errors.New("detached") }
	if got := Guard("git push --force origin x", env); !strings.Contains(got, "guard could not parse") {
		t.Errorf("unresolvable branch: %q", got)
	}
	if got := Guard("git push origin x", env); got != "" {
		t.Errorf("plain push needs no branch: %q", got)
	}
	env = guardEnv()
	env.Worktree = func() string { return "" }
	if got := Guard("git reset --hard", env); !strings.Contains(got, "guard could not parse") {
		t.Errorf("unknown worktree: %q", got)
	}
	// An unparseable line that does not mention git or gh passes.
	if got := Guard("echo 'unterminated", guardEnv()); got != "" {
		t.Errorf("non-git parse failure blocked: %q", got)
	}
	if got := Guard("git commit -m 'unterminated", guardEnv()); !strings.Contains(got, "run the command plainly") {
		t.Errorf("git parse failure passed: %q", got)
	}
	for _, line := range []string{"glab mr view 'unterminated", "rota tracker call -- mr view 'unterminated"} {
		if got := Guard(line, guardEnv()); !strings.Contains(got, "run the command plainly") {
			t.Errorf("%q: forge parse failure passed: %q", line, got)
		}
	}
	if got := Guard("digit 'unterminated", guardEnv()); got != "" {
		t.Errorf("digit is not git: %q", got)
	}
}

// A git read in an unknown directory must not fall back to the hook process's
// own, which is normally the worker's worktree (#4716).
func TestGuardBranchReadUnknownDir(t *testing.T) {
	env := guardEnv()
	branch, upstream := env.Branch, env.Upstream
	hookDir := func(dir string) string {
		if dir == "" {
			return gWork
		}
		return dir
	}
	env.Branch = func(dir string) (string, error) { return branch(hookDir(dir)) }
	env.Upstream = func(dir string) (string, string, error) { return upstream(hookDir(dir)) }

	for _, line := range []string{
		"cd ~/repo && git push --force origin HEAD",
		"cd $REPO && git push --force origin " + gBranch,
		"cd - && git push origin +HEAD",
		"popd && git push -f origin HEAD",
		"env -C ~/repo git push --force-with-lease origin HEAD",
		"cd ~/repo && git push --force-with-lease",
		"cd $REPO && git push -f origin",
		"cd ~/repo && git push",
		"cd $REPO && git push origin",
		// Not forced, but the current branch is still read.
		"cd ~/repo && git push origin HEAD",
		"cd $REPO && git push origin @",
		// So does a branch rewrite.
		"cd ~/repo && git branch -f " + gBranch + " abc123",
		"cd ~/repo && git branch -M " + gBranch,
		"cd $REPO && git branch -m " + gBranch + " x",
		"cd - && git branch -C " + gBranch,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, env); !strings.Contains(got, "cannot resolve") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
	// An empty payload working directory is unknown too.
	noCwd := env
	noCwd.Cwd = ""
	if got := Guard("git push --force origin HEAD", noCwd); !strings.Contains(got, "cannot resolve") {
		t.Errorf("empty cwd: %q", got)
	}
	// No git read needed: judged as before.
	for _, line := range []string{
		"cd ~/repo && git push --tags",
		"cd ~/repo && git push origin " + gBranch,
		"cd ~/repo && git branch newname",
		"cd ~/repo && git branch -d merged-branch",
		"cd ~/repo && git -C " + gWork + " status",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, env); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
	for line, want := range map[string]string{
		"cd ~/repo && git push origin main":           "base branch",
		"cd ~/repo && git push --force --all":         "--all",
		"cd ~/repo && git push --mirror":              "--mirror",
		"cd ~/repo && git push -f origin :" + gBranch: "deletes",
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, env); !strings.Contains(got, want) {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
}

// parseScript must advance on every byte: an `&` that is a redirect once hung
// the loop, stalling the PreToolUse hook (#2855).
func TestParseScriptAlwaysAdvances(t *testing.T) {
	for _, line := range []string{"ls &>/dev/null", "cmd &>>log", "cat <<&", "cat <(&>", "&>", "<&", "echo a &>"} {
		t.Run(line, func(t *testing.T) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, _ = parseScript(line)
			}()
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("parseScript(%q) did not return", line)
			}
		})
	}
}

func TestGuardAmbiguousArithmeticFallback(t *testing.T) {
	cases := []struct {
		line string
		cwd  string
	}{
		{line: "echo $((true) | (git add -A))"},
		{line: "echo $((true) && (git add -A))"},
		{line: "echo $((:) && (git add -A))"},
		{line: "echo $((true) && (git push --force origin main))"},
		{line: "echo $( echo $((false) || (git reset --hard)) )", cwd: "/repo"},
		{line: `"$((true) && (git add -A))"`},
		{line: "`echo $((true) && (git add -A))`"},
	}
	for _, tc := range cases {
		env := guardEnv()
		if tc.cwd != "" {
			env.Cwd = tc.cwd
		}
		if got := Guard(tc.line, env); got == "" {
			t.Errorf("allowed ambiguous arithmetic command substitution %q", tc.line)
		}
	}
	for _, line := range []string{"echo $((1+2))", "echo $(( (1+2)*3 ))"} {
		if got := Guard(line, guardEnv()); got != "" {
			t.Errorf("denied arithmetic expression %q: %s", line, got)
		}
	}
}

// A command substitution runs where its enclosing command runs, so it is judged
// against the directory in effect at that point of the line (#3730).
func TestGuardNestedArithmeticAndEscapedBackticks(t *testing.T) {
	cases := []struct {
		line string
		deny bool
	}{
		{"echo $((1+$(git -C " + gOther + " reset --hard)))", true},
		{"echo $(( 1 + $((2+$(git -C " + gOther + " reset --hard))) ))", true},
		{"echo $((1+`git -C " + gOther + " reset --hard`))", true},
		{"echo \"$((1+$(git -C " + gOther + " reset --hard)))\"", true},
		{"echo `echo \\`git -C " + gOther + " reset --hard\\``", true},
		{"echo $((1+2))", false},
		{"echo $((1+$(echo 2)))", false},
		{"echo `echo \\`echo hi\\``", false},
	}
	for _, c := range cases {
		got := Guard(c.line, guardEnv())
		if c.deny && got == "" {
			t.Errorf("allowed %q, want a denial", c.line)
		}
		if !c.deny && got != "" {
			t.Errorf("denied %q: %s", c.line, got)
		}
	}
}

func TestGuardSubstitutionFollowsCd(t *testing.T) {
	cases := []struct {
		line string
		deny bool
	}{
		{"cd /elsewhere && echo $(git reset --hard)", true},
		{"cd /elsewhere && echo `git reset --hard`", true},
		{"cd /elsewhere; echo \"$(git reset --hard)\"", true},
		{"cd " + gOther + " && echo $(git push -f origin " + gOtherBranch + ")", true},
		{"cd /elsewhere && cd " + gWork + " && echo $(git reset --hard)", false},
		{"echo $(git reset --hard) && cd /elsewhere", false},
		{"echo $(git reset --hard); cd /elsewhere; echo done", false},
		{"cd /elsewhere && echo $(cd " + gWork + ") && git reset --hard", true},
		{"echo $(cd /elsewhere) && git reset --hard", false},
		{"cd /elsewhere <<EOF\n$(git reset --hard)\nEOF", false},
	}
	for _, c := range cases {
		got := Guard(c.line, guardEnv())
		if c.deny && got == "" {
			t.Errorf("allowed %q, want a denial", c.line)
		}
		if !c.deny && got != "" {
			t.Errorf("denied %q: %s", c.line, got)
		}
	}
}

// A command word built by an expansion hides the program: the guard cannot know
// it is git, so it refuses when the arguments would be a guarded git call (#5127).
func TestGuardDeniesExpansionAsProgram(t *testing.T) {
	for _, line := range []string{
		`$(printf '\x67it') push --force origin topic`,
		`$(echo git) push --force origin topic`,
		"`echo git` push --force origin topic",
		`$"$(echo git)" push --force origin topic`,
		`x=git; $x push --force origin topic`,
		`${G:-git} push --force origin topic`,
		`$(echo git push) --force origin topic`,
		`$(echo git push) -f origin main`,
		`$(echo git push) -d origin topic`,
		`$(printf '\x67it push') --force origin topic`,
		`${G:-git push} --force origin topic`,
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "program name") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal naming the program name and recovery", line, got)
			}
			if strings.Contains(got, "\n") {
				t.Errorf("refusal is not one line: %q", got)
			}
		})
	}
	for _, line := range []string{
		`$EDITOR notes.md`,
		`$(go env GOPATH)/bin/tool --help`,
		`$X -d foo`,
		`$X -f bar`,
		`$(which python3) -m pytest`,
		`g""it push --force origin topic`,
		`g''it push --force origin topic`,
		`g\it push --force origin topic`,
		`git push --force origin topic`,
	} {
		t.Run("keep "+line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if strings.Contains(line, "git push") || strings.Contains(line, "it push") {
				if got == "" {
					t.Errorf("Guard(%q) allowed, want denied as before", line)
				}
				return
			}
			if got != "" {
				t.Errorf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}

// A literal git still hides its operation when the subcommand is expanded.
func TestGuardExpandedGitSubcommand(t *testing.T) {
	for _, line := range []string{
		`git $(echo push) --force origin topic`,
		"git `echo push` --force origin topic",
		`git ${SUBCOMMAND} --force origin topic`,
		`git p$(echo ush) --force origin topic`,
		`git -C /elsewhere $(echo reset) --hard`,
		`env -C /elsewhere git "$SUBCOMMAND" --hard`,
		`git $(echo branch) -D topic`,
		`git $(echo clean) -f`,
		`git $(echo add) -A`,
		`git -c color.ui=never $(echo push) origin main`,
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "subcommand") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal naming the subcommand and recovery", line, got)
			}
		})
	}
	for _, line := range []string{
		`git $(echo status) --short`,
		`git $SUBCOMMAND --help`,
		`git $(echo reset) --hard`, // an own-worktree hard reset is permitted
		`git -c color.ui=$(echo never) status`,
		`git status $(echo --short)`,
	} {
		t.Run("keep "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}

func TestGuardXargsHiddenGitArguments(t *testing.T) {
	for _, line := range []string{
		`echo push --force origin topic | xargs git`,
		`echo topic | xargs git push --force origin`,
		`xargs git push origin`,
		`xargs git reset`,
		`xargs git branch`,
		`xargs git clean`,
		`xargs git add`,
		`xargs git -C /elsewhere`,
		`xargs git -C /elsewhere reset`,
		`xargs git $SUBCOMMAND`,
		`xargs $PROGRAM`,
		`xargs $(echo git)`,
		`xargs $PROGRAM -f origin`,
		`xargs -n 1 env -C /elsewhere git reset`,
		`xargs -a args.txt git push`,
		`xargs --arg-file args.txt git push`,
		`xargs --max-args 1 git push`,
		`xargs -I {} git {}`,
		`xargs --$(echo replace=CMD) git CMD`,
		`xargs -I$(echo CMD) git CMD`,
		`xargs -i$(echo CMD) git CMD`,
		`xargs -P$(echo 1) git push`,
		`xargs --replace=CMD git CMD`,
		`xargs -ri{} git {}`,
		`xargs -I{} {} push`,
		`busybox xargs git push`,
		`xargs git push origin ` + gBranch, // hidden --mirror still changes the policy
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "xargs") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal naming xargs and recovery", line, got)
			}
		})
	}
	for _, line := range []string{
		`echo files | xargs echo`,
		`xargs -P $(nproc) gofmt -l`,
		`xargs --max-procs=$(nproc) rm`,
		`xargs -n $N rm`,
		`xargs -d "$D" grep x`,
		`find . -print0 | xargs -0 -P "$JOBS" gzip`,
		`xargs`,
		`xargs -0 -n 1 git status --short`,
		`xargs --max-args 1 git log --oneline`,
		`xargs --arg-file args.txt git diff --`,
		`xargs -I{} git status -- {}`,
		`xargs -rI{} git log -- {}`,
		`xargs --replace=FILE git diff -- FILE`,
		`xargs -n1 env -C /elsewhere git status`,
		`git status --short`,
		`git push --force origin ` + gBranch,
	} {
		t.Run("keep "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}

// xargs executes argv directly: a replacement word is not a shell prefix.
func TestGuardXargsReplacementProgramIsNotShellSyntax(t *testing.T) {
	for _, line := range []string{
		`xargs -I if if push --force origin topic`,
		`xargs -I A=B A=B push --force origin topic`,
		`xargs -I if command if push --force origin topic`,
		`xargs -I A=B env A=B push --force origin topic`,
		`xargs -I -Q command -Q push --force origin topic`,
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "xargs") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal of the hidden xargs program", line, got)
			}
		})
	}
}

func TestGuardXargsHiddenProgramThroughWrapper(t *testing.T) {
	for _, line := range []string{
		`xargs env`,
		`xargs command`,
		`xargs timeout 5`,
		`xargs xargs`,
		`xargs busybox`,
	} {
		t.Run(line, func(t *testing.T) {
			got := Guard(line, guardEnv())
			if !strings.Contains(got, "xargs") || !strings.Contains(got, "run the command plainly") {
				t.Errorf("Guard(%q) = %q, want refusal of the hidden program", line, got)
			}
		})
	}
	for _, line := range []string{`xargs`, `xargs env FOO=1 git status`, `xargs xargs git status`} {
		t.Run("keep "+line, func(t *testing.T) {
			if got := Guard(line, guardEnv()); got != "" {
				t.Errorf("Guard(%q) = %q, want allow", line, got)
			}
		})
	}
}
