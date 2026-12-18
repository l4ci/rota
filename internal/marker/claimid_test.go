package marker

import "testing"

func TestClaimIDTable(t *testing.T) {
	if got := ClaimID("ben", 3); got != "ben@3" {
		t.Fatalf("ClaimID = %q", got)
	}
	cases := []struct {
		id    string
		agent string
		rest  string
		ok    bool
	}{
		{"ben@3", "ben", "3", true},
		{"dana-2@91", "dana-2", "91", true},
		{"ben@3-x", "ben", "3-x", true},
		{"ben@main", "ben", "main", true},
		{"ben@", "", "", false},
		{"@3", "", "", false},
		{"Ben@3", "", "", false},
		{"ben", "", "", false},
		{"", "", "", false},
	}
	for _, c := range cases {
		agent, rest, ok := ParseClaimID(c.id)
		if agent != c.agent || rest != c.rest || ok != c.ok {
			t.Errorf("ParseClaimID(%q) = %q %q %v", c.id, agent, rest, ok)
		}

	}
	if ClaimID("dana-2", 91) != "dana-2@91" {
		t.Error("ClaimID")
	}
	if !ClaimHeldBy("ben@3", "ben") || !ClaimHeldBy("ben@3-x", "ben") || ClaimHeldBy("benny@3", "ben") {
		t.Error("ClaimHeldBy")
	}
}
