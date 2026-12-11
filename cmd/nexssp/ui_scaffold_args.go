package main

import "strings"

// uiScaffoldSDKArgs preserves the legacy full-SDK generation by default. An
// explicit API surface manifest selects API-only generation, which is safer
// when an application deliberately exposes only a subset of its Flow routes.
func uiScaffoldSDKArgs(args []string) []string {
	apiMode := false
	for _, arg := range args {
		if arg == "--api-manifest" || strings.HasPrefix(arg, "--api-manifest=") {
			apiMode = true
			break
		}
	}
	if !apiMode {
		return append([]string(nil), args...)
	}
	return append([]string{"api"}, args...)
}
