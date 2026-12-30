package round

import (
	"testing"

	"github.com/l4ci/rota/internal/git"
)

func TestTransferCheckoutRestoresPushHook(t *testing.T) {
	f := newMoveFx(t)
	s := f.slot("ben")
	gitIn(t, s.Worktree(), "config", "--worktree", "--unset", "core.hooksPath")
	if err := f.env.checkout(bg, f.root, &transferRun{to: s, id: "12", it: f.be.items["12"], branch: s.Branch()}); err != nil {
		t.Fatal(err)
	}
	r, err := git.Exec(bg, s.Worktree(), "config", "--worktree", "--get", "core.hooksPath")
	if err != nil {
		t.Fatal(err)
	}
	if r.ExitCode != 0 {
		t.Fatal("transfer checkout did not restore worker hook")
	}
}
