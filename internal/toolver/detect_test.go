package toolver

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestDetect(t *testing.T) {
	for _, c := range []struct {
		name, dir string
		want      map[string]string
	}{
		{"npm", "npm", map[string]string{
			"next.js": "15.1.0", "three.js": "0.170.0", "@storybook/react": "8.4.2",
			"typescript": "6.0.3", "vite": "8.1.5", "playwright": "1.48.0",
			"graphql-codegen": "5.0.3", "react": "19.0.0", "node": "20.11",
		}},
		{"ranges", "ranges", map[string]string{"a": "4", "b": "4.1.0", "d": "2.3.4", "e": "1"}},
		{"go", "gomod", map[string]string{"go": "1.23"}},
		{"go without go line", "gonogo", map[string]string{}},
		{"invalid json", "badjson", map[string]string{}},
		{"python and uv", "py", map[string]string{
			"python": "3.12", "streamlit": "1.66.0", "plotly-express": "6.0.0", "plotly": "6.3.1",
		}},
		{"swift package", "swiftpkg", map[string]string{"swift": "6.0"}},
		{"xcodegen highest", "xcodegen", map[string]string{"swift": "6.0"}},
		{"pbxproj highest", "xcode", map[string]string{"swift": "6.0"}},
		{"nearest wins", "umbrella/sub/deep", map[string]string{"next.js": "15.2.0", "react": "18.0.0"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := filepath.Join("testdata", c.dir)
			if c.dir == "umbrella/sub/deep" {
				root = filepath.Join("testdata", "umbrella")
			}
			got := Detect(filepath.Join("testdata", c.dir), root)
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("Detect = %v, want %v", got, c.want)
			}
		})
	}
}

func TestDetectUnreadableAndMissing(t *testing.T) {
	d := t.TempDir()
	// A directory named like a manifest cannot be read as a file.
	for _, name := range []string{"package.json", "go.mod"} {
		if err := os.MkdirAll(filepath.Join(d, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := Detect(d, d); len(got) != 0 {
		t.Errorf("unreadable = %v", got)
	}
	if got := Detect(filepath.Join(d, "nope"), d); len(got) != 0 {
		t.Errorf("missing cwd = %v", got)
	}
}

func TestDetectGoDirectiveComment(t *testing.T) {
	for _, c := range []struct {
		name, directive, ending, want string
	}{
		{"minor", "go 1.22", "\n", "1.22"},
		{"patch", "go 1.22.3", "\n", "1.22.3"},
		{"whitespace", "go\t1.22.3\t ", "\n", "1.22.3"},
		{"crlf", "go 1.22.3", "\r\n", "1.22.3"},
	} {
		for _, suffix := range []string{"", " // minimum version", "//", "\t// minimum // version"} {
			t.Run(c.name+suffix, func(t *testing.T) {
				root := t.TempDir()
				write(t, root, "go.mod", "module example.com/project\n\n"+c.directive+suffix+c.ending+"require example.com/dep v1.0.0\n")
				if got := Detect(root, root); !reflect.DeepEqual(got, map[string]string{"go": c.want}) {
					t.Errorf("Detect = %v, want go:%s", got, c.want)
				}
			})
		}
	}
}

func TestDetectGoMalformedDirective(t *testing.T) {
	for _, directive := range []string{
		"", "go", "go // missing version", "go 1", "go 1.22rc1",
		"go 1.22.3.4", "go 1.22 extra // comment", "go 1.22 / comment",
		"// go 1.22", "toolchain go1.22.3",
	} {
		t.Run(directive, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "go.mod", "module example.com/project\n\n"+directive+"\n")
			if got := Detect(root, root); len(got) != 0 {
				t.Errorf("Detect = %v, want no versions", got)
			}
		})
	}
}

func TestDetectGoNearestDirective(t *testing.T) {
	for _, suffix := range []string{"", " // minimum version"} {
		t.Run("nearest"+suffix, func(t *testing.T) {
			root := t.TempDir()
			write(t, root, "go.mod", "module example.com/ancestor\n\ngo 1.20\n")
			sub := filepath.Join(root, "sub")
			write(t, sub, "go.mod", "module example.com/nearer\n\ngo 1.22"+suffix+"\n")
			deep := filepath.Join(sub, "deep")
			if err := os.MkdirAll(deep, 0o755); err != nil {
				t.Fatal(err)
			}
			if got := Detect(deep, root); !reflect.DeepEqual(got, map[string]string{"go": "1.22"}) {
				t.Errorf("Detect = %v, want nearer go:1.22", got)
			}
		})
	}
}
