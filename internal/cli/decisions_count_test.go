package cli

import (
	"encoding/json"
	"reflect"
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

~~~markdown
## Example
### Literal decision
~~~

### Lifted

*Why.* c.

**Forbids.** x.

**Permits.** y.

*Status.* Retired 2026-10-01. Gone.

### Replaced

*Why.* d.

**Forbids.** x.

**Permits.** y.

*Status.* Superseded 2026-10-01 by "Second".

## Prose

- **Not a decision** — a list item outside any entry.
`

func TestDecisionsListsCountActiveDecisions(t *testing.T) {
	for _, empty := range []bool{false, true} {
		name, fixture := "ordinary", countedDecisions
		if empty {
			name = "empty headings before and between topics"
			fixture = strings.ReplaceAll(fixture, "\n## ", "\n## \n\n## ")
		}
		t.Run(name, func(t *testing.T) {
			dir := decProject(t, fixture, "")
			got := knNew(t, dir, "", "decisions", "topics")
			if want := "Net: 1 decisions\nLists: 2 decisions\nProse: 0 decisions"; got.rc != 0 || strings.TrimSpace(got.stdout) != want {
				t.Errorf("topics: rc %d\n%s%s", got.rc, got.stdout, got.stderr)
			}
			got = knNew(t, dir, "", "decisions", "stats")
			if got.rc != 0 || !strings.HasPrefix(got.stdout, "Net: 1 decisions, ") || !strings.Contains(got.stdout, "\nLists: 2 decisions, ") || !strings.Contains(got.stdout, "\nProse: 0 decisions, ") {
				t.Errorf("stats: rc %d\n%s%s", got.rc, got.stdout, got.stderr)
			}
			got = knNew(t, dir, "", "decisions", "query", "Lists")
			if got.rc != 0 || !strings.Contains(got.stdout, "### First") || !strings.Contains(got.stdout, "### Second") || strings.Contains(got.stdout, "### Lifted") || strings.Contains(got.stdout, "### Replaced") {
				t.Errorf("query: rc %d\n%s%s", got.rc, got.stdout, got.stderr)
			}
			// Check both compatibility and additive counts on every row.
			type topic struct {
				Name               string
				Bullets, Decisions int
			}
			want := []topic{{"Net", 1, 1}, {"Lists", 2, 2}, {"Prose", 0, 0}}
			for _, verb := range []string{"topics", "stats"} {
				got = knNew(t, dir, "", "decisions", verb, "--json")
				var envelope struct{ Data struct{ Topics []topic } }
				if err := json.Unmarshal([]byte(got.stdout), &envelope); err != nil {
					t.Fatal(err)
				}
				if got.rc != 0 || !reflect.DeepEqual(envelope.Data.Topics, want) {
					t.Errorf("%s --json: rc %d\n%s%s", verb, got.rc, got.stdout, got.stderr)
				}
			}
		})
	}
}
