package hook

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
)

// repoGit answers the guard's reads for a worker on gBranch whose upstream is
// branch on remote and whose `git config --list -z` holds cfg ("key=value").
func repoGit(remote, branch string, cfg ...string) GitFunc {
	return func(dir string, args ...string) (string, error) {
		switch args[0] {
		case "symbolic-ref":
			return "refs/heads/" + gBranch, nil
		case "for-each-ref":
			// Real git prints each requested atom, tab-separated by %09.
			out := remote + "/" + branch
			if strings.Contains(args[1], "remoteref") {
				out += "\trefs/heads/" + branch
			}
			return out, nil
		case "config":
			var b strings.Builder
			for _, kv := range cfg {
				// Real git prints a key with no value without the newline.
				k, v, valued := strings.Cut(kv, "=")
				if valued {
					k += "\n" + v
				}
				b.WriteString(k + "\x00")
			}
			return b.String(), nil
		}
		return fakeGit(dir, args...)
	}
}

func decide(t *testing.T, line string, git GitFunc) string {
	t.Helper()
	p := mustPayload(t, []byte(`{"tool_name":"Bash","tool_input":{"command":"`+line+`"},"cwd":"`+gWork+`"}`))
	return DecideGuard(GuardRequest{Payload: p, Slot: "dana", DefaultCwd: gWork, Git: git})
}

// A bare push may not take its target from a per-call config pair (#4826).
func TestGuardBarePushPerCallConfigDenies(t *testing.T) {
	// A pair whose key is a substitution may be core.hooksPath: it is refused
	// on every subcommand with the hooks reason (#5586).
	if got := decide(t, "git -c $KV push", repoGit("origin", gBranch)); !strings.Contains(got, "core.hooksPath") {
		t.Errorf("git -c $KV push: %q", got)
	}
	for _, line := range []string{
		"git -c remote.origin.push=HEAD:main push",
		"git -c push.default=upstream push",
		"git -c Push.Default=matching push origin",
		"git -cpush.default=matching push",
		"git -cremote.origin.push=HEAD:main push origin",
		"git --config-env push.default=V push",
		"git --config-env=remote.team/origin.push=V push",
		"git -c remote.origin.push=HEAD:main push --force-with-lease",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
	for _, line := range []string{
		"git -c user.name=x push",
		"git -c remote.origin.url=u push",
		"git -c push.default=current push --tags",
		"git -c push.default=current status",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
}

// What the repository config sends a bare push to is judged too (#4826).
func TestGuardBarePushConfiguredTarget(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
		cfg              []string
	}{
		{name: "no config", line: "git push"},
		{name: "refspec to main", line: "git push", cfg: []string{"remote.origin.push=HEAD:main"}, want: "base branch"},
		{name: "full ref to master", line: "git push origin", cfg: []string{"remote.origin.push=refs/heads/x:refs/heads/master"}, want: "base branch"},
		{name: "source only main", line: "git push", cfg: []string{"remote.origin.push=main"}, want: "base branch"},
		{name: "second refspec", line: "git push", cfg: []string{"remote.origin.push=HEAD", "remote.origin.push=x:main"}, want: "base branch"},
		{name: "pattern", line: "git push", cfg: []string{"remote.origin.push=refs/heads/*:refs/heads/*"}, want: "cannot read"},
		{name: "matching refspec", line: "git push", cfg: []string{"remote.origin.push=:"}, want: "base branch"},
		{name: "delete refspec", line: "git push", cfg: []string{"remote.origin.push=:old"}, want: "deletes"},
		{name: "forced to another branch", line: "git push", cfg: []string{"remote.origin.push=+HEAD:other"}, want: "force"},
		{name: "force flag to another branch", line: "git push -f", cfg: []string{"remote.origin.push=HEAD:other"}, want: "force"},
		{name: "own branch", line: "git push", cfg: []string{"remote.origin.push=HEAD"}},
		{name: "forced own branch", line: "git push -f", cfg: []string{"remote.origin.push=HEAD:" + gBranch}},
		{name: "matching", line: "git push", cfg: []string{"push.default=matching"}, want: "base branch"},
		{name: "matching overridden", line: "git push", cfg: []string{"push.default=matching", "push.default=current"}},
		{name: "current", line: "git push", cfg: []string{"push.default=current"}},
		{name: "named remote", line: "git push fork", cfg: []string{"remote.fork.push=HEAD:main"}, want: "base branch"},
		{name: "--repo remote", line: "git push --repo=fork", cfg: []string{"remote.fork.push=HEAD:main"}, want: "base branch"},
		{name: "unrelated remote", line: "git push origin", cfg: []string{"remote.fork.push=HEAD:main"}},
		{name: "branch pushRemote", line: "git push", cfg: []string{"branch." + gBranch + ".remote=origin", "branch." + gBranch + ".pushremote=fork", "remote.fork.push=HEAD:main"}, want: "base branch"},
		{name: "pushDefault", line: "git push", cfg: []string{"branch." + gBranch + ".remote=origin", "remote.pushdefault=fork", "remote.fork.push=HEAD:main"}, want: "base branch"},
		{name: "branch remote", line: "git push", cfg: []string{"branch." + gBranch + ".remote=origin", "remote.fork.push=HEAD:main"}},
		{name: "no remote configured", line: "git push", cfg: []string{"remote.fork.push=HEAD:main"}, want: "base branch"},
		{name: "unreadable remote", line: "git push $R", cfg: []string{"remote.fork.push=HEAD:main"}, want: "base branch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decide(t, tc.line, repoGit("origin", gBranch, tc.cfg...))
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("%q with %q: %q, want %q", tc.line, tc.cfg, got, tc.want)
			}
		})
	}
}

// A refspec with no destination goes where remote.<name>.push maps it (#4873).
func TestGuardPushSourceOnlyRefspec(t *testing.T) {
	src := gBranch
	for _, tc := range []struct {
		name, line, want string
		cfg              []string
	}{
		{name: "per-call mapping", line: "git -c remote.origin.push=refs/heads/" + src + ":refs/heads/main push origin " + src, want: "per-call config"},
		{name: "per-call push.default", line: "git -c push.default=matching push origin " + src, want: "per-call config"},
		{name: "repo mapping to main", line: "git push origin " + src, cfg: []string{"remote.origin.push=refs/heads/" + src + ":refs/heads/main"}, want: "base branch"},
		{name: "short mapping", line: "git push origin " + src, cfg: []string{"remote.origin.push=" + src + ":master"}, want: "base branch"},
		{name: "forced spec", line: "git push origin +" + src, cfg: []string{"remote.origin.push=" + src + ":main"}, want: "base branch"},
		{name: "glob mapping", line: "git push origin " + src, cfg: []string{"remote.origin.push=refs/heads/*:refs/heads/main"}, want: "base branch"},
		{name: "glob under own name", line: "git push origin " + src, cfg: []string{"remote.origin.push=refs/heads/*:refs/heads/*"}},
		{name: "heads/ source", line: "git push origin heads/" + src, cfg: []string{"remote.origin.push=refs/heads/" + src + ":refs/heads/main"}, want: "base branch"},
		{name: "refs/heads/ source", line: "git push origin refs/heads/" + src, cfg: []string{"remote.origin.push=refs/heads/" + src + ":refs/heads/main"}, want: "base branch"},
		{name: "forced heads/ source", line: "git push origin +heads/" + src, cfg: []string{"remote.origin.push=" + src + ":main"}, want: "base branch"},
		{name: "heads/ source glob mapping", line: "git push origin heads/" + src, cfg: []string{"remote.origin.push=refs/heads/*:refs/heads/main"}, want: "base branch"},
		{name: "heads/ mapping from side", line: "git push origin " + src, cfg: []string{"remote.origin.push=heads/" + src + ":main"}, want: "base branch"},
		{name: "forced flag, mapped to another branch", line: "git push -f origin " + src, cfg: []string{"remote.origin.push=" + src + ":teammate"}, want: "force"},
		{name: "forced spec, mapped to another branch", line: "git push origin +" + src, cfg: []string{"remote.origin.push=" + src + ":teammate"}, want: "force"},
		{name: "forced flag, mapped to own branch", line: "git push -f origin " + src, cfg: []string{"remote.origin.push=" + src + ":" + src}},
		{name: "heads/ source, no base mapping", line: "git push origin heads/" + src, cfg: []string{"remote.origin.push=" + src + ":other"}},
		{name: "heads/ source, no mapping", line: "git push origin heads/" + src},
		{name: "env config", line: "GIT_CONFIG_GLOBAL=/dev/null git push origin " + src, want: "per-call config"},
		{name: "no mapping", line: "git push origin " + src},
		{name: "mapping elsewhere", line: "git push origin " + src, cfg: []string{"remote.origin.push=" + src + ":other"}},
		{name: "other source", line: "git push origin " + src, cfg: []string{"remote.origin.push=zzz:main"}},
		{name: "other remote", line: "git push origin " + src, cfg: []string{"remote.fork.push=" + src + ":main"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := decide(t, tc.line, repoGit("origin", gBranch, tc.cfg...))
			if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
				t.Errorf("%q with %q: %q, want %q", tc.line, tc.cfg, got, tc.want)
			}
		})
	}
}

func TestGuardBarePushConfigReadErrorDenies(t *testing.T) {
	ok := repoGit("origin", gBranch)
	git := func(dir string, args ...string) (string, error) {
		if args[0] == "config" {
			return fakeGit(dir, "boom")
		}
		return ok(dir, args...)
	}
	if got := decide(t, "git push", git); !strings.Contains(got, "push config") {
		t.Errorf("unreadable config: %q", got)
	}
}

// With no fetch mapping for main, both upstream atoms are empty even though a
// bare upstream push still sends the current branch to main (#4826).
func TestGuardBarePushUnfetchedUpstream(t *testing.T) {
	for _, fetch := range []string{"", "+refs/heads/topic:refs/remotes/origin/topic"} {
		t.Run(fetch, func(t *testing.T) {
			remote := gittest.TempDir(t)
			gittest.Run(t, remote, "init", "--bare", "-q")
			gittest.Quiet(t, remote)
			dir := gittest.NewRepo(t, gBranch)
			gittest.Run(t, dir, "config", "remote.origin.url", remote)
			if fetch != "" {
				gittest.Run(t, dir, "config", "remote.origin.fetch", fetch)
			}
			gittest.Run(t, dir, "config", "branch."+gBranch+".remote", "origin")
			gittest.Run(t, dir, "config", "branch."+gBranch+".merge", "refs/heads/main")
			gittest.Run(t, dir, "config", "push.default", "upstream")
			if up := gittest.Run(t, dir, "for-each-ref", "--format=%(upstream:short)%09%(upstream:remoteref)", "refs/heads/"+gBranch); up != "" {
				t.Fatalf("fixture exposes the upstream instead of hiding it: %q", up)
			}
			if out := gittest.Run(t, dir, "push", "--dry-run", "--porcelain"); !strings.Contains(out, ":refs/heads/main") {
				t.Fatalf("fixture push does not target main: %s", out)
			}
			p := mustPayload(t, []byte(`{"tool_name":"Bash","tool_input":{"command":"git push"}}`))
			got := DecideGuard(GuardRequest{Payload: p, Slot: "nia", DefaultCwd: dir, Git: func(dir string, args ...string) (string, error) {
				return gittest.Run(t, dir, args...), nil
			}})
			if !strings.Contains(got, "base branch") || !strings.Contains(got, "push.default") {
				t.Errorf("bare push to main without a fetch mapping: %q", got)
			}
		})
	}
}

func TestGuardBarePushConfiguredMerge(t *testing.T) {
	for _, mode := range []string{"upstream", "tracking", "simple", "", "current", "nothing"} {
		for _, branch := range []string{"main", "master", gBranch} {
			t.Run(mode+"/"+branch, func(t *testing.T) {
				cfg := []string{"branch." + gBranch + ".remote=origin", "branch." + gBranch + ".pushremote=origin", "branch." + gBranch + ".merge=refs/heads/" + branch}
				if mode != "" {
					cfg = append(cfg, "push.default="+mode)
				}
				read := repoGit("origin", gBranch, cfg...)
				git := func(dir string, args ...string) (string, error) {
					if args[0] == "for-each-ref" {
						return "", nil // no fetch mapping for the configured upstream
					}
					return read(dir, args...)
				}
				for _, line := range []string{"git push", "git push origin", "git push --force-with-lease"} {
					got := decide(t, line, git)
					deny := branch != gBranch && mode != "current" && mode != "nothing"
					if deny {
						if !strings.Contains(got, "base branch") || !strings.Contains(got, "push.default") {
							t.Errorf("%s: %q, want configured base-branch refusal", line, got)
						}
					} else if got != "" {
						t.Errorf("%s: unexpected refusal %q", line, got)
					}
				}
			})
		}
	}
}

func TestGuardBarePushConfiguredTargetReason(t *testing.T) {
	for _, spec := range []string{"HEAD:main", "refs/heads/*:refs/heads/*", ":old", "+HEAD:other", ":"} {
		t.Run(spec, func(t *testing.T) {
			got := decide(t, "git push fork", repoGit("origin", gBranch, "remote.fork.push="+spec))
			if !strings.Contains(got, "remote.fork.push") {
				t.Errorf("refusal does not identify the config key: %q", got)
			}
		})
	}
}

// Another git dir or work tree hides which branch git will read (#4827).
func TestGuardRedirectedRepoDenies(t *testing.T) {
	calls := []string{
		"push --force",
		"push -f origin " + gBranch,
		"push origin HEAD",
		"branch -f " + gBranch + " HEAD~1",
		"branch -m renamed",
		"branch -M renamed",
		"branch -C x " + gBranch,
	}
	prefixes := []string{
		"git --git-dir=/repo/.git ",
		"git --git-dir /repo/.git ",
		"git --work-tree=/repo ",
		"git --work-tree /repo ",
		"GIT_DIR=/repo/.git git ",
		"GIT_WORK_TREE=/repo git ",
		"env GIT_DIR=/repo/.git git ",
	}
	for _, call := range calls {
		for _, prefix := range prefixes {
			if got := Guard(prefix+call, guardEnv()); !strings.Contains(got, "--git-dir or --work-tree") {
				t.Errorf("%q: %q", prefix+call, got)
			}
		}
	}
	for _, line := range []string{
		"git push -f origin " + gBranch,
		"git push origin HEAD",
		"git branch -f " + gBranch + " HEAD~1",
		"git --git-dir=/repo/.git branch -d old",
		"git --git-dir=/repo/.git push origin topic",
	} {
		if got := Guard(line, guardEnv()); got != "" {
			t.Errorf("denied %q: %s", line, got)
		}
	}
}

// A remote name may hold a slash, so the branch is not "what follows the
// first slash" of the short upstream (#4828).
func TestGuardUpstreamRemoteWithSlash(t *testing.T) {
	for _, line := range []string{"git push", "git push --force-with-lease"} {
		if got := decide(t, line, repoGit("team/origin", "main")); !strings.Contains(got, "upstream team/origin/main") {
			t.Errorf("%q to team/origin main: %q", line, got)
		}
		if got := decide(t, line, repoGit("team/origin", gBranch)); got != "" {
			t.Errorf("%q to own branch on team/origin: %s", line, got)
		}
		if got := decide(t, line, repoGit("origin", gBranch)); got != "" {
			t.Errorf("%q to own slashed branch on origin: %s", line, got)
		}
	}
}

// Other per-call routes to the same redirect: keys that pick the remote, the
// upstream or another config file, and the GIT_CONFIG* variables (#4826).
func TestGuardBarePushIndirectPerCallConfigDenies(t *testing.T) {
	for _, line := range []string{
		"git -c include.path=/tmp/x push",
		"git -c includeIf.onbranch:x.path=/tmp/x push",
		"git -c remote.pushDefault=fork push",
		"git -c branch.x.pushRemote=fork push",
		"git -c branch.x.remote=fork push",
		"git -c branch.x.merge=refs/heads/main push",
		"git -c remote.origin.mirror=true push",
		"GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=push.default GIT_CONFIG_VALUE_0=matching git push",
		"env GIT_CONFIG_GLOBAL=/tmp/x git push",
		"GIT_CONFIG_PARAMETERS=x git push --force-with-lease",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
	// The file can set core.hooksPath or a pushurl, so a named refspec is
	// denied too (#5729).
	if got := decide(t, "GIT_CONFIG_GLOBAL=/dev/null git push origin "+gBranch, repoGit("origin", gBranch)); !strings.Contains(got, "per-call config") {
		t.Errorf("a push under a config file is denied: %q", got)
	}
}

// A --repo value the guard cannot read stands for any remote.
func TestGuardBarePushUnreadableRepoFlag(t *testing.T) {
	git := repoGit("origin", gBranch, "branch."+gBranch+".remote=origin", "remote.fork.push=HEAD:main")
	for _, line := range []string{"git push --repo=$R", "git push --repo $R", "git push --repo=$(cat f)"} {
		if got := decide(t, line, git); !strings.Contains(got, "base branch") {
			t.Errorf("%q: %q", line, got)
		}
	}
}

// A value of another push option, or a word after `--`, is not --repo.
func TestGuardBarePushRepoFlagIsNotAValue(t *testing.T) {
	git := repoGit("origin", gBranch, "branch."+gBranch+".remote=fork", "remote.fork.push=HEAD:main")
	for _, line := range []string{"git push -o --repo=origin", "git push --push-option --repo=origin"} {
		if got := decide(t, line, git); !strings.Contains(got, "base branch") {
			t.Errorf("%q: %q", line, got)
		}
	}
}

// A remote in mirror mode updates every ref on a refspec-less push (#4826).
func TestGuardBarePushMirrorRemoteDenies(t *testing.T) {
	for _, tc := range []struct {
		line, cfg string
		deny      bool
	}{
		{"git push", "remote.origin.mirror=true", true},
		{"git push origin", "remote.origin.mirror=Yes", true},
		{"git push -f", "remote.origin.mirror=1", true},
		{"git push $R", "remote.fork.mirror=on", true},
		{"git push", "remote.origin.mirror", true}, // no value reads as true
		{"git push", "remote.origin.mirror=false", false},
		{"git push origin", "remote.fork.mirror=true", false},
	} {
		got := decide(t, tc.line, repoGit("origin", gBranch, "branch."+gBranch+".remote=origin", tc.cfg))
		if tc.deny != strings.Contains(got, "mirror") || (!tc.deny && got != "") {
			t.Errorf("%q with %s: %q", tc.line, tc.cfg, got)
		}
	}
}

// Git takes any unambiguous prefix of a long option, so each rule must too (#4829).
func TestGuardAbbreviatedLongOptionsDeny(t *testing.T) {
	for _, line := range []string{
		"git push --mirr",
		"git push --del origin topic",
		"git push --al",
		"git push --forc origin topic",
		"git push --force-with origin topic",
		"git push --prun origin",
		"git clean --forc",
		"git add --al",
		"git branch --del --forc topic",
		"git push --rep origin --mirr",
		"git clean -n --no-dry-run -f",
		"git clean -f --dry --no-dry",
		"git add --no-ignore-removal",
		"git add --no-ignore-rem",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); got == "" {
				t.Errorf("%q was allowed", line)
			}
		})
	}
}

// An abbreviation that is also a prefix of several options means each of them.
func TestGuardAmbiguousLongOptionDenies(t *testing.T) {
	if got := decide(t, "git push --f origin topic", repoGit("origin", gBranch)); got == "" {
		t.Error("ambiguous --f was allowed")
	}
}

func TestGuardAbbreviatedLongOptionsAllowSafe(t *testing.T) {
	for _, line := range []string{
		"git clean --dry",
		"git push --dry origin " + gBranch,
		"git push --set-up origin " + gBranch,
		"git push --repo origin " + gBranch,
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); got != "" {
				t.Errorf("denied %q: %s", line, got)
			}
		})
	}
}

// --recurse-submodules takes its value as the next word, so `check` is not the remote (#4829).
func TestGuardPushRecurseSubmodulesTakesValue(t *testing.T) {
	git := repoGit("origin", gBranch, "branch."+gBranch+".remote=origin", "remote.origin.mirror=true")
	for _, line := range []string{
		"git push --recurse-submodules check origin",
		"git push --rec check origin",
	} {
		if got := decide(t, line, git); !strings.Contains(got, "mirror") {
			t.Errorf("%q: %q", line, got)
		}
	}
}

// An export of GIT_DIR, GIT_WORK_TREE or GIT_CONFIG* redirects every later git
// call on the line, as an inline prefix does its own (#4875).
func TestGuardExportedGitVariablesApplyToLaterCalls(t *testing.T) {
	for _, line := range []string{
		"export GIT_DIR=/repo/.git GIT_WORK_TREE=/repo; git reset --hard",
		"export GIT_WORK_TREE=/repo && git reset --hard",
		"declare -x GIT_WORK_TREE=/repo; git reset --hard",
		"typeset -x GIT_WORK_TREE=/repo; git reset --hard",
		"export GIT_DIR=/repo/.git; git push",
		"export GIT_DIR=/repo/.git; sh -c 'git push'",
		"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=push.default GIT_CONFIG_VALUE_0=upstream; git push",
		"export GIT_CONFIG_COUNT=1; export GIT_CONFIG_KEY_0=push.default; git push",
		"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=remote.origin.push GIT_CONFIG_VALUE_0=HEAD:main; git push origin " + gBranch,
		"export GIT_CONFIG_PARAMETERS=x; git push origin " + gBranch,
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); got == "" {
				t.Errorf("%q was allowed", line)
			}
		})
	}
}

// `unset` clears an exported name for later calls, and an export of another
// name or of a harmless config variable changes nothing.
func TestGuardUnsetClearsExportedGitVariables(t *testing.T) {
	for _, line := range []string{
		"export GIT_DIR=/repo/.git; unset GIT_DIR; git push origin " + gBranch,
		"export GIT_DIR=/repo/.git GIT_WORK_TREE=/repo; unset GIT_DIR GIT_WORK_TREE; git reset --hard",
		"export GIT_CONFIG_COUNT=1; unset GIT_CONFIG_COUNT; git push",
		"export FOO=/repo/.git; git push",
		"export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=user.name GIT_CONFIG_VALUE_0=x; git push origin " + gBranch,
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); got != "" {
				t.Errorf("%q: %s", line, got)
			}
		})
	}
}

// An exported value the guard cannot read fails closed on a line that names git.
func TestGuardExportedUnreadableValueFailsClosed(t *testing.T) {
	for _, line := range []string{
		"export GIT_DIR=$(pwd)/.git; git status",
		"export GIT_WORK_TREE=$MAIN; git status",
		"export GIT_CONFIG_PARAMETERS=`cat f`; git status",
		"declare -x GIT_DIR=$X; git status",
	} {
		t.Run(line, func(t *testing.T) {
			if got := decide(t, line, repoGit("origin", gBranch)); !strings.Contains(got, "cannot read") {
				t.Errorf("%q: %q", line, got)
			}
		})
	}
}
