package worker

import (
	"context"
	"errors"
	"github.com/l4ci/rota/internal/ledger"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/marker"
	"github.com/l4ci/rota/internal/tracker"
)

// fakeComments is one tracker's issue comments, shared by every store built
// over it, as two machines share one GitHub.
type fakeComments struct {
	by   map[tracker.IssueKey][]tracker.Comment
	next int
	// beforeAdd runs ahead of each AddComment, so a test can land another
	// machine's comment first; deleteErr fails every DeleteComment.
	beforeAdd func()
	deleteErr error
	// readErr fails every Comments, addErr every AddComment.
	readErr, addErr error
}

// CanPush is true for every login but "mallory", a stranger.
func (f *fakeComments) CanPush(_ context.Context, login string) (bool, error) {
	return login != "mallory", nil
}

// post adds a comment by author, as a commenter would.
func (f *fakeComments) post(key tracker.IssueKey, author, body string) {
	f.next++
	f.by[key] = append(f.by[key], tracker.Comment{ID: strconv.Itoa(f.next), Author: author, Body: body})
}

func (f *fakeComments) Comments(_ context.Context, key tracker.IssueKey) ([]tracker.Comment, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	return append([]tracker.Comment(nil), f.by[key]...), nil
}

func (f *fakeComments) AddComment(_ context.Context, key tracker.IssueKey, body string) (string, error) {
	if f.beforeAdd != nil {
		f.beforeAdd()
	}
	if f.addErr != nil {
		return "", f.addErr
	}
	f.next++
	id := strconv.Itoa(f.next)
	f.by[key] = append(f.by[key], tracker.Comment{ID: id, Author: "ann", Body: body})
	return id, nil
}

func (f *fakeComments) DeleteComment(_ context.Context, key tracker.IssueKey, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	list := f.by[key]
	for i, c := range list {
		if c.ID == id {
			f.by[key] = append(list[:i:i], list[i+1:]...)
		}
	}
	return nil
}

func bounceRoot(t *testing.T, cfg string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".rota"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".rota", "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func storeOver(t *testing.T, root string, fc *fakeComments) BounceStore {
	t.Helper()
	e := Env{Config: diskConfig, IssueComments: func(string, tracker.Settings) (IssueComments, error) { return fc, nil }}
	st, err := e.BounceStore(root)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// #1598 AC-7 (T6): with round.support set, bounces live on the issue. Two
// bounces at one head count once, a second machine's store over the same
// tracker reads the same count, the cap refuses at round.maxBounces, an undo
// takes back only its own comment and a clear zeroes the count.
func TestBounceStoreIssue(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
	main, other := storeOver(t, root, fc), storeOver(t, root, fc)

	if r, err := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "aaa"}, 3); err != nil || r.N != 1 || !r.Counted {
		t.Fatalf("first bounce: %+v %v", r, err)
	}
	if r, _ := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "aaa"}, 3); r.N != 1 || r.Counted {
		t.Errorf("same head again counts once: %+v", r)
	}
	if n, head, _ := other.Count("12"); n != 1 || head != "aaa" {
		t.Errorf("the other machine reads %d at %q", n, head)
	}
	if _, err := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "bbb"}, 3); err != nil {
		t.Fatal(err)
	}
	r, _ := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "ccc"}, 3)
	if r.N != 3 || !r.Counted {
		t.Fatalf("third bounce: %+v", r)
	}
	if capped, _ := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "ddd"}, 3); !capped.Capped || capped.N != 3 || capped.Counted {
		t.Errorf("the cap refuses at 3: %+v", capped)
	}
	if err := r.Undo(); err != nil {
		t.Fatal(err)
	}
	if n, head, _ := other.Count("12"); n != 2 || head != "bbb" {
		t.Errorf("after undo: %d at %q", n, head)
	}
	if err := main.Clear("12"); err != nil {
		t.Fatal(err)
	}
	if n, head, _ := other.Count("12"); n != 0 || head != "" {
		t.Errorf("after clear: %d at %q", n, head)
	}
	if r, _ := main.Record(nil, "12", "ben", ledger.BounceFacts{Head: "aaa"}, 3); r.N != 1 || !r.Counted {
		t.Errorf("a head seen before the reset counts again: %+v", r)
	}
	if len(fc.by["12"]) == 0 {
		t.Fatal("no bounce comment on the issue")
	}
	last := fc.by["12"][len(fc.by["12"])-1].Body
	if _, head, reset, ok := marker.ParseBounce(last); !ok || reset || head != "aaa" || !strings.HasPrefix(last, "<!-- rota:bounce head=aaa -->") {
		t.Errorf("bounce comment %q", last)
	}
	if n := len(fc.by["13"]); n != 0 {
		t.Errorf("another issue untouched: %d", n)
	}
	if err := main.Clear("13"); err != nil || len(fc.by["13"]) != 0 {
		t.Errorf("clearing an issue with no bounces posts nothing: %v %v", err, fc.by["13"])
	}
}

// #1598 AC-1 (T6): without round.support the registry keeps the count, as
// before, and the tracker is never touched.
func TestBounceStoreRegistryWithoutSupport(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"}}`)
	e := Env{Config: diskConfig, IssueComments: func(string, tracker.Settings) (IssueComments, error) {
		t.Fatal("the registry store built a tracker")
		return nil, nil
	}}
	st, err := e.BounceStore(root)
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: "aaa"}, 2)
	if err != nil || r.N != 1 || !r.Counted {
		t.Fatalf("%+v %v", r, err)
	}
	if n := LoadRegistryTolerant(root).Bounces("12"); n != 1 {
		t.Errorf("registry count %d", n)
	}
	if err := r.Undo(); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := st.Count("12"); n != 0 {
		t.Errorf("after undo %d", n)
	}
}

// noteForge records the PR comments posted through it.
type noteForge struct {
	Forge
	notes map[int][]string
}

func (f *noteForge) AddMRNote(_ context.Context, n int, body string) (string, error) {
	f.notes[n] = append(f.notes[n], body)
	return "1", nil
}

func (f *noteForge) CanPush(context.Context, string) (bool, error) { return true, nil }

func (f *noteForge) MRNotes(_ context.Context, n int) ([]tracker.Comment, error) {
	var out []tracker.Comment
	for i, b := range f.notes[n] {
		out = append(out, tracker.Comment{ID: strconv.Itoa(i), Author: "ann", Body: b})
	}
	return out, nil
}

func (f *noteForge) Reviews(context.Context, int) ([]tracker.Review, error) { return nil, nil }

// #1598 AC-8 (T7): on main, a bounce of a PR on a support branch is posted on
// the PR, marked with the head it was sent back at; any other branch, the
// support machine itself, and a repo without round.support post nothing.
func TestPostReviewBounce(t *testing.T) {
	nf := &noteForge{notes: map[int][]string{}}
	post := func(cfg, local, branch string) bool {
		t.Helper()
		root := bounceRoot(t, cfg)
		if local != "" {
			if err := os.WriteFile(filepath.Join(root, ".rota", "config.local.json"), []byte(local), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		e := Env{Config: diskConfig, Forge: func(string, string, tracker.Settings) (Forge, error) { return nf, nil }}
		posted, err := e.PostReviewBounce(root, branch, "https://github.com/o/r/pull/70", "abc123", "stale: the PR head moved")
		if err != nil {
			t.Fatal(err)
		}
		return posted
	}
	support := `{"issues":{"source":"github"},"round":{"support":"mac"}}`
	if !post(support, "", "mac-ben/12-thing") || len(nf.notes[70]) != 1 {
		t.Fatalf("a support PR bounce was not posted: %v", nf.notes)
	}
	body := nf.notes[70][0]
	if kind, head, _, ok := marker.ParseBounce(body); !ok || kind != marker.KindReviewBounce || head != "abc123" || !strings.Contains(body, "stale: the PR head moved") {
		t.Errorf("review-bounce comment %q", body)
	}
	if post(support, "", "ben/12-thing") || post(support, `{"round":{"role":"support"}}`, "mac-ben/12-thing") || post(`{"issues":{"source":"github"}}`, "", "mac-ben/12-thing") {
		t.Error("posted where no support machine waits for it")
	}
	if len(nf.notes[70]) != 1 {
		t.Errorf("notes %v", nf.notes)
	}
}

// The store selection must not change which review heads consume the cap.
func TestBounceStoreHeadSequences(t *testing.T) {
	const full = "abc1234def5678abc1234def5678abc1234def56"
	for _, tc := range []struct {
		name   string
		heads  []string
		counts []int
		limit  int
	}{
		{"short then full", []string{"abc1234", full}, []int{1, 1}, 0},
		{"full then short", []string{full, "abc1234"}, []int{1, 1}, 0},
		{"A B A", []string{full, "def5678", "abc1234"}, []int{1, 2, 2}, 0},
		{"case insensitive", []string{full, "ABC1234"}, []int{1, 1}, 0},
		{"short prefix differs", []string{full, "abc123"}, []int{1, 2}, 0},
		{"exact repeat", []string{"aaa", "aaa", "bbb"}, []int{1, 1, 2}, 0},
		{"unknown always counts", []string{"", "", full, "", "abc1234"}, []int{1, 2, 3, 4, 4}, 0},
		{"cap before dedupe", []string{full, "abc1234", ""}, []int{1, 1, 1}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, support := range []bool{false, true} {
				name, cfg := "registry", `{"issues":{"source":"github"}}`
				if support {
					name, cfg = "issue", `{"issues":{"source":"github"},"round":{"support":"mac"}}`
				}
				t.Run(name, func(t *testing.T) {
					root := bounceRoot(t, cfg)
					fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
					previous := 0
					for i, head := range tc.heads {
						// Reopen on every call to check persisted history too.
						st := storeOver(t, root, fc)
						r, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: head}, tc.limit)
						capped := tc.limit > 0 && previous >= tc.limit
						if err != nil || r.N != tc.counts[i] || r.Counted != (tc.counts[i] > previous) || r.Capped != capped {
							t.Errorf("step %d head %q: %+v, %v; want count %d", i, head, r, err, tc.counts[i])
						}
						if n, _, err := st.Count("12"); err != nil || n != tc.counts[i] {
							t.Errorf("step %d persisted count %d, %v; want %d", i, n, err, tc.counts[i])
						}
						previous = r.N
					}
					t.Logf("final count: %d", previous)
				})
			}
		})
	}
}

func TestBounceStoreClearAndUndoHistory(t *testing.T) {
	for _, cfg := range []string{`{"issues":{"source":"github"}}`, `{"issues":{"source":"github"},"round":{"support":"mac"}}`} {
		t.Run(cfg, func(t *testing.T) {
			root := bounceRoot(t, cfg)
			fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
			st := storeOver(t, root, fc)
			record := func(head string, want int, counted bool) BounceRecord {
				t.Helper()
				r, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: head}, 0)
				if err != nil || r.N != want || r.Counted != counted {
					t.Fatalf("record %q: %+v, %v; want %d counted=%v", head, r, err, want, counted)
				}
				return r
			}
			check := func(want int, head string) {
				t.Helper()
				if n, got, err := st.Count("12"); err != nil || n != want || got != head {
					t.Fatalf("count %d at %q, %v; want %d at %q", n, got, err, want, head)
				}
			}
			undo := func(r BounceRecord) {
				t.Helper()
				if err := r.Undo(); err != nil {
					t.Fatal(err)
				}
			}
			record("abc1234", 1, true)
			b := record("def5678", 2, true)
			undo(b)
			check(1, "abc1234")
			b = record("def5678", 2, true)
			record("fed4321", 3, true)
			undo(b) // A newer writer's count and head survive.
			check(2, "fed4321")
			record("def5678", 3, true) // The undone head is no longer deduped.
			undo(record("DEF5678abcdef", 3, false))
			check(3, "def5678")
			undo(record("", 4, true))
			check(3, "def5678")
			if n, _, err := st.Count("13"); err != nil || n != 0 {
				t.Fatalf("other issue count %d, %v", n, err)
			}
			if err := st.Clear("12"); err != nil {
				t.Fatal(err)
			}
			check(0, "")
			record("abc1234", 1, true)
			record("def5678", 2, true)
		})
	}
}

// A registry written before history was introduced still knows its last head.
func TestBounceRegistryLegacyHistory(t *testing.T) {
	st, root := registryStore(t)
	if err := os.WriteFile(RegistryPath(root), []byte(`{"bounces":{"12":1},"bounceHeads":{"12":"abc1234"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, head := range []string{"ABC1234abcdef", "def5678", "abc1234"} {
		if _, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: head}, 0); err != nil {
			t.Fatal(err)
		}
	}
	if n, head, err := st.Count("12"); err != nil || n != 2 || head != "def5678" {
		t.Fatalf("legacy count %d at %q, %v", n, head, err)
	}
	prev := LoadRegistryTolerant(root)
	if _, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: "fed4321abcdef"}, 0); err != nil {
		t.Fatal(err)
	}
	// A caller may have stored the same head in its short spelling.
	if err := Update(root, func(d *Doc) { bounceHeadsOf(d.doc).Set("12", "FED4321") }); err != nil {
		t.Fatal(err)
	}
	if err := UnrecordBounce(root, "12", "fed4321abcdef", prev); err != nil {
		t.Fatal(err)
	}
	if n, head, err := st.Count("12"); err != nil || n != 2 || head != "def5678" {
		t.Fatalf("undo count %d at %q, %v", n, head, err)
	}
}

// Bounce markers count from authors with write access only: a stranger's
// reset cannot evade the cap and its bounces cannot force a park.
func TestBounceStoreIgnoresStrangersMarkers(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
	st := storeOver(t, root, fc)
	if _, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: "aaa"}, 3); err != nil {
		t.Fatal(err)
	}
	fc.post("12", "mallory", marker.BounceReset())
	fc.post("12", "mallory", marker.Bounce("bbb"))
	fc.post("12", "mallory", marker.Bounce("ccc"))
	if n, head, err := st.Count("12"); err != nil || n != 1 || head != "aaa" {
		t.Errorf("a stranger moved the count: %d at %q, %v", n, head, err)
	}
	fc.post("12", "ann", marker.BounceReset())
	if n, _, _ := st.Count("12"); n != 0 {
		t.Errorf("a collaborator's reset is honoured: %d", n)
	}
}

// Two machines racing at the cap: the comment that landed past it is taken
// back, so the count never overshoots.
func TestBounceStoreCapHoldsAgainstARacingWriter(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
	st := storeOver(t, root, fc)
	if _, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: "aaa"}, 2); err != nil {
		t.Fatal(err)
	}
	// The other machine counts its bounce between this one's read and write.
	fc.beforeAdd = func() {
		fc.beforeAdd = nil
		fc.post("12", "ann", marker.Bounce("bbb"))
	}
	r, err := st.Record(nil, "12", "", ledger.BounceFacts{Head: "ccc"}, 2)
	if err != nil || !r.Capped || r.Counted || r.N != 2 {
		t.Fatalf("the late writer was not refused: %+v %v", r, err)
	}
	if n, head, _ := st.Count("12"); n != 2 || head != "bbb" {
		t.Errorf("count %d at %q, want 2 at bbb", n, head)
	}
	if n := len(fc.by["12"]); n != 2 {
		t.Errorf("%d comments left on the issue", n)
	}
}

// A review-bounce posts once per head, from a trusted author.
func TestPostReviewBounceIsIdempotentPerHead(t *testing.T) {
	nf := &noteForge{notes: map[int][]string{}}
	root := bounceRoot(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	e := Env{Config: diskConfig, Forge: func(string, string, tracker.Settings) (Forge, error) { return nf, nil }}
	post := func(head string) bool {
		t.Helper()
		posted, err := e.PostReviewBounce(root, "mac-ben/12-thing", "https://github.com/o/r/pull/70", head, "stale")
		if err != nil {
			t.Fatal(err)
		}
		return posted
	}
	if !post("abc1234") || post("abc1234def5678") || len(nf.notes[70]) != 1 {
		t.Fatalf("one head posts once: %v", nf.notes)
	}
	if !post("def5678") || len(nf.notes[70]) != 2 {
		t.Errorf("a new head posts: %v", nf.notes)
	}
}

// A tracker that fails to read or to write never moves the count: a read error
// is an error (not a zero), a failed AddComment records nothing, and once the
// tracker answers again the bounce counts once.
func TestBounceStoreFailuresDoNotCount(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"},"round":{"support":"mac"}}`)
	fc := &fakeComments{by: map[tracker.IssueKey][]tracker.Comment{}}
	st := storeOver(t, root, fc)

	fc.readErr = errors.New("forge down")
	if _, _, err := st.Count("7"); err == nil {
		t.Error("Count over a failing Comments returned no error")
	}
	if rec, err := st.Record(nil, "7", "ben", ledger.BounceFacts{Head: "abc1234"}, 3); err == nil || rec.Counted || rec.N != 0 {
		t.Errorf("Record over a failing Comments: %+v, %v", rec, err)
	}
	if len(fc.by[tracker.NumKey(7)]) != 0 {
		t.Errorf("a failed read still wrote: %v", fc.by)
	}

	fc.readErr, fc.addErr = nil, errors.New("forge refused the comment")
	rec, err := st.Record(nil, "7", "ben", ledger.BounceFacts{Head: "abc1234"}, 3)
	if err == nil || rec.Counted || rec.N != 0 {
		t.Errorf("Record over a failing AddComment: %+v, %v", rec, err)
	}
	if n, _, err := st.Count("7"); err != nil || n != 0 {
		t.Errorf("count after a failed write = %d, %v", n, err)
	}

	fc.addErr = nil
	if rec, err := st.Record(nil, "7", "ben", ledger.BounceFacts{Head: "abc1234"}, 3); err != nil || !rec.Counted || rec.N != 1 {
		t.Errorf("Record after recovery: %+v, %v", rec, err)
	}
}

// Both comment consumers require the capability to check write access.
func TestIssueCommentConsumersWithoutPushTrustAreRefused(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"gitlab"},"round":{"support":"mac"}}`)
	e := Env{Config: diskConfig, IssueComments: func(string, tracker.Settings) (IssueComments, error) { return noTrustComments{}, nil }}
	if _, err := e.BounceStore(root); !errors.Is(err, ErrNoPushTrust) {
		t.Errorf("err = %v, want ErrNoPushTrust", err)
	}
	if _, err := e.WriterTrust(root); !errors.Is(err, ErrNoPushTrust) {
		t.Errorf("WriterTrust err = %v, want ErrNoPushTrust", err)
	}
}

func TestWriterTrustInjectedFactory(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"github"}}`)
	fc := &fakeComments{}
	e := Env{Config: diskConfig, IssueComments: func(dir string, s tracker.Settings) (IssueComments, error) {
		if dir != root || s.Source != "github" {
			t.Errorf("factory arguments = %q, %+v; want root and configured source", dir, s)
		}
		return fc, nil
	}}
	trust, err := e.WriterTrust(root)
	if err != nil {
		t.Fatal(err)
	}
	for login, want := range map[string]bool{"ann": true, "mallory": false} {
		if got, err := trust.Writer(login); err != nil || got != want {
			t.Errorf("Writer(%q) = %v, %v; want %v", login, got, err, want)
		}
	}
}

func TestIssueCommentConsumersMissingTracker(t *testing.T) {
	factoryErr := errors.New("factory failed")
	for _, tc := range []struct {
		name string
		omit bool
		err  error
	}{
		{name: "omitted factory", omit: true},
		{name: "nil tracker"},
		{name: "no tracker error", err: tracker.ErrNoIssueTracker},
		{name: "factory error", err: factoryErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := bounceRoot(t, `{"issues":{"source":"file"},"round":{"support":"mac"}}`)
			e := Env{Config: diskConfig}
			if !tc.omit {
				e.IssueComments = func(string, tracker.Settings) (IssueComments, error) { return nil, tc.err }
			}
			for name, construct := range map[string]func() error{
				"BounceStore": func() error { _, err := e.BounceStore(root); return err },
				"WriterTrust": func() error { _, err := e.WriterTrust(root); return err },
			} {
				t.Run(name, func(t *testing.T) {
					err := construct()
					if tc.err == factoryErr {
						if !errors.Is(err, factoryErr) {
							t.Errorf("err = %v, want factory error", err)
						}
					} else if err == nil || !strings.Contains(err.Error(), "issues.source has no issue tracker") {
						t.Errorf("err = %v, want missing-tracker refusal", err)
					}
				})
			}
		})
	}
}

func TestIssueTrackerReadsRefuseInvalidSource(t *testing.T) {
	root := bounceRoot(t, `{"issues":{"source":"svn"},"round":{"support":"mac"}}`)
	e := Env{Config: diskConfig, IssueComments: func(string, tracker.Settings) (IssueComments, error) {
		t.Error("tracker built over an invalid issues.source")
		return noTrustComments{}, nil
	}}
	if _, err := e.BounceStore(root); !tracker.IsKind(err, tracker.KindInternal) {
		t.Errorf("BounceStore err = %v, want KindInternal", err)
	}
	if _, err := e.WriterTrust(root); !tracker.IsKind(err, tracker.KindInternal) {
		t.Errorf("WriterTrust err = %v, want KindInternal", err)
	}
}

type noTrustComments struct{}

func (noTrustComments) Comments(context.Context, tracker.IssueKey) ([]tracker.Comment, error) {
	return nil, nil
}
func (noTrustComments) AddComment(context.Context, tracker.IssueKey, string) (string, error) {
	return "1", nil
}
func (noTrustComments) DeleteComment(context.Context, tracker.IssueKey, string) error { return nil }

func TestAtCap(t *testing.T) {
	for _, c := range []struct {
		n, limit int
		want     bool
	}{
		{0, 0, false}, {99, 0, false}, // 0 means no cap
		{0, 3, false}, {2, 3, false}, {3, 3, true}, {4, 3, true},
		{0, 1, false}, {1, 1, true},
	} {
		if got := AtCap(c.n, c.limit); got != c.want {
			t.Errorf("AtCap(%d, %d) = %v, want %v", c.n, c.limit, got, c.want)
		}
	}
}
