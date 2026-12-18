package skills

import "testing"

func TestFlatSibling(t *testing.T) {
	for target, want := range map[string]bool{
		"a.md": true, "x-1.2_y.md": true, "references/r.md": false,
		"../x.md": false, "sub/a.md": false, "a.txt": false, "a.md.bak": false, "": false,
	} {
		if got := FlatSibling(target); got != want {
			t.Errorf("FlatSibling(%q) = %v, want %v", target, got, want)
		}
	}
}

func TestLinksNestedFence(t *testing.T) {
	body := "```md\n```go\ncode\n```\n[x](missing.md)\n"
	got := Links([]byte(body))
	if len(got) != 1 || got[0] != "missing.md" {
		t.Errorf("Links = %q, want [missing.md]", got)
	}
}

func TestLinksKeepsBehaviour(t *testing.T) {
	body := "~~~\n[a](a.md)\n~~~\n- item\n  ```\n  [b](b.md)\n  ```\n`[c](c.md)` [d](d.md#s) [e](d.md?q) [u](https://x.y) [f](/abs) [g](#h)\n"
	got := Links([]byte(body))
	if len(got) != 1 || got[0] != "d.md" {
		t.Errorf("Links = %q, want [d.md]", got)
	}
}
