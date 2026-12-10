package hook

import "testing"

// Read option boundaries through Guard: a parser refactor must preserve which
// program runs, which words it receives and which directory it runs in.
func TestGuardWrapperOptionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		line string
		deny bool
	}{
		{`env --unknown gh pr view 12`, false},
		{`xargs --unknown gh pr view 12`, true},
		{`parallel --unknown gh pr view ::: 12`, true},
		{`xargs -i XX git XX --force origin topic`, false},
		{`xargs --replace XX git XX --force origin topic`, false},
		{`parallel -i XX git XX --force origin topic ::: push`, true},
		{`parallel --replace XX git XX --force origin topic ::: push`, true},
		{`parallel -i ::: 'git push --force origin topic'`, true},
		{`parallel -i -k git {} --force origin topic ::: push`, true},
		{`xargs -rtIXX git XX --force origin topic`, true},
		{`parallel -kqI XX git XX --force origin topic ::: push`, true},
		{`xargs -I "$X" git XX --force origin topic`, true},
		{`parallel --replace $(echo XX) git XX --force origin topic ::: push`, true},
		{`xargs -n`, true},
		{`env -C/repo git reset --hard`, true},
		{`sudo -D/repo git reset --hard`, true},
		{`sudo -C3 git reset --hard`, false},
		{`env -S'gh pr merge 12'`, true},
		{`env -S'gh pr view 12'`, false},
		{`env -C/repo -S'git reset --hard'`, true},
		{`env --chdir=/repo --split-string='git reset --hard'`, true},
	} {
		t.Run(tc.line, func(t *testing.T) {
			if got := Guard(tc.line, guardEnv()); (got != "") != tc.deny {
				t.Fatalf("Guard(%q) = %q, want deny=%v", tc.line, got, tc.deny)
			}
		})
	}
}
