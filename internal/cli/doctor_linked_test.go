package cli

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/worker"
)

type doctorLinkedProcs struct{ pidlive.Source }

func (doctorLinkedProcs) Listeners(context.Context) ([]pidlive.Listener, bool) {
	return []pidlive.Listener{{PID: 77, Port: 20009}}, true
}
func (doctorLinkedProcs) Cwd(int) string { return "/foreign" }

func TestDoctorSharedRegistryFromLinkedCheckout(t *testing.T) {
	main := workerProject(t, `{"round":{"dispatch":"subagent","portBlock":100}}`)
	linked := filepath.Join(main, worker.WorktreeRoot, "ben")
	gittest.Run(t, main, "worktree", "add", "-b", "park/ben", linked)
	// A child with no .rota/ would find the main root and mask the bug.
	if err := os.MkdirAll(filepath.Join(linked, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linked, ".rota", "config.json"), []byte(`{"round":{"dispatch":"tmux","portBlock":100}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, map[string]string{"git": "exit 0", "tmux": "exit 0"})
	d.Getenv = func(string) string { return "" }
	d.Procs = doctorLinkedProcs{}
	d.ProcessUses = func() ([]pidlive.ProcUse, error) { return nil, nil }
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		return round.Env{Git: d.Git, HostName: host.Tmux, Snapshot: func(context.Context) ([]host.Agent, error) { return nil, nil }}, nil
	}
	for _, tc := range []struct {
		name, registry string
		host           host.Kind
		solo, corrupt  bool
		blocks         []doctor.SlotBlock
	}{
		{name: "missing"},
		{name: "valid", host: host.Tmux, registry: `{"host":"tmux","slots":[
			{"name":"ben","worktree":"/slot/ben","handle":"h1","portBase":20000,"portBlock":10},
			{"name":"task","worktree":"/slot/task","task":"42","portBase":21000,"portBlock":3},
			{"name":"parked","portBase":22000,"portBlock":10},
			{"name":"unallocated","handle":"h2"}]}`,
			blocks: []doctor.SlotBlock{{Name: "ben", Worktree: "/slot/ben", Base: 20000, Size: 10}, {Name: "task", Worktree: "/slot/task", Base: 21000, Size: 3}}},
		{name: "corrupt", registry: "broken", corrupt: true},
		{name: "solo", registry: `{"host":"solo","slots":[]}`, host: host.Solo, solo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.registry != "" {
				if err := os.WriteFile(worker.RegistryPath(main), []byte(tc.registry), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, dir := range []string{main, linked} {
				d.Getwd = func() (string, error) { return dir, nil }
				in := doctorInput(context.Background(), d)
				if !reflect.DeepEqual(in.Slots, tc.blocks) {
					t.Errorf("%s: blocks = %+v, want %+v", dir, in.Slots, tc.blocks)
				}
				wantHost := tc.host
				if wantHost == "" {
					wantHost = host.Solo
				}
				wantDispatch := "subagent"
				if dir == linked {
					wantDispatch = "tmux"
					if tc.host == "" {
						wantHost = host.Tmux // caller config remains the fallback
					}
				}
				if in.RoundHost != wantHost || in.RegistrySolo != tc.solo || in.Dispatch != wantDispatch || in.ProjectRoot != dir {
					t.Errorf("%s: host=%q solo=%v dispatch=%q project=%q", dir, in.RoundHost, in.RegistrySolo, in.Dispatch, in.ProjectRoot)
				}
				skillRoot := filepath.Join(dir, ".agents", "skills")
				found := false
				for _, root := range in.Skills.Roots {
					found = found || root.Path == skillRoot
				}
				if !found {
					t.Errorf("%s: caller skill scope missing: %+v", dir, in.Skills.Roots)
				}
				checks := map[string]doctor.Check{}
				for _, c := range doctor.Run(context.Background(), in).Checks {
					checks[c.Name] = c
				}
				if c := checks["host"]; wantHost == host.Tmux && (c.Status != doctor.Pass || c.Detail != "tmux on PATH") {
					t.Errorf("%s: host check = %+v", dir, c)
				} else if wantHost == host.Solo && (c.Status != doctor.Skip || strings.Contains(c.Detail, "recorded round is solo") != tc.solo) {
					t.Errorf("%s: solo host check = %+v, recorded=%v", dir, c, tc.solo)
				}
				if c := checks["registry"]; (c.Status == doctor.Fail) != tc.corrupt || (tc.corrupt && c.Hint == "") {
					t.Errorf("%s: registry check = %+v, corrupt=%v", dir, c, tc.corrupt)
				}
				c := checks["ports"]
				if tc.blocks != nil {
					if c.Status != doctor.Warn || !strings.Contains(c.Detail, "port 20009 in slot ben's block 20000-20009 is held by pid 77 in /foreign") {
						t.Errorf("%s: foreign listener check = %+v", dir, c)
					}
				} else if c.Name != "" {
					t.Errorf("%s: unexpected ports check = %+v", dir, c)
				}
			}
		})
	}
}
