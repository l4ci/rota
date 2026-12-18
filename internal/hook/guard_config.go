package hook

import (
	"regexp"
	"strings"
)

// configFacts is what the config pairs of one git call may do, from both
// routes that set them: config environment variables (scope.assign) and
// -c / --config-env options (git). Each field holds the first pair that
// matched, spelled for the refusal, "" for none.
type configFacts struct {
	push   string // may redirect a bare push
	maps   string // may map a push source to another destination
	alias  string // defines an alias, which can rename the subcommand (#5133)
	opaque string // its key cannot be read, so it could define an alias (#4826)
	hooks  string // sets core.hooksPath, or has a pair the guard cannot read
	loads  string // names a config file the guard cannot read, which can set core.hooksPath or remap a push (#5729)
}

// paramsLoad matches a GIT_CONFIG_PARAMETERS entry whose key is core.hooksPath
// or in the include or includeIf section: `'key'='value'`, or the older bare
// `key=value`.
var paramsLoad = regexp.MustCompile(`(?i)(^|['\s])(core\.hookspath|include\.|includeif\.)`)

// add classifies one config pair. text is how the pair was spelled, for the
// refusal; key is its config key; unreadable marks a key built by an
// expansion, which the guard cannot read.
func (f *configFacts) add(text, key string, unreadable bool) {
	if strings.EqualFold(key, "core.hooksPath") || unreadable {
		first(&f.hooks, text)
	}
	switch {
	case isAliasKey(key):
		first(&f.alias, text)
	case unreadable || key == "" || includesConfig(key):
		first(&f.opaque, text)
	}
	if includesConfig(key) {
		first(&f.loads, text)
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

// addEnv records a config variable k=v, spelled a. Any of them may
// redirect a bare push. GIT_CONFIG_KEY_n names a key; the others set keys the
// guard cannot read (GIT_CONFIG_PARAMETERS, or a config file: GIT_CONFIG,
// _GLOBAL, _SYSTEM, HOME, XDG_CONFIG_HOME), and COUNT and VALUE_n set nothing
// on their own.
func (f *configFacts) addEnv(a, k, v string, lost bool) {
	first(&f.push, a)
	switch {
	case k == "GIT_CONFIG_PARAMETERS":
		first(&f.maps, a)
		first(&f.opaque, a)
		// A value built by an expansion may hide any key from the match.
		if lost || strings.ContainsAny(v, "$`") || paramsLoad.MatchString(v) {
			first(&f.loads, a)
		}
	case k == "GIT_CONFIG" || k == "GIT_CONFIG_GLOBAL" || k == "GIT_CONFIG_SYSTEM" || k == "HOME" || k == "XDG_CONFIG_HOME":
		first(&f.opaque, a)
		first(&f.loads, a)
	case strings.HasPrefix(k, "GIT_CONFIG_KEY_"):
		f.add(a, v, lost || strings.ContainsAny(v, "$`"))
	}
}

func first(dst *string, text string) {
	if *dst == "" {
		*dst = text
	}
}
