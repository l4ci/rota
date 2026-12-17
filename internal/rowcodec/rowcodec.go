// Package rowcodec is the one codec for a five-field " · " bullet row: the
// separator and the join and split of the fields. Proof rows and acceptance
// marks share it; each keeps its own row rules (prefix, padding, ordering).
// Pure: no I/O.
package rowcodec

import "strings"

// Sep separates the fields of a row.
const Sep = " · "

// Fields is the number of fields in a row.
const Fields = 5

// Format is the "- " bullet line for f.
func Format(f [Fields]string) string {
	return "- " + strings.Join(f[:], Sep)
}

// Split cuts line, after an optional "- " bullet, into at most Fields fields.
// The last field keeps any further separators. A short line gives fewer fields:
// the caller pads or drops.
func Split(line string) []string {
	return strings.SplitN(strings.TrimPrefix(line, "- "), Sep, Fields)
}
