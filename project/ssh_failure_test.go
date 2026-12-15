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

func TestSSHFailureClassificationAndRedaction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake SSH executable requires a POSIX shell")
	}

	tests := []struct {
		name              string
		stderr            string
		exitCode          int
		identityFileState string
		wantPhrase        string
	}{
		{
			name:              "missing host key",
			stderr:            "No ED25519 host key is known for private-host-marker and you have requested strict checking.\nSHA256:fingerprint-marker\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "SSH host key is missing from configured known_hosts",
		},
		{
			name:              "changed host key",
			stderr:            "WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!\nOffending ECDSA key in /private/known-hosts-marker:12\nSHA256:fingerprint-marker\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "SSH host key differs from the configured known_hosts entry",
		},
		{
			name:              "generic host-key rejection",
			stderr:            "Host key verification failed.\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "the configured known_hosts entry may be missing or changed",
		},
		{
			name:       "generic authentication output",
			stderr:     "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "the output does not show whether a public-key identity was offered",
		},
		{
			name:              "explicit identity missing locally",
			stderr:            "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "missing",
			wantPhrase:        "explicitly configured identity file is missing locally",
		},
		{
			name:              "explicit identity unreadable",
			stderr:            "private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "directory",
			wantPhrase:        "explicitly configured identity file is not readable as a regular file",
		},
		{
			name: "no identity offered",
			stderr: "debug1: Authentications that can continue: publickey\n" +
				"debug1: Next authentication method: publickey\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "the client offered no public-key identity",
		},
		{
			name: "server rejected offered identities",
			stderr: "debug1: Offering public key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: Authentications that can continue: publickey\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "readable",
			wantPhrase:        "the server rejected every public-key identity offered by the client",
		},
		{
			name: "server accepted key but authentication did not complete",
			stderr: "debug1: Offering public key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: Server accepts key: {{identity}} ED25519 SHA256:fingerprint-marker key-comment-marker\n" +
				"debug1: sign_and_send_pubkey: signing failed: agent refused operation\n" +
				"debug1: No more authentication methods to try.\n" +
				"private-user-marker@private-host-marker: Permission denied (publickey).\n",
			exitCode:          255,
			identityFileState: "readable",
			wantPhrase:        "after the server accepted an offered public-key identity",
		},
		{
			name:       "network",
			stderr:     "ssh: connect to host private-host-marker port 22: Connection refused\n",
			exitCode:   255,
			wantPhrase: "SSH network or transport connection failed",
		},
		{
			name:       "remote command",
			stderr:     "remote failure: Permission denied (publickey) at /private/remote-root; fingerprint-marker\n",
			exitCode:   17,
			wantPhrase: "remote command failed with exit status 17",
		},
		{
			name:       "ambiguous status 255",
			stderr:     "unrecognized diagnostic at /private/remote-root; fingerprint-marker\n",
			exitCode:   255,
			wantPhrase: "transport, authentication, or a remote command exiting 255 cannot be distinguished",
		},
		{
			name:       "truncated authentication output",
			stderr:     strings.Repeat("x", maxSSHDiagnosticBytes+64) + "\ndebug1: Offering public key: /private/identity-key-marker ED25519 SHA256:fingerprint-marker\nPermission denied (publickey).\n",
			exitCode:   255,
			wantPhrase: "truncated diagnostics",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			workDir := t.TempDir()
			stderrPath := filepath.Join(workDir, "diagnostic")

			identityFile := ""
			switch test.identityFileState {
			case "missing":
				identityFile = filepath.Join(workDir, "identity-key-marker-missing")
			case "directory":
				identityFile = filepath.Join(workDir, "identity-key-marker-directory")
				if err := os.Mkdir(identityFile, 0o700); err != nil {
					t.Fatal(err)
				}
			case "readable":
				identityFile = filepath.Join(workDir, "identity-key-marker-readable")
				if err := os.WriteFile(identityFile, []byte("fake key file for a fake SSH process"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			stderr := strings.ReplaceAll(test.stderr, "{{identity}}", identityFile)
			if err := os.WriteFile(stderrPath, []byte(stderr), 0o600); err != nil {
				t.Fatal(err)
			}
			sshPath := filepath.Join(workDir, "ssh")
			script := fmt.Sprintf("#!/bin/sh\nverbose=no\nstrict=no\nprevious=\nfor argument do\n  if [ \"$argument\" = \"-v\" ]; then verbose=yes; fi\n  if [ \"$previous\" = \"-o\" ] && [ \"$argument\" = \"StrictHostKeyChecking=yes\" ]; then strict=yes; fi\n  previous=$argument\ndone\nif [ \"$verbose\" != yes ] || [ \"$strict\" != yes ]; then printf 'required SSH safety/diagnostic options missing\\n' >&2; exit 255; fi\ncat -- %s >&2\nexit %d\n", shellQuote(stderrPath), test.exitCode)
			if err := os.WriteFile(sshPath, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}

			config := VPSSSHConfig{
				Host:           "private-host-marker",
				User:           "private-user-marker",
				Port:           22,
				IdentityFile:   identityFile,
				KnownHostsFile: filepath.Join(workDir, "known-hosts-marker"),
			}
			driver := &VPSReleaseDriver{SSHPath: sshPath}
			_, err := driver.ssh(context.Background(), config, "inspect /private/remote-root", nil, nil, true)
			if err == nil {
				t.Fatal("ssh() error = nil, want failure")
			}
			if !strings.Contains(err.Error(), test.wantPhrase) {
				t.Fatalf("ssh() error = %q, want safe classification containing %q", err, test.wantPhrase)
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
				if privateValue != "" && strings.Contains(err.Error(), privateValue) {
					t.Errorf("ssh() error exposed private diagnostic or connection value %q", privateValue)
				}
			}
			if strings.Contains(err.Error(), stderr) {
				t.Fatal("ssh() error exposed raw SSH stderr")
			}
			var exitError *exec.ExitError
			if !errors.As(err, &exitError) {
				t.Fatalf("ssh() error chain = %T, want underlying *exec.ExitError", err)
			}
		})
	}
}
