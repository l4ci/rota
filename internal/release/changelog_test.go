package release

import (
	"errors"
	"testing"
)

func TestUpdateChangelogRefusesUnreleased(t *testing.T) {
	for _, heading := range []string{
		"## Unreleased", "## unreleased", "## UNRELEASED — soon", "## Unreleased\n",
		"## [Unreleased]", "## [unreleased]", "## [UNRELEASED] — soon",
		"## [Unreleased](https://example.com/compare/v1.0.0...HEAD)",
	} {
		content := "# Changelog\n\n" + heading + "\n\n- stale\n\n## v1.0.0 — 2020-01-01\n\nold\n"
		out, err := UpdateChangelog(content, true, "1.1.0", "2026-01-01", "- new")
		if !errors.Is(err, ErrUnreleased) || out != "" {
			t.Errorf("%q: out %q err %v, want ErrUnreleased", heading, out, err)
		}
	}
}

func TestUpdateChangelogIgnoresUnreleasedMentions(t *testing.T) {
	for _, content := range []string{
		"# Changelog\n\n- fold the ## Unreleased block\n- Unreleased things\n",
		"# Changelog\n\n### Unreleased\n",
		"# Changelog\n\n## Unreleasedish notes\n\n",
		"# Changelog\n\n    ## Unreleased\n",
		"# Changelog\n\n- fold the ## [Unreleased] block\n",
		"# Changelog\n\n### [Unreleased]\n",
		"# Changelog\n\n## [Unreleasedish] notes\n\n",
		"# Changelog\n\n    ## [Unreleased]\n",
		"# Changelog\n\n## [Released]\n",
	} {
		if _, err := UpdateChangelog(content, true, "1.1.0", "2026-01-01", "- new"); err != nil {
			t.Errorf("%q: %v", content, err)
		}
	}
}

func TestUpdateChangelogNoUnreleasedUnchanged(t *testing.T) {
	out, err := UpdateChangelog("# Changelog\n\n## v1.0.0 — 2020-01-01\n\nold\n", true, "1.1.0", "2026-01-01", "- new")
	want := "# Changelog\n\n## v1.1.0 — 2026-01-01\n\n- new\n\n## v1.0.0 — 2020-01-01\n\nold\n"
	if err != nil || out != want {
		t.Errorf("out %q err %v", out, err)
	}
}

func TestUpdateChangelogCopiesNewestHeading(t *testing.T) {
	content := "# Changelog\n\n## v1.0.0, 2025-01-01\n\nold\n\n## v0.9.0 — 2024-01-01\n\nolder\n"
	want := "# Changelog\n\n## v1.1.0, 2026-01-01\n\n- new\n\n## v1.0.0, 2025-01-01\n\nold\n\n## v0.9.0 — 2024-01-01\n\nolder\n"
	out, err := UpdateChangelog(content, true, "1.1.0", "2026-01-01", "- new")
	if err != nil || out != want {
		t.Fatalf("out %q err %v, want %q", out, err, want)
	}
}

func TestUpdateChangelogHeadingShapes(t *testing.T) {
	for _, c := range []struct{ name, content, heading string }{
		{"comma", "## v1.0.0, 2025-01-01\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"prerelease", "## v1.0.0-rc1, 2025-01-01\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"build metadata", "## v1.0.0+build.2, 2025-01-01\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"prerelease and build", "## v1.0.0-rc.1+build.2, 2025-01-01\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"date annotation", "## v1.0.0, 2025-01-01 (yanked)\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"trailing whitespace", "## v1.0.0, 2025-01-01 \t\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"qualified annotated version", "## v1.0.0-rc.1+build.2, 2025-01-01 (yanked)\n\nold\n", "## v1.1.0, 2026-01-01"},
		{"em dash", "## v1.0.0 — 2025-01-01\n\nold\n", "## v1.1.0 — 2026-01-01"},
		{"empty", "", "## v1.1.0 — 2026-01-01"},
		{"custom separator", "## v1.0.0\t|\t2025-01-01\n\nold\n", "## v1.1.0\t|\t2026-01-01"},
		{"comma CRLF", "## v1.0.0, 2025-01-01\r\n\r\nold\r\n", "## v1.1.0, 2026-01-01"},
		{"newest em dash wins", "## v1.0.0 — 2025-01-01\n\n## v0.9.0, 2024-01-01\n", "## v1.1.0 — 2026-01-01"},
		{"unrecognisable version", "## vNext, 2025-01-01\n\n## v0.9.0, 2024-01-01\n", "## v1.1.0 — 2026-01-01"},
		{"unrecognisable date", "## v1.0.0, yesterday\n\n## v0.9.0, 2024-01-01\n", "## v1.1.0 — 2026-01-01"},
		{"missing date", "## v1.0.0\n\nReleased 2025-01-01\n\n## v0.9.0, 2024-01-01\n", "## v1.1.0 — 2026-01-01"},
		{"no version heading", "## Release, 2025-01-01\n\nold\n", "## v1.1.0 — 2026-01-01"},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, err := UpdateChangelog(c.content, true, "1.1.0", "2026-01-01", "- new")
			want := c.heading + "\n\n- new\n\n" + c.content
			if err != nil || out != want {
				t.Fatalf("out %q err %v, want %q", out, err, want)
			}
		})
	}
}

func TestUpdateChangelogPlacement(t *testing.T) {
	const section = "## v1.1.0 — 2026-01-01\n\n- new\n\n"
	const old = "## v1.0.0 — 2020-01-01\n\nold\n"
	for name, c := range map[string]struct{ in, want string }{
		"intro":                  {"# Changelog\n\nIntro.\n\nMore.\n\n" + old, "# Changelog\n\nIntro.\n\nMore.\n\n" + section + old},
		"intro touches release":  {"# Changelog\nIntro.\n" + old, "# Changelog\nIntro.\n\n" + section + old},
		"no blank under the H1":  {"# Changelog\n" + old, "# Changelog\n\n" + section + old},
		"intro, no release yet":  {"# Changelog\n\nIntro.\n", "# Changelog\n\nIntro.\n\n" + section},
		"H1 only":                {"# Changelog\n", "# Changelog\n\n" + section},
		"H1 without newline":     {"# Changelog", "# Changelog\n\n" + section},
		"no H1":                  {old, section + old},
		"subheading in preamble": {"# Changelog\n\n### Format\n\nText.\n\n" + old, "# Changelog\n\n### Format\n\nText.\n\n" + section + old},
	} {
		out, err := UpdateChangelog(c.in, true, "1.1.0", "2026-01-01", "- new")
		if err != nil || out != c.want {
			t.Errorf("%s: out %q err %v, want %q", name, out, err, c.want)
		}
	}
}

func TestUpdateChangelogNewFileAndDuplicate(t *testing.T) {
	out, err := UpdateChangelog("", false, "1.1.0", "2026-01-01", "- new")
	if want := "# Changelog\n\n## v1.1.0 — 2026-01-01\n\n- new\n\n"; err != nil || out != want {
		t.Errorf("new file: out %q err %v", out, err)
	}
	if _, err := UpdateChangelog(out, true, "1.1.0", "2026-01-01", "- new"); !errors.Is(err, ErrSectionExists) {
		t.Errorf("duplicate: %v", err)
	}
}
