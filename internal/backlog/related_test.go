package backlog

import (
	"reflect"
	"strings"
	"testing"
)

// Lines written before the file backend added brackets hold bare IDs; both
// spellings are the same link to every reader.
const relatedMixed = "# TODO\n\n## Bugs\n" +
	"- **[B02] [P2] Bare.** see F01 Related: F01 Since: a\n" +
	"- **[B03] [P2] Several.** y Related: T01, F01, #77 Since: a\n" +
	"- **[B04] [P2] Prose only.** follows F01 Since: a\n" +
	"- **[B05] [P2] Longer.** y Related: F012, xF01\n" +
	"\n## Features\n- **[F01] [Major] Target.** z\n" +
	"\n## Tasks\n- **[T01] Task.** w\n- **[T02] Other.** v Related: [T03]\n- **[T03] Third.** u\n" +
	"\n## Completed\n" +
	"- ~~**[B08] [P2] Done.** b Related: F01~~ Done 2026-01-01 [`abc1234`]\n" +
	"- ~~**[B09] [P2] Waited.** b Related: [T01]~~ Done 2026-01-01 [`abc1234`] (blocked: needs F01)\n"

func TestRemoveBareRelated(t *testing.T) {
	f, _ := proj(t, rotaFiles(map[string]string{".rota/BACKLOG.md": relatedMixed}))
	for _, apply := range []bool{false, true} {
		res, err := f.Remove([]string{"F01"}, false, apply)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Items[0].CrossRefs; got != 3 {
			t.Errorf("apply=%t: %d cross-references, want 3", apply, got)
		}
	}
	want := strings.NewReplacer(
		" Related: F01 Since", " Since",
		"T01, F01, #77", "T01, #77",
		" Related: F01~~", "~~",
		"- **[F01] [Major] Target.** z\n", "",
	).Replace(relatedMixed)
	if got := read(t, f, ".rota/BACKLOG.md"); got != want {
		t.Errorf("backlog after removal:\n%s\nwant:\n%s", got, want)
	}
}

func TestClustersBareRelated(t *testing.T) {
	l := listing(t, relatedMixed, nil, "")
	if want := [][]string{{"B02", "B03", "F01", "T01"}, {"T02", "T03"}}; !reflect.DeepEqual(l.Clusters, want) {
		t.Errorf("clusters = %v, want %v", l.Clusters, want)
	}
}

func TestFileWritesRelatedBracketed(t *testing.T) {
	f, _ := proj(t, rotaFiles(nil))
	res, err := f.Create(CreateInput{Kind: "tasks", Title: "Link both", Fields: []Field{{"Related", "F01, [B02], #77"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.SetField("T01", "related", "B01"); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{res.ID: "[F01], [B02], #77", "T01": "[B01]"} {
		it, err := f.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if it.Fields.Related != want {
			t.Errorf("%s Related = %q, want %q", id, it.Fields.Related, want)
		}
	}
}
