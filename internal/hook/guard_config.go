package hook

import "strings"

// configFacts is what the config pairs of one git call may do, from both
// routes that set them: GIT_CONFIG* variables (scope.assign) and
// -c / --config-env options (git). Each field holds the first pair that
// matched, spelled for the refusal, "" for none.
type configFacts struct {
	push   string // may redirect a bare push
	maps   string // may map a push source to another destination
	alias  string // defines an alias, which can rename the subcommand (#5133)
	opaque string // its key cannot be read, so it could define an alias (#4826)
	hooks  string // sets core.hooksPath
}

// add classifies one config pair. text is how the pair was spelled, for the
// refusal; key is its config key; unreadable marks a key built by an
// expansion, which the guard cannot read.
func (f *configFacts) add(text, key string, unreadable bool) {
	if f.hooks == "" && strings.EqualFold(key, "core.hooksPath") {
		f.hooks = text
	}
	switch {
	case isAliasKey(key):
		first(&f.alias, text)
	case unreadable || key == "" || includesConfig(key):
		first(&f.opaque, text)
	}
	if redirectsPush(key) {
		first(&f.push, text)
	}
	if mapsPush(key) {
		first(&f.maps, text)
	}
}

// addFlag records a `-c key=val` or `--config-env key=VAR` pair. opt is how
// the option was spelled; a hidden pair may hold its substitution in the key.
func (f *configFacts) addFlag(opt, pair string, hidden bool) {
	key, _, _ := strings.Cut(pair, "=")
	f.add(opt+pair, key, hidden)
}

// addEnv records the GIT_CONFIG* variable k=v, spelled a. Any of them may
// redirect a bare push. GIT_CONFIG_KEY_n names a key; the others set keys the
// guard cannot read (GIT_CONFIG_PARAMETERS, or a config file: GIT_CONFIG,
// _GLOBAL, _SYSTEM), and COUNT and VALUE_n set nothing on their own.
func (f *configFacts) addEnv(a, k, v string) {
	first(&f.push, a)
	switch {
	case k == "GIT_CONFIG_PARAMETERS":
		first(&f.maps, a)
		first(&f.opaque, a)
	case k == "GIT_CONFIG" || k == "GIT_CONFIG_GLOBAL" || k == "GIT_CONFIG_SYSTEM":
		first(&f.opaque, a)
	case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
		hooks := f.hooks
		f.add(a, v, strings.ContainsAny(v, "$`"))
		// core.hooksPath through the environment is not refused today; which
		// keys are dangerous is not this type's call.
		f.hooks = hooks
	}
}

func first(dst *string, text string) {
	if *dst == "" {
		*dst = text
	}
}
