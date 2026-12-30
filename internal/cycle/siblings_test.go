package cycle

import "testing"

func TestClassify(t *testing.T) {
	tracked := func(p string) bool { return p == "Foo.gd" || p == "src/main.go" || p == "App.swift" }
	for _, c := range []struct {
		path string
		want Kind
	}{
		{"Foo.gd.uid", ToolSibling},
		{"scenes/New.gd.uid", ToolSibling},
		{"Foo.gd.import", ToolSibling}, // beside tracked Foo.gd
		{".DS_Store", ToolSibling},
		{"sub/dir/.DS_Store", ToolSibling},
		{"App.xcworkspace/contents.xcworkspacedata", ToolSibling},
		{"Package.resolved", ToolSibling},
		{"ios/Package.resolved", ToolSibling},
		{"src/main.go", User},
		{"src/other.go.bak", User}, // main.go is tracked, other.go is not
		{"src/main.go.orig", User}, // beside tracked main.go, but not a toolchain suffix
		{"App.swift.local", User},
		{"notes.txt", User},
		{".rota/BACKLOG.md", Backlog},
		{".rota/ARCHIVE.md", Backlog},
		{".rota/counters.json", Backlog},
		{".rota/bugs/B01.md", Backlog}, // another item's detail file: item create wrote it
		{".rota/features/F12.md", Backlog},
		{".rota/tasks/T03.md", Backlog},
		{".rota/milestones/M01.md", Backlog}, // a tagged item's create or close rewrites its Items list
		{".rota/bugs/F01.md", User},
		{".rota/bugs/notes.md", User},
		{".rota/bugs/B-notes.md", User},
		{".rota/bugs/old/B01.md", User},
		{".rota/milestones/notes.md", User},
		{".rota/designs/B08.md", User},
		{".rota/MILESTONES.md", User},
		{".rota/KNOWLEDGE.md", User},
		{".rota/config.json", User},
		{"BACKLOG.md", User},
		{"docs/.rota/BACKLOG.md", User},
	} {
		if got := Classify(c.path, tracked, []string{"B07"}); got != c.want {
			t.Errorf("Classify(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestClassifyNilTracked(t *testing.T) {
	if got := Classify("Foo.gd.import", nil, nil); got != User {
		t.Fatalf("nothing is tracked: Classify = %v, want User", got)
	}
}
