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
