package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/backlog/trackertest"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/postgate"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/tracker"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/verdict"
)

func TestVerdictReportPendingKeepsRecord(t *testing.T) {
	dir := verdictRepo(t)
	code, out, errs := rotaIn(t, dir, "verdict", "add", "--kind", "qa", "--verdict", "PASS", "--json")
	if code != 0 {
		t.Fatalf("record: %d %s", code, errs)
	}
	d := data(t, out)
	if d["report"] != "pending" || !strings.Contains(d["reportReason"].(string), "linked item") {
		t.Fatalf("want pending report with reason, got %v", d)
	}
	if _, ok := verdict.Latest(verdict.Load(dir).Branches["feat/x"], verdict.QA); !ok {
		t.Fatal("pending report lost local verdict")
	}
}

func TestVerdictReportFileUpsertAndRetry(t *testing.T) {
	dir := fileDeferredRepo(t)
	write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Tasks\n\n- **[T01] [Minor] Report target.** Evidence\n\n## Completed\n")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "Implement [T01]")
	artifact := ".rota/qa-runs/run/check/output.txt"
	write(t, filepath.Join(dir, artifact), "check passed\n")
	body := writeBody(t, t.TempDir(), `{"summary":"go test passed", "findings":[{"severity":"info","title":"go test ./internal/verdict", "detail":"PASS: .rota/qa-runs/run/check/output.txt"}]}`)
	for _, result := range []string{"PASS", "CONCERNS"} {
		code, out, errs := rotaIn(t, dir, "verdict", "add", "--kind", "qa", "--verdict", result, "--body-file", body, "--json")
		if code != 0 || data(t, out)["report"] != "posted" {
			t.Fatalf("record: %d %s %s", code, out, errs)
		}
	}
	text := readTask(t, dir, "T01")
	if strings.Count(text, "<!-- rota:report qa sha=") != 1 || !strings.Contains(text, "CONCERNS") || !strings.Contains(text, "### Artifacts\n\n- `"+artifact+"`") {
		t.Fatalf("want one updated report citing existing artifact:\n%s", text)
	}
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "More [T01]")
	if code, _, errs := rotaIn(t, dir, "verdict", "add", "--kind", "qa", "--verdict", "PASS"); code != 0 {
		t.Fatal(errs)
	}
	if strings.Count(readTask(t, dir, "T01"), "<!-- rota:report qa sha=") != 2 {
		t.Fatal("new sha did not append a report")
	}
	if code, out, errs := rotaIn(t, dir, "verdict", "post", "--json"); code != 0 || data(t, out)["report"] != "posted" {
		t.Fatalf("retry: %d %s %s", code, out, errs)
	}
	if strings.Count(readTask(t, dir, "T01"), "<!-- rota:report qa sha=") != 2 {
		t.Fatal("retry duplicated report")
	}
}

func TestVerdictReportIssueTargetsAndPendingRetry(t *testing.T) {
	dir := verdictRepo(t)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"issues":{"source":"github"},"forge":{"provider":"github"},"ship":{"review":"none"}}`)
	gittest.Run(t, dir, "branch", "-m", "ben/7-report")
	items := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(7), Title: "lead", State: "open"}, {Key: tracker.NumKey(8), Title: "linked", State: "open"}}}
	notes := []tracker.Comment{}
	offline := false
	nextID := 0
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		if offline {
			return "", "offline", 1
		}
		if strings.HasPrefix(call, "api user") {
			return `{"login":"rota-user"}`, "", 0
		}
		if strings.HasPrefix(call, "pr list ") {
			return `[{"number":20,"headRefName":"ben/7-report","isCrossRepository":false,"body":"Closes #7. Closes #8."}]`, "", 0
		}
		if strings.Contains(call, "issues/20/comments") {
			if slices.Contains(args, "POST") {
				nextID++
				var body string
				for _, arg := range args {
					if strings.HasPrefix(arg, "body=") {
						body = strings.TrimPrefix(arg, "body=")
					}
				}
				notes = append(notes, tracker.Comment{ID: strconv.Itoa(nextID), Body: body, Author: "rota-user"})
				return fmt.Sprintf(`{"id":%d}`, nextID), "", 0
			}
			// gh comment reader accepts GitHub's API object shape, not tracker.Comment.
			rows := []map[string]any{}
			for _, n := range notes {
				rows = append(rows, map[string]any{"id": n.ID, "body": n.Body, "user": map[string]string{"login": n.Author}})
			}
			raw, _ := json.Marshal(rows)
			return string(raw), "", 0
		}
		if slices.Contains(args, "PATCH") && strings.Contains(call, "issues/comments/") {
			for _, arg := range args {
				if strings.HasPrefix(arg, "body=") {
					notes[0].Body = strings.TrimPrefix(arg, "body=")
				}
			}
			return `{}`, "", 0
		}
		return "[]", "", 0
	}}
	deps := useForge(t, fake)
	deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return items, nil }
	run := func(v string) trOut {
		return trRunWith(t, deps, dir, "", "verdict", "add", "--kind", "review-spec", "--verdict", v, "--json")
	}
	for _, v := range []string{"CONCERNS", "PASS"} {
		o := run(v)
		t.Logf("%s report counts: PR=%d item7=%d item8=%d", v, len(notes), len(items.Issues[0].Comments), len(items.Issues[1].Comments))
		if o.code != 0 {
			t.Fatalf("%s: %+v", v, o)
		}
		if data(t, o.stdout)["report"] != "posted" {
			t.Errorf("%s report status: %+v", v, o)
		}
	}
	if len(notes) != 1 || !strings.Contains(notes[0].Body, "**PASS**") {
		t.Fatalf("PR notes: %+v", notes)
	}
	for _, it := range items.Issues {
		if len(it.Comments) != 0 {
			t.Fatalf("item %s comments: %+v", it.Key, it.Comments)
		}
	}
	t.Logf("same kind/sha reports: PR=%d item7=%d item8=%d", len(notes), len(items.Issues[0].Comments), len(items.Issues[1].Comments))
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "new head")
	offline = true
	o := run("PASS")
	if o.code != 0 || data(t, o.stdout)["report"] != "pending" {
		t.Fatalf("offline record: %+v", o)
	}
	for _, it := range items.Issues {
		if len(it.Comments) != 0 {
			t.Fatalf("failed lookup leaked item report: %+v", it.Comments)
		}
	}
	if len(verdict.Load(dir).Branches["ben/7-report"]) != 3 {
		t.Fatal("offline record was lost")
	}
	offline = false
	o = trRunWith(t, deps, dir, "", "verdict", "post", "--json")
	if o.code != 0 || data(t, o.stdout)["report"] != "posted" {
		t.Fatalf("retry: %+v", o)
	}
	if len(notes) != 2 {
		t.Fatalf("new head reports=%d, want 2", len(notes))
	}
	for _, it := range items.Issues {
		if len(it.Comments) != 0 {
			t.Fatalf("new head item reports=%d, want 0", len(it.Comments))
		}
	}
	// Another machine has only PR notes; item reports are unnecessary for recovery.
	fresh := verdictRepo(t)
	record, ok := verdict.ParseReport(notes[1].Body)
	if !ok {
		t.Fatal("posted report cannot be parsed")
	}
	f, err := deps.forge(context.Background(), nil, "github", dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := verdict.RecoverPR(context.Background(), fresh, "ben/7-report", record.Sha, 20, f.(verdict.ReportSource)); err != nil {
		t.Fatal(err)
	}
	got := verdict.Load(fresh).Branches["ben/7-report"]
	if len(got) != 1 || !got[0].FromReport || got[0].Verdict != verdict.Pass {
		t.Fatalf("PR-only recovery: %+v", got)
	}
}

func TestVerdictArtifactsOnlyExistingCitations(t *testing.T) {
	root := t.TempDir()
	existing := ".rota/qa-runs/run/check/stdout.txt"
	write(t, filepath.Join(root, existing), "passed")
	r := verdict.Record{Summary: "checks: `" + existing + "`", Findings: []verdict.Finding{{File: existing, Detail: "missing .rota/qa-runs/run/missing.txt and .rota/qa-runs/../../outside"}}}
	if paths := verdictArtifacts(root, r); len(paths) != 1 || paths[0] != existing {
		t.Fatalf("artifacts=%v, want only existing cited output", paths)
	}
}

func TestVerdictReportIgnoresForkPR(t *testing.T) {
	dir := verdictRepo(t)
	write(t, filepath.Join(dir, ".rota", "config.json"), `{"issues":{"source":"github"},"forge":{"provider":"github"}}`)
	gittest.Run(t, dir, "branch", "-m", "ben/7-report")
	items := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(7), Title: "lead"}, {Key: tracker.NumKey(8), Title: "unrelated"}}}
	posted := []string{}
	fake := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "pr list "):
			return `[{"number":99,"headRefName":"ben/7-report","isCrossRepository":true,"headRepositoryOwner":{"login":"attacker"},"body":"Closes #8"},{"number":20,"headRefName":"ben/7-report","isCrossRepository":false,"headRepositoryOwner":{"login":"fake"},"body":"Closes #7"}]`, "", 0
		case strings.Contains(call, "POST"):
			posted = append(posted, call)
			return `{"id":1}`, "", 0
		default:
			return "[]", "", 0
		}
	}}
	deps := useForge(t, fake)
	deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return items, nil }
	out := trRunWith(t, deps, dir, "", "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--json")
	if out.code != 0 || len(posted) != 1 || !strings.Contains(posted[0], "issues/20/comments") || len(items.Issues[1].Comments) != 0 {
		t.Fatalf("report must reach same-repo PR and never fork-linked issue: output=%+v posts=%v unrelated=%+v", out, posted, items.Issues[1])
	}
}

func TestShipPRPostsPrePRVerdict(t *testing.T) {
	shipDeterministic(t)
	work := shipFixture(t, `{"forge":{"provider":"github"},"issues":{"source":"github"},"ship":{"review":"none"}}`)
	const branch = "ben/7-report"
	shipBranchOf(t, work, branch, [3]string{"x.txt", "work", ""})
	gittest.Run(t, work, "checkout", "-q", branch)
	items := &trackertest.Fake{Issues: []tracker.Issue{{Key: tracker.NumKey(7), Title: "lead", State: "open"}}}
	opened := false
	var notes []string
	f := &forge{answer: func(_ string, args []string) (string, string, int) {
		call := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(call, "api user"):
			return `{"login":"rota-user"}`, "", 0
		case strings.HasPrefix(call, "pr list "):
			if opened {
				return `[{"number":20,"headRefName":"ben/7-report","isCrossRepository":false}]`, "", 0
			}
			return "[]", "", 0
		case strings.Contains(call, "issues/20/comments") && !slices.Contains(args, "POST"):
			rows := []map[string]any{}
			for i, body := range notes {
				rows = append(rows, map[string]any{"id": i + 1, "body": body, "user": map[string]string{"login": "rota-user"}})
			}
			raw, _ := json.Marshal(rows)
			return string(raw), "", 0
		case strings.HasPrefix(call, "pr create "):
			opened = true
			return "https://github.com/fake/repo/pull/20", "", 0
		case strings.HasPrefix(call, "pr view 20 "):
			return `{"headRefName":"ben/7-report","body":"Closes #7"}`, "", 0
		case slices.Contains(args, "POST"):
			if !opened {
				t.Fatal("posted to PR before it existed")
			}
			for _, arg := range args {
				if strings.HasPrefix(arg, "body=") {
					notes = append(notes, strings.TrimPrefix(arg, "body="))
				}
			}
			return `{"id":1}`, "", 0
		default:
			return "[]", "", 0
		}
	}}
	deps := useForge(t, f)
	deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return items, nil }
	out := trRunWith(t, deps, work, "", "verdict", "add", "--kind", "review-spec", "--verdict", "PASS", "--json")
	if out.code != 0 || data(t, out.stdout)["report"] != "posted" || len(notes) != 0 || len(items.Issues[0].Comments) != 1 {
		t.Fatalf("pre-PR review: %+v notes=%v", out, notes)
	}
	priorBody := items.Issues[0].Comments[0].Body
	out = trRunWith(t, deps, work, "", "verdict", "post", "--json")
	if out.code != 0 || data(t, out.stdout)["report"] != "posted" || len(items.Issues[0].Comments) != 1 || items.Issues[0].Comments[0].Body != priorBody {
		t.Fatalf("item-only retry must be idempotent: %+v items=%+v", out, items.Issues)
	}
	out = trRunWith(t, deps, work, "Closes #7", "ship", "pr", branch, "--title", "Feature", "--body-file", "-", "--json")
	if out.code != 0 || !opened || len(notes) != 1 || !strings.Contains(notes[0], "<!-- rota:report review-spec sha=") || !strings.Contains(notes[0], "**PASS**") || len(items.Issues[0].Comments) != 1 {
		t.Fatalf("ship must deliver pre-PR review to the PR leaving prior item history intact: %+v notes=%v items=%+v", out, notes, items.Issues)
	}
	out = trRunWith(t, deps, work, "", "verdict", "post", "--json")
	if out.code != 0 || data(t, out.stdout)["report"] != "posted" || len(notes) != 1 || len(items.Issues[0].Comments) != 1 {
		t.Fatalf("explicit retry after PR creation: %+v notes=%v items=%+v", out, notes, items.Issues)
	}
	if items.Issues[0].Comments[0].Body != priorBody {
		t.Fatal("PR delivery changed earlier item history")
	}
}

// On a key tracker the report finds its issue from the branch name alone, so it
// reaches it with a local forge: `rota work start` writes rota/<id>-<slug> in
// lower case, which is not the round grammar worker.BranchIssue reads.
func TestVerdictReportKeyBranchLocalForge(t *testing.T) {
	dir := verdictRepo(t)
	srv, conn, it := linearSource(t, dir)
	deps := testDeps()
	deps.TrackerOptions = append(deps.TrackerOptions, conn)
	write(t, filepath.Join(dir, ".rota", "config.json"), linearCfg)
	if key, err := it.Create(context.Background(), "Widen the seam", "body", nil, ""); err != nil || key != "ENG-1" {
		t.Fatal(key, err)
	}
	gittest.Run(t, dir, "checkout", "-q", "-b", "rota/eng-1-widen-the-seam")

	code, out, errOut := rotaInWith(t, deps, dir, "verdict", "add", "--kind", "qa", "--verdict", "PASS", "--json")
	if code != 0 || data(t, out)["report"] != "posted" {
		t.Fatalf("record: %d %s %s", code, out, errOut)
	}
	if got := srv.CommentBodies("ENG-1"); len(got) != 1 || !strings.Contains(got[0], "PASS") {
		t.Errorf("ENG-1 comments = %v, want the report; output %s", got, out)
	}
}

func TestReportTargetsSingleDestination(t *testing.T) {
	for _, provider := range []string{"github", "gitlab"} {
		for _, source := range []string{"github", "linear", "file"} {
			for _, state := range []string{"present", "absent", "local", "lookup failure", "post rejection", "explicit lookup failure"} {
				for _, kind := range []string{"review-spec", "gate"} {
					t.Run(provider+"/"+source+"/"+state+"/"+kind, func(t *testing.T) {
						dir := verdictRepo(t)
						id, branch := "7", "ben/7-report"
						key := tracker.NumKey(7)
						if source == "linear" {
							id, branch = "ENG-7", "rota/eng-7-report"
							key, _ = tracker.ParseKey(id)
						}
						if source == "file" {
							id, branch = "T01", "feat/file-report"
							write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Tasks\n\n- **[T01] [Minor] Report target.** Evidence\n\n## Completed\n")
							write(t, filepath.Join(dir, ".rota", "tasks", "T01.md"), "## Problem\n\nReport target.\n")
						}
						gittest.Run(t, dir, "branch", "-m", branch)
						forgeProvider := provider
						if state == "local" {
							forgeProvider = "local"
						}
						write(t, filepath.Join(dir, ".rota", "config.json"), fmt.Sprintf(`{"issues":{"source":%q},"forge":{"provider":%q}}`, source, forgeProvider))
						items := &trackertest.Fake{Issues: []tracker.Issue{{Key: key, Title: "linked", State: "open"}}}
						writes := 0
						f := &forge{answer: func(_ string, args []string) (string, string, int) {
							call := strings.Join(args, " ")
							switch {
							case strings.HasPrefix(call, "pr list "), strings.HasPrefix(call, "mr list "):
								if state == "lookup failure" {
									return "", "lookup unavailable", 1
								}
								if state == "absent" {
									return "[]", "", 0
								}
								if provider == "gitlab" {
									return fmt.Sprintf(`[{"iid":20,"source_branch":%q,"source_project_id":1,"target_project_id":1}]`, branch), "", 0
								}
								return fmt.Sprintf(`[{"number":20,"headRefName":%q,"isCrossRepository":false}]`, branch), "", 0
							case strings.HasPrefix(call, "pr view "), (call == "api projects/:id/merge_requests/20" || strings.HasPrefix(call, "api projects/:id/merge_requests/20 ")):
								return "", "lookup unavailable", 1
							case slices.Contains(args, "POST"):
								writes++
								if state == "post rejection" {
									return "", "write rejected", 1
								}
								return `{"id":1}`, "", 0
							default:
								return "[]", "", 0
							}
						}}
						deps := useForge(t, f)
						deps.Getwd = func() (string, error) { return dir, nil }
						deps.NewTracker = func(context.Context, string, any) (backlog.Tracker, error) { return items, nil }
						c := &Ctx{Deps: deps}
						ref := ""
						if state == "explicit lookup failure" {
							ref = "20"
						}
						var err error
						if kind == "gate" {
							err = gateReportTransport(c)(context.Background(), dir, postgate.Report{Gate: landing.GateResult{Branch: branch, PR: ref, Issue: id}, Ref: branch, Body: "<!-- rota:report gate sha=abcdef0 -->\nreport\n"})
						} else {
							err = postVerdictReportTo(c, verdictBranch{root: dir, dir: dir, branch: branch, ref: branch}, verdict.Record{Kind: verdict.ReviewSpec, Sha: "abcdef0", Verdict: "PASS", Items: []verdict.ItemVerdict{{ID: id}}}, ref)
						}
						wantItems, wantWrites := 0, 0
						pending := strings.Contains(state, "failure") || state == "post rejection"
						if state == "absent" || state == "local" {
							wantItems = 1
						}
						if state == "present" || state == "post rejection" {
							wantWrites = 1
						}
						gotItems := len(items.Issues[0].Comments)
						if source == "file" {
							gotItems = strings.Count(readTask(t, dir, id), "<!-- rota:report ")
						}
						if (err != nil) != pending || gotItems != wantItems || writes != wantWrites {
							t.Fatalf("err=%v item reports=%d PR writes=%d; want pending=%t items=%d writes=%d", err, gotItems, writes, pending, wantItems, wantWrites)
						}
					})
				}
			}
		}
	}
}

func TestVerdictReportCombined(t *testing.T) {
	dir := fileDeferredRepo(t)
	write(t, filepath.Join(dir, ".rota", "BACKLOG.md"), "# TODO\n\n## Tasks\n\n- **[T01] [Minor] Report target.** Evidence\n\n## Completed\n")
	gittest.Run(t, dir, "commit", "-q", "--allow-empty", "-m", "Implement [T01]")
	for i := 0; i < 2; i++ {
		code, out, errs := rotaIn(t, dir, "verdict", "add", "--kind", "review-combined", "--verdict", "PASS", "--json")
		if code != 0 || data(t, out)["kind"] != "review-combined" || data(t, out)["report"] != "posted" {
			t.Fatalf("combined: %d %s %s", code, out, errs)
		}
		if code, out, errs := rotaIn(t, dir, "verdict", "post", "--json"); code != 0 || !strings.Contains(out, "review-combined") || data(t, out)["report"] != "posted" {
			t.Fatalf("retry: %d %s %s", code, out, errs)
		}
	}
	text := readTask(t, dir, "T01")
	if strings.Count(text, "<!-- rota:report ") != 1 || !strings.Contains(text, "rota:report review-combined") {
		t.Fatalf("joint report: %s", text)
	}
	list := verdict.Load(dir).Branches["feat/x"]
	if len(verdict.CoreReviewsAtHead(list, list[len(list)-1].Sha)) != 2 {
		t.Fatalf("missing local axes: %+v", list)
	}
}

func TestWatchForgeIgnoresCombinedVerdictReport(t *testing.T) {
	r := verdict.NewRecord(verdict.ReviewCombined, verdict.Pass, "abcdef1234567", verdict.Body{Summary: "Joint re-review passed."}, time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC))
	c, dir, _ := reviewCtx(t, &reviewForge{comments: []string{verdict.RenderReport(r, nil)}})
	if got, ok := watchForge(context.Background(), c, dir, &watchWarned{})[roundwatch.ReviewKey("nia")]; ok {
		t.Fatalf("own report treated as review input: %q", got)
	}
}
