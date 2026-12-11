package host

import (
	"strings"
	"testing"
)

func TestReadPaneReportsFailureApartFromEmptyText(t *testing.T) {
	for _, kind := range []Kind{Herdr, Tmux} {
		ok := &fake{handler: func(string, []string) Result { return Result{} }}
		bad := &fake{handler: func(string, []string) Result { return Result{ExitCode: 1, Stderr: "boom"} }}
		for name, f := range map[string]*fake{"empty": ok, "failing": bad} {
			text, err := New(kind, deps(f, herdrEnv, &clock{})).ReadPane(bg, "w1", "rota:w1", 40)
			if (err != nil) != (name == "failing") || strings.TrimSpace(text.Text) != "" {
				t.Errorf("%s %s: ReadPane = %q, %v", kind, name, text.Text, err)
			}
		}
	}
}
