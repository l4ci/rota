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
	unreleasedRe     = regexp.MustCompile(`(?mi)^## \[?unreleased\b`)
	releaseHeadingRe = regexp.MustCompile(`(?m)^## v[^\r\n]*`)
	// Version qualifiers and date annotations stay outside the separator capture.
	headingSeparatorRe = regexp.MustCompile(`^## v[0-9]+\.[0-9]+\.[0-9]+\b` +
		`(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?` +
		`(.*?)[0-9]{4}-[0-9]{2}-[0-9]{2}\b.*$`)
)

// UpdateChangelog is the body of hv-release-update-changelog: it returns the
// changelog text with a new release section for notes added. Its heading copies
// the newest entry's version/date separator, defaulting to an em dash.
// exists is false for a missing file, which gets a fresh `# Changelog`.
func UpdateChangelog(content string, exists bool, version, today, notes string) (string, error) {
	separator := " — "
	if exists {
		// Inspect only the first entry: an unrecognisable newest heading must
		// fall back to the default rather than borrow an older entry's style.
		if m := headingSeparatorRe.FindStringSubmatch(releaseHeadingRe.FindString(content)); m != nil {
			separator = m[1]
		}
	}
	section := "## v" + version + separator + today + "\n\n" + pystr.Rstrip(notes) + "\n\n"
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
