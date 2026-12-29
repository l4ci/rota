package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/ledger"
	"github.com/l4ci/rota/internal/rotastatetest"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundwatch"
	"github.com/l4ci/rota/internal/worker"
)

func TestWatchResultUnreadableLedger(t *testing.T) {
	root := gitRepo(t)
	write(t, filepath.Join(root, ".rota", "workers.json"), `{"slots":[{"name":"w3","state":"done","branch":"main","pr":"#2369"}]}`)
	// A directory at the ledger path forces a read error even under root.
	if err := os.MkdirAll(ledger.Path(root), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Load(root); err == nil {
		t.Fatal("fixture must make the ledger unreadable")
	}
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	c := &Ctx{Deps: testDeps(), Stderr: &warnings, ctx: context.Background()}
	res := watchResult(c, root, cd, "", c.deps().LeaseEnv(), roundwatch.Result{
		Reason:  roundwatch.ReasonChange,
		Slot:    &roundwatch.SlotNews{Slot: "w3", State: "done"},
		Changes: []roundwatch.Change{{Key: roundwatch.GateKey, From: "2369"}},
	}, nil, "")
	if strings.Contains(res.Text, "gate cleared") || strings.Contains(res.Text, "assign now") {
		t.Errorf("unreadable ledger must not clear the gate: %s", res.Text)
	}
	if !strings.Contains(res.Text, "gate/land") {
		t.Errorf("lock change must still be reported: %s", res.Text)
	}
	if !strings.Contains(warnings.String(), "ledger") || len(c.warnings) != 1 {
		t.Errorf("want one ledger warning, got %v (%s)", c.warnings, &warnings)
	}
	if _, has := res.Data.(*jsonx.Object).Get("gateNote"); has {
		t.Errorf("unreadable ledger must not produce a gate standing: %v", res.Data)
	}
}

func TestWatchResultToleratesMissingAndDamagedLedger(t *testing.T) {
	for _, tc := range []struct {
		name, ledger, want string
	}{
		{"missing", "", "gate cleared (was 2369): start any due reviewed landing in background first, then assign"},
		{"pass", `{"kind":"gate","detail":{"verdict":"pass"}}`, "gate cleared (was 2369): start any due reviewed landing in background first, then assign"},
		{"damaged line before bounce", "broken\n" + `{"kind":"gate","slot":"w3","pr":"#2369","detail":{"verdict":"verify-failed"}}`, "gate failed (was 2369): w3 #2369 verify-failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := gitRepo(t)
			if tc.ledger != "" {
				write(t, ledger.Path(root), tc.ledger+"\n")
			}
			cd, err := rotastatetest.CommonDir(root)
			if err != nil {
				t.Fatal(err)
			}
			var warnings bytes.Buffer
			c := &Ctx{Deps: testDeps(), Stderr: &warnings, ctx: context.Background()}
			res := watchResult(c, root, cd, "", c.deps().LeaseEnv(), roundwatch.Result{
				Reason:  roundwatch.ReasonChange,
				Changes: []roundwatch.Change{{Key: roundwatch.GateKey, From: "2369"}},
			}, nil, "")
			if !strings.Contains(res.Text, tc.want) {
				t.Errorf("want %q in watch output: %s", tc.want, res.Text)
			}
			if len(c.warnings) != 0 {
				t.Errorf("unexpected warning: %s", &warnings)
			}
		})
	}
}

func gateEntry(verdict, sha string) ledger.Entry {
	return ledger.Entry{TS: time.Now(), Kind: ledger.KindGate, Slot: "w3", PR: "#2369", Detail: ledger.GateDetailAt(verdict, "", nil, sha)}
}

// AC-1: a re-report after a failed gate names the new head and says it is
// newer than the verdict on record.
func TestSlotGateTextNamesTheNewHead(t *testing.T) {
	st := round.StandingOf([]ledger.Entry{gateEntry(landing.GateVerifyFailed, "ac84e06ffff")}, "w3", "#2369", "445a77e0000")
	got := slotGateText("w3", "#2369", st)
	for _, want := range []string{"w3 done #2369", "@445a77e", "newer than the last gate verdict", "verify-failed at ac84e06", "review the delta"} {
		if !strings.Contains(got, want) {
			t.Errorf("note %q lacks %q", got, want)
		}
	}
}

// AC-2: a released lock after a failed gate says the gate failed.
func TestGateReleasedTextAfterAFailedGate(t *testing.T) {
	got := gateReleasedText([]ledger.Entry{gateEntry(landing.GateVerifyFailed, "ac84e06ffff")}, "2369")
	if strings.Contains(got, "assign now") || !strings.Contains(got, "gate failed") || !strings.Contains(got, "bounced") {
		t.Errorf("after a failed gate: %q", got)
	}
	if got := gateReleasedText([]ledger.Entry{gateEntry(landing.GatePass, "ac84e06ffff")}, "2369"); got != "gate cleared (was 2369): start any due reviewed landing in background first, then assign" {
		t.Errorf("after a pass: %q", got)
	}
	if got := gateReleasedText(nil, "2369"); got != "gate cleared (was 2369): start any due reviewed landing in background first, then assign" {
		t.Errorf("no verdict on record: %q", got)
	}
}

// AC-3: the status column shows the failed gate, not plain done.
func TestHostStateTextShowsAFailedGate(t *testing.T) {
	if got := hostStateText(round.Row{HostState: "done", GateFailed: "ac84e06"}); got != "done/gate-failed@ac84e06" {
		t.Errorf("hostStateText = %q", got)
	}
	if got := hostStateText(round.Row{HostState: "done"}); got != "done" {
		t.Errorf("plain done = %q", got)
	}
}

func TestHostStateTextShowsWorkerQuestion(t *testing.T) {
	got := hostStateText(round.Row{HostState: "idle", State: "blocked", Event: &worker.Event{Kind: worker.EventQuestion, Body: "Which next?"}})
	if got != "blocked: Which next?" {
		t.Fatalf("question hidden: %q", got)
	}
}

func TestQuestionTextIsSafeButJSONKeepsFullEvidence(t *testing.T) {
	body := "Which\nnext\t\x1b[31mred\x1b[0m?\a"
	if got := hostStateText(round.Row{HostState: "idle", State: "blocked", Event: &worker.Event{Kind: worker.EventQuestion, Body: body}}); got != "blocked: Which next red?" {
		t.Fatalf("unsafe status: %q", got)
	}
	root := gitRepo(t)
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	c := &Ctx{Deps: testDeps(), ctx: context.Background()}
	res := watchResult(c, root, cd, "main", c.deps().LeaseEnv(), roundwatch.Result{Reason: roundwatch.ReasonSlot, Slot: &roundwatch.SlotNews{Slot: "ben", State: "blocked", Evidence: body}}, nil, "")
	if !strings.Contains(res.Text, "slot\tben\tblocked\tWhich next red?") {
		t.Fatalf("unsafe watch evidence: %q", res.Text)
	}
	if got := jsonx.Str(res.Data.(*jsonx.Object), "evidence"); got != body {
		t.Fatalf("JSON evidence changed: %q", got)
	}
}

func TestWatchPrintsFullQuestionAndStatusMarksClip(t *testing.T) {
	body := strings.Repeat("long option ", 30) + "Choose the final option?"
	root := gitRepo(t)
	cd, err := rotastatetest.CommonDir(root)
	if err != nil {
		t.Fatal(err)
	}
	c := &Ctx{Deps: testDeps(), ctx: context.Background()}
	res := watchResult(c, root, cd, "main", c.deps().LeaseEnv(), roundwatch.Result{Reason: roundwatch.ReasonSlot, Slot: &roundwatch.SlotNews{Slot: "ben", State: "blocked", Evidence: body}}, nil, "")
	t.Logf("question runes=%d; watch tail runes=%d", len([]rune(body)), len([]rune(strings.SplitN(res.Text, "\t", 4)[3])))
	if !strings.Contains(res.Text, body) {
		t.Fatalf("watch silently cut question: %q", res.Text)
	}
	status := hostStateText(round.Row{HostState: "idle", State: "blocked", Event: &worker.Event{Kind: worker.EventQuestion, Body: body}})
	if !strings.Contains(status, "…") || !strings.Contains(status, "--json") {
		t.Fatalf("status omitted clip marker or full-text route: %q", status)
	}
}

func TestAutopilotCLIQuestionWithoutHandle(t *testing.T) {
	f := newScopeFx(t, "warn", "")
	autopilotOn(t, f.root)
	if err := worker.Update(f.root, func(d *worker.Doc) {
		d.SetHost("tmux")
		s := d.Slot("ben")
		s.SetHandle("")
		s.Raw().Set("provenance", "external")
		s.SetEvent(worker.EventQuestion, "Which option for the handle-less worker?", f.deps.Now().UTC().Format(time.RFC3339))
		s.MarkState("blocked", "")
		d.SetSlots([]*worker.Slot{s})
	}); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "watch", "--autopilot", "--holder-pid", "4242", "--heartbeat", "0.1", "--poll", "0.01", "--forge-poll", "0", "--settle", "0")
	if code != 0 {
		t.Fatalf("watch: %d %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["slot"] != "ben" || d["evidence"] != "Which option for the handle-less worker?" {
		t.Fatalf("CLI lost registry question: %s", out)
	}
}

func TestStatusClipNamesFullQuestion(t *testing.T) {
	text := hostStateText(round.Row{HostState: "idle", State: "blocked", Event: &worker.Event{Kind: worker.EventQuestion, Body: strings.Repeat("option ", 50)}})
	if !strings.Contains(text, "…") || !strings.Contains(text, "--json") {
		t.Fatalf("silent status clip: %q", text)
	}
	for _, native := range []string{worker.LivenessUnverifiable, round.ExternalHost} {
		text := hostStateText(round.Row{HostState: native, Evidence: "host-unreachable", State: "blocked", Event: &worker.Event{Kind: worker.EventQuestion, Body: "Which next?"}})
		if !strings.Contains(text, native) {
			t.Fatalf("question hid host health: %q", text)
		}
	}
}
