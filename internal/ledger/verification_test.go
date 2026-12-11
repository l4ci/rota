package ledger

import (
	"testing"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
)

func TestDecodeEntryAllowsMissingOrObjectDetail(t *testing.T) {
	for name, detail := range map[string]string{
		"missing":      ``,
		"empty object": `,"detail":{}`,
		"object":       `,"detail":{"tier":"test.full"}`,
	} {
		t.Run(name, func(t *testing.T) {
			line := `{"kind":"verification","ts":"2026-11-06T10:00:00Z","pr":"#42"` + detail + `}`
			e, err := DecodeEntry([]byte(line))
			if err != nil {
				t.Fatal(err)
			}
			wantTime := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
			if e.Kind != KindVerification || !e.TS.Equal(wantTime) || e.PR != "#42" {
				t.Fatalf("decoded fields: %+v", e)
			}
			if detail == "" {
				if e.Detail != nil {
					t.Fatalf("missing detail became %v", e.Detail)
				}
			} else if e.Detail == nil {
				t.Fatal("object detail lost")
			} else if name == "object" {
				if tier, _ := e.Detail.Get("tier"); tier != "test.full" {
					t.Fatalf("detail tier = %v, want test.full", tier)
				}
			} else if e.Detail.Len() != 0 {
				t.Fatalf("empty detail became %v", e.Detail)
			}
		})
	}
}

func TestDecodeEntryRejectsNonObjectDetail(t *testing.T) {
	for name, detail := range map[string]string{
		"string": `"x"`,
		"number": `1`,
		"bool":   `false`,
		"array":  `[]`,
		"null":   `null`,
	} {
		t.Run(name, func(t *testing.T) {
			line := `{"kind":"verification","ts":"2026-11-06T10:00:00Z","detail":` + detail + `}`
			if _, err := DecodeEntry([]byte(line)); err == nil {
				t.Fatal("non-object detail accepted")
			}
		})
	}
}

// The round summary counts a run as red from any suite it can read; a suite
// list it cannot read is not red.
func TestSuiteFailedReadsWhatItCan(t *testing.T) {
	bad := jsonx.Obj("command", "x", "exitCode", 1)
	for name, c := range map[string]struct {
		suites any
		want   bool
	}{
		"no list":                  {nil, false},
		"not a list":               {"x", false},
		"unreadable element":       {[]any{"x"}, false},
		"no exit code":             {[]any{jsonx.Obj("command", "x")}, false},
		"red beside unreadable":    {[]any{"x", bad}, true},
		"red with bad other field": {[]any{jsonx.Obj("command", 3, "exitCode", 1)}, true},
		"green":                    {[]any{jsonx.Obj("exitCode", 0)}, false},
	} {
		e := Entry{Kind: KindVerification, Detail: jsonx.Obj("suites", c.suites)}
		if got := suiteFailed(e); got != c.want {
			t.Errorf("%s: suiteFailed = %v, want %v", name, got, c.want)
		}
	}
}
