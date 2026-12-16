package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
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

func TestTakeOptionalReleaseIDAfterProjectOptions(t *testing.T) {
	tests := []struct {
		name string
		args []string
		id   string
		rest []string
	}{
		{name: "project option before id", args: []string{"--project", "./service", "release-123"}, id: "release-123", rest: []string{"--project", "./service"}},
		{name: "project equals before id", args: []string{"--project=./service", "release-123"}, id: "release-123", rest: []string{"--project=./service"}},
		{name: "id before project option", args: []string{"release-123", "--project", "./service"}, id: "release-123", rest: []string{"--project", "./service"}},
		{name: "help is not an id", args: []string{"--project", "./service", "--help"}, rest: []string{"--project", "./service", "--help"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			id, remaining := takeOptionalReleaseID(test.args)
			if id != test.id || !reflect.DeepEqual(remaining, test.rest) {
				t.Fatalf("takeOptionalReleaseID(%#v) = %q, %#v; want %q, %#v", test.args, id, remaining, test.id, test.rest)
			}
		})
	}
}

func TestRootCommandHelpShowsUsage(t *testing.T) {
	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{name: "releases", run: func() error { return handleProjectReleases([]string{"--help"}) }, want: "Usage: nexssops releases"},
		{name: "env", run: func() error { return handleProjectEnv([]string{"--help"}) }, want: "Usage: nexssops env"},
		{name: "database", run: func() error { return handleProjectDatabase([]string{"--help"}) }, want: "Usage: nexssops db"},
		{name: "providers", run: func() error { return handleProjectProviders([]string{"--help"}) }, want: "Usage: nexssops providers"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := captureProviderCommandOutput(t, test.run)
			if !strings.Contains(output, test.want) {
				t.Fatalf("help output = %q, want %q", output, test.want)
			}
		})
	}
}

func TestEnvironmentExampleCommandRendersManifestAndKeepsSecretsBlank(t *testing.T) {
	projectDir := t.TempDir()
	manifest := `project:
  name: env-example-cli
ops:
  version: 1
  adapter: vps
  setup:
    settings:
      - id: APP_URL
        type: url
        required: false
        default: https://app.example.test
      - id: API_SECRET
        secret: true
  deployment:
    version: 1
    driver: vps
    profile: production
    artifact:
      path: dist
    runtime:
      kind: systemd
    environment:
      - name: PUBLIC_ORIGIN
        setting: APP_URL
      - name: API_SECRET
        setting: API_SECRET
    environment_values:
      APP_ENV: production
    health:
      kind: liveness
      path: /health
      timeout_seconds: 5
`
	if err := os.WriteFile(filepath.Join(projectDir, project.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	output := captureProviderCommandOutput(t, func() error {
		return handleProjectEnv([]string{"example", "--project", projectDir})
	})
	for _, expected := range []string{
		"APP_ENV=\"\"",
		"PUBLIC_ORIGIN=\"https://app.example.test\"",
		"API_SECRET=\"\"",
		"Secret value omitted; set it locally.",
		"Value omitted because environment_values has no secret classification.",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("env example output is missing %q:\n%s", expected, output)
		}
	}
	if strings.Contains(output, "secret-value") {
		t.Fatalf("env example output contains a secret value: %s", output)
	}
}

func TestEnvironmentExampleCommandHelpAndArgumentValidation(t *testing.T) {
	output := captureProviderCommandOutput(t, func() error {
		return handleProjectEnv([]string{"example", "--help"})
	})
	if !strings.Contains(output, "Usage: nexssops env example") || !strings.Contains(output, "stdout") {
		t.Fatalf("env example help = %q, want usage and stdout guidance", output)
	}
	if err := handleProjectEnv([]string{"example", "--unknown"}); err == nil || !strings.Contains(err.Error(), "unknown argument") {
		t.Fatalf("env example unknown argument error = %v, want argument validation", err)
	}
}

func TestDatabaseHelpDoesNotAdvertiseProjectOption(t *testing.T) {
	output := captureProviderCommandOutput(t, func() error {
		return handleProjectDatabase([]string{"--help"})
	})
	if strings.Contains(output, "--project") {
		t.Fatalf("database help advertises unsupported --project option: %q", output)
	}

	rootHelp := captureProviderCommandOutput(t, func() error {
		printHelp()
		return nil
	})
	if strings.Contains(rootHelp, "nexssops db <init|update|provision> [--project") {
		t.Fatalf("root help advertises unsupported db --project option")
	}
}

func TestUIScaffoldHelpDoesNotCreateScaffold(t *testing.T) {
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	projectDir := t.TempDir()
	if err := os.Chdir(projectDir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()

	output := captureProviderCommandOutput(t, func() error {
		handleUIScaffold([]string{"--help"})
		return nil
	})
	if !strings.Contains(output, "Usage: nexssops ui:init") {
		t.Fatalf("ui:init help output = %q, want usage", output)
	}
	if _, err := os.Stat(filepath.Join(projectDir, "ui")); !os.IsNotExist(err) {
		t.Fatalf("ui:init --help created a scaffold or returned unexpected stat error: %v", err)
	}
}

func TestRollbackHelpDescribesRetainedReleaseSelection(t *testing.T) {
	output := captureProviderCommandOutput(t, func() error {
		printProjectCommandHelp("rollback")
		return nil
	})
	if !strings.Contains(output, "Choose an installed inactive retained code release") {
		t.Fatalf("rollback help = %q, want retained-release selection guidance", output)
	}
}

func TestUnimplementedAcceptanceVerbsAreReportedExplicitly(t *testing.T) {
	tests := []struct {
		name string
		run  func() error
		want string
	}{
		{name: "backup restore", run: func() error { return handleProjectBackup([]string{"restore"}) }, want: "not implemented"},
		{name: "database provisioning", run: func() error { return handleProjectDatabase([]string{"provision"}) }, want: "no declared shared OPS lifecycle hook"},
		{name: "provider configure", run: func() error { return handleProjectProviders([]string{"configure"}) }, want: "not a generic runtime operation"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := test.run()
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want message containing %q", err, test.want)
			}
		})
	}
}

func TestProviderCatalogCLIListAndInfoUseEmbeddedCatalog(t *testing.T) {
	listOutput := captureProviderCommandOutput(t, func() error {
		return handleProjectProviders([]string{"list"})
	})
	if !strings.Contains(listOutput, "database/postgresql") || !strings.Contains(listOutput, "metadata only") {
		t.Fatalf("providers list output does not describe the embedded catalog: %s", listOutput)
	}

	infoOutput := captureProviderCommandOutput(t, func() error {
		return handleProjectProviders([]string{"info", "ai/openai-compatible"})
	})
	if !strings.Contains(infoOutput, "ai/openai-compatible") || !strings.Contains(infoOutput, "{{PREFIX}}_BASE_URL") || !strings.Contains(infoOutput, "not claim the project implements") {
		t.Fatalf("providers info output does not expose catalog fields and scope: %s", infoOutput)
	}
}

func TestProjectCommandsUseWorkspaceSelectorAndExplicitProjectWins(t *testing.T) {
	workspace := t.TempDir()
	selected := filepath.Join(workspace, "selected")
	explicit := filepath.Join(workspace, "explicit")
	for _, directory := range []string{selected, explicit} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	nativeManifest := `project:
  name: native-sample
ops:
  version: 1
  native_menu:
    run: ["powershell.exe", "-File", "ops.ps1"]
`
	for _, directory := range []string{selected, explicit} {
		if err := os.WriteFile(filepath.Join(directory, project.ManifestFileName), []byte(nativeManifest), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(workspace, project.ProjectSelectorFileName), []byte("project_dir: ./missing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workspace); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()

	if err := runProjectCommand("project", []string{"--project", explicit}); err == nil || !strings.Contains(err.Error(), "native project operations menu requires an interactive terminal") {
		t.Fatalf("explicit --project error = %v, want explicit project loaded instead of broken workspace selection", err)
	}
	if err := runProjectCommand("project", nil); err == nil || !strings.Contains(err.Error(), filepath.Join(workspace, "missing")) {
		t.Fatalf("default project selection error = %v, want workspace selector target error", err)
	}
}

func TestProvidersListUsesWorkspaceSelectedProject(t *testing.T) {
	workspace := t.TempDir()
	selected := filepath.Join(workspace, "selected")
	if err := os.Mkdir(selected, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `project:
  name: selected-project
ops:
  version: 1
  adapter: sample
`
	if err := os.WriteFile(filepath.Join(selected, project.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, project.ProjectSelectorFileName), []byte("project_dir: ./selected\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	originalDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(workspace); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Chdir(originalDir); err != nil {
			t.Errorf("restore working directory: %v", err)
		}
	}()
	output := captureProviderCommandOutput(t, func() error {
		return handleProjectProviders([]string{"list"})
	})
	if !strings.Contains(output, "No providers are selected in this project manifest") || strings.Contains(output, "OPS built-in provider catalog") {
		t.Fatalf("providers list output = %q, want selected project provider metadata", output)
	}
}

func captureProviderCommandOutput(t *testing.T, run func() error) string {
	t.Helper()
	original := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	defer func() { os.Stdout = original }()
	if err := run(); err != nil {
		_ = writer.Close()
		t.Fatalf("provider command error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	output, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(output)
}

func TestCleanupPreviewAndEnvironmentApplyCommandAliases(t *testing.T) {
	if err := handleProjectCleanup([]string{"--preview", "--help"}); err != nil {
		t.Fatalf("cleanup preview help error = %v", err)
	}
	if err := handleProjectCleanup(nil); err == nil || !strings.Contains(err.Error(), "--preview") {
		t.Fatalf("cleanup without preview flag error = %v, want usage guidance", err)
	}
	if err := handleProjectCleanup([]string{"--preview", "--preview"}); err == nil || !strings.Contains(err.Error(), "only once") {
		t.Fatalf("duplicate cleanup preview flag error = %v, want duplicate rejection", err)
	}
	if err := handleProjectEnv([]string{"apply", "--help"}); err != nil {
		t.Fatalf("environment apply help error = %v", err)
	}
	if err := handleProjectEnv([]string{"review", "--help"}); err != nil {
		t.Fatalf("environment review help error = %v", err)
	}
	if err := handleProjectEnv([]string{"import", "--help"}); err != nil {
		t.Fatalf("environment import help error = %v", err)
	}
	if err := handleProjectEnv([]string{"edit", "--help"}); err != nil {
		t.Fatalf("environment edit help error = %v", err)
	}
	if err := handleProjectEnv([]string{"undo", "--help"}); err != nil {
		t.Fatalf("environment undo help error = %v", err)
	}
}

func TestBackupAndTargetTrustCLIEntryPoints(t *testing.T) {
	if err := handleProjectBackup([]string{"list", "--help"}); err != nil {
		t.Fatalf("backup list help error = %v", err)
	}
	if err := handleProjectBackup([]string{"download", "--destination", "/tmp/snapshots", "--help"}); err != nil {
		t.Fatalf("backup download help error = %v", err)
	}
	if err := handleProjectBackup([]string{"download", "--destination"}); err == nil || !strings.Contains(err.Error(), "requires one local folder path") {
		t.Fatalf("missing backup destination error = %v", err)
	}
	if err := handleProjectBackup([]string{"download", "--destination=/tmp/one", "--destination=/tmp/two"}); err == nil || !strings.Contains(err.Error(), "may be specified once") {
		t.Fatalf("duplicate backup destination error = %v", err)
	}
	if err := handleTargetSetup([]string{"trust-host-key", "--help"}); err != nil {
		t.Fatalf("target trust-host-key help route error = %v", err)
	}
}

func TestTargetSetupAcceptsPositionalProjectDirectory(t *testing.T) {
	output := captureProviderCommandOutput(t, func() error {
		return handleTargetSetup([]string{".", "--help"})
	})
	if !strings.Contains(output, "Usage: nexssops target [<project-folder> | --project <folder>]") {
		t.Fatalf("target help = %q, want positional project-folder usage", output)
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
	if err := os.WriteFile(filepath.Join(projectDir, project.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	err := runProjectCommand("deploy", []string{"--project", projectDir})
	if err == nil || !strings.Contains(err.Error(), "run nexssops project --project") {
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
