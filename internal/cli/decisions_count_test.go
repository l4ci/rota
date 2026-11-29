package cli

import (
	"strings"
	"testing"
)

const countedDecisions = `# Decisions

## Net

### TLS only

Use TLS.

*Why.* Safety.

**Forbids.** Plaintext.

**Permits.** Pinning.

## Lists

### First

*Why.* a.

**Forbids.**
- one
- **Two** — titled
- three

**Permits.**
- four

### Second

*Why.* b.

**Forbids.** x.

**Permits.** y.

### Lifted

*Why.* c.

**Forbids.** x.

**Permits.** y.

*Status.* Retired 2026-10-01. Gone.

## Prose

- **Not a decision** — a list item outside any entry.
`

func TestDecisionsListsCountActiveDecisions(t *testing.T) {
	dir := decProject(t, countedDecisions, "")

	got := knNew(t, dir, "", "decisions", "topics")
	if want := "Net: 1 decisions\nLists: 2 decisions\nProse: 0 decisions"; got.rc != 0 || strings.TrimSpace(got.stdout) != want {
		t.Errorf("topics: rc %d\n%s%s", got.rc, got.stdout, got.stderr)
	}
	got = knNew(t, dir, "", "decisions", "stats")
	if got.rc != 0 || !strings.HasPrefix(got.stdout, "Net: 1 decisions, ") || !strings.Contains(got.stdout, "\nLists: 2 decisions, ") {
		t.Errorf("stats: rc %d\n%s%s", got.rc, got.stdout, got.stderr)
	}
	// Both keys: `bullets` stays, since the contract only changes additively.
	for _, verb := range []string{"topics", "stats"} {
		got = knNew(t, dir, "", "decisions", verb, "--json")
		flat := strings.Join(strings.Fields(got.stdout), "")
		if got.rc != 0 || !strings.Contains(flat, `"name":"Lists","bullets":2,"decisions":2`) {
			t.Errorf("%s --json: rc %d\n%s%s", verb, got.rc, got.stdout, got.stderr)
		}
	}
}

func TestDecisionsViewNamesDecisions(t *testing.T) {
	row, _ := buildBrowser(t, decisionsView, viewTopicData("Net")).current()
	if !strings.Contains(row.Preview, "2 decisions, 400 bytes") {
		t.Errorf("preview = %q", row.Preview)
	}
}
