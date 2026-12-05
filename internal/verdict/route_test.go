package verdict

import "testing"

func TestProducerNext(t *testing.T) {
	cases := []struct{ kind, v, want string }{
		{ReviewSpec, Pass, NextQuality},
		{ReviewSpec, Concerns, NextQuality},
		{ReviewSpec, Fail, NextReport},
		{ReviewQuality, Pass, NextReport},
		{ReviewQuality, Fail, NextReport},
		{SecondOpinion, Concerns, NextReport},
		{QA, InfraFail, NextReport},
	}
	for _, c := range cases {
		if got := ProducerNext(Record{Kind: c.kind, Verdict: c.v}, nil); got != c.want {
			t.Errorf("ProducerNext(%s, %s) = %s, want %s", c.kind, c.v, got, c.want)
		}
	}
}

func TestProducerNextQualityPartner(t *testing.T) {
	const head, old = "aaaaaaa", "bbbbbbb"
	for _, tc := range []struct {
		name, quality, sha, want string
		recovered                bool
	}{
		{"quality passed", Pass, head, NextReport, false},
		{"quality concerns", Concerns, head, NextReport, false},
		{"quality failed", Fail, head, NextReport, false},
		{"stale quality", Pass, old, NextQuality, false},
		{"recovered quality cannot supplement local spec", Pass, head, NextQuality, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := Record{Kind: ReviewSpec, Verdict: Pass, Sha: head}
			list := []Record{{Kind: ReviewQuality, Verdict: tc.quality, Sha: tc.sha, FromReport: tc.recovered}, spec}
			if got := ProducerNext(spec, list); got != tc.want {
				t.Errorf("next = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDebugNext(t *testing.T) {
	cases := []struct {
		v      string
		failed int
		want   string
	}{
		{Pass, 0, NextComplete},
		{Pass, 5, NextComplete},
		{Fail, 1, NextHypothesize},
		{Fail, 2, NextHypothesize},
		{Fail, 3, NextHalt},
		{Fail, 4, NextHalt},
	}
	for _, c := range cases {
		if got := DebugNext(c.v, c.failed); got != c.want {
			t.Errorf("DebugNext(%s, %d) = %s, want %s", c.v, c.failed, got, c.want)
		}
	}
}

// TestRouteTable is the contract's routing table, row by row.
func TestRouteTable(t *testing.T) {
	off := Settings{QAGate: "advisory"}
	blocking := Settings{QAGate: "blocking"}
	unset := Settings{}
	cases := []struct {
		consumer string
		s        Settings
		v, want  string
	}{
		{"ship-review", off, Pass, NextContinue},
		{"ship-review", off, Concerns, NextAsk},
		{"ship-review", off, Fail, NextStop},

		{"ship-second-opinion", off, Pass, NextContinue},
		{"ship-second-opinion", off, Concerns, NextAsk},

		{"ship-qa", off, Pass, NextContinue},
		{"ship-qa", off, Concerns, NextSurface},
		{"ship-qa", off, InfraFail, NextSurface},
		{"ship-qa", unset, Fail, NextSurface}, // qa.gate defaults to advisory
		{"ship-qa", blocking, Pass, NextContinue},
		{"ship-qa", blocking, Concerns, NextAsk},
		{"ship-qa", blocking, Fail, NextStop},
		{"ship-qa", blocking, InfraFail, NextSurface},

		{"queue", off, Pass, NextAsk},
		{"queue", off, Concerns, NextRequestChanges},
	}
	for _, c := range cases {
		if got := Route(c.consumer, c.v, c.s); got != c.want {
			t.Errorf("Route(%s, %s, %+v) = %s, want %s", c.consumer, c.v, c.s, got, c.want)
		}
	}
}

func TestAdvisory(t *testing.T) {
	if Advisory("ship-review", Settings{QAGate: "advisory"}) {
		t.Error("ship-review is never advisory")
	}
	if Advisory("ship-second-opinion", Settings{}) {
		t.Error("second opinion is never advisory")
	}
	if !Advisory("ship-qa", Settings{QAGate: "advisory"}) || Advisory("ship-qa", Settings{QAGate: "blocking"}) {
		t.Error("qa is advisory unless qa.gate is blocking")
	}
}

func TestForConsumer(t *testing.T) {
	list := []Record{rec(ReviewSpec, Fail, "a"), rec(SecondOpinion, Concerns, "a"), rec(QA, InfraFail, "a")}
	for consumer, want := range map[string]string{
		"ship-review":         ReviewSpec,
		"queue":               ReviewSpec,
		"ship-second-opinion": SecondOpinion,
		"ship-qa":             QA,
	} {
		if r, ok := ForConsumer(consumer, list); !ok || r.Kind != want {
			t.Errorf("%s read %q", consumer, r.Kind)
		}
	}
	if _, ok := ForConsumer("ship-qa", list[:2]); ok {
		t.Error("missing qa verdict found")
	}
}
