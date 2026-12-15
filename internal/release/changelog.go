package release

import (
	"errors"
	"regexp"
	"strings"

	"github.com/l4ci/rota/internal/pystr"
)

// ErrSectionExists: the changelog already has a section for the version.
var ErrSectionExists = errors.New("changelog already has a section for this version")

// ErrUnreleased: the changelog still holds a `## Unreleased` or `## [Unreleased]`
// section, whose entries the new release section would leave behind to ship again.
var ErrUnreleased = errors.New("changelog has an Unreleased section")

var (
	h1Re = regexp.MustCompile(`^#\s+\S`)
	// unreleasedRe: a plain or bracketed Unreleased heading, any case, at the line start.
	unreleasedRe = regexp.MustCompile(`(?mi)^## \[?unreleased\b`)
)

// UpdateChangelog is the body of hv-release-update-changelog: it returns the
// changelog text with a `## v<version> — <today>` section for notes added.
// exists is false for a missing file, which gets a fresh `# Changelog`.
func UpdateChangelog(content string, exists bool, version, today, notes string) (string, error) {
	section := "## v" + version + " — " + today + "\n\n" + pystr.Rstrip(notes) + "\n\n"
	if !exists {
		return "# Changelog\n\n" + section, nil
	}
	if regexp.MustCompile(`(?m)^## v` + regexp.QuoteMeta(version) + `\b`).MatchString(content) {
		return "", ErrSectionExists
	}
	if unreleasedRe.MatchString(content) {
		return "", ErrUnreleased
	}
	if !h1Re.MatchString(strings.TrimLeft(content, "\n")) {
		return section + content, nil
	}
	// Before the first release section, so a preamble stays above it; at the
	// end when there is none.
	pos := len(content)
	if m := h2Re.FindStringIndex(content); m != nil {
		pos = m[0]
	}
	return strings.TrimRight(content[:pos], "\n") + "\n\n" + section + content[pos:], nil
}
