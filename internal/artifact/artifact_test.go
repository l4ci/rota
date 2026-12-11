package artifact

import (
	"os"
	"path/filepath"
	"testing"
)

func TestListDocs(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"b.md":    "---\nstatus: open\n---\nbody\n",
		"a.md":    "---\nstatus: done\n---\n",
		"nofm.md": "just text\n",
		"c.txt":   "---\nstatus: x\n---\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	docs, err := ListDocs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 2 || docs[0].Stem != "a" || docs[1].Stem != "b" {
		t.Fatalf("docs = %+v, want stems [a b]", docs)
	}
	if docs[1].FM["status"] != "open" {
		t.Errorf("FM = %v", docs[1].FM)
	}
	empty, err := ListDocs(filepath.Join(dir, "missing"))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("missing dir = (%v, %v), want empty non-nil list", empty, err)
	}
}
