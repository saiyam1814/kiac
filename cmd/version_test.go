package cmd

import (
	"runtime/debug"
	"testing"
)

func TestVersionFromBuildInfo(t *testing.T) {
	for _, tc := range []struct {
		label string
		info  *debug.BuildInfo
		want  string
	}{
		{"module install", &debug.BuildInfo{Main: debug.Module{Version: "v0.13.0"}}, "v0.13.0"},
		{"development checkout", &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, "(devel)"},
		{"no main version", &debug.BuildInfo{}, "(devel)"},
		{"no build info", nil, "(devel)"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			if got := versionFromBuildInfo(tc.info); got != tc.want {
				t.Errorf("version = %q, want %q", got, tc.want)
			}
		})
	}
}
