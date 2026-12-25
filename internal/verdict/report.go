package verdict

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/marker"
)

const workerRecorderLine = "\nRecorded by: worker slot\n"

const reportBodyHeading = "\n### Verdict body\n\n"

// reportHeader opens a report. A review-cross report carries its reviewer
// harness in the marker, so each harness keeps its own durable comment at a
// head (#3328, #5256); every other kind is keyed by kind and SHA alone.
func reportHeader(kind, verdict, sha, harness string) string {
	return fmt.Sprintf("%s\n### Verdict report\n\nKind: `%s`\n\nVerdict: **%s**\n\nReviewed SHA: `%s`\n", marker.ReportHarness(kind, sha, markerHarness(kind, harness)), kind, verdict, sha)
}

// markerHarness is the harness that joins a report's marker identity: the
// cross harness when it is marker-safe, else "" (the plain marker).
func markerHarness(kind, harness string) string {
	if kind == ReviewCross && marker.ReportHarnessName(harness) {
		return harness
	}
	return ""
}

// reportHarnessPrefix opens the optional line right after the report header that
// names the reviewer harness. A cross-harness check reads it back, so a report
// recovered on a clone without the local record still says who reviewed.
const reportHarnessPrefix = "\nReviewer harness: `"

func reportHarnessLine(harness string) string {
	return reportHarnessPrefix + harness + "`\n"
}

// reportHarness reads the harness line that directly follows the header; ""
// for a report without one (the older format).
func reportHarness(text, header string) string {
	rest, ok := strings.CutPrefix(strings.TrimPrefix(text, header), reportHarnessPrefix)
	if !ok {
		return ""
	}
	name, _, ok := strings.Cut(rest, "`\n")
	if !ok || strings.ContainsAny(name, "\n`") {
		return ""
	}
	return name
}

// RenderReport renders the durable, human-readable report for a recorded verdict.
// artifacts names paths the caller has checked exist.
// The final JSON block has the existing ParseBody shape, not the store's shape.
func RenderReport(r Record, artifacts []string) string {
	if r.Joint != "" && IsCoreReview(r.Kind) {
		r.Kind = ReviewCombined
	}
	var out strings.Builder
	out.WriteString(reportHeader(r.Kind, r.Verdict, r.Sha, r.Harness))
	if r.Harness != "" {
		out.WriteString(reportHarnessLine(r.Harness))
	}
	if r.FromWorker {
		out.WriteString(workerRecorderLine)
	}
	// A repeated verdict can supersede an intervening combined or independent
	// review even when the prose is identical. A retry of the same stored
	// verdict keeps the same stamp, so it remains an idempotent post.
	if (IsCoreReview(r.Kind) || r.Kind == ReviewCombined) && r.RecordedAt != "" {
		fmt.Fprintf(&out, "\nRecorded at: %s\n", r.RecordedAt)
	}
	section := "Summary"
	if r.Kind == QA {
		section = "Checks run"
	}
	fmt.Fprintf(&out, "\n### %s\n\n%s\n", section, marker.ReportProse(reportOrNone(r.Summary)))
	compact := r.Verdict == Pass
	if !compact || len(r.Findings) > 0 {
		out.WriteString("\n### Findings by severity\n")
		for _, severity := range severities {
			if compact {
				has := false
				for _, f := range r.Findings {
					has = has || f.Severity == severity
				}
				if !has {
					continue
				}
			}
			fmt.Fprintf(&out, "\n### %s\n\n", strings.ToUpper(severity[:1])+severity[1:])
			found := false
			for _, f := range r.Findings {
				if f.Severity != severity {
					continue
				}
				found = true
				disposition := "deferred"
				if f.IsBlocking() {
					disposition = "blocking"
				} else if f.Severity == "info" {
					disposition = "informational"
				}
				if f.Overrides() {
					disposition += ", overrides " + f.Severity + " default"
				}
				fmt.Fprintf(&out, "- **%s** (%s)%s\n", marker.ReportProse(f.Title), disposition, reportLocation(f.File, f.Line))
				reportDetail(&out, f.Detail)
				if f.Fix != "" {
					reportDetail(&out, "Expected: "+f.Fix)
				}
				if f.Patch != "" {
					// A file detail's section scanner does not parse code fences.
					// Indent both fence and body so raw patch headings stay inside
					// Reports, while Markdown still displays the original patch.
					fmt.Fprintf(&out, "\n  %sdiff\n  %s\n  %s\n", reportFence(f.Patch), strings.ReplaceAll(strings.TrimRight(f.Patch, "\n"), "\n", "\n  "), reportFence(f.Patch))
				}
			}
			if !found {
				out.WriteString("None.\n")
			}
		}
	}
	if !compact || len(r.Declined) > 0 {
		out.WriteString("\n### Declined findings\n\n")
		if len(r.Declined) == 0 {
			out.WriteString("None.\n")
		}
		for _, d := range r.Declined {
			fmt.Fprintf(&out, "- **%s**%s\n", marker.ReportProse(d.Title), reportLocation(d.File, d.Line))
			reportDetail(&out, d.Detail)
		}
	}
	if !compact || len(r.Items) > 0 {
		out.WriteString("\n### Item verdicts\n\n")
		if len(r.Items) == 0 {
			out.WriteString("None.\n")
		}
		for _, it := range r.Items {
			fmt.Fprintf(&out, "- %s: **%s**\n", marker.ReportProse(it.ID), it.Verdict)
		}
	}
	if r.Kind == QA || len(artifacts) > 0 {
		out.WriteString("\n### Artifacts\n\n")
		if len(artifacts) == 0 {
			out.WriteString("None recorded.\n")
		}
		for _, path := range artifacts {
			fmt.Fprintf(&out, "- `%s`\n", marker.ReportProse(path))
		}
	}
	findings := r.Findings
	if findings == nil {
		findings = []Finding{}
	}
	// Body.Verdict is excluded from its JSON, so include the recorded verdict
	// explicitly while preserving the producer's unmodified body fields.
	payload := struct {
		Verdict string `json:"verdict"`
		Body
	}{r.Verdict, Body{Summary: r.Summary, Findings: findings, Items: r.Items, Declined: r.Declined}}
	// A markdown snippet for a report, not a state file: jsonx byte-compat does not apply.
	raw, _ := json.MarshalIndent(payload, "", "  ") // these field types cannot fail
	fence := reportFence(string(raw))
	out.WriteString(reportBodyHeading)
	fmt.Fprintf(&out, "%sjson\n%s\n%s\n", fence, raw, fence)
	return out.String()
}

func reportOrNone(text string) string {
	if text == "" {
		return "None recorded."
	}
	return text
}

func reportLocation(file string, line int) string {
	if file == "" {
		return ""
	}
	if line > 0 {
		file += fmt.Sprintf(":%d", line)
	}
	return " — `" + marker.ReportProse(file) + "`"
}

func reportDetail(out *strings.Builder, detail string) {
	if detail != "" {
		fmt.Fprintf(out, "  %s\n", strings.ReplaceAll(detail, "\n", "\n  "))
	}
}

func reportFence(text string) string {
	fence := "```"
	for strings.Contains(text, fence) {
		fence += "`"
	}
	return fence
}
