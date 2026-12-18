package itembody

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestBulletReadersSkipFences(t *testing.T) {
	for _, tc := range []struct{ name, section string }{
		{"backticks", "- a\n```markdown\n- b\n```\n* c"},
		{"tildes and indentation", "  - a\n   ~~~markdown\n  * b\n   ~~~\n\t* c\n"},
		{"long fence", "- a\n````markdown\n```\n~~~\n- b\n```` trailing text\n* b\n`````\n* c\n"},
		{"unclosed", "- a\n* c\n~~~markdown\n- b\n"},
		{"only fenced", "```\n- b\n```"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want []string
			if tc.name != "only fenced" {
				want = []string{"a", "c"}
			}
			if got := Entries(tc.section); !reflect.DeepEqual(got, want) {
				t.Errorf("Entries = %q, want %q", got, want)
			}
			if got := BulletPaths(tc.section, false); !reflect.DeepEqual(got, want) {
				t.Errorf("BulletPaths = %q, want %q", got, want)
			}
			paths := strings.NewReplacer("- a", "- src/a", "- b", "- src/b", "* b", "* src/b", "* c", "* src/c").Replace(tc.section)
			var wantPaths []string
			if tc.name != "only fenced" {
				wantPaths = []string{"src/a", "src/c"}
			}
			if got := BulletPaths(paths, true); !reflect.DeepEqual(got, wantPaths) {
				t.Errorf("BulletPaths(pathLike) = %q, want %q", got, wantPaths)
			}
		})
	}
}

func TestSetSectionFilesAlias(t *testing.T) {
	text := "Intro\n\n## Files touched\n\n- old/path.go\n\n## Next\n\nkeep\n"
	got := SetSection(text, "files", "- new/path.go")
	want := "Intro\n\n## Files touched\n\n- new/path.go\n\n## Next\n\nkeep\n"
	if got != want {
		t.Fatalf("SetSection = %q, want %q", got, want)
	}
	sec, ok := Section(got, FilesHeadRe)
	if !ok || strings.TrimSpace(sec) != "- new/path.go" {
		t.Errorf("read back %q (ok=%v), want new path", sec, ok)
	}
}

func TestFencedSectionRoundTrip(t *testing.T) {
	for _, fence := range []struct{ name, open, close string }{
		{"backticks", "```markdown", "```"},
		{"tildes", "~~~markdown", "~~~"},
		{"long fence", "````markdown", "`````"},
	} {
		t.Run(fence.name, func(t *testing.T) {
			example := "Example:\n\n" + fence.open + "\n## Files\n- example.go\n" + fence.close + "\n\n"
			raw := "\n- real.go\n### Group\n" + fence.open + "\n## Files\n- nested-example.go\n" + fence.close + "\n"
			text := example + "## Files" + raw + "## Files touched\n- second.go\n"
			if got, ok := Section(text, FilesHeadRe); !ok || got != raw {
				t.Errorf("Section = (%q, %v), want raw actual section %q", got, ok, raw)
			}
			if got := Sections(text, FilesHeadRe); !reflect.DeepEqual(got, []string{raw, "\n- second.go\n"}) {
				t.Errorf("Sections = %q, want actual sections in order", got)
			}
			got := SetSection(text, "files", "- new.go")
			want := example + "## Files\n\n- new.go\n\n## Files touched\n- second.go\n"
			if got != want {
				t.Errorf("SetSection = %q, want %q", got, want)
			}
			if sec, ok := Section(got, FilesHeadRe); !ok || strings.TrimSpace(sec) != "- new.go" {
				t.Errorf("read back = (%q, %v), want new actual content", sec, ok)
			}
		})
	}
}

// Exercise heading recognition through the writer/reader seam rather than
// pinning how the shared regular expressions are built.
func TestSetSectionNamedRoundTrip(t *testing.T) {
	type namedSection struct {
		name string
		head *regexp.Regexp
	}
	sections := []namedSection{
		{"Depends on", DependsHeadRe},
		{"Files", FilesHeadRe},
		{"Touches", TouchesHeadRe},
		{"Capabilities", CapabilitiesHeadRe},
		{"Pointers", PointersHeadRe},
		{"Change", ChangeHeadRe},
		{"Try it", TryItHeadRe},
	}
	for _, kind := range []string{"features", "bugs", "tasks"} {
		for _, section := range Template(kind, "Major") {
			sections = append(sections, namedSection{section.Name, section.head})
		}
	}
	for _, section := range sections {
		t.Run(section.name, func(t *testing.T) {
			for level := 1; level <= 6; level++ {
				heading := strings.Repeat("#", level) + "\t" + strings.ReplaceAll(strings.ToUpper(section.name), " ", " \t ") + "\t "
				text := "Intro\n\n" + heading + "\n\nold\n\n# Next\n\nkeep\n"
				got := SetSection(text, strings.ToLower(section.name), "new")
				wantHeading := heading
				if section.name == "Acceptance" {
					wantHeading = "## Acceptance"
				}
				want := "Intro\n\n" + wantHeading + "\n\nnew\n\n# Next\n\nkeep\n"
				if got != want {
					t.Errorf("level %d: SetSection = %q, want %q", level, got, want)
				}
				sec, ok := Section(got, section.head)
				if !ok || strings.TrimSpace(sec) != "new" {
					t.Errorf("level %d: read back %q (ok=%v), want new", level, sec, ok)
				}
			}
		})
	}
	for _, name := range []string{"files", "files touched", "FILES\t TOUCHED"} {
		text := "######\tFILES \t TOUCHED \t\nold\n"
		got := SetSection(text, name, "new")
		if want := "######\tFILES \t TOUCHED \t\n\nnew\n"; got != want {
			t.Errorf("alias %q: SetSection = %q, want %q", name, got, want)
		}
		sec, ok := Section(got, FilesHeadRe)
		if !ok || strings.TrimSpace(sec) != "new" {
			t.Errorf("alias %q: read back %q (ok=%v), want new", name, sec, ok)
		}
	}
}

func TestSetSectionLeavesOtherHeadings(t *testing.T) {
	for _, c := range []struct {
		name, text string
		head       *regexp.Regexp
	}{
		{"Depends on", "Depends on", DependsHeadRe},
		{"Depends on", "## Depends on #4", DependsHeadRe},
		{"Files", "## Files changed", FilesHeadRe},
		{"Files", "####### Files", FilesHeadRe},
		{"Files", "##Files", FilesHeadRe},
		{"Touches", "## Touched", TouchesHeadRe},
	} {
		text := c.text + "\n\nkeep\n"
		if sec, ok := Section(text, c.head); ok {
			t.Errorf("Section(%q) unexpectedly found %q", text, sec)
		}
		got := SetSection(text, c.name, "new")
		want := text + "\n## " + c.name + "\n\nnew\n"
		if got != want {
			t.Errorf("SetSection(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestSection(t *testing.T) {
	tests := []struct {
		name   string
		text   string
		want   string
		wantOK bool
	}{
		{"missing", "## Other\n- x\n", "", false},
		{"up to next heading", "## Files\n- a\n- b\n## Next\n- c\n", "\n- a\n- b\n", true},
		{"deeper heading stays in", "## Files\n- a\n#### Sub\nz\n", "\n- a\n#### Sub\nz\n", true},
		{"same level ends it", "### Files\n- a\n### Sub\nz\n", "\n- a\n", true},
		{"higher level ends it", "### Files\n- a\n## Sub\nz\n", "\n- a\n", true},
		{"to EOF", "intro\n## Files\n- a\n", "\n- a\n", true},
		{"first match wins", "## Files\n- a\n## Files\n- b\n", "\n- a\n", true},
		{"only fenced heading", "```markdown\n## Files\n- example.go\n```\n", "", false},
		{"unclosed before heading", "~~~markdown\n## Files\n- example.go\n", "", false},
		{"unclosed in section keeps raw tail", "## Files\n- a\n````markdown\n```\n## Next\n- example.go\n", "\n- a\n````markdown\n```\n## Next\n- example.go\n", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := Section(tc.text, FilesHeadRe)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("Section = (%q, %v), want (%q, %v)", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestHasDependsOn(t *testing.T) {
	tests := []struct {
		body string
		want bool
	}{
		{"", false},
		{"text\n## Depends on\n- #1\n", true},
		{"## Files\n- a\n", false},
		{"```markdown\n## Depends on\n- #1\n```\n", false},
		{"~~~~markdown\n~~~\n## Depends on\n- #1\n~~~~\n", false},
		{"~~~markdown\n## Depends on\n- #1\n", false},
		{"```markdown\n## Depends on\n```\n### DEPENDS\tON\n- #2\n", true},
	}
	for _, tc := range tests {
		if got := HasDependsOn([]byte(tc.body)); got != tc.want {
			t.Errorf("HasDependsOn(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestAppend(t *testing.T) {
	tests := []struct {
		name string
		fn   func([]byte, []string) []byte
		body string
		refs []string
		want string
	}{
		{"depends on empty body", AppendDependsOn, "", []string{"#1", "#2"}, "## Depends on\n\n- #1\n- #2\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := string(tc.fn([]byte(tc.body), tc.refs)); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// The writer and reader share one grammar: what Append writes, Section reads.
func TestAppendRoundTrip(t *testing.T) {
	out := AppendDependsOn([]byte("Body\n"), []string{"#7", "#9"})
	if !HasDependsOn(out) {
		t.Fatalf("HasDependsOn false on %q", out)
	}
	got, ok := Section(string(out), DependsHeadRe)
	if !ok || got != "\n\n- #7\n- #9\n" {
		t.Errorf("Section = (%q, %v)", got, ok)
	}
}

func TestEntries(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"mixed", "\n- POST /items \n* `Worker.Slot`\n- post /items\n\nprose\n", []string{"post /items", "worker.slot"}},
		{"nothing", "prose only\n", nil},
		{"empty bullet", "- \n- ``\n", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Entries(tc.in); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Entries = %v want %v", got, tc.want)
			}
		})
	}
}

func TestEntry(t *testing.T) {
	if got := Entry("  `X`  "); got != "x" {
		t.Errorf("Entry = %q", got)
	}
	if got := Entry("  "); got != "" {
		t.Errorf("Entry empty = %q", got)
	}
}

func TestSetSection(t *testing.T) {
	for _, c := range []struct{ name, text, section, content, want string }{
		{"append", "intro\n", "acceptance", "- [ ] AC-1: x\n", "intro\n\n## Acceptance\n\n- [ ] AC-1: x\n"},
		{"append to empty", "", "Files", "- a", "## Files\n\n- a\n"},
		{"replace middle", "a\n\n## Acceptance\n\nold\n\n## Pointers\n\n- p\n", "acceptance", "new", "a\n\n## Acceptance\n\nnew\n\n## Pointers\n\n- p\n"},
		{"replace last keeps heading case", "a\n\n### Notes\n\nold\n", "Notes", "new\n", "a\n\n### Notes\n\nnew\n"},
		{"first of two", "## X\n\n1\n\n## X\n\n2\n", "x", "n", "## X\n\nn\n\n## X\n\n2\n"},
		{"higher heading ends", "### A\n\nold\n\n## B\n", "a", "new", "### A\n\nnew\n\n## B\n"},
		{"non-ascii title", "x\n", "über", "y", "x\n\n## Über\n\ny\n"},
		{"name with regexp chars", "## a.b\n\nold\n", "a.b", "n", "## a.b\n\nn\n"},
	} {
		if got := SetSection(c.text, c.section, c.content); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
}

// The acceptance heading has one grammar: what readiness reads is what
// SetSection replaces, and the replaced heading is written canonically.
func TestSetSectionAcceptanceRoundTrip(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"exact", "Intro\n\n## Acceptance\n\n- [ ] old\n\n## Pointers\n\n- p\n", "Intro\n\n## Acceptance\n\n- [ ] new\n\n## Pointers\n\n- p\n"},
		{"criteria suffix", "Intro\n\n## Acceptance criteria\n\n- [ ] AC-1: a\n", "Intro\n\n## Acceptance\n\n- [ ] new\n"},
		{"other level and case", "Intro\n\n### ACCEPTANCE criteria\n\n- [ ] old\n\n### Pointers\n\n- p\n", "Intro\n\n## Acceptance\n\n- [ ] new\n\n## Pointers\n\n- p\n"},
		{"level one", "# Acceptance\n\n- [ ] old\n\n# Next\n", "## Acceptance\n\n- [ ] new\n\n# Next\n"},
	} {
		got := SetSection(c.text, "acceptance", "- [ ] new\n")
		if got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
		if n := len(AcceptanceHeadRe.FindAllString(got, -1)); n != 1 {
			t.Errorf("%s: %d acceptance headings, want 1", c.name, n)
		}
		// A deeper heading is promoted to ##, and its former siblings are
		// promoted with it, so a second write changes nothing.
		if again := SetSection(got, "acceptance", "- [ ] new\n"); again != got {
			t.Errorf("%s: second write changed the body: %q", c.name, again)
		}
	}
}

// A heading that only mentions acceptance is not the Acceptance section:
// SetSection appends one and leaves that heading and its body alone.
func TestSetSectionAcceptanceIgnoresOtherHeadings(t *testing.T) {
	text := "## Out of acceptance scope\n- none\n"
	want := "## Out of acceptance scope\n- none\n\n## Acceptance\n\n- [ ] new\n"
	if got := SetSection(text, "acceptance", "- [ ] new"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

// Canonicalizing a deeper Acceptance heading keeps its former siblings
// siblings: repeated writes keep Pointers and Try it, Section reads only the
// criteria, and nested subsections of a sibling keep their relative depth.
func TestSetSectionAcceptancePreservesSiblings(t *testing.T) {
	example := "```markdown\n# Literal parent\n### Acceptance criteria\n#### Literal child\n```\n"
	text := "Intro\n\n" + example + "\n### Acceptance criteria\n\n- [ ] old\n\n#### Detail\n\nd\n\n### Pointers\n\n- keep/me.go\n\n#### Sub\n\ns\n\n" + example + "\n### Try it\n\n```\nrun\n```\n\n## Top\n\nt\n"
	got := SetSection(text, "acceptance", "- [ ] new")
	for i := 0; i < 3; i++ {
		got = SetSection(got, "acceptance", "- [ ] new")
	}
	acc, _ := Section(got, AcceptanceHeadRe)
	if strings.Contains(acc, "keep/me.go") || strings.Contains(acc, "run") || strings.Contains(acc, "Pointers") {
		t.Errorf("acceptance absorbed former siblings: %q", acc)
	}
	ptr, ok := Section(got, PointersHeadRe)
	if !ok || !strings.Contains(ptr, "keep/me.go") || !strings.Contains(ptr, "### Sub") {
		t.Errorf("Pointers lost or flattened: %q", ptr)
	}
	if !strings.Contains(got, "## Try it\n\n```\nrun\n```") || !strings.Contains(got, "## Top\n\nt\n") {
		t.Errorf("Try it or following section damaged: %q", got)
	}
	if strings.Count(got, example) != 2 {
		t.Errorf("literal Acceptance examples changed: %q", got)
	}
}

func TestSectionsAndBulletPaths(t *testing.T) {
	text := "## Files\n\n- `a/x.go`\n- b.go extra\n\n## Files\n\n- `c/y.go`\n\n## Pointers\n\n- d/z.go (note), see `e.md`\n- plain words\n"
	secs := Sections(text, FilesHeadRe)
	if len(secs) != 2 {
		t.Fatalf("Sections = %d, want 2 (one per Files heading)", len(secs))
	}
	var files []string
	for _, s := range secs {
		files = append(files, BulletPaths(s, false)...)
	}
	if got := strings.Join(files, ","); got != "a/x.go,b.go,c/y.go" {
		t.Errorf("Files paths = %s", got)
	}
	ptr := Sections(text, PointersHeadRe)
	if len(ptr) != 1 {
		t.Fatalf("pointer sections = %d", len(ptr))
	}
	if got := strings.Join(BulletPaths(ptr[0], true), ","); got != "d/z.go" {
		t.Errorf("Pointers paths = %s", got)
	}
}

// Section (reader) and SetSection (writer) share one end-of-section rule: a
// section runs to the next heading of the same or a higher level, so a deeper
// subheading stays inside it on both sides.
func TestSectionRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name, text, content string
		head                *regexp.Regexp
		heading             string
	}{
		{"### inside Try it", "## Summary\n\nx\n\n## Try it\n\nold\n\n## Out of scope\n\n- y\n", "- `echo a`\n\n### Setup\n\n- `echo b`\n", TryItHeadRe, "Try it"},
		{"#### inside Files", "## Files\n\n- old\n\n## Next\n\nz\n", "- a\n\n#### Group\n\n- b\n", FilesHeadRe, "Files"},
		{"deeper section at EOF", "intro\n\n## Touches\n\nold\n", "- a\n### Sub\n- b", TouchesHeadRe, "Touches"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := SetSection(c.text, c.heading, c.content)
			sec, ok := Section(got, c.head)
			if !ok || strings.TrimSpace(sec) != strings.TrimSpace(c.content) {
				t.Errorf("read back %q (ok=%v), wrote %q", sec, ok, c.content)
			}
			if c.head == TryItHeadRe {
				steps, _, err := ParseTryIt(got)
				if err != nil || len(steps) != 2 {
					t.Errorf("ParseTryIt = %v, %v; want 2 steps", steps, err)
				}
			}
		})
	}
}

// A trailing line suffix (:N, :N-M, :N,M) is a position, not part of the path.
func TestBulletPathsDropsLineSuffix(t *testing.T) {
	for _, c := range []struct{ name, bullet, want string }{
		{"single line", "- internal/cli/doctor.go:198", "internal/cli/doctor.go"},
		{"range", "- internal/cli/doctor.go:116-120", "internal/cli/doctor.go"},
		{"list", "- internal/cli/doctor.go:28,242", "internal/cli/doctor.go"},
		{"backticked", "- `internal/cli/doctor.go:116-120` (the loop)", "internal/cli/doctor.go"},
		{"two files", "- x/a.go:28, :242 and y/b.go:31", "x/a.go,y/b.go"},
		{"no suffix", "- x/a.go (note)", "x/a.go"},
		{"glob kept", "- internal/cli/**", "internal/cli/**"},
	} {
		if got := strings.Join(BulletPaths(c.bullet+"\n", true), ","); got != c.want {
			t.Errorf("%s: BulletPaths = %q, want %q", c.name, got, c.want)
		}
	}
}
