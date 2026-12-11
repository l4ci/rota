package backlog

import (
	"errors"
	"testing"
)

func TestFileClaimRefusesClosed(t *testing.T) {
	for _, path := range []string{".rota/BACKLOG.md", ".rota/ARCHIVE.md"} {
		t.Run(path, func(t *testing.T) {
			f, _ := proj(t, map[string]string{path: "## Completed\n- ~~**[B07] [P1] Done.** x~~ Done 2026-01-01 [`abc`]\n"})
			won, holder, err := f.Claim("B07", "c1")
			if won || holder != "" || !errors.Is(err, ErrNotFound) {
				t.Fatalf("Claim = %v, %q, %v; want false, empty holder, ErrNotFound", won, holder, err)
			}
		})
	}
}

func TestFileUpdateDetailRefusesClosed(t *testing.T) {
	for _, path := range []string{".rota/BACKLOG.md", ".rota/ARCHIVE.md"} {
		t.Run(path, func(t *testing.T) {
			f, _ := proj(t, map[string]string{
				path:                "## Completed\n- ~~**[B07] [P1] Done.** x~~ Done 2026-01-01 [`abc`]\n",
				".rota/bugs/B07.md": "original\n",
			})
			called := false
			err := f.UpdateDetail("B07", func(string) (string, error) {
				called = true
				return "replacement", nil
			})
			var refusal *RefusedError
			if !errors.Is(err, ErrClosed) || !errors.As(err, &refusal) {
				t.Errorf("UpdateDetail = %v; want closed refusal", err)
			}
			if called || read(t, f, ".rota/bugs/B07.md") != "original\n" {
				t.Error("closed detail was passed to the callback or changed")
			}
		})
	}
}
