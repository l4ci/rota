package knowledge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScopePaths(t *testing.T) {
	s := Store{Root: "/p", Repos: map[string]string{"web": "/p/web"}}
	got, err := s.KnowledgePath(Umbrella)
	if err != nil || got != "/p/.rota/KNOWLEDGE.md" {
		t.Errorf("umbrella: %q %v", got, err)
	}
	got, err = s.TierPath("web")
	if err != nil || got != "/p/.rota/knowledge/web/knowledge-tier.json" {
		t.Errorf("web tier: %q %v", got, err)
	}
	if _, err = s.KnowledgePath("ghost"); !errors.Is(err, ErrScope) {
		t.Errorf("unregistered: %v", err)
	}
	if _, err = (Store{Root: "/p"}).KnowledgePath("web"); !errors.Is(err, ErrScope) || !strings.Contains(err.Error(), "umbrella mode is off") {
		t.Errorf("outside umbrella mode: %v", err)
	}
}

func TestSidecarVersionMismatch(t *testing.T) {
	p := filepath.Join(t.TempDir(), "knowledge-tier.json")
	os.WriteFile(p, []byte(`{"version": 3, "entries": {}}`), 0o666)
	if _, err := LoadSidecar(p); err == nil || !strings.Contains(err.Error(), "schema version mismatch — expected 1 or 2, got 3") {
		t.Errorf("err = %v", err)
	}
	// No version field: legacy data is treated as version 1.
	os.WriteFile(p, []byte(`{"entries": {}}`), 0o666)
	if _, err := LoadSidecar(p); err != nil {
		t.Errorf("legacy: %v", err)
	}
	os.WriteFile(p, []byte(`{not json`), 0o666)
	if _, err := LoadSidecar(p); err == nil {
		t.Error("corrupt sidecar loaded")
	}
}

func TestAmendAmbiguousAcrossFiles(t *testing.T) {
	root := t.TempDir()
	umb := "## T\n\n- **a** — shared text <!-- 2026-01-01 -->\n"
	os.MkdirAll(filepath.Join(root, ".rota", "knowledge", "web"), 0o777)
	os.WriteFile(filepath.Join(root, ".rota", "KNOWLEDGE.md"), []byte(umb), 0o666)
	os.WriteFile(filepath.Join(root, ".rota", "knowledge", "web", "KNOWLEDGE.md"), []byte(umb), 0o666)
	s := Store{Root: root, Repos: map[string]string{"web": filepath.Join(root, "web")}}
	if _, _, err := s.Amend("web", false, "T", "shared", "x"); !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := s.Amend("web", true, "T", "shared", "x"); err != nil {
		t.Fatalf("explicit scope: %v", err)
	}
}

// A legacy bullet (no sidecar entry) reads as provisional through every tier
// reader, and no reader writes the sidecar.
// rota:tree-scan
func TestLegacyBulletHasOneTierAcrossReaders(t *testing.T) {
	root := t.TempDir()
	rota := filepath.Join(root, ".rota")
	os.MkdirAll(rota, 0o777)
	os.WriteFile(filepath.Join(rota, "KNOWLEDGE.md"), []byte("# K\n\n## Arch\n\n- **Old** — legacy <!-- 2026-01-01 -->\n- **Kept** — tracked <!-- 2026-01-02 -->\n\n## Glossary\n\n- **Term** — never tiered\n"), 0o666)
	s := Store{Root: root}
	if _, err := s.TierSet(Umbrella, "Arch", "Kept", Confirmed); err != nil {
		t.Fatal(err)
	}
	sidecar := filepath.Join(rota, "knowledge-tier.json")
	before, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatal(err)
	}

	e, ok, err := s.TierGet(Umbrella, "Arch", "Old")
	if err != nil || !ok || e.Tier != Provisional || e.Hits != 0 {
		t.Fatalf("tier get legacy = %+v ok=%v err=%v", e, ok, err)
	}
	if e, _, _ := s.TierGet(Umbrella, "Arch", "Kept"); e.Tier != Confirmed {
		t.Errorf("tracked entry overwritten: %+v", e)
	}
	list, err := s.TierList(Umbrella, Provisional)
	if err != nil || len(list) != 1 || list[0].Title != "Old" {
		t.Errorf("tier list provisional = %+v err=%v, want only Old", list, err)
	}
	all, _ := s.TierList(Umbrella, "")
	if len(all) != 2 {
		t.Errorf("list = %+v, want Old and Kept (no Glossary)", all)
	}
	out, _, err := s.Query(Umbrella, []string{"Arch"}, QueryOpts{Tier: Provisional})
	if err != nil || !strings.Contains(out, "Old") || strings.Contains(out, "Kept") || !strings.Contains(out, "(provisional)") {
		t.Errorf("query --tier provisional = %q err=%v, want Old only", out, err)
	}
	after, _ := os.ReadFile(sidecar)
	if string(before) != string(after) {
		t.Errorf("a read wrote the sidecar:\n%s\n->\n%s", before, after)
	}
}

func TestTierReadWithoutKnowledgeFileCreatesNothing(t *testing.T) {
	root := t.TempDir()
	s := Store{Root: root}
	if list, err := s.TierList(Umbrella, ""); err != nil || len(list) != 0 {
		t.Fatalf("list = %v err=%v", list, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".rota", "knowledge-tier.json")); !os.IsNotExist(err) {
		t.Errorf("sidecar created: %v", err)
	}
}

// A block written before the rename (#231) has the `## hv-skills` heading
// under the same markers; regenerating it replaces the heading and the body.
func TestWriteCustomBlockRewritesPreRenameSkillsBlock(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "AGENTS.md")
	old := "# Agents\n\n<!-- rota-skills-start -->\n## hv-skills\n\nThis project uses hv-skills for backlog tracking.\n<!-- rota-skills-end -->\n\ntail\n"
	if err := os.WriteFile(p, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	status, err := Store{Root: dir}.WriteCustomBlock("skills", SkillsBlockBody())
	if err != nil || status != "updated" {
		t.Fatalf("status %q, err %v", status, err)
	}
	b, _ := os.ReadFile(p)
	got := string(b)
	if strings.Contains(got, "hv-skills for") || strings.Contains(got, "## hv-skills\n") ||
		!strings.Contains(got, "<!-- rota-skills-start -->\n## rota\n") ||
		strings.Count(got, "<!-- rota-skills-start -->") != 1 || !strings.HasSuffix(got, "\n\ntail\n") {
		t.Errorf("block not rewritten:\n%s", got)
	}
}

// rota:tree-scan
func TestWriteSkillsBlockUsesInstalledBinaryGuidance(t *testing.T) {
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, name)
			manual := "# Project instructions\n\nEdit canonical sources (`skills/`, `cmd/`, `internal/`, `docs/`, `test/`) for skill changes.\n\n"
			old := manual + "<!-- rota-skills-start -->\n## rota\n\nEdit canonical sources (`skills/`, `cmd/`, `internal/`, `docs/`, `test/`) for skill changes.\n<!-- rota-skills-end -->\n"
			if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
				t.Fatal(err)
			}
			status, err := (Store{Root: dir}).WriteCustomBlock("skills", SkillsBlockBody())
			if err != nil || status != "updated" {
				t.Fatalf("status %q, err %v", status, err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got := string(raw)
			if !strings.HasPrefix(got, manual) {
				t.Fatal("refresh changed handwritten canonical-source instructions")
			}
			block := strings.TrimPrefix(got, manual)
			want := "Skill text comes from the installed `rota` binary. Report problems with a skill upstream through `/rota-bugreport`."
			if !strings.Contains(block, want) {
				t.Errorf("managed block missing installed-binary guidance %q", want)
			}
			for _, forbidden := range []string{"Edit canonical sources", "`skills/`", "`cmd/`", "`internal/`", "`docs/`", "`test/`"} {
				if strings.Contains(block, forbidden) {
					t.Errorf("managed block still contains %q", forbidden)
				}
			}
		})
	}
}

// An amendment must land inside the bullet body, before the final stamp, so
// tier-aware Query still recognizes the line.
func TestAmendKeepsStampFinalForQuery(t *testing.T) {
	root := t.TempDir()
	body := "## T\n\n" +
		"- **Old** — Body. <!-- 2026-01-01 -->\n" +
		"- **Pinned** — Body. <!-- paths: [\"a/**\"] --> <!-- 2026-01-02 sha:abc1234 -->\n" +
		"- **Fresh** — Body. <!-- 2026-01-03 -->\n"
	os.MkdirAll(filepath.Join(root, ".rota"), 0o777)
	file := filepath.Join(root, ".rota", "KNOWLEDGE.md")
	os.WriteFile(file, []byte(body), 0o666)
	s := Store{Root: root}
	for _, title := range []string{"Old", "Pinned", "Fresh"} {
		if err := s.initTier(Umbrella, "T", title); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.TierSet(Umbrella, "T", "Old", Deprecated); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TierSet(Umbrella, "T", "Pinned", Confirmed); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"Old", "Pinned", "Fresh"} {
		if _, changed, err := s.Amend(Umbrella, false, "T", "**"+f+"**", "Added detail."); err != nil || !changed {
			t.Fatalf("amend %s: changed=%v err=%v", f, changed, err)
		}
	}
	got, _ := os.ReadFile(file)
	for _, want := range []string{
		"- **Old** — Body. Added detail. <!-- 2026-01-01 -->\n",
		"- **Pinned** — Body. <!-- paths: [\"a/**\"] --> Added detail. <!-- 2026-01-02 sha:abc1234 -->\n",
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("file missing %q:\n%s", want, got)
		}
	}
	q := func(o QueryOpts) string {
		out, _, err := s.Query(Umbrella, []string{"T"}, o)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if out := q(QueryOpts{}); strings.Contains(out, "Old") || !strings.Contains(out, "Pinned") {
		t.Errorf("default query:\n%s", out)
	}
	if out := q(QueryOpts{IncludeDeprecated: true}); !strings.Contains(out, "Old") {
		t.Errorf("include-deprecated query:\n%s", out)
	}
	if out := q(QueryOpts{Tier: Confirmed}); strings.Contains(out, "Old") || strings.Contains(out, "Fresh") || !strings.Contains(out, "Pinned") {
		t.Errorf("tier=confirmed query:\n%s", out)
	}
	if out := q(QueryOpts{Tier: Provisional}); !strings.Contains(out, "- **Fresh** — Body. Added detail. (provisional) <!-- 2026-01-03 -->") || strings.Contains(out, "Pinned") {
		t.Errorf("tier=provisional query:\n%s", out)
	}
}
