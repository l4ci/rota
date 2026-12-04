package cli

import (
	"errors"
	"flag"
	"strings"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/initproj"
	"github.com/l4ci/rota/internal/jsonx"
)

// seedProject is the base seeding `rota init` does; `init umbrella` runs it
// first (the old init skill always ran hv-bootstrap before hv-umbrella-init)
// and ends with the same finishInit.
func seedProject(root string) error { _, err := initproj.Init(root); return err }

func initUmbrella(fs *flag.FlagSet) RunFunc {
	repos := fs.String("repos", "", "comma-separated sub-repo names to register (empty: none)")
	all := fs.Bool("all", false, "register every immediate git child")
	list := fs.Bool("list", false, "only list the candidates; write nothing")
	force := fs.Bool("force", false, "init even in your home directory")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		reposGiven := false
		fs.Visit(func(f *flag.Flag) { reposGiven = reposGiven || f.Name == "repos" })
		root, err := c.deps().Getwd()
		if err != nil {
			return Result{}, err
		}
		if *list {
			if reposGiven || *all {
				return Result{}, Usage("--list takes neither --repos nor --all")
			}
			l, err := initproj.List(root)
			if err != nil {
				return Result{}, Resolution("%v", unwrapPathErr(err))
			}
			return Result{Data: jsonx.Obj("root", root, "candidates", jsonx.Strings(l.Candidates), "isGitRepo", l.IsGitRepo),
				Text: "candidates: " + listOrNone(l.Candidates)}, nil
		}
		if reposGiven == *all {
			return Result{}, Usage("give exactly one of --repos <csv> or --all")
		}
		if err := refuseHomeInit(c, "init umbrella", *force); err != nil {
			return Result{}, err
		}
		var names []string
		if reposGiven && *repos != "" {
			names = strings.Split(*repos, ",")
		}
		var seed func() error
		if seedBase := c.deps().SeedBase; seedBase != nil {
			seed = func() error { return seedBase(root) }
		}
		res, err := initproj.Umbrella(root, initproj.UmbrellaOptions{All: *all, Names: names}, seed)
		if err != nil {
			if errors.Is(err, initproj.ErrNoCandidates) {
				return Result{}, Resolution("%v", err)
			}
			return Result{}, &Error{Exit: ExitInternal, Message: err.Error()}
		}
		for _, w := range res.Warnings {
			c.Warn("%s", w)
		}
		data := jsonx.Obj("root", root, "created", jsonx.Strings(res.Created), "registered", jsonx.Strings(res.Registered),
			"umbrellaIsGitRepo", res.IsGitRepo, "changed", false)
		return finishInit(c, root, initFinish{
			data: data, lines: []string{"registered: " + listOrNone(res.Registered)}, changed: res.Changed, seedSlots: true,
			afterConfig: func() (string, error) {
				enabled := false
				if len(res.Registered) > 0 {
					if cur, _ := config.Lookup(c.deps().Config(root), config.UmbrellaEnabledKey); cur != true {
						_, err := config.Set(root, config.UmbrellaEnabledKey, "true")
						c.configWritten()
						if err != nil {
							return "", err
						}
						enabled = true
					}
				}
				data.Set("umbrellaEnabled", enabled)
				if !enabled {
					return "", nil
				}
				return "set umbrella.enabled: true", nil
			},
		})
	}
}

func listOrNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}
