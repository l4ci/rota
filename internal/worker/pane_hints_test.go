package worker

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/harness"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/usagelimit"
)

// The fast path must agree with the full classifier. A pane that supplies
// the same vocabulary without registration bypasses both prefilters.
func TestPollingHintsPreserveClassification(t *testing.T) {
	examples := []string{
		"Login expired", "NOT LOGGED IN · Please run /login",
		"• Waiting for background terminal (42s)",
		"● One more check\n\n  Do you want to proceed?\n\n❯ ",
		"Do you want to proceed?", "Allow Bash(go test) to run?",
		"API Error: Overloaded\r\nRetrying in 7 seconds", "⎿ Running…",
		"Working… (esc to interrupt)", "EſC INTERRUPT", "✻ Running tests…",
		"You’ve hit your usage limit", "YOU'VE HIT YOUR USAGE LIMIT\nAdd funds", "uſage limit reached",
		"● done\n\n--- ORCHESTRATOR (round 4) ---\nUsage limit reached\n● back",
		harness.WrapRelay(2, 1, "ROTA-DONE w3 example\nYou've hit your usage limit"),
		"⏵⏵ bypass permissions on · 2 background tasks",
	}
	for _, kind := range harness.Kinds() {
		p := harness.ResolvePane(kind)
		full := fakePane{v: p.PaneVocab()}
		for _, text := range examples {
			got, why := ClassifyPane(p, text, false, 80, host.AgentStatus{})
			want, reason := ClassifyPane(full, text, false, 80, host.AgentStatus{})
			if got != want || why != reason {
				t.Errorf("%s %q: (%s,%q), full classifier (%s,%q)", kind, text, got, why, want, reason)
			}
		}
	}
}

func TestPollingHintsFailOpen(t *testing.T) {
	// Unknown vocabulary, optional words and variable-width case folds
	// must never let a cheap negative test suppress a real match.
	for _, expr := range []string{"[", "^$", "abc|[0-9]+", "(?:hello)?", "[a-z]+", "sss", "kkk"} {
		if !compileHints([]string{expr}).possible("…") {
			t.Errorf("unsafe prefilter for %q", expr)
		}
	}
	h := compileHints([]string{"ready now|done today"})
	if h == nil || h.possible("idle") || !h.possible("READY NOW") || !h.possible("done TODAY") {
		t.Fatal("expected hints for both alternatives")
	}
}

func TestSentinelFastPathMatchesMaskedScan(t *testing.T) {
	rows := []string{"", " ", "●", "⏺ ROTA-DONE w1", "ROTA-DONE w1 <url>", "┃ ROTA-BLOCKED w3: question", "ROTA-DONE w1 first ROTA-DONE w1 second", "ROTA-BLOCKED w1:", "  next line", "plain output"}
	for _, x := range rows {
		for _, y := range rows {
			for _, gutter := range []bool{false, true} {
				text := strings.Join([]string{x, "", y}, "\n")
				a, b, c, d := scanSentinels(text, gutter, usagelimit.MayHaveRelay(text))
				w, r, ok, stale := scanSentinels(text, gutter, true)
				if a != w || b != r || c != ok || d != stale {
					t.Errorf("%q gutter %t: %q %q %t %t vs %q %q %t %t", text, gutter, a, b, c, d, w, r, ok, stale)
				}
			}
		}
	}
}

func TestActivityHintsDistinguishTerminalGlyphsFromProse(t *testing.T) {
	h := compileHints(harness.ResolvePane(harness.Claude).PaneVocab().Busy)
	for _, text := range []string{"", "R", "\xe2\x8e", "Running go test", "Running…"} {
		if h.possible(text) {
			t.Errorf("unexpected activity candidate for %q", text)
		}
	}
	for _, text := range []string{"⎿ Running…", "  ⎿ running…", "Working (EsC To InTeRrUpT)"} {
		if !h.possible(text) {
			t.Errorf("missed activity candidate for %q", text)
		}
	}
}
