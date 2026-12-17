package config

import (
	"fmt"
	"strings"
)

// StringList is the one parse of a list-of-strings config value: entries
// trimmed, blanks dropped, order kept. A value that is not a list, or an entry
// that is not a string, is an error naming key. The entries read before a bad
// entry come back with the error: tolerant readers use them, strict readers
// refuse on the error.
func StringList(key string, v any) ([]string, error) {
	raw, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a list of strings", key)
	}
	var out []string
	for _, e := range raw {
		s, ok := e.(string)
		if !ok {
			return out, fmt.Errorf("%s must be a list of strings", key)
		}
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}
