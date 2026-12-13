package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSSHEnforcesHardPerCommandTimeout(t *testing.T) {
	workDir := t.TempDir()
	sshPath := filepath.Join(workDir, "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nexec sleep 10\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath, SSHCommandTimeout: 50 * time.Millisecond}
	started := time.Now()
	_, err := driver.ssh(context.Background(), VPSSSHConfig{Host: "ssh.example.invalid", User: "deploy", Port: 22}, "true", nil, nil, true)
	elapsed := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("ssh() error = %v, want context deadline exceeded", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("ssh() took %s to enforce a 50 ms command deadline", elapsed)
	}
}

func TestSSHCapturedOutputIsBounded(t *testing.T) {
	sshPath := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(sshPath, []byte("#!/bin/sh\nexec head -c 1048577 /dev/zero\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	output, err := driver.ssh(context.Background(), VPSSSHConfig{Host: "ssh.example.invalid", User: "deploy", Port: 22}, "true", nil, nil, true)
	if err == nil || len(output) != 0 {
		t.Fatalf("ssh() returned %d output bytes with error %v; want a bounded-output failure", len(output), err)
	}
}

func TestActivateVerifiesChecksumBeforeReusingExistingRemoteRelease(t *testing.T) {
	root := t.TempDir()
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	releaseID := "20261212T180000Z-abcdefgh"
	incomingDir := filepath.Join(root, "incoming", releaseID)
	releaseDir := filepath.Join(root, "releases", releaseID)
	if err := os.MkdirAll(incomingDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(releaseDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const existingContents = "existing extracted release"
	if err := os.WriteFile(filepath.Join(releaseDir, "app"), []byte(existingContents), 0o600); err != nil {
		t.Fatal(err)
	}

	archivePath := filepath.Join(incomingDir, "release.tar.gz")
	if err := os.WriteFile(archivePath, []byte("tampered remote archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	remoteDigest := sha256.Sum256([]byte("tampered remote archive"))
	sumPath := archivePath + ".sha256"
	sidecar := fmt.Sprintf("%s  release.tar.gz\n", hex.EncodeToString(remoteDigest[:]))
	if err := os.WriteFile(sumPath, []byte(sidecar), 0o600); err != nil {
		t.Fatal(err)
	}

	sshPath := filepath.Join(t.TempDir(), "ssh")
	fakeSSH := "#!/bin/sh\nlast=\nfor arg do last=$arg; done\nexec /bin/sh -c \"$last\"\n"
	if err := os.WriteFile(sshPath, []byte(fakeSSH), 0o700); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	knownHosts := filepath.Join(projectDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profile.SSH.KnownHostsFile = knownHosts
	profile.profileName = "production"
	binding := profile.Projects["project-example"]
	binding.Root = root
	project := ProjectContext{Dir: projectDir, Manifest: deploymentTestManifest()}
	if err := saveBuiltArtifact(project, releaseID, []byte("different local archive")); err != nil {
		t.Fatal(err)
	}
	if err := bindReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		t.Fatal(err)
	}
	err := (&VPSReleaseDriver{SSHPath: sshPath}).Activate(context.Background(), project, profile, binding, nil, releaseID)
	if err == nil || !strings.Contains(err.Error(), "uploaded release is unavailable or failed integrity verification") {
		t.Fatalf("Activate() error = %v, want integrity-verification failure", err)
	}
	contents, err := os.ReadFile(filepath.Join(releaseDir, "app"))
	if err != nil {
		t.Fatalf("read existing release after rejected checksum: %v", err)
	}
	if string(contents) != existingContents {
		t.Fatalf("existing release contents = %q, want unchanged %q", contents, existingContents)
	}
	if _, err := os.Lstat(filepath.Join(root, "current")); !os.IsNotExist(err) {
		t.Fatalf("current pointer stat error = %v, want no activation pointer", err)
	}
}

func TestActivateRejectsTargetChangeBeforeSSHSideEffects(t *testing.T) {
	projectDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(projectDir, "cache"))
	knownHosts := filepath.Join(projectDir, "known_hosts")
	if err := os.WriteFile(knownHosts, []byte("ops.example.invalid ssh-ed25519 AAAA-test-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calledPath := filepath.Join(projectDir, "ssh-called")
	sshPath := filepath.Join(projectDir, "ssh")
	fakeSSH := "#!/bin/sh\nprintf called > " + shellQuote(calledPath) + "\nexit 0\n"
	if err := os.WriteFile(sshPath, []byte(fakeSSH), 0o700); err != nil {
		t.Fatal(err)
	}

	project := ProjectContext{Dir: projectDir, Manifest: deploymentTestManifest()}
	releaseID := "20261212T180002Z-abcdefgh"
	if err := saveBuiltArtifact(project, releaseID, []byte("verified local artifact")); err != nil {
		t.Fatal(err)
	}
	profile := testTargetProfiles().Profiles["production"]
	profile.profileName = "production"
	profile.SSH.KnownHostsFile = knownHosts
	binding := profile.Projects[project.Manifest.Project.Name]
	binding.Root = filepath.Join(projectDir, "remote")
	if err := bindReleasePlanTarget(project, releaseID, profile, binding); err != nil {
		t.Fatal(err)
	}

	changedProfile := profile
	changedProfile.SSH.Host = "different.example.invalid"
	err := (&VPSReleaseDriver{SSHPath: sshPath}).Activate(context.Background(), project, changedProfile, binding, nil, releaseID)
	if err == nil || !strings.Contains(err.Error(), "current target does not match") {
		t.Fatalf("Activate() error = %v, want changed-target rejection", err)
	}
	if _, err := os.Stat(calledPath); !os.IsNotExist(err) {
		t.Fatalf("SSH side effect marker stat error = %v, want no SSH invocation", err)
	}
}
