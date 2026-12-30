package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/jsonx"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/pystr"
	"github.com/l4ci/rota/internal/release"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stamp"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
)

// releaseCommands is the `rota release` group (#52).
func releaseCommands() *Command {
	return &Command{Name: "release", Summary: "version, notes, changelog and release nudge", Subs: []*Command{
		{Name: "version", Fence: fenceAllowed, Summary: "print the version file, and the next version with --level or --to", Repo: true, Verb: releaseVersion},
		{Name: "bump", Fence: fenceRefused, Summary: "write the next version into the version file", Repo: true, Verb: releaseBump},
		{Name: "host", Fence: fenceAllowed, Summary: "print the hosting kind of origin", Repo: true, Verb: noFlags(releaseHost)},
		{Name: "notes", Fence: fenceAllowed, Summary: "release notes from commits", Repo: true, Verb: releaseNotes},
		{Name: "changelog", Fence: fenceRefused, Summary: "add a release section to the changelog (refuses a leftover ## Unreleased: fold it into the notes and delete it first)", Repo: true, Verb: releaseChangelog},
		{Name: "pending", Fence: fenceAllowed, Summary: "how much has landed since the last release tag", Repo: true, Verb: noFlags(releasePending)},
		{Name: "milestone-check", Fence: fenceAllowed, Summary: "list the open issues that block a milestone release", Repo: true, Verb: noFlags(releaseMilestoneCheck)},
		{Name: "close-milestone", Fence: fenceRefused, Summary: "close out a released milestone", Repo: true, Verb: releaseCloseMilestone},
		{Name: "push", Fence: fenceRefused, Summary: "push the release tag and branch to origin (manual gate)", Repo: true, Verb: releasePush},
		{Name: "publish", Fence: fenceRefused, Summary: "create the GitHub or GitLab release (manual gate)", Repo: true, Verb: releasePublish},
	}}
}

// releaseDir is where a release verb runs: the --repo sub-repo's checkout,
// else the working directory. Git runs there and relative path arguments
// resolve there; config and the checkout's own files do not (releaseConfig,
// releaseCheckout).
func releaseDir(c *Ctx) (string, error) {
	dir, err := c.RepoPath()
	if err != nil || dir != "" {
		return dir, err
	}
	return c.deps().Getwd()
}

// releaseConfig is the config of the project that holds dir. In an umbrella it
// is only at the umbrella root, never in the sub-repo.
func releaseConfig(c *Ctx, dir string) any { return c.projectConfig(rootOrDir(dir)) }

// releaseCheckout is where a configured version file sits: the project root when
// it is in dir's work tree, else (a sub-repo of an umbrella) the top of dir's own.
func releaseCheckout(c *Ctx, dir string) string {
	root := rootOrDir(dir)
	if root == dir {
		return dir
	}
	top, ok, err := c.deps().Repo(dir).Toplevel(c.Context())
	if err != nil || !ok {
		return dir
	}
	if t, ok, err := c.deps().Repo(root).Toplevel(c.Context()); err == nil && ok && t == top {
		return root
	}
	return top
}

// releaseOrderDir is where the release-order checks look for a goreleaser
// config: dir when the package there has its own, else the checkout.
func releaseOrderDir(c *Ctx, dir string) string {
	if release.Goreleaser(dir) != "" {
		return dir
	}
	return releaseCheckout(c, dir)
}

// releaseFlagGiven reports whether the user passed --name, even with an empty value.
func releaseFlagGiven(fs *flag.FlagSet, name string) bool {
	given := false
	fs.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

// releaseBumpArg is the old third positional, from --level or --to ("" when
// neither is given).
func releaseBumpArg(c *Ctx, fs *flag.FlagSet, level, to string) (string, error) {
	hasLevel, hasTo := releaseFlagGiven(fs, "level"), releaseFlagGiven(fs, "to")
	switch {
	case hasLevel && hasTo:
		return "", Usage("--level and --to are mutually exclusive")
	case hasLevel:
		if level != "patch" && level != "minor" && level != "major" {
			return "", Usage("--level must be patch|minor|major")
		}
		return level, nil
	case hasTo:
		if !release.IsSemver(to) {
			return "", Usage("--to must be a bare X.Y.Z")
		}
		return to, nil
	}
	return "", nil
}

// releaseBumpErr maps a release.Bump failure; refused picks exit 4 over exit 1
// for a version that is not greater.
func releaseBumpErr(err error, refused bool) error {
	switch {
	case errors.Is(err, release.ErrNotGreater):
		if refused {
			return Refused("%s", err)
		}
		return Failed("%s", err)
	case errors.Is(err, release.ErrBadArg):
		return Usage("%s", err)
	}
	return Resolution("%s", err)
}

// detectRelease finds the version file; file is relative to base. A configured
// file is relative to the checkout, not to where the verb runs; detection stays
// in dir, so a package of a monorepo is released from its own directory.
func detectRelease(c *Ctx, dir string) (base, file, version, kind string, err error) {
	base = dir
	ov := config.StringIfSet(releaseConfig(c, dir), "release.versionFile")
	if ov != "" {
		base = releaseCheckout(c, dir)
	}
	file, version, kind, err = release.Detect(base, ov)
	if err != nil {
		err = Resolution("%s", err)
	}
	return
}

func releaseVersion(fs *flag.FlagSet) RunFunc {
	level := fs.String("level", "", "bump level `patch|minor|major` to preview")
	to := fs.String("to", "", "explicit version `X.Y.Z` to preview")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		dir, err := releaseDir(c)
		if err != nil {
			return Result{}, err
		}
		bump, err := releaseBumpArg(c, fs, *level, *to)
		if err != nil {
			return Result{}, err
		}
		base, file, version, kind, err := detectRelease(c, dir)
		if err != nil {
			return Result{}, err
		}
		data := jsonx.Obj("file", file, "version", version, "kind", kind)
		if bump == "" {
			return Result{Data: data, Text: version}, nil
		}
		next, err := release.Bump(base, file, kind, bump, true)
		if err != nil {
			if errors.Is(err, release.ErrNotGreater) {
				return Result{Data: data}, releaseBumpErr(err, false)
			}
			return Result{}, releaseBumpErr(err, false)
		}
		data.Set("next", next)
		return Result{Data: data, Text: next}, nil
	}
}

func releaseBump(fs *flag.FlagSet) RunFunc {
	level := fs.String("level", "", "bump level `patch|minor|major`")
	to := fs.String("to", "", "explicit version `X.Y.Z`")
	file := fs.String("file", "", "version file (default: detected)")
	kindFlag := fs.String("kind", "", "file kind: plugin-json|package-json|pyproject|cargo|plain")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		dir, err := releaseDir(c)
		if err != nil {
			return Result{}, err
		}
		bump, err := releaseBumpArg(c, fs, *level, *to)
		if err != nil {
			return Result{}, err
		}
		if bump == "" {
			return Result{}, Usage("one of --level or --to is required")
		}
		path, kind := *file, *kindFlag
		if releaseFlagGiven(fs, "file") {
			if kind == "" {
				if kind = release.KindFromName(path); kind == "" {
					return Result{}, Usage("unknown version file name %s; pass --kind", filepath.Base(path))
				}
			}
		} else {
			base, f, _, k, err := detectRelease(c, dir)
			if err != nil {
				return Result{}, err
			}
			dir, path = base, f
			if kind == "" {
				kind = k
			}
		}
		if !slices.Contains(release.KnownKinds(), kind) {
			return Result{}, Usage("--kind must be one of %s", strings.Join(release.KnownKinds(), ", "))
		}
		if _, err := os.Stat(filepath.Join(dir, path)); err != nil {
			return Result{}, Resolution("file not found: %s", path)
		}
		from, err := release.ReadVersion(dir, path, kind)
		if err != nil {
			return Result{}, Resolution("%s: cannot read a version", path)
		}
		next, err := release.Bump(dir, path, kind, bump, false)
		if err != nil {
			if errors.Is(err, release.ErrNotGreater) {
				return blockedRefusalErr(nil, blockedby.NotGreater, releaseBumpErr(err, true))
			}
			return Result{}, releaseBumpErr(err, true)
		}
		return Result{Data: jsonx.Obj("file", path, "kind", kind, "from", from, "to", next, "changed", true), Text: next}, nil
	}
}

func releaseHost(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	dir, err := releaseDir(c)
	if err != nil {
		return Result{}, err
	}
	url := ""
	// A failing git (no origin, not a repo, no git) means no host, as before.
	if res, err := c.deps().Repo(dir).Run(c.Context(), "remote", "get-url", "origin"); err == nil && res.ExitCode == 0 {
		url = strings.TrimRight(res.Stdout, "\n")
	}
	provider, err := actorForge(c, releaseConfig(c, dir), dir)
	if err != nil {
		return Result{}, err
	}
	host := release.Host(provider, url)
	return Result{Data: jsonx.Obj("host", host), Text: host}, nil
}

var releaseRevErr = regexp.MustCompile(`unknown revision|bad revision|ambiguous argument`)

func releaseNotes(fs *flag.FlagSet) RunFunc {
	from := fs.String("from", "", "source: commits|issues")
	since := fs.String("since", "", "only changes after `ref`")
	return func(c *Ctx, args []string) (Result, error) {
		switch *from {
		case "commits":
			if len(args) > 0 {
				return Result{}, Usage("a milestone is only for --from issues")
			}
		case "issues":
			if len(args) == 0 {
				return Result{}, Usage("--from issues needs a milestone ID")
			}
			if len(args) > 1 {
				return Result{}, Usage("unexpected argument %q", args[1])
			}
			if err := releaseNotAtUmbrella(c); err != nil {
				return Result{}, err
			}
			return releaseNotesIssues(c, args[0], *since)
		default:
			return Result{}, Usage("--from must be commits|issues")
		}
		dir, err := releaseDir(c)
		if err != nil {
			return Result{}, err
		}
		rng := "HEAD"
		if *since != "" {
			rng = *since + "..HEAD"
		}
		out, err := releaseGitLog(c, dir, rng, "--pretty="+release.LogFormat)
		if err != nil {
			return Result{}, err
		}
		notes := release.CommitNotes(out)
		md := release.ToH3(notes.Markdown)
		if notes.Unbucketed {
			c.Warn("%d of %d commits are in Other: bucketing needs conventional-commit prefixes; use --from issues <MNN> as an alternative", notes.Other, notes.Total)
		}
		return Result{Data: jsonx.Obj("from", "commits", "markdown", md, "empty", pystr.Strip(md) == "", "unbucketed", notes.Unbucketed, "other", notes.Other, "total", notes.Total), Text: md}, nil
	}
}

// releaseGitLog is the one `git log` both notes modes run over a range: merge
// commits excluded, a bad revision exit 3, any other git failure exit 5.
func releaseGitLog(c *Ctx, dir, rng, format string) (string, error) {
	res, err := c.deps().Repo(dir).Run(c.Context(), "log", rng, format, "--no-merges")
	if err != nil {
		return "", gitErr(err)
	}
	if res.ExitCode != 0 {
		msg := strutil.FirstLine(res.Stderr)
		if msg == "" {
			msg = "git log failed"
		}
		if releaseRevErr.MatchString(res.Stderr) {
			return "", Resolution("%s", msg)
		}
		return "", Unavailable("%s", msg)
	}
	return res.Stdout, nil
}

// releaseNotAtUmbrella rejects an issue-only verb at an umbrella root
// without --repo (exit 2).
func releaseNotAtUmbrella(c *Ctx) error {
	if c.Repo != "" {
		return nil
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return err
	}
	if rotatree.AtUmbrellaRoot(cwd, func() bool { return len(repos.Rels(cwd)) > 0 }) {
		return Usage("%s at the umbrella root needs --repo <name>", c.Path)
	}
	return nil
}

func releaseChangelog(fs *flag.FlagSet) RunFunc {
	bodyFile := fs.String("body-file", "", "notes file, or - for stdin")
	path := fs.String("path", "CHANGELOG.md", "changelog `file`")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("usage: rota release changelog <X.Y.Z> --body-file <path|->")
		}
		version := args[0]
		if !release.IsSemver(version) {
			return Result{}, Usage("version must be a bare X.Y.Z")
		}
		if *bodyFile == "" {
			return Result{}, Usage("--body-file is required")
		}
		dir, err := releaseDir(c)
		if err != nil {
			return Result{}, err
		}
		notesPath := *bodyFile
		if notesPath != "-" {
			notesPath = releaseInDir(dir, notesPath)
		}
		b, err := readBodyInput(c, "body-file", notesPath, ExitResolution)
		if err != nil {
			return Result{}, err
		}
		notes := pystr.UniversalNewlines(string(b))
		target := releaseInDir(dir, *path)
		existing, rerr := fsio.ReadText(target)
		if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
			return Result{}, Resolution("%s: %v", *path, rerr)
		}
		out, err := release.UpdateChangelog(existing, rerr == nil, version, stamp.Date(c.deps().Today()), notes)
		if errors.Is(err, release.ErrSectionExists) {
			return blockedRefusal(nil, blockedby.Exists, fmt.Sprintf("%s already has a section for v%s", *path, version), "")
		}
		if errors.Is(err, release.ErrUnreleased) {
			return Result{}, Resolution("%s has a ## Unreleased section: fold its entries into the notes, delete the section, then rerun", *path)
		}
		if err != nil {
			return Result{}, err
		}
		if err := fsio.WriteFileAtomic(target, []byte(out)); err != nil {
			return Result{}, Resolution("%s: %v", *path, err)
		}
		return Result{Data: jsonx.Obj("path", *path, "version", version, "changed", true), Text: *path}, nil
	}
}

// releaseInDir resolves p against dir unless it is absolute.
func releaseInDir(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(dir, p)
}

func releasePending(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	dir, err := releaseDir(c)
	if err != nil {
		return Result{}, err
	}
	p, err := releasePendingState(c, dir)
	if err != nil {
		return Result{}, err
	}
	data := p.JSON()
	text, err := jsonx.MarshalCompact(data)
	if err != nil {
		return Result{}, err
	}
	return Result{Data: data, Text: string(text)}, nil
}

// releasePendingState is the nudge state of the checkout in dir: the tag, the
// non-merge commits and days since it, and whether a release is due.
func releasePendingState(c *Ctx, dir string) (release.PendingState, error) {
	ctx, r := c.Context(), c.deps().Repo(dir)
	tag, commits, tagTS := "", 0, int64(0)
	// describe failing (no tag, not a repo, no git) means no tag yet.
	if res, err := r.Run(ctx, "describe", "--tags", "--abbrev=0"); err == nil && res.ExitCode == 0 {
		tag = strings.TrimRight(res.Stdout, "\n")
	}
	if tag != "" {
		n, err := releaseGitCount(ctx, r, "rev-list", tag+"..HEAD", "--count", "--no-merges")
		if err != nil {
			return release.PendingState{}, err
		}
		ts, err := releaseGitCount(ctx, r, "log", "-1", "--format=%ct", tag)
		if err != nil {
			return release.PendingState{}, err
		}
		commits, tagTS = int(n), ts
	}
	return release.Pending(releaseConfig(c, dir), tag, commits, tagTS, c.deps().Now().Unix()), nil
}

// releaseGitCount runs git and parses its stdout as one integer; any failure is exit 5.
func releaseGitCount(ctx context.Context, r git.Repo, args ...string) (int64, error) {
	res, err := r.Run(ctx, args...)
	if err != nil {
		return 0, gitErr(err)
	}
	if res.ExitCode != 0 {
		msg := strutil.FirstLine(res.Stderr)
		if msg == "" {
			msg = "git " + args[0] + " failed"
		}
		return 0, Unavailable("%s", msg)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(res.Stdout), 10, 64)
	if err != nil {
		return 0, Unavailable("git %s: unexpected output %q", args[0], strings.TrimSpace(res.Stdout))
	}
	return n, nil
}

func releaseMilestoneCheck(c *Ctx, args []string) (Result, error) {
	if len(args) != 1 {
		return Result{}, Usage("usage: rota release milestone-check <MNN>")
	}
	if err := releaseNotAtUmbrella(c); err != nil {
		return Result{}, err
	}
	be, err := openIssueBackend(c, "", true)
	if err != nil {
		return backlogFailRead(err)
	}
	blocked, warn, err := be.ReleaseGate(args[0])
	if err != nil {
		return backlogFailRead(err)
	}
	bl, still, lines := []any{}, []any{}, []string{}
	for _, b := range blocked {
		bl = append(bl, issueRow(b.Issue, "label", b.Label))
		lines = append(lines, "blocked: "+b.Issue.Key.Ref()+" "+b.Issue.Title+" ["+b.Label+"]")
	}
	for _, is := range warn {
		still = append(still, issueRow(is))
		lines = append(lines, "warning: "+is.Key.Ref()+" "+is.Title+" (still open)")
	}
	check, line := releaseCheckLine(c, be, args[0])
	lines = append(lines, line)
	res := Result{Data: jsonx.Obj("clear", len(blocked) == 0, "blocked", bl, "stillOpen", still, "check", check), Text: strings.Join(lines, "\n")}
	if len(blocked) > 0 {
		return res, Failed("%s is blocked by %d open issue(s)", args[0], len(blocked))
	}
	return res, nil
}

// releaseCheckLine is the informational `check:` line: the fault and
// uncovered counts, or "unavailable" (data nil) when the milestone or its
// items cannot be read. It never fails the verb. Faults are those of `rota
// milestone check` on the open items; coverage also counts closed features
// (dropped ones excepted) and has no feature-count threshold, because by
// release time the features that serve the criteria are closed.
func releaseCheckLine(c *Ctx, be backlog.IssueBackend, id string) (any, string) {
	st, err := openStore(c)
	if err != nil {
		return nil, "check: unavailable"
	}
	body, err := st.Show(id)
	if err != nil {
		return nil, "check: unavailable"
	}
	kids, err := milestoneChildren(c, id)
	if err != nil {
		return nil, "check: unavailable"
	}
	r := ms.Check(body, kids, false)
	faults := r.Faults()
	bodies, err := be.ReleaseFeatures(id)
	if err != nil {
		return nil, "check: unavailable"
	}
	var feats []ms.Child
	for _, b := range bodies {
		feats = append(feats, ms.Child{Type: "F", Body: b})
	}
	ids := ms.Uncovered(body, feats)
	uncovered := len(ids)
	data := jsonx.Obj("faults", faults, "uncovered", uncovered, "uncoveredIds", jsonx.Strings(ids), "ok", faults+uncovered == 0)
	if faults+uncovered == 0 {
		return data, "check: clean"
	}
	return data, fmt.Sprintf("check: %d fault(s), %d uncovered", faults, uncovered)
}

func releaseCloseMilestone(fs *flag.FlagSet) RunFunc {
	rel := fs.String("release", "", "released version `X.Y.Z`")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) != 1 {
			return Result{}, Usage("usage: rota release close-milestone <MNN> --release <X.Y.Z>")
		}
		if !release.IsSemver(*rel) {
			return Result{}, Usage("--release must be a bare X.Y.Z")
		}
		if err := releaseNotAtUmbrella(c); err != nil {
			return Result{}, err
		}
		be, err := openIssueBackend(c, "", true)
		if err != nil {
			return backlogFail(err)
		}
		tag := "v" + *rel
		n, changed, err := be.ReleaseClose(args[0], tag)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("milestone", args[0], "release", *rel, "tag", tag, "issues", n, "changed", changed),
			Text: "closed-out " + args[0] + " " + tag + ": " + strconv.Itoa(n) + " issues"}, nil
	}
}

var releaseTagged = regexp.MustCompile(`\[(?:` + itemid.IDPattern(1) + `|` + ms.TokenPattern + `(?:-S\p{Nd}+)?)\]|#\p{Nd}+`)

// releaseNotesIssues is `release notes --from issues`: the milestone's closed
// issues by type, then, with --since, the commit subjects that name no item
// (hv-release-notes-from-issues).
func releaseNotesIssues(c *Ctx, mid, since string) (Result, error) {
	be, err := openIssueBackend(c, "", true)
	if err != nil {
		return backlogFailRead(err)
	}
	sections, err := be.ReleaseNotes(mid)
	if err != nil {
		return backlogFailRead(err)
	}
	var other []string
	if since != "" {
		dir, err := releaseDir(c)
		if err != nil {
			return Result{}, err
		}
		out, err := releaseGitLog(c, dir, since+"..HEAD", "--format=%s")
		if err != nil {
			return Result{}, err
		}
		for _, s := range pystr.Splitlines(out) {
			if pystr.Strip(s) != "" && !releaseTagged.MatchString(s) {
				other = append(other, "- "+s)
			}
		}
	}
	var blocks []string
	for _, s := range sections {
		if len(s.Rows) == 0 {
			continue
		}
		lines := make([]string, 0, len(s.Rows))
		for _, r := range s.Rows {
			lines = append(lines, "- "+r.Title+" ("+r.Ref+")")
		}
		blocks = append(blocks, "### "+s.Name+"\n\n"+strings.Join(lines, "\n"))
	}
	if len(other) > 0 {
		blocks = append(blocks, "### Other\n\n"+strings.Join(other, "\n"))
	}
	md := strings.Join(blocks, "\n\n") + "\n"
	return Result{Data: jsonx.Obj("from", "issues", "markdown", md, "empty", pystr.Strip(md) == ""), Text: md}, nil
}

// issueRow is a release-gate row for an issue: `number` for a numbered issue,
// `key` for a key-based one, then the title and any extra pairs.
func issueRow(is tracker.Issue, extra ...any) *jsonx.Object {
	row := jsonx.NewObject()
	if n, ok := is.Key.Number(); ok {
		row.Set("number", n)
	} else {
		row.Set("key", is.Key.String())
	}
	row.Set("title", is.Title)
	for i := 0; i+1 < len(extra); i += 2 {
		row.Set(extra[i].(string), extra[i+1])
	}
	return row
}
