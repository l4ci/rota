package cli

import (
	"context"
	"flag"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitmap"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/tracker"
)

// trackerCommands is the `rota tracker` group (#52).
func trackerCommands() *Command {
	return &Command{Name: "tracker", Summary: "gh/glab passthrough and upstream issues", Subs: []*Command{
		{Name: "call", Fence: fenceAllowed, Summary: "run gh or glab with list limits and rate-limit handling", Repo: true, Verb: trCall},
		{Name: "suggest-upstream", Fence: fenceAllowed, Summary: "file a rota issue from a learning", Verb: trSuggest},
	}}
}

// trackerSettings reads the issues.* config of the project, or the defaults
// outside one. An invalid forge.provider or issues.source is a tracker error.
func trackerSettings(c *Ctx) (tracker.Settings, error) {
	_, cfg, err := c.Project()
	if err != nil {
		return tracker.SettingsFromConfig(nil), nil
	}
	return tracker.ReadSettings(cfg)
}

// trackerErr maps a tracker failure onto the exit table through its kind. A
// busy lock and an unreadable user file met on the way keep their own exits.
func trackerErr(err error) *Error {
	return translateAs(err, exitmap.Options{Classes: exitmap.Tracker | exitmap.Lock | exitmap.Unreadable, Default: ExitInternal})
}

func trCall(fs *flag.FlagSet) RunFunc {
	provider := fs.String("provider", "auto", "auto, github or gitlab")
	return func(c *Ctx, args []string) (Result, error) {
		switch *provider {
		case "auto", "github", "gitlab":
		default:
			return Result{}, Usage("--provider must be auto, github or gitlab, not %q", *provider)
		}
		if len(args) == 0 {
			return Result{}, Usage("no CLI arguments; usage: rota tracker call [--provider auto|github|gitlab] -- <cli-arg>...")
		}
		dir, err := c.RepoPath()
		if err != nil {
			return Result{}, err
		}
		ctx := c.Context()
		s, err := trackerSettings(c)
		if err != nil {
			return Result{}, trackerErr(err)
		}
		cl, err := tracker.NewCLI(ctx, s, *provider, dir, c.deps().trackerOptions(uncachedReads("tracker call passes an arbitrary CLI call through, writes included, so it is never served from a cache"))...)
		if err != nil {
			return Result{}, trackerErr(err)
		}
		res, err := cl.Run(ctx, args, c.Stdin)
		if err != nil {
			return Result{}, trackerErr(err)
		}
		data := jsonx.NewObject()
		data.Set("provider", cl.Provider)
		data.Set("exitCode", res.ExitCode)
		data.Set("stdout", string(res.Stdout))
		data.Set("stderr", string(res.Stderr))
		if !c.JSON {
			// Passthrough: the CLI's output goes out unchanged.
			c.Stdout.Write(res.Stdout)
			c.Stderr.Write(res.Stderr)
		}
		if res.ExitCode != 0 {
			return Result{Data: data}, Failed("%s exited %d", tracker.CLIName(cl.Provider), res.ExitCode)
		}
		return Result{Data: data}, nil
	}
}

func trSuggest(fs *flag.FlagSet) RunFunc {
	title := fs.String("title", "", "issue title")
	bodyFile := fs.String("body-file", "", "issue body: a path, or - for stdin")
	upstream := fs.String("upstream-repo", "", "owner/repo (default $ROTA_UPSTREAM_REPO, else l4ci/rota)")
	confirm := confirmFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		conf, err := confirm()
		if err != nil {
			return Result{}, err
		}
		if *title == "" {
			return Result{}, Usage("--title is required")
		}
		if *bodyFile == "" {
			return Result{}, Usage("--body-file is required")
		}
		raw, err := readBodyInput(c, "body-file", *bodyFile, ExitUsage)
		if err != nil {
			return Result{}, err
		}
		// The old helper read the body with $(cat), which drops trailing newlines.
		body := strings.TrimRight(string(raw), "\n")
		repo := *upstream
		if repo == "" {
			repo = upstreamRepoName(c)
		}
		manual := "file it by hand at https://github.com/" + repo + "/issues/new"
		if res, err := clearGate(c, gate.PublicFiling, repo+": "+*title, conf, nil, nil); err != nil {
			return res, err
		}

		ctx := c.Context()
		cl, err := upstreamCLI(c, manual)
		if err != nil {
			return Result{}, err
		}
		r, err := cl.Run(ctx, []string{"issue", "create", "-R", repo, "-t", *title, "-F", "-"}, strings.NewReader(body))
		if err != nil {
			return Result{}, trackerErr(err).WithHint(manual)
		}
		if r.ExitCode != 0 {
			return Result{}, Unavailable("gh issue create failed: %s", strings.TrimSpace(string(r.Stderr))).WithHint(manual)
		}
		url := strings.TrimRight(string(r.Stdout), "\n")
		number, err := strconv.Atoi(url[strings.LastIndex(url, "/")+1:])
		if err != nil {
			return Result{}, Unavailable("gh issue create printed no issue URL: %q", url)
		}
		data := jsonx.NewObject()
		data.Set("url", url)
		data.Set("number", number)
		data.Set("upstreamRepo", repo)
		data.Set("changed", true)
		return Result{Data: data, Text: url}, nil
	}
}

// upstreamCLI is an authenticated gh for the rota repo's issues. manual is the
// hint when it is not available.
func upstreamCLI(c *Ctx, manual string) (*tracker.CLI, error) {
	ctx := c.Context()
	s, err := trackerSettings(c)
	if err != nil {
		return nil, trackerErr(err).WithHint(manual)
	}
	cl, err := tracker.NewCLI(ctx, s, "github", "", c.deps().trackerOptions(uncachedReads("the upstream CLI files and edits rota issues, so a read after a write must see the write"))...)
	if err != nil {
		return nil, trackerErr(err).WithHint(manual)
	}
	if err := cl.CheckAuth(ctx); err != nil {
		return nil, Unavailable("gh is not available or not authenticated").WithHint(manual)
	}
	return cl, nil
}

// upstreamRepoName is where rota's own bug reports and suggestions go:
// $ROTA_UPSTREAM_REPO, else l4ci/rota.
func upstreamRepoName(c *Ctx) string {
	if repo := c.deps().Getenv("ROTA_UPSTREAM_REPO"); repo != "" {
		return repo
	}
	return "l4ci/rota"
}

// originProvider is the detect callback of config.FillDetect and
// config.MigrateSource: "github" or "gitlab" from dir's origin remote, "" when
// there is none or it names neither. An umbrella has no origin of its own: its
// answer is the provider every registered sub-repo agrees on, "" when they
// differ: "forge", the issues.source that leaves each sub-repo to its own forge.
// A sub-repo with no recognizable origin leaves the answer undetermined (""). The executor comes
// from TrackerOptions, so a test swaps it like every other forge read.
func (d *Deps) originProvider(ctx context.Context, dir string) func() string {
	return func() string {
		cl := &tracker.CLI{}
		for _, o := range d.trackerOptions(noForgeReads) {
			o(cl)
		}
		of := func(dir string) string {
			p := tracker.ProviderFromURL(tracker.OriginURL(ctx, dir, cl.Git))
			if p == tracker.ProviderUnknown {
				return ""
			}
			return p
		}
		subs := repos.Load(dir)
		if len(subs) == 0 {
			return of(dir)
		}
		agreed, mixed := "", false
		for _, r := range subs {
			p := of(r.Path)
			if p == "" {
				return ""
			}
			if agreed != "" && p != agreed {
				mixed = true
			}
			agreed = p
		}
		if mixed {
			return config.SourceForge
		}
		return agreed
	}
}
