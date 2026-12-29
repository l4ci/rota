package cli

import (
	"flag"
	"fmt"
	"strings"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
	"github.com/l4ci/rota/internal/strutil"
	"github.com/l4ci/rota/internal/worker"
)

// roundWait is `rota round wait`; the loop is worker.Env.Wait. It wakes a slot
// the way `rota worker poll` would classify it, and records the slot it returns.
func roundWait(fs *flag.FlagSet) RunFunc {
	timeout := fs.Float64("timeout", 0, "seconds to wait before giving up; 0 waits indefinitely")
	settle := fs.Float64("settle", 5, "seconds between the two pane captures of one classification")
	lines := fs.Int("lines", 60, "pane lines to classify")
	return func(c *Ctx, args []string) (Result, error) {
		if *timeout < 0 {
			return Result{}, Usage("--timeout must not be negative")
		}
		if *settle < 0 {
			return Result{}, Usage("--settle must not be negative")
		}
		root, err := c.Root()
		if err != nil {
			return Result{}, err
		}
		ctx, stop := c.workerContext()
		defer stop()
		res, err := workerEnvCtx(c, ctx).Wait(ctx, root, worker.WaitOpts{
			Slots:             args,
			Timeout:           secs(*timeout),
			Settle:            secs(*settle),
			Lines:             *lines,
			UnverifiableAfter: unverifiableAfter(c, root),
		})
		if err != nil {
			return Result{}, err
		}
		d := jsonx.NewObject()
		nudges := readyTrainNudges(c, root, "")
		if rows := trainNudgeData(nudges); rows != nil {
			d.Set("trainNudge", rows)
		}
		if res.TimedOut {
			rows := make([]any, 0, len(res.Slots))
			var text []string
			for _, r := range res.Slots {
				o := jsonx.NewObject()
				o.Set("name", r.Name)
				o.Set("state", strings.ToLower(r.State))
				rows = append(rows, o)
				text = append(text, fmt.Sprintf("%s\t%s", r.Name, strings.ToLower(r.State)))
			}
			d.Set("timedOut", true)
			d.Set("waited", res.Waited.Seconds())
			d.Set("slots", rows)
			msg := waitTimeoutMessage(res.Waited, len(rows))
			text = append(append(text, trainNudgeLines(nudges)...), msg)
			return Result{Data: d, Text: strings.Join(text, "\n")}, Failed("%s", msg)
		}
		state := strings.ToLower(res.State)
		d.Set("slot", res.Slot)
		d.Set("state", state)
		d.Set("evidence", res.Evidence)
		d.Set("source", res.Source)
		d.Set("waited", res.Waited.Seconds())
		text := fmt.Sprintf("%s\t%s\t%s", res.Slot, state, slotEvidenceText(res.Evidence))
		if res.Note != "" {
			d.Set("note", res.Note)
			text += "\t(" + slotEvidenceText(res.Note) + ")"
		}
		lines := []string{text}
		if n := assignNudgeFor(c, root, res.Slot); n != nil {
			d.Set("assignNudge", n.data())
			lines = append(lines, n.Text())
		}
		return Result{Data: d, Text: strings.Join(append(lines, trainNudgeLines(nudges)...), "\n")}, nil
	}
}

func waitTimeoutMessage(waited time.Duration, slots int) string {
	elapsed := fmt.Sprintf("%.0fs", waited.Seconds())
	if waited > 0 && waited < time.Second {
		elapsed = max(time.Millisecond, waited.Round(time.Millisecond)).String()
	}
	if slots == 0 {
		return "timed out after " + elapsed + " before the first poll completed"
	}
	return "timed out after " + elapsed + ", showing the last complete poll"
}

// unverifiableAfter is how long a slot may stay unverifiable before a wait
// reports it: round.stallMinutes, the same patience as for a stalled slot (0
// turns it off).
func unverifiableAfter(c *Ctx, root string) time.Duration {
	set, ok := c.deps().tolerantRoundSettings(root)
	if !ok {
		return 0
	}
	return time.Duration(set.StallMinutes) * time.Minute
}

// slotEvidenceText keeps human output on one safe line without losing text.
// JSON retains the worker's original evidence.
func slotEvidenceText(text string) string { return strutil.Sanitize(text, false) }
