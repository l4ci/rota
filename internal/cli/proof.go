package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/plan"
	"github.com/l4ci/rota/internal/proof"
	"github.com/l4ci/rota/internal/rotatree"
	"github.com/l4ci/rota/internal/worker"
)

// Glue for the proof group and plan uncertain, which read items through
// internal/backlog. Both run on whichever store the backend gives them.

func proofCommands() []*Command {
	return []*Command{
		{Name: "proof", Summary: "verification proof rows on items", Subs: []*Command{
			{Name: "add", Fence: fenceAllowed, Summary: "append a proof row", Verb: proofAdd},
			{Name: "record", Fence: fenceAllowed, Summary: "run a command and record it as a proof row", Verb: proofRecord},
			{Name: "show", Fence: fenceAllowed, Summary: "list an item's proof rows", Verb: proofShow},
		}},
	}
}

func proofAdd(fs *flag.FlagSet) RunFunc {
	check := fs.String("check", "", "what was checked")
	result := fs.String("result", "", "PASS or FAIL")
	evidence := fs.String("evidence", "", "path or text proving it")
	sha := fs.String("sha", "", "commit the check ran against (default: HEAD)")
	return func(c *Ctx, args []string) (Result, error) {
		id, err := oneArg(args, "item ID")
		if err != nil {
			return Result{}, err
		}
		if strings.TrimSpace(*check) == "" || strings.TrimSpace(*evidence) == "" {
			return Result{}, Usage("--check and --evidence are required")
		}
		if *result != "PASS" && *result != "FAIL" {
			return Result{}, Usage("--result must be exactly PASS or FAIL")
		}
		root, st, w, err := openProof(c, id)
		if err != nil {
			return Result{}, err
		}
		dir := root
		if strings.TrimSpace(*sha) == "" { // a given sha needs no checkout
			if dir, err = proofDir(c, root, w.ID); err != nil {
				return Result{}, err
			}
		}
		row, changed, err := proof.Add(st, id, c.deps().Today(), proof.AddOpts{Check: *check, Result: *result, Evidence: *evidence, Sha: proofSha(c, dir, *sha)})
		if err != nil {
			return failAny(err)
		}
		d := typedData(w.ID, w.Type, nil)
		d.Set("check", row.Check)
		d.Set("result", row.Result)
		d.Set("sha", row.Sha)
		d.Set("evidence", row.Evidence)
		d.Set("changed", changed)
		return Result{Data: d, Text: w.ID}, nil
	}
}

// proofRecord is `rota proof record <ID> [--base <ref>] -- <cmd>...`: it runs
// the command itself, so the row's check, result and evidence are measured,
// not typed.
func proofRecord(fs *flag.FlagSet) RunFunc {
	base := fs.String("base", "", "ref {files} is diffed against (default: the base branch)")
	return func(c *Ctx, args []string) (Result, error) {
		if c.dashAt != 1 {
			return Result{}, Usage("usage: rota proof record <ID> -- <command> [<arg>...]").
				WithHint("the command goes after --, e.g. rota proof record B07 -- go test ./...")
		}
		if len(args) < 2 || strings.TrimSpace(strings.Join(args[1:], "")) == "" {
			return Result{}, Usage("missing <command> after --")
		}
		id, cmdArgs := args[0], args[1:]
		root, st, w, err := openProof(c, id)
		if err != nil {
			return Result{}, err
		}
		// Resolve the item before running anything: an unknown one exits 3
		// without the command having run.
		if err := st.Update(id, func(content string) (string, bool, error) { return content, false, nil }); err != nil {
			return failAny(err)
		}
		dir, err := proofDir(c, root, w.ID)
		if err != nil {
			return Result{}, err
		}
		expanded, err := expandFiles(c, dir, *base, cmdArgs)
		if err != nil {
			return Result{}, err
		}
		command := expanded[0]
		ctx, stop := c.workerContext()
		defer stop()
		run, err := runProofCommand(c, ctx, root, dir, command, "proof record")
		if err != nil {
			return Result{}, err
		}
		return finishProofRecord(c, ctx, root, st, w, command, run)
	}
}

// finishProofRecord saves the measured run as a proof row and builds the
// verb's answer. The command has already run, so a failed save must not lose
// its outcome.
func finishProofRecord(c *Ctx, ctx context.Context, root string, st proof.Store, w *who, command string, run proofRun) (Result, error) {
	code := run.code
	result := "PASS"
	if code != 0 {
		result = "FAIL"
	}
	// Keep the bytes hashed in the row for either outcome. Logging is best
	// effort: losing a log must not lose or change the measured proof.
	logPath, logErr := writeProofLog(c, ctx, root, run.out)
	if logErr != nil {
		c.Warn("no log written: %v", logErr)
	} else {
		fmt.Fprintf(c.Stderr, "proof record: log: %s\n", logPath)
	}
	row, changed, err := proof.Add(st, w.ID, c.deps().Today(), proof.AddOpts{Check: command, Result: result, Evidence: run.evidence(), Sha: proofSha(c, run.cwd, "")})
	if err != nil {
		// The command already ran: say how it ended so it is not rerun blind.
		msg := fmt.Sprintf("%s ran (%s, exit %d) but its proof row was not saved: %v", command, result, code, err)
		d := typedData(w.ID, w.Type, nil)
		d.Set("check", command)
		d.Set("result", result)
		d.Set("exitCode", code)
		d.Set("saved", false)
		text := ""
		if logPath != "" {
			d.Set("log", logPath)
			d.Set("logPath", logPath)
			msg += "; log: " + logPath
			text = "log: " + logPath
		}
		return Result{Data: d, Text: text}, Unavailable("%s", msg)
	}
	d := typedData(w.ID, w.Type, nil)
	d.Set("check", row.Check)
	d.Set("result", row.Result)
	d.Set("sha", row.Sha)
	d.Set("evidence", row.Evidence)
	d.Set("exitCode", code)
	d.Set("niced", run.niced)
	d.Set("changed", changed)
	d.Set("cwd", run.cwd)
	if logPath != "" {
		d.Set("log", logPath)
	}
	text := row.Result + ": " + row.Check + "\ncwd: " + run.cwd
	if code != 0 {
		if logPath != "" {
			d.Set("logPath", logPath)
			text += "\nlog: " + logPath
		}
		d.Set("outputTail", run.tail())
		if t := run.tail(); t != "" {
			text += "\n" + t
		}
		return Result{Data: d, Text: text}, Failed("%s (exit %d)", command, code)
	}
	return Result{Data: d, Text: text}, nil
}

func proofShow(fs *flag.FlagSet) RunFunc {
	count := fs.Bool("count", false, "text mode: print only the number of rows")
	return func(c *Ctx, args []string) (Result, error) {
		id, err := oneArg(args, "item ID")
		if err != nil {
			return Result{}, err
		}
		_, st, w, err := openProof(c, id)
		if err != nil {
			return Result{}, err
		}
		rows, lines, err := proof.Show(st, id)
		if err != nil {
			return failAny(err)
		}
		return proofResult(w.ID, w.Type, rows, lines, *count), nil
	}
}

// proofResult is proof show's answer: the rows as JSON, or their lines (the
// count alone with --count) as text.
func proofResult(id, typ string, rows []proof.Row, lines []string, countOnly bool) Result {
	out := make([]any, len(rows))
	for i, r := range rows {
		o := jsonx.NewObject()
		o.Set("date", r.Date)
		o.Set("check", r.Check)
		o.Set("result", r.Result)
		o.Set("sha", r.Sha)
		o.Set("evidence", r.Evidence)
		out[i] = o
	}
	d := typedData(id, typ, nil)
	d.Set("count", len(rows))
	d.Set("rows", out)
	text := strings.Join(lines, "\n")
	if countOnly {
		text = strconv.Itoa(len(rows))
	}
	return Result{Data: d, Text: text}
}

func runPlanUncertain(c *Ctx, args []string) (Result, error) {
	id, err := oneArg(args, "item ID")
	if err != nil {
		return Result{}, err
	}
	src, err := openItems(c, id)
	if err != nil {
		return failAny(err)
	}
	itemID, typ, reasons, err := plan.Uncertain(src, id)
	if err != nil {
		return failAny(err)
	}
	return uncertainResult(itemID, typ, reasons)
}

func uncertainResult(id, typ string, reasons []string) (Result, error) {
	rs := make([]any, len(reasons))
	for i, r := range reasons {
		rs[i] = r
	}
	d := jsonx.NewObject()
	d.Set("id", id)
	d.Set("type", typ)
	d.Set("uncertain", len(reasons) > 0)
	d.Set("reasons", rs)
	if len(reasons) == 0 {
		return Result{Data: d}, Failed("%s is certain", id)
	}
	return Result{Data: d, Text: strings.Join(reasons, "\n")}, nil
}

// proofRun is one measured proof command: what it printed, how it ended and
// whether it ran at lowered priority.
type proofRun struct {
	out      string
	cwd      string
	code     int
	niced    bool
	targeted bool
}

// writeProofLog saves a command's full output under the project temp
// root and returns the path.
func writeProofLog(c *Ctx, ctx context.Context, root, out string) (string, error) {
	dir, ok, err := rotatree.TempRootVia(ctx, c.deps().workerEnvFor(ctx).Git, root)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("no project temp root")
	}
	f, err := os.CreateTemp(dir, "proof-record-*.log")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(out); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// outputTailLines caps the failing-proof output tail.
const outputTailLines = 20

// tail is the last outputTailLines lines of what the command printed, trimmed.
func (r proofRun) tail() string {
	lines := strings.Split(strings.TrimRight(r.out, "\n"), "\n")
	if len(lines) > outputTailLines {
		lines = lines[len(lines)-outputTailLines:]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// evidence is the proof row's evidence: the exit code and an output hash, then
// the marks (niced, targeted) of how the command ran, so the row says so.
func (r proofRun) evidence() string {
	ev := fmt.Sprintf("exit=%d output-sha256=%x", r.code, sha256.Sum256([]byte(r.out)))
	if r.niced {
		ev += " niced=true"
	}
	if r.targeted {
		ev += " targeted=true"
	}
	return ev
}

// runProofCommand runs a worker's proof command in dir holding a test slot, at
// lowered priority (nice -n 10, ionice -c3 when present) so the orchestrator's
// gate wins the scheduler. The command's descendants inherit the priority, and
// ROTA_TEST_LOCK_HELD keeps a `rota test run` inside it from queueing behind
// the slot its parent holds. The slot is dir's repository's: root, an umbrella's,
// may have none.
func runProofCommand(c *Ctx, ctx context.Context, root, dir, command, verb string) (proofRun, error) {
	run := proofRun{cwd: dir}
	wrapped, niced := worker.NiceCommand(command, c.deps().lookPath())
	run.niced = niced
	err := withTestLock(c, ctx, dir, c.deps().workerEnv().GateConfig(root), verb, func() error {
		env := workerEnvCtx(c, ctx)
		if env.Shell == nil { // a test's fake shell stays
			environ, err := systemTmpEnviron(ctx, c, root, os.Environ())
			if err != nil {
				return err
			}
			env.Shell = worker.IsolatedShell(environ)
		}
		run.out, run.code = env.RunShell(ctx, dir, "export "+testLockHeldEnv+"=1; "+wrapped)
		return nil
	})
	return run, err
}
