package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminalUIBuildProgressShowsCurrentPhase(t *testing.T) {
	t.Setenv("TERM", "xterm")
	outputPath := filepath.Join(t.TempDir(), "progress.txt")
	output, err := os.Create(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	ui := &TerminalUI{output: output, interactive: true}
	err = ui.runWithBuildProgress(context.Background(), "Building local release...", func(ctx context.Context) error {
		reportBuildProgress(ctx, "Build step 1/3: npm")
		reportBuildProgress(ctx, "Packaging local release artifact...")
		return nil
	})
	if err != nil {
		t.Fatalf("runWithBuildProgress() error = %v", err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"| Building local release...", "Build step 1/3: npm", "Packaging local release artifact..."} {
		if !strings.Contains(string(contents), label) {
			t.Errorf("spinner output = %q, missing phase label %q", contents, label)
		}
	}
}
