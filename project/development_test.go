package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDevelopmentRequiresStartAndSafeCommands(t *testing.T) {
	manifest := validManifest()
	manifest.OPS.Development = &DevelopmentSpec{
		Setup: []CommandSpec{{Run: []string{"go", "mod", "download"}}},
		Start: CommandSpec{Run: []string{"go", "run", "./cmd/server"}},
	}
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}

	manifest.OPS.Development.Start = CommandSpec{}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "ops.development.start.run is required") {
		t.Fatalf("Validate() error = %v, want required start command", err)
	}

	manifest.OPS.Development = &DevelopmentSpec{
		Setup: []CommandSpec{{Run: []string{"composer", "install"}, Dir: "../outside"}},
		Start: CommandSpec{Run: []string{"php", "-S", "127.0.0.1:8000"}},
	}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "must not escape") {
		t.Fatalf("Validate() error = %v, want unsafe command directory rejection", err)
	}
}

func TestValidateDevelopmentLimitsSetupCommands(t *testing.T) {
	manifest := validManifest()
	commands := make([]CommandSpec, 17)
	for index := range commands {
		commands[index] = CommandSpec{Run: []string{"true"}}
	}
	manifest.OPS.Development = &DevelopmentSpec{
		Setup: commands,
		Start: CommandSpec{Run: []string{"true"}},
	}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "16-command limit") {
		t.Fatalf("Validate() error = %v, want setup command limit", err)
	}
}

func TestResolveDevelopmentDirRejectsPathsOutsideProject(t *testing.T) {
	base := t.TempDir()
	projectDir := filepath.Join(base, "project")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(projectDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveDevelopmentDir(projectDir, "../outside"); err == nil || !strings.Contains(err.Error(), "inside the project") {
		t.Fatalf("resolveDevelopmentDir() error = %v, want project-boundary rejection", err)
	}
	if resolved, err := resolveDevelopmentDir(projectDir, ""); err != nil || resolved != projectDir {
		t.Fatalf("resolveDevelopmentDir(project root) = %q, %v", resolved, err)
	}
}

func TestRunDevelopmentExecutesOnlyDeclaredLocalCommands(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := CommandSpec{Run: []string{executable, "-test.run=^TestDevelopmentCommandHelper$"}}
	manifest := validManifest()
	manifest.OPS.Development = &DevelopmentSpec{Setup: []CommandSpec{command}, Start: command}
	project := testProjectContext(t, manifest)
	ui := &fakeSetupUI{}
	if err := RunDevelopment(context.Background(), project, "setup", ui); err != nil {
		t.Fatalf("RunDevelopment(setup) error = %v", err)
	}
	if err := RunDevelopment(context.Background(), project, "start", ui); err != nil {
		t.Fatalf("RunDevelopment(start) error = %v", err)
	}
	if len(ui.messages) < 4 || !strings.Contains(strings.Join(ui.messages, "\n"), "no deployment target") {
		t.Fatalf("development UI messages = %v", ui.messages)
	}
}

func TestDevelopmentCommandHelper(t *testing.T) {
	// This test is invoked by TestRunDevelopmentExecutesOnlyDeclaredLocalCommands
	// as a harmless child process to prove the declared argv is actually run.
}
