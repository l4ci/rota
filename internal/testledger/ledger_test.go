package testledger

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)

const goodLedger = `[
 {"test":"TestFlaky","owner":"dana","receipt":"#378","expires":"2026-10-07"},
 {"test":"TestOld","owner":"kit","receipt":"#300","expires":"2026-10-06"},
 {"test":"TestLater","owner":"ben","receipt":"#400","expires":"2026-12-01T00:00:00Z"}
]`

func TestLoadMissingAndEmptyAreNoExclusions(t *testing.T) {
	root := t.TempDir()
	if l, err := Load(root); err != nil || len(l.Entries) != 0 {
		t.Fatalf("missing file: %+v %v", l, err)
	}
	os.MkdirAll(filepath.Join(root, ".rota"), 0o755)
	for _, body := range []string{"", "[]", "  \n"} {
		os.WriteFile(filepath.Join(root, ".rota", "test-ledger.json"), []byte(body), 0o644)
		if l, err := Load(root); err != nil || len(l.Entries) != 0 {
			t.Errorf("%q: %+v %v", body, l, err)
		}
	}
}

func TestExpiryIsEndOfDayForADate(t *testing.T) {
	l, err := Parse([]byte(goodLedger))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range l.Expired(now) {
		names = append(names, e.Test)
	}
	if strings.Join(names, ",") != "TestOld" {
		t.Errorf("expired = %v; a date holds through its last day", names)
	}
	if got := len(l.Active(now)); got != 2 {
		t.Errorf("active = %d", got)
	}
}

func TestMalformedEntriesNameTheEntry(t *testing.T) {
	cases := map[string]string{
		`[{"test":"TestA","owner":"x","receipt":"#1"}]`:                                                "entry 1 (TestA): missing expires",
		`[{"test":"TestA","owner":"x","receipt":"#1","expires":"2026-01-01"},{"owner":"x"}]`:           "entry 2: missing test",
		`[{"test":"TestB","owner":"x","receipt":"#1","expires":"soon"}]`:                               `entry 1 (TestB): expires "soon"`,
		`[{"test":"TestC/case","owner":"x","receipt":"#1","expires":"2026-01-01"}]`:                    "entry 1 (TestC/case): names a subtest; name the top-level test TestC",
		`[{"test":"tests/checkout.test.ts > pays","owner":"x","receipt":"#1","expires":"2026-10-07"}]`: "names a subtest; name the top-level test tests",
		`{"test":"x"}`: "not a JSON list",
	}
	for body, want := range cases {
		_, err := Parse([]byte(body))
		var bad *MalformedError
		if !errors.As(err, &bad) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

const failTwo = "=== RUN TestFlaky\n--- FAIL: TestFlaky (0.00s)\n    --- FAIL: TestFlaky/sub (0.00s)\n--- FAIL: TestOther (0.00s)\nFAIL\nFAIL\tpkg\t0.01s\n"

func TestExcusesPlaywright(t *testing.T) {
	l, err := Parse([]byte(`[{"test":"[desktop] › checkout.spec.ts:1:1 › pays","owner":"dana","receipt":"#5596","expires":"2026-10-07"}]`))
	if err != nil {
		t.Fatal(err)
	}
	output := "  1) [desktop] › checkout.spec.ts:1:1 › pays ──────\n    Error: expect(receipt).toBeVisible() failed\n  1 failed\n"
	ex, ok := l.Excuses(output, now)
	if !ok || len(ex) != 1 || ex[0] != l.Entries[0] {
		t.Fatalf("unexpired Playwright entry should excuse: %v %v", ex, ok)
	}
	if ex, ok := l.Excuses(output, now.Add(24*time.Hour)); ok || len(ex) != 0 {
		t.Fatalf("expired Playwright entry should not excuse: %v %v", ex, ok)
	}
	if ex, ok := (Ledger{}).Excuses(output, now); ok || len(ex) != 0 {
		t.Fatalf("missing Playwright entry should not excuse: %v %v", ex, ok)
	}
	partial := "  1) [desktop] › checkout.spec.ts:1:1 › pays\n  2) [desktop] › checkout.spec.ts:2:1 › refunds\n  2 failed\n"
	if ex, ok := l.Excuses(partial, now); ok || len(ex) != 0 {
		t.Fatalf("an uncovered Playwright failure should keep the command red: %v %v", ex, ok)
	}
}

func TestExcusesOtherJSReporters(t *testing.T) {
	l, err := Parse([]byte(`[
 {"test":"checkout.test.ts > pays","owner":"dana","receipt":"#5596","expires":"2026-10-07"},
 {"test":"pays","owner":"dana","receipt":"#5596","expires":"2026-10-07"}
]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, output, test string }{
		{"vitest", " FAIL  checkout.test.ts > pays\nAssertionError: expected 1 to be 2\n Tests  1 failed | 3 passed (4)\n", "checkout.test.ts > pays"},
		{"node tap", "not ok 1 - pays\n# fail 1\n", "pays"},
		{"node spec", "✖ pays (0.7ms)\nℹ fail 1\n\n✖ failing tests:\n✖ pays (0.7ms)\n", "pays"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, ok := l.Excuses(tc.output, now)
			if !ok || len(ex) != 1 || ex[0].Test != tc.test {
				t.Fatalf("unexpired JS entry should excuse: %v %v", ex, ok)
			}
			if ex, ok := l.Excuses(tc.output, now.Add(24*time.Hour)); ok || len(ex) != 0 {
				t.Fatalf("expired JS entry should not excuse: %v %v", ex, ok)
			}
		})
	}
}

func TestExcusesJSRequiresExactName(t *testing.T) {
	l, err := Parse([]byte(`[{"test":"tests","owner":"dana","receipt":"#5596","expires":"2026-10-07"}]`))
	if err != nil {
		t.Fatal(err)
	}
	output := " FAIL  tests/checkout.test.ts > pays\nAssertionError: expected 1 to be 2\n Tests  1 failed (1)\n"
	if ex, ok := l.Excuses(output, now); ok || len(ex) != 0 {
		t.Fatalf("a JS directory prefix must not excuse a different failure name: %v %v", ex, ok)
	}
}

func TestExcusesRejectsUnnamedFailures(t *testing.T) {
	l, err := Parse([]byte(`[
 {"test":"TestFlaky","owner":"dana","receipt":"#5596","expires":"2026-10-07"},
 {"test":"checkout.test.ts > pays","owner":"dana","receipt":"#5596","expires":"2026-10-07"}
]`))
	if err != nil {
		t.Fatal(err)
	}
	goFailure := "--- FAIL: TestFlaky (0s)\n"
	jsFailure := " FAIL  checkout.test.ts > pays\n"
	for _, tc := range []struct{ name, output string }{
		{"go build", goFailure + "FAIL\tpkg [build failed]\nFAIL\n"},
		{"go panic", goFailure + "panic: boom\nFAIL\n"},
		{"go timeout", goFailure + "panic: test timed out after 1m\nFAIL\n"},
		{"go permission denied", goFailure + "open fixture: permission denied\nFAIL\n"},
		{"go later command", goFailure + "FAIL\nvet: unused variable\n"},
		{"js build", jsFailure + "error during build:\n Tests  1 failed (1)\n"},
		{"js with panic", jsFailure + "panic: boom\n Tests  1 failed (1)\n"},
		{"js timeout", jsFailure + "Test timeout of 30000ms exceeded.\n Tests  1 failed (1)\n"},
		{"js unnamed", " Tests  1 failed (1)\n"},
		{"js no summary", jsFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ex, ok := l.Excuses(tc.output, now); ok || len(ex) != 0 {
				t.Fatalf("unnamed failure should not be excused: %v %v", ex, ok)
			}
		})
	}
}

func TestExcuses(t *testing.T) {
	l, _ := Parse([]byte(goodLedger))
	if ex, ok := l.Excuses("--- FAIL: TestFlaky (0.00s)\n    --- FAIL: TestFlaky/sub (0.00s)\nFAIL\nFAIL\tpkg\t0.01s\n", now); !ok || len(ex) != 1 || ex[0].Test != "TestFlaky" {
		t.Errorf("unexpired entry (and its subtest) should excuse: %v %v", ex, ok)
	}
	if _, ok := l.Excuses(failTwo, now); ok {
		t.Error("a failing test with no entry must still fail")
	}
	if _, ok := l.Excuses("--- FAIL: TestOld (0.00s)\nFAIL\n", now); ok {
		t.Error("an expired entry excuses nothing")
	}
	if _, ok := (Ledger{}).Excuses("--- FAIL: TestFlaky (0.00s)\nFAIL\n", now); ok {
		t.Error("an empty ledger excuses nothing")
	}
	// An unexcusable run (here a build failure) is never excused, whatever the ledger holds.
	if _, ok := l.Excuses("--- FAIL: TestFlaky (0s)\nFAIL\tpkg [build failed]\n", now); ok {
		t.Error("output the parser rejects must not be excused")
	}
}
