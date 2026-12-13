package itembody

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTryIt(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		want    []TryStep
		wantOK  bool
		wantErr string
	}{
		{name: "no section", body: "## Summary\nx\n"},
		{name: "empty section", body: "## Try it\n\nnothing to run yet\n", want: nil, wantOK: true},
		{
			name:   "example before actual section",
			body:   "Example:\n\n```markdown\n## Try it\n- echo EXAMPLE\n```\n\n## Try it\n- echo REAL\n",
			want:   []TryStep{{Run: "echo REAL", Line: 9}},
			wantOK: true,
		},
		{
			name: "only a fenced example",
			body: "~~~markdown\n## Try it\n- echo EXAMPLE\n~~~\n",
		},
		{
			name:   "literal commands and expectations within actual section",
			body:   "## Try it\n   ```sh\nexpect:\n- echo EXAMPLE\n   ```\n- echo REAL\n~~~sh\n- echo EXAMPLE\nexpect: EXAMPLE\n~~~\n  - expect: REAL\n* `echo NEXT`\n",
			want:   []TryStep{{Run: "echo REAL", Expect: []string{"REAL"}, Line: 6}, {Run: "echo NEXT", Line: 12}},
			wantOK: true,
		},
		{
			name:   "shorter and other marker cannot close long fence",
			body:   "## Try it\n````sh\n```\n~~~\n- echo EXAMPLE\n```` trailing text\nexpect:\n`````\n- echo REAL\n",
			want:   []TryStep{{Run: "echo REAL", Line: 9}},
			wantOK: true,
		},
		{
			name:   "unclosed fence after real command",
			body:   "## Try it\n- echo REAL\n~~~sh\n- echo EXAMPLE\nexpect:\n## Try it\n- echo ALSO_EXAMPLE\n",
			want:   []TryStep{{Run: "echo REAL", Line: 2}},
			wantOK: true,
		},
		{
			name: "unclosed fence before heading",
			body: "```markdown\n## Try it\n- echo EXAMPLE\n",
		},
		{
			name:    "actual orphaned expect after literal step",
			body:    "## Try it\n```sh\n- echo EXAMPLE\n```\nexpect: REAL\n",
			wantOK:  true,
			wantErr: "line 5: expect: comes before any step",
		},
		{
			name:    "actual empty expect after literal block",
			body:    "## Try it\n- echo REAL\n~~~sh\nexpect: EXAMPLE\n~~~\nexpect:\n",
			wantOK:  true,
			wantErr: "line 6: expect: has no text",
		},
		{
			name: "steps with expects",
			body: "## Summary\nx\n\n## Try it\n\nRun these:\n\n- `rota item show 7 --json`\n  expect: \"tryIt\"\n  expect: `run`\n- make demo\n\n## Out of scope\n- y\n",
			want: []TryStep{
				{Run: "rota item show 7 --json", Expect: []string{`"tryIt"`, "run"}, Line: 8},
				{Run: "make demo", Line: 11},
			},
			wantOK: true,
		},
		{
			name:   "nested bullet expect and any heading level",
			body:   "### TRY IT\n* `echo hi`\n  - expect: hi\n",
			want:   []TryStep{{Run: "echo hi", Expect: []string{"hi"}, Line: 2}},
			wantOK: true,
		},
		{
			name:    "expect before any step",
			body:    "## Try it\nexpect: hi\n- echo hi\n",
			wantOK:  true,
			wantErr: "line 2: expect: comes before any step",
		},
		{
			name:    "empty expect",
			body:    "## Try it\n- echo hi\n  expect:\n",
			wantOK:  true,
			wantErr: "line 3: expect: has no text",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok, err := ParseTryIt(tc.body)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("steps = %#v, want %#v", got, tc.want)
			}
		})
	}
}
