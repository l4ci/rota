package harness

import (
	"reflect"
	"testing"
)

func TestAccountEnvironment(t *testing.T) {
	for _, c := range []struct {
		name, home string
		want       []string
	}{
		{"CODEX_HOME", "", nil},
		{"CLAUDE_CONFIG_DIR", "/acct", []string{"CLAUDE_CONFIG_DIR=/acct"}},
		{"CODEX_HOME", "/home/w1", []string{"CODEX_HOME=/home/w1"}},
		{"OPENCODE_CONFIG_DIR", "/home/with spaces", []string{"OPENCODE_CONFIG_DIR=/home/with spaces"}},
		{"CUSTOM_HOME", "relative/$literal=home", []string{"CUSTOM_HOME=relative/$literal=home"}},
	} {
		if got := accountEnv(c.name, c.home); !reflect.DeepEqual(got, c.want) {
			t.Errorf("accountEnv(%q, %q) = %#v; want %#v", c.name, c.home, got, c.want)
		}
	}
}

func TestHomeEnvPrefix(t *testing.T) {
	for home, want := range map[string]string{
		"":                  "",
		"/home/w1":          "CODEX_HOME=/home/w1 ",
		"/home/with spaces": "CODEX_HOME=/home/with spaces ",
	} {
		if got := homeEnv(home); got != want {
			t.Errorf("homeEnv(%q) = %q; want %q", home, got, want)
		}
	}
}

func TestPickHomeAccount(t *testing.T) {
	accts := []HomeAccount{{"a", "/h/a"}, {"", "/h/none"}, {"b", "/h/b"}}
	for _, c := range []struct {
		name, current, want string
		load                map[string]int
	}{
		{"first when empty", "", "a", nil},
		{"least loaded", "", "b", map[string]int{"a": 1}},
		{"tie goes to config order", "", "a", map[string]int{"a": 1, "b": 1}},
		{"keeps the current account", "b", "b", map[string]int{"b": 5}},
		{"a removed account is re-picked", "gone", "a", nil},
	} {
		if got, _ := PickHomeAccount(accts, c.current, c.load); got.Name != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got.Name, c.want)
		}
	}
	if got, ok := PickHomeAccount(nil, "x", nil); ok || got.Home != "" {
		t.Errorf("no accounts is the default home: %+v %v", got, ok)
	}
}
