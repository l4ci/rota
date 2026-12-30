package round

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/worker"
)

func (f *moveFx) has(slot, file string) bool {
	_, err := os.Stat(filepath.Join(f.wt(slot), file))
	return err == nil
}

// divergeMilestone gives origin's milestone/M01 and main one commit each that
// the other lacks: the files "milestone-only" and "main-only".
func (f *moveFx) divergeMilestone(t *testing.T) {
	t.Helper()
	gittest.Run(t, f.root, "switch", "-q", "-c", "ms-tmp", "main")
	writeFile(t, filepath.Join(f.root, "milestone-only"), "m")
	gittest.Run(t, f.root, "add", "milestone-only")
	gittest.Run(t, f.root, "commit", "-q", "-m", "milestone work")
	gittest.Run(t, f.root, "push", "-q", "origin", "ms-tmp:refs/heads/milestone/M01")
	gittest.Run(t, f.root, "switch", "-q", "main")
	gittest.Run(t, f.root, "branch", "-q", "-D", "ms-tmp")
	writeFile(t, filepath.Join(f.root, "main-only"), "a")
	gittest.Run(t, f.root, "add", "main-only")
	gittest.Run(t, f.root, "commit", "-q", "-m", "main work")
	gittest.Run(t, f.root, "push", "-q", "origin", "main")
}

// A transfer with no work branch to continue cuts the receiver's branch from the
// base it routes the receiver to, as assign does.
func TestTransferCutsAFreshBranchFromTheMilestone(t *testing.T) {
	f := newMoveFx(t)
	f.divergeMilestone(t)
	f.needsHuman("13", 13)
	f.host.sent = ""
	if _, err := f.transfer("13", "dana", nil); err != nil {
		t.Fatal(err)
	}
	if !f.has("dana", "milestone-only") || f.has("dana", "main-only") {
		t.Errorf("branch start: milestone work %v, main-only work %v; want true, false", f.has("dana", "milestone-only"), f.has("dana", "main-only"))
	}
	if b := f.slot("dana").Base(); b != "milestone/M01" {
		t.Errorf("receiver base = %q", b)
	}
	if strings.Contains(f.host.sent, "continue from the pushed work") || !strings.Contains(f.host.sent, "new branch") {
		t.Errorf("no work was pushed, the brief must say the branch is new:\n%s", f.host.sent)
	}
}

// Work handed to the human before a PR existed is on the branch its handoff
// comment names: the receiver continues it.
func TestTransferFromTheHumanContinuesTheHandedOffBranchWithoutAPR(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	f.host.sent = ""
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cur := gitIn(t, f.wt("dana"), "symbolic-ref", "--short", "HEAD"); cur != branch || res.Branch != branch {
		t.Errorf("dana is on %s (reported %s), want %s", cur, res.Branch, branch)
	}
	if !f.has("dana", "ben-work.txt") {
		t.Error("ben's pushed work is missing")
	}
	if !strings.Contains(f.host.sent, "continue from the pushed work on "+branch) {
		t.Errorf("the brief must name the branch:\n%s", f.host.sent)
	}
}

// A handed-off branch that is gone from the remote, or that a slot still works
// on (its bundle went on without this issue), is not continued.
func TestTransferFromTheHumanCutsAFreshBranchWhenTheHandedOffOneIsNotFree(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(*testing.T, *moveFx, string)
	}{
		{"deleted on the remote", func(t *testing.T, f *moveFx, branch string) {
			gittest.Run(t, f.root, "push", "-q", "origin", "--delete", branch)
		}},
		{"held by a slot", func(t *testing.T, f *moveFx, branch string) {
			gittest.Run(t, f.wt("ben"), "switch", "-q", branch)
			if err := editSlot(f.root, "ben", func(s *worker.Slot) error { s.SetTask("14"); s.SetBranch(branch); return nil }); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newMoveFx(t)
			branch := f.slot("ben").Branch()
			if _, err := f.transfer("12", HumanTarget, nil); err != nil {
				t.Fatal(err)
			}
			c.mod(t, f, branch)
			f.host.sent = ""
			res, err := f.transfer("12", "dana", func(o *TransferOpts) { o.AcceptOverlap = true })
			if err != nil {
				t.Fatal(err)
			}
			if res.Branch == branch || !strings.HasPrefix(res.Branch, "dana/12-") {
				t.Errorf("branch = %s, want a fresh one", res.Branch)
			}
			if strings.Contains(f.host.sent, "continue from the pushed work") {
				t.Errorf("no work was pushed on the new branch:\n%s", f.host.sent)
			}
		})
	}
}

// The check-out resets the local branch onto the remote's: commits only the
// local copy has must refuse before anything moves.
func TestTransferFromTheHumanRefusesAHandedOffBranchWithUnpushedCommits(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, f.wt("ben"), "switch", "-q", branch)
	f.commit(t, "ben", "human-work.txt")
	tip := gitIn(t, f.root, "rev-parse", branch)
	gittest.Run(t, f.wt("ben"), "switch", "-q", "park/ben")
	if _, err := f.transfer("12", "dana", nil); err == nil || !strings.Contains(err.Error(), "commits that origin lacks") {
		t.Fatalf("want a refusal naming the unpushed commits, got %v", err)
	}
	if got := gitIn(t, f.root, "rev-parse", branch); got != tip || f.slot("dana").Task() != "" {
		t.Errorf("something moved: %s at %s (was %s), dana holds %q", branch, got, tip, f.slot("dana").Task())
	}
}

// handoffFrom posts a handoff comment that names branch on issue id as author.
func (f *moveFx) handoffFrom(id, author, branch string) {
	f.be.comments[id] = append(f.be.comments[id], (handoff{verb: "transfer", from: "ben", round: 1, branch: branch}).body())
	if f.be.kinds == nil {
		f.be.kinds = map[string][]string{}
	}
	for len(f.be.kinds[id]) < len(f.be.comments[id]) {
		f.be.kinds[id] = append(f.be.kinds[id], "feedback")
	}
	if f.be.authors == nil {
		f.be.authors = map[string][]string{}
	}
	for len(f.be.authors[id]) < len(f.be.comments[id]) {
		f.be.authors[id] = append(f.be.authors[id], "")
	}
	f.be.authors[id][len(f.be.authors[id])-1] = author
}

// Anyone can comment on a public issue: only a trusted author's handoff names
// the branch, so a stranger's newer one does not hide it.
func TestTransferFromTheHumanIgnoresAStrangersHandoff(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	gittest.Run(t, f.root, "push", "-q", "origin", "main:refs/heads/mallory/12-trap")
	f.handoffFrom("12", "mallory", "mallory/12-trap")
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Branch != branch || !f.has("dana", "ben-work.txt") {
		t.Errorf("branch = %s, want the trusted handoff's %s", res.Branch, branch)
	}
}

// Assign's brief reads the same branch: neither a stranger's name nor one git
// would refuse reaches the worker.
func TestAssignBriefNamesOnlyATrustedValidHandoffBranch(t *testing.T) {
	for _, c := range []struct{ author, branch string }{
		{"mallory", "mallory/13-trap"}, {"ann", "ben/13-*"}, {"ann", "--upload-pack=x"}, {"ann", "@{-1}"},
	} {
		t.Run(c.author+" "+c.branch, func(t *testing.T) {
			f := newMoveFx(t)
			f.handoffFrom("13", c.author, c.branch)
			f.host.sent = ""
			if _, err := f.assign("13", "dana"); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(f.host.sent, "An earlier worker handed this issue back") {
				t.Errorf("the brief names %q", c.branch)
			}
		})
	}
	f := newMoveFx(t)
	f.handoffFrom("13", "ann", "ben/13-ok")
	f.host.sent = ""
	if _, err := f.assign("13", "dana"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.host.sent, "pushed on branch ben/13-ok") {
		t.Error("a trusted handoff's branch must be named")
	}
}

// A handed-off branch name with a glob would match other branches.
func TestTransferFromTheHumanRefusesAGlobAsTheHandedOffBranch(t *testing.T) {
	f := newMoveFx(t)
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	f.handoffFrom("12", "ann", "ben/12-*")
	res, err := f.transfer("12", "dana", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Branch, "dana/12-") {
		t.Errorf("branch = %s, want a fresh one", res.Branch)
	}
}

// A transfer from the human that failed after the check-out runs again: the
// receiver's commits are the handed-off branch's own.
func TestTransferFromTheHumanReRunsAfterAFailureBeforeTheBind(t *testing.T) {
	f := newMoveFx(t)
	branch := f.slot("ben").Branch()
	if _, err := f.transfer("12", HumanTarget, nil); err != nil {
		t.Fatal(err)
	}
	f.forge.removeErr = errors.New("label service down")
	if _, err := f.transfer("12", "dana", nil); err == nil {
		t.Fatal("the label failure must surface")
	}
	f.forge.removeErr = nil
	if _, err := f.transfer("12", "dana", nil); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if s := f.slot("dana"); s.Task() != "12" || s.Branch() != branch || !f.has("dana", "ben-work.txt") {
		t.Errorf("dana holds %q on %s", s.Task(), s.Branch())
	}
}
