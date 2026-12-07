package cli

import (
	"bytes"
	"flag"
	"reflect"
	"strings"
	"testing"

	"github.com/l4ci/rota/internal/blockedby"
	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/roundcfg"
)

func TestEveryVerbDeclaresFenceClass(t *testing.T) {
	root := Tree()
	for _, verb := range VerbPaths(root) {
		path := "rota " + verb
		if fenceAt(root, path) == roundcfg.FenceUnclassified {
			t.Errorf("%s: declare a support-fence class on its Command", path)
		}
	}
}

// A group's policy reaches a verb added under it, and a verb's own wins; the
// fence class is the exception and is never inherited.
func TestGatesInheritDownTheTree(t *testing.T) {
	root := &Command{Name: "rota", Subs: []*Command{
		{Name: "grp", Fence: fenceRefused, Gates: Gates{LegacyExempt: true, RoundKeys: RoundKeysRefuse}, Subs: []*Command{
			{Name: "a", Verb: noFlags(nil)},
			{Name: "b", Verb: noFlags(nil), Fence: fenceAllowed, Gates: Gates{RoundKeys: RoundKeysQuiet}},
		}},
	}}
	if g := gatesAt(root, "rota grp a"); !g.LegacyExempt || g.RoundKeys != RoundKeysRefuse || fenceAt(root, "rota grp a") != roundcfg.FenceUnclassified {
		t.Errorf("a = %+v", g)
	}
	if g := gatesAt(root, "rota grp b"); !g.LegacyExempt || g.RoundKeys != RoundKeysQuiet || fenceAt(root, "rota grp b") != roundcfg.FenceAllowed {
		t.Errorf("b = %+v", g)
	}
}

// Every Gates field is folded by merge; a field added to the struct and not
// folded fails here instead of being dropped.
func TestGatesMergeCoversEveryField(t *testing.T) {
	typ := reflect.TypeOf(Gates{})
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		var parent Gates
		pf := reflect.ValueOf(&parent).Elem().Field(i)
		switch pf.Kind() {
		case reflect.Bool:
			pf.SetBool(true)
		case reflect.Uint8:
			pf.SetUint(uint64(RoundKeysRefuse))
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			pf.SetInt(1)
		default:
			t.Fatalf("Gates.%s has kind %s: teach this test to set it", f.Name, pf.Kind())
		}
		got := reflect.ValueOf(parent.merge(Gates{})).Field(i)
		if got.IsZero() {
			t.Errorf("Gates.%s: merge drops it: fold it in merge", f.Name)
		}
	}
	// A verb's own non-default RoundKeys beats the group's; the default does not.
	if g := (Gates{RoundKeys: RoundKeysRefuse}).merge(Gates{RoundKeys: RoundKeysQuiet}); g.RoundKeys != RoundKeysQuiet {
		t.Errorf("child RoundKeys lost: %+v", g)
	}
}

// gatesAt is the gate policy of the verb at path, found the way the dispatcher
// finds it: the nodes from the root down.
func gatesAt(root *Command, path string) Gates {
	return gatesFor(chainAt(root, path))
}

// fenceAt is the Fence the dispatcher hands the fence gate for path: the
// verb's own, never a group's.
func fenceAt(root *Command, path string) roundcfg.FenceClass {
	chain := chainAt(root, path)
	return chain[len(chain)-1].Fence
}

func chainAt(root *Command, path string) []*Command {
	chain := []*Command{root}
	for _, w := range strings.Fields(path)[1:] {
		chain = append(chain, chain[len(chain)-1].sub(w))
	}
	return chain
}

// failWith keeps a verb's result data on exit 5 only when the returned error
// says so (Error.KeepData); no verb path and no data key is compared.
func TestFailWithKeepsExit5DataOnlyWhenTheErrorSaysSo(t *testing.T) {
	var keep bool
	verb := &Command{Name: "assign", Verb: func(*flag.FlagSet) RunFunc {
		return func(*Ctx, []string) (Result, error) {
			d := jsonx.NewObject()
			d.Set("blockedBy", blockedby.Dispatch)
			return Result{Data: d}, &Error{Exit: ExitUnavailable, Message: "dispatch failed", KeepData: keep}
		}
	}, Fence: fenceAllowed}
	root := &Command{Name: "rota", Subs: []*Command{{Name: "round", Subs: []*Command{verb}}}}
	for _, tc := range []struct {
		keep bool
		name string
	}{{true, "assign"}, {true, "renamed"}, {false, "assign"}} {
		keep, verb.Name = tc.keep, tc.name
		var out, errb bytes.Buffer
		deps := testDeps()
		deps.DroppedData = nil // keep=false drops data on purpose
		code := run(root, deps, []string{"--json", "round", tc.name}, strings.NewReader(""), &out, &errb)
		if got := strings.Contains(out.String(), `"blockedBy"`); code != ExitUnavailable || got != tc.keep {
			t.Errorf("keep=%v %s: exit %d, stdout %q", tc.keep, tc.name, code, out.String())
		}
	}
}
