package main

import "runtime/debug"

// version comes from the git tag. The build sets it: -ldflags="-X main.version=$(git describe --tags --always --dirty)".
var version string

// appVersion returns the build version. Without -ldflags it is the one Go itself recorded in the binary
// from git data, and if that is missing too, dev.
func appVersion() string {
	bi, _ := debug.ReadBuildInfo()
	return pickVersion(version, bi)
}

func pickVersion(v string, bi *debug.BuildInfo) string {
	if v != "" {
		return v
	}
	if bi != nil && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}
