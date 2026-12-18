package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzeGoAllReportsGoParserErrorsAsDiagnostics(t *testing.T) {
	root := t.TempDir()
	writeAnalyzerFailureFile(t, filepath.Join(root, "go.mod"), "module example.test/app\n\ngo 1.27\n")
	source := filepath.Join(root, "broken.go")
	writeAnalyzerFailureFile(t, source, "package app\ntype Broken struct {\n Name string\n")

	report, err := AnalyzeGoAll(root)
	if err != nil {
		t.Fatalf("AnalyzeGoAll() error = %v, want parser failures represented in the report", err)
	}
	for _, diagnostic := range report.Diagnostics {
		if diagnostic.Rule == "go/parse" {
			if diagnostic.Severity != SeverityError || diagnostic.File != source || diagnostic.Line == 0 || !strings.Contains(diagnostic.Message, "Go source could not be parsed") {
				t.Fatalf("parser diagnostic = %+v, want an actionable file-and-line error", diagnostic)
			}
			if report.Stats.ErrorCount == 0 {
				t.Fatal("report stats did not count the parser failure")
			}
			return
		}
	}
	t.Fatalf("AnalyzeGoAll() diagnostics = %+v, want a Go parser error", report.Diagnostics)
}

func TestAnalyzeGoAllStopsOnMissingLocalReplacement(t *testing.T) {
	root := t.TempDir()
	writeAnalyzerFailureFile(t, filepath.Join(root, "go.mod"), "module example.test/app\n\ngo 1.27\n\nreplace example.test/dep => ./missing\n")
	writeAnalyzerFailureFile(t, filepath.Join(root, "app.go"), "package app\n")

	if _, err := AnalyzeGoAll(root); err == nil || !strings.Contains(err.Error(), "local module replacement \"./missing\"") || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("AnalyzeGoAll() error = %v, want missing replacement path and filesystem cause", err)
	}
}

func TestLocalDependencyRootsParsesBlockReplacementsAndScansThem(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "app")
	dependency := filepath.Join(workspace, "shared")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dependency, 0o700); err != nil {
		t.Fatal(err)
	}
	writeAnalyzerFailureFile(t, filepath.Join(root, "go.mod"), "module example.test/app\n\ngo 1.27\n\nreplace (\n\texample.test/shared => ../shared\n)\n")
	writeAnalyzerFailureFile(t, filepath.Join(root, "app.go"), "package app\n")
	writeAnalyzerFailureFile(t, filepath.Join(dependency, "shared.go"), "package shared\ntype Shared struct { Name string }\n")

	roots, err := LocalDependencyRootsWithError(root)
	if err != nil {
		t.Fatalf("LocalDependencyRootsWithError() error = %v", err)
	}
	if len(roots) != 1 || roots[0] != dependency {
		t.Fatalf("local replacement roots = %v, want [%q]", roots, dependency)
	}
	report, err := AnalyzeGoAll(root)
	if err != nil {
		t.Fatalf("AnalyzeGoAll() error = %v", err)
	}
	if report.ScannedFiles != 2 {
		t.Fatalf("AnalyzeGoAll() scanned %d files, want app and its local replacement", report.ScannedFiles)
	}
}

func writeAnalyzerFailureFile(t *testing.T, filePath, contents string) {
	t.Helper()
	if err := os.WriteFile(filePath, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
