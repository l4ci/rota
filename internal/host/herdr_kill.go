package host

// Kill, workspace close and process-id parsing.
import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Kill asks the session to exit, closes its tab, and proves it is gone. It
// records the pane's process roots and their descendants first and
// fails unless `tab get` reports not-found and every recorded PID has exited. Closed tab
// ids are never reused, so a not-found `tab get` is unambiguous; any other failure proves nothing. `/exit` is a
// client-side command, so there is no wait: it produces no turn to observe;
// it lets Claude Code flush its session first. When herdr names no pane
// for the agent, a tab that is shared or runs another program stays open: there
// the proof is agent_not_found and no agent under another name in the tab.
func (h *herdr) Kill(ctx context.Context, slot, handle string) error {
	if handle == "" {
		return nil
	}
	name := AgentName(slot, handle)
	var pids []int
	// evidenceUnknown: a failed query before the close means no process
	// evidence was collected, so no later absence can prove cleanup.
	evidenceUnknown := false
	ag := h.herdr(ctx, "agent", "get", name)
	if ag.ExitCode != 0 {
		evidenceUnknown = failedStatus(ag).Reason == ReasonHostUnreachable
	}
	pane, tab := jget(ag.Stdout, "result.agent.pane_id"), jget(ag.Stdout, "result.agent.tab_id")
	if pane != "" {
		pi := h.herdr(ctx, "pane", "process-info", "--pane", pane)
		if pi.ExitCode != 0 && notFound(pi) == presentUnknown {
			evidenceUnknown = true
		}
		pids = processPIDs(pi.Stdout)
	}
	// The native foreground list can omit children in another process group.
	// Observe their trees before /exit or close can reparent those children.
	observed := append([]int(nil), pids...)
	for _, pid := range pids {
		if pid > 0 {
			tree, err := h.d.processTree(pid)
			if err != nil {
				return fmt.Errorf("slot '%s' previous session could not be verified (tab %s): %w; not spawning a second one", slot, handle, err)
			}
			observed = append(observed, tree...)
		}
	}
	kind, target := "tab", handle
	out, err := runKill(killSteps{
		deps: &h.d, procs: observeProcesses(h.d, observed), unverifiedBefore: evidenceUnknown,
		close: func() error {
			h.herdr(ctx, "agent", "prompt", name, "/exit")
			// A handle naming a pane is one that shares its tab with panes rota does
			// not own (the orchestrator's): only the pane closes, never that tab.
			paneOnly := isPaneHandle(handle)
			if paneOnly && pane == "" {
				pane = handle
			}
			// The agent moved to another tab: what is left in the recorded one is
			// not the slot's, whatever its pane count.
			if tab != "" && tab != handle {
				paneOnly = true
			}
			// A tab handle recorded while the pane was alone goes stale when other
			// panes join that tab. Ask at kill time, also when the agent is gone:
			// a count that cannot be read is not proof the tab is the slot's own.
			// Nor is a count of 1 when the slot's pane is not known: the sweep before
			// a kill can have closed it and left only the pane that joined.
			if !paneOnly {
				// A tab herdr says is already gone holds nothing to protect.
				if n, gone, ok := h.tabPanes(ctx, handle); !gone && (!ok || n != 1 || (pane == "" && !h.loneLeftover(ctx, handle))) {
					paneOnly = true
				}
			}
			if !paneOnly {
				h.herdr(ctx, "tab", "close", handle)
			}
			// Closing the tab does not reach a pane that a `layout split` moved out
			// of it: close the pane itself.
			if pane != "" {
				h.herdr(ctx, "pane", "close", pane)
			}
			if paneOnly {
				kind, target = "pane", pane
			}
			return nil
		},
		gone: func() presence {
			if target != "" {
				return h.probe(ctx, kind, target)
			}
			// A tab left open with no known pane of the slot's stays, so its
			// agents are asked for instead.
			if failedStatus(ag).State != StatusGone {
				return presentUnknown
			}
			return h.tabAgent(ctx, handle)
		},
	})
	if err != nil {
		return err
	}
	return out.err(slot, "herdr", "tab "+handle)
}

// panesIn lists the tab's panes; none when the list failed or does not show the
// tab, so an empty result proves nothing.
func (h *herdr) panesIn(ctx context.Context, tab string) []herdrPane {
	panes, err := h.listPanes(ctx)
	if err != nil {
		return nil
	}
	return slices.DeleteFunc(panes, func(p herdrPane) bool { return p.TabID != tab })
}

// tabAgent says whether any pane of the tab reports an agent, whatever its name.
func (h *herdr) tabAgent(ctx context.Context, tab string) presence {
	panes := h.panesIn(ctx, tab)
	switch {
	case len(panes) == 0:
		return presentUnknown
	case slices.ContainsFunc(panes, herdrPane.reportsAgent):
		return presentYes
	}
	return presentGone
}

// loneLeftover is true when the tab's one pane is what a slot leaves behind: an
// agent, or a bare shell. Anything else is a program someone else runs there.
func (h *herdr) loneLeftover(ctx context.Context, tab string) bool {
	panes := h.panesIn(ctx, tab)
	return len(panes) == 1 && (panes[0].reportsAgent() || h.onlyShells(ctx, panes[0].PaneID))
}

// CloseWorkspace implements WorkspaceCloser.
//
// herdr closes a workspace with its last tab, so this is a safety net for one
// left empty. It refuses the caller's own workspace, never closes a workspace
// that still holds a tab, and never passes --group, which would take the
// orchestrator and every sibling slot with it.
func (h *herdr) CloseWorkspace(ctx context.Context, id string) error {
	if id == "" || id == h.d.Getenv(envHerdrWorkspace) {
		return fmt.Errorf("refusing to close workspace %q: not a slot workspace", id)
	}
	r := h.herdr(ctx, "workspace", "get", id)
	if r.ExitCode != 0 || jget(r.Stdout, "result.workspace.tab_count") != "0" {
		return nil
	}
	if c := h.herdr(ctx, "workspace", "close", id); c.ExitCode != 0 {
		return fmt.Errorf("herdr workspace close %s failed: %s", id, strings.TrimSpace(c.Stderr))
	}
	return nil
}

// processPIDs reads foreground process pids and the shell pid out of
// `herdr pane process-info`.
func processPIDs(doc string) []int {
	var v struct {
		Result struct {
			Info struct {
				Fg []struct {
					Pid int `json:"pid"`
				} `json:"foreground_processes"`
				Shell int `json:"shell_pid"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(doc), &v) != nil {
		return nil
	}
	var pids []int
	for _, p := range v.Result.Info.Fg {
		pids = append(pids, p.Pid)
	}
	if v.Result.Info.Shell != 0 {
		pids = append(pids, v.Result.Info.Shell)
	}
	return pids
}
