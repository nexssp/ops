package project

import (
	"bytes"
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

func TestSSHToWriterClassifiesAndRedactsAuthenticationFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}

	workDir := t.TempDir()
	identityFile := filepath.Join(workDir, "identity-key-marker")
	if err := os.WriteFile(identityFile, []byte("fake key file for a fake SSH process"), 0o600); err != nil {
		t.Fatal(err)
	}
	knownHostsFile := filepath.Join(workDir, "known-hosts-marker")
	stderrPath := filepath.Join(workDir, "diagnostic")
	const diagnostic = "debug1: Offering public key: /private/identity-key-marker ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
		"debug1: Authentications that can continue: publickey\n" +
		"debug1: No more authentication methods to try.\n" +
		"private-user-marker@private-host-marker: Permission denied (publickey).\n"
	if err := os.WriteFile(stderrPath, []byte(diagnostic), 0o600); err != nil {
		t.Fatal(err)
	}

	sshPath := filepath.Join(workDir, "ssh")
	script := fmt.Sprintf("#!/bin/sh\nverbose=no\nstrict=no\nprevious=\nfor argument do\n  if [ \"$argument\" = \"-v\" ]; then verbose=yes; fi\n  if [ \"$previous\" = \"-o\" ] && [ \"$argument\" = \"StrictHostKeyChecking=yes\" ]; then strict=yes; fi\n  previous=$argument\ndone\nif [ \"$verbose\" != yes ] || [ \"$strict\" != yes ]; then printf 'required SSH safety/diagnostic options missing\\n' >&2; exit 255; fi\nprintf 'partial-backup-bytes'\ncat -- %s >&2\nexit 255\n", shellQuote(stderrPath))
	if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	config := VPSSSHConfig{
		Host:           "private-host-marker",
		User:           "private-user-marker",
		Port:           22,
		IdentityFile:   identityFile,
		KnownHostsFile: knownHostsFile,
	}
	var destination bytes.Buffer
	err := (&VPSReleaseDriver{SSHPath: sshPath}).sshToWriter(context.Background(), config, "cat -- /private/remote-root/database.dump", &destination, 1024)
	if err == nil {
		t.Fatal("sshToWriter() error = nil, want authentication failure")
	}
	if !strings.Contains(err.Error(), "the server rejected every public-key identity offered by the client") {
		t.Fatalf("sshToWriter() error = %q, want sanitized server-rejection diagnosis", err)
	}
	for _, privateValue := range []string{
		config.Host,
		config.User,
		config.IdentityFile,
		config.KnownHostsFile,
		"/private/",
		"fingerprint-marker",
		"key-comment-marker",
	} {
		if strings.Contains(err.Error(), privateValue) {
			t.Errorf("sshToWriter() error exposed private diagnostic or connection value %q", privateValue)
		}
	}
	if strings.Contains(err.Error(), diagnostic) {
		t.Fatal("sshToWriter() error exposed raw SSH stderr")
	}
	if got := destination.String(); got != "partial-backup-bytes" {
		t.Fatalf("streamed partial bytes = %q, want fake SSH stdout", got)
	}
	var exitError *exec.ExitError
	if !errors.As(err, &exitError) {
		t.Fatalf("sshToWriter() error chain = %T, want underlying *exec.ExitError", err)
	}
}
