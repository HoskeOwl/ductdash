package main

import "runtime/debug"

// version — версия из git-тега. Её задаёт сборка: -ldflags="-X main.version=$(git describe --tags --always --dirty)".
var version string

// appVersion возвращает версию сборки. Без -ldflags берётся та, что Go сам записал в бинарник
// по данным git, а если и её нет — dev.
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
