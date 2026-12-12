package main

import "testing"

func TestParseProjectCommandArgs(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		projectDir string
		help       bool
		wantErr    bool
	}{
		{name: "no project uses current folder", args: nil},
		{name: "separate project value", args: []string{"--project", "./service"}, projectDir: "./service"},
		{name: "equals project value", args: []string{"--project=./service"}, projectDir: "./service"},
		{name: "help", args: []string{"--help"}, help: true},
		{name: "help with project", args: []string{"--project", "./service", "-h"}, projectDir: "./service", help: true},
		{name: "missing path", args: []string{"--project"}, wantErr: true},
		{name: "empty equals path", args: []string{"--project="}, wantErr: true},
		{name: "duplicate project", args: []string{"--project", "one", "--project=two"}, wantErr: true},
		{name: "unknown flag", args: []string{"--force"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options, err := parseProjectCommandArgs(test.args)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseProjectCommandArgs() error = %v, wantErr %t", err, test.wantErr)
			}
			if err != nil {
				return
			}
			if options.ProjectDir != test.projectDir || options.Help != test.help {
				t.Fatalf("options = %+v, want projectDir %q help %t", options, test.projectDir, test.help)
			}
		})
	}
}
