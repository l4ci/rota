package marker

import (
	"regexp"
	"strconv"
)

var reClaimID = regexp.MustCompile(`^([a-z][a-z0-9-]*)@(.+)$`)

// ClaimID is the claim id a round assigns: `<agent>@<round>`. It is the only
// place that builds one.
func ClaimID(agent string, round int) string {
	return agent + "@" + strconv.Itoa(round)
}

// ParseClaimID is the only reader of a claim id: `<agent>@<rest>`, with a
// valid agent name and a non-empty rest. It is loose about rest, so an id such
// as `ben@3-x` still names its holder to every reader (drift detection, the
// release sweeps and adoption). A reader that needs a round number checks that
// rest is all digits itself.
func ParseClaimID(id string) (agent, rest string, ok bool) {
	m := reClaimID.FindStringSubmatch(id)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// ClaimHeldBy reports whether id is a claim id of agent.
func ClaimHeldBy(id, agent string) bool {
	a, _, ok := ParseClaimID(id)
	return ok && a == agent
}
