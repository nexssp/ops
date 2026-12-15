package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func TestValidateSourceArchivePattern(t *testing.T) {
	valid := "dist/invoicerx-{commit}.tar.gz"
	if err := validateSourceArchivePattern(valid, "dist/ops-artifact"); err != nil {
		t.Fatalf("validateSourceArchivePattern(valid) error = %v", err)
	}
	for _, pattern := range []string{
		"dist/release.tar.gz",
		"dist/{commit}-{commit}.tar.gz",
		"../release-{commit}.tar.gz",
		"/tmp/release-{commit}.tar.gz",
		"dist/ops-artifact/release-{commit}.tar.gz",
	} {
		if err := validateSourceArchivePattern(pattern, "dist/ops-artifact"); err == nil {
			t.Errorf("validateSourceArchivePattern(%q) error = nil", pattern)
		}
	}
}

func TestImportSourceArchiveVerifiesAndStagesPackage(t *testing.T) {
	projectDir := t.TempDir()
	commitID := strings.Repeat("a", 40)
	archivePath := makeSourceArchiveFixture(t, projectDir, commitID, commitID, "")
	artifactDir := filepath.Join(projectDir, "dist", "ops-artifact")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "old-release"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	spec := ArtifactSpec{Path: "dist/ops-artifact", ExecutableFiles: []string{"bin/invoicerx"}}
	if err := importSourceArchive(context.Background(), projectDir, spec, archivePath, commitID); err != nil {
		t.Fatalf("importSourceArchive() error = %v", err)
	}
	binary, err := os.ReadFile(filepath.Join(artifactDir, "bin", "invoicerx"))
	if err != nil || string(binary) != "synthetic executable" {
		t.Fatalf("imported executable = %q, err = %v", binary, err)
	}
	info, err := os.Stat(filepath.Join(artifactDir, "bin", "invoicerx"))
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("imported executable mode = %v, err = %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(artifactDir, "old-release")); !os.IsNotExist(err) {
		t.Fatalf("previous artifact was not replaced: err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(artifactDir, "SHA256SUMS")); err != nil {
		t.Fatalf("inner checksum manifest not staged: %v", err)
	}
}

func TestImportSourceArchiveRejectsOuterChecksumMismatch(t *testing.T) {
	projectDir := t.TempDir()
	commitID := strings.Repeat("b", 40)
	archivePath := makeSourceArchiveFixture(t, projectDir, commitID, commitID, "")
	if err := os.WriteFile(archivePath+".sha256", []byte(strings.Repeat("0", 64)+"  "+filepath.Base(archivePath)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := importSourceArchive(context.Background(), projectDir, ArtifactSpec{Path: "dist/ops-artifact"}, archivePath, commitID)
	if err == nil || !strings.Contains(err.Error(), "checksum sidecar") {
		t.Fatalf("importSourceArchive() error = %v, want outer checksum mismatch", err)
	}
}

func TestImportSourceArchiveRejectsMissingAndMalformedOuterChecksumSidecar(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		sidecar     string
		missing     bool
		wantInError string
	}{
		{name: "missing", missing: true, wantInError: "read source archive checksum sidecar"},
		{name: "malformed digest", sidecar: "not-a-digest", wantInError: "invalid format"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			projectDir := t.TempDir()
			commitID := strings.Repeat("f", 40)
			archivePath := makeSourceArchiveFixture(t, projectDir, commitID, commitID, "")
			if testCase.missing {
				if err := os.Remove(archivePath + ".sha256"); err != nil {
					t.Fatal(err)
				}
			} else {
				sidecar := fmt.Sprintf("%s  %s\n", testCase.sidecar, filepath.Base(archivePath))
				if err := os.WriteFile(archivePath+".sha256", []byte(sidecar), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			err := importSourceArchive(context.Background(), projectDir, ArtifactSpec{Path: "dist/ops-artifact"}, archivePath, commitID)
			if err == nil || !strings.Contains(err.Error(), testCase.wantInError) {
				t.Fatalf("importSourceArchive() error = %v, want %q", err, testCase.wantInError)
			}
			if _, err := os.Stat(filepath.Join(projectDir, "dist", "ops-artifact")); !os.IsNotExist(err) {
				t.Fatalf("artifact was staged despite invalid sidecar: err = %v", err)
			}
		})
	}
}

func TestImportSourceArchiveRejectsInnerChecksumMismatch(t *testing.T) {
	projectDir := t.TempDir()
	commitID := strings.Repeat("c", 40)
	archivePath := makeSourceArchiveFixture(t, projectDir, commitID, commitID, "bin/invoicerx")
	err := importSourceArchive(context.Background(), projectDir, ArtifactSpec{Path: "dist/ops-artifact"}, archivePath, commitID)
	if err == nil || !strings.Contains(err.Error(), "inner checksum") {
		t.Fatalf("importSourceArchive() error = %v, want inner checksum mismatch", err)
	}
}

func TestImportSourceArchiveRejectsReleaseIDMismatch(t *testing.T) {
	projectDir := t.TempDir()
	commitID := strings.Repeat("d", 40)
	archivePath := makeSourceArchiveFixture(t, projectDir, commitID, strings.Repeat("e", 40), "")
	err := importSourceArchive(context.Background(), projectDir, ArtifactSpec{Path: "dist/ops-artifact"}, archivePath, commitID)
	if err == nil || !strings.Contains(err.Error(), "release ID does not match") {
		t.Fatalf("importSourceArchive() error = %v, want release ID mismatch", err)
	}
}

func TestExtractSourceArchiveRejectsTraversal(t *testing.T) {
	archiveData := makeTarGzip(t, []tarEntry{{name: "../outside", body: []byte("nope")}})
	parent := t.TempDir()
	staging := filepath.Join(parent, "stage")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	err := extractSourceArchive(context.Background(), archiveData, staging)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("extractSourceArchive() error = %v, want traversal rejection", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "outside")); !os.IsNotExist(err) {
		t.Fatalf("traversal wrote outside staging directory: err = %v", err)
	}
}

func TestNormalizeTarEntryPathAllowsOnlyHarmlessDirectorySyntax(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		typeflag byte
		want     string
	}{
		{name: "./bin/", typeflag: tar.TypeDir, want: "bin"},
		{name: "./bin", typeflag: tar.TypeDir, want: "bin"},
		{name: "./bin/invoicerx", typeflag: tar.TypeReg, want: "bin/invoicerx"},
	} {
		got, err := normalizeTarEntryPath(testCase.name, testCase.typeflag)
		if err != nil || got != testCase.want {
			t.Errorf("normalizeTarEntryPath(%q) = %q, %v; want %q", testCase.name, got, err, testCase.want)
		}
	}
	for _, testCase := range []struct {
		name     string
		typeflag byte
	}{
		{name: "/absolute/path", typeflag: tar.TypeDir},
		{name: "../outside/", typeflag: tar.TypeDir},
		{name: "./../outside/", typeflag: tar.TypeDir},
		{name: "bin/", typeflag: tar.TypeReg},
		{name: "././bin/", typeflag: tar.TypeDir},
		{name: "bin//", typeflag: tar.TypeDir},
	} {
		if got, err := normalizeTarEntryPath(testCase.name, testCase.typeflag); err == nil {
			t.Errorf("normalizeTarEntryPath(%q) = %q, want rejection", testCase.name, got)
		}
	}
}

func TestExtractSourceArchiveRejectsDuplicateNormalizedDirectoryPaths(t *testing.T) {
	archiveData := makeTarGzip(t, []tarEntry{
		{name: "./bin/", kind: tar.TypeDir},
		{name: "bin", kind: tar.TypeDir},
	})
	staging := filepath.Join(t.TempDir(), "stage")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	err := extractSourceArchive(context.Background(), archiveData, staging)
	if err == nil || !strings.Contains(err.Error(), "duplicate path") {
		t.Fatalf("extractSourceArchive() error = %v, want duplicate normalized path rejection", err)
	}
}

func TestExtractSourceArchiveRejectsAbsolutePaths(t *testing.T) {
	archiveData := makeTarGzip(t, []tarEntry{{name: "/absolute/path", body: []byte("nope")}})
	parent := t.TempDir()
	staging := filepath.Join(parent, "stage")
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	err := extractSourceArchive(context.Background(), archiveData, staging)
	if err == nil || !strings.Contains(err.Error(), "unsafe path") {
		t.Fatalf("extractSourceArchive() error = %v, want absolute-path rejection", err)
	}
}

func TestSourceArchiveAlreadyExistsRejectsIncompletePair(t *testing.T) {
	archivePath := filepath.Join(t.TempDir(), "release.tar.gz")
	if err := os.WriteFile(archivePath, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sourceArchiveAlreadyExists(archivePath); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("sourceArchiveAlreadyExists() error = %v, want incomplete package", err)
	}
}

func TestBuildReusesVerifiedCommitAddressedPackage(t *testing.T) {
	projectDir := t.TempDir()
	commitID := initSourceArchiveGitRepo(t, projectDir)
	makeSourceArchiveFixture(t, projectDir, commitID, commitID, "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	project := ProjectContext{
		Dir: projectDir,
		Manifest: Manifest{
			Project: ProjectMetadata{Name: "source-archive-build-test"},
			OPS: OPSMetadata{Deployment: &DeploymentSpec{
				Artifact: ArtifactSpec{
					Path:            "dist/ops-artifact",
					SourceArchive:   "dist/invoicerx-{commit}.tar.gz",
					ExecutableFiles: []string{"bin/invoicerx"},
				},
				Build: []CommandSpec{{Run: []string{"command-that-must-not-run-for-an-existing-immutable-package"}}},
			}},
		},
	}
	driver := &VPSReleaseDriver{}
	first, err := driver.Build(context.Background(), project, nil)
	if err != nil {
		t.Fatalf("first Build() error = %v", err)
	}
	second, err := driver.Build(context.Background(), project, nil)
	if err != nil {
		t.Fatalf("second Build() error = %v", err)
	}
	if first != commitID || second != commitID {
		t.Fatalf("Build() IDs = %q and %q, want commit %q", first, second, commitID)
	}
}

type tarEntry struct {
	name string
	body []byte
	kind byte
}

func makeSourceArchiveFixture(t *testing.T, projectDir, pathCommit, releaseID, tamperFile string) string {
	t.Helper()
	files := map[string][]byte{
		"bin/invoicerx": []byte("synthetic executable"),
		"release-id":    []byte(releaseID + "\n"),
		"build-info":    []byte("source_commit=" + releaseID + "\n"),
	}
	checksumNames := make([]string, 0, len(files))
	for name := range files {
		checksumNames = append(checksumNames, name)
	}
	sort.Strings(checksumNames)
	var checksumManifest strings.Builder
	for _, name := range checksumNames {
		digest := sha256.Sum256(files[name])
		fmt.Fprintf(&checksumManifest, "%s  %s\n", hex.EncodeToString(digest[:]), name)
	}
	files["SHA256SUMS"] = []byte(checksumManifest.String())
	if tamperFile != "" {
		files[tamperFile] = []byte("modified after checksum generation")
	}

	entries := []tarEntry{{name: "./", kind: tar.TypeDir}, {name: "./bin/", kind: tar.TypeDir}}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entries = append(entries, tarEntry{name: "./" + name, body: files[name], kind: tar.TypeReg})
	}
	archiveData := makeTarGzip(t, entries)
	archiveDir := filepath.Join(projectDir, "dist")
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "invoicerx-"+pathCommit+".tar.gz")
	if err := os.WriteFile(archivePath, archiveData, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archiveData)
	sidecar := fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), filepath.Base(archivePath))
	if err := os.WriteFile(archivePath+".sha256", []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func makeTarGzip(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var data bytes.Buffer
	gzipWriter := gzip.NewWriter(&data)
	tarWriter := tar.NewWriter(gzipWriter)
	for _, entry := range entries {
		header := &tar.Header{Name: entry.name, Typeflag: entry.kind, Mode: 0o600, Size: int64(len(entry.body))}
		if entry.kind == tar.TypeDir {
			header.Mode = 0o700
			header.Size = 0
		}
		if err := tarWriter.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if len(entry.body) > 0 {
			if _, err := tarWriter.Write(entry.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func initSourceArchiveGitRepo(t *testing.T, projectDir string) string {
	t.Helper()
	commands := [][]string{
		{"git", "-C", projectDir, "init", "-q"},
		{"git", "-C", projectDir, "config", "user.email", "ops-test@example.invalid"},
		{"git", "-C", projectDir, "config", "user.name", "OPS archive test"},
	}
	for _, arguments := range commands {
		if output, err := exec.Command(arguments[0], arguments[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s failed: %v: %s", arguments[0], err, output)
		}
	}
	if err := os.WriteFile(filepath.Join(projectDir, "tracked.txt"), []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{
		{"git", "-C", projectDir, "add", "tracked.txt"},
		{"git", "-C", projectDir, "commit", "-q", "-m", "test"},
	} {
		if output, err := exec.Command(arguments[0], arguments[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%s failed: %v: %s", arguments[0], err, output)
		}
	}
	output, err := exec.Command("git", "-C", projectDir, "rev-parse", "--verify", "HEAD").Output()
	if err != nil {
		t.Fatalf("resolve test commit: %v", err)
	}
	return strings.TrimSpace(string(output))
}

func rewriteSourceArchiveFixture(t *testing.T, archivePath string, mutate func([]tarEntry) []tarEntry) {
	t.Helper()
	archiveData, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	gzipReader, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		t.Fatal(err)
	}
	tarReader := tar.NewReader(gzipReader)
	entries := make([]tarEntry, 0)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tarReader)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, tarEntry{name: header.Name, body: body, kind: header.Typeflag})
	}
	if err := gzipReader.Close(); err != nil {
		t.Fatal(err)
	}
	archiveData = makeTarGzip(t, mutate(entries))
	if err := os.WriteFile(archivePath, archiveData, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archiveData)
	sidecar := fmt.Sprintf("%s  %s\n", hex.EncodeToString(digest[:]), filepath.Base(archivePath))
	if err := os.WriteFile(archivePath+".sha256", []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}
}
