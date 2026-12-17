package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/l4ci/rota/internal/fsio"
	"github.com/l4ci/rota/internal/rotatree"
)

// Train verdict cache (#400): a bisect that re-runs reverifies combinations it
// already ran, and a member blamed once is blamed forever. The cache keys each
// verify by tier, the tier's command list, base sha and the ordered member heads merged onto it, so a
// moved base or a changed head misses. It lives in a gitignored file under
// .rota/ and is only touched under the land lock.

// trainCacheVerdict is one recorded passing verify. Failures are never cached: a
// red can come from the machine (a killed compiler, a load flake), so it always
// re-verifies.
type trainCacheVerdict struct {
	Verified []string `json:"verified,omitempty"`
}

// trainCacheCulprit remembers a member named as culprit: the head it had.
type trainCacheCulprit struct {
	Head string `json:"head"`
}

type trainCacheFile struct {
	Base     string                       `json:"base,omitempty"` // verdicts are kept for this base only
	Verdicts map[string]trainCacheVerdict `json:"verdicts"`
	Culprits map[string]trainCacheCulprit `json:"culprits"` // by member branch
}

type trainCache struct {
	path  string
	f     trainCacheFile
	dirty bool
}

func loadTrainCache(root string) *trainCache {
	c := &trainCache{path: rotatree.TrainCache(root)}
	// A missing or corrupt cache is an empty one: a verdict cache only saves
	// work, so an unreadable file is dropped, never an error.
	if f, found, _ := fsio.ReadJSON[trainCacheFile](c.path); found {
		c.f = f
	}
	if c.f.Verdicts == nil {
		c.f.Verdicts = map[string]trainCacheVerdict{}
	}
	if c.f.Culprits == nil {
		c.f.Culprits = map[string]trainCacheCulprit{}
	}
	return c
}

// trainKey is the verdict key: tier, base sha, then the member heads in merge order.
func trainKey(tier, base string, heads []string) string {
	return tier + "|" + base + "|" + strings.Join(heads, ",")
}

// tierKey names a tier by its commands: the same tier with another command list
// is another key. A tier with no list keeps its bare name.
func tierKey(tier string, cmds []string) string {
	if len(cmds) == 0 {
		return tier
	}
	sum := sha256.Sum256([]byte(strings.Join(cmds, "\x00")))
	return tier + "#" + hex.EncodeToString(sum[:6])
}

func (c *trainCache) get(key string) (trainCacheVerdict, bool) {
	v, ok := c.f.Verdicts[key]
	return v, ok
}

// hasClean reports whether a clean passing verdict is cached for the verified
// tree named by suffix (see verifiedSuffix), whatever its tier.
func (c *trainCache) hasClean(suffix string) bool {
	for k := range c.f.Verdicts {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

// put records a passing verify. A run with nothing to run proves nothing.
func (c *trainCache) put(key string, r VerifyResult) {
	if r.NoCommands || !r.OK() || len(r.Excluded) > 0 || len(r.Flaky) > 0 { // excuses and recoveries are not clean passes
		return
	}
	c.f.Verdicts[key] = trainCacheVerdict{Verified: r.Verified}
	c.dirty = true
}

// retainBase drops the verdicts of any other base: once the base moves they can never hit.
func (c *trainCache) retainBase(base string) {
	if c.f.Base != base {
		c.f.Verdicts = map[string]trainCacheVerdict{}
		c.f.Base = base
		c.dirty = true
	}
}

func (c *trainCache) save() error {
	return fsio.WriteJSONAtomic(c.path, c.f)
}

// blame records a member named as culprit at the head it failed on.
func (c *trainCache) blame(branch, head string) {
	c.f.Culprits[branch] = trainCacheCulprit{Head: head}
	c.dirty = true
}

// forgive reports whether branch was earlier blamed at this very head, and
// clears the record: a later train containing it passed, so the failure was
// transient.
func (c *trainCache) forgive(branch, head string) bool {
	cu, ok := c.f.Culprits[branch]
	if !ok || cu.Head != head {
		return false
	}
	delete(c.f.Culprits, branch)
	c.dirty = true
	return true
}
