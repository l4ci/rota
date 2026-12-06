package fsio

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"time"
	"unicode/utf8"

	"github.com/l4ci/rota/internal/jsonx"
)

// WriteJSONAtomic writes v as json.dumps(v, indent=2) plus a newline.
func WriteJSONAtomic(path string, v any) error {
	data, err := jsonx.Marshal(v)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, append(data, '\n'))
}

// ErrNotLanded is wrapped by the error a verified write returns when the file
// read back is not what was written.
var ErrNotLanded = errors.New("write did not land")

// writeJSONVerified is WriteJSONAtomic plus a re-read: a success exit with
// nothing (or something else) on disk is an error, not a success (#579).
func writeJSONVerified(path string, v any) error {
	data, err := jsonx.Marshal(v)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := WriteFileAtomic(path, data); err != nil {
		return err
	}
	got, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("%w: %s unreadable after writing: %v", ErrNotLanded, path, err)
	}
	if !bytes.Equal(got, data) {
		return fmt.Errorf("%w: %s differs from what was written", ErrNotLanded, path)
	}
	return nil
}

// UpdateJSON is a locked read-modify-write: it loads path (def when missing
// or corrupt), lets mutate return the new value, and writes it atomically.
func UpdateJSON(path string, def any, mutate func(any) (any, error)) error {
	return updateJSON(path, def, LockTimeout, mutate)
}

// UpdateJSONStrict is UpdateJSON for a file whose loss is destructive: a file
// that exists but does not parse is an error, where UpdateJSON would start
// from def and overwrite it. A missing file still starts from def. The write
// is re-read before it counts as done.
func UpdateJSONStrict(path string, def any, mutate func(any) (any, error)) error {
	return updateStrict(path, def, false, mutate)
}

// UpdateJSONStrictBlank is UpdateJSONStrict, except that a blank file also
// starts from def: it holds nothing to lose.
func UpdateJSONStrictBlank(path string, def any, mutate func(any) (any, error)) error {
	return updateStrict(path, def, true, mutate)
}

// CheckJSONStrictBlank is the error UpdateJSONStrictBlank would refuse path
// with before mutating, for a verb that writes something else first.
func CheckJSONStrictBlank(path string) error {
	_, err := readStrict(path, nil, true)
	return err
}

// ReadJSONStrictBlank decodes path the way UpdateJSONStrictBlank reads it: def
// when the file is missing or blank, ErrUnreadable when it cannot be read or
// does not parse. It never writes.
func ReadJSONStrictBlank(path string, def any) (any, error) {
	return readStrict(path, def, true)
}

// ReadJSONStrictBlankAs is ReadJSONStrictBlank with one value for a missing
// file and another for a blank one, in a single read.
func ReadJSONStrictBlankAs(path string, missing, blank any) (any, error) {
	return readStrictAs(path, missing, blank, true)
}

func updateStrict(path string, def any, blank bool, mutate func(any) (any, error)) error {
	return Locked(path, LockTimeout, func() error {
		cur, err := readStrict(path, def, blank)
		if err != nil {
			return err
		}
		v, err := mutate(cur)
		if err != nil {
			return err
		}
		return writeJSONVerified(path, v)
	})
}

// readStrict decodes path: def when it is missing (or blank, when blank says
// so), ErrUnreadable when it cannot be read, is not valid UTF-8 or does not parse.
func readStrict(path string, def any, blank bool) (any, error) {
	return readStrictAs(path, def, def, blank)
}

// readStrictAs is readStrict with a separate value for a blank file.
func readStrictAs(path string, missing, blankDef any, blank bool) (any, error) {
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return missing, nil
	case err != nil:
		return nil, fmt.Errorf("%w: %s: %w", ErrUnreadable, path, err)
	case blank && len(bytes.TrimSpace(raw)) == 0:
		return blankDef, nil
	}
	if !utf8.Valid(raw) {
		return nil, fmt.Errorf("%w: %s is not valid UTF-8; fix or remove it, rota will not overwrite it", ErrUnreadable, path)
	}
	v, err := jsonx.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("%w: %s does not parse (%v); fix or remove it, rota will not overwrite it", ErrUnreadable, path, err)
	}
	return v, nil
}

// updateJSON is UpdateJSON with an explicit lock budget, so a test can give a
// heavily contended lock more time than production allows.
func updateJSON(path string, def any, timeout time.Duration, mutate func(any) (any, error)) error {
	return Locked(path, timeout, func() error {
		v, err := mutate(LoadJSON(path, def))
		if err != nil {
			return err
		}
		return writeJSONVerified(path, v)
	})
}
