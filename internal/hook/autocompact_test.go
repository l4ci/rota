package hook

import "testing"

func TestAutoCompactOnVariables(t *testing.T) {
	base := t.TempDir()
	paths := map[Scope]string{}
	for _, sc := range Scopes {
		paths[sc] = SettingsPath(sc, base) // no file: the key is unset
	}
	for _, name := range []string{"DISABLE_AUTO_COMPACT", "DISABLE_COMPACT"} {
		for value, want := range map[string]bool{"": true, "0": true, "false": true, "1": false, "true": false} {
			getenv := func(k string) string {
				if k == name {
					return value
				}
				return ""
			}
			if got := AutoCompactOn(getenv, paths); got != want {
				t.Errorf("%s=%q: on = %v, want %v", name, value, got, want)
			}
		}
	}
}

// An unknown home leaves the user settings unread, so the answer is not known.
func TestAutoCompactOnUnknownSettingsPath(t *testing.T) {
	base := t.TempDir()
	paths := map[Scope]string{
		ScopeProjectLocal: SettingsPath(ScopeProjectLocal, base),
		ScopeProject:      SettingsPath(ScopeProject, base),
	}
	if AutoCompactOn(func(string) string { return "" }, paths) {
		t.Error("auto-compact reported on without the user settings path")
	}
}
