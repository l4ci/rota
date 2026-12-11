package ledger

import (
	"cmp"
	"encoding/json"
	"errors"
	"time"

	"github.com/l4ci/rota/internal/jsonx"
)

// VerificationSuite measures one configured command, including any retry. A
// writer sets every field; a nil one on a read row is unknown, never zero.
type VerificationSuite struct {
	Command     string   `json:"command"`
	WallSeconds *float64 `json:"wallSeconds"`
	ExitCode    *int     `json:"exitCode"`
}

// VerificationRow is the detail of a verification row as read back; see
// VerificationDetail for the writer.
type VerificationRow struct {
	Tier        string
	WallSeconds *float64
	Suites      []VerificationSuite
}

// Verification reads a verification row. The error reports a value of the wrong
// type; the row still holds everything that could be read, so each caller
// chooses how strict to be.
func (e Entry) Verification() (VerificationRow, error) {
	var r VerificationRow
	if e.Detail == nil {
		return r, nil
	}
	// Suites are read one by one, so a bad one does not hide the others.
	var list []json.RawMessage
	err := cmp.Or(field(e.Detail, keyTier, &r.Tier), field(e.Detail, keyWall, &r.WallSeconds), field(e.Detail, keySuites, &list))
	for _, raw := range list {
		var s VerificationSuite
		err = cmp.Or(err, json.Unmarshal(raw, &s))
		r.Suites = append(r.Suites, s)
	}
	return r, err
}

// field reads o[key] into dst; an absent key leaves dst alone.
func field(o *jsonx.Object, key string, dst any) error {
	v, ok := o.Get(key)
	if !ok {
		return nil
	}
	return retype(v, dst)
}

// retype reads a decoded value into dst with encoding/json's type rules.
func retype(v, dst any) error {
	b, err := jsonx.MarshalCompact(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// DecodeEntry reads one ledger line strictly: a line that is not an object, a
// field of the wrong type, a missing kind or a missing time is an error. Only
// the fields a strict reader needs are filled: TS, Kind, PR and Detail.
func DecodeEntry(line []byte) (Entry, error) {
	v, err := jsonx.Decode(line)
	if err != nil {
		return Entry{}, err
	}
	o, ok := v.(*jsonx.Object)
	if !ok {
		return Entry{}, errors.New("not a JSON object")
	}
	var e Entry
	var ts time.Time
	if err := cmp.Or(field(o, "kind", &e.Kind), field(o, "ts", &ts), field(o, "pr", &e.PR)); err != nil {
		return Entry{}, err
	}
	if e.Kind == "" || ts.IsZero() {
		return Entry{}, errors.New("incomplete ledger event")
	}
	e.TS = ts
	if d, present := o.Get("detail"); present {
		var ok bool
		e.Detail, ok = d.(*jsonx.Object)
		if !ok {
			return Entry{}, errors.New("detail is not a JSON object")
		}
	}
	return e, nil
}
