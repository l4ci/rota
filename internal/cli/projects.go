package cli

import (
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/projects"
)

// projectsCommand is `rota projects` (#24): the machine-wide registry that
// `rota init` fills. Listing is read-only; `cleanup` prunes stale entries. Both
// run without a project root.
func projectsCommand() *Command {
	return &Command{Name: "projects", Fence: fenceAllowed, Summary: "list the rota projects registered on this machine", Verb: noFlags(runProjects), Subs: []*Command{
		{Name: "cleanup", Fence: fenceAllowed, Summary: "drop temporary projects and entries whose directory is gone or no longer holds .rota/", Verb: noFlags(runProjectsCleanup)},
		{Name: "remove", Fence: fenceAllowed, Summary: "drop one registry entry by directory; the directory itself stays", Verb: noFlags(runProjectsRemove)},
	}}
}

// runProjectsCleanup deletes at once, no preview: the entries are a cache of
// `rota init` runs and the next init puts a live non-temporary one back.
func runProjectsCleanup(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	env := c.deps().projectsEnv()
	gone, err := projects.Cleanup(env)
	if err != nil {
		return Result{}, err
	}
	rows := []any{}
	var lines []string
	for _, p := range gone {
		reason := "stale"
		line := fmt.Sprintf("removed\t%s\t%s", p.Name, p.Path)
		if p.Temporary {
			reason = "temporary"
			line += "\t(temporary)"
		}
		rows = append(rows, jsonx.Obj("name", p.Name, "path", p.Path, "lastSeen", p.LastSeen, "reason", reason))
		lines = append(lines, line)
	}
	if len(gone) == 0 {
		lines = append(lines, "noop: no stale or temporary projects")
	}
	data := jsonx.NewObject()
	data.Set("removed", rows)
	data.Set("changed", len(gone) > 0)
	return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
}

// runProjectsRemove drops the one entry for <dir>. Like cleanup it deletes at
// once and answers `changed`; a directory that is not registered is a noop.
func runProjectsRemove(c *Ctx, args []string) (Result, error) {
	if len(args) != 1 {
		return Result{}, Usage("projects remove takes one directory").WithHint("run: rota projects remove <dir>")
	}
	gone, err := projects.Remove(c.deps().projectsEnv(), args[0])
	if err != nil {
		return Result{}, err
	}
	rows := []any{}
	var lines []string
	for _, p := range gone {
		rows = append(rows, jsonx.Obj("name", p.Name, "path", p.Path, "lastSeen", p.LastSeen))
		lines = append(lines, fmt.Sprintf("removed\t%s\t%s", p.Name, p.Path))
	}
	if len(gone) == 0 {
		lines = append(lines, "noop: not registered: "+args[0])
	}
	data := jsonx.NewObject()
	data.Set("removed", rows)
	data.Set("changed", len(gone) > 0)
	return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
}

func runProjects(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	ps, err := projects.List(c.deps().projectsEnv())
	if err != nil {
		return Result{}, err
	}
	rows := []any{}
	var lines []string
	for _, p := range ps {
		rows = append(rows, jsonx.Obj("name", p.Name, "path", p.Path, "lastSeen", p.LastSeen, "missing", p.Missing))
		line := fmt.Sprintf("%s\t%s", p.Name, p.Path)
		if p.Missing {
			line += "\t(missing)"
		}
		lines = append(lines, line)
	}
	if len(ps) == 0 {
		lines = append(lines, "no projects registered: run rota init in a project")
	}
	dir, _ := cfgdir.StateDir(c.deps().projectsEnv())
	data := jsonx.NewObject()
	data.Set("dir", dir)
	data.Set("projects", rows)
	return Result{Data: data, Text: strings.Join(lines, "\n")}, nil
}
