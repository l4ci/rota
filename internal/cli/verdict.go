package cli

import (
	"errors"
	"flag"
	"fmt"
	"github.com/l4ci/rota/internal/exitcode"
	"slices"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/debugctr"
	"github.com/l4ci/rota/internal/followup"
	"github.com/l4ci/rota/internal/gate"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/repos"
	"github.com/l4ci/rota/internal/verdict"
	"github.com/l4ci/rota/internal/worker"
)

// verdictCommands is the `rota verdict` group (B2, #55). `rota debug verdict`
// lives in the debug group (debug.go) and shares this file's glue.
func verdictCommands() *Command {
	return &Command{Name: "verdict", Summary: "record typed review, second-opinion and QA verdicts and route on them", Subs: []*Command{
		{Name: "add", Fence: fenceAllowed, Summary: "record a verdict for a branch", Repo: true, Verb: verdictAdd},
		{Name: "post", Fence: fenceAllowed, Summary: "retry posting the latest verdict reports for a branch", Repo: true, Verb: noFlags(verdictPost)},
		{Name: "show", Fence: fenceAllowed, Summary: "latest verdict of each kind for a branch", Repo: true, Verb: noFlags(verdictShow)},
		{Name: "route", Fence: fenceAllowed, Summary: "next step for a consumer of a branch's verdict", Repo: true, Verb: verdictRoute},
	}}
}

// verdictBranch is the branch a verdict verb works on and where its
// records live.
type verdictBranch struct {
	root, key, repo, branch, head string
	// ref is the revision the caller named (the branch, or <remote>/<branch>
	// when a remote prefix was stripped); dir is the checkout git runs in;
	// remote is the stripped prefix, "" when the argument was a bare branch.
	ref, dir, remote string
}

// splitRemote strips a leading `<remote>/` from a branch argument so
// `origin/feat` and `feat` share one record key. A local branch of that
// exact name wins: `origin/feat` stays whole when refs/heads/origin/feat exists.
func splitRemote(c *Ctx, dir, branch string) (bare, remote string, err error) {
	r := c.deps().Repo(dir)
	local, err := r.Verify(c.Context(), "refs/heads/"+branch)
	if err != nil {
		return "", "", gitErr(err)
	}
	if local {
		return branch, "", nil
	}
	out, err := reviewGit(c.Context(), c.deps(), dir, "remote")
	if err != nil {
		return "", "", err
	}
	for _, name := range strings.Fields(out) {
		if rest, ok := strings.CutPrefix(branch, name+"/"); ok && rest != "" {
			return rest, name, nil
		}
	}
	return branch, "", nil
}

func resolveVerdictBranch(c *Ctx, args []string) (verdictBranch, error) {
	t, err := resolveBranch(c, args)
	if err != nil {
		return verdictBranch{}, err
	}
	cwd, err := c.deps().Getwd()
	if err != nil {
		return verdictBranch{}, err
	}
	root, err := findRoot(cwd, true)
	if err != nil {
		return verdictBranch{}, rootError(err)
	}
	bare, remote, err := splitRemote(c, t.Dir, t.Branch)
	if err != nil {
		return verdictBranch{}, err
	}
	v := verdictBranch{root: root, repo: repos.VerdictRepo(c.deps().Git, root, t.Dir, c.Repo), branch: bare, ref: t.Branch, dir: t.Dir, remote: remote}
	v.key = verdict.BranchKey(v.repo, v.branch)
	out, err := verdictHead(c, t.Dir, t.Branch)
	if err != nil {
		return verdictBranch{}, err
	}
	v.head = strings.TrimSpace(out)
	return v, nil
}

// verdictHeadError translates domain refusals and git failures to CLI exits.
func verdictHeadError(err error) error {
	var he *verdict.HeadError
	var ge *git.ExitError
	switch {
	case errors.As(err, &he):
		code := exitcode.ExitRefused
		if he.NotFound {
			code = exitcode.ExitResolution
		}
		return exitcode.Errf(code, "%s", he.Message).WithHint(he.Hint)
	case errors.As(err, &ge):
		msg := strings.TrimSpace(ge.Stderr)
		if msg == "" {
			msg = fmt.Sprintf("exit %d", ge.ExitCode)
		}
		command, _, _ := strings.Cut(ge.Args, " ")
		return Unavailable("git %s failed: %s", command, msg)
	default:
		return gitErr(err)
	}
}

func verdictHead(c *Ctx, dir, ref string) (string, error) {
	head, err := verdict.ResolveHead(shipGitRunner{c, dir}, ref)
	return head, verdictHeadError(err)
}

// verdictBody reads and validates an optional --body-file.
func verdictBody(c *Ctx, file string) (verdict.Body, error) {
	b, readErr, parseErr := readVerdictBody(c, file)
	if readErr != nil {
		return b, readErr
	}
	return b, parseErr
}

// readVerdictBody is verdictBody with the two failures apart: an unreadable
// file is the caller's to fix, a block that reads but does not parse is the
// reviewer's to resend.
func readVerdictBody(c *Ctx, file string) (b verdict.Body, readErr, parseErr error) {
	if file == "" {
		return verdict.Body{Findings: []verdict.Finding{}}, nil, nil
	}
	text, err := readBody(c, file)
	if err != nil {
		return verdict.Body{}, err, nil
	}
	b, parseErr = verdict.ParseBody(text)
	return b, nil, parseErr
}

// sameVerdict is exit 2 when the body names a verdict other than --verdict.
func sameVerdict(b verdict.Body, v string) error {
	if b.Verdict != "" && b.Verdict != v {
		return Usage("the body's verdict %s does not match --verdict %s", b.Verdict, v)
	}
	return nil
}

// checkVerdict is exit 2 unless kind takes v.
func checkVerdict(kind, v string) error {
	if v == "" {
		return Usage("--verdict is required")
	}
	if ok, allowed := verdict.Takes(kind, v); !ok {
		return Usage("--verdict %s is not a %s verdict (expected %s)", v, kind, strings.Join(allowed, ", "))
	}
	return nil
}

// verdictBodySchema is shared by add's help and the generated reviewer brief.
const verdictBodySchema = `Body schema:
One bare JSON object, no Markdown fences or surrounding prose; unknown fields are rejected.
All top-level fields are optional:
  verdict: string, PASS, CONCERNS, FAIL or INFRA-FAIL; must match --verdict when present.
    INFRA-FAIL is accepted only for --kind qa.
  summary: string.
  findings: array of objects; severity and title are required.
    severity: blocker, major, minor or info. title: non-empty string.
    file, detail, fix, patch: optional strings. fix states the expected behaviour;
    patch is a unified diff for a small mechanical fix.
    line: optional integer >= 1 or omitted when unknown (never zero).
    blocking: optional boolean; blocker/major default to true, minor/info default to false.
      An explicit value overrides the default; detail must say why.
  items: array of objects; id and verdict are required.
    id: non-empty string. verdict: PASS, CONCERNS or FAIL.
  declined: array of objects; title is required (non-empty string).
    file, detail: optional strings. line: optional integer >= 1 or omitted.
    Declined entries do not affect the verdict.

Example (replace sample values and remove unused entries):
{
  "verdict": "PASS",
  "summary": "<one line>",
  "findings": [{"severity": "minor", "title": "<what>", "file": "<path>", "line": 1, "detail": "<evidence>", "fix": "<expected behaviour>", "patch": "<unified diff>", "blocking": false}],
  "items": [{"id": "<ID>", "verdict": "PASS"}],
  "declined": [{"title": "<what you could not judge>", "file": "<path>", "line": 1, "detail": "<why not>"}]
}`

func verdictAdd(fs *flag.FlagSet) RunFunc {
	hold := fs.Bool("hold", false, "hold landing with this CONCERNS verdict until a verdict at a new head or explicit release")
	releaseHold := fs.Bool("release-hold", false, "release the branch's landing hold without recording a verdict; takes no other flags")
	kind := fs.String("kind", "", "review-combined (one spec+quality review), review-spec, review-quality, review-cross, review-security, review-perf, review-ux, second-opinion, qa, behaviour or look (the maintainer's approval of an integration branch's looks)")
	v := fs.String("verdict", "", "PASS, CONCERNS or FAIL (qa also INFRA-FAIL; behaviour and look take PASS or FAIL)")
	transcript := fs.String("transcript", "", "path of the run's transcript (behaviour only)")
	fileDeferred := fs.Bool("file-deferred", false, "add each deferred (non-blocking, non-info) finding at or above review.fileDeferred to the one follow-up item for --pr")
	pr := fs.String("pr", "", "the PR the deferred items cite in --related (with --file-deferred)")
	reviewer := fs.String("harness", "", "the reviewer's harness: "+harness.KindList()+" (required for review-cross)")
	model := fs.String("model", "", "the reviewer's model (required for review-cross)")
	sha := fs.String("sha", "", "the reviewed commit: record it, refusing unless it is the head of <git.remote>/<branch>, or the local branch when it is not pushed")
	body := bodyFlag(fs)
	fs.Lookup("body-file").Usage = "JSON file (`-` for stdin); omit for an empty body\n\n" + verdictBodySchema
	return func(c *Ctx, args []string) (Result, error) {
		if *hold || *releaseHold {
			if c.WorkerSlot() != "" {
				return workerRefusal("landing holds are the orchestrator's decision: a worker slot cannot set or release one", "")
			}
		}
		if *releaseHold {
			var other bool
			fs.Visit(func(f *flag.Flag) {
				if f.Name != "release-hold" && globalFlags.Lookup(f.Name) == nil {
					other = true
				}
			})
			if other {
				return Result{}, Usage("--release-hold takes only a branch, with no other verdict flags")
			}
			t, err := resolveStoredVerdictBranch(c, args)
			if err != nil {
				return Result{}, err
			}
			changed, err := verdict.ReleaseHold(t.root, t.key)
			if err != nil {
				return Result{}, err
			}
			text := "landing hold released for " + t.branch
			if !changed {
				text = "no landing hold on " + t.branch
			}
			return Result{Data: jsonx.Obj("branch", t.branch, "hold", false, "changed", changed), Text: text}, err
		}
		if *hold && *v != verdict.Concerns {
			return Result{}, Usage("--hold requires --verdict CONCERNS")
		}
		if *kind == "" {
			return Result{}, Usage("--kind is required")
		}
		if (!verdict.KnownKind(*kind) && *kind != verdict.ReviewCombined) || *kind == verdict.DebugFix {
			return Result{}, Usage("--kind must be one of %s", strings.Join(verdict.BranchKinds, ", ")+", "+verdict.ReviewCombined)
		}
		if *kind == verdict.Look && c.WorkerSlot() != "" {
			return workerRefusal(fmt.Sprintf("--kind %s is the maintainer's approval: a worker slot (ROTA_SLOT set) cannot record it", verdict.Look), "")
		}
		checkKind := *kind
		if checkKind == verdict.ReviewCombined {
			checkKind = verdict.ReviewSpec
		}
		if err := checkVerdict(checkKind, *v); err != nil {
			return Result{}, err
		}
		*reviewer, *model = strings.TrimSpace(*reviewer), strings.TrimSpace(*model)
		if *reviewer != "" && !harness.Valid(*reviewer) {
			return Result{}, Usage("--harness must be one of %s", harness.KindList())
		}
		if *kind == verdict.ReviewCross && (*reviewer == "" || *model == "") {
			return Result{}, Usage("--kind %s needs --harness and --model: the record names who reviewed", verdict.ReviewCross)
		}
		if *transcript != "" && *kind != verdict.Behaviour {
			return Result{}, Usage("--transcript is only for --kind %s", verdict.Behaviour)
		}
		if *pr != "" && !*fileDeferred {
			return Result{}, Usage("--pr is only for --file-deferred")
		}
		if *fileDeferred && strings.TrimSpace(*pr) == "" {
			return Result{}, Usage("--file-deferred needs --pr, the PR the items cite")
		}
		b, readErr, bodyErr := readVerdictBody(c, *body)
		if readErr != nil {
			return Result{}, readErr
		}
		var err error
		if bodyErr == nil {
			bodyErr = sameVerdict(b, *v)
		}
		var deferred []verdict.Finding
		floor := verdict.FloorMajor
		var fileRoot string
		var followUpPR bool
		if *fileDeferred {
			// Resolved before the record is written: a config the floor cannot
			// be read from stops the call instead of guessing the default.
			if fileRoot, err = backlogScope(c); err != nil {
				return Result{}, err
			}
			stored, _ := config.Value(c.projectConfig(fileRoot), "review.fileDeferred")
			if err := config.CheckEnum("review.fileDeferred", stored); err != nil {
				return Result{}, Unavailable("%v", err)
			}
			floor = stored.(string)
			deferred = verdict.DeferredAbove(b.Findings, floor)
		}
		t, err := resolveVerdictBranch(c, args)
		if err != nil {
			return Result{}, err
		}
		if bodyErr != nil {
			return Result{}, reaskMalformed(t, *kind, bodyErr)
		}
		if *fileDeferred && len(deferred) > 0 {
			followUpPR = branchIsFollowUp(c, fileRoot, t.branch)
		}
		defaultRemote, err := gitRemote(c, t.root)
		if err != nil {
			return Result{}, err
		}
		head, err := verdict.BindHead(shipGitRunner{c, t.dir}, verdict.HeadTarget{Branch: t.branch, Ref: t.ref, Remote: t.remote, Head: t.head, DefaultRemote: defaultRemote}, strings.TrimSpace(*sha))
		if err != nil {
			return Result{}, verdictHeadError(err)
		}
		r := verdict.NewRecord(*kind, *v, head, b, c.deps().Now())
		r.Branch, r.Repo = t.branch, t.repo
		r.Hold = *hold
		r.FromWorker = c.WorkerSlot() != ""
		r.Transcript = *transcript
		r.Harness, r.Model = *reviewer, *model
		add := verdict.AddBranch
		if *kind == verdict.ReviewCombined {
			add = verdict.AddCombinedBranch
		}
		if r, err = add(t.root, t.key, r); err != nil {
			return Result{}, err
		}
		clearErr := verdict.ClearMalformed(t.root, t.key, *kind)
		if *kind == verdict.ReviewCombined {
			clearErr = errors.Join(clearErr, verdict.ClearMalformed(t.root, t.key, verdict.ReviewSpec), verdict.ClearMalformed(t.root, t.key, verdict.ReviewQuality))
		}
		d := r.Object()
		d.Set("kind", *kind)
		setReportStatus(d, postVerdictReport(c, t, r))
		next := verdict.ProducerNext(r, verdict.Load(t.root).Branches[t.key])
		d.Set("next", next)
		d.Set("changed", true)
		text := r.Verdict
		if r.Combined != "" {
			text = r.Combined
		}
		if r.Combined != "" && r.Combined != r.Verdict {
			other := verdict.ReviewSpec
			if r.Kind == verdict.ReviewSpec {
				other = verdict.ReviewQuality
			}
			why := fmt.Sprintf("recorded %s %s; combined with %s %s at the same commit: worse verdict wins", r.Kind, r.Verdict, other, r.Combined)
			d.Set("combinedWhy", why)
			text += " (" + why + ")"
		}
		if overrides := blockingOverrides(r.Findings); len(overrides.data) > 0 {
			d.Set("overrides", overrides.data)
			text += " (blocking overrides severity default: " + strings.Join(overrides.names, "; ") + ")"
		}
		if clearErr != nil {
			// The record is written; a stale count only makes the next malformed
			// block of this kind a refusal sooner.
			d.Set("reaskNote", clearErr.Error())
			text += " (re-ask count not cleared: " + clearErr.Error() + ")"
		}
		if note := raisedDepthNote(c, args, t, head, r.Kind); note != "" {
			d.Set("depthNote", note)
			text += " (" + note + ")"
		}
		if *fileDeferred {
			d.Set("filed", []any{})
			d.Set("appended", 0)
		}
		if *fileDeferred && floor == verdict.FloorOff {
			why := "review.fileDeferred is off: no deferred finding is filed"
			d.Set("filedWhy", why)
			text += " (" + why + ")"
		}
		if *fileDeferred {
			var kept []string
			for _, f := range verdict.DeferredAbove(b.Findings, verdict.FloorMinor) {
				if followUpPR || !slices.ContainsFunc(deferred, func(g verdict.Finding) bool { return g.Title == f.Title && g.File == f.File }) {
					kept = append(kept, f.Title)
				}
			}
			if len(kept) > 0 {
				d.Set("kept", kept)
				if floor != verdict.FloorOff {
					text += fmt.Sprintf(" (kept in the record, not filed: %s)", strings.Join(kept, "; "))
				}
			}
		}
		if followUpPR {
			why := "this PR closes a deferred-findings item: no follow-up is filed from it"
			d.Set("filedWhy", why)
			text += " (" + why + ")"
			deferred = nil
		}
		if len(deferred) > 0 {
			// The record is already written, so a failure here reports what was
			// filed and leaves the rest to a by-hand `item create`.
			var id string
			var added int
			_, err = withBackend(c, fileRoot, false, "", func(be backlog.Backend) (Result, error) {
				var ferr error
				if id, added, ferr = followup.FileFollowUps(be, fileRoot, deferred, strings.TrimSpace(*pr), *kind, *v); ferr != nil {
					return backlogFail(ferr)
				}
				return Result{}, nil
			})
			if id != "" {
				d.Set("filed", []any{id})
			}
			d.Set("appended", added)
			if err != nil {
				return Result{Data: d, Text: text}, err
			}
			if added > 0 {
				text += fmt.Sprintf(" (follow-up %s: %d added)", id, added)
			}
		}
		if r.Hold {
			text += " (landing hold: relay findings without a bounce; re-review a new head or use --release-hold)"
		}
		return Result{Data: d, Text: text + " -> " + next}, nil
	}
}

// reaskMalformed turns a rejected block into the bounded re-ask: the first
// rejection tells the caller to fix the named field and rerun, or to resend to
// the same reviewer session (it still holds the review, so the fix costs a few
// tokens, not a re-run); the same rejection again for the branch and kind is
// refused, so the loop ends. A different rejection is a new count. Only a body that
// is malformed counts; any other error passes through. A count that cannot be
// kept leaves the plain rejection.
func reaskMalformed(t verdictBranch, kind string, cause error) error {
	var e *Error
	if !verdict.Reasked(kind) || !errors.As(cause, &e) || e.Exit != ExitUsage {
		return cause
	}
	n, err := verdict.NoteMalformed(t.root, t.key, kind, e.Message)
	if err != nil {
		return cause
	}
	if n > verdict.MaxReasks {
		// The refusal ends this reviewer session's turn; a reviewer the
		// orchestrator dispatches next starts with its own re-ask.
		_ = verdict.ClearMalformed(t.root, t.key, kind)
		return Refused("%s; this %s block was already re-asked %d time(s) and is still malformed", e.Message, kind, verdict.MaxReasks).
			WithHint("the same field failed twice: fix it in the body file and rerun, or record nothing and tell the orchestrator, who may re-dispatch the reviewer; never guess a verdict")
	}
	return Usage("%s", e.Message).
		WithHint("fix the field named above in the body file and rerun `rota verdict add`; if a reviewer session wrote the body, resend this error to that same session (SendMessage to its agent), not a fresh reviewer: it re-emits the block without redoing the review; one re-ask per error")
}

// branchIsFollowUp is whether the issue leading the branch is a deferred-findings
// item. Any lookup failure reads as no: the finding is then filed as before.
func branchIsFollowUp(c *Ctx, root, branch string) bool {
	key, ok := worker.BranchIssue(branch)
	if !ok {
		return false
	}
	var yes bool
	withBackend(c, root, false, "", func(be backlog.Backend) (Result, error) {
		if it, err := be.Get(key.Ref()); err == nil {
			yes = verdict.IsFollowUpTitle(it.Title)
		}
		return Result{}, nil
	})
	return yes
}

// raisedDepthNote tells a reviewer's verdict add when the branch's review depth
// needs a verdict kind not yet recorded at head: a fix outside the issue's files
// can raise light to full after the review ran, and the gate then refuses with
// review-missing. It is empty for other kinds, when nothing is missing, or when
// the depth cannot be read (the record is already written; the gate will say).
func raisedDepthNote(c *Ctx, args []string, t verdictBranch, head, kind string) string {
	if !verdict.IsCoreReview(kind) {
		return ""
	}
	bt, err := reviewTarget(c, args, "review", "")
	if err != nil || bt.Branch == bt.Base {
		return ""
	}
	res, why, err := branchReviewDepth(c, bt, nil)
	if err != nil {
		return ""
	}
	hasSpec := res.HasSpec
	list := verdict.Load(t.root).Branches[t.key]
	missing := verdict.CoverageAt(list, head, verdict.Need{Depth: res.Depth, HasSpec: hasSpec}).Core
	if len(missing) == 0 {
		return ""
	}
	return fmt.Sprintf("review depth %s -> %s (%s): still needs %s at head, or the gate refuses review-missing",
		verdict.CoveredDepth(verdict.LastReviewSet(list), hasSpec), res.Depth, why, strings.Join(missing, " and "))
}

func verdictShow(c *Ctx, args []string) (Result, error) {
	t, err := resolveVerdictBranch(c, args)
	if err != nil {
		return Result{}, err
	}
	list := lookupVerdicts(c, t)
	records := []any{}
	var lines []string
	var overrides overrideList
	for _, r := range verdict.LatestBranchRecords(list) {
		o := r.Object()
		ov := blockingOverrides(r.Findings)
		overrides.data = append(overrides.data, ov.data...)
		overrides.names = append(overrides.names, ov.names...)
		o.Set("stale", !verdict.AtHead(r, t.head))
		records = append(records, o)
		line := r.Kind + " " + r.Verdict + " @ " + r.Sha
		if who := strings.TrimSpace(r.Harness + " " + r.Model); who != "" {
			line += " (" + who + ")"
		}
		lines = append(lines, line)
		for _, n := range ov.names {
			lines = append(lines, "  override: "+n)
		}
	}
	d := jsonx.NewObject()
	d.Set("branch", t.branch)
	if t.repo != "" {
		d.Set("repo", t.repo)
	}
	d.Set("head", t.head)
	d.Set("records", records)
	if held, ok := verdict.Held(list); ok {
		ho := held.Object()
		command := verdict.ReleaseCommand(t.repo, t.branch)
		ho.Set("release", command)
		d.Set("hold", ho)
		lines = append(lines, "HELD "+held.Kind+" CONCERNS @ "+held.Sha+"; release: "+command)
	}
	if len(overrides.data) > 0 {
		d.Set("overrides", overrides.data)
	}
	return Result{Data: d, Text: strings.Join(lines, "\n")}, nil
}

func verdictRoute(fs *flag.FlagSet) RunFunc {
	consumer := fs.String("for", "", strings.Join(verdict.Consumers, ", "))
	return func(c *Ctx, args []string) (Result, error) {
		known := false
		for _, k := range verdict.Consumers {
			known = known || k == *consumer
		}
		if !known {
			return Result{}, Usage("--for must be one of %s", strings.Join(verdict.Consumers, ", "))
		}
		t, err := resolveVerdictBranch(c, args)
		if err != nil {
			return Result{}, err
		}
		r, ok := verdict.ForConsumer(*consumer, lookupVerdicts(c, t))
		if !ok {
			return Result{}, Resolution("no verdict recorded for %s that %s reads", t.branch, *consumer).
				WithHint("record one with: rota verdict add")
		}
		cfg := c.projectConfig(t.root)
		s := verdict.Settings{
			QAGate: config.String(cfg, "qa.gate"),
		}
		next := verdict.Route(*consumer, r.Verdict, s)
		d := jsonx.NewObject()
		d.Set("for", *consumer)
		d.Set("kind", r.Kind)
		d.Set("verdict", r.Verdict)
		d.Set("sha", r.Sha)
		d.Set("stale", !verdict.AtHead(r, t.head))
		d.Set("advisory", verdict.Advisory(*consumer, s))
		d.Set("next", next)
		return Result{Data: d, Text: next}, nil
	}
}

// ---- debug verdict

func debugVerdict(fs *flag.FlagSet) RunFunc {
	v := fs.String("verdict", "", "PASS when the fix held, FAIL when it did not")
	body := bodyFlag(fs)
	return func(c *Ctx, args []string) (Result, error) {
		bug, err := oneArg(args, "bugId")
		if err != nil {
			return Result{}, err
		}
		if bug = strings.TrimSpace(bug); bug == "" {
			return Result{}, Usage("bugId must not be empty")
		}
		if err := checkVerdict(verdict.DebugFix, *v); err != nil {
			return Result{}, err
		}
		b, err := verdictBody(c, *body)
		if err != nil {
			return Result{}, err
		}
		if err := sameVerdict(b, *v); err != nil {
			return Result{}, err
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctr, err := openCounter(c) // exit 5 outside git, as the counter
		if err != nil {
			return Result{}, err
		}
		out, err := verdictHead(c, ctr.Dir, "HEAD")
		if err != nil {
			return Result{}, err
		}
		r := verdict.NewRecord(verdict.DebugFix, *v, strings.TrimSpace(out), b, c.deps().Now())
		bug, err = debugItem(c, bug)
		if err != nil {
			return backlogFail(err)
		}
		failed, err := verdict.AddItem(root, bug, r)
		if err != nil {
			return Result{}, err
		}
		attempt, err := closeCounterAttempt(ctr, *v)
		if err != nil {
			return Result{}, err
		}
		next := verdict.DebugNext(*v, failed)
		d := jsonx.NewObject()
		d.Set("bugId", bug)
		o := r.Object()
		for _, k := range o.Keys() {
			val, _ := o.Get(k)
			d.Set(k, val)
		}
		d.Set("failedFixes", failed)
		d.Set("next", next)
		if attempt > 0 {
			d.Set("attempt", attempt)
		}
		d.Set("changed", true)
		return Result{Data: d, Text: next + " (" + strconv.Itoa(failed) + " failed)"}, nil
	}
}

// closeCounterAttempt ends the branch session's pending attempt, so
// `debug counter summary` still lists outcomes. No session file or no
// pending attempt is not an error: it returns 0.
func closeCounterAttempt(ctr *debugctr.Counter, v string) (int, error) {
	pending, ok, err := ctr.PendingAttempt()
	if err != nil || !ok {
		return 0, nil // no session file, or no pending attempt
	}
	if v == verdict.Pass {
		n, err := ctr.Pass()
		return n, ignoreRefused(err)
	}
	if _, err := ctr.Fail(); err != nil {
		return 0, ignoreRefused(err)
	}
	return pending.N, nil
}

// ignoreRefused drops a counter refusal: another call closed the attempt
// between the read and the write.
func ignoreRefused(err error) error {
	var ae *exitcode.Error
	if errors.As(err, &ae) && ae.Exit == exitcode.ExitRefused {
		return nil
	}
	return err
}

// ---- debug reset

func debugReset(fs *flag.FlagSet) RunFunc {
	reason := fs.String("reason", "", "why the count starts again")
	confirm := confirmFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		bug, err := oneArg(args, "bugId")
		if err != nil {
			return Result{}, err
		}
		conf, err := confirm()
		if err != nil {
			return Result{}, err
		}
		if bug = strings.TrimSpace(bug); bug == "" {
			return Result{}, Usage("bugId must not be empty")
		}
		if strings.TrimSpace(*reason) == "" {
			return Result{}, Usage("--reason is required")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		bug, err = debugItem(c, bug)
		if err != nil {
			return backlogFail(err)
		}
		failed, err := itemFailedFixes(root, bug)
		if err != nil {
			return Result{}, err
		}
		if failed == 0 {
			d := jsonx.NewObject()
			d.Set("bugId", bug)
			d.Set("failedFixes", 0)
			d.Set("cleared", 0)
			d.Set("changed", false)
			return Result{Data: d, Text: "nothing to reset"}, nil
		}
		if res, err := clearGate(c, gate.DebugReset, bug, conf, nil, nil); err != nil {
			return res, err
		}
		r := debugCountRecord(c, root, verdict.DebugReset, verdict.Reset, verdict.Body{Summary: strings.TrimSpace(*reason)})
		cleared, err := verdict.ResetItem(root, bug, r)
		if err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		d.Set("bugId", bug)
		d.Set("failedFixes", 0)
		return debugResetResult(d, bug, cleared), nil
	}
}

func debugResetResult(d *jsonx.Object, key string, cleared int) Result {
	d.Set("cleared", cleared)
	d.Set("changed", cleared > 0)
	return Result{Data: d, Text: "reset " + key + " (" + strconv.Itoa(cleared) + " cleared)"}
}

// ---- debug work-fix

// workFixTarget resolves the item and the store key of one task's count: the
// item's ID, plus "@<task>" when --task names one, so sibling tasks of an
// item neither share a count nor clear each other's.
func workFixTarget(c *Ctx, args []string, task string) (root, bug, key string, err error) {
	bug, err = oneArg(args, "bugId")
	if err != nil {
		return
	}
	if bug = strings.TrimSpace(bug); bug == "" {
		return "", "", "", Usage("bugId must not be empty")
	}
	if root, err = c.Root(); err != nil {
		return
	}
	if bug, err = debugItem(c, bug); err != nil {
		return
	}
	key = bug
	if task = strings.TrimSpace(task); task != "" {
		key += "@" + task
	}
	return
}

// debugCountRecord retains the counter contract's optional HEAD: resets and
// work-fix bookkeeping also work when no commit can be resolved.
func debugCountRecord(c *Ctx, root, kind, v string, body verdict.Body) verdict.Record {
	sha := ""
	if out, err := verdictHead(c, root, "HEAD"); err == nil {
		sha = strings.TrimSpace(out)
	}
	return verdict.NewRecord(kind, v, sha, body, c.deps().Now())
}

// workFixAttempt records one Step 7 fix dispatch for a task. The fourth since
// the task's last PASS or reset is refused (exit 4) and names /rota-debug.
func workFixAttempt(fs *flag.FlagSet) RunFunc {
	task := fs.String("task", "", "the plan task the fix is for; its count is kept apart")
	return func(c *Ctx, args []string) (Result, error) {
		root, bug, key, err := workFixTarget(c, args, *task)
		if err != nil {
			return backlogFail(err)
		}
		n, ok, err := verdict.AddWorkFix(root, key, debugCountRecord(c, root, verdict.WorkFix, verdict.Fail, verdict.Body{}))
		if err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		d.Set("bugId", bug)
		if !ok {
			return blockedRefusal(d, blockedby.IronLaw,
				fmt.Sprintf("%s has %d failed fix attempts; /rota-work dispatches no more, run /rota-debug %s", key, n, bug),
				"rota debug work-fix reset "+bug+taskFlag(*task), "failedAttempts", n, "next", "/rota-debug "+bug)
		}
		d.Set("attempt", n)
		d.Set("changed", true)
		return Result{Data: d, Text: strconv.Itoa(n)}, nil
	}
}

func taskFlag(task string) string {
	if task = strings.TrimSpace(task); task != "" {
		return " --task " + task
	}
	return ""
}

func workFixPass(fs *flag.FlagSet) RunFunc {
	task := fs.String("task", "", "the plan task whose verify passed")
	return func(c *Ctx, args []string) (Result, error) {
		root, bug, key, err := workFixTarget(c, args, *task)
		if err != nil {
			return backlogFail(err)
		}
		if _, _, err := verdict.AddWorkFix(root, key, debugCountRecord(c, root, verdict.WorkFix, verdict.Pass, verdict.Body{})); err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		d.Set("bugId", bug)
		d.Set("changed", true)
		return Result{Data: d}, nil
	}
}

func workFixReset(fs *flag.FlagSet) RunFunc {
	task := fs.String("task", "", "the plan task whose count starts again")
	reason := fs.String("reason", "", "why the count starts again")
	confirm := confirmFlags(fs)
	return func(c *Ctx, args []string) (Result, error) {
		conf, err := confirm()
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(*reason) == "" {
			return Result{}, Usage("--reason is required")
		}
		root, bug, key, err := workFixTarget(c, args, *task)
		if err != nil {
			return backlogFail(err)
		}
		d := jsonx.NewObject()
		d.Set("bugId", bug)
		store, err := verdict.LoadStrict(root)
		if err != nil {
			return Result{}, err
		}
		if verdict.WorkFixAttempts(store.Items[key]) == 0 {
			d.Set("cleared", 0)
			d.Set("changed", false)
			return Result{Data: d, Text: "nothing to reset"}, nil
		}
		if res, err := clearGate(c, gate.DebugReset, key, conf, nil, nil); err != nil {
			return res, err
		}
		r := debugCountRecord(c, root, verdict.WorkFixReset, verdict.Reset, verdict.Body{Summary: strings.TrimSpace(*reason)})
		cleared, err := verdict.ResetWorkFix(root, key, r)
		if err != nil {
			return Result{}, err
		}
		return debugResetResult(d, key, cleared), nil
	}
}

type overrideList struct {
	data  []any
	names []string
}

// blockingOverrides lists the findings whose explicit blocking flag departs
// from their severity default, so the add output names each one.
func blockingOverrides(list []verdict.Finding) overrideList {
	var o overrideList
	for _, f := range list {
		if !f.Overrides() {
			continue
		}
		e := jsonx.NewObject()
		e.Set("title", f.Title)
		e.Set("severity", f.Severity)
		e.Set("blocking", f.IsBlocking())
		o.data = append(o.data, e)
		o.names = append(o.names, fmt.Sprintf("%s [%s, blocking=%t]", f.Title, f.Severity, f.IsBlocking()))
	}
	return o
}

func resolveStoredVerdictBranch(c *Ctx, args []string) (verdictBranch, error) {
	if len(args) > 1 {
		return verdictBranch{}, Usage("unexpected argument %q", args[1])
	}
	root, err := c.Root()
	if err != nil {
		return verdictBranch{}, err
	}
	dir, err := gitDir(c)
	if err != nil {
		return verdictBranch{}, err
	}
	branch := ""
	if len(args) == 1 {
		branch = args[0]
	} else {
		branch, err = c.deps().Repo(dir).CurrentBranch(c.Context())
		if err != nil {
			return verdictBranch{}, gitErr(err)
		}
	}
	if branch == "" {
		return verdictBranch{}, Resolution("no branch given and HEAD is not on a branch")
	}
	bare, remote, err := splitRemote(c, dir, branch)
	if err != nil {
		return verdictBranch{}, err
	}
	repo := repos.VerdictRepo(c.deps().Git, root, dir, c.Repo)
	return verdictBranch{root: root, dir: dir, repo: repo, branch: bare, key: verdict.BranchKey(repo, bare), ref: branch, remote: remote}, nil
}
