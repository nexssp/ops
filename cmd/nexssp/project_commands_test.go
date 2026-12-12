package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexssp/ops/project"
)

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

func TestHandleProjectDevHelpAndUnknownAction(t *testing.T) {
	if err := handleProjectDev([]string{"--help"}); err != nil {
		t.Fatalf("default dev help error = %v", err)
	}
	if err := handleProjectDev([]string{"setup", "--project", "./service", "--help"}); err != nil {
		t.Fatalf("dev setup help error = %v", err)
	}
	if err := handleProjectDev([]string{"restart"}); err == nil || !strings.Contains(err.Error(), "action must be setup or start") {
		t.Fatalf("unknown dev action error = %v", err)
	}
}

func TestNativeMenuProjectRejectsGenericLifecycleCommandWithGuidance(t *testing.T) {
	projectDir := t.TempDir()
	manifest := `project:
  name: native-sample
ops:
  version: 1
  native_menu:
    run: ["powershell.exe", "-File", "ops.ps1"]
`
	if err := os.WriteFile(filepath.Join(projectDir, "_nexss.yml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	err := runProjectCommand("deploy", []string{"--project", projectDir})
	if err == nil || !strings.Contains(err.Error(), "run nexssp project --project") {
		t.Fatalf("runProjectCommand(deploy) error = %v, want native workflow guidance", err)
	}
}

func TestNativeMenuProjectDispatcherRunsConfiguredEntrypoint(t *testing.T) {
	projectDir := t.TempDir()
	outputPath := filepath.Join(t.TempDir(), "working-directory.txt")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXSS_OPS_NATIVE_MENU_HELPER", "1")
	t.Setenv("NEXSS_OPS_NATIVE_MENU_OUTPUT", outputPath)

	projectContext := project.ProjectContext{
		Dir: projectDir,
		Manifest: project.Manifest{
			Project: project.ProjectMetadata{Name: "native-sample"},
			OPS: project.OPSMetadata{
				Version: project.ManifestVersion,
				NativeMenu: &project.NativeMenuSpec{Run: []string{
					binary,
					"-test.run=^TestNativeMenuProjectDispatcherHelper$",
				}},
			},
		},
	}

	handled, err := runNativeMenuCommand(context.Background(), "project", projectContext, true, strings.NewReader(""), io.Discard, io.Discard)
	if !handled || err != nil {
		t.Fatalf("runNativeMenuCommand() = handled %t, error %v; want handled and successful launch", handled, err)
	}
	contents, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(contents)) != projectDir {
		t.Fatalf("native menu working directory = %q, want %q", strings.TrimSpace(string(contents)), projectDir)
	}
}

func TestNativeMenuProjectDispatcherHelper(t *testing.T) {
	if os.Getenv("NEXSS_OPS_NATIVE_MENU_HELPER") != "1" {
		return
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("NEXSS_OPS_NATIVE_MENU_OUTPUT"), []byte(workingDirectory), 0o600); err != nil {
		t.Fatal(err)
	}
}
