// Package version says which build of hoist runs: set by the release build
// through -ldflags, else read from the module's build info (go install).
package version

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
)

// Set by the release build (.goreleaser.yaml):
//
//	-X github.com/rasalas/hoist/internal/version.version=0.1.0
//	-X github.com/rasalas/hoist/internal/version.commit=<sha>
//	-X github.com/rasalas/hoist/internal/version.date=<RFC 3339>
var version, commit, date string

// Dev is the version of a build that is neither a release nor a tagged
// module (go build, go run, go install from a checkout).
const Dev = "(devel)"

// Info describes the running build.
type Info struct {
	Version string // "0.1.0" without the v, or Dev
	Commit  string
	Date    string
	// Release is set for a build from a release (ldflags), not from source.
	Release bool
	// Modified marks a build from a working tree with uncommitted changes.
	Modified bool
}

// Get returns the running build's information.
func Get() Info {
	if version != "" {
		return Info{Version: strings.TrimPrefix(version, "v"), Commit: commit, Date: date, Release: true}
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return Info{Version: Dev}
	}
	return fromBuildInfo(bi)
}

func fromBuildInfo(bi *debug.BuildInfo) Info {
	i := Info{Version: Dev}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		i.Version = strings.TrimPrefix(v, "v")
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			i.Commit = s.Value
		case "vcs.time":
			i.Date = s.Value
		case "vcs.modified":
			i.Modified = s.Value == "true"
		}
	}
	return i
}

// Short is the version as hoist records it in markers and backups.
func (i Info) Short() string { return i.Version }

// String is what hoist version prints.
func (i Info) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "hoist %s\n", i.Version)
	if i.Commit != "" {
		c := i.Commit
		if i.Modified {
			c += " (modified)"
		}
		fmt.Fprintf(&b, "commit  %s\n", c)
	}
	if i.Date != "" {
		fmt.Fprintf(&b, "built   %s\n", i.Date)
	}
	fmt.Fprintf(&b, "go      %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return b.String()
}
