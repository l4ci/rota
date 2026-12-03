package harness

import (
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/shlex"
)

// scanLaunch finds the first matching token after binary. A wrapper's tokens
// are ignored, but quoted command strings before the binary are scanned too.
func scanLaunch(cmd, binary string, match func(string) bool) (string, error) {
	toks, err := shlex.Split(cmd)
	if err != nil {
		return "", err
	}
	seen := false
	for _, t := range toks {
		switch {
		case seen:
			if match(t) {
				return t, nil
			}
		case filepath.Base(t) == binary:
			seen = true
		case strings.ContainsAny(t, " \t\n\r\f\v"):
			hit, err := scanLaunch(t, binary, match)
			if err != nil {
				return "", err
			}
			if hit != "" {
				return hit, nil
			}
		}
	}
	return "", nil
}
