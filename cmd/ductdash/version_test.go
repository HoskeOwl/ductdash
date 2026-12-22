package main

import (
	"runtime/debug"
	"testing"
)

func TestPickVersion(t *testing.T) {
	info := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, tc := range []struct {
		name, ldflags string
		bi            *debug.BuildInfo
		want          string
	}{
		{"из -ldflags", "v1.2.3", info("v1.0.0"), "v1.2.3"},
		{"из данных сборки", "", info("v1.0.0"), "v1.0.0"},
		{"сборка без git", "", info("(devel)"), "dev"},
		{"пустая версия модуля", "", info(""), "dev"},
		{"нет данных сборки", "", nil, "dev"},
	} {
		if got := pickVersion(tc.ldflags, tc.bi); got != tc.want {
			t.Errorf("%s: %q, нужно %q", tc.name, got, tc.want)
		}
	}
}
