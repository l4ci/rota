package acceptance

import (
	"reflect"
	"strings"
	"testing"
)

const legacy = "Intro.\n\n- [ ] outside list\n\n## Acceptance\n\n- [ ] first  thing\n- [x] done thing\n  * [ ] nested\n\n## Notes\n\n- [ ] not a criterion\n"

func TestNumberInOrderAndOnlyInSection(t *testing.T) {
	got, changed := Number(legacy)
	if !changed {
		t.Fatal("changed = false")
	}
	want := strings.Replace(legacy, "- [ ] first  thing", "- [ ] AC-1: first  thing", 1)
	want = strings.Replace(want, "- [x] done thing", "- [x] AC-2: done thing", 1)
	want = strings.Replace(want, "* [ ] nested", "* [ ] AC-3: nested", 1)
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	again, changed := Number(got)
	if changed || again != got {
		t.Fatal("second Number must be a no-op")
	}
}

func TestNumberKeepsIdsAndContinuesAfterMax(t *testing.T) {
	body := "## Acceptance\n- [ ] AC-1: a\n- [ ] new\n- [ ] AC-5: b\n- [ ] newer\n"
	got, _ := Number(body)
	want := "## Acceptance\n- [ ] AC-1: a\n- [ ] AC-6: new\n- [ ] AC-5: b\n- [ ] AC-7: newer\n"
	if got != want {
		t.Fatalf("got %q", got)
	}
}

func TestNumberNothingToDo(t *testing.T) {
	for _, b := range []string{"", "no section\n- [ ] x\n", "## Acceptance\n\nprose only\n"} {
		if got, changed := Number(b); changed || got != b {
			t.Errorf("%q: changed=%v got=%q", b, changed, got)
		}
	}
}

func TestParseTextAndDuplicates(t *testing.T) {
	crits, dups := Parse("## Acceptance\n- [ ] AC-1:  a   b\n- [ ] AC-1: c\n- [ ] plain\n")
	want := []Criterion{{"AC-1", "a b", 2}, {"AC-1", "c", 3}, {"", "plain", 4}}
	if !reflect.DeepEqual(crits, want) {
		t.Errorf("crits = %v", crits)
	}
	if !reflect.DeepEqual(dups, []string{"AC-1"}) {
		t.Errorf("dups = %v", dups)
	}
}

func TestIDsMatchesNumber(t *testing.T) {
	ids := IDs(legacy)
	if len(ids) != 3 || ids[0].ID != "AC-1" || ids[2].ID != "AC-3" || ids[1].Text != "done thing" {
		t.Fatalf("ids = %v", ids)
	}
}

func TestMarksRoundTrip(t *testing.T) {
	marks := []Mark{
		{"AC-10", "2026-10-07", "abc1234", "go test ./x", "ten", ""},
		{"AC-2", "2026-10-07", "abc1234", "go test ./a: b", "two · dots", ""},
	}
	note := RenderMarks(marks)
	want := "- AC-2 · 2026-10-07 · abc1234 · go test ./a: b · two · dots\n- AC-10 · 2026-10-07 · abc1234 · go test ./x · ten\n"
	if note != want {
		t.Fatalf("note = %q", note)
	}
	got := ParseMarks(note)
	if len(got) != 2 || got[0] != marks[1] || got[1] != marks[0] {
		t.Fatalf("parsed = %v", got)
	}
}

func TestUpsertReplaces(t *testing.T) {
	marks := []Mark{{"AC-1", "d", "aaaa111", "c", "t", ""}}
	marks = Upsert(marks, Mark{"AC-1", "d2", "bbbb222", "c", "t2", ""})
	marks = Upsert(marks, Mark{"AC-2", "d", "aaaa111", "c", "u", ""})
	if len(marks) != 2 || marks[0].Sha != "bbbb222" {
		t.Fatalf("marks = %v", marks)
	}
}

func TestCoverage(t *testing.T) {
	body := "## Acceptance\n- [ ] AC-1: a\n- [ ] AC-2: b changed\n- [ ] AC-3: c\n- [ ] AC-4: d\n"
	marks := []Mark{
		{"AC-1", "d", "abc1234", "t1", "a", ""},
		{"AC-2", "d", "abc1234", "t1", "b", ""},
		{"AC-3", "d", "abc1234", "t2", "c", ""},
		{"AC-9", "d", "abc1234", "t1", "gone", ""},
	}
	results := map[string]string{"t1": "PASS", "t2": "FAIL"}
	got := Coverage(body, marks, func(_, check string) (string, bool) { r, ok := results[check]; return r, ok })
	want := []Status{
		{"AC-1", "a", "abc1234:t1", "", true},
		{"AC-2", "b changed", "abc1234:t1", "changed", false},
		{"AC-3", "c", "abc1234:t2", "unproven", false},
		{"AC-4", "d", "", "", false},
		{"AC-9", "gone", "abc1234:t1", "missing", false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}

func TestAppendNumbersAfterMax(t *testing.T) {
	body := "## Problem\n\nx\n\n## Acceptance\n\n- [ ] AC-1: a\n- [x] AC-4: b\n"
	got, ok := Append(body, "first", "second")
	want := body + "- [ ] AC-5: first\n- [ ] AC-6: second\n"
	if !ok || got != want {
		t.Fatalf("ok=%v got %q", ok, got)
	}
}

func TestAppendEmptySectionKeepsBlankLine(t *testing.T) {
	got, ok := Append("## Problem\n\nx\n\n## Acceptance\n", "only")
	if want := "## Problem\n\nx\n\n## Acceptance\n\n- [ ] AC-1: only\n"; !ok || got != want {
		t.Fatalf("ok=%v got %q", ok, got)
	}
}

func TestAppendStaysInsideSection(t *testing.T) {
	got, ok := Append("## Acceptance\n- [ ] AC-1: a\n\n## Notes\n\nn\n", "b")
	if want := "## Acceptance\n- [ ] AC-1: a\n- [ ] AC-2: b\n\n## Notes\n\nn\n"; !ok || got != want {
		t.Fatalf("ok=%v got %q", ok, got)
	}
}

func TestAppendMissingSectionOrNothingToAdd(t *testing.T) {
	if got, ok := Append("no section\n", "x"); ok || got != "no section\n" {
		t.Errorf("missing section: ok=%v got %q", ok, got)
	}
	body := "## Acceptance\n- [ ] AC-1: a\n"
	if got, ok := Append(body); !ok || got != body {
		t.Errorf("no texts: ok=%v got %q", ok, got)
	}
}

// Every heading readiness accepts holds criteria: an item must not be ready
// under a heading the completion and merge gates cannot see.
func TestCriteriaUnderEveryAcceptedHeading(t *testing.T) {
	for _, head := range []string{"## Acceptance", "## Acceptance criteria", "### acceptance", "# ACCEPTANCE:", "## User acceptance"} {
		body := "- [ ] outside\n\n" + head + "\n\n- [ ] AC-2: a\n- [ ] b\n"
		tail := "\n# Next\n\n- [ ] outside\n"
		want := body[:len(body)-len("b\n")] + "AC-3: b\n"
		got, changed := Number(body + tail)
		if !changed || got != want+tail {
			t.Errorf("%s: Number = %q", head, got)
		}
		if crits, _ := Parse(body + tail); !reflect.DeepEqual(crits, []Criterion{{"AC-2", "a", 5}, {"", "b", 6}}) {
			t.Errorf("%s: Parse = %v", head, crits)
		}
		if got, ok := Append(want+tail, "c"); !ok || got != want+"- [ ] AC-4: c\n"+tail {
			t.Errorf("%s: Append = %q, %v", head, got, ok)
		}
	}
	if got := IDs("## Out of acceptance scope\n- [ ] x\n"); len(got) != 0 {
		t.Errorf("a heading that only mentions acceptance holds no criteria: %v", got)
	}
}

// A body with the canonical heading keeps its criteria there, whatever other
// accepted heading comes first.
func TestCanonicalHeadingWins(t *testing.T) {
	body := "## User acceptance\n- [ ] AC-9: note\n\n## Acceptance\n- [ ] AC-1: a\n"
	if got := IDs(body); len(got) != 1 || got[0].ID != "AC-1" {
		t.Errorf("IDs = %v, want AC-1 only", got)
	}
}

func TestCompactMarksCoverageAndRoundTrip(t *testing.T) {
	pass := func(_, _ string) (string, bool) { return "PASS", true }
	for _, compact := range []bool{false, true} {
		m := Mark{ID: "AC-1", Date: "2026-12-20", Sha: "abc1234", Check: "tests", Text: "first"}
		if compact {
			m.Fingerprint, m.Text = TextFingerprint(m.Text), ""
		}
		note := RenderMarks([]Mark{m})
		if got := RenderMarks(ParseMarks(note)); got != note {
			t.Fatalf("round trip: %q != %q", got, note)
		}
		if compact && (strings.Contains(note, "first") || !strings.Contains(note, "AC-1 [v1]")) {
			t.Fatalf("not compact: %q", note)
		}
		for _, tc := range []struct {
			body, flag string
			met        bool
		}{
			{"## Acceptance\n- [ ] AC-1: first\n", "", true},
			{"## Acceptance\n- [ ] AC-1: edited\n", "changed", false},
			{"## Acceptance\n- [ ] AC-1: first  \n", "", true},
			{"## Acceptance\n", "missing", false},
		} {
			got := Coverage(tc.body, ParseMarks(note), pass)
			if len(got) != 1 || got[0].Flag != tc.flag || got[0].Met != tc.met {
				t.Fatalf("compact=%v body=%q: %+v", compact, tc.body, got)
			}
			if compact && tc.flag == "missing" && got[0].Text != "" {
				t.Fatalf("fingerprint leaked as text: %+v", got)
			}
		}
		got := Coverage("## Acceptance\n- [ ] AC-1: first\n", ParseMarks(note), func(_, _ string) (string, bool) { return "FAIL", true })
		if got[0].Flag != "unproven" || got[0].Met {
			t.Fatalf("stale proof passed: %+v", got)
		}
	}
}

func TestCompactMarksUnambiguousLegacyDigestText(t *testing.T) {
	digest := TextFingerprint("first")
	if digest != "sha256:a7937b64b8caa58f03721bb6bacf5c78cb235febe0e70b1b84cd99541461a08e" {
		t.Fatalf("fingerprint: %q", digest)
	}
	note := "- AC-1 · d · abc1234 · tests · " + digest + "\n"
	marks := ParseMarks(note)
	if len(marks) != 1 || marks[0].Text != digest || marks[0].Fingerprint != "" {
		t.Fatalf("legacy text reinterpreted: %+v", marks)
	}
	got := Coverage("## Acceptance\n- [ ] AC-1: first\n", marks, func(_, _ string) (string, bool) { return "PASS", true })
	if got[0].Met || got[0].Flag != "changed" {
		t.Fatalf("legacy digest authorized changed text: %+v", got)
	}
	got = Coverage("## Acceptance\n- [ ] AC-1: "+digest+"\n", marks, func(_, _ string) (string, bool) { return "PASS", true })
	if !got[0].Met {
		t.Fatalf("literal legacy digest text must still pass: %+v", got)
	}
	if RenderMarks(marks) != note {
		t.Fatal("legacy rewritten")
	}
}

func TestCompactMarksMalformedFailClosed(t *testing.T) {
	valid := "- AC-1 [v1] · d · abc1234 · tests · " + TextFingerprint("first") + "\n"
	for _, bad := range []string{
		"- AC-1 [v1] · d · abc1234 · tests · first",
		"- AC-1 [v2] · d · abc1234 · tests · " + TextFingerprint("first"),
		"- AC-1 [v1] · d · abc1234 · tests",
		"- AC-1 [v1] · d ·  · tests · " + TextFingerprint("first"),
		"- AC-1 [v1] · d · abc1234 · tests · " + TextFingerprint("first") + " · extra",
	} {
		marks := ParseMarks(valid + bad + "\n")
		got := Coverage("## Acceptance\n- [ ] AC-1: first\n", marks, func(_, _ string) (string, bool) { return "PASS", true })
		if got[0].Met {
			t.Fatalf("malformed latest row passed: %q", bad)
		}
		rewritten := RenderMarks(marks)
		if RenderMarks(ParseMarks(rewritten)) != rewritten {
			t.Fatalf("malformed row not stable: %q", rewritten)
		}
	}
}

func TestCompactMarksOrderAndDecisions(t *testing.T) {
	marks := []Mark{
		{ID: "AC-2", Date: "d", Sha: DecisionSha, Check: "42", Fingerprint: TextFingerprint("second")},
		{ID: "AC-1", Date: "d", Sha: "abc1234", Check: "tests", Text: "first"},
	}
	body := "## Acceptance\n- [ ] AC-2: second\n- [ ] AC-1: first\n"
	for _, decisions := range [][]string{{"42"}, nil} {
		cover := Coverage(body, ParseMarks(RenderMarks(marks)), WithDecisions(func(_, _ string) (string, bool) { return "PASS", true }, decisions))
		if len(cover) != 2 || cover[0].Met != (len(decisions) > 0) || !cover[1].Met {
			t.Fatalf("coverage: %+v", cover)
		}
	}
}
