// Package version reports the rota build: release builds get Version, Commit
// and Date through -ldflags -X; `go install <module>@<version>` falls back to
// the module version in the embedded build info. A build in a checkout is "dev",
// with Commit and Date from the VCS stamp.
package version

import (
	"reflect"
	"runtime"
	"runtime/debug"

	"github.com/l4ci/rota/internal/strutil"
)

// Set at link time: -X github.com/l4ci/rota/internal/version.Version=5.0.0
var (
	Version = ""
	Commit  = ""
	Date    = ""
)

// Symbol is the -ldflags -X target for one of the link-time variables above
// ("Version", "Commit" or "Date"). It is the single definition: the package path
// comes from the compiler, so moving the package cannot leave a stale copy here,
// and TestLDFlagsSpellingsMatch fails on any script or config that still
// spells an old one.
func Symbol(name string) string {
	return reflect.TypeOf(Info{}).PkgPath() + "." + name
}

// Info is what `rota version` prints.
type Info struct {
	Version   string
	Commit    string
	Date      string
	GoVersion string
}

// Get resolves the build info, preferring link-time values.
func Get() Info {
	return resolve(Version, Commit, Date, readBuildInfo())
}

func readBuildInfo() *debug.BuildInfo {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return nil
	}
	return bi
}

func resolve(ver, commit, date string, bi *debug.BuildInfo) Info {
	info := Info{Version: ver, Commit: commit, Date: date, GoVersion: runtime.Version()}
	if bi != nil {
		checkout := false // only a build in a checkout has a VCS stamp
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				checkout = true
				if info.Commit == "" {
					info.Commit = s.Value
				}
			case "vcs.time":
				if info.Date == "" {
					info.Date = s.Value
				}
			}
		}
		if v := bi.Main.Version; info.Version == "" && !checkout && v != "" && v != "(devel)" {
			info.Version = trimV(v)
		}
	}
	if info.Version == "" {
		info.Version = "dev"
	}
	info.Commit = strutil.ShortSHA(info.Commit)
	return info
}

func trimV(v string) string {
	if len(v) > 1 && v[0] == 'v' {
		return v[1:]
	}
	return v
}
