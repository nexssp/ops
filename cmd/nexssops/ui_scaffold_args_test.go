package main

import (
	"reflect"
	"testing"
)

func TestUIScaffoldSDKArgsPreservesFullSDKByDefault(t *testing.T) {
	input := []string{"--force", "--scan", "."}
	want := []string{"--force", "--scan", "."}
	if got := uiScaffoldSDKArgs(input); !reflect.DeepEqual(got, want) {
		t.Fatalf("uiScaffoldSDKArgs() = %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(input, want) {
		t.Fatalf("uiScaffoldSDKArgs() mutated input: %#v", input)
	}
}

func TestUIScaffoldSDKArgsSelectsAPIOnlyForManifest(t *testing.T) {
	for _, input := range [][]string{
		{"--api-manifest", "api.json", "--scan", "."},
		{"--api-manifest=api.json", "--force"},
	} {
		got := uiScaffoldSDKArgs(input)
		if len(got) == 0 || got[0] != "api" {
			t.Fatalf("uiScaffoldSDKArgs(%#v) = %#v, want API mode", input, got)
		}
		if !reflect.DeepEqual(got[:len(input)+1], append([]string{"api"}, input...)) {
			t.Fatalf("uiScaffoldSDKArgs(%#v) = %#v, want forwarded options", input, got)
		}
		if !reflect.DeepEqual(got[len(input)+1:], []string{"--api-facade", "ui/src/lib/api.ts"}) {
			t.Fatalf("uiScaffoldSDKArgs(%#v) facade = %#v, want scaffold API facade", input, got[len(input)+1:])
		}
	}

	input := []string{"--api-manifest=api.json", "--api-facade", "ui/src/lib/api.ts"}
	if got := uiScaffoldSDKArgs(input); !reflect.DeepEqual(got, append([]string{"api"}, input...)) {
		t.Fatalf("uiScaffoldSDKArgs() duplicated an explicit API facade: %#v", got)
	}
}
