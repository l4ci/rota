// Package gitiso isolates test Git children from inherited configuration.
// Tests may install their own configuration after process setup, or supply a
// complete child environment instead of using the default fixture environment.
package gitiso

import (
	"os"
	"strings"
)

func inheritedEntry(key string) bool {
	return key == "GIT_CONFIG_COUNT" || key == "GIT_CONFIG_PARAMETERS" ||
		strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}

// Env returns a copy without inherited command-scope configuration and with
// global/system files disabled. Other Git variables, including identity, stay.
func Env(env []string) []string {
	out := make([]string, 0, len(env)+2)
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if !inheritedEntry(key) && key != "GIT_CONFIG_GLOBAL" && key != "GIT_CONFIG_SYSTEM" {
			out = append(out, entry)
		}
	}
	return append(out, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull)
}

// Scrub applies the same policy once to a test process, before tests install
// deliberate configuration for children of the code under test.
func Scrub() {
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if inheritedEntry(key) {
			os.Unsetenv(key)
		}
	}
	os.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
}
