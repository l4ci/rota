package milestone

import (
	"strings"

	"github.com/l4ci/rota/internal/frontmatter"
	"github.com/l4ci/rota/internal/pystr"
)

// NormalizeText gives milestone plans LF line endings and one trailing newline.
func NormalizeText(text string) string {
	return strings.TrimRight(pystr.UniversalNewlines(text), "\n") + "\n"
}

// PrepareText normalises a plan, checks its frontmatter ID and keeps the
// authoritative status. Missing and repeated status fields remain legal;
// every occurrence is set so the effective parsed status cannot drift.
func PrepareText(id, text, status string) (string, error) {
	text = NormalizeText(text)
	if err := checkTextID(id, text); err != nil {
		return "", err
	}
	start, end, _, _ := frontmatter.Fence(text) // checkTextID found a closed block
	lines := strings.Split(text[start:end], "\n")
	found := false
	for i, line := range lines {
		// Match keys exactly as frontmatter.Parse does, including whitespace.
		key, _, hasValue := strings.Cut(line, ":")
		if hasValue && strings.TrimSpace(key) == "status" {
			lines[i] = "status: " + status
			found = true
		}
	}
	if found {
		text = text[:start] + strings.Join(lines, "\n") + text[end:]
	} else {
		text, _ = frontmatter.SetField(text, "status", status, "id")
	}
	return text, nil
}
