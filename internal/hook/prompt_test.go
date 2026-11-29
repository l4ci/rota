package hook

import "testing"

func TestDecidePromptDigest(t *testing.T) {
	cases := []struct {
		name       string
		in         PromptDigestIn
		wantSilent bool
		wantSuffix string
		wantAsk    bool
	}{
		{"solo and quiet is silent", PromptDigestIn{Solo: true, NeedsWatch: true}, true, "", false},
		{"no watch needed is silent", PromptDigestIn{}, true, "", false},
		{"watch needed speaks", PromptDigestIn{NeedsWatch: true}, false, "", true},
		{"frozen speaks on solo", PromptDigestIn{Solo: true, Frozen: true}, false, "", false},
		{"frozen speaks with nothing to watch", PromptDigestIn{Frozen: true}, false, "", false},
		{"wait line speaks on solo", PromptDigestIn{Solo: true, WaitLine: "1 waits on you"}, false, " 1 waits on you.", false},
		{"wait line speaks with nothing to watch", PromptDigestIn{WaitLine: "1 waits on you"}, false, " 1 waits on you.", false},
		{"wait line joins a watch digest", PromptDigestIn{NeedsWatch: true, WaitLine: "2 wait on you"}, false, " 2 wait on you.", true},
		{"solo round with a freeze never asks for a watch", PromptDigestIn{Solo: true, NeedsWatch: true, Frozen: true}, false, "", false},
		{"idle round with a freeze never asks for a watch", PromptDigestIn{Frozen: true}, false, "", false},
		{"busy round with a freeze asks for a watch", PromptDigestIn{NeedsWatch: true, Frozen: true}, false, "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := DecidePromptDigest(c.in)
			if got.Silent != c.wantSilent || got.Suffix != c.wantSuffix || got.AskWatch != c.wantAsk {
				t.Fatalf("DecidePromptDigest(%+v) = %+v, want silent=%v suffix=%q ask=%v", c.in, got, c.wantSilent, c.wantSuffix, c.wantAsk)
			}
		})
	}
}
