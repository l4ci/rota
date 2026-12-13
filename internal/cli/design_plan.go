package cli

import (
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/itemid"
	"strings"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/design"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/jsonx"
	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/pystr"
)

// Glue for the design and plan groups. Add, show, put and rm run on
// whichever store the backend gives them (artifact_stores.go); list, amend and the
// plan checks work on the files and refuse when issues.source is a tracker.

func designPlanCommands() []*Command {
	return []*Command{
		{Name: "design", Summary: "per-item design documents", Subs: []*Command{
			{Name: "add", Fence: fenceAllowed, Summary: "create a design stub", Verb: designAdd},
			{Name: "list", Fence: fenceAllowed, Summary: "list designs", Verb: noFlags(runDesignList)},
			{Name: "show", Fence: fenceAllowed, Summary: "print a design", Verb: noFlags(runDesignShow)},
			{Name: "put", Fence: fenceAllowed, Summary: "replace a design's text", Verb: designPut},
			{Name: "rm", Fence: fenceAllowed, Summary: "delete a design", Verb: noFlags(runDesignRm)},
			{Name: "amend", Fence: fenceAllowed, Summary: "amend one section of a design", Verb: designAmend},
		}},
		{Name: "plan", Summary: "milestone and item plans", Subs: []*Command{
			{Name: "add", Fence: fenceAllowed, Summary: "create a plan stub", Verb: planAdd},
			{Name: "list", Fence: fenceAllowed, Summary: "list plans", Verb: planList},
			{Name: "show", Fence: fenceAllowed, Summary: "print a plan", Verb: noFlags(runPlanShow)},
			{Name: "put", Fence: fenceAllowed, Summary: "replace a plan's text", Verb: planPut},
			{Name: "rm", Fence: fenceAllowed, Summary: "delete a plan", Verb: noFlags(runPlanRm)},
			{Name: "split", Fence: fenceAllowed, Repo: true, Summary: "split a plan task into a child issue", Details: "Usage: rota plan split <key> --task <Tn> [--child <ID>]", Verb: planSplit},
			{Name: "validate-docs", Fence: fenceAllowed, Summary: "check doc-by-path deliverables", Verb: noFlags(runPlanValidateDocs)},
			{Name: "rename-check", Fence: fenceAllowed, Summary: "files that mention a name", Verb: noFlags(runPlanRenameCheck)},
			{Name: "pass", Fence: fenceAllowed, Summary: "mark an acceptance criterion met by a proof row", Verb: planPass},
			{Name: "check", Fence: fenceAllowed, Summary: "every criterion has a task, every task a verify", Details: "Criteria are the `- [ ]` lines under `## Acceptance` in the issue body.\nTask shape: " + planTaskShape + ".", Verb: noFlags(runPlanCheck)},
			{Name: "uncertain", Fence: fenceAllowed, Summary: "uncertainty pre-flight for an item", Verb: noFlags(runPlanUncertain)},
		}},
	}
}

// fileRoot returns the project root for a file-only verb. Under issue mode
// the verb is under the wrong backend: a mutating verb exits 4, a read-only
// one exits 1 (the conventions forbid 4 there), both with the failure data
// {"blockedBy": "backend", "changed": false}.
func fileRoot(c *Ctx, readOnly bool) (string, Result, error) {
	root, err := c.Root()
	if err != nil {
		return "", Result{}, err
	}
	issue, err := c.issueBackend(root)
	if err != nil {
		return "", Result{}, err
	}
	if !issue {
		return root, Result{}, nil
	}
	msg := fmt.Sprintf("%s works on the file backend only (issues.source is a tracker)", c.Path)
	if readOnly {
		// A read-only verb exits 1 here (the conventions forbid 4), with the same data.
		return "", Result{Data: blockedData(nil, blockedby.Backend)}, Failed("%s", msg)
	}
	res, err := blockedRefusal(nil, blockedby.Backend, msg, "")
	return "", res, err
}

func bodyFlag(fs *flag.FlagSet) *string {
	return fs.String("body-file", "", "file holding the new text (`-` for stdin)")
}

func readBody(c *Ctx, file string) (string, error) {
	if file == "" {
		return "", Usage("--body-file is required")
	}
	b, err := readBodyInput(c, "body-file", file, ExitUsage)
	if err != nil {
		return "", err
	}
	// Raw bytes, no newline normalisation; each invalid UTF-8 byte becomes U+FFFD.
	return string([]rune(string(b))), nil
}

// readPutBody is readBody for a verb that replaces a stored document: a blank
// body is a Usage error, as with the item verbs, so an empty pipe never erases it.
func readPutBody(c *Ctx, file string) (string, error) {
	text, err := readBody(c, file)
	if err != nil {
		return "", err
	}
	if pystr.Strip(text) == "" {
		return "", Usage("empty body")
	}
	return text, nil
}

func idData(id string, changed any) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("id", id)
	d.Set("type", itemid.ItemType(idOr(id)))
	if changed != nil {
		d.Set("changed", changed)
	}
	return d
}

func idOr(id string) string {
	if id == "" {
		return "?"
	}
	return id
}

// ---- design

func designAdd(fs *flag.FlagSet) RunFunc {
	title := fs.String("title", "", "design title")
	return func(c *Ctx, args []string) (Result, error) {
		id, err := oneArg(args, "item ID")
		if err != nil {
			return Result{}, err
		}
		if *title == "" {
			return Result{}, Usage("--title is required")
		}
		st, w, err := openDesign(c, id)
		if err != nil {
			return Result{}, err
		}
		if err := design.Add(st, id, *title, c.deps().Today); err != nil {
			return failAny(err)
		}
		return Result{Data: typedData(w.ID, w.Type, true), Text: w.ID}, nil
	}
}

// refusal is the exit-4 failure data: {"blockedBy": "exists", "changed": false}.
func refusal(err error) any {
	if ae, ok := err.(*exitcode.Error); ok && ae.Exit == exitcode.ExitRefused {
		return blockedData(nil, blockedby.Exists)
	}
	return nil
}

func runDesignList(c *Ctx, args []string) (Result, error) {
	if err := noArgs(args); err != nil {
		return Result{}, err
	}
	root, res, err := fileRoot(c, true)
	if err != nil {
		return res, err
	}
	list, err := design.Files(root).List()
	if err != nil {
		return Result{}, err
	}
	rows, text := []any{}, ""
	for _, e := range list {
		o := jsonx.NewObject()
		o.Set("id", e.ID)
		o.Set("title", e.Title)
		o.Set("status", e.Status)
		o.Set("created", e.Created)
		rows = append(rows, o)
		text += e.ID + "\t" + e.Status + "\t" + e.Title + "\n"
	}
	d := jsonx.NewObject()
	d.Set("designs", rows)
	return Result{Data: d, Text: text}, nil
}

func runDesignShow(c *Ctx, args []string) (Result, error) {
	id, err := oneArg(args, "item ID")
	if err != nil {
		return Result{}, err
	}
	st, w, err := openDesign(c, id)
	if err != nil {
		return Result{}, err
	}
	body, err := design.Show(st, id)
	if err != nil {
		return failAny(err)
	}
	d := typedData(w.ID, w.Type, nil)
	d.Set("body", body)
	return Result{Data: d, Text: body}, nil
}

func designPut(fs *flag.FlagSet) RunFunc {
	file := bodyFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		id, err := oneArg(args, "item ID")
		if err != nil {
			return Result{}, err
		}
		st, w, err := openDesign(c, id)
		if err != nil {
			return Result{}, err
		}
		if err := st.CheckID(id); err != nil {
			return failAny(err)
		}
		text, err := readPutBody(c, *file)
		if err != nil {
			return Result{}, err
		}
		changed, err := design.Put(st, id, text)
		if err != nil {
			return failAny(err)
		}
		return Result{Data: typedData(w.ID, w.Type, changed), Text: w.ID}, nil
	}
}

func runDesignRm(c *Ctx, args []string) (Result, error) {
	id, err := oneArg(args, "item ID")
	if err != nil {
		return Result{}, err
	}
	st, w, err := openDesign(c, id)
	if err != nil {
		return Result{}, err
	}
	if err := design.Rm(st, id); err != nil {
		return failAny(err)
	}
	return Result{Data: typedData(w.ID, w.Type, true), Text: w.ID}, nil
}

func designAmend(fs *flag.FlagSet) RunFunc {
	heading := fs.String("section", "", "heading to amend (without ##)")
	mode := fs.String("mode", "", "append or replace")
	file := bodyFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		id, err := oneArg(args, "item ID")
		if err != nil {
			return Result{}, err
		}
		root, res, err := fileRoot(c, false) // mutating, file-only
		if err != nil {
			return res, err
		}
		if *heading == "" {
			return Result{}, Usage("--section is required")
		}
		if *mode != "append" && *mode != "replace" {
			return Result{}, Usage("--mode must be append or replace")
		}
		st := design.Files(root)
		if err := st.CheckID(id); err != nil {
			return Result{}, err
		}
		text, err := readBody(c, *file)
		if err != nil {
			return Result{}, err
		}
		changed, err := design.Amend(st, id, *heading, *mode, text)
		if err != nil {
			return Result{}, err
		}
		d := idData(id, nil)
		d.Set("section", *heading)
		d.Set("mode", *mode)
		d.Set("changed", changed)
		return Result{Data: d, Text: id}, nil
	}
}

// ---- plan

func planAdd(fs *flag.FlagSet) RunFunc {
	title := fs.String("title", "", "plan title")
	designID := fs.String("design", "", "design item ID to link")
	repos := fs.String("repos", "", "comma list of sub-repos")
	milestone := fs.String("milestone", "", "milestone for a minted slice key")
	slice := fs.Bool("slice", false, "mint the next S<NN> key for --milestone")
	return func(c *Ctx, args []string) (Result, error) {
		if len(args) > 1 {
			return Result{}, Usage("expected one plan key, got %d arguments", len(args))
		}
		o := plan.AddOpts{Milestone: *milestone, Slice: *slice, Title: *title, Design: *designID, Repos: *repos}
		if len(args) == 1 {
			o.Key = args[0]
		}
		root, st, err := openPlans(c)
		if err != nil {
			return Result{}, err
		}
		key, kind, err := plan.Add(root, st, o, c.deps().Today)
		if err != nil {
			return failAny(err)
		}
		d := jsonx.NewObject()
		d.Set("key", key)
		d.Set("unitKind", kind)
		d.Set("changed", true)
		return Result{Data: d, Text: key}, nil
	}
}

func planList(fs *flag.FlagSet) RunFunc {
	milestone := fs.String("milestone", "", "only this milestone's plans")
	return func(c *Ctx, args []string) (Result, error) {
		if err := noArgs(args); err != nil {
			return Result{}, err
		}
		if *milestone != "" && !ms.ValidID(*milestone) {
			return Result{}, Usage("--milestone must look like M01, got %q", *milestone)
		}
		_, st, err := openPlans(c)
		if err != nil {
			return Result{}, err
		}
		list, err := st.List(*milestone)
		if err != nil {
			return failAny(err)
		}
		return planListResult(list), nil
	}
}

// planListResult is plan list's answer for either mode.
func planListResult(list []plan.Entry) Result {
	rows, text := []any{}, ""
	for _, e := range list {
		o := jsonx.NewObject()
		o.Set("key", e.Key)
		o.Set("milestone", e.Milestone)
		o.Set("unit", e.Unit)
		o.Set("unitKind", e.UnitKind)
		o.Set("title", e.Title)
		o.Set("status", e.Status)
		o.Set("created", e.Created)
		repos := make([]any, len(e.Repos))
		for i, r := range e.Repos {
			repos[i] = r
		}
		o.Set("repos", repos)
		rows = append(rows, o)
		text += e.Key + "\t" + e.Status + "\t" + e.Title + "\n"
	}
	d := jsonx.NewObject()
	d.Set("plans", rows)
	return Result{Data: d, Text: text}
}

func keyData(key string, changed any) *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("key", key)
	if changed != nil {
		d.Set("changed", changed)
	}
	return d
}

func runPlanShow(c *Ctx, args []string) (Result, error) {
	key, err := oneArg(args, "plan key")
	if err != nil {
		return Result{}, err
	}
	_, st, err := openPlans(c)
	if err != nil {
		return Result{}, err
	}
	body, err := plan.Show(st, key)
	if err != nil {
		return failAny(err)
	}
	d := keyData(key, nil)
	d.Set("body", body)
	return Result{Data: d, Text: body}, nil
}

func planPut(fs *flag.FlagSet) RunFunc {
	file := bodyFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		key, err := oneArg(args, "plan key")
		if err != nil {
			return Result{}, err
		}
		_, st, err := openPlans(c)
		if err != nil {
			return Result{}, err
		}
		if _, err := st.Resolve(key); err != nil {
			return failAny(err)
		}
		text, err := readPutBody(c, *file)
		if err != nil {
			return Result{}, err
		}
		changed, err := plan.Put(st, key, text)
		if err != nil {
			return failAny(err)
		}
		return Result{Data: keyData(key, changed), Text: key}, nil
	}
}

func runPlanRm(c *Ctx, args []string) (Result, error) {
	key, err := oneArg(args, "plan key")
	if err != nil {
		return Result{}, err
	}
	_, st, err := openPlans(c)
	if err != nil {
		return Result{}, err
	}
	if err := plan.Rm(st, key); err != nil {
		return failAny(err)
	}
	return Result{Data: keyData(key, true), Text: key}, nil
}

func runPlanValidateDocs(c *Ctx, args []string) (Result, error) {
	key, err := oneArg(args, "plan key")
	if err != nil {
		return Result{}, err
	}
	root, res, err := fileRoot(c, true)
	if err != nil {
		return res, err
	}
	ms, text, err := plan.ValidateDocs(root, key)
	if err != nil {
		return Result{}, err
	}
	rows := []any{}
	for _, m := range ms {
		o := jsonx.NewObject()
		o.Set("path", m.Path)
		if m.TargetRepo != "" {
			o.Set("targetRepo", m.TargetRepo)
		}
		o.Set("issue", m.Issue)
		if m.Suggestion != "" {
			o.Set("suggestion", m.Suggestion)
		}
		rows = append(rows, o)
	}
	d := keyData(key, nil)
	d.Set("valid", len(ms) == 0)
	d.Set("mismatches", rows)
	return Result{Data: d, Text: text}, nil
}

func runPlanRenameCheck(c *Ctx, args []string) (Result, error) {
	if len(args) == 0 {
		return Result{}, Usage("missing <old> name")
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return Result{}, err
	}
	files := plan.RenameCheck(cwd, args[0], args[1:])
	rows := make([]any, len(files))
	for i, f := range files {
		rows[i] = f
	}
	d := jsonx.NewObject()
	d.Set("files", rows)
	return Result{Data: d, Text: strings.Join(files, "\n")}, nil
}
