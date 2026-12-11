package cli

import (
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/itembody"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/pystr"
)

// The issue-mode workflow verbs: `rota item show|claim|release|state` and
// `rota item note add|show|rm`. The file backend answers claim, release and state
// with a successful no-op (changed false; status.json is its lock); it has no
// ItemTracker, so show and the notes are refused as issue-only (exit 4, backend).

// itemFlow opens the backlog and resolves ref to its canonical ID and type.
func itemFlow(c *Ctx, ref string) (backlog.Backend, backlog.Workflow, string, string, error) {
	be, id, typ, err := itemOpen(c, ref)
	if err != nil {
		return nil, nil, "", "", err
	}
	return be, be, id, typ, nil
}

// itemTrack is itemFlow for the verbs that read the item back from its
// tracker (status, notes). File mode has no ItemTracker: what and hint name the
// verb in the issue-only refusal (exit 4, backend).
func itemTrack(c *Ctx, ref, what, hint string) (backlog.Backend, backlog.ItemTracker, string, string, error) {
	return itemTrackOn(scopedBacklog(c), ref, what, hint)
}

// itemTrackOn is itemTrack on the backlog open yields.
func itemTrackOn(open backlogOpener, ref, what, hint string) (backlog.Backend, backlog.ItemTracker, string, string, error) {
	be, id, typ, err := itemOpenOn(open, ref)
	if err != nil {
		return nil, nil, "", "", err
	}
	it, err := backlog.ItemTrackerOf(be, what, hint)
	if err != nil {
		return nil, nil, "", "", err
	}
	return be, it, id, typ, nil
}

func itemOpen(c *Ctx, ref string) (backlog.Backend, string, string, error) {
	return itemOpenOn(scopedBacklog(c), ref)
}

// scopedBacklog opens the backlog for an item verb, after backlogScope's checks.
func scopedBacklog(c *Ctx) backlogOpener {
	return func() (backlog.Backend, error) {
		root, err := backlogScope(c)
		if err != nil {
			return nil, err
		}
		return openBacklog(c, root, false, "")
	}
}

// itemOpenOn resolves ref on the backlog open yields.
func itemOpenOn(open backlogOpener, ref string) (backlog.Backend, string, string, error) {
	be, err := open()
	if err != nil {
		return nil, "", "", err
	}
	id, typ, err := resolveItem(be, ref)
	if err != nil {
		return nil, "", "", err
	}
	return be, id, typ, nil
}

// ---- item show ------------------------------------------------------------

func itemShow(fs *flag.FlagSet) RunFunc {
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item show takes one item ID"); err != nil {
			return Result{}, err
		}
		be, wf, _, _, err := itemTrack(c, args[0], "item show", backlog.FileShowHint)
		if err != nil {
			return backlogFail(err)
		}
		st, err := wf.Status(args[0])
		if err != nil {
			return backlogFail(err)
		}
		comments := []any{}
		var rows []string
		for _, r := range st.Comments {
			comments = append(comments, jsonx.Obj("who", r.Who, "kind", r.Kind, "text", r.Text))
			rows = append(rows, commentRow(r)...)
		}
		assignees := []any{}
		for _, a := range st.Assignees {
			assignees = append(assignees, a)
		}
		notes := []any{}
		for _, n := range st.Notes {
			notes = append(notes, n)
		}
		cover, _, err := acceptanceCoverage(c, be, wf, args[0], st)
		if err != nil {
			return backlogFail(err)
		}
		tryIt, tryErr := tryItData(st.Body)
		data := jsonx.Obj("id", st.ID, "type", st.Type, "title", st.Title, "status", st.Status,
			"state", nullIfEmpty(st.State), "claimedBy", nullIfEmpty(st.Claim), "assignees", assignees,
			"milestone", nullIfEmpty(st.Milestone), "notes", notes, "acceptance", acceptanceData(cover),
			"tryIt", tryIt.steps, "tryItError", nullIfEmpty(tryErr), "comments", comments)
		word := map[string]string{"B": "bug", "F": "feature", "T": "task"}[st.Type]
		lines := []string{
			fmt.Sprintf("[%s] %s", spellID(st.Type, st.ID), st.Title),
			"type: " + word,
			"status: " + st.Status,
			"state: " + noneIfEmpty(st.State),
			"claimed by: " + noneIfEmpty(st.Claim),
			"assignee: " + noneIfEmpty(strings.Join(st.Assignees, ", ")),
			"milestone: " + noneIfEmpty(st.Milestone),
			"notes: " + noneIfEmpty(strings.Join(st.Notes, ", ")),
			fmt.Sprintf("comments: %d", len(st.Comments)),
		}
		lines = append(lines, acceptanceLines(cover)...)
		switch {
		case tryErr != "":
			lines = append(lines, "try it: malformed: "+tryErr)
		case tryIt.present:
			lines = append(lines, fmt.Sprintf("try it: %d step(s)", len(tryIt.steps)))
		}
		return Result{Data: data, Text: strings.Join(append(lines, rows...), "\n")}, nil
	}
}

// tryItView is an item body's Try it section as show reports it.
type tryItView struct {
	steps   []any // {run, expect, line} objects; never nil
	present bool  // the body has a Try it section
}

// tryItData parses body's Try it section; errText is the parse error, "" when
// there is none.
func tryItData(body string) (v tryItView, errText string) {
	v.steps = []any{}
	steps, ok, err := itembody.ParseTryIt(body)
	v.present = ok
	if err != nil {
		return v, err.Error()
	}
	for _, st := range steps {
		expect := []any{}
		for _, e := range st.Expect {
			expect = append(expect, e)
		}
		v.steps = append(v.steps, jsonx.Obj("run", st.Run, "expect", expect, "line", st.Line))
	}
	return v, ""
}

// spellID is the bullet spelling of an item: "F12", and "repo:F12" for the
// umbrella ID "repo:12".
func spellID(typ, id string) string {
	if repo, n, ok := strings.Cut(id, ":"); ok {
		return repo + ":" + typ + n
	}
	return typ + id
}

// nullIfEmpty is s, or JSON null when it is empty.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func noneIfEmpty(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// commentRow is `- <who> · <kind> · <first line>` with the continuation
// lines indented (format_comment_rows).
func commentRow(r backlog.Comment) []string {
	first, rest, multi := strings.Cut(r.Text, "\n")
	who := r.Who
	if who == "" {
		who = "?"
	}
	out := []string{fmt.Sprintf("- %s · %s · %s", who, r.Kind, first)}
	if multi {
		for _, l := range strings.Split(rest, "\n") {
			if pystr.Strip(l) != "" {
				out = append(out, "  "+l)
			} else {
				out = append(out, "")
			}
		}
	}
	return out
}

// ---- item claim / release / state -----------------------------------------

// checkClaimID validates an ID and names the flag that supplied it.
func checkClaimID(flagName, as string) error {
	if as == "" || strings.Contains(as, "-->") || strings.IndexFunc(as, pystr.IsSpace) >= 0 {
		return Usage("--%s must be a claim ID: non-empty, no whitespace, no -->", flagName)
	}
	return nil
}

func itemClaim(fs *flag.FlagSet) RunFunc {
	as := fs.String("as", "", "claim ID")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item claim takes one item ID"); err != nil {
			return Result{}, err
		}
		if err := checkClaimID("as", *as); err != nil {
			return Result{}, err
		}
		be, wf, id, typ, err := itemFlow(c, args[0])
		if err != nil {
			return backlogFail(err)
		}
		won, holder, err := wf.Claim(args[0], *as)
		if err != nil {
			return backlogFail(err)
		}
		if !won {
			// The loser posted its claim and then its release on the issue, so
			// it did change state on the way to the refusal (contract: changed true).
			return Result{Data: jsonx.Obj("blockedBy", blockedby.Claimed, "changed", true)},
				Refused("%s is claimed by %s", id, holder)
		}
		issue := be.Capabilities().ClaimWrites
		res := Result{Data: jsonx.Obj("id", id, "type", typ, "claimId", *as, "changed", issue)}
		if issue {
			res.Text = fmt.Sprintf("claimed %s as %s", id, *as)
		}
		return res, nil
	}
}

func itemRelease(fs *flag.FlagSet) RunFunc {
	as := fs.String("as", "", "claim ID")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item release takes one item ID"); err != nil {
			return Result{}, err
		}
		if err := checkClaimID("as", *as); err != nil {
			return Result{}, err
		}
		be, wf, id, typ, err := itemFlow(c, args[0])
		if err != nil {
			return backlogFail(err)
		}
		release := wf.Release
		if hr, ok := wf.(backlog.HandReleaser); ok {
			release = hr.ReleaseByHand
		}
		changed, err := release(args[0], *as)
		if err != nil {
			return backlogFail(err)
		}
		var reason any // null when released or when the backend keeps no claims
		text := fmt.Sprintf("released %s as %s", id, *as)
		if !changed {
			text = ""
			if it, ok := backlog.ItemTrackerFor(be); ok {
				if st, err := it.Status(args[0]); err != nil {
					c.Warn("release reason for %s: %v", id, err)
				} else {
					held := "none"
					if len(st.Claims) > 0 {
						held = strings.Join(st.Claims, ", ")
					}
					reason = fmt.Sprintf("%s holds no open claim on %s and no orphaned claim label (open claims: %s)", *as, id, held)
					text = "not released: " + reason.(string)
				}
			}
		}
		return Result{Data: jsonx.Obj("id", id, "type", typ, "claimId", *as, "changed", changed, "reason", reason), Text: text}, nil
	}
}

func itemState(fs *flag.FlagSet) RunFunc {
	to := fs.String("to", "", strings.Join(backlog.States, "|"))
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item state takes one item ID"); err != nil {
			return Result{}, err
		}
		if !slices.Contains(backlog.States, *to) {
			return Result{}, Usage("--to must be %s", strings.Join(backlog.States, "|"))
		}
		_, wf, id, typ, err := itemFlow(c, args[0])
		if err != nil {
			return backlogFail(err)
		}
		changed, err := wf.SetState(args[0], *to)
		if err != nil {
			return backlogFail(err)
		}
		state := nullIfEmpty(*to)
		if *to == "none" {
			state = nil
		}
		return Result{Data: jsonx.Obj("id", id, "type", typ, "state", state, "changed", changed),
			Text: fmt.Sprintf("%s state: %s", id, *to)}, nil
	}
}

// ---- item note ------------------------------------------------------------

func checkNoteKind(kind string) error {
	if !slices.Contains(backlog.NoteKinds, kind) {
		return Usage("--kind must be %s", strings.Join(backlog.NoteKinds, "|"))
	}
	return nil
}

// checkWritableNoteKind refuses the kinds only a rota verb writes.
func checkWritableNoteKind(kind string) error {
	if slices.Contains(backlog.ReservedNoteKinds, kind) {
		return Usage("the %s note is written by `rota plan pass`; item note add and rm refuse it", kind)
	}
	return nil
}

func itemNoteAdd(fs *flag.FlagSet) RunFunc {
	kind := fs.String("kind", "", strings.Join(backlog.NoteKinds, "|"))
	bodyFile := fs.String("body-file", "", "note text, path or - for stdin")
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item note add takes one item ID"); err != nil {
			return Result{}, err
		}
		if err := checkNoteKind(*kind); err != nil {
			return Result{}, err
		}
		if err := checkWritableNoteKind(*kind); err != nil {
			return Result{}, err
		}
		if *bodyFile == "" {
			return Result{}, Usage("--body-file is required")
		}
		raw, err := readBodyInput(c, "body-file", *bodyFile, ExitResolution)
		if err != nil {
			return Result{}, err
		}
		text := decodeText(raw)
		if pystr.Strip(text) == "" {
			return Result{}, Usage("empty note body")
		}
		_, wf, id, typ, err := itemTrack(c, args[0], "item note add", backlog.FileNoteHint)
		if err != nil {
			return backlogFail(err)
		}
		changed, err := wf.NotePut(args[0], *kind, text)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("id", id, "type", typ, "kind", *kind, "changed", changed),
			Text: fmt.Sprintf("wrote %s note on %s", *kind, id)}, nil
	}
}

func itemNoteShow(fs *flag.FlagSet) RunFunc {
	kind := fs.String("kind", "", strings.Join(backlog.NoteKinds, "|"))
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item note show takes one item ID"); err != nil {
			return Result{}, err
		}
		if err := checkNoteKind(*kind); err != nil {
			return Result{}, err
		}
		_, wf, id, typ, err := itemTrack(c, args[0], "item note show", backlog.FileNoteHint)
		if err != nil {
			return backlogFail(err)
		}
		body, ok, err := wf.NoteGet(args[0], *kind)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("id", id, "type", typ, "kind", *kind, "exists", ok, "body", body), Text: body}, nil
	}
}

func itemNoteRm(fs *flag.FlagSet) RunFunc {
	kind := fs.String("kind", "", strings.Join(backlog.NoteKinds, "|"))
	return func(c *Ctx, args []string) (Result, error) {
		if err := argCount(args, 1, 1, "item note rm takes one item ID"); err != nil {
			return Result{}, err
		}
		if err := checkNoteKind(*kind); err != nil {
			return Result{}, err
		}
		if err := checkWritableNoteKind(*kind); err != nil {
			return Result{}, err
		}
		_, wf, id, typ, err := itemTrack(c, args[0], "item note rm", backlog.FileNoteHint)
		if err != nil {
			return backlogFail(err)
		}
		changed, err := wf.NoteRm(args[0], *kind)
		if err != nil {
			return backlogFail(err)
		}
		return Result{Data: jsonx.Obj("id", id, "type", typ, "kind", *kind, "changed", changed),
			Text: fmt.Sprintf("removed %s note on %s", *kind, id)}, nil
	}
}
