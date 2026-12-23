// Package version reports which Forest release a binary was built from.
package version

import (
	"runtime/debug"
	"strings"
)

// Release is the semantic version this source tree is being developed as.
const Release = "0.1.0"

// Version can be stamped at build time via:
//
//	go build -ldflags "-X github.com/nuulabhq/goforest/version.Version=v0.1.0"
var Version = ""

// Commit is optionally stamped at build time.
var Commit = ""

// String returns the running binary version with a leading "v".
func String() string {
	if v := strings.TrimSpace(Version); v != "" {
		return withV(v)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return withV(v)
		}
	}
	return "v" + Release + "-dev"
}

// Info holds version and build metadata.
type Info struct {
	Version   string `json:"version"`
	Release   string `json:"release"`
	GoVersion string `json:"go_version,omitempty"`
	Commit    string `json:"commit,omitempty"`
	Modified  bool   `json:"modified,omitempty"`
}

// Get returns the running binary's version and build info.
func Get() Info {
	in := Info{Version: String(), Release: Release, Commit: Commit}
	if info, ok := debug.ReadBuildInfo(); ok {
		in.GoVersion = info.GoVersion
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				if in.Commit == "" {
					in.Commit = s.Value
				}
			case "vcs.modified":
				in.Modified = s.Value == "true"
			}
		}
	}
	return in
}

func withV(v string) string {
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}
