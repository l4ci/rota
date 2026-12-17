package config

import (
	"reflect"
	"testing"
)

func TestStringList(t *testing.T) {
	cases := []struct {
		name    string
		in      any
		want    []string
		wantErr string
	}{
		{"trims and drops blanks", []any{" a ", "", "  ", "b"}, []string{"a", "b"}, ""},
		{"empty list", []any{}, nil, ""},
		{"not a list", "a", nil, "k must be a list of strings"},
		{"nil value", nil, nil, "k must be a list of strings"},
		{"bad entry keeps earlier entries", []any{" a ", 3, "b"}, []string{"a"}, "k must be a list of strings"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := StringList("k", c.in)
			if (err == nil) != (c.wantErr == "") || (err != nil && err.Error() != c.wantErr) {
				t.Fatalf("err = %v, want %q", err, c.wantErr)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %#v, want %#v", got, c.want)
			}
		})
	}
}
