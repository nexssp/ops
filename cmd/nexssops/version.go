package main

import (
	"fmt"
	"io"
	"runtime/debug"
	"strings"
)

// nexssopsVersion returns the module version embedded by the Go toolchain.
// Release installs report a canonical tag such as v0.38.0. Source builds that
// do not carry a module version fall back to a short VCS revision.
func nexssopsVersion(info *debug.BuildInfo) string {
	if info == nil {
		return "dev"
	}
	if version := strings.TrimSpace(info.Main.Version); version != "" && version != "(devel)" {
		return version
	}
	var revision string
	var modified bool
	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = strings.TrimSpace(setting.Value)
		case "vcs.modified":
			modified = strings.EqualFold(setting.Value, "true")
		}
	}
	if revision == "" {
		return "dev"
	}
	if len(revision) > 7 {
		revision = revision[:7]
	}
	if modified {
		return "dev+" + revision + ".dirty"
	}
	return "dev+" + revision
}

func printVersion(w io.Writer) {
	info, _ := debug.ReadBuildInfo()
	fmt.Fprintf(w, "nexssops %s\n", nexssopsVersion(info))
}
