package hook

import "strings"

// hidden reports whether a word's text is unknown until the shell runs.
func hidden(w string, lost bool) bool { return lost || strings.ContainsAny(w, "$`") }

// guardCall is the walk's view of a program invocation. Rules retain the words'
// loss markers and the wrapper scope when they consume a prefix of the call.
type guardCall struct {
	program      string
	args         []string
	lost         []bool
	scope        scope
	prefixHidden bool // an unreadable parent verb selected this invocation
}

func (c guardCall) hidden(i int) bool {
	return hidden(c.args[i], c.loss(i))
}

func (c guardCall) loss(i int) bool {
	return i < len(c.lost) && c.lost[i]
}

func (c guardCall) hiddenFrom(i int) bool {
	for ; i < len(c.args); i++ {
		if c.hidden(i) {
			return true
		}
	}
	return false
}

func (c guardCall) after(i int) guardCall {
	c.args = c.args[i:]
	c.lost = c.lost[min(i, len(c.lost)):]
	return c
}

func (g *guard) unreadableCall(c guardCall) {
	if c.scope.probe {
		return
	}
	if c.scope.supplier != "" {
		g.deny("guard cannot read the %s arguments supplied by %s; run the command plainly", c.program, c.scope.supplier)
	} else {
		g.deny("guard cannot read the %s command positions built by expansions; run the command plainly", c.program)
	}
}
