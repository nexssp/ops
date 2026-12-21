package main

import (
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

func TestNexssopsVersionFromBuildInfo(t *testing.T) {
	tests := []struct {
		name string
		info *debug.BuildInfo
		want string
	}{
		{name: "nil build info", want: "dev"},
		{name: "release module", info: &debug.BuildInfo{Main: debug.Module{Version: "v0.38.0"}}, want: "v0.38.0"},
		{name: "dirty module", info: &debug.BuildInfo{Main: debug.Module{Version: "v0.38.0+dirty"}}, want: "v0.38.0+dirty"},
		{name: "development without vcs", info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, want: "dev"},
		{
			name: "development with clean vcs",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}, Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "2db0d232eee2b2d1b6ed37bfe7c7f11b4c4810a5"},
				{Key: "vcs.modified", Value: "false"},
			}},
			want: "dev+2db0d23",
		},
		{
			name: "development with modified vcs",
			info: &debug.BuildInfo{Main: debug.Module{Version: ""}, Settings: []debug.BuildSetting{
				{Key: "vcs.revision", Value: "2db0d232eee2b2d1b6ed37bfe7c7f11b4c4810a5"},
				{Key: "vcs.modified", Value: "true"},
			}},
			want: "dev+2db0d23.dirty",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := nexssopsVersion(test.info); got != test.want {
				t.Fatalf("nexssopsVersion() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestVersionCommandAliases(t *testing.T) {
	var outputs []string
	for _, argument := range []string{"version", "--version"} {
		t.Run(argument, func(t *testing.T) {
			originalArgs := os.Args
			os.Args = []string{"nexssops", argument}
			t.Cleanup(func() { os.Args = originalArgs })

			output := captureProviderCommandOutput(t, func() error {
				main()
				return nil
			})
			output = strings.TrimSpace(output)
			if !strings.HasPrefix(output, "nexssops ") || len(strings.Fields(output)) < 2 {
				t.Fatalf("version output = %q, want one 'nexssops <version>' line", output)
			}
			if strings.Contains(output, "\n") || strings.Contains(output, "\x1b[") {
				t.Fatalf("version output = %q, want a plain single line", output)
			}
			if !strings.Contains(renderHelp(false), "version|--version") {
				t.Fatal("root help does not list the version command")
			}
			outputs = append(outputs, output)
		})
	}
	if len(outputs) == 2 && outputs[0] != outputs[1] {
		t.Fatalf("version and --version outputs differ: %q vs %q", outputs[0], outputs[1])
	}
}
