package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/labels"
	"github.com/l4ci/rota/internal/rotatree"
)

// The `rota config show|set|check` verbs, ported from bin/hv-config-show,
// hv-config-set and hv-config-schema-check. Each reads .rota/config.json and
// .rota/config.local.json under root, the project root.

// Entry is one row of `config show`: a key, its effective value and the layer
// that supplied it ("local", "project", "global" or "default").
type Entry struct {
	Key    string
	Value  any
	Source string
	Schema *Key // the schema row; nil for a hand-edited key outside the schema
	// Global is what the global config holds for the key; HasGlobal is false
	// when it holds none. ShowGlobal leaves both unset: its Value is the global value.
	Global    any
	HasGlobal bool
}

// ErrUnknownKey is Show's answer for a key that is neither in the schema nor
// set in the merged config.
var ErrUnknownKey = errors.New("unknown config key")

// ErrMalformedKey is Set's answer for a dotted path with an empty segment.
var ErrMalformedKey = errors.New("malformed key path")

// ErrNotSchemaKey is Set's answer for a key outside the schema table.
var ErrNotSchemaKey = errors.New("not a config key")

// ErrBadValue is Set's answer for a value its key cannot hold.
var ErrBadValue = errors.New("invalid value")

// ErrNotObject is Set's answer when config.json holds JSON that is not an object.
var ErrNotObject = errors.New(".rota/config.json is not a JSON object; fix or remove it, rota will not overwrite it")

func configPath(root string) string { return rotatree.Config(root) }

func localPath(root string) string { return rotatree.ConfigLocal(root) }

// CommandsKey is the object row holding one worker command per harness kind.
const CommandsKey = "round.commands"

// IsCommandKey is whether name is round.commands.<kind> for a harness kind.
func IsCommandKey(name string) bool {
	kind, ok := strings.CutPrefix(name, CommandsKey+".")
	return ok && slices.Contains(AccountKinds, kind)
}

// IsSchemaKey is whether name is a row of Keys, or one entry of an object row
// (round.commands.<kind>).
func IsSchemaKey(name string) bool {
	for _, k := range Keys {
		if k.Name == name {
			return true
		}
	}
	return IsCommandKey(name)
}

// Show lists the effective value of every schema key in schema order, or of
// the one key given. Values resolve from the merged runtime config; a missing
// or null key uses its default, including when a local override replaced its
// parent. The source names the supplying layer (local, project or global), or "default" on fallback. A key
// outside the schema is accepted when the merged config holds it, so a
// hand-edited key stays readable; the old helper rejected it.
func Show(env cfgdir.Env, root string, key string, one bool) ([]Entry, error) {
	merged, l := loadLayers(env, root)
	source := func(key string) string {
		if _, ok := walk(l.local, key); ok {
			return "local"
		}
		if _, ok := walk(l.project, key); !ok {
			if _, ok := walk(l.global, key); ok {
				return "global"
			}
		}
		return "project"
	}
	row := func(k Key) Entry {
		v, configured := effectiveValue(merged, k)
		src := "default"
		if configured {
			src = source(k.Name)
		} else if k.Name == RoundAutoBundleKey {
			// The default follows autonomy.level, so say which level it read.
			src = "default (autonomy.level " + AutonomyLevel(merged) + ")"
		}
		gv, hasG := walk(l.global, k.Name)
		return Entry{Key: k.Name, Value: v, Source: src, Schema: &k, Global: gv, HasGlobal: hasG}
	}
	var out []Entry
	for _, k := range Keys {
		if !one || k.Name == key {
			out = append(out, row(k))
		}
	}
	if !one || len(out) > 0 {
		return out, nil
	}
	if v, ok := walk(merged, key); ok {
		return []Entry{{Key: key, Value: v, Source: source(key)}}, nil
	}
	if IsCommandKey(key) {
		return []Entry{{Key: key, Value: "", Source: "default"}}, nil
	}
	return nil, fmt.Errorf("%w %q", ErrUnknownKey, key)
}

// commandChild is the one-key display of a supported command child in a single
// layer: that layer's value with source, or "" and "default" when it holds none.
func commandChild(layer any, key, source string) []Entry {
	if v, ok := walk(layer, key); ok {
		return []Entry{{Key: key, Value: v, Source: source}}
	}
	return []Entry{{Key: key, Value: "", Source: "default"}}
}

// Default is the default of k as a fresh value, so callers cannot edit the table.
func Default(k Key) any {
	if list, isList := k.Default.([]any); isList {
		return append([]any{}, list...)
	}
	return k.Default
}

// Line is the old helper's output line, `key = json  (source: x)`, with the
// schema key's scope beside the source: `(source: x, scope: machine)`.
func (e Entry) Line() string {
	b, err := jsonx.MarshalCompact(e.Value)
	if err != nil {
		b = []byte(fmt.Sprint(e.Value))
	}
	scope := ""
	if e.Schema != nil && e.Schema.Scope != "" {
		scope = ", scope: " + string(e.Schema.Scope)
	}
	return fmt.Sprintf("%s = %s  (source: %s%s)", e.Key, b, e.Source, scope)
}

// Coerce parses a `config set` value: JSON first, else the raw string.
func Coerce(raw string) any {
	if v, err := jsonx.Decode([]byte(raw)); err == nil {
		return v
	}
	return raw
}

// SetResult is what Set did.
type SetResult struct {
	Value       any
	Previous    any
	HadPrevious bool
	Changed     bool
	// Migration is the old auto the set rewrote to roundtrip before writing
	// (autonomySet), for the caller to say so.
	Migration AutonomyMigration
}

// Layer is the file a write lands in.
type Layer int

const (
	// LayerProject is .rota/config.json, where `config set` writes.
	LayerProject Layer = iota
	// LayerLocal is .rota/config.local.json, the per-developer overlay.
	LayerLocal
)

// ErrLocalNotObject is SetIn's and Unset's answer when config.local.json holds
// JSON that is not an object.
var ErrLocalNotObject = errors.New(".rota/config.local.json is not a JSON object; fix or remove it, rota will not overwrite it")

func (l Layer) path(root string) string {
	if l == LayerLocal {
		return localPath(root)
	}
	return configPath(root)
}

func (l Layer) notObject() error {
	if l == LayerLocal {
		return ErrLocalNotObject
	}
	return ErrNotObject
}

// Validate is the check Set applies before it writes: key must be well formed
// and in the schema, and raw (JSON when it parses, else the string) a value
// the key can hold. A screen asks it before it commits, so it rejects exactly
// what `config set` would.
func Validate(key, raw string) error {
	if err := ValidateKey(key); err != nil {
		return err
	}
	return validateValue(key, Coerce(raw))
}

// ValidateKey is Validate's key half: key must be a well formed dotted path
// and in the schema. `config unset` asks it, since a removal has no value.
func ValidateKey(key string) error {
	for _, s := range strings.Split(key, ".") {
		if s == "" {
			return fmt.Errorf("%w %q", ErrMalformedKey, key)
		}
	}
	if !IsSchemaKey(key) {
		return fmt.Errorf("%w %q", ErrNotSchemaKey, key)
	}
	return nil
}

// Set writes value (JSON when it parses, else the raw string) at the dotted
// key of .rota/config.json and never touches config.local.json. The key must be
// in the schema. Intermediate objects are created, or replaced when a scalar
// is in the way. A missing file counts as {}; a file that does not parse is
// fsio.ErrUnreadable and one holding any other JSON than an object is
// ErrNotObject; both are left untouched. The file is rewritten as
// json.dumps(indent=2) whether or not the value changed, as the old helper did.
func Set(root, key, raw string) (SetResult, error) {
	return SetIn(root, key, raw, LayerProject)
}

// SetIn is Set on the chosen layer. LayerLocal writes config.local.json, which
// overrides config.json on this machine.
func SetIn(root, key, raw string, layer Layer) (SetResult, error) {
	if err := Validate(key, raw); err != nil {
		return SetResult{}, err
	}
	return autonomySet(root, key, func() (SetResult, error) {
		return setAt(layer.path(root), layer.notObject(), key, raw, fsio.UpdateJSONStrictBlank)
	})
}

// LocalListMaskWarning describes a local list replacing a non-empty global
// list. It is advisory: an unavailable global config must not fail a local set.
func LocalListMaskWarning(env cfgdir.Env, root, key string, value any) string {
	k, ok := SchemaKey(key)
	if !ok || k.Type != TypeList {
		return ""
	}
	if slices.Contains(accountMergeKeys[:], key) || (k.EmptyUnset && len(asList(value)) == 0) {
		return ""
	}
	dir, err := cfgdir.Dir(env)
	if err != nil {
		return ""
	}
	vals, err := LoadGlobal(dir)
	if err != nil {
		return ""
	}
	if list, ok := vals[key].([]any); ok && len(list) > 0 {
		return fmt.Sprintf("%s in %s replaces the entire list from %s; lists are not merged", key, localPath(root), GlobalPath(dir))
	}
	return ""
}

// ReadLayer is os.ReadFile for a project layer (config.json or
// config.local.json), with the one rule every reader and writer of those two
// shares: a blank file, one holding only whitespace, reads as {}. A file that
// does not parse is returned as it is, for the caller to refuse.
func ReadLayer(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err == nil && len(bytes.TrimSpace(raw)) == 0 {
		return []byte("{}"), nil
	}
	return raw, err
}

// CheckLayer is nil when the layer's file is missing or holds a JSON object,
// else the user's file refused as it is: fsio.ErrUnreadable for one that cannot
// be read or does not parse, the layer's not-object error for any other JSON.
// Every error names the file. A reader that would otherwise skip the layer and
// carry on with defaults calls it first.
func CheckLayer(root string, layer Layer) error {
	_, err := readStrictObject(layer.path(root), layer.notObject())
	return err
}

// readStrictObject is the one strict read of a config file, by the ReadLayer rule: a
// missing or blank file is an empty object. One that cannot be read or does not
// parse is fsio.ErrUnreadable naming it, any other JSON than an object is
// notObject.
func readStrictObject(path string, notObject error) (*jsonx.Object, error) {
	doc, err := fsio.ReadJSONStrictBlank(path, jsonx.NewObject())
	if err != nil {
		return nil, err
	}
	obj := asObject(doc)
	if obj == nil {
		return nil, notObject
	}
	return obj, nil
}

// setAt is SetIn on the config file at path; notObject is the error for a file
// that holds JSON other than an object.
// update is fsio.UpdateJSON, or UpdateJSONStrict for a file whose loss is
// destructive.
func setAt(path string, notObject error, key, raw string, update func(string, any, func(any) (any, error)) error) (SetResult, error) {
	if err := Validate(key, raw); err != nil {
		return SetResult{}, err
	}
	segs := strings.Split(key, ".")
	value := Coerce(raw)
	var res SetResult
	res.Value = value
	err := update(path, jsonx.NewObject(), func(doc any) (any, error) {
		cfg, ok := doc.(*jsonx.Object)
		if !ok {
			return nil, notObject
		}
		before, err := jsonx.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		res.Previous, res.HadPrevious = Lookup(cfg, key)
		putIn(cfg, segs, value)
		after, err := jsonx.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		res.Changed = !bytes.Equal(before, after)
		return cfg, nil
	})
	return res, err
}

// Reset drops key's local override, then makes the project value the default: a
// required key is written with its default unless the global config under env
// supplies it, any other key is removed from the project layer.
func Reset(root string, env cfgdir.Env, key string) error {
	if _, err := Unset(root, key, LayerLocal); err != nil {
		return err
	}
	for _, k := range Keys {
		if k.Name != key {
			continue
		}
		if k.Required && !GlobalSupplies(env, key) {
			b, err := jsonx.MarshalCompact(Default(k))
			if err != nil {
				return err
			}
			_, err = Set(root, key, string(b))
			return err
		}
		_, err := Unset(root, key, LayerProject)
		return err
	}
	if err := Validate(key, ""); err != nil {
		return err
	}
	if IsCommandKey(key) {
		_, err := Unset(root, key, LayerProject)
		return err
	}
	return nil
}

// ResetKey is Reset that also reports whether the local or project layer held
// the key before, so `config unset` can say a key was not set.
func ResetKey(root string, env cfgdir.Env, key string) (had bool, err error) {
	if err := ValidateKey(key); err != nil {
		return false, err
	}
	for _, l := range []Layer{LayerLocal, LayerProject} {
		cur, err := readStrictObject(l.path(root), l.notObject())
		if err != nil {
			return false, err
		}
		if _, ok := Lookup(cur, key); ok {
			had = true
		}
	}
	if !had {
		return false, nil
	}
	return had, Reset(root, env, key)
}

// Unset removes key from the layer's file, and the objects it leaves empty. It
// reports whether the key was there; a layer without the key is not rewritten.
// A file CheckLayer refuses is refused here too and left untouched.
func Unset(root, key string, layer Layer) (removed bool, err error) {
	return unsetAt(layer.path(root), layer.notObject(), key)
}

// Has is whether the layer's file holds key: what Unset on that layer would
// remove.
func Has(root, key string, layer Layer) (bool, error) {
	cur, err := readStrictObject(layer.path(root), layer.notObject())
	if err != nil {
		return false, err
	}
	_, ok := Lookup(cur, key)
	return ok, nil
}

// unsetAt is Unset on the config file at path.
func unsetAt(path string, notObject error, key string) (removed bool, err error) {
	cur, err := readStrictObject(path, notObject)
	if err != nil {
		return false, err
	}
	if _, ok := Lookup(cur, key); !ok {
		return false, nil
	}
	segs := strings.Split(key, ".")
	err = fsio.UpdateJSONStrictBlank(path, jsonx.NewObject(), func(doc any) (any, error) {
		cfg, ok := doc.(*jsonx.Object)
		if !ok {
			return nil, notObject
		}
		removed = deleteIn(cfg, segs)
		return cfg, nil
	})
	return removed, err
}

// putIn sets value at segs below cfg, creating intermediate objects or
// replacing a scalar in the way.
func putIn(cfg *jsonx.Object, segs []string, value any) {
	cur := cfg
	for _, s := range segs[:len(segs)-1] {
		next, ok := getObject(cur, s)
		if !ok {
			next = jsonx.NewObject()
			cur.Set(s, next)
		}
		cur = next
	}
	cur.Set(segs[len(segs)-1], value)
}

func asObject(v any) *jsonx.Object {
	o, _ := v.(*jsonx.Object)
	return o
}

// deleteIn deletes segs below o and any parent object that ends up empty.
func deleteIn(o *jsonx.Object, segs []string) bool {
	if len(segs) == 1 {
		if _, ok := o.Get(segs[0]); !ok {
			return false
		}
		o.Delete(segs[0])
		return true
	}
	child, ok := getObject(o, segs[0])
	if !ok || !deleteIn(child, segs[1:]) {
		return false
	}
	if child.Len() == 0 {
		o.Delete(segs[0])
	}
	return true
}

// projectPathKeys hold a path relative to the project root.
var projectPathKeys = map[string]bool{"release.versionFile": true}

func inRange(n interface{ Int64() (int64, error) }, min, max int) bool {
	i, err := n.Int64()
	return err == nil && i >= int64(min) && i <= int64(max)
}

// rangeWant words a bound for both range errors, `config set` and Int.
// MaxInt is the "no upper bound" sentinel of the unbounded integer settings.
func rangeWant(min, max int) string {
	if max == MaxInt {
		return fmt.Sprintf("an integer of %d or more", min)
	}
	return fmt.Sprintf("an integer from %d to %d", min, max)
}

// openEnumKeys are the enum keys whose readers accept more than their listed
// choices (a removed value still reads, a harness or backend may be added), so
// `config set` accepts other values too. Every other enum key's Choices are the
// whole set, as its reader refuses anything else, and `config set` refuses it.
var openEnumKeys = map[string]bool{"work.isolation": true, "work.mergeStrategy": true, RoundDispatchKey: true, "qa.gate": true}

// CheckEnum reports whether value is one of the schema choices of an enum key,
// for a loader that reads the key from a hand-edited file. Pass the raw
// config.Value, not config.String, so the error names a non-string value.
func CheckEnum(key string, value any) error { return validateEnum(key, value) }

func validateEnum(key string, value any) error {
	k, _ := SchemaKey(key)
	if s, ok := value.(string); ok {
		// An enum whose default is empty is unset by writing the empty string.
		if s == "" && k.Default == "" {
			return nil
		}
		for _, c := range k.Choices {
			if s == c {
				return nil
			}
		}
	}
	return fmt.Errorf("%w for %s (got %v): want one of %s", ErrBadValue, key, value, strings.Join(k.Choices, ", "))
}

// validateEscalateIssue holds orchestrator.escalateIssue to what its reader
// takes: 0 or "" (unset), a positive number, or a tracker key. A digit string
// is a key, as the reader parses it.
func validateEscalateIssue(value any) error {
	const want = "must be an issue number or a key like PROJ-123"
	switch v := value.(type) {
	case json.Number:
		if !inRange(v, 0, MaxInt) {
			return fmt.Errorf("%w for %s: want %s", ErrBadValue, EscalateIssueKey, rangeWant(0, MaxInt))
		}
	case string:
		if s := strings.TrimSpace(v); s != "" {
			if _, ok := ParseIssueRef(s); !ok {
				return fmt.Errorf("%w for %s: %s (got %q)", ErrBadValue, EscalateIssueKey, want, s)
			}
		}
	}
	return nil
}

// validateValue rejects a value its key cannot hold. A bounded int key takes
// an integer inside its Min..Max. A project path key takes a relative path that
// stays inside the project, or "" to clear it.
func validateValue(key string, value any) error {
	if err := validateType(key, value); err != nil {
		return err
	}
	if key == RoundRosterKey {
		_, err := ParseRoundRoster(value)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrBadValue, err)
		}
		return nil
	}
	if key == RoundSupportKey {
		name := strings.TrimSpace(value.(string))
		if name == "main" {
			return fmt.Errorf("%w for round.support: main is reserved for the main machine", ErrBadValue)
		}
		if name != "" {
			if err := CheckName(key, name); err != nil {
				return fmt.Errorf("%w: %v", ErrBadValue, err)
			}
		}
		return nil
	}
	if key == GitRemoteKey {
		name, ok := value.(string)
		if !ok {
			return fmt.Errorf("%w for %s: want a remote name", ErrBadValue, key)
		}
		if err := ValidGitRemote(name); err != nil {
			return fmt.Errorf("%w for %s: %v", ErrBadValue, key, err)
		}
		return nil
	}
	if IsCommandKey(key) {
		if _, ok := value.(string); !ok {
			return fmt.Errorf("%w for %s: want a command string", ErrBadValue, key)
		}
		return nil
	}
	if key == EscalateIssueKey {
		return validateEscalateIssue(value)
	}
	if k, ok := SchemaKey(key); ok && k.Min != nil && k.Max != nil {
		if n, ok := value.(json.Number); !ok || !inRange(n, *k.Min, *k.Max) {
			return fmt.Errorf("%w for %s: want %s", ErrBadValue, key, rangeWant(*k.Min, *k.Max))
		}
		return nil
	}
	if key == ReviewKey {
		if _, err := ParseReviewPolicy(value); err != nil {
			return fmt.Errorf("%w for %s: %v", ErrBadValue, key, err)
		}
		return nil
	}
	if key == labels.ExtraKey {
		if _, err := ExtraLabels(value); err != nil {
			return fmt.Errorf("%w for %s: %v", ErrBadValue, key, err)
		}
		return nil
	}
	if key == LensesKey {
		if _, err := ParseLenses(value); err != nil {
			return fmt.Errorf("%w for %s: %v", ErrBadValue, key, err)
		}
		return nil
	}
	if ok, err := validateChange(key, value); ok {
		if err != nil {
			return fmt.Errorf("%w for %s: %v", ErrBadValue, key, err)
		}
		return nil
	}
	if k, ok := SchemaKey(key); ok && k.Type == TypeEnum && !openEnumKeys[key] {
		return validateEnum(key, value)
	}
	if !projectPathKeys[key] {
		return nil
	}
	s, ok := value.(string)
	if !ok {
		return fmt.Errorf("%w for %s: want a project-relative path string", ErrBadValue, key)
	}
	if s == "" {
		return nil
	}
	clean := filepath.Clean(s)
	if filepath.IsAbs(s) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w for %s: %q is not inside the project", ErrBadValue, key, s)
	}
	return nil
}

func getObject(o *jsonx.Object, key string) (*jsonx.Object, bool) {
	v, _ := o.Get(key)
	obj, ok := v.(*jsonx.Object)
	return obj, ok
}
