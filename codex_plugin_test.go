package rota

import (
	"os"
	"strings"
	"testing"
)

// The Codex manifest matches VERSION, and the marketplace installs it from the
// branch release.yml publishes.
// rota:tree-scan
func TestCodexPluginManifest(t *testing.T) {
	var plugin struct {
		Name, Version, Skills string
	}
	readJSON(t, "plugins/rota/.codex-plugin/plugin.json", &plugin)
	ver, err := os.ReadFile("VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.TrimSpace(string(ver)); plugin.Version != want {
		t.Errorf("Codex plugin.json version %q, VERSION %q: run rota release bump --file plugins/rota/.codex-plugin/plugin.json --to %s", plugin.Version, want, want)
	}
	if plugin.Skills != "./skills/" {
		t.Errorf("Codex plugin.json skills %q, want ./skills/", plugin.Skills)
	}
	var market struct {
		Plugins []struct {
			Name   string
			Source struct{ Source, URL, Ref, Path string }
		}
	}
	readJSON(t, ".agents/plugins/marketplace.json", &market)
	if len(market.Plugins) != 1 {
		t.Fatalf("marketplace plugins %+v", market.Plugins)
	}
	p := market.Plugins[0]
	if p.Name != plugin.Name || p.Source.Source != "git-subdir" || p.Source.URL != "https://github.com/l4ci/rota.git" ||
		p.Source.Ref != "codex" || p.Source.Path != "plugins/rota" {
		t.Errorf("marketplace entry %+v", p)
	}
	wf, err := os.ReadFile(".github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wf), "scripts/codex-plugin.sh") || !strings.Contains(string(wf), "codex") {
		t.Error("release.yml does not build and publish the codex branch")
	}
}
