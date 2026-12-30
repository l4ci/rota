package backlog

import (
	"fmt"

	ms "github.com/l4ci/rota/internal/milestone"
	"github.com/l4ci/rota/internal/tracker"
)

// Milestones at an umbrella root (the retired Python UmbrellaIssueBackend): the
// tracking issue, the milestone plan and its slice plans live on the home
// sub-repo, and every sub-repo that uses a milestone has its own native
// milestone "MNN — <title>". IDs are minted over the native milestones of all
// sub-repos, and a milestone is shipped only when every native one is closed.

// nativeSet is the native milestones of every sub-repo, fetched once.
type nativeSet map[string][]tracker.Milestone

func (u *Umbrella) fetchNatives() (nativeSet, error) {
	set := nativeSet{}
	err := u.eachRepo(func(name string, sub *Issues) error {
		mt, err := sub.milestoneTracker()
		if err != nil {
			return err
		}
		found, err := mt.Milestones(u.ctx(), "all")
		set[name] = found
		return err
	})
	return set, err
}

// of is the native milestone of mid per sub-repo, an open one before a closed
// one; sub-repos without it are absent.
func (s nativeSet) of(mid string) map[string]tracker.Milestone {
	out := map[string]tracker.Milestone{}
	for name, found := range s {
		if m := selectNativeMilestone(found, mid, ""); m != nil {
			out[name] = *m
		}
	}
	return out
}

// NextMilestoneID is MNN with NN one above the highest milestone ID over the
// native milestones of every sub-repo.
func (u *Umbrella) NextMilestoneID() (string, error) {
	set, err := u.fetchNatives()
	if err != nil {
		return "", err
	}
	highest := 0
	for _, found := range set {
		highest = max(highest, highestMilestoneNumber(found))
	}
	return fmt.Sprintf("M%02d", highest+1), nil
}

// MilestoneAdd creates the milestone on the home sub-repo with an ID minted
// over all sub-repos (mid "" mints).
func (u *Umbrella) MilestoneAdd(mid, title, summary string, depends []string, kind, today string) (string, error) {
	return viaHome(u, func(home *Issues) (string, error) {
		if mid == "" {
			var err error
			if mid, err = u.NextMilestoneID(); err != nil {
				return "", err
			}
		}
		return home.MilestoneAdd(mid, title, summary, depends, kind, today)
	})
}

// MilestoneList is the home sub-repo's list, except that a shipped milestone
// is active while any sub-repo's native milestone is still open; ready
// follows the adjusted statuses.
func (u *Umbrella) MilestoneList() ([]ms.Entry, error) {
	home, err := u.homeSub()
	if err != nil {
		return nil, err
	}
	rows, err := home.MilestoneList()
	if err != nil {
		return nil, err
	}
	var set nativeSet
	reopened := false
	for i := range rows {
		if rows[i].Status != "shipped" {
			continue
		}
		if set == nil {
			if set, err = u.fetchNatives(); err != nil {
				return nil, err
			}
		}
		for _, m := range set.of(rows[i].ID) {
			if m.State != "closed" {
				rows[i].Status = "active"
				reopened = true
				break
			}
		}
	}
	if reopened {
		ms.MarkReady(rows)
	}
	return rows, nil
}

// MilestoneShow is the milestone plan on the home sub-repo.
func (u *Umbrella) MilestoneShow(mid string) (string, error) {
	return viaHome(u, func(home *Issues) (string, error) { return home.MilestoneShow(mid) })
}

// MilestonePut replaces the milestone plan on the home sub-repo.
func (u *Umbrella) MilestonePut(mid, text string) (bool, error) {
	return viaHome(u, func(home *Issues) (bool, error) { return home.MilestonePut(mid, text) })
}

// MilestoneUpdate edits the milestone plan on the home sub-repo.
func (u *Umbrella) MilestoneUpdate(mid string, fn func(string) (string, error)) (bool, error) {
	return viaHome(u, func(home *Issues) (bool, error) { return home.MilestoneUpdate(mid, fn) })
}

// MilestoneStatus moves the milestone on the home sub-repo, then opens or
// closes the native milestone in every other sub-repo that has one. It reports
// whether it wrote to any sub-repo, also when a later write fails.
func (u *Umbrella) MilestoneStatus(mid, status string) (bool, error) {
	home, err := u.homeSub()
	if err != nil {
		return false, err
	}
	changed, err := home.MilestoneStatus(mid, status)
	if err != nil {
		return changed, err
	}
	want := nativeStateOf(status)
	set, err := u.fetchNatives()
	if err != nil {
		return changed, err
	}
	for name, m := range set.of(mid) {
		if name == home.Repo || m.State == want {
			continue
		}
		sub, err := u.sub(name)
		if err != nil {
			return changed, err
		}
		mt, err := sub.milestoneTracker()
		if err != nil {
			return changed, err
		}
		if err := mt.EditMilestone(u.ctx(), m.Number, tracker.MilestoneEdit{State: &want}); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}

// closedElsewhere is the bullets of mid's closed items in every sub-repo but
// home. IDs are qualified: a bare #N on the home tracker names a home issue.
func (u *Umbrella) closedElsewhere(home, mid string) ([]string, error) {
	var out []string
	err := u.eachRepo(func(name string, s *Issues) error {
		if name == home {
			return nil
		}
		title, ok, err := s.Tracker.FindMilestone(u.ctx(), mid)
		if err != nil || !ok {
			return err
		}
		closed, err := s.closedIn(title)
		for _, is := range closed {
			out = append(out, ms.ClosedItemBullet(qualifyID(name, is.Key.String()), oneLine(is.Title), ""))
		}
		return err
	})
	return out, err
}
