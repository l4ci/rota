package cli

import (
	"bytes"
	"flag"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/worker"
)

// knownDrops are the verbs that today lose their result data on an exit-5
// failure on purpose or by history. Do not add a verb to silence the tripwire:
// set Error.KeepData if its data matters. An entry never covers refusal data
// (BlockData or blockedBy).
var knownDrops = map[string]bool{
	"rota connect test":        true,
	"rota labels sync":         true,
	"rota layout split":        true,
	"rota layout tabs":         true,
	"rota review probe":        true,
	"rota round escalate send": true,
	"rota round review-relay":  true,
	"rota worker dispatch":     true, // unresolved Core delivery
}

// silentDrop says an exit-5 failure lost data nobody decided to lose.
func silentDrop(path string, data any, e *Error) bool {
	if _, refusal := e.Data.(worker.BlockData); refusal {
		return true
	}
	o, _ := data.(*jsonx.Object)
	if data == nil || (o == nil && fmt.Sprintf("%v", data) == "<nil>") {
		return false
	}
	if o != nil {
		if _, blocked := o.Get("blockedBy"); blocked {
			return true
		}
	}
	return !knownDrops[path]
}

var drops struct {
	sync.Mutex
	list []string
}

// recordDrop is testDeps' Deps.DroppedData; TestMain fails on what it holds.
func recordDrop(path string, data any, e *Error) {
	if !silentDrop(path, data, e) {
		return
	}
	drops.Lock()
	defer drops.Unlock()
	drops.list = append(drops.list, fmt.Sprintf("%s: %s", path, e.Message))
}

func droppedReport() string {
	drops.Lock()
	defer drops.Unlock()
	return strings.Join(drops.list, "\n")
}

// A verb that fails with exit 5 and data but no KeepData is reported to the
// tripwire testDeps installs, instead of losing the data unnoticed.
func TestExit5DataWithoutKeepDataIsCaught(t *testing.T) {
	blocked := worker.BlockData{BlockedBy: blockedby.Host}
	plain := func() *jsonx.Object { return jsonx.Obj("slot", "w1") }
	for _, tc := range []struct {
		name, verb string
		data       *jsonx.Object
		err        Error
		caught     bool
	}{
		{"result data", "new", plain(), Error{Exit: ExitUnavailable}, true},
		{"BlockData only", "new", nil, Error{Exit: ExitUnavailable, Data: blocked}, true},
		{"kept", "new", plain(), Error{Exit: ExitUnavailable, Data: blocked, KeepData: true}, false},
		{"kept on exit 4", "new", plain(), Error{Exit: ExitRefused, Data: blocked}, false},
		{"no data", "new", nil, Error{Exit: ExitUnavailable}, false},
		{"known drop", "worker dispatch", plain(), Error{Exit: ExitUnavailable}, false},
		{"known verb, new BlockData", "worker dispatch", plain(), Error{Exit: ExitUnavailable, Data: blocked}, true},
		{"known verb, new blockedBy", "worker dispatch", jsonx.Obj("blockedBy", blockedby.Host), Error{Exit: ExitUnavailable}, true},
	} {
		words := strings.Fields(tc.verb)
		leaf := &Command{Name: words[len(words)-1], Fence: fenceAllowed, Verb: func(*flag.FlagSet) RunFunc {
			return func(*Ctx, []string) (Result, error) {
				res := Result{}
				if tc.data != nil {
					res.Data = tc.data
				}
				e := tc.err
				e.Message = "failed"
				return res, &e
			}
		}}
		root := &Command{Name: "rota", Subs: []*Command{leaf}}
		if len(words) == 2 {
			root.Subs = []*Command{{Name: words[0], Subs: []*Command{leaf}}}
		}
		var got bool
		deps := testDeps()
		deps.DroppedData = func(path string, data any, e *Error) { got = silentDrop(path, data, e) }
		var out, errb bytes.Buffer
		run(root, deps, append([]string{"--json"}, words...), strings.NewReader(""), &out, &errb)
		if got != tc.caught {
			t.Errorf("%s: caught=%v, want %v (%s)", tc.name, got, tc.caught, out.String())
		}
	}
}

// A BlockData that names no blocker leaves reset's own default in place.
func TestResetBlockDataWithoutBlockedByKeepsSlotHoldsWork(t *testing.T) {
	for name, tc := range map[string]struct {
		bd   worker.BlockData
		want string
	}{
		"unnamed": {worker.BlockData{}, blockedby.SlotHoldsWork},
		"named":   {worker.BlockData{BlockedBy: blockedby.State}, blockedby.State},
	} {
		d := resetData(worker.ResetResult{Slot: "w1"})
		e := &Error{Exit: ExitRefused, Message: "refused", Data: tc.bd}
		addResetBlock(d, e)
		got := jsonx.Str(foldBlockData(d, e.Data).(*jsonx.Object), "blockedBy")
		if got != tc.want {
			t.Errorf("%s: blockedBy=%q, want %q", name, got, tc.want)
		}
	}
}
