// Package testledger is the exclusion ledger of known-red tests: the one
// sanctioned way to let the merge gate and the merge train pass over a failing
// test. Each entry in .rota/test-ledger.json carries an owner, a receipt (the
// issue or PR that tracks the fix) and an expiry; an expired entry fails the
// gate instead of silently excusing the test forever.
package testledger

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/flakeledger"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/stamp"
)

// Entry is one excused test. Expires is the last instant the exclusion holds:
// the end of that day (UTC) for a date, the given instant for an RFC 3339 time.
type Entry struct {
	Test    string    `json:"test"`
	Owner   string    `json:"owner"`
	Receipt string    `json:"receipt"`
	Expires time.Time `json:"-"`
	// Raw is the expires string as written, for messages.
	Raw string `json:"expires"`
}

// Expired reports whether the exclusion no longer holds at now.
func (e Entry) Expired(now time.Time) bool { return now.After(e.Expires) }

// String names the entry the way a failure quotes it.
func (e Entry) String() string {
	return fmt.Sprintf("%s (owner %s, receipt %s, expired %s)", e.Test, e.Owner, e.Receipt, e.Raw)
}

// Ledger is the parsed ledger file. The zero value is an empty ledger.
type Ledger struct {
	Entries []Entry
}

// MalformedError is an entry that cannot be read; Index is its 1-based position.
type MalformedError struct {
	Index  int
	Test   string
	Reason string
}

func (e *MalformedError) Error() string {
	if e.Test != "" {
		return fmt.Sprintf("test ledger entry %d (%s): %s", e.Index, e.Test, e.Reason)
	}
	return fmt.Sprintf("test ledger entry %d: %s", e.Index, e.Reason)
}

// Load reads the ledger of the project at root. A missing file or an empty
// list is an empty ledger; a malformed file or entry is a *MalformedError
// (index 0 for the file itself).
func Load(root string) (Ledger, error) {
	data, err := os.ReadFile(rotatree.TestLedger(root))
	if errors.Is(err, os.ErrNotExist) {
		return Ledger{}, nil
	}
	if err != nil {
		return Ledger{}, err
	}
	return Parse(data)
}

// Parse reads ledger JSON: a list of {test, owner, receipt, expires}.
func Parse(data []byte) (Ledger, error) {
	if strings.TrimSpace(string(data)) == "" {
		return Ledger{}, nil
	}
	var raw []map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		return Ledger{}, &MalformedError{Reason: "not a JSON list of entries: " + err.Error()}
	}
	var l Ledger
	for i, m := range raw {
		str := func(k string) string { s, _ := m[k].(string); return strings.TrimSpace(s) }
		e := Entry{Test: str("test"), Owner: str("owner"), Receipt: str("receipt"), Raw: str("expires")}
		for _, f := range []struct{ name, val string }{{"test", e.Test}, {"owner", e.Owner}, {"receipt", e.Receipt}, {"expires", e.Raw}} {
			if f.val == "" {
				return Ledger{}, &MalformedError{Index: i + 1, Test: e.Test, Reason: "missing " + f.name}
			}
		}
		if top, _, sub := strings.Cut(e.Test, "/"); sub {
			return Ledger{}, &MalformedError{Index: i + 1, Test: e.Test, Reason: "names a subtest; name the top-level test " + top}
		}
		var ok bool
		if e.Expires, ok = parseExpiry(e.Raw); !ok {
			return Ledger{}, &MalformedError{Index: i + 1, Test: e.Test, Reason: fmt.Sprintf("expires %q is not a YYYY-MM-DD date or RFC 3339 time", e.Raw)}
		}
		l.Entries = append(l.Entries, e)
	}
	return l, nil
}

func parseExpiry(s string) (time.Time, bool) {
	if t, err := time.Parse(stamp.DateLayout, s); err == nil {
		return t.Add(24*time.Hour - time.Nanosecond), true
	}
	if t, err := stamp.ParseRFC3339(s); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// Expired lists the entries past their expiry at now, in file order.
func (l Ledger) Expired(now time.Time) []Entry {
	var out []Entry
	for _, e := range l.Entries {
		if e.Expired(now) {
			out = append(out, e)
		}
	}
	return out
}

// Active lists the entries still excusing a test at now.
func (l Ledger) Active(now time.Time) []Entry {
	var out []Entry
	for _, e := range l.Entries {
		if !e.Expired(now) {
			out = append(out, e)
		}
	}
	return out
}

// Excuses reports whether the active entries cover every failing test in a
// failed Go or JS command's output, and which entries did. A Go subtest
// (`Parent/case`) is covered by the entry for its top-level test. The excused list
// is empty (and covered false) when any failing test has no entry.
func (l Ledger) Excuses(output string, now time.Time) (excused []Entry, covered bool) {
	failures, ok := flakeledger.AssertionFailures(output)
	if !ok {
		return nil, false
	}
	active := l.Active(now)
	used := map[int]bool{}
	for _, n := range failures.Tests {
		hit := -1
		for i, e := range active {
			if n == e.Test || (failures.Go && strings.HasPrefix(n, e.Test+"/")) {
				hit = i
				break
			}
		}
		if hit < 0 {
			return nil, false
		}
		used[hit] = true
	}
	for i, e := range active {
		if used[i] {
			excused = append(excused, e)
		}
	}
	sort.SliceStable(excused, func(a, b int) bool { return excused[a].Test < excused[b].Test })
	return excused, true
}
