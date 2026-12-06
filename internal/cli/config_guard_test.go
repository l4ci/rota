package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func guardedStore(t *testing.T, root string) rootStore {
	t.Helper()
	c := &Ctx{Deps: testDeps()}
	return rootStore{root: root, env: defaultDeps().projectsEnv(), guard: guardFor(c, root)}
}

func trackedConfig(t *testing.T, root string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(root, ".rota", "config.json"))
	return string(b)
}

// AC-1: the screen's tracked writes are refused on a support machine.
func TestConfigScreenRefusesTrackedWriteOnSupport(t *testing.T) {
	isolateGlobal(t)
	root := supportProject(t)
	before := trackedConfig(t, root)
	store := guardedStore(t, root)
	if _, _, err := store.Set("docs.path", "x", false); err == nil || !strings.Contains(err.Error(), "support machine") {
		t.Errorf("Set err = %v", err)
	}
	if err := store.Override("docs.path", "x"); err == nil {
		t.Error("Override on support: no refusal")
	}
	if err := store.Inherit("docs.path"); err == nil {
		t.Error("Inherit on support: no refusal")
	}
	if err := store.Reset("docs.path"); err == nil {
		t.Error("Reset on support: no refusal")
	}
	if got := trackedConfig(t, root); got != before {
		t.Errorf("config.json changed:\n%s", got)
	}
}

// AC-2: a machine key written from the screen lands in config.local.json.
func TestConfigScreenMachineKeyNeverTracked(t *testing.T) {
	isolateGlobal(t)
	root := trackerProject(t, `{"issues":{"source":"github"}}`+"\n")
	store := guardedStore(t, root)
	if err := store.Override("round.role", "main"); err != nil {
		t.Fatal(err)
	}
	if got := trackedConfig(t, root); strings.Contains(got, "role") {
		t.Errorf("config.json holds round.role:\n%s", got)
	}
	local, _ := os.ReadFile(filepath.Join(root, ".rota", "config.local.json"))
	if !strings.Contains(string(local), `"role": "main"`) {
		t.Errorf("config.local.json = %s", local)
	}
}

// AC-3: a non-default support key stops in file mode, as config set does.
func TestConfigScreenSupportKeyStopsInFileMode(t *testing.T) {
	isolateGlobal(t)
	root := trackerProject(t, "{}\n")
	store := guardedStore(t, root)
	if _, _, err := store.Set("round.support", "mac", false); err == nil {
		t.Error("Set round.support in file mode: no refusal")
	}
	if err := store.Override("round.role", "support"); err == nil {
		t.Error("Override round.role support in file mode: no refusal")
	}
	if got := trackedConfig(t, root); strings.Contains(got, "support") {
		t.Errorf("config.json holds support:\n%s", got)
	}
	local, _ := os.ReadFile(filepath.Join(root, ".rota", "config.local.json"))
	if strings.Contains(string(local), "support") {
		t.Errorf("config.local.json = %s", local)
	}
}
