package main

import (
	"os"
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

func TestCheckCommandIsDocumentedReadinessAlias(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"nexssops", "check", "--help"}
	defer func() { os.Args = originalArgs }()

	output := captureProviderCommandOutput(t, func() error {
		main()
		return nil
	})
	if !strings.Contains(output, "Usage: nexssops check") || !strings.Contains(output, "Show declared project readiness checks") {
		t.Fatalf("check help output = %q, want readiness usage", output)
	}
	if !strings.Contains(renderHelp(false), "status|check") {
		t.Fatal("root help does not list check as a status alias")
	}
}

func TestHelpColorAndPlainModes(t *testing.T) {
	tests := []struct {
		name        string
		isTerminal  bool
		noColor     bool
		termType    string
		platform    string
		windowsANSI bool
		wantColor   bool
	}{
		{name: "color on TTY", isTerminal: true, termType: "xterm-256color", platform: "linux", wantColor: true},
		{name: "NO_COLOR on TTY", isTerminal: true, noColor: true, termType: "xterm-256color", platform: "linux"},
		{name: "redirected output", termType: "xterm-256color", platform: "linux"},
		{name: "dumb terminal", isTerminal: true, termType: "dumb", platform: "linux"},
		{name: "Windows console without known ANSI support", isTerminal: true, platform: "windows"},
		{name: "Windows Terminal", isTerminal: true, platform: "windows", windowsANSI: true, wantColor: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			color := shouldColorizeHelp(test.isTerminal, test.noColor, test.termType, test.platform, test.windowsANSI)
			if color != test.wantColor {
				t.Fatalf("shouldColorizeHelp() = %v, want %v", color, test.wantColor)
			}
			output := renderHelp(color)
			if test.wantColor {
				if !strings.Contains(output, "\x1b[90mnexssops\x1b[0m  Operations CLI") {
					t.Fatalf("colored help is missing muted brand styling: %q", output[:min(len(output), 180)])
				}
				if !strings.Contains(output, "\x1b[36mui:init [--force]\x1b[0m") || !strings.Contains(output, "\x1b[35mbackend [flags] [root...]\x1b[0m") {
					t.Fatal("colored help should distinguish command names with separate colors")
				}
				return
			}
			if strings.Contains(output, "\x1b[") {
				t.Fatal("plain help unexpectedly contains ANSI escape sequences")
			}
			if !strings.Contains(output, "nexssops  Operations CLI") || !strings.Contains(output, "--force / -f") {
				t.Fatal("plain help should retain readable brand and options")
			}
			if !strings.Contains(output, "nexssops  Operations CLI\n\nUSAGE") || !strings.Contains(output, "nexssops help\n\nCOMMANDS\n\nPROJECT SETUP") {
				t.Fatal("plain help should separate the usage and grouped command sections")
			}
			for lineNumber, line := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
				if len(line) > 80 {
					t.Errorf("plain help line %d is %d columns wide; want at most 80", lineNumber+1, len(line))
				}
			}
		})
	}
}

func TestWindowsANSITerminalDetection(t *testing.T) {
	for _, test := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{name: "Windows Terminal", env: map[string]string{"WT_SESSION": "session"}, want: true},
		{name: "VS Code terminal", env: map[string]string{"TERM_PROGRAM": "vscode"}, want: true},
		{name: "ConEmu", env: map[string]string{"ConEmuANSI": "ON"}, want: true},
		{name: "legacy console", env: map[string]string{}, want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := windowsANSIAvailable(func(key string) string { return test.env[key] })
			if got != test.want {
				t.Fatalf("windowsANSIAvailable() = %v, want %v", got, test.want)
			}
		})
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
		{name: "root command grouping", run: printHelp, want: "CODE GENERATION & ANALYSIS"},
		{name: "root SDK command", run: printHelp, want: "sdk api [apiDir]"},
		{name: "root SDK option layout", run: printHelp, want: "--force / -f"},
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
			if (test.name == "root command grouping" || test.name == "root SDK command" || test.name == "root SDK option layout") && strings.Contains(output, "\x1b[") {
				t.Fatalf("redirected help output unexpectedly contains ANSI escapes: %q", output)
			}
		})
	}
}
