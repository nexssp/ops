package project

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReleasePhaseScriptsAreValidShellAndKeepPrivateStaging(t *testing.T) {
	checksum := sha256.Sum256([]byte("archive"))
	digest := hex.EncodeToString(checksum[:])
	scripts := map[string]string{
		"prepare":         prepareUploadedReleaseScript("/srv/apps/demo", "20261212T180000Z-abcdefgh", digest),
		"state":           uploadStateScript("/srv/apps/demo", "/srv/apps/demo/incoming/id", "/srv/apps/demo/incoming/id/release.tar.gz", "/srv/apps/demo/incoming/id/release.tar.gz.partial", "/srv/apps/demo/incoming/id/release.tar.gz.sha256", digest),
		"prefix":          uploadPrefixScript("/srv/apps/demo/incoming/id/release.tar.gz.partial", 3, digest),
		"chunk":           uploadChunkScript("/srv/apps/demo/incoming/id", "/srv/apps/demo/incoming/id/release.tar.gz.partial", 0, 7),
		"finalize":        finalizeUploadScript("/srv/apps/demo/incoming/id/release.tar.gz", "/srv/apps/demo/incoming/id/release.tar.gz.partial", "/srv/apps/demo/incoming/id/release.tar.gz.sha256", 7, digest),
		"postgres-backup": remotePostgresBackupScript,
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script syntax checks")
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			if strings.Contains(script, "\n+") || strings.Contains(script, "+trap") {
				t.Fatalf("generated script contains a patch marker: %q", script)
			}
			command := exec.Command(sh, "-n")
			command.Stdin = strings.NewReader(script)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("generated script is invalid shell: %v: %s", err, output)
			}
		})
	}
	if !strings.Contains(scripts["prepare"], "umask 077") || !strings.Contains(scripts["prepare"], "mktemp -d") || !strings.Contains(scripts["prepare"], "mv -T") {
		t.Fatal("release preparation must use private staging and atomic promotion")
	}
	if !strings.Contains(scripts["state"], "chmod 0700 -- \"$incoming\"") {
		t.Fatal("existing incoming directories must be restricted to the owner")
	}
}

func TestLatestBuiltReleaseUsesArtifactModificationTimeForCommitIDs(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	project := ProjectContext{Dir: projectDir, Manifest: deploymentTestManifest()}
	const olderID = "ffffffffffffffffffffffffffffffffffffffff"
	const newerID = "0000000000000000000000000000000000000000"
	for id, contents := range map[string]string{olderID: "older artifact", newerID: "newer artifact"} {
		if err := saveBuiltArtifact(project, id, []byte(contents)); err != nil {
			t.Fatalf("save built artifact %s: %v", id, err)
		}
	}
	artifactDir, err := builtArtifactDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	for id, modified := range map[string]int64{olderID: 10, newerID: 20} {
		checksum := filepath.Join(artifactDir, id+".tar.gz.sha256")
		instant := time.Unix(modified, 0)
		if err := os.Chtimes(checksum, instant, instant); err != nil {
			t.Fatal(err)
		}
	}
	got, err := LatestBuiltRelease(project)
	if err != nil {
		t.Fatalf("LatestBuiltRelease() error = %v", err)
	}
	if got != newerID {
		t.Fatalf("LatestBuiltRelease() = %q, want most recently built commit ID %q", got, newerID)
	}
	listed, err := ListBuiltReleases(project)
	if err != nil {
		t.Fatalf("ListBuiltReleases() error = %v", err)
	}
	if len(listed) != 2 || listed[0].ID != newerID || listed[1].ID != olderID {
		t.Fatalf("ListBuiltReleases() = %+v, want newest-first inventory", listed)
	}
}

func TestExplicitUploadRejectsStaleNamedReleaseClearly(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	project := ProjectContext{Dir: projectDir, Manifest: deploymentTestManifest()}
	const releaseID = "v0.4.94"
	if err := saveBuiltArtifact(project, releaseID, []byte("stale release")); err != nil {
		t.Fatal(err)
	}
	project.Manifest.OPS.Deployment.Artifact.Exclude = append(project.Manifest.OPS.Deployment.Artifact.Exclude, "dist/generated")
	err := (&VPSReleaseDriver{}).Upload(context.Background(), project, VPSProfile{}, VPSProjectTarget{}, releaseID)
	if err == nil || !strings.Contains(err.Error(), releaseID) || !strings.Contains(err.Error(), "current project manifest") {
		t.Fatalf("explicit upload error = %v, want named release and manifest mismatch", err)
	}
}

func TestUploadPrefixScriptVerifiesPartialContents(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	partialPath := filepath.Join(t.TempDir(), "release.partial")
	contents := []byte("verified-prefix")
	if err := os.WriteFile(partialPath, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	prefix := contents
	digest := sha256.Sum256(prefix)
	run := func(wantDigest string) error {
		command := exec.Command(sh, "-c", uploadPrefixScript(partialPath, int64(len(prefix)), wantDigest))
		return command.Run()
	}
	if err := run(hex.EncodeToString(digest[:])); err != nil {
		t.Fatalf("valid partial prefix was rejected: %v", err)
	}
	if err := run(strings.Repeat("0", sha256.Size*2)); err == nil {
		t.Fatal("partial prefix with a different checksum was accepted")
	}
}

func TestRemoteBootstrapPreservesTrailingBinaryUploadInput(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for remote bootstrap stream test")
	}
	payload := []byte{0x00, 0x01, '\n', 0xff, 'x'}
	input, err := encodeRemoteEnvironment(nil, payload)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(sh, "-c", remoteEnvironmentBootstrap, "sh", "sh", "-c", "cat")
	command.Stdin = bytes.NewReader(input)
	got, err := command.Output()
	if err != nil {
		t.Fatalf("remote bootstrap failed to pass the upload stream through: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("remote bootstrap payload = %v, want %v", got, payload)
	}
}

func TestPrepareUploadedReleaseScriptBindsExistingAndNewDirectoriesToDigest(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for generated-script checks")
	}
	archive := makeReleaseArchiveForTest(t)
	digestBytes := sha256.Sum256(archive)
	digest := hex.EncodeToString(digestBytes[:])
	releaseID := "20261212T180000Z-abcdefgh"

	prepareRoot := func(root string, existing bool) string {
		t.Helper()
		incoming := filepath.Join(root, "incoming", releaseID)
		releases := filepath.Join(root, "releases")
		if err := os.MkdirAll(incoming, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(releases, 0o700); err != nil {
			t.Fatal(err)
		}
		archivePath := filepath.Join(incoming, "release.tar.gz")
		if err := os.WriteFile(archivePath, archive, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archivePath+".sha256", []byte(digest+"  release.tar.gz\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(releases, releaseID)
		if existing {
			if err := os.Mkdir(target, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return target
	}
	run := func(root string) error {
		command := exec.Command(sh, "-c", prepareUploadedReleaseScript(root, releaseID, digest))
		return command.Run()
	}

	root := t.TempDir()
	target := prepareRoot(root, true)
	if err := run(root); err == nil {
		t.Fatal("existing release directory without an OPS digest marker was reused")
	}
	marker := filepath.Join(target, ".nexss-ops-release.sha256")
	if err := os.WriteFile(marker, []byte(strings.Repeat("0", 64)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(root); err == nil {
		t.Fatal("existing release directory with a different digest marker was reused")
	}
	if err := os.WriteFile(marker, []byte(digest+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(root); err != nil {
		t.Fatalf("existing release directory with matching digest was rejected: %v", err)
	}

	newRoot := t.TempDir()
	newTarget := prepareRoot(newRoot, false)
	if err := run(newRoot); err != nil {
		t.Fatalf("new release directory did not extract: %v", err)
	}
	createdMarker, err := os.ReadFile(filepath.Join(newTarget, ".nexss-ops-release.sha256"))
	if err != nil {
		t.Fatalf("read created release marker: %v", err)
	}
	if string(createdMarker) != digest+"\n" {
		t.Fatalf("created release marker = %q, want local digest", createdMarker)
	}
}

func makeReleaseArchiveForTest(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	gzipWriter := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gzipWriter)
	payload := []byte("verified application")
	if err := tarWriter.WriteHeader(&tar.Header{Name: "app", Mode: 0o600, Size: int64(len(payload)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return append([]byte(nil), buffer.Bytes()...)
}

func TestRunBuildStreamsCommandOutputAndReportsFailedStep(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX sh is unavailable for local build command checks")
	}
	project := testProjectContext(t, deploymentTestManifest())
	var stdout, stderr bytes.Buffer
	driver := &VPSReleaseDriver{}
	err = driver.runBuildWithOutput(context.Background(), project, []CommandSpec{{Run: []string{sh, "-c", "printf 'compile output\\n'; printf 'artifact packaging failed\\n' >&2; exit 7"}}}, nil, &stdout, &stderr)
	if err == nil || !strings.Contains(err.Error(), "build step 1/1 (sh) failed") || !strings.Contains(err.Error(), "exit status 7") {
		t.Fatalf("runBuildWithOutput() error = %v, want failed step and process status", err)
	}
	if got := stdout.String(); !strings.Contains(got, "compile output") {
		t.Fatalf("build stdout = %q, want command output", got)
	}
	if got := stderr.String(); !strings.Contains(got, "artifact packaging failed") {
		t.Fatalf("build stderr = %q, want command diagnostics", got)
	}
}

func TestPackageArtifactIncludesUnderlyingError(t *testing.T) {
	projectDir := t.TempDir()
	artifactDir := filepath.Join(projectDir, "dist")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifactDir, "app"), []byte("application"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := packageArtifact(projectDir, ArtifactSpec{Path: "dist", ExecutableFiles: []string{"missing"}})
	if err == nil || !strings.Contains(err.Error(), "declared executable artifact path") {
		t.Fatalf("packageArtifact() error = %v, want the underlying packaging failure", err)
	}
}

func TestUploadFailureKeepsReleasePlanBoundForSameTargetRetry(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	const releaseID = "20261217T124400Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, []byte("verified local artifact")); err != nil {
		t.Fatalf("saveBuiltArtifact() error = %v", err)
	}
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.profileName = "production"
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects[project.Manifest.Project.Name]
	driver := &VPSReleaseDriver{SSHPath: filepath.Join(t.TempDir(), "missing-ssh")}
	if err := driver.Upload(context.Background(), project, profile, binding, releaseID); err == nil {
		t.Fatal("Upload() succeeded without an SSH executable")
	}
	if err := driver.Upload(context.Background(), project, profile, binding, releaseID); err == nil {
		t.Fatal("retry Upload() succeeded without an SSH executable")
	} else if errors.Is(err, errReleasePlanTargetMismatch) {
		t.Fatalf("same-target retry was rejected as a target mismatch: %v", err)
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatalf("loadReleasePlan() error = %v", err)
	}
	expectedTarget, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		t.Fatalf("releaseTargetFingerprint() error = %v", err)
	}
	if plan.TargetSHA256 != expectedTarget {
		t.Fatalf("failed upload target fingerprint = %q, want bound target %q", plan.TargetSHA256, expectedTarget)
	}
}

func TestUploadToTargetRejectsFingerprintDriftBeforeBindingOrTransfer(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	const releaseID = "20261217T124500Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, []byte("verified local artifact")); err != nil {
		t.Fatalf("saveBuiltArtifact() error = %v", err)
	}
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.profileName = "production"
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects[project.Manifest.Project.Name]
	binding.Root = filepath.Join(project.Dir, "remote")
	driver := &VPSReleaseDriver{SSHPath: filepath.Join(t.TempDir(), "missing-ssh")}

	err := driver.uploadToTarget(context.Background(), project, profile, binding, releaseID, strings.Repeat("f", 64))
	if err == nil || !strings.Contains(err.Error(), "configured target changed after confirmation") {
		t.Fatalf("uploadToTarget() error = %v, want target drift guard", err)
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TargetSHA256 != "" {
		t.Fatalf("release was bound to target %q despite fingerprint drift", plan.TargetSHA256)
	}
	if _, err := os.Stat(binding.Root); !os.IsNotExist(err) {
		t.Fatalf("target root exists after rejected drift, stat error = %v", err)
	}
}

func TestUploadResumesAfterInterruptedPartialTransfer(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	const releaseID = "20261217T125700Z-abcdefgh"
	artifact := bytes.Repeat([]byte("x"), releaseUploadChunkSize+1)
	if err := saveBuiltArtifact(project, releaseID, artifact); err != nil {
		t.Fatalf("saveBuiltArtifact() error = %v", err)
	}
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.profileName = "production"
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects[project.Manifest.Project.Name]
	binding.Root = filepath.Join(project.Dir, "remote", project.Manifest.Project.Name)
	callCountPath := filepath.Join(project.Dir, "ssh-calls")
	sshPath := filepath.Join(project.Dir, "ssh")
	sshScript := "#!/bin/sh\nset -eu\ncount=0\nif [ -f " + shellQuote(callCountPath) + " ]; then count=$(cat -- " + shellQuote(callCountPath) + "); fi\ncount=$((count + 1))\nprintf '%s\\n' \"$count\" > " + shellQuote(callCountPath) + "\nlast=\nfor argument do last=$argument; done\nif [ \"$count\" -eq 3 ]; then exit 255; fi\n/bin/sh -c \"$last\"\nif [ \"$count\" -eq 2 ]; then exit 255; fi\n"
	if err := os.WriteFile(sshPath, []byte(sshScript), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	expectedTarget, err := releaseTargetFingerprint(project, profile, binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := driver.uploadToTarget(context.Background(), project, profile, binding, releaseID, expectedTarget); err == nil {
		t.Fatal("first Upload() unexpectedly succeeded despite a dropped chunk acknowledgement and failed state check")
	}
	partialPath := filepath.Join(binding.Root, "incoming", releaseID, "release.tar.gz.partial")
	partial, err := os.ReadFile(partialPath)
	if err != nil {
		t.Fatalf("read retained partial upload: %v", err)
	}
	if len(partial) != releaseUploadChunkSize {
		t.Fatalf("retained partial size = %d, want %d bytes", len(partial), releaseUploadChunkSize)
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TargetSHA256 != expectedTarget {
		t.Fatalf("partial upload plan target = %q, want %q", plan.TargetSHA256, expectedTarget)
	}
	if err := driver.uploadToTarget(context.Background(), project, profile, binding, releaseID, expectedTarget); err != nil {
		t.Fatalf("same-target retry did not resume the retained partial upload: %v", err)
	}
	archivePath := filepath.Join(binding.Root, "incoming", releaseID, "release.tar.gz")
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("read finalized upload: %v", err)
	}
	if !bytes.Equal(archive, artifact) {
		t.Fatalf("finalized archive has %d bytes, want exact %d-byte local artifact", len(archive), len(artifact))
	}
}

func TestBuildUploadActivateUseSameReleaseIDWithFakeSSH(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	if err := os.MkdirAll(filepath.Join(project.Dir, "cmd", "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "go.mod"), []byte("module example.test/release\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "cmd", "app", "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	publicDirectory := filepath.Join(project.Dir, "dist", "public")
	if err := os.MkdirAll(publicDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicDirectory, "index.html"), []byte("new-site"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "known_hosts"), []byte("localhost ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeTestKeyForPlanBinding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	deployment := project.Manifest.OPS.Deployment
	deployment.Runtime = RuntimeSpec{Kind: "static"}
	deployment.Environment = nil
	deployment.Hooks = LifecycleHooks{}
	deployment.Observability = OpenObserveSpec{}
	deployment.RedisACL = nil
	deployment.Health.RunFrom = "controller"
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	root := filepath.Join(project.Dir, "remote")
	legacyRelease := filepath.Join(project.Dir, "legacy-root", "releases", "v0.1.136")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyRelease, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(legacyRelease, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	publicRoot := filepath.Join(project.Dir, "cloudpanel", "public")
	if err := os.MkdirAll(publicRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicRoot, "legacy.html"), []byte("preserve-me"), 0o600); err != nil {
		t.Fatal(err)
	}
	deployment.Runtime.PublicDirectory = "public"
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "localhost", User: "tester", Port: 22, KnownHostsFile: filepath.Join(project.Dir, "known_hosts")},
		Projects: map[string]VPSProjectTarget{"project-example": {Root: root, PublicRoot: publicRoot, HealthBaseURL: server.URL}},
	}
	profile.profileName = "test-profile"
	binding := profile.Projects["project-example"]
	if err := os.WriteFile(filepath.Join(project.Dir, ".gitignore"), []byte("/dist/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initReleaseTestGitRepo(t, project.Dir, "v1.2.3")
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t), HTTPClient: server.Client(), HealthAttempts: 1, PollInterval: time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	releaseID, err := driver.Build(ctx, project, nil)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		t.Fatalf("Upload(%q) error = %v", releaseID, err)
	}
	if err := driver.Activate(ctx, project, profile, binding, nil, releaseID); err != nil {
		t.Fatalf("Activate(%q) error = %v", releaseID, err)
	}
	current, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil {
		t.Fatalf("read current release symlink: %v", err)
	}
	if current != filepath.Join(root, "releases", releaseID) {
		t.Fatalf("current release = %q, want %q", current, filepath.Join(root, "releases", releaseID))
	}
	if _, err := os.Lstat(filepath.Join(root, "previous")); !os.IsNotExist(err) {
		t.Fatalf("legacy out-of-root release was recorded as previous: err=%v", err)
	}
	releases, err := driver.ListReleases(ctx, profile.SSH, root)
	if err != nil {
		t.Fatalf("ListReleases() after root migration error = %v", err)
	}
	if len(releases) != 1 || releases[0].ID != releaseID || !releases[0].Active {
		t.Fatalf("release inventory after root migration = %+v, want the new release active", releases)
	}
	if got, err := os.Readlink(publicRoot); err != nil || got != filepath.Join(root, "current", "public") {
		t.Fatalf("public root target = %q, err=%v; want current/public", got, err)
	}
	if preserved, err := os.ReadFile(publicRoot + ".nexss-ops-backup/legacy.html"); err != nil || string(preserved) != "preserve-me" {
		t.Fatalf("pre-existing public root content = %q, err=%v", preserved, err)
	}
	if _, err := os.Stat(filepath.Join(current, "app")); err != nil {
		t.Fatalf("activated app artifact is missing: %v", err)
	}
	if contents, err := os.ReadFile(filepath.Join(publicRoot, "index.html")); err != nil || string(contents) != "new-site" {
		t.Fatalf("new release public content = %q, err=%v", contents, err)
	}
	marker, err := os.ReadFile(filepath.Join(current, ".nexss-ops-release.sha256"))
	if err != nil {
		t.Fatalf("read activated release checksum marker: %v", err)
	}
	artifact, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		t.Fatalf("load built artifact for checksum check: %v", err)
	}
	digest := sha256.Sum256(artifact)
	clear(artifact)
	if string(marker) != hex.EncodeToString(digest[:])+"\n" {
		t.Fatalf("activated release marker = %q, want local archive SHA-256", marker)
	}
}

func TestActivateRestoresEnvironmentWhenHookInvalidatesPublicDirectory(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	if err := os.MkdirAll(filepath.Join(project.Dir, "cmd", "app"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "go.mod"), []byte("module example.test/release\n\ngo 1.22\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project.Dir, "cmd", "app", "main.go"), []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	publicDirectory := filepath.Join(project.Dir, "dist", "public")
	if err := os.MkdirAll(publicDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(publicDirectory, "index.html"), []byte("new-site"), 0o600); err != nil {
		t.Fatal(err)
	}
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("localhost ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeTestKeyForPlanBinding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	deployment := project.Manifest.OPS.Deployment
	deployment.Runtime = RuntimeSpec{Kind: "static", PublicDirectory: "public"}
	deployment.Environment = nil
	deployment.Hooks.BeforeActivate = []CommandSpec{{Run: []string{"sh", "-c", "rm -rf public"}}}
	deployment.Hooks.Backup = nil
	deployment.Observability = OpenObserveSpec{}
	deployment.RedisACL = nil
	root := filepath.Join(project.Dir, "remote")
	publicRoot := filepath.Join(project.Dir, "cloudpanel", "public")
	if err := os.MkdirAll(publicRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	environmentFile := filepath.Join(project.Dir, "remote", "runtime.env")
	if err := os.MkdirAll(filepath.Dir(environmentFile), 0o700); err != nil {
		t.Fatal(err)
	}
	const originalEnvironment = "RUNTIME_VALUE=old\n"
	if err := os.WriteFile(environmentFile, []byte(originalEnvironment), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "localhost", User: "tester", Port: 22, KnownHostsFile: knownHosts},
		Projects: map[string]VPSProjectTarget{"project-example": {Root: root, PublicRoot: publicRoot, EnvironmentFile: environmentFile}},
	}
	profile.profileName = "test-profile"
	binding := profile.Projects["project-example"]
	if err := os.WriteFile(filepath.Join(project.Dir, ".gitignore"), []byte("/dist/app\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	initReleaseTestGitRepo(t, project.Dir, "v1.2.3")
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	releaseID, err := driver.Build(ctx, project, nil)
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		t.Fatalf("Upload(%q) error = %v", releaseID, err)
	}
	err = driver.Activate(ctx, project, profile, binding, map[string]string{"RUNTIME_VALUE": "new"}, releaseID)
	if err == nil || !strings.Contains(err.Error(), "pre-activation hook removed or invalidated") {
		t.Fatalf("Activate() error = %v, want public-directory validation failure", err)
	}
	restored, err := os.ReadFile(environmentFile)
	if err != nil || string(restored) != originalEnvironment {
		t.Fatalf("environment after failed activation = %q, err=%v; want original %q", restored, err, originalEnvironment)
	}
	if _, err := os.Lstat(environmentFile + ".ops-previous"); !os.IsNotExist(err) {
		t.Fatalf("environment backup remains after failed activation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "releases", releaseID)); !os.IsNotExist(err) {
		t.Fatalf("failed staged release remains after activation abort: %v", err)
	}
}

func TestActivateReportsPreActivationHookErrorAndOutput(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	deployment := project.Manifest.OPS.Deployment
	deployment.Runtime = RuntimeSpec{Kind: "static"}
	deployment.Environment = nil
	deployment.Hooks = LifecycleHooks{BeforeActivate: []CommandSpec{{Run: []string{"sh", "-c", "printf 'hook stdout marker\\n'; printf 'migration failed: missing column\\n' >&2; if [ -z \"$DATABASE_URL\" ]; then printf 'DATABASE_URL is required\\n' >&2; exit 7; fi"}}}}
	deployment.Observability = OpenObserveSpec{}
	deployment.RedisACL = nil
	deployment.Health.RunFrom = "controller"
	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("localhost ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeTestKeyForPlanBinding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(project.Dir, "remote")
	environmentPath := filepath.Join(project.Dir, "runtime.env")
	if err := os.WriteFile(environmentPath, []byte("DATABASE_URL=legacy\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyRelease := filepath.Join(root, "releases", "legacy")
	if err := os.MkdirAll(legacyRelease, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(legacyRelease, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "localhost", User: "tester", Port: 22, KnownHostsFile: knownHosts},
		Projects: map[string]VPSProjectTarget{"project-example": {Root: root, EnvironmentFile: environmentPath}},
	}
	profile.profileName = "test-profile"
	binding := profile.Projects["project-example"]
	const releaseID = "20261215T231900Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, makeReleaseArchiveForTest(t)); err != nil {
		t.Fatalf("save built artifact: %v", err)
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		t.Fatalf("Upload(%q) error = %v", releaseID, err)
	}
	err := driver.Activate(ctx, project, profile, binding, nil, releaseID)
	if err == nil {
		t.Fatal("Activate() succeeded despite the failing pre-activation hook")
	}
	for _, want := range []string{
		"deployment pre-activation hook failed",
		"remote command failed with exit status 7",
		"hook stdout marker",
		"migration failed: missing column",
		"DATABASE_URL is required",
		"selected target profile",
		"available: none",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Activate() error = %v, want it to include %q", err, want)
		}
	}
	legacySnapshot, readErr := os.ReadFile(filepath.Join(legacyRelease, releaseEnvironmentSnapshotName))
	if readErr != nil || string(legacySnapshot) != "NEXSS_OPS_ENVIRONMENT_V1 present\nDATABASE_URL=legacy\n" {
		t.Fatalf("legacy release environment revision = %q, err=%v; want pre-deploy runtime config", legacySnapshot, readErr)
	}
	if got, readErr := os.ReadFile(environmentPath); readErr != nil || string(got) != "DATABASE_URL=legacy\n" {
		t.Fatalf("runtime environment after failed activation = %q, err=%v; want legacy config", got, readErr)
	}
}

func TestActivateReportsSanitizedBackupFailureAndPreservesPriorState(t *testing.T) {
	project := testProjectContext(t, deploymentTestManifest())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(t.TempDir(), "cache"))
	deployment := project.Manifest.OPS.Deployment
	deployment.Runtime = RuntimeSpec{Kind: "static"}
	deployment.Environment = nil
	deployment.Hooks = LifecycleHooks{Backup: &CommandSpec{Run: []string{"sh", "-c", "printf 'permission denied at /srv/private; API_TOKEN=secret-marker\\n' >&2; exit 1"}}}
	deployment.Observability = OpenObserveSpec{}
	deployment.RedisACL = nil

	knownHosts := filepath.Join(project.Dir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("localhost ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFakeTestKeyForPlanBinding\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(project.Dir, "remote")
	environmentPath := filepath.Join(root, "runtime.env")
	if err := os.MkdirAll(filepath.Join(root, "releases", "legacy"), 0o700); err != nil {
		t.Fatal(err)
	}
	const originalEnvironment = "RUNTIME_VALUE=old\n"
	if err := os.WriteFile(environmentPath, []byte(originalEnvironment), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyRelease := filepath.Join(root, "releases", "legacy")
	if err := os.Symlink(legacyRelease, filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	profile := VPSProfile{
		SSH:      VPSSSHConfig{Host: "localhost", User: "tester", Port: 22, KnownHostsFile: knownHosts},
		Projects: map[string]VPSProjectTarget{"project-example": {Root: root, EnvironmentFile: environmentPath}},
	}
	profile.profileName = "test-profile"
	binding := profile.Projects["project-example"]
	const releaseID = "20261218T114400Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, makeReleaseArchiveForTest(t)); err != nil {
		t.Fatalf("save built artifact: %v", err)
	}
	driver := &VPSReleaseDriver{SSHPath: fakeBackupSSH(t)}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := driver.Upload(ctx, project, profile, binding, releaseID); err != nil {
		t.Fatalf("Upload(%q) error = %v", releaseID, err)
	}

	err := driver.Activate(ctx, project, profile, binding, map[string]string{"RUNTIME_VALUE": "new"}, releaseID)
	if err == nil {
		t.Fatal("Activate() succeeded despite the failing pre-activation backup")
	}
	for _, want := range []string{
		"pre-activation backup failed",
		"project backup hook failed",
		"remote command failed with exit status 1",
		"remote diagnostic (sanitized): permission denied",
		"code and environment were not activated",
		"Next: Check the remote account's access to its home directory and configured paths.",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Activate() error = %v, want it to include %q", err, want)
		}
	}
	for _, unsafe := range []string{"/srv/private", "secret-marker"} {
		if strings.Contains(err.Error(), unsafe) {
			t.Errorf("Activate() error exposed unsanitized remote output %q: %v", unsafe, err)
		}
	}
	if count := strings.Count(err.Error(), "Next:"); count != 1 {
		t.Errorf("Activate() error contains %d next-step messages, want one shared remediation", count)
	}
	var sshFailure *safeSSHCommandError
	if !errors.As(err, &sshFailure) {
		t.Fatalf("Activate() error chain = %T, want preserved safe SSH failure", err)
	}

	current, err := os.Readlink(filepath.Join(root, "current"))
	if err != nil || current != legacyRelease {
		t.Fatalf("current release after failed backup = %q, err=%v; want prior release %q", current, err, legacyRelease)
	}
	if got, readErr := os.ReadFile(environmentPath); readErr != nil || string(got) != originalEnvironment {
		t.Fatalf("runtime environment after failed backup = %q, err=%v; want prior environment", got, readErr)
	}
	if _, err := os.Lstat(environmentPath + ".ops-previous"); !os.IsNotExist(err) {
		t.Fatalf("runtime environment backup remains after failed activation: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "releases", releaseID)); !os.IsNotExist(err) {
		t.Fatalf("failed staged release remains after backup failure: %v", err)
	}
}
