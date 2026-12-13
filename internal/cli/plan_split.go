package cli

import (
	"flag"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/artifact"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/section"
	"github.com/l4ci/rota/internal/strutil"
)

func planSplit(fs *flag.FlagSet) RunFunc {
	task := fs.String("task", "", "plan task to split, for example T1")
	child := fs.String("child", "", "existing split child to adopt after a failed parent update")
	return func(c *Ctx, args []string) (Result, error) {
		key, err := oneArg(args, "parent plan key")
		if err != nil {
			return Result{}, err
		}
		ref, err := planSplitRef(key)
		if err != nil {
			return Result{}, err
		}
		if !plan.ValidTaskID(*task) {
			return Result{}, Usage("--task must look like T1, got %q", *task)
		}
		adopt := ""
		if *child != "" {
			parsed, err := plan.SplitChildID(*child)
			if err != nil {
				return Result{}, Usage("--child must name an issue")
			}
			adopt = parsed
		}
		root, issue, err := modeRoot(c)
		if err != nil {
			return Result{}, err
		}
		if !issue {
			return blockedRefusal(nil, blockedby.Backend, "plan split needs the issue backend", "")
		}
		be, wf, id, parentType, err := itemTrack(c, ref, "plan split", backlog.FileNoteHint)
		if err != nil {
			return backlogFail(err)
		}
		dw, ok := be.(backlog.DetailWriter)
		if !ok {
			return Result{}, Refused("backend cannot record the split on the parent")
		}
		var childID, childLink string
		childType := parentType
		created := false
		changed, err := artifact.UpdateNote(itemNoteLockDir(c, root), id, "plan", func() (artifact.Notes, error) {
			c.deps().freshReads()
			return wf, nil
		}, func(old string, found bool) (string, bool, error) {
			parent, err := be.Get(id)
			if err != nil {
				return "", false, err
			}
			if parent.Closed || !parent.HasLabel(labels.PartialSlice) {
				return "", false, Refused("plan split needs an open parent labelled partial-slice")
			}
			childType = parent.Type
			if !found {
				return "", false, Resolution("plan note for %s not found", id)
			}
			body, _, err := be.Detail(id)
			if err != nil {
				return "", false, err
			}
			t, err := plan.TaskForSplit(old, body, *task)
			if err != nil {
				return "", false, err
			}
			source := fmt.Sprintf("Parent: %s\nTask: %s", parent.ID, *task)
			childID = t.Child
			if childID != "" && adopt != "" && adopt != childID {
				return "", false, Refused("%s is already split to %s", *task, childID)
			}
			var childIssue *backlog.Item
			if childID == "" {
				childID = adopt
			}
			if childID == "" {
				childID, err = findSplitChild(be, id, source)
				if err != nil {
					return "", false, err
				}
			}
			if childID == "" {
				link := parent.URL
				if link == "" {
					link = parent.IssueKey().Ref()
				}
				text := fmt.Sprintf("## Summary\n\n%s, split from %s. Read the parent issue and its thread for context and decisions. Build only this task.\n\n## Split source\n\n%s\n\n## Task\n\n%s\n\n## Acceptance\n\n%s", t.Title, link, source, t.Text, t.Criteria)
				if boundary := strings.TrimSpace(section.Body(body, "Out of scope")); boundary != "" {
					text += "\n## Out of scope\n\n" + boundary + "\n"
				}
				fields := []backlog.Field{{Name: "Related", Value: parent.Key()}}
				for _, name := range []string{"milestone", "repos", "subsystem"} {
					if value := parent.Fields.Get(name); value != "" {
						fields = append(fields, backlog.Field{Name: strings.ToUpper(name[:1]) + name[1:], Value: value})
					}
				}
				typ, _ := backlog.TypeByLetter(parent.Type)
				result, err := be.Create(backlog.CreateInput{Kind: typ.Kind, Title: t.Title, Fields: fields, HasBody: true, Body: []byte(text)})
				childID = result.ID
				created = childID != ""
				if err != nil {
					return "", false, err
				}
				childIssue, err = be.Get(childID)
				if err != nil {
					return "", false, err
				}
			} else {
				childIssue, err = be.Get(childID)
				if err != nil {
					childID = ""
					return "", false, err
				}
				childBody, _, err := be.Detail(childID)
				if err != nil {
					childID = ""
					return "", false, err
				}
				if strings.TrimSpace(section.Body(childBody, "Split source")) != source {
					childID = ""
					return "", false, Refused("--child does not identify this parent's %s split", *task)
				}
				childID = childIssue.ID
			}
			childType = childIssue.Type
			childLink = childIssue.URL
			if childLink == "" {
				childLink = childIssue.IssueKey().Ref()
			}
			if t.Child != "" {
				return old, false, nil
			}
			return t.Delegate(old, childID, childLink), true, nil
		})
		data := jsonx.Obj("id", childID, "type", childType, "parent", id, "task", *task, "changed", created || changed)
		if err != nil {
			return splitFailure(data, err, childID, id, *task)
		}
		// The plan is already safe for the parent's worker. Repeating the verb
		// repairs this body record if a tracker failure interrupted the last run.
		bodyChanged := false
		err = dw.UpdateDetail(id, func(old string) (string, error) {
			line := fmt.Sprintf("- %s: %s (do not build in this issue).", *task, childLink)
			for _, existing := range strings.Split(section.Body(old, "Split tasks"), "\n") {
				if strings.TrimSpace(existing) == line {
					return old, nil
				}
				if strings.HasPrefix(strings.TrimSpace(existing), "- "+*task+":") {
					return "", Refused("parent already records another split for %s", *task)
				}
			}
			bodyChanged = true
			return section.Append(old, "Split tasks", "\n"+line+"\n"), nil
		})
		if err != nil {
			return splitFailure(data, err, childID, id, *task)
		}
		data.Set("changed", created || changed || bodyChanged)
		return Result{Data: data, Text: strutil.Sanitize(childID, false)}, nil
	}
}

// findSplitChild recovers an interrupted split even when the caller lost the
// error's child ID. Read failures stop creation, and ambiguous sources need an
// explicit choice instead of silently adopting one issue from several.
func findSplitChild(be backlog.Backend, parent, source string) (string, error) {
	items, err := be.List(false)
	if err != nil {
		return "", err
	}
	var matches []string
	for _, item := range items {
		if item.ID == parent || item.Closed {
			continue
		}
		body, _, err := be.Detail(item.ID)
		if err != nil {
			return "", err
		}
		if strings.TrimSpace(section.Body(body, "Split source")) == source {
			matches = append(matches, item.ID)
		}
	}
	if len(matches) > 1 {
		return "", Refused("multiple open children match this parent and task (%s); select one with --child <ID>", strings.Join(matches, ", "))
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	return "", nil
}

func planSplitRef(key string) (string, error) {
	ref, err := passItemRef("plan split", key)
	if err != nil {
		if qualified, qerr := plan.SplitChildID(key); qerr == nil && strings.Contains(qualified, ":") {
			return qualified, nil
		}
	}
	return ref, err
}

// A child already created is recovery data, even when the tracker exits 5.
func splitFailure(data *jsonx.Object, err error, child, parent, task string) (Result, error) {
	_, translated := backlogFail(err)
	e := *asError(translated)
	e.KeepData = true
	if child != "" {
		e.Message += fmt.Sprintf("; child %s exists: finish with rota plan split %s --task %s --child %s", child, parent, task, child)
	}
	return Result{Data: data}, &e
}
