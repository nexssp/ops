package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/nexssp/ops/project"
)

func TestParseProjectCommandArgs(t *testing.T) {
	tests := []struct {
		name          string
		args          []string
		projectDir    string
		help          bool
		chooseProfile bool
		editSSH       bool
		wantErr       bool
	}{
		{name: "no project uses current folder", args: nil},
		{name: "separate project value", args: []string{"--project", "./service"}, projectDir: "./service"},
		{name: "equals project value", args: []string{"--project=./service"}, projectDir: "./service"},
		{name: "help", args: []string{"--help"}, help: true},
		{name: "help with project", args: []string{"--project", "./service", "-h"}, projectDir: "./service", help: true},
		{name: "target options", args: []string{"--choose-profile", "--edit-ssh"}, chooseProfile: true, editSSH: true},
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
			if options.ProjectDir != test.projectDir || options.Help != test.help || options.ChooseProfile != test.chooseProfile || options.EditSSH != test.editSSH {
				t.Fatalf("options = %+v, want projectDir %q help %t chooseProfile %t editSSH %t", options, test.projectDir, test.help, test.chooseProfile, test.editSSH)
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
		{name: "deploy release after project option", args: []string{"--project", "./service", "v0.4.101"}, id: "v0.4.101", rest: []string{"--project", "./service"}},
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

func TestHandleProjectDeployHelpDescribesExistingReleaseFlow(t *testing.T) {
	output := captureProviderCommandOutput(t, func() error {
		return handleProjectDeploy([]string{"--help"})
	})
	for _, expected := range []string{
		"Usage: nexssops deploy [<release>]",
		"upload/resume an existing local release to the displayed target",
		"ask separately before activation after upload verification",
		"requires its own explicit confirmation",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("deploy help is missing %q:\n%s", expected, output)
		}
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
	projectDir := writeEnvironmentExampleTestProject(t)
	var stdout, stderr bytes.Buffer
	if err := handleProjectEnvExampleWithIO([]string{"--project", projectDir}, &stdout, &stderr); err != nil {
		t.Fatalf("env example error = %v", err)
	}
	output := stdout.String()
	appEnvPosition := strings.Index(output, "APP_ENV=\"\"")
	publicOriginPosition := strings.Index(output, "PUBLIC_ORIGIN=")
	if appEnvPosition < 0 || publicOriginPosition < 0 || appEnvPosition > publicOriginPosition {
		t.Errorf("APP_ENV should precede application environment variables:\n%s", output)
	}
	for _, expected := range []string{
		"APP_ENV=\"\"",
		"PUBLIC_ORIGIN=\"https://app.example.test\"",
		"API_SECRET=\"\" # required",
	} {
		if !strings.Contains(output, expected) {
			t.Errorf("env example output is missing %q:\n%s", expected, output)
		}
	}
	for _, omitted := range []string{
		"Secret value omitted; set it locally.",
		"Value omitted because environment_values has no secret classification.",
	} {
		if strings.Contains(output, omitted) {
			t.Errorf("env example output contains omission comment %q:\n%s", omitted, output)
		}
	}
	if strings.Contains(output, "secret-value") {
		t.Fatalf("env example output contains a secret value: %s", output)
	}
	if strings.Contains(output, "Next steps") || strings.Contains(output, "nexssops target") {
		t.Fatalf("next-step guidance contaminated stdout template: %s", output)
	}
	if _, err := os.Lstat(filepath.Join(projectDir, ".env")); !os.IsNotExist(err) {
		t.Fatalf("default env example unexpectedly created .env: %v", err)
	}
	for _, command := range []string{"nexssops target", "nexssops setup", "nexssops dev setup", "nexssops dev`", "nexssops deploy"} {
		if !strings.Contains(stderr.String(), command) {
			t.Errorf("next-step guidance is missing %q:\n%s", command, stderr.String())
		}
	}
}

func TestEnvironmentExampleReportsRedundantDefaultsWithoutBlocking(t *testing.T) {
	projectDir := writeEnvironmentExampleTestProject(t)
	manifestPath := filepath.Join(projectDir, project.ManifestFileName)
	manifest, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(manifest), "        type: url\n        required: false", "        type: string\n        required: true", 1)
	if updated == string(manifest) {
		t.Fatal("test manifest did not contain the expected APP_URL declaration")
	}
	if err := os.WriteFile(manifestPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	if err := handleProjectEnvExampleWithIO([]string{"--project", projectDir}, &stdout, &stderr); err != nil {
		t.Fatalf("env example error = %v, want warning without failure", err)
	}
	for _, expected := range []string{
		"warning: nexss.ops.yml:",
		"setup.settings[APP_URL].type: string is the default; omit type",
		"setup.settings[APP_URL].required: true is the default; omit required",
	} {
		if !strings.Contains(stderr.String(), expected) {
			t.Errorf("stderr is missing %q:\n%s", expected, stderr.String())
		}
	}
	if !strings.Contains(stdout.String(), "PUBLIC_ORIGIN=\"https://app.example.test\"") {
		t.Fatalf("env example was not generated after diagnostics:\n%s", stdout.String())
	}
}

func TestEnvironmentExampleWriteCreatesPrivateFileWithoutOverwriting(t *testing.T) {
	projectDir := writeEnvironmentExampleTestProject(t)
	args := []string{"--write", "--project", projectDir}
	var stdout, stderr bytes.Buffer
	if err := handleProjectEnvExampleWithIO(args, &stdout, &stderr); err != nil {
		t.Fatalf("env example --write error = %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("env example --write wrote template to stdout: %q", stdout.String())
	}
	environmentPath := filepath.Join(projectDir, ".env")
	original, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatalf("read generated .env: %v", err)
	}
	for _, expected := range []string{"APP_ENV=\"\"", "API_SECRET=\"\"", "PUBLIC_ORIGIN=\"https://app.example.test\""} {
		if !strings.Contains(string(original), expected) {
			t.Errorf("generated .env is missing %q:\n%s", expected, original)
		}
	}
	info, err := os.Stat(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("generated .env permissions = %04o, want 0600", info.Mode().Perm())
	}
	for _, expected := range []string{"Created new", "Next steps", "nexssops target", "nexssops setup", "nexssops dev setup", "nexssops dev`", "nexssops deploy"} {
		if !strings.Contains(stderr.String(), expected) {
			t.Errorf("--write guidance is missing %q:\n%s", expected, stderr.String())
		}
	}

	var secondStdout, secondStderr bytes.Buffer
	err = handleProjectEnvExampleWithIO(args, &secondStdout, &secondStderr)
	if err == nil || !strings.Contains(err.Error(), "already exists; refusing to overwrite") {
		t.Fatalf("second env example --write error = %v, want no-overwrite error", err)
	}
	unchanged, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(unchanged, original) {
		t.Fatalf("existing .env changed after refused write:\n%s\n---\n%s", original, unchanged)
	}
}

func writeEnvironmentExampleTestProject(t *testing.T) string {
	t.Helper()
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
  development:
    setup:
      - run: ["bun", "install"]
    start:
      run: ["bun", "run", "dev"]
`
	if err := os.WriteFile(filepath.Join(projectDir, project.ManifestFileName), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return projectDir
}

func TestEnvironmentExampleNextStepsForNonVPSAdapter(t *testing.T) {
	var output bytes.Buffer
	projectContext := project.ProjectContext{Manifest: project.Manifest{OPS: project.OPSMetadata{Adapter: "custom"}}}
	if err := writeEnvironmentExampleNextSteps(&output, projectContext, false); err != nil {
		t.Fatalf("writeEnvironmentExampleNextSteps() error = %v", err)
	}
	text := output.String()
	for _, expected := range []string{
		"2. Run `nexssops setup`",
		"3. When ready, run `nexssops deploy` to execute this project's deployment adapter.",
	} {
		if !strings.Contains(text, expected) {
			t.Errorf("non-VPS next-step guidance is missing %q:\n%s", expected, text)
		}
	}
	for _, excluded := range []string{"nexssops target", "build, upload, and activate"} {
		if strings.Contains(text, excluded) {
			t.Errorf("non-VPS next-step guidance unexpectedly contains %q:\n%s", excluded, text)
		}
	}
}

func TestEnvironmentExampleNextStepsForNativeMenu(t *testing.T) {
	var output bytes.Buffer
	projectContext := project.ProjectContext{Manifest: project.Manifest{OPS: project.OPSMetadata{
		Adapter:    "vps",
		NativeMenu: &project.NativeMenuSpec{Run: []string{"./ops-menu"}},
	}}}
	if err := writeEnvironmentExampleNextSteps(&output, projectContext, false); err != nil {
		t.Fatalf("writeEnvironmentExampleNextSteps() error = %v", err)
	}
	text := output.String()
	if !strings.Contains(text, "nexssops project") || strings.Contains(text, "nexssops target") || strings.Contains(text, "nexssops setup") || strings.Contains(text, "nexssops deploy") {
		t.Fatalf("native-menu next-step guidance does not match command behavior:\n%s", text)
	}
}

func TestEnvironmentExampleCommandHelpAndArgumentValidation(t *testing.T) {
	var helpOutput, helpError bytes.Buffer
	if err := handleProjectEnvExampleWithIO([]string{"--help"}, &helpOutput, &helpError); err != nil {
		t.Fatalf("env example help error = %v", err)
	}
	if !strings.Contains(helpOutput.String(), "Usage: nexssops env example") || !strings.Contains(helpOutput.String(), "stdout") || !strings.Contains(helpOutput.String(), "--write") {
		t.Fatalf("env example help = %q, want usage and stdout guidance", helpOutput.String())
	}
	if err := handleProjectEnv([]string{"example", "--unknown"}); err == nil || !strings.Contains(err.Error(), "unknown argument") {
		t.Fatalf("env example unknown argument error = %v, want argument validation", err)
	}
	if err := handleProjectEnv([]string{"example", "--write", "--write"}); err == nil || !strings.Contains(err.Error(), "--write may be specified only once") {
		t.Fatalf("duplicate env example --write error = %v, want duplicate rejection", err)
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
	if !strings.Contains(infoOutput, "ai/openai-compatible") || !strings.Contains(infoOutput, "OPENAI_COMPATIBLE_BASE_URL") || !strings.Contains(infoOutput, "not claim the project implements") {
		t.Fatalf("providers info output does not expose catalog fields and scope: %s", infoOutput)
	}

	postgresOutput := captureProviderCommandOutput(t, func() error {
		return handleProjectProviders([]string{"info", "database/postgresql"})
	})
	if !strings.Contains(postgresOutput, "postgres://postgres_user:password@localhost:5432/postgres_db?sslmode=disable") {
		t.Fatalf("PostgreSQL provider info does not expose its example placeholder: %s", postgresOutput)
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
	if !strings.Contains(output, "details are display-only, not a command") || strings.Contains(output, "user@host:port") {
		t.Fatalf("target help does not clearly label SSH details as display-only: %q", output)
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
