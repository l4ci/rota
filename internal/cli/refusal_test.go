package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/verdict"
)

// The legacy* builders are the refusal literals as they stood before the
// envelope moved into refusal(): the wire shape skills parse. They are copied,
// not called, so the test compares against the old shape and not the new code.

func legacyRecordedFail(vb *verdict.BlockedError, d *jsonx.Object) (Result, error) {
	d.Set("blockedBy", "verdict")
	d.Set("kind", vb.Record.Kind)
	d.Set("sha", vb.Record.Sha)
	d.Set("stale", vb.Stale)
	d.Set("changed", false)
	return Result{Data: d}, Refused("%s", vb.Error()).WithHint("see: rota verdict show " + vb.Branch)
}

func legacyShipVerdict(vb *verdict.BlockedError) (Result, error) {
	d := jsonx.Obj("blockedBy", "verdict", "kind", vb.Record.Kind, "verdict", vb.Record.Verdict, "sha", vb.Record.Sha, "stale", vb.Stale, "changed", false)
	return Result{Data: d}, Refused("%s", vb.Error()).WithHint("see: rota verdict show " + vb.Branch)
}

func legacyNoVerify(msg, hint string, d *jsonx.Object) (Result, error) {
	d.Set("blockedBy", "no-verify")
	d.Set("key", "test.full")
	d.Set("changed", false)
	return Result{Data: d}, Refused("%s", msg).WithHint(hint)
}

func legacyBlocked(by, msg, hint string, d *jsonx.Object) (Result, error) {
	d.Set("blockedBy", by)
	d.Set("changed", false)
	return Result{Data: d}, Refused("%s", msg).WithHint(hint)
}

func legacyShipBlocked(by, msg string) (Result, error) {
	return Result{Data: jsonx.Obj("blockedBy", by, "changed", false)}, Refused("%s", msg)
}

// wire renders a result and its error the way the CLI prints them.
func wire(t *testing.T, res Result, err error) string {
	t.Helper()
	b, merr := jsonx.MarshalCompact(res.Data)
	if merr != nil {
		t.Fatal(merr)
	}
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("want *Error, got %v", err)
	}
	return string(b) + "|" + e.Error() + "|" + e.Hint
}

func gateBase() *jsonx.Object {
	d := jsonx.NewObject()
	d.Set("slot", "nia")
	d.Set("verdict", "verdict-blocked")
	d.Set("sha", "full")
	return d
}

func TestRefusalEnvelopeMatchesLegacyShape(t *testing.T) {
	vb := &verdict.BlockedError{Branch: "b", Record: verdict.Record{Kind: "quality", Verdict: "FAIL", Sha: "abc"}, Stale: true}
	cases := []struct {
		name        string
		legacy, now func() (Result, error)
	}{
		{"gate recorded fail",
			func() (Result, error) { return legacyRecordedFail(vb, gateBase()) },
			func() (Result, error) { return verdictBlocked(vb, gateBase(), false) }},
		{"ship recorded fail",
			func() (Result, error) { return legacyShipVerdict(vb) },
			func() (Result, error) { return verdictBlocked(vb, nil, true) }},
		{"no-verify",
			func() (Result, error) { return legacyNoVerify("m", "h", gateBase()) },
			func() (Result, error) { return noVerifyRefusal("m", "h", gateBase()) }},
		{"other reason",
			func() (Result, error) { return legacyBlocked("closes", "m", "h", gateBase()) },
			func() (Result, error) { return blockedRefusal(gateBase(), "closes", "m", "h") }},
		{"ship blocked",
			func() (Result, error) { return legacyShipBlocked("refused", "m") },
			func() (Result, error) { return shipBlocked("refused", "%s", "m") }},
	}
	for _, c := range cases {
		lr, le := c.legacy()
		nr, ne := c.now()
		if want, got := wire(t, lr, le), wire(t, nr, ne); want != got {
			t.Errorf("%s:\n legacy %s\n now    %s", c.name, want, got)
		}
	}
}

// A train can refuse at a later member after an earlier one landed.
func TestVerdictRefusalKeepsChangedOfALandedPrefix(t *testing.T) {
	r := landing.TrainResult{Verdict: landing.GateClaimLost, Changed: true, Landed: []string{"a"}}
	res, _ := verdictRefusal(r.Verdict, nil, nil, "m", "h", trainData(r))
	d := res.Data.(*jsonx.Object)
	if changed, _ := d.Get("changed"); changed != true || jsonx.Str(d, "blockedBy") != "claim-lost" {
		t.Fatalf("refusal hides the landed member: changed=%v blockedBy=%q", changed, jsonx.Str(d, "blockedBy"))
	}
}

// An unreadable verdict store reaches the gate's refusal as a plain exit-4
// error, not a recorded FAIL; the envelope must still carry blockedBy verdict.
func TestRecordedFailRefusalKeepsEnvelopeForCorruptStore(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(verdict.Path(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(verdict.Path(root), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, storeErr := verdict.LoadStrict(root)
	res, err := recordedFailRefusal(storeErr, jsonx.NewObject())
	var ee *exitcode.Error
	if !errors.As(err, &ee) || ee.Exit != exitcode.ExitRefused || ee.Hint == "" {
		t.Fatalf("want an exit-4 refusal with a hint, got %v", err)
	}
	if got, _ := res.Data.(*jsonx.Object).Get("blockedBy"); got != "verdict" {
		t.Fatalf("blockedBy = %v, want verdict", got)
	}
	if _, err := recordedFailRefusal(errors.New("boom"), jsonx.NewObject()); err == nil || errors.As(err, &ee) && ee.Exit == exitcode.ExitRefused {
		t.Fatalf("a non-refusal error must pass through untouched: %v", err)
	}
}

func TestBlockedDataKeyOrderAndErrVariant(t *testing.T) {
	d := blockedData(nil, "exists", "cap", 3)
	b, err := jsonx.MarshalCompact(d)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), `{"blockedBy": "exists", "cap": 3, "changed": false}`; got != want {
		t.Fatalf("envelope = %s, want %s", got, want)
	}
	orig := Refused("nope").WithHint("try x")
	res, err := blockedRefusalErr(nil, "exists", orig)
	if err != error(orig) {
		t.Fatalf("blockedRefusalErr replaced the error: %v", err)
	}
	if res.Data.(*jsonx.Object).Keys()[0] != "blockedBy" {
		t.Fatalf("data = %v", res.Data)
	}
}

// The unfinished-milestone refusal keeps blockedBy, changed, open, unticked in
// that order: blockedData first, the audit lists after.
func TestBlockedDataKeepsMilestoneKeyOrder(t *testing.T) {
	d := blockedData(nil, "unfinished-milestone")
	d.Set("open", jsonx.Strings([]string{"#1"}))
	d.Set("unticked", jsonx.Strings([]string{"AC-1"}))
	got, err := jsonx.MarshalCompact(d)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"blockedBy": "unfinished-milestone", "changed": false, "open": ["#1"], "unticked": ["AC-1"]}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestMoveFailureKeepsReadinessAndChanges(t *testing.T) {
	blk := &round.BlockedError{By: "overlap", Msg: "shared path", Readiness: &round.Readiness{
		Checks:   []round.Check{{Name: "overlap", OK: false, Detail: []string{"a.go"}}},
		Overlaps: []round.Overlap{{With: "12", Slot: "ben", Paths: []string{"a.go"}}},
	}}
	res, err := moveFailure(fmt.Errorf("move: %w", blk), true)
	var xe *Error
	if !errors.As(err, &xe) || xe.Exit != ExitRefused {
		t.Fatalf("want readiness refusal, got %v", err)
	}
	want := `{"blockedBy": "overlap", "checks": [{"name": "overlap", "ok": false, "detail": ["a.go"]}], "overlaps": [{"with": "12", "slot": "ben", "paths": ["a.go"], "scopes": []}], "changed": false}|shared path|`
	if got := wire(t, res, err); got != want {
		t.Fatalf("readiness envelope = %s, want %s", got, want)
	}
	for _, changed := range []bool{false, true} {
		res, err := moveFailure(backlog.ErrNotFound, changed)
		if !errors.As(err, &xe) || xe.Exit != ExitResolution {
			t.Fatalf("want backlog resolution error, got %v", err)
		}
		if got, _ := res.Data.(*jsonx.Object).Get("changed"); got != changed {
			t.Fatalf("changed = %v, want %v", got, changed)
		}
	}
}

func TestRoundAssignBatchRefusalKeepsExtension(t *testing.T) {
	f := newScopeFx(t, "warn", `,"batch":1`)
	code, out, errOut := rotaInWith(t, f.deps, f.root, "--json", "round", "assign", "2", "--agent", "dana", "--holder-pid", "4242", "--accept-overlap")
	if code != ExitRefused {
		t.Fatalf("want batch refusal: %d %s %s", code, out, errOut)
	}
	d := data(t, out)
	if d["blockedBy"] != "batch" || d["batch"] != float64(1) || d["open"] != float64(1) || d["changed"] != false {
		t.Fatalf("batch extension lost: %s", out)
	}
	if !strings.Contains(out, "land or park an item first, or pass --accept-batch for this one") {
		t.Fatalf("batch hint lost: %s", out)
	}
}
