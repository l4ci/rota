package ledger

import (
	"testing"

	"github.com/l4ci/rota/internal/jsonx"
)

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
