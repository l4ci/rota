package harness

import (
	"path/filepath"
	"strings"

	"github.com/l4ci/rota/internal/shlex"
)

// launchDefaultModel substitutes a chosen model, or strips the default's model
// argument when none was chosen. A custom command must supply its own fallback.
func launchDefaultModel(cfg Config, model, defaultCommand, strip, commandKey string) (string, error) {
	cmd := cfg.Command
	if cmd == "" {
		cmd = defaultCommand
		if model == "" {
			cmd = strings.Replace(cmd, strip, "", 1)
		}
	} else if model == "" && strings.Contains(cmd, ModelPlaceholder) {
		return "", errUnsetModel(commandKey)
	}
	return strings.ReplaceAll(cmd, ModelPlaceholder, model), nil
}

// errUnsetModel is the refusal for a custom command that holds {model} when no model was chosen.
func errUnsetModel(commandKey string) error {
	return refuse(Usage, "%s holds {model} but no model was chosen: pass a tier model (round assign) or drop the placeholder", commandKey)
}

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
