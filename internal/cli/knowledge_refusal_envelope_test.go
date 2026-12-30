package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/extknowledge"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/knowledge"
)

// Every exit-4 refusal of the knowledge verbs carries the contract's data
// (blockedBy, changed false) and a message without the sentinel prefix, in the
// project store and in the external one.
func TestKnowledgeRefusalEnvelope(t *testing.T) {
	type tc struct {
		name, stdin, blockedBy, notInMsg string
		args                             []string
		external                         bool
	}
	add := func(topic, title string, extra ...string) []string {
		return append([]string{"knowledge", "add", "--topic", topic, "--title", title, "--body-file", "-"}, extra...)
	}
	cases := []tc{
		{name: "bad title", stdin: "body", blockedBy: "invalid", notInMsg: "invalid bullet text", args: add("Architecture", "a*b")},
		{name: "bad date", stdin: "body", blockedBy: "invalid", notInMsg: "invalid bullet text", args: add("Architecture", "Fine", "--date", "2026-13-45")},
		{name: "multi-line body", stdin: "one\n\ntwo", blockedBy: "invalid", notInMsg: "invalid bullet text", args: add("Architecture", "Fine")},
		{name: "external bad title", stdin: "body", blockedBy: "invalid", notInMsg: "invalid bullet text", args: add("Go", "a*b", "--external"), external: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var project string
			if c.external {
				project, _, _ = extFixture(t, "")
			} else {
				project = knProject(t, false)
			}
			o := knNew(t, project, c.stdin, append(c.args, "--json")...)
			if o.rc != ExitRefused {
				t.Fatalf("rc = %d, want %d: %+v", o.rc, ExitRefused, o)
			}
			var env struct {
				Data  map[string]any `json:"data"`
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(o.stdout), &env); err != nil {
				t.Fatalf("envelope: %v\n%s\n%s", err, o.stdout, o.stderr)
			}
			if env.Data["blockedBy"] != c.blockedBy || env.Data["changed"] != false {
				t.Errorf("data = %v, want blockedBy %q and changed false", env.Data, c.blockedBy)
			}
			if strings.Contains(env.Error.Message, c.notInMsg) {
				t.Errorf("message keeps the sentinel prefix: %q", env.Error.Message)
			}
		})
	}
}

// One row per exit-4 sentinel: both store paths turn it into the same refusal
// data and a prefix-free message.
func TestKnowledgeFailCoversEveryExit4Sentinel(t *testing.T) {
	for _, tc := range []struct {
		sentinel error
		blocked  string
		clone    bool
	}{
		{knowledge.ErrInvalid, "invalid", false},
		{knowledge.ErrExists, "exists", false},
		{knowledge.ErrMultiMatch, "ambiguous", false},
		{knowledge.ErrAliasCollision, "alias-collision", false},
		{knowledge.ErrLinkedWorktree, "worktree", false},
		{extknowledge.ErrBusy, "busy", true},
		{extknowledge.ErrDirty, "dirty", true},
		{extknowledge.ErrDiverged, "diverged", true},
		{extknowledge.ErrIdentity, "identity", true},
	} {
		fails := map[string]func(error) (Result, error){"project": knFail, "external": extFail}
		switch tc.sentinel {
		case knowledge.ErrAliasCollision, knowledge.ErrLinkedWorktree:
			delete(fails, "external") // project-only: the external store never raises it
		case extknowledge.ErrBusy, extknowledge.ErrDirty, extknowledge.ErrDiverged, extknowledge.ErrIdentity:
			delete(fails, "project") // clone-only: the project store has no clone
		}
		for name, fail := range fails {
			t.Run(tc.blocked+"/"+name, func(t *testing.T) {
				res, err := fail(fmt.Errorf("%w: detail", tc.sentinel))
				var e *Error
				if !errors.As(err, &e) || e.Exit != ExitRefused {
					t.Fatalf("err = %v, want exit %d", err, ExitRefused)
				}
				d, ok := res.Data.(*jsonx.Object)
				if !ok {
					t.Fatalf("data = %v, want refusal data", res.Data)
				}
				by, _ := d.Get("blockedBy")
				changed, _ := d.Get("changed")
				if by != tc.blocked || changed != false {
					t.Errorf("blockedBy = %v, changed = %v, want %q, false", by, changed, tc.blocked)
				}
				// The clone sentinels keep their text: it names what is wrong with the clone.
				if want := "detail"; e.Error() != want && !(tc.clone && strings.HasSuffix(e.Error(), want)) {
					t.Errorf("message = %q, want the prefix trimmed", e.Error())
				}
			})
		}
	}
}
