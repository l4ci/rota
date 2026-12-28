package hook

// autoCompactKey is Claude Code's setting for automatic compaction.
const autoCompactKey = "autoCompactEnabled"

// AutoCompactOn reports whether Claude Code compacts this session by itself.
// Either DISABLE_* variable turns that off; otherwise the first of paths, in
// precedence order, that sets the key decides, and unset is on, Claude Code's
// default. It is false when the answer cannot be read: an unparsable file, a
// value that is no boolean or an unknown settings path. Managed settings and a
// --settings flag are not visible here.
func AutoCompactOn(getenv func(string) string, paths map[Scope]string) bool {
	for _, name := range []string{"DISABLE_AUTO_COMPACT", "DISABLE_COMPACT"} {
		if v := getenv(name); v != "" && v != "0" && v != "false" {
			return false
		}
	}
	for _, sc := range Scopes {
		if paths[sc] == "" {
			return false
		}
		o, err := ReadSettings(paths[sc])
		if err != nil {
			return false
		}
		if o == nil {
			continue
		}
		if v, ok := o.Get(autoCompactKey); ok {
			on, _ := v.(bool)
			return on
		}
	}
	return true
}
