package host

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A pane moved to another tab keeps its agent name, which still carries the
// tab it was started in; `agent get` is the one place the live tab shows. A
// tab shared with other panes is not the slot's to close, so the pane is its
// handle there.
func TestHerdrCurrentHandleNamesThePaneInASharedTabAndTheTabAlone(t *testing.T) {
	for name, tc := range map[string]struct{ panes, want string }{"shared": {"6", "w2:p4"}, "alone": {"1", "w2:t79"}} {
		t.Run(name, func(t *testing.T) {
			f := &fake{handler: func(_ string, a []string) Result {
				switch {
				case a[0] == "agent" && a[1] == "get" && a[2] == "rota-ben-w1-t2":
					return Result{Stdout: `{"id":"cli","result":{"agent":{"tab_id":"w2:t79","pane_id":"w2:p4"}}}`}
				case a[0] == "tab" && a[1] == "get":
					return Result{Stdout: `{"id":"cli","result":{"tab":{"tab_id":"w2:t79","pane_count":` + tc.panes + `}}}`}
				}
				return Result{ExitCode: 1, Stderr: `{"error":{"code":"agent_not_found"}}`}
			}}
			tf := New("herdr", deps(f, nil, &clock{})).(TabFollower)
			if got := tf.CurrentHandle(context.Background(), "ben", "w1:t2"); got != tc.want {
				t.Errorf("CurrentHandle = %q, want %s", got, tc.want)
			}
			if got := tf.CurrentHandle(context.Background(), "gone", "w1:t9"); got != "" {
				t.Errorf("CurrentHandle of a missing agent = %q, want empty", got)
			}
		})
	}
}

// Every lookup derives the agent name from the recorded handle, so moving the
// handle to the new tab renames the agent with it.
func TestHerdrFollowTabRenamesTheAgentToTheNewTab(t *testing.T) {
	f := &fake{handler: func(string, []string) Result { return Result{Stdout: `{"id":"cli","result":{"type":"ok"}}`} }}
	tf := New("herdr", deps(f, nil, &clock{})).(TabFollower)
	if err := tf.FollowTab(context.Background(), "ben", "w1:t2", "w2:t79"); err != nil {
		t.Fatal(err)
	}
	if want := "herdr agent rename rota-ben-w1-t2 rota-ben-w2-t79"; !strings.Contains(f.log(), want) {
		t.Errorf("log = %s\nwant %s", f.log(), want)
	}
}

func TestHerdrFollowTabReportsAFailedRename(t *testing.T) {
	f := &fake{handler: func(string, []string) Result {
		return Result{ExitCode: 1, Stderr: `{"error":{"code":"agent_not_found"}}`}
	}}
	tf := New("herdr", deps(f, nil, &clock{})).(TabFollower)
	if err := tf.FollowTab(context.Background(), "ben", "w1:t2", "w2:t79"); err == nil {
		t.Error("a rename herdr refused must fail, or the registry would point at a name nothing answers to")
	}
}

// A slot moved into the orchestrator's tab records its pane. Ending it must
// close that pane and leave the tab, and the panes in it, alone.
func TestHerdrKillOfAMovedSlotLeavesTheSharedTabAlone(t *testing.T) {
	gone := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch {
		case a[0] == "agent" && a[1] == "get":
			return Result{Stdout: `{"id":"cli","result":{"agent":{"tab_id":"w2:t79","pane_id":"w2:p57"}}}`}
		case a[0] == "pane" && a[1] == "close":
			gone = true
		case a[0] == "pane" && a[1] == "get" && gone:
			return Result{ExitCode: 1, Stderr: `{"error":{"code":"pane_not_found"}}`}
		case a[0] == "pane" && a[1] == "process-info":
			return Result{Stdout: `{"result":{"processes":[]}}`}
		}
		return Result{Stdout: `{"id":"cli","result":{"type":"ok"}}`}
	}}
	if err := New("herdr", deps(f, nil, &clock{})).Kill(context.Background(), "ben", "w2:p57"); err != nil {
		t.Fatal(err)
	}
	if f.count("herdr tab close") != 0 || f.count("herdr tab get") != 0 {
		t.Errorf("the shared tab was touched:\n%s", f.log())
	}
	if want := "herdr pane close w2:p57"; !strings.Contains(f.log(), want) {
		t.Errorf("log = %s\nwant %s", f.log(), want)
	}
}

// A tab handle recorded while the pane was alone goes stale once other panes
// join that tab: Kill asks at kill time and closes the pane only.
func TestHerdrKillOfATabHandleThatNowHoldsOtherPanesClosesOnlyThePane(t *testing.T) {
	for name, tabGet := range map[string]Result{
		"shared":     {Stdout: `{"result":{"tab":{"pane_count":3}}}`},
		"unreadable": {Stdout: `{"result":{"tab":{}}}`},
	} {
		t.Run(name, func(t *testing.T) {
			gone := false
			f := &fake{handler: func(_ string, a []string) Result {
				switch {
				case a[0] == "agent" && a[1] == "get":
					return Result{Stdout: `{"id":"cli","result":{"agent":{"tab_id":"w2:t79","pane_id":"w2:p57"}}}`}
				case a[0] == "tab" && a[1] == "get":
					return tabGet
				case a[0] == "pane" && a[1] == "close":
					gone = true
				case a[0] == "pane" && a[1] == "get" && gone:
					return Result{ExitCode: 1, Stderr: `{"error":{"code":"pane_not_found"}}`}
				case a[0] == "pane" && a[1] == "process-info":
					return Result{Stdout: `{"result":{"processes":[]}}`}
				}
				return Result{Stdout: `{"id":"cli","result":{"type":"ok"}}`}
			}}
			if err := New("herdr", deps(f, nil, &clock{})).Kill(context.Background(), "ben", "w2:t79"); err != nil {
				t.Fatal(err)
			}
			if f.count("herdr tab close") != 0 {
				t.Errorf("the shared tab was closed:\n%s", f.log())
			}
			if want := "herdr pane close w2:p57"; !strings.Contains(f.log(), want) {
				t.Errorf("log = %s\nwant %s", f.log(), want)
			}
		})
	}
}

// A `layout split` moves the agent out of its recorded tab before a reconcile
// records the new one. The one pane left there is not the slot's.
func TestHerdrKillOfAnAgentThatLeftItsRecordedTabClosesOnlyThePane(t *testing.T) {
	gone := false
	f := &fake{handler: func(_ string, a []string) Result {
		switch {
		case a[0] == "agent" && a[1] == "get":
			return Result{Stdout: `{"id":"cli","result":{"agent":{"tab_id":"w1:t1","pane_id":"w1:p57"}}}`}
		case a[0] == "tab" && a[1] == "get":
			return Result{Stdout: `{"result":{"tab":{"pane_count":1}}}`}
		case a[0] == "pane" && a[1] == "close":
			gone = true
		case a[0] == "pane" && a[1] == "get" && gone:
			return Result{ExitCode: 1, Stderr: `{"error":{"code":"pane_not_found"}}`}
		}
		return Result{Stdout: `{"id":"cli","result":{"type":"ok"}}`}
	}}
	err := New("herdr", deps(f, nil, &clock{})).Kill(context.Background(), "ben", "w1:t7")
	if f.count("herdr tab close") != 0 {
		t.Errorf("the tab the agent left was closed:\n%s", f.log())
	}
	if err != nil {
		t.Errorf("Kill = %v", err)
	}
	if want := "herdr pane close w1:p57"; !strings.Contains(f.log(), want) {
		t.Errorf("log = %s\nwant %s", f.log(), want)
	}
}

// With no pane of the slot's known, what is left in a shared tab belongs to
// someone else: Kill closes nothing. An agent there under another name is the
// slot's to every other reader (MatchAgent), so agent_not_found alone does not
// prove the session gone.
func TestHerdrKillWithoutAnAgentPaneLeavesASharedTabAlone(t *testing.T) {
	notFound := Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")}
	down := Result{ExitCode: 1, Stderr: "host transport unreachable"}
	shared := Result{Stdout: `{"result":{"tab":{"pane_count":2}}}`}
	panes := func(second string) Result {
		return Result{Stdout: `{"result":{"panes":[{"pane_id":"w1:p7","tab_id":"w1:t7","agent_status":"unknown"},` + second + `]}}`}
	}
	vim := panes(`{"pane_id":"w1:p8","tab_id":"w1:t7","agent_status":"unknown"},{"pane_id":"w1:p9","tab_id":"w1:t8","agent":"claude","agent_status":"idle"}`)
	for name, tc := range map[string]struct {
		agentGet, tabGet, paneList Result
		wantErr                    string
	}{
		"agent gone, tab shared":         {notFound, shared, vim, ""},
		"agent gone, count unreadable":   {notFound, Result{Stdout: `{"result":{"tab":{}}}`}, vim, ""},
		"unnamed agent in the tab":       {notFound, shared, panes(`{"pane_id":"w1:p8","tab_id":"w1:t7","agent":"claude","agent_status":"idle"}`), "still running"},
		"unrecognized agent in the tab":  {notFound, shared, panes(`{"pane_id":"w1:p8","tab_id":"w1:t7","agent_status":"working"}`), "still running"},
		"pane list failed":               {notFound, shared, down, "could not be verified"},
		"pane list without the tab":      {notFound, shared, Result{Stdout: `{"result":{}}`}, "could not be verified"},
		"agent query failed, tab shared": {down, shared, vim, "no process evidence"},
		"agent stale, tab shared":        {Result{ExitCode: 1, Stderr: herdrErr("agent_pane_not_found")}, shared, vim, "could not be verified"},
		"agent without a pane id":        {Result{Stdout: `{"result":{"agent":{}}}`}, shared, vim, "could not be verified"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[0] + " " + a[1] {
				case "agent get":
					return tc.agentGet
				case "tab get":
					return tc.tabGet
				case "pane list":
					return tc.paneList
				}
				return Result{}
			}}
			err := New("herdr", deps(f, nil, &clock{})).Kill(context.Background(), "ben", "w1:t7")
			if tc.wantErr == "" && err != nil {
				t.Errorf("Kill = %v, want nil", err)
			}
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Kill = %v, want %q", err, tc.wantErr)
			}
			if f.count("herdr tab close")+f.count("herdr pane close") != 0 {
				t.Errorf("closed something in a shared tab:\n%s", f.log())
			}
		})
	}
}

// Dispatch and wind-down sweep before they kill, so a pane someone split into
// the slot's tab can be the only one left when Kill counts. It closes a lone
// bare shell or agent, never another program.
func TestHerdrKillAfterTheSweepClosesOnlyALoneShellOrAgent(t *testing.T) {
	bare := herdrPane{PaneID: "w1:p7", TabID: "w1:t7", Cwd: "/wt/ben", Status: "unknown"}
	other := herdrPane{PaneID: "w1:p8", TabID: "w1:t7", Cwd: "/elsewhere", Status: "unknown"}
	agent := herdrPane{PaneID: "w1:p8", TabID: "w1:t7", Cwd: "/wt/ben", Agent: "claude", Status: "idle"}
	for name, tc := range map[string]struct {
		panes    []herdrPane
		program  string // foreground process of w1:p8
		listDown bool
		wantOpen bool
		wantErr  string
	}{
		"vim beside the slot's shell": {panes: []herdrPane{bare, other}, program: "vim", wantOpen: true},
		"unreadable program":          {panes: []herdrPane{bare, other}, wantOpen: true},
		"shell in another directory":  {panes: []herdrPane{other}, program: "zsh"},
		"agent under another name":    {panes: []herdrPane{bare, agent}, program: "claude"},
		"pane list failed":            {panes: []herdrPane{other}, program: "zsh", listDown: true, wantOpen: true, wantErr: "could not be verified"},
	} {
		t.Run(name, func(t *testing.T) {
			open := tc.panes
			f := &fake{handler: func(_ string, a []string) Result {
				switch a[0] + " " + a[1] {
				case "agent get":
					return Result{ExitCode: 1, Stderr: herdrErr("agent_not_found")}
				case "pane list":
					if tc.listDown {
						return Result{ExitCode: 1, Stderr: "host transport unreachable"}
					}
					doc, _ := json.Marshal(map[string]any{"result": map[string]any{"panes": open}})
					return Result{Stdout: string(doc)}
				case "pane process-info":
					program := "zsh"
					if a[3] == "w1:p8" {
						program = tc.program
					}
					if program == "" {
						return Result{ExitCode: 1, Stderr: "host transport unreachable"}
					}
					return Result{Stdout: `{"result":{"process_info":{"foreground_processes":[{"name":"` + program + `"}]}}}`}
				case "pane close":
					var left []herdrPane
					for _, p := range open {
						if p.PaneID != a[2] {
							left = append(left, p)
						}
					}
					open = left
				case "tab close":
					open = nil
				case "tab get":
					if len(open) == 0 {
						return Result{ExitCode: 1, Stderr: herdrErr("tab_not_found")}
					}
					return Result{Stdout: fmt.Sprintf(`{"result":{"tab":{"pane_count":%d}}}`, len(open))}
				}
				return Result{}
			}}
			h := New("herdr", deps(f, nil, &clock{}))
			h.(PaneSweeper).SweepShells(context.Background(), "/wt/ben")
			err := h.Kill(context.Background(), "ben", "w1:t7")
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("Kill = %v, want %q", err, tc.wantErr)
			}
			if (len(open) == 1) != tc.wantOpen {
				t.Errorf("open panes = %+v, want one left: %v\n%s", open, tc.wantOpen, f.log())
			}
		})
	}
}

func TestHerdrSnapshotReadsPaneAndTabPaneCount(t *testing.T) {
	f := &fake{handler: func(string, []string) Result {
		return Result{Stdout: `{"id":"cli:api:snapshot","result":{"snapshot":{
			"agents":[
				{"agent_status":"idle","cwd":"/p/.worktrees/ben","name":"rota-ben-w1-t2","tab_id":"w2:t79","pane_id":"w2:p57"},
				{"agent_status":"idle","cwd":"/p/.worktrees/kit","name":"rota-kit-w1-t3","tab_id":"w2:t7F","pane_id":"w2:p60"},
				{"agent_status":"idle","cwd":"/p/.worktrees/nia","name":"rota-nia-w1-t4","tab_id":"w2:t80","pane_id":"w2:p61"}],
			"tabs":[{"tab_id":"w2:t79","pane_count":6},{"tab_id":"w2:t7F","pane_count":1}]}}}`}
	}}
	got, err := New("herdr", deps(f, nil, &clock{})).(Snapshotter).Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// shared tab: the pane; alone: the tab; count missing: the pane, the safe side
	want := []string{"w2:p57", "w2:t7F", "w2:p61"}
	for i, a := range got {
		if a.Handle() != want[i] {
			t.Errorf("agent %s handle = %q, want %q (%+v)", a.Name, a.Handle(), want[i], a)
		}
	}
	if got[0].Pane != "w2:p57" || got[0].TabPanes != 6 || got[2].TabPanes != 0 {
		t.Errorf("agents = %+v", got)
	}
}
