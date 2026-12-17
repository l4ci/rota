package hook

import "testing"

func TestGuardRepositoryLandingAPI(t *testing.T) {
	env := guardEnv()
	env.Bases = func() []string { return []string{"develop", "release/stable"} }
	for _, line := range []string{
		`gh api -X POST repos/o/r/merges -f base=main -f head=x`,
		`gh api repos/o/r/merges -f base=main -f head=x`,
		`gh api --method=POST https://api.github.com/repos/o/r/merges/ --input body.json`,
		`rota tracker call -- api -X POST repos/o/r/merges -f base=main -f head=x`,
		`gh api -X PATCH repos/o/r/git/refs/heads/main -f sha=abc`,
		`gh api -X DELETE /repos/o/r/git/refs/heads/master/`,
		`gh api -XPATCH repos/o/r/git/refs/heads/develop -f sha=abc`,
		`gh api -X PATCH repos/o/r/git/refs/heads/release%2Fstable -f sha=abc`,
		`gh api repos/o/r/git/refs -f ref=refs/heads/main -f sha=abc`,
		`gh api repos/o/r/git/refs --field=ref=refs/heads/develop -f sha=abc`,
		`gh api repos/o/r/git/refs -Fref=refs/heads/release/stable -f sha=abc`,
		`rota tracker call -- api -X PATCH repos/o/r/git/refs/heads/main -f sha=abc`,
		`gh api -X GET repos/o/r/merges --input "$F"`,
		`gh api -X GET repos/o/r/git/refs/heads/main --input "$F"`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, env); got == "" {
				t.Fatalf("allowed repository landing API: %s", line)
			}
		})
	}
	for _, line := range []string{
		`gh api repos/o/r/merges`,
		`gh api -X HEAD repos/o/r/merges`,
		`gh api -X GET repos/o/r/git/refs/heads/main`,
		`gh api repos/o/r/git/ref/heads/main`,
		`gh api -X PATCH repos/o/r/git/refs/heads/topic -f sha=abc`,
		`gh api repos/o/r/git/refs -f ref=refs/heads/topic -f sha=abc`,
		`gh api repos/o/r/git/refs -f ref=refs/tags/main -f sha=abc`,
		`gh api -X PATCH repos/o/r/issues/12 -f title=main`,
	} {
		t.Run(line, func(t *testing.T) {
			if got := Guard(line, env); got != "" {
				t.Fatalf("denied read or non-base write: %s: %s", line, got)
			}
		})
	}
}
