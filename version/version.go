// Package version reports which Forest release a binary was built from.
package version

import (
	"runtime/debug"
	"strings"
)

// Release is the published version used by local development starters.
const Release = "0.6.0"

// Development identifies the working tree separately from its default starter dependency.
const Development = "v0.6.0-dev"

// Version can be stamped at build time via:
//
//	go build -ldflags "-X github.com/nuulabhq/goforest/version.Version=v0.6.0"
var Version = ""

// Commit is optionally stamped at build time.
var Commit = ""

// String returns the running binary version with a leading "v".
func String() string {
	if v := strings.TrimSpace(Version); v != "" {
		return withV(v)
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; info.Main.Path == "github.com/nuulabhq/goforest" && v != "" && v != "(devel)" {
			return withV(v)
		}
	}
	return Development
}

// Dependency is the version number for new modules. Stable CLI binaries
// generate starters at the same release. A development build uses the last
// published version unless the developer selects a local replacement.
func Dependency() string {
	v := strings.TrimPrefix(String(), "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return Release
	}
	for _, part := range parts {
		if part == "" || len(part) > 1 && part[0] == '0' || strings.Trim(part, "0123456789") != "" {
			return Release
		}
	}
	return v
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
	in := Info{Version: String(), Release: Dependency(), Commit: Commit}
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
