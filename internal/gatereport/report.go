package gatereport

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/bugreport"
	"github.com/l4ci/rota/internal/landing"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/strutil"
)

// RenderReport describes a completed gate without changing its outcome.
func RenderReport(r landing.GateResult) string {
	var out strings.Builder
	label := "Reviewed SHA"
	if r.SHA != "" && r.SHA == r.MergeCommit {
		label = "Merge commit"
	}
	fmt.Fprintf(&out, "%s\n### Gate report\n\nKind: `gate`\n\nOutcome: **%s**\n\n%s: `%s`\n\n### Checks run\n\n", marker.Report("gate", r.SHA), r.Verdict, label, r.SHA)
	for i, check := range r.Verified {
		if i == 20 {
			out.WriteString("- Further checks are listed in the local gate output.\n")
			break
		}
		fmt.Fprintf(&out, "- `%s`\n", publicGateText(check))
	}
	if r.VerifySkipped {
		out.WriteString("Verification skipped.\n")
	} else if len(r.Verified) == 0 {
		out.WriteString("No completed checks recorded.\n")
	}
	if r.Err != "" {
		fmt.Fprintf(&out, "\n### Refusal\n\n%s\n", publicGateText(r.Err))
	}
	if r.Hint != "" {
		fmt.Fprintf(&out, "\n### Next step\n\n%s\n", publicGateText(r.Hint))
	}
	if r.Err != "" || r.Hint != "" {
		out.WriteString("\nLocal gate verdict: [ledger](.rota/ledger.jsonl). Full output stays on the gate host.\n")
	}
	return out.String()
}

// Keep the reason and next action, never the machine-captured output tail.
// Redact before clipping so a token straddling the limit cannot leak a prefix.
var localPathRE = regexp.MustCompile("(^|[\\s\"'`=(:])(?:(?i:(https?://))|[A-Za-z]:[\\\\/]|~?/)[^\\s\"'`<>),;]*")

func publicGateText(text string) string {
	text, _, _ = strings.Cut(text, "\n")
	text = localPathRE.ReplaceAllStringFunc(text, func(match string) string {
		// Keep HTTP(S) URLs; private hosts and secrets are redacted below.
		parts := localPathRE.FindStringSubmatch(match)
		if parts[2] != "" {
			return match
		}
		return parts[1] + "[local path]"
	})
	text = bugreport.Redact(text, bugreport.Env{})
	const suffix = "… (truncated; see local gate output)"
	text = strutil.Cut(text, 512, 512-utf8.RuneCountInString(suffix), suffix)
	return marker.ReportProse(text)
}
