package doctor

import (
	"fmt"
	"strings"

	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/strutil"
)

// Disk is the space on one volume, in bytes.
type Disk struct {
	Path        string
	Free, Total uint64
}

// FreePercent is the free share of the volume, 0 when its size is unknown.
func (d *Disk) FreePercent() float64 {
	if d == nil || d.Total == 0 {
		return 0
	}
	return float64(d.Free) / float64(d.Total) * 100
}

// Low says whether the free share is under min percent. Unreadable disks and
// min <= 0 (the check is off) are never low; exactly min percent is not low.
func (d *Disk) Low(min int) bool {
	return d != nil && d.Total > 0 && min > 0 && d.FreePercent() < float64(min)
}

// disk warns when the free share of the volume is under the threshold, and
// names the rota leftovers that would give space back. It reports nothing when
// the space is fine, unreadable or the check is off.
func (d *runner) disk() (Check, bool) {
	detail, low := d.lowDisk(d.in.Disk, "")
	if !low {
		return Check{}, false
	}
	hint := "free space before a round; set doctor.minFreeDiskPercent to change the threshold"
	if d.in.ScanLeftovers != nil {
		left, warn := d.in.ScanLeftovers()
		if len(left) > 0 {
			hint = "reclaimable rota leftovers: " + strings.Join(left, "; ")
		}
		for _, w := range warn {
			if w != d.tempRootWarning {
				hint += "; " + w
			}
		}
	}
	return Check{Name: "disk", Status: Warn, Detail: detail, Hint: hint}, true
}

// cacheDisk warns when the volume holding the Go build cache is under the same
// threshold: a full cache volume fails a gate with "no space left on device".
func (d *runner) cacheDisk() (Check, bool) {
	detail, low := d.lowDisk(d.in.CacheDisk, " (the Go build cache)")
	if !low {
		return Check{}, false
	}
	return Check{Name: "go-cache-disk", Status: Warn, Detail: detail,
		Hint: "run: go clean -cache; set doctor.minFreeDiskPercent to change the threshold"}, true
}

// lowDisk is the warning text when disk is under the configured threshold,
// naming the volume as its path plus suffix. The share has one decimal so a
// value just under the threshold does not round up to it.
func (d *runner) lowDisk(disk *Disk, suffix string) (string, bool) {
	min := d.in.MinFreeDiskPercent
	if !disk.Low(min) {
		return "", false
	}
	return fmt.Sprintf("%s%s has %s free (%.1f%%), under the %d%% threshold", disk.Path, suffix, strutil.HumanBytes(disk.Free), disk.FreePercent(), min), true
}

// repoConfig warns when repo-scope git config moved since the recorded
// baseline, naming the keys (never their values). With no baseline yet it
// lists the program-running and identity keys already set. Read-only.
func (d *runner) repoConfig() (Check, bool) {
	if err := d.in.RepoConfigErr; err != nil {
		return Check{Name: "repo config", Status: Warn,
			Detail: "repo-scope git config could not be checked: " + err.Error(),
			Hint:   "run: git config --local --list; rota cannot compare it with the baseline"}, true
	}
	dr := d.in.RepoConfig
	if dr == nil || dr.Clean() {
		return Check{}, false
	}
	return Check{Name: "repo config", Status: Warn, Detail: dr.Message(),
		Hint: "linked worktrees share .git/config: inspect with git config --local --list; keys such as core.hooksPath run programs in rota's git calls; the next round start records the baseline"}, true
}

// tempRoot checks only the ownership marker, regardless of free disk space.
// It never creates or repairs the root and never scans its entries.
func (d *runner) tempRoot() (Check, bool) {
	check := rotatree.InspectTempRoot(d.in.TempRoot)
	d.tempRootWarning = check.SkipWarning()
	if check.Detail == "" {
		return Check{}, false
	}
	return Check{Name: "temp-root", Status: Warn, Detail: check.Detail, Hint: check.Hint}, true
}
