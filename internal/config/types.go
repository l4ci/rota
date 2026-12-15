package config

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
)

// validateType checks JSON shapes, leaving enum choices and key-specific rules
// to validateValue. ship.review also supports legacy booleans and policy objects.
func validateType(key string, value any) error {
	k, ok := SchemaKey(key)
	if !ok {
		return nil
	}
	if key == ReviewKey {
		switch value.(type) {
		case nil, string, bool, *jsonx.Object:
			return nil
		}
		return fmt.Errorf("%w for %s: expected enum string, bool or object", ErrBadValue, key)
	}
	var matches bool
	switch k.Type {
	case TypeBool:
		_, matches = value.(bool)
	case TypeInt:
		if n, ok := value.(json.Number); ok {
			_, err := n.Int64()
			matches = err == nil
		}
	case TypeIssue:
		switch v := value.(type) {
		case string:
			matches = true
		case json.Number:
			_, err := v.Int64()
			matches = err == nil
		}
	case TypeList:
		_, matches = value.([]any)
	case TypeObject:
		_, matches = value.(*jsonx.Object)
	case TypeString, TypePath, TypeEnum:
		_, matches = value.(string)
	}
	if matches {
		return nil
	}
	hint := ""
	if k.Type == TypeIssue {
		hint = " (an issue number or a tracker key like PROJ-123)"
	}
	if k.Type == TypeEnum {
		hint = "; choices: " + strings.Join(k.Choices, ", ")
	}
	if k.Type == TypeList {
		example := "command"
		if s, ok := value.(string); ok {
			example = s
		}
		b, _ := jsonx.MarshalCompact([]any{example})
		hint = "; use a JSON list, for example " + string(b)
	}
	return fmt.Errorf("%w for %s: expected %s%s", ErrBadValue, key, k.Type, hint)
}

// retiredOwned are the keys whose stored value Retired reports with its own
// message (autonomy.level and its loop note, the ship.review policy, lenses and
// the change.* tier keys), so TypeProblems leaves them to it rather than say
// the same thing twice.
func retiredOwned(key string) bool {
	switch key {
	case AutonomyLevelKey, ReviewKey, LensesKey, ChangeDocsPathsKey, ChangeRiskyPathsKey, ChangeSmallPathsKey, ChangeSmallBelowKey:
		return true
	}
	return false
}

// validateStored holds a stored value to exactly what `config set` accepts:
// the same validateValue, so check and set cannot drift. Keys Retired reports
// with their own message keep only the JSON shape check here.
func validateStored(k Key, value any) error {
	if retiredOwned(k.Name) {
		return validateType(k.Name, value)
	}
	return validateValue(k.Name, value)
}

// TypeProblems reports non-null values with a different JSON shape from their
// schema key, or that set would refuse (validateStored), including values hidden by a higher layer. Null means unset.
// It only diagnoses stored values; it never rewrites them.
func TypeProblems(env cfgdir.Env, root string) []string {
	out := []string{}
	for _, layer := range storedLayers(env, root) {
		for _, k := range Keys {
			if value, present := walk(layer.doc, k.Name); present {
				if err := validateStored(k, value); err != nil {
					out = append(out, fmt.Sprintf("%s: %v", layer.name, err))
				}
			}
		}
		// round.commands.<kind> children are not rows of Keys, but set holds
		// them to a command string.
		for _, kind := range AccountKinds {
			name := CommandsKey + "." + kind
			if value, present := walk(layer.doc, name); present {
				if err := validateValue(name, value); err != nil {
					out = append(out, fmt.Sprintf("%s: %v", layer.name, err))
				}
			}
		}
	}
	return out
}

type storedLayer struct {
	name string
	doc  any
}

// storedLayers exposes each supplying layer for diagnostics, before merging.
func storedLayers(env cfgdir.Env, root string) []storedLayer {
	return []storedLayer{
		{"global config", globalLayer(env)},
		{rotatree.Rel(rotatree.ConfigFile), fsio.LoadJSON(configPath(root), nil)},
		{rotatree.Rel(rotatree.ConfigLocalFile), fsio.LoadJSON(localPath(root), nil)},
	}
}
