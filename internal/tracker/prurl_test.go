package tracker

import (
	"slices"
	"testing"
)

func TestParsePRURL(t *testing.T) {
	for _, c := range []struct {
		in   string
		want PRRef
		ok   bool
	}{
		{"https://github.com/o/r/pull/9", PRRef{"github", "o/r", 9}, true},
		{"https://github.com/o/r/pull/9/files", PRRef{"github", "o/r", 9}, true},
		{"https://github.com/o/r/pull/9/", PRRef{"github", "o/r", 9}, true},
		{"https://gitlab.com/g/s/r/-/merge_requests/3", PRRef{"gitlab", "g/s/r", 3}, true},
		{"https://code.corp.example/g/r/-/merge_requests/12", PRRef{"gitlab", "g/r", 12}, true},
		{"https://git.corp.example/g/r/merge_requests/4", PRRef{"gitlab", "g/r", 4}, true},
		{"https://git.corp.example/g/r/pull/5", PRRef{"github", "g/r", 5}, true},
		{"http://ghe.corp.example/o/r/pull/6?x=1", PRRef{"github", "o/r", 6}, true},
		{"https://x/pull/7", PRRef{"github", "", 7}, true},
		{"", PRRef{}, false},
		{"12", PRRef{}, false},
		{"#12", PRRef{}, false},
		{"omar/58-x", PRRef{}, false},
		{"https://github.com/o/r", PRRef{}, false},
		{"https://github.com/o/r/pull/", PRRef{}, false},
		{"https://github.com/o/r/pull/abc", PRRef{}, false},
		{"https://github.com/o/r/pull/9abc", PRRef{}, false},
		{"git@github.com:o/r.git", PRRef{}, false},
		{"ftp://github.com/o/r/pull/9", PRRef{}, false},
	} {
		got, ok := ParsePRURL(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ParsePRURL(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestPRRefNumber(t *testing.T) {
	for _, c := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"77", "77", true},
		{"  77 ", "77", true},
		{"#77", "77", true},
		{"!77", "77", true},
		{"77/", "77", true},
		{"#77/", "77", true},
		{"!77/", "77", true},
		{"##77", "", false},
		{"!!77", "", false},
		{"#!77", "", false},
		{"+77", "", false},
		{"-77", "", false},
		{"007", "007", true},
		{"HTTPS://GitHub.com/o/r/PULL/77", "77", true},
		{"https://github.com/o/r/pull/77", "77", true},
		{"https://github.com/o/r/pull/77/files", "77", true},
		{"https://gitlab.com/g/r/-/merge_requests/77", "77", true},
		{"https://gitlab.com/g/r/-/merge_requests/77?x=1", "77", true},
		{"", "", false},
		{"#", "", false},
		{"abc", "", false},
		{"7a", "", false},
		{"omar/58-x", "", false},
		{"https://github.com/o/r/pull/", "", false},
		{"https://github.com/o/r/issues/77", "", false},
		{"12/foo", "", false},
		{"12?x", "", false},
		{"#12#x", "", false},
		{"x/pull/12", "", false},
		{"github.com/o/r/pull/12", "", false},
		{"ftp://h/o/r/pull/12", "", false},
		{"#https://github.com/o/r/pull/12", "", false},
	} {
		got, ok := PRRefNumber(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("PRRefNumber(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestPRNumbersIn(t *testing.T) {
	const text = "#1 !2 PR 3 MR 4 PR #5 mr !6 https://h/o/r/pull/7 https://h/g/r/-/merge_requests/8#note_9 #0 step 10"
	for provider, want := range map[string][]int{
		"github": {1, 3, 4, 5, 6, 7, 8},
		"gitlab": {2, 3, 4, 5, 6, 7, 8},
		"":       {1, 2, 3, 4, 5, 6, 7, 8},
	} {
		if got := PRNumbersIn(text, provider); !slices.Equal(got, want) {
			t.Errorf("PRNumbersIn(%q) = %v, want %v", provider, got, want)
		}
	}
}

func TestPRNumber(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"77", 77, true},
		{"!77", 77, true},
		{"#77/", 77, true},
		{"007", 7, true},
		{"https://github.com/o/r/pull/77", 77, true},
		{"0", 0, false},
		{"https://github.com/o/r/pull/0", 0, false},
		{"omar/58", 0, false},
		{"", 0, false},
		{"99999999999999999999", 0, false},
	} {
		got, ok := PRNumber(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("PRNumber(%q) = %d, %v; want %d, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
