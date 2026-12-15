package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/gittest"
	"github.com/l4ci/rota/internal/host"
	"github.com/l4ci/rota/internal/pidlive"
	"github.com/l4ci/rota/internal/proc"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/round"
	"github.com/l4ci/rota/internal/roundlease"
	"github.com/l4ci/rota/internal/worker"
)

type doctorSessionSource struct{ pidlive.Source }

func (doctorSessionSource) Cwd(int) string           { return "/p/.worktrees/ben" }
func (doctorSessionSource) State(int) (string, bool) { return "S", true }

func TestDoctorSessionsUsesSharedProcessTable(t *testing.T) {
	root := workerProject(t, `{}`)
	d := doctorDeps(t, nil)
	d.Getwd = func() (string, error) { return root, nil }
	d.Procs = doctorSessionSource{}
	reads, psCalls := 0, 0
	d.ProcessUses = func() ([]pidlive.ProcUse, error) {
		reads++
		return []pidlive.ProcUse{{PID: 42, Start: 1000, Comm: "claude"}}, nil
	}
	d.Proc = func(_ context.Context, cmd proc.Cmd) (proc.Result, error) {
		if cmd.Name == "ps" {
			psCalls++
			return proc.Result{}, errors.New("no separate process table")
		}
		if cmd.Name == "getconf" {
			return proc.Result{Stdout: "100\n"}, nil
		}
		return proc.Result{}, nil
	}
	in := doctorInput(context.Background(), d)
	in.AgentSessions = func(context.Context) (doctor.SessionState, error) {
		return doctor.SessionState{Host: host.Tmux,
			Slots:  []doctor.SessionSlot{{Name: "ben", Worktree: "/p/.worktrees/ben"}},
			Agents: []host.Agent{{Tab: "rota:ben", Cwd: "/p/.worktrees/ben"}}}, nil
	}
	report := doctor.Run(context.Background(), in)
	var session doctor.Check
	for _, c := range report.Checks {
		if c.Name == "agent sessions" {
			session = c
		}
	}
	t.Logf("shared table reads=%d; separate ps reads=%d", reads, psCalls)
	if session.Status != doctor.Warn || !strings.Contains(session.Detail, "age ") || reads != 1 || psCalls != 0 {
		t.Fatalf("session = %+v, table reads=%d, ps calls=%d; want age warning from one shared table and no separate ps", session, reads, psCalls)
	}
	// The low-disk census consumes this same observation, even when it runs
	// after the session check. It must not enumerate the process table again.
	in.ScanLeftovers()
	if reads != 1 {
		t.Fatalf("session plus census read the process table %d times, want 1", reads)
	}
}

func TestDoctorSessionsSharedRegistryAndLease(t *testing.T) {
	root := workerProject(t, `{"round":{"dispatch":"tmux","roster":["ben"]}}`)
	wt := filepath.Join(root, worker.WorktreeRoot, "ben")
	removed := filepath.Join(root, worker.WorktreeRoot, "former")
	gittest.Run(t, root, "worktree", "add", "-b", "park/ben", wt)
	gittest.Run(t, root, "worktree", "add", "-b", "park/former", removed)
	if err := worker.Update(root, func(d *worker.Doc) {
		d.SetRound(88)
		d.AppendSlot(worker.NewSlot("ben", "park/ben", wt, "main", "rota:ben"))
	}); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, nil)
	ctx := context.Background()
	lease := roundlease.Env{Host: "fixture", Alive: func(int) bool { return true }, StartTime: func(int) (uint64, bool) { return 1, true }, Now: func() time.Time { return time.Unix(1, 0) }}
	cd, err := worker.CommonDir(ctx, d.Git, root)
	if err != nil {
		t.Fatal(err)
	}
	holder := roundlease.Holder{PID: 123, Start: 1}
	if _, _, _, err := lease.Acquire(cd, root, holder, 88); err != nil {
		t.Fatal(err)
	}
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		return round.Env{Git: d.Git, HostName: host.Tmux, Lease: lease, Snapshot: func(context.Context) ([]host.Agent, error) {
			return []host.Agent{{Tab: "rota:ben", Cwd: wt}}, nil
		}}, nil
	}
	find := func(st doctor.SessionState, name string) doctor.SessionSlot {
		for _, s := range st.Slots {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("no slot %s: %+v", name, st)
		return doctor.SessionSlot{}
	}
	// The linked checkout has no registry of its own.
	st, err := d.doctorSessions(ctx, wt)
	if err != nil {
		t.Fatal(err)
	}
	ben, former := find(st, "ben"), find(st, "former")
	if !st.Running || !ben.InRound || ben.Handle != "rota:ben" || former.InRound || former.Handle != "" {
		t.Fatalf("shared round state = %+v", st)
	}
	// Another numbered round cannot bless the stale registry's handle.
	if _, err := lease.Release(cd, holder); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lease.Acquire(cd, root, holder, 89); err != nil {
		t.Fatal(err)
	}
	st, err = d.doctorSessions(ctx, wt)
	if err != nil || find(st, "ben").InRound {
		t.Fatalf("stale registry exemption = %+v, %v", st, err)
	}
	if _, err := lease.Release(cd, holder); err != nil {
		t.Fatal(err)
	}
	st, err = d.doctorSessions(ctx, wt)
	if err != nil || st.Running {
		t.Fatalf("released lease = %+v, %v", st, err)
	}
	// Preserve an unreadable registry as uncertainty instead of an empty pool.
	if err := os.WriteFile(worker.RegistryPath(root), []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.doctorSessions(ctx, wt); err == nil {
		t.Fatal("unreadable registry accepted")
	}
}

func TestDoctorSessionsHostUnavailable(t *testing.T) {
	root := workerProject(t, `{}`)
	if err := worker.Update(root, func(d *worker.Doc) {
		d.AppendSlot(worker.NewSlot("ben", "park/ben", "", "main", "rota:ben"))
	}); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, nil)
	for _, snapshot := range []func(context.Context) ([]host.Agent, error){nil, func(context.Context) ([]host.Agent, error) { return nil, errors.New("host down") }} {
		d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
			return round.Env{HostName: host.Tmux, Snapshot: snapshot}, nil
		}
		if _, err := d.doctorSessions(context.Background(), root); err == nil {
			t.Fatal("unavailable host accepted")
		}
	}
}

func TestDoctorSessionsWithoutSlotsDoesNotProbeHost(t *testing.T) {
	root := workerProject(t, `{}`)
	d := doctorDeps(t, nil)
	probes := 0
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		probes++
		return round.Env{}, nil
	}
	st, err := d.doctorSessions(context.Background(), root)
	if err != nil || len(st.Slots) != 0 || probes != 0 {
		t.Fatalf("no-slot check = %+v, %v; host probes %d, want no check and no host probe", st, err, probes)
	}
}

// A roster slot past the round's --slots count and holding no work is outside
// the round: its live session is a leak even though the config roster names it.
func TestDoctorSessionsInRoundUsesRoundMembers(t *testing.T) {
	root := workerProject(t, `{"round":{"dispatch":"tmux","roster":["ben","dana","nia"]}}`)
	ctx := context.Background()
	if err := worker.Update(root, func(d *worker.Doc) {
		d.SetRound(88)
		d.SetSlotCount(1)
		for _, n := range []string{"ben", "dana"} {
			d.AppendSlot(worker.NewSlot(n, "park/"+n, filepath.Join(root, worker.WorktreeRoot, n), "main", "rota:"+n))
		}
		// Past the count but holding an item: draining, still in the round.
		d.AppendSlot(worker.NewSlot("nia", "nia/42-x", filepath.Join(root, worker.WorktreeRoot, "nia"), "main", "rota:nia"))
	}); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, nil)
	lease := roundlease.Env{Host: "fixture", Alive: func(int) bool { return true }, StartTime: func(int) (uint64, bool) { return 1, true }, Now: func() time.Time { return time.Unix(1, 0) }}
	cd, err := worker.CommonDir(ctx, d.Git, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lease.Acquire(cd, root, roundlease.Holder{PID: 123, Start: 1}, 88); err != nil {
		t.Fatal(err)
	}
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		return round.Env{Git: d.Git, HostName: host.Tmux, Lease: lease, Snapshot: func(context.Context) ([]host.Agent, error) { return nil, nil }}, nil
	}
	st, err := d.doctorSessions(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range st.Slots {
		got[s.Name] = s.InRound
	}
	if !got["ben"] || got["dana"] || !got["nia"] {
		t.Fatalf("InRound = %v, want ben+nia only", got)
	}
}

// A bad round.* value only costs the round-membership exemption: the scan
// still runs, and a registered slot whose handle matches stays exempt.
func TestDoctorSessionsBadRoundSettingStillScans(t *testing.T) {
	root := workerProject(t, `{"round":{"dispatch":"tmux","roster":42}}`)
	ctx := context.Background()
	if err := worker.Update(root, func(d *worker.Doc) {
		d.SetRound(88)
		d.AppendSlot(worker.NewSlot("ben", "park/ben", filepath.Join(root, worker.WorktreeRoot, "ben"), "main", "rota:ben"))
	}); err != nil {
		t.Fatal(err)
	}
	d := doctorDeps(t, nil)
	lease := roundlease.Env{Host: "fixture", Alive: func(int) bool { return true }, StartTime: func(int) (uint64, bool) { return 1, true }, Now: func() time.Time { return time.Unix(1, 0) }}
	cd, err := worker.CommonDir(ctx, d.Git, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lease.Acquire(cd, root, roundlease.Holder{PID: 123, Start: 1}, 88); err != nil {
		t.Fatal(err)
	}
	d.ReapEnv = func(context.Context, string) (round.Env, reap.HostOps) {
		return round.Env{Git: d.Git, HostName: host.Tmux, Lease: lease, Snapshot: func(context.Context) ([]host.Agent, error) { return nil, nil }}, nil
	}
	st, err := d.doctorSessions(ctx, root)
	if err != nil {
		t.Fatalf("bad round setting must not skip the scan: %v", err)
	}
	if len(st.Slots) != 1 || !st.Slots[0].InRound || !st.Running {
		t.Fatalf("state = %+v, want ben kept in the round while settings are unreadable", st)
	}
}
