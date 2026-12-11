package round

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/l4ci/rota/internal/backlog"
	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/roundcfg"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/tracker"
	"github.com/l4ci/rota/internal/worker"
)

// With round.support set, machine:<name> pins an issue to that machine.
// With support disabled the pins do not restrict a single-machine round.

// offSite is why it belongs to the other side of the split ("" when this
// machine may take it, and always with round.support empty).
func (e Env) offSite(support, role, legacy string, it backlog.Item) string {
	if support == "" {
		return ""
	}
	if why := legacySupportWarning(support, legacy, it); why != "" {
		return why
	}
	pins := roundcfg.PinsOf(it.Labels, it.CutLabelPrefix)
	if len(pins) > 0 && !it.HasLabel(roundcfg.MachineLabel(roundcfg.MachineName(support, role))) {
		return fmt.Sprintf("%s is pinned %s elsewhere: remove the pin to move it; on main, rota round support offer --withdraw %s takes a %s issue back, or after the maintainer's yes rota round assign %s --take-over takes it with its support claim", it.ID, strings.Join(pinLabels(pins), ", "), it.ID, roundcfg.MachineLabel(support), it.ID)
	}
	return ""
}

// supportPinnedOnly reports an issue that offSite refuses on main only for its
// support pin, which --take-over removes. A pin to any other machine, or a
// retired label, still refuses.
func (e Env) supportPinnedOnly(it backlog.Item) bool {
	set := e.Round
	if set.Support == "" || set.Role == roundcfg.RoleSupport || legacySupportWarning(set.Support, set.LegacySupportLabel, it) != "" {
		return false
	}
	pins := roundcfg.PinsOf(it.Labels, it.CutLabelPrefix)
	return len(pins) > 0 && !slices.ContainsFunc(pins, func(p string) bool { return p != set.Support })
}

// supportClaims are the open claims the support machine holds on id, seen
// from main; except is a holder another flag already releases. Support claim
// ids carry the <round.support>- slot prefix.
func (e Env) supportClaims(be Board, id, except string) []string {
	set := e.Round
	if set.Support == "" || set.Role == roundcfg.RoleSupport {
		return nil
	}
	st, err := statusOf(be, id)
	if err != nil || st == nil {
		return nil
	}
	return slices.DeleteFunc(supportClaimsOf(st, set.Support), func(c string) bool { return c == except })
}

// supportClaimsOf are the open claims in st whose slot prefix is <support>-.
func supportClaimsOf(st *backlog.Status, support string) []string {
	return slices.DeleteFunc(slices.Clone(openClaimsOf(st)), func(c string) bool {
		return !strings.HasPrefix(c, support+"-")
	})
}

// releaseSupportClaims is --take-over's release, run in the claim step: it
// rereads the claims, so one taken since the plan is released too, the way
// --reclaim-stale releases its holder. Another holder than mine refuses first,
// since the claim that follows would lose to it.
func (e Env) releaseSupportClaims(be Board, id, mine string) error {
	st, err := statusOf(be, id)
	if err != nil {
		return err
	}
	if st != nil {
		prefix := e.Round.Support + "-"
		if others := slices.DeleteFunc(slices.Clone(openClaimsOf(st)), func(c string) bool { return c == mine || strings.HasPrefix(c, prefix) }); len(others) > 0 {
			return blocked(blockedby.Claimed, "%s is claimed on main (%s): --take-over takes only the support machine's claim", id, strings.Join(others, ", "))
		}
	}
	for _, c := range e.supportClaims(be, id, "") {
		if _, err := be.Release(id, c); err != nil {
			return fmt.Errorf("support claim %s on %s not released: %w", c, tracker.RefOf(id), err)
		}
	}
	return nil
}

// takeOverPinStep removes the support pin of a taken-over issue right after
// its claim moved to main; its undo puts the pin back.
func (e Env) takeOverPinStep(ctx context.Context, be Board, it *backlog.Item) step {
	label := roundcfg.MachineLabel(e.Round.Support)
	removed := false
	return step{
		name: "remove the support pin " + it.ID,
		skip: func() bool { return !it.HasLabel(label) },
		do: func() error {
			if !e.forgeOn(be) {
				return blocked(blockedby.Config, "removing the support pin needs an issue tracker with labels")
			}
			if err := e.Forge.RemoveLabels(ctx, it.IssueKey(), []string{label}); err != nil {
				return err
			}
			// A best-of sibling plans from the same item: it must not find the pin.
			it.Labels = slices.DeleteFunc(it.Labels, func(l string) bool { return l == label })
			removed = true
			return nil
		},
		undo: func() error {
			if !removed {
				return nil
			}
			it.Labels = append(it.Labels, label)
			if err := e.Forge.AddLabels(ctx, it.IssueKey(), []string{label}, true); err != nil {
				return fmt.Errorf("%s lost its support pin and claim: re-add %s by hand (rota issues label %s --add %s): %w", tracker.RefOf(it.ID), label, it.ID, label, err)
			}
			return nil
		},
	}
}

// supportPinStep makes pulled work visible to the existing pin-based queue,
// watch, provenance and return paths. Only this assignment's new pin is undone;
// a pre-existing pin belongs to the operator, including on a resumed assign.
func (e Env) supportPinStep(ctx context.Context, be Board, it *backlog.Item) step {
	label := roundcfg.MachineLabel(e.Round.Support)
	added := false
	return step{
		name: "pin to support " + it.ID,
		skip: func() bool {
			return e.Round.Role != roundcfg.RoleSupport || e.Round.Support == "" || it.HasLabel(label)
		},
		do: func() error {
			if !e.forgeOn(be) {
				return blocked(blockedby.Config, "pinning support work needs an issue tracker with labels")
			}
			if err := e.Forge.AddLabels(ctx, it.IssueKey(), []string{label}, true); err != nil {
				return err
			}
			added = true
			return nil
		},
		undo: func() error {
			if !added {
				return nil
			}
			return e.Forge.RemoveLabels(ctx, it.IssueKey(), []string{label})
		},
	}
}

// Block legacy offers on both machines until the explicit migration completes.
func legacySupportWarning(support, legacy string, it backlog.Item) string {
	if legacy == "" {
		legacy = "site:support"
	}
	if support != "" && it.HasLabel(legacy) {
		return fmt.Sprintf("%s still carries retired label %s: run rota migrate labels --apply before assigning it", it.ID, legacy)
	}
	return ""
}

func pinLabels(names []string) []string {
	labels := make([]string, len(names))
	for i, name := range names {
		labels[i] = roundcfg.MachineLabel(name)
	}
	return labels
}

// OfferSupport pins ids to the support side, or with withdraw removes the
// pin, and returns the ids it changed. Support can also pull unpinned work. Every id is checked before any label
// moves: an issue a main slot or claim holds is not offered. A withdraw also
// releases the support machine's claims on the issue. It needs round.support
// (blockedby.Config) and a tracker.
func (e Env) OfferSupport(ctx context.Context, root string, be Board, ids []string, withdraw bool) ([]string, error) {
	changed, _, err := e.OfferSupportReleased(ctx, root, be, ids, withdraw)
	return changed, err
}

// OfferSupportReleased is OfferSupport that also returns the support claims a
// withdraw released, so the verb can say whether one was held.
func (e Env) OfferSupportReleased(ctx context.Context, root string, be Board, ids []string, withdraw bool) ([]string, []string, error) {
	support := e.Round.Support
	if support == "" {
		return nil, nil, blocked(blockedby.Config, "round.support is empty: set it to the support machine's name first (rota config set round.support <name>)")
	}
	if !e.forgeOn(be) {
		return nil, nil, blocked(blockedby.Config, "offering issues to the support machine needs an issue tracker with labels")
	}
	held := heldIDs(root)
	prefix := support + "-"
	var items []*backlog.Item
	for _, id := range ids {
		it, err := be.Get(id)
		if err != nil {
			return nil, nil, err
		}
		if it.Closed {
			return nil, nil, fmt.Errorf("%w: %s is closed", backlog.ErrNotFound, id)
		}
		if pins := roundcfg.PinsOf(it.Labels, it.CutLabelPrefix); !withdraw && len(pins) > 0 && !it.HasLabel(roundcfg.MachineLabel(support)) {
			return nil, nil, blocked(blockedby.Site, "%s is pinned %s: remove that label before offering it to %s", it.ID, strings.Join(pinLabels(pins), ", "), roundcfg.MachineLabel(support))
		}
		st, err := statusOf(be, it.ID)
		if err != nil {
			return nil, nil, err
		}
		var claims []string
		if st != nil {
			claims = openClaimsOf(st)
		}
		switch {
		case !withdraw && held[worker.NormID(it.ID)]:
			return nil, nil, blocked(blockedby.Claimed, "%s is held by a slot of this round: it stays with main", it.ID)
		case !withdraw && slices.ContainsFunc(claims, func(c string) bool { return !strings.HasPrefix(c, prefix) }):
			return nil, nil, blocked(blockedby.Claimed, "%s is claimed on main (%s): it stays with main", it.ID, strings.Join(claims, ", "))
		case withdraw && slices.ContainsFunc(claims, func(c string) bool { return !strings.HasPrefix(c, prefix) }):
			return nil, nil, blocked(blockedby.Claimed, "%s is claimed on main (%s): a withdraw releases only the support machine's claims", it.ID, strings.Join(claims, ", "))
		}
		items = append(items, it)
	}
	var changed, released []string
	for _, it := range items {
		has := it.HasLabel(e.SupportLabel)
		if has != withdraw {
			continue
		}
		var err error
		if withdraw {
			// The support claim goes with the pin: left open it would read as
			// stale and block a plain assign (#4565).
			held := e.supportClaims(be, it.ID, "")
			if err := e.releaseSupportClaims(be, it.ID, ""); err != nil {
				return changed, released, err
			}
			released = append(released, held...)
			err = e.Forge.RemoveLabels(ctx, it.IssueKey(), []string{e.SupportLabel})
		} else {
			err = e.Forge.AddLabels(ctx, it.IssueKey(), []string{e.SupportLabel}, true)
		}
		if err != nil {
			return changed, released, fmt.Errorf("%s: %w", tracker.RefOf(it.ID), err)
		}
		if !withdraw {
			// The comment is the assignment approval the support PR cites.
			if _, err := be.AddComment(it.ID, "feedback", marker.SupportOfferLine()+"\n"+fmt.Sprintf("Offered to the support machine %s by main.", support)); err != nil {
				return changed, released, fmt.Errorf("%s: %w", tracker.RefOf(it.ID), err)
			}
		}
		changed = append(changed, it.ID)
	}
	return changed, released, nil
}

// freshBase is the support side's start point (#1598 AC-9): it fetches
// origin/<base> and returns it, so a support branch is cut from the main the
// main machine last pushed, never from this machine's stale local base. A slot
// resuming its issue on its branch merges it first; a merge that fails is
// aborted and refused (blockedby.Conflict) before the brief goes out, and a dirty
// worktree is refused (blockedby.Dirty) before any merge runs.
func (e Env) freshBase(ctx context.Context, root string, slot *worker.Slot, branch string, resuming bool, target string) (string, error) {
	base := strutil.FirstNonEmpty(target, e.Base)
	remote, rerr := e.remote(root)
	if rerr != nil {
		return "", blocked(blockedby.Fetch, "%v", rerr)
	}
	res, err := e.Git(ctx, root, "fetch", "-q", remote, base)
	if err != nil || res.ExitCode != 0 {
		return "", blocked(blockedby.Fetch, "could not fetch %s/%s to cut the support branch from (%s): a support machine never cuts from its local %s", remote, base, gitWhy(res.Stderr, err), base)
	}
	from := remote + "/" + base
	if !resuming {
		return from, nil
	}
	wt := slot.Worktree()
	if cur, err := e.Git(ctx, wt, "symbolic-ref", "--short", "-q", "HEAD"); err != nil || strings.TrimSpace(cur.Stdout) != branch {
		return from, nil // not on the branch: the reset cuts it fresh from the remote
	}
	// Uncommitted work is the slot's to keep: no merge touches it, and the
	// refusal says dirty, never conflict.
	if st, err := e.Git(ctx, wt, "status", "--porcelain"); err != nil || st.ExitCode != 0 || strings.TrimSpace(st.Stdout) != "" {
		return "", blocked(blockedby.Dirty, "%s has uncommitted changes in %s: commit or discard them before %s is merged in and the slot resumes", branch, wt, from)
	}
	m, err := e.Git(ctx, wt, "merge", "--no-edit", "-q", from)
	if err == nil && m.ExitCode == 0 {
		return from, nil
	}
	e.Git(ctx, wt, "merge", "--abort")
	return "", blocked(blockedby.Conflict, "%s does not merge %s cleanly (%s): resolve it on the branch, then assign again", branch, from, gitWhy(m.Stdout+m.Stderr, err))
}

func gitWhy(out string, err error) string {
	if err != nil {
		return err.Error()
	}
	if s := strings.TrimSpace(out); s != "" {
		return strings.ReplaceAll(s, "\n", "; ")
	}
	return "git failed"
}

// SupportReturnMarker is the first line of the comment `round support return`
// posts on an issue it hands back to main.
const SupportReturnMarker = "<!-- rota:support-return -->"

// SupportReturned is what ReturnSupport did.
type SupportReturned struct {
	ID      string
	Comment string // id of the posted comment; "" when nothing was posted
	Changed bool
}

// ReturnSupport is the support machine's hand-back: it posts reason on the
// issue under SupportReturnMarker, releases support's claims and removes the
// support pin, so main's candidates can list the issue again. It refuses on main (blockedby.Role), with
// round.support empty or no tracker (blockedby.Config) and while a slot still holds
// the issue (blockedby.Claimed). An issue that no longer carries the label is
// already main's: nothing is posted and Changed is false.
func (e Env) ReturnSupport(ctx context.Context, root string, be Board, id, reason string) (SupportReturned, error) {
	switch {
	case e.Round.Support == "":
		return SupportReturned{}, blocked(blockedby.Config, "round.support is empty: set it to the support machine's name first (rota config set round.support <name>)")
	case !e.forgeOn(be):
		return SupportReturned{}, blocked(blockedby.Config, "handing an issue back needs an issue tracker with labels")
	case e.Round.Role != roundcfg.RoleSupport:
		return SupportReturned{}, blocked(blockedby.Role, "round support return runs on the support machine (round.role support); main takes an offer back with: rota round support offer --withdraw")
	}
	it, err := be.Get(id)
	if err != nil {
		return SupportReturned{}, err
	}
	if it.Closed {
		return SupportReturned{}, fmt.Errorf("%w: %s is closed", backlog.ErrNotFound, id)
	}
	if heldIDs(root)[worker.NormID(it.ID)] {
		return SupportReturned{}, blocked(blockedby.Claimed, "%s is held by a slot of this round: return or reclaim that slot first", it.ID)
	}
	out := SupportReturned{ID: it.ID}
	if !it.HasLabel(e.SupportLabel) {
		return out, nil
	}
	st, err := statusOf(be, it.ID)
	if err != nil {
		return out, err
	}
	if out.Comment, err = be.AddComment(it.ID, "feedback", SupportReturnMarker+"\n"+strings.TrimSpace(reason)); err != nil {
		return out, err
	}
	if st != nil {
		for _, claim := range supportClaimsOf(st, e.Round.Support) {
			if _, err := be.Release(it.ID, claim); err != nil {
				return out, fmt.Errorf("%s: release %s: %w", tracker.RefOf(it.ID), claim, err)
			}
		}
	}
	if err := e.Forge.RemoveLabels(ctx, it.IssueKey(), []string{e.SupportLabel}); err != nil {
		return out, fmt.Errorf("%s: %w", tracker.RefOf(it.ID), err)
	}
	out.Changed = true
	return out, nil
}
