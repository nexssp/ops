package project

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunNativeMenuUsesProjectDirectory(t *testing.T) {
	projectDir := t.TempDir()
	outputPath := filepath.Join(t.TempDir(), "working-directory.txt")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("NEXSS_OPS_NATIVE_MENU_HELPER", "1")
	t.Setenv("NEXSS_OPS_NATIVE_MENU_OUTPUT", outputPath)

	project := ProjectContext{
		Dir: projectDir,
		Manifest: Manifest{
			Project: ProjectMetadata{Name: "native-sample"},
			OPS: OPSMetadata{
				Version: ManifestVersion,
				NativeMenu: &NativeMenuSpec{Run: []string{
					binary,
					"-test.run=^TestNativeMenuRunnerHelper$",
				}},
			},
		},
	}

	if err := RunNativeMenu(context.Background(), project, strings.NewReader(""), io.Discard, io.Discard); err != nil {
		t.Fatalf("RunNativeMenu() error = %v", err)
	}
	contents, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(contents)) != projectDir {
		t.Fatalf("native menu working directory = %q, want %q", strings.TrimSpace(string(contents)), projectDir)
	}
}

func TestNativeMenuRunnerHelper(t *testing.T) {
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
