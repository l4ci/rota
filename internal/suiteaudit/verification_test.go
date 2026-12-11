package suiteaudit

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/ledger"
)

// A row written through the ledger reads the same in test-audit and in the
// round summary.
func TestVerificationRowReadsThroughAuditAndRoundSummary(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(root+"/.rota", 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	four, eight, green, red := 4.0, 8.0, 0, 1
	suites := []ledger.VerificationSuite{
		{Command: "unit", WallSeconds: &four, ExitCode: &green},
		{Command: "browser", WallSeconds: &eight, ExitCode: &red},
	}
	err := ledger.Append(root, ledger.Entry{TS: at, Round: 2, Kind: ledger.KindVerification, Issue: "7",
		Detail: ledger.VerificationDetail("test.full", 12, suites, nil)})
	if err != nil {
		t.Fatal(err)
	}

	r := ReadTelemetry(root, Checkpoint{}, 0, 0)
	if !r.Complete || r.LastFullGateSeconds == nil || *r.LastFullGateSeconds != 12 || len(r.Suites) != 2 ||
		r.Suites[0].Command != "browser" || *r.Suites[0].TotalSeconds != 8 {
		t.Fatalf("test-audit: %+v", r)
	}

	metrics, _ := ledger.LoadForSummary(root).Fold(nil, 2).Object().Get("metrics")
	v, _ := metrics.(*jsonx.Object).Get("verifications")
	m := v.(*jsonx.Object)
	for key, want := range map[string]int{"runs": 1, "wallSeconds": 12, "red": 1} {
		if got, _ := m.Get(key); got != want {
			t.Errorf("round summary %s = %v, want %d", key, got, want)
		}
	}
}

// test-audit withholds every timing total for one row it cannot read in full.
func TestIncompleteVerificationRowsAreMalformed(t *testing.T) {
	const suite = `{"command":"unit","wallSeconds":4,"exitCode":0}`
	for name, detail := range map[string]string{
		"no detail":       ``,
		"no tier":         `,"detail":{"wallSeconds":12,"suites":[` + suite + `]}`,
		"tier not text":   `,"detail":{"tier":1,"wallSeconds":12,"suites":[` + suite + `]}`,
		"no wall":         `,"detail":{"tier":"test.full","suites":[` + suite + `]}`,
		"wall not number": `,"detail":{"tier":"test.full","wallSeconds":"12","suites":[` + suite + `]}`,
		"no suites":       `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[]}`,
		"suites not list": `,"detail":{"tier":"test.full","wallSeconds":12,"suites":{}}`,
		"null suite":      `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[null]}`,
		"text suite":      `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[` + suite + `,"x"]}`,
		"no command":      `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[{"wallSeconds":4,"exitCode":0}]}`,
		"no suite wall":   `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[{"command":"unit","exitCode":0}]}`,
		"no exit code":    `,"detail":{"tier":"test.full","wallSeconds":12,"suites":[{"command":"unit","wallSeconds":4}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(root+"/.rota", 0o700); err != nil {
				t.Fatal(err)
			}
			line := `{"kind":"verification","ts":"2026-11-06T10:00:00Z"` + detail + "}\n"
			if err := os.WriteFile(ledger.Path(root), []byte(line), 0o600); err != nil {
				t.Fatal(err)
			}
			r := ReadTelemetry(root, Checkpoint{}, 0, 0)
			if r.Complete || r.LastFullGateSeconds != nil || len(r.Suites) != 0 ||
				!strings.Contains(strings.Join(r.Unavailable, " "), "malformed event") {
				t.Fatalf("accepted: %+v", r)
			}
		})
	}
}

// A line that is not a typed, timed event makes the whole ledger unavailable.
func TestUnreadableLedgerLineMakesEvidenceUnavailable(t *testing.T) {
	for name, line := range map[string]string{
		"not an object": `[]`,
		"null":          `null`,
		"no kind":       `{"ts":"2026-11-06T10:00:00Z"}`,
		"no time":       `{"kind":"merge"}`,
		"bad time":      `{"kind":"merge","ts":"yesterday"}`,
		"kind not text": `{"kind":1,"ts":"2026-11-06T10:00:00Z"}`,
		"pr not text":   `{"kind":"merge","ts":"2026-11-06T10:00:00Z","pr":1}`,
		"time not text": `{"kind":"merge","ts":1}`,
		"text detail":   `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":"x"}`,
		"null detail":   `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":null}`,
		"number detail": `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":1}`,
		"bool detail":   `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":false}`,
		"array detail":  `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(root+"/.rota", 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ledger.Path(root), []byte(line+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := ReadTelemetry(root, Checkpoint{}, 0, 0)
			if r.Complete || r.MergedPRsSinceAudit != nil || r.LastFullGateSeconds != nil || len(r.Suites) != 0 ||
				!strings.Contains(strings.Join(r.Unavailable, " "), "ledger: unavailable (") {
				t.Fatalf("accepted: %+v", r)
			}
		})
	}
}
