package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/l4ci/rota/internal/config"
	"github.com/l4ci/rota/internal/doctor"
	"github.com/l4ci/rota/internal/git"
	"github.com/l4ci/rota/internal/reap"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

func statDisk(dir string) *doctor.Disk {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return nil
	}
	bs := uint64(st.Bsize)
	return &doctor.Disk{Path: dir, Free: uint64(st.Bavail) * bs, Total: uint64(st.Blocks) * bs}
}

// doctorLeftovers names what rota left behind that would give disk back: temp
// dirs a smoke or gate run leaked, git worktrees whose directory is gone, and
// processes a dead run left in rota-owned paths.
// reap.TakeCensus does the counting, so the numbers match `rota reap`. It only
// runs once the disk is low, because sizing the temp dirs walks them.
func doctorLeftovers(ctx context.Context, run git.Runner, root, temp string, tmp *reap.Input, processUses func() ([]reap.ProcUse, error)) (leftovers, warnings []string) {
	c := reap.TakeCensus(ctx, reap.CensusInput{Root: root, SystemTemp: temp, Reap: tmp, ProcessUses: processUses, Git: run})
	var out []string
	if c.LeakedTemp.N > 0 {
		hint := fmt.Sprintf("%d leaked temp dirs under %s (%s)", c.LeakedTemp.N, temp, strutil.HumanBytes(uint64(c.LeakedTemp.Size)))
		if c.CanReapSysTmp {
			hint += " that `rota reap --kind systmp --apply` would remove; preview with `rota reap --kind systmp`"
		} else {
			hint += "; inspect these directories manually (cleanup is unavailable here)"
		}
		out = append(out, hint)
	}
	if c.StaleTmp.N > 0 {
		out = append(out, fmt.Sprintf("%d entries under %s (%s) that `rota reap --kind tmp --apply` would remove; preview with `rota reap --kind tmp`", c.StaleTmp.N, tmp.TempRoot, strutil.HumanBytes(uint64(c.StaleTmp.Size))))
	}
	if c.Prunable.N > 0 {
		out = append(out, fmt.Sprintf("%d stale scratch worktrees that `rota reap --kind worktree --prunable --apply` would remove; preview with `rota reap --kind worktree --prunable`", c.Prunable.N))
	}
	if c.Orphans.N > 0 {
		hint := fmt.Sprintf("%d orphaned processes left in rota-owned paths", c.Orphans.N)
		if c.CanEndProcesses {
			hint += " that `rota reap --kind process --apply` would end; preview with `rota reap --kind process`"
		} else {
			hint += "; listed only (ending processes is unavailable here); inspect with `rota reap --kind process`"
		}
		out = append(out, hint)
	}
	return out, c.Warnings
}

// doctorDiskInput fills the disk fields of in: the threshold from config
// (doctor.minFreeDiskPercent) and the leftovers scan doctor runs when the
// volume is under it. An unreadable threshold is recorded in in.ConfigErrors
// and the default stands for the disk check.
func (d *Deps) doctorDiskInput(ctx context.Context, in *doctor.Input, cfg any, root string) {
	if root != "" {
		in.TempRoot, _ = rotatree.FindTempRoot(ctx, d.Git, root)
	}
	min, err := config.Int(cfg, "doctor.minFreeDiskPercent", 0, 100)
	if err != nil {
		in.ConfigErrors = append(in.ConfigErrors, err.Error())
		min = config.IntOr(cfg, "doctor.minFreeDiskPercent", 0, 100)
	}
	in.MinFreeDiskPercent = min
	dir := root
	if dir == "" {
		dir = in.Dir
	}
	in.Disk = d.DiskUsage(dir)
	if cache := goCacheDir(d.Getenv, d.UserCacheDir); cache != "" && !d.SameVolume(cache, dir) {
		in.CacheDisk = d.DiskUsage(cache)
	}
	// doctorInput shares its one table observation with the session check.
	// Direct callers of this helper retain the dependency's reader.
	processUses := in.ProcessUses
	if processUses == nil {
		processUses = d.ProcessUses
	}
	in.ScanLeftovers = func() ([]string, []string) {
		in, warn := d.doctorReapInput(ctx, root)
		// Dirs on another volume than the low one give it no space back (#4700):
		// an empty temp leaves them uncounted.
		temp := d.TempDir()
		if !d.SameVolume(temp, dir) {
			temp = ""
		}
		left, censusWarn := doctorLeftovers(ctx, d.Git, root, temp, in, processUses)
		return left, append(warn, censusWarn...)
	}
}

// doctorReapInput is the reap input doctor counts with: the one `rota reap`
// builds, so both read the same held rules. Nil when project cleanup is
// unavailable; warn says which preflight failed.
func (d *Deps) doctorReapInput(ctx context.Context, root string) (in *reap.Input, warn []string) {
	if root == "" {
		return nil, nil
	}
	root = d.reapRoot(ctx, root)
	if err := worker.CheckRegistry(root); err != nil {
		return nil, []string{"cleanup unavailable: " + err.Error()}
	}
	set, err := d.roundSettings(root, roundConfigRequired)
	if err != nil {
		return nil, []string{"cleanup unavailable: " + err.Error()}
	}
	// Doctor's ledger read is not part of its output: reap warns about an
	// unreadable ledger, and it only decides which branches reap offers.
	ri, _, err := d.reapInput(ctx, root, set.Roster)
	if err != nil {
		// No temp root: the old doctor said nothing here, and still says nothing.
		if tr, _ := rotatree.FindTempRoot(ctx, d.Git, root); tr == "" {
			return nil, nil
		}
		return nil, []string{"temp root not checked: " + err.Error()}
	}
	return &ri, nil
}

// goCacheDir is where the Go build cache lives: $GOCACHE, else go-build under
// the user cache dir, as the go tool resolves it. "" when neither is known.
func goCacheDir(getenv func(string) string, userCacheDir func() (string, error)) string {
	if c := getenv("GOCACHE"); c != "" && c != "off" {
		return c
	}
	if d, err := userCacheDir(); err == nil {
		return filepath.Join(d, "go-build")
	}
	return ""
}

// sameVolume says whether a and b are on one device, or a does not exist (a
// cache or temp dir not created yet has nothing to warn about or give back).
func sameVolume(a, b string) bool {
	var sa, sb syscall.Stat_t
	if syscall.Stat(a, &sa) != nil {
		return true
	}
	return syscall.Stat(b, &sb) == nil && sa.Dev == sb.Dev
}
