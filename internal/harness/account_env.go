package harness

// accountEnv selects a configured home, leaving the harness's default alone
// when home is empty. Values are process environment entries, not shell words.
func accountEnv(varName, home string) []string {
	if home == "" {
		return nil
	}
	return []string{varName + "=" + home}
}
