package fsio

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// AppendJSONL appends v as one JSON line to path, creating the file (0o600)
// and its directory (0o700) as needed. The line goes out in one O_APPEND
// write, so concurrent processes interleave whole lines, never characters.
// A file whose last line lacks a newline gets one in the same write; with no
// lock, two writers can both add it, leaving a blank line that readers skip.
// The logs it serves are per-developer and gitignored, hence the private modes.
func AppendJSONL(path string, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	data, werr := frameLine(f, line)
	if werr == nil {
		_, werr = f.Write(data)
	}
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// errRejected marks a row ReadJSONL's valid refused.
var errRejected = errors.New("row rejected")

// ReadJSONL returns the rows of a JSONL file in order and how many non-blank
// lines it skipped. A line that does not decode into T, or that valid (when
// non-nil) rejects, is torn (a crashed append) and counted instead of read, so
// one torn line loses one row. A missing file is empty. Line length is
// unbounded.
func ReadJSONL[T any](path string, valid func(*T) bool) (rows []T, skipped int, err error) {
	skipped, err = ReadLines(path, Lenient, func(l []byte) error {
		var r T
		if err := json.Unmarshal(l, &r); err != nil {
			return err
		}
		if valid != nil && !valid(&r) {
			return errRejected
		}
		rows = append(rows, r)
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	return rows, skipped, nil
}
