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
		if len(got) != len(input)+1 {
			t.Fatalf("uiScaffoldSDKArgs(%#v) = %#v, want forwarded options", input, got)
		}
	}
}
