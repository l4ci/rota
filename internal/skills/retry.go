package skills

import "strings"

// CommandFlags selects the roots and install mode of a skills command.
// Values must be validated CLI flag values; an empty value keeps the default.
type CommandFlags struct {
	Scope, Agent, Mode string
	CurrentAccount     bool
}

// OverwriteCommand retries a refused skills command with the same selections.
// In particular, an empty scope or mode must stay empty: update defaults to
// both scopes and each root's recorded mode.
func OverwriteCommand(verb string, flags CommandFlags) string {
	args := []string{"rota", "skills", verb}
	if flags.Scope != "" {
		args = append(args, "--scope", flags.Scope)
	}
	if flags.Agent != "" {
		args = append(args, "--agent", flags.Agent)
	}
	if flags.CurrentAccount {
		args = append(args, "--current-account")
	}
	if flags.Mode != "" {
		args = append(args, "--"+flags.Mode)
	}
	return strings.Join(append(args, "--overwrite"), " ")
}
