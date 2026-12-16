package gatereport

import (
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/landing"
)

func TestRenderReportMerged(t *testing.T) {
	got := RenderReport(landing.GateResult{Verdict: landing.GatePass, SHA: "abc1234", Verified: []string{"go test ./internal/verdict", "bash test/fast.sh"}})
	want := "<!-- rota:report gate sha=abc1234 -->\n### Gate report\n\nKind: `gate`\n\nOutcome: **pass**\n\nReviewed SHA: `abc1234`\n\n### Checks run\n\n- `go test ./internal/verdict`\n- `bash test/fast.sh`\n"
	if got != want {
		t.Fatalf("gate report:\n%s\nwant:\n%s", got, want)
	}
	if strings.Contains(got, "Refusal") {
		t.Fatal("successful report claims a refusal")
	}
}

func TestRenderReportRefused(t *testing.T) {
	got := RenderReport(landing.GateResult{
		Verdict: landing.GateReviewMissing, SHA: "def5678", VerifySkipped: true,
		Err: "review-quality is missing at head", Hint: "Run rota-review on the current head.",
	})
	want := "<!-- rota:report gate sha=def5678 -->\n### Gate report\n\nKind: `gate`\n\nOutcome: **review-missing**\n\nReviewed SHA: `def5678`\n\n### Checks run\n\nVerification skipped.\n\n### Refusal\n\nreview-quality is missing at head\n\n### Next step\n\nRun rota-review on the current head.\n\nLocal gate verdict: [ledger](.rota/ledger.jsonl). Full output stays on the gate host.\n"
	if got != want {
		t.Fatalf("refusal report:\n%s\nwant:\n%s", got, want)
	}
	if got := RenderReport(landing.GateResult{Verdict: landing.GateReviewMissing, SHA: "def5678"}); !strings.Contains(got, "No completed checks recorded.") {
		t.Fatal("gate report claims checks ran without recorded verification")
	}
}

func TestRenderReportProtectsFileSections(t *testing.T) {
	got := RenderReport(landing.GateResult{
		Verdict: landing.GateVerifyFailed, SHA: "abc1234", Verified: []string{"printf 'check\n## Check heading'"},
		Err: "command failed:\n## Error heading\n<!-- rota:report gate sha=fake -->", Hint: "Retry:\n## Hint heading",
	})
	for i, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(line, "## ") || (i > 0 && strings.HasPrefix(line, "<!-- rota:report ")) {
			t.Errorf("line %d escaped its report: %s", i+1, line)
		}
	}
}

func TestPublicGateTextPreservesURL(t *testing.T) {
	for _, tt := range []struct {
		text, want string
	}{
		{"PR https://github.com/l4ci/rota/pull/5 is stale", "PR https://github.com/l4ci/rota/pull/5 is stale"},
		{"PR http://github.com/l4ci/rota/pull/5 is stale", "PR http://github.com/l4ci/rota/pull/5 is stale"},
		{"PR HTTPS://github.com/l4ci/rota/pull/5 is stale", "PR HTTPS://github.com/l4ci/rota/pull/5 is stale"},
		{"file:///var/private/x", "file:[local path]"},
		{"ssh://host/var/x", "ssh:[local path]"},
		{"otherhttps://host/var/x", "otherhttps:[local path]"},
	} {
		t.Run(tt.text, func(t *testing.T) {
			if got := publicGateText(tt.text); got != tt.want {
				t.Fatalf("publicGateText(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

func TestPublicGateTextRedactsLocalPaths(t *testing.T) {
	for _, tt := range []struct {
		name, text, want string
	}{
		{"absolute", "/var/private/result", "[local path]"},
		{"home", "retry ~/private/result", "retry [local path]"},
		{"drive backslash", `retry C:\Users\alice\repo`, "retry [local path]"},
		{"drive slash", "retry C:/Users/alice/repo", "retry [local path]"},
		{"quoted", `"C:\Users\alice\repo"`, `"[local path]"`},
		{"assignment", "log=/var/private/result", "log=[local path]"},
		{"parenthesis", "log (/var/private/result)", "log ([local path])"},
		{"colon", "log:/var/private/result", "log:[local path]"},
		{"URL beside path", "PR https://github.com/l4ci/rota/pull/5 log:/var/private/result", "PR https://github.com/l4ci/rota/pull/5 log:[local path]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := publicGateText(tt.text); got != tt.want {
				t.Fatalf("publicGateText(%q) = %q, want %q", tt.text, got, tt.want)
			}
		})
	}
}

func TestRenderReportRedactsGateOutput(t *testing.T) {
	const token = "ghp_1234567890abcdefghijklmnopqrstuv"
	got := RenderReport(landing.GateResult{
		Verdict: landing.GateVerifyFailed, SHA: "abc1234",
		Verified: []string{"go test /home/alice/private/pkg --token=" + token},
		Err:      "verification failed /tmp/rota-train-123/log log:/var/private/result " + token + "\nRAW OUTPUT MUST STAY LOCAL",
		Hint:     "retry from /home/alice/work/repo or C:\\Users\\alice\\repo " + token + " " + strings.Repeat("x", 4000),
	})
	for _, secret := range []string{token, "/home/alice", "/tmp/rota-train", "/var/private", `C:\Users`, "RAW OUTPUT MUST STAY LOCAL", strings.Repeat("x", 600)} {
		if strings.Contains(got, secret) {
			t.Errorf("public gate report leaked %q", secret)
		}
	}
	if !strings.Contains(got, "verification failed") || !strings.Contains(got, "](.rota/ledger.jsonl)") || len(got) > 4096 {
		t.Errorf("report must retain a short reason and local verdict pointer: %s", got)
	}
}
