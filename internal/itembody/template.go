package itembody

import "regexp"

// Template levels describe presence checks only, never content quality.
const (
	Required    = "required"
	Recommended = "recommended"
	Optional    = "optional"
)

// AcceptanceHeadRe is the one grammar of the acceptance heading: readiness,
// criteria numbering, the gates and SetSection all find the section by it. The
// canonical heading wins when a body holds several. The heading text is
// "Acceptance", optionally preceded by one word ("User acceptance") and
// followed by "criteria" and a colon. A heading that only mentions acceptance
// ("Out of acceptance scope") is another section.
var AcceptanceHeadRe = regexp.MustCompile(`(?mi)^#{1,6}[ \t]+(?:[\w-]+[ \t]+)?acceptance(?:[ \t]+criteria)?[ \t]*:?[ \t]*\r?$`)

// AcceptanceHeading is the canonical form SetSection writes.
const AcceptanceHeading = "## Acceptance"

var canonicalAcceptanceRe = regexp.MustCompile(`(?m)^` + AcceptanceHeading + `[ \t]*\r?$`)

// TemplateSection is one section in the per-kind item template.
type TemplateSection struct {
	Name, Level string
	head        *regexp.Regexp
	prose       *regexp.Regexp
}

func templateSection(name, level string) TemplateSection {
	return TemplateSection{Name: name, Level: level,
		head: sectionHeading(name)}
}

var templateSections = map[string][]TemplateSection{
	"features": {
		templateSection("Summary", Optional),
		templateSection("Acceptance", Required),
		templateSection("Out of scope", Required),
		templateSection("Touches", Optional),
		templateSection("Pointers", Recommended),
		templateSection("Detail", Optional),
	},
	"bugs": {
		templateSection("Summary", Optional),
		{Name: "Repro", Level: Recommended, head: sectionHeading("Repro"), prose: regexp.MustCompile(`(?i)\brepro(?:duce|duction)?\b`)},
		{Name: "Expected", Level: Recommended, head: sectionHeading("Expected"), prose: regexp.MustCompile(`(?i)\bexpected\b`)},
		{Name: "Actual", Level: Recommended, head: sectionHeading("Actual"), prose: regexp.MustCompile(`(?i)\bactual\b`)},
		templateSection("Acceptance", Optional),
		templateSection("Out of scope", Optional),
		templateSection("Touches", Optional),
		templateSection("Pointers", Recommended),
		templateSection("Detail", Optional),
	},
	"tasks": {
		templateSection("Summary", Optional),
		templateSection("Acceptance", Optional),
		templateSection("Out of scope", Optional),
		templateSection("Touches", Optional),
		templateSection("Pointers", Recommended),
		templateSection("Detail", Optional),
	},
}

// Template returns an independent copy of the kind's section table.
// Pointers is recommended only when file paths are named in the body.
func Template(kind, tag string) []TemplateSection {
	sections := append([]TemplateSection(nil), templateSections[kind]...)
	if kind == "features" && tag == "Major" {
		for i := range sections {
			if sections[i].Name == "Touches" {
				sections[i].Level = Recommended
			}
		}
	}
	return sections
}

var (
	urlMentionRe  = regexp.MustCompile(`(?i)https?://\S+`)
	fileMentionRe = regexp.MustCompile(`(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.*-]+\.[A-Za-z0-9_*.-]+|\b[A-Za-z0-9_-]+\.(?:[A-Za-z]{2,10}|[chrs])\b|\b(?:Makefile|Dockerfile|README|LICENSE|VERSION)\b`)
)

// CheckTemplate lists each missing required or recommended section. Bugs may
// describe repro/expected/actual in the description before the first heading.
func CheckTemplate(kind, tag, body string) []TemplateSection {
	description := body
	if loc := viewBody(body).heading(anyHeadRe, 0); loc != nil {
		description = body[:loc[0]]
	}
	var missing []TemplateSection
	for _, section := range Template(kind, tag) {
		if section.Level == Optional || (section.Name == "Pointers" && !fileMentionRe.MatchString(urlMentionRe.ReplaceAllString(body, ""))) {
			continue
		}
		if _, ok := Section(body, section.head); ok {
			continue
		}
		if section.prose != nil && section.prose.MatchString(description) {
			continue
		}
		missing = append(missing, section)
	}
	return missing
}
