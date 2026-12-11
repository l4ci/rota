package backlog

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDetailPath(t *testing.T) {
	if got := DetailPath("/r", "F03"); got != "/r/.rota/features/F03.md" {
		t.Errorf("DetailPath(F03) = %q", got)
	}
	if got := DetailPath("/r", "S01"); got != "" {
		t.Errorf("DetailPath(S01) = %q, want empty", got)
	}
}

func TestFileDetailPathGuardsAndLowercase(t *testing.T) {
	f := fileBackend(t, "## Bugs\n- **[b07] [P1] Lowercase.** text\n")
	if err := os.MkdirAll(filepath.Join(f.Root, ".rota", "bugs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Root, ".rota", "bugs", "b07.md"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DetailPath(f.Root, "b07"); got != filepath.Join(f.Root, ".rota", "bugs", "b07.md") {
		t.Fatalf("lowercase detail path = %q", got)
	}
	if got, ok, err := f.Detail("b07"); got != "old" || !ok || err != nil {
		t.Fatalf("lowercase detail = %q, %v, %v", got, ok, err)
	}
	if err := f.UpdateDetail("b07", replaceWith("new")); err != nil {
		t.Fatal(err)
	}
	if got := read(t, f, ".rota/bugs/b07.md"); got != "new" {
		t.Fatalf("updated detail = %q", got)
	}
	for _, id := range []string{"", "S01", "s01", "X01", "é01"} {
		if got := DetailPath(f.Root, id); got != "" {
			t.Errorf("DetailPath(%q) = %q, want empty", id, got)
		}
		if got, ok, err := f.Detail(id); got != "" || ok || err != nil {
			t.Errorf("Detail(%q) = %q, %v, %v", id, got, ok, err)
		}
		if err := f.UpdateDetail(id, replaceWith("unexpected")); !errors.Is(err, ErrNoDetail) {
			t.Errorf("UpdateDetail(%q) = %v, want ErrNoDetail", id, err)
		}
	}
}

func TestProofTextPrefersTheSidecarAndFallsBackToTheDetailFile(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".rota", "bugs")
	if err := os.MkdirAll(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ProofText(root, "B07"); ok || err != nil {
		t.Fatalf("neither file: ok=%v err=%v", ok, err)
	}
	os.WriteFile(filepath.Join(dir, "B07.md"), []byte("## Proof\n\n- legacy\n"), 0o644)
	if got, ok, err := ProofText(root, "B07"); !ok || err != nil || got != "## Proof\n\n- legacy\n" {
		t.Fatalf("detail fallback: %q %v %v", got, ok, err)
	}
	os.WriteFile(filepath.Join(dir, "B07.proof"), []byte("## Proof\n\n- sidecar\n"), 0o644)
	if got, _, _ := ProofText(root, "B07"); got != "## Proof\n\n- sidecar\n" {
		t.Fatalf("sidecar first: %q", got)
	}
	if filepath.Base(ProofPath(root, "B07")) != "B07.proof" {
		t.Errorf("ProofPath = %q", ProofPath(root, "B07"))
	}
}
