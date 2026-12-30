package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/exitcode"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/tracker"
)

// fakeGit answers git by its first argument; an unlisted verb exits non-zero.
type fakeGit map[string]string

func (g fakeGit) Query(args ...string) (string, bool, error) {
	out, ok := g[args[0]]
	return out, ok, nil
}

type fakeForge struct {
	rel     tracker.Release
	checked bool
	drafts  bool
}

func (f fakeForge) ReleaseDrafts() bool { return f.drafts }
func (f fakeForge) ReleaseView(context.Context, string) (tracker.Release, bool, error) {
	return f.rel, f.checked, nil
}

func exitOf(t *testing.T, err error) int {
	t.Helper()
	var e *exitcode.Error
	if !errors.As(err, &e) {
		t.Fatalf("want an exit-coded error, got %v", err)
	}
	return e.Exit
}

func goreleaserDir(t *testing.T) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".goreleaser.yaml"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// noIO fails the test on any call out to the repository.
type noIO struct{ t *testing.T }

func (g noIO) Query(args ...string) (string, bool, error) {
	g.t.Helper()
	g.t.Errorf("repository called before the mode guard: %v", args)
	return "", false, nil
}

func TestPlanPushGoreleaserTagFirst(t *testing.T) {
	forge := func() (Forge, error) {
		t.Error("forge called before the mode guard")
		return nil, nil
	}
	ok := fakeGit{"rev-parse": "abc", "symbolic-ref": "main", "remote": "https://example.com/o/r.git", "ls-remote": "abc\trefs/tags/v1.2.3"}
	for _, cfg := range []string{".goreleaser.yaml", ".goreleaser.yml"} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, cfg), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := PlanPush(context.Background(), PushPorts{Git: noIO{t}, Forge: forge}, PushRequest{Dir: dir, Tag: "v1.2.3", Mode: PushBoth})
		if exitOf(t, err) != exitcode.ExitRefused || !strings.Contains(err.Error(), cfg) {
			t.Errorf("%s, both refs: %v", cfg, err)
		}
		if e := err.(*exitcode.Error); e.Data == nil || !strings.Contains(e.Hint, "--tag-only") {
			t.Errorf("%s refusal data and hint: %+v", cfg, e)
		}
		for _, m := range []PushMode{PushTagOnly, PushBranchOnly} {
			if _, err := PlanPush(context.Background(), pushPorts(ok, fakeForge{}), PushRequest{Dir: dir, Tag: "v1.2.3", Mode: m}); err != nil {
				t.Errorf("%s, mode %d: %v", cfg, m, err)
			}
		}
	}
	for _, m := range []PushMode{PushBoth, PushTagOnly, PushBranchOnly} {
		if _, err := PlanPush(context.Background(), pushPorts(ok, fakeForge{}), PushRequest{Dir: t.TempDir(), Tag: "v1.2.3", Mode: m}); err != nil {
			t.Errorf("no goreleaser, mode %d: %v", m, err)
		}
	}
}

func pushPorts(g fakeGit, f fakeForge) PushPorts {
	return PushPorts{Git: g, Forge: func() (Forge, error) { return f, nil }}
}

func TestPlanPushBranchFollowsTag(t *testing.T) {
	const gh = "https://github.com/o/r.git"
	base := func() fakeGit {
		return fakeGit{"rev-parse": "abc", "symbolic-ref": "main", "remote": gh, "ls-remote": "abc\trefs/tags/v1.2.3"}
	}
	req := PushRequest{Dir: t.TempDir(), Tag: "v1.2.3", Mode: PushBranchOnly}
	published := fakeForge{rel: tracker.Release{Found: true}, checked: true}

	plan, err := PlanPush(context.Background(), pushPorts(base(), published), req)
	if err != nil || plan.Scope != "branch" || strings.Join(plan.Refs, " ") != "main" {
		t.Fatalf("published release: %+v %v", plan, err)
	}

	noTag := base()
	noTag["ls-remote"] = ""
	_, err = PlanPush(context.Background(), pushPorts(noTag, published), req)
	if exitOf(t, err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "not on origin") {
		t.Errorf("tag missing on origin: %v", err)
	}

	for name, f := range map[string]fakeForge{
		"draft":   {rel: tracker.Release{Found: true, IsDraft: true}, checked: true},
		"absent":  {checked: true},
		"checked": {checked: false},
	} {
		_, err := PlanPush(context.Background(), pushPorts(base(), f), req)
		if name == "checked" {
			if err != nil {
				t.Errorf("forge that is not asked must not block: %v", err)
			}
			continue
		}
		if exitOf(t, err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "not published") {
			t.Errorf("%s release: %v", name, err)
		}
	}

	local := PushPorts{Git: base(), Forge: func() (Forge, error) { return nil, nil }}
	if _, err := PlanPush(context.Background(), local, req); err != nil {
		t.Errorf("a local forge has no release to wait for: %v", err)
	}
}

func TestPlanPushScopes(t *testing.T) {
	g := fakeGit{"rev-parse": "abc", "symbolic-ref": "main", "remote": "https://example.com/o/r.git"}
	for _, c := range []struct {
		mode  PushMode
		scope string
		refs  string
	}{{PushBoth, "both", "main v1.2.3"}, {PushTagOnly, "tag", "v1.2.3"}} {
		plan, err := PlanPush(context.Background(), pushPorts(g, fakeForge{}), PushRequest{Tag: "v1.2.3", Mode: c.mode})
		if err != nil || plan.Scope != c.scope || strings.Join(plan.Refs, " ") != c.refs || plan.SHA != "abc" {
			t.Errorf("mode %d: %+v %v", c.mode, plan, err)
		}
	}
	// Tag-only never reads the origin tag list or the forge.
	_, err := PlanPush(context.Background(), PushPorts{Git: g}, PushRequest{Tag: "v1.2.3", Mode: PushTagOnly})
	if err != nil {
		t.Errorf("tag-only needs no forge: %v", err)
	}
}

func TestPlanPushResolution(t *testing.T) {
	ctx := context.Background()
	if _, err := PlanPush(ctx, pushPorts(fakeGit{}, fakeForge{}), PushRequest{Tag: "v1.2.3"}); exitOf(t, err) != exitcode.ExitResolution {
		t.Errorf("missing tag: %v", err)
	}
	if _, err := PlanPush(ctx, pushPorts(fakeGit{"rev-parse": "abc"}, fakeForge{}), PushRequest{Tag: "v1.2.3"}); exitOf(t, err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "detached") {
		t.Errorf("detached HEAD: %v", err)
	}
	if _, err := PlanPush(ctx, pushPorts(fakeGit{"rev-parse": "abc", "symbolic-ref": "main"}, fakeForge{}), PushRequest{Tag: "v1.2.3"}); exitOf(t, err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "origin") {
		t.Errorf("no origin: %v", err)
	}
}

func TestPlanPublish(t *testing.T) {
	ctx := context.Background()
	onOrigin := fakeGit{"ls-remote": "abc\trefs/tags/v1.2.3"}
	all := []string{"app_linux", "checksums.txt", "app_linux.sig"}
	req := PublishRequest{Dir: t.TempDir(), Tag: "v1.2.3", Assets: all}

	if _, err := PlanPublish(ctx, fakeGit{"ls-remote": ""}, fakeForge{}, req); exitOf(t, err) != exitcode.ExitResolution {
		t.Errorf("tag not on origin: %v", err)
	}
	if _, err := PlanPublish(ctx, fakeGit{}, fakeForge{}, req); exitOf(t, err) != exitcode.ExitUnavailable {
		t.Errorf("ls-remote failure: %v", err)
	}
	if _, err := PlanPublish(ctx, onOrigin, fakeForge{drafts: false}, PublishRequest{Dir: req.Dir, Tag: req.Tag, Draft: true}); exitOf(t, err) != exitcode.ExitUsage {
		t.Errorf("draft on a forge without drafts: %v", err)
	}
	if ex, err := PlanPublish(ctx, onOrigin, fakeForge{}, req); err != nil || ex {
		t.Errorf("unchecked forge creates: %v %v", ex, err)
	}
	if ex, err := PlanPublish(ctx, onOrigin, fakeForge{checked: true}, req); err != nil || ex {
		t.Errorf("no release, no goreleaser creates: %v %v", ex, err)
	}
	complete := fakeForge{checked: true, rel: tracker.Release{Found: true, IsDraft: true, Assets: all}}
	if ex, err := PlanPublish(ctx, onOrigin, complete, req); err != nil || !ex {
		t.Errorf("complete draft is finished, not recreated: %v %v", ex, err)
	}
	foreign := fakeForge{checked: true, rel: tracker.Release{Found: true, IsDraft: true, Assets: []string{"myapp_linux_amd64.tar.gz", "checksums.txt"}}}
	if ex, err := PlanPublish(ctx, onOrigin, foreign, PublishRequest{Dir: goreleaserDir(t), Tag: req.Tag}); err != nil || !ex {
		t.Errorf("a project that declares no assets finishes its draft: %v %v", ex, err)
	}
	partial := fakeForge{checked: true, rel: tracker.Release{Found: true, IsDraft: true, Assets: all[:2]}}
	if _, err := PlanPublish(ctx, onOrigin, partial, req); exitOf(t, err) != exitcode.ExitResolution || !strings.HasSuffix(err.Error(), " lacks app_linux.sig") {
		t.Errorf("draft without a listed asset: %v", err)
	}
	signs := PublishRequest{Dir: req.Dir, Tag: req.Tag, Assets: []string{"app", "app.minisig"}}
	tarball := func(more ...string) fakeForge {
		return fakeForge{checked: true, rel: tracker.Release{Found: true, IsDraft: true, Assets: append([]string{"app", "app.minisig", "app_1.2.3.tar.gz"}, more...)}}
	}
	if _, err := PlanPublish(ctx, onOrigin, tarball(), signs); exitOf(t, err) != exitcode.ExitResolution || !strings.HasSuffix(err.Error(), " lacks app_1.2.3.tar.gz.minisig") {
		t.Errorf("unsigned unlisted asset of a project that signs: %v", err)
	}
	if ex, err := PlanPublish(ctx, onOrigin, tarball("app_1.2.3.tar.gz.minisig"), signs); err != nil || !ex {
		t.Errorf("signed unlisted asset: %v %v", ex, err)
	}
	unsigned := PublishRequest{Dir: req.Dir, Tag: req.Tag, Assets: []string{"app"}}
	if ex, err := PlanPublish(ctx, onOrigin, tarball(), unsigned); err != nil || !ex {
		t.Errorf("a list without .minisig asks for no signature: %v %v", ex, err)
	}
	live := fakeForge{checked: true, drafts: true, rel: tracker.Release{Found: true, Assets: all}}
	draft := PublishRequest{Dir: req.Dir, Tag: req.Tag, Draft: true}
	if _, err := PlanPublish(ctx, onOrigin, live, draft); exitOf(t, err) != exitcode.ExitRefused || !strings.Contains(err.Error(), "already published") {
		t.Errorf("--draft over a published release: %v", err)
	}
	if ex, err := PlanPublish(ctx, onOrigin, live, req); err != nil || !ex {
		t.Errorf("a published release is still editable without --draft: %v %v", ex, err)
	}
	unfinished := fakeForge{checked: true, drafts: true, rel: complete.rel}
	if ex, err := PlanPublish(ctx, onOrigin, unfinished, draft); err != nil || !ex {
		t.Errorf("--draft over a draft is still an edit: %v %v", ex, err)
	}
	gr := PublishRequest{Dir: goreleaserDir(t), Tag: "v1.2.3"}
	if _, err := PlanPublish(ctx, onOrigin, fakeForge{checked: true}, gr); exitOf(t, err) != exitcode.ExitResolution || !strings.Contains(err.Error(), "builds releases") {
		t.Errorf("goreleaser without a workflow draft: %v", err)
	}
}

// TestRotaReleaseAssets pins this repo's release.assets: install.sh downloads
// these binaries and checksums.txt and refuses an unsigned one, so a draft
// finished without any of them breaks every install.
func TestRotaReleaseAssets(t *testing.T) {
	b, err := os.ReadFile(rotatree.Config(filepath.Join("..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := jsonx.Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	v, err := config.Value(cfg, config.ReleaseAssetsKey)
	if err != nil {
		t.Fatal(err)
	}
	got, err := config.StringList(config.ReleaseAssetsKey, v)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"rota_linux_amd64", "rota_linux_arm64", "rota_darwin_amd64", "rota_darwin_arm64", "checksums.txt",
		"rota_linux_amd64.minisig", "rota_linux_arm64.minisig", "rota_darwin_amd64.minisig", "rota_darwin_arm64.minisig", "checksums.txt.minisig",
	}
	if !slices.Equal(got, want) {
		t.Errorf("release.assets = %q, want %q", got, want)
	}
}
