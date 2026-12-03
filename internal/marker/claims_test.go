package marker

import (
	"strings"
	"testing"
	"time"
)

func TestClaimHistoryRoundTripsNonUTCInstant(t *testing.T) {
	at := time.Date(2026, 1, 2, 15, 4, 5, 123456789, time.FixedZone("", 2*3600))
	line := ClaimHistory("dana@1", at, "c9")
	if !strings.Contains(line, "2026-01-02T13:04:05.123456789Z") {
		t.Fatalf("claim-history line not UTC: %q", line)
	}
	id, got, cid, ok := ParseClaimHistory(Release("dana@1") + "\n" + line)
	if !ok || id != "dana@1" || cid != "c9" {
		t.Fatalf("parse = %q %q ok=%v", id, cid, ok)
	}
	if !got.Equal(at) || got.Nanosecond() != at.Nanosecond() {
		t.Fatalf("instant changed: got %v want %v", got, at)
	}
}

func TestParseClaimHistoryOffsetAndMalformed(t *testing.T) {
	rel := Release("dana@1")
	line := func(ts string) string { return "<!-- rota:claim-history dana@1 " + ts + " c9 -->" }
	_, got, _, ok := ParseClaimHistory(rel + "\n" + line("2026-01-02T15:04:05.5+02:00"))
	if !ok || !got.Equal(time.Date(2026, 1, 2, 13, 4, 5, 500000000, time.UTC)) {
		t.Fatalf("stored offset: got %v ok=%v", got, ok)
	}
	// A malformed line is skipped; a later good line still wins.
	_, got, cid, ok := ParseClaimHistory(rel + "\n" + line("not-a-time") + "\n" +
		"<!-- rota:claim-history dana@1 2026-01-02T13:04:05Z c10 -->")
	if !ok || cid != "c10" || got.IsZero() {
		t.Fatalf("skip malformed: cid=%q ok=%v", cid, ok)
	}
	if _, _, _, ok := ParseClaimHistory(rel + "\n" + line("not-a-time")); ok {
		t.Fatal("malformed time reported a claim")
	}
}
