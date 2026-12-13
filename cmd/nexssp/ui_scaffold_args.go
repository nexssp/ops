package main

import "strings"

// uiScaffoldSDKArgs preserves the legacy full-SDK generation by default. An
// explicit API surface manifest selects API-only generation, which is safer
// when an application deliberately exposes only a subset of its Flow routes.
func uiScaffoldSDKArgs(args []string) []string {
	apiMode := false
	apiFacade := false
	for _, arg := range args {
		if arg == "--api-manifest" || strings.HasPrefix(arg, "--api-manifest=") {
			apiMode = true
		}
		if arg == "--api-facade" || strings.HasPrefix(arg, "--api-facade=") {
			apiFacade = true
		}
	}
	if !apiMode {
		return append([]string(nil), args...)
	}
	result := append([]string{"api"}, args...)
	if !apiFacade {
		result = append(result, "--api-facade", "ui/src/lib/api.ts")
	}
	return result
}
