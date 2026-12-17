package hook

import "testing"

// One table drives both routes: a pair classifies the same through
// GIT_CONFIG_KEY_n and through -c.
func TestConfigFactsRoutes(t *testing.T) {
	cases := []struct {
		name, key                        string
		hidden                           bool
		push, maps, alias, opaque, hooks bool
	}{
		{name: "alias", key: "alias.p", alias: true},
		{name: "push default", key: "push.default", push: true, maps: true},
		{name: "remote push", key: "remote.origin.push", push: true, maps: true},
		{name: "remote pushdefault", key: "remote.pushdefault", push: true},
		{name: "branch remote", key: "branch.main.remote", push: true},
		{name: "include", key: "include.path", push: true, maps: true, opaque: true},
		{name: "empty key", key: "", push: true, maps: true, opaque: true},
		{name: "hidden key", key: "user.name", hidden: true, opaque: true, hooks: true},
		{name: "hooksPath", key: "core.hooksPath", hooks: true},
		{name: "harmless", key: "user.name"},
	}
	for _, tc := range cases {
		for _, route := range []string{"flag", "env"} {
			t.Run(tc.name+"/"+route, func(t *testing.T) {
				var f configFacts
				if route == "flag" {
					k := tc.key
					if tc.hidden {
						k += "$x" // the key itself holds the substitution
					}
					f.addFlag("-c", k+"=x", tc.hidden)
				} else {
					hidden := tc.hidden
					v := tc.key
					if hidden {
						v += "$x"
					}
					f.addEnv("GIT_CONFIG_KEY_0="+v, "GIT_CONFIG_KEY_0", v, false)
				}
				got := [5]bool{f.push != "", f.maps != "", f.alias != "", f.opaque != "", f.hooks != ""}
				want := [5]bool{tc.push, tc.maps, tc.alias, tc.opaque, tc.hooks}
				// The env route sets push for any GIT_CONFIG* variable.
				if route == "env" {
					want[0] = true
				}
				if tc.hidden {
					want[0], want[1] = true, true // `$` in the key
				}
				if got != want {
					t.Fatalf("push,maps,alias,opaque,hooks = %v, want %v", got, want)
				}
			})
		}
	}
}

func TestConfigFactsFirstWins(t *testing.T) {
	var f configFacts
	f.addFlag("-c", "alias.a=x", false)
	f.addFlag("-c", "alias.b=y", false)
	if f.alias != "-calias.a=x" {
		t.Fatalf("alias = %q", f.alias)
	}
}
