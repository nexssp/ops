package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestListReleasesPreservesSafeSSHFailureClassification(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}

	workDir := t.TempDir()
	stderrPath := filepath.Join(workDir, "diagnostic")
	const diagnostic = "WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nOffending key in /private/known-hosts-marker:6\nSHA256:fingerprint-marker\n"
	if err := os.WriteFile(stderrPath, []byte(diagnostic), 0o600); err != nil {
		t.Fatal(err)
	}
	sshPath := filepath.Join(workDir, "ssh")
	script := fmt.Sprintf("#!/bin/sh\ncat %s >&2\nexit 255\n", shellQuote(stderrPath))
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	config := VPSSSHConfig{
		Host:           "private-host-marker",
		User:           "private-user-marker",
		Port:           22,
		IdentityFile:   "/private/identity-key-marker",
		KnownHostsFile: "/private/known-hosts-marker",
	}
	driver := &VPSReleaseDriver{SSHPath: sshPath}
	_, err := driver.ListReleases(context.Background(), config, "/private/releases-root")
	if err == nil {
		t.Fatal("ListReleases() error = nil, want SSH failure")
	}
	for _, want := range []string{
		"read remote release inventory over strict-host SSH",
		"SSH host key differs from the configured known_hosts entry",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("ListReleases() error = %q, want safe context containing %q", err, want)
		}
	}
	for _, privateValue := range []string{
		"private-host-marker",
		"private-user-marker",
		"identity-key-marker",
		"known-hosts-marker",
		"/private/",
		"fingerprint-marker",
	} {
		if strings.Contains(err.Error(), privateValue) {
			t.Errorf("ListReleases() error exposed private diagnostic or connection value %q", privateValue)
		}
	}
	if strings.Contains(err.Error(), diagnostic) {
		t.Fatal("ListReleases() error exposed raw SSH stderr")
	}
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("ListReleases() error chain = %T, want underlying *exec.ExitError", err)
	}
}
