package harness

import (
	"path/filepath"
	"strings"
)

// IsSessionProcess recognizes a worker session by its command basename or
// an element of its executable path or argv[0]. Native agents may rename
// their comm to a version while their executable still names the harness.
// Callers must supply only executable identity here, never open-file paths:
// a process using a project directory named after a harness is not a session.
func IsSessionProcess(comm, exe, argv0 string) bool {
	if _, ok := ForBinary(filepath.Base(comm)); ok {
		return true
	}
	for _, path := range []string{exe, argv0} {
		for _, element := range strings.Split(path, "/") {
			if _, ok := ForBinary(element); ok {
				return true
			}
		}
	}
	return false
}
