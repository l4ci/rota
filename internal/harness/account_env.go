package harness

// accountEnv selects a configured home, leaving the harness's default alone
// when home is empty. Values are process environment entries, not shell words.
func accountEnv(varName, home string) []string {
	if home == "" {
		return nil
	}
	return []string{varName + "=" + home}
}

// PickHomeAccount is the configured account a slot runs under: the one it
// ran under last while that is still configured, else the one holding the
// fewest other slots (ties in config order). Nothing configured is "": the
// harness's default home. A nameless account is skipped.
func PickHomeAccount(accts []HomeAccount, current string, load map[string]int) (HomeAccount, bool) {
	var best HomeAccount
	found := false
	for _, a := range accts {
		if a.Name == "" {
			continue
		}
		if a.Name == current {
			return a, true
		}
		if !found || load[a.Name] < load[best.Name] {
			best, found = a, true
		}
	}
	return best, found
}
