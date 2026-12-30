package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/l4ci/rota/internal/cfgdir"
	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/jsonx"
)

// The global config is a machine-wide config.json in the rota config dir,
// beside connections.json. It is the runtime layer under .rota/config.json:
// Load resolves schema default < global < project < local, so a value set once
// applies to every project that does not set that key (reverses #194).

// GlobalPath is the global config file under dir, the rota config dir.
func GlobalPath(dir string) string { return filepath.Join(dir, "config.json") }

// GlobalKeyError reports why a schema key may not live in the global layer.
// Project-owned keys describe one checkout; round.role belongs to one machine
// in one project. Other machine keys may supply defaults across projects.
// Unknown keys are left to the caller's schema validation.
func GlobalKeyError(key string) error {
	if k, ok := SchemaKey(key); ok && k.ProjectOwned {
		return fmt.Errorf("%w %q", ErrProjectOwned, key)
	}
	if key == RoundRoleKey {
		return fmt.Errorf("%w %q: the global layer merges into every project, so a support role would fence them all; set it in .rota/config.local.json", ErrLocalOnly, key)
	}
	return nil
}

// SaveGlobal merges the schema keys set in root's .rota/config.json (never
// config.local.json) into the global config under dir. Keys the project does
// not set stay as they are: projects inherit the global, so replacing it would
// delete inherited values. It returns the keys it saved, in schema order, and
// whether any of them held a different value in the global config before.
func SaveGlobal(root, dir string) ([]string, bool, AutonomyMigration, error) {
	raw, err := ReadLayer(configPath(root))
	if err != nil {
		return nil, false, AutonomyMigration{}, fmt.Errorf("no .rota/config.json to save: %w", err)
	}
	cfg, ok := decodeObject(raw)
	if !ok {
		return nil, false, AutonomyMigration{}, ErrCorrupt
	}
	vals := map[string]any{}
	for _, k := range Keys {
		if v, ok := walk(cfg, k.Name); ok {
			vals[k.Name] = v
		}
	}
	// An auto from a project stamped before the split is one-hop: copy it as
	// roundtrip, since MergeGlobal stamps the global as current (#1101).
	var am AutonomyMigration
	if vals[AutonomyLevelKey] == "auto" && autonomyStale(cfg) {
		vals[AutonomyLevelKey] = "roundtrip"
		am.GlobalRewrite = true
	}
	// An unparseable global reads as empty here: MergeGlobal refuses it below.
	before, _ := LoadGlobal(dir)
	saved, err := MergeGlobal(dir, vals)
	if err != nil {
		return saved, false, am, err
	}
	changed := false
	for _, k := range saved {
		if old, ok := before[k]; !ok || !reflect.DeepEqual(old, vals[k]) {
			changed = true
			break
		}
	}
	return saved, changed, am, nil
}

// globalCorrupt is ErrCorrupt for the global config, named by its full path.
type globalCorrupt struct{ path string }

func (e globalCorrupt) Error() string        { return e.path + " is not a valid JSON object" }
func (e globalCorrupt) Is(target error) bool { return target == ErrCorrupt }

// LoadGlobal is the global config's values by dotted schema key. A missing
// or blank file is no values and no error. A non-blank file that is not a JSON
// object is an error (ErrCorrupt), for the caller to warn about. Keys outside
// the schema, the project-owned ones, round.role and nulls are dropped.
func LoadGlobal(dir string) (map[string]any, error) {
	raw, err := ReadLayer(GlobalPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	cfg, ok := decodeObject(raw)
	if !ok {
		return nil, globalCorrupt{GlobalPath(dir)}
	}
	return globalValues(cfg), nil
}

// globalValues is what a global document supplies to projects, by schema key.
func globalValues(cfg *jsonx.Object) map[string]any {
	vals := map[string]any{}
	for _, k := range Keys {
		if v, ok := walk(cfg, k.Name); ok && GlobalKeyError(k.Name) == nil {
			vals[k.Name] = v
		}
	}
	return vals
}

// updateGlobal is a strict locked update of the global config under dir. With
// stamp, mutate runs behind the stamp, written under the same lock before the
// value: a post-split autonomy.level must never meet a stale stamp, or a
// concurrent fill would rewrite it, and a failed stamp leaves the value unwritten (#1101, #1502).
// A stamp this call wrote is undone when the value then fails to write, so a
// leftover stamp never blesses a pre-split auto fill has yet to migrate (#1517).
func updateGlobal(dir string, stamp bool, mutate func(any) (any, error)) error {
	var undo func()
	path := GlobalPath(dir)
	err := fsio.UpdateJSONStrictBlank(path, jsonx.NewObject(), func(doc any) (any, error) {
		if stamp {
			prev, perr := os.ReadFile(globalStampPath(dir))
			had := perr == nil
			wrote := globalStale(dir)
			if err := stampGlobal(dir); err != nil {
				return nil, err
			}
			if wrote {
				undo = func() {
					if had {
						_ = fsio.WriteFileAtomic(globalStampPath(dir), prev)
					} else {
						_ = os.Remove(globalStampPath(dir))
					}
				}
			}
		}
		return mutate(doc)
	})
	if err != nil && undo != nil {
		_ = fsio.Locked(path, fsio.LockTimeout, func() error { undo(); return nil })
	}
	return err
}

// MergeGlobal writes vals (dotted schema key to value) into the global config
// under dir, keeping every other key already there. A global file that does
// not parse is an error (fsio.ErrUnreadable) and is left as it is. Project-owned,
// local-only and non-schema keys are skipped. It returns the keys it wrote, in
// schema order.
func MergeGlobal(dir string, vals map[string]any) ([]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	saved := []string{}
	_, stamp := vals[AutonomyLevelKey]
	err := updateGlobal(dir, stamp, func(doc any) (any, error) {
		cfg, ok := doc.(*jsonx.Object)
		if !ok {
			return nil, globalNotObject(dir)
		}
		saved = saved[:0]
		for _, k := range Keys {
			if v, ok := vals[k.Name]; ok && GlobalKeyError(k.Name) == nil {
				cfg = fillKey(cfg, "", strings.Split(k.Name, "."), v)
				saved = append(saved, k.Name)
			}
		}
		return cfg, nil
	})
	return saved, err
}

// ErrGlobalNotObject is SetGlobal's and UnsetGlobal's answer when the global
// config holds JSON that is not an object.
var ErrGlobalNotObject = errors.New("the global config is not a JSON object; fix or remove it, rota will not overwrite it")

// globalNotObject is ErrGlobalNotObject naming the global config under dir.
func globalNotObject(dir string) error {
	return fmt.Errorf("%w: %s", ErrGlobalNotObject, GlobalPath(dir))
}

// ErrProjectOwned is SetGlobal's answer for a key a project owns.
var ErrProjectOwned = errors.New("project-owned key, not a global one")

// ErrLocalOnly is SetGlobal's answer for a key that belongs in one machine's
// config.local.json: the global layer merges into every project, so writing it
// there would apply it to all of them.
var ErrLocalOnly = errors.New("machine-local key, not a global one")

// ShowGlobal lists the global config's own values, not the merged runtime
// ones: every schema key in schema order, or the one key given. A key the
// global config sets reports source "global" and its value; any other reports
// its default with source "default". Ineligible global keys are unknown keys here.
func ShowGlobal(dir, key string, one bool) ([]Entry, error) {
	vals, err := LoadGlobal(dir)
	if err != nil {
		return nil, err
	}
	var out []Entry
	for _, k := range Keys {
		if GlobalKeyError(k.Name) != nil || (one && k.Name != key) {
			continue
		}
		e := Entry{Key: k.Name, Value: Default(k), Source: "default", Schema: &k}
		if v, ok := vals[k.Name]; ok {
			e.Value, e.Source = v, "global"
		}
		out = append(out, e)
	}
	if len(out) == 0 && one {
		if IsCommandKey(key) {
			doc := readObject(GlobalPath(dir))
			if doc == nil {
				doc = jsonx.NewObject()
			}
			return commandChild(doc, key, "global"), nil
		}
		return nil, fmt.Errorf("%w %q", ErrUnknownKey, key)
	}
	return out, nil
}

// SetGlobal is Set on the global config under dir, with the same validation. A
// project-owned key and round.role are refused.
func SetGlobal(dir, key, raw string) (SetResult, error) {
	if err := GlobalKeyError(key); err != nil {
		return SetResult{}, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return SetResult{}, err
	}
	return setAt(GlobalPath(dir), globalNotObject(dir), key, raw,
		func(path string, def any, mutate func(any) (any, error)) error {
			return updateGlobal(dir, key == AutonomyLevelKey, mutate)
		})
}

// UnsetGlobal removes key from the global config under dir, so projects fall
// back to the schema default. It reports whether the key was there.
func UnsetGlobal(dir, key string) (bool, error) {
	return unsetAt(GlobalPath(dir), globalNotObject(dir), key)
}

// GlobalSupplies is whether the global config under the rota config dir sets
// key, so a project can drop its own value and inherit it. env locates the dir.
func GlobalSupplies(env cfgdir.Env, key string) bool {
	dir, err := cfgdir.Dir(env)
	if err != nil {
		return false
	}
	vals, _ := LoadGlobal(dir)
	_, ok := vals[key]
	return ok
}
