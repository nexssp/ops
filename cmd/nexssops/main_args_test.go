package main

import (
	"strings"
	"testing"
)

func TestParseScanArgsExcludePipelines(t *testing.T) {
	opts := parseScanArgs([]string{"--exclude-pipeline", "chaos_retry_probe", "--exclude-pipeline=pipeline.experimental"}, true)
	if len(opts.ExcludePipelines) != 2 || opts.ExcludePipelines[0] != "chaos_retry_probe" || opts.ExcludePipelines[1] != "pipeline.experimental" {
		t.Fatalf("unexpected exclusions: %#v", opts.ExcludePipelines)
	}
}

func TestParseScanArgsAPIOnly(t *testing.T) {
	if opts := parseScanArgs([]string{"--api-only"}, true); !opts.APIOnly {
		t.Fatal("--api-only was not recorded for the SDK command")
	}
	if opts := parseScanArgs([]string{"--api-only"}, false); opts.APIOnly || opts.ParseError == "" {
		t.Fatalf("--api-only should be rejected outside the SDK command: %+v", opts)
	}
}

func TestParseScanArgsHelpAndInvalidOptions(t *testing.T) {
	for _, help := range []string{"--help", "-h"} {
		opts := parseScanArgs([]string{help}, true)
		if !opts.Help {
			t.Errorf("parseScanArgs(%q).Help = false", help)
		}
	}
	for _, args := range [][]string{
		{"--unknown"},
		{"--scan"},
		{"--scan="},
		{"--exclude-pipeline"},
		{"--exclude-pipeline="},
	} {
		opts := parseScanArgs(args, true)
		if opts.ParseError == "" {
			t.Errorf("parseScanArgs(%#v).ParseError is empty", args)
		}
	}
}

func TestScanCommandHelpPrintsUsage(t *testing.T) {
	tests := []struct {
		name string
		run  func()
		want string
	}{
		{name: "sdk", run: func() { handleSDKGen([]string{"--help"}) }, want: "Usage: nexssops sdk"},
		{name: "actions", run: func() { handleActionsList([]string{"--help"}, false) }, want: "Usage: nexssops actions"},
		{name: "analyze", run: func() { handleAnalyze([]string{"--help"}) }, want: "Usage: nexssops analyze"},
		{name: "root command layout", run: printHelp, want: "\n  nexssops sdk api [apiDir] [--scan <dir>...]\n    Generate API modules; optional surface/contract manifest/facade"},
		{name: "root SDK option layout", run: printHelp, want: "\n  --force / -f\n    Bypass regular diagnostics and overwrite write-once files."},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := captureProviderCommandOutput(t, func() error {
				test.run()
				return nil
			})
			if !strings.Contains(output, test.want) {
				t.Fatalf("help output = %q, want %q", output, test.want)
			}
		})
	}
}
